package dedupe

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

var (
	t0   = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	t1   = time.Date(2026, 12, 4, 10, 30, 0, 123456789, time.UTC)
	zero = time.Time{}
)

// refEncode is an independent reference of the canonical encoding:
// uvarint(len) || bytes per field, SHA-256, lower-case hex.
func refEncode(fields ...string) string {
	var buf []byte
	for _, f := range fields {
		buf = binary.AppendUvarint(buf, uint64(len(f)))
		buf = append(buf, f...)
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:])
}

func firing(fp string, starts time.Time) domain.Alert {
	return domain.Alert{
		Status:      domain.StatusFiring,
		Labels:      map[string]string{"alertname": "HighCPU"},
		Annotations: map[string]string{},
		StartsAt:    starts,
		Fingerprint: fp,
	}
}

func resolved(fp string, starts, ends time.Time) domain.Alert {
	a := firing(fp, starts)
	a.Status = domain.StatusResolved
	a.EndsAt = ends
	return a
}

func group(alerts ...domain.Alert) domain.AlertGroup {
	return domain.AlertGroup{
		Source:   domain.SourceAlertmanager,
		GroupKey: `{}:{alertname="HighCPU"}`,
		Status:   domain.StatusFiring,
		Alerts:   alerts,
	}
}

func TestIdempotencyKey_Vectors(t *testing.T) {
	t.Parallel()

	t.Run("matches reference encoding with zero endsAt", func(t *testing.T) {
		t.Parallel()
		g := group(firing("fp-a", t0))
		want := refEncode(
			"alert-relay/idem/v1", "ep1", "alertmanager", `{}:{alertname="HighCPU"}`, "firing", "default:abc",
			"fp-a", "firing", strconv.FormatInt(t0.UnixNano(), 10), "0",
		)
		assert.Equal(t, want, IdempotencyKey("ep1", g, "default:abc"))
	})

	t.Run("resolved alert contributes its real endsAt", func(t *testing.T) {
		t.Parallel()
		g := group(resolved("fp-a", t0, t1))
		g.Status = domain.StatusResolved
		want := refEncode(
			"alert-relay/idem/v1", "ep1", "alertmanager", `{}:{alertname="HighCPU"}`, "resolved", "p",
			"fp-a", "resolved", strconv.FormatInt(t0.UnixNano(), 10), strconv.FormatInt(t1.UnixNano(), 10),
		)
		assert.Equal(t, want, IdempotencyKey("ep1", g, "p"))
	})

	t.Run("pinned literal vector", func(t *testing.T) {
		t.Parallel()
		// Guards against accidental changes of the encoding (it would silently
		// break idempotency across an upgrade).
		g := group(firing("fp-a", t0), firing("fp-b", t0))
		got := IdempotencyKey("ep1", g, "default:00")
		assert.Len(t, got, 64)
		assert.Equal(t, pinnedTwoAlertKey, got)
	})
}

// pinnedTwoAlertKey is IdempotencyKey("ep1", two firing alerts fp-a/fp-b at
// 2026-12-04T10:00:00Z, partition "default:00"), computed once from the
// reference encoding in refEncode and then frozen as a literal.
const pinnedTwoAlertKey = "309126087dd26c149b8e3c67202fea826cbfe7baadec380cb9c08072105fab1b"

func TestIdempotencyKey_ZeroEndsAt(t *testing.T) {
	t.Parallel()

	base := group(firing("fp-a", t0))
	want := IdempotencyKey("ep1", base, "p")

	t.Run("year 1 endsAt equals the zero time", func(t *testing.T) {
		t.Parallel()
		a := firing("fp-a", t0)
		a.EndsAt = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
		assert.Equal(t, want, IdempotencyKey("ep1", group(a), "p"))
	})

	t.Run("year 0 and negative years count as zero", func(t *testing.T) {
		t.Parallel()
		a := firing("fp-a", t0)
		a.EndsAt = time.Date(0, 6, 1, 0, 0, 0, 0, time.UTC)
		assert.Equal(t, want, IdempotencyKey("ep1", group(a), "p"))
	})

	t.Run("firing and resolved forms of one alert never collide", func(t *testing.T) {
		t.Parallel()
		r := resolved("fp-a", t0, t1)
		assert.NotEqual(t, want, IdempotencyKey("ep1", group(r), "p"))
	})

	t.Run("zero startsAt is stable and distinct from a real one", func(t *testing.T) {
		t.Parallel()
		a, b := firing("fp-a", zero), firing("fp-a", t0)
		assert.Equal(t, IdempotencyKey("ep1", group(a), "p"), IdempotencyKey("ep1", group(a), "p"))
		assert.NotEqual(t, IdempotencyKey("ep1", group(a), "p"), IdempotencyKey("ep1", group(b), "p"))
	})
}

