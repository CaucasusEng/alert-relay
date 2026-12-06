package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/provider/telegram"
	"github.com/NoobforAl/alert-relay/internal/service"
)

// fakeWA is a WhatsApp provider that only lists destinations.
type fakeWA struct {
	mu  sync.Mutex
	res provider.DestinationResult
	err error
}

func (*fakeWA) Name() string                             { return "whatsapp" }
func (*fakeWA) ValidateConfig(json.RawMessage) error     { return nil }
func (*fakeWA) DefaultTemplate(domain.SourceKind) string { return "x" }
func (*fakeWA) MaxMessageLength() int                    { return 4096 }
func (*fakeWA) Escape(s string) string                   { return s }
func (*fakeWA) Send(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
	return provider.Result{}, nil
}

func (f *fakeWA) ListDestinations(context.Context, provider.DestinationRequest) (provider.DestinationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.res, f.err
}

func (f *fakeWA) set(res provider.DestinationResult, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.res, f.err = res, err
}

// fakeBot answers getUpdates with a scripted body.
type fakeBot struct {
	mu     sync.Mutex
	status int
	body   string
}

func (b *fakeBot) set(status int, body string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status, b.body = status, body
}

type destStack struct {
	*env
	wa  *fakeWA
	bot *fakeBot
}

func newDestStack(t *testing.T) *destStack {
	t.Helper()
	wa := &fakeWA{}
	bot := &fakeBot{status: 200, body: `{"ok":true,"result":[]}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		bot.mu.Lock()
		status, body := bot.status, bot.body
		bot.mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/getUpdates") {
			status, body = 400, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	tg, err := telegram.New(telegram.Options{APIBaseURL: srv.URL, HTTPTimeout: 5 * time.Second})
	require.NoError(t, err)
	e := newEnvWith(t, func(d *service.Deps) {
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(tg, telegram.Meta()))
		require.NoError(t, reg.Register(wa, provider.Meta{DisplayName: "WhatsApp"}))
		d.Providers = reg
	})
	return &destStack{env: e, wa: wa, bot: bot}
}

func destPath(params url.Values) string { return "/api/v1/destinations?" + params.Encode() }

func TestDestinations_WhatsAppRouteAndGolden(t *testing.T) {
	t.Parallel()
	s := newDestStack(t)
	s.wa.set(provider.DestinationResult{
		Note: "WhatsApp only shares people and groups your phone knows about; if someone is missing, type their number.",
		Items: []provider.DestinationInfo{
			{Value: "4915112345678", Kind: provider.DestContact, Name: "anna <b>smith</b>", Detail: "+4915112345678"},
			{Value: "120363025246125486@g.us", Kind: provider.DestGroup, Name: "Ops Team", Detail: "Group · 12 members"},
			{Value: "4915112345679", Kind: provider.DestContact, Name: "Bob", Detail: "+4915112345679"},
		},
	}, nil)

	r := s.do(call{path: destPath(url.Values{"service": {"whatsapp"}})})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	assert.Equal(t, "no-store", r.Headers.Get("Cache-Control"))
	assert.Contains(t, r.Headers.Get("Content-Type"), "application/json")
	assert.Contains(t, r.Body, "<b>smith</b>", "names are not HTML-escaped in JSON")
	golden(t, "destinations_whatsapp", r.Body)

	// Second call: from the cache; q filters server side.
	r = s.do(call{path: destPath(url.Values{"service": {"whatsapp"}, "q": {"BOB"}})})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	got := r.json(t)
	assert.Equal(t, true, got["cached"])
	assert.Len(t, got["items"], 1)

	// refresh=1 inside the throttle window is still answered from the cache.
	r = s.do(call{path: destPath(url.Values{"service": {"whatsapp"}, "refresh": {"1"}})})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	assert.Equal(t, true, r.json(t)["cached"])
}

func TestDestinations_TelegramRouteAndGolden(t *testing.T) {
	t.Parallel()
	s := newDestStack(t)
	s.bot.set(200, `{"ok":true,"result":[
	 {"update_id":1,"message":{"message_id":1,"chat":{"id":123456789,"type":"private","first_name":"Anna","last_name":"Smith","username":"anna_s"}}},
	 {"update_id":2,"channel_post":{"message_id":3,"chat":{"id":-1001111111111,"type":"channel","title":"News","username":"newsfeed"}}},
	 {"update_id":3,"my_chat_member":{"chat":{"id":-1002222222222,"type":"supergroup","title":"Ops Room"},"new_chat_member":{"status":"administrator"}}},
	 {"update_id":4,"my_chat_member":{"chat":{"id":-4444444,"type":"group","title":"Dev group"},"new_chat_member":{"status":"member"}}}]}`)

	r := s.do(call{path: destPath(url.Values{"service": {"telegram"}, "connection_id": {s.connI}})})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	assert.NotContains(t, r.Body, goodTok)
	golden(t, "destinations_telegram", r.Body)
}

func TestDestinations_ErrorStatuses(t *testing.T) {
	t.Parallel()
	s := newDestStack(t)

	// 409 not_connected for WhatsApp not paired / not connected.
	s.wa.set(provider.DestinationResult{}, provider.NotConnected("disconnected (unpaired)"))
	r := s.do(call{path: destPath(url.Values{"service": {"whatsapp"}})})
	require.Equal(t, http.StatusConflict, r.Code, r.Body)
	eb := r.errBody(t)
	assert.Equal(t, "not_connected", eb.Code)
	assert.Contains(t, eb.Message, "Pair your phone on the WhatsApp page first")
	assert.NotContains(t, r.Body, "unpaired", "provider detail is not echoed")

	// 404 unknown connection.
	r = s.do(call{path: destPath(url.Values{"service": {"telegram"}, "connection_id": {"00000000-0000-0000-0000-000000000000"}})})
	require.Equal(t, http.StatusNotFound, r.Code, r.Body)
	assert.Equal(t, "not_found", r.errBody(t).Code)

	// 422 bad service, missing connection_id, bad refresh.
	for _, q := range []url.Values{
		{},
		{"service": {"sms"}},
		{"service": {"telegram"}},
		{"service": {"whatsapp"}, "refresh": {"maybe"}},
	} {
		r = s.do(call{path: destPath(q)})
		require.Equal(t, http.StatusUnprocessableEntity, r.Code, "%v: %s", q, r.Body)
		assert.Equal(t, "validation_failed", r.errBody(t).Code)
	}

	// 502 provider_unavailable: generic text, no token, no upstream body.
	s.bot.set(500, `{"ok":false,"error_code":500,"description":"upstream-detail `+goodTok+`"}`)
	r = s.do(call{path: destPath(url.Values{"service": {"telegram"}, "connection_id": {s.connI}})})
	require.Equal(t, http.StatusBadGateway, r.Code, r.Body)
	assert.Equal(t, "provider_unavailable", r.errBody(t).Code)
	assert.NotContains(t, r.Body, goodTok)
	assert.NotContains(t, r.Body, "upstream-detail")
	assert.NotContains(t, s.logs.String(), goodTok)

	s.clock.Advance(time.Minute)
	s.bot.set(401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
	r = s.do(call{path: destPath(url.Values{"service": {"telegram"}, "connection_id": {s.connI}})})
	require.Equal(t, http.StatusBadGateway, r.Code, r.Body)
	assert.Contains(t, r.errBody(t).Message, "rejected the bot token")
	assert.NotContains(t, s.logs.String(), goodTok)
}

func TestDestinations_RequiresSession(t *testing.T) {
	t.Parallel()
	s := newDestStack(t)
	r := s.do(call{path: destPath(url.Values{"service": {"whatsapp"}}), anon: true})
	require.Equal(t, http.StatusUnauthorized, r.Code)
	assert.Equal(t, "unauthenticated", r.errBody(t).Code)
}
