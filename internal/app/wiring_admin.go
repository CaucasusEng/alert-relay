package app

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/NoobforAl/alert-relay/internal/adminauth"
	"github.com/NoobforAl/alert-relay/internal/httpapi/admin"
	adminwa "github.com/NoobforAl/alert-relay/internal/httpapi/admin/whatsapp"
	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/httpapi/web"
	"github.com/NoobforAl/alert-relay/internal/provider/whatsapp"
	"github.com/NoobforAl/alert-relay/internal/ratelimit"
	"github.com/NoobforAl/alert-relay/internal/service"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// adminComponent mounts the admin API: the auth routes, the JSON API
// and, when the WhatsApp provider is enabled, its pairing routes. It runs in the
// pipeline phase right after the pipeline component, so it shares the very
// registries, router, render engine and pipeline the ingest path uses. With
// admin.enabled=false nothing is registered at all (the routes answer 404).
func (w *wiring) adminComponent() Component {
	return Component{
		Name:  "admin",
		Phase: PhasePipeline,
		Start: func(context.Context) error {
			cfg := w.r.cfg
			if !cfg.Admin.Enabled {
				w.r.log.Info("admin: disabled", "reason", "admin.enabled=false")
				return nil
			}
			log := w.r.log
			if !cfg.AdminSeparate() {
				if u := cfg.AdminURL(); u != "" {
					log.Info("admin: shares the main listener, open "+u, "listen", cfg.Server.Listen)
				} else {
					log.Info("admin: shares the main listener", "listen", cfg.Server.Listen)
				}
			}

			// The CSRF origin check uses the address people type for the admin: server.public_url
			// when the admin shares the main listener, admin.public_url (or the derived address)
			// when it has its own.
			origin, err := middleware.NewOriginChecker(cfg.AdminURL(), cfg.Admin.AllowedOrigins)
			if err != nil {
				return fmt.Errorf("server.public_url / admin.public_url / admin.allowed_origins: %w", err)
			}
			auth, err := adminauth.New(adminauth.Config{
				Enabled:             true,
				Username:            cfg.Admin.Username,
				PasswordHash:        cfg.Admin.PasswordHash,
				SessionTTL:          cfg.Admin.SessionTTL,
				IdleTimeout:         cfg.Admin.IdleTimeout,
				CookieSecure:        cfg.Admin.CookieSecure,
				LoginAttemptsPerMin: cfg.Admin.LoginAttemptsPerMin,
				Sessions:            w.st.AdminSessions(),
				Origin:              origin,
				Metrics:             w.r.metrics,
				Logger:              log,
				ClientIP:            w.clientIP,
			})
			if err != nil {
				return fmt.Errorf("build admin auth: %w", err)
			}
			svc, err := service.New(service.Deps{
				Store:           w.outboxStore(),
				Box:             w.r.box,
				Providers:       w.providers,
				Sources:         w.sources,
				Engine:          w.renderer,
				Router:          w.router,
				Pipeline:        w.pipe,
				Queue:           w.engine,
				Ingest:          w.ingest,
				Logger:          log,
				DefaultLocation: w.location(),
				MaxQueueDepth:   int64(cfg.Queue.MaxDepth),
				Limits: service.Limits{
					MaxBodyBytes:     cfg.Ingest.MaxBodyBytes,
					MaxTemplateBytes: cfg.Render.MaxTemplateBytes,
					MaxAlerts:        cfg.Ingest.MaxAlerts,
				},
				Build:     service.BuildInfo{Version: w.r.version, Commit: vcsRevision(), GoVersion: runtime.Version()},
				StartedAt: time.Now(),
			})
			if err != nil {
				return fmt.Errorf("build admin service: %w", err)
			}

			mux := w.r.AdminMux()
			auth.Register(mux)
			previews, err := admin.Register(mux, admin.Deps{
				Service:   svc,
				Auth:      auth,
				PublicURL: cfg.WebhookBaseURL(), // the webhook address, never the admin address
				Logger:    log,
			})
			if err != nil {
				return fmt.Errorf("register admin API: %w", err)
			}

			if p, ok := w.providers.Get(whatsapp.Name); ok {
				ctl, ok := p.(adminwa.Controller)
				if !ok {
					return fmt.Errorf("whatsapp provider %T does not implement the admin controller", p)
				}
				h, err := adminwa.New(adminwa.Config{Controller: ctl, Guard: sessionGuard{auth}, Logger: log})
				if err != nil {
					return fmt.Errorf("build whatsapp admin handler: %w", err)
				}
				h.Register(mux)
				w.mu.Lock()
				w.waAdmin = h
				w.mu.Unlock()
			}

			// The server-rendered UI. Its pages depend on the global SecurityHeaders
			// middleware (CSP without inline script), which wraps the whole mux.
			if err := web.Register(mux, web.Deps{
				Auth:            auth,
				WhatsAppEnabled: cfg.WhatsApp.Enabled,
				Version:         w.r.version,
				Logger:          log,
			}); err != nil {
				return fmt.Errorf("register web UI: %w", err)
			}

			janitors := append([]*ratelimit.Keyed{previews}, auth.Janitors()...)
			for _, k := range janitors {
				w.bg.Go(func() { k.Janitor(w.bgCtx, ratelimit.DefaultJanitorInterval) })
			}
			return nil
		},
	}
}

// drainComponent ends the long-lived admin streams (WhatsApp pairing SSE) before
// the HTTP server's Shutdown, which would otherwise wait for them until its
// deadline.
func (w *wiring) drainComponent() Component {
	return Component{
		Name:  "admin-streams",
		Phase: PhaseDrain,
		Stop: func(context.Context) error {
			w.mu.RLock()
			h := w.waAdmin
			w.mu.RUnlock()
			if h != nil {
				h.Close()
			}
			return nil
		},
	}
}

// location returns render.timezone (validated by the pipeline component).
func (w *wiring) location() *time.Location {
	loc, err := time.LoadLocation(w.r.cfg.Render.Timezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// sessionGuard adapts adminauth.Service to the WhatsApp admin Guard. Every
// route that needs only a session is a GET, for which Require checks the
// session alone; every state-changing route is POST, for which Require also
// enforces the CSRF token and the Origin check. One method serves both.
type sessionGuard struct{ auth *adminauth.Service }

// Session implements adminwa.Guard.
func (g sessionGuard) Session(next http.Handler) http.Handler { return g.auth.Require(next) }

// SessionCSRF implements adminwa.Guard.
func (g sessionGuard) SessionCSRF(next http.Handler) http.Handler { return g.auth.Require(next) }

// vcsRevision returns the VCS revision stamped by the Go toolchain, or "".
func vcsRevision() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return ""
}

// outboxStore returns the store the ingest pipeline and the admin service use:
// with queue.driver=redis it announces new pending rows to Redis after commit.
func (w *wiring) outboxStore() store.Store {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.ost != nil {
		return w.ost
	}
	return w.st
}
