package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/testutil"
)

const firingFingerprint = "7a3c91d5e02b48f6"

// amFixture loads testdata/alertmanager/<name>.json.
func amFixture(t *testing.T, name string) []byte {
	t.Helper()
	return testutil.Fixture(t, "alertmanager/"+name)
}

// distinctFiring returns the firing fixture with a fingerprint derived from n,
// so every n yields a different idempotency key.
func distinctFiring(t *testing.T, n int) []byte {
	t.Helper()
	return bytes.ReplaceAll(amFixture(t, "v4_firing"), []byte(firingFingerprint), []byte(fmt.Sprintf("%016x", n+1)))
}

// waitTelegram waits (on a notification, not a timer) until the fake Telegram
// received n requests.
func waitTelegram(t *testing.T, e *Env, n int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	require.NoError(t, e.TG.WaitForRequests(ctx, n))
}

// accepted decodes the 202/200 body of the ingest handler.
type ingestReply struct {
	Status     string `json:"status"`
	RequestID  string `json:"request_id"`
	Deliveries int    `json:"deliveries"`
	Error      string `json:"error"`
}

func decode(t *testing.T, r testutil.Response) ingestReply {
	t.Helper()
	var out ingestReply
	r.JSON(t, &out)
	return out
}

func TestSlice_FixturesDeliverTheGoldenMessage(t *testing.T) {
	t.Parallel()
	sliceFixturesDeliverTheGoldenMessage(t, func(*testing.T) []Tune { return nil })
}

// sliceFixturesDeliverTheGoldenMessage is the golden scenario for any database:
// tunes(t) returns the Tune list of one subtest (for example Postgres(t)).
func sliceFixturesDeliverTheGoldenMessage(t *testing.T, tunes func(*testing.T) []Tune) {
	t.Helper()
	for _, name := range []string{"v4_firing", "v4_resolved", "grouped"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := NewEnv(t, tunes(t)...)
			e.Start()

			resp := e.Post(amFixture(t, name))
			require.Equal(t, http.StatusAccepted, resp.Status, resp.String())
			reply := decode(t, resp)
			assert.Equal(t, "accepted", reply.Status)
			assert.NotEmpty(t, resp.Header.Get("X-Request-Id"))
			assert.Equal(t, reply.RequestID, resp.Header.Get("X-Request-Id"))

			waitTelegram(t, e, 1)
			sends := e.TG.Sends()
			require.Len(t, sends, 1)
			s := sends[0]
			assert.Equal(t, BotToken, s.Token)
			assert.Equal(t, ChatID, s.ChatID)
			assert.Equal(t, "HTML", s.ParseMode)
			assert.Equal(t, testutil.Golden(t, "telegram/alertmanager/"+name), s.Text, "the Telegram text equals the golden message")

			id := e.OnlyDelivery()
			d, attempts := e.WaitStatus(id, domain.DeliveryDelivered)
			assert.Equal(t, "telegram", d.Provider)
			assert.Equal(t, e.Seed.ConnectionID, d.ConnectionID)
			assert.Equal(t, domain.SourceAlertmanager, d.Source)
			assert.Equal(t, testutil.Golden(t, "telegram/alertmanager/"+name), d.Message)
			assert.Equal(t, reply.RequestID, d.RequestID)
			assert.NotEmpty(t, d.ProviderMessageID)
			assert.False(t, d.DeliveredAt.IsZero())
			assert.Zero(t, d.Attempts, "a first-try success counts no failed attempt")
			require.Len(t, attempts, 1)
			assert.Equal(t, domain.AttemptOK, attempts[0].Outcome)
			assert.Equal(t, 1, attempts[0].AttemptNo)

			reqs := e.Requests()
			require.Len(t, reqs, 1)
			r := reqs[0]
			assert.Equal(t, reply.RequestID, r.ID)
			assert.Equal(t, domain.RequestAccepted, r.Outcome)
			assert.Equal(t, http.StatusAccepted, r.HTTPStatus)
			assert.Equal(t, domain.SourceAlertmanager, r.SourceDetected)
			assert.Equal(t, "alertmanager-v4", r.Format)
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Equal(t, testutil.UserAgentAlertmanager, r.UserAgent)
			assert.Positive(t, r.AlertCount)
		})
	}
}

