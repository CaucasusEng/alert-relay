package testutil_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/testutil"
)

func TestFixture_LoadsFromTestdata(t *testing.T) {
	t.Parallel()
	b := testutil.Fixture(t, "alertmanager/v4_firing")
	assert.True(t, json.Valid(b))
	assert.Equal(t, b, testutil.Fixture(t, "alertmanager/v4_firing.json"), "extension is optional")

	names := testutil.FixtureNames(t, "alertmanager")
	assert.Contains(t, names, "alertmanager/v4_firing")
	for _, n := range names {
		assert.True(t, json.Valid(testutil.Fixture(t, n)), n)
	}
}

func TestFixtureHeader_PerSender(t *testing.T) {
	t.Parallel()
	am := testutil.FixtureHeader(t, "alertmanager/v4_firing")
	assert.Equal(t, "Alertmanager/0.35.1", am.Get("User-Agent"))
	assert.Equal(t, "application/json", am.Get("Content-Type"))
	assert.Equal(t, "Grafana", testutil.FixtureHeader(t, "grafana/firing").Get("User-Agent"))
}

func TestFakeClock_AdvancesOnlyWhenTold(t *testing.T) {
	t.Parallel()
	c := testutil.NewFakeClock()
	assert.True(t, c.Now().Equal(testutil.BaseTime))
	c.Advance(90 * time.Second)
	assert.Equal(t, 90*time.Second, c.Since(testutil.BaseTime))
	c.Set(testutil.BaseTime.Add(time.Hour))
	assert.True(t, c.Now().Equal(testutil.BaseTime.Add(time.Hour)))
	assert.Equal(t, testutil.BaseTime, testutil.FixedClock(testutil.BaseTime)())
	odd := time.Date(2026, 1, 2, 3, 4, 5, 123_999_999, time.FixedZone("x", 3600))
	assert.Equal(t, int64(123), testutil.TruncMS(odd).UnixMilli()%1000)
}

func TestFakeProvider_ScriptAndRecording(t *testing.T) {
	t.Parallel()
	p := testutil.NewFakeProvider("fake")
	p.Script(testutil.StepRetryable("boom"), testutil.StepRateLimited(7*time.Second), testutil.StepNotConnected("offline"),
		testutil.StepPermanent("nope"), testutil.StepOK("m-1"))
	dest := provider.Destination{EndpointID: "e1", Config: json.RawMessage(`{}`)}
	send := func() (provider.Result, error) {
		return p.Send(t.Context(), dest, provider.Message{Text: "hi", Dialect: domain.DialectPlain, DeliveryID: "d1", Attempt: 1})
	}

	_, err := send()
	kind, _ := provider.Classify(err)
	assert.Equal(t, provider.KindRetryable, kind)
	_, err = send()
	kind, after := provider.Classify(err)
	assert.Equal(t, provider.KindRateLimited, kind)
	assert.Equal(t, 7*time.Second, after)
	_, err = send()
	kind, _ = provider.Classify(err)
	assert.Equal(t, provider.KindNotConnected, kind)
	_, err = send()
	kind, _ = provider.Classify(err)
	assert.Equal(t, provider.KindPermanent, kind)
	res, err := send()
	require.NoError(t, err)
	assert.Equal(t, "m-1", res.ProviderMessageID)
	res, err = send()
	require.NoError(t, err, "the default applies once the script is exhausted")
	assert.Equal(t, "fake-msg", res.ProviderMessageID)

	assert.Equal(t, 6, p.CallCount())
	assert.Equal(t, "hi", p.Calls()[0].Msg.Text)
	assert.Equal(t, "e1", p.Calls()[0].Dest.EndpointID)
	require.NoError(t, p.WaitForCalls(t.Context(), 6))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Error(t, p.WaitForCalls(ctx, 7), "waiting for a call that never comes ends with the context")
}

func TestFakeProvider_BlockHonoursContext(t *testing.T) {
	t.Parallel()
	p := testutil.NewFakeProvider("fake")
	gate := make(chan struct{})
	p.Script(testutil.SendStep{Block: gate})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := p.Send(ctx, provider.Destination{}, provider.Message{})
		done <- err
	}()
	require.NoError(t, p.WaitForCalls(t.Context(), 1))
	cancel()
	assert.ErrorIs(t, <-done, context.Canceled)
}

