// Package web serves the embedded admin web UI.
//
// The pages are small html/template shells; all data comes from the admin JSON
// API through a vanilla-JS layer. Everything is embedded with go:embed: there
// is no framework, no CDN and no inline script or style, so the strict CSP of
// (script-src 'self'; style-src 'self') holds on every page.
//
// Concurrency: a Handler is immutable after Register and safe for concurrent
// use.
package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Paths of the web pages.
const (
	LoginPath = "/login"
	// StaticPrefix is the URL prefix of the embedded assets.
	StaticPrefix = "/static/"
)

// Authenticator guards the pages that need a session. *adminauth.Service
// satisfies it: an unauthenticated GET or HEAD is redirected to loginPath.
type Authenticator interface {
	RequirePage(loginPath string) func(http.Handler) http.Handler
}

// Deps are the inputs of Register.
type Deps struct {
	// Auth guards every page except /login (required).
	Auth Authenticator
	// WhatsAppEnabled is whatsapp.enabled. When false the WhatsApp nav item
	// stays, and /whatsapp explains how to turn WhatsApp on.
	WhatsAppEnabled bool
	// Version is shown in the page footer; may be empty.
	Version string
	// Logger may be nil (slog.Default).
	Logger *slog.Logger
}

// page describes one server-rendered page.
type page struct {
	name    string // template file name without extension
	title   string
	nav     string // nav key to highlight, "" for none
	scripts []string
	public  bool // served without a session (login)
}

// navItems are the five tabs of the main navigation. Help is a link in the page header instead,
// so the tab bar on a phone keeps five entries.
var navItems = []struct{ Key, Label, Href string }{
	{"home", "Home", "/"},
	{"endpoints", "Endpoints", "/endpoints"},
	{"deliveries", "Messages", "/deliveries"},
	{"whatsapp", "WhatsApp", "/whatsapp"},
	{"settings", "Settings", "/settings"},
}

// NavItem is one top-level navigation entry.
type NavItem struct {
	Label, Href string
	Current     bool
}

// pageData is the root of every page template.
type pageData struct {
	Title    string
	Page     string
	Nav      []NavItem
	Scripts  []string
	WhatsApp bool
	Version  string
	ID       string // path value {id} on detail pages
	Public   bool
	// HelpCurrent is true on the Help page, whose link sits in the header, not in the tabs.
	HelpCurrent bool
}

// Handler holds the parsed templates and the hashed asset table.
type Handler struct {
	deps   Deps
	log    *slog.Logger
	tmpl   map[string]*template.Template
	hashed map[string]string // logical name -> hashed file name
	byHash map[string]string // hashed file name -> logical name
	files  map[string][]byte // logical name -> bytes
	gz     map[string][]byte // logical name -> gzip bytes, only for files where it is smaller
	etags  map[string]string // logical name -> strong ETag of the bytes served
	fsys   fs.FS             // static/ and templates/
}

var hashedName = regexp.MustCompile(`^(.+)\.([0-9a-f]{10})\.([a-z0-9]+)$`)

// New parses every template and indexes the static assets. It fails on a
// template parse error, so a broken template is caught at start-up.
func New(deps Deps) (*Handler, error) {
	return newFromFS(deps, assetFS())
}

// newFromFS is New with the asset files given (the tests pass a rewritten copy).
func newFromFS(deps Deps, fsys fs.FS) (*Handler, error) {
	if deps.Auth == nil {
		return nil, errors.New("web: Auth is required")
	}
	h := &Handler{
		deps:   deps,
		log:    deps.Logger,
		tmpl:   map[string]*template.Template{},
		hashed: map[string]string{},
		byHash: map[string]string{},
		files:  map[string][]byte{},
		gz:     map[string][]byte{},
		etags:  map[string]string{},
		fsys:   fsys,
	}
	if h.log == nil {
		h.log = slog.Default()
	}
	if err := h.indexStatic(); err != nil {
		return nil, err
	}
	funcs := template.FuncMap{"asset": h.assetURL}
	for _, p := range pages {
		t, err := template.New(p.name).Funcs(funcs).ParseFS(fsys, "templates/base.html", "templates/"+p.name+".html")
		if err != nil {
			return nil, fmt.Errorf("web: parse template %s: %w", p.name, err)
		}
		h.tmpl[p.name] = t
	}
	return h, nil
}

// Register builds a Handler and mounts the pages and /static/ on mux. Call it
// only when admin.enabled is true: with admin disabled nothing of the UI may be
// registered.
func Register(mux *http.ServeMux, deps Deps) error {
	h, err := New(deps)
	if err != nil {
		return err
	}
	h.Mount(mux)
	return nil
}

