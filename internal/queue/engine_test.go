package queue

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// runOnce starts the engine, lets it process everything that is due without
// advancing the clock, stops it and returns.
func (h *harness) runOnce(t *testing.T) {
	t.Helper()
	require.NoError(t, h.q.Start(context.Background()))
	synctest.Wait()
	h.stop(t)
}

func TestEngine_SettleMapping(t *testing.T) {
	t.Parallel()

	sendErr := func(kind provider.ErrorKind, after time.Duration, code string, status int) error {
		return &provider.SendError{Kind: kind, Err: errBoom, RetryAfter: after, Code: code, HTTPStatus: status}
	}

	tests := []struct {
		name   string
		mod    func(d *domain.Delivery)
		script []step

		wantStatus     domain.DeliveryStatus
		wantAttempts   int
		wantDead       string
		wantNextMin    time.Duration // relative to the start of the run
		wantNextMax    time.Duration
		wantOutcome    domain.AttemptOutcome // "" = no attempt row
		wantKind       string
		wantCode       string
		wantHTTP       int
		wantProviderOK bool // provider must have been called
		wantMetric     string
	}{
		{
			name: "success", script: []step{okStep("tg-77")},
			wantStatus: domain.DeliveryDelivered, wantAttempts: 0, wantOutcome: domain.AttemptOK,
			wantProviderOK: true, wantMetric: "result:fake:delivered",
		},
		{
			name: "retryable first failure backs off 10s", script: []step{failStep(provider.Retryable(errBoom, "http_500"))},
			wantStatus: domain.DeliveryPending, wantAttempts: 1, wantNextMin: 10 * time.Second, wantNextMax: 10 * time.Second,
			wantOutcome: domain.AttemptRetry, wantKind: "retryable", wantCode: "http_500", wantProviderOK: true,
			wantMetric: "retry:fake",
		},
		{
			name: "retryable second failure backs off 20s", mod: func(d *domain.Delivery) { d.Attempts = 1 },
			script:     []step{failStep(provider.Retryable(errBoom, ""))},
			wantStatus: domain.DeliveryPending, wantAttempts: 2, wantNextMin: 20 * time.Second, wantNextMax: 20 * time.Second,
			wantOutcome: domain.AttemptRetry, wantKind: "retryable", wantProviderOK: true,
		},
		{
			name:       "retryable honours a larger retry-after hint",
			script:     []step{failStep(sendErr(provider.KindRetryable, 5*time.Minute, "http_503", 503))},
			wantStatus: domain.DeliveryPending, wantAttempts: 1, wantNextMin: 5 * time.Minute, wantNextMax: 5 * time.Minute,
			wantOutcome: domain.AttemptRetry, wantKind: "retryable", wantCode: "http_503", wantHTTP: 503, wantProviderOK: true,
		},
		{
			name:       "retryable ignores a smaller retry-after hint",
			script:     []step{failStep(sendErr(provider.KindRetryable, time.Second, "", 0))},
			wantStatus: domain.DeliveryPending, wantAttempts: 1, wantNextMin: 10 * time.Second, wantNextMax: 10 * time.Second,
			wantOutcome: domain.AttemptRetry, wantKind: "retryable", wantProviderOK: true,
		},
		{
			name: "unclassified error is retryable", script: []step{failStep(errBoom)},
			wantStatus: domain.DeliveryPending, wantAttempts: 1, wantNextMin: 10 * time.Second, wantNextMax: 10 * time.Second,
			wantOutcome: domain.AttemptRetry, wantKind: "retryable", wantProviderOK: true,
		},
		{
			name: "send timeout is retryable", script: []step{failStep(context.DeadlineExceeded)},
			wantStatus: domain.DeliveryPending, wantAttempts: 1, wantNextMin: 10 * time.Second, wantNextMax: 10 * time.Second,
			wantOutcome: domain.AttemptRetry, wantKind: "retryable", wantProviderOK: true,
		},
		{
			name: "last allowed failure exhausts", mod: func(d *domain.Delivery) { d.Attempts = 2 },
			script:     []step{failStep(provider.Retryable(errBoom, "http_500"))},
			wantStatus: domain.DeliveryDead, wantAttempts: 3, wantDead: "exhausted",
			wantOutcome: domain.AttemptExhausted, wantKind: "retryable", wantCode: "http_500", wantProviderOK: true,
			wantMetric: "dead:fake:exhausted",
		},
		{
			name: "row max attempts beats the config", mod: func(d *domain.Delivery) { d.MaxAttempts = 1 },
			script:     []step{failStep(errBoom)},
			wantStatus: domain.DeliveryDead, wantAttempts: 1, wantDead: "exhausted",
			wantOutcome: domain.AttemptExhausted, wantKind: "retryable", wantProviderOK: true,
		},
		{
			name: "permanent dead-letters at once", script: []step{failStep(provider.Permanent(errBoom, "telegram_403"))},
			wantStatus: domain.DeliveryDead, wantAttempts: 1, wantDead: "permanent",
			wantOutcome: domain.AttemptPermanent, wantKind: "permanent", wantCode: "telegram_403", wantProviderOK: true,
			wantMetric: "dead:fake:permanent",
		},
		{
			name:       "rate limited defers by retry-after without counting",
			script:     []step{failStep(provider.RateLimitedErr(7*time.Second, errBoom, "telegram_429"))},
			wantStatus: domain.DeliveryPending, wantAttempts: 0, wantNextMin: 7 * time.Second, wantNextMax: 7 * time.Second,
			wantOutcome: domain.AttemptRateLimited, wantKind: "rate_limited", wantCode: "telegram_429", wantProviderOK: true,
			wantMetric: "result:fake:deferred",
		},
		{
			name:       "rate limited waits at least one second",
			script:     []step{failStep(provider.RateLimitedErr(0, errBoom, "telegram_429"))},
			wantStatus: domain.DeliveryPending, wantAttempts: 0, wantNextMin: time.Second, wantNextMax: time.Second,
			wantOutcome: domain.AttemptRateLimited, wantKind: "rate_limited", wantCode: "telegram_429", wantProviderOK: true,
		},
		{
			name: "not connected defers 2s without counting", script: []step{failStep(provider.NotConnected("offline"))},
			wantStatus: domain.DeliveryPending, wantAttempts: 0, wantNextMin: 2 * time.Second, wantNextMax: 2 * time.Second,
			wantOutcome: domain.AttemptDeferred, wantKind: "not_connected", wantCode: "not_connected", wantProviderOK: true,
			wantMetric: "result:fake:deferred",
		},
		{
			name: "expired row is dead-lettered before send", mod: func(d *domain.Delivery) { d.ExpiresAt = d.CreatedAt.Add(-time.Second) },
			script:     []step{okStep("never")},
			wantStatus: domain.DeliveryDead, wantAttempts: 0, wantDead: "expired", wantOutcome: domain.AttemptExpired,
			wantMetric: "dead:fake:expired",
		},
		{
			name: "unregistered provider is permanent", mod: func(d *domain.Delivery) { d.Provider = "ghost" },
			wantStatus: domain.DeliveryDead, wantAttempts: 1, wantDead: "permanent",
			wantOutcome: domain.AttemptPermanent, wantKind: "permanent", wantCode: "no_provider",
		},
		{
			name: "deleted connection is permanent", mod: func(d *domain.Delivery) { d.ConnectionID = "gone" },
			wantStatus: domain.DeliveryDead, wantAttempts: 1, wantDead: "permanent",
			wantOutcome: domain.AttemptPermanent, wantKind: "permanent", wantCode: "no_connection",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, testConfig(), tc.script, nil)
				d := delivery("d1")
				if tc.mod != nil {
					tc.mod(&d)
				}
				h.ob.add(d)
				start := time.Now()

				h.runOnce(t)

				got := h.ob.row("d1")
				assert.Equal(t, tc.wantStatus, got.Status)
				assert.Equal(t, tc.wantAttempts, got.Attempts, "attempts")
				assert.Equal(t, tc.wantDead, got.DeadReason)
				assert.Equal(t, tc.wantProviderOK, h.prov.callCount() > 0, "provider called")
				if tc.wantNextMax > 0 {
					next := got.NextAttemptAt.Sub(start)
					assert.GreaterOrEqual(t, next, tc.wantNextMin)
					assert.LessOrEqual(t, next, tc.wantNextMax)
				}
				log := h.ob.attemptLog("d1")
				if tc.wantOutcome == "" {
					assert.Empty(t, log)
				} else {
					require.Len(t, log, 1)
					assert.Equal(t, tc.wantOutcome, log[0].Outcome)
					assert.Equal(t, tc.wantKind, log[0].ErrorKind)
					assert.Equal(t, tc.wantCode, log[0].ProviderCode)
					assert.Equal(t, tc.wantHTTP, log[0].HTTPStatus)
					assert.Equal(t, "d1", log[0].DeliveryID)
				}
				if tc.wantMetric != "" {
					assert.Equal(t, 1, h.met.count(tc.wantMetric), "metric %s in %v", tc.wantMetric, h.met.events)
				}
			})
		})
	}
}

