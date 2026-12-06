package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

func TestCreateEndpoint_SecretReturnedOnceAndEncrypted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	view, secret := e.newEndpoint(t, "prod")

	assert.Len(t, secret, 43, "32 random bytes as base64url without padding")
	assert.NotContains(t, secret, "=")
	assert.Equal(t, secret[len(secret)-4:], view.SecretHint)
	assert.Equal(t, baseURL+"/webhook/telegram/"+view.ID, view.URL)
	assert.True(t, view.Enabled)
	assert.Equal(t, []string{view.ID}, e.inv.invalidated())

	// The stored row is sealed with the row-bound AAD and opens to the secret.
	rows, err := e.st.Secrets().Active(t.Context(), view.ID, e.clock.Now())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "primary", rows[0].Label)
	assert.NotContains(t, string(rows[0].Enc.Blob), secret)
	plain, err := e.box.Open(rows[0].Enc.KeyID, rows[0].Enc.Blob, secrets.SecretAAD("endpoint_secrets", "secret_blob", rows[0].ID))
	require.NoError(t, err)
	assert.Equal(t, secret, string(plain))
	_, err = e.box.Open(rows[0].Enc.KeyID, rows[0].Enc.Blob, secrets.SecretAAD("endpoint_secrets", "secret_blob", "other-row"))
	assert.Error(t, err, "a blob moved to another row must not open")

	// No read path returns the secret.
	got, err := e.svc.GetEndpoint(t.Context(), view.ID, baseURL)
	require.NoError(t, err)
	list, err := e.svc.ListEndpoints(t.Context(), baseURL)
	require.NoError(t, err)
	for _, v := range []any{got, list} {
		b, merr := json.Marshal(v)
		require.NoError(t, merr)
		assert.NotContains(t, string(b), secret)
	}
	assert.Equal(t, view.SecretHint, got.SecretHint)
}

func TestCreateEndpoint_ValidationFieldPaths(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	other := e.newConnection(t, "second", "111111111:AAHsecondtokenabcdefghijklmnopqrstuvwxy12")
	_ = other
	tests := []struct {
		name   string
		mutate func(*EndpointCreate)
		field  string
		code   Code
	}{
		{"empty name", func(c *EndpointCreate) { c.Name = " " }, "name", CodeValidation},
		{"long name", func(c *EndpointCreate) { c.Name = strings.Repeat("a", 101) }, "name", CodeValidation},
		{"missing source", func(c *EndpointCreate) { c.Source = "" }, "source", CodeValidation},
		{"unknown source", func(c *EndpointCreate) { c.Source = "nagios" }, "source", CodeValidation},
		{"unknown service", func(c *EndpointCreate) { c.Service = "sms" }, "service", CodeValidation},
		{"missing connection", func(c *EndpointCreate) { c.ConnectionID = "" }, "connection_id", CodeValidation},
		{"unknown connection", func(c *EndpointCreate) { c.ConnectionID = "nope" }, "connection_id", CodeValidation},
		{"missing chat id", func(c *EndpointCreate) { c.Destination = raw(`{"parse_mode":"HTML"}`) }, "destination.chat_id", CodeValidation},
		{"bad parse mode", func(c *EndpointCreate) { c.Destination = raw(`{"chat_id":"-100123","parse_mode":"Markdown"}`) }, "destination.parse_mode", CodeValidation},
		{"destination not object", func(c *EndpointCreate) { c.Destination = raw(`[1]`) }, "destination", CodeValidation},
		{"bad auth mode", func(c *EndpointCreate) { c.Auth.Mode = "oauth" }, "auth.mode", CodeValidation},
		{"basic needs username", func(c *EndpointCreate) { c.Auth = AuthInput{Mode: "basic"} }, "auth.username", CodeValidation},
		{"header needs name", func(c *EndpointCreate) { c.Auth = AuthInput{Mode: "header"} }, "auth.header_name", CodeValidation},
		{"reserved header name", func(c *EndpointCreate) { c.Auth = AuthInput{Mode: "header", HeaderName: "Authorization"} }, "auth.header_name", CodeValidation},
		{"hmac with auto", func(c *EndpointCreate) { c.Auth = AuthInput{Mode: "hmac"} }, "auth.mode", CodeValidation},
		{"hmac replay window", func(c *EndpointCreate) {
			c.Source = "grafana"
			c.Auth = AuthInput{Mode: "hmac", TimestampHeader: "X-Ts", ReplayWindowSeconds: 5}
		}, "auth.replay_window_seconds", CodeValidation},
		{"stray username", func(c *EndpointCreate) { c.Auth = AuthInput{Mode: "bearer", Username: "u"} }, "auth.username", CodeValidation},
		{"repeat suppress too small", func(c *EndpointCreate) { c.RepeatSuppressSeconds = 30 }, "repeat_suppress_seconds", CodeValidation},
		{"repeat suppress too large", func(c *EndpointCreate) { c.RepeatSuppressSeconds = 2592001 }, "repeat_suppress_seconds", CodeValidation},
		{"bad timezone", func(c *EndpointCreate) { c.Timezone = "Mars/Base" }, "timezone", CodeValidation},
		{"template parse error", func(c *EndpointCreate) { c.Template = "a\n{{ .Status " }, "template", CodeTemplate},
		{"template field typo", func(c *EndpointCreate) { c.Template = "{{ .Statuss }}" }, "template", CodeTemplate},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := e.validCreate("ep-" + strings.ReplaceAll(tc.name, " ", "-"))
			tc.mutate(&in)
			_, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
			se := requireCode(t, err, tc.code)
			assert.Contains(t, se.Fields, tc.field, se.Error())
		})
	}
}

