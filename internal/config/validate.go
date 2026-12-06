package config

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/go-playground/validator/v10"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

var (
	usernameRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)
	// reservedMetricsPrefixes are route namespaces a metrics path must not
	// collide with.
	reservedMetricsPrefixes = []string{"/webhook", "/api", "/admin", "/static", "/healthz", "/readyz"}
)

// Validate runs the struct-tag rules and every cross-field rule
// and returns a *Error listing all problems, or nil.
func (c *Config) Validate() error { return c.validate(nil) }

func (c *Config) validate(dsnCheck func(string) error) error {
	var problems []string
	problems = append(problems, c.tagProblems()...)
	problems = append(problems, c.crossProblems(dsnCheck)...)
	if len(problems) == 0 {
		return nil
	}
	return &Error{Problems: problems}
}

var tagValidator = sync.OnceValue(func() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	v.RegisterTagNameFunc(func(f reflect.StructField) string { return f.Tag.Get("koanf") })
	return v
})

func (c *Config) tagProblems() []string {
	err := tagValidator().Struct(c)
	if err == nil {
		return nil
	}
	var verrs validator.ValidationErrors
	if !errors.As(err, &verrs) {
		return []string{"config: " + err.Error()}
	}
	out := make([]string, 0, len(verrs))
	for _, fe := range verrs {
		// Namespace is "Config.server.read_timeout" with the koanf tag names.
		_, path, _ := strings.Cut(fe.Namespace(), ".")
		out = append(out, path+": "+tagMessage(fe))
	}
	return out
}

func tagMessage(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "is required"
	case "oneof":
		return "must be one of: " + strings.Join(strings.Fields(fe.Param()), ", ")
	case "min", "gte":
		return "must be at least " + fe.Param()
	case "max", "lte":
		return "must be at most " + fe.Param()
	}
	return "failed rule " + fe.Tag()
}

