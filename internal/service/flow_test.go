package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

func TestPreview_SampleRendersWithoutSideEffects(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	res, err := e.svc.Preview(t.Context(), PreviewRequest{
		Service: "telegram", Destination: raw(`{"parse_mode":"HTML"}`), Sample: "alertmanager/v4_firing",
	})
	require.NoError(t, err)
	assert.Equal(t, "alertmanager", res.Detected.Source)
	assert.Equal(t, "provider_default", res.TemplateOrigin)
	require.Len(t, res.Messages, 1)
	m := res.Messages[0]
	assert.Equal(t, "default", m.RuleName)
	assert.Equal(t, "deliver", m.Action)
	assert.Equal(t, "telegram_html", m.Dialect)
	assert.NotEmpty(t, m.Text)
	assert.Positive(t, m.VisibleLen)
	assert.Equal(t, 4096, m.MaxLen)
	assert.False(t, m.Fallback)

	// Nothing was written.
	page, err := e.st.Outbox().List(t.Context(), store.DeliveryFilter{}, store.Page{})
	require.NoError(t, err)
	assert.Empty(t, page.Items)
	reqs, err := e.st.Requests().List(t.Context(), store.RequestFilter{}, store.Page{})
	require.NoError(t, err)
	assert.Empty(t, reqs.Items)
}

func TestPreview_DialectFollowsDestination(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	res, err := e.svc.Preview(t.Context(), PreviewRequest{
		Service: "telegram", Destination: raw(`{"parse_mode":"MarkdownV2"}`), Sample: "grafana/firing",
		Template: new("*{{ .Status }}*"),
	})
	require.NoError(t, err)
	assert.Equal(t, "telegram_markdownv2", res.Messages[0].Dialect)
	assert.Equal(t, "request", res.TemplateOrigin)
}

func TestPreview_InputErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name  string
		req   PreviewRequest
		code  Code
		field string
	}{
		{"no input", PreviewRequest{Service: "telegram"}, CodeValidation, "payload"},
		{"two inputs", PreviewRequest{Service: "telegram", Sample: "grafana/firing", Payload: raw(`{}`)}, CodeValidation, "payload"},
		{"unknown sample", PreviewRequest{Service: "telegram", Sample: "x/y"}, CodeValidation, "sample"},
		{"payload not object", PreviewRequest{Service: "telegram", Payload: raw(`[1]`)}, CodeValidation, "payload"},
		{"no service", PreviewRequest{Sample: "grafana/firing"}, CodeValidation, "service"},
		{"unknown service", PreviewRequest{Service: "sms", Sample: "grafana/firing"}, CodeValidation, "service"},
		{"unknown source", PreviewRequest{Service: "telegram", Sample: "grafana/firing", Source: "nagios"}, CodeValidation, "source"},
		{"empty template", PreviewRequest{Service: "telegram", Sample: "grafana/firing", Template: new("")}, CodeValidation, "template"},
		{"bad destination", PreviewRequest{Service: "telegram", Sample: "grafana/firing", Destination: raw(`{"parse_mode":"Markdown"}`)}, CodeValidation, "destination.parse_mode"},
		{"use rules without endpoint", PreviewRequest{Service: "telegram", Sample: "grafana/firing", UseRules: true}, CodeValidation, "use_rules"},
		{"unknown endpoint", PreviewRequest{EndpointID: "nope", Sample: "grafana/firing"}, CodeValidation, "endpoint_id"},
		{"unknown request id", PreviewRequest{Service: "telegram", RequestID: "nope"}, CodeValidation, "request_id"},
		{"template parse error", PreviewRequest{Service: "telegram", Sample: "grafana/firing", Template: new("a\n{{ .X ")}, CodeTemplate, "template"},
		{"unrecognized payload", PreviewRequest{Service: "telegram", Payload: raw(`{"hello":"world"}`)}, CodeUnrecognized, "payload"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.svc.Preview(t.Context(), tc.req)
			se := requireCode(t, err, tc.code)
			assert.Contains(t, se.Fields, tc.field, se.Error())
		})
	}
}

func TestPreview_TemplateErrorLine(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, err := e.svc.Preview(t.Context(), PreviewRequest{Service: "telegram", Sample: "grafana/firing", Template: new("one\ntwo\n{{ .Foo ")})
	se := requireCode(t, err, CodeTemplate)
	assert.True(t, strings.HasPrefix(se.Fields["template"], "line 3:"), se.Fields["template"])
}

