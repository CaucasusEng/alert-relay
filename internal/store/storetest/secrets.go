package storetest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

func secretCases() []testCase {
	return []testCase{
		{"RotateWithoutPrimaryJustInserts", rotateFirst},
		{"RotateDemotesAndExpiresPrevious", rotateDemotes},
		{"RotateReplacesOlderPrevious", rotateReplacesPrevious},
		{"ActiveHonoursExpiry", activeExpiry},
		{"FinishRotationDeletesPrevious", finishRotation},
		{"BlobsRoundTripExactly", secretBlobs},
		{"KeyRotationHelpers", keyRotationHelpers},
	}
}

func newSecret(endpointID, label string, seed byte, keyID string) domain.EndpointSecret {
	return domain.EndpointSecret{
		ID: domain.NewID(), EndpointID: endpointID, Label: label,
		Enc: enc(keyID, seed), Hint: "h" + string(rune('0'+seed%10)) + "xx", CreatedAt: base,
	}
}

// byLabel indexes active secrets by label and fails on duplicate labels.
func byLabel(t *testing.T, secs []domain.EndpointSecret) map[string]domain.EndpointSecret {
	t.Helper()
	out := map[string]domain.EndpointSecret{}
	for _, s := range secs {
		_, dup := out[s.Label]
		require.False(t, dup, "label %q returned twice", s.Label)
		out[s.Label] = s
	}
	return out
}

func rotateFirst(t *testing.T, e *env) {
	ep := e.endpoint()
	first := newSecret(ep.ID, "primary", 1, "k1")
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, first, base.Add(time.Hour)))

	act, err := e.s.Secrets().Active(e.ctx, ep.ID, base)
	require.NoError(t, err)
	m := byLabel(t, act)
	require.Len(t, m, 1, "with no existing primary Rotate only inserts")
	p := m["primary"]
	assert.Equal(t, first.ID, p.ID)
	assert.Equal(t, ep.ID, p.EndpointID)
	assert.Equal(t, first.Enc, p.Enc)
	assert.Equal(t, first.Hint, p.Hint)
	timeEq(t, first.CreatedAt, p.CreatedAt, "created_at")
	assert.True(t, p.ExpiresAt.IsZero(), "the primary never expires")
}

func rotateDemotes(t *testing.T, e *env) {
	ep := e.endpoint()
	old := newSecret(ep.ID, "primary", 1, "k1")
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, old, base.Add(time.Hour)))
	next := newSecret(ep.ID, "primary", 2, "k1")
	prevExp := base.Add(30 * time.Minute)
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, next, prevExp))

	act, err := e.s.Secrets().Active(e.ctx, ep.ID, base)
	require.NoError(t, err)
	m := byLabel(t, act)
	require.Len(t, m, 2)
	assert.Equal(t, next.Enc, m["primary"].Enc, "the new secret is primary")
	assert.Equal(t, old.Enc, m["previous"].Enc, "the old primary is demoted to previous")
	timeEq(t, prevExp, m["previous"].ExpiresAt, "previous expires_at")
	assert.True(t, m["primary"].ExpiresAt.IsZero())
}

func rotateReplacesPrevious(t *testing.T, e *env) {
	ep := e.endpoint()
	s1 := newSecret(ep.ID, "primary", 1, "k1")
	s2 := newSecret(ep.ID, "primary", 2, "k1")
	s3 := newSecret(ep.ID, "primary", 3, "k1")
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, s1, base.Add(time.Hour)))
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, s2, base.Add(time.Hour)))
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, s3, base.Add(2*time.Hour)))

	act, err := e.s.Secrets().Active(e.ctx, ep.ID, base)
	require.NoError(t, err)
	m := byLabel(t, act)
	require.Len(t, act, 2, "at most primary + previous")
	assert.Equal(t, s3.Enc, m["primary"].Enc)
	assert.Equal(t, s2.Enc, m["previous"].Enc, "the older previous (s1) is replaced")
	timeEq(t, base.Add(2*time.Hour), m["previous"].ExpiresAt, "previous expires_at")
}

func activeExpiry(t *testing.T, e *env) {
	ep := e.endpoint()
	other := e.endpoint()
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, newSecret(other.ID, "primary", 9, "k1"), base.Add(time.Hour)))
	old := newSecret(ep.ID, "primary", 1, "k1")
	next := newSecret(ep.ID, "primary", 2, "k1")
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, old, base.Add(time.Hour)))
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, next, base.Add(10*time.Minute)))

	before, err := e.s.Secrets().Active(e.ctx, ep.ID, base.Add(5*time.Minute))
	require.NoError(t, err)
	assert.Len(t, before, 2, "previous is valid before its expiry")

	after, err := e.s.Secrets().Active(e.ctx, ep.ID, base.Add(11*time.Minute))
	require.NoError(t, err)
	m := byLabel(t, after)
	require.Len(t, m, 1, "an expired previous is not returned")
	assert.Equal(t, next.Enc, m["primary"].Enc)

	none, err := e.s.Secrets().Active(e.ctx, "no-such-endpoint", base)
	require.NoError(t, err)
	assert.Empty(t, none)
}

