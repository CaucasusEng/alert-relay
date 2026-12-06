// Package webtest is an in-memory stand-in for the admin JSON API. It lets the web UI be exercised end to end in a real browser, and
// in tests, before the real handlers are wired. It speaks the documented
// shapes, uses the real source parsers, the real render engine and the real
// setup guides, and it is not for production use.
package webtest

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"rsc.io/qr"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/httpapi/web"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
	"github.com/NoobforAl/alert-relay/internal/tags"
)

// Credentials of the fake admin.
const (
	Username  = "admin"
	Password  = "dev-password"
	CSRFToken = "csrf-test-token" // #nosec G101 -- fake value for tests
	cookie    = "ar_session"
)

// Options configures a Server.
type Options struct {
	// WhatsAppEnabled turns on the WhatsApp pages and routes.
	WhatsAppEnabled bool
	// PublicURL is the base of generated webhook URLs.
	PublicURL string
	// DeliverAfter is how long a test message stays pending (default 700ms).
	DeliverAfter time.Duration
	// UntrustedNames adds contacts whose names are HTML, to check that the UI shows names as text.
	UntrustedNames bool
}

// Server is the fake admin API plus the real web pages.
type Server struct {
	opts Options
	mu   sync.Mutex

	endpoints map[string]*endpoint
	conns     map[string]*connection
	rules     map[string][]*rule
	delivs    []*delivery
	requests  map[string]map[string]any
	wa        waState
	subs      map[chan sseEvent]struct{}
	latestQR  *sseEvent

	parsers  map[string]source.Source
	fixtures []source.Fixture
	engine   render.Engine
	started  time.Time
	destSeen map[string]time.Time
}

type endpoint struct {
	ID, Name, Source, Service, ConnectionID, Template string
	Destination                                       map[string]any
	Enabled                                           bool
	Auth                                              domain.EndpointAuth
	Secret, PrevSecret                                string
	PrevExpires                                       time.Time
	RepeatSuppress                                    int
	Created                                           time.Time
	Tags                                              map[string]string
}

type connection struct {
	ID, Provider, Name, Secret string
	Created                    time.Time
}

type rule map[string]any

type delivery struct {
	ID, EndpointID, RequestID, Provider, Source, Status, Message, Dialect string
	LastError, DeadReason, LastErrorKind                                  string
	Attempts                                                              int
	IsTest                                                                bool
	Created, Delivered                                                    time.Time
}

type waState struct {
	State, Reason, Phone, PushName string
	Paired                         bool
}

type sseEvent struct{ Name, Data string }

// New returns a fake server with a bot connection-less, empty state.
func New(opts Options) *Server {
	if opts.PublicURL == "" {
		opts.PublicURL = "http://localhost:8080"
	}
	if opts.DeliverAfter <= 0 {
		opts.DeliverAfter = 700 * time.Millisecond
	}
	gp, ap := grafana.New(), alertmanager.New()
	s := &Server{
		opts: opts, endpoints: map[string]*endpoint{}, conns: map[string]*connection{}, rules: map[string][]*rule{},
		requests: map[string]map[string]any{}, subs: map[chan sseEvent]struct{}{},
		parsers: map[string]source.Source{"grafana": gp, "alertmanager": ap},
		engine:  render.NewEngine(render.Options{}), started: time.Now(), destSeen: map[string]time.Time{},
		wa: waState{State: "disconnected"},
	}
	s.fixtures = append(s.fixtures, gp.SampleFixtures()...)
	s.fixtures = append(s.fixtures, ap.SampleFixtures()...)
	return s
}

// RequirePage implements web.Authenticator with the fake cookie.
func (s *Server) RequirePage(loginPath string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if !authed(r) {
				http.Redirect(w, r, loginPath, http.StatusSeeOther)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func authed(r *http.Request) bool {
	c, err := r.Cookie(cookie)
	return err == nil && c.Value == "ok"
}

// Handler returns the whole application: web pages, fake API and the real
// security headers (so the browser enforces the production CSP).
func (s *Server) Handler() (http.Handler, error) {
	mux := http.NewServeMux()
	if err := web.Register(mux, web.Deps{Auth: s, WhatsAppEnabled: s.opts.WhatsAppEnabled, Version: "dev"}); err != nil {
		return nil, err
	}
	s.routes(mux)
	return middleware.SecurityHeaders(false)(mux), nil
}

// ---------------------------------------------------------------- helpers

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func apiErr(w http.ResponseWriter, status int, code, msg string, fields map[string]string) {
	e := map[string]any{"code": code, "message": msg, "request_id": "fake-request"}
	if len(fields) > 0 {
		e["fields"] = fields
	}
	writeJSON(w, status, map[string]any{"error": e})
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		apiErr(w, http.StatusBadRequest, "bad_request", "malformed request body", nil)
		return false
	}
	return true
}

// guard wraps an API handler with the session and CSRF checks.
func guard(h func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !authed(r) {
			apiErr(w, http.StatusUnauthorized, "unauthenticated", "authentication required", nil)
			return
		}
		if r.Method != http.MethodGet && r.Header.Get("X-CSRF-Token") != CSRFToken {
			apiErr(w, http.StatusForbidden, "forbidden_csrf", "csrf validation failed", nil)
			return
		}
		h(w, r)
	}
}

