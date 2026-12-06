package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/logging"
	"github.com/NoobforAl/alert-relay/internal/metrics"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// Phase is a startup step that components attach to. Components
// start in ascending phase order and stop in descending order, which is exactly
// the shutdown sequence (HTTP first, then queue, providers, store).
// Steps 1 to 5 (flags, config, logging, metrics, crypto box) are built by
// NewRunner itself.
type Phase int

// The ordered startup phases.
const (
	// PhaseDatabase opens the database and pings it; Stop closes the store.
	PhaseDatabase Phase = 6 + iota
	// PhaseMigrate runs goose migrations when database.migrate.
	PhaseMigrate
	// PhaseChecks runs the startup checks: key ids in use, default user, admin hash fingerprint.
	PhaseChecks
	// PhaseRegistries builds sources and providers and starts Lifecycle providers; Stop stops them.
	PhaseRegistries
	// PhasePipeline builds render engine, router, suppressor and pipeline.
	PhasePipeline
	// PhaseQueue starts claimer, workers and maintenance; Stop drains them.
	PhaseQueue
	// PhaseHTTP binds and serves the HTTP listeners. The Runner registers
	// its own HTTP component here; route registration happens through Runner.Mux.
	PhaseHTTP
	// PhaseDrain is the pre-HTTP shutdown hook: it starts after the HTTP listeners
	// and, being stopped first, lets long-lived handlers (SSE streams) end before
	// http.Server.Shutdown waits for them.
	PhaseDrain
)

func (p Phase) String() string {
	switch p {
	case PhaseDatabase:
		return "database"
	case PhaseMigrate:
		return "migrate"
	case PhaseChecks:
		return "checks"
	case PhaseRegistries:
		return "registries"
	case PhasePipeline:
		return "pipeline"
	case PhaseQueue:
		return "queue"
	case PhaseHTTP:
		return "http"
	case PhaseDrain:
		return "drain"
	}
	return fmt.Sprintf("phase(%d)", int(p))
}

// Component is one startable and stoppable part of the application.
type Component struct {
	// Name identifies the component in logs and errors.
	Name string
	// Phase orders the component (PhaseDatabase ... PhaseHTTP).
	Phase Phase
	// Start brings the component up. It must return quickly; long-running work
	// runs in goroutines the component owns and waits for in Stop. ctx is the
	// root context: it is cancelled when shutdown begins. Nil means nothing to start.
	Start func(ctx context.Context) error
	// Stop releases the component. ctx carries the shutdown budget. Nil means
	// nothing to stop.
	Stop func(ctx context.Context) error
}

// ReadinessCheck reports whether a dependency is ready; a non-nil error makes
// /readyz answer 503. Checks must never depend on provider connectivity.
type ReadinessCheck func(ctx context.Context) error

// Option customises NewRunner.
type Option func(*runnerOptions)

type runnerOptions struct {
	version    string
	stdout     io.Writer
	stderr     io.Writer
	registrars []func(*Runner)
	bare       bool
}

// WithVersion sets the build version shown in alertrelay_build_info.
func WithVersion(v string) Option { return func(o *runnerOptions) { o.version = v } }

// WithLogWriters overrides stdout and stderr for the logger (tests).
func WithLogWriters(stdout, stderr io.Writer) Option {
	return func(o *runnerOptions) { o.stdout, o.stderr = stdout, stderr }
}

// WithRegistrar adds a registration function that runs after the built-in
// registrations (tests, or alternative wiring).
func WithRegistrar(fn func(*Runner)) Option {
	return func(o *runnerOptions) { o.registrars = append(o.registrars, fn) }
}

// Runner owns the ordered startup and shutdown. Build it
// with NewRunner, add routes through Mux and components through Register (done
// centrally in registerComponents), then call Run.
type Runner struct {
	cfg     *config.Config
	log     *slog.Logger
	logDone io.Closer
	metrics metrics.Recorder
	box     secrets.Box
	mux     *http.ServeMux
	// adminMux serves the admin UI and API on their own listener; nil unless admin.listen is set.
	adminMux *http.ServeMux
	wiring   *wiring
	version  string

	mu         sync.Mutex
	components []Component
	checks     []namedCheck
	wrappers   []func(http.Handler) http.Handler

	ready     atomic.Bool
	draining  atomic.Bool
	started   chan struct{}
	addrMu    sync.Mutex
	addrs     []string
	adminAddr string
	wg        sync.WaitGroup
}