func finishRotation(t *testing.T, e *env) {
	ep := e.endpoint()
	old := newSecret(ep.ID, "primary", 1, "k1")
	next := newSecret(ep.ID, "primary", 2, "k1")
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, old, base.Add(time.Hour)))
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, next, base.Add(time.Hour)))

	require.NoError(t, e.s.Secrets().FinishRotation(e.ctx, ep.ID))
	act, err := e.s.Secrets().Active(e.ctx, ep.ID, base)
	require.NoError(t, err)
	m := byLabel(t, act)
	require.Len(t, m, 1, "FinishRotation deletes the previous secret immediately")
	assert.Equal(t, next.Enc, m["primary"].Enc, "the primary survives")
}

func secretBlobs(t *testing.T, e *env) {
	ep := e.endpoint()
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	cases := map[string][]byte{
		"all byte values":      all,
		"leading and trailing": {0, 0, 1, 255, 0},
		"typical aes-gcm size": blob(12+32+16, 5),
		"large":                blob(4096, 9),
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			sec := domain.EndpointSecret{
				ID: domain.NewID(), EndpointID: ep.ID, Label: "primary",
				Enc: domain.EncryptedSecret{KeyID: "key-é", Blob: b}, Hint: "abcd", CreatedAt: base,
			}
			require.NoError(t, e.s.Secrets().Rotate(e.ctx, sec, base.Add(time.Hour)))
			act, err := e.s.Secrets().Active(e.ctx, ep.ID, base)
			require.NoError(t, err)
			p := byLabel(t, act)["primary"]
			assert.Equal(t, b, p.Enc.Blob, "blob must round-trip byte for byte")
			assert.Equal(t, "key-é", p.Enc.KeyID)
			assert.Equal(t, "abcd", p.Hint)
		})
	}
	// Connection secrets use the same pair of columns.
	c := e.connection(func(c *domain.Connection) { c.Secret = domain.EncryptedSecret{KeyID: "k", Blob: all} })
	got, err := e.s.Connections().Get(e.ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, all, got.Secret.Blob)
}

func keyRotationHelpers(t *testing.T, e *env) {
	ep := e.endpoint()
	conn1 := e.connection(func(c *domain.Connection) { c.Secret = enc("old", 1) })
	conn2 := e.connection(func(c *domain.Connection) { c.Secret = enc("new", 2) })
	noSecret := e.connection(func(c *domain.Connection) { c.Provider = "whatsapp"; c.Secret = domain.EncryptedSecret{}; c.Hint = "" })
	secOld := newSecret(ep.ID, "primary", 3, "old")
	secNew := newSecret(ep.ID, "primary", 4, "new")
	other := e.endpoint()
	secOther := newSecret(other.ID, "primary", 5, "new")
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, secOld, base.Add(time.Hour)))
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, secNew, base.Add(time.Hour))) // old becomes "previous", still key "old"
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, secOther, base.Add(time.Hour)))

	m := e.s.Maintenance()
	inUse, err := m.KeyIDsInUse(e.ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"old", "new"}, inUse, "distinct key ids across connections and endpoint secrets, no empty id")

	refs, err := m.SecretsNotUsingKey(e.ctx, "new", 100)
	require.NoError(t, err)
	got := map[string]store.SecretRef{}
	for _, r := range refs {
		got[string(r.Kind)+":"+r.ID] = r
	}
	require.Len(t, got, 2, "only values sealed with another key; connections without a secret are skipped")
	assert.Contains(t, got, string(store.SecretConnection)+":"+conn1.ID)
	assert.Contains(t, got, string(store.SecretEndpoint)+":"+secOld.ID)
	assert.Equal(t, conn1.Secret, got[string(store.SecretConnection)+":"+conn1.ID].Enc)
	assert.Equal(t, secOld.Enc, got[string(store.SecretEndpoint)+":"+secOld.ID].Enc)
	assert.NotContains(t, got, string(store.SecretConnection)+":"+noSecret.ID)

	limited, err := m.SecretsNotUsingKey(e.ctx, "new", 1)
	require.NoError(t, err)
	assert.Len(t, limited, 1, "limit is honoured")

	// Re-encrypt everything under "new".
	resealed := domain.EncryptedSecret{KeyID: "new", Blob: blob(44, 77)}
	for _, r := range refs {
		require.NoError(t, m.UpdateSecret(e.ctx, r, resealed))
	}
	left, err := m.SecretsNotUsingKey(e.ctx, "new", 100)
	require.NoError(t, err)
	assert.Empty(t, left)
	inUse, err = m.KeyIDsInUse(e.ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"new"}, inUse)

	c1, err := e.s.Connections().Get(e.ctx, conn1.ID)
	require.NoError(t, err)
	assert.Equal(t, resealed, c1.Secret, "UpdateSecret writes the connection secret")
	_ = conn2
	act, err := e.s.Secrets().Active(e.ctx, ep.ID, base)
	require.NoError(t, err)
	am := byLabel(t, act)
	assert.Equal(t, resealed, am["previous"].Enc, "UpdateSecret writes the endpoint secret")
	assert.Equal(t, secNew.Enc, am["primary"].Enc, "other secrets are untouched")
}