func TestSlice_IdenticalRetryIsADuplicate(t *testing.T) {
	t.Parallel()
	sliceIdenticalRetryIsADuplicate(t)
}

func sliceIdenticalRetryIsADuplicate(t *testing.T, tunes ...Tune) {
	t.Helper()
	e := NewEnv(t, tunes...)
	e.Start()
	body := amFixture(t, "v4_firing")

	first := e.Post(body)
	require.Equal(t, http.StatusAccepted, first.Status)
	waitTelegram(t, e, 1)
	e.WaitStatus(e.OnlyDelivery(), domain.DeliveryDelivered)

	dup := e.Post(body)
	require.Equal(t, http.StatusOK, dup.Status, dup.String())
	assert.Equal(t, "duplicate", decode(t, dup).Status)

	// A different alert flushes the queue: had the retry produced a message, it
	// would already be among the Telegram requests before this one.
	resolved := e.Post(amFixture(t, "v4_resolved"))
	require.Equal(t, http.StatusAccepted, resolved.Status)
	waitTelegram(t, e, 2)
	assert.Equal(t, []string{
		testutil.Golden(t, "telegram/alertmanager/v4_firing"),
		testutil.Golden(t, "telegram/alertmanager/v4_resolved"),
	}, e.TG.Texts(), "exactly one Telegram message per distinct alert")

	reqs := e.Requests()
	require.Len(t, reqs, 3)
	byID := map[string]domain.RequestLog{}
	for _, r := range reqs {
		byID[r.ID] = r
	}
	assert.Equal(t, domain.RequestAccepted, byID[decode(t, first).RequestID].Outcome)
	dupRow := byID[decode(t, dup).RequestID]
	assert.Equal(t, domain.RequestDuplicate, dupRow.Outcome, "the retry is logged as duplicate")
	assert.Equal(t, http.StatusOK, dupRow.HTTPStatus)
	assert.Len(t, e.Deliveries(), 2, "the duplicate inserted no delivery row")
}

func TestSlice_RejectsBadRequestsBeforeDelivering(t *testing.T) {
	t.Parallel()
	e := NewEnv(t, func(c *config.Config) {
		c.Ingest.MaxBodyBytes = 1024
		c.Ingest.RequireContentType = true
	})
	e.Start()
	good := amFixture(t, "v4_firing")
	huge := []byte(`{"pad":"` + strings.Repeat("x", 4096) + `"}`)
	unknown := "/webhook/telegram/00000000000000000000000000000000"
	wrongService := "/webhook/whatsapp/" + e.Seed.EndpointID

	tests := []struct {
		name   string
		w      Webhook
		status int
		errMsg string
	}{
		{"wrong secret", Webhook{Secret: "not-the-secret", Body: good}, 401, "unauthorized"},
		{"no credentials", Webhook{NoAuth: true, Body: good}, 401, "unauthorized"},
		{"wrong content type", Webhook{ContentType: "text/plain", Body: good}, 415, "unsupported media type"},
		{"missing content type", Webhook{ContentType: "-", Body: good}, 415, "unsupported media type"},
		{"body too large", Webhook{Body: huge}, 413, "payload too large"},
		{"not json", Webhook{Body: []byte(`{not json`)}, 400, "invalid request"},
		{"empty body", Webhook{Body: []byte(``)}, 400, "invalid request"},
		{"custom payload", Webhook{Body: []byte(`{"hello":"world","n":1}`)}, 422, "unprocessable payload"},
		{"method not allowed", Webhook{Method: http.MethodGet}, 405, "method not allowed"},
		{"unknown endpoint", Webhook{Path: unknown, Body: good}, 404, "not found"},
		{"wrong service", Webhook{Path: wrongService, Body: good}, 404, "not found"},
	}
	var notFoundBodies []string
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := e.Send(tc.w)
			require.Equal(t, tc.status, resp.Status, resp.String())
			assert.Equal(t, tc.errMsg, decode(t, resp).Error)
			assert.JSONEq(t, `{"error":"`+tc.errMsg+`"}`, resp.String(), "generic body, nothing echoed")
			assert.NotContains(t, resp.String(), tc.w.Secret+"x")
			if tc.status == 405 {
				assert.Contains(t, resp.Header.Get("Allow"), "POST")
			}
			if tc.status == 401 {
				assert.Empty(t, resp.Header.Get("WWW-Authenticate"), "only basic-mode endpoints challenge")
			}
			if tc.status == 404 {
				notFoundBodies = append(notFoundBodies, resp.String())
			}
		})
	}
	require.Len(t, notFoundBodies, 2)
	assert.Equal(t, notFoundBodies[0], notFoundBodies[1], "unknown id and wrong service answer identically")

	assert.Empty(t, e.TG.Requests(), "no rejected request reached Telegram")
	assert.Empty(t, e.Deliveries())

	// The authenticated requests that failed in the pipeline are in the request log.
	outcomes := map[domain.RequestOutcome]int{}
	for _, r := range e.Requests() {
		outcomes[r.Outcome]++
		assert.NotEqual(t, domain.RequestAccepted, r.Outcome)
	}
	assert.Equal(t, 1, outcomes[domain.RequestUnrecognized], "custom payload logged as unrecognized: %v", outcomes)
	assert.GreaterOrEqual(t, outcomes[domain.RequestInvalid], 1, "unparseable JSON logged as invalid: %v", outcomes)
	for _, r := range e.Requests() {
		if r.Outcome == domain.RequestUnrecognized {
			assert.Equal(t, http.StatusUnprocessableEntity, r.HTTPStatus)
			assert.NotEmpty(t, r.ID)
		}
	}
}

