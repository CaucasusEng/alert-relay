package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

const knownPayload = `{"receiver":"r","status":"firing","alerts":[{"status":"firing","labels":{"alertname":"HighCPU","severity":"critical","zone":"eu1"},"annotations":{"summary":"CPU high","runbook":"x"},"startsAt":"2026-12-04T09:00:00Z","endsAt":"0001-01-01T00:00:00Z"}],"groupLabels":{},"commonLabels":{"alertname":"HighCPU"},"commonAnnotations":{},"externalURL":"","version":"4","groupKey":"g"}`

func TestConditionKey(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][2]string{
		"label.team": {"team", "label"}, "group_label.a": {"a", "label"}, "common_label.b": {"b", "label"},
		"annotation.summary": {"summary", "annotation"}, "tag.env": {"env", "tag"},
		"status": {"", ""}, "receiver": {"", ""}, "label.": {"", ""}, "nope.x": {"", ""},
	} {
		name, kind := conditionKey(in)
		assert.Equal(t, want, [2]string{name, kind}, in)
	}
}

func TestKnownKeysForSource(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	g := e.svc.KnownKeysForSource(domain.SourceGrafana)
	assert.False(t, g.Observed)
	assert.Contains(t, g.Labels, "alertname")
	assert.Contains(t, g.Labels, "grafana_folder")
	assert.Contains(t, g.Annotations, "summary")
	assert.Empty(t, g.Tags)
	auto := e.svc.KnownKeysForSource(domain.SourceAuto)
	assert.Contains(t, auto.Labels, "grafana_folder")
	assert.Contains(t, auto.Labels, "severity", "auto knows the keys of every source")
}

func TestKnownKeysFor_LearnsFromHistoryRulesAndTags(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.validCreate("learn")
	in.Tags = map[string]string{"env": "prod"}
	v, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
	require.NoError(t, err)
	ep, err := e.svc.endpoint(t.Context(), v.ID)
	require.NoError(t, err)

	k := e.svc.KnownKeysFor(t.Context(), ep)
	assert.False(t, k.Observed, "no payload received yet")
	assert.Contains(t, k.Tags, "env")
	assert.NotContains(t, k.Labels, "zone")

	_, err = e.svc.CreateRule(t.Context(), v.ID, RuleInput{Name: "r", Action: "deliver", Match: domain.Match{Conditions: []domain.Condition{
		{Field: "label.region", Op: domain.OpEq, Value: "eu"}, {Field: "annotation.owner", Op: domain.OpExists}, {Field: "tag.team", Op: domain.OpEq, Value: "db"}}}})
	require.NoError(t, err)
	require.NoError(t, e.st.Requests().Insert(t.Context(), domain.RequestLog{
		ID: domain.NewID(), EndpointID: v.ID, ReceivedAt: epoch, Method: "POST", SourceRequested: domain.SourceAuto,
		SourceDetected: domain.SourceAlertmanager, DetectOutcome: "alertmanager", Format: "alertmanager-v4",
		Outcome: domain.RequestAccepted, HTTPStatus: 202, AlertCount: 1, FiringCount: 1, Payload: knownPayload,
		Tags: map[string]string{"cluster": "a"},
	}))
	knownKeysCache.Delete(v.ID) // the first call above is cached for 30 s
	k = e.svc.KnownKeysFor(t.Context(), ep)
	assert.True(t, k.Observed)
	assert.Contains(t, k.Labels, "zone", "from the payload")
	assert.Contains(t, k.Labels, "region", "from a rule condition")
	assert.Contains(t, k.Annotations, "runbook")
	assert.Contains(t, k.Annotations, "owner")
	assert.ElementsMatch(t, []string{"env", "team", "cluster"}, k.Tags)
	assert.Contains(t, k.Labels, "severity", "standard keys are always known")

	// The result is cached for 30 seconds.
	require.NoError(t, e.st.Requests().Insert(t.Context(), domain.RequestLog{
		ID: domain.NewID(), EndpointID: v.ID, ReceivedAt: epoch, Method: "POST", Outcome: domain.RequestAccepted, HTTPStatus: 202,
		Tags: map[string]string{"later": "x"},
	}))
	assert.NotContains(t, e.svc.KnownKeysFor(t.Context(), ep).Tags, "later")
	knownKeysCache.Store(v.ID, knownEntry{at: time.Now().Add(-time.Minute), keys: k})
	assert.Contains(t, e.svc.KnownKeysFor(t.Context(), ep).Tags, "later", "an old entry is refreshed")
}

func TestValidateTemplateFor_UnknownEndpointAndPlainErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, err := e.svc.ValidateTemplateFor(t.Context(), "{{ .Status }}", "does-not-exist", "")
	requireCode(t, err, CodeNotFound)
	res, err := e.svc.ValidateTemplateFor(t.Context(), "{{ .CommonLabels.sevrity }}", "", "alertmanager")
	require.NoError(t, err)
	var codes []string
	for _, w := range res.Warnings {
		codes = append(codes, w.Code)
	}
	assert.Contains(t, codes, "keys_unchecked")
	_, err = e.svc.ValidateTemplateFor(t.Context(), "{{ .Titel }}", "", "")
	requireCode(t, err, CodeTemplate)
}
