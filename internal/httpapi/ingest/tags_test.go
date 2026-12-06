package ingest_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// tagged sends goodBody to the endpoint with query as the raw query string and
// the extra headers, authenticated, and returns the tags the pipeline got.
func (e *env) tagged(t *testing.T, query string, headers map[string]string) (map[string]string, response) {
	t.Helper()
	h := bearer(secretNew)
	maps.Copy(h, headers)
	path := hook(epID)
	if query != "" {
		path += "?" + query
	}
	before := e.pipe.count()
	r := e.do(reqSpec{path: path, headers: h, body: goodBody})
	require.Equal(t, http.StatusAccepted, r.Code, r.Body)
	require.Equal(t, before+1, e.pipe.count())
	return e.pipe.last().Tags, r
}

func TestTags_SourcesAndPrecedence(t *testing.T) {
	t.Parallel()
	defaults := func(ep *domain.Endpoint) {
		ep.Tags = map[string]string{"env": "default", "team": "default", "region": "eu"}
	}

	tests := []struct {
		name    string
		ep      func(*domain.Endpoint)
		query   string
		headers map[string]string
		want    map[string]string
	}{
		{name: "no tags at all", want: nil},
		{name: "endpoint defaults only", ep: defaults, want: map[string]string{"env": "default", "team": "default", "region": "eu"}},
		{name: "query args", query: "env=prod&team=db", want: map[string]string{"env": "prod", "team": "db"}},
		{name: "headers", headers: map[string]string{"X-Alert-Relay-Tag-Env": "prod", "x-alert-relay-tag-team": "db"},
			want: map[string]string{"env": "prod", "team": "db"}},
		{name: "query beats defaults", ep: defaults, query: "env=prod",
			want: map[string]string{"env": "prod", "team": "default", "region": "eu"}},
		{name: "header beats query beats defaults", ep: defaults, query: "env=query&team=query",
			headers: map[string]string{"X-Alert-Relay-Tag-Env": "header"},
			want:    map[string]string{"env": "header", "team": "query", "region": "eu"}},
		{name: "repeated query arg: last wins", query: "env=a&env=b&env=c", want: map[string]string{"env": "c"}},
		{name: "names lower-cased", query: "ENV=prod", headers: map[string]string{"X-Alert-Relay-Tag-TEAM": "db"},
			want: map[string]string{"env": "prod", "team": "db"}},
		{name: "url-encoded values", query: "env=" + url.QueryEscape("pr od/ü&=x"), want: map[string]string{"env": "pr od/ü&=x"}},
		{name: "plus is a space", query: "env=a+b", want: map[string]string{"env": "a b"}},
		{name: "invalid and valid mixed: valid survive", query: "1bad=x&ok=1&a-b=2", want: map[string]string{"ok": "1"}},
		{name: "empty value dropped", query: "env=&team=db", want: map[string]string{"team": "db"}},
		{name: "control characters stripped", query: "env=pr%00od%0d%0a", want: map[string]string{"env": "prod"}},
		{name: "reserved names dropped", query: "token=a&api_key=b&password=c&env=prod", want: map[string]string{"env": "prod"}},
		{name: "reserved header tag dropped", headers: map[string]string{"X-Alert-Relay-Tag-Secret": "s", "X-Alert-Relay-Tag-Env": "prod"},
			want: map[string]string{"env": "prod"}},
		{name: "too long value dropped", query: "env=" + strings.Repeat("x", 129) + "&team=db", want: map[string]string{"team": "db"}},
		{name: "value of 128 is kept", query: "env=" + strings.Repeat("x", 128), want: map[string]string{"env": strings.Repeat("x", 128)}},
		{name: "unrelated headers are not tags", headers: map[string]string{"X-Env": "prod", "X-Alert-Relay-Env": "prod"}, want: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var opts []envOpt
			if tc.ep != nil {
				opts = append(opts, withEndpoint(tc.ep))
			}
			e := newEnv(t, opts...)
			got, _ := e.tagged(t, tc.query, tc.headers)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestTags_LimitOfTwentyDropsTheRest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var q []string
	for i := range 30 {
		q = append(q, fmt.Sprintf("t%02d=v", i))
	}
	got, _ := e.tagged(t, strings.Join(q, "&"), nil)
	assert.Len(t, got, 20)
	assert.Equal(t, []string{"limit", "limit", "limit", "limit", "limit", "limit", "limit", "limit", "limit", "limit"}, e.metrics.drops())
}

func TestTags_DropsAreCountedByReasonAndNeverRefuseTheAlert(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	got, r := e.tagged(t, "ok=1&1bad=x&token=abc&env=&long="+strings.Repeat("y", 200), nil)
	assert.Equal(t, map[string]string{"ok": "1"}, got)
	assert.Equal(t, "accepted", r.json(t)["status"])
	assert.ElementsMatch(t, []string{"invalid_name", "reserved", "invalid_value", "invalid_value"}, e.metrics.drops())

	// A request with only bad tags is still a normal accepted alert.
	e2 := newEnv(t)
	got, _ = e2.tagged(t, "token=a&secret=b&a-b=c", nil)
	assert.Nil(t, got)
	assert.Len(t, e2.metrics.drops(), 3)
}

func TestTags_NoDropNoMetric(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.tagged(t, "env=prod", map[string]string{"X-Alert-Relay-Tag-Team": "db"})
	assert.Empty(t, e.metrics.drops())
}

// TestTags_CredentialsNeverComeFromTheQueryString: authentication reads headers
// and body only, so a secret in the URL authenticates nothing.
func TestTags_CredentialsNeverComeFromTheQueryString(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"token=" + secretNew, "secret=" + secretNew, "key=" + secretNew, "api_key=" + secretNew,
		"password=" + secretNew, "authorization=Bearer+" + secretNew, "access_token=" + secretNew,
	} {
		e := newEnv(t)
		r := e.do(reqSpec{path: hook(epID) + "?" + q, body: goodBody})
		assert.Equal(t, http.StatusUnauthorized, r.Code, q)
		assert.Zero(t, e.pipe.count(), q)
	}
}

// TestTags_QueryStringIsNeverLogged: the access log and the handler log must not
// leak query values (secret-looking or not).
func TestTags_QueryStringIsNeverLogged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	q := "env=PRODVALUE&token=SUPERSECRETTOKEN&api_key=APIKEYVALUE&password=hunter2&signature=SIGVALUE&secret=S3CR3T"
	e.tagged(t, q, map[string]string{"X-Alert-Relay-Tag-Team": "HEADERTAGVALUE"})
	// Rejected requests are logged too: unauthenticated with a secret in the URL.
	e.do(reqSpec{path: hook(epID) + "?" + q, body: goodBody})

	logs := e.logs.String()
	require.NotEmpty(t, logs)
	for _, leak := range []string{
		"SUPERSECRETTOKEN", "APIKEYVALUE", "hunter2", "SIGVALUE", "S3CR3T", "PRODVALUE", "HEADERTAGVALUE",
		"token=", "api_key=", "?env", "RawQuery",
	} {
		assert.NotContains(t, logs, leak)
	}
	assert.Contains(t, logs, "http request", "the access log did run")
	assert.Contains(t, logs, "webhook tag dropped", "drops are logged at debug")
	assert.Contains(t, logs, `"reason":"reserved"`)
}

func TestTags_AreIndependentOfTheBody(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := `{"receiver":"x","status":"firing","alerts":[{"status":"firing"}],"tags":{"env":"fromBody"}}`
	r := e.do(reqSpec{path: hook(epID) + "?env=prod", headers: bearer(secretNew), body: body})
	require.Equal(t, http.StatusAccepted, r.Code)
	assert.Equal(t, map[string]string{"env": "prod"}, e.pipe.last().Tags)
}

func TestTags_EndpointDefaultsAreNotMutatedByRequests(t *testing.T) {
	t.Parallel()
	e := newEnv(t, withEndpoint(func(ep *domain.Endpoint) { ep.Tags = map[string]string{"env": "default"} }))
	got, _ := e.tagged(t, "env=prod&extra=1", nil)
	assert.Equal(t, map[string]string{"env": "prod", "extra": "1"}, got)
	got, _ = e.tagged(t, "", nil)
	assert.Equal(t, map[string]string{"env": "default"}, got, "the cached endpoint kept its defaults")
}
