package source

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Detection outcomes that are not a source name. A detected
// source reports its own name (or an OutcomeNamer refinement) instead.
const (
	// OutcomeExplicit: the endpoint named its source; no detection ran.
	OutcomeExplicit = "explicit"
	// OutcomeAmbiguous: two or more sources scored within the ambiguity margin.
	OutcomeAmbiguous = "ambiguous"
	// OutcomeFallback: no source reached MinConfidence.
	OutcomeFallback = "fallback"
)

// DefaultAmbiguityMargin is the score lead the best candidate needs over the
// runner-up to win outright.
const DefaultAmbiguityMargin Confidence = 20

// Resolve picks the parser for req. An explicit requested source
// always wins and runs no detection. For domain.SourceAuto (or an empty
// requested kind) every registered source scores the request:
//
//   - not a JSON object: ErrInvalidPayload (wrapped);
//   - no candidate at or above MinConfidence: the fallback parser,
//     Outcome "fallback";
//   - two or more candidates whose best two scores differ by less than the
//     ambiguity margin: the fallback parser, Outcome "ambiguous";
//   - otherwise the best candidate, Outcome = its name.
//
// The fallback and ambiguous outcomes log at warn, every outcome logs the
// candidates at debug. An unknown explicit name returns ErrUnknownSource.
// req.Probe is built from req.Body when nil. Resolve never panics: a panicking
// Detect scores 0.
func (r *Registry) Resolve(requested domain.SourceKind, req Request) (Source, Detection, error) {
	if requested != domain.SourceAuto && requested != "" {
		s, ok := r.Get(requested)
		if !ok {
			return nil, Detection{}, fmt.Errorf("%w: %q", ErrUnknownSource, string(requested))
		}
		return s, Detection{Source: requested, Outcome: OutcomeExplicit}, nil
	}

	if req.Probe == nil {
		req.Probe = NewProbe(req.Body)
	}
	if !req.Probe.Valid() {
		// Reuse CheckObject for a precise, payload-free reason.
		_, err := CheckObject(req.Body)
		if err == nil {
			err = fmt.Errorf("%w: not a JSON object", ErrInvalidPayload)
		}
		return nil, Detection{}, err
	}

	type scored struct {
		e     *entry
		score Confidence
	}
	var cands []scored
	for _, e := range r.snapshot() {
		if score, ok := e.safe.Detect(req); ok {
			cands = append(cands, scored{e: e, score: score})
		}
	}
	// Sorted by name already; a stable sort by score keeps the name tie-break.
	slices.SortStableFunc(cands, func(a, b scored) int { return int(b.score) - int(a.score) })

	det := Detection{Candidates: make([]Candidate, 0, len(cands))}
	for _, c := range cands {
		det.Candidates = append(det.Candidates, Candidate{Source: c.e.safe.Name(), Score: c.score})
	}
	r.log.Debug("source detection candidates", "candidates", formatCandidates(det.Candidates))

	if len(cands) == 0 {
		return r.fallbackResult(det, OutcomeFallback, 0)
	}
	if len(cands) >= 2 && cands[0].score-cands[1].score < r.margin {
		return r.fallbackResult(det, OutcomeAmbiguous, cands[0].score)
	}
	win := cands[0]
	det.Source = win.e.safe.Name()
	det.Score = win.score
	det.Outcome = string(det.Source)
	if n, ok := win.e.orig.(OutcomeNamer); ok {
		if o := safeOutcome(n, req); o != "" {
			det.Outcome = o
		}
	}
	return win.e.safe, det, nil
}

// fallbackResult finishes a fallback or ambiguous decision.
func (r *Registry) fallbackResult(det Detection, outcome string, score Confidence) (Source, Detection, error) {
	fb := r.fallbackSource()
	if fb == nil {
		return nil, Detection{}, fmt.Errorf("%w: no source matched and no fallback parser is registered", ErrUnrecognized)
	}
	det.Source = fb.Name()
	det.Outcome = outcome
	det.Score = score
	r.log.Warn("source detection did not pick a clear winner",
		"outcome", outcome,
		"source", string(det.Source),
		"candidates", formatCandidates(det.Candidates))
	return fb, det, nil
}

// safeOutcome calls DetectOutcome and swallows a panic (the refinement is
// cosmetic; the plain source name is used instead).
func safeOutcome(n OutcomeNamer, req Request) (out string) {
	defer func() {
		if recover() != nil {
			out = ""
		}
	}()
	return n.DetectOutcome(req)
}

func formatCandidates(cs []Candidate) string {
	parts := make([]string, len(cs))
	for i, c := range cs {
		parts[i] = string(c.Source) + "=" + strconv.Itoa(int(c.Score))
	}
	return strings.Join(parts, ",")
}

// NewRequest builds a Request from the headers and body of an ingest request,
// with its Probe prepared. It is a convenience for callers and tests; the
// registry builds a missing Probe itself.
func NewRequest(h http.Header, body []byte) Request {
	return Request{Header: h, Body: body, Probe: NewProbe(body)}
}
