package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/provider/telegram"
)

// stubWA is a WhatsApp provider that is a DestinationLister and nothing else.
type stubWA struct {
	mu    sync.Mutex
	calls int
	res   provider.DestinationResult
	err   error
}

func (*stubWA) Name() string                             { return "whatsapp" }
func (*stubWA) ValidateConfig(json.RawMessage) error     { return nil }
func (*stubWA) DefaultTemplate(domain.SourceKind) string { return "{{ .Status }}" }
func (*stubWA) MaxMessageLength() int                    { return 4096 }
func (*stubWA) Escape(s string) string                   { return s }
func (*stubWA) Send(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
	return provider.Result{}, nil
}

func (s *stubWA) ListDestinations(context.Context, provider.DestinationRequest) (provider.DestinationResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.res, s.err
}

func (s *stubWA) set(res provider.DestinationResult, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.res, s.err = res, err
}

func (s *stubWA) callCount() int { s.mu.Lock(); defer s.mu.Unlock(); return s.calls }

// botAPI is a fake Telegram Bot API for listings.
type botAPI struct {
	srv *httptest.Server
	mu  sync.Mutex

	updatesStatus int
	updatesBody   string
	chatBody      string
	paths         []string
	bodies        []string
}

func newDestBotAPI(t *testing.T) *botAPI {
	t.Helper()
	b := &botAPI{
		updatesStatus: 200,
		updatesBody:   `{"ok":true,"result":[]}`,
		chatBody:      `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`,
	}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.paths = append(b.paths, r.URL.Path)
		b.bodies = append(b.bodies, string(raw))
		status, body := 200, `{"ok":true,"result":true}`
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			status, body = b.updatesStatus, b.updatesBody
		case strings.HasSuffix(r.URL.Path, "/getChat"):
			status, body = 200, b.chatBody
			if strings.Contains(b.chatBody, `"ok":false`) {
				status = 400
			}
		}
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *botAPI) count(method string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, p := range b.paths {
		if strings.HasSuffix(p, "/"+method) {
			n++
		}
	}
	return n
}

func (b *botAPI) sawToken(tok string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.paths {
		if strings.Contains(p, "/bot"+tok+"/") {
			return true
		}
	}
	return false
}

func (b *botAPI) set(updatesStatus int, updatesBody string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.updatesStatus, b.updatesBody = updatesStatus, updatesBody
}

type destEnv struct {
	*env
	wa  *stubWA
	bot *botAPI
}

// newDestEnv wires the real Telegram provider (against a fake Bot API) and a
// WhatsApp stub into the service.
func newDestEnv(t *testing.T, noWhatsApp ...bool) *destEnv {
	t.Helper()
	bot := newDestBotAPI(t)
	wa := &stubWA{}
	tg, err := telegram.New(telegram.Options{APIBaseURL: bot.srv.URL, HTTPTimeout: 5 * time.Second})
	require.NoError(t, err)
	e := newEnv(t, func(d *Deps) {
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(tg, telegram.Meta()))
		if len(noWhatsApp) == 0 || !noWhatsApp[0] {
			require.NoError(t, reg.Register(wa, provider.Meta{DisplayName: "WhatsApp"}))
		}
		d.Providers = reg
	})
	return &destEnv{env: e, wa: wa, bot: bot}
}

func (d *destEnv) wlist(t *testing.T, q string, refresh bool) DestinationList {
	t.Helper()
	res, err := d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "whatsapp", Q: q, Refresh: refresh})
	require.NoError(t, err)
	return res
}

func (d *destEnv) tlist(t *testing.T, connID, q string, refresh bool) DestinationList {
	t.Helper()
	res, err := d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "telegram", ConnectionID: connID, Q: q, Refresh: refresh})
	require.NoError(t, err)
	return res
}

func info(value string, kind provider.DestinationKind, name, detail string) provider.DestinationInfo {
	return provider.DestinationInfo{Value: value, Kind: kind, Name: name, Detail: detail}
}

func values(l DestinationList) []string {
	out := make([]string, 0, len(l.Items))
	for _, it := range l.Items {
		out = append(out, it.Value)
	}
	return out
}

