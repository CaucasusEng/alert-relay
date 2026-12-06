package source_test

import (
	"net/http"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
)

// The real parsers are used for detection tests; the fakes below exist only to
// build score situations the real sources cannot produce (ties, panics).

// fixedSource is a configurable fake: Detect returns score, Parse a stub group.
type fixedSource struct {
	name  domain.SourceKind
	score source.Confidence

	panicDetect bool
	panicParse  bool
	outcome     string
}

func (f fixedSource) Name() domain.SourceKind { return f.name }

func (f fixedSource) Detect(source.Request) (source.Confidence, bool) {
	if f.panicDetect {
		panic("boom in detect")
	}
	return f.score, f.score >= source.MinConfidence
}

func (f fixedSource) Parse([]byte, http.Header) (domain.AlertGroup, error) {
	if f.panicParse {
		panic("boom in parse with secret-body-text")
	}
	return newGroup(f.name, "fixed"), nil
}

func (fixedSource) SampleFixtures() []source.Fixture { return nil }

func (f fixedSource) DetectOutcome(source.Request) string { return f.outcome }

// guidedSource adds the optional Guided capability.
type guidedSource struct{ fixedSource }

func (guidedSource) SetupGuide(url string, _ domain.EndpointAuth) source.Guide {
	return source.Guide{Title: "guide for " + url}
}

func newGroup(name domain.SourceKind, format string) domain.AlertGroup {
	return domain.AlertGroup{
		Source:            name,
		Format:            format,
		Status:            domain.StatusFiring,
		GroupLabels:       map[string]string{},
		CommonLabels:      map[string]string{},
		CommonAnnotations: map[string]string{},
	}
}
