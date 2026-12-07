package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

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
		payload                 sql.NullString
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
		return domain.RequestLog{}, fmt.Errorf("sqlite: request tags: %w", terr)
	}
	rl.Payload = payload.String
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
	if _, err := r.s.wdb.ExecContext(ctx, insertRequestSQL, requestArgs(rl)...); err != nil {
		return fmt.Errorf("sqlite: insert request: %w", mapErr(err, store.ErrNotFound))
	}
	return nil
}

func (r requestRepo) Get(ctx context.Context, id string) (domain.RequestLog, error) {
	rl, err := scanRequest(r.s.rdb.QueryRowContext(ctx, `SELECT `+requestCols+` FROM requests WHERE id = ?`, id))
	if err != nil {
		return domain.RequestLog{}, fmt.Errorf("sqlite: get request: %w", mapErr(err, store.ErrConflict))
	}
	return rl, nil
}

// requestWhere builds the WHERE clauses of a request filter (shared by List and the counts).
func requestWhere(f store.RequestFilter) (where []string, args []any) {
	if f.EndpointID != "" {
		where = append(where, "endpoint_id = ?")
		args = append(args, f.EndpointID)
	}
	if len(f.Outcome) > 0 {
		where = append(where, "outcome IN ("+placeholders(len(f.Outcome))+")")
		for _, o := range f.Outcome {
			args = append(args, string(o))
		}
	}
	if !f.Since.IsZero() {
		where = append(where, "received_at >= ?")
		args = append(args, ms(f.Since))
	}
	if !f.Until.IsZero() {
		where = append(where, "received_at < ?")
		args = append(args, ms(f.Until))
	}
	return where, args
}

// CountByOutcome counts the requests that match f, per outcome, in one GROUP BY query.
func (r requestRepo) CountByOutcome(ctx context.Context, f store.RequestFilter) (map[domain.RequestOutcome]int64, error) {
	where, args := requestWhere(f)
	q := `SELECT outcome, COUNT(*) FROM requests`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ") // #nosec G202 -- clauses are constants with bound values
	}
	q += ` GROUP BY outcome`
	rows, err := r.s.rdb.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: count requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[domain.RequestOutcome]int64{}
	for rows.Next() {
		var o string
		var n int64
		if err := rows.Scan(&o, &n); err != nil {
			return nil, fmt.Errorf("sqlite: count requests: %w", err)
		}
		out[domain.RequestOutcome(o)] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: count requests: %w", err)
	}
	return out, nil
}

// AlertCount adds up alert_count over the requests that match f.
func (r requestRepo) AlertCount(ctx context.Context, f store.RequestFilter) (int64, error) {
	where, args := requestWhere(f)
	q := `SELECT COALESCE(SUM(alert_count), 0) FROM requests`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ") //nolint:gosec // G202: clauses are constants with bound values
	}
	var n int64
	if err := r.s.rdb.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("sqlite: sum request alerts: %w", err)
	}
	return n, nil
}

// List pages requests newest first (received_at DESC, id DESC). Since is
// inclusive, Until exclusive.
func (r requestRepo) List(ctx context.Context, f store.RequestFilter, p store.Page) (store.PageResult[domain.RequestLog], error) {
	where, args := requestWhere(f)
	if p.Cursor != "" {
		ts, id, err := decodeCursor(p.Cursor)
		if err != nil {
			return store.PageResult[domain.RequestLog]{}, err
		}
		where = append(where, "(received_at < ? OR (received_at = ? AND id < ?))")
		args = append(args, ts, ts, id)
	}
	limit := clampLimit(p.Limit)
	q := `SELECT ` + requestCols + ` FROM requests`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ") // #nosec G202 -- clauses are constants with bound values
	}
	q += ` ORDER BY received_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := r.s.rdb.QueryContext(ctx, q, args...)
	if err != nil {
		return store.PageResult[domain.RequestLog]{}, fmt.Errorf("sqlite: list requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out store.PageResult[domain.RequestLog]
	for rows.Next() {
		rl, err := scanRequest(rows)
		if err != nil {
			return store.PageResult[domain.RequestLog]{}, fmt.Errorf("sqlite: list requests: %w", err)
		}
		out.Items = append(out.Items, rl)
	}
	if err := rows.Err(); err != nil {
		return store.PageResult[domain.RequestLog]{}, fmt.Errorf("sqlite: list requests: %w", err)
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		last := out.Items[limit-1]
		out.NextCursor = encodeCursor(ms(last.ReceivedAt), last.ID)
	}
	return out, nil
}