func TestDestinations_SortFilterAndShape(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	d.wa.set(provider.DestinationResult{Note: "hint", Items: []provider.DestinationInfo{
		info("4915100000002", provider.DestContact, "bob", "+4915100000002"),
		info("4915100000001", provider.DestContact, "Alice", "+4915100000001"),
		info("120363000000000002@g.us", provider.DestGroup, "zeta team", "Group · 3 members"),
		info("4915100000003", provider.DestContact, "carol", "+4915100000003"),
		info("120363000000000001@g.us", provider.DestGroup, "Alpha Team", "Group"),
		info("4915100000003", provider.DestContact, "carol again", "dup value"),
	}}, nil)

	res := d.wlist(t, "", false)
	assert.Equal(t, []string{
		"120363000000000001@g.us", "120363000000000002@g.us", // groups first, by name case-insensitive
		"4915100000001", "4915100000002", "4915100000003",
	}, values(res))
	assert.False(t, res.Cached)
	assert.Equal(t, "hint", res.Note)
	assert.Equal(t, epoch.Format(time.RFC3339), res.FetchedAt)
	assert.Equal(t, DestinationItem{Value: "4915100000001", Kind: "contact", Name: "Alice", Detail: "+4915100000001"}, res.Items[2])

	// q matches name, detail and value, case-insensitively, server side.
	assert.Equal(t, []string{"120363000000000001@g.us", "120363000000000002@g.us"}, values(d.wlist(t, "TEAM", false)))
	assert.Equal(t, []string{"4915100000002"}, values(d.wlist(t, "bob", false)))
	assert.Equal(t, []string{"4915100000003"}, values(d.wlist(t, "0000003", false)))
	assert.Equal(t, []string{"120363000000000002@g.us"}, values(d.wlist(t, "3 MEMBERS", false)))
	empty := d.wlist(t, "nothing-matches", false)
	assert.NotNil(t, empty.Items)
	out, err := json.Marshal(empty)
	require.NoError(t, err)
	assert.Contains(t, string(out), `"items":[]`)
	assert.Equal(t, 1, d.wa.callCount(), "q is a filter over the cache, not a new query")
}

func TestDestinations_JSONShape(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	d.wa.set(provider.DestinationResult{Items: []provider.DestinationInfo{info("49151", provider.DestContact, "x", "")}}, nil)
	out, err := json.Marshal(d.wlist(t, "", false))
	require.NoError(t, err)
	assert.JSONEq(t, `{"items":[{"value":"49151","kind":"contact","name":"x","detail":""}],"note":"","fetched_at":"2026-12-04T09:00:00Z","cached":false}`, string(out))
}

func TestDestinations_WhatsAppCacheAndRefreshThrottle(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	d.wa.set(provider.DestinationResult{Items: []provider.DestinationInfo{info("49151", provider.DestContact, "x", "")}}, nil)

	first := d.wlist(t, "", false)
	assert.False(t, first.Cached)
	require.Equal(t, 1, d.wa.callCount())

	d.clock.Advance(10 * time.Second)
	again := d.wlist(t, "", false)
	assert.True(t, again.Cached)
	assert.Equal(t, first.FetchedAt, again.FetchedAt)

	// refresh=1 inside 15 s of the last fetch is served from the cache.
	ref := d.wlist(t, "", true)
	assert.True(t, ref.Cached)
	assert.Equal(t, 1, d.wa.callCount())

	// After 15 s a refresh goes through ...
	d.clock.Advance(6 * time.Second)
	ref = d.wlist(t, "", true)
	assert.False(t, ref.Cached)
	assert.Equal(t, 2, d.wa.callCount())
	// ... and throttles the next one again.
	d.clock.Advance(time.Second)
	assert.True(t, d.wlist(t, "", true).Cached)
	assert.Equal(t, 2, d.wa.callCount())

	// Without refresh the cache lives 60 s.
	d.clock.Advance(40 * time.Second)
	assert.True(t, d.wlist(t, "", false).Cached)
	d.clock.Advance(20 * time.Second)
	assert.False(t, d.wlist(t, "", false).Cached)
	assert.Equal(t, 3, d.wa.callCount())
}

func TestDestinations_WhatsAppNotConnected(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	d.wa.set(provider.DestinationResult{}, provider.NotConnected("disconnected (logged_out)"))
	_, err := d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "whatsapp"})
	se := requireCode(t, err, CodeNotConnected)
	assert.Contains(t, se.Message, "Pair your phone on the WhatsApp page first")

	// Not connected is cheap and is not remembered: pairing takes effect at once.
	d.wa.set(provider.DestinationResult{Items: []provider.DestinationInfo{info("49151", provider.DestContact, "x", "")}}, nil)
	assert.Len(t, d.wlist(t, "", false).Items, 1)
}