func TestIdempotencyKey_OrderIndependence(t *testing.T) {
	t.Parallel()

	alerts := []domain.Alert{
		firing("fp-c", t0),
		firing("fp-a", t0),
		resolved("fp-a", t0, t1),
		firing("fp-a", t1),
		firing("fp-b", zero),
		firing("", t0), // derived fingerprint
	}
	want := IdempotencyKey("ep1", group(alerts...), "p")

	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 50 {
		shuffled := append([]domain.Alert(nil), alerts...)
		rng.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		require.Equal(t, want, IdempotencyKey("ep1", group(shuffled...), "p"), "permutation %d", i)
	}
}

func TestIdempotencyKey_Sensitivity(t *testing.T) {
	t.Parallel()

	g := group(firing("fp-a", t0))
	base := IdempotencyKey("ep1", g, "p")

	mut := func(f func(g *domain.AlertGroup)) domain.AlertGroup {
		c := g
		c.Alerts = append([]domain.Alert(nil), g.Alerts...)
		f(&c)
		return c
	}

	tests := []struct {
		name string
		key  string
	}{
		{"endpoint", IdempotencyKey("ep2", g, "p")},
		{"partition", IdempotencyKey("ep1", g, "q")},
		{"source", IdempotencyKey("ep1", mut(func(g *domain.AlertGroup) { g.Source = domain.SourceGrafana }), "p")},
		{"group key", IdempotencyKey("ep1", mut(func(g *domain.AlertGroup) { g.GroupKey = "other" }), "p")},
		{"group status", IdempotencyKey("ep1", mut(func(g *domain.AlertGroup) { g.Status = domain.StatusResolved }), "p")},
		{"alert fingerprint", IdempotencyKey("ep1", mut(func(g *domain.AlertGroup) { g.Alerts[0].Fingerprint = "zz" }), "p")},
		{"alert startsAt", IdempotencyKey("ep1", mut(func(g *domain.AlertGroup) { g.Alerts[0].StartsAt = t1 }), "p")},
		{"extra alert", IdempotencyKey("ep1", mut(func(g *domain.AlertGroup) { g.Alerts = append(g.Alerts, firing("fp-b", t0)) }), "p")},
		{"no alerts", IdempotencyKey("ep1", mut(func(g *domain.AlertGroup) { g.Alerts = nil }), "p")},
	}
	seen := map[string]string{base: "base"}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.NotEqual(t, base, tc.key)
			if prev, dup := seen[tc.key]; dup {
				t.Errorf("collides with %s", prev)
			}
			seen[tc.key] = tc.name
		})
	}

	t.Run("labels and annotations do not matter when a fingerprint exists", func(t *testing.T) {
		c := mut(func(g *domain.AlertGroup) { g.Alerts[0].Labels = map[string]string{"x": "y"} })
		assert.Equal(t, base, IdempotencyKey("ep1", c, "p"))
	})

	t.Run("field boundaries are length prefixed", func(t *testing.T) {
		a := IdempotencyKey("ab", group(), "c")
		b := IdempotencyKey("a", group(), "bc")
		assert.NotEqual(t, a, b)
	})
}

func TestFingerprint(t *testing.T) {
	t.Parallel()

	t.Run("sender fingerprint wins", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "abc123", Fingerprint(domain.Alert{Fingerprint: "abc123", Labels: map[string]string{"a": "b"}}))
	})

	t.Run("derived from sorted labels, 16 hex", func(t *testing.T) {
		t.Parallel()
		a := domain.Alert{Labels: map[string]string{"b": "2", "a": "1"}}
		sum := sha256.Sum256([]byte("a=1\nb=2\n"))
		assert.Equal(t, hex.EncodeToString(sum[:])[:16], Fingerprint(a))
		assert.Len(t, Fingerprint(a), 16)
	})

	t.Run("stable across map iteration", func(t *testing.T) {
		t.Parallel()
		labels := map[string]string{}
		for i := range 30 {
			labels[fmt.Sprintf("l%02d", i)] = "v"
		}
		want := Fingerprint(domain.Alert{Labels: labels})
		for range 20 {
			require.Equal(t, want, Fingerprint(domain.Alert{Labels: labels}))
		}
	})

	t.Run("nil and empty labels agree", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, Fingerprint(domain.Alert{}), Fingerprint(domain.Alert{Labels: map[string]string{}}))
	})

	t.Run("different labels differ", func(t *testing.T) {
		t.Parallel()
		assert.NotEqual(t,
			Fingerprint(domain.Alert{Labels: map[string]string{"a": "1"}}),
			Fingerprint(domain.Alert{Labels: map[string]string{"a": "2"}}))
	})
}

