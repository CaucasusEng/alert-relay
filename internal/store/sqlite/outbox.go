package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type outboxRepo struct{ s *Store }

const deliveryCols = `id, endpoint_id, request_id, rule_id, rule_name, provider, connection_id, destination, message,
 dialect, source, group_key, alert_count, status, attempts, max_attempts, next_attempt_at, lease_owner, lease_until,
 dedupe_key, is_test, last_error, last_error_kind, dead_reason, provider_message_id, created_at, updated_at,
 delivered_at, expires_at`

// insertDeliverySQL skips a row whose dedupe key already exists (idempotent retry).
//
// #nosec G202 -- only constants and "?" placeholders are concatenated
var insertDeliverySQL = `INSERT INTO deliveries (` + deliveryCols + `) VALUES (` + placeholders(29) + `)
 ON CONFLICT (dedupe_key) WHERE dedupe_key IS NOT NULL DO NOTHING`

func scanDelivery(r scanner) (domain.Delivery, error) {
	var (
		d                     domain.Delivery
		reqID, dedupe         sql.NullString
		dest, dialect, source string
		status                string
		isTest                int
		next, leaseUntil      int64
		created, updated      int64
		delivered, expires    int64
	)
	if err := r.Scan(&d.ID, &d.EndpointID, &reqID, &d.RuleID, &d.RuleName, &d.Provider, &d.ConnectionID, &dest,
		&d.Message, &dialect, &source, &d.GroupKey, &d.AlertCount, &status, &d.Attempts, &d.MaxAttempts, &next,
		&d.LeaseOwner, &leaseUntil, &dedupe, &isTest, &d.LastError, &d.LastErrorKind, &d.DeadReason,
		&d.ProviderMessageID, &created, &updated, &delivered, &expires); err != nil {
		return domain.Delivery{}, err
	}
	d.RequestID = reqID.String
	d.Destination = json.RawMessage(dest)
	d.Dialect = domain.Dialect(dialect)
	d.Source = domain.SourceKind(source)
	d.Status = domain.DeliveryStatus(status)
	d.NextAttemptAt = fromMS(next)
	d.LeaseUntil = fromMS(leaseUntil)
	d.DedupeKey = dedupe.String
	d.IsTest = isTest != 0
	d.CreatedAt = fromMS(created)
	d.UpdatedAt = fromMS(updated)
	d.DeliveredAt = fromMS(delivered)
	d.ExpiresAt = fromMS(expires)
	return d, nil
}

const insertRequestSQL = `INSERT INTO requests (id, endpoint_id, received_at, remote_ip, method, content_length,
 user_agent, source_requested, source_detected, detect_outcome, detect_score, format, outcome, http_status,
 alert_count, firing_count, group_key, truncated_alerts, error, payload, duration_ms, tags)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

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
		d.MaxAttempts, ms(d.NextAttemptAt), d.LeaseOwner, ms(d.LeaseUntil), nullStr(d.DedupeKey), b2i(d.IsTest),
		d.LastError, d.LastErrorKind, d.DeadReason, d.ProviderMessageID, ms(d.CreatedAt), ms(d.UpdatedAt),
		ms(d.DeliveredAt), ms(d.ExpiresAt)}, nil
}

// Enqueue writes the request row, every delivery row and the repeat marks of
// inserted rows in one transaction. Rows whose dedupe key already exists are
// skipped (retry idempotency).
func (r outboxRepo) Enqueue(ctx context.Context, b store.EnqueueBatch) (store.EnqueueResult, error) {
	var res store.EnqueueResult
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

	err := r.s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, insertRequestSQL+` ON CONFLICT (id) DO NOTHING`, requestArgs(req)...); err != nil {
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
				if _, err := tx.ExecContext(ctx,
					`UPDATE deliveries SET dedupe_key = NULL WHERE dedupe_key = ? AND created_at < ?`,
					d.DedupeKey, windowCut); err != nil {
					return fmt.Errorf("release dedupe key: %w", err)
				}
			}
			args, err := deliveryArgs(d)
			if err != nil {
				return err
			}
			ins, err := tx.ExecContext(ctx, insertDeliverySQL, args...)
			if err != nil {
				return fmt.Errorf("insert delivery: %w", mapErr(err, store.ErrNotFound))
			}
			n, err := ins.RowsAffected()
			if err != nil {
				return fmt.Errorf("insert delivery rows affected: %w", err)
			}
			if n == 0 {
				res.Duplicates++
				continue
			}
			res.Inserted = append(res.Inserted, d.ID)
			for _, m := range it.RepeatMarks {
				if _, err := tx.ExecContext(ctx, `INSERT INTO repeat_state (endpoint_id, state_hash, last_notified_at, expires_at)
 VALUES (?,?,?,?)
 ON CONFLICT (endpoint_id, state_hash)
 DO UPDATE SET last_notified_at = excluded.last_notified_at, expires_at = excluded.expires_at`,
					m.EndpointID, m.StateHash, ms(now), ms(m.ExpiresAt)); err != nil {
					return fmt.Errorf("write repeat mark: %w", mapErr(err, store.ErrNotFound))
				}
			}
		}
		if len(res.Inserted) == 0 && res.Duplicates > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE requests SET outcome = ?, http_status = 200 WHERE id = ?`,
				string(domain.RequestDuplicate), req.ID); err != nil {
				return fmt.Errorf("mark request duplicate: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return store.EnqueueResult{}, fmt.Errorf("sqlite: enqueue: %w", err)
	}
	return res, nil
}

