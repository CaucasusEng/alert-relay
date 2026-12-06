package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/dedupe"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type rig struct {
	st      *fakeStore
	met     *fakeMetrics
	deps    Deps
	enqueue []int
}

func alerts(n int) []domain.Alert {
	out := make([]domain.Alert, n)
	for i := range out {
		out[i] = domain.Alert{
			Status:      domain.StatusFiring,
			Labels:      map[string]string{"alertname": "A", "i": itoa(i)},
			Annotations: map[string]string{},
			StartsAt:    testNow.Add(-time.Hour),
			Fingerprint: "fp" + itoa(i),
		}
	}
	return out
}

func parsedGroup(n int) Parsed {
	return Parsed{
		Group: domain.AlertGroup{
			Source: domain.SourceAlertmanager, Format: "alertmanager-v4", Status: domain.StatusFiring,
			GroupKey: "{}:{alertname=\"A\"}", Alerts: alerts(n), TruncatedAlerts: 3,
		},
		Detection: source.Detection{Source: domain.SourceAlertmanager, Outcome: "explicit"},
	}
}

func newRig(t *testing.T, mod func(r *rig)) *rig {
	t.Helper()
	r := &rig{st: newFakeStore(), met: &fakeMetrics{}}
	r.deps = Deps{
		Parser:            fakeParser{parsed: parsedGroup(2)},
		Router:            routing.New(),
		Suppressor:        NewNoopSuppressor(),
		Renderer:          fakeRenderer{},
		Store:             r.st,
		Metrics:           r.met,
		Now:               func() time.Time { return testNow },
		MaxAttempts:       7,
		MaxAge:            3 * time.Hour,
		IdempotencyWindow: 90 * time.Second,
		RetryAfter:        42 * time.Second,
		OnEnqueue:         func(n int) { r.enqueue = append(r.enqueue, n) },
	}
	if mod != nil {
		mod(r)
	}
	return r
}

func (r *rig) handle(t *testing.T, req Request) (Outcome, error) {
	t.Helper()
	p, err := New(r.deps)
	require.NoError(t, err)
	return p.Handle(context.Background(), req)
}

func TestNew_RequiresStages(t *testing.T) {
	t.Parallel()
	full := newRig(t, nil).deps
	for name, mod := range map[string]func(d *Deps){
		"parser":     func(d *Deps) { d.Parser = nil },
		"router":     func(d *Deps) { d.Router = nil },
		"suppressor": func(d *Deps) { d.Suppressor = nil },
		"renderer":   func(d *Deps) { d.Renderer = nil },
		"store":      func(d *Deps) { d.Store = nil },
	} {
		d := full
		mod(&d)
		_, err := New(d)
		require.Error(t, err, name)
	}
}