func TestStateHash(t *testing.T) {
	t.Parallel()

	a := firing("fp-a", t0)
	base := StateHash("ep1", domain.SourceAlertmanager, a)

	t.Run("matches reference encoding", func(t *testing.T) {
		t.Parallel()
		want := refEncode("alert-relay/state/v1", "ep1", "alertmanager", "fp-a", "firing", strconv.FormatInt(t0.UnixNano(), 10))
		assert.Equal(t, want, base)
	})

	t.Run("stable for the same state", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, base, StateHash("ep1", domain.SourceAlertmanager, firing("fp-a", t0)))
	})

	t.Run("resolved is a new state", func(t *testing.T) {
		t.Parallel()
		assert.NotEqual(t, base, StateHash("ep1", domain.SourceAlertmanager, resolved("fp-a", t0, t1)))
	})

	t.Run("refire after resolve is a new state", func(t *testing.T) {
		t.Parallel()
		assert.NotEqual(t, base, StateHash("ep1", domain.SourceAlertmanager, firing("fp-a", t1)))
	})

	t.Run("endsAt is not part of the identity", func(t *testing.T) {
		t.Parallel()
		b := firing("fp-a", t0)
		b.EndsAt = t1
		assert.Equal(t, base, StateHash("ep1", domain.SourceAlertmanager, b))
	})

	t.Run("endpoint and source are part of the identity", func(t *testing.T) {
		t.Parallel()
		assert.NotEqual(t, base, StateHash("ep2", domain.SourceAlertmanager, a))
		assert.NotEqual(t, base, StateHash("ep1", domain.SourceGrafana, a))
	})

	t.Run("missing sender fingerprint is derived", func(t *testing.T) {
		t.Parallel()
		x := firing("", t0)
		y := firing("", t0)
		assert.Equal(t, StateHash("ep1", domain.SourceAlertmanager, x), StateHash("ep1", domain.SourceAlertmanager, y))
		y.Labels = map[string]string{"alertname": "Other"}
		assert.NotEqual(t, StateHash("ep1", domain.SourceAlertmanager, x), StateHash("ep1", domain.SourceAlertmanager, y))
	})
}

func TestPartition(t *testing.T) {
	t.Parallel()

	t.Run("default rule uses the default prefix", func(t *testing.T) {
		t.Parallel()
		p := Partition("", json.RawMessage(`{"chat_id":"1"}`))
		assert.Contains(t, p, "default:")
		assert.Len(t, p, len("default:")+64)
	})

	t.Run("key order and whitespace do not matter", func(t *testing.T) {
		t.Parallel()
		a := Partition("r1", json.RawMessage(`{"chat_id":"1","parse_mode":"HTML"}`))
		b := Partition("r1", json.RawMessage(` { "parse_mode" : "HTML", "chat_id":"1" } `))
		assert.Equal(t, a, b)
	})

	t.Run("destination and rule both matter", func(t *testing.T) {
		t.Parallel()
		a := Partition("r1", json.RawMessage(`{"chat_id":"1"}`))
		assert.NotEqual(t, a, Partition("r1", json.RawMessage(`{"chat_id":"2"}`)))
		assert.NotEqual(t, a, Partition("r2", json.RawMessage(`{"chat_id":"1"}`)))
	})

	t.Run("invalid JSON and empty destination do not panic", func(t *testing.T) {
		t.Parallel()
		assert.NotEmpty(t, Partition("", nil))
		assert.NotEmpty(t, Partition("", json.RawMessage(`{broken`)))
	})

	t.Run("nonce partitions are unique", func(t *testing.T) {
		t.Parallel()
		dest := json.RawMessage(`{"chat_id":"1"}`)
		a, err := NoncePartition("", dest)
		require.NoError(t, err)
		b, err := NoncePartition("", dest)
		require.NoError(t, err)
		assert.NotEqual(t, a, b)
		g := group(firing("fp", t0))
		assert.NotEqual(t, IdempotencyKey("ep1", g, a), IdempotencyKey("ep1", g, b))
	})
}

func FuzzIdempotencyKeyOrder(f *testing.F) {
	f.Add("a", "b", int64(1), int64(2))
	f.Fuzz(func(t *testing.T, fp1, fp2 string, s1, s2 int64) {
		a := firing(fp1, time.Unix(0, s1).UTC())
		b := firing(fp2, time.Unix(0, s2).UTC())
		require.Equal(t, IdempotencyKey("e", group(a, b), "p"), IdempotencyKey("e", group(b, a), "p"))
	})
}