func TestDestinations_UpstreamFailureIsGenericAndThrottled(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	d.wa.set(provider.DestinationResult{}, fmt.Errorf("whatsapp: list groups: secret-internal-detail"))
	_, err := d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "whatsapp"})
	se := requireCode(t, err, CodeProviderUnavailable)
	assert.NotContains(t, se.Message, "secret-internal-detail")
	assert.Equal(t, "WhatsApp did not answer. Try again in a moment.", se.Message)

	// Failures count against the refresh budget (ban safety).
	_, err = d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "whatsapp", Refresh: true})
	requireCode(t, err, CodeProviderUnavailable)
	assert.Equal(t, 1, d.wa.callCount())

	d.clock.Advance(16 * time.Second)
	d.wa.set(provider.DestinationResult{Items: []provider.DestinationInfo{info("49151", provider.DestContact, "x", "")}}, nil)
	assert.Len(t, d.wlist(t, "", false).Items, 1)
	assert.Equal(t, 2, d.wa.callCount())
}

func TestDestinations_Validation(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	for _, svc := range []string{"", "sms", "../etc", "TELEGRAMM"} {
		_, err := d.svc.ListDestinations(t.Context(), DestinationQuery{Service: svc})
		se := requireCode(t, err, CodeValidation)
		assert.Contains(t, se.Fields, "service", svc)
	}
	_, err := d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "telegram"})
	se := requireCode(t, err, CodeValidation)
	assert.Contains(t, se.Fields, "connection_id")

	_, err = d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "telegram", ConnectionID: "00000000-0000-0000-0000-000000000000"})
	requireCode(t, err, CodeNotFound)
	_, err = d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "telegram", ConnectionID: "not-a-uuid'; DROP TABLE connections;--"})
	requireCode(t, err, CodeNotFound)
	assert.Zero(t, d.bot.count("getUpdates"))

	off := newDestEnv(t, true)
	_, err = off.svc.ListDestinations(t.Context(), DestinationQuery{Service: "whatsapp"})
	se = requireCode(t, err, CodeValidation)
	assert.Contains(t, se.Fields["service"], "not enabled")

	// A WhatsApp listing ignores a connection_id.
	d.wa.set(provider.DestinationResult{}, nil)
	_, err = d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "WhatsApp ", ConnectionID: "ignored"})
	require.NoError(t, err)
}

func TestDestinations_TelegramUsesConnectionTokenAndEndpointChats(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	d.bot.set(200, `{"ok":true,"result":[{"update_id":1,"message":{"message_id":1,"chat":{"id":55,"type":"private","first_name":"Zed"}}}]}`)

	// The env connection has an endpoint on -1001234567890; a second connection
	// has one on -1009999999999 that must not leak into the first listing.
	_, _ = d.newEndpoint(t, "ep-a")
	other := d.newConnection(t, "other-bot", badTok)
	c := d.validCreate("ep-b")
	c.ConnectionID = other.ID
	c.Destination = raw(`{"chat_id":-1009999999999}`)
	_, _, err := d.svc.CreateEndpoint(t.Context(), c, baseURL)
	require.NoError(t, err)

	res := d.tlist(t, d.conn.ID, "", false)
	assert.ElementsMatch(t, []string{"55", "-1001234567890"}, values(res))
	assert.True(t, d.bot.sawToken(goodTok), "the stored token is decrypted and used")
	assert.False(t, d.bot.sawToken(badTok))
	assert.Contains(t, res.Note, "Send any message to your bot", "short list note")

	res2 := d.tlist(t, other.ID, "", false)
	assert.ElementsMatch(t, []string{"55", "-1009999999999"}, values(res2))
	assert.True(t, d.bot.sawToken(badTok))
	assert.Equal(t, 2, d.bot.count("getUpdates"), "one query per connection")

	// Cached per connection for 60 s; refresh is allowed after 5 s.
	assert.True(t, d.tlist(t, d.conn.ID, "", false).Cached)
	assert.True(t, d.tlist(t, d.conn.ID, "", true).Cached)
	d.clock.Advance(6 * time.Second)
	assert.False(t, d.tlist(t, d.conn.ID, "", true).Cached)
	assert.Equal(t, 3, d.bot.count("getUpdates"))

	// Rotating the token drops the cache: the next call uses the new token.
	d.clock.Advance(time.Second)
	_, err = d.svc.SetConnectionSecret(t.Context(), d.conn.ID, canaryCN)
	require.NoError(t, err)
	d.tlist(t, d.conn.ID, "", false)
	assert.True(t, d.bot.sawToken(canaryCN))
	assert.Equal(t, 4, d.bot.count("getUpdates"))
}

