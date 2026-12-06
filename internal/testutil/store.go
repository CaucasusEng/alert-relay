package testutil

import (
	"context"
	"fmt"
	"sync"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

var (
	_ store.OutboxRepo      = (*FakeOutbox)(nil)
	_ store.MaintenanceRepo = (*FakeMaintenance)(nil)
)

// FakeOutbox is a scriptable, recording store.OutboxRepo for queue and pipeline
// unit tests. It models no state machine (the real semantics are pinned by the
// storetest suite): Claim plays queued batches, Settle and Enqueue record their
// input, and the read methods return what the test configured. Safe for
// concurrent use.
type FakeOutbox struct {
	mu sync.Mutex

	claimBatches [][]domain.Delivery
	claimCalls   []store.ClaimParams
	claimErr     error

	settlements []store.Settlement
	settleFn    func(store.Settlement) error

	enqueued   []store.EnqueueBatch
	enqueueFn  func(store.EnqueueBatch) (store.EnqueueResult, error)
	stats      store.QueueStats
	deliveries map[string]domain.Delivery
	attempts   map[string][]domain.Attempt
	requeued   []string
	cancelled  []string
}

// NewFakeOutbox returns an empty fake.
func NewFakeOutbox() *FakeOutbox {
	return &FakeOutbox{deliveries: map[string]domain.Delivery{}, attempts: map[string][]domain.Attempt{}}
}

// QueueClaim appends a batch returned by one future Claim call; once the queue
// is empty Claim returns no rows.
func (f *FakeOutbox) QueueClaim(batch ...domain.Delivery) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimBatches = append(f.claimBatches, batch)
}

// SetClaimError makes every Claim fail with err.
func (f *FakeOutbox) SetClaimError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimErr = err
}

// SetSettle installs a hook deciding the result of each Settle (nil = success).
func (f *FakeOutbox) SetSettle(fn func(store.Settlement) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settleFn = fn
}

// SetEnqueue installs a hook deciding the result of each Enqueue. The default
// inserts every item.
func (f *FakeOutbox) SetEnqueue(fn func(store.EnqueueBatch) (store.EnqueueResult, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enqueueFn = fn
}

// SetStats sets what Stats returns.
func (f *FakeOutbox) SetStats(s store.QueueStats) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats = s
}

// Put makes Get return d (and its attempts).
func (f *FakeOutbox) Put(d domain.Delivery, attempts ...domain.Attempt) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deliveries[d.ID] = d
	f.attempts[d.ID] = attempts
}

// ClaimCalls returns the recorded Claim parameters.
func (f *FakeOutbox) ClaimCalls() []store.ClaimParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.ClaimParams(nil), f.claimCalls...)
}

// Settlements returns every Settle call in order.
func (f *FakeOutbox) Settlements() []store.Settlement {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.Settlement(nil), f.settlements...)
}

// Enqueued returns every Enqueue batch in order.
func (f *FakeOutbox) Enqueued() []store.EnqueueBatch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.EnqueueBatch(nil), f.enqueued...)
}

// Enqueue implements store.OutboxRepo.
func (f *FakeOutbox) Enqueue(_ context.Context, b store.EnqueueBatch) (store.EnqueueResult, error) {
	f.mu.Lock()
	f.enqueued = append(f.enqueued, b)
	fn := f.enqueueFn
	f.mu.Unlock()
	if fn != nil {
		return fn(b)
	}
	res := store.EnqueueResult{}
	for _, it := range b.Items {
		res.Inserted = append(res.Inserted, it.Delivery.ID)
	}
	return res, nil
}

// Claim implements store.OutboxRepo.
func (f *FakeOutbox) Claim(_ context.Context, p store.ClaimParams) ([]domain.Delivery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimCalls = append(f.claimCalls, p)
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	if len(f.claimBatches) == 0 {
		return nil, nil
	}
	b := f.claimBatches[0]
	f.claimBatches = f.claimBatches[1:]
	return b, nil
}