func TestPreview_UseRulesRunsRouterAndMute(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "pv")
	ep2, err := e.svc.PatchEndpoint(t.Context(), ep.ID, EndpointPatch{Template: new("ENDPOINT {{ .Status }}")}, baseURL)
	require.NoError(t, err)
	_, err = e.svc.CreateRule(t.Context(), ep.ID, RuleInput{
		Name: "crit", Action: "deliver", Template: "RULE {{ .Status }}", Continue: true,
		Match: domain.Match{Conditions: []domain.Condition{{Field: "label.severity", Op: "exists"}}},
	})
	require.NoError(t, err)
	_, err = e.svc.CreateRule(t.Context(), ep.ID, RuleInput{Name: "quiet", Action: "mute"})
	require.NoError(t, err)

	res, err := e.svc.Preview(t.Context(), PreviewRequest{EndpointID: ep2.ID, Sample: "alertmanager/v4_firing", UseRules: true})
	require.NoError(t, err)
	require.NotEmpty(t, res.Messages)
	var sawMute bool
	for _, m := range res.Messages {
		if m.Action == "mute" {
			sawMute = true
			assert.Empty(t, m.Text)
		}
	}
	assert.True(t, sawMute, "the mute rule is reported, not rendered")

	// Without rules the endpoint template applies and is reported as such.
	res, err = e.svc.Preview(t.Context(), PreviewRequest{EndpointID: ep2.ID, Sample: "alertmanager/v4_firing"})
	require.NoError(t, err)
	assert.Equal(t, "endpoint", res.TemplateOrigin)
	assert.Contains(t, res.Messages[0].Text, "ENDPOINT")
}

func TestValidateTemplate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	res, err := e.svc.ValidateTemplate(t.Context(), "{{ .Status }}")
	require.NoError(t, err)
	assert.True(t, res.OK)
	assert.NotEmpty(t, res.Warnings, "no_more_ref is reported as a warning")

	_, err = e.svc.ValidateTemplate(t.Context(), "{{ .Nope }}")
	requireCode(t, err, CodeTemplate)
	_, err = e.svc.ValidateTemplate(t.Context(), "")
	requireCode(t, err, CodeValidation)
}

func TestSetupGuide(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, secret := e.newEndpoint(t, "setup")

	both, err := e.svc.SetupGuide(t.Context(), ep.ID, baseURL, "")
	require.NoError(t, err)
	assert.Equal(t, baseURL+"/webhook/telegram/"+ep.ID, both.URL)
	assert.Equal(t, "POST", both.Method)
	assert.Equal(t, "<SECRET>", both.SecretPlaceholder)
	require.Len(t, both.Guides, 2, "auto shows every source")
	assert.Equal(t, "alertmanager", both.Guides[0].Source)
	assert.Equal(t, "grafana", both.Guides[1].Source)
	out, _ := json.Marshal(both)
	assert.Contains(t, both.Guides[0].Snippets[0].Content, "<SECRET>")
	assert.Contains(t, both.Guides[1].Snippets[0].Content, "<SECRET>")
	assert.NotContains(t, string(out), secret, "guides never embed a real secret")
	assert.Contains(t, string(out), ep.ID)

	one, err := e.svc.SetupGuide(t.Context(), ep.ID, baseURL, "grafana")
	require.NoError(t, err)
	require.Len(t, one.Guides, 1)

	_, err = e.svc.SetupGuide(t.Context(), ep.ID, baseURL, "nagios")
	requireCode(t, err, CodeValidation)
	_, err = e.svc.SetupGuide(t.Context(), "missing", baseURL, "")
	requireCode(t, err, CodeNotFound)

	gr := e.validCreate("graf")
	gr.Source = "grafana"
	gv, _, err := e.svc.CreateEndpoint(t.Context(), gr, baseURL)
	require.NoError(t, err)
	g, err := e.svc.SetupGuide(t.Context(), gv.ID, baseURL, "")
	require.NoError(t, err)
	require.Len(t, g.Guides, 1, "an explicit source shows only its guide")
}

