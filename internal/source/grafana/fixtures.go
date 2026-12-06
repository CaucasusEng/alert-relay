package grafana

import (
	"embed"
	"net/http"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/source"
)

// samples holds curated byte-for-byte copies of testdata/grafana/*.json
// (go:embed cannot reach the repository-level testdata directory). Refresh
// them with `make sync-samples`; a test enforces equality.
//
//go:embed samples/*.json
var samples embed.FS

// sampleSpec describes one embedded sample.
type sampleSpec struct {
	file        string // file name in samples/ and testdata/grafana/
	description string
	legacy      bool // legacy payloads carry no verified User-Agent
}

// sampleSpecs is the curated list and order returned by SampleFixtures:
// firing, resolved and grouped are required by the source contract.
var sampleSpecs = []sampleSpec{
	{"firing.json", "One firing alert with values, ruleUID and per-alert orgId.", false},
	{"resolved.json", "The same alert resolved: real endsAt, state ok.", false},
	{"grouped.json", "Three alerts grouped by alertname: two firing and one resolved.", false},
	{"multi_alert.json", "Three different rules firing, grouped by grafana_folder.", false},
	{"truncated.json", "maxAlerts of 2 with 5 alerts: two included, truncatedAlerts 3.", false},
	{"full.json", "Every optional field populated: dashboard, panel and silence URLs, values and valueString.", false},
	{"minimal.json", "Lenient-parsing case: values null, empty URLs, no ruleUID, no per-alert orgId.", false},
	{"legacy.json", "Legacy dashboard-alerting payload (Grafana 10.x and earlier): a single alert, no alerts array.", true},
}

// SampleFixtures returns the embedded sample payloads with the headers a real
// Grafana adds: firing, resolved, grouped, multi_alert, truncated, full,
// minimal and legacy.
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
			Name:        "grafana/" + strings.TrimSuffix(s.file, ".json"),
			Description: s.description,
			Header:      sampleHeader(s.legacy),
			Body:        body,
		})
	}
	return out
}

// sampleHeader returns the request headers of a real Grafana webhook
// (PAYLOADS 1). The legacy notifier's User-Agent is not verified, so legacy
// samples carry only the content type.
func sampleHeader(legacy bool) http.Header {
	h := http.Header{"Content-Type": {"application/json"}}
	if !legacy {
		h.Set("User-Agent", "Grafana")
	}
	return h
}
