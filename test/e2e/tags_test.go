package e2e

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/testutil"
)

// Webhook tags end to end, for BOTH sources. The senders POST application/json
// exactly like Grafana's webhook contact point and Alertmanager's
// webhook_configs do; the tags come from the URL args, from the
// X-Alert-Relay-Tag-<Name> header and from the endpoint's default tags. The
// scenario drives the full application (admin API, ingest, pipeline, store,
// queue, fake Telegram) and asserts the rendered text of a custom template with
// {{ .Tags.env }}, routing on tag.env, dedupe separation, the request-log row,
// the admin API exposure and escaping.

const (
	tagTemplate    = `env={{ .Tags.env }} team={{ .Tags.team }} region={{ .Tags.region }} :: {{ .Title }}`
	stagingChatID  = "-1009999999999"
	leakCanaryArg  = "E2E-LEAK-CANARY-VALUE"
	leakCanaryHint = "api_key=" + leakCanaryArg
)

// tagSources are the real fixtures, one per supported sender.
var tagSources = []struct{ name, fixture string }{
	{"grafana", "grafana/firing"},
	{"alertmanager", "alertmanager/v4_firing"},
}

func tagsPost(t *testing.T, e *Env, path, secret, fixture string, headers map[string]string) testutil.Response {
	t.Helper()
	h := testutil.FixtureHeader(t, fixture) // application/json + the sender's User-Agent
	for k, v := range headers {
		h.Set(k, v)
	}
	return e.Send(Webhook{Path: path, Secret: secret, Header: h, Body: testutil.Fixture(t, fixture)})
}

// tagsEndpoint creates the endpoint through the admin API with a custom
// template, default tags and a tag-routed rule.
func tagsEndpoint(t *testing.T, a *adminClient) (path, secret, id string) {
	t.Helper()
	conn := a.must(http.StatusCreated, http.MethodPost, "/api/v1/connections",
		map[string]any{"provider": "telegram", "name": "tags-bot", "secret": BotToken})
	out := a.must(http.StatusCreated, http.MethodPost, "/api/v1/endpoints", map[string]any{
		"name": "tags", "source": "auto", "service": "telegram", "connection_id": conn["id"],
		"destination": map[string]any{"chat_id": ChatID, "parse_mode": "HTML"},
		"auth":        map[string]any{"mode": "bearer"},
		"template":    tagTemplate,
		"tags":        map[string]any{"Region": "eu"}, // names are lower-cased
	})
	ep, _ := out["endpoint"].(map[string]any)
	id, _ = ep["id"].(string)
	secret, _ = out["secret"].(string)
	require.NotEmpty(t, id)
	assert.Equal(t, map[string]any{"region": "eu"}, ep["tags"], "the endpoint resource carries its default tags")

	a.must(http.StatusCreated, http.MethodPost, "/api/v1/endpoints/"+id+"/rules", map[string]any{
		"name": "staging chat", "action": "deliver",
		"match":                map[string]any{"conditions": []map[string]any{{"field": "tag.env", "op": "eq", "value": "staging"}}},
		"destination_override": map[string]any{"chat_id": stagingChatID},
	})
	return "/webhook/telegram/" + id, secret, id
}

