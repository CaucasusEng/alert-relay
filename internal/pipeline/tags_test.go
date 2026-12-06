package pipeline

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// tagHarness is the real parser, router, suppressor and the SQLite store with
// a fake renderer, for the tag behaviour of the pipeline.
type tagHarness struct {
	t    *testing.T
	st   store.Store
	pipe Pipeline
	ep   domain.Endpoint
	n    int
	now  time.Time
}

func newTagHarness(t *testing.T, repeat time.Duration, rules ...domain.Rule) *tagHarness {
	t.Helper()
	ctx := context.Background()
	st := openSQLite(t)
	ep := testEndpoint()
	ep.ConnectionID = ""
	ep.Auth = domain.EndpointAuth{Mode: domain.AuthBearer}
	ep.RepeatSuppress = repeat
	require.NoError(t, st.Endpoints().Create(ctx, ep))
	for i, r := range rules {
		r.EndpointID, r.Position, r.Enabled = ep.ID, i, true
		require.NoError(t, st.Rules().Create(ctx, r))
	}
	h := &tagHarness{t: t, st: st, ep: ep, now: testNow}
	pipe, err := New(Deps{
		Parser:            NewParser(amRegistry(t)),
		Router:            routing.New(),
		Suppressor:        NewSuppressor(st.Repeat()),
		Renderer:          NewRenderer(RendererConfig{Engine: &fakeEngine{}, Providers: registry(t, dialectProvider{fakeProvider{"telegram"}})}),
		Store:             st,
		Now:               func() time.Time { return h.now },
		MaxAttempts:       5,
		MaxAge:            24 * time.Hour,
		IdempotencyWindow: 5 * time.Minute,
	})
	require.NoError(t, err)
	h.pipe = pipe
	return h
}

func (h *tagHarness) handle(body []byte, tags map[string]string) (Outcome, string) {
	h.t.Helper()
	h.n++
	req := testRequest(body)
	req.Endpoint = h.ep
	req.RequestID = "req-" + strconv.Itoa(h.n)
	req.ReceivedAt = h.now
	req.Tags = tags
	out, err := h.pipe.Handle(context.Background(), req)
	require.NoError(h.t, err)
	return out, req.RequestID
}

func (h *tagHarness) deliveries() []domain.Delivery {
	h.t.Helper()
	res, err := h.st.Outbox().List(context.Background(), store.DeliveryFilter{EndpointID: h.ep.ID}, store.Page{Limit: 100})
	require.NoError(h.t, err)
	return res.Items
}

