package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	adminwa "github.com/NoobforAl/alert-relay/internal/httpapi/admin/whatsapp"
	"github.com/NoobforAl/alert-relay/internal/httpapi/ingest"
	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/logging"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/provider/telegram"
	"github.com/NoobforAl/alert-relay/internal/provider/whatsapp"
	"github.com/NoobforAl/alert-relay/internal/queue"
	"github.com/NoobforAl/alert-relay/internal/ratelimit"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// adminHashSetting is the settings key holding sha256(admin.password_hash).
const adminHashSetting = "admin.hash_fp"

// wiring holds the components of the thin vertical slice. Its fields are filled
// by the Start functions of the registered components, in phase order, and are
// read-only afterwards.
type wiring struct {
	r  *Runner
	mu sync.RWMutex // guards the fields below for the accessors
	st managedStore

	sources   *source.Registry
	providers provider.Registry
	engine    *queue.Engine    // the queue engine (claimer and workers)
	disp      queue.Dispatcher // Redis dispatch transport; nil for queue.driver=local
	ost       store.Store      // st decorated to announce new pending rows to disp (st itself for local)
	renderer  render.Engine
	router    *routing.Router
	pipe      pipeline.Pipeline
	ingest    *ingest.Handler
	clientIP  func(*http.Request) string
	waAdmin   *adminwa.Handler // WhatsApp admin routes (nil unless admin and WhatsApp are enabled)

	// bgCtx is cancelled when the pipeline component stops; every janitor and
	// background loop started by wiring components runs under it and joins bg.
	bgCtx    context.Context //nolint:containedctx // lifetime of the background goroutines, not a request
	bgCancel context.CancelFunc
	bg       sync.WaitGroup
}

// registerSlice registers every component in startup order: store,
// migrations, startup checks, registries (Telegram, WhatsApp), pipeline plus
// ingest route, admin API and web UI (when admin.enabled), queue. The shutdown
// order is the reverse: admin streams, HTTP, queue, janitors, providers, store.
func registerSlice(r *Runner) {
	w := &wiring{r: r}
	r.wiring = w
	r.Register(w.storeComponent())        // PhaseDatabase
	r.Register(w.migrateComponent())      // PhaseMigrate
	r.Register(w.checksComponent())       // PhaseChecks
	r.Register(w.providersComponent())    // PhaseRegistries
	r.Register(w.pipelineComponent())     // PhasePipeline
	r.Register(w.adminComponent())        // PhasePipeline, after the pipeline: admin API routes (admin.enabled)
	r.Register(w.drainComponent())        // PhaseDrain: ends SSE streams before the HTTP server shuts down
	r.Register(w.queueComponent())        // PhaseQueue
	w.registerMiddleware()                // HTTP step 12: Recover(RequestID(AccessLog(SecurityHeaders(mux))))
	r.AddReadiness("database", w.checkDB) // readiness never depends on provider connectivity
	r.AddReadiness("queue", w.checkQueue)
}

// Store returns the open store, or nil before the store component started.
func (r *Runner) Store() store.Store {
	if r.wiring == nil {
		return nil
	}
	r.wiring.mu.RLock()
	defer r.wiring.mu.RUnlock()
	if r.wiring.st == nil {
		return nil
	}
	return r.wiring.st
}

// Providers returns the provider registry (nil before the registries phase).
func (r *Runner) Providers() provider.Registry {
	if r.wiring == nil {
		return nil
	}
	r.wiring.mu.RLock()
	defer r.wiring.mu.RUnlock()
	return r.wiring.providers
}

// Sources returns the source registry (nil before the registries phase).
func (r *Runner) Sources() *source.Registry {
	if r.wiring == nil {
		return nil
	}
	r.wiring.mu.RLock()
	defer r.wiring.mu.RUnlock()
	return r.wiring.sources
}

// Queue returns the queue engine (nil before the pipeline phase).
func (r *Runner) Queue() *queue.Engine {
	if r.wiring == nil {
		return nil
	}
	r.wiring.mu.RLock()
	defer r.wiring.mu.RUnlock()
	return r.wiring.engine
}

