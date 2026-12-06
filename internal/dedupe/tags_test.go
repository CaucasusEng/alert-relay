package dedupe

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

func withTags(g domain.AlertGroup, kv ...string) domain.AlertGroup {
	g.Tags = map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		g.Tags[kv[i]] = kv[i+1]
	}
	return g
}

// TestIdempotencyKey_TagsDoNotChangeUntaggedKeys pins the compatibility rule:
// a request without tags (nil or empty) gets exactly the key it got before
// webhook tags existed.
func TestIdempotencyKey_TagsDoNotChangeUntaggedKeys(t *testing.T) {
	t.Parallel()
	g := group(firing("fp-a", t0), firing("fp-b", t0))

	assert.Equal(t, pinnedTwoAlertKey, IdempotencyKey("ep1", g, "default:00"), "nil tags")
	g.Tags = map[string]string{}
	assert.Equal(t, pinnedTwoAlertKey, IdempotencyKey("ep1", g, "default:00"), "empty tags")

	// And it is still the independent reference encoding.
	want := refEncode(
		"alert-relay/idem/v1", "ep1", "alertmanager", `{}:{alertname="HighCPU"}`, "firing", "default:00",
		"fp-a", "firing", strconv.FormatInt(t0.UnixNano(), 10), "0",
		"fp-b", "firing", strconv.FormatInt(t0.UnixNano(), 10), "0",
	)
	assert.Equal(t, want, pinnedTwoAlertKey)
}

func TestIdempotencyKey_Tagged(t *testing.T) {
	t.Parallel()
	base := group(firing("fp-a", t0))
	untagged := IdempotencyKey("ep1", base, "p")

	t.Run("matches reference encoding", func(t *testing.T) {
		t.Parallel()
		g := withTags(base, "team", "db", "env", "prod")
		want := refEncode(
			"alert-relay/idem/v1+tags", "ep1", "alertmanager", `{}:{alertname="HighCPU"}`, "firing", "p",
			"fp-a", "firing", strconv.FormatInt(t0.UnixNano(), 10), "0",
			"2", "env", "prod", "team", "db", // count, then pairs sorted by name
		)
		assert.Equal(t, want, IdempotencyKey("ep1", g, "p"))
	})

	t.Run("differs from the untagged key", func(t *testing.T) {
		t.Parallel()
		assert.NotEqual(t, untagged, IdempotencyKey("ep1", withTags(base, "env", "prod"), "p"))
	})

	t.Run("env=prod and env=staging are different keys", func(t *testing.T) {
		t.Parallel()
		prod := IdempotencyKey("ep1", withTags(base, "env", "prod"), "p")
		staging := IdempotencyKey("ep1", withTags(base, "env", "staging"), "p")
		assert.NotEqual(t, prod, staging)
	})

	t.Run("map iteration order is irrelevant", func(t *testing.T) {
		t.Parallel()
		g := withTags(base, "a", "1", "b", "2", "c", "3", "d", "4", "e", "5")
		first := IdempotencyKey("ep1", g, "p")
		for range 20 {
			assert.Equal(t, first, IdempotencyKey("ep1", g, "p"))
		}
	})

	t.Run("name and value boundaries are unambiguous", func(t *testing.T) {
		t.Parallel()
		a := IdempotencyKey("ep1", withTags(base, "ab", "c"), "p")
		b := IdempotencyKey("ep1", withTags(base, "a", "bc"), "p")
		assert.NotEqual(t, a, b)
		c := IdempotencyKey("ep1", withTags(base, "a", "1", "b", "2"), "p")
		d := IdempotencyKey("ep1", withTags(base, "a", "1b", "2", ""), "p")
		assert.NotEqual(t, c, d)
	})

	t.Run("a tagged key never equals an untagged one", func(t *testing.T) {
		t.Parallel()
		// An alert whose fingerprint mimics the tag block cannot collide either:
		// the domain-separation prefix differs.
		forged := group(firing("2", t0))
		assert.NotEqual(t, IdempotencyKey("ep1", forged, "p"), IdempotencyKey("ep1", withTags(base, "x", "y"), "p"))
	})
}

func TestStateHash_Tagged(t *testing.T) {
	t.Parallel()
	a := firing("fp-a", t0)
	plain := StateHash("ep1", domain.SourceAlertmanager, a)

	assert.Equal(t, plain, StateHashTagged("ep1", domain.SourceAlertmanager, a, nil), "nil tags equal StateHash")
	assert.Equal(t, plain, StateHashTagged("ep1", domain.SourceAlertmanager, a, map[string]string{}), "empty tags equal StateHash")
	assert.Equal(t,
		refEncode("alert-relay/state/v1", "ep1", "alertmanager", "fp-a", "firing", strconv.FormatInt(t0.UnixNano(), 10)),
		plain, "untagged state hash is byte-identical to the pre-tags encoding")

	prod := StateHashTagged("ep1", domain.SourceAlertmanager, a, map[string]string{"env": "prod"})
	staging := StateHashTagged("ep1", domain.SourceAlertmanager, a, map[string]string{"env": "staging"})
	assert.NotEqual(t, plain, prod)
	assert.NotEqual(t, prod, staging, "env=prod and env=staging are separate states")
	assert.Equal(t, prod, StateHashTagged("ep1", domain.SourceAlertmanager, a, map[string]string{"env": "prod"}))
	assert.Equal(t,
		refEncode("alert-relay/state/v1+tags", "ep1", "alertmanager", "fp-a", "firing", strconv.FormatInt(t0.UnixNano(), 10),
			"1", "env", "prod"),
		prod)
}