func TestSlice_DisabledEndpointIsNotFound(t *testing.T) {
	t.Parallel()
	e := NewEnv(t)
	e.Start()
	body := amFixture(t, "v4_firing")

	missing := e.Send(Webhook{Path: "/webhook/telegram/00000000000000000000000000000000", Body: body})
	ep, err := e.Store().Endpoints().Get(t.Context(), e.Seed.EndpointID)
	require.NoError(t, err)
	ep.Enabled = false
	require.NoError(t, e.Store().Endpoints().Update(t.Context(), ep))
	e.Runner().InvalidateEndpoint(ep.ID)

	resp := e.Post(body)
	require.Equal(t, http.StatusNotFound, resp.Status)
	assert.Equal(t, missing.String(), resp.String(), "disabled looks exactly like unknown")

	ep.Enabled = true
	require.NoError(t, e.Store().Endpoints().Update(t.Context(), ep))
	e.Runner().InvalidateEndpoint(ep.ID)
	require.Equal(t, http.StatusAccepted, e.Post(body).Status, "re-enabling restores service")
	waitTelegram(t, e, 1)
}

func TestSlice_BackpressureAnswers503WithRetryAfter(t *testing.T) {
	t.Parallel()
	sliceBackpressureAnswers503(t)
}

func sliceBackpressureAnswers503(t *testing.T, tunes ...Tune) {
	t.Helper()
	e := NewEnv(t, withTunes(tunes, func(c *config.Config) {
		c.Queue.MaxDepth = 10
		c.Queue.RetryAfter = 7 * time.Second
	})...)
	// Every send is throttled for an hour, so accepted rows stay in the queue.
	for range 40 {
		e.TG.Script(testutil.TGRateLimited(3600))
	}
	e.Start()

	var shed testutil.Response
	accepted := 0
	for i := 0; i < 40 && shed.Status == 0; i++ {
		resp := e.Post(distinctFiring(t, i))
		switch resp.Status {
		case http.StatusAccepted:
			accepted++
		case http.StatusServiceUnavailable:
			shed = resp
		default:
			t.Fatalf("unexpected status %d: %s", resp.Status, resp.String())
		}
		if i >= 10 && shed.Status == 0 {
			// The depth gauge refreshes on the claimer's schedule; give it a moment.
			Eventually(t, func() bool { return e.Runner().Queue().Depth() >= 10 }, "queue depth never reached max_depth")
		}
	}
	require.NotZero(t, shed.Status, "no request was shed")
	assert.GreaterOrEqual(t, accepted, 10)
	assert.Equal(t, "7", shed.Header.Get("Retry-After"))
	assert.JSONEq(t, `{"error":"service unavailable"}`, shed.String())
}

