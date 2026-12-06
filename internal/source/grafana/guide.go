package grafana

import (
	"fmt"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
)

// defaultSignatureHeader is the header Grafana signs with unless the contact
// point overrides it (hmacConfig.header).
const defaultSignatureHeader = "X-Grafana-Alerting-Signature"

// restrictedHeaders are the names Grafana rejects in a contact point's Extra
// Headers (PAYLOADS 1.3), lower-cased.
var restrictedHeaders = map[string]bool{
	"host": true, "accept-encoding": true, "accept-charset": true, "content-encoding": true,
	"content-length": true, "authorization": true, "user-agent": true, "transfer-encoding": true,
	"connection": true, "upgrade": true, "trailer": true, "te": true, "proxy-authorization": true,
	"proxy-authenticate": true, "cookie": true, "set-cookie": true, "referer": true, "origin": true,
	"x-forwarded-for": true, "x-real-ip": true, "via": true, "forwarded": true, "expect": true,
	"keep-alive": true, "date": true, "max-forwards": true,
}

// SetupGuide implements source.Guided: how to create a Grafana webhook
// contact point that posts to url with the given ingest authentication. The
// UI steps are canonical; the snippet is a provisioning file (credentials sit
// under settings, which Grafana encrypts on import). Every secret is the
// literal source.SecretPlaceholder.
func (p *Parser) SetupGuide(url string, auth domain.EndpointAuth) source.Guide {
	steps := []string{
		"In Grafana open Alerting > Contact points > Add contact point.",
		"Integration: Webhook. URL: " + url,
	}
	var authLines []string // provisioning settings lines (4 spaces deeper than "settings:")
	switch auth.Mode {
	case domain.AuthBearer:
		steps = append(steps,
			"Optional Webhook settings > Authorization Header: Scheme Bearer, Credentials "+source.SecretPlaceholder+".")
		authLines = []string{
			"authorization_scheme: Bearer",
			"authorization_credentials: " + source.YAMLQuote(source.SecretPlaceholder),
		}
	case domain.AuthBasic:
		user := auth.Username
		if user == "" {
			user = "<USERNAME>"
		}
		steps = append(steps, fmt.Sprintf(
			"Optional Webhook settings > HTTP Basic Authentication: Username %s, Password %s.", user, source.SecretPlaceholder))
		authLines = []string{
			"username: " + source.YAMLQuote(user),
			"password: " + source.YAMLQuote(source.SecretPlaceholder),
		}
	case domain.AuthHeader:
		name := auth.HeaderName
		if name == "" {
			name = "<HEADER_NAME>"
		}
		steps = append(steps, fmt.Sprintf(
			"Optional Webhook settings > Extra Headers (Grafana 12.0 or later): add header %s with value %s.",
			name, source.SecretPlaceholder))
		if restrictedHeaders[strings.ToLower(name)] {
			steps = append(steps, fmt.Sprintf(
				"Warning: Grafana rejects %s as an extra header name. Use a custom header name or the bearer mode instead.", name))
		}
		authLines = []string{
			"headers:",
			"  " + source.YAMLQuote(name) + ": " + source.YAMLQuote(source.SecretPlaceholder),
		}
	case domain.AuthHMAC:
		sig := auth.SignatureHeader
		if sig == "" {
			sig = defaultSignatureHeader
		}
		steps = append(steps, fmt.Sprintf(
			"Optional Webhook settings > HMAC Signature (Grafana 12.0 or later): Secret %s, Header %s.",
			source.SecretPlaceholder, sig))
		authLines = []string{
			"hmacConfig:",
			"  secret: " + source.YAMLQuote(source.SecretPlaceholder),
			"  header: " + source.YAMLQuote(sig),
		}
		if auth.TimestampHeader != "" {
			steps = append(steps, fmt.Sprintf(
				"Set the HMAC Timestamp Header to %s so requests carry a timestamp and replays are rejected.", auth.TimestampHeader))
			authLines = append(authLines, "  timestampHeader: "+source.YAMLQuote(auth.TimestampHeader))
		} else {
			steps = append(steps,
				"Without a Timestamp Header there is no replay protection (Grafana's design); setting one is recommended.")
		}
	default:
		steps = append(steps, "Leave the authorization settings empty: this endpoint has no authentication configured.")
	}
	steps = append(steps,
		"Click Test to send a test notification, then Save contact point.",
		"Add the contact point to a notification policy (Alerting > Notification policies) so alerts reach it.")

	var b strings.Builder
	b.WriteString("apiVersion: 1\n")
	b.WriteString("contactPoints:\n")
	b.WriteString("  - orgId: 1\n")
	b.WriteString("    name: alert-relay\n")
	b.WriteString("    receivers:\n")
	b.WriteString("      - uid: alert-relay-webhook\n")
	b.WriteString("        type: webhook\n")
	b.WriteString("        settings:\n")
	b.WriteString("          url: " + source.YAMLQuote(url) + "\n")
	b.WriteString("          httpMethod: POST\n")
	for _, l := range authLines {
		b.WriteString("          " + l + "\n")
	}

	return source.Guide{
		Title: "Grafana webhook contact point",
		Steps: steps,
		Snippets: []source.Snippet{{
			Title:    "Provisioning file (provisioning/alerting/alert-relay.yaml)",
			Language: "yaml",
			Content:  b.String(),
		}},
	}
}