func TestFakeProvider_LifecyclePairingRateLimits(t *testing.T) {
	t.Parallel()
	p := testutil.NewFakeProvider("whatsapp")
	require.NoError(t, p.Start(t.Context()))
	require.NoError(t, p.Stop(t.Context()))
	starts, stops := p.LifecycleCalls()
	assert.Equal(t, 1, starts)
	assert.Equal(t, 1, stops)

	p.SetPairing([]provider.PairingEvent{{Type: provider.PairingQR, Code: "fake-code", ExpiresIn: time.Minute}, {Type: provider.PairingSuccess}}, nil)
	ch, err := p.StartPairing(t.Context())
	require.NoError(t, err)
	var types []provider.PairingEventType
	for ev := range ch {
		types = append(types, ev.Type)
	}
	assert.Equal(t, []provider.PairingEventType{provider.PairingQR, provider.PairingSuccess}, types)

	require.NoError(t, p.Logout(t.Context()))
	assert.Equal(t, string(domain.WALoggedOut), p.Status().State)

	p.SetRateLimits(provider.LimitSpec{Key: "k", Every: time.Second, Burst: 1})
	specs := p.RateLimits(provider.Destination{EndpointID: "e"})
	require.Len(t, specs, 1)
	assert.Len(t, p.RateLimitCalls(), 1)

	require.Error(t, p.ValidateConfig(json.RawMessage(`[1]`)))
	require.NoError(t, p.ValidateConfig(json.RawMessage(`{"a":1}`)))
	assert.Equal(t, "fake:grafana", p.DefaultTemplate(domain.SourceGrafana))
}

func TestFakeTelegram_RecordsAndScripts(t *testing.T) {
	t.Parallel()
	tg := testutil.NewFakeTelegram(t)
	tg.Script(testutil.TGRateLimited(3), testutil.TGServerError(502), testutil.TGOK())
	body := []byte(`{"chat_id":-1001,"text":"hello <b>x</b>","parse_mode":"HTML","message_thread_id":7,"link_preview_options":{"is_disabled":true}}`)
	url := tg.URL() + "/botFAKE:token/sendMessage"

	r1 := testutil.PostJSON(t, url, body, nil)
	assert.Equal(t, http.StatusTooManyRequests, r1.Status)
	assert.Equal(t, "3", r1.Header.Get("Retry-After"))
	var parsed struct {
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	r1.JSON(t, &parsed)
	assert.Equal(t, 3, parsed.Parameters.RetryAfter)

	assert.Equal(t, http.StatusBadGateway, testutil.PostJSON(t, url, body, nil).Status)
	r3 := testutil.PostJSON(t, url, body, nil)
	assert.Equal(t, http.StatusOK, r3.Status)
	assert.Contains(t, r3.String(), `"message_id":1002`)

	sends := tg.Sends()
	require.Len(t, sends, 3)
	assert.Equal(t, "FAKE:token", sends[0].Token)
	assert.Equal(t, "-1001", sends[0].ChatID)
	assert.Equal(t, "HTML", sends[0].ParseMode)
	assert.Equal(t, "7", sends[0].ThreadID)
	assert.True(t, sends[0].PreviewDisable)
	assert.Equal(t, []string{"hello <b>x</b>", "hello <b>x</b>", "hello <b>x</b>"}, tg.Texts())
	require.NoError(t, tg.WaitForRequests(t.Context(), 3))
}

func TestFakeTelegram_ChatScriptTokenAndGetMe(t *testing.T) {
	t.Parallel()
	tg := testutil.NewFakeTelegram(t)
	tg.RequireToken("GOOD:token")
	tg.ScriptChat("-5", testutil.TGMigrated(-1009))

	bad := testutil.PostJSON(t, tg.URL()+"/botBAD/sendMessage", []byte(`{"chat_id":"-5","text":"x"}`), nil)
	assert.Equal(t, http.StatusUnauthorized, bad.Status)

	mig := testutil.PostJSON(t, tg.URL()+"/botGOOD:token/sendMessage", []byte(`{"chat_id":"-5","text":"x"}`), nil)
	assert.Equal(t, http.StatusBadRequest, mig.Status)
	assert.Contains(t, mig.String(), `"migrate_to_chat_id":-1009`)

	other := testutil.PostJSON(t, tg.URL()+"/botGOOD:token/sendMessage", []byte(`{"chat_id":"-6","text":"x"}`), nil)
	assert.Equal(t, http.StatusOK, other.Status, "the chat script does not leak to other chats")

	me := testutil.Get(t, tg.URL()+"/botGOOD:token/getMe", nil)
	assert.Equal(t, http.StatusOK, me.Status)
	assert.Contains(t, me.String(), "fake_bot")
}

func TestFakeTelegram_HangAndDropEndWithClientTimeout(t *testing.T) {
	t.Parallel()
	tg := testutil.NewFakeTelegram(t)
	tg.Script(testutil.TGDrop(), testutil.TGHang())
	client := &http.Client{Timeout: 300 * time.Millisecond}
	for range 2 {
		req := testutil.NewRequest(t, http.MethodPost, tg.URL()+"/botX/sendMessage", []byte(`{"chat_id":"1","text":"x"}`), nil)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		assert.Error(t, err)
	}
	assert.Len(t, tg.Requests(), 2)
}

func TestHTTPHelpers_AuthAndSignature(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "Basic dXNlcjpzZWNyZXQ=", testutil.BasicAuth("user", "secret"))
	assert.Equal(t, "Bearer s3", testutil.BearerAuth("s3"))
	body := []byte(`{"a":1}`)
	plain := testutil.HMACSignature("k", "", body)
	stamped := testutil.HMACSignature("k", "1796374800", body)
	assert.Len(t, plain, 64)
	assert.NotEqual(t, plain, stamped)
	// Known vector: HMAC-SHA256 key "key", message "The quick brown fox jumps over the lazy dog".
	assert.Equal(t, "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8",
		testutil.HMACSignature("key", "", []byte("The quick brown fox jumps over the lazy dog")))

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(r.Header.Get("X-Test")))
	})
	res := testutil.Serve(t, h, testutil.NewRequest(t, http.MethodPost, "/x", nil, http.Header{"X-Test": {"v"}}))
	assert.Equal(t, http.StatusAccepted, res.Status)
	assert.Equal(t, "v", res.String())
}

