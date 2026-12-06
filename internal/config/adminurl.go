package config

import (
	"net"
	"net/url"
	"strings"
)

// AdminSeparate reports whether the admin UI and API are served on their own
// listener (admin.enabled=true and admin.listen set). With admin.listen empty
// they share server.listen; with admin.enabled=false there is no admin at all.
func (c *Config) AdminSeparate() bool { return c.Admin.Enabled && c.Admin.Listen != "" }

// AdminURL returns the effective address people type in the browser for the
// admin: server.public_url when the admin shares the main listener (may be
// empty), otherwise admin.public_url, or an address derived from admin.listen.
// The derived scheme is https when server.tls is configured (the admin listener
// uses the same TLS config). A loopback or wildcard listen host becomes
// localhost, which the origin check also accepts as 127.0.0.1 and [::1] on that
// port; any other host is used as it is.
func (c *Config) AdminURL() string {
	if !c.AdminSeparate() {
		return c.Server.PublicURL
	}
	if u := strings.TrimSpace(c.Admin.PublicURL); u != "" {
		return u
	}
	host, port, err := net.SplitHostPort(c.Admin.Listen)
	if err != nil {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" || loopbackListen(c.Admin.Listen) {
		host = "localhost"
	}
	scheme := "http"
	if c.Server.TLS.CertFile != "" {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// adminListenProblems checks admin.listen and admin.public_url.
func (c *Config) adminListenProblems() []string {
	var p []string
	add := func(path, reason string) { p = append(p, path+": "+reason) }
	a := c.Admin
	if a.Listen != "" {
		switch {
		case checkHostPort(a.Listen, false) != "":
			add("admin.listen", checkHostPort(a.Listen, false))
		case !a.Enabled:
			add("admin.listen", "needs admin.enabled=true (the admin is switched off, so there is nothing to serve on it)")
		case sameListen(a.Listen, c.Server.Listen):
			add("admin.listen", "must differ from server.listen (leave it empty to share the main listener)")
		case c.Metrics.Listen != "" && sameListen(a.Listen, c.Metrics.Listen):
			add("admin.listen", "must differ from metrics.listen")
		}
	}
	if u := strings.TrimSpace(a.PublicURL); u != "" {
		pu, err := url.Parse(u)
		switch {
		case err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "":
			add("admin.public_url", "must be an absolute http(s) URL")
		case (pu.Path != "" && pu.Path != "/") || pu.RawQuery != "" || pu.Fragment != "" || pu.User != nil:
			add("admin.public_url", "must not contain userinfo, path, query or fragment")
		}
	}
	return p
}

// WebhookBaseURL returns the base of the webhook addresses the admin shows:
// server.public_url when set. When the admin has its own listener and
// server.public_url is empty, the request Host would be the admin address, which
// is the wrong port for a webhook, so the address is derived from server.listen
// (a wildcard or empty host becomes localhost). It is empty in shared mode
// without server.public_url (the admin then uses the request Host).
func (c *Config) WebhookBaseURL() string {
	if c.Server.PublicURL != "" || !c.AdminSeparate() {
		return c.Server.PublicURL
	}
	host, port, err := net.SplitHostPort(c.Server.Listen)
	if err != nil {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "localhost"
	}
	scheme := "http"
	if c.Server.TLS.CertFile != "" {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}