type namedCheck struct {
	name string
	fn   ReadinessCheck
}

// NewRunner performs steps 3 to 5: it builds the logger (with every
// configured secret registered with the redactor), the metrics recorder (no-op
// when metrics.enabled=false) and the crypto box. cfg must already be validated.
func NewRunner(cfg *config.Config, opts ...Option) (*Runner, error) {
	o := runnerOptions{version: "dev"}
	for _, opt := range opts {
		opt(&o)
	}

	logger, closer, err := logging.New(logging.Options{
		Format: cfg.Log.Format, Level: cfg.Log.Level, Output: cfg.Log.Output,
		AddSource: cfg.Log.AddSource, Stdout: o.stdout, Stderr: o.stderr,
	})
	if err != nil {
		return nil, fmt.Errorf("build logger: %w", err)
	}
	// secrets.SanitizeError shares the registered secrets with the log redactor.
	sinkOnce.Do(func() { logging.AddSecretSink(secrets.RegisterSecret) })
	for _, s := range cfg.SecretValues() {
		logging.RegisterSecret(s)
	}
	for _, w := range cfg.Warnings() {
		logger.Warn("configuration warning", "detail", w)
	}

	rec, err := metrics.New(metrics.Options{Enabled: cfg.Metrics.Enabled, Version: o.version})
	if err != nil {
		_ = closer.Close()
		return nil, fmt.Errorf("build metrics: %w", err)
	}

	box, err := boxFromConfig(cfg)
	if err != nil {
		_ = closer.Close()
		return nil, err
	}

	r := &Runner{
		cfg: cfg, log: logger, logDone: closer, metrics: rec, box: box, version: o.version,
		mux: http.NewServeMux(), started: make(chan struct{}),
	}
	if cfg.AdminSeparate() {
		r.adminMux = http.NewServeMux()
	}
	if !o.bare {
		registerComponents(r)
	}
	for _, fn := range o.registrars {
		fn(r)
	}
	return r, nil
}

// Config returns the validated configuration.
func (r *Runner) Config() *config.Config { return r.cfg }

// Logger returns the process logger.
func (r *Runner) Logger() *slog.Logger { return r.log }

// Metrics returns the recorder (no-op when metrics are disabled).
func (r *Runner) Metrics() metrics.Recorder { return r.metrics }

// Box returns the crypto box.
func (r *Runner) Box() secrets.Box { return r.box }

// Mux returns the main HTTP mux. /healthz and /readyz (and the metrics route
// when enabled on the main listener) are pre-registered; add application routes
// before Run.
func (r *Runner) Mux() *http.ServeMux { return r.mux }

// AdminMux returns the mux the admin UI, admin API, auth and WhatsApp pairing
// routes are registered on: the separate admin listener's mux when admin.listen
// is set, otherwise the main mux (the admin shares the main listener).
func (r *Runner) AdminMux() *http.ServeMux {
	if r.adminMux != nil {
		return r.adminMux
	}
	return r.mux
}

// AdminAddr returns the bound address of the separate admin listener, or ""
// when the admin shares the main listener or is disabled.
func (r *Runner) AdminAddr() string {
	r.addrMu.Lock()
	defer r.addrMu.Unlock()
	return r.adminAddr
}

// Use appends handler middleware applied around the main mux and the admin mux; the first Use call
// is the innermost layer, so call order is inside-out (for the order
// Recover(RequestID(AccessLog(SecurityHeaders(mux)))) call SecurityHeaders
// first and Recover last).
func (r *Runner) Use(mw func(http.Handler) http.Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wrappers = append(r.wrappers, mw)
}

// Register adds a component. It must be called before Run.
func (r *Runner) Register(c Component) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.components = append(r.components, c)
}

// AddReadiness adds a check evaluated by /readyz.
func (r *Runner) AddReadiness(name string, fn ReadinessCheck) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks = append(r.checks, namedCheck{name, fn})
}

