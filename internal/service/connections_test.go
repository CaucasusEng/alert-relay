package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

func TestConnection_CreateEncryptsAndNeverReturnsToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	v, err := e.svc.CreateConnection(t.Context(), ConnectionCreate{Provider: "telegram", Name: "bot2", Secret: canaryCN, Config: raw(`{}`)})
	require.NoError(t, err)
	assert.Equal(t, canaryCN[len(canaryCN)-4:], v.SecretHint)
	b, _ := json.Marshal(v)
	assert.NotContains(t, string(b), canaryCN)

	c, err := e.st.Connections().Get(t.Context(), v.ID)
	require.NoError(t, err)
	assert.NotContains(t, string(c.Secret.Blob), canaryCN)
	plain, err := e.box.Open(c.Secret.KeyID, c.Secret.Blob, secrets.SecretAAD("connections", "secret_blob", c.ID))
	require.NoError(t, err)
	assert.Equal(t, canaryCN, string(plain))

	got, err := e.svc.GetConnection(t.Context(), v.ID)
	require.NoError(t, err)
	list, err := e.svc.ListConnections(t.Context(), "telegram")
	require.NoError(t, err)
	for _, x := range []any{got, list} {
		out, _ := json.Marshal(x)
		assert.NotContains(t, string(out), canaryCN)
	}
	assert.NotContains(t, e.logs.String(), canaryCN)
}

func TestConnection_Validation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name  string
		in    ConnectionCreate
		field string
	}{
		{"empty name", ConnectionCreate{Provider: "telegram", Name: "", Secret: goodTok}, "name"},
		{"unknown provider", ConnectionCreate{Provider: "sms", Name: "x", Secret: goodTok}, "provider"},
		{"missing secret", ConnectionCreate{Provider: "telegram", Name: "x"}, "secret"},
		{"malformed token", ConnectionCreate{Provider: "telegram", Name: "x", Secret: "not-a-token-CANARYVALUE"}, "secret"},
		{"config not object", ConnectionCreate{Provider: "telegram", Name: "x", Secret: goodTok, Config: raw(`[1]`)}, "config"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.svc.CreateConnection(t.Context(), tc.in)
			se := requireCode(t, err, CodeValidation)
			assert.Contains(t, se.Fields, tc.field)
			assert.NotContains(t, se.Error(), "CANARYVALUE", "an invalid secret is never echoed")
		})
	}
}

func TestConnection_DuplicateNameAndPatch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, err := e.svc.CreateConnection(t.Context(), ConnectionCreate{Provider: "telegram", Name: "ops-bot", Secret: goodTok})
	requireCode(t, err, CodeConflict)

	other, err := e.svc.CreateConnection(t.Context(), ConnectionCreate{Provider: "telegram", Name: "b", Secret: canaryCN})
	require.NoError(t, err)
	name := "renamed"
	out, err := e.svc.PatchConnection(t.Context(), other.ID, ConnectionPatch{Name: &name, Config: raw(`{"note":"x"}`)})
	require.NoError(t, err)
	assert.Equal(t, "renamed", out.Name)
	assert.JSONEq(t, `{"note":"x"}`, string(out.Config))

	dup := "ops-bot"
	_, err = e.svc.PatchConnection(t.Context(), other.ID, ConnectionPatch{Name: &dup})
	requireCode(t, err, CodeConflict)
	_, err = e.svc.PatchConnection(t.Context(), "missing", ConnectionPatch{Name: &name})
	requireCode(t, err, CodeNotFound)
	empty := ""
	_, err = e.svc.PatchConnection(t.Context(), other.ID, ConnectionPatch{Name: &empty})
	requireCode(t, err, CodeValidation)
}

func TestConnection_DeleteBlockedWhileReferenced(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "uses-conn")
	err := e.svc.DeleteConnection(t.Context(), e.conn.ID)
	se := requireCode(t, err, CodeConflict)
	assert.Contains(t, se.Message, "still used")

	require.NoError(t, e.svc.DeleteEndpoint(t.Context(), ep.ID))
	require.NoError(t, e.svc.DeleteConnection(t.Context(), e.conn.ID))
	requireCode(t, e.svc.DeleteConnection(t.Context(), e.conn.ID), CodeNotFound)
}

func TestConnection_SetSecret(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	v, err := e.svc.SetConnectionSecret(t.Context(), e.conn.ID, canaryCN)
	require.NoError(t, err)
	assert.Equal(t, canaryCN[len(canaryCN)-4:], v.SecretHint)
	c, err := e.st.Connections().Get(t.Context(), e.conn.ID)
	require.NoError(t, err)
	plain, err := e.box.Open(c.Secret.KeyID, c.Secret.Blob, secrets.SecretAAD("connections", "secret_blob", c.ID))
	require.NoError(t, err)
	assert.Equal(t, canaryCN, string(plain))

	_, err = e.svc.SetConnectionSecret(t.Context(), e.conn.ID, "short")
	requireCode(t, err, CodeValidation)
	_, err = e.svc.SetConnectionSecret(t.Context(), "missing", goodTok)
	requireCode(t, err, CodeNotFound)
}

func TestConnection_Verify(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	res, err := e.svc.VerifyConnection(t.Context(), e.conn.ID)
	require.NoError(t, err)
	assert.True(t, res.OK)
	assert.Equal(t, "@ops_bot", res.Info)

	bad, err := e.svc.CreateConnection(t.Context(), ConnectionCreate{Provider: "telegram", Name: "bad", Secret: badTok})
	require.NoError(t, err)
	res, err = e.svc.VerifyConnection(t.Context(), bad.ID)
	require.NoError(t, err, "a failing credential is still a successful call")
	assert.False(t, res.OK)
	assert.NotEmpty(t, res.Message)
	assert.NotContains(t, res.Message, badTok)
	assert.False(t, strings.Contains(res.Message, "bot"+badTok))
	assert.NotContains(t, e.logs.String(), badTok)

	_, err = e.svc.VerifyConnection(t.Context(), "missing")
	requireCode(t, err, CodeNotFound)
}