func TestHandle_AcceptedDefaultRule(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	req := testRequest([]byte(`{"x":1}`))

	out, err := r.handle(t, req)
	require.NoError(t, err)

	assert.Equal(t, OutcomeAccepted, out.Kind)
	require.Len(t, out.DeliveryIDs, 1)
	assert.Equal(t, 2, out.AlertCount)
	assert.Equal(t, "explicit", out.Detection.Outcome)
	assert.Equal(t, []int{1}, r.enqueue, "OnEnqueue reports the pending rows")
	assert.True(t, r.met.has("detect:explicit"))
	assert.True(t, r.met.has("render_duration:telegram"))

	b := r.st.outbox.last(t)
	assert.Equal(t, testNow, b.Now)
	assert.Equal(t, 90*time.Second, b.IdempotencyWindow)
	require.Len(t, b.Items, 1)

	d := b.Items[0].Delivery
	assert.Equal(t, out.DeliveryIDs[0], d.ID)
	assert.Equal(t, "ep1", d.EndpointID)
	assert.Equal(t, "req-1", d.RequestID)
	assert.Equal(t, "", d.RuleID)
	assert.Equal(t, "default", d.RuleName)
	assert.Equal(t, "telegram", d.Provider)
	assert.Equal(t, "conn1", d.ConnectionID)
	assert.JSONEq(t, `{"chat_id":"42"}`, string(d.Destination))
	assert.Equal(t, "text:default", d.Message)
	assert.Equal(t, domain.DialectPlain, d.Dialect)
	assert.Equal(t, domain.SourceAlertmanager, d.Source)
	assert.Equal(t, `{}:{alertname="A"}`, d.GroupKey)
	assert.Equal(t, 2, d.AlertCount)
	assert.Equal(t, domain.DeliveryPending, d.Status)
	assert.Zero(t, d.Attempts)
	assert.Equal(t, 7, d.MaxAttempts)
	assert.Equal(t, testNow, d.NextAttemptAt)
	assert.Equal(t, testNow.Add(3*time.Hour), d.ExpiresAt)
	assert.False(t, d.IsTest)
	wantKey := dedupe.IdempotencyKey("ep1", parsedGroup(2).Group, dedupe.Partition("", json.RawMessage(`{"chat_id":"42"}`)))
	assert.Equal(t, wantKey, d.DedupeKey)
	assert.Empty(t, b.Items[0].RepeatMarks)

	rl := b.Request
	assert.Equal(t, "req-1", rl.ID)
	assert.Equal(t, "ep1", rl.EndpointID)
	assert.Equal(t, domain.RequestAccepted, rl.Outcome)
	assert.Equal(t, 202, rl.HTTPStatus)
	assert.Equal(t, domain.SourceAlertmanager, rl.SourceRequested)
	assert.Equal(t, domain.SourceAlertmanager, rl.SourceDetected)
	assert.Equal(t, "explicit", rl.DetectOutcome)
	assert.Equal(t, "alertmanager-v4", rl.Format)
	assert.Equal(t, 2, rl.AlertCount)
	assert.Equal(t, 2, rl.FiringCount)
	assert.Equal(t, 3, rl.TruncatedAlerts)
	assert.Equal(t, "10.0.0.1", rl.RemoteIP)
	assert.Equal(t, "POST", rl.Method)
	assert.EqualValues(t, 7, rl.ContentLength)
	assert.Equal(t, "Alertmanager/0.28", rl.UserAgent)
	assert.Empty(t, rl.Payload, "payloads are stored only when enabled")
	assert.Empty(t, r.st.requests.rows, "the request row travels inside the enqueue transaction")
}

func TestHandle_UserAgentAndPayload(t *testing.T) {
	t.Parallel()

	t.Run("user agent is cut at 200 bytes on a rune boundary", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		req := testRequest([]byte(`{}`))
		req.Header.Set("User-Agent", strings.Repeat("é", 150)) // 300 bytes
		_, err := r.handle(t, req)
		require.NoError(t, err)
		ua := r.st.outbox.last(t).Request.UserAgent
		assert.LessOrEqual(t, len(ua), 200)
		assert.True(t, strings.HasPrefix(strings.Repeat("é", 150), ua))
	})

	t.Run("payload stored only when enabled, valid UTF-8 and without NUL", func(t *testing.T) {
		t.Parallel()
		for body, want := range map[string]string{
			`{"ok":true}`:      `{"ok":true}`,
			"{\"a\":\"\x00\"}": "",
			"{\"a\":\"\xff\"}": "",
		} {
			r := newRig(t, func(r *rig) { r.deps.StorePayloads = true })
			_, err := r.handle(t, testRequest([]byte(body)))
			require.NoError(t, err)
			assert.Equal(t, want, r.st.outbox.last(t).Request.Payload, "body %q", body)
		}
	})
}