// InvalidateEndpoint drops the ingest cache entry of an endpoint. The admin
// service calls it after edits, deletes and secret rotations.
func (r *Runner) InvalidateEndpoint(id string) {
	if r.wiring == nil {
		return
	}
	r.wiring.mu.RLock()
	h := r.wiring.ingest
	r.wiring.mu.RUnlock()
	if h != nil {
		h.InvalidateEndpoint(id)
	}
}

// open the database and ping it.
func (w *wiring) storeComponent() Component {
	return Component{
		Name:  "store",
		Phase: PhaseDatabase,
		Start: func(ctx context.Context) error {
			cfg := w.r.cfg
			octx, cancel := context.WithTimeout(ctx, cfg.Database.ConnectTimeout)
			defer cancel()
			st, err := openStore(octx, cfg)
			if err != nil {
				return err
			}
			if err := st.Ping(octx); err != nil {
				_ = st.Close() //nolint:contextcheck // Close uses its own bounded context
				return fmt.Errorf("ping database: %w", err)
			}
			w.mu.Lock()
			w.st = st
			w.mu.Unlock()
			return nil
		},
		Stop: func(context.Context) error {
			w.mu.RLock()
			st := w.st
			w.mu.RUnlock()
			if st == nil {
				return nil
			}
			return st.Close() //nolint:contextcheck // Close uses its own bounded context
		},
	}
}

// goose migrations when database.migrate.
func (w *wiring) migrateComponent() Component {
	return Component{
		Name:  "migrate",
		Phase: PhaseMigrate,
		Start: func(ctx context.Context) error {
			if !w.r.cfg.Database.Migrate {
				w.r.log.Info("database migrations skipped", "reason", "database.migrate=false")
				return nil
			}
			if err := w.st.Migrate(ctx); err != nil {
				return err
			}
			v, err := w.st.SchemaVersion(ctx)
			if err != nil {
				return err
			}
			w.r.log.Info("database migrations applied", "schema_version", v)
			return nil
		},
	}
}

// stored key ids must be configured; the default user carries
// admin.username; a changed admin password hash invalidates every session.
func (w *wiring) checksComponent() Component {
	return Component{
		Name:  "startup-checks",
		Phase: PhaseChecks,
		Start: func(ctx context.Context) error {
			st := w.st
			ids, err := st.Maintenance().KeyIDsInUse(ctx)
			if err != nil {
				return fmt.Errorf("list key ids in use: %w", err)
			}
			for _, id := range ids {
				if !w.r.box.HasKey(id) {
					return fmt.Errorf("secret key %q is referenced by stored data but not configured", id)
				}
			}
			a := w.r.cfg.Admin
			if !a.Enabled {
				return nil
			}
			if _, err := st.Users().EnsureDefault(ctx, a.Username); err != nil {
				return fmt.Errorf("ensure default user: %w", err)
			}
			return w.checkAdminHashFingerprint(ctx, st)
		},
	}
}

func (w *wiring) checkAdminHashFingerprint(ctx context.Context, st store.Store) error {
	sum := sha256.Sum256([]byte(w.r.cfg.Admin.PasswordHash.Reveal()))
	fp := hex.EncodeToString(sum[:])
	stored, err := st.Settings().Get(ctx, adminHashSetting)
	var old string
	switch {
	case err == nil:
		_ = json.Unmarshal(stored, &old)
	case errors.Is(err, store.ErrNotFound):
	default:
		return fmt.Errorf("read %s: %w", adminHashSetting, err)
	}
	if old == fp {
		return nil
	}
	if err := st.AdminSessions().DeleteForUser(ctx, domain.DefaultOwnerID); err != nil {
		return fmt.Errorf("delete admin sessions: %w", err)
	}
	val, _ := json.Marshal(fp)
	if err := st.Settings().Set(ctx, adminHashSetting, val); err != nil {
		return fmt.Errorf("store %s: %w", adminHashSetting, err)
	}
	if old != "" {
		w.r.log.Info("admin password hash changed; all admin sessions were revoked")
	}
	return nil
}