func TestEngine_SuccessRecordsProviderMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{okStep("tg-77")}, nil)
		h.ob.add(delivery("d1"))
		h.runOnce(t)

		got := h.ob.row("d1")
		assert.Equal(t, "tg-77", got.ProviderMessageID)
		assert.False(t, got.DeliveredAt.IsZero())
		calls := h.prov.callsCopy()
		require.Len(t, calls, 1)
		assert.Equal(t, "hello", calls[0].msg.Text)
		assert.Equal(t, domain.DialectPlain, calls[0].msg.Dialect)
		assert.Equal(t, 1, calls[0].msg.Attempt)
		assert.Equal(t, "d1", calls[0].msg.DeliveryID)
		assert.JSONEq(t, `{"chat_id":"1"}`, string(calls[0].dest.Config))
	})
}

func TestEngine_MessageAttemptNumberCountsFailures(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{okStep("m")}, nil)
		d := delivery("d1")
		d.Attempts = 2
		h.ob.add(d)
		h.runOnce(t)
		assert.Equal(t, 3, h.prov.callsCopy()[0].msg.Attempt)
	})
}

func TestEngine_InvalidConfigIsPermanentWithoutSend(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil)
		h.prov.cfgErr = errors.New("unknown field")
		h.ob.add(delivery("d1"))
		h.runOnce(t)

		got := h.ob.row("d1")
		assert.Equal(t, domain.DeliveryDead, got.Status)
		assert.Equal(t, "permanent", got.DeadReason)
		assert.Zero(t, h.prov.callCount())
		assert.Equal(t, "invalid_config", h.ob.attemptLog("d1")[0].ProviderCode)
	})
}