func TestHandle_IdempotentRetryIsADuplicate(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	p, err := New(r.deps)
	require.NoError(t, err)

	first, err := p.Handle(context.Background(), testRequest([]byte(`{}`)))
	require.NoError(t, err)
	require.Equal(t, OutcomeAccepted, first.Kind)

	retry := testRequest([]byte(`{}`))
	retry.RequestID = "req-2"
	second, err := p.Handle(context.Background(), retry)
	require.NoError(t, err)

	assert.Equal(t, OutcomeDuplicate, second.Kind)
	assert.Equal(t, 1, second.Duplicates)
	assert.Empty(t, second.DeliveryIDs)
	assert.True(t, r.met.has("dedupe:idempotency:1"))
	assert.Equal(t, []int{1}, r.enqueue, "no wake for a duplicate")
}

func TestHandle_TestSendsAreNeverDeduplicated(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.deps.Suppressor = &fakeSuppressor{fn: func([]domain.DeliveryPlan) (SuppressResult, error) {
		t.Error("suppression must be bypassed for test sends")
		return SuppressResult{}, nil
	}}
	p, err := New(r.deps)
	require.NoError(t, err)

	req := testRequest([]byte(`{}`))
	req.Test = true
	a, err := p.Handle(context.Background(), req)
	require.NoError(t, err)
	b, err := p.Handle(context.Background(), req)
	require.NoError(t, err)

	assert.Equal(t, OutcomeAccepted, a.Kind)
	assert.Equal(t, OutcomeAccepted, b.Kind, "identical test sends both go through")
	r.st.outbox.mu.Lock()
	defer r.st.outbox.mu.Unlock()
	k1 := r.st.outbox.batches[0].Items[0].Delivery
	k2 := r.st.outbox.batches[1].Items[0].Delivery
	assert.NotEqual(t, k1.DedupeKey, k2.DedupeKey)
	assert.True(t, k1.IsTest)
}

func TestHandle_MuteAndDeliverPlans(t *testing.T) {
	t.Parallel()
	g := parsedGroup(3).Group
	mutePlan := domain.DeliveryPlan{RuleID: "r1", RuleName: "quiet", Action: domain.ActionMute, Group: sub(g, 0, 1), Destination: json.RawMessage(`{"chat_id":"42"}`)}
	deliverPlan := domain.DeliveryPlan{RuleID: "", RuleName: "default", Action: domain.ActionDeliver, Group: sub(g, 1, 3), Destination: json.RawMessage(`{"chat_id":"42"}`)}

	t.Run("mixed", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, func(r *rig) { r.deps.Router = fakeRouter{plans: []domain.DeliveryPlan{mutePlan, deliverPlan}} })
		out, err := r.handle(t, testRequest([]byte(`{}`)))
		require.NoError(t, err)
		assert.Equal(t, OutcomeAccepted, out.Kind)
		assert.Equal(t, 1, out.Muted)
		assert.Len(t, out.DeliveryIDs, 2)
		assert.Equal(t, []int{1}, r.enqueue, "only the pending row wakes the queue")

		items := r.st.outbox.last(t).Items
		require.Len(t, items, 2)
		m, d := items[0].Delivery, items[1].Delivery
		assert.Equal(t, domain.DeliveryMuted, m.Status)
		assert.Equal(t, "r1", m.RuleID)
		assert.Contains(t, m.Message, `muted by rule "quiet": 1 alerts`)
		assert.Equal(t, 1, m.AlertCount)
		assert.NotEmpty(t, m.DedupeKey, "muted rows are idempotent too")
		assert.Empty(t, items[0].RepeatMarks)
		assert.Equal(t, domain.DeliveryPending, d.Status)
		assert.Equal(t, 2, d.AlertCount)
		assert.NotEqual(t, m.DedupeKey, d.DedupeKey)
	})

	t.Run("only mute rules matched", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, func(r *rig) { r.deps.Router = fakeRouter{plans: []domain.DeliveryPlan{mutePlan}} })
		out, err := r.handle(t, testRequest([]byte(`{}`)))
		require.NoError(t, err)
		assert.Equal(t, OutcomeMuted, out.Kind)
		assert.Empty(t, r.enqueue)
		rl := r.st.outbox.last(t).Request
		assert.Equal(t, domain.RequestMuted, rl.Outcome)
		assert.Equal(t, 200, rl.HTTPStatus)
	})

	t.Run("a retried muted request is a duplicate", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, func(r *rig) { r.deps.Router = fakeRouter{plans: []domain.DeliveryPlan{mutePlan}} })
		p, err := New(r.deps)
		require.NoError(t, err)
		_, err = p.Handle(context.Background(), testRequest([]byte(`{}`)))
		require.NoError(t, err)
		out, err := p.Handle(context.Background(), testRequest([]byte(`{}`)))
		require.NoError(t, err)
		assert.Equal(t, OutcomeDuplicate, out.Kind)
	})

	t.Run("the renderer is never called for mute plans", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, func(r *rig) {
			r.deps.Router = fakeRouter{plans: []domain.DeliveryPlan{mutePlan}}
			r.deps.Renderer = fakeRenderer{err: errors.New("must not render")}
		})
		out, err := r.handle(t, testRequest([]byte(`{}`)))
		require.NoError(t, err)
		assert.Equal(t, OutcomeMuted, out.Kind)
	})
}