// telegramScenario boots an app, scripts Telegram, posts the firing fixture and
// returns the (only) delivery id.
func telegramScenario(t *testing.T, tunes []Tune, script ...testutil.TelegramStep) (*Env, string) {
	t.Helper()
	e := NewEnv(t, tunes...)
	e.TG.Script(script...)
	e.Start()
	resp := e.Post(amFixture(t, "v4_firing"))
	require.Equal(t, http.StatusAccepted, resp.Status, resp.String())
	return e, e.OnlyDelivery()
}

// withTunes returns tunes followed by the scenario's own extra tunes.
func withTunes(tunes []Tune, extra ...Tune) []Tune {
	return append(slices.Clone(tunes), extra...)
}

func outcomes(attempts []domain.Attempt) []domain.AttemptOutcome {
	out := make([]domain.AttemptOutcome, len(attempts))
	for i, a := range attempts {
		out[i] = a.Outcome
	}
	return out
}

func TestSlice_TelegramRateLimitDefersWithoutBurningAttempts(t *testing.T) {
	t.Parallel()
	sliceTelegramRateLimitDefers(t)
}

func sliceTelegramRateLimitDefers(t *testing.T, tunes ...Tune) {
	t.Helper()
	e, id := telegramScenario(t, tunes, testutil.TGRateLimited(1))
	d, attempts := e.WaitStatus(id, domain.DeliveryDelivered)

	assert.Zero(t, d.Attempts, "a provider 429 is a deferral, not a counted failure")
	assert.Equal(t, []domain.AttemptOutcome{domain.AttemptRateLimited, domain.AttemptOK}, outcomes(attempts))
	assert.Equal(t, 429, attempts[0].HTTPStatus)
	sends := e.TG.Sends()
	require.Len(t, sends, 2)
	assert.Equal(t, sends[0].Text, sends[1].Text, "the same message is retried")
}

func TestSlice_TelegramServerErrorRetriesWithBackoff(t *testing.T) {
	t.Parallel()
	sliceTelegramServerErrorRetries(t)
}

func sliceTelegramServerErrorRetries(t *testing.T, tunes ...Tune) {
	t.Helper()
	e, id := telegramScenario(t, tunes, testutil.TGServerError(502), testutil.TGServerError(500))
	d, attempts := e.WaitStatus(id, domain.DeliveryDelivered)

	assert.Equal(t, 2, d.Attempts, "each 5xx is a counted failure")
	assert.Equal(t, []domain.AttemptOutcome{domain.AttemptRetry, domain.AttemptRetry, domain.AttemptOK}, outcomes(attempts))
	assert.Len(t, e.TG.Sends(), 3)
	assert.Empty(t, d.DeadReason)
}

func TestSlice_TelegramPermanentErrorsDeadLetter(t *testing.T) {
	t.Parallel()
	slicePermanentErrors(t, func(*testing.T) []Tune { return nil })
}

// slicePermanentErrors runs the permanent-error table; tunes(t) is the Tune
// list of one subtest (for example Redis(t)).
func slicePermanentErrors(t *testing.T, tunes func(*testing.T) []Tune) {
	t.Helper()
	tests := []struct {
		name string
		step testutil.TelegramStep
		code int
	}{
		{"403 bot blocked", testutil.TGError(403, "Forbidden: bot was blocked by the user"), 403},
		{"400 chat not found", testutil.TGChatNotFound(), 400},
		{"401 bad token", testutil.TGError(401, "Unauthorized"), 401},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, id := telegramScenario(t, tunes(t), tc.step)
			d, attempts := e.WaitStatus(id, domain.DeliveryDead)
			assert.Equal(t, "permanent", d.DeadReason)
			assert.Equal(t, "permanent", d.LastErrorKind)
			require.Len(t, attempts, 1)
			assert.Equal(t, domain.AttemptPermanent, attempts[0].Outcome)
			assert.Equal(t, tc.code, attempts[0].HTTPStatus)
			assert.Len(t, e.TG.Sends(), 1, "a permanent failure is never retried")
			st, err := e.Store().Outbox().Stats(t.Context())
			require.NoError(t, err)
			assert.Equal(t, int64(1), st.Dead)
		})
	}
}

