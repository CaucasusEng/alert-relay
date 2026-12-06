package storetest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// shortID returns a short random hex string for unique names.
func shortID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// blob returns n deterministic bytes covering every byte value, including zeros.
func blob(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i) + seed
	}
	return b
}

// enc builds an EncryptedSecret with the given key id.
func enc(keyID string, seed byte) domain.EncryptedSecret {
	return domain.EncryptedSecret{KeyID: keyID, Blob: blob(44, seed)}
}

// newEndpoint returns an unsaved endpoint with unique name and id.
func newEndpoint(mut ...func(*domain.Endpoint)) domain.Endpoint {
	e := domain.Endpoint{
		ID:          domain.NewID(),
		OwnerID:     domain.DefaultOwnerID,
		Name:        "ep-" + shortID(),
		Source:      domain.SourceAlertmanager,
		Service:     "telegram",
		Destination: json.RawMessage(`{"chat_id":"-1001"}`),
		Enabled:     true,
		Auth:        domain.EndpointAuth{Mode: domain.AuthBearer},
		CreatedAt:   base,
		UpdatedAt:   base,
	}
	for _, m := range mut {
		m(&e)
	}
	return e
}

// endpoint creates an endpoint in the store and returns it.
func (e *env) endpoint(mut ...func(*domain.Endpoint)) domain.Endpoint {
	e.t.Helper()
	ep := newEndpoint(mut...)
	require.NoError(e.t, e.s.Endpoints().Create(e.ctx, ep))
	return ep
}

// connection creates a connection (with a secret) and returns it.
func (e *env) connection(mut ...func(*domain.Connection)) domain.Connection {
	e.t.Helper()
	c := newConnection(mut...)
	require.NoError(e.t, e.s.Connections().Create(e.ctx, c))
	return c
}

// newConnection returns an unsaved connection with unique name and id.
func newConnection(mut ...func(*domain.Connection)) domain.Connection {
	c := domain.Connection{
		ID:        domain.NewID(),
		OwnerID:   domain.DefaultOwnerID,
		Provider:  "telegram",
		Name:      "conn-" + shortID(),
		Config:    json.RawMessage(`{"api":"default"}`),
		Secret:    enc("k1", 1),
		Hint:      "wxyz",
		CreatedAt: base,
		UpdatedAt: base,
	}
	for _, m := range mut {
		m(&c)
	}
	return c
}

// newRule returns an unsaved rule for the endpoint, position to be assigned.
func newRule(endpointID string, mut ...func(*domain.Rule)) domain.Rule {
	r := domain.Rule{
		ID:                  domain.NewID(),
		EndpointID:          endpointID,
		Position:            -1,
		Name:                "rule-" + shortID(),
		Enabled:             true,
		Match:               domain.Match{Status: domain.StatusFiring},
		Action:              domain.ActionDeliver,
		DestinationOverride: json.RawMessage(`{}`),
		CreatedAt:           base,
		UpdatedAt:           base,
	}
	for _, m := range mut {
		m(&r)
	}
	return r
}

// newRequest returns an unsaved request log row.
func newRequest(endpointID string, at time.Time, mut ...func(*domain.RequestLog)) domain.RequestLog {
	r := domain.RequestLog{
		ID:              domain.NewID(),
		EndpointID:      endpointID,
		ReceivedAt:      at,
		RemoteIP:        "203.0.113.7",
		Method:          "POST",
		ContentLength:   123,
		UserAgent:       "Alertmanager/0.35.1",
		SourceRequested: domain.SourceAuto,
		SourceDetected:  domain.SourceAlertmanager,
		DetectOutcome:   "alertmanager",
		DetectScore:     90,
		Format:          "alertmanager-v4",
		Outcome:         domain.RequestAccepted,
		HTTPStatus:      202,
		AlertCount:      2,
		FiringCount:     1,
		GroupKey:        "{}:{alertname=\"X\"}",
		DurationMS:      12,
	}
	for _, m := range mut {
		m(&r)
	}
	return r
}

