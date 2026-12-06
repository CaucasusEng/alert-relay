package ingest_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/httpapi/ingest"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/provider/telegram"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
	"github.com/NoobforAl/alert-relay/internal/testutil"
)

// realStack is the ingest handler in front of the REAL pipeline (source
// parsers, router, suppressor, render engine, Telegram provider) and the real
// SQLite store. Only authentication secrets and the endpoint cache are fakes.
type realStack struct {
	*env
	st store.Store
	ep domain.Endpoint
}

const tagTemplate = `env={{ .Tags.env }} team={{ .Tags.team }} region={{ .Tags.region }} | {{ .Title }}`

func newRealStack(t *testing.T, mut func(*domain.Endpoint), rules ...domain.Rule) *realStack {
	t.Helper()
	ctx := context.Background()

	dir, err := os.MkdirTemp("", "alert-relay-ingest-tags-*")
	require.NoError(t, err)
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(dir, "t.db"), Migrate: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = st.Close()
		_ = os.RemoveAll(dir) // Windows may hold the file briefly; a leftover temp dir is harmless
	})

	ep := defaultEndpoint()
	ep.Source = domain.SourceAuto
	ep.Template = tagTemplate
	ep.Destination = json.RawMessage(`{"chat_id":"-100","parse_mode":"HTML"}`)
	if mut != nil {
		mut(&ep)
	}
	require.NoError(t, st.Endpoints().Create(ctx, ep))
	for i, r := range rules {
		r.EndpointID, r.Position, r.Enabled = ep.ID, i, true
		require.NoError(t, st.Rules().Create(ctx, r))
	}

	srcs := source.NewRegistry()
	require.NoError(t, srcs.Register(alertmanager.New()))
	require.NoError(t, srcs.Register(grafana.New()))
	tg, err := telegram.New(telegram.Options{})
	require.NoError(t, err)
	provs := provider.NewRegistry()
	require.NoError(t, provs.Register(tg, telegram.Meta()))

	pipe, err := pipeline.New(pipeline.Deps{
		Parser:     pipeline.NewParser(srcs),
		Router:     routing.New(),
		Suppressor: pipeline.NewSuppressor(st.Repeat()),
		Renderer: pipeline.NewRenderer(pipeline.RendererConfig{
			Engine:    render.NewEngine(render.Options{Timeout: 10 * time.Second}),
			Providers: provs,
		}),
		Store:             st,
		MaxAttempts:       5,
		MaxAge:            24 * time.Hour,
		IdempotencyWindow: 5 * time.Minute,
		StorePayloads:     true,
	})
	require.NoError(t, err)

	e := newEnv(t,
		withEndpoint(func(x *domain.Endpoint) { *x = ep }),
		withConfig(func(c *ingest.Config) { c.Pipeline = pipe }),
	)
	return &realStack{env: e, st: st, ep: ep}
}

// post sends a real fixture exactly like the sender's webhook would: a JSON
// POST with the sender's User-Agent, authenticated with the endpoint secret.
func (s *realStack) post(t *testing.T, fixture, query string, headers map[string]string) response {
	t.Helper()
	h := bearer(secretNew)
	for k, v := range testutil.FixtureHeader(t, fixture) {
		h[k] = v[0]
	}
	maps.Copy(h, headers)
	path := hook(epID)
	if query != "" {
		path += "?" + query
	}
	return s.do(reqSpec{path: path, headers: h, body: string(testutil.Fixture(t, fixture))})
}

func (s *realStack) deliveries(t *testing.T) []domain.Delivery {
	t.Helper()
	res, err := s.st.Outbox().List(context.Background(), store.DeliveryFilter{EndpointID: s.ep.ID}, store.Page{Limit: 100})
	require.NoError(t, err)
	return res.Items
}

func (s *realStack) requestRow(t *testing.T, r response) domain.RequestLog {
	t.Helper()
	id, _ := r.json(t)["request_id"].(string)
	require.NotEmpty(t, id, r.Body)
	row, err := s.st.Requests().Get(context.Background(), id)
	require.NoError(t, err)
	return row
}

// fixtures are the real sender payloads the tag behaviour is checked against.
var tagFixtures = []string{"grafana/firing", "grafana/multi_alert", "alertmanager/v4_firing", "alertmanager/grouped"}

