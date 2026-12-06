package storetest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// odd is a timestamp with sub-millisecond noise (123.3 ms) in a non-UTC zone:
// it must come back as the same instant truncated to the millisecond, in UTC.
var odd = time.Date(2026, 12, 4, 14, 30, 5, 123_300_000, time.FixedZone("x", 5*3600))

func crudCases() []testCase {
	return []testCase{
		{"EndpointRoundTrip", endpointRoundTrip},
		{"EndpointWithoutConnection", endpointWithoutConnection},
		{"EndpointDuplicateNameConflict", endpointDuplicateName},
		{"EndpointUnknownIsNotFound", endpointUnknown},
		{"EndpointUpdateMutableFields", endpointUpdate},
		{"EndpointPatchDestination", endpointPatch},
		{"EndpointListScopedToOwner", endpointListOwner},
		{"ConnectionRoundTrip", connectionRoundTrip},
		{"ConnectionWithoutSecret", connectionNoSecret},
		{"ConnectionDuplicateNameConflict", connectionDuplicate},
		{"ConnectionListFiltersProvider", connectionList},
		{"ConnectionUpdateNameAndConfigOnly", connectionUpdate},
		{"ConnectionSetSecret", connectionSetSecret},
		{"ConnectionDeleteBlockedWhileReferenced", connectionDeleteBlocked},
		{"RuleCreateAssignsPositions", rulePositions},
		{"RuleRoundTrip", ruleRoundTrip},
		{"RuleUpdateAndDelete", ruleUpdateDelete},
		{"RuleReorder", ruleReorder},
		{"RuleListScopedToEndpoint", ruleListScoped},
		{"SettingsCRUD", settingsCRUD},
		{"UsersEnsureDefault", usersEnsureDefault},
		{"AdminSessionLifecycle", sessionLifecycle},
		{"WhatsAppZeroStateAndSave", whatsappState},
		{"ForeignKeysEnforced", foreignKeys},
		{"EndpointDeleteCascades", endpointCascade},
	}
}

func endpointRoundTrip(t *testing.T, e *env) {
	conn := e.connection()
	want := newEndpoint(func(ep *domain.Endpoint) {
		ep.Name = "Ünïcödé 😀 سلام " + shortID()
		ep.Source = domain.SourceAuto
		ep.ConnectionID = conn.ID
		ep.Destination = json.RawMessage(`{"chat_id":"-1001","note":"日本語","n":[1,2,{"a":null}]}`)
		ep.Template = "{{ .Receiver }} \"quoted\" \\ back\nline"
		ep.Enabled = false
		ep.Auth = domain.EndpointAuth{
			Mode: domain.AuthHMAC, SignatureHeader: "X-Sig", TimestampHeader: "X-Ts", ReplayWindow: 5 * time.Minute,
		}
		ep.RepeatSuppress = 90 * time.Second
		ep.RateLimitPerMin = 30
		ep.Timezone = "Asia/Tehran"
		ep.CreatedAt = odd
		ep.UpdatedAt = odd.Add(time.Hour)
	})
	require.NoError(t, e.s.Endpoints().Create(e.ctx, want))
	got, err := e.s.Endpoints().Get(e.ctx, want.ID)
	require.NoError(t, err)
	requireEndpointEqual(t, want, got)

	list, err := e.s.Endpoints().List(e.ctx, domain.DefaultOwnerID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	requireEndpointEqual(t, want, list[0])

	basic := newEndpoint(func(ep *domain.Endpoint) {
		ep.Auth = domain.EndpointAuth{Mode: domain.AuthBasic, Username: "alertmanager"}
	})
	require.NoError(t, e.s.Endpoints().Create(e.ctx, basic))
	got2, err := e.s.Endpoints().Get(e.ctx, basic.ID)
	require.NoError(t, err)
	requireEndpointEqual(t, basic, got2)
}

func endpointWithoutConnection(t *testing.T, e *env) {
	want := newEndpoint(func(ep *domain.Endpoint) { ep.ConnectionID = "" })
	require.NoError(t, e.s.Endpoints().Create(e.ctx, want))
	got, err := e.s.Endpoints().Get(e.ctx, want.ID)
	require.NoError(t, err)
	assert.Empty(t, got.ConnectionID, "an endpoint without a connection must read back with an empty ConnectionID")
}

func endpointDuplicateName(t *testing.T, e *env) {
	a := e.endpoint()
	dup := newEndpoint(func(ep *domain.Endpoint) { ep.Name = a.Name })
	require.ErrorIs(t, e.s.Endpoints().Create(e.ctx, dup), store.ErrConflict)

	b := e.endpoint()
	renamed := b
	renamed.Name = a.Name
	require.ErrorIs(t, e.s.Endpoints().Update(e.ctx, renamed), store.ErrConflict)

	got, err := e.s.Endpoints().Get(e.ctx, b.ID)
	require.NoError(t, err)
	assert.Equal(t, b.Name, got.Name, "a conflicting update must leave the row unchanged")
	list, err := e.s.Endpoints().List(e.ctx, domain.DefaultOwnerID)
	require.NoError(t, err)
	assert.Len(t, list, 2)
}

func endpointUnknown(t *testing.T, e *env) {
	_, err := e.s.Endpoints().Get(e.ctx, "does-not-exist")
	require.ErrorIs(t, err, store.ErrNotFound)
	ghost := newEndpoint()
	require.ErrorIs(t, e.s.Endpoints().Update(e.ctx, ghost), store.ErrNotFound)
	require.ErrorIs(t, e.s.Endpoints().PatchDestination(e.ctx, "does-not-exist", json.RawMessage(`{"a":1}`)), store.ErrNotFound)
}

func endpointUpdate(t *testing.T, e *env) {
	conn := e.connection()
	orig := e.endpoint()
	upd := orig
	upd.Name = "renamed-" + shortID()
	upd.Source = domain.SourceGrafana
	upd.ConnectionID = conn.ID
	upd.Destination = json.RawMessage(`{"chat_id":"-2002","parse_mode":"HTML"}`)
	upd.Template = "custom template"
	upd.Enabled = false
	upd.Auth = domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "X-Token"}
	upd.RepeatSuppress = 10 * time.Minute
	upd.RateLimitPerMin = 7
	upd.Timezone = "Europe/Berlin"
	upd.UpdatedAt = base.Add(time.Hour)
	require.NoError(t, e.s.Endpoints().Update(e.ctx, upd))

	got, err := e.s.Endpoints().Get(e.ctx, orig.ID)
	require.NoError(t, err)
	requireEndpointEqual(t, upd, got)
	timeEq(t, orig.CreatedAt, got.CreatedAt, "created_at is immutable")
}