func TestTestSend_DeliversThroughPipelineAndShowsInLog(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "ts")

	res, err := e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{})
	require.NoError(t, err)
	require.Len(t, res.DeliveryIDs, 1)
	assert.NotEmpty(t, res.RequestID)

	d, err := e.svc.GetDelivery(t.Context(), res.DeliveryIDs[0])
	require.NoError(t, err)
	assert.True(t, d.IsTest)
	assert.Equal(t, "pending", d.Status)
	assert.Equal(t, "telegram", d.Provider)
	assert.Equal(t, res.RequestID, d.RequestID)
	assert.NotEmpty(t, d.Message)
	assert.JSONEq(t, `{"chat_id":"-1001234567890","parse_mode":"HTML"}`, string(d.Destination))

	// A second test send is not deduplicated.
	res2, err := e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{Sample: "alertmanager/v4_firing"})
	require.NoError(t, err)
	res3, err := e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{Sample: "alertmanager/v4_firing"})
	require.NoError(t, err)
	require.Len(t, res2.DeliveryIDs, 1)
	require.Len(t, res3.DeliveryIDs, 1)
	assert.NotEqual(t, res2.DeliveryIDs[0], res3.DeliveryIDs[0])

	page, err := e.svc.ListDeliveries(t.Context(), ListParams{EndpointID: ep.ID, IsTest: "true"})
	require.NoError(t, err)
	assert.Len(t, page.Items, 3)

	// The ingest log keeps the payload, so preview can reuse the request.
	pv, err := e.svc.Preview(t.Context(), PreviewRequest{Service: "telegram", RequestID: res.RequestID})
	require.NoError(t, err)
	assert.NotEmpty(t, pv.Messages)
}

func TestTestSend_CustomPayloadAndErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "tse")

	_, err := e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{Payload: raw(`{"hello":"world"}`)})
	requireCode(t, err, CodeUnrecognized)
	_, err = e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{Sample: "x/y"})
	requireCode(t, err, CodeValidation)
	_, err = e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{Sample: "grafana/firing", Payload: raw(`{}`)})
	requireCode(t, err, CodeValidation)
	_, err = e.svc.TestSend(t.Context(), "missing", TestSendRequest{})
	requireCode(t, err, CodeNotFound)

	// A provider that is not registered (disabled) is a conflict with fields.service.
	ghost := domain.Endpoint{
		ID: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", OwnerID: domain.DefaultOwnerID, Name: "wa", Source: domain.SourceAuto,
		Service: "whatsapp", Destination: raw(`{}`), Enabled: true, Auth: domain.EndpointAuth{Mode: domain.AuthBearer},
		CreatedAt: epoch, UpdatedAt: epoch,
	}
	require.NoError(t, e.st.Endpoints().Create(t.Context(), ghost))
	_, err = e.svc.TestSend(t.Context(), ghost.ID, TestSendRequest{})
	se := requireCode(t, err, CodeConflict)
	assert.Equal(t, "provider disabled", se.Fields["service"])
}

func TestDeliveries_ListPaginationFiltersAndActions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "dl")
	var ids []string
	for range 3 {
		r, err := e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{})
		require.NoError(t, err)
		ids = append(ids, r.DeliveryIDs...)
	}

	p1, err := e.svc.ListDeliveries(t.Context(), ListParams{Limit: "2"})
	require.NoError(t, err)
	require.Len(t, p1.Items, 2)
	require.NotEmpty(t, p1.NextCursor)
	p2, err := e.svc.ListDeliveries(t.Context(), ListParams{Limit: "2", Cursor: p1.NextCursor})
	require.NoError(t, err)
	require.Len(t, p2.Items, 1)
	assert.Empty(t, p2.NextCursor)
	seen := map[string]bool{}
	for _, d := range append(p1.Items, p2.Items...) {
		seen[d.ID] = true
		assert.LessOrEqual(t, len(d.MessagePreview), 200*4)
		assert.NotNil(t, d.NextAttemptAt, "pending rows show when they run next")
	}
	assert.Len(t, seen, 3)

	none, err := e.svc.ListDeliveries(t.Context(), ListParams{Status: "dead"})
	require.NoError(t, err)
	assert.Empty(t, none.Items)
	future, err := e.svc.ListDeliveries(t.Context(), ListParams{Since: e.clock.Now().Add(24 * time.Hour).Format(time.RFC3339)})
	require.NoError(t, err)
	assert.Empty(t, future.Items)

	for _, p := range []ListParams{
		{Limit: "0"},
		{Limit: "201"},
		{Limit: "x"},
		{Status: "weird"},
		{Since: "yesterday"},
		{IsTest: "maybe"},
		{Cursor: "!!!"},
	} {
		_, err := e.svc.ListDeliveries(t.Context(), p)
		requireCode(t, err, CodeBadRequest)
	}

	// Cancel a pending row, cancel again conflicts, retry brings it back.
	c, err := e.svc.CancelDelivery(t.Context(), ids[0])
	require.NoError(t, err)
	assert.Equal(t, "cancelled", c.Status)
	_, err = e.svc.CancelDelivery(t.Context(), ids[0])
	requireCode(t, err, CodeConflict)
	r, err := e.svc.RetryDelivery(t.Context(), ids[0])
	require.NoError(t, err)
	assert.Equal(t, "pending", r.Status)
	assert.Equal(t, 1, e.queue.wakes, "retry wakes the queue")
	_, err = e.svc.RetryDelivery(t.Context(), ids[0])
	requireCode(t, err, CodeConflict)
	_, err = e.svc.RetryDelivery(t.Context(), "missing")
	requireCode(t, err, CodeNotFound)
	_, err = e.svc.CancelDelivery(t.Context(), "missing")
	requireCode(t, err, CodeNotFound)
	_, err = e.svc.GetDelivery(t.Context(), "missing")
	requireCode(t, err, CodeNotFound)
}