func TestSlice_TelegramRepeatedFailuresExhaust(t *testing.T) {
	t.Parallel()
	sliceTelegramRepeatedFailuresExhaust(t)
}

func sliceTelegramRepeatedFailuresExhaust(t *testing.T, tunes ...Tune) {
	t.Helper()
	steps := make([]testutil.TelegramStep, 10)
	for i := range steps {
		steps[i] = testutil.TGServerError(503)
	}
	e, id := telegramScenario(t, withTunes(tunes, func(c *config.Config) { c.Queue.MaxAttempts = 2 }), steps...)
	d, attempts := e.WaitStatus(id, domain.DeliveryDead)
	assert.Equal(t, "exhausted", d.DeadReason)
	assert.Equal(t, 2, d.Attempts)
	assert.Equal(t, []domain.AttemptOutcome{domain.AttemptRetry, domain.AttemptExhausted}, outcomes(attempts))
	assert.Len(t, e.TG.Sends(), 2)
}

func TestSlice_TelegramMarkupRejectedFallsBackToPlainText(t *testing.T) {
	t.Parallel()
	sliceTelegramMarkupFallback(t)
}

func sliceTelegramMarkupFallback(t *testing.T, tunes ...Tune) {
	t.Helper()
	e, id := telegramScenario(t, tunes, testutil.TGParseError())
	d, _ := e.WaitStatus(id, domain.DeliveryDelivered)
	assert.Zero(t, d.Attempts, "the fallback happens inside one attempt")
	sends := e.TG.Sends()
	require.Len(t, sends, 2)
	assert.Equal(t, "HTML", sends[0].ParseMode)
	assert.Empty(t, sends[1].ParseMode, "the second request is plain text")
	assert.NotContains(t, sends[1].Text, "<b>")
}

func TestSlice_TelegramChatMigrationPatchesTheDestination(t *testing.T) {
	t.Parallel()
	sliceTelegramChatMigration(t)
}

func sliceTelegramChatMigration(t *testing.T, tunes ...Tune) {
	t.Helper()
	e, id := telegramScenario(t, tunes, testutil.TGMigrated(-1009876543210))
	e.WaitStatus(id, domain.DeliveryDelivered)

	sends := e.TG.Sends()
	require.Len(t, sends, 2)
	assert.Equal(t, ChatID, sends[0].ChatID)
	assert.Equal(t, "-1009876543210", sends[1].ChatID, "the send is repeated to the migrated chat")

	Eventually(t, func() bool {
		ep, err := e.Store().Endpoints().Get(t.Context(), e.Seed.EndpointID)
		if err != nil {
			return false
		}
		var dest map[string]any
		return json.Unmarshal(ep.Destination, &dest) == nil && fmt.Sprint(dest["chat_id"]) == "-1009876543210"
	}, "the endpoint destination was not patched to the migrated chat id")

	// The next alert goes straight to the new chat.
	require.Equal(t, http.StatusAccepted, e.Post(amFixture(t, "v4_resolved")).Status)
	waitTelegram(t, e, 3)
	assert.Equal(t, "-1009876543210", e.TG.Sends()[2].ChatID)
}

func TestSlice_ShutdownDrainsAnInflightSend(t *testing.T) {
	t.Parallel()
	sliceShutdownDrainsAnInflightSend(t)
}

