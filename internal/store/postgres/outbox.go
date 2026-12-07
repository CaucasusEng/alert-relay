package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type outboxRepo struct{ s *Store }

const deliveryCols = `id, endpoint_id, request_id, rule_id, rule_name, provider, connection_id, destination, message,
 dialect, source, group_key, alert_count, status, attempts, max_attempts, next_attempt_at, lease_owner, lease_until,
 dedupe_key, is_test, last_error, last_error_kind, dead_reason, provider_message_id, created_at, updated_at,
 delivered_at, expires_at`

// deliveryColsD is deliveryCols qualified with the alias "d" (Claim's UPDATE).
var deliveryColsD = "d." + strings.ReplaceAll(strings.Join(strings.Fields(deliveryCols), " "), ", ", ", d.")

// insertDeliverySQL skips a row whose dedupe key already exists (idempotent retry).
const insertDeliverySQL = `INSERT INTO deliveries (` + deliveryCols + `) VALUES
 ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29)
 ON CONFLICT (dedupe_key) WHERE dedupe_key IS NOT NULL DO NOTHING`

func scanDelivery(r scanner) (domain.Delivery, error) {
	var (
		d                     domain.Delivery
		reqID, dedupe         *string
		dest, dialect, source string
		status                string
		next, leaseUntil      int64
		created, updated      int64
		delivered, expires    int64
	)
	if err := r.Scan(&d.ID, &d.EndpointID, &reqID, &d.RuleID, &d.RuleName, &d.Provider, &d.ConnectionID, &dest,
		&d.Message, &dialect, &source, &d.GroupKey, &d.AlertCount, &status, &d.Attempts, &d.MaxAttempts, &next,
		&d.LeaseOwner, &leaseUntil, &dedupe, &d.IsTest, &d.LastError, &d.LastErrorKind, &d.DeadReason,
		&d.ProviderMessageID, &created, &updated, &delivered, &expires); err != nil {
		return domain.Delivery{}, err
	}
	if reqID != nil {
		d.RequestID = *reqID
	}
	if dedupe != nil {
		d.DedupeKey = *dedupe
	}
	d.Destination = json.RawMessage(dest)
	d.Dialect = domain.Dialect(dialect)
	d.Source = domain.SourceKind(source)
	d.Status = domain.DeliveryStatus(status)
	d.NextAttemptAt = fromMS(next)
	d.LeaseUntil = fromMS(leaseUntil)
	d.CreatedAt = fromMS(created)
	d.UpdatedAt = fromMS(updated)
	d.DeliveredAt = fromMS(delivered)
	d.ExpiresAt = fromMS(expires)
	return d, nil
}

const insertRequestSQL = `INSERT INTO requests (id, endpoint_id, received_at, remote_ip, method, content_length,
 user_agent, source_requested, source_detected, detect_outcome, detect_score, format, outcome, http_status,
 alert_count, firing_count, group_key, truncated_alerts, error, payload, duration_ms, tags)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)`

func requestArgs(rl domain.RequestLog) []any {
	tags, _ := store.EncodeTags(rl.Tags) // a map[string]string always marshals
	return []any{rl.ID, rl.EndpointID, ms(rl.ReceivedAt), rl.RemoteIP, rl.Method, rl.ContentLength, rl.UserAgent,
		string(rl.SourceRequested), string(rl.SourceDetected), rl.DetectOutcome, rl.DetectScore, rl.Format,
		string(rl.Outcome), rl.HTTPStatus, rl.AlertCount, rl.FiringCount, rl.GroupKey, rl.TruncatedAlerts,
		rl.Error, nullStr(rl.Payload), rl.DurationMS, tags}
}

func deliveryArgs(d domain.Delivery) ([]any, error) {
	dest, err := jsonText("delivery destination", d.Destination)
	if err != nil {
		return nil, err
	}
	return []any{d.ID, d.EndpointID, nullStr(d.RequestID), d.RuleID, d.RuleName, d.Provider, d.ConnectionID, dest,
		d.Message, string(d.Dialect), string(d.Source), d.GroupKey, d.AlertCount, string(d.Status), d.Attempts,
		d.MaxAttempts, ms(d.NextAttemptAt), d.LeaseOwner, ms(d.LeaseUntil), nullStr(d.DedupeKey), d.IsTest,
		d.LastError, d.LastErrorKind, d.DeadReason, d.ProviderMessageID, ms(d.CreatedAt), ms(d.UpdatedAt),
		ms(d.DeliveredAt), ms(d.ExpiresAt)}, nil
}