func TestEngine_ConnectionSecretReachesSendButNotTheLog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{failStep(errBoom)}, nil)
		h.st.conns.conns["c1"] = domain.Connection{ID: "c1", Provider: "fake"}
		d := delivery("d1")
		d.ConnectionID = "c1"
		h.ob.add(d)
		h.runOnce(t)

		calls := h.prov.callsCopy()
		require.Len(t, calls, 1)
		assert.Equal(t, "tok-c1", calls[0].dest.Secret.Reveal())
		assert.Equal(t, "c1", calls[0].dest.ConnectionID)
		assert.Equal(t, "ep1", calls[0].dest.EndpointID)

		got := h.ob.row("d1")
		assert.NotContains(t, got.LastError, "tok-c1")
		for _, a := range h.ob.attemptLog("d1") {
			assert.NotContains(t, a.Error, "tok-c1")
		}
		for _, e := range h.met.events {
			assert.NotContains(t, e, "tok-c1")
		}
	})
}

func TestEngine_ConnectionIsCached(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{okStep("m")}, nil)
		h.st.conns.conns["c1"] = domain.Connection{ID: "c1"}
		for _, id := range []string{"a", "b", "c"} {
			d := delivery(id)
			d.ConnectionID = "c1"
			h.ob.add(d)
		}
		h.runOnce(t)
		assert.Equal(t, 3, h.prov.callCount())
		assert.LessOrEqual(t, h.st.conns.gets, 2, "second and third delivery should hit the cache (two workers may race on the first)")
	})
}