// crossProblems implements Config.Validate's cross-field and semantic checks.
func (c *Config) crossProblems(dsnCheck func(string) error) []string {
	var p []string
	add := func(path, reason string) { p = append(p, path+": "+reason) }
	def := DefaultConfig()

	// server
	if err := checkHostPort(c.Server.Listen, false); err != "" {
		add("server.listen", err)
	}
	if u := c.Server.PublicURL; u != "" {
		pu, err := url.Parse(u)
		switch {
		case err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "":
			add("server.public_url", "must be an absolute http(s) URL")
		case (pu.Path != "" && pu.Path != "/") || pu.RawQuery != "" || pu.Fragment != "" || pu.User != nil:
			add("server.public_url", "must not contain userinfo, path, query or fragment")
		}
	}
	for i, tp := range c.Server.TrustedProxies {
		if !validIPOrCIDR(tp) {
			add(fmt.Sprintf("server.trusted_proxies[%d]", i), "must be an IP address or CIDR")
		}
	}
	cert, key := c.Server.TLS.CertFile, c.Server.TLS.KeyFile
	if (cert == "") != (key == "") {
		add("server.tls.cert_file", "cert_file and key_file must be set together")
	}
	for _, f := range []struct{ path, file string }{{"server.tls.cert_file", cert}, {"server.tls.key_file", key}} {
		if f.file == "" {
			continue
		}
		if fh, err := os.Open(f.file); err != nil { // #nosec G304 -- operator-provided path
			add(f.path, "file is not readable")
		} else {
			_ = fh.Close()
		}
	}

	// database
	db := c.Database
	switch db.Driver {
	case "postgres":
		if db.DSN == "" {
			add("database.dsn", "is required when database.driver=postgres")
		} else if err := checkPostgresDSN(db.DSN.Reveal(), dsnCheck); err != nil {
			add("database.dsn", "is not a valid Postgres connection string ("+err.Error()+")")
		}
		if db.Path != "" && db.Path != def.Database.Path {
			add("database.path", "must be unset when database.driver=postgres")
		}
		if db.SQLite != def.Database.SQLite {
			add("database.sqlite", "keys must be unset when database.driver=postgres")
		}
	case "sqlite":
		if db.Path == "" {
			add("database.path", "is required when database.driver=sqlite")
		} else if err := checkCreatableDir(filepath.Dir(db.Path)); err != "" {
			add("database.path", err)
		}
		if db.DSN != "" {
			add("database.dsn", "must be empty when database.driver=sqlite")
		}
		if db.MaxConns != def.Database.MaxConns {
			add("database.max_conns", "applies to postgres only; unset it when database.driver=sqlite")
		}
		if db.MinConns != def.Database.MinConns {
			add("database.min_conns", "applies to postgres only; unset it when database.driver=sqlite")
		}
		if db.ConnMaxLifetime != def.Database.ConnMaxLifetime {
			add("database.conn_max_lifetime", "applies to postgres only; unset it when database.driver=sqlite")
		}
	}
	if db.MinConns > db.MaxConns {
		add("database.min_conns", "must not exceed database.max_conns")
	}

	// log
	if o := c.Log.Output; o != "stdout" && o != "stderr" && o != "" {
		if err := checkCreatableDir(filepath.Dir(o)); err != "" {
			add("log.output", err)
		}
	}

	// metrics
	m := c.Metrics
	if m.Path == "" || !strings.HasPrefix(m.Path, "/") || strings.ContainsAny(m.Path, "{} \t") {
		add("metrics.path", "must start with / and contain no braces or spaces")
	} else if m.Path == "/" {
		add("metrics.path", "must not be the root path")
	} else if r := collidesWithRoutes(m.Path); r != "" {
		add("metrics.path", "collides with the reserved route "+r)
	}
	if m.Listen != "" {
		if err := checkHostPort(m.Listen, false); err != "" {
			add("metrics.listen", err)
		} else if sameListen(m.Listen, c.Server.Listen) {
			add("metrics.listen", "must differ from server.listen")
		}
	}
	if m.Token != "" && len(m.Token) < 16 {
		add("metrics.token", "must be at least 16 characters")
	}
	if m.Enabled && m.Token == "" && m.Listen == "" {
		add("metrics.token", "is required when metrics.enabled=true on the main listener (set metrics.token, or serve metrics on a separate metrics.listen)")
	}

	// admin
	a := c.Admin
	p = append(p, c.adminListenProblems()...)
	if !a.CookieSecure && strings.HasPrefix(strings.ToLower(c.AdminURL()), "https://") {
		if c.AdminSeparate() {
			add("admin.cookie_secure", "must not be false when the admin address is https (admin.public_url, or the address derived from admin.listen and server.tls; the session cookie would travel without the Secure flag)")
		} else {
			add("admin.cookie_secure", "must not be false when server.public_url is https (the session cookie would travel without the Secure flag)")
		}
	}
	if a.Username != "" && !usernameRe.MatchString(a.Username) {
		add("admin.username", "must be 1-64 characters from [A-Za-z0-9._@-]")
	}
	if a.Enabled {
		if a.Username == "" {
			add("admin.username", "is required when admin.enabled=true")
		}
		if a.PasswordHash == "" {
			add("admin.password_hash", "is required when admin.enabled=true (create one with: alert-relay hash-password)")
		} else if err := ParsePasswordHash(a.PasswordHash.Reveal()); err != nil {
			add("admin.password_hash", err.Error())
		}
	} else if a.PasswordHash != "" {
		if err := ParsePasswordHash(a.PasswordHash.Reveal()); err != nil {
			add("admin.password_hash", err.Error())
		}
	}
	if a.IdleTimeout > a.SessionTTL {
		add("admin.idle_timeout", "must not exceed admin.session_ttl")
	}
	for i, o := range a.AllowedOrigins {
		if !validOrigin(o) {
			add(fmt.Sprintf("admin.allowed_origins[%d]", i), "must be an origin like https://host[:port]")
		}
	}

	// crypto
	p = append(p, c.cryptoProblems()...)

	// published development credentials
	p = append(p, c.devCredentialProblems()...)

	// queue
	q := c.Queue
	if q.LeaseDuration <= q.SendTimeout {
		add("queue.lease_duration", "must be greater than queue.send_timeout")
	}
	if q.Backoff.Max < q.Backoff.Initial {
		add("queue.backoff.max", "must be at least queue.backoff.initial")
	}
	if q.MaxInlineWait >= q.LeaseDuration {
		add("queue.max_inline_wait", "must be less than queue.lease_duration")
	}

	p = append(p, c.redisProblems(def)...)

	// retention
	if c.Retention.Payloads > c.Retention.Requests {
		add("retention.payloads", "must not exceed retention.requests")
	}

	// render
	if _, err := time.LoadLocation(c.Render.Timezone); err != nil {
		add("render.timezone", "is not a loadable IANA time zone")
	}

	// telegram
	if msg := checkTelegramURL(c.Telegram.APIBaseURL); msg != "" {
		add("telegram.api_base_url", msg)
	}

	// whatsapp
	if strings.ContainsFunc(c.WhatsApp.DeviceName, unicode.IsControl) {
		add("whatsapp.device_name", "must not contain control characters")
	}
	if c.WhatsApp.Reconnect.Max < c.WhatsApp.Reconnect.Initial {
		add("whatsapp.reconnect.max", "must be at least whatsapp.reconnect.initial")
	}
	return p
}