// Enqueue writes the request row, every delivery row and the repeat marks of
// inserted rows in one transaction. Rows whose dedupe key already exists are
// skipped (retry idempotency).
func (r outboxRepo) Enqueue(ctx context.Context, b store.EnqueueBatch) (store.EnqueueResult, error) {
	now := b.Now
	if now.IsZero() {
		now = r.s.now()
	}
	req := b.Request
	if req.ID == "" {
		req.ID = domain.NewID()
	}
	if req.ReceivedAt.IsZero() {
		req.ReceivedAt = now
	}
	windowCut := ms(now.Add(-b.IdempotencyWindow))

	var res store.EnqueueResult
	err := r.s.withTx(ctx, func(tx pgx.Tx) error {
		res = store.EnqueueResult{} // fn may run again after a deadlock retry
		if _, err := tx.Exec(ctx, insertRequestSQL+` ON CONFLICT (id) DO NOTHING`, requestArgs(req)...); err != nil {
			return fmt.Errorf("insert request: %w", mapErr(err, store.ErrNotFound))
		}
		for _, it := range b.Items {
			d := it.Delivery
			if d.ID == "" {
				d.ID = domain.NewID()
			}
			if d.RequestID == "" {
				d.RequestID = req.ID
			}
			if d.Status == "" {
				d.Status = domain.DeliveryPending
			}
			if d.CreatedAt.IsZero() {
				d.CreatedAt = now
			}
			if d.UpdatedAt.IsZero() {
				d.UpdatedAt = d.CreatedAt
			}
			if d.NextAttemptAt.IsZero() {
				d.NextAttemptAt = now
			}
			if d.DedupeKey != "" {
				// Exact window: release a key that is older than the window.
				if _, err := tx.Exec(ctx,
					`UPDATE deliveries SET dedupe_key = NULL WHERE dedupe_key = $1 AND created_at < $2`,
					d.DedupeKey, windowCut); err != nil {
					return fmt.Errorf("release dedupe key: %w", err)
				}
			}
			args, err := deliveryArgs(d)
			if err != nil {
				return err
			}
			ins, err := tx.Exec(ctx, insertDeliverySQL, args...)
			if err != nil {
				return fmt.Errorf("insert delivery: %w", mapErr(err, store.ErrNotFound))
			}
			if ins.RowsAffected() == 0 {
				res.Duplicates++
				continue
			}
			res.Inserted = append(res.Inserted, d.ID)
			for _, m := range it.RepeatMarks {
				if _, err := tx.Exec(ctx, `INSERT INTO repeat_state (endpoint_id, state_hash, last_notified_at, expires_at)
 VALUES ($1,$2,$3,$4)
 ON CONFLICT (endpoint_id, state_hash)
 DO UPDATE SET last_notified_at = excluded.last_notified_at, expires_at = excluded.expires_at`,
					m.EndpointID, m.StateHash, ms(now), ms(m.ExpiresAt)); err != nil {
					return fmt.Errorf("write repeat mark: %w", mapErr(err, store.ErrNotFound))
				}
			}
		}
		if len(res.Inserted) == 0 && res.Duplicates > 0 {
			if _, err := tx.Exec(ctx, `UPDATE requests SET outcome = $1, http_status = 200 WHERE id = $2`,
				string(domain.RequestDuplicate), req.ID); err != nil {
				return fmt.Errorf("mark request duplicate: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return store.EnqueueResult{}, fmt.Errorf("postgres: enqueue: %w", err)
	}
	return res, nil
}

// claimSQL leases up to $2 due rows in one statement: FOR UPDATE SKIP LOCKED
// lets concurrent claimers (also from other instances) pick disjoint rows.
var claimSQL = `WITH due AS (
    SELECT id FROM deliveries
     WHERE (status = 'pending' AND next_attempt_at <= $1)
        OR (status = 'leased'  AND lease_until     <= $1)
     ORDER BY next_attempt_at, id
     LIMIT $2
     FOR UPDATE SKIP LOCKED
)
UPDATE deliveries d
   SET status = 'leased',
       lease_owner = $3,
       lease_until = $4,
       attempts = d.attempts + CASE WHEN d.status = 'leased' THEN 1 ELSE 0 END,
       updated_at = $1
  FROM due
 WHERE d.id = due.id
RETURNING ` + deliveryColsD

// Claim atomically leases up to p.Limit due rows. An expired lease is reclaimed
// and its attempts incremented (the previous owner may have sent the message).
func (r outboxRepo) Claim(ctx context.Context, p store.ClaimParams) ([]domain.Delivery, error) {
	if p.Owner == "" {
		return nil, errors.New("store: claim needs a lease owner")
	}
	if p.Limit <= 0 {
		return nil, nil
	}
	out, err := queryAll(ctx, r.s.pool, scanDelivery, claimSQL, ms(p.Now), p.Limit, p.Owner, ms(p.Now.Add(p.Lease)))
	if err != nil {
		return nil, fmt.Errorf("postgres: claim deliveries: %w", err)
	}
	// RETURNING order is unspecified; hand rows out in due order.
	slices.SortFunc(out, func(a, b domain.Delivery) int {
		if c := a.NextAttemptAt.Compare(b.NextAttemptAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// Settle applies the result of one send attempt, fenced by the lease owner, and
// appends the attempt row in the same transaction.
func (r outboxRepo) Settle(ctx context.Context, s store.Settlement) error {
	now := s.Now
	if now.IsZero() {
		now = r.s.now()
	}
	var q string
	var args []any
	// last_error / last_error_kind are only overwritten by a non-empty value so
	// that a success or a release keeps the history of the previous failure.
	const keepErr = `last_error = CASE WHEN $1::text = '' THEN last_error ELSE $1::text END,
 last_error_kind = CASE WHEN $2::text = '' THEN last_error_kind ELSE $2::text END,`
	const fence = ` WHERE id = $3::text AND status = 'leased' AND lease_owner = $4::text`
	switch s.Kind {
	case store.SettleDelivered:
		q = `UPDATE deliveries SET status = 'delivered', ` + keepErr + ` provider_message_id = $5::text, delivered_at = $6::bigint,
 updated_at = $6::bigint, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, s.ProviderMessageID, ms(now)}
	case store.SettleRetry:
		q = `UPDATE deliveries SET status = 'pending', attempts = attempts + 1, ` + keepErr + ` next_attempt_at = $5::bigint,
 updated_at = $6::bigint, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, ms(s.NextAttemptAt), ms(now)}
	case store.SettleDefer:
		q = `UPDATE deliveries SET status = 'pending', ` + keepErr + ` next_attempt_at = $5::bigint,
 updated_at = $6::bigint, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, ms(s.NextAttemptAt), ms(now)}
	case store.SettleDead:
		// Permanent and exhausted failures are counted; an expiry is not.
		inc := 1
		if s.DeadReason == "expired" {
			inc = 0
		}
		q = `UPDATE deliveries SET status = 'dead', attempts = attempts + $7::int, ` + keepErr + ` dead_reason = $5::text,
 updated_at = $6::bigint, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, s.DeadReason, ms(now), inc}
	case store.SettleRelease:
		q = `UPDATE deliveries SET status = 'pending', ` + keepErr + ` next_attempt_at = $5::bigint,
 updated_at = $5::bigint, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, ms(now)}
	default:
		return fmt.Errorf("store: unknown settle kind %d", s.Kind)
	}

	err := r.s.withTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("update delivery: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return store.ErrLeaseLost
		}
		a := s.Attempt
		if a.Outcome == "" {
			return nil
		}
		if a.ID == "" {
			a.ID = domain.NewID()
		}
		if a.StartedAt.IsZero() {
			a.StartedAt = now
		}
		var attemptNo any
		if a.AttemptNo > 0 {
			attemptNo = a.AttemptNo
		}
		_, err = tx.Exec(ctx, `INSERT INTO delivery_attempts (id, delivery_id, attempt_no, started_at, duration_ms,
 outcome, error_kind, error, provider_code, http_status)
 VALUES ($1, $2::text, COALESCE($3::int, (SELECT COALESCE(MAX(attempt_no), 0) + 1 FROM delivery_attempts WHERE delivery_id = $2::text)),
 $4, $5, $6, $7, $8, $9, $10)`,
			a.ID, s.DeliveryID, attemptNo, ms(a.StartedAt), a.Duration.Milliseconds(), string(a.Outcome),
			a.ErrorKind, a.Error, a.ProviderCode, a.HTTPStatus)
		if err != nil {
			return fmt.Errorf("record attempt: %w", err)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrLeaseLost) {
			return err
		}
		return fmt.Errorf("postgres: settle delivery: %w", err)
	}
	return nil
}

func scanAttempt(r scanner) (domain.Attempt, error) {
	var (
		a       domain.Attempt
		started int64
		durMS   int64
		outcome string
	)
	if err := r.Scan(&a.ID, &a.DeliveryID, &a.AttemptNo, &started, &durMS, &outcome, &a.ErrorKind, &a.Error,
		&a.ProviderCode, &a.HTTPStatus); err != nil {
		return domain.Attempt{}, err
	}
	a.StartedAt = fromMS(started)
	a.Duration = time.Duration(durMS) * time.Millisecond
	a.Outcome = domain.AttemptOutcome(outcome)
	return a, nil
}

// Get returns one delivery and its attempts ordered by attempt number.
func (r outboxRepo) Get(ctx context.Context, id string) (domain.Delivery, []domain.Attempt, error) {
	d, err := scanDelivery(r.s.pool.QueryRow(ctx, `SELECT `+deliveryCols+` FROM deliveries WHERE id = $1`, id))
	if err != nil {
		return domain.Delivery{}, nil, fmt.Errorf("postgres: get delivery: %w", mapErr(err, store.ErrConflict))
	}
	attempts, err := queryAll(ctx, r.s.pool, scanAttempt, `SELECT id, delivery_id, attempt_no, started_at, duration_ms,
 outcome, error_kind, error, provider_code, http_status FROM delivery_attempts WHERE delivery_id = $1
 ORDER BY attempt_no, started_at, id`, id)
	if err != nil {
		return domain.Delivery{}, nil, fmt.Errorf("postgres: get delivery attempts: %w", err)
	}
	return d, attempts, nil
}

// List pages deliveries newest first (created_at DESC, id DESC). Since is
// inclusive, Until exclusive.
// deliveryWhere builds the WHERE clause of a delivery filter (shared by List and CountByStatus).
func deliveryWhere(f store.DeliveryFilter) *where {
	var w where
	if f.EndpointID != "" {
		w.add("endpoint_id = %s", f.EndpointID)
	}
	if len(f.Status) > 0 {
		st := make([]string, len(f.Status))
		for i, s := range f.Status {
			st[i] = string(s)
		}
		w.add("status = ANY(%s)", st)
	}
	if !f.Since.IsZero() {
		w.add("created_at >= %s", ms(f.Since))
	}
	if !f.Until.IsZero() {
		w.add("created_at < %s", ms(f.Until))
	}
	if f.IsTest != nil {
		w.add("is_test = %s", *f.IsTest)
	}
	return &w
}

// CountByStatus counts the deliveries that match f, per status, in one GROUP BY query.
// Statuses with no rows are absent from the map.
func (r outboxRepo) CountByStatus(ctx context.Context, f store.DeliveryFilter) (map[domain.DeliveryStatus]int64, error) {
	w := deliveryWhere(f)
	q := `SELECT status, COUNT(*) FROM deliveries` + w.sql() + ` GROUP BY status` //nolint:gosec // G202: clauses are constants with bound values
	rows, err := r.s.pool.Query(ctx, q, w.args...)
	if err != nil {
		return nil, fmt.Errorf("postgres: count deliveries: %w", err)
	}
	defer rows.Close()
	out := map[domain.DeliveryStatus]int64{}
	for rows.Next() {
		var st string
		var n int64
		if err := rows.Scan(&st, &n); err != nil {
			return nil, fmt.Errorf("postgres: count deliveries: %w", err)
		}
		out[domain.DeliveryStatus(st)] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: count deliveries: %w", err)
	}
	return out, nil
}

func (r outboxRepo) List(ctx context.Context, f store.DeliveryFilter, p store.Page) (store.PageResult[domain.Delivery], error) {
	w := *deliveryWhere(f)
	if p.Cursor != "" {
		ts, id, err := decodeCursor(p.Cursor)
		if err != nil {
			return store.PageResult[domain.Delivery]{}, err
		}
		w.add("(created_at < %[1]s OR (created_at = %[1]s AND id < %[2]s))", ts, id)
	}
	limit := clampLimit(p.Limit)
	q := `SELECT ` + deliveryCols + ` FROM deliveries` + w.sql() + //nolint:gosec // G202: clauses are constants with bound values
		` ORDER BY created_at DESC, id DESC LIMIT ` + w.arg(limit+1)
	items, err := queryAll(ctx, r.s.pool, scanDelivery, q, w.args...)
	if err != nil {
		return store.PageResult[domain.Delivery]{}, fmt.Errorf("postgres: list deliveries: %w", err)
	}
	out := store.PageResult[domain.Delivery]{Items: items}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		last := out.Items[limit-1]
		out.NextCursor = encodeCursor(ms(last.CreatedAt), last.ID)
	}
	return out, nil
}

// transition runs a guarded status UPDATE; zero rows distinguishes a missing
// delivery (ErrNotFound) from a wrong state (ErrConflict).
func (r outboxRepo) transition(ctx context.Context, id, q string, args ...any) error {
	return r.s.withTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("update delivery: %w", err)
		}
		if tag.RowsAffected() > 0 {
			return nil
		}
		var one int
		err = tx.QueryRow(ctx, `SELECT 1 FROM deliveries WHERE id = $1`, id).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("look up delivery: %w", err)
		}
		return fmt.Errorf("%w: delivery is in a state that does not allow this transition", store.ErrConflict)
	})
}

// Requeue moves a dead or cancelled delivery back to pending with attempts reset,
// due now, and with expires_at renewed by the original lifetime
// (expires_at - created_at).
func (r outboxRepo) Requeue(ctx context.Context, id string) error {
	err := r.transition(ctx, id, `UPDATE deliveries SET status = 'pending', attempts = 0, next_attempt_at = $1::bigint,
 dead_reason = '', lease_owner = '', lease_until = 0, updated_at = $1::bigint,
 expires_at = $1::bigint + GREATEST(expires_at - created_at, 0)
 WHERE id = $2 AND status IN ('dead', 'cancelled')`, ms(r.s.now()), id)
	if err != nil {
		return fmt.Errorf("postgres: requeue delivery: %w", err)
	}
	return nil
}

// Cancel moves a pending delivery to cancelled.
func (r outboxRepo) Cancel(ctx context.Context, id string) error {
	err := r.transition(ctx, id, `UPDATE deliveries SET status = 'cancelled', updated_at = $1
 WHERE id = $2 AND status = 'pending'`, ms(r.s.now()), id)
	if err != nil {
		return fmt.Errorf("postgres: cancel delivery: %w", err)
	}
	return nil
}

// Stats counts pending, leased and dead rows; OldestPendingAt is the smallest
// next_attempt_at among pending rows (the oldest due work), zero if none.
func (r outboxRepo) Stats(ctx context.Context) (store.QueueStats, error) {
	var (
		st     store.QueueStats
		oldest *int64
	)
	err := r.s.pool.QueryRow(ctx, `SELECT
 COUNT(*) FILTER (WHERE status = 'pending'),
 COUNT(*) FILTER (WHERE status = 'leased'),
 COUNT(*) FILTER (WHERE status = 'dead'),
 MIN(next_attempt_at) FILTER (WHERE status = 'pending')
 FROM deliveries WHERE status IN ('pending', 'leased', 'dead')`).
		Scan(&st.Pending, &st.Leased, &st.Dead, &oldest)
	if err != nil {
		return store.QueueStats{}, fmt.Errorf("postgres: queue stats: %w", err)
	}
	if oldest != nil {
		st.OldestPendingAt = fromMS(*oldest)
	}
	return st, nil
}