func TestPipeline_TagsReachTheRequestLog(t *testing.T) {
	t.Parallel()
	h := newTagHarness(t, 0)
	starts := testNow.Add(-time.Minute)
	body := amPayload(t, starts, amAlertSpec{fp: "a", severity: "critical"})

	_, id := h.handle(body, map[string]string{"env": "prod", "team": "db"})
	got, err := h.st.Requests().Get(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod", "team": "db"}, got.Tags)

	_, id = h.handle(amPayload(t, starts.Add(time.Hour), amAlertSpec{fp: "b", severity: "critical"}), nil)
	got, err = h.st.Requests().Get(context.Background(), id)
	require.NoError(t, err)
	assert.Nil(t, got.Tags, "no tags, no stored value")
}

func TestPipeline_TagsAreOnEveryKindOfRequestRow(t *testing.T) {
	t.Parallel()
	tags := map[string]string{"env": "prod"}
	mute := domain.Rule{ID: "m", Name: "mute all", Action: domain.ActionMute}
	h := newTagHarness(t, 0, mute)

	// Muted request (a row with only terminal deliveries).
	_, id := h.handle(amPayload(t, testNow, amAlertSpec{fp: "a", severity: "info"}), tags)
	got, err := h.st.Requests().Get(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, domain.RequestMuted, got.Outcome)
	assert.Equal(t, tags, got.Tags)

	// A body that cannot be parsed still records the tags it arrived with.
	h.n++
	req := testRequest([]byte(`{not json`))
	req.Endpoint, req.RequestID, req.Tags = h.ep, "req-bad", tags
	_, err = h.pipe.Handle(context.Background(), req)
	require.Error(t, err)
	bad, err := h.st.Requests().Get(context.Background(), "req-bad")
	require.NoError(t, err)
	assert.Equal(t, domain.RequestInvalid, bad.Outcome)
	assert.Equal(t, tags, bad.Tags)
}

func TestPipeline_TagsSeparateIdempotency(t *testing.T) {
	t.Parallel()
	h := newTagHarness(t, 0)
	body := amPayload(t, testNow.Add(-time.Minute), amAlertSpec{fp: "a", severity: "critical"})

	out, _ := h.handle(body, map[string]string{"env": "prod"})
	assert.Equal(t, OutcomeAccepted, out.Kind)
	out, _ = h.handle(body, map[string]string{"env": "prod"})
	assert.Equal(t, OutcomeDuplicate, out.Kind, "the same alert with the same tags is a retry")
	out, _ = h.handle(body, map[string]string{"env": "staging"})
	assert.Equal(t, OutcomeAccepted, out.Kind, "the same alert with other tags is a new delivery")
	assert.Len(t, h.deliveries(), 2)
}

func TestPipeline_UntaggedIdempotencyIsUnchanged(t *testing.T) {
	t.Parallel()
	h := newTagHarness(t, 0)
	body := amPayload(t, testNow.Add(-time.Minute), amAlertSpec{fp: "a", severity: "critical"})
	out, _ := h.handle(body, nil)
	assert.Equal(t, OutcomeAccepted, out.Kind)
	out, _ = h.handle(body, map[string]string{})
	assert.Equal(t, OutcomeDuplicate, out.Kind, "nil and empty tags are the same untagged identity")
	assert.Len(t, h.deliveries(), 1)
}

func TestPipeline_TagsSeparateRepeatSuppressionState(t *testing.T) {
	t.Parallel()
	h := newTagHarness(t, time.Hour)
	starts := testNow.Add(-time.Minute)
	body := amPayload(t, starts, amAlertSpec{fp: "a", severity: "critical"})

	out, _ := h.handle(body, map[string]string{"env": "prod"})
	assert.Equal(t, OutcomeAccepted, out.Kind)

	// Outside the idempotency window the same alert is repeat-suppressed...
	h.now = testNow.Add(10 * time.Minute)
	out, _ = h.handle(body, map[string]string{"env": "prod"})
	assert.Equal(t, OutcomeSuppressed, out.Kind, "same alert, same tags: repeat")

	// ...but another tag value is another state and is delivered.
	out, _ = h.handle(body, map[string]string{"env": "staging"})
	assert.Equal(t, OutcomeAccepted, out.Kind, "env=staging is a separate repeat state")

	// And so is the untagged alert.
	out, _ = h.handle(body, nil)
	assert.Equal(t, OutcomeAccepted, out.Kind, "no tags is a separate repeat state")
}

func TestPipeline_TagRoutingAndPlanGroup(t *testing.T) {
	t.Parallel()
	rule := domain.Rule{
		ID: "prod", Name: "prod only", Action: domain.ActionDeliver,
		Match:               domain.Match{Conditions: []domain.Condition{{Field: "tag.env", Op: domain.OpEq, Value: "prod"}}},
		DestinationOverride: json.RawMessage(`{"chat_id":"-100"}`),
	}
	h := newTagHarness(t, 0, rule)
	body := amPayload(t, testNow.Add(-time.Minute), amAlertSpec{fp: "a", severity: "critical"})

	h.handle(body, map[string]string{"env": "prod"})
	h.handle(body, map[string]string{"env": "dev"})
	rows := h.deliveries()
	require.Len(t, rows, 2)
	names := map[string]int{}
	for _, d := range rows {
		names[d.RuleName]++
	}
	assert.Equal(t, 1, names["prod only"], "tag.env=prod hit the rule")
	assert.Equal(t, 1, names["default"], "tag.env=dev fell through to the default rule")
}