// newDelivery returns an unsaved pending delivery for the endpoint. CreatedAt,
// UpdatedAt and NextAttemptAt are all "at", so the time-based assumptions of
// the suite hold whichever of them an implementation orders or filters by.
func newDelivery(endpointID string, at time.Time, mut ...func(*domain.Delivery)) domain.Delivery {
	id := domain.NewID()
	d := domain.Delivery{
		ID:            id,
		EndpointID:    endpointID,
		RuleName:      "default",
		Provider:      "telegram",
		Destination:   json.RawMessage(`{"chat_id":"-1001"}`),
		Message:       "hello",
		Dialect:       domain.DialectPlain,
		Source:        domain.SourceAlertmanager,
		GroupKey:      "g",
		AlertCount:    1,
		Status:        domain.DeliveryPending,
		MaxAttempts:   5,
		NextAttemptAt: at,
		DedupeKey:     "key-" + id,
		CreatedAt:     at,
		UpdatedAt:     at,
		ExpiresAt:     at.Add(24 * time.Hour),
	}
	for _, m := range mut {
		m(&d)
	}
	return d
}

// window is the idempotency window used by the helper batches.
const window = 10 * time.Minute

// batch builds an EnqueueBatch at "now" with one fresh request and the items.
// Every delivery gets the request id.
func batch(endpointID string, now time.Time, items ...domain.Delivery) store.EnqueueBatch {
	req := newRequest(endpointID, now)
	b := store.EnqueueBatch{Request: req, Now: now, IdempotencyWindow: window}
	for _, d := range items {
		d.RequestID = req.ID
		b.Items = append(b.Items, store.EnqueueItem{Delivery: d})
	}
	return b
}

// enqueueAt enqueues the deliveries as one batch at now and returns the result
// and the batch (for the request id).
func (e *env) enqueueAt(now time.Time, endpointID string, items ...domain.Delivery) (store.EnqueueResult, store.EnqueueBatch) {
	e.t.Helper()
	b := batch(endpointID, now, items...)
	res, err := e.s.Outbox().Enqueue(e.ctx, b)
	require.NoError(e.t, err)
	return res, b
}

// pending enqueues n pending deliveries due at "at" (created at "at") and
// returns them. Each gets its own request, so they are independent.
func (e *env) pending(endpointID string, at time.Time, n int, mut ...func(i int, d *domain.Delivery)) []domain.Delivery {
	e.t.Helper()
	out := make([]domain.Delivery, 0, n)
	for i := range n {
		d := newDelivery(endpointID, at)
		for _, m := range mut {
			m(i, &d)
		}
		res, _ := e.enqueueAt(at, endpointID, d)
		require.Equal(e.t, []string{d.ID}, res.Inserted)
		out = append(out, d)
	}
	return out
}

// claim claims up to limit due rows for owner at now and returns them.
func (e *env) claim(owner string, now time.Time, lease time.Duration, limit int) []domain.Delivery {
	e.t.Helper()
	rows, err := e.s.Outbox().Claim(e.ctx, store.ClaimParams{Owner: owner, Now: now, Lease: lease, Limit: limit})
	require.NoError(e.t, err)
	return rows
}

// get fetches a delivery and its attempts.
func (e *env) get(id string) (domain.Delivery, []domain.Attempt) {
	e.t.Helper()
	d, a, err := e.s.Outbox().Get(e.ctx, id)
	require.NoError(e.t, err)
	return d, a
}

// ids extracts delivery ids.
func ids(ds []domain.Delivery) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.ID
	}
	return out
}

// timeEq asserts two times are the same instant at millisecond precision, that
// a zero time stays zero and that a non-zero time comes back in UTC.
func timeEq(t *testing.T, want, got time.Time, what string) {
	t.Helper()
	if want.IsZero() {
		assert.True(t, got.IsZero(), "%s: zero time must round-trip as zero, got %v", what, got)
		return
	}
	assert.Equal(t, want.UnixMilli(), got.UnixMilli(), "%s: instant", what)
	assert.Equal(t, time.UTC, got.Location(), "%s: location must be UTC", what)
}

// requireEndpointEqual compares every persisted endpoint field.
func requireEndpointEqual(t *testing.T, want, got domain.Endpoint) {
	t.Helper()
	assert.Equal(t, want.ID, got.ID)
	assert.Equal(t, want.OwnerID, got.OwnerID)
	assert.Equal(t, want.Name, got.Name)
	assert.Equal(t, want.Source, got.Source)
	assert.Equal(t, want.Service, got.Service)
	assert.Equal(t, want.ConnectionID, got.ConnectionID)
	assert.JSONEq(t, string(want.Destination), string(got.Destination))
	assert.Equal(t, want.Template, got.Template)
	assert.Equal(t, want.Enabled, got.Enabled)
	assert.Equal(t, want.Auth, got.Auth)
	assert.Equal(t, want.RepeatSuppress, got.RepeatSuppress)
	assert.Equal(t, want.RateLimitPerMin, got.RateLimitPerMin)
	assert.Equal(t, want.Timezone, got.Timezone)
	timeEq(t, want.CreatedAt, got.CreatedAt, "endpoint created_at")
	timeEq(t, want.UpdatedAt, got.UpdatedAt, "endpoint updated_at")
}