// sources and providers; Lifecycle providers are started and
// stopped here.
func (w *wiring) providersComponent() Component {
	var lifecycles []provider.Lifecycle
	return Component{
		Name:  "providers",
		Phase: PhaseRegistries,
		Start: func(ctx context.Context) error {
			cfg := w.r.cfg
			log := w.r.log

			srcs, err := newSourceRegistry(cfg, log)
			if err != nil {
				return err
			}
			provs, err := newProviderRegistry(cfg, log, w.buildWhatsApp)
			if err != nil {
				return err
			}

			w.mu.Lock()
			w.sources, w.providers = srcs, provs
			w.mu.Unlock()

			for _, name := range provs.Names() {
				p, _ := provs.Get(name)
				lc, ok := p.(provider.Lifecycle)
				if !ok {
					continue
				}
				if err := lc.Start(ctx); err != nil {
					return fmt.Errorf("start provider %s: %w", name, err)
				}
				lifecycles = append(lifecycles, lc)
			}
			log.Info("providers ready", "providers", provs.Names(), "sources", srcs.Names())
			return nil
		},
		Stop: func(ctx context.Context) error {
			var errs []error
			for _, lifecycle := range slices.Backward(lifecycles) {
				errs = append(errs, lifecycle.Stop(ctx))
			}
			return errors.Join(errs...)
		},
	}
}

// newSourceRegistry registers the Alertmanager and Grafana parsers. The
// Alertmanager parser also serves as the generic-am fallback for source=auto.
func newSourceRegistry(cfg *config.Config, log *slog.Logger) (*source.Registry, error) {
	srcs := source.NewRegistry(source.WithLogger(log.With("component", "source")))
	if err := srcs.Register(alertmanager.New(
		alertmanager.WithMaxAlerts(cfg.Ingest.MaxAlerts),
		alertmanager.WithLogger(log.With("component", "source")),
	)); err != nil {
		return nil, fmt.Errorf("register alertmanager source: %w", err)
	}
	if err := srcs.Register(grafana.New(
		grafana.WithMaxAlerts(cfg.Ingest.MaxAlerts),
		grafana.WithLogger(log.With("component", "source")),
	)); err != nil {
		return nil, fmt.Errorf("register grafana source: %w", err)
	}
	return srcs, nil
}

// newProviderRegistry registers the enabled providers. buildWA constructs the
// WhatsApp provider (it needs the open store); it is only called when
// whatsapp.enabled. Lifecycle providers are NOT started here.
func newProviderRegistry(cfg *config.Config, log *slog.Logger, buildWA func() (*whatsapp.Provider, error)) (provider.Registry, error) {
	provs := provider.NewRegistry()
	if cfg.Telegram.Enabled {
		tg, err := telegram.New(telegram.Options{
			APIBaseURL:  cfg.Telegram.APIBaseURL,
			HTTPTimeout: cfg.Telegram.HTTPTimeout,
			Logger:      log.With("component", "telegram"),
			Limits: telegram.RateLimitOptions{
				BotPerSec:   cfg.RateLimits.Telegram.BotPerSec,
				ChatPerSec:  cfg.RateLimits.Telegram.ChatPerSec,
				ChatBurst:   cfg.RateLimits.Telegram.ChatBurst,
				GroupPerMin: cfg.RateLimits.Telegram.GroupPerMin,
				GroupBurst:  cfg.RateLimits.Telegram.GroupBurst,
			},
		})
		if err != nil {
			return nil, fmt.Errorf("build telegram provider: %w", err)
		}
		if err := provs.Register(tg, telegram.Meta()); err != nil {
			return nil, fmt.Errorf("register telegram provider: %w", err)
		}
	}
	if cfg.WhatsApp.Enabled {
		wa, err := buildWA()
		if err != nil {
			return nil, fmt.Errorf("build whatsapp provider: %w", err)
		}
		if err := provs.Register(wa, whatsapp.Meta()); err != nil {
			return nil, fmt.Errorf("register whatsapp provider: %w", err)
		}
	}
	return provs, nil
}

