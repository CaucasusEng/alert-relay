package storetest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// tagCases is the contract of the webhook tag columns (migration 00004):
// endpoints.tags (default tags) and requests.tags (effective tags of one
// request). Both are nullable JSON objects; NULL reads back as nil.
func tagCases() []testCase {
	return []testCase{
		{"EndpointDefaultTagsRoundTrip", tagsEndpointRoundTrip},
		{"EndpointWithoutTagsReadsBackNil", tagsEndpointNone},
		{"EndpointTagsUpdateAndClear", tagsEndpointUpdate},
		{"EndpointTagsSurviveDestinationPatch", tagsEndpointPatchDestination},
		{"RequestTagsRoundTripViaInsert", tagsRequestInsert},
		{"RequestTagsRoundTripViaEnqueue", tagsRequestEnqueue},
		{"RequestWithoutTagsReadsBackNil", tagsRequestNone},
		{"TagValuesKeepUnicodeQuotesAndEscapes", tagsAwkwardValues},
	}
}

func tagsEndpointRoundTrip(t *testing.T, e *env) {
	want := map[string]string{"env": "prod", "team": "db"}
	ep := e.endpoint(func(x *domain.Endpoint) { x.Tags = want })

	got, err := e.s.Endpoints().Get(e.ctx, ep.ID)
	require.NoError(t, err)
	assert.Equal(t, want, got.Tags)
	requireEndpointEqual(t, ep, got)

	list, err := e.s.Endpoints().List(e.ctx, "")
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, want, list[0].Tags)
}

func tagsEndpointNone(t *testing.T, e *env) {
	ep := e.endpoint()
	got, err := e.s.Endpoints().Get(e.ctx, ep.ID)
	require.NoError(t, err)
	assert.Nil(t, got.Tags)

	empty := e.endpoint(func(x *domain.Endpoint) { x.Tags = map[string]string{} })
	got, err = e.s.Endpoints().Get(e.ctx, empty.ID)
	require.NoError(t, err)
	assert.Nil(t, got.Tags, "an empty set is stored as NULL")
}

func tagsEndpointUpdate(t *testing.T, e *env) {
	ep := e.endpoint(func(x *domain.Endpoint) { x.Tags = map[string]string{"env": "prod"} })

	ep.Tags = map[string]string{"env": "staging", "region": "eu"}
	require.NoError(t, e.s.Endpoints().Update(e.ctx, ep))
	got, err := e.s.Endpoints().Get(e.ctx, ep.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "staging", "region": "eu"}, got.Tags)

	ep.Tags = nil
	require.NoError(t, e.s.Endpoints().Update(e.ctx, ep))
	got, err = e.s.Endpoints().Get(e.ctx, ep.ID)
	require.NoError(t, err)
	assert.Nil(t, got.Tags)
}

func tagsEndpointPatchDestination(t *testing.T, e *env) {
	ep := e.endpoint(func(x *domain.Endpoint) { x.Tags = map[string]string{"env": "prod"} })
	require.NoError(t, e.s.Endpoints().PatchDestination(e.ctx, ep.ID, []byte(`{"extra":"1"}`)))
	got, err := e.s.Endpoints().Get(e.ctx, ep.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod"}, got.Tags)
}

func tagsRequestInsert(t *testing.T, e *env) {
	ep := e.endpoint()
	want := map[string]string{"env": "prod", "team": "db"}
	req := newRequest(ep.ID, base, func(r *domain.RequestLog) { r.Tags = want })
	require.NoError(t, e.s.Requests().Insert(e.ctx, req))

	got, err := e.s.Requests().Get(e.ctx, req.ID)
	require.NoError(t, err)
	assert.Equal(t, want, got.Tags)

	page, err := e.s.Requests().List(e.ctx, store.RequestFilter{EndpointID: ep.ID}, store.Page{Limit: 10})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, want, page.Items[0].Tags)
}

func tagsRequestEnqueue(t *testing.T, e *env) {
	ep := e.endpoint()
	want := map[string]string{"env": "staging"}
	req := newRequest(ep.ID, base, func(r *domain.RequestLog) { r.Tags = want })
	_, err := e.s.Outbox().Enqueue(e.ctx, store.EnqueueBatch{Request: req, Now: base})
	require.NoError(t, err)

	got, err := e.s.Requests().Get(e.ctx, req.ID)
	require.NoError(t, err)
	assert.Equal(t, want, got.Tags)
}

func tagsRequestNone(t *testing.T, e *env) {
	ep := e.endpoint()
	req := newRequest(ep.ID, base)
	require.NoError(t, e.s.Requests().Insert(e.ctx, req))
	got, err := e.s.Requests().Get(e.ctx, req.ID)
	require.NoError(t, err)
	assert.Nil(t, got.Tags)
}

func tagsAwkwardValues(t *testing.T, e *env) {
	want := map[string]string{
		"quote":   `say "hi"`,
		"slash":   `a\b`,
		"unicode": "Zürich ☂ 日本",
		"json":    `{"a":[1,2]}`,
		"html":    `<b>&</b>`,
	}
	ep := e.endpoint(func(x *domain.Endpoint) { x.Tags = want })
	req := newRequest(ep.ID, base, func(r *domain.RequestLog) { r.Tags = want })
	require.NoError(t, e.s.Requests().Insert(e.ctx, req))

	gotEp, err := e.s.Endpoints().Get(e.ctx, ep.ID)
	require.NoError(t, err)
	assert.Equal(t, want, gotEp.Tags)
	gotReq, err := e.s.Requests().Get(e.ctx, req.ID)
	require.NoError(t, err)
	assert.Equal(t, want, gotReq.Tags)
}
