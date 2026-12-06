package queue

import (
	"context"
	"time"

	"github.com/NoobforAl/alert-relay/internal/store"
)

// maxPurgeBatches bounds one maintenance run so a store that keeps reporting
// full batches cannot hold the job forever.
const maxPurgeBatches = 1000

// maintenanceLoop runs the retention job every Retention.CleanupInterval.
func (e *Engine) maintenanceLoop(ctx context.Context) {
	t := time.NewTicker(e.cfg.Retention.CleanupInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.RunMaintenance(ctx)
		}
	}
}

// RunMaintenance performs one retention run: Maintenance.Purge in batches of
// Retention.BatchSize, pausing Retention.BatchPause between batches, and
// repeating while any count equals the batch size. Errors are logged and end
// the run; the next tick tries again. It is exported so the admin surface and
// tests can trigger a run.
func (e *Engine) RunMaintenance(ctx context.Context) {
	r := e.cfg.Retention
	log := e.log.With("job", "retention")
	now := e.d.Now()
	params := store.PurgeParams{
		Now:              now,
		DeliveriesBefore: now.Add(-r.Deliveries),
		RequestsBefore:   now.Add(-r.Requests),
		PayloadsBefore:   now.Add(-r.Payloads),
		DedupeBefore:     now.Add(-r.IdempotencyWindow),
		BatchSize:        r.BatchSize,
	}

	var total store.PurgeResult
	for batch := range maxPurgeBatches {
		if ctx.Err() != nil {
			return
		}
		res, err := e.d.Store.Maintenance().Purge(ctx, params)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("retention purge failed", "err", e.d.Sanitize(err))
			}
			return
		}
		e.recordPurge(res)
		total = addPurge(total, res)
		if !fullBatch(res, r.BatchSize) {
			break
		}
		if batch == maxPurgeBatches-1 {
			log.Warn("retention run stopped at the batch limit", "batches", maxPurgeBatches)
			break
		}
		if !sleepCtx(ctx, r.BatchPause) {
			return
		}
	}
	log.Debug("retention run finished",
		"deliveries", total.Deliveries, "requests", total.Requests, "payloads", total.Payloads,
		"dedupe_keys", total.DedupeKeys, "admin_sessions", total.AdminSessions,
		"repeat_state", total.RepeatState, "endpoint_secrets", total.EndpointSecrets)
}

func (e *Engine) recordPurge(r store.PurgeResult) {
	m := e.d.Metrics
	for _, c := range []struct {
		table string
		n     int64
	}{
		{"deliveries", r.Deliveries},
		{"requests", r.Requests},
		{"payloads", r.Payloads},
		{"admin_sessions", r.AdminSessions},
		{"repeat_state", r.RepeatState},
		{"endpoint_secrets", r.EndpointSecrets},
	} {
		if c.n > 0 {
			m.RetentionDeleted(c.table, c.n)
		}
	}
}

// fullBatch reports whether any counter reached the batch size, i.e. a further
// batch may find more rows.
func fullBatch(r store.PurgeResult, size int) bool {
	n := int64(size)
	return r.Deliveries >= n || r.Requests >= n || r.Payloads >= n || r.DedupeKeys >= n ||
		r.AdminSessions >= n || r.RepeatState >= n || r.EndpointSecrets >= n
}

func addPurge(a, b store.PurgeResult) store.PurgeResult {
	a.Deliveries += b.Deliveries
	a.Requests += b.Requests
	a.Payloads += b.Payloads
	a.DedupeKeys += b.DedupeKeys
	a.AdminSessions += b.AdminSessions
	a.RepeatState += b.RepeatState
	a.EndpointSecrets += b.EndpointSecrets
	return a
}