func TestTagsPipeline_RealFixtures_QueryHeaderAndDefaults(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mut     func(*domain.Endpoint)
		query   string
		headers map[string]string
		want    string // the "env=.. team=.. region=.." prefix of the rendered text
		tags    map[string]string
	}{
		{name: "query args", query: "env=prod&team=db", want: "env=prod team=db region=",
			tags: map[string]string{"env": "prod", "team": "db"}},
		{name: "headers", headers: map[string]string{"X-Alert-Relay-Tag-Env": "staging", "X-Alert-Relay-Tag-Team": "web"},
			want: "env=staging team=web region=", tags: map[string]string{"env": "staging", "team": "web"}},
		{name: "endpoint defaults", mut: func(e *domain.Endpoint) { e.Tags = map[string]string{"env": "dev", "region": "eu"} },
			want: "env=dev team= region=eu", tags: map[string]string{"env": "dev", "region": "eu"}},
		{name: "precedence default < query < header",
			mut: func(e *domain.Endpoint) {
				e.Tags = map[string]string{"env": "default", "team": "default", "region": "default"}
			},
			query:   "env=query&team=query",
			headers: map[string]string{"X-Alert-Relay-Tag-Env": "header"},
			want:    "env=header team=query region=default",
			tags:    map[string]string{"env": "header", "team": "query", "region": "default"}},
		{name: "no tags renders empty values", want: "env= team= region=", tags: nil},
	}
	for _, fx := range tagFixtures {
		for _, tc := range tests {
			t.Run(fx+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				s := newRealStack(t, tc.mut)
				r := s.post(t, fx, tc.query, tc.headers)
				require.Equal(t, http.StatusAccepted, r.Code, r.Body)

				rows := s.deliveries(t)
				require.Len(t, rows, 1)
				assert.True(t, strings.HasPrefix(rows[0].Message, tc.want), "message %q does not start with %q", rows[0].Message, tc.want)

				row := s.requestRow(t, r)
				assert.Equal(t, tc.tags, row.Tags, "the request-log row carries the effective tags")
				assert.Equal(t, domain.RequestAccepted, row.Outcome)
				assert.NotEmpty(t, row.Payload, "the real payload is stored next to the tags")
			})
		}
	}
}

func TestTagsPipeline_RealFixtures_RoutingOnTag(t *testing.T) {
	t.Parallel()
	prod := domain.Rule{
		ID: "r-prod", Name: "prod", Action: domain.ActionDeliver,
		Match:               domain.Match{Conditions: []domain.Condition{{Field: "tag.env", Op: domain.OpEq, Value: "prod"}}},
		DestinationOverride: json.RawMessage(`{"chat_id":"-200"}`),
	}
	muteStaging := domain.Rule{
		ID: "r-mute", Name: "mute staging", Action: domain.ActionMute,
		Match: domain.Match{Conditions: []domain.Condition{{Field: "tag.env", Op: domain.OpIn, Values: []string{"staging", "dev"}}}},
	}
	for _, fx := range tagFixtures {
		t.Run(fx, func(t *testing.T) {
			t.Parallel()
			s := newRealStack(t, nil, prod, muteStaging)

			// env=prod hits the prod rule (its own destination).
			r := s.post(t, fx, "env=prod", nil)
			require.Equal(t, http.StatusAccepted, r.Code, r.Body)
			// env=staging is muted by tag.
			r2 := s.post(t, fx, "env=staging", nil)
			require.Equal(t, http.StatusOK, r2.Code, r2.Body)
			assert.Equal(t, "muted", r2.json(t)["status"])
			// No tag at all falls through to the default rule.
			r3 := s.post(t, fx, "", nil)
			require.Equal(t, http.StatusAccepted, r3.Code, r3.Body)

			byRule := map[string]domain.Delivery{}
			for _, d := range s.deliveries(t) {
				byRule[d.RuleName] = d
			}
			require.Contains(t, byRule, "prod")
			assert.JSONEq(t, `{"chat_id":"-200","parse_mode":"HTML"}`, string(byRule["prod"].Destination))
			require.Contains(t, byRule, "mute staging")
			assert.Equal(t, domain.DeliveryMuted, byRule["mute staging"].Status)
			require.Contains(t, byRule, "default")
			assert.JSONEq(t, `{"chat_id":"-100","parse_mode":"HTML"}`, string(byRule["default"].Destination))
			assert.True(t, strings.HasPrefix(byRule["prod"].Message, "env=prod "))
		})
	}
}

