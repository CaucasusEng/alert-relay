package alertmanager

import (
	"embed"
	"net/http"

	"github.com/NoobforAl/alert-relay/internal/source"
)

// samples holds curated byte-for-byte copies of testdata/alertmanager/*.json
// (go:embed cannot reach the repository-level testdata directory). Refresh
// them with `make sync-samples`; a test enforces equality.
//
//go:embed samples/*.json
var samples embed.FS

// sampleSpec describes one embedded sample.
type sampleSpec struct {
	file        string // file name in samples/ and testdata/alertmanager/
	description string
}

// sampleSpecs is the curated list and order returned by SampleFixtures:
// firing, resolved and grouped are required by the source contract.
var sampleSpecs = []sampleSpec{
	{"v4_firing.json", "One firing alert with notification_reason and routeLabels (Alertmanager v0.34+)."},
	{"v4_resolved.json", "The same alert resolved: real endsAt, notification_reason \"all alerts resolved\"."},
	{"grouped.json", "Three alerts grouped by alertname: two firing and one resolved."},
	{"truncated.json", "max_alerts of 2 with 5 alerts: two included, truncatedAlerts 3."},
}

// SampleFixtures returns the embedded sample payloads with the headers a real
// Alertmanager adds: firing, resolved, grouped and truncated.
func (p *Parser) SampleFixtures() []source.Fixture {
	out := make([]source.Fixture, 0, len(sampleSpecs))
	for _, s := range sampleSpecs {
		body, err := samples.ReadFile("samples/" + s.file)
		if err != nil {
			// The embed pattern guarantees the files exist; a missing curated
			// file is caught by the package tests.
			continue
		}
		out = append(out, source.Fixture{
			Name:        "alertmanager/" + s.file[:len(s.file)-len(".json")],
			Description: s.description,
			Header:      sampleHeader(),
			Body:        body,
		})
	}
	return out
}

// sampleHeader returns the request headers of a real Alertmanager webhook
// (PAYLOADS 2). The User-Agent version is the release the fixtures were
// verified against.
func sampleHeader() http.Header {
	return http.Header{
		"Content-Type": {"application/json"},
		"User-Agent":   {"Alertmanager/0.35.1"},
	}
}