func TestDestinations_TelegramWebhookDegrades(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	d.bot.set(409, `{"ok":false,"error_code":409,"description":"Conflict: can't use getUpdates method while webhook is active"}`)
	d.bot.mu.Lock()
	d.bot.chatBody = `{"ok":true,"result":{"id":-1001234567890,"type":"supergroup","title":"Prod"}}`
	d.bot.mu.Unlock()
	_, _ = d.newEndpoint(t, "ep-a")

	res := d.tlist(t, d.conn.ID, "", false)
	require.Len(t, res.Items, 1)
	assert.Equal(t, "Prod", res.Items[0].Name)
	assert.Contains(t, res.Note, "webhook")
}

func TestDestinations_TelegramBadTokenAndTokenNeverLeaks(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	d.bot.set(401, `{"ok":false,"error_code":401,"description":"Unauthorized `+goodTok+`"}`)
	_, err := d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "telegram", ConnectionID: d.conn.ID})
	se := requireCode(t, err, CodeProviderUnavailable)
	assert.Contains(t, se.Message, "rejected the bot token")
	for _, s := range []string{se.Message, se.Error(), fmt.Sprintf("%+v", se.Fields), d.logs.String()} {
		assert.NotContains(t, s, goodTok)
	}
	if se.Err != nil {
		assert.NotContains(t, se.Err.Error(), goodTok)
	}

	d.clock.Advance(10 * time.Second)
	d.bot.set(500, `{"ok":false,"error_code":500,"description":"boom `+goodTok+`"}`)
	_, err = d.svc.ListDestinations(t.Context(), DestinationQuery{Service: "telegram", ConnectionID: d.conn.ID})
	se = requireCode(t, err, CodeProviderUnavailable)
	assert.Equal(t, "Telegram did not answer. Try again in a moment.", se.Message)
	assert.NotContains(t, d.logs.String(), goodTok)
	if se.Err != nil {
		assert.NotContains(t, se.Err.Error(), goodTok)
	}
}

func TestDestinations_CapsAt500AndCleansUntrustedText(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	var in []provider.DestinationInfo
	for i := range 650 {
		in = append(in, info(fmt.Sprintf("4915%09d", i), provider.DestContact, fmt.Sprintf("Person %03d", i), ""))
	}
	d.wa.set(provider.DestinationResult{Items: in}, nil)
	res := d.wlist(t, "", false)
	assert.Len(t, res.Items, 500)
	assert.Contains(t, res.Note, "first 500")
	assert.Equal(t, "Person 000", res.Items[0].Name)
	assert.Len(t, d.wlist(t, "Person 649", false).Items, 1, "q searches the whole cached list, not only the first 500")
	assert.NotContains(t, d.wlist(t, "Person 649", false).Note, "first 500")

	long := strings.Repeat("x", 300)
	d2 := newDestEnv(t)
	d2.wa.set(provider.DestinationResult{Items: []provider.DestinationInfo{
		info("49151", provider.DestContact,
			"  Ev"+string(rune(0))+"il\n\tName"+string(rune(0x202e))+"<img src=x onerror=alert(1)>"+string(rune(0x200b))+"  ", "a\r\nb"),
		info("49152", provider.DestContact, long, long),
		info("49153", provider.DestContact, "", ""),
		info("", provider.DestContact, "no value", ""),
		info("bad\nvalue", provider.DestContact, "ctrl value", ""),
		info(strings.Repeat("9", 200), provider.DestContact, "long value", ""),
	}}, nil)
	got := d2.wlist(t, "", false)
	require.Len(t, got.Items, 3)
	by := map[string]DestinationItem{}
	for _, it := range got.Items {
		by[it.Value] = it
	}
	assert.Equal(t, "Evil Name<img src=x onerror=alert(1)>", by["49151"].Name, "controls and bidi overrides removed, nothing HTML-escaped")
	assert.Equal(t, "a b", by["49151"].Detail)
	assert.Len(t, []rune(by["49152"].Name), 100)
	assert.Len(t, []rune(by["49152"].Detail), 100)
	assert.Equal(t, "49153", by["49153"].Name, "empty name falls back to the value")
}

func TestDestinations_ConcurrentCallsShareOneQuery(t *testing.T) {
	t.Parallel()
	d := newDestEnv(t)
	d.wa.set(provider.DestinationResult{Items: []provider.DestinationInfo{info("49151", provider.DestContact, "x", "")}}, nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, err := d.svc.ListDestinations(context.Background(), DestinationQuery{Service: "whatsapp", Refresh: true})
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	assert.Equal(t, 1, d.wa.callCount())
}