// Ready reports whether the process is serving: all components started and not
// draining.
func (r *Runner) Ready() bool { return r.ready.Load() && !r.draining.Load() }

// Started is closed once every listener is bound and readiness is true.
func (r *Runner) Started() <-chan struct{} { return r.started }

// Addrs returns the bound listener addresses (main first, then the metrics
// listener, then the admin listener, each only when configured) once Started is closed.
func (r *Runner) Addrs() []string {
	r.addrMu.Lock()
	defer r.addrMu.Unlock()
	return append([]string(nil), r.addrs...)
}

// Run executes the startup sequence, blocks until ctx is cancelled (or a start
// step fails) and then performs the shutdown sequence. A failed start step
// stops the components already started, in reverse order, and returns the
// error. The log file is closed last.
func (r *Runner) Run(ctx context.Context) error {
	defer func() { _ = r.logDone.Close() }()

	r.mu.Lock()
	comps := append([]Component(nil), r.components...)
	r.mu.Unlock()
	comps = append(comps, r.httpComponent())
	sort.SliceStable(comps, func(i, j int) bool { return comps[i].Phase < comps[j].Phase })

	r.log.Info("starting", "components", len(comps))
	var started []Component
	for _, c := range comps {
		r.log.Debug("starting component", "component", c.Name, "phase", c.Phase.String())
		if c.Start != nil {
			if err := c.Start(ctx); err != nil {
				r.log.Error("startup failed", "component", c.Name, "phase", c.Phase.String(), "err", err)
				r.stopAll(ctx, started)
				return fmt.Errorf("start %s: %w", c.Name, secrets.SanitizeError(err))
			}
		}
		started = append(started, c)
		if ctx.Err() != nil {
			r.stopAll(ctx, started)
			return nil
		}
	}

	r.ready.Store(true)
	close(r.started)
	r.log.Info("listening", "addrs", r.Addrs())

	<-ctx.Done()
	r.log.Info("shutting down")
	r.stopAll(ctx, started)
	r.log.Info("stopped")
	return nil
}

// stopAll performs the shutdown sequence for the started components
// (reverse start order): readiness false, HTTP drain with half of
// server.shutdown_timeout, everything else within the remaining budget.
func (r *Runner) stopAll(ctx context.Context, started []Component) {
	r.draining.Store(true)
	total := r.cfg.Server.ShutdownTimeout
	deadline := time.Now().Add(total)
	for _, c := range slices.Backward(started) {

		if c.Stop == nil {
			continue
		}
		budget := time.Until(deadline)
		if c.Phase == PhaseHTTP {
			budget = total / 2
		}
		if budget < time.Second {
			budget = time.Second
		}
		// Shutdown must outlive the (cancelled) root context.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
		if err := c.Stop(sctx); err != nil {
			r.log.Error("stop failed", "component", c.Name, "phase", c.Phase.String(), "err", err)
		}
		cancel()
	}
	r.wg.Wait()
}