func TestTagsPipeline_RealFixtures_DedupeSeparation(t *testing.T) {
	t.Parallel()
	for _, fx := range tagFixtures {
		t.Run(fx, func(t *testing.T) {
			t.Parallel()
			s := newRealStack(t, nil)

			first := s.post(t, fx, "env=prod", nil)
			require.Equal(t, http.StatusAccepted, first.Code, first.Body)
			// The identical request (same tags) is a retry: deduplicated.
			again := s.post(t, fx, "env=prod", nil)
			require.Equal(t, http.StatusOK, again.Code, again.Body)
			assert.Equal(t, "duplicate", again.json(t)["status"])
			// Same alert, other tag value: its own delivery.
			other := s.post(t, fx, "env=staging", nil)
			require.Equal(t, http.StatusAccepted, other.Code, other.Body)
			// Tag by header equals tag by query (same effective set): a retry again.
			viaHeader := s.post(t, fx, "", map[string]string{"X-Alert-Relay-Tag-Env": "prod"})
			require.Equal(t, http.StatusOK, viaHeader.Code, viaHeader.Body)
			assert.Equal(t, "duplicate", viaHeader.json(t)["status"])
			// No tags: yet another identity.
			none := s.post(t, fx, "", nil)
			require.Equal(t, http.StatusAccepted, none.Code, none.Body)

			assert.Len(t, s.deliveries(t), 3, "prod, staging and untagged")
		})
	}
}

func TestTagsPipeline_RealFixtures_RepeatSuppressionIsTagAware(t *testing.T) {
	t.Parallel()
	for _, fx := range []string{"grafana/firing", "alertmanager/v4_firing"} {
		t.Run(fx, func(t *testing.T) {
			t.Parallel()
			s := newRealStack(t, func(e *domain.Endpoint) { e.RepeatSuppress = time.Hour })
			require.Equal(t, http.StatusAccepted, s.post(t, fx, "env=prod", nil).Code)
			// Same alert with env=staging is a different state: not suppressed.
			r := s.post(t, fx, "env=staging", nil)
			require.Equal(t, http.StatusAccepted, r.Code, r.Body)
			assert.Len(t, s.deliveries(t), 2)
		})
	}
}

func TestTagsPipeline_RealFixtures_TagsAreEscapedInTheMessage(t *testing.T) {
	t.Parallel()
	const evil = `<b>BOLD</b> <a href="http://evil.example">click</a> & "q"`
	for _, fx := range tagFixtures {
		t.Run(fx, func(t *testing.T) {
			t.Parallel()
			s := newRealStack(t, nil)
			r := s.post(t, fx, "env="+url.QueryEscape(evil), map[string]string{"X-Alert-Relay-Tag-Team": "<script>alert(1)</script>"})
			require.Equal(t, http.StatusAccepted, r.Code, r.Body)
			rows := s.deliveries(t)
			require.Len(t, rows, 1)
			msg := rows[0].Message
			assert.Contains(t, msg, "env=&lt;b&gt;BOLD&lt;/b&gt; &lt;a href=&quot;http://evil.example&quot;&gt;click&lt;/a&gt; &amp; &quot;q&quot; ")
			assert.Contains(t, msg, "team=&lt;script&gt;alert(1)&lt;/script&gt; ")
			for _, raw := range []string{"<b>BOLD", "<a href", "<script>"} {
				assert.NotContains(t, msg, raw)
			}
		})
	}
}

func TestTagsPipeline_BadTagsNeverRefuseARealAlert(t *testing.T) {
	t.Parallel()
	for _, fx := range tagFixtures {
		t.Run(fx, func(t *testing.T) {
			t.Parallel()
			s := newRealStack(t, nil)
			r := s.post(t, fx, "token=abc&password=x&1bad=y&a-b=z&env=&team=ok", map[string]string{"X-Alert-Relay-Tag-Authorization": "Bearer x"})
			require.Equal(t, http.StatusAccepted, r.Code, r.Body)
			assert.Equal(t, map[string]string{"team": "ok"}, s.requestRow(t, r).Tags)
			require.Len(t, s.deliveries(t), 1)
			assert.NotEmpty(t, s.metrics.drops())
		})
	}
}
