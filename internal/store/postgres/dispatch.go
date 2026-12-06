package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// maxClaimIDs bounds one ClaimIDs call (the queue never asks for more than
// queue.claim_batch rows).
const maxClaimIDs = 500

var _ store.DispatchRepo = outboxRepo{}

// claimIDsSQL leases the due rows among $4 in one statement. FOR UPDATE SKIP
// LOCKED lets concurrent claimers (also from other instances) never wait for
// each other or lease the same row.
var claimIDsSQL = `WITH due AS (
    SELECT id FROM deliveries
     WHERE id = ANY($4::text[])
       AND ((status = 'pending' AND next_attempt_at <= $1)
         OR (status = 'leased'  AND lease_until     <= $1))
     ORDER BY next_attempt_at, id
     FOR UPDATE SKIP LOCKED
)
UPDATE deliveries d
   SET status = 'leased',
       lease_owner = $2,
       lease_until = $3,
       attempts = d.attempts + CASE WHEN d.status = 'leased' THEN 1 ELSE 0 END,
       updated_at = $1
  FROM due
 WHERE d.id = due.id
RETURNING ` + deliveryColsD

// ClaimIDs leases the due rows among p.IDs (see store.DispatchRepo).
func (r outboxRepo) ClaimIDs(ctx context.Context, p store.ClaimIDsParams) ([]domain.Delivery, error) {
	if p.Owner == "" {
		return nil, errors.New("store: claim needs a lease owner")
	}
	if len(p.IDs) == 0 {
		return nil, nil
	}
	if len(p.IDs) > maxClaimIDs {
		return nil, fmt.Errorf("postgres: claim by id: at most %d ids", maxClaimIDs)
	}
	out, err := queryAll(ctx, r.s.pool, scanDelivery, claimIDsSQL, ms(p.Now), p.Owner, ms(p.Now.Add(p.Lease)), p.IDs)
	if err != nil {
		return nil, fmt.Errorf("postgres: claim deliveries by id: %w", err)
	}
	slices.SortFunc(out, func(a, b domain.Delivery) int {
		if c := a.NextAttemptAt.Compare(b.NextAttemptAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// DueRefs lists the due rows in (At, ID) order, pending rows by next_attempt_at
// and leased rows by lease_until.
func (r outboxRepo) DueRefs(ctx context.Context, p store.DueParams) ([]store.DueRef, error) {
	if p.Limit <= 0 {
		return nil, nil
	}
	scan := func(row scanner) (store.DueRef, error) {
		var (
			id string
			at int64
		)
		err := row.Scan(&id, &at)
		return store.DueRef{ID: id, At: fromMS(at)}, err
	}
	var out []store.DueRef
	for _, q := range []string{
		`SELECT id, next_attempt_at FROM deliveries
  WHERE status = 'pending' AND next_attempt_at <= $1 AND (next_attempt_at, id) > ($2::bigint, $3::text)
  ORDER BY next_attempt_at, id LIMIT $4`,
		`SELECT id, lease_until FROM deliveries
  WHERE status = 'leased' AND lease_until <= $1 AND (lease_until, id) > ($2::bigint, $3::text)
  ORDER BY lease_until, id LIMIT $4`,
	} {
		refs, err := queryAll(ctx, r.s.pool, scan, q, ms(p.Until), ms(p.After.At), p.After.ID, p.Limit)
		if err != nil {
			return nil, fmt.Errorf("postgres: list due deliveries: %w", err)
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
