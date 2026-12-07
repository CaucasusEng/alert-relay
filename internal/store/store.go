// Package store defines the repository interfaces. It contains no SQL: the
// postgres and sqlite sub-packages implement it, and storetest holds the shared
// contract tests both must pass.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

var (
	// ErrNotFound means the requested row does not exist.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict means a unique constraint was violated (endpoint name, connection name) or
	// a delete was blocked by a reference (connection used by an endpoint).
	ErrConflict = errors.New("store: conflict")
	// ErrLeaseLost means the delivery is no longer leased by the caller (lease expired
	// and reclaimed, or the row was cancelled). The worker must drop its result.
	ErrLeaseLost = errors.New("store: lease lost")
)

// Page is keyset pagination. Cursor is opaque ("" = first page). Limit is
// clamped to [1,200] by the implementation, default 50.
type Page struct {
	Limit  int
	Cursor string
}

// PageResult is one page. NextCursor is "" on the last page.
type PageResult[T any] struct {
	Items      []T
	NextCursor string
}

// Store is the root handle. Implementations are safe for concurrent use.
type Store interface {
	Endpoints() EndpointRepo
	Connections() ConnectionRepo
	Secrets() SecretRepo
	Rules() RuleRepo
	Outbox() OutboxRepo
	Requests() RequestRepo
	Repeat() RepeatRepo
	WhatsApp() WhatsAppRepo
	Users() UserRepo
	AdminSessions() SessionRepo
	Settings() SettingsRepo
	Maintenance() MaintenanceRepo
	Locker() Locker

	Dialect() string // "postgres" | "sqlite"
	// DB returns the *sql.DB the whatsmeow sqlstore must use, and the dialect
	// string for sqlstore.NewWithDB ("pgx" or "sqlite"). For SQLite it is a
	// dedicated pool, not the single-connection write pool.
	WhatsmeowDB() (db *sql.DB, dialect string)
	Ping(ctx context.Context) error
	Close() error
}

// EndpointRepo stores the webhook endpoints.
type EndpointRepo interface {
	Create(ctx context.Context, e domain.Endpoint) error // ErrConflict on duplicate (owner, name)
	Get(ctx context.Context, id string) (domain.Endpoint, error)
	List(ctx context.Context, ownerID string) ([]domain.Endpoint, error)
	Update(ctx context.Context, e domain.Endpoint) error // ErrNotFound, ErrConflict
	// PatchDestination applies an RFC 7386 merge patch to destination.
	PatchDestination(ctx context.Context, id string, patch json.RawMessage) error
	Delete(ctx context.Context, id string) error // cascades rules, secrets, deliveries, requests
}

// ConnectionRepo stores the provider connections (bot tokens and their settings).
type ConnectionRepo interface {
	Create(ctx context.Context, c domain.Connection) error // ErrConflict on duplicate name
	Get(ctx context.Context, id string) (domain.Connection, error)
	List(ctx context.Context, ownerID, provider string) ([]domain.Connection, error)
	Update(ctx context.Context, c domain.Connection) error // name + config only
	SetSecret(ctx context.Context, id string, enc domain.EncryptedSecret, hint string) error
	Delete(ctx context.Context, id string) error // ErrConflict while an endpoint references it
}

// SecretRepo stores the endpoint webhook secrets and their rotation.
type SecretRepo interface {
	// Active returns the secrets valid at now: primary plus a non-expired previous.
	Active(ctx context.Context, endpointID string, now time.Time) ([]domain.EndpointSecret, error)
	// Rotate atomically demotes the current primary to "previous" (expiring at
	// previousExpiresAt, replacing any older previous) and inserts newPrimary.
	// With no existing primary it just inserts.
	Rotate(ctx context.Context, newPrimary domain.EndpointSecret, previousExpiresAt time.Time) error
	// FinishRotation deletes the "previous" secret immediately.
	FinishRotation(ctx context.Context, endpointID string) error
}

// RuleRepo stores the ordered routing rules of each endpoint.
type RuleRepo interface {
	List(ctx context.Context, endpointID string) ([]domain.Rule, error) // ordered by position
	Get(ctx context.Context, id string) (domain.Rule, error)
	Create(ctx context.Context, r domain.Rule) error // Position assigned = max+1 when r.Position < 0
	Update(ctx context.Context, r domain.Rule) error
	Delete(ctx context.Context, id string) error
	// Reorder rewrites positions 0..n-1 in one transaction; orderedIDs must be
	// exactly the endpoint's rule ids.
	Reorder(ctx context.Context, endpointID string, orderedIDs []string) error
}

// RepeatMark records that an alert state was notified (repeat suppression).
type RepeatMark struct {
	EndpointID string
	StateHash  string // hex sha256, see section 8
	ExpiresAt  time.Time
}

// EnqueueItem is one outbox row plus the repeat marks to write if (and only if)
// the row is inserted.
type EnqueueItem struct {
	Delivery    domain.Delivery
	RepeatMarks []RepeatMark
}