func (s *Server) routes(mux *http.ServeMux) {
	a := "/api/v1"
	mux.HandleFunc("POST "+a+"/auth/login", s.login)
	mux.HandleFunc("POST "+a+"/auth/logout", guard(func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: cookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode}) // #nosec G124 -- fake server, plain HTTP on localhost
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET "+a+"/auth/session", guard(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]string{"username": Username, "csrf_token": CSRFToken, "expires_at": rfc(time.Now().Add(time.Hour))})
	}))
	mux.HandleFunc("GET "+a+"/meta", guard(s.meta))
	mux.HandleFunc("GET "+a+"/endpoints", guard(s.listEndpoints))
	mux.HandleFunc("POST "+a+"/endpoints", guard(s.createEndpoint))
	mux.HandleFunc("GET "+a+"/endpoints/{id}", guard(s.getEndpoint))
	mux.HandleFunc("PATCH "+a+"/endpoints/{id}", guard(s.patchEndpoint))
	mux.HandleFunc("DELETE "+a+"/endpoints/{id}", guard(s.deleteEndpoint))
	mux.HandleFunc("POST "+a+"/endpoints/{id}/secret/rotate", guard(s.rotate))
	mux.HandleFunc("POST "+a+"/endpoints/{id}/secret/finish-rotation", guard(s.finishRotation))
	mux.HandleFunc("GET "+a+"/endpoints/{id}/setup", guard(s.setup))
	mux.HandleFunc("POST "+a+"/endpoints/{id}/test", guard(s.test))
	mux.HandleFunc("GET "+a+"/endpoints/{id}/rules", guard(s.listRules))
	mux.HandleFunc("POST "+a+"/endpoints/{id}/rules", guard(s.createRule))
	mux.HandleFunc("PUT "+a+"/endpoints/{id}/rules/order", guard(s.orderRules))
	mux.HandleFunc("PUT "+a+"/endpoints/{id}/rules/{rid}", guard(s.putRule))
	mux.HandleFunc("DELETE "+a+"/endpoints/{id}/rules/{rid}", guard(s.deleteRule))
	mux.HandleFunc("GET "+a+"/connections", guard(s.listConns))
	mux.HandleFunc("POST "+a+"/connections", guard(s.createConn))
	mux.HandleFunc("DELETE "+a+"/connections/{id}", guard(s.deleteConn))
	mux.HandleFunc("PUT "+a+"/connections/{id}/secret", guard(s.replaceSecret))
	mux.HandleFunc("POST "+a+"/connections/{id}/verify", guard(s.verifyConn))
	mux.HandleFunc("GET "+a+"/destinations", guard(s.destinations))
	mux.HandleFunc("POST "+a+"/preview", guard(s.preview))
	mux.HandleFunc("POST "+a+"/templates/validate", guard(s.validateTemplate))
	mux.HandleFunc("GET "+a+"/templates/default", guard(s.defaultTemplate))
	mux.HandleFunc("GET "+a+"/samples", guard(s.samples))
	mux.HandleFunc("GET "+a+"/deliveries", guard(s.listDeliveries))
	mux.HandleFunc("GET "+a+"/deliveries/{id}", guard(s.getDelivery))
	mux.HandleFunc("POST "+a+"/deliveries/{id}/retry", guard(s.retry))
	mux.HandleFunc("POST "+a+"/deliveries/{id}/cancel", guard(s.cancel))
	mux.HandleFunc("GET "+a+"/requests/{id}", guard(s.getRequest))
	mux.HandleFunc("GET "+a+"/dashboard", guard(s.dashboard))
	mux.HandleFunc("GET "+a+"/system/status", guard(s.system))
	if s.opts.WhatsAppEnabled {
		mux.HandleFunc("GET "+a+"/whatsapp/status", guard(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, s.waStatus()) }))
		mux.HandleFunc("POST "+a+"/whatsapp/pair", guard(s.waPair))
		mux.HandleFunc("POST "+a+"/whatsapp/pair/cancel", guard(s.waCancel))
		mux.HandleFunc("GET "+a+"/whatsapp/events", guard(s.waEvents))
		mux.HandleFunc("POST "+a+"/whatsapp/logout", guard(s.waLogout))
		mux.HandleFunc("POST "+a+"/whatsapp/repair", guard(s.waPair))
		mux.HandleFunc("POST "+a+"/whatsapp/reconnect", guard(s.waReconnect))
		// Test hooks (no auth): drive the pairing without a phone.
		mux.HandleFunc("POST /__fake/wa/scan", func(w http.ResponseWriter, _ *http.Request) { s.waScan(); w.WriteHeader(204) })
		mux.HandleFunc("POST /__fake/wa/unlink", func(w http.ResponseWriter, _ *http.Request) { s.waUnlink(); w.WriteHeader(204) })
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req struct{ Username, Password string }
	if !decode(w, r, &req) {
		return
	}
	if req.Username != Username || req.Password != Password {
		apiErr(w, 401, "unauthenticated", "invalid credentials", nil)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: "ok", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode}) // #nosec G124 -- fake server, plain HTTP on localhost
	writeJSON(w, 200, map[string]string{"csrf_token": CSRFToken})
}

// withStarters adds starter_templates (per source) to every provider, as the
// real /meta does.
func withStarters(providers []map[string]any) []map[string]any {
	for _, p := range providers {
		name, _ := p["name"].(string)
		st := map[string]any{}
		for _, src := range []string{"grafana", "alertmanager", "auto"} {
			list := []map[string]string{}
			for _, x := range defaults.Starters(name, src) {
				list = append(list, map[string]string{"id": x.ID, "name": x.Name, "description": x.Description, "template": x.Template})
			}
			st[src] = list
		}
		p["starter_templates"] = st
	}
	return providers
}

func (s *Server) meta(w http.ResponseWriter, _ *http.Request) {
	providers := []map[string]any{{
		"name": "telegram", "display_name": "Telegram", "needs_connection": true,
		"fields": []map[string]any{{"key": "chat_id", "label": "Chat ID", "type": "string", "required": true}},
	}}
	if s.opts.WhatsAppEnabled {
		providers = append(providers, map[string]any{"name": "whatsapp", "display_name": "WhatsApp", "needs_connection": false,
			"fields": []map[string]any{{"key": "to", "label": "To", "type": "string", "required": true}}})
	}
	writeJSON(w, 200, map[string]any{
		"providers": withStarters(providers), "sources": []string{"grafana", "alertmanager", "auto"},
		"dialects": []string{"plain", "telegram_html", "telegram_markdownv2", "whatsapp"},
		"limits":   map[string]any{"max_template_bytes": 16384}, "build": map[string]any{"version": "dev"},
		"whatsapp_enabled": s.opts.WhatsAppEnabled,
	})
}

// ---------------------------------------------------------------- endpoints

func (s *Server) epJSON(e *endpoint) map[string]any {
	hint := e.Secret
	if len(hint) > 4 {
		hint = hint[len(hint)-4:]
	}
	m := map[string]any{
		"id": e.ID, "name": e.Name, "source": e.Source, "service": e.Service,
		"url": s.opts.PublicURL + "/webhook/" + e.Service + "/" + e.ID, "connection_id": e.ConnectionID,
		"destination": e.Destination, "template": e.Template, "enabled": e.Enabled,
		"auth": e.Auth, "secret_hint": hint, "previous_secret_expires_at": nil,
		"repeat_suppress_seconds": e.RepeatSuppress, "timezone": "", "tags": tagsOrEmpty(e.Tags),
		"created_at": rfc(e.Created), "updated_at": rfc(e.Created),
	}
	if !e.PrevExpires.IsZero() && e.PrevExpires.After(time.Now()) {
		m["previous_secret_expires_at"] = rfc(e.PrevExpires)
	}
	return m
}

func tagsOrEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func (s *Server) listEndpoints(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]map[string]any, 0)
	for _, e := range s.sortedEndpoints() {
		m := s.epJSON(e)
		m["stats"] = s.statsFor(e)
		items = append(items, m)
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": ""})
}