func TestEngine_SecretOpenFailureIsPermanent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, func(_ *harness, d *Deps) {
			d.OpenSecret = func(domain.Connection) (secrets.Secret, error) { return "", errors.New("aead: tag mismatch") }
		})
		h.st.conns.conns["c1"] = domain.Connection{ID: "c1"}
		d := delivery("d1")
		d.ConnectionID = "c1"
		h.ob.add(d)
		h.runOnce(t)

		assert.Equal(t, domain.DeliveryDead, h.ob.row("d1").Status)
		assert.Equal(t, "secret_open", h.ob.attemptLog("d1")[0].ProviderCode)
		assert.Zero(t, h.prov.callCount())
	})
}

func TestEngine_ConnectionLookupErrorDefersWithoutAttempt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil)
		h.st.conns.err = errors.New("db down")
		d := delivery("d1")
		d.ConnectionID = "c1"
		h.ob.add(d)
		start := time.Now()
		h.runOnce(t)

		got := h.ob.row("d1")
		assert.Equal(t, domain.DeliveryPending, got.Status)
		assert.Zero(t, got.Attempts)
		assert.Equal(t, transientDefer, got.NextAttemptAt.Sub(start))
		assert.Empty(t, h.ob.attemptLog("d1"))
		assert.Zero(t, h.prov.callCount())
	})
}

func TestEngine_PanickingProviderIsRetryable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boom := func(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
			panic("token=SECRET-VALUE")
		}
		h := newHarness(t, testConfig(), []step{boom}, nil)
		h.ob.add(delivery("d1"))
		h.runOnce(t)

		got := h.ob.row("d1")
		assert.Equal(t, domain.DeliveryPending, got.Status)
		assert.Equal(t, 1, got.Attempts)
		log := h.ob.attemptLog("d1")
		require.Len(t, log, 1)
		assert.Equal(t, "panic", log[0].ProviderCode)
		assert.NotContains(t, log[0].Error, "SECRET-VALUE")
	})
}

func TestEngine_LeaseLostDropsResult(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{okStep("m")}, nil)
		h.ob.settleErr = func(store.Settlement) error { return store.ErrLeaseLost }
		h.ob.add(delivery("d1"))
		h.runOnce(t)

		assert.Equal(t, 1, h.prov.callCount())
		assert.Equal(t, domain.DeliveryLeased, h.ob.row("d1").Status, "the fake applied nothing")
		assert.Zero(t, h.met.count("result:fake:delivered"), "a dropped result is not counted")
		h.ob.mu.Lock()
		assert.Len(t, h.ob.settles, 1, "ErrLeaseLost is final, no retry")
		h.ob.mu.Unlock()
	})
}

func TestEngine_SettleRetriesTransientStoreErrors(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{okStep("m")}, nil)
		var mu sync.Mutex
		fails := 2
		h.ob.settleErr = func(store.Settlement) error {
			mu.Lock()
			defer mu.Unlock()
			if fails > 0 {
				fails--
				return errors.New("database is locked")
			}
			return nil
		}
		h.ob.add(delivery("d1"))
		h.runOnce(t)
		assert.Equal(t, domain.DeliveryDelivered, h.ob.row("d1").Status)
		assert.Equal(t, 1, h.prov.callCount())
	})
}

func TestEngine_DestinationPatchApplied(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		patch := func(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
			return provider.Result{ProviderMessageID: "m", DestinationPatch: []byte(`{"chat_id":"-100"}`)}, nil
		}
		h := newHarness(t, testConfig(), []step{patch}, nil)
		h.ob.add(delivery("d1"))
		h.runOnce(t)

		assert.Equal(t, domain.DeliveryDelivered, h.ob.row("d1").Status)
		h.st.eps.mu.Lock()
		defer h.st.eps.mu.Unlock()
		require.Len(t, h.st.eps.patches["ep1"], 1)
		assert.JSONEq(t, `{"chat_id":"-100"}`, string(h.st.eps.patches["ep1"][0]))
	})
}

