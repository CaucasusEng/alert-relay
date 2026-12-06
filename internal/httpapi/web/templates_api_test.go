package web_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/httpapi/web/webtest"
)

// The editor scripts talk to the fake API; these tests pin the shapes they rely
// on (the same shapes the real admin API returns).

func seededServer(t *testing.T) (*httptest.Server, map[string]string) {
	t.Helper()
	s := webtest.New(webtest.Options{})
	s.Seed()
	h, err := s.Handler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	ids := map[string]string{}
	var list struct {
		Items []struct{ ID, Name string } `json:"items"`
	}
	_, body := call(t, srv, http.MethodGet, "/api/v1/endpoints", "")
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	for _, it := range list.Items {
		ids[it.Name] = it.ID
	}
	return srv, ids
}

func call(t *testing.T, srv *httptest.Server, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.AddCookie(&http.Cookie{Name: "ar_session", Value: "ok"})
	req.Header.Set("X-CSRF-Token", webtest.CSRFToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, rerr := resp.Body.Read(buf)
		sb.Write(buf[:n])
		if rerr != nil {
			break
		}
	}
	return resp.StatusCode, sb.String()
}

func TestFake_ValidateTemplateWarnsAboutUnknownKeys(t *testing.T) {
	t.Parallel()
	srv, ids := seededServer(t)
	tpl := `{"template":"{{ .CommonLabels.sevrity }} {{ .More }} {{ .Compact }}","endpoint_id":"` + ids["Production alerts"] + `"}`
	code, body := call(t, srv, http.MethodPost, "/api/v1/templates/validate", tpl)
	require.Equal(t, 200, code, body)
	assert.Contains(t, body, `"code":"unknown_label"`)
	assert.Contains(t, body, `"suggest":"severity"`)
	assert.NotContains(t, body, "keys_unchecked")

	// An endpoint that has not received any alert: one neutral note.
	tpl = `{"template":"{{ .CommonLabels.sevrity }} {{ .More }} {{ .Compact }}","endpoint_id":"` + ids["Grafana on-call"] + `"}`
	_, body = call(t, srv, http.MethodPost, "/api/v1/templates/validate", tpl)
	assert.Contains(t, body, "keys_unchecked")
	assert.NotContains(t, body, "unknown_label")

	// A mistake in a built-in field is an error with a hint.
	code, body = call(t, srv, http.MethodPost, "/api/v1/templates/validate", `{"template":"{{ .Titel }}"}`)
	require.Equal(t, 422, code, body)
	assert.Contains(t, body, "Did you mean .Title?")
	assert.Contains(t, body, `"code":"template_error"`)
}