func endpointPatch(t *testing.T, e *env) {
	const start = `{"chat_id":"1","parse_mode":"HTML","nested":{"a":1,"b":2},"list":[1,2]}`
	tests := []struct{ name, patch, want string }{
		{"replace scalar", `{"parse_mode":"MarkdownV2"}`, `{"chat_id":"1","parse_mode":"MarkdownV2","nested":{"a":1,"b":2},"list":[1,2]}`},
		{"null removes key", `{"parse_mode":null}`, `{"chat_id":"1","nested":{"a":1,"b":2},"list":[1,2]}`},
		{"add key", `{"message_thread_id":"77"}`, `{"chat_id":"1","parse_mode":"HTML","nested":{"a":1,"b":2},"list":[1,2],"message_thread_id":"77"}`},
		{"nested merge", `{"nested":{"b":null,"c":3}}`, `{"chat_id":"1","parse_mode":"HTML","nested":{"a":1,"c":3},"list":[1,2]}`},
		{"arrays are replaced", `{"list":[3]}`, `{"chat_id":"1","parse_mode":"HTML","nested":{"a":1,"b":2},"list":[3]}`},
		{"object replaced by scalar", `{"nested":5}`, `{"chat_id":"1","parse_mode":"HTML","nested":5,"list":[1,2]}`},
		{"empty patch is a no-op", `{}`, start},
		{"null for missing key is a no-op", `{"zzz":null}`, start},
		{"unicode value", `{"chat_id":"日本語 😀"}`, `{"chat_id":"日本語 😀","parse_mode":"HTML","nested":{"a":1,"b":2},"list":[1,2]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ep := e.endpoint(func(ep *domain.Endpoint) { ep.Destination = json.RawMessage(start) })
			require.NoError(t, e.s.Endpoints().PatchDestination(e.ctx, ep.ID, json.RawMessage(tc.patch)))
			got, err := e.s.Endpoints().Get(e.ctx, ep.ID)
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, string(got.Destination))
		})
	}
}

func endpointListOwner(t *testing.T, e *env) {
	a, b := e.endpoint(), e.endpoint()
	list, err := e.s.Endpoints().List(e.ctx, domain.DefaultOwnerID)
	require.NoError(t, err)
	got := make([]string, len(list))
	for i, ep := range list {
		got[i] = ep.ID
	}
	assert.ElementsMatch(t, []string{a.ID, b.ID}, got)

	none, err := e.s.Endpoints().List(e.ctx, "nobody")
	require.NoError(t, err)
	assert.Empty(t, none)
}

func connectionRoundTrip(t *testing.T, e *env) {
	want := newConnection(func(c *domain.Connection) {
		c.Name = "Bot ü 😀 " + shortID()
		c.Config = json.RawMessage(`{"api_base":"https://api.telegram.org","opts":{"x":[1,2,3]}}`)
		c.Secret = domain.EncryptedSecret{KeyID: "key-2026", Blob: blob(60, 7)}
		c.Hint = "ab12"
		c.CreatedAt = odd
		c.UpdatedAt = odd.Add(time.Minute)
	})
	require.NoError(t, e.s.Connections().Create(e.ctx, want))
	got, err := e.s.Connections().Get(e.ctx, want.ID)
	require.NoError(t, err)
	assert.Equal(t, want.ID, got.ID)
	assert.Equal(t, want.OwnerID, got.OwnerID)
	assert.Equal(t, want.Provider, got.Provider)
	assert.Equal(t, want.Name, got.Name)
	assert.JSONEq(t, string(want.Config), string(got.Config))
	assert.Equal(t, want.Secret.KeyID, got.Secret.KeyID)
	assert.Equal(t, want.Secret.Blob, got.Secret.Blob, "blob must round-trip byte for byte")
	assert.Equal(t, want.Hint, got.Hint)
	timeEq(t, want.CreatedAt, got.CreatedAt, "created_at")
	timeEq(t, want.UpdatedAt, got.UpdatedAt, "updated_at")
}

func connectionNoSecret(t *testing.T, e *env) {
	c := e.connection(func(c *domain.Connection) { c.Secret = domain.EncryptedSecret{}; c.Hint = "" })
	got, err := e.s.Connections().Get(e.ctx, c.ID)
	require.NoError(t, err)
	assert.Empty(t, got.Secret.KeyID)
	assert.Empty(t, got.Secret.Blob)
	_, err = e.s.Connections().Get(e.ctx, "does-not-exist")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func connectionDuplicate(t *testing.T, e *env) {
	a := e.connection()
	dup := newConnection(func(c *domain.Connection) { c.Name = a.Name; c.Provider = a.Provider })
	require.ErrorIs(t, e.s.Connections().Create(e.ctx, dup), store.ErrConflict)
	// Uniqueness is (owner, provider, name): the same name under another provider is allowed.
	other := newConnection(func(c *domain.Connection) {
		c.Name = a.Name
		c.Provider = "whatsapp"
		c.Secret = domain.EncryptedSecret{}
	})
	require.NoError(t, e.s.Connections().Create(e.ctx, other))
}

func connectionList(t *testing.T, e *env) {
	tg1 := e.connection()
	tg2 := e.connection()
	wa := e.connection(func(c *domain.Connection) { c.Provider = "whatsapp" })

	list := func(provider string) []string {
		cs, err := e.s.Connections().List(e.ctx, domain.DefaultOwnerID, provider)
		require.NoError(t, err)
		out := make([]string, len(cs))
		for i, c := range cs {
			out[i] = c.ID
		}
		return out
	}
	assert.ElementsMatch(t, []string{tg1.ID, tg2.ID}, list("telegram"))
	assert.ElementsMatch(t, []string{wa.ID}, list("whatsapp"))
	assert.ElementsMatch(t, []string{tg1.ID, tg2.ID, wa.ID}, list(""), "an empty provider lists every provider")
	assert.Empty(t, list("slack"))
}

func connectionUpdate(t *testing.T, e *env) {
	c := e.connection()
	upd := c
	upd.Name = "renamed-" + shortID()
	upd.Config = json.RawMessage(`{"changed":true}`)
	upd.Provider = "whatsapp"         // must be ignored
	upd.Secret = enc("other-key", 99) // must be ignored
	upd.Hint = "zzzz"                 // must be ignored
	upd.UpdatedAt = base.Add(time.Hour)
	require.NoError(t, e.s.Connections().Update(e.ctx, upd))

	got, err := e.s.Connections().Get(e.ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, upd.Name, got.Name)
	assert.JSONEq(t, `{"changed":true}`, string(got.Config))
	assert.Equal(t, c.Provider, got.Provider, "Update changes name and config only")
	assert.Equal(t, c.Secret, got.Secret, "Update changes name and config only")
	assert.Equal(t, c.Hint, got.Hint, "Update changes name and config only")

	ghost := newConnection()
	require.ErrorIs(t, e.s.Connections().Update(e.ctx, ghost), store.ErrNotFound)
}

func connectionSetSecret(t *testing.T, e *env) {
	c := e.connection()
	next := domain.EncryptedSecret{KeyID: "k2", Blob: blob(50, 3)}
	require.NoError(t, e.s.Connections().SetSecret(e.ctx, c.ID, next, "9999"))
	got, err := e.s.Connections().Get(e.ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, next, got.Secret)
	assert.Equal(t, "9999", got.Hint)
	require.ErrorIs(t, e.s.Connections().SetSecret(e.ctx, "does-not-exist", next, "x"), store.ErrNotFound)
}

func connectionDeleteBlocked(t *testing.T, e *env) {
	c := e.connection()
	ep := e.endpoint(func(ep *domain.Endpoint) { ep.ConnectionID = c.ID })
	require.ErrorIs(t, e.s.Connections().Delete(e.ctx, c.ID), store.ErrConflict)
	_, err := e.s.Connections().Get(e.ctx, c.ID)
	require.NoError(t, err, "a blocked delete must leave the connection in place")

	require.NoError(t, e.s.Endpoints().Delete(e.ctx, ep.ID))
	require.NoError(t, e.s.Connections().Delete(e.ctx, c.ID))
	_, err = e.s.Connections().Get(e.ctx, c.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func rulePositions(t *testing.T, e *env) {
	ep := e.endpoint()
	var created []domain.Rule
	for range 3 {
		r := newRule(ep.ID)
		require.NoError(t, e.s.Rules().Create(e.ctx, r))
		created = append(created, r)
	}
	list, err := e.s.Rules().List(e.ctx, ep.ID)
	require.NoError(t, err)
	require.Len(t, list, 3)
	for i, r := range list {
		assert.Equal(t, created[i].ID, r.ID, "List is ordered by position, creation order here")
		assert.Equal(t, i, r.Position, "Position < 0 is assigned max+1, starting at 0")
	}

	explicit := newRule(ep.ID, func(r *domain.Rule) { r.Position = 10 })
	require.NoError(t, e.s.Rules().Create(e.ctx, explicit))
	after := newRule(ep.ID)
	require.NoError(t, e.s.Rules().Create(e.ctx, after))
	got, err := e.s.Rules().Get(e.ctx, explicit.ID)
	require.NoError(t, err)
	assert.Equal(t, 10, got.Position, "an explicit position is kept")
	got, err = e.s.Rules().Get(e.ctx, after.ID)
	require.NoError(t, err)
	assert.Equal(t, 11, got.Position, "next assigned position is max+1")
}

func ruleRoundTrip(t *testing.T, e *env) {
	ep := e.endpoint()
	want := newRule(ep.ID, func(r *domain.Rule) {
		r.Name = "Ünï 😀 " + shortID()
		r.Enabled = false
		r.Match = domain.Match{
			Sources: []domain.SourceKind{domain.SourceGrafana, domain.SourceAlertmanager},
			Status:  domain.StatusResolved,
			Conditions: []domain.Condition{
				{Field: "label.severity", Op: domain.OpIn, Values: []string{"critical", "warning"}},
				{Field: "label.alertname", Op: domain.OpRe, Value: `^(Disk|Mem)\w+"quoted"$`},
				{Field: "annotation.summary", Op: domain.OpExists},
			},
		}
		r.Action = domain.ActionMute
		r.Template = "tmpl {{ .Status }}"
		r.DestinationOverride = json.RawMessage(`{"chat_id":"-5","message_thread_id":"3"}`)
		r.Continue = true
		r.MuteUntil = odd
		r.CreatedAt = odd
		r.UpdatedAt = odd.Add(time.Second)
	})
	require.NoError(t, e.s.Rules().Create(e.ctx, want))
	got, err := e.s.Rules().Get(e.ctx, want.ID)
	require.NoError(t, err)
	assert.Equal(t, want.ID, got.ID)
	assert.Equal(t, want.EndpointID, got.EndpointID)
	assert.Equal(t, 0, got.Position)
	assert.Equal(t, want.Name, got.Name)
	assert.Equal(t, want.Enabled, got.Enabled)
	assert.Equal(t, want.Match, got.Match)
	assert.Equal(t, want.Action, got.Action)
	assert.Equal(t, want.Template, got.Template)
	assert.JSONEq(t, string(want.DestinationOverride), string(got.DestinationOverride))
	assert.Equal(t, want.Continue, got.Continue)
	timeEq(t, want.MuteUntil, got.MuteUntil, "mute_until")
	timeEq(t, want.CreatedAt, got.CreatedAt, "created_at")
	timeEq(t, want.UpdatedAt, got.UpdatedAt, "updated_at")

	// A zero MuteUntil means "until changed" and must stay zero.
	forever := newRule(ep.ID, func(r *domain.Rule) { r.Action = domain.ActionMute })
	require.NoError(t, e.s.Rules().Create(e.ctx, forever))
	got, err = e.s.Rules().Get(e.ctx, forever.ID)
	require.NoError(t, err)
	assert.True(t, got.MuteUntil.IsZero())

	_, err = e.s.Rules().Get(e.ctx, "does-not-exist")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func ruleUpdateDelete(t *testing.T, e *env) {
	ep := e.endpoint()
	r := newRule(ep.ID)
	require.NoError(t, e.s.Rules().Create(e.ctx, r))
	got, err := e.s.Rules().Get(e.ctx, r.ID)
	require.NoError(t, err)

	got.Name = "renamed"
	got.Enabled = false
	got.Action = domain.ActionMute
	got.Match = domain.Match{Conditions: []domain.Condition{{Field: "receiver", Op: domain.OpEq, Value: "ops"}}}
	got.Template = "t2"
	got.DestinationOverride = json.RawMessage(`{"chat_id":"-9"}`)
	got.Continue = true
	got.MuteUntil = base.Add(time.Hour)
	got.UpdatedAt = base.Add(time.Minute)
	require.NoError(t, e.s.Rules().Update(e.ctx, got))

	after, err := e.s.Rules().Get(e.ctx, r.ID)
	require.NoError(t, err)
	assert.Equal(t, "renamed", after.Name)
	assert.False(t, after.Enabled)
	assert.Equal(t, domain.ActionMute, after.Action)
	assert.Equal(t, got.Match, after.Match)
	assert.Equal(t, "t2", after.Template)
	assert.JSONEq(t, `{"chat_id":"-9"}`, string(after.DestinationOverride))
	assert.True(t, after.Continue)
	timeEq(t, got.MuteUntil, after.MuteUntil, "mute_until")
	timeEq(t, got.UpdatedAt, after.UpdatedAt, "updated_at")
	assert.Equal(t, got.Position, after.Position)

	require.NoError(t, e.s.Rules().Delete(e.ctx, r.ID))
	_, err = e.s.Rules().Get(e.ctx, r.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	list, err := e.s.Rules().List(e.ctx, ep.ID)
	require.NoError(t, err)
	assert.Empty(t, list)
}

func ruleReorder(t *testing.T, e *env) {
	ep := e.endpoint()
	other := e.endpoint()
	var rules []domain.Rule
	for range 4 {
		r := newRule(ep.ID)
		require.NoError(t, e.s.Rules().Create(e.ctx, r))
		rules = append(rules, r)
	}
	foreign := newRule(other.ID)
	require.NoError(t, e.s.Rules().Create(e.ctx, foreign))

	order := func() []string {
		list, err := e.s.Rules().List(e.ctx, ep.ID)
		require.NoError(t, err)
		out := make([]string, len(list))
		for i, r := range list {
			assert.Equal(t, i, r.Position, "positions are rewritten to 0..n-1")
			out[i] = r.ID
		}
		return out
	}
	original := []string{rules[0].ID, rules[1].ID, rules[2].ID, rules[3].ID}
	require.Equal(t, original, order())

	want := []string{rules[3].ID, rules[0].ID, rules[2].ID, rules[1].ID}
	require.NoError(t, e.s.Rules().Reorder(e.ctx, ep.ID, want))
	assert.Equal(t, want, order())

	bad := map[string][]string{
		"missing id":     {rules[0].ID, rules[1].ID, rules[2].ID},
		"unknown id":     {rules[0].ID, rules[1].ID, rules[2].ID, "nope"},
		"duplicate id":   {rules[0].ID, rules[0].ID, rules[1].ID, rules[2].ID},
		"foreign rule":   {rules[0].ID, rules[1].ID, rules[2].ID, foreign.ID},
		"extra foreign":  {rules[0].ID, rules[1].ID, rules[2].ID, rules[3].ID, foreign.ID},
		"empty id slice": {},
	}
	for name, ordered := range bad {
		t.Run(name, func(t *testing.T) {
			require.Error(t, e.s.Rules().Reorder(e.ctx, ep.ID, ordered))
			assert.Equal(t, want, order(), "a rejected Reorder must change nothing")
			f, err := e.s.Rules().Get(e.ctx, foreign.ID)
			require.NoError(t, err)
			assert.Equal(t, 0, f.Position)
		})
	}
}

func ruleListScoped(t *testing.T, e *env) {
	a, b := e.endpoint(), e.endpoint()
	ra, rb := newRule(a.ID), newRule(b.ID)
	require.NoError(t, e.s.Rules().Create(e.ctx, ra))
	require.NoError(t, e.s.Rules().Create(e.ctx, rb))
	la, err := e.s.Rules().List(e.ctx, a.ID)
	require.NoError(t, err)
	require.Len(t, la, 1)
	assert.Equal(t, ra.ID, la[0].ID)
	assert.Equal(t, 0, la[0].Position)
	lb, err := e.s.Rules().List(e.ctx, b.ID)
	require.NoError(t, err)
	require.Len(t, lb, 1)
	assert.Equal(t, 0, lb[0].Position, "positions are per endpoint")
}

func settingsCRUD(t *testing.T, e *env) {
	_, err := e.s.Settings().Get(e.ctx, "missing")
	require.ErrorIs(t, err, store.ErrNotFound)

	require.NoError(t, e.s.Settings().Set(e.ctx, "ui", json.RawMessage(`{"theme":"dark","list":[1,2,3],"u":"日本語 😀"}`)))
	got, err := e.s.Settings().Get(e.ctx, "ui")
	require.NoError(t, err)
	assert.JSONEq(t, `{"theme":"dark","list":[1,2,3],"u":"日本語 😀"}`, string(got))

	require.NoError(t, e.s.Settings().Set(e.ctx, "ui", json.RawMessage(`"scalar"`)))
	got, err = e.s.Settings().Get(e.ctx, "ui")
	require.NoError(t, err)
	assert.JSONEq(t, `"scalar"`, string(got), "Set overwrites")

	require.Error(t, e.s.Settings().Set(e.ctx, "bad", json.RawMessage(`{not json`)), "invalid JSON is rejected")
	_, err = e.s.Settings().Get(e.ctx, "bad")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func usersEnsureDefault(t *testing.T, e *env) {
	u, err := e.s.Users().EnsureDefault(e.ctx, "operator")
	require.NoError(t, err)
	assert.Equal(t, domain.DefaultOwnerID, u.ID)
	assert.Equal(t, "operator", u.Username)
	assert.False(t, u.CreatedAt.IsZero())

	again, err := e.s.Users().EnsureDefault(e.ctx, "operator")
	require.NoError(t, err)
	assert.Equal(t, u, again, "EnsureDefault is idempotent")

	renamed, err := e.s.Users().EnsureDefault(e.ctx, "someone-else")
	require.NoError(t, err)
	assert.Equal(t, domain.DefaultOwnerID, renamed.ID)
	assert.Equal(t, "someone-else", renamed.Username)
	timeEq(t, u.CreatedAt, renamed.CreatedAt, "created_at is stable")
}

func sessionLifecycle(t *testing.T, e *env) {
	_, err := e.s.Users().EnsureDefault(e.ctx, "admin")
	require.NoError(t, err)
	mk := func(hash string, expires time.Time) domain.AdminSession {
		return domain.AdminSession{
			IDHash: hash, UserID: domain.DefaultOwnerID, CSRFToken: "csrf-" + hash,
			CreatedAt: odd, LastSeenAt: odd, ExpiresAt: expires, RemoteIP: "198.51.100.9", UserAgent: "Mozilla/5.0 ü",
		}
	}
	s1 := mk("hash-1", base.Add(time.Hour))
	require.NoError(t, e.s.AdminSessions().Create(e.ctx, s1))
	got, err := e.s.AdminSessions().Get(e.ctx, "hash-1", base)
	require.NoError(t, err)
	assert.Equal(t, s1.IDHash, got.IDHash)
	assert.Equal(t, s1.UserID, got.UserID)
	assert.Equal(t, s1.CSRFToken, got.CSRFToken)
	assert.Equal(t, s1.RemoteIP, got.RemoteIP)
	assert.Equal(t, s1.UserAgent, got.UserAgent)
	timeEq(t, s1.CreatedAt, got.CreatedAt, "created_at")
	timeEq(t, s1.LastSeenAt, got.LastSeenAt, "last_seen_at")
	timeEq(t, s1.ExpiresAt, got.ExpiresAt, "expires_at")

	_, err = e.s.AdminSessions().Get(e.ctx, "hash-1", base.Add(2*time.Hour))
	require.ErrorIs(t, err, store.ErrNotFound, "an expired session is not found")
	_, err = e.s.AdminSessions().Get(e.ctx, "unknown", base)
	require.ErrorIs(t, err, store.ErrNotFound)

	require.NoError(t, e.s.AdminSessions().Touch(e.ctx, "hash-1", base.Add(10*time.Minute), base.Add(3*time.Hour)))
	got, err = e.s.AdminSessions().Get(e.ctx, "hash-1", base.Add(2*time.Hour))
	require.NoError(t, err, "Touch extends the expiry")
	timeEq(t, base.Add(10*time.Minute), got.LastSeenAt, "last_seen_at")
	timeEq(t, base.Add(3*time.Hour), got.ExpiresAt, "expires_at")

	require.NoError(t, e.s.AdminSessions().Create(e.ctx, mk("hash-2", base.Add(time.Hour))))
	require.NoError(t, e.s.AdminSessions().Create(e.ctx, mk("hash-3", base.Add(time.Hour))))
	require.NoError(t, e.s.AdminSessions().Delete(e.ctx, "hash-2"))
	_, err = e.s.AdminSessions().Get(e.ctx, "hash-2", base)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = e.s.AdminSessions().Get(e.ctx, "hash-3", base)
	require.NoError(t, err)

	require.NoError(t, e.s.AdminSessions().DeleteForUser(e.ctx, domain.DefaultOwnerID))
	for _, h := range []string{"hash-1", "hash-3"} {
		_, err = e.s.AdminSessions().Get(e.ctx, h, base)
		require.ErrorIs(t, err, store.ErrNotFound, h)
	}
}

func whatsappState(t *testing.T, e *env) {
	zero, err := e.s.WhatsApp().Get(e.ctx)
	require.NoError(t, err, "a missing row is a zero-state session, never ErrNotFound")
	assert.NotEqual(t, domain.WAConnected, zero.State)
	assert.True(t, zero.PairedAt.IsZero())

	want := domain.WhatsAppSession{
		ID: "default", OwnerID: domain.DefaultOwnerID, State: domain.WAConnected,
		JID: "15551234567@s.whatsapp.net", Phone: "+15551234567", PushName: "Ops ü", Platform: "android",
		Reason: "r", LastError: "e", PairedAt: odd, LastConnectedAt: odd.Add(time.Minute),
		LastDisconnectedAt: odd.Add(2 * time.Minute), LoggedOutAt: time.Time{}, UpdatedAt: odd.Add(time.Hour),
	}
	require.NoError(t, e.s.WhatsApp().Save(e.ctx, want))
	got, err := e.s.WhatsApp().Get(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, want.State, got.State)
	assert.Equal(t, want.JID, got.JID)
	assert.Equal(t, want.Phone, got.Phone)
	assert.Equal(t, want.PushName, got.PushName)
	assert.Equal(t, want.Platform, got.Platform)
	assert.Equal(t, want.Reason, got.Reason)
	assert.Equal(t, want.LastError, got.LastError)
	timeEq(t, want.PairedAt, got.PairedAt, "paired_at")
	timeEq(t, want.LastConnectedAt, got.LastConnectedAt, "last_connected_at")
	timeEq(t, want.LastDisconnectedAt, got.LastDisconnectedAt, "last_disconnected_at")
	timeEq(t, want.LoggedOutAt, got.LoggedOutAt, "logged_out_at")
	timeEq(t, want.UpdatedAt, got.UpdatedAt, "updated_at")

	want.State = domain.WALoggedOut
	want.LoggedOutAt = base.Add(time.Hour)
	want.UpdatedAt = base.Add(2 * time.Hour)
	require.NoError(t, e.s.WhatsApp().Save(e.ctx, want))
	got, err = e.s.WhatsApp().Get(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, domain.WALoggedOut, got.State, "Save upserts the single row")
	timeEq(t, want.LoggedOutAt, got.LoggedOutAt, "logged_out_at")
}

func foreignKeys(t *testing.T, e *env) {
	t.Run("endpoint with unknown connection", func(t *testing.T) {
		ep := newEndpoint(func(ep *domain.Endpoint) { ep.ConnectionID = "no-such-connection" })
		require.Error(t, e.s.Endpoints().Create(e.ctx, ep))
	})
	t.Run("rule with unknown endpoint", func(t *testing.T) {
		require.Error(t, e.s.Rules().Create(e.ctx, newRule("no-such-endpoint")))
	})
	t.Run("session with unknown user", func(t *testing.T) {
		s := domain.AdminSession{IDHash: "fk-hash", UserID: "no-such-user", CSRFToken: "c", CreatedAt: base, LastSeenAt: base, ExpiresAt: base.Add(time.Hour)}
		require.Error(t, e.s.AdminSessions().Create(e.ctx, s))
	})
	t.Run("delivery with unknown endpoint", func(t *testing.T) {
		b := batch("no-such-endpoint", base, newDelivery("no-such-endpoint", base))
		_, err := e.s.Outbox().Enqueue(e.ctx, b)
		require.Error(t, err)
	})
	t.Run("request with unknown endpoint", func(t *testing.T) {
		require.Error(t, e.s.Requests().Insert(e.ctx, newRequest("no-such-endpoint", base)))
	})
	t.Run("endpoint secret with unknown endpoint", func(t *testing.T) {
		sec := domain.EndpointSecret{ID: domain.NewID(), EndpointID: "no-such-endpoint", Label: "primary", Enc: enc("k1", 1), CreatedAt: base}
		require.Error(t, e.s.Secrets().Rotate(e.ctx, sec, base.Add(time.Hour)))
	})
}

func endpointCascade(t *testing.T, e *env) {
	ep := e.endpoint()
	keep := e.endpoint()

	r := newRule(ep.ID)
	require.NoError(t, e.s.Rules().Create(e.ctx, r))
	sec := domain.EndpointSecret{ID: domain.NewID(), EndpointID: ep.ID, Label: "primary", Enc: enc("k1", 1), Hint: "1234", CreatedAt: base}
	require.NoError(t, e.s.Secrets().Rotate(e.ctx, sec, base.Add(time.Hour)))

	d := newDelivery(ep.ID, base)
	b := batch(ep.ID, base, d)
	b.Items[0].RepeatMarks = []store.RepeatMark{{EndpointID: ep.ID, StateHash: "h1", ExpiresAt: base.Add(time.Hour)}}
	_, err := e.s.Outbox().Enqueue(e.ctx, b)
	require.NoError(t, err)
	got := e.claim("w1", base, time.Minute, 5)
	require.Len(t, got, 1)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w1", Kind: store.SettleDelivered, Now: base,
		Attempt: domain.Attempt{AttemptNo: 1, StartedAt: base, Outcome: domain.AttemptOK},
	}))
	standalone := newRequest(ep.ID, base)
	require.NoError(t, e.s.Requests().Insert(e.ctx, standalone))

	// A second endpoint with its own rows must survive.
	kd := newDelivery(keep.ID, base)
	_, _ = e.enqueueAt(base, keep.ID, kd)
	require.NoError(t, e.s.Rules().Create(e.ctx, newRule(keep.ID)))

	require.Positive(t, e.rawCount("delivery_attempts"))
	require.NoError(t, e.s.Endpoints().Delete(e.ctx, ep.ID))

	_, err = e.s.Endpoints().Get(e.ctx, ep.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	rules, err := e.s.Rules().List(e.ctx, ep.ID)
	require.NoError(t, err)
	assert.Empty(t, rules, "rules cascade")
	active, err := e.s.Secrets().Active(e.ctx, ep.ID, base)
	require.NoError(t, err)
	assert.Empty(t, active, "secrets cascade")
	_, err = e.s.Requests().Get(e.ctx, b.Request.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "requests cascade")
	_, err = e.s.Requests().Get(e.ctx, standalone.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, _, err = e.s.Outbox().Get(e.ctx, d.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "deliveries cascade")
	assert.Zero(t, e.rawCount("delivery_attempts"), "attempts cascade")
	assert.Equal(t, int64(0), e.rawCount("repeat_state"), "repeat state cascades")

	_, _, err = e.s.Outbox().Get(e.ctx, kd.ID)
	require.NoError(t, err, "other endpoints are untouched")
	kr, err := e.s.Rules().List(e.ctx, keep.ID)
	require.NoError(t, err)
	assert.Len(t, kr, 1)
}