func TestEngine_SanitizeAppliedToStoredErrors(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{failStep(errors.New("post https://api/botSECRET/send failed"))}, func(_ *harness, d *Deps) {
			d.Sanitize = func(err error) error { return errors.New(strings.ReplaceAll(err.Error(), "SECRET", "[REDACTED]")) }
		})
		h.ob.add(delivery("d1"))
		h.runOnce(t)

		got := h.ob.row("d1")
		assert.NotContains(t, got.LastError, "SECRET")
		assert.Contains(t, got.LastError, "[REDACTED]")
		assert.NotContains(t, h.ob.attemptLog("d1")[0].Error, "SECRET")
	})
}

func TestEngine_LongErrorsAreTruncatedToOneKiB(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		long := strings.Repeat("é", 2000) // 4000 bytes
		h := newHarness(t, testConfig(), []step{failStep(errors.New(long))}, nil)
		h.ob.add(delivery("d1"))
		h.runOnce(t)

		got := h.ob.row("d1")
		assert.LessOrEqual(t, len(got.LastError), 1024)
		assert.True(t, strings.HasPrefix(long, got.LastError), "cut on a rune boundary")
	})
}

func TestEngine_LimiterWait(t *testing.T) {
	t.Parallel()

	spec := []provider.LimitSpec{{Key: "k", Every: time.Second, Burst: 1}}
	build := func(t *testing.T, wait time.Duration, script []step) (*harness, *fakeLimiter, *limitedProvider) {
		fl := &fakeLimiter{wait: wait}
		var lp *limitedProvider
		h := newHarness(t, testConfig(), script, func(h *harness, d *Deps) {
			lp = &limitedProvider{fakeProvider: h.prov, specs: spec}
			reg := provider.NewRegistry()
			require.NoError(t, reg.Register(lp, provider.Meta{}))
			d.Providers = reg
			d.Limiter = fl
		})
		return h, fl, lp
	}

	t.Run("short wait is slept and then sent", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, fl, _ := build(t, 1500*time.Millisecond, []step{okStep("m")})
			h.ob.add(delivery("d1"))
			start := time.Now()
			h.runOnce(t)

			calls := h.prov.callsCopy()
			require.Len(t, calls, 1)
			assert.Equal(t, 1500*time.Millisecond, calls[0].at.Sub(start))
			assert.Equal(t, domain.DeliveryDelivered, h.ob.row("d1").Status)
			assert.Equal(t, 1, fl.reserved)
			assert.Zero(t, fl.cancelled)
		})
	})

	t.Run("long wait defers without attempt and cancels tokens", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, fl, _ := build(t, 30*time.Second, []step{okStep("m")})
			h.ob.add(delivery("d1"))
			start := time.Now()
			h.runOnce(t)

			got := h.ob.row("d1")
			assert.Equal(t, domain.DeliveryPending, got.Status)
			assert.Zero(t, got.Attempts)
			assert.Equal(t, 30*time.Second, got.NextAttemptAt.Sub(start))
			assert.Empty(t, h.ob.attemptLog("d1"), "limiter deferral is not recorded")
			assert.Zero(t, h.prov.callCount())
			assert.Equal(t, 1, fl.cancelled)
		})
	})

	t.Run("wait exactly at the inline limit is slept", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, _, _ := build(t, 2*time.Second, []step{okStep("m")})
			h.ob.add(delivery("d1"))
			h.runOnce(t)
			assert.Equal(t, domain.DeliveryDelivered, h.ob.row("d1").Status)
		})
	})

	t.Run("provider 429 blocks every bucket key", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, fl, lp := build(t, 0, []step{failStep(provider.RateLimitedErr(9*time.Second, errBoom, "telegram_429"))})
			lp.specs = []provider.LimitSpec{{Key: "bot", Every: time.Second, Burst: 1}, {Key: "chat", Every: time.Second, Burst: 1}}
			h.ob.add(delivery("d1"))
			start := time.Now()
			h.runOnce(t)

			fl.mu.Lock()
			defer fl.mu.Unlock()
			assert.Equal(t, start.Add(9*time.Second), fl.blocked["bot"])
			assert.Equal(t, start.Add(9*time.Second), fl.blocked["chat"])
		})
	})
}

