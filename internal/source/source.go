// Package source defines the input-side extension point.
package source

import (
	"errors"
	"net/http"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Parse errors. Parsers wrap these with %w and a short, secret-free reason.
var (
	// ErrInvalidPayload: the body is not valid JSON, is empty, or is not an object.
	ErrInvalidPayload = errors.New("source: invalid payload")
	// ErrUnrecognized: valid JSON, but it matches no alert shape this parser
	// understands (for example a custom payload template).
	ErrUnrecognized = errors.New("source: unrecognized payload shape")
)

// Confidence is a detection score in [0,100]. 0 = "not this source".
type Confidence int

// MinConfidence is the lowest score for which Detect may return ok=true.
const MinConfidence Confidence = 50

// Request is what Detect sees. It is read-only; Probe is built once by the
// registry so that N sources do not each decode the body.
type Request struct {
	Header http.Header
	Body   []byte
	Probe  Probe
}

// Probe is a cheap, lenient, read-only view of the top-level JSON object.
// Every method is safe on invalid JSON (returns the zero answer).
type Probe interface {
	Valid() bool                      // body decoded as a JSON object
	Has(key string) bool              // top-level key present, whatever its value (including null)
	String(key string) (string, bool) // top-level string value
	IsNumber(key string) bool
	IsArray(key string) bool
	// AnyAlertHasKey reports whether any of the first 5 elements of "alerts"
	// is an object that contains any of keys (presence, not value).
	AnyAlertHasKey(keys ...string) bool
}

// Fixture is a sample payload shipped by a source. It feeds the preview
// endpoint, the setup UI and the parser tests. Bodies are embedded (go:embed)
// in the source package from samples/, a curated byte-for-byte copy of files in
// the repository-level testdata/ directory (a test enforces equality).
type Fixture struct {
	Name        string // "<source>/<file stem>", e.g. "alertmanager/v4_firing"
	Description string
	Header      http.Header // headers a real sender would add (User-Agent, ...)
	Body        []byte
}

// Source is one input format.
type Source interface {
	// Name is the stable kind used in URLs, DB rows and metric labels.
	Name() domain.SourceKind
	// Detect scores how likely req is in this source's format.
	// ok is true iff score >= MinConfidence. Detect must be cheap and pure.
	Detect(req Request) (score Confidence, ok bool)
	// Parse converts a body into the normalized model. It is lenient (unknown or
	// missing fields never fail) and strict in its output (maps non-nil,
	// zero EndsAt for "not ended", Status set on group and alerts).
	// It returns ErrInvalidPayload or ErrUnrecognized (wrapped) on failure and
	// never panics. h may be nil.
	Parse(body []byte, h http.Header) (domain.AlertGroup, error)
	// SampleFixtures returns at least: firing, resolved, grouped.
	SampleFixtures() []Fixture
}

// Snippet is one copyable block of a setup guide.
type Snippet struct {
	Title    string
	Language string // "yaml", "json", "text"
	Content  string // may contain the literal placeholder <SECRET>
}

// Guide is the user-facing setup text of a source.
type Guide struct {
	Title    string
	Steps    []string
	Snippets []Snippet
}

// Guided is an optional capability: a source that can explain how to point the
// sender at an endpoint. url is the full webhook URL; the guide must use the
// literal placeholder <SECRET> wherever the secret belongs.
type Guided interface {
	SetupGuide(url string, auth domain.EndpointAuth) Guide
}

// Candidate is one detection score, kept for the delivery log.
type Candidate struct {
	Source domain.SourceKind
	Score  Confidence
}

// Detection is the registry's decision for one request.
type Detection struct {
	Source     domain.SourceKind // the parser that will run
	Outcome    string            // "explicit" | "grafana" | "alertmanager" | ... | "ambiguous" | "fallback"
	Score      Confidence        // winning score (0 for explicit/fallback)
	Candidates []Candidate       // all sources that returned ok, descending
}

// Resolver picks the parser for a request. The explicit endpoint source always
// wins; "auto" runs detection (section 14).
type Resolver interface {
	Resolve(requested domain.SourceKind, req Request) (Source, Detection, error)
	Get(name domain.SourceKind) (Source, bool)
	Names() []domain.SourceKind
}