// requireDeliveryEqual compares every persisted delivery field.
func requireDeliveryEqual(t *testing.T, want, got domain.Delivery) {
	t.Helper()
	assert.Equal(t, want.ID, got.ID)
	assert.Equal(t, want.EndpointID, got.EndpointID)
	assert.Equal(t, want.RequestID, got.RequestID)
	assert.Equal(t, want.RuleID, got.RuleID)
	assert.Equal(t, want.RuleName, got.RuleName)
	assert.Equal(t, want.Provider, got.Provider)
	assert.Equal(t, want.ConnectionID, got.ConnectionID)
	assert.JSONEq(t, string(want.Destination), string(got.Destination))
	assert.Equal(t, want.Message, got.Message)
	assert.Equal(t, want.Dialect, got.Dialect)
	assert.Equal(t, want.Source, got.Source)
	assert.Equal(t, want.GroupKey, got.GroupKey)
	assert.Equal(t, want.AlertCount, got.AlertCount)
	assert.Equal(t, want.Status, got.Status)
	assert.Equal(t, want.Attempts, got.Attempts)
	assert.Equal(t, want.MaxAttempts, got.MaxAttempts)
	timeEq(t, want.NextAttemptAt, got.NextAttemptAt, "next_attempt_at")
	assert.Equal(t, want.LeaseOwner, got.LeaseOwner)
	timeEq(t, want.LeaseUntil, got.LeaseUntil, "lease_until")
	assert.Equal(t, want.DedupeKey, got.DedupeKey)
	assert.Equal(t, want.IsTest, got.IsTest)
	assert.Equal(t, want.LastError, got.LastError)
	assert.Equal(t, want.LastErrorKind, got.LastErrorKind)
	assert.Equal(t, want.DeadReason, got.DeadReason)
	assert.Equal(t, want.ProviderMessageID, got.ProviderMessageID)
	timeEq(t, want.CreatedAt, got.CreatedAt, "created_at")
	timeEq(t, want.UpdatedAt, got.UpdatedAt, "updated_at")
	timeEq(t, want.DeliveredAt, got.DeliveredAt, "delivered_at")
	timeEq(t, want.ExpiresAt, got.ExpiresAt, "expires_at")
}

// requireRequestEqual compares every persisted request field.
func requireRequestEqual(t *testing.T, want, got domain.RequestLog) {
	t.Helper()
	assert.Equal(t, want.ID, got.ID)
	assert.Equal(t, want.EndpointID, got.EndpointID)
	timeEq(t, want.ReceivedAt, got.ReceivedAt, "received_at")
	assert.Equal(t, want.RemoteIP, got.RemoteIP)
	assert.Equal(t, want.Method, got.Method)
	assert.Equal(t, want.ContentLength, got.ContentLength)
	assert.Equal(t, want.UserAgent, got.UserAgent)
	assert.Equal(t, want.SourceRequested, got.SourceRequested)
	assert.Equal(t, want.SourceDetected, got.SourceDetected)
	assert.Equal(t, want.DetectOutcome, got.DetectOutcome)
	assert.Equal(t, want.DetectScore, got.DetectScore)
	assert.Equal(t, want.Format, got.Format)
	assert.Equal(t, want.Outcome, got.Outcome)
	assert.Equal(t, want.HTTPStatus, got.HTTPStatus)
	assert.Equal(t, want.AlertCount, got.AlertCount)
	assert.Equal(t, want.FiringCount, got.FiringCount)
	assert.Equal(t, want.GroupKey, got.GroupKey)
	assert.Equal(t, want.TruncatedAlerts, got.TruncatedAlerts)
	assert.Equal(t, want.Error, got.Error)
	assert.Equal(t, want.Payload, got.Payload)
	assert.Equal(t, want.DurationMS, got.DurationMS)
}

// rawCount runs "SELECT count(*) FROM <table>" through the whatsmeow handle.
// It is used only to observe cascades and purges that no repository method
// exposes; table names are part of the schema.
func (e *env) rawCount(table string) int64 {
	e.t.Helper()
	db, _ := e.s.WhatsmeowDB()
	require.NotNil(e.t, db)
	var n int64
	require.NoError(e.t, db.QueryRowContext(e.ctx, "SELECT count(*) FROM "+table).Scan(&n))
	return n
}
