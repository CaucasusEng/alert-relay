package alertmanager_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/sourcetest"
)

const guideURL = "https://relay.example.com/webhook/telegram/5f0c9a1e7b3d4c28a6e1b9d04f7a3c55"

func parseYAML(b []byte) error {
	var v any
	return yaml.Unmarshal(b, &v)
}

func TestSetupGuide_Golden(t *testing.T) {
	t.Parallel()
	sourcetest.CheckGuide(t, newParser(), guideURL, filepath.Join("testdata", "golden"), *update, []sourcetest.GuideCase{
		{Name: "bearer", Auth: domain.EndpointAuth{Mode: domain.AuthBearer}, WantSecret: true},
		{Name: "basic", Auth: domain.EndpointAuth{Mode: domain.AuthBasic, Username: "relay"}, WantSecret: true},
		{Name: "header", Auth: domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "X-Relay-Token"}, WantSecret: true},
		// Alertmanager cannot sign requests: the guide explains it, no snippet.
		{Name: "hmac", Auth: domain.EndpointAuth{Mode: domain.AuthHMAC}},
		{Name: "none", Auth: domain.EndpointAuth{}},
	}, parseYAML)
}

// receiver decodes the guide snippet and returns the webhook_config and the route.
func receiver(t *testing.T, auth domain.EndpointAuth, url string) (cfg map[string]any, route map[string]any) {
	t.Helper()
	g := newParser().SetupGuide(url, auth)
	require.Len(t, g.Snippets, 1)
	var doc struct {
		Receivers []struct {
			Name           string           `yaml:"name"`
			WebhookConfigs []map[string]any `yaml:"webhook_configs"`
		} `yaml:"receivers"`
		Route map[string]any `yaml:"route"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(g.Snippets[0].Content), &doc))
	require.Len(t, doc.Receivers, 1)
	assert.Equal(t, "alert-relay", doc.Receivers[0].Name)
	require.Len(t, doc.Receivers[0].WebhookConfigs, 1)
	return doc.Receivers[0].WebhookConfigs[0], doc.Route
}

// TestSetupGuide_KeysMatchAlertmanager pins the snippet keys to the
// webhook_config options verified in PAYLOADS 2.3 and 2.4.
func TestSetupGuide_KeysMatchAlertmanager(t *testing.T) {
	t.Parallel()
	const secret = source.SecretPlaceholder
	base := func(httpConfig map[string]any) map[string]any {
		m := map[string]any{"url": guideURL, "send_resolved": true, "max_alerts": 0}
		if httpConfig != nil {
			m["http_config"] = httpConfig
		}
		return m
	}

	cfg, route := receiver(t, domain.EndpointAuth{Mode: domain.AuthBearer}, guideURL)
	assert.Equal(t, base(map[string]any{"authorization": map[string]any{"type": "Bearer", "credentials": secret}}), cfg)
	assert.Equal(t, map[string]any{"receiver": "alert-relay", "group_by": []any{"alertname"}}, route)

	cfg, _ = receiver(t, domain.EndpointAuth{Mode: domain.AuthBasic, Username: "relay"}, guideURL)
	assert.Equal(t, base(map[string]any{"basic_auth": map[string]any{"username": "relay", "password": secret}}), cfg)

	cfg, _ = receiver(t, domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "X-Relay-Token"}, guideURL)
	assert.Equal(t, base(map[string]any{"http_headers": map[string]any{
		"X-Relay-Token": map[string]any{"secrets": []any{secret}},
	}}), cfg)

	cfg, _ = receiver(t, domain.EndpointAuth{}, guideURL)
	assert.Equal(t, base(nil), cfg)
}

func TestSetupGuide_HMACIsExplainedNotSupported(t *testing.T) {
	t.Parallel()
	g := newParser().SetupGuide(guideURL, domain.EndpointAuth{Mode: domain.AuthHMAC})
	assert.Empty(t, g.Snippets)
	assert.Contains(t, strings.Join(g.Steps, "\n"), "no HMAC")
	assert.NotContains(t, source.FormatGuide(g), source.SecretPlaceholder)
}

func TestSetupGuide_QuotesHostileValues(t *testing.T) {
	t.Parallel()
	url := "https://relay.example.com/webhook/x/it's?a=b&c: d #e"
	cfg, _ := receiver(t, domain.EndpointAuth{Mode: domain.AuthBasic, Username: "o'brien: #1"}, url)
	assert.Equal(t, url, cfg["url"])
	hc, ok := cfg["http_config"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "o'brien: #1", hc["basic_auth"].(map[string]any)["username"])
}

func TestSetupGuide_WarnsAbout4xx(t *testing.T) {
	t.Parallel()
	g := newParser().SetupGuide(guideURL, domain.EndpointAuth{Mode: domain.AuthBearer})
	assert.Contains(t, strings.Join(g.Steps, "\n"), "4xx")
}