// EnqueueBatch is written in ONE transaction: the request log row, every
// delivery row (pending, muted or suppressed) and the repeat marks.
type EnqueueBatch struct {
	Request domain.RequestLog
	Items   []EnqueueItem
	Now     time.Time
	// IdempotencyWindow: before inserting a row, a dedupe_key older than
	// Now-IdempotencyWindow is cleared (so the window is exact, not retention-bound).
	IdempotencyWindow time.Duration
}

// EnqueueResult reports what was inserted. A row whose DedupeKey already exists
// is skipped (idempotent retry) and counted in Duplicates. When nothing was
// inserted and Duplicates > 0, the stored request row is rewritten to outcome
// "duplicate" with http_status 200 (the handler answers 200, not 202).
type EnqueueResult struct {
	Inserted   []string // delivery ids
	Duplicates int
}

// ClaimParams selects the due rows Claim leases.
type ClaimParams struct {
	Owner string // unique per worker pool instance + goroutine, the fencing token
	Now   time.Time
	Lease time.Duration
	Limit int
}

// SettleKind selects the state transition applied by Settle.
type SettleKind int

// The settle kinds, each with the transition it applies.
const (
	SettleDelivered SettleKind = iota // leased -> delivered
	SettleRetry                       // leased -> pending (counted failure) at NextAttemptAt
	SettleDefer                       // leased -> pending (NOT counted) at NextAttemptAt
	SettleDead                        // leased -> dead (DeadReason)
	SettleRelease                     // leased -> pending now, NOT counted (shutdown)
)

// Settlement is the atomic result of one send attempt: it updates the delivery
// and appends the attempt row in one transaction. It fails with ErrLeaseLost
// if the row is not leased by LeaseOwner.
type Settlement struct {
	DeliveryID        string
	LeaseOwner        string
	Kind              SettleKind
	Now               time.Time
	NextAttemptAt     time.Time // Retry, Defer
	DeadReason        string    // Dead: "permanent" | "exhausted" | "expired"
	ProviderMessageID string    // Delivered
	LastError         string
	LastErrorKind     string
	Attempt           domain.Attempt // ID may be empty (implementation assigns); NOT recorded when Attempt.Outcome == "" (Release, limiter deferral)
}

// DeliveryFilter narrows the deliveries List and CountByStatus look at. Zero fields match everything.
type DeliveryFilter struct {
	EndpointID string
	Status     []domain.DeliveryStatus
	Since      time.Time
	Until      time.Time
	IsTest     *bool
}

// QueueStats feeds backpressure and the queue gauges.
type QueueStats struct {
	Pending, Leased, Dead int64
	OldestPendingAt       time.Time // zero if none
}

// OutboxRepo is the delivery queue: enqueue, lease, settle and inspect deliveries.
type OutboxRepo interface {
	Enqueue(ctx context.Context, b EnqueueBatch) (EnqueueResult, error)
	// Claim atomically leases up to p.Limit due rows (pending with
	// next_attempt_at <= Now, or leased with lease_until <= Now). Reclaiming an
	// expired lease increments attempts (a crash may have sent the message).
	Claim(ctx context.Context, p ClaimParams) ([]domain.Delivery, error)
	Settle(ctx context.Context, s Settlement) error
	Get(ctx context.Context, id string) (domain.Delivery, []domain.Attempt, error)
	List(ctx context.Context, f DeliveryFilter, p Page) (PageResult[domain.Delivery], error)
	// CountByStatus counts the rows that match f (EndpointID, Status, Since, Until, IsTest),
	// per status, in one query. Statuses with no rows are absent from the map.
	CountByStatus(ctx context.Context, f DeliveryFilter) (map[domain.DeliveryStatus]int64, error)
	Requeue(ctx context.Context, id string) error // dead|cancelled -> pending, attempts=0, next=now
	Cancel(ctx context.Context, id string) error  // pending -> cancelled
	Stats(ctx context.Context) (QueueStats, error)
}

// DueRef names a delivery that is due (or due soon) and the instant it became
// or becomes due: next_attempt_at of a pending row, lease_until of a leased row.
type DueRef struct {
	ID string
	At time.Time
}

// ClaimIDsParams selects the rows ClaimIDs tries to lease.
type ClaimIDsParams struct {
	Owner string // lease owner, the fencing token (as in ClaimParams)
	Now   time.Time
	Lease time.Duration
	IDs   []string
}

// DueParams pages through the rows DueRefs lists, ordered by (At, ID).
type DueParams struct {
	// Until bounds the due time: rows with At <= Until are listed.
	Until time.Time
	// After is the keyset cursor: only rows with (At, ID) after it are listed.
	// The zero value starts at the beginning.
	After DueRef
	Limit int
}