var pages = []page{
	{name: "login", title: "Sign in", public: true, scripts: []string{"core.js", "login.js"}},
	{name: "dashboard", title: "Home", nav: "home", scripts: []string{"core.js", "parts.js", "destinations.js", "table.js", "dashboard.js"}},
	{name: "endpoints", title: "Endpoints", nav: "endpoints", scripts: []string{"core.js", "parts.js", "destinations.js", "endpoints.js"}},
	{name: "endpoint-new", title: "New endpoint", nav: "endpoints", scripts: []string{"core.js", "parts.js", "destinations.js", "endpoint-new.js"}},
	{name: "endpoint", title: "Endpoint", nav: "endpoints", scripts: []string{"core.js", "parts.js", "destinations.js", "template-editor.js", "tags.js", "rules.js", "table.js", "endpoint.js"}},
	{name: "deliveries", title: "Messages", nav: "deliveries", scripts: []string{"core.js", "parts.js", "table.js", "deliveries.js"}},
	{name: "delivery", title: "Delivery", nav: "deliveries", scripts: []string{"core.js", "parts.js", "delivery.js"}},
	{name: "request", title: "Received alert", nav: "deliveries", scripts: []string{"core.js", "parts.js", "request.js"}},
	{name: "whatsapp", title: "WhatsApp", nav: "whatsapp", scripts: []string{"core.js", "parts.js", "destinations.js", "whatsapp.js"}},
	{name: "settings", title: "Settings", nav: "settings", scripts: []string{"core.js", "parts.js", "destinations.js", "settings.js"}},
	{name: "help", title: "Help", nav: "help", scripts: []string{"core.js"}},
}

// route maps a URL pattern to a page name.
var routes = []struct{ pattern, page string }{
	{"GET /login", "login"},
	{"GET /{$}", "dashboard"},
	{"GET /endpoints", "endpoints"},
	{"GET /endpoints/new", "endpoint-new"},
	{"GET /endpoints/{id}", "endpoint"},
	{"GET /deliveries", "deliveries"},
	{"GET /deliveries/{id}", "delivery"},
	{"GET /requests/{id}", "request"},
	{"GET /whatsapp", "whatsapp"},
	{"GET /settings", "settings"},
	{"GET /help", "help"},
}

// Mount registers the routes on mux.
func (h *Handler) Mount(mux *http.ServeMux) {
	guard := h.deps.Auth.RequirePage(LoginPath)
	byName := map[string]page{}
	for _, p := range pages {
		byName[p.name] = p
	}
	for _, r := range routes {
		p := byName[r.page]
		var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			h.servePage(w, req, p)
		})
		if !p.public {
			handler = guard(handler)
		}
		mux.Handle(r.pattern, handler)
	}
	// Short aliases that now live on the Settings page.
	mux.Handle("GET /connections", guard(http.RedirectHandler("/settings#bots", http.StatusSeeOther)))
	mux.Handle("GET /system", guard(http.RedirectHandler("/settings#status", http.StatusSeeOther)))
	mux.HandleFunc("GET "+StaticPrefix+"{file}", h.serveStatic)
}

func (h *Handler) data(p page, req *http.Request) pageData {
	nav := make([]NavItem, 0, len(navItems))
	for _, n := range navItems {
		nav = append(nav, NavItem{Label: n.Label, Href: n.Href, Current: n.Key == p.nav})
	}
	pageScripts := p.scripts
	if p.name == "whatsapp" && !h.deps.WhatsAppEnabled {
		// The "turned off" page is static: it must not call the WhatsApp API.
		pageScripts = []string{"core.js"}
	}
	scripts := make([]string, len(pageScripts))
	for i, s := range pageScripts {
		scripts[i] = h.assetURL(s)
	}
	return pageData{
		Title: p.title, Page: p.name, Nav: nav, Scripts: scripts,
		WhatsApp: h.deps.WhatsAppEnabled, Version: h.deps.Version,
		ID: req.PathValue("id"), Public: p.public, HelpCurrent: p.name == "help",
	}
}

func (h *Handler) servePage(w http.ResponseWriter, req *http.Request, p page) {
	h.render(w, req, http.StatusOK, p.name, h.data(p, req))
}

