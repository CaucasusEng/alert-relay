package pipeline

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/dedupe"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// memRepeat is an in-memory RepeatRepo with the store's expiry semantics.
type memRepeat struct {
	store.RepeatRepo
	mu    sync.Mutex
	marks map[string]time.Time // endpoint|hash -> expires_at
	calls int
	err   error
}

func newMemRepeat() *memRepeat { return &memRepeat{marks: map[string]time.Time{}} }

func (m *memRepeat) Seen(_ context.Context, ep string, hashes []string, now time.Time) (map[string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.err != nil {
		return nil, m.err
	}
	out := map[string]bool{}
	for _, h := range hashes {
		if exp, ok := m.marks[ep+"|"+h]; ok && exp.After(now) {
			out[h] = true
		}
	}
	return out, nil
}

// write emulates the enqueue transaction writing marks of inserted rows.
func (m *memRepeat) write(marks ...[]store.RepeatMark) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ms := range marks {
		for _, mk := range ms {
			m.marks[mk.EndpointID+"|"+mk.StateHash] = mk.ExpiresAt
		}
	}
}

func repeatEndpoint(window time.Duration) domain.Endpoint {
	ep := testEndpoint()
	ep.RepeatSuppress = window
	return ep
}

func fireAlert(fp string, starts time.Time) domain.Alert {
	return domain.Alert{
		Status: domain.StatusFiring, Labels: map[string]string{"alertname": "A", "fp": fp},
		Annotations: map[string]string{}, StartsAt: starts, Fingerprint: fp,
	}
}

func resolvedAlert(fp string, starts, ends time.Time) domain.Alert {
	a := fireAlert(fp, starts)
	a.Status, a.EndsAt = domain.StatusResolved, ends
	return a
}

func deliverPlan(name string, alerts ...domain.Alert) domain.DeliveryPlan {
	return domain.DeliveryPlan{
		RuleName: name, Action: domain.ActionDeliver,
		Group: domain.AlertGroup{
			Source: domain.SourceAlertmanager, Status: domain.StatusFiring, Alerts: alerts,
			CommonLabels: map[string]string{"alertname": "A"}, Title: "sender title", Message: "m",
		},
	}
}

func TestRepeatSuppressor_DisabledIsAPassThroughWithoutStoreAccess(t *testing.T) {
	t.Parallel()
	repo := newMemRepeat()
	plans := []domain.DeliveryPlan{deliverPlan("a", fireAlert("1", testNow)), deliverPlan("b", fireAlert("2", testNow))}

	res, err := NewSuppressor(repo).Filter(context.Background(), repeatEndpoint(0), plans, testNow)
	require.NoError(t, err)
	assert.Equal(t, plans, res.Plans)
	assert.Equal(t, []int{0, 1}, res.Kept)
	assert.Len(t, res.Marks, 2)
	assert.Empty(t, res.Marks[0])
	assert.Zero(t, res.Suppressed)
	assert.Empty(t, res.Dropped)
	assert.Zero(t, repo.calls, "off by default: the repeat table is never read")
}

