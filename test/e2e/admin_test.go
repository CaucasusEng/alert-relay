package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
)

// devPassword is the password behind the dev bcrypt hash in harness.go.
const devPassword = "dev-password"

// plainCookies lets the cookie jar return the session cookie over http.
func plainCookies(c *config.Config) { c.Admin.CookieSecure = false }

// adminClient is a logged-in admin API client with a cookie jar and the CSRF
// token of its session.
type adminClient struct {
	t    *testing.T
	base string
	hc   *http.Client
	csrf string
}

// adminLogin logs in with the dev admin credentials over real HTTP.
func (e *Env) adminLogin() *adminClient {
	e.T.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(e.T, err)
	a := &adminClient{t: e.T, base: e.BaseURL(), hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
	code, _ := a.call(http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": devPassword})
	require.Equal(e.T, http.StatusOK, code, "login")
	code, body := a.call(http.MethodGet, "/api/v1/auth/session", nil)
	require.Equal(e.T, http.StatusOK, code)
	a.csrf, _ = body["csrf_token"].(string)
	require.NotEmpty(e.T, a.csrf)
	return a
}

// call performs one JSON request and decodes a JSON object response (nil for
// other bodies). The Origin header is the application's own base URL.
func (a *adminClient) call(method, path string, body any) (int, map[string]any) {
	a.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(a.t, err)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(a.t.Context(), method, a.base+path, rd)
	require.NoError(a.t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", a.base)
	if a.csrf != "" {
		req.Header.Set("X-CSRF-Token", a.csrf)
	}
	resp, err := a.hc.Do(req)
	require.NoError(a.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (a *adminClient) must(status int, method, path string, body any) map[string]any {
	a.t.Helper()
	code, out := a.call(method, path, body)
	require.Equal(a.t, status, code, "%s %s: %v", method, path, out)
	return out
}

// createTelegramEndpoint creates a connection and a bearer endpoint through the
// admin API (the fake Telegram is the configured API base) and returns the
// webhook path and secret. repeatSeconds 0 leaves repeat suppression off.
func (a *adminClient) createTelegramEndpoint(name string, repeatSeconds int) (path, secret, id string) {
	a.t.Helper()
	conn := a.must(http.StatusCreated, http.MethodPost, "/api/v1/connections",
		map[string]any{"provider": "telegram", "name": name + "-bot", "secret": BotToken})
	ep := map[string]any{
		"name": name, "source": "auto", "service": "telegram", "connection_id": conn["id"],
		"destination": map[string]any{"chat_id": ChatID, "parse_mode": "HTML"},
		"auth":        map[string]any{"mode": "bearer"},
	}
	if repeatSeconds > 0 {
		ep["repeat_suppress_seconds"] = repeatSeconds
	}
	out := a.must(http.StatusCreated, http.MethodPost, "/api/v1/endpoints", ep)
	e, _ := out["endpoint"].(map[string]any)
	id, _ = e["id"].(string)
	secret, _ = out["secret"].(string)
	require.NotEmpty(a.t, id)
	require.NotEmpty(a.t, secret)
	return "/webhook/telegram/" + id, secret, id
}

// deliveryStatuses lists the delivery statuses of one endpoint through the API.
func (a *adminClient) deliveryStatuses(endpointID string) []string {
	a.t.Helper()
	out := a.must(http.StatusOK, http.MethodGet, "/api/v1/deliveries?endpoint_id="+endpointID, nil)
	items, _ := out["items"].([]any)
	var got []string
	for _, it := range items {
		m, _ := it.(map[string]any)
		s, _ := m["status"].(string)
		got = append(got, s)
	}
	return got
}

func TestAdminAPI_RequiresLogin(t *testing.T) {
	e := NewEnv(t, plainCookies)
	e.Start()
	resp, err := http.Get(e.BaseURL() + "/api/v1/endpoints") //nolint:noctx // test
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// admin.enabled=false: the API is not mounted at all.
	e2 := NewEnv(t, func(c *config.Config) { c.Admin.Enabled = false })
	e2.Start()
	resp, err = http.Get(e2.BaseURL() + "/api/v1/endpoints") //nolint:noctx // test
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}

// The whole product loop through the admin API: log in, create a connection and
// an endpoint, send an Alertmanager webhook, see the Telegram message and the
// delivery in /api/v1/deliveries.
func TestAdminAPI_CreateEndpointDeliverAndList(t *testing.T) {
	e := NewEnv(t, plainCookies)
	e.Start()
	a := e.adminLogin()
	path, secret, id := a.createTelegramEndpoint("via-api", 0)

	r := e.Send(Webhook{Path: path, Secret: secret, Body: amFixture(t, "v4_firing.json")})
	require.Equal(t, http.StatusAccepted, r.Status, r.String())
	waitTelegram(t, e, 1)
	sends := e.TG.Sends()
	require.Len(t, sends, 1)
	assert.Contains(t, e.TG.Texts()[0], "HighCPU")

	Eventually(t, func() bool {
		s := a.deliveryStatuses(id)
		return len(s) == 1 && s[0] == "delivered"
	}, "delivery never listed as delivered through /api/v1/deliveries")

	// A wrong secret is still refused for an API-created endpoint.
	bad := e.Send(Webhook{Path: path, Secret: "wrong-secret", Body: amFixture(t, "v4_firing.json")})
	assert.Equal(t, http.StatusUnauthorized, bad.Status)

	// Editing through the API invalidates the ingest cache at once: a disabled
	// endpoint stops accepting without a restart.
	a.must(http.StatusOK, http.MethodPatch, "/api/v1/endpoints/"+id, map[string]any{"enabled": false})
	off := e.Send(Webhook{Path: path, Secret: secret, Body: distinctFiring(t, 1)})
	assert.GreaterOrEqual(t, off.Status, 400, off.String())
	assert.Less(t, off.Status, 500)
}

func TestAdminAPI_MuteRuleSuppressesDelivery(t *testing.T) {
	e := NewEnv(t, plainCookies)
	e.Start()
	a := e.adminLogin()
	path, secret, id := a.createTelegramEndpoint("muted", 0)
	a.must(http.StatusCreated, http.MethodPost, "/api/v1/endpoints/"+id+"/rules", map[string]any{
		"name": "mute-highcpu", "action": "mute",
		"match": map[string]any{"conditions": []map[string]any{{"field": "label.alertname", "op": "eq", "value": "HighCPU"}}},
	})

	muted := e.Send(Webhook{Path: path, Secret: secret, Body: amFixture(t, "v4_firing.json")})
	require.Contains(t, []int{http.StatusOK, http.StatusAccepted}, muted.Status, muted.String())

	// A different alert is not muted. Once it is delivered the muted one has had
	// every chance to be sent, and has not been.
	other := bytes.ReplaceAll(distinctFiring(t, 7), []byte("HighCPU"), []byte("DiskFull"))
	r := e.Send(Webhook{Path: path, Secret: secret, Body: other})
	require.Equal(t, http.StatusAccepted, r.Status, r.String())
	waitTelegram(t, e, 1)
	Eventually(t, func() bool {
		s := a.deliveryStatuses(id)
		return len(s) == 2
	}, "expected one muted and one delivered row")
	texts := e.TG.Texts()
	require.Len(t, texts, 1)
	assert.Contains(t, texts[0], "DiskFull")
	assert.NotContains(t, texts[0], "HighCPU")
	// The stub sees the message before the row leaves "leased"; wait for the
	// settled statuses instead of reading the transient one.
	Eventually(t, func() bool {
		s := a.deliveryStatuses(id)
		return len(s) == 2 && assert.ObjectsAreEqual([]string{"delivered", "muted"}, sortedCopy(s))
	}, "expected one muted and one delivered row to settle")
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestAdminAPI_RepeatSuppression(t *testing.T) {
	e := NewEnv(t, plainCookies)
	e.Start()
	a := e.adminLogin()
	path, secret, id := a.createTelegramEndpoint("repeat", 300)

	first := e.Send(Webhook{Path: path, Secret: secret, Body: amFixture(t, "v4_firing.json")})
	require.Equal(t, http.StatusAccepted, first.Status, first.String())
	waitTelegram(t, e, 1)

	// Same alert state in another notification (a different group key, so the
	// retry-idempotency key differs): suppressed, not sent.
	again := bytes.ReplaceAll(amFixture(t, "v4_firing.json"), []byte(`{}:{alertname=\"HighCPU\"}`), []byte(`{}:{alertname=\"HighCPU\"}-b`))
	require.NotEqual(t, amFixture(t, "v4_firing.json"), again)
	second := e.Send(Webhook{Path: path, Secret: secret, Body: again})
	require.Contains(t, []int{http.StatusOK, http.StatusAccepted}, second.Status, second.String())
	Eventually(t, func() bool { return len(a.deliveryStatuses(id)) == 2 }, "suppressed row never appeared")
	Eventually(t, func() bool {
		return assert.ObjectsAreEqual([]string{"delivered", "suppressed"}, sortedCopy(a.deliveryStatuses(id)))
	}, "expected one delivered and one suppressed row to settle")
	assert.Len(t, e.TG.Texts(), 1, "the repeat must not be sent")

	// The resolved notification is a new state and is delivered.
	res := e.Send(Webhook{Path: path, Secret: secret, Body: amFixture(t, "v4_resolved.json")})
	require.Equal(t, http.StatusAccepted, res.Status, res.String())
	waitTelegram(t, e, 2)
}

// With WhatsApp enabled (the real provider over the real whatsmeow store, no
// phone linked) the provider is registered and its admin routes are mounted; an
// open SSE stream does not hold the shutdown back.
func TestWhatsAppEnabled_AdminStatusAndShutdownWithOpenStream(t *testing.T) {
	e := NewEnv(t, plainCookies, func(c *config.Config) {
		c.WhatsApp.Enabled = true
		c.Server.ShutdownTimeout = 10 * time.Second
	})
	e.Start()
	a := e.adminLogin()

	status := a.must(http.StatusOK, http.MethodGet, "/api/v1/whatsapp/status", nil)
	assert.Equal(t, false, status["paired"], "nothing is linked in a fresh database")
	assert.NotEmpty(t, status["state"])

	meta := a.must(http.StatusOK, http.MethodGet, "/api/v1/meta", nil)
	assert.Contains(t, marshal(t, meta), `"whatsapp"`)

	// Open the pairing event stream and keep it open across the shutdown.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, a.base+"/api/v1/whatsapp/events", nil)
	require.NoError(t, err)
	resp, err := a.hc.Do(req) //nolint:bodyclose // closed below
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	t.Cleanup(func() { _ = resp.Body.Close() })

	start := time.Now()
	require.NoError(t, e.Stop())
	assert.Less(t, time.Since(start), 3*time.Second, "shutdown must not wait for the SSE stream until the deadline")
}

func TestWhatsAppDisabled_RoutesAreAbsent(t *testing.T) {
	e := NewEnv(t, plainCookies)
	e.Start()
	a := e.adminLogin()
	code, _ := a.call(http.MethodGet, "/api/v1/whatsapp/status", nil)
	assert.Equal(t, http.StatusNotFound, code)
}

func TestShutdown_CompletesWithinConfiguredTimeoutWithTrafficAndAdmin(t *testing.T) {
	e := NewEnv(t, plainCookies, func(c *config.Config) { c.Server.ShutdownTimeout = 6 * time.Second })
	e.Start()
	a := e.adminLogin()
	path, secret, _ := a.createTelegramEndpoint("shutdown", 0)
	for i := range 5 {
		r := e.Send(Webhook{Path: path, Secret: secret, Body: distinctFiring(t, 100+i)})
		require.Equal(t, http.StatusAccepted, r.Status, r.String())
	}
	start := time.Now()
	require.NoError(t, e.Stop())
	assert.Less(t, time.Since(start), 6*time.Second)
	// The deliveries that were accepted before the shutdown are settled (sent or
	// still pending for the next start), never left leased.
	st := e.OpenStopped()
	for _, d := range deliveriesOf(t, st, mustEndpointID(t, path)) {
		assert.NotEqual(t, "leased", string(d.Status))
	}
}

func mustEndpointID(t *testing.T, path string) string {
	t.Helper()
	id, ok := strings.CutPrefix(path, "/webhook/telegram/")
	require.True(t, ok)
	return id
}

func marshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}