func TestCreateEndpoint_TemplateErrorCarriesLine(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.validCreate("tpl")
	in.Template = "line one\n{{ .Foo "
	_, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
	se := requireCode(t, err, CodeTemplate)
	assert.True(t, strings.HasPrefix(se.Fields["template"], "line 2:"), se.Fields["template"])
}

func TestCreateEndpoint_ValidTemplateAndHMACGrafana(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.validCreate("hm")
	in.Source = "grafana"
	in.Template = "{{ .Status }}: {{ .Receiver }}"
	in.Auth = AuthInput{Mode: "hmac", TimestampHeader: "X-Ts", ReplayWindowSeconds: 120}
	in.RepeatSuppressSeconds = 300
	in.LegacyRateLimitPerMin = json.RawMessage("50") // accepted and ignored
	in.Timezone = "Europe/Berlin"
	v, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
	require.NoError(t, err)
	assert.Equal(t, 120, v.Auth.ReplayWindowSeconds)
	assert.Equal(t, 300, v.RepeatSuppressSeconds)
}

func TestCreateEndpoint_DuplicateNameConflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.newEndpoint(t, "dup")
	_, _, err := e.svc.CreateEndpoint(t.Context(), e.validCreate("dup"), baseURL)
	se := requireCode(t, err, CodeConflict)
	assert.Contains(t, se.Fields, "name")
}

func TestPatchEndpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	v, _ := e.newEndpoint(t, "p")
	before := len(e.inv.invalidated())

	name := "renamed"
	tmpl := "{{ .Status }}"
	out, err := e.svc.PatchEndpoint(t.Context(), v.ID, EndpointPatch{
		Name: &name, Template: &tmpl, Destination: raw(`{"thread_id":7,"parse_mode":null}`),
		Enabled: new(false),
	}, baseURL)
	require.NoError(t, err)
	assert.Equal(t, "renamed", out.Name)
	assert.False(t, out.Enabled)
	assert.JSONEq(t, `{"chat_id":"-1001234567890","thread_id":7}`, string(out.Destination), "merge patch keeps chat_id, drops null keys")
	assert.Len(t, e.inv.invalidated(), before+1, "ingest cache invalidated")

	svcName := "whatsapp"
	_, err = e.svc.PatchEndpoint(t.Context(), v.ID, EndpointPatch{Service: &svcName}, baseURL)
	se := requireCode(t, err, CodeValidation)
	assert.Contains(t, se.Fields, "service")

	_, err = e.svc.PatchEndpoint(t.Context(), v.ID, EndpointPatch{Auth: &AuthInput{Mode: "basic", Username: "u"}}, baseURL)
	se = requireCode(t, err, CodeValidation)
	assert.Contains(t, se.Fields, "auth.mode")

	bad := ""
	_, err = e.svc.PatchEndpoint(t.Context(), v.ID, EndpointPatch{Name: &bad}, baseURL)
	requireCode(t, err, CodeValidation)

	_, err = e.svc.PatchEndpoint(t.Context(), "missing", EndpointPatch{Name: &name}, baseURL)
	requireCode(t, err, CodeNotFound)

	// Renaming onto another endpoint's name conflicts.
	other, _ := e.newEndpoint(t, "other")
	_, err = e.svc.PatchEndpoint(t.Context(), other.ID, EndpointPatch{Name: &name}, baseURL)
	requireCode(t, err, CodeConflict)
}

func TestDeleteEndpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	v, _ := e.newEndpoint(t, "d")
	require.NoError(t, e.svc.DeleteEndpoint(t.Context(), v.ID))
	assert.Contains(t, e.inv.invalidated(), v.ID)
	requireCode(t, e.svc.DeleteEndpoint(t.Context(), v.ID), CodeNotFound)
	_, err := e.svc.GetEndpoint(t.Context(), v.ID, baseURL)
	requireCode(t, err, CodeNotFound)
}

func TestRotateSecret_TwoValidSecretsThenFinish(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	v, first := e.newEndpoint(t, "rot")
	before := len(e.inv.invalidated())

	res, err := e.svc.RotateSecret(t.Context(), v.ID, 3600)
	require.NoError(t, err)
	assert.Len(t, res.Secret, 43)
	assert.NotEqual(t, first, res.Secret)
	require.NotNil(t, res.PreviousExpiresAt)
	assert.Equal(t, e.clock.Now().Add(time.Hour).Format(time.RFC3339), *res.PreviousExpiresAt)
	assert.Len(t, e.inv.invalidated(), before+1)

	rows, err := e.st.Secrets().Active(t.Context(), v.ID, e.clock.Now())
	require.NoError(t, err)
	require.Len(t, rows, 2, "both secrets authenticate during the grace period")
	plains := map[string]string{}
	for _, r := range rows {
		p, oerr := e.box.Open(r.Enc.KeyID, r.Enc.Blob, secrets.SecretAAD("endpoint_secrets", "secret_blob", r.ID))
		require.NoError(t, oerr)
		plains[r.Label] = string(p)
	}
	assert.Equal(t, res.Secret, plains["primary"])
	assert.Equal(t, first, plains["previous"])

	got, err := e.svc.GetEndpoint(t.Context(), v.ID, baseURL)
	require.NoError(t, err)
	assert.Equal(t, res.Secret[len(res.Secret)-4:], got.SecretHint)
	require.NotNil(t, got.PreviousSecretExpiresAt)
	b, _ := json.Marshal(got)
	assert.NotContains(t, string(b), res.Secret)
	assert.NotContains(t, string(b), first)

	// After the grace period the previous secret is ignored.
	rows, err = e.st.Secrets().Active(t.Context(), v.ID, e.clock.Now().Add(2*time.Hour))
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	require.NoError(t, e.svc.FinishRotation(t.Context(), v.ID))
	rows, err = e.st.Secrets().Active(t.Context(), v.ID, e.clock.Now())
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

func TestRotateSecret_ZeroGraceKeepsNoPrevious(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	v, _ := e.newEndpoint(t, "rot0")
	res, err := e.svc.RotateSecret(t.Context(), v.ID, 0)
	require.NoError(t, err)
	assert.Nil(t, res.PreviousExpiresAt)
	rows, err := e.st.Secrets().Active(t.Context(), v.ID, e.clock.Now())
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

func TestRotateSecret_Errors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	v, _ := e.newEndpoint(t, "roterr")
	for _, g := range []int{-1, 604801} {
		_, err := e.svc.RotateSecret(t.Context(), v.ID, g)
		se := requireCode(t, err, CodeValidation)
		assert.Contains(t, se.Fields, "grace_seconds")
	}
	_, err := e.svc.RotateSecret(t.Context(), "missing", 10)
	requireCode(t, err, CodeNotFound)
	requireCode(t, e.svc.FinishRotation(t.Context(), "missing"), CodeNotFound)
}

func TestEndpointNotOwnedIsNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep := domain.Endpoint{
		ID: "ffffffffffffffffffffffffffffffff", OwnerID: "someone-else", Name: "x", Source: domain.SourceAuto,
		Service: "telegram", ConnectionID: e.conn.ID, Destination: raw(`{"chat_id":"1"}`), Enabled: true,
		Auth: domain.EndpointAuth{Mode: domain.AuthBearer}, CreatedAt: epoch, UpdatedAt: epoch,
	}
	// The users table only has the default owner; a foreign owner row cannot be inserted.
	if err := e.st.Endpoints().Create(t.Context(), ep); err != nil {
		t.Skip("store enforces owner foreign key: " + err.Error())
	}
	_, err := e.svc.GetEndpoint(t.Context(), ep.ID, baseURL)
	requireCode(t, err, CodeNotFound)
}

