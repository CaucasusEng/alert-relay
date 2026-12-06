package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEndpointTags_CreateGetListPatch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	// No tags: always an object in the JSON.
	plain, _ := e.newEndpoint(t, "plain")
	b, err := json.Marshal(plain)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"tags":{}`)

	in := e.validCreate("tagged")
	in.Tags = map[string]string{"Env": "prod", "team": "db"}
	v, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod", "team": "db"}, v.Tags, "names are lower-cased")

	got, err := e.svc.GetEndpoint(t.Context(), v.ID, baseURL)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod", "team": "db"}, got.Tags)
	list, err := e.svc.ListEndpoints(t.Context(), baseURL)
	require.NoError(t, err)
	byName := map[string]EndpointView{}
	for _, x := range list {
		byName[x.Name] = x
	}
	assert.Equal(t, map[string]string{"env": "prod", "team": "db"}, byName["tagged"].Tags)
	assert.Equal(t, map[string]string{}, byName["plain"].Tags)

	// PATCH without tags leaves them alone.
	name := "renamed"
	p, err := e.svc.PatchEndpoint(t.Context(), v.ID, EndpointPatch{Name: &name}, baseURL)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod", "team": "db"}, p.Tags)

	// PATCH with tags replaces the whole set.
	p, err = e.svc.PatchEndpoint(t.Context(), v.ID, EndpointPatch{Tags: map[string]string{"region": "eu"}}, baseURL)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"region": "eu"}, p.Tags)

	// An empty object clears them.
	p, err = e.svc.PatchEndpoint(t.Context(), v.ID, EndpointPatch{Tags: map[string]string{}}, baseURL)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{}, p.Tags)
	got, err = e.svc.GetEndpoint(t.Context(), v.ID, baseURL)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{}, got.Tags)
}

func TestEndpointTags_ValidationFieldPaths(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	many := map[string]string{}
	for i := range 21 {
		many[fmt.Sprintf("t%02d", i)] = "v"
	}
	tests := []struct {
		name  string
		tags  map[string]string
		field string
	}{
		{"bad name", map[string]string{"1bad": "v"}, "tags.1bad"},
		{"dash in name", map[string]string{"a-b": "v"}, "tags.a-b"},
		{"upper-case duplicate", map[string]string{"env": "a", "ENV": "b"}, "tags.env"},
		{"reserved name", map[string]string{"token": "abc"}, "tags.token"},
		{"reserved name any case", map[string]string{"Api_Key": "abc"}, "tags.Api_Key"},
		{"empty value", map[string]string{"env": ""}, "tags.env"},
		{"control character", map[string]string{"env": "a\nb"}, "tags.env"},
		{"long value", map[string]string{"env": strings.Repeat("x", 129)}, "tags.env"},
		{"too many", many, "tags"},
	}
	for _, tc := range tests {
		t.Run("create/"+tc.name, func(t *testing.T) {
			t.Parallel()
			in := e.validCreate("c-" + strings.ReplaceAll(tc.name, " ", "-"))
			in.Tags = tc.tags
			_, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
			se := requireCode(t, err, CodeValidation)
			assert.Contains(t, se.Fields, tc.field, se.Error())
		})
		t.Run("patch/"+tc.name, func(t *testing.T) {
			t.Parallel()
			v, _ := e.newEndpoint(t, "p-"+strings.ReplaceAll(tc.name, " ", "-"))
			_, err := e.svc.PatchEndpoint(t.Context(), v.ID, EndpointPatch{Tags: tc.tags}, baseURL)
			se := requireCode(t, err, CodeValidation)
			assert.Contains(t, se.Fields, tc.field, se.Error())
		})
	}

	t.Run("exactly 20 is fine", func(t *testing.T) {
		t.Parallel()
		twenty := map[string]string{}
		for i := range 20 {
			twenty[fmt.Sprintf("t%02d", i)] = "v"
		}
		in := e.validCreate("twenty")
		in.Tags = twenty
		v, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
		require.NoError(t, err)
		assert.Len(t, v.Tags, 20)
	})
}

func TestRequestAndDeliveryDetail_ExposeTags(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.validCreate("det")
	in.Tags = map[string]string{"env": "prod"}
	ep, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
	require.NoError(t, err)

	// A test send carries the endpoint defaults, plus the extra tags of the call.
	res, err := e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{Tags: map[string]string{"team": "db"}})
	require.NoError(t, err)

	rq, err := e.svc.GetRequest(t.Context(), res.RequestID)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod", "team": "db"}, rq.Tags)
	b, err := json.Marshal(rq)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"tags":{"env":"prod","team":"db"}`)

	page, err := e.svc.ListRequests(t.Context(), ListParams{EndpointID: ep.ID})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, map[string]string{"env": "prod", "team": "db"}, page.Items[0].Tags)

	d, err := e.svc.GetDelivery(t.Context(), res.DeliveryIDs[0])
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod", "team": "db"}, d.Tags)

	// Without tags both views carry an empty object, never null.
	plain, _ := e.newEndpoint(t, "plain")
	res2, err := e.svc.TestSend(t.Context(), plain.ID, TestSendRequest{})
	require.NoError(t, err)
	rq2, err := e.svc.GetRequest(t.Context(), res2.RequestID)
	require.NoError(t, err)
	b, _ = json.Marshal(rq2)
	assert.Contains(t, string(b), `"tags":{}`)
	d2, err := e.svc.GetDelivery(t.Context(), res2.DeliveryIDs[0])
	require.NoError(t, err)
	b, _ = json.Marshal(d2)
	assert.Contains(t, string(b), `"tags":{}`)
}

