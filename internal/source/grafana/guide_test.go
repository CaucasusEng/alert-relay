package grafana_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		{Name: "header_restricted", Auth: domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "Authorization"}, WantSecret: true},
		{Name: "hmac", Auth: domain.EndpointAuth{Mode: domain.AuthHMAC}, WantSecret: true},
		{Name: "hmac_timestamp", Auth: domain.EndpointAuth{
			Mode: domain.AuthHMAC, SignatureHeader: "X-Relay-Signature", TimestampHeader: "X-Relay-Timestamp",
			ReplayWindow: 5 * time.Minute,
		}, WantSecret: true},
		{Name: "none", Auth: domain.EndpointAuth{}},
	}, parseYAML)
}

// provisioned decodes the provisioning snippet of the guide and returns the
// webhook receiver's settings.
func provisioned(t *testing.T, auth domain.EndpointAuth, url string) map[string]any {
	t.Helper()
	g := newParser().SetupGuide(url, auth)
	require.Len(t, g.Snippets, 1)
	var doc struct {
		APIVersion    int `yaml:"apiVersion"`
		ContactPoints []struct {
			OrgID     int    `yaml:"orgId"`
			Name      string `yaml:"name"`
			Receivers []struct {
				UID      string         `yaml:"uid"`
				Type     string         `yaml:"type"`
				Settings map[string]any `yaml:"settings"`
			} `yaml:"receivers"`
		} `yaml:"contactPoints"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(g.Snippets[0].Content), &doc))
	require.Equal(t, 1, doc.APIVersion)
	require.Len(t, doc.ContactPoints, 1)
	require.Len(t, doc.ContactPoints[0].Receivers, 1)
	r := doc.ContactPoints[0].Receivers[0]
	assert.Equal(t, "webhook", r.Type)
	assert.NotEmpty(t, r.UID)
	return r.Settings
}

// TestSetupGuide_KeysMatchGrafana pins the provisioning keys to the ones
// verified in PAYLOADS 1.3 (grafana/alerting receivers/webhook/v1 config.go and
// the file-provisioning docs).
func TestSetupGuide_KeysMatchGrafana(t *testing.T) {
	t.Parallel()
	const secret = source.SecretPlaceholder

	s := provisioned(t, domain.EndpointAuth{Mode: domain.AuthBearer}, guideURL)
	assert.Equal(t, map[string]any{
		"url": guideURL, "httpMethod": "POST", "authorization_scheme": "Bearer", "authorization_credentials": secret,
	}, s)

	s = provisioned(t, domain.EndpointAuth{Mode: domain.AuthBasic, Username: "relay"}, guideURL)
	assert.Equal(t, map[string]any{
		"url": guideURL, "httpMethod": "POST", "username": "relay", "password": secret,
	}, s)

	s = provisioned(t, domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "X-Relay-Token"}, guideURL)
	assert.Equal(t, map[string]any{
		"url": guideURL, "httpMethod": "POST", "headers": map[string]any{"X-Relay-Token": secret},
	}, s)

	s = provisioned(t, domain.EndpointAuth{Mode: domain.AuthHMAC}, guideURL)
	assert.Equal(t, map[string]any{
		"url": guideURL, "httpMethod": "POST",
		"hmacConfig": map[string]any{"secret": secret, "header": "X-Grafana-Alerting-Signature"},
	}, s)

	s = provisioned(t, domain.EndpointAuth{
		Mode: domain.AuthHMAC, SignatureHeader: "X-Sig", TimestampHeader: "X-Ts",
	}, guideURL)
	assert.Equal(t, map[string]any{
		"url": guideURL, "httpMethod": "POST",
		"hmacConfig": map[string]any{"secret": secret, "header": "X-Sig", "timestampHeader": "X-Ts"},
	}, s)

	s = provisioned(t, domain.EndpointAuth{}, guideURL)
	assert.Equal(t, map[string]any{"url": guideURL, "httpMethod": "POST"}, s)
}

func TestSetupGuide_QuotesHostileValues(t *testing.T) {
	t.Parallel()
	url := "https://relay.example.com/webhook/x/it's?a=b&c: d #e"
	s := provisioned(t, domain.EndpointAuth{Mode: domain.AuthBasic, Username: "o'brien: #1"}, url)
	assert.Equal(t, url, s["url"])
	assert.Equal(t, "o'brien: #1", s["username"])
}

func TestSetupGuide_RestrictedHeaderWarning(t *testing.T) {
	t.Parallel()
	for name, warn := range map[string]bool{
		"Authorization": true, "user-agent": true, "X-Forwarded-For": true, "X-Relay-Token": false, "": false,
	} {
		g := newParser().SetupGuide(guideURL, domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: name})
		text := strings.Join(g.Steps, "\n")
		assert.Equal(t, warn, strings.Contains(text, "Warning: Grafana rejects"), name)
	}
}

func TestSetupGuide_HMACReplayAdvice(t *testing.T) {
	t.Parallel()
	without := strings.Join(newParser().SetupGuide(guideURL, domain.EndpointAuth{Mode: domain.AuthHMAC}).Steps, "\n")
	assert.Contains(t, without, "no replay protection")
	with := strings.Join(newParser().SetupGuide(guideURL,
		domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Ts"}).Steps, "\n")
	assert.NotContains(t, with, "no replay protection")
	assert.Contains(t, with, "X-Ts")
}

func TestSetupGuide_NeverContainsSecrets(t *testing.T) {
	t.Parallel()
	for _, mode := range []domain.AuthMode{domain.AuthBasic, domain.AuthBearer, domain.AuthHeader, domain.AuthHMAC, ""} {
		g := newParser().SetupGuide(guideURL, domain.EndpointAuth{Mode: mode, Username: "u", HeaderName: "X-H"})
		text := source.FormatGuide(g)
		assert.Equal(t, mode != "", strings.Contains(text, source.SecretPlaceholder), "mode %q", mode)
	}
}

func TestSetupGuide_IsRegisteredCapability(t *testing.T) {
	t.Parallel()
	var _ source.Guided = newParser()
}
