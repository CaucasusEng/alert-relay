package redisq_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/queue"
	"github.com/NoobforAl/alert-relay/internal/queue/redisq"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// clock is a settable fake clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// recorder is a queue.BackendMetrics.
type recorder struct {
	mu     sync.Mutex
	up     []bool
	errors map[string]int
}

func (r *recorder) QueueBackendUp(_ string, up bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.up = append(r.up, up)
}

func (r *recorder) QueueBackendError(op string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.errors == nil {
		r.errors = map[string]int{}
	}
	r.errors[op]++
}

func (r *recorder) last() (bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.up) == 0 {
		return false, false
	}
	return r.up[len(r.up)-1], true
}

func (r *recorder) errs(op string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.errors[op]
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type rig struct {
	mem *redisq.Memory
	clk *clock
	rec *recorder
	log *syncBuf
	d   *redisq.Dispatcher
}

func newRig(t *testing.T, mut func(*redisq.DispatcherOptions)) *rig {
	t.Helper()
	r := &rig{mem: redisq.NewMemory(), clk: newClock(), rec: &recorder{}, log: &syncBuf{}}
	opts := redisq.DispatcherOptions{
		Client: r.mem, LeaseTimeout: time.Minute, ProbeInterval: 2 * time.Second,
		Metrics: r.rec, Now: r.clk.Now,
		Logger: slog.New(slog.NewTextHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if mut != nil {
		mut(&opts)
	}
	d, err := redisq.NewDispatcher(t.Context(), opts)
	require.NoError(t, err)
	r.d = d
	return r
}

func TestDispatcher_Validation(t *testing.T) {
	t.Parallel()
	_, err := redisq.NewDispatcher(t.Context(), redisq.DispatcherOptions{LeaseTimeout: time.Minute})
	require.Error(t, err, "client is required")
	_, err = redisq.NewDispatcher(t.Context(), redisq.DispatcherOptions{Client: redisq.NewMemory()})
	require.Error(t, err, "lease timeout is required")
}

func TestDispatcher_StartsUpWhenRedisAnswers(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	st := r.d.Status()
	assert.Equal(t, queue.DriverRedis, st.Driver)
	assert.True(t, st.Up)
	assert.Empty(t, st.Detail)
	up, seen := r.rec.last()
	assert.True(t, seen && up, "the gauge is published at start")
}

func TestDispatcher_StartsDownWithoutFailingWhenRedisIsUnreachable(t *testing.T) {
	t.Parallel()
	mem := redisq.NewMemory()
	mem.SetDown(true)
	rec := &recorder{}
	d, err := redisq.NewDispatcher(t.Context(), redisq.DispatcherOptions{Client: mem, LeaseTimeout: time.Minute, Metrics: rec})
	require.NoError(t, err, "an unreachable Redis is not a start-up error")
	st := d.Status()
	assert.False(t, st.Up)
	assert.NotEmpty(t, st.Detail)
	up, seen := rec.last()
	assert.True(t, seen)
	assert.False(t, up, "the gauge says down from the first moment")
	assert.Equal(t, 1, rec.errs("ping"))
}

func TestDispatcher_PassesOperationsThroughWithScoresInMilliseconds(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	now := r.clk.Now()
	at := now.Add(-time.Second)

	require.NoError(t, r.d.Fill(t.Context(), []store.DueRef{{ID: "a", At: at}, {ID: "b", At: now.Add(time.Hour)}}))
	s, ok := r.mem.Score("a")
	require.True(t, ok)
	assert.Equal(t, at.UnixMilli(), s)

	ids, err := r.d.Take(t.Context(), 10, now)
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, ids, "only the due id is taken")
	s, _ = r.mem.Score("a")
	assert.Equal(t, now.Add(time.Minute).UnixMilli(), s, "a taken id is hidden for lease_timeout")

	require.NoError(t, r.d.Schedule(t.Context(), "a", now.Add(5*time.Second)))
	s, _ = r.mem.Score("a")
	assert.Equal(t, now.Add(5*time.Second).UnixMilli(), s, "Schedule overwrites in both directions")

	require.NoError(t, r.d.Fill(t.Context(), []store.DueRef{{ID: "a", At: now.Add(time.Hour)}}))
	s, _ = r.mem.Score("a")
	assert.Equal(t, now.Add(5*time.Second).UnixMilli(), s, "Fill never raises a score")

	require.NoError(t, r.d.Ack(t.Context(), "a", "b", "unknown"))
	assert.Zero(t, r.mem.Len())
}

func TestDispatcher_EmptyInputsDoNotTouchTheClient(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	before := r.mem.Calls("take") + r.mem.Calls("set") + r.mem.Calls("lower") + r.mem.Calls("remove")
	ids, err := r.d.Take(t.Context(), 0, r.clk.Now())
	require.NoError(t, err)
	assert.Empty(t, ids)
	require.NoError(t, r.d.Ack(t.Context()))
	require.NoError(t, r.d.Fill(t.Context(), nil))
	assert.Equal(t, before, r.mem.Calls("take")+r.mem.Calls("set")+r.mem.Calls("lower")+r.mem.Calls("remove"))
}

func TestDispatcher_FailureTripsTheGateAndProbesOncePerInterval(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.mem.SetDown(true)

	_, err := r.d.Take(t.Context(), 5, r.clk.Now())
	require.Error(t, err)
	assert.False(t, r.d.Status().Up)
	up, _ := r.rec.last()
	assert.False(t, up)
	assert.Equal(t, 1, r.rec.errs("take"))
	calls := r.mem.Calls("take")

	// Inside the probe interval every operation answers at once, without calling Redis.
	for range 20 {
		_, err = r.d.Take(t.Context(), 5, r.clk.Now())
		require.ErrorIs(t, err, queue.ErrBackendUnavailable)
		require.ErrorIs(t, r.d.Schedule(t.Context(), "x", r.clk.Now()), queue.ErrBackendUnavailable)
		require.ErrorIs(t, r.d.Ack(t.Context(), "x"), queue.ErrBackendUnavailable)
		require.ErrorIs(t, r.d.Fill(t.Context(), []store.DueRef{{ID: "x", At: r.clk.Now()}}), queue.ErrBackendUnavailable)
	}
	assert.Equal(t, calls, r.mem.Calls("take"), "the dead network is not touched while the gate is closed")
	assert.Zero(t, r.mem.Calls("set")+r.mem.Calls("lower")+r.mem.Calls("remove"))
	assert.Equal(t, 1, r.rec.errs("take"), "gated calls are not new failures")

	// After the interval exactly one call probes; it fails again and re-arms the gate.
	r.clk.Advance(2 * time.Second)
	_, err = r.d.Take(t.Context(), 5, r.clk.Now())
	require.Error(t, err)
	require.NotErrorIs(t, err, queue.ErrBackendUnavailable)
	assert.Equal(t, calls+1, r.mem.Calls("take"))
	_, err = r.d.Take(t.Context(), 5, r.clk.Now())
	require.ErrorIs(t, err, queue.ErrBackendUnavailable)
}

func TestDispatcher_RecoveryResumesAndIsLogged(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.mem.SetDown(true)
	_, _ = r.d.Take(t.Context(), 5, r.clk.Now())
	downSince := r.d.Status().Since

	r.mem.SetDown(false)
	r.clk.Advance(3 * time.Second)
	require.NoError(t, r.d.Fill(t.Context(), []store.DueRef{{ID: "a", At: r.clk.Now()}}), "the probe succeeds")
	st := r.d.Status()
	assert.True(t, st.Up)
	assert.Empty(t, st.Detail)
	assert.True(t, st.Since.After(downSince), "Since moves when the state changes")
	up, _ := r.rec.last()
	assert.True(t, up)
	assert.Contains(t, r.log.String(), "recovered")

	ids, err := r.d.Take(t.Context(), 5, r.clk.Now())
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, ids)
}

func TestDispatcher_OnlyOneConcurrentCallerProbes(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.mem.SetDown(true)
	_, _ = r.d.Take(t.Context(), 1, r.clk.Now())
	before := r.mem.Calls("take")
	r.clk.Advance(5 * time.Second)

	var gated, probed atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			_, err := r.d.Take(t.Context(), 1, r.clk.Now())
			if errors.Is(err, queue.ErrBackendUnavailable) {
				gated.Add(1)
			} else {
				probed.Add(1)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, probed.Load(), "one probe per interval")
	assert.EqualValues(t, 49, gated.Load())
	assert.Equal(t, before+1, r.mem.Calls("take"))
}

func TestDispatcher_RepeatedOutageWarnsOncePerInterval(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.mem.SetDown(true)
	for range 10 { // 10 failed probes within 20 s
		_, _ = r.d.Take(t.Context(), 1, r.clk.Now())
		r.clk.Advance(2 * time.Second)
	}
	assert.Equal(t, 1, bytes.Count([]byte(r.log.String()), []byte("level=WARN")), "rate limited")
	r.clk.Advance(time.Minute)
	_, _ = r.d.Take(t.Context(), 1, r.clk.Now())
	assert.Equal(t, 2, bytes.Count([]byte(r.log.String()), []byte("level=WARN")), "and again after the interval")
}

func TestDispatcher_ShutdownCancellationIsNotAnOutage(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r.mem.SetDown(false)
	// A client that reports the cancelled context.
	d, err := redisq.NewDispatcher(t.Context(), redisq.DispatcherOptions{Client: cancelClient{r.mem}, LeaseTimeout: time.Minute, Metrics: r.rec, Now: r.clk.Now})
	require.NoError(t, err)
	_, err = d.Take(ctx, 1, r.clk.Now())
	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, d.Status().Up, "a cancelled context says nothing about Redis")
	assert.Zero(t, r.rec.errs("take"))
}