func sub(g domain.AlertGroup, from, to int) domain.AlertGroup {
	g.Alerts = g.Alerts[from:to]
	return g
}

func TestHandle_RepeatSuppression(t *testing.T) {
	t.Parallel()
	g := parsedGroup(3).Group
	dest := json.RawMessage(`{"chat_id":"42"}`)
	p1 := domain.DeliveryPlan{RuleID: "r1", RuleName: "a", Action: domain.ActionDeliver, Group: sub(g, 0, 1), Destination: dest}
	p2 := domain.DeliveryPlan{RuleID: "r2", RuleName: "b", Action: domain.ActionDeliver, Group: sub(g, 1, 3), Destination: dest}
	mark := store.RepeatMark{EndpointID: "ep1", StateHash: "h", ExpiresAt: testNow.Add(time.Hour)}

	t.Run("dropped plan becomes a suppressed row, kept plan carries its marks", func(t *testing.T) {
		t.Parallel()
		sup := &fakeSuppressor{fn: func(plans []domain.DeliveryPlan) (SuppressResult, error) {
			require.Len(t, plans, 2)
			return SuppressResult{
				Plans:      []domain.DeliveryPlan{plans[1]},
				Kept:       []int{1},
				Marks:      [][]store.RepeatMark{{mark}},
				Suppressed: 1,
				Dropped:    []int{0},
			}, nil
		}}
		r := newRig(t, func(r *rig) {
			r.deps.Router = fakeRouter{plans: []domain.DeliveryPlan{p1, p2}}
			r.deps.Suppressor = sup
		})
		out, err := r.handle(t, testRequest([]byte(`{}`)))
		require.NoError(t, err)
		assert.Equal(t, OutcomeAccepted, out.Kind)
		assert.Equal(t, 1, out.Suppressed)
		assert.True(t, r.met.has("dedupe:repeat_suppression:1"))

		items := r.st.outbox.last(t).Items
		require.Len(t, items, 2)
		assert.Equal(t, domain.DeliverySuppressed, items[0].Delivery.Status, "plan order is kept")
		assert.Equal(t, "r1", items[0].Delivery.RuleID)
		assert.Empty(t, items[0].RepeatMarks)
		assert.Equal(t, domain.DeliveryPending, items[1].Delivery.Status)
		assert.Equal(t, []store.RepeatMark{mark}, items[1].RepeatMarks)
	})

	t.Run("everything suppressed", func(t *testing.T) {
		t.Parallel()
		sup := &fakeSuppressor{fn: func(plans []domain.DeliveryPlan) (SuppressResult, error) {
			return SuppressResult{Suppressed: 3, Dropped: []int{0, 1}}, nil
		}}
		r := newRig(t, func(r *rig) {
			r.deps.Router = fakeRouter{plans: []domain.DeliveryPlan{p1, p2}}
			r.deps.Suppressor = sup
		})
		out, err := r.handle(t, testRequest([]byte(`{}`)))
		require.NoError(t, err)
		assert.Equal(t, OutcomeSuppressed, out.Kind)
		assert.Equal(t, 3, out.Suppressed)
		assert.Empty(t, r.enqueue)
		assert.Equal(t, domain.RequestSuppressed, r.st.outbox.last(t).Request.Outcome)
	})

	t.Run("idempotency keys do not depend on suppression", func(t *testing.T) {
		t.Parallel()
		keysOf := func(sup Suppressor) []string {
			r := newRig(t, func(r *rig) {
				r.deps.Router = fakeRouter{plans: []domain.DeliveryPlan{p1, p2}}
				r.deps.Suppressor = sup
			})
			_, err := r.handle(t, testRequest([]byte(`{}`)))
			require.NoError(t, err)
			var keys []string
			for _, it := range r.st.outbox.last(t).Items {
				keys = append(keys, it.Delivery.DedupeKey)
			}
			return keys
		}
		keep := keysOf(NewNoopSuppressor())
		drop := keysOf(&fakeSuppressor{fn: func([]domain.DeliveryPlan) (SuppressResult, error) {
			return SuppressResult{Suppressed: 3, Dropped: []int{0, 1}}, nil
		}})
		assert.Equal(t, keep, drop)
	})

	t.Run("inconsistent suppressor result is a transient failure", func(t *testing.T) {
		t.Parallel()
		for name, res := range map[string]SuppressResult{
			"marks length":   {Plans: []domain.DeliveryPlan{p1}, Kept: []int{0}, Marks: nil},
			"kept index":     {Plans: []domain.DeliveryPlan{p1}, Kept: []int{9}, Marks: [][]store.RepeatMark{nil}},
			"dropped index":  {Dropped: []int{-1}},
			"kept/plans len": {Plans: []domain.DeliveryPlan{p1}, Kept: nil, Marks: [][]store.RepeatMark{nil}},
		} {
			r := newRig(t, func(r *rig) {
				r.deps.Router = fakeRouter{plans: []domain.DeliveryPlan{p1}}
				r.deps.Suppressor = &fakeSuppressor{fn: func([]domain.DeliveryPlan) (SuppressResult, error) { return res, nil }}
			})
			_, err := r.handle(t, testRequest([]byte(`{}`)))
			require.ErrorIs(t, err, ErrTransient, name)
		}
	})
}