func (s *Server) sortedEndpoints() []*endpoint {
	out := make([]*endpoint, 0, len(s.endpoints))
	for _, e := range s.endpoints {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

type epBody struct {
	Name         *string        `json:"name"`
	Source       *string        `json:"source"`
	Service      *string        `json:"service"`
	ConnectionID *string        `json:"connection_id"`
	Destination  map[string]any `json:"destination"`
	Template     *string        `json:"template"`
	Enabled      *bool          `json:"enabled"`
	Auth         *struct {
		Mode       string `json:"mode"`
		Username   string `json:"username"`
		HeaderName string `json:"header_name"`
	} `json:"auth"`
	RepeatSuppress *int               `json:"repeat_suppress_seconds"`
	Timezone       *string            `json:"timezone"`
	Tags           *map[string]string `json:"tags"`
}

func (s *Server) validate(b epBody, create bool) map[string]string {
	f := map[string]string{}
	if create && (b.Name == nil || strings.TrimSpace(*b.Name) == "") {
		f["name"] = "is required"
	} else if b.Name != nil && len(*b.Name) > 100 {
		f["name"] = "must be 1 to 100 characters"
	}
	svc := ""
	if b.Service != nil {
		svc = *b.Service
	}
	if create && (svc != "telegram" && (svc != "whatsapp" || !s.opts.WhatsAppEnabled)) {
		f["service"] = "provider disabled"
	}
	if b.Destination != nil {
		switch svc {
		case "telegram":
			if v, _ := b.Destination["chat_id"].(string); v == "" {
				f["destination.chat_id"] = "is required"
			} else if !chatIDRE.MatchString(v) {
				f["destination.chat_id"] = "must be a numeric chat id or an @username"
			}
		case "whatsapp":
			if v, _ := b.Destination["to"].(string); v == "" {
				f["destination.to"] = "is required"
			}
		}
	}
	if svc == "telegram" && create && (b.ConnectionID == nil || *b.ConnectionID == "") {
		f["connection_id"] = "is required"
	} else if b.ConnectionID != nil && *b.ConnectionID != "" && s.conns[*b.ConnectionID] == nil {
		f["connection_id"] = "unknown connection"
	}
	if b.Template != nil && *b.Template != "" {
		if _, err := s.engine.Validate(*b.Template); err != nil {
			f["template"] = templateMessage(err)
		}
	}
	if b.Tags != nil {
		_, problems := tags.Validate(*b.Tags)
		for name, msg := range problems {
			if name == "" {
				f["tags"] = msg
			} else {
				f["tags."+name] = msg
			}
		}
	}
	return f
}

var chatIDRE = regexp.MustCompile(`^(-?[0-9]{1,18}|@[A-Za-z][A-Za-z0-9_]{4,31})$`)

func templateMessage(err error) string {
	if te, ok := errors.AsType[*render.TemplateError](err); ok {
		if te.Line > 0 {
			return fmt.Sprintf("line %d: %s", te.Line, te.Detail)
		}
		return te.Detail
	}
	return err.Error()
}

func (s *Server) createEndpoint(w http.ResponseWriter, r *http.Request) {
	var b epBody
	if !decode(w, r, &b) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.validate(b, true); len(f) > 0 {
		code := "validation_failed"
		if _, ok := f["template"]; ok && len(f) == 1 {
			code = "template_error"
		}
		apiErr(w, 422, code, "one or more fields are invalid", f)
		return
	}
	for _, e := range s.endpoints {
		if strings.EqualFold(e.Name, *b.Name) {
			apiErr(w, 409, "conflict", "an endpoint with this name already exists", nil)
			return
		}
	}
	e := &endpoint{ID: newID(), Name: strings.TrimSpace(*b.Name), Source: deref(b.Source, "auto"), Service: *b.Service,
		ConnectionID: deref(b.ConnectionID, ""), Destination: b.Destination, Template: deref(b.Template, ""), Enabled: true,
		Secret: newSecret(), Created: time.Now()}
	e.Auth = domain.EndpointAuth{Mode: domain.AuthBearer}
	if b.Auth != nil {
		e.Auth = domain.EndpointAuth{Mode: domain.AuthMode(b.Auth.Mode), Username: b.Auth.Username, HeaderName: b.Auth.HeaderName}
	}
	if b.RepeatSuppress != nil {
		e.RepeatSuppress = *b.RepeatSuppress
	}
	if b.Tags != nil {
		e.Tags, _ = tags.Validate(*b.Tags)
	}
	s.endpoints[e.ID] = e
	writeJSON(w, 201, map[string]any{"endpoint": s.epJSON(e), "secret": e.Secret})
}

func deref[T any](p *T, d T) T {
	if p == nil {
		return d
	}
	return *p
}

func (s *Server) lookup(w http.ResponseWriter, r *http.Request) *endpoint {
	e := s.endpoints[r.PathValue("id")]
	if e == nil {
		apiErr(w, 404, "not_found", "not found", nil)
	}
	return e
}

func (s *Server) getEndpoint(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.lookup(w, r); e != nil {
		m := s.epJSON(e)
		m["stats"] = s.statsFor(e)
		writeJSON(w, 200, m)
	}
}

// statsFor mirrors the real API: counts of the last 24 hours, the newest request
// time (null when none) and the status of the newest delivery of that window.
func (s *Server) statsFor(e *endpoint) map[string]any {
	st := map[string]any{"last_request_at": nil, "delivered_24h": 0, "dead_24h": 0, "pending": 0, "last_delivery_status": ""}
	var newest time.Time
	var newestReq time.Time
	for _, d := range s.delivs {
		if d.EndpointID != e.ID {
			continue
		}
		if d.Status == "pending" {
			st["pending"] = st["pending"].(int) + 1
		}
		if time.Since(d.Created) > 24*time.Hour {
			continue
		}
		switch d.Status {
		case "delivered":
			st["delivered_24h"] = st["delivered_24h"].(int) + 1
		case "dead":
			st["dead_24h"] = st["dead_24h"].(int) + 1
		}
		if d.Created.After(newest) {
			newest = d.Created
			st["last_delivery_status"] = d.Status
		}
		if d.Created.After(newestReq) {
			newestReq = d.Created
		}
	}
	if !newestReq.IsZero() {
		st["last_request_at"] = rfc(newestReq)
	}
	return st
}

func (s *Server) patchEndpoint(w http.ResponseWriter, r *http.Request) {
	var b epBody
	if !decode(w, r, &b) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.lookup(w, r)
	if e == nil {
		return
	}
	svc := e.Service
	b.Service = &svc
	if f := s.validate(b, false); len(f) > 0 {
		code := "validation_failed"
		if _, ok := f["template"]; ok && len(f) == 1 {
			code = "template_error"
		}
		apiErr(w, 422, code, "one or more fields are invalid", f)
		return
	}
	if b.Name != nil {
		e.Name = strings.TrimSpace(*b.Name)
	}
	if b.Source != nil {
		e.Source = *b.Source
	}
	if b.ConnectionID != nil {
		e.ConnectionID = *b.ConnectionID
	}
	if b.Destination != nil {
		e.Destination = b.Destination
	}
	if b.Template != nil {
		e.Template = *b.Template
	}
	if b.Enabled != nil {
		e.Enabled = *b.Enabled
	}
	if b.RepeatSuppress != nil {
		e.RepeatSuppress = *b.RepeatSuppress
	}
	if b.Tags != nil {
		e.Tags, _ = tags.Validate(*b.Tags)
	}
	m := s.epJSON(e)
	m["warnings"] = s.templateWarnings(e.Template, e)
	writeJSON(w, 200, m)
}

func (s *Server) deleteEndpoint(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.lookup(w, r); e != nil {
		delete(s.endpoints, e.ID)
		w.WriteHeader(204)
	}
}

func (s *Server) rotate(w http.ResponseWriter, r *http.Request) {
	var b struct {
		GraceSeconds int `json:"grace_seconds"`
	}
	if !decode(w, r, &b) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.lookup(w, r)
	if e == nil {
		return
	}
	e.PrevSecret, e.Secret = e.Secret, newSecret()
	e.PrevExpires = time.Now().Add(time.Duration(b.GraceSeconds) * time.Second)
	writeJSON(w, 200, map[string]any{"secret": e.Secret, "previous_expires_at": rfc(e.PrevExpires)})
}

func (s *Server) finishRotation(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.lookup(w, r); e != nil {
		e.PrevSecret, e.PrevExpires = "", time.Time{}
		w.WriteHeader(204)
	}
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.lookup(w, r)
	if e == nil {
		return
	}
	url := s.opts.PublicURL + "/webhook/" + e.Service + "/" + e.ID
	srcs := []string{e.Source}
	if e.Source == "auto" {
		srcs = []string{"grafana", "alertmanager"}
	}
	var guides []map[string]any
	for _, k := range srcs {
		g, ok := s.parsers[k].(source.Guided)
		if !ok {
			continue
		}
		gd := g.SetupGuide(url, e.Auth)
		var sn []map[string]string
		for _, x := range gd.Snippets {
			sn = append(sn, map[string]string{"title": x.Title, "language": x.Language, "content": x.Content})
		}
		guides = append(guides, map[string]any{"source": k, "title": gd.Title, "steps": gd.Steps, "snippets": sn})
	}
	notes := []string{}
	for _, g := range guides {
		if g["source"] == "alertmanager" {
			notes = append(notes, "With Alertmanager a 4xx response (wrong secret) drops that notification; only 5xx is retried.")
			break
		}
	}
	notes = append(notes, "Set server.public_url so this URL is correct behind a proxy.")
	writeJSON(w, 200, map[string]any{"url": url, "method": "POST", "auth": e.Auth, "secret_placeholder": "<SECRET>",
		"notes": notes, "guides": guides})
}

// ---------------------------------------------------------------- rendering

func (s *Server) fixture(name string) (source.Fixture, bool) {
	for _, f := range s.fixtures {
		if f.Name == name {
			return f, true
		}
	}
	return source.Fixture{}, false
}

func dialectFor(service string, dest map[string]any) (domain.Dialect, int) {
	if service == "whatsapp" {
		return domain.DialectWhatsApp, 4096
	}
	switch dest["parse_mode"] {
	case "MarkdownV2":
		return domain.DialectTelegramMDV2, 4000
	case "none":
		return domain.DialectPlain, 4000
	}
	return domain.DialectTelegramHTML, 4000
}

func (s *Server) parse(srcName string, body []byte, h http.Header) (domain.AlertGroup, string, error) {
	names := []string{srcName}
	if srcName == "auto" || srcName == "" {
		names = []string{"grafana", "alertmanager"}
	}
	var last error
	for _, n := range names {
		p := s.parsers[n]
		if p == nil {
			continue
		}
		g, err := p.Parse(body, h)
		if err == nil {
			return g, n, nil
		}
		last = err
	}
	return domain.AlertGroup{}, "", last
}

func (s *Server) renderFor(ctx context.Context, e *endpoint, service string, dest map[string]any, tmpl string, g domain.AlertGroup, name string) (render.Result, error) {
	d, max := dialectFor(service, dest)
	if tmpl == "" {
		tmpl = defaults.GetDialect(service, string(g.Source), string(d))
	}
	return s.engine.RenderOrFallback(ctx, render.Request{Template: tmpl, Group: g, Endpoint: render.EndpointInfo{ID: e.idOr("preview"), Name: name}, Dialect: d, MaxLen: max})
}

func (e *endpoint) idOr(d string) string {
	if e == nil || e.ID == "" {
		return d
	}
	return e.ID
}

func (s *Server) preview(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Service     string         `json:"service"`
		Destination map[string]any `json:"destination"`
		Source      string         `json:"source"`
		Template    *string        `json:"template"`
		Sample      string         `json:"sample"`
		RequestID   string         `json:"request_id"`
		EndpointID  string         `json:"endpoint_id"`
		Payload     json.RawMessage
	}
	if !decode(w, r, &b) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.endpoints[b.EndpointID]
	if e == nil {
		e = &endpoint{Name: "Preview"}
	}
	if b.Service == "" {
		b.Service = e.Service
	}
	var body []byte
	var hdr http.Header
	switch {
	case b.Sample != "":
		f, ok := s.fixture(b.Sample)
		if !ok {
			apiErr(w, 422, "validation_failed", "unknown sample", map[string]string{"sample": "is not a known example"})
			return
		}
		body, hdr = f.Body, f.Header
	case b.RequestID != "":
		rq := s.requests[b.RequestID]
		if rq == nil {
			apiErr(w, 422, "validation_failed", "request not found", map[string]string{"request_id": "was not found"})
			return
		}
		body = []byte(fmt.Sprint(rq["payload"]))
	default:
		body = b.Payload
	}
	g, detected, err := s.parse(b.Source, body, hdr)
	if err != nil {
		apiErr(w, 422, "unrecognized_payload", "the payload matches no known source", nil)
		return
	}
	tmpl, origin := "", "provider_default"
	if b.Template != nil {
		if _, verr := s.engine.Validate(*b.Template); verr != nil {
			apiErr(w, 422, "template_error", "the template has an error", map[string]string{"template": templateMessage(verr)})
			return
		}
		tmpl, origin = *b.Template, "request"
	}
	g.Tags = e.Tags
	res, err := s.renderFor(r.Context(), e, b.Service, b.Destination, tmpl, g, e.Name)
	if err != nil {
		apiErr(w, 422, "template_error", "render failed", map[string]string{"template": templateMessage(err)})
		return
	}
	_, max := dialectFor(b.Service, b.Destination)
	warns := []map[string]any{}
	if tmpl != "" {
		warns = s.templateWarnings(tmpl, e)
	}
	writeJSON(w, 200, map[string]any{
		"detected": map[string]any{"source": detected, "outcome": "explicit", "score": 0, "format": g.Format}, "template_origin": origin,
		"messages": []map[string]any{{
			"rule_name": "default", "action": "deliver", "dialect": string(res.Dialect), "text": res.Text, "visible_len": res.VisibleLen,
			"max_len": max, "shown": res.Shown, "hidden": res.Hidden, "truncated": res.Truncated, "fallback": res.Fallback,
			"warnings": warns, "duration_ms": res.Duration.Milliseconds(),
		}},
	})
}

func (s *Server) defaultTemplate(w http.ResponseWriter, r *http.Request) {
	svc, src := r.URL.Query().Get("service"), r.URL.Query().Get("source")
	if svc == "" || src == "" {
		apiErr(w, 400, "bad_request", "service and source are required", nil)
		return
	}
	writeJSON(w, 200, map[string]string{"template": defaults.Get(svc, src)})
}

func (s *Server) samples(w http.ResponseWriter, _ *http.Request) {
	items := make([]map[string]string, 0, len(s.fixtures))
	for _, f := range s.fixtures {
		items = append(items, map[string]string{"name": f.Name, "description": f.Description, "source": strings.SplitN(f.Name, "/", 2)[0]})
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

// ---------------------------------------------------------------- test send + deliveries

func (s *Server) test(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Sample string `json:"sample"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	s.mu.Lock()
	e := s.lookup(w, r)
	if e == nil {
		s.mu.Unlock()
		return
	}
	src := e.Source
	if src == "auto" {
		src = "alertmanager"
	}
	name := b.Sample
	if name == "" {
		name = map[string]string{"grafana": "grafana/firing", "alertmanager": "alertmanager/v4_firing"}[src]
	}
	f, _ := s.fixture(name)
	g, detected, err := s.parse(strings.SplitN(name, "/", 2)[0], f.Body, f.Header)
	if err != nil {
		s.mu.Unlock()
		apiErr(w, 500, "internal", "sample failed", nil)
		return
	}
	g.Tags = e.Tags
	res, _ := s.renderFor(r.Context(), e, e.Service, e.Destination, e.Template, g, e.Name)
	d := &delivery{ID: newID(), EndpointID: e.ID, RequestID: newID(), Provider: e.Service, Source: detected, Status: "pending", Message: res.Text,
		Dialect: string(res.Dialect), IsTest: true, Created: time.Now()}
	s.delivs = append(s.delivs, d)
	s.requests[d.RequestID] = map[string]any{"id": d.RequestID, "endpoint_id": e.ID, "source_detected": detected, "outcome": "accepted", "alert_count": len(g.Alerts),
		"created_at": rfc(d.Created), "payload": string(f.Body), "tags": tagsOrEmpty(e.Tags)}
	dest := e.Destination
	svc := e.Service
	s.mu.Unlock()
	go s.finish(d, svc, dest)
	writeJSON(w, 202, map[string]any{"request_id": d.RequestID, "delivery_ids": []string{d.ID}})
}

// finish simulates the queue worker: a chat id of "0" fails like a blocked bot,
// WhatsApp waits while it is not connected, everything else is delivered.
func (s *Server) finish(d *delivery, svc string, dest map[string]any) {
	time.Sleep(s.opts.DeliverAfter)
	s.mu.Lock()
	defer s.mu.Unlock()
	d.Attempts = 1
	switch {
	case svc == "telegram" && dest["chat_id"] == "0":
		d.Status, d.DeadReason, d.LastErrorKind = "dead", "permanent", "permanent"
		d.LastError = "telegram: 403 Forbidden: bot was blocked by the user"
	case svc == "whatsapp" && s.wa.State != "connected":
		d.LastErrorKind, d.LastError = "not_connected", "whatsapp: not connected"
		go func() { // wait for a connection, then deliver
			for range 600 {
				time.Sleep(200 * time.Millisecond)
				s.mu.Lock()
				if s.wa.State == "connected" {
					d.Status, d.Delivered = "delivered", time.Now()
					s.mu.Unlock()
					return
				}
				s.mu.Unlock()
			}
		}()
	default:
		d.Status, d.Delivered = "delivered", time.Now()
	}
}

func (s *Server) delivJSON(d *delivery, full bool) map[string]any {
	prev := d.Message
	if len(prev) > 200 {
		prev = prev[:200]
	}
	m := map[string]any{
		"id": d.ID, "endpoint_id": d.EndpointID, "request_id": d.RequestID, "rule_name": "default", "provider": d.Provider, "source": d.Source,
		"status": d.Status, "attempts": d.Attempts, "max_attempts": 8, "alert_count": 1, "message_preview": prev, "last_error": d.LastError,
		"last_error_kind": d.LastErrorKind, "dead_reason": d.DeadReason, "provider_message_id": "", "is_test": d.IsTest,
		"created_at": rfc(d.Created), "updated_at": rfc(d.Created), "delivered_at": rfc(d.Delivered),
	}
	if full {
		m["message"] = d.Message
		m["tags"] = map[string]string{}
		if rq := s.requests[d.RequestID]; rq != nil {
			if t, ok := rq["tags"]; ok {
				m["tags"] = t
			}
		}
		m["destination"] = map[string]any{}
		m["attempts_log"] = []map[string]any{{"attempt_no": 1, "started_at": rfc(d.Created), "duration_ms": 212, "outcome": map[bool]string{true: "ok", false: "permanent"}[d.Status == "delivered"],
			"error": d.LastError, "http_status": 0}}
	}
	return m
}

// listDeliveries filters, orders (newest first by created time, then id) and pages the way the real API does:
// limit defaults to 50 (at most 200), cursor is base64("unix_nanos|id") of the last row of the previous page,
// and total counts every match, ignoring limit and cursor.
func (s *Server) listDeliveries(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	st := map[string]bool{}
	for x := range strings.SplitSeq(q.Get("status"), ",") {
		if x != "" {
			st[x] = true
		}
	}
	ep := q.Get("endpoint_id")
	limit := 50
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			apiErr(w, 422, "validation_failed", "one or more fields are invalid", map[string]string{"limit": "must be a positive number"})
			return
		}
		limit = min(n, 200)
	}
	var curTS int64
	curID, hasCur := "", false
	if c := q.Get("cursor"); c != "" {
		raw, err := base64.RawURLEncoding.DecodeString(c)
		ts, id, ok := strings.Cut(string(raw), "|")
		n, perr := strconv.ParseInt(ts, 10, 64)
		if err != nil || !ok || perr != nil {
			apiErr(w, 422, "validation_failed", "one or more fields are invalid", map[string]string{"cursor": "is not valid"})
			return
		}
		curTS, curID, hasCur = n, id, true
	}
	match := make([]*delivery, 0, len(s.delivs))
	for _, d := range s.delivs {
		if (len(st) > 0 && !st[d.Status]) || (ep != "" && d.EndpointID != ep) {
			continue
		}
		match = append(match, d)
	}
	sort.SliceStable(match, func(i, j int) bool {
		if !match[i].Created.Equal(match[j].Created) {
			return match[i].Created.After(match[j].Created)
		}
		return match[i].ID > match[j].ID
	})
	items := make([]map[string]any, 0, limit)
	next := ""
	for i, d := range match {
		if hasCur {
			ts := d.Created.UnixNano()
			if ts > curTS || (ts == curTS && d.ID >= curID) {
				continue
			}
		}
		if len(items) == limit {
			last := match[i-1]
			next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(last.Created.UnixNano(), 10) + "|" + last.ID))
			break
		}
		items = append(items, s.delivJSON(d, false))
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": next, "total": len(match)})
}

func (s *Server) delivByID(w http.ResponseWriter, r *http.Request) *delivery {
	for _, d := range s.delivs {
		if d.ID == r.PathValue("id") {
			return d
		}
	}
	apiErr(w, 404, "not_found", "not found", nil)
	return nil
}

func (s *Server) getDelivery(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.delivByID(w, r); d != nil {
		writeJSON(w, 200, s.delivJSON(d, true))
	}
}

func (s *Server) retry(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	d := s.delivByID(w, r)
	if d == nil {
		s.mu.Unlock()
		return
	}
	d.Status, d.LastError, d.DeadReason = "pending", "", ""
	if e := s.endpoints[d.EndpointID]; e != nil {
		e.Destination = map[string]any{"chat_id": e.Destination["chat_id"]}
	}
	s.mu.Unlock()
	go func() {
		time.Sleep(s.opts.DeliverAfter)
		s.mu.Lock()
		d.Status, d.Delivered = "delivered", time.Now()
		s.mu.Unlock()
	}()
	writeJSON(w, 202, map[string]string{"status": "pending"})
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.delivByID(w, r); d != nil {
		d.Status = "cancelled"
		writeJSON(w, 200, map[string]string{"status": "cancelled"})
	}
}

func (s *Server) getRequest(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rq := s.requests[r.PathValue("id")]; rq != nil {
		writeJSON(w, 200, rq)
		return
	}
	apiErr(w, 404, "not_found", "not found", nil)
}

func (s *Server) system(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pend, leased, dead := 0, 0, 0
	var oldest time.Time
	for _, d := range s.delivs {
		switch d.Status {
		case "pending":
			pend++
			if oldest.IsZero() || d.Created.Before(oldest) {
				oldest = d.Created
			}
		case "leased":
			leased++
		case "dead":
			dead++
		}
	}
	age := 0
	if !oldest.IsZero() {
		age = int(time.Since(oldest).Seconds())
	}
	providers := []map[string]any{{"name": "telegram", "state": "ok", "detail": "", "since": nil, "info": map[string]string{}}}
	if s.opts.WhatsAppEnabled {
		wa := s.waStatusLocked()
		wa["name"] = "whatsapp"
		providers = append(providers, wa)
	}
	writeJSON(w, 200, map[string]any{
		"version": "dev", "commit": "fake", "go_version": "go", "time": rfc(time.Now()), "uptime_seconds": int(time.Since(s.started).Seconds()),
		"queue":     map[string]any{"depth": pend + leased, "pending": pend, "leased": leased, "dead": dead, "oldest_pending_age_seconds": age, "workers_healthy": true},
		"providers": providers,
		"database":  map[string]any{"driver": "sqlite", "ok": true},
	})
}

// dashboard answers GET /dashboard like the real service: counts for a window, test messages left out.
func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	win := r.URL.Query().Get("window")
	if win == "" {
		win = "24h"
	}
	span, ok := map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}[win]
	if !ok {
		apiErr(w, 422, "validation_failed", "one or more fields are invalid", map[string]string{"window": "must be 24h, 7d or 30d"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	since := now.Add(-span)
	var msg struct{ total, delivered, waiting, failed, skipped int }
	for _, d := range s.delivs {
		if d.IsTest || d.Created.Before(since) {
			continue
		}
		msg.total++
		switch d.Status {
		case "delivered":
			msg.delivered++
		case "pending", "leased":
			msg.waiting++
		case "dead":
			msg.failed++
		default:
			msg.skipped++
		}
	}
	var req struct{ total, accepted, ignored, rejected, alerts int }
	for _, rq := range s.requests {
		at, err := time.Parse(time.RFC3339, fmt.Sprint(rq["created_at"]))
		if err != nil || at.Before(since) {
			continue
		}
		req.total++
		switch fmt.Sprint(rq["outcome"]) {
		case "accepted":
			req.accepted++
		case "duplicate", "suppressed", "muted":
			req.ignored++
		default:
			req.rejected++
		}
		if n, ok := rq["alert_count"].(int); ok {
			req.alerts += n
		}
	}
	enabled := 0
	for _, e := range s.endpoints {
		if e.Enabled {
			enabled++
		}
	}
	writeJSON(w, 200, map[string]any{
		"window": win, "since": rfc(since), "generated_at": rfc(now),
		"messages":  map[string]any{"total": msg.total, "delivered": msg.delivered, "waiting": msg.waiting, "failed": msg.failed, "skipped": msg.skipped},
		"requests":  map[string]any{"total": req.total, "accepted": req.accepted, "ignored": req.ignored, "rejected": req.rejected},
		"endpoints": map[string]any{"total": len(s.endpoints), "enabled": enabled},
		"alerts":    map[string]any{"received": req.alerts},
	})
}

// SeedBulk adds n more messages for the first seeded endpoint, spread over about a month with a mix of statuses
// and a few test messages, so that paging and the dashboard windows have something to show. Call after Seed.
func (s *Server) SeedBulk(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var eps []*endpoint
	for _, e := range s.endpoints {
		eps = append(eps, e)
	}
	if len(eps) == 0 {
		return
	}
	sort.Slice(eps, func(i, j int) bool { return eps[i].Name < eps[j].Name })
	statuses := []string{"delivered", "delivered", "delivered", "delivered", "dead", "pending", "muted", "delivered"}
	for i := range n {
		e := eps[i%len(eps)]
		age := time.Duration(i+1) * 47 * time.Minute // 47 minutes apart: today, yesterday and older
		d := &delivery{ID: newID(), EndpointID: e.ID, Provider: e.Service, Source: e.Source, Status: statuses[i%len(statuses)],
			Message: fmt.Sprintf("<b>[FIRING] Disk almost full on web-%02d</b>\nUsed 91%% of /var", i+1), Dialect: "telegram_html",
			Created: time.Now().Add(-age), Attempts: 1, IsTest: i%17 == 5}
		switch d.Status {
		case "delivered":
			d.Delivered = d.Created
		case "dead":
			d.LastError, d.DeadReason, d.LastErrorKind = "telegram: 403 Forbidden: bot was blocked by the user", "permanent", "permanent"
		}
		s.delivs = append(s.delivs, d)
	}
}

// Seed adds a demo bot, endpoint and a few deliveries (for screenshots).
func (s *Server) Seed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &connection{ID: newID(), Provider: "telegram", Name: "Ops bot", Secret: "123456789:AAH-fake_bot_token_for_tests_0123456789", Created: time.Now()}
	s.conns[c.ID] = c
	e := &endpoint{ID: newID(), Name: "Production alerts", Source: "alertmanager", Service: "telegram", ConnectionID: c.ID,
		Destination: map[string]any{"chat_id": "-1001234567890", "parse_mode": "HTML"}, Enabled: true, Auth: domain.EndpointAuth{Mode: domain.AuthBearer},
		Secret: newSecret(), Created: time.Now().Add(-48 * time.Hour)}
	s.endpoints[e.ID] = e
	e2 := &endpoint{ID: newID(), Name: "Grafana on-call", Source: "grafana", Service: "telegram", ConnectionID: c.ID,
		Destination: map[string]any{"chat_id": "0"}, Enabled: true, Auth: domain.EndpointAuth{Mode: domain.AuthBearer},
		Secret: newSecret(), Created: time.Now().Add(-24 * time.Hour)}
	s.endpoints[e2.ID] = e2
	f, _ := s.fixture("alertmanager/v4_firing")
	g, _, _ := s.parse("alertmanager", f.Body, f.Header)
	res, _ := s.renderFor(context.Background(), e, "telegram", e.Destination, "", g, e.Name)
	e.Tags = map[string]string{"env": "prod", "team": "db"}
	reqID := newID()
	s.requests[reqID] = map[string]any{"id": reqID, "endpoint_id": e.ID, "source_detected": "alertmanager", "outcome": "accepted", "alert_count": len(g.Alerts),
		"created_at": rfc(time.Now().Add(-9 * time.Minute)), "payload": string(f.Body), "tags": e.Tags}
	s.delivs = append(s.delivs, &delivery{ID: newID(), EndpointID: e.ID, RequestID: reqID, Provider: "telegram", Source: "alertmanager", Status: "delivered", Message: res.Text, Dialect: string(res.Dialect), Created: time.Now().Add(-9 * time.Minute), Delivered: time.Now().Add(-9 * time.Minute), Attempts: 1})
	s.delivs = append(s.delivs, &delivery{ID: newID(), EndpointID: e2.ID, Provider: "telegram", Source: "grafana", Status: "dead", Message: res.Text, Dialect: string(res.Dialect), Created: time.Now().Add(-3 * time.Hour),
		LastError: "telegram: 403 Forbidden: bot was blocked by the user", DeadReason: "permanent", LastErrorKind: "permanent", Attempts: 1})
}

// ---------------------------------------------------------------- connections

func (s *Server) listConns(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]map[string]any, 0)
	ids := make([]string, 0, len(s.conns))
	for id := range s.conns {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		items = append(items, connJSON(s.conns[id]))
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": ""})
}

func connJSON(c *connection) map[string]any {
	hint := c.Secret
	if len(hint) > 4 {
		hint = hint[len(hint)-4:]
	}
	return map[string]any{"id": c.ID, "provider": c.Provider, "name": c.Name, "secret_hint": hint, "config": map[string]any{}, "created_at": rfc(c.Created)}
}

func (s *Server) createConn(w http.ResponseWriter, r *http.Request) {
	var b struct{ Provider, Name, Secret string }
	if !decode(w, r, &b) {
		return
	}
	f := map[string]string{}
	if strings.TrimSpace(b.Name) == "" {
		f["name"] = "is required"
	}
	if !strings.Contains(b.Secret, ":") || len(b.Secret) < 20 {
		f["secret"] = "does not look like a valid telegram credential"
	}
	if len(f) > 0 {
		apiErr(w, 422, "validation_failed", "one or more fields are invalid", f)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &connection{ID: newID(), Provider: b.Provider, Name: strings.TrimSpace(b.Name), Secret: b.Secret, Created: time.Now()}
	s.conns[c.ID] = c
	writeJSON(w, 201, map[string]any{"connection": connJSON(c)})
}

func (s *Server) deleteConn(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	for _, e := range s.endpoints {
		if e.ConnectionID == id {
			apiErr(w, 409, "conflict", "connection is still referenced by an endpoint", nil)
			return
		}
	}
	delete(s.conns, id)
	w.WriteHeader(204)
}

func (s *Server) replaceSecret(w http.ResponseWriter, r *http.Request) {
	var b struct{ Secret string }
	if !decode(w, r, &b) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.conns[r.PathValue("id")]; c != nil {
		c.Secret = b.Secret
		writeJSON(w, 200, connJSON(c))
		return
	}
	apiErr(w, 404, "not_found", "not found", nil)
}

func (s *Server) verifyConn(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.conns[r.PathValue("id")]
	if c == nil {
		apiErr(w, 404, "not_found", "not found", nil)
		return
	}
	if strings.Contains(c.Secret, "fake") {
		writeJSON(w, 200, map[string]any{"ok": true, "info": "@ops_relay_bot"})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": false, "message": "unauthorized"})
}

// ---------------------------------------------------------------- rules

func (s *Server) ruleList(id string) []*rule {
	rs := s.rules[id]
	sort.SliceStable(rs, func(i, j int) bool { return toInt((*rs[i])["position"]) < toInt((*rs[j])["position"]) })
	return rs
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.lookup(w, r); e != nil {
		items := make([]*rule, 0)
		items = append(items, s.ruleList(e.ID)...)
		writeJSON(w, 200, map[string]any{"items": items, "next_cursor": ""})
	}
}

func (s *Server) createRule(w http.ResponseWriter, r *http.Request) {
	var b rule
	if !decode(w, r, &b) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.lookup(w, r)
	if e == nil {
		return
	}
	if n, _ := b["name"].(string); strings.TrimSpace(n) == "" {
		apiErr(w, 422, "validation_failed", "invalid", map[string]string{"name": "is required"})
		return
	}
	b["id"], b["position"] = newID(), len(s.rules[e.ID])
	s.rules[e.ID] = append(s.rules[e.ID], &b)
	out := map[string]any(b)
	out["warnings"] = s.ruleWarnings(b, e)
	writeJSON(w, 201, out)
}

func (s *Server) putRule(w http.ResponseWriter, r *http.Request) {
	var b rule
	if !decode(w, r, &b) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.lookup(w, r)
	if e == nil {
		return
	}
	for i, x := range s.rules[e.ID] {
		if (*x)["id"] == r.PathValue("rid") {
			b["id"], b["position"] = (*x)["id"], (*x)["position"]
			s.rules[e.ID][i] = &b
			out := map[string]any(b)
			out["warnings"] = s.ruleWarnings(b, e)
			writeJSON(w, 200, out)
			return
		}
	}
	apiErr(w, 404, "not_found", "not found", nil)
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.lookup(w, r)
	if e == nil {
		return
	}
	rs := s.rules[e.ID]
	for i, x := range rs {
		if (*x)["id"] == r.PathValue("rid") {
			s.rules[e.ID] = append(rs[:i], rs[i+1:]...)
			w.WriteHeader(204)
			return
		}
	}
	apiErr(w, 404, "not_found", "not found", nil)
}

func (s *Server) orderRules(w http.ResponseWriter, r *http.Request) {
	var b struct {
		RuleIDs []string `json:"rule_ids"`
	}
	if !decode(w, r, &b) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.lookup(w, r)
	if e == nil {
		return
	}
	if len(b.RuleIDs) != len(s.rules[e.ID]) {
		apiErr(w, 422, "validation_failed", "list every rule once", map[string]string{"rule_ids": "must list every rule exactly once"})
		return
	}
	for pos, id := range b.RuleIDs {
		for _, x := range s.rules[e.ID] {
			if (*x)["id"] == id {
				(*x)["position"] = pos
			}
		}
	}
	w.WriteHeader(204)
}

// ---------------------------------------------------------------- whatsapp

func (s *Server) waStatus() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waStatusLocked()
}

func (s *Server) waStatusLocked() map[string]any {
	info := map[string]string{"paired": fmt.Sprint(s.wa.Paired)}
	if s.wa.Reason != "" {
		info["reason"] = s.wa.Reason
	}
	if s.wa.Phone != "" {
		info["phone"], info["push_name"] = s.wa.Phone, s.wa.PushName
	}
	return map[string]any{"state": s.wa.State, "detail": "", "since": rfc(time.Now()), "info": info}
}

func (s *Server) publishLocked(ev sseEvent) {
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (s *Server) waPair(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wa.State == "pairing" {
		writeJSON(w, 202, map[string]string{"state": "pairing"})
		return
	}
	s.wa.State, s.wa.Paired, s.wa.Phone = "pairing", false, ""
	s.latestQR = nil
	go s.qrLoop()
	writeJSON(w, 202, map[string]string{"state": "pairing"})
}

func (s *Server) qrLoop() {
	for i := 0; ; i++ {
		s.mu.Lock()
		if s.wa.State != "pairing" {
			s.mu.Unlock()
			return
		}
		code, err := qr.Encode(fmt.Sprintf("2@fake-pairing-code-%d-%s", i, newID()), qr.L)
		if err == nil {
			data, _ := json.Marshal(map[string]any{"png": "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG()), "expires_in": 20})
			ev := sseEvent{"qr", string(data)}
			s.latestQR = &ev
			s.publishLocked(ev)
		}
		s.mu.Unlock()
		time.Sleep(20 * time.Second)
	}
}

func (s *Server) waScan() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wa.State != "pairing" {
		return
	}
	s.wa = waState{State: "connected", Paired: true, Phone: "4915112345678", PushName: "Ops phone"}
	s.latestQR = nil
	s.publishLocked(sseEvent{"success", "{}"})
}

func (s *Server) waUnlink() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wa = waState{State: "logged_out", Reason: "unlinked_from_phone"}
}

func (s *Server) waCancel(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wa.State == "pairing" {
		s.wa.State = "disconnected"
		s.latestQR = nil
		s.publishLocked(sseEvent{"timeout", "{}"})
	}
	w.WriteHeader(204)
}

func (s *Server) waLogout(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wa = waState{State: "logged_out", Reason: "user_logout"}
	w.WriteHeader(204)
}

func (s *Server) waReconnect(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wa.State, s.wa.Reason = "connected", ""
	w.WriteHeader(204)
}

func (s *Server) waEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		apiErr(w, 500, "internal", "no streaming", nil)
		return
	}
	ch := make(chan sseEvent, 8)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	st, _ := json.Marshal(s.waStatusLocked())
	first := []sseEvent{{"status", string(st)}}
	if s.wa.State == "pairing" && s.latestQR != nil {
		first = append(first, *s.latestQR)
	}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.subs, ch); s.mu.Unlock() }()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	send := func(ev sseEvent) { _, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Name, ev.Data); fl.Flush() }
	for _, ev := range first {
		send(ev)
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			send(ev)
			if ev.Name == "success" || ev.Name == "timeout" || ev.Name == "error" {
				return
			}
		case <-tick.C:
			_, _ = fmt.Fprint(w, ": keep-alive\n\n")
			fl.Flush()
		}
	}
}

// ---------------------------------------------------------------- template checks

// knownFor builds the known keys of an endpoint: the keys of the shipped sample
// alerts of its source, the keys of the requests it received, its tags. Observed
// is true once a request with a payload was received. e may be nil.
func (s *Server) knownFor(e *endpoint) render.KnownKeys {
	labels, annotations, tagSet := map[string]bool{}, map[string]bool{}, map[string]bool{}
	add := func(g domain.AlertGroup) {
		for _, m := range []map[string]string{g.GroupLabels, g.CommonLabels} {
			for k := range m {
				labels[k] = true
			}
		}
		for k := range g.CommonAnnotations {
			annotations[k] = true
		}
		for _, a := range g.Alerts {
			for k := range a.Labels {
				labels[k] = true
			}
			for k := range a.Annotations {
				annotations[k] = true
			}
		}
	}
	src := "auto"
	if e != nil && e.Source != "" {
		src = e.Source
	}
	for _, f := range s.fixtures {
		if src != "auto" && !strings.HasPrefix(f.Name, src+"/") {
			continue
		}
		if g, _, err := s.parse(strings.SplitN(f.Name, "/", 2)[0], f.Body, f.Header); err == nil {
			add(g)
		}
	}
	observed := false
	if e != nil {
		for k := range e.Tags {
			tagSet[k] = true
		}
		for _, rq := range s.requests {
			if rq["endpoint_id"] != e.ID {
				continue
			}
			if t, ok := rq["tags"].(map[string]string); ok {
				for k := range t {
					tagSet[k] = true
				}
			}
			if p, _ := rq["payload"].(string); p != "" {
				if g, _, err := s.parse(e.Source, []byte(p), http.Header{"Content-Type": {"application/json"}}); err == nil {
					observed = true
					add(g)
				}
			}
		}
	}
	keys := func(m map[string]bool) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	return render.KnownKeys{Labels: keys(labels), Annotations: keys(annotations), Tags: keys(tagSet), Observed: observed}
}

func warnJSON(ws []render.Warning) []map[string]any {
	out := []map[string]any{}
	for _, x := range ws {
		m := map[string]any{"code": x.Code, "message": x.Message, "line": x.Line}
		if x.Column > 0 {
			m["column"] = x.Column
		}
		if x.Key != "" {
			m["key"] = x.Key
		}
		if x.Suggest != "" {
			m["suggest"] = x.Suggest
		}
		out = append(out, m)
	}
	return out
}

// templateWarnings is the warnings list of a template for endpoint e (may be nil).
func (s *Server) templateWarnings(tmpl string, e *endpoint) []map[string]any {
	if tmpl == "" {
		return []map[string]any{}
	}
	ws, err := render.ValidateWithKnown(s.engine, tmpl, s.knownFor(e))
	if err != nil {
		return []map[string]any{}
	}
	return warnJSON(ws)
}

func (s *Server) ruleWarnings(r rule, e *endpoint) []map[string]any {
	t, _ := r["template"].(string)
	return s.templateWarnings(t, e)
}

func (s *Server) validateTemplate(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Template   string `json:"template"`
		EndpointID string `json:"endpoint_id"`
		Source     string `json:"source"`
	}
	if !decode(w, r, &b) {
		return
	}
	if b.Template == "" {
		apiErr(w, 422, "validation_failed", "one or more fields are invalid", map[string]string{"template": "must not be empty"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.endpoints[b.EndpointID]
	if e == nil && b.Source != "" {
		e = &endpoint{Source: b.Source}
	}
	ws, err := render.ValidateWithKnown(s.engine, b.Template, s.knownFor(e))
	if err != nil {
		apiErr(w, 422, "template_error", "template is invalid", map[string]string{"template": templateMessage(err)})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "warnings": warnJSON(ws)})
}

// ---------------------------------------------------------------- destinations

type destItem struct {
	Value  string `json:"value"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

func sortDest(items []destItem) []destItem {
	grp := func(k string) int {
		if k == "group" || k == "channel" || k == "supergroup" {
			return 0
		}
		return 1
	}
	sort.SliceStable(items, func(i, j int) bool {
		if grp(items[i].Kind) != grp(items[j].Kind) {
			return grp(items[i].Kind) < grp(items[j].Kind)
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	return items
}

// destinations is the fake of GET /destinations. A Telegram bot whose name contains
// "broken" answers 502, one whose name contains "empty" has no chats (and a note).
func (s *Server) destinations(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	svc := q.Get("service")
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []destItem
	note := ""
	key := svc
	switch svc {
	case "whatsapp":
		if !s.opts.WhatsAppEnabled || s.wa.State != "connected" {
			apiErr(w, 409, "not_connected", "whatsapp is not connected", nil)
			return
		}
		items = []destItem{
			{"120363012345678901@g.us", "group", "Ops team", "14 members"},
			{"120363098765432109@g.us", "group", "On-call rotation", "6 members"},
			{"120363055500011122@g.us", "group", "Platform alerts", "31 members"},
			{"4915112345678", "contact", "Alice Johnson", "+49 151 12345678"},
			{"441632960123", "contact", "Bob Smith", "+44 1632 960123"},
			{"12025550143", "contact", "Carmen Diaz", "+1 202 555 0143"},
			{"4930123456", "contact", "Dev desk", "+49 30 123456"},
		}
		if s.opts.UntrustedNames {
			items = append(items, destItem{"4915100000000", "contact", "<img src=x onerror=alert(1)>", "<b>bold</b> & \"quotes\""})
		}
	case "telegram":
		id := q.Get("connection_id")
		if id == "" {
			apiErr(w, 422, "validation_failed", "one or more fields are invalid", map[string]string{"connection_id": "is required"})
			return
		}
		c := s.conns[id]
		if c == nil {
			apiErr(w, 404, "not_found", "connection not found", nil)
			return
		}
		key = svc + "|" + id
		low := strings.ToLower(c.Name)
		switch {
		case strings.Contains(low, "broken"):
			apiErr(w, 502, "provider_unavailable", "telegram is unavailable", nil)
			return
		case strings.Contains(low, "empty"):
			note = "Telegram only lists chats where someone wrote to the bot recently. Send a message in the chat you want, then press Refresh."
		default:
			items = []destItem{
				{"-1001234567890", "supergroup", "Ops team", "Group"},
				{"-1009876543210", "channel", "Status updates", "Channel"},
				{"-4012345678", "group", "Platform on-call", "Group"},
				{"123456789", "private", "Dana Lee", "@dana_lee"},
			}
			note = "Telegram only lists chats where someone wrote to the bot recently. If yours is missing, send a message there and press Refresh."
			if s.opts.UntrustedNames {
				items = append(items, destItem{"555", "group", "<script>alert(1)</script>", "<i>x</i>"})
			}
		}
	default:
		apiErr(w, 422, "validation_failed", "one or more fields are invalid", map[string]string{"service": "must be telegram or whatsapp"})
		return
	}
	cached := true
	if last, ok := s.destSeen[key]; !ok || (q.Get("refresh") == "1" && time.Since(last) > 10*time.Second) {
		cached = false
		s.destSeen[key] = time.Now()
	}
	if f := strings.ToLower(strings.TrimSpace(q.Get("q"))); f != "" {
		var out []destItem
		for _, it := range items {
			if strings.Contains(strings.ToLower(it.Name+" "+it.Detail+" "+it.Value), f) {
				out = append(out, it)
			}
		}
		items = out
	}
	if items == nil {
		items = []destItem{}
	}
	writeJSON(w, 200, map[string]any{"items": sortDest(items), "note": note, "fetched_at": rfc(s.destSeen[key]), "cached": cached})
}