func sliceTagsEndToEnd(t *testing.T, fixture string, tunes ...Tune) {
	t.Helper()
	e := NewEnv(t, append([]Tune{plainCookies}, tunes...)...)
	e.Start()
	a := e.adminLogin()
	path, secret, id := tagsEndpoint(t, a)

	// 1. Tags as URL args; the endpoint default (region) fills the rest.
	first := tagsPost(t, e, path+"?env=prod&team=db&"+leakCanaryHint, secret, fixture, nil)
	require.Equal(t, http.StatusAccepted, first.Status, first.String())
	waitTelegram(t, e, 1)
	s0 := e.TG.Sends()[0]
	assert.Equal(t, ChatID, s0.ChatID, "env=prod does not match the staging rule")
	assert.True(t, strings.HasPrefix(s0.Text, "env=prod team=db region=eu :: "), s0.Text)

	// 2. The identical request is a retry: same tags, same identity.
	dup := tagsPost(t, e, path+"?team=db&env=prod", secret, fixture, nil)
	require.Equal(t, http.StatusOK, dup.Status, dup.String())
	assert.Equal(t, "duplicate", decode(t, dup).Status)

	// 3. The same alert with another tag (here as a header, which beats a query
	// arg) is its own delivery and is routed by tag.env to the staging chat.
	staging := tagsPost(t, e, path+"?env=ignored", secret, fixture, map[string]string{"X-Alert-Relay-Tag-Env": "staging"})
	require.Equal(t, http.StatusAccepted, staging.Status, staging.String())
	waitTelegram(t, e, 2)
	s1 := e.TG.Sends()[1]
	assert.Equal(t, stagingChatID, s1.ChatID, "rule tag.env=staging routed the request")
	assert.True(t, strings.HasPrefix(s1.Text, "env=staging team= region=eu :: "), s1.Text)

	// 4. Tags are untrusted: HTML in a tag value is escaped.
	evil := tagsPost(t, e, path+"?env=%3Cb%3Ex%3C%2Fb%3E%20%26%20%22q%22", secret, fixture, nil)
	require.Equal(t, http.StatusAccepted, evil.Status, evil.String())
	waitTelegram(t, e, 3)
	s2 := e.TG.Sends()[2]
	assert.Contains(t, s2.Text, "env=&lt;b&gt;x&lt;/b&gt; &amp; &quot;q&quot; ")
	assert.NotContains(t, s2.Text, "<b>x")

	// 5. Bad tags never refuse an alert; reserved names are dropped.
	bad := tagsPost(t, e, path+"?token=abc&password=x&1bad=y&env=ok", secret, fixture, nil)
	require.Equal(t, http.StatusAccepted, bad.Status, bad.String())
	waitTelegram(t, e, 4)
	assert.True(t, strings.HasPrefix(e.TG.Sends()[3].Text, "env=ok team= region=eu :: "), e.TG.Sends()[3].Text)

	// 6. The request-log rows and the admin API carry the effective tags.
	reqRes, err := e.Store().Requests().List(t.Context(), store.RequestFilter{EndpointID: id}, store.Page{Limit: 200})
	require.NoError(t, err)
	reqs := reqRes.Items
	byID := map[string]map[string]string{}
	for _, r := range reqs {
		byID[r.ID] = r.Tags
	}
	assert.Equal(t, map[string]string{"env": "prod", "team": "db", "region": "eu"}, byID[decode(t, first).RequestID], "the reserved api_key arg was dropped")
	assert.Equal(t, map[string]string{"env": "prod", "team": "db", "region": "eu"}, byID[decode(t, dup).RequestID], "the duplicate row has them too")
	assert.Equal(t, map[string]string{"env": "staging", "region": "eu"}, byID[decode(t, staging).RequestID], "header beat the query arg")

	rq := a.must(http.StatusOK, http.MethodGet, "/api/v1/requests/"+decode(t, staging).RequestID, nil)
	assert.Equal(t, map[string]any{"env": "staging", "region": "eu"}, rq["tags"])

	Eventually(t, func() bool { return len(deliveriesOf(t, e.Store(), id)) >= 4 }, "deliveries were stored")
	var stagingDelivery string
	for _, d := range deliveriesOf(t, e.Store(), id) {
		if d.RequestID == decode(t, staging).RequestID {
			stagingDelivery = d.ID
		}
	}
	require.NotEmpty(t, stagingDelivery)
	dv := a.must(http.StatusOK, http.MethodGet, "/api/v1/deliveries/"+stagingDelivery, nil)
	assert.Equal(t, map[string]any{"env": "staging", "region": "eu"}, dv["tags"])
	assert.Equal(t, "staging chat", dv["rule_name"])

	// 7. Endpoint tags through the admin API: validation paths, replace, clear.
	code, errBody := a.call(http.MethodPatch, "/api/v1/endpoints/"+id, map[string]any{"tags": map[string]any{"token": "x", "1bad": "y"}})
	assert.Equal(t, http.StatusUnprocessableEntity, code, errBody)
	assert.Contains(t, marshal(t, errBody), "tags.token")
	assert.Contains(t, marshal(t, errBody), "tags.1bad")
	patched := a.must(http.StatusOK, http.MethodPatch, "/api/v1/endpoints/"+id, map[string]any{"tags": map[string]any{"team": "ops"}})
	assert.Equal(t, map[string]any{"team": "ops"}, patched["tags"], "PATCH replaces the default set")
	got := a.must(http.StatusOK, http.MethodGet, "/api/v1/endpoints/"+id, nil)
	assert.Equal(t, map[string]any{"team": "ops"}, got["tags"])
	cleared := a.must(http.StatusOK, http.MethodPatch, "/api/v1/endpoints/"+id, map[string]any{"tags": map[string]any{}})
	assert.Equal(t, map[string]any{}, cleared["tags"])

	// 8. Secret-looking query args and tag values never reach the logs.
	logs := e.Logs.String()
	assert.NotContains(t, logs, leakCanaryArg)
	assert.NotContains(t, logs, "password=x")
	assert.NotContains(t, logs, secret)
}

func TestTags_EndToEnd(t *testing.T) {
	t.Parallel()
	for _, src := range tagSources {
		t.Run(src.name, func(t *testing.T) {
			t.Parallel()
			sliceTagsEndToEnd(t, src.fixture)
		})
	}
}