func TestHandle_ParseFailuresAreLogged(t *testing.T) {
	t.Parallel()
	det := source.Detection{Source: domain.SourceAlertmanager, Outcome: "fallback", Score: 0}

	tests := []struct {
		name       string
		err        error
		body       []byte
		wantIs     error
		wantNotRA  bool // not wrapped in RetryAfterError
		wantStatus int
		wantOut    domain.RequestOutcome
		wantMetric string
	}{
		{"invalid", ErrInvalidPayload, []byte("{"), ErrInvalidPayload, true, 400, domain.RequestInvalid, "parse_error:alertmanager:invalid_json"},
		{"empty", ErrInvalidPayload, nil, ErrInvalidPayload, true, 400, domain.RequestInvalid, "parse_error:alertmanager:empty"},
		{"unrecognized", ErrUnrecognized, []byte(`{"a":1}`), ErrUnrecognized, true, 422, domain.RequestUnrecognized, "parse_error:alertmanager:unrecognized"},
		{"unexpected", errors.New("registry bug"), []byte(`{}`), ErrTransient, false, 503, domain.RequestError, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, func(r *rig) {
				r.deps.Parser = fakeParser{parsed: Parsed{Detection: det}, err: tc.err}
				r.deps.StorePayloads = true
			})
			_, err := r.handle(t, testRequest(tc.body))
			require.ErrorIs(t, err, tc.wantIs)
			_, isRA := errors.AsType[*RetryAfterError](err)
			assert.Equal(t, !tc.wantNotRA, isRA)
			if isRA {
				ra, _ := errors.AsType[*RetryAfterError](err)
				assert.Equal(t, 42*time.Second, ra.RetryAfter)
			}

			require.Len(t, r.st.requests.rows, 1, "the failure is logged by the pipeline")
			rl := r.st.requests.rows[0]
			assert.Equal(t, tc.wantOut, rl.Outcome)
			assert.Equal(t, tc.wantStatus, rl.HTTPStatus)
			assert.Equal(t, "req-1", rl.ID)
			assert.Equal(t, "fallback", rl.DetectOutcome)
			assert.NotEmpty(t, rl.Error)
			assert.LessOrEqual(t, len(rl.Error), logErrorMax)
			assert.Empty(t, r.st.outbox.batches)
			if tc.wantMetric != "" {
				assert.True(t, r.met.has(tc.wantMetric), "%v", r.met.events)
			}
		})
	}

	t.Run("a failing request-log insert does not change the answer", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, func(r *rig) {
			r.deps.Parser = fakeParser{err: ErrInvalidPayload}
		})
		r.st.requests.err = errors.New("db down")
		_, err := r.handle(t, testRequest([]byte("{")))
		require.ErrorIs(t, err, ErrInvalidPayload)
	})
}