// redisProblems validates queue.driver and the queue.redis.* group. The group
// follows the same rule as database.path versus database.dsn: its keys apply to
// one driver only, and setting one for the other driver is an error rather than
// a silently ignored value.
func (c *Config) redisProblems(def *Config) []string {
	var p []string
	add := func(path, reason string) { p = append(p, path+": "+reason) }
	r, dr := c.Queue.Redis, def.Queue.Redis

	if c.Queue.Driver != "redis" {
		for _, k := range []struct {
			path string
			set  bool
		}{
			{"queue.redis.addr", r.Addr != dr.Addr},
			{"queue.redis.username", r.Username != dr.Username},
			{"queue.redis.password", r.Password != ""},
			{"queue.redis.db", r.DB != dr.DB},
			{"queue.redis.tls.enabled", r.TLS.Enabled != dr.TLS.Enabled},
			{"queue.redis.tls.ca_file", r.TLS.CAFile != dr.TLS.CAFile},
			{"queue.redis.tls.server_name", r.TLS.ServerName != dr.TLS.ServerName},
			{"queue.redis.key_prefix", r.KeyPrefix != dr.KeyPrefix},
			{"queue.redis.dial_timeout", r.DialTimeout != dr.DialTimeout},
			{"queue.redis.read_timeout", r.ReadTimeout != dr.ReadTimeout},
			{"queue.redis.write_timeout", r.WriteTimeout != dr.WriteTimeout},
			{"queue.redis.reconcile_interval", r.ReconcileInterval != dr.ReconcileInterval},
			{"queue.redis.lease_timeout", r.LeaseTimeout != dr.LeaseTimeout},
		} {
			if k.set {
				add(k.path, "applies to queue.driver=redis only; unset it when queue.driver=local")
			}
		}
		return p
	}

	if r.Addr == "" {
		add("queue.redis.addr", "is required when queue.driver=redis")
	} else if msg := checkHostPort(r.Addr, true); msg != "" {
		add("queue.redis.addr", msg)
	}
	if r.Username != "" && r.Password == "" {
		add("queue.redis.username", "needs queue.redis.password (an ACL user is authenticated with both)")
	}
	if !validKeyPrefix(r.KeyPrefix) {
		add("queue.redis.key_prefix", "must be 1-64 printable ASCII characters without spaces")
	}
	switch {
	case !r.TLS.Enabled && r.TLS.CAFile != "":
		add("queue.redis.tls.ca_file", "requires queue.redis.tls.enabled=true")
	case !r.TLS.Enabled && r.TLS.ServerName != "":
		add("queue.redis.tls.server_name", "requires queue.redis.tls.enabled=true")
	case r.TLS.Enabled && r.TLS.CAFile != "":
		if msg := checkPEMFile(r.TLS.CAFile); msg != "" {
			add("queue.redis.tls.ca_file", msg)
		}
	}
	if r.LeaseTimeout <= c.Queue.LeaseDuration {
		add("queue.redis.lease_timeout", "must be greater than queue.lease_duration (a crashed worker's id must not reappear before its database lease expired)")
	}
	return p
}

// validKeyPrefix accepts 1 to 64 printable ASCII characters without spaces.
func validKeyPrefix(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return false
		}
	}
	return true
}

// checkPEMFile reports a problem unless path is a readable file with at least
// one PEM certificate. The message never includes file contents.
func checkPEMFile(path string) string {
	b, err := os.ReadFile(path) // #nosec G304 -- operator-provided path
	if err != nil {
		return "file is not readable"
	}
	if !x509.NewCertPool().AppendCertsFromPEM(b) {
		return "file contains no PEM certificate"
	}
	return ""
}

func (c *Config) cryptoProblems() []string {
	var p []string
	cr := c.Crypto
	if len(cr.Keys) == 0 {
		p = append(p, "crypto.keys: at least one key is required (create one with: alert-relay gen-key)")
	}
	ids := make([]string, 0, len(cr.Keys))
	for id := range cr.Keys {
		ids = append(ids, id)
	}
	sortStrings(ids)
	for _, id := range ids {
		if !secrets.ValidKeyID(id) {
			p = append(p, "crypto.keys: key id must match ^[a-z0-9]{1,16}$")
			continue
		}
		if _, err := secrets.ParseKey(cr.Keys[id].Reveal()); err != nil {
			p = append(p, fmt.Sprintf("crypto.keys.%s: must be base64 of exactly %d bytes", id, secrets.KeySize))
		}
	}
	switch {
	case cr.ActiveKeyID == "":
		p = append(p, "crypto.active_key_id: is required")
	case !secrets.ValidKeyID(cr.ActiveKeyID):
		p = append(p, "crypto.active_key_id: must match ^[a-z0-9]{1,16}$")
	default:
		if _, ok := cr.Keys[cr.ActiveKeyID]; !ok {
			p = append(p, "crypto.active_key_id: must be one of the ids in crypto.keys")
		}
	}
	return p
}

