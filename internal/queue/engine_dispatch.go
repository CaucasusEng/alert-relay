package queue

import (
	"context"
	"errors"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	// reconcileBatch is the rows listed per reconciler query.
	reconcileBatch = 500
	// reconcilePages bounds one reconciler run (reconcileBatch * reconcilePages rows).
	reconcilePages = 20
	// reconcileWarnEvery rate-limits the reconciler warning.
	reconcileWarnEvery = 30 * time.Second
)

// claim leases up to limit due rows. With a dispatch transport it takes ids
// from the transport and claims them in the store by id; if the transport is
// down it polls the store instead (graceful degradation). more reports whether
// further due rows may exist, so the caller should claim again.
func (e *Engine) claim(ctx context.Context, limit int) (rows []domain.Delivery, more bool, err error) {
	if e.disp != nil {
		var ok bool
		if rows, more, ok, err = e.claimDispatched(ctx, limit); ok {
			return rows, more, err
		}
	}
	rows, err = e.d.Store.Outbox().Claim(ctx, store.ClaimParams{
		Owner: e.owner,
		Now:   e.d.Now(),
		Lease: e.cfg.LeaseDuration,
		Limit: limit,
	})
	return rows, len(rows) >= limit, err
}

// claimDispatched is the Redis path. ok is false when the transport could not
// be used and the caller must poll the store.
func (e *Engine) claimDispatched(ctx context.Context, limit int) (rows []domain.Delivery, more, ok bool, err error) {
	now := e.d.Now()
	ids, terr := e.disp.Take(ctx, limit, now)
	if terr != nil {
		e.dispDown.Store(true)
		return nil, false, false, nil
	}
	if e.dispDown.Swap(false) {
		e.log.Info("queue backend is back; reconciling")
		e.kickReconcile()
	}
	if len(ids) == 0 {
		return nil, false, true, nil
	}
	rows, err = e.dispRepo.ClaimIDs(ctx, store.ClaimIDsParams{
		Owner: e.owner,
		Now:   now,
		Lease: e.cfg.LeaseDuration,
		IDs:   ids,
	})
	if err != nil {
		// The database failed: make the ids due again at once instead of after
		// the transport's visibility timeout.
		refs := make([]store.DueRef, len(ids))
		for i, id := range ids {
			refs[i] = store.DueRef{ID: id, At: now}
		}
		_ = e.disp.Fill(ctx, refs)
		return nil, false, true, err
	}
	claimed := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		claimed[r.ID] = struct{}{}
	}
	var drop []string
	for _, id := range ids {
		if _, ok := claimed[id]; !ok {
			// Settled, leased by another instance, or not due: the store is the
			// truth; whoever owns the row reschedules it.
			drop = append(drop, id)
		}
	}
	if len(drop) > 0 {
		_ = e.disp.Ack(ctx, drop...)
	}
	return rows, len(ids) >= limit, true, nil
}

// afterSettle mirrors an applied settlement into the transport: finished rows
// leave it, rescheduled rows move to their new due time. Failures are not
// errors (the database already holds the truth; the reconciler repairs).
func (e *Engine) afterSettle(s store.Settlement, err error) {
	if e.disp == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	switch {
	case errors.Is(err, store.ErrLeaseLost):
		_ = e.disp.Ack(ctx, s.DeliveryID)
	case err != nil:
	case s.Kind == store.SettleDelivered || s.Kind == store.SettleDead:
		_ = e.disp.Ack(ctx, s.DeliveryID)
	case s.Kind == store.SettleRelease:
		_ = e.disp.Schedule(ctx, s.DeliveryID, s.Now)
	default: // retry, defer
		_ = e.disp.Schedule(ctx, s.DeliveryID, s.NextAttemptAt)
	}
}

// kickReconcile asks the reconciler to run now. It never blocks.
func (e *Engine) kickReconcile() {
	select {
	case e.reconcile <- struct{}{}:
	default:
	}
}

// reconcileLoop periodically repopulates the transport from the store: due
// rows (and rows due within one interval) that the transport does not know are
// announced again. Flushing or losing the transport therefore loses nothing.
func (e *Engine) reconcileLoop(ctx context.Context) {
	t := time.NewTicker(e.cfg.ReconcileInterval)
	defer t.Stop()
	var lastWarn time.Time
	for {
		if err := e.reconcileOnce(ctx); err != nil && ctx.Err() == nil {
			if now := e.d.Now(); now.Sub(lastWarn) >= reconcileWarnEvery {
				lastWarn = now
				e.log.Warn("queue reconcile failed", "err", e.d.Sanitize(err))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-e.reconcile:
		}
	}
}

// reconcileOnce announces the due rows to the transport. It is a no-op while
// the transport is down (the claimer then polls the store).
func (e *Engine) reconcileOnce(ctx context.Context) error {
	if !e.disp.Status().Up {
		return nil
	}
	until := e.d.Now().Add(e.cfg.ReconcileInterval)
	var after store.DueRef
	for range reconcilePages {
		rctx, cancel := context.WithTimeout(ctx, claimTimeout)
		refs, err := e.dispRepo.DueRefs(rctx, store.DueParams{Until: until, After: after, Limit: reconcileBatch})
		if err == nil && len(refs) > 0 {
			err = e.disp.Fill(rctx, refs)
		}
		cancel()
		if err != nil {
			if errors.Is(err, ErrBackendUnavailable) {
				return nil
			}
			return err
		}
		if len(refs) < reconcileBatch {
			return nil
		}
		after = refs[len(refs)-1]
	}
	return nil
}