// DispatchRepo is implemented by an OutboxRepo that supports id-addressed
// claiming. The Redis queue backend needs it: Redis only says which delivery
// ids are due, and the SQL store stays the source of truth (it fences the lease).
// Both shipped drivers implement it; callers type-assert Outbox() to it.
type DispatchRepo interface {
	// ClaimIDs atomically leases, among p.IDs, the rows that are due (pending
	// with next_attempt_at <= Now, or leased with lease_until <= Now), exactly
	// like Claim: an expired lease is reclaimed and its attempts incremented.
	// Ids that do not exist, are settled, are leased by someone else or are not
	// yet due are skipped silently.
	ClaimIDs(ctx context.Context, p ClaimIDsParams) ([]domain.Delivery, error)
	// DueRefs lists up to p.Limit pending rows with next_attempt_at <= p.Until
	// and leased rows with lease_until <= p.Until, ordered by (At, ID).
	DueRefs(ctx context.Context, p DueParams) ([]DueRef, error)
}

// RequestFilter narrows the request log rows List and the counters look at. Zero fields match everything.
type RequestFilter struct {
	EndpointID string
	Outcome    []domain.RequestOutcome
	Since      time.Time
	Until      time.Time
}

// RequestRepo stores the log of received webhook requests.
type RequestRepo interface {
	// Insert stores a request that produced no deliveries (otherwise Enqueue does it).
	Insert(ctx context.Context, r domain.RequestLog) error
	Get(ctx context.Context, id string) (domain.RequestLog, error)
	List(ctx context.Context, f RequestFilter, p Page) (PageResult[domain.RequestLog], error)
	// CountByOutcome counts the rows that match f, per outcome, in one query.
	CountByOutcome(ctx context.Context, f RequestFilter) (map[domain.RequestOutcome]int64, error)
	// AlertCount adds up alert_count over the rows that match f.
	AlertCount(ctx context.Context, f RequestFilter) (int64, error)
}

// RepeatRepo reads the repeat-suppression marks (Enqueue writes them).
type RepeatRepo interface {
	// Seen returns the subset of hashes with an unexpired mark for the endpoint.
	Seen(ctx context.Context, endpointID string, hashes []string, now time.Time) (map[string]bool, error)
}

// WhatsAppRepo stores the state of the single WhatsApp session.
type WhatsAppRepo interface {
	Get(ctx context.Context) (domain.WhatsAppSession, error) // zero-state row if none yet, never ErrNotFound
	Save(ctx context.Context, s domain.WhatsAppSession) error
}

// UserRepo stores the admin users.
type UserRepo interface {
	// EnsureDefault sets users.username of DefaultOwnerID (row seeded by migration 00001).
	EnsureDefault(ctx context.Context, username string) (domain.User, error)
}

// SessionRepo stores the admin login sessions, keyed by the hash of the session id.
type SessionRepo interface {
	Create(ctx context.Context, s domain.AdminSession) error
	Get(ctx context.Context, idHash string, now time.Time) (domain.AdminSession, error) // ErrNotFound when expired
	Touch(ctx context.Context, idHash string, lastSeen, newExpiry time.Time) error
	Delete(ctx context.Context, idHash string) error
	DeleteForUser(ctx context.Context, userID string) error
}

// SettingsRepo stores runtime settings as JSON values by key.
type SettingsRepo interface {
	Get(ctx context.Context, key string) (json.RawMessage, error)
	Set(ctx context.Context, key string, value json.RawMessage) error
}

// SecretKind names the table that holds an encrypted column.
type SecretKind string

// The tables with an encrypted column.
const (
	SecretEndpoint   SecretKind = "endpoint_secret"
	SecretConnection SecretKind = "connection"
)

// SecretRef points at one encrypted value (used by key rotation).
type SecretRef struct {
	Kind SecretKind
	ID   string
	Enc  domain.EncryptedSecret
}

// PurgeParams drives one retention batch. All cut-offs are exclusive upper bounds
// on the row's own timestamp.
type PurgeParams struct {
	Now              time.Time
	DeliveriesBefore time.Time // terminal deliveries (cascades attempts)
	RequestsBefore   time.Time
	PayloadsBefore   time.Time // NULL the payload column
	DedupeBefore     time.Time // clear deliveries.dedupe_key
	BatchSize        int
}

// PurgeResult counts rows touched; the job loops while any count == BatchSize.
type PurgeResult struct {
	Deliveries, Requests, Payloads, DedupeKeys, AdminSessions, RepeatState, EndpointSecrets int64
}

// MaintenanceRepo runs retention purges and encryption key rotation.
type MaintenanceRepo interface {
	Purge(ctx context.Context, p PurgeParams) (PurgeResult, error)
	// SecretsNotUsingKey lists up to limit encrypted values whose key id != keyID.
	SecretsNotUsingKey(ctx context.Context, keyID string, limit int) ([]SecretRef, error)
	UpdateSecret(ctx context.Context, ref SecretRef, enc domain.EncryptedSecret) error
	// KeyIDsInUse returns every distinct key id found in the database (startup check).
	KeyIDsInUse(ctx context.Context) ([]string, error)
}

// Locker provides process-wide named locks. Postgres: pg_try_advisory_lock on a
// dedicated connection held until release. SQLite: an in-process mutex (single
// instance is the documented limit).
type Locker interface {
	TryLock(ctx context.Context, name string) (release func(), acquired bool, err error)
}