func TestEngine_WakeTriggersImmediatePoll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := testConfig()
		cfg.PollInterval = time.Hour
		h := newHarness(t, cfg, []step{okStep("m")}, nil)
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()

		h.ob.add(delivery("d1"))
		synctest.Wait()
		assert.Equal(t, domain.DeliveryPending, h.ob.row("d1").Status, "no poll without a wake")

		start := time.Now()
		h.q.Wake()
		h.q.Wake() // coalesced, must not block
		synctest.Wait()
		assert.Equal(t, domain.DeliveryDelivered, h.ob.row("d1").Status)
		assert.Equal(t, start, time.Now(), "woken, not timer driven")
		h.stop(t)
	})
}

func TestEngine_ManyRowsEachDeliveredExactlyOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := testConfig()
		cfg.Workers = 8
		cfg.ClaimBatch = 5
		h := newHarness(t, cfg, []step{okStep("m")}, nil)
		const n = 60
		for i := range n {
			h.ob.add(delivery("d" + string(rune('A'+i/26)) + string(rune('a'+i%26))))
		}
		h.runOnce(t)

		seen := map[string]int{}
		for _, c := range h.prov.callsCopy() {
			seen[c.msg.DeliveryID]++
		}
		assert.Len(t, seen, n)
		for id, c := range seen {
			assert.Equal(t, 1, c, id)
			assert.Equal(t, domain.DeliveryDelivered, h.ob.row(id).Status)
		}
	})
}

func TestEngine_RetryEventuallyDeliversAndExhausts(t *testing.T) {
	t.Parallel()

	t.Run("fails twice then delivers", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, testConfig(), []step{failStep(errBoom), failStep(errBoom), okStep("ok")}, nil)
			h.ob.add(delivery("d1"))
			require.NoError(t, h.q.Start(context.Background()))
			time.Sleep(time.Minute) // 10s + 20s backoff fit well inside
			synctest.Wait()

			got := h.ob.row("d1")
			assert.Equal(t, domain.DeliveryDelivered, got.Status)
			assert.Equal(t, 2, got.Attempts)
			outcomes := []domain.AttemptOutcome{}
			for _, a := range h.ob.attemptLog("d1") {
				outcomes = append(outcomes, a.Outcome)
			}
			assert.Equal(t, []domain.AttemptOutcome{domain.AttemptRetry, domain.AttemptRetry, domain.AttemptOK}, outcomes)
			h.stop(t)
		})
	})

	t.Run("always failing dead-letters after max attempts", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, testConfig(), []step{failStep(errBoom)}, nil)
			h.ob.add(delivery("d1"))
			require.NoError(t, h.q.Start(context.Background()))
			time.Sleep(10 * time.Minute)
			synctest.Wait()

			got := h.ob.row("d1")
			assert.Equal(t, domain.DeliveryDead, got.Status)
			assert.Equal(t, "exhausted", got.DeadReason)
			assert.Equal(t, 3, got.Attempts)
			assert.Equal(t, 3, h.prov.callCount())
			h.stop(t)
		})
	})
}

func TestEngine_ExpiredLeaseIsReclaimedAndCounted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{okStep("m")}, nil)
		d := delivery("d1")
		d.Status = domain.DeliveryLeased
		d.LeaseOwner = "crashed-process"
		d.LeaseUntil = time.Now().Add(-time.Second)
		d.Attempts = 1
		h.ob.add(d)
		h.runOnce(t)

		got := h.ob.row("d1")
		assert.Equal(t, domain.DeliveryDelivered, got.Status)
		assert.Equal(t, 3, h.prov.callsCopy()[0].msg.Attempt, "attempts 1 + reclaim = 2 counted, so this is attempt 3")
	})
}

func TestEngine_StartTwiceFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil)
		require.NoError(t, h.q.Start(context.Background()))
		require.Error(t, h.q.Start(context.Background()))
		h.stop(t)
	})
}

func TestNew_RequiresDependencies(t *testing.T) {
	t.Parallel()
	_, err := New(Config{}, Deps{})
	require.Error(t, err)
	_, err = New(Config{}, Deps{Store: &fakeStore{}})
	require.Error(t, err)
}