func TestHandle_TransientFailures(t *testing.T) {
	t.Parallel()
	boom := errors.New("db down")

	tests := []struct {
		name string
		mod  func(r *rig)
	}{
		{"rules lookup", func(r *rig) { r.st.rules.err = boom }},
		{"render", func(r *rig) { r.deps.Renderer = fakeRenderer{err: boom} }},
		{"suppressor", func(r *rig) {
			r.deps.Suppressor = &fakeSuppressor{fn: func([]domain.DeliveryPlan) (SuppressResult, error) { return SuppressResult{}, boom }}
		}},
		{"enqueue", func(r *rig) { r.st.outbox.err = boom }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, tc.mod)
			_, err := r.handle(t, testRequest([]byte(`{}`)))
			require.ErrorIs(t, err, ErrTransient)
			require.ErrorIs(t, err, boom)
			ra, ok := errors.AsType[*RetryAfterError](err)
			require.True(t, ok)
			assert.Equal(t, 42*time.Second, ra.RetryAfter)
			assert.Empty(t, r.enqueue)
		})
	}

	t.Run("a stage failure records an error row, an enqueue failure does not need to", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, func(r *rig) { r.st.rules.err = boom })
		_, err := r.handle(t, testRequest([]byte(`{}`)))
		require.Error(t, err)
		require.Len(t, r.st.requests.rows, 1)
		assert.Equal(t, domain.RequestError, r.st.requests.rows[0].Outcome)
		assert.Equal(t, 503, r.st.requests.rows[0].HTTPStatus)
	})
}

func TestHandle_EnqueueRunsDetachedFromClientCancellation(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	var seen error
	r.st.outbox = &fakeOutbox{}
	r.deps.Store = ctxCapturingStore{fakeStore: r.st, onEnqueue: func(ctx context.Context) { seen = ctx.Err() }}
	p, err := New(r.deps)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the client went away before enqueue
	out, err := p.Handle(ctx, testRequest([]byte(`{}`)))
	require.NoError(t, err)
	assert.Equal(t, OutcomeAccepted, out.Kind)
	assert.NoError(t, seen, "the enqueue context ignores the client disconnect")
}

type ctxCapturingStore struct {
	*fakeStore
	onEnqueue func(ctx context.Context)
}

func (s ctxCapturingStore) Outbox() store.OutboxRepo {
	return ctxOutbox{fakeOutbox: s.outbox, on: s.onEnqueue}
}

type ctxOutbox struct {
	*fakeOutbox
	on func(ctx context.Context)
}

func (o ctxOutbox) Enqueue(ctx context.Context, b store.EnqueueBatch) (store.EnqueueResult, error) {
	o.on(ctx)
	return o.fakeOutbox.Enqueue(ctx, b)
}