func TestFakeOutbox_PlaysAndRecords(t *testing.T) {
	t.Parallel()
	o := testutil.NewFakeOutbox()
	d := domain.Delivery{ID: "d1"}
	o.QueueClaim(d)
	got, err := o.Claim(t.Context(), store.ClaimParams{Owner: "w", Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, []domain.Delivery{d}, got)
	got, _ = o.Claim(t.Context(), store.ClaimParams{Owner: "w"})
	assert.Empty(t, got)
	assert.Len(t, o.ClaimCalls(), 2)

	require.NoError(t, o.Settle(t.Context(), store.Settlement{DeliveryID: "d1", Kind: store.SettleDelivered}))
	o.SetSettle(func(store.Settlement) error { return store.ErrLeaseLost })
	require.ErrorIs(t, o.Settle(t.Context(), store.Settlement{DeliveryID: "d1"}), store.ErrLeaseLost)
	assert.Len(t, o.Settlements(), 2)

	res, err := o.Enqueue(t.Context(), store.EnqueueBatch{Items: []store.EnqueueItem{{Delivery: d}}})
	require.NoError(t, err)
	assert.Equal(t, []string{"d1"}, res.Inserted)

	_, _, err = o.Get(t.Context(), "nope")
	require.ErrorIs(t, err, store.ErrNotFound)
	o.Put(d)
	_, _, err = o.Get(t.Context(), "d1")
	require.NoError(t, err)

	var m testutil.FakeMaintenance
	m.QueuePurgeResults(store.PurgeResult{Deliveries: 3})
	r1, _ := m.Purge(t.Context(), store.PurgeParams{BatchSize: 3})
	r2, _ := m.Purge(t.Context(), store.PurgeParams{BatchSize: 3})
	assert.Equal(t, int64(3), r1.Deliveries)
	assert.Zero(t, r2.Deliveries)
	assert.Len(t, m.PurgeCalls(), 2)
}