func TestRequests_ListAndGet(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "rq")
	res, err := e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{})
	require.NoError(t, err)

	page, err := e.svc.ListRequests(t.Context(), ListParams{EndpointID: ep.ID, Outcome: "accepted"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, res.RequestID, page.Items[0].ID)
	assert.Equal(t, "alertmanager", page.Items[0].SourceDetected)

	got, err := e.svc.GetRequest(t.Context(), res.RequestID)
	require.NoError(t, err)
	require.NotNil(t, got.Payload)
	assert.True(t, json.Valid([]byte(*got.Payload)))

	_, err = e.svc.GetRequest(t.Context(), "missing")
	requireCode(t, err, CodeNotFound)
	_, err = e.svc.ListRequests(t.Context(), ListParams{Outcome: "weird"})
	requireCode(t, err, CodeBadRequest)
}

func TestMeta(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	m := e.svc.Meta()
	require.Len(t, m.Providers, 1)
	p := m.Providers[0]
	assert.Equal(t, "telegram", p.Name)
	assert.True(t, p.NeedsConnection)
	assert.Equal(t, 4096, p.MaxMessageLength)
	var keys []string
	for _, f := range p.Fields {
		keys = append(keys, f.Key)
	}
	assert.Contains(t, keys, "chat_id")
	assert.NotEmpty(t, p.DefaultTemplates["grafana"])
	assert.NotEmpty(t, p.DefaultTemplates["alertmanager"])
	require.Len(t, m.Sources, 2)
	assert.True(t, m.Sources[0].Guided)
	assert.Contains(t, m.Dialects, "telegram_html")
	assert.Contains(t, m.AuthModes, "hmac")
	assert.False(t, m.WhatsAppEnabled)
	assert.Equal(t, "test", m.Build.Version)
	assert.Equal(t, 100, m.Limits.MaxRulesPerEP)

	tpl, err := e.svc.DefaultTemplate("telegram", "grafana")
	require.NoError(t, err)
	assert.NotEmpty(t, tpl)
	_, err = e.svc.DefaultTemplate("sms", "")
	se := requireCode(t, err, CodeValidation)
	assert.Contains(t, se.Fields, "service")
	assert.Contains(t, se.Fields, "source")

	samples := e.svc.ListSamples()
	assert.GreaterOrEqual(t, len(samples), 6)
	one, err := e.svc.GetSample("alertmanager/v4_firing")
	require.NoError(t, err)
	assert.True(t, json.Valid(one.Payload))
	_, err = e.svc.GetSample("alertmanager/none")
	requireCode(t, err, CodeNotFound)
}

func TestStatus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "st")
	_, err := e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{})
	require.NoError(t, err)
	e.queue.depth = 7
	e.clock.Advance(90 * time.Second)

	s, err := e.svc.Status(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "sqlite", s.Database.Driver)
	assert.True(t, s.Database.OK)
	assert.EqualValues(t, 7, s.Queue.Depth)
	assert.True(t, s.Queue.WorkersHealthy)
	assert.EqualValues(t, 1, s.Queue.Pending)
	assert.EqualValues(t, 3600+90, s.UptimeSeconds)
	require.Len(t, s.Providers, 1)
	assert.Equal(t, "telegram", s.Providers[0].Name)
	assert.Equal(t, "ok", s.Providers[0].State)
}