func TestTestSend_TagsOverrideDefaultsAndAreValidated(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.validCreate("ovr")
	in.Tags = map[string]string{"env": "prod", "team": "db"}
	ep, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
	require.NoError(t, err)

	res, err := e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{Tags: map[string]string{"env": "staging"}})
	require.NoError(t, err)
	rq, err := e.svc.GetRequest(t.Context(), res.RequestID)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "staging", "team": "db"}, rq.Tags)

	_, err = e.svc.TestSend(t.Context(), ep.ID, TestSendRequest{Tags: map[string]string{"password": "x"}})
	se := requireCode(t, err, CodeValidation)
	assert.Contains(t, se.Fields, "tags.password")
}

func TestSetupGuide_HasTagsBlockPerSource(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "guide") // source auto: every source gets a guide
	v, err := e.svc.SetupGuide(t.Context(), ep.ID, baseURL, "")
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(v.Guides), 2)
	for _, g := range v.Guides {
		var step string
		for _, s := range g.Steps {
			if strings.HasPrefix(s, "Tags (optional)") {
				step = s
			}
		}
		require.NotEmpty(t, step, g.Source)
		assert.Contains(t, step, "{{ .Tags.env }}")
		assert.Contains(t, step, "tag.env")
		assert.Contains(t, step, "Do not put secrets in tags")

		var urlArgs, headers string
		for _, sn := range g.Snippets {
			switch sn.Title {
			case "Tags as URL args":
				urlArgs = sn.Content
			case "Tags as headers":
				headers = sn.Content
			}
		}
		assert.Equal(t, v.URL+"?env=prod&team=db", urlArgs, g.Source)
		assert.Equal(t, "X-Alert-Relay-Tag-Env: prod\nX-Alert-Relay-Tag-Team: db", headers, g.Source)
		assert.NotContains(t, urlArgs+headers, "<SECRET>", "tag examples never carry a credential")
	}
}

func TestDomainTagsAreNotSecrets_ReservedList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, name := range []string{"secret", "token", "key", "password", "passwd", "auth", "authorization", "api_key", "apikey", "signature"} {
		in := e.validCreate("r-" + name)
		in.Tags = map[string]string{name: "v"}
		_, _, err := e.svc.CreateEndpoint(t.Context(), in, baseURL)
		se := requireCode(t, err, CodeValidation)
		assert.Contains(t, se.Fields, "tags."+name)
	}
}
