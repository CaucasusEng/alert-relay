package alertmanager

import (
	"strings"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
)

var _ source.Guided = (*Parser)(nil)

// secretStep tells the operator to substitute the one-time secret.
const secretStep = "Replace " + source.SecretPlaceholder + " with the endpoint secret."

// SetupGuide implements source.Guided: the receivers YAML that makes
// Alertmanager post to url with the given ingest authentication. Alertmanager
// supports basic auth, an Authorization header and static custom headers; it
// has no HMAC signing (PAYLOADS 2.4), so the hmac mode yields a guide with an
// explanation and no snippet. Every secret is the literal
// source.SecretPlaceholder.
func (p *Parser) SetupGuide(url string, auth domain.EndpointAuth) source.Guide {
	steps := []string{
		"Add the receiver below to the receivers section of alertmanager.yml and route alerts to it (merge it into your existing route tree).",
	}

	var httpConfig []string // lines under "http_config:", already indented
	switch auth.Mode {
	case domain.AuthBearer:
		steps = append(steps, secretStep)
		httpConfig = []string{
			"authorization:",
			"  type: Bearer",
			"  credentials: " + source.YAMLQuote(source.SecretPlaceholder),
		}
	case domain.AuthBasic:
		user := auth.Username
		if user == "" {
			user = "<USERNAME>"
		}
		steps = append(steps, secretStep)
		httpConfig = []string{
			"basic_auth:",
			"  username: " + source.YAMLQuote(user),
			"  password: " + source.YAMLQuote(source.SecretPlaceholder),
		}
	case domain.AuthHeader:
		name := auth.HeaderName
		if name == "" {
			name = "<HEADER_NAME>"
		}
		steps = append(steps, secretStep)
		httpConfig = []string{
			"http_headers:",
			"  " + source.YAMLQuote(name) + ":",
			"    secrets: [" + source.YAMLQuote(source.SecretPlaceholder) + "]",
		}
	case domain.AuthHMAC:
		return source.Guide{
			Title: "Alertmanager receiver",
			Steps: []string{
				"Alertmanager cannot sign requests: webhook_config has no HMAC option.",
				"Change this endpoint's authentication to bearer, basic or header, or use Grafana as the sender.",
			},
		}
	default:
		steps = append(steps, "This endpoint has no authentication configured; the receiver below sends no credentials.")
	}
	steps = append(steps,
		"Validate with amtool check-config alertmanager.yml, then reload Alertmanager (SIGHUP or POST /-/reload).",
		"A 4xx answer from this relay (for example a wrong secret) makes Alertmanager drop that notification; only 5xx and network errors are retried.")

	var b strings.Builder
	b.WriteString("receivers:\n")
	b.WriteString("  - name: alert-relay\n")
	b.WriteString("    webhook_configs:\n")
	b.WriteString("      - url: " + source.YAMLQuote(url) + "\n")
	b.WriteString("        send_resolved: true\n")
	b.WriteString("        max_alerts: 0\n")
	if len(httpConfig) > 0 {
		b.WriteString("        http_config:\n")
		for _, l := range httpConfig {
			b.WriteString("          " + l + "\n")
		}
	}
	b.WriteString("route:\n")
	b.WriteString("  receiver: alert-relay\n")
	b.WriteString("  group_by: ['alertname']\n")

	return source.Guide{
		Title: "Alertmanager receiver",
		Steps: steps,
		Snippets: []source.Snippet{{
			Title:    "alertmanager.yml (receivers and route)",
			Language: "yaml",
			Content:  b.String(),
		}},
	}
}