// pipelineComponent starts the render engine, router, suppressor, pipeline, queue engine,
// ingest handler and its route, rate limiters and their janitors.
func (w *wiring) pipelineComponent() Component {
	return Component{
		Name:  "pipeline",
		Phase: PhasePipeline,
		Start: func(ctx context.Context) error {
			cfg := w.r.cfg
			log := w.r.log
			st := w.st

			loc, err := time.LoadLocation(cfg.Render.Timezone)
			if err != nil {
				return fmt.Errorf("render.timezone: %w", err)
			}
			engine := render.NewEngine(render.Options{
				Timeout:          cfg.Render.Timeout,
				MaxTemplateBytes: cfg.Render.MaxTemplateBytes,
				MaxOutputBytes:   cfg.Render.MaxOutputBytes,
				MaxSteps:         cfg.Render.MaxSteps,
				MaxConcurrency:   cfg.Render.MaxConcurrency,
				Location:         loc,
				DisableEmoji:     !cfg.Render.Emoji,
			})

			disp, err := w.newDispatcher(ctx)
			if err != nil {
				return fmt.Errorf("queue.driver=%s: %w", cfg.Queue.Driver, err)
			}
			started := false
			defer func() {
				if !started && disp != nil {
					_ = disp.Close()
				}
			}()
			ost := queue.WithDispatcher(st, disp, log)

			q, err := queue.New(queueConfig(cfg), queue.Deps{
				Store:      st,
				Dispatcher: disp,
				Providers:  w.providers,
				Box:        w.r.box,
				Backoff: queue.NewBackoff(queue.BackoffConfig{
					Initial:    cfg.Queue.Backoff.Initial,
					Max:        cfg.Queue.Backoff.Max,
					Multiplier: cfg.Queue.Backoff.Multiplier,
					Jitter:     cfg.Queue.Backoff.Jitter,
				}),
				Metrics: w.r.metrics,
				Logger:  log,
			})
			if err != nil {
				return fmt.Errorf("build queue: %w", err)
			}

			provs := w.providers
			router := routing.New(
				routing.WithLogger(log),
				routing.WithDestinationValidator(func(service string, raw json.RawMessage) error {
					p, ok := provs.Get(service)
					if !ok {
						return fmt.Errorf("provider %q is not registered", service)
					}
					return p.ValidateConfig(raw)
				}),
			)
			pipe, err := pipeline.New(pipeline.Deps{
				Parser:     pipeline.NewParser(w.sources),
				Router:     router,
				Suppressor: pipeline.NewSuppressor(st.Repeat()),
				Renderer: dialectRenderer{
					inner: pipeline.NewRenderer(pipeline.RendererConfig{
						Engine:          engine,
						Providers:       provs,
						DefaultLocation: loc,
					}),
					providers: provs,
				},
				Store:             ost,
				Metrics:           w.r.metrics,
				Logger:            log,
				MaxAttempts:       cfg.Queue.MaxAttempts,
				MaxAge:            cfg.Queue.MaxAge,
				IdempotencyWindow: cfg.Dedupe.IdempotencyWindow,
				RetryAfter:        cfg.Queue.RetryAfter,
				StorePayloads:     cfg.Ingest.StorePayloads,
				OnEnqueue: func(n int) {
					q.AddDepth(int64(n))
					q.Wake()
				},
			})
			if err != nil {
				return fmt.Errorf("build pipeline: %w", err)
			}

			resolver, err := middleware.NewClientIPResolver(cfg.Server.TrustedProxies)
			if err != nil {
				return fmt.Errorf("server.trusted_proxies: %w", err)
			}
			// Budgets for traffic that is not a valid authenticated alert; a valid
			// alert is never limited (only queue backpressure can refuse it).
			throttle := ratelimit.NewFailureThrottle(cfg.Ingest.AuthFailureLimitPerMin, time.Now)
			probes := ratelimit.NewFailureThrottle(cfg.Ingest.UnknownEndpointLimitPerMin, time.Now)
			limiters := []*ratelimit.Keyed{throttle.Keyed(), probes.Keyed()}
			invalid := ingest.NoThrottle // invalid_payload_limit_per_min: 0 = unlimited
			if n := cfg.Ingest.InvalidPayloadLimitPerMin; n > 0 {
				ft := ratelimit.NewFailureThrottle(n, time.Now)
				invalid = ft
				limiters = append(limiters, ft.Keyed())
			}

			h, err := ingest.New(ingest.Config{
				Endpoints: st.Endpoints(),
				Secrets:   st.Secrets(),
				Box:       w.r.box,
				Pipeline:  pipe,
				ProviderRegistered: func(service string) bool {
					_, ok := provs.Get(service)
					return ok
				},
				Throttle:           throttle,
				ProbeThrottle:      probes,
				InvalidThrottle:    invalid,
				Queue:              q,
				Metrics:            w.r.metrics,
				Logger:             log,
				ClientIP:           resolver.ClientIP,
				MaxBodyBytes:       int64(cfg.Ingest.MaxBodyBytes),
				RequireContentType: cfg.Ingest.RequireContentType,
				ReplayWindow:       cfg.Ingest.ReplayWindow,
				CacheTTL:           cfg.Ingest.EndpointCacheTTL,
				MaxQueueDepth:      int64(cfg.Queue.MaxDepth),
				RetryAfter:         cfg.Queue.RetryAfter,
			})
			if err != nil {
				return fmt.Errorf("build ingest handler: %w", err)
			}
			h.Register(w.r.mux)

			bgCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			w.bgCtx, w.bgCancel = bgCtx, cancel
			for _, k := range limiters {
				w.bg.Go(func() { k.Janitor(bgCtx, ratelimit.DefaultJanitorInterval) })
			}

			w.mu.Lock()
			w.engine, w.renderer, w.router, w.pipe, w.ingest, w.clientIP = q, engine, router, pipe, h, resolver.ClientIP
			w.disp, w.ost = disp, ost
			w.mu.Unlock()
			started = true
			return nil
		},
		Stop: func(context.Context) error {
			if w.bgCancel != nil {
				w.bgCancel()
			}
			w.bg.Wait()
			return nil
		},
	}
}

