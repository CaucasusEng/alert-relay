package pipeline

import (
	"context"
	"errors"
	"fmt"

	"github.com/NoobforAl/alert-relay/internal/source"
)

// resolverParser is the production Parser: stage 1.
type resolverParser struct {
	resolver source.Resolver
}

// NewParser returns the parse stage. It asks the resolver for the parser of
// the endpoint's source (an explicit source always wins, "auto" runs
// detection), parses the body and maps source errors to the typed pipeline
// errors: source.ErrInvalidPayload becomes ErrInvalidPayload and
// source.ErrUnrecognized becomes ErrUnrecognized (the source error stays in the
// chain for logging). Any other resolver error is returned wrapped and the
// ingest handler answers 503 for it.
func NewParser(r source.Resolver) Parser { return &resolverParser{resolver: r} }

// Parse implements Parser.
func (p *resolverParser) Parse(_ context.Context, req Request) (Parsed, error) {
	src, det, err := p.resolver.Resolve(req.Endpoint.Source, source.Request{Header: req.Header, Body: req.Body})
	if err != nil {
		return Parsed{Detection: det}, mapSourceError("resolve source", err)
	}
	g, err := src.Parse(req.Body, req.Header)
	if err != nil {
		return Parsed{Detection: det}, mapSourceError("parse", err)
	}
	// The request time is the single reference of the ingest (log row, templates).
	if !req.ReceivedAt.IsZero() || g.ReceivedAt.IsZero() {
		g.ReceivedAt = req.ReceivedAt
	}
	if len(g.Alerts) == 0 {
		return Parsed{Detection: det}, fmt.Errorf("%w: the payload carries no alerts", ErrUnrecognized)
	}
	return Parsed{Group: g, Detection: det}, nil
}

func mapSourceError(stage string, err error) error {
	switch {
	case errors.Is(err, source.ErrInvalidPayload):
		return fmt.Errorf("%w: %s: %w", ErrInvalidPayload, stage, err)
	case errors.Is(err, source.ErrUnrecognized):
		return fmt.Errorf("%w: %s: %w", ErrUnrecognized, stage, err)
	default:
		return fmt.Errorf("pipeline: %s: %w", stage, err)
	}
}
