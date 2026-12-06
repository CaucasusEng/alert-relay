package middleware

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// OriginChecker implements the Origin check: the Origin header
// (or, when absent, the Referer; or, when both are absent, Sec-Fetch-Site
// same-origin|none) must match server.public_url, the request Host or
// admin.allowed_origins. A request carrying none of those headers fails.
//
// When server.public_url is set the match is exact on scheme and host (an
// http:// origin is refused for an https public URL); only when it is empty does
// the request Host stand in for it, with any scheme, because TLS is then often
// terminated upstream and the public URL is unknown.
type OriginChecker struct {
	allowed map[string]struct{} // normalized "scheme://host[:port]"
	// strict is true when a public URL is configured: no request-Host fallback.
	strict bool
}

// NewOriginChecker builds a checker from server.public_url (may be empty) and
// admin.allowed_origins. Each entry must be an absolute http(s) URL; only its
// scheme and host are used.
func NewOriginChecker(publicURL string, allowedOrigins []string) (*OriginChecker, error) {
	o := &OriginChecker{allowed: make(map[string]struct{}), strict: strings.TrimSpace(publicURL) != ""}
	for _, raw := range append([]string{publicURL}, allowedOrigins...) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("origin %q: not an absolute http(s) URL", raw)
		}
		o.allowed[normalizeOrigin(u.Scheme, u.Host)] = struct{}{}
		// A loopback public URL also accepts the other loopback spellings on the
		// same scheme and port: the service prints 127.0.0.1 while a developer
		// may type localhost (or the reverse), and none of them is reachable
		// from another machine, so this exposes nothing new.
		for _, host := range loopbackAliases(u) {
			o.allowed[normalizeOrigin(u.Scheme, host)] = struct{}{}
		}
	}
	return o, nil
}

// loopbackAliases returns every loopback host spelling (with u's port) when u
// points at a loopback address, and nil otherwise.
func loopbackAliases(u *url.URL) []string {
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
	default:
		return nil
	}
	port := u.Port()
	hosts := []string{"localhost", "127.0.0.1", "[::1]"}
	if port != "" {
		for i := range hosts {
			hosts[i] += ":" + port
		}
	}
	return hosts
}

// Check reports whether the request comes from an allowed origin.
func (o *OriginChecker) Check(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		return o.matchURL(origin, r.Host)
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		return o.matchURL(ref, r.Host)
	}
	switch strings.ToLower(r.Header.Get("Sec-Fetch-Site")) {
	case "same-origin", "none":
		return true
	}
	return false
}

func (o *OriginChecker) matchURL(raw, requestHost string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false // includes the literal "null" origin
	}
	if _, ok := o.allowed[normalizeOrigin(u.Scheme, u.Host)]; ok {
		return true
	}
	if o.strict {
		return false
	}
	// No public URL: the same host as the request itself (any scheme).
	return requestHost != "" && normalizeHost(u.Scheme, u.Host) == normalizeHost(u.Scheme, requestHost)
}

// Middleware answers 403 {"error":"forbidden"} to state-changing requests
// (anything but GET, HEAD, OPTIONS) that fail Check.
func (o *OriginChecker) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if !o.Check(r) {
				WriteError(w, http.StatusForbidden, "forbidden")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func normalizeOrigin(scheme, host string) string {
	return strings.ToLower(scheme) + "://" + normalizeHost(scheme, host)
}

// normalizeHost lower-cases host and strips the default port of scheme.
func normalizeHost(scheme, host string) string {
	host = strings.ToLower(host)
	switch strings.ToLower(scheme) {
	case "http":
		host = strings.TrimSuffix(host, ":80")
	case "https":
		host = strings.TrimSuffix(host, ":443")
	}
	return host
}