func TestCanary_NoSecretInLogsOrViews(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, secret := e.newEndpoint(t, "canary")
	rot, err := e.svc.RotateSecret(t.Context(), ep.ID, 60)
	require.NoError(t, err)
	_, err = e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{})
	require.NoError(t, err)
	_, err = e.svc.VerifyConnection(t.Context(), e.conn.ID)
	require.NoError(t, err)
	_, err = e.svc.CreateConnection(t.Context(), ConnectionCreate{Provider: "telegram", Name: "c2", Secret: canaryCN})
	require.NoError(t, err)

	logs := e.logs.String()
	for _, s := range []string{secret, rot.Secret, goodTok, canaryCN} {
		assert.NotContains(t, logs, s)
	}
	assert.NotEmpty(t, logs, "the test has to log something to be meaningful")
}

func TestPreview_MarkdownV2UsesDialectDefaultTemplate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	html, err := e.svc.Preview(t.Context(), PreviewRequest{Service: "telegram", Destination: raw(`{"parse_mode":"HTML"}`), Sample: "alertmanager/v4_firing"})
	require.NoError(t, err)
	md, err := e.svc.Preview(t.Context(), PreviewRequest{Service: "telegram", Destination: raw(`{"parse_mode":"MarkdownV2"}`), Sample: "alertmanager/v4_firing"})
	require.NoError(t, err)
	assert.Equal(t, "provider_default", md.TemplateOrigin)
	assert.Equal(t, "telegram_markdownv2", md.Messages[0].Dialect)
	assert.Contains(t, html.Messages[0].Text, "<b>")
	assert.NotContains(t, md.Messages[0].Text, "<b>", "the MarkdownV2 default is not the HTML one")
	assert.Contains(t, md.Messages[0].Text, "*")
}

func TestEndpointStats(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	busy, _ := e.newEndpoint(t, "busy")
	idle, _ := e.newEndpoint(t, "idle")

	idleView, err := e.svc.GetEndpoint(t.Context(), idle.ID, baseURL)
	require.NoError(t, err)
	require.NotNil(t, idleView.Stats)
	assert.Equal(t, EndpointStats{}, *idleView.Stats)

	var ids []string
	for range 3 {
		r, terr := e.svc.TestSend(t.Context(), busy.ID, TestSendRequest{})
		require.NoError(t, terr)
		ids = append(ids, r.DeliveryIDs...)
	}
	_, err = e.svc.CancelDelivery(t.Context(), ids[0])
	require.NoError(t, err)
	// Settle one delivered and one dead through the store, as the queue would.
	for i, kind := range []store.SettleKind{store.SettleDelivered, store.SettleDead} {
		claimed, cerr := e.st.Outbox().Claim(t.Context(), store.ClaimParams{Owner: "w", Now: e.clock.Now().Add(time.Minute), Lease: time.Minute, Limit: 1})
		require.NoError(t, cerr)
		require.Len(t, claimed, 1, "claim %d", i)
		require.NoError(t, e.st.Outbox().Settle(t.Context(), store.Settlement{
			DeliveryID: claimed[0].ID, LeaseOwner: "w", Kind: kind, Now: e.clock.Now().Add(time.Minute), DeadReason: "permanent",
		}))
	}
	extra, err := e.svc.TestSend(t.Context(), busy.ID, TestSendRequest{})
	require.NoError(t, err)
	require.Len(t, extra.DeliveryIDs, 1)

	list, err := e.svc.ListEndpoints(t.Context(), baseURL)
	require.NoError(t, err)
	byName := map[string]EndpointView{}
	for _, v := range list {
		require.NotNil(t, v.Stats)
		byName[v.Name] = v
	}
	st := byName["busy"].Stats
	assert.Equal(t, 1, st.Delivered24h)
	assert.Equal(t, 1, st.Dead24h)
	assert.Equal(t, 1, st.Pending)
	assert.Equal(t, "pending", st.LastDeliveryStatus, "the newest delivery is the extra pending one")
	require.NotNil(t, st.LastRequestAt)
	assert.Equal(t, EndpointStats{}, *byName["idle"].Stats)
	assert.Nil(t, byName["idle"].Stats.LastRequestAt)

	one, err := e.svc.GetEndpoint(t.Context(), busy.ID, baseURL)
	require.NoError(t, err)
	assert.Equal(t, *st, *one.Stats, "single and list views agree")

	b, err := json.Marshal(one.Stats)
	require.NoError(t, err)
	assert.JSONEq(t, `{"last_request_at":"`+*st.LastRequestAt+`","delivered_24h":1,"dead_24h":1,"pending":1,"last_delivery_status":"pending"}`, string(b))
}
