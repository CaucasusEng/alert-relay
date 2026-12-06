// Package admin is the admin JSON API (every /api/v1 route except
// the auth routes of package adminauth and the WhatsApp routes of
// admin/whatsapp). Every route sits behind adminauth's Require middleware, so a
// call without a session answers 401 and a mutating call without a valid CSRF
// token and same-origin check answers 403. All errors use the
// envelope, all responses are Cache-Control: no-store.
//
// Concurrency: the handlers are stateless apart from the preview limiter,
// which is safe for concurrent use.
package admin

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/NoobforAl/alert-relay/internal/ratelimit"
	"github.com/NoobforAl/alert-relay/internal/service"
)

// DefaultPreviewPerMin is the preview call budget per session and minute.
const DefaultPreviewPerMin = 30

// Authenticator is the part of adminauth.Service the API needs.
// *adminauth.Service satisfies it.
type Authenticator interface {
	// Require wraps next with session, CSRF and Origin checks.
	Require(next http.Handler) http.Handler
}

// Deps wires the admin API.
type Deps struct {
	// Service holds the use cases (required).
	Service *service.Service
	// Auth guards every route (required).
	Auth Authenticator
	// PublicURL is server.public_url. When empty the URL of the request
	// (scheme and Host) is used to build endpoint URLs.
	PublicURL string
	// PreviewPerMin limits POST /api/v1/preview per session; 0 = DefaultPreviewPerMin.
	PreviewPerMin int
	// Logger may be nil (slog.Default).
	Logger *slog.Logger
	// Now is the clock (default time.Now).
	Now func() time.Time
}

type handler struct {
	svc       *service.Service
	publicURL string
	log       *slog.Logger
	previews  *ratelimit.Keyed
}

// Register mounts the admin API on mux and returns the janitor of the preview
// limiter so the caller can run Janitor(ctx, ratelimit.DefaultJanitorInterval).
func Register(mux *http.ServeMux, d Deps) (*ratelimit.Keyed, error) {
	switch {
	case d.Service == nil:
		return nil, errors.New("admin: Service is required")
	case d.Auth == nil:
		return nil, errors.New("admin: Auth is required")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.PreviewPerMin <= 0 {
		d.PreviewPerMin = DefaultPreviewPerMin
	}
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	h := &handler{
		svc: d.Service, publicURL: d.PublicURL, log: log.With(slog.String("component", "admin")),
		previews: ratelimit.NewPerMinute(d.PreviewPerMin, d.Now),
	}
	guard := func(f http.HandlerFunc) http.Handler { return d.Auth.Require(noStore(f)) }
	for _, r := range h.routes() {
		mux.Handle(r.pattern, guard(r.fn))
	}
	// Unknown /api/v1 paths answer with the envelope (and 401 without a session).
	mux.Handle("/api/v1/", guard(func(w http.ResponseWriter, r *http.Request) {
		h.writeError(w, r, http.StatusNotFound, string(service.CodeNotFound), "not found", nil)
	}))
	return h.previews, nil
}

type route struct {
	pattern string
	fn      http.HandlerFunc
}

// routes is the route table minus the auth and WhatsApp routes.
func (h *handler) routes() []route {
	return []route{
		{"GET /api/v1/meta", h.meta},
		{"GET /api/v1/endpoints", h.listEndpoints},
		{"POST /api/v1/endpoints", h.createEndpoint},
		{"GET /api/v1/endpoints/{id}", h.getEndpoint},
		{"PATCH /api/v1/endpoints/{id}", h.patchEndpoint},
		{"DELETE /api/v1/endpoints/{id}", h.deleteEndpoint},
		{"POST /api/v1/endpoints/{id}/secret/rotate", h.rotateSecret},
		{"POST /api/v1/endpoints/{id}/secret/finish-rotation", h.finishRotation},
		{"GET /api/v1/endpoints/{id}/setup", h.setup},
		{"POST /api/v1/endpoints/{id}/test", h.testSend},
		{"GET /api/v1/endpoints/{id}/rules", h.listRules},
		{"POST /api/v1/endpoints/{id}/rules", h.createRule},
		{"PUT /api/v1/endpoints/{id}/rules/order", h.reorderRules},
		{"GET /api/v1/endpoints/{id}/rules/{rule_id}", h.getRule},
		{"PUT /api/v1/endpoints/{id}/rules/{rule_id}", h.replaceRule},
		{"DELETE /api/v1/endpoints/{id}/rules/{rule_id}", h.deleteRule},
		{"GET /api/v1/connections", h.listConnections},
		{"POST /api/v1/connections", h.createConnection},
		{"GET /api/v1/connections/{id}", h.getConnection},
		{"PATCH /api/v1/connections/{id}", h.patchConnection},
		{"DELETE /api/v1/connections/{id}", h.deleteConnection},
		{"PUT /api/v1/connections/{id}/secret", h.setConnectionSecret},
		{"POST /api/v1/connections/{id}/verify", h.verifyConnection},
		{"GET /api/v1/destinations", h.listDestinations},
		{"POST /api/v1/preview", h.preview},
		{"POST /api/v1/templates/validate", h.validateTemplate},
		{"GET /api/v1/templates/default", h.defaultTemplate},
		{"GET /api/v1/samples", h.listSamples},
		{"GET /api/v1/samples/{source}/{name}", h.getSample},
		{"GET /api/v1/deliveries", h.listDeliveries},
		{"GET /api/v1/deliveries/{id}", h.getDelivery},
		{"POST /api/v1/deliveries/{id}/retry", h.retryDelivery},
		{"POST /api/v1/deliveries/{id}/cancel", h.cancelDelivery},
		{"GET /api/v1/requests", h.listRequests},
		{"GET /api/v1/requests/{id}", h.getRequest},
		{"GET /api/v1/dashboard", h.dashboard},
		{"GET /api/v1/system/status", h.systemStatus},
	}
}