// Claim leases up to p.Limit due rows in one UPDATE ... RETURNING on the
// single-connection write pool, so no two workers can receive the same row.
func (r outboxRepo) Claim(ctx context.Context, p store.ClaimParams) ([]domain.Delivery, error) {
	if p.Owner == "" {
		return nil, errors.New("store: claim needs a lease owner")
	}
	if p.Limit <= 0 {
		return nil, nil
	}
	rows, err := r.s.wdb.QueryContext(ctx, `UPDATE deliveries
   SET status = 'leased',
       lease_owner = ?1,
       lease_until = ?2,
       attempts = attempts + CASE WHEN status = 'leased' THEN 1 ELSE 0 END,
       updated_at = ?3
 WHERE id IN (
        SELECT id FROM deliveries
         WHERE (status = 'pending' AND next_attempt_at <= ?3)
            OR (status = 'leased'  AND lease_until     <= ?3)
         ORDER BY next_attempt_at, id
         LIMIT ?4)
RETURNING `+deliveryCols, p.Owner, ms(p.Now.Add(p.Lease)), ms(p.Now), p.Limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite: claim deliveries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Delivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlite: claim deliveries: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: claim deliveries: %w", err)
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
	const keepErr = `last_error = CASE WHEN ?1 = '' THEN last_error ELSE ?1 END,
 last_error_kind = CASE WHEN ?2 = '' THEN last_error_kind ELSE ?2 END,`
	const fence = ` WHERE id = ?3 AND status = 'leased' AND lease_owner = ?4`
	switch s.Kind {
	case store.SettleDelivered:
		q = `UPDATE deliveries SET status = 'delivered', ` + keepErr + ` provider_message_id = ?5, delivered_at = ?6,
 updated_at = ?6, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, s.ProviderMessageID, ms(now)}
	case store.SettleRetry:
		q = `UPDATE deliveries SET status = 'pending', attempts = attempts + 1, ` + keepErr + ` next_attempt_at = ?5,
 updated_at = ?6, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, ms(s.NextAttemptAt), ms(now)}
	case store.SettleDefer:
		q = `UPDATE deliveries SET status = 'pending', ` + keepErr + ` next_attempt_at = ?5,
 updated_at = ?6, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, ms(s.NextAttemptAt), ms(now)}
	case store.SettleDead:
		// Permanent and exhausted failures are counted; an expiry is not.
		inc := 1
		if s.DeadReason == "expired" {
			inc = 0
		}
		q = `UPDATE deliveries SET status = 'dead', attempts = attempts + ?7, ` + keepErr + ` dead_reason = ?5,
 updated_at = ?6, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, s.DeadReason, ms(now), inc}
	case store.SettleRelease:
		q = `UPDATE deliveries SET status = 'pending', ` + keepErr + ` next_attempt_at = ?5,
 updated_at = ?5, lease_owner = '', lease_until = 0` + fence
		args = []any{s.LastError, s.LastErrorKind, s.DeliveryID, s.LeaseOwner, ms(now)}
	default:
		return fmt.Errorf("store: unknown settle kind %d", s.Kind)
	}

	err := r.s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("update delivery: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("update delivery rows affected: %w", err)
		}
		if n == 0 {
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
		attemptNo := any(a.AttemptNo)
		if a.AttemptNo <= 0 {
			attemptNo = nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO delivery_attempts (id, delivery_id, attempt_no, started_at, duration_ms,
 outcome, error_kind, error, provider_code, http_status)
 VALUES (?1, ?2, COALESCE(?3, (SELECT COALESCE(MAX(attempt_no), 0) + 1 FROM delivery_attempts WHERE delivery_id = ?2)),
 ?4, ?5, ?6, ?7, ?8, ?9, ?10)`,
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
		return fmt.Errorf("sqlite: settle delivery: %w", err)
	}
	return nil
}

// Get returns one delivery and its attempts ordered by attempt number.
func (r outboxRepo) Get(ctx context.Context, id string) (domain.Delivery, []domain.Attempt, error) {
	d, err := scanDelivery(r.s.rdb.QueryRowContext(ctx, `SELECT `+deliveryCols+` FROM deliveries WHERE id = ?`, id))
	if err != nil {
		return domain.Delivery{}, nil, fmt.Errorf("sqlite: get delivery: %w", mapErr(err, store.ErrConflict))
	}
	rows, err := r.s.rdb.QueryContext(ctx, `SELECT id, delivery_id, attempt_no, started_at, duration_ms, outcome,
 error_kind, error, provider_code, http_status FROM delivery_attempts WHERE delivery_id = ?
 ORDER BY attempt_no, started_at, id`, id)
	if err != nil {
		return domain.Delivery{}, nil, fmt.Errorf("sqlite: get delivery attempts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var attempts []domain.Attempt
	for rows.Next() {
		var (
			a       domain.Attempt
			started int64
			durMS   int64
			outcome string
		)
		if err := rows.Scan(&a.ID, &a.DeliveryID, &a.AttemptNo, &started, &durMS, &outcome, &a.ErrorKind, &a.Error,
			&a.ProviderCode, &a.HTTPStatus); err != nil {
			return domain.Delivery{}, nil, fmt.Errorf("sqlite: get delivery attempts: %w", err)
		}
		a.StartedAt = fromMS(started)
		a.Duration = time.Duration(durMS) * time.Millisecond
		a.Outcome = domain.AttemptOutcome(outcome)
		attempts = append(attempts, a)
	}
	if err := rows.Err(); err != nil {
		return domain.Delivery{}, nil, fmt.Errorf("sqlite: get delivery attempts: %w", err)
	}
	return d, attempts, nil
}

// List pages deliveries newest first (created_at DESC, id DESC). Since is
// inclusive, Until exclusive.
// deliveryWhere builds the WHERE clauses of a delivery filter (shared by List and CountByStatus).
func deliveryWhere(f store.DeliveryFilter) (where []string, args []any) {
	if f.EndpointID != "" {
		where = append(where, "endpoint_id = ?")
		args = append(args, f.EndpointID)
	}
	if len(f.Status) > 0 {
		where = append(where, "status IN ("+placeholders(len(f.Status))+")")
		for _, st := range f.Status {
			args = append(args, string(st))
		}
	}
	if !f.Since.IsZero() {
		where = append(where, "created_at >= ?")
		args = append(args, ms(f.Since))
	}
	if !f.Until.IsZero() {
		where = append(where, "created_at < ?")
		args = append(args, ms(f.Until))
	}
	if f.IsTest != nil {
		where = append(where, "is_test = ?")
		args = append(args, b2i(*f.IsTest))
	}
	return where, args
}

// CountByStatus counts the deliveries that match f, per status, in one GROUP BY query.
// Statuses with no rows are absent from the map.
func (r outboxRepo) CountByStatus(ctx context.Context, f store.DeliveryFilter) (map[domain.DeliveryStatus]int64, error) {
	where, args := deliveryWhere(f)
	q := `SELECT status, COUNT(*) FROM deliveries`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ") // #nosec G202 -- clauses are constants with bound values
	}
	q += ` GROUP BY status`
	rows, err := r.s.rdb.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: count deliveries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[domain.DeliveryStatus]int64{}
	for rows.Next() {
		var st string
		var n int64
		if err := rows.Scan(&st, &n); err != nil {
			return nil, fmt.Errorf("sqlite: count deliveries: %w", err)
		}
		out[domain.DeliveryStatus(st)] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: count deliveries: %w", err)
	}
	return out, nil
}

func (r outboxRepo) List(ctx context.Context, f store.DeliveryFilter, p store.Page) (store.PageResult[domain.Delivery], error) {
	where, args := deliveryWhere(f)
	if p.Cursor != "" {
		ts, id, err := decodeCursor(p.Cursor)
		if err != nil {
			return store.PageResult[domain.Delivery]{}, err
		}
		where = append(where, "(created_at < ? OR (created_at = ? AND id < ?))")
		args = append(args, ts, ts, id)
	}
	limit := clampLimit(p.Limit)
	q := `SELECT ` + deliveryCols + ` FROM deliveries`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ") // #nosec G202 -- clauses are constants with bound values
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := r.s.rdb.QueryContext(ctx, q, args...)
	if err != nil {
		return store.PageResult[domain.Delivery]{}, fmt.Errorf("sqlite: list deliveries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out store.PageResult[domain.Delivery]
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return store.PageResult[domain.Delivery]{}, fmt.Errorf("sqlite: list deliveries: %w", err)
		}
		out.Items = append(out.Items, d)
	}
	if err := rows.Err(); err != nil {
		return store.PageResult[domain.Delivery]{}, fmt.Errorf("sqlite: list deliveries: %w", err)
	}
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
	return r.s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("update delivery: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("update delivery rows affected: %w", err)
		}
		if n > 0 {
			return nil
		}
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM deliveries WHERE id = ?`, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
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
	now := ms(r.s.now())
	err := r.transition(ctx, id, `UPDATE deliveries SET status = 'pending', attempts = 0, next_attempt_at = ?1,
 dead_reason = '', lease_owner = '', lease_until = 0, updated_at = ?1,
 expires_at = ?1 + MAX(expires_at - created_at, 0)
 WHERE id = ?2 AND status IN ('dead', 'cancelled')`, now, id)
	if err != nil {
		return fmt.Errorf("sqlite: requeue delivery: %w", err)
	}
	return nil
}

// Cancel moves a pending delivery to cancelled.
func (r outboxRepo) Cancel(ctx context.Context, id string) error {
	err := r.transition(ctx, id, `UPDATE deliveries SET status = 'cancelled', updated_at = ?1
 WHERE id = ?2 AND status = 'pending'`, ms(r.s.now()), id)
	if err != nil {
		return fmt.Errorf("sqlite: cancel delivery: %w", err)
	}
	return nil
}

// Stats counts pending, leased and dead rows; OldestPendingAt is the smallest
// next_attempt_at among pending rows (the oldest due work), zero if none.
func (r outboxRepo) Stats(ctx context.Context) (store.QueueStats, error) {
	var (
		st     store.QueueStats
		oldest sql.NullInt64
	)
	err := r.s.rdb.QueryRowContext(ctx, `SELECT
 COALESCE(SUM(status = 'pending'), 0),
 COALESCE(SUM(status = 'leased'), 0),
 COALESCE(SUM(status = 'dead'), 0),
 MIN(CASE WHEN status = 'pending' THEN next_attempt_at END)
 FROM deliveries WHERE status IN ('pending', 'leased', 'dead')`).
		Scan(&st.Pending, &st.Leased, &st.Dead, &oldest)
	if err != nil {
		return store.QueueStats{}, fmt.Errorf("sqlite: queue stats: %w", err)
	}
	if oldest.Valid {
		st.OldestPendingAt = fromMS(oldest.Int64)
	}
	return st, nil
}