func TestFake_TagsRoundTripAndValidation(t *testing.T) {
	t.Parallel()
	srv, ids := seededServer(t)
	id := ids["Grafana on-call"]
	code, body := call(t, srv, http.MethodPatch, "/api/v1/endpoints/"+id, `{"tags":{"Env":"prod","team":"db"}}`)
	require.Equal(t, 200, code, body)
	var ep struct {
		Tags map[string]string `json:"tags"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &ep))
	assert.Equal(t, map[string]string{"env": "prod", "team": "db"}, ep.Tags)

	code, body = call(t, srv, http.MethodPatch, "/api/v1/endpoints/"+id, `{"tags":{"9x":"a","token":"b"}}`)
	require.Equal(t, 422, code, body)
	assert.Contains(t, body, `"tags.9x"`)
	assert.Contains(t, body, `"tags.token"`)
}

func TestFake_MetaStartersAndRuleWarnings(t *testing.T) {
	t.Parallel()
	srv, ids := seededServer(t)
	_, body := call(t, srv, http.MethodGet, "/api/v1/meta", "")
	assert.Contains(t, body, `"starter_templates"`)
	for _, id := range []string{"minimal", "standard", "detailed"} {
		assert.Contains(t, body, `"id":"`+id+`"`)
	}
	code, body := call(t, srv, http.MethodPost, "/api/v1/endpoints/"+ids["Production alerts"]+"/rules",
		`{"name":"r","action":"deliver","template":"{{ range .Alerts }}{{ .Labels.sevrity }}{{ end }} {{ .More }} {{ .Compact }}"}`)
	require.Equal(t, 201, code, body)
	assert.Contains(t, body, `"suggest":"severity"`)
}

func TestFake_DestinationsShapesAndErrors(t *testing.T) {
	t.Parallel()
	s := webtest.New(webtest.Options{WhatsAppEnabled: true, UntrustedNames: true})
	s.Seed()
	h, err := s.Handler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	// WhatsApp is not paired yet.
	code, body := call(t, srv, http.MethodGet, "/api/v1/destinations?service=whatsapp", "")
	require.Equal(t, 409, code, body)
	assert.Contains(t, body, `"not_connected"`)

	// Telegram needs a connection that exists.
	code, _ = call(t, srv, http.MethodGet, "/api/v1/destinations?service=telegram", "")
	assert.Equal(t, 422, code)
	code, _ = call(t, srv, http.MethodGet, "/api/v1/destinations?service=telegram&connection_id=nope", "")
	assert.Equal(t, 404, code)

	_, body = call(t, srv, http.MethodGet, "/api/v1/connections", "")
	var conns struct {
		Items []struct{ ID string } `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &conns))
	require.NotEmpty(t, conns.Items)
	var res struct {
		Items []struct{ Value, Kind, Name, Detail string } `json:"items"`
		Note  string                                       `json:"note"`
		Cache bool                                         `json:"cached"`
	}
	code, body = call(t, srv, http.MethodGet, "/api/v1/destinations?service=telegram&connection_id="+conns.Items[0].ID, "")
	require.Equal(t, 200, code, body)
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	assert.NotEmpty(t, res.Note)
	assert.False(t, res.Cache)
	// Groups and channels come first.
	assert.Contains(t, []string{"group", "supergroup", "channel"}, res.Items[0].Kind)
	var evil string
	for _, it := range res.Items {
		if strings.HasPrefix(it.Name, "<script>") {
			evil = it.Name
		}
	}
	assert.NotEmpty(t, evil, "the untrusted-names option adds a name made of markup")

	// A second request within the throttle is answered from the cache.
	_, body = call(t, srv, http.MethodGet, "/api/v1/destinations?service=telegram&refresh=1&connection_id="+conns.Items[0].ID, "")
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	assert.True(t, res.Cache)

	// Server-side search.
	_, body = call(t, srv, http.MethodGet, "/api/v1/destinations?service=telegram&q=dana&connection_id="+conns.Items[0].ID, "")
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	require.Len(t, res.Items, 1)
	assert.Equal(t, "Dana Lee", res.Items[0].Name)
}

func TestFake_WhatsAppDestinationsOnceConnected(t *testing.T) {
	t.Parallel()
	s := webtest.New(webtest.Options{WhatsAppEnabled: true})
	s.Seed()
	h, err := s.Handler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	code, _ := call(t, srv, http.MethodPost, "/api/v1/whatsapp/pair", "{}")
	require.Less(t, code, 300)
	resp, err := srv.Client().Post(srv.URL+"/__fake/wa/scan", "application/json", http.NoBody)
	require.NoError(t, err)
	_ = resp.Body.Close()

	code, body := call(t, srv, http.MethodGet, "/api/v1/destinations?service=whatsapp", "")
	require.Equal(t, 200, code, body)
	var res struct {
		Items []struct{ Value, Kind, Name string } `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	kinds := map[string]int{}
	for _, it := range res.Items {
		assert.NotEmpty(t, it.Value)
		kinds[it.Kind]++
	}
	assert.Positive(t, kinds["group"], "groups")
	assert.Positive(t, kinds["contact"], "people")
}

// Changing the destination from the endpoint page sends only the destination, with the other
// destination fields kept; the fake stores what it is given, so this pins the body the page relies on.
func TestFake_PatchDestinationRoundTrip(t *testing.T) {
	t.Parallel()
	srv, ids := seededServer(t)
	id := ids["Production alerts"]
	code, body := call(t, srv, http.MethodPatch, "/api/v1/endpoints/"+id, `{"destination":{"chat_id":"-1009876543210","parse_mode":"HTML","thread_id":7}}`)
	require.Equal(t, 200, code, body)
	assert.Contains(t, body, `"chat_id":"-1009876543210"`)
	assert.Contains(t, body, `"parse_mode":"HTML"`)
	assert.Contains(t, body, `"thread_id":7`)
}