func TestRepeatSuppressor_Scenarios(t *testing.T) {
	t.Parallel()
	window := 4 * time.Hour
	starts := testNow.Add(-time.Hour)
	ep := repeatEndpoint(window)
	ctx := context.Background()

	filter := func(t *testing.T, repo *memRepeat, now time.Time, plans ...domain.DeliveryPlan) SuppressResult {
		t.Helper()
		res, err := NewSuppressor(repo).Filter(ctx, ep, plans, now)
		require.NoError(t, err)
		require.Len(t, res.Kept, len(res.Plans))
		require.Len(t, res.Marks, len(res.Plans))
		return res
	}

	t.Run("first delivery keeps everything and returns one mark per alert", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		a, b := fireAlert("1", starts), fireAlert("2", starts)
		res := filter(t, repo, testNow, deliverPlan("p", a, b))

		require.Len(t, res.Plans, 1)
		assert.Equal(t, []int{0}, res.Kept)
		assert.Zero(t, res.Suppressed)
		require.Len(t, res.Marks[0], 2)
		assert.Equal(t, store.RepeatMark{EndpointID: "ep1", StateHash: dedupe.StateHash("ep1", domain.SourceAlertmanager, a), ExpiresAt: testNow.Add(window)}, res.Marks[0][0])
		assert.Equal(t, dedupe.StateHash("ep1", domain.SourceAlertmanager, b), res.Marks[0][1].StateHash)
		assert.Equal(t, 1, repo.calls)
	})

	t.Run("the same state again is dropped as a whole plan", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		plan := deliverPlan("p", fireAlert("1", starts), fireAlert("2", starts))
		repo.write(filter(t, repo, testNow, plan).Marks...)

		res := filter(t, repo, testNow.Add(time.Hour), plan)
		assert.Empty(t, res.Plans)
		assert.Equal(t, []int{0}, res.Dropped)
		assert.Equal(t, 2, res.Suppressed)
	})

	t.Run("a repeat with one new alert delivers only the new alert as a recomputed sub-group", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		old1, old2 := fireAlert("1", starts), fireAlert("2", starts)
		repo.write(filter(t, repo, testNow, deliverPlan("p", old1, old2)).Marks...)

		fresh := fireAlert("3", starts)
		fresh.Labels["extra"] = "x"
		res := filter(t, repo, testNow.Add(time.Hour), deliverPlan("p", old1, old2, fresh))

		require.Len(t, res.Plans, 1)
		assert.Equal(t, 2, res.Suppressed)
		assert.Empty(t, res.Dropped)
		g := res.Plans[0].Group
		assert.Equal(t, []domain.Alert{fresh}, g.Alerts)
		assert.Equal(t, fresh.Labels, g.CommonLabels, "common labels recomputed over the remaining alert")
		assert.Empty(t, g.Title, "sender title cleared for a strict subset")
		require.Len(t, res.Marks[0], 1, "only the delivered alert is marked")
		assert.Equal(t, dedupe.StateHash("ep1", domain.SourceAlertmanager, fresh), res.Marks[0][0].StateHash)
	})

	t.Run("resolved is a new state", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		repo.write(filter(t, repo, testNow, deliverPlan("p", fireAlert("1", starts))).Marks...)

		res := filter(t, repo, testNow.Add(time.Minute), deliverPlan("p", resolvedAlert("1", starts, testNow)))
		require.Len(t, res.Plans, 1)
		assert.Zero(t, res.Suppressed)
		assert.Len(t, res.Marks[0], 1)
	})

	t.Run("refire after resolving is a new state", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		repo.write(filter(t, repo, testNow, deliverPlan("p", fireAlert("1", starts))).Marks...)

		res := filter(t, repo, testNow.Add(time.Minute), deliverPlan("p", fireAlert("1", testNow.Add(30*time.Second))))
		require.Len(t, res.Plans, 1)
		assert.Zero(t, res.Suppressed)
	})

	t.Run("a mark expires after the window", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		plan := deliverPlan("p", fireAlert("1", starts))
		repo.write(filter(t, repo, testNow, plan).Marks...)

		assert.Len(t, filter(t, repo, testNow.Add(window-time.Second), plan).Dropped, 1)
		res := filter(t, repo, testNow.Add(window+time.Second), plan)
		require.Len(t, res.Plans, 1, "delivered again once the mark expired")
		assert.Equal(t, testNow.Add(window+time.Second).Add(window), res.Marks[0][0].ExpiresAt, "the new mark gets a fresh expiry")
	})

	t.Run("one Seen call per plan, indexes refer to the input plans", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		seen := deliverPlan("seen", fireAlert("1", starts))
		repo.write(filter(t, repo, testNow, seen).Marks...)
		repo.calls = 0

		res := filter(t, repo, testNow.Add(time.Minute),
			deliverPlan("new-a", fireAlert("9", starts)), seen, deliverPlan("new-b", fireAlert("8", starts)))
		assert.Equal(t, 3, repo.calls)
		assert.Equal(t, []int{0, 2}, res.Kept)
		assert.Equal(t, []int{1}, res.Dropped)
		assert.Equal(t, "new-a", res.Plans[0].RuleName)
		assert.Equal(t, "new-b", res.Plans[1].RuleName)
	})

	t.Run("duplicate states inside one plan produce one mark", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		a := fireAlert("1", starts)
		res := filter(t, repo, testNow, deliverPlan("p", a, a))
		require.Len(t, res.Plans, 1)
		assert.Len(t, res.Marks[0], 1)
	})

	t.Run("marks are per endpoint", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		plan := deliverPlan("p", fireAlert("1", starts))
		repo.write(filter(t, repo, testNow, plan).Marks...)

		other := repeatEndpoint(window)
		other.ID = "ep2"
		res, err := NewSuppressor(repo).Filter(ctx, other, []domain.DeliveryPlan{plan}, testNow.Add(time.Minute))
		require.NoError(t, err)
		assert.Len(t, res.Plans, 1, "ep2 never notified this state")
	})

	t.Run("mute plans pass through unmarked and untouched", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		mute := deliverPlan("quiet", fireAlert("1", starts))
		mute.Action = domain.ActionMute
		res := filter(t, repo, testNow, mute, deliverPlan("d", fireAlert("2", starts)))
		require.Len(t, res.Plans, 2)
		assert.Empty(t, res.Marks[0], "muted alerts never create repeat marks")
		assert.Len(t, res.Marks[1], 1)
		assert.Equal(t, 1, repo.calls, "no Seen call for the mute plan")
	})

	t.Run("a store failure is returned", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		repo.err = errors.New("database is locked")
		_, err := NewSuppressor(repo).Filter(ctx, ep, []domain.DeliveryPlan{deliverPlan("p", fireAlert("1", starts))}, testNow)
		require.Error(t, err)
	})

	t.Run("inputs are not mutated", func(t *testing.T) {
		t.Parallel()
		repo := newMemRepeat()
		old, fresh := fireAlert("1", starts), fireAlert("2", starts)
		repo.write(filter(t, repo, testNow, deliverPlan("p", old)).Marks...)
		plan := deliverPlan("p", old, fresh)
		filter(t, repo, testNow.Add(time.Minute), plan)
		assert.Len(t, plan.Group.Alerts, 2)
		assert.Equal(t, "sender title", plan.Group.Title)
	})
}