func TestEndpointWarnings_HMACWithoutTimestamp(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	plain, _ := e.newEndpoint(t, "plain")
	assert.NotNil(t, plain.Warnings, "always an array, never null")
	assert.Empty(t, plain.Warnings)

	in := e.validCreate("hm-no-ts")
	in.Source = "grafana"
	in.Auth = AuthInput{Mode: "hmac"}
	created, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
	require.NoError(t, err)
	require.Len(t, created.Warnings, 1)
	assert.Equal(t, WarningHMACNoReplayProtection, created.Warnings[0].Code)
	assert.NotEmpty(t, created.Warnings[0].Message)

	got, err := e.svc.GetEndpoint(t.Context(), created.ID, baseURL)
	require.NoError(t, err)
	assert.Equal(t, created.Warnings, got.Warnings)

	guide, err := e.svc.SetupGuide(t.Context(), created.ID, baseURL, "")
	require.NoError(t, err)
	assert.Equal(t, created.Warnings, guide.Warnings)

	// Setting a timestamp header clears the warning; removing it brings it back.
	patched, err := e.svc.PatchEndpoint(t.Context(), created.ID, EndpointPatch{
		Auth: &AuthInput{Mode: "hmac", TimestampHeader: "X-Ts"},
	}, baseURL)
	require.NoError(t, err)
	assert.Empty(t, patched.Warnings)
	patched, err = e.svc.PatchEndpoint(t.Context(), created.ID, EndpointPatch{Auth: &AuthInput{Mode: "hmac"}}, baseURL)
	require.NoError(t, err)
	assert.Len(t, patched.Warnings, 1)
}

func TestEndpoint_LegacyRateLimitFieldIsIgnoredAndNeverReturned(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.validCreate("legacy")
	in.LegacyRateLimitPerMin = json.RawMessage("50")
	v, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
	require.NoError(t, err)

	stored, err := e.st.Endpoints().Get(t.Context(), v.ID)
	require.NoError(t, err)
	assert.Zero(t, stored.RateLimitPerMin, "the reserved column is never written with a value")

	patched, err := e.svc.PatchEndpoint(t.Context(), v.ID, EndpointPatch{LegacyRateLimitPerMin: json.RawMessage("99999999")}, baseURL)
	require.NoError(t, err, "any legacy value is ignored, even an invalid one")
	stored, err = e.st.Endpoints().Get(t.Context(), v.ID)
	require.NoError(t, err)
	assert.Zero(t, stored.RateLimitPerMin)

	raw, err := json.Marshal(patched)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "rate_limit_per_min")
}