func (h *Handler) render(w http.ResponseWriter, req *http.Request, status int, name string, d pageData) {
	var buf bytes.Buffer
	if err := h.tmpl[name].ExecuteTemplate(&buf, "base", d); err != nil {
		h.log.Error("render page failed", slog.String("page", name), slog.Any("err", err))
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if req.Method != http.MethodHead {
		_, _ = w.Write(buf.Bytes())
	}
}

// indexStatic hashes every embedded static file once.
func (h *Handler) indexStatic() error {
	err := fs.WalkDir(h.fsys, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(h.fsys, p)
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		logical := strings.TrimPrefix(p, "static/")
		sum := sha256.Sum256(b)
		ext := path.Ext(logical)
		hashed := strings.TrimSuffix(logical, ext) + "." + hex.EncodeToString(sum[:5]) + ext
		h.files[logical] = b
		// The ETag is made from the bytes that are served (minified in a release build).
		h.etags[logical] = `"` + hex.EncodeToString(sum[:8]) + `"`
		if compressible[ext] {
			if z, ok := gzipSmaller(b); ok {
				h.gz[logical] = z
			}
		}
		h.hashed[logical] = hashed
		h.byHash[hashed] = logical
		return nil
	})
	if err != nil {
		return fmt.Errorf("web: index static files: %w", err)
	}
	return nil
}

// assetURL returns the content-hashed URL of a static file (template helper).
func (h *Handler) assetURL(logical string) string {
	if hn, ok := h.hashed[logical]; ok {
		return StaticPrefix + hn
	}
	return StaticPrefix + logical
}

var contentTypes = map[string]string{
	".css": "text/css; charset=utf-8",
	".js":  "text/javascript; charset=utf-8",
	".svg": "image/svg+xml",
}

func (h *Handler) serveStatic(w http.ResponseWriter, req *http.Request) {
	file := req.PathValue("file")
	logical, immutable := h.byHash[file]
	if !immutable {
		// An unhashed name is accepted but never cached for long; a name that
		// looks hashed but is stale is a 404 so a cache never serves old code.
		if hashedName.MatchString(file) {
			http.NotFound(w, req)
			return
		}
		logical = file
	}
	body, ok := h.files[logical]
	if !ok {
		http.NotFound(w, req)
		return
	}
	hd := w.Header()
	if ct := contentTypes[path.Ext(logical)]; ct != "" {
		hd.Set("Content-Type", ct)
	}
	if immutable {
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		hd.Set("Cache-Control", "no-cache")
	}
	etag := h.etags[logical]
	if z, has := h.gz[logical]; has {
		// Compressed once at start-up, only for static text files. Pages and API answers are never
		// compressed here (they can carry secrets next to attacker-chosen text, and SSE must stream).
		hd.Add("Vary", "Accept-Encoding")
		// A range is answered from the plain bytes, so offsets mean what the client expects.
		if req.Header.Get("Range") == "" && acceptsGzip(req.Header) {
			body = z
			etag = strings.TrimSuffix(etag, `"`) + `-gzip"`
			hd.Set("Content-Encoding", "gzip")
			// ServeContent leaves Content-Length out when Content-Encoding is set, so set it here.
			hd.Set("Content-Length", strconv.Itoa(len(z)))
		}
	}
	hd.Set("ETag", etag)
	// ServeContent answers HEAD, If-None-Match, ranges and Content-Length.
	http.ServeContent(w, req, "", time.Time{}, bytes.NewReader(body))
}

// compressible lists the static file types worth compressing: text. Anything already compressed
// (images, fonts) is served as it is.
var compressible = map[string]bool{".css": true, ".js": true, ".svg": true}

// gzipSmaller compresses b at the best level and returns it only when that saves bytes.
func gzipSmaller(b []byte) ([]byte, bool) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, false
	}
	if _, err := zw.Write(b); err != nil {
		return nil, false
	}
	if err := zw.Close(); err != nil {
		return nil, false
	}
	if buf.Len() >= len(b) {
		return nil, false
	}
	return buf.Bytes(), true
}

// acceptsGzip reports whether the request allows a gzip answer: gzip (or *) is listed with a
// quality above zero, and gzip itself is not given q=0. A missing header, "identity" alone and
// "gzip;q=0" all mean no.
func acceptsGzip(h http.Header) bool {
	gzipQ, starQ := -1.0, -1.0
	for part := range strings.SplitSeq(strings.Join(h.Values("Accept-Encoding"), ","), ",") {
		token, params, _ := strings.Cut(part, ";")
		token = strings.ToLower(strings.TrimSpace(token))
		if token != "gzip" && token != "*" {
			continue
		}
		q := 1.0
		if k, v, ok := strings.Cut(strings.TrimSpace(params), "="); ok && strings.EqualFold(strings.TrimSpace(k), "q") {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				f = 0 // an unreadable quality is not a yes
			}
			q = f
		}
		if token == "gzip" {
			gzipQ = q
		} else {
			starQ = q
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

// StaticFiles lists the logical names of the embedded static files, sorted.
func (h *Handler) StaticFiles() []string {
	out := make([]string, 0, len(h.files))
	for n := range h.files {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