// Settle implements store.OutboxRepo.
func (f *FakeOutbox) Settle(_ context.Context, s store.Settlement) error {
	f.mu.Lock()
	f.settlements = append(f.settlements, s)
	fn := f.settleFn
	f.mu.Unlock()
	if fn != nil {
		return fn(s)
	}
	return nil
}

// Get implements store.OutboxRepo.
func (f *FakeOutbox) Get(_ context.Context, id string) (domain.Delivery, []domain.Attempt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.deliveries[id]
	if !ok {
		return domain.Delivery{}, nil, store.ErrNotFound
	}
	return d, append([]domain.Attempt(nil), f.attempts[id]...), nil
}

// List implements store.OutboxRepo by returning every Put delivery (unordered,
// unfiltered, single page); tests needing real filtering use a real store.
func (f *FakeOutbox) List(context.Context, store.DeliveryFilter, store.Page) (store.PageResult[domain.Delivery], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := store.PageResult[domain.Delivery]{}
	for _, d := range f.deliveries {
		res.Items = append(res.Items, d)
	}
	return res, nil
}

// CountByStatus implements store.OutboxRepo by counting every Put delivery of the
// endpoint of f (the other filter fields are ignored, like List).
func (f *FakeOutbox) CountByStatus(_ context.Context, flt store.DeliveryFilter) (map[domain.DeliveryStatus]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[domain.DeliveryStatus]int64{}
	for _, d := range f.deliveries {
		if flt.EndpointID != "" && d.EndpointID != flt.EndpointID {
			continue
		}
		out[d.Status]++
	}
	return out, nil
}

// Requeue implements store.OutboxRepo and records the id.
func (f *FakeOutbox) Requeue(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requeued = append(f.requeued, id)
	return nil
}

// Cancel implements store.OutboxRepo and records the id.
func (f *FakeOutbox) Cancel(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, id)
	return nil
}

// Requeued returns the ids passed to Requeue.
func (f *FakeOutbox) Requeued() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requeued...)
}

// Cancelled returns the ids passed to Cancel.
func (f *FakeOutbox) Cancelled() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cancelled...)
}

// Stats implements store.OutboxRepo.
func (f *FakeOutbox) Stats(context.Context) (store.QueueStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stats, nil
}

// FakeMaintenance is a recording store.MaintenanceRepo for the retention job.
type FakeMaintenance struct {
	mu      sync.Mutex
	purges  []store.PurgeParams
	results []store.PurgeResult
	err     error
}

// QueuePurgeResults appends results returned by consecutive Purge calls; once
// exhausted Purge returns a zero result (the loop's stop condition).
func (f *FakeMaintenance) QueuePurgeResults(rs ...store.PurgeResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results = append(f.results, rs...)
}

// SetError makes Purge fail with err.
func (f *FakeMaintenance) SetError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// PurgeCalls returns the recorded Purge parameters.
func (f *FakeMaintenance) PurgeCalls() []store.PurgeParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.PurgeParams(nil), f.purges...)
}

// Purge implements store.MaintenanceRepo.
func (f *FakeMaintenance) Purge(_ context.Context, p store.PurgeParams) (store.PurgeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purges = append(f.purges, p)
	if f.err != nil {
		return store.PurgeResult{}, f.err
	}
	if len(f.results) == 0 {
		return store.PurgeResult{}, nil
	}
	r := f.results[0]
	f.results = f.results[1:]
	return r, nil
}

// SecretsNotUsingKey implements store.MaintenanceRepo (always empty).
func (f *FakeMaintenance) SecretsNotUsingKey(context.Context, string, int) ([]store.SecretRef, error) {
	return nil, nil
}

// UpdateSecret implements store.MaintenanceRepo and is unsupported.
func (f *FakeMaintenance) UpdateSecret(context.Context, store.SecretRef, domain.EncryptedSecret) error {
	return fmt.Errorf("testutil: FakeMaintenance.UpdateSecret is not supported")
}

// KeyIDsInUse implements store.MaintenanceRepo (always empty).
func (f *FakeMaintenance) KeyIDsInUse(context.Context) ([]string, error) { return nil, nil }