// claimer, workers and maintenance; shutdown drains them with
// the remaining shutdown budget.
func (w *wiring) queueComponent() Component {
	return Component{
		Name:  "queue",
		Phase: PhaseQueue,
		Start: func(ctx context.Context) error {
			q := w.engine
			// The claimer must outlive the signal: stops accepting first
			// (HTTP drain, in-flight requests may still enqueue and wait inline) and
			// only then stops claiming through Stop below. Tying it to the root
			// context would end claiming the moment shutdown begins.
			if err := q.Start(context.WithoutCancel(ctx)); err != nil {
				return fmt.Errorf("start queue: %w", err)
			}
			// One retention pass at startup (the engine then repeats it every
			// retention.cleanup_interval); it ends with the root context.
			w.bg.Go(func() { q.RunMaintenance(ctx) })
			// Give the claimer a moment to report its first heartbeat so /readyz
			// does not flap right after the listeners come up.
			deadline := time.Now().Add(3 * time.Second)
			for !q.Healthy() && time.Now().Before(deadline) {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(10 * time.Millisecond):
				}
			}
			return nil
		},
		Stop: func(ctx context.Context) error {
			err := w.engine.Shutdown(ctx)
			// The transport closes after the workers settled and released their rows.
			if w.disp != nil {
				err = errors.Join(err, w.disp.Close())
			}
			return err
		},
	}
}

// registerMiddleware installs Recover(RequestID(AccessLog(SecurityHeaders(mux)))).
// Use is inside-out, so SecurityHeaders is added first.
func (w *wiring) registerMiddleware() {
	r := w.r
	resolver, err := middleware.NewClientIPResolver(r.cfg.Server.TrustedProxies)
	if err != nil {
		// Validated by the pipeline component as well; fall back to peer address.
		resolver = nil
	}
	clientIP := middleware.PeerIP
	if resolver != nil {
		clientIP = resolver.ClientIP
	}
	r.Use(middleware.SecurityHeaders(r.cfg.Server.HSTS))
	r.Use(middleware.AccessLog(r.log, clientIP))
	r.Use(middleware.RequestID(r.log))
	r.Use(middleware.Recover(r.log))
}