type cancelClient struct{ *redisq.Memory }

func (cancelClient) Take(ctx context.Context, _, _ int64, _ int) ([]string, error) {
	return nil, fmt.Errorf("take: %w", ctx.Err())
}

// failing is a client whose every call fails with err.
type failing struct{ err error }

func (f failing) Take(context.Context, int64, int64, int) ([]string, error) { return nil, f.err }
func (f failing) Set(context.Context, []redisq.Member) error                { return f.err }
func (f failing) Lower(context.Context, []redisq.Member) error              { return f.err }
func (f failing) Remove(context.Context, ...string) error                   { return f.err }
func (f failing) Ping(context.Context) error                                { return f.err }
func (f failing) Close() error                                              { return nil }

const canary = "canary-redis-password-0123456789"

func TestDispatcher_PasswordNeverAppearsInErrorsStatusLogsOrMetrics(t *testing.T) {
	t.Parallel()
	causes := []error{
		fmt.Errorf("dial tcp 10.0.0.5:6379: AUTH failed for password %s", canary),
		fmt.Errorf("redis://default:%s@10.0.0.5:6379/0: connection refused", canary),
		errors.New("WRONGPASS invalid username-password pair, sent " + canary),
	}
	for i, cause := range causes {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			clk, buf := newClock(), &syncBuf{}
			d, err := redisq.NewDispatcher(t.Context(), redisq.DispatcherOptions{
				Client: failing{cause}, LeaseTimeout: time.Minute, Now: clk.Now, Redact: []string{canary},
				Logger: slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})),
			})
			require.NoError(t, err)
			assert.NotContains(t, d.Status().Detail, canary, "Detail after the failed ping at start")

			var errsSeen []error
			clk.Advance(time.Minute)
			_, e1 := d.Take(t.Context(), 1, clk.Now())
			clk.Advance(time.Minute)
			e2 := d.Schedule(t.Context(), "a", clk.Now())
			clk.Advance(time.Minute)
			e3 := d.Ack(t.Context(), "a")
			clk.Advance(time.Minute)
			e4 := d.Fill(t.Context(), []store.DueRef{{ID: "a", At: clk.Now()}})
			errsSeen = append(errsSeen, e1, e2, e3, e4)
			for _, e := range errsSeen {
				require.Error(t, e)
				assert.NotContains(t, e.Error(), canary)
				assert.NotContains(t, fmt.Sprintf("%v %+v %#v", e, e, e), canary)
			}
			assert.NotContains(t, d.Status().Detail, canary)
			assert.NotContains(t, buf.String(), canary, "log output")
			assert.NotEmpty(t, d.Status().Detail, "the admin status still says what is wrong")
		})
	}
}

func TestDispatcher_DetailIsBounded(t *testing.T) {
	t.Parallel()
	long := bytes.Repeat([]byte("x"), 5000)
	d, err := redisq.NewDispatcher(t.Context(), redisq.DispatcherOptions{Client: failing{errors.New(string(long))}, LeaseTimeout: time.Minute})
	require.NoError(t, err)
	assert.LessOrEqual(t, len(d.Status().Detail), 200)
}

func TestDispatcher_CloseClosesTheClient(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	require.NoError(t, r.d.Close())
	assert.ErrorIs(t, r.mem.Ping(t.Context()), redisq.ErrClosed)
}
