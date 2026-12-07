package sqlite

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// maxClaimIDs bounds one ClaimIDs call (SQLite allows far more variables; the
// queue never asks for more than queue.claim_batch rows).
const maxClaimIDs = 500

var _ store.DispatchRepo = outboxRepo{}

// ClaimIDs leases the due rows among p.IDs in one statement (see store.DispatchRepo).
func (r outboxRepo) ClaimIDs(ctx context.Context, p store.ClaimIDsParams) ([]domain.Delivery, error) {
	if p.Owner == "" {
		return nil, errors.New("store: claim needs a lease owner")
	}
	if len(p.IDs) == 0 {
		return nil, nil
	}
	if len(p.IDs) > maxClaimIDs {
		return nil, fmt.Errorf("sqlite: claim by id: at most %d ids", maxClaimIDs)
	}
	var in strings.Builder
	args := []any{p.Owner, ms(p.Now.Add(p.Lease)), ms(p.Now)}
	for i, id := range p.IDs {
		if i > 0 {
			in.WriteByte(',')
		}
		in.WriteString("?" + strconv.Itoa(i+4))
		args = append(args, id)
	}
	// #nosec G202 -- only constants and numbered placeholders are concatenated
	rows, err := r.s.wdb.QueryContext(ctx, `UPDATE deliveries
   SET status = 'leased',
       lease_owner = ?1,
       lease_until = ?2,
       attempts = attempts + CASE WHEN status = 'leased' THEN 1 ELSE 0 END,
       updated_at = ?3
 WHERE id IN (`+in.String()+`)
   AND ((status = 'pending' AND next_attempt_at <= ?3) OR (status = 'leased' AND lease_until <= ?3))
RETURNING `+deliveryCols, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: claim deliveries by id: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Delivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlite: claim deliveries by id: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: claim deliveries by id: %w", err)
	}
	sortDue(out)
	return out, nil
}

// sortDue hands rows out in due order (RETURNING order is unspecified).
func sortDue(out []domain.Delivery) {
	slices.SortFunc(out, func(a, b domain.Delivery) int {
		if c := a.NextAttemptAt.Compare(b.NextAttemptAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// DueRefs lists the due rows in (At, ID) order, pending rows by next_attempt_at
// and leased rows by lease_until (two indexed scans, merged).
func (r outboxRepo) DueRefs(ctx context.Context, p store.DueParams) ([]store.DueRef, error) {
	if p.Limit <= 0 {
		return nil, nil
	}
	var out []store.DueRef
	for _, q := range []string{
		`SELECT id, next_attempt_at FROM deliveries
  WHERE status = 'pending' AND next_attempt_at <= ?1 AND (next_attempt_at, id) > (?2, ?3)
  ORDER BY next_attempt_at, id LIMIT ?4`,
		`SELECT id, lease_until FROM deliveries
  WHERE status = 'leased' AND lease_until <= ?1 AND (lease_until, id) > (?2, ?3)
  ORDER BY lease_until, id LIMIT ?4`,
	} {
		refs, err := r.queryDue(ctx, q, p)
		if err != nil {
			return nil, err
		}
		out = append(out, refs...)
	}
	slices.SortFunc(out, func(a, b store.DueRef) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(out) > p.Limit {
		out = out[:p.Limit]
	}
	return out, nil
}

// queryDue runs one of the two keyset queries of DueRefs.
func (r outboxRepo) queryDue(ctx context.Context, q string, p store.DueParams) ([]store.DueRef, error) {
	rows, err := r.s.rdb.QueryContext(ctx, q, ms(p.Until), ms(p.After.At), p.After.ID, p.Limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list due deliveries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []store.DueRef
	for rows.Next() {
		var (
			id string
			at int64
		)
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("sqlite: list due deliveries: %w", err)
		}
		out = append(out, store.DueRef{ID: id, At: fromMS(at)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: list due deliveries: %w", err)
	}
	return out, nil
}
