// Package service holds the use cases behind the admin JSON API: endpoints,
// secrets, connections, rules, preview, setup guides, test sends, delivery and
// request logs, meta and system status. It validates input with the real
// provider, source, render and routing packages and never talks HTTP.
//
// Concurrency: Service is stateless apart from its injected collaborators, which
// are themselves safe for concurrent use, so it is safe for concurrent use.
package service

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// MaxRulesPerEndpoint is the rule cap.
const MaxRulesPerEndpoint = 100

// QueueState is the part of the queue engine the service reads.
type QueueState interface {
	Depth() int64
	Healthy() bool
	Wake()
}

// Invalidator drops cached endpoint data of the ingest handler.
// ingest.Handler satisfies it.
type Invalidator interface {
	InvalidateEndpoint(id string)
	InvalidateAll()
}

// Limits are the configured limits shown by /meta and used for validation.
type Limits struct {
	MaxBodyBytes     int
	MaxTemplateBytes int
	MaxAlerts        int
}

// BuildInfo is shown by /meta and /system/status.
type BuildInfo struct {
	Version   string
	Commit    string
	GoVersion string
}

// Deps wires a Service. Store, Box, Providers, Sources, Engine, Router and
// Pipeline are required; the rest is optional.
type Deps struct {
	Store     store.Store
	Box       secrets.Box
	Providers provider.Registry
	Sources   source.Resolver
	Engine    render.Engine
	// Router resolves rules for preview (the same router the pipeline uses).
	Router pipeline.Router
	// Pipeline runs test sends (pipeline.Request.Test = true).
	Pipeline pipeline.Pipeline
	// Queue provides backpressure and worker health; nil disables both.
	Queue QueueState
	// Ingest is told to drop cached endpoints after every change; nil disables.
	Ingest Invalidator
	Logger *slog.Logger
	// Now is the clock (default time.Now).
	Now func() time.Time
	// DefaultLocation is render.timezone (nil = UTC).
	DefaultLocation *time.Location
	// OwnerID owns created rows (default domain.DefaultOwnerID).
	OwnerID string
	// MaxQueueDepth is queue.max_depth; test sends are refused at or above it.
	MaxQueueDepth int64
	Limits        Limits
	Build         BuildInfo
	// StartedAt is the process start (uptime in /system/status).
	StartedAt time.Time
}

// Service implements the admin use cases.
type Service struct {
	d   Deps
	log *slog.Logger
	// dests caches destination-picker listings (destinations.go).
	dests destCache
}

// New validates deps and builds the service.
func New(d Deps) (*Service, error) {
	switch {
	case d.Store == nil:
		return nil, errors.New("service: Store is required")
	case d.Box == nil:
		return nil, errors.New("service: Box is required")
	case d.Providers == nil:
		return nil, errors.New("service: Providers is required")
	case d.Sources == nil:
		return nil, errors.New("service: Sources is required")
	case d.Engine == nil:
		return nil, errors.New("service: Engine is required")
	case d.Router == nil:
		return nil, errors.New("service: Router is required")
	case d.Pipeline == nil:
		return nil, errors.New("service: Pipeline is required")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.OwnerID == "" {
		d.OwnerID = domain.DefaultOwnerID
	}
	s := &Service{d: d, log: d.Logger}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.log = s.log.With(slog.String("component", "service"))
	return s, nil
}

func (s *Service) now() time.Time { return s.d.Now().UTC() }

func (s *Service) invalidate(id string) {
	if s.d.Ingest != nil {
		s.d.Ingest.InvalidateEndpoint(id)
	}
}

// newEndpointID returns a 128-bit random hex id (it is part of the public URL).
func newEndpointID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate endpoint id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// newSecretValue returns 32 random bytes as 43 characters of base64url.
func newSecretValue() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func hintOf(secret string) string {
	if len(secret) <= 4 {
		return secret
	}
	return secret[len(secret)-4:]
}

// seal encrypts plain for one row/column with the active key and the row-bound AAD.
func (s *Service) seal(plain, table, column, rowID string) (domain.EncryptedSecret, error) {
	keyID, blob, err := s.d.Box.Seal([]byte(plain), secrets.SecretAAD(table, column, rowID))
	if err != nil {
		return domain.EncryptedSecret{}, fmt.Errorf("seal secret: %w", err)
	}
	return domain.EncryptedSecret{KeyID: keyID, Blob: blob}, nil
}

func (s *Service) open(enc domain.EncryptedSecret, table, column, rowID string) (secrets.Secret, error) {
	plain, err := s.d.Box.Open(enc.KeyID, enc.Blob, secrets.SecretAAD(table, column, rowID))
	if err != nil {
		return "", fmt.Errorf("open secret: %w", err)
	}
	return secrets.Secret(plain), nil
}

// rfc3339 formats t as RFC 3339 UTC; the zero time is "".
func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// rfc3339Ptr is rfc3339 for nullable JSON fields.
func rfc3339Ptr(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	v := rfc3339(t)
	return &v
}
