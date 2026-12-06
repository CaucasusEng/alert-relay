package postgres

import (
	"context"
	"fmt"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type requestRepo struct{ s *Store }

const requestCols = `id, endpoint_id, received_at, remote_ip, method, content_length, user_agent, source_requested,
 source_detected, detect_outcome, detect_score, format, outcome, http_status, alert_count, firing_count, group_key,
 truncated_alerts, error, payload, duration_ms, tags`

func scanRequest(r scanner) (domain.RequestLog, error) {
	var (
		rl                      domain.RequestLog
		received                int64
		srcReq, srcDet, outcome string
		payload                 *string
		tagsRaw                 *string
	)
	if err := r.Scan(&rl.ID, &rl.EndpointID, &received, &rl.RemoteIP, &rl.Method, &rl.ContentLength, &rl.UserAgent,
		&srcReq, &srcDet, &rl.DetectOutcome, &rl.DetectScore, &rl.Format, &outcome, &rl.HTTPStatus, &rl.AlertCount,
		&rl.FiringCount, &rl.GroupKey, &rl.TruncatedAlerts, &rl.Error, &payload, &rl.DurationMS, &tagsRaw); err != nil {
		return domain.RequestLog{}, err
	}
	rl.ReceivedAt = fromMS(received)
	rl.SourceRequested = domain.SourceKind(srcReq)
	rl.SourceDetected = domain.SourceKind(srcDet)
	rl.Outcome = domain.RequestOutcome(outcome)
	var terr error
	if rl.Tags, terr = store.DecodeTags(tagsRaw); terr != nil {
		return domain.RequestLog{}, fmt.Errorf("postgres: request tags: %w", terr)
	}
	if payload != nil {
		rl.Payload = *payload
	}
	return rl, nil
}

// Insert stores a request that produced no deliveries.
func (r requestRepo) Insert(ctx context.Context, rl domain.RequestLog) error {
	if rl.ID == "" {
		rl.ID = domain.NewID()
	}
	if rl.ReceivedAt.IsZero() {
		rl.ReceivedAt = r.s.now()
	}
	if _, err := r.s.pool.Exec(ctx, insertRequestSQL, requestArgs(rl)...); err != nil {
		return fmt.Errorf("postgres: insert request: %w", mapErr(err, store.ErrNotFound))
	}
	return nil
}

func (r requestRepo) Get(ctx context.Context, id string) (domain.RequestLog, error) {
	rl, err := scanRequest(r.s.pool.QueryRow(ctx, `SELECT `+requestCols+` FROM requests WHERE id = $1`, id))
	if err != nil {
		return domain.RequestLog{}, fmt.Errorf("postgres: get request: %w", mapErr(err, store.ErrConflict))
	}
	return rl, nil
}

// requestWhere builds the WHERE clause of a request filter (shared by List and the counts).
func requestWhere(f store.RequestFilter) *where {
	var w where
	if f.EndpointID != "" {
		w.add("endpoint_id = %s", f.EndpointID)
	}
	if len(f.Outcome) > 0 {
		oc := make([]string, len(f.Outcome))
		for i, o := range f.Outcome {
			oc[i] = string(o)
		}
		w.add("outcome = ANY(%s)", oc)
	}
	if !f.Since.IsZero() {
		w.add("received_at >= %s", ms(f.Since))
	}
	if !f.Until.IsZero() {
		w.add("received_at < %s", ms(f.Until))
	}
	return &w
}

// CountByOutcome counts the requests that match f, per outcome, in one GROUP BY query.
func (r requestRepo) CountByOutcome(ctx context.Context, f store.RequestFilter) (map[domain.RequestOutcome]int64, error) {
	w := requestWhere(f)
	q := `SELECT outcome, COUNT(*) FROM requests` + w.sql() + ` GROUP BY outcome` //nolint:gosec // G202: clauses are constants with bound values
	rows, err := r.s.pool.Query(ctx, q, w.args...)
	if err != nil {
		return nil, fmt.Errorf("postgres: count requests: %w", err)
	}
	defer rows.Close()
	out := map[domain.RequestOutcome]int64{}
	for rows.Next() {
		var o string
		var n int64
		if err := rows.Scan(&o, &n); err != nil {
			return nil, fmt.Errorf("postgres: count requests: %w", err)
		}
		out[domain.RequestOutcome(o)] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: count requests: %w", err)
	}
	return out, nil
}

// AlertCount adds up alert_count over the requests that match f.
func (r requestRepo) AlertCount(ctx context.Context, f store.RequestFilter) (int64, error) {
	w := requestWhere(f)
	q := `SELECT COALESCE(SUM(alert_count), 0)::bigint FROM requests` + w.sql() //nolint:gosec // G202: clauses are constants with bound values
	var n int64
	if err := r.s.pool.QueryRow(ctx, q, w.args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("postgres: sum request alerts: %w", err)
	}
	return n, nil
}

// List pages requests newest first (received_at DESC, id DESC). Since is
// inclusive, Until exclusive.
func (r requestRepo) List(ctx context.Context, f store.RequestFilter, p store.Page) (store.PageResult[domain.RequestLog], error) {
	w := *requestWhere(f)
	if p.Cursor != "" {
		ts, id, err := decodeCursor(p.Cursor)
		if err != nil {
			return store.PageResult[domain.RequestLog]{}, err
		}
		w.add("(received_at < %[1]s OR (received_at = %[1]s AND id < %[2]s))", ts, id)
	}
	limit := clampLimit(p.Limit)
	q := `SELECT ` + requestCols + ` FROM requests` + w.sql() + //nolint:gosec // G202: clauses are constants with bound values
		` ORDER BY received_at DESC, id DESC LIMIT ` + w.arg(limit+1)
	items, err := queryAll(ctx, r.s.pool, scanRequest, q, w.args...)
	if err != nil {
		return store.PageResult[domain.RequestLog]{}, fmt.Errorf("postgres: list requests: %w", err)
	}
	out := store.PageResult[domain.RequestLog]{Items: items}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		last := out.Items[limit-1]
		out.NextCursor = encodeCursor(ms(last.ReceivedAt), last.ID)
	}
	return out, nil
}
