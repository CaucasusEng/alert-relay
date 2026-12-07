package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// Name is the service name of this provider.
const Name = "telegram"

// Defaults for Options.
const (
	// DefaultAPIBaseURL is the public Bot API.
	DefaultAPIBaseURL = "https://api.telegram.org"
	// DefaultHTTPTimeout is the Bot API call timeout (telegram.http_timeout).
	DefaultHTTPTimeout = 15 * time.Second
	// MaxMessageLength is the Bot API limit for one text message (characters
	// after entity parsing, measured here in UTF-16 units).
	MaxMessageLength = 4096
	// maxResponseBytes bounds every response body read.
	maxResponseBytes = 1 << 20
)

// Compile-time interface checks.
var (
	_ provider.Provider           = (*Provider)(nil)
	_ provider.DialectResolver    = (*Provider)(nil)
	_ provider.RateLimited        = (*Provider)(nil)
	_ provider.ConnectionVerifier = (*Provider)(nil)
)

// RateLimitOptions configures the per-destination buckets (ratelimits.telegram.*).
// Zero values select the defaults.
type RateLimitOptions struct {
	BotPerSec   float64 // default 25
	ChatPerSec  float64 // default 1
	ChatBurst   int     // default 3
	GroupPerMin int     // default 20
	GroupBurst  int     // default 5
}

// Options configures New.
type Options struct {
	// APIBaseURL is the fixed Bot API base (telegram.api_base_url). It must be
	// https, or http for a loopback host (tests, local Bot API server). Empty
	// selects DefaultAPIBaseURL.
	APIBaseURL string
	// HTTPTimeout bounds one Bot API call. Zero selects DefaultHTTPTimeout.
	HTTPTimeout time.Duration
	// HTTPClient optionally supplies the transport (tests). It is copied; the
	// copy never follows redirects and always has a timeout.
	HTTPClient *http.Client
	// Logger receives debug/warn records. Nil discards. No record ever contains
	// the token, the request URL or the message text.
	Logger *slog.Logger
	// Limits tunes RateLimits.
	Limits RateLimitOptions
}

// Provider is the Telegram adapter. It is safe for concurrent use.
type Provider struct {
	base   string
	client *http.Client
	log    *slog.Logger
	limits RateLimitOptions
	now    func() time.Time // test seam
	// lookups remembers getChat answers of destination listings.
	lookups lookupCache
}

// New validates opts and builds the provider.
func New(opts Options) (*Provider, error) {
	base := opts.APIBaseURL
	if base == "" {
		base = DefaultAPIBaseURL
	}
	base, err := validateBaseURL(base)
	if err != nil {
		return nil, err
	}

	timeout := opts.HTTPTimeout
	if timeout <= 0 {
		timeout = DefaultHTTPTimeout
	}
	var client http.Client
	if opts.HTTPClient != nil {
		client = *opts.HTTPClient
	}
	if client.Transport == nil {
		if dt, ok := http.DefaultTransport.(*http.Transport); ok {
			client.Transport = dt.Clone()
		}
	}
	if client.Timeout <= 0 || client.Timeout > timeout {
		client.Timeout = timeout
	}
	// SSRF stance: a redirect is never followed, whatever the server says.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Provider{
		base:   base,
		client: &client,
		log:    log.With("component", "telegram"),
		limits: opts.Limits.withDefaults(),
		now:    time.Now,
	}, nil
}

func (o RateLimitOptions) withDefaults() RateLimitOptions {
	if o.BotPerSec <= 0 {
		o.BotPerSec = 25
	}
	if o.ChatPerSec <= 0 {
		o.ChatPerSec = 1
	}
	if o.ChatBurst <= 0 {
		o.ChatBurst = 3
	}
	if o.GroupPerMin <= 0 {
		o.GroupPerMin = 20
	}
	if o.GroupBurst <= 0 {
		o.GroupBurst = 5
	}
	return o
}

// validateBaseURL enforces: https, or http only for loopback hosts;
// no userinfo, query or fragment. It returns the URL without a trailing slash.
func validateBaseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("telegram: api base url is not a valid URL")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("telegram: api base url must be scheme://host[:port][/path] without credentials, query or fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return "", errors.New("telegram: api base url may use http only for loopback hosts")
		}
	default:
		return "", errors.New("telegram: api base url scheme must be https")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// Name implements provider.Provider.
func (*Provider) Name() string { return Name }

// MaxMessageLength implements provider.Provider.
func (*Provider) MaxMessageLength() int { return MaxMessageLength }

// ValidateConfig implements provider.Provider.
func (*Provider) ValidateConfig(cfg json.RawMessage) error {
	_, err := ParseConfig(cfg)
	return err
}