func sliceShutdownDrainsAnInflightSend(t *testing.T, tunes ...Tune) {
	t.Helper()
	e := NewEnv(t, tunes...)
	gate := make(chan struct{})
	e.TG.Script(testutil.TGGate(gate))
	e.Start()

	require.Equal(t, http.StatusAccepted, e.Post(amFixture(t, "v4_firing")).Status)
	waitTelegram(t, e, 1) // the send is in flight and held by the gate

	e.Cancel() // SIGTERM equivalent
	select {
	case err := <-e.Done():
		t.Fatalf("Run returned while a send was still in flight: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	close(gate) // the send completes
	require.NoError(t, e.Stop())

	st := e.OpenStopped()
	ds := deliveriesOf(t, st, e.Seed.EndpointID)
	require.Len(t, ds, 1)
	assert.Equal(t, domain.DeliveryDelivered, ds[0].Status, "the drained send was settled before the store closed")
	assert.Len(t, e.TG.Sends(), 1)
}

func TestSlice_RestartCompletesAPendingDelivery(t *testing.T) {
	t.Parallel()
	sliceRestartCompletesAPendingDelivery(t)
}

func sliceRestartCompletesAPendingDelivery(t *testing.T, tunes ...Tune) {
	t.Helper()
	e := NewEnv(t, append([]Tune{func(c *config.Config) {
		c.Server.ShutdownTimeout = 5 * time.Second
		c.Queue.SendTimeout = time.Second
	}}, tunes...)...)
	// The first send never answers; the app is stopped while it is in flight.
	e.TG.Script(testutil.TGHang())
	e.Start()
	require.Equal(t, http.StatusAccepted, e.Post(amFixture(t, "v4_firing")).Status)
	waitTelegram(t, e, 1)
	require.NoError(t, e.Stop())

	st := e.OpenStopped()
	ds := deliveriesOf(t, st, e.Seed.EndpointID)
	require.Len(t, ds, 1)
	assert.Equal(t, domain.DeliveryPending, ds[0].Status, "an unfinished send leaves the row pending, not lost")
	id := ds[0].ID
	require.NoError(t, st.Close())

	e.Start() // same database file
	d, attempts := e.WaitStatus(id, domain.DeliveryDelivered)
	assert.Equal(t, testutil.Golden(t, "telegram/alertmanager/v4_firing"), d.Message)
	assert.Equal(t, domain.AttemptOK, attempts[len(attempts)-1].Outcome)
	sends := e.TG.Sends()
	require.GreaterOrEqual(t, len(sends), 2)
	assert.Equal(t, testutil.Golden(t, "telegram/alertmanager/v4_firing"), sends[len(sends)-1].Text)

	// The endpoint, connection and secret survived too: a new alert is accepted.
	require.Equal(t, http.StatusAccepted, e.Post(amFixture(t, "v4_resolved")).Status)
}

func TestSlice_SecretsNeverReachTheLogs(t *testing.T) {
	t.Parallel()
	sliceSecretsNeverReachTheLogs(t)
}

func sliceSecretsNeverReachTheLogs(t *testing.T, tunes ...Tune) {
	t.Helper()
	e := NewEnv(t, tunes...)
	// A mix of outcomes: success, retryable failure, dropped connection (whose
	// transport error would carry the token in the URL), permanent failure.
	e.TG.Script(testutil.TGOK(), testutil.TGDrop(), testutil.TGServerError(502), testutil.TGError(403, "Forbidden"))
	e.Start()

	const wrong = "wrong-secret-canary-0123456789"
	assert.Equal(t, http.StatusUnauthorized, e.Send(Webhook{Secret: wrong, Body: amFixture(t, "v4_firing")}).Status)
	for i := range 3 {
		require.Equal(t, http.StatusAccepted, e.Post(distinctFiring(t, i)).Status)
	}
	Eventually(t, func() bool {
		st, err := e.Store().Outbox().Stats(t.Context())
		return err == nil && st.Pending+st.Leased == 0 && st.Dead >= 1
	}, "the queue never settled")
	require.NoError(t, e.Stop())

	logs := e.Logs.String()
	require.NotEmpty(t, logs)
	for _, canary := range []string{e.Seed.Secret, BotToken, "AAH-fake_bot_token", strings.SplitN(BotToken, ":", 2)[1], wrong} {
		assert.NotContains(t, logs, canary, "a secret leaked into the logs")
	}
	// The record of what happened is there, without the secrets.
	assert.Contains(t, logs, `"msg":"listening"`)
	assert.Contains(t, logs, "ingest authentication failed")

	// Nor are they stored in clear text next to the delivery log.
	st := e.OpenStopped()
	for _, d := range deliveriesOf(t, st, e.Seed.EndpointID) {
		assert.NotContains(t, d.LastError, BotToken)
		assert.NotContains(t, d.Message, BotToken)
	}
	res, err := st.Requests().List(t.Context(), store.RequestFilter{EndpointID: e.Seed.EndpointID}, store.Page{Limit: 100})
	require.NoError(t, err)
	for _, r := range res.Items {
		assert.NotContains(t, r.Error, e.Seed.Secret)
	}
}