// httpComponent is the built-in PhaseHTTP component: it binds the main listener
// (and the metrics listener when configured), serves the mux with /healthz and
// /readyz, and drains on Stop.
func (r *Runner) httpComponent() Component {
	var servers []*http.Server
	return Component{
		Name:  "http",
		Phase: PhaseHTTP,
		Start: func(ctx context.Context) error {
			main, extra, adm := r.buildHandlers()
			newServer := func(h http.Handler) *http.Server {
				return &http.Server{
					Handler:           h,
					ReadHeaderTimeout: r.cfg.Server.ReadHeaderTimeout,
					ReadTimeout:       r.cfg.Server.ReadTimeout,
					WriteTimeout:      r.cfg.Server.WriteTimeout,
					IdleTimeout:       r.cfg.Server.IdleTimeout,
					BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
				}
			}
			// A listener that cannot bind must not leave the ones already serving behind: a failed
			// Start is never followed by Stop.
			fail := func(err error) error {
				for _, s := range servers {
					_ = s.Close()
				}
				return err
			}
			srv := newServer(main)
			servers = append(servers, srv)
			lc := net.ListenConfig{}
			ln, err := lc.Listen(ctx, "tcp", r.cfg.Server.Listen)
			if err != nil {
				return fmt.Errorf("listen on server.listen: %w", err)
			}
			r.addAddr(ln.Addr().String())
			tls := r.cfg.Server.TLS.CertFile != ""
			r.serve(srv, ln, tls)

			if extra != nil {
				msrv := newServer(extra)
				servers = append(servers, msrv)
				mln, err := lc.Listen(ctx, "tcp", r.cfg.Metrics.Listen)
				if err != nil {
					return fail(fmt.Errorf("listen on metrics.listen: %w", err))
				}
				r.addAddr(mln.Addr().String())
				r.serve(msrv, mln, false)
			}
			if adm != nil {
				// The admin listener has the same timeouts, middleware and TLS settings as the main one.
				// The pairing event stream lifts its own write deadline, so WriteTimeout does not cut it.
				asrv := newServer(adm)
				servers = append(servers, asrv)
				aln, err := lc.Listen(ctx, "tcp", r.cfg.Admin.Listen)
				if err != nil {
					return fail(fmt.Errorf("listen on admin.listen: %w", err))
				}
				r.addAddr(aln.Addr().String())
				r.addrMu.Lock()
				r.adminAddr = aln.Addr().String()
				r.addrMu.Unlock()
				r.serve(asrv, aln, tls)
				r.log.Info(fmt.Sprintf("admin: listening on %s, open %s", aln.Addr().String(), r.cfg.AdminURL()))
			}
			return nil
		},
		Stop: func(ctx context.Context) error {
			var errs []error
			for _, s := range servers {
				if err := s.Shutdown(ctx); err != nil {
					_ = s.Close()
					errs = append(errs, err)
				}
			}
			return errors.Join(errs...)
		},
	}
}

func (r *Runner) addAddr(a string) {
	r.addrMu.Lock()
	defer r.addrMu.Unlock()
	r.addrs = append(r.addrs, a)
}

func (r *Runner) serve(srv *http.Server, ln net.Listener, useTLS bool) {
	r.wg.Go(func() {
		var err error
		if useTLS {
			err = srv.ServeTLS(ln, r.cfg.Server.TLS.CertFile, r.cfg.Server.TLS.KeyFile)
		} else {
			err = srv.Serve(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			r.log.Error("http server stopped", "err", err)
		}
	})
}

// buildHandlers returns the main handler, the handler of the separate metrics
// listener (when metrics.listen is set and metrics are enabled) and the handler
// of the separate admin listener (when admin.listen is set).
func (r *Runner) buildHandlers() (main, metricsOnly, adminOnly http.Handler) {
	r.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	r.mux.HandleFunc("GET /readyz", r.readyz)

	if h := r.metrics.Handler(); h != nil {
		h = metrics.WithBearerToken(h, r.cfg.Metrics.Token.Reveal())
		if r.cfg.Metrics.Listen == "" {
			r.mux.Handle("GET "+r.cfg.Metrics.Path, h)
		} else {
			mm := http.NewServeMux()
			mm.Handle("GET "+r.cfg.Metrics.Path, h)
			metricsOnly = mm
		}
	}

	wrap := func(h http.Handler) http.Handler {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, w := range r.wrappers {
			h = w(h)
		}
		return h
	}
	if r.adminMux != nil {
		adminOnly = wrap(r.adminMux)
	}
	return wrap(r.mux), metricsOnly, adminOnly
}

func (r *Runner) readyz(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case r.draining.Load():
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "draining\n")
		return
	case !r.ready.Load():
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "starting\n")
		return
	}
	r.mu.Lock()
	checks := append([]namedCheck(nil), r.checks...)
	r.mu.Unlock()
	for _, c := range checks {
		if err := c.fn(req.Context()); err != nil {
			r.log.Warn("readiness check failed", "check", c.name, "err", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "not ready: "+c.name+"\n")
			return
		}
	}
	_, _ = io.WriteString(w, "ok\n")
}

// sinkOnce wires logging.RegisterSecret to secrets.RegisterSecret exactly once
// per process.
var sinkOnce sync.Once

// WithoutWiring skips registerComponents: the Runner has no store, queue or
// routes, only the built-in HTTP component (unit tests of the Runner itself).
func WithoutWiring() Option { return func(o *runnerOptions) { o.bare = true } }