func (w *wiring) checkDB(ctx context.Context) error {
	w.mu.RLock()
	st := w.st
	w.mu.RUnlock()
	if st == nil {
		return errors.New("store not open")
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return st.Ping(pctx)
}

func (w *wiring) checkQueue(context.Context) error {
	w.mu.RLock()
	q := w.engine
	w.mu.RUnlock()
	if q == nil || !q.Healthy() {
		return errors.New("claimer heartbeat is stale")
	}
	return nil
}

// queueConfig maps the application configuration onto queue.Config.
func queueConfig(cfg *config.Config) queue.Config {
	return queue.Config{
		Workers:       cfg.Queue.Workers,
		ClaimBatch:    cfg.Queue.ClaimBatch,
		PollInterval:  cfg.Queue.PollInterval,
		LeaseDuration: cfg.Queue.LeaseDuration,
		SendTimeout:   cfg.Queue.SendTimeout,
		MaxAttempts:   cfg.Queue.MaxAttempts,
		MaxInlineWait: cfg.Queue.MaxInlineWait,
		MaxDepth:      int64(cfg.Queue.MaxDepth),
		// Only the Redis backend runs the reconciler.
		ReconcileInterval: cfg.Queue.Redis.ReconcileInterval,
		Retention: queue.RetentionConfig{
			Deliveries:        cfg.Retention.Deliveries,
			Requests:          cfg.Retention.Requests,
			Payloads:          cfg.Retention.Payloads,
			IdempotencyWindow: cfg.Dedupe.IdempotencyWindow,
			CleanupInterval:   cfg.Retention.CleanupInterval,
			BatchSize:         cfg.Retention.BatchSize,
		},
	}
}

// buildWhatsApp constructs the WhatsApp provider from whatsapp.* and
// ratelimits.whatsapp.*. The single-instance lock only matters with Postgres:
// SQLite is a single process by definition.
func (w *wiring) buildWhatsApp() (*whatsapp.Provider, error) {
	cfg := w.r.cfg
	db, dialect := w.st.WhatsmeowDB()
	level, err := logging.ParseLevel(cfg.WhatsApp.LogLevel)
	if err != nil {
		return nil, fmt.Errorf("whatsapp.log_level: %w", err)
	}
	var locker store.Locker
	if cfg.WhatsApp.SingleInstanceLock && w.st.Dialect() == "postgres" {
		locker = w.st.Locker()
	}
	lim := cfg.RateLimits.WhatsApp
	return whatsapp.New(whatsapp.Options{
		DB:               db,
		Dialect:          dialect,
		Sessions:         w.st.WhatsApp(),
		Locker:           locker,
		Logger:           w.r.log,
		LogLevel:         level,
		Metrics:          w.r.metrics,
		DeviceName:       cfg.WhatsApp.DeviceName,
		MaxMessageLength: cfg.WhatsApp.MaxMessageLength,
		SendTimeout:      cfg.WhatsApp.SendTimeout,
		PairingTimeout:   cfg.WhatsApp.Pairing.Timeout,
		ReconnectInitial: cfg.WhatsApp.Reconnect.Initial,
		ReconnectMax:     cfg.WhatsApp.Reconnect.Max,
		Limits: whatsapp.LimitOptions{
			MinInterval: lim.MinInterval, Jitter: lim.Jitter, PerMinute: lim.PerMinute, DailyCap: lim.DailyCap,
		},
		Terminal: whatsapp.TerminalOptions{Enabled: cfg.WhatsApp.Pairing.Terminal},
	})
}

// templateByDialect is implemented by providers whose built-in template depends
// on the destination's message dialect (Telegram: HTML versus MarkdownV2).
type templateByDialect interface {
	DefaultTemplateFor(source domain.SourceKind, dialect domain.Dialect) string
}

// dialectRenderer makes endpoints without a template of their own use the
// provider's dialect-specific default: pipeline.NewRenderer asks
// Provider.DefaultTemplate, which cannot see the destination config, so a
// MarkdownV2 endpoint would get the HTML default.
type dialectRenderer struct {
	inner     pipeline.Renderer
	providers provider.Registry
}

// Render implements pipeline.Renderer.
func (d dialectRenderer) Render(ctx context.Context, ep domain.Endpoint, plan domain.DeliveryPlan) (pipeline.Rendered, error) {
	orig := plan
	if plan.Template == "" && ep.Template == "" {
		if p, ok := d.providers.Get(ep.Service); ok {
			if td, ok := p.(templateByDialect); ok {
				dialect := domain.DialectCustom
				if dr, ok := p.(provider.DialectResolver); ok {
					dialect = dr.Dialect(plan.Destination)
				}
				plan.Template = td.DefaultTemplateFor(plan.Group.Source, dialect)
			}
		}
	}
	out, err := d.inner.Render(ctx, ep, plan)
	if err == nil {
		out.Plan = orig
	}
	return out, err
}