// Dialect implements provider.DialectResolver: it maps parse_mode to the render
// dialect. An invalid or empty config falls back to HTML, the default.
func (*Provider) Dialect(cfg json.RawMessage) domain.Dialect {
	c, err := ParseConfig(cfg)
	if err != nil {
		return domain.DialectTelegramHTML
	}
	return dialectOf(c.ParseMode)
}

// htmlEscaper implements the Bot API HTML rules: only these three characters
// must be escaped; the double quote is escaped as well so the output is safe
// inside attribute values.
var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// Escape implements provider.Provider for the default (HTML) dialect. It equals
// render.FormatterFor(domain.DialectTelegramHTML, nil).Escape.
func (*Provider) Escape(text string) string { return htmlEscaper.Replace(text) }

// RateLimits implements provider.RateLimited: a per-bot bucket, a
// per-chat bucket and, for groups and channels, a per-group bucket.
func (p *Provider) RateLimits(dest provider.Destination) []provider.LimitSpec {
	conn := dest.ConnectionID
	botBurst := max(int(p.limits.BotPerSec), 1)
	specs := []provider.LimitSpec{{
		Key:   "tg:bot:" + conn,
		Every: perSecond(p.limits.BotPerSec),
		Burst: botBurst,
	}}
	cfg, err := ParseConfig(dest.Config)
	if err != nil {
		return specs
	}
	specs = append(specs, provider.LimitSpec{
		Key:   "tg:chat:" + conn + ":" + cfg.ChatID,
		Every: perSecond(p.limits.ChatPerSec),
		Burst: p.limits.ChatBurst,
	})
	if cfg.isGroupLike() {
		specs = append(specs, provider.LimitSpec{
			Key:   "tg:group:" + conn + ":" + cfg.ChatID,
			Every: time.Minute / time.Duration(p.limits.GroupPerMin),
			Burst: p.limits.GroupBurst,
		})
	}
	return specs
}

func perSecond(rate float64) time.Duration {
	return time.Duration(float64(time.Second) / rate)
}

// Meta returns the registry metadata: display name, connection requirement and
// the destination form fields.
func Meta() provider.Meta {
	return provider.Meta{
		DisplayName:     "Telegram",
		NeedsConnection: true,
		Fields: []provider.FieldSpec{
			{Key: "chat_id", Label: "Chat ID", Type: "string", Required: true,
				Help: "Numeric chat id (groups and channels are negative, e.g. -1001234567890) or a public @channelusername."},
			{Key: "parse_mode", Label: "Parse mode", Type: "enum",
				Enum: []string{ParseModeHTML, ParseModeMarkdownV2, ParseModeNone}, Default: ParseModeHTML,
				Help: "Markup dialect of the message. Legacy Markdown is not supported."},
			{Key: "thread_id", Label: "Topic (thread) ID", Type: "int",
				Help: "Forum topic id (message_thread_id) for supergroups with topics."},
			{Key: "disable_web_page_preview", Label: "Disable link previews", Type: "bool", Default: "false",
				Help: "Sent as link_preview_options.is_disabled."},
		},
	}
}

// VerifyConnection implements provider.ConnectionVerifier by calling getMe. On
// success info is "@username"; failures are *provider.SendError values with no
// token in them.
func (p *Provider) VerifyConnection(ctx context.Context, secret secrets.Secret) (string, error) {
	token := secret.Reveal()
	if err := checkToken(token); err != nil {
		return "", err
	}
	resp, err := p.call(ctx, token, http.MethodGet, "getMe", nil)
	if err != nil {
		return "", err
	}
	if serr := resp.failure(); serr != nil {
		p.log.DebugContext(ctx, "telegram getme failed", "status", resp.status, "code", serr.Code)
		return "", serr
	}
	var me struct {
		Username string `json:"username"`
	}
	if !resp.decoded || json.Unmarshal(resp.body.Result, &me) != nil || me.Username == "" {
		return "", provider.Retryable(errors.New("telegram: malformed getMe response"), "telegram_malformed")
	}
	return "@" + me.Username, nil
}

// checkToken rejects tokens that are empty or contain characters that could
// alter the request path. Real tokens are digits, a colon and [A-Za-z0-9_-].
func checkToken(token string) error {
	if token == "" {
		return provider.Permanent(errors.New("telegram: connection has no bot token"), "telegram_no_token")
	}
	for _, r := range token {
		ok := r == ':' || r == '_' || r == '-' ||
			(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !ok {
			return provider.Permanent(errors.New("telegram: bot token has an invalid format"), "telegram_bad_token")
		}
	}
	return nil
}

// newRequest builds an API request. The token is in the path, so errors from
// this function are sanitised by the caller before leaving the package.
func (p *Provider) newRequest(ctx context.Context, token, httpMethod, apiMethod string, body []byte) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, httpMethod, p.base+"/bot"+token+"/"+apiMethod, rd)
	if err != nil {
		return nil, fmt.Errorf("telegram: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}