func TestHandle_NoPlansIsLoggedAsMuted(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(r *rig) { r.deps.Router = fakeRouter{} })
	out, err := r.handle(t, testRequest([]byte(`{}`)))
	require.NoError(t, err)
	assert.Equal(t, OutcomeMuted, out.Kind)
	require.Len(t, r.st.requests.rows, 1)
	assert.Equal(t, domain.RequestMuted, r.st.requests.rows[0].Outcome)
}

func TestHandle_RenderMetrics(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(r *rig) {
		r.deps.Renderer = renderFunc(func(_ context.Context, _ domain.Endpoint, pl domain.DeliveryPlan) (Rendered, error) {
			return Rendered{Plan: pl, Result: render.Result{Text: "x", Dialect: domain.DialectPlain, Fallback: true, Hidden: 4, Truncated: true}}, nil
		})
	})
	_, err := r.handle(t, testRequest([]byte(`{}`)))
	require.NoError(t, err)
	for _, ev := range []string{"fallback_template", "summarized", "truncated"} {
		assert.True(t, r.met.has("render_event:"+ev), ev)
	}
}

type renderFunc func(ctx context.Context, ep domain.Endpoint, pl domain.DeliveryPlan) (Rendered, error)

func (f renderFunc) Render(ctx context.Context, ep domain.Endpoint, pl domain.DeliveryPlan) (Rendered, error) {
	return f(ctx, ep, pl)
}

func TestNoopSuppressor(t *testing.T) {
	t.Parallel()
	plans := []domain.DeliveryPlan{{RuleName: "a"}, {RuleName: "b"}}
	res, err := NewNoopSuppressor().Filter(context.Background(), testEndpoint(), plans, testNow)
	require.NoError(t, err)
	assert.Equal(t, plans, res.Plans)
	assert.Equal(t, []int{0, 1}, res.Kept)
	assert.Len(t, res.Marks, 2)
	assert.Zero(t, res.Suppressed)
	assert.Empty(t, res.Dropped)
}

// TestHandle_EndToEndWithRealStages wires the real parser, router, suppressor
// and renderer around a fake render engine and checks an Alertmanager fixture
// end to end up to the store call.
func TestHandle_EndToEndWithRealStages(t *testing.T) {
	t.Parallel()
	st := newFakeStore()
	eng := &fakeEngine{}
	p, err := New(Deps{
		Parser:     NewParser(amRegistry(t)),
		Router:     routing.New(),
		Suppressor: NewNoopSuppressor(),
		Renderer:   NewRenderer(RendererConfig{Engine: eng, Providers: registry(t, dialectProvider{fakeProvider{"telegram"}})}),
		Store:      st,
		Now:        func() time.Time { return testNow },
	})
	require.NoError(t, err)

	for _, name := range []string{"v4_firing", "v4_resolved", "grouped", "v4_zero_endsat"} {
		req := testRequest(fixture(t, "alertmanager/"+name+".json"))
		req.RequestID = "req-" + name
		out, err := p.Handle(context.Background(), req)
		require.NoError(t, err, name)
		assert.Equal(t, OutcomeAccepted, out.Kind, name)
		d := st.outbox.last(t).Items[0].Delivery
		assert.Equal(t, "rendered:default-for-alertmanager", d.Message, name)
		assert.Len(t, d.DedupeKey, 64)
	}

	t.Run("the same fixture twice is a duplicate", func(t *testing.T) {
		req := testRequest(fixture(t, "alertmanager/v4_firing.json"))
		req.RequestID = "again"
		out, err := p.Handle(context.Background(), req)
		require.NoError(t, err)
		assert.Equal(t, OutcomeDuplicate, out.Kind)
	})

	t.Run("garbage is a 400-class error", func(t *testing.T) {
		_, err := p.Handle(context.Background(), testRequest([]byte("garbage")))
		require.ErrorIs(t, err, ErrInvalidPayload)
	})
}