// Warnings returns non-fatal findings for the caller to log.
func (c *Config) Warnings() []string {
	var w []string
	if !c.Admin.CookieSecure {
		w = append(w, "admin.cookie_secure=false: the admin session cookie is sent over plain HTTP; use only for local development")
	}
	switch {
	case c.AdminSeparate() && !loopbackListen(c.Admin.Listen):
		w = append(w, "admin.listen="+c.Admin.Listen+" is not a loopback address: admin pages are reachable from other machines: put them behind a VPN or a TLS reverse proxy")
	case c.Admin.Enabled && c.Admin.Listen == "" && !loopbackListen(c.Server.Listen):
		w = append(w, "the admin pages share the public listener; set admin.listen=127.0.0.1:8081 to keep them private")
	}
	if c.Admin.Listen == "" && c.Admin.PublicURL != "" {
		w = append(w, "admin.public_url is ignored while admin.listen is empty (the admin uses server.public_url)")
	}
	if c.Server.PublicURL == "" {
		if c.AdminSeparate() {
			w = append(w, "server.public_url is empty: the webhook addresses shown in the admin are derived from server.listen ("+c.WebhookBaseURL()+"); set it to the address Grafana or Alertmanager really call")
		} else {
			w = append(w, "server.public_url is empty: setup snippets and the CSRF origin check fall back to the request Host")
		}
	}
	if c.Queue.Driver == "redis" {
		if c.Database.Driver == "sqlite" {
			w = append(w, "queue.driver=redis with database.driver=sqlite: SQLite is a single-process database, so Redis adds no multi-instance benefit; use postgres to run several instances")
		}
		if !redisAddrIsLoopback(c.Queue.Redis.Addr) {
			if !c.Queue.Redis.TLS.Enabled {
				w = append(w, "queue.redis.tls.enabled=false on a non-loopback address: delivery ids and the Redis password travel in clear text; use TLS or a trusted private network")
			}
			if c.Queue.Redis.Password == "" {
				w = append(w, "queue.redis.password is empty on a non-loopback address: anyone who can reach Redis can read and change the dispatch queue; set a password or an ACL user")
			}
		}
	}
	return w
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func checkHostPort(addr string, requireHost bool) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "must be host:port"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "port must be between 1 and 65535"
	}
	if requireHost && host == "" {
		return "host is required"
	}
	return ""
}

func sameListen(a, b string) bool {
	ha, pa, err1 := net.SplitHostPort(a)
	hb, pb, err2 := net.SplitHostPort(b)
	if err1 != nil || err2 != nil {
		return a == b
	}
	if pa != pb {
		return false
	}
	wild := func(h string) bool { return h == "" || h == "0.0.0.0" || h == "::" }
	return ha == hb || wild(ha) || wild(hb)
}

func validIPOrCIDR(s string) bool {
	if _, err := netip.ParsePrefix(s); err == nil {
		return true
	}
	_, err := netip.ParseAddr(s)
	return err == nil
}

func validOrigin(s string) bool {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return u.Path == "" && u.RawQuery == "" && u.Fragment == "" && u.User == nil
}

func collidesWithRoutes(path string) string {
	trimmed := strings.TrimRight(path, "/")
	for _, pre := range reservedMetricsPrefixes {
		if trimmed == pre || strings.HasPrefix(trimmed, pre+"/") {
			return pre
		}
	}
	return ""
}

func checkTelegramURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "must be an absolute URL"
	}
	switch u.Scheme {
	case "https":
		return ""
	case "http":
		h := u.Hostname()
		if h == "localhost" {
			return ""
		}
		if ip, err := netip.ParseAddr(h); err == nil && ip.IsLoopback() {
			return ""
		}
		return "must use https (http is allowed only for loopback hosts)"
	}
	return "must use https (http is allowed only for loopback hosts)"
}

// checkPostgresDSN accepts URL (postgres://, postgresql://) and keyword/value
// strings; the optional strict hook (pgxpool.ParseConfig) runs afterwards. The
// returned error text never includes the DSN.
func checkPostgresDSN(dsn string, strict func(string) error) error {
	switch {
	case strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://"):
		if _, err := url.Parse(dsn); err != nil {
			return errors.New("malformed URL")
		}
	case strings.Contains(dsn, "="):
	default:
		return errors.New("expected a postgres:// URL or key=value pairs")
	}
	if strict != nil {
		if err := strict(dsn); err != nil {
			return errors.New("rejected by the Postgres driver")
		}
	}
	return nil
}

// checkCreatableDir reports a problem unless dir exists as a directory or its
// nearest existing ancestor is one (so it could be created).
func checkCreatableDir(dir string) string {
	d := dir
	for {
		st, err := os.Stat(d)
		if err == nil {
			if !st.IsDir() {
				return "parent path is not a directory"
			}
			return ""
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "parent directory cannot be created"
		}
		d = parent
	}
}

// redisAddrIsLoopback reports whether the host of addr is localhost or a
// loopback IP.
func redisAddrIsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}
