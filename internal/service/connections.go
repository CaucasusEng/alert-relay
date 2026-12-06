package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	maxConnectionConfigBytes = 4096
	maxConnectionSecretLen   = 512
	verifyTimeout            = 15 * time.Second
	maxVerifyMessageLen      = 200
)

// secretFormats holds the credential format per provider. A provider
// without an entry accepts any non-empty secret of at most 512 bytes.
var secretFormats = map[string]*regexp.Regexp{
	"telegram": regexp.MustCompile(`^\d{5,}:[A-Za-z0-9_-]{30,}$`),
}

// ConnectionCreate is the body of POST /api/v1/connections.
type ConnectionCreate struct {
	Provider string          `json:"provider"`
	Name     string          `json:"name"`
	Secret   string          `json:"secret"`
	Config   json.RawMessage `json:"config"`
}

// ConnectionPatch is the body of PATCH /api/v1/connections/{id}.
type ConnectionPatch struct {
	Name   *string         `json:"name"`
	Config json.RawMessage `json:"config"`
}

// ConnectionView is the connection object of the API. The secret never appears.
type ConnectionView struct {
	ID         string          `json:"id"`
	Provider   string          `json:"provider"`
	Name       string          `json:"name"`
	Config     json.RawMessage `json:"config"`
	SecretHint string          `json:"secret_hint"`
	CreatedAt  string          `json:"created_at"`
	UpdatedAt  string          `json:"updated_at"`
}

// VerifyResult is the body of POST /api/v1/connections/{id}/verify.
type VerifyResult struct {
	OK      bool   `json:"ok"`
	Info    string `json:"info,omitempty"`
	Message string `json:"message,omitempty"`
}

func connView(c domain.Connection) ConnectionView {
	return ConnectionView{
		ID: c.ID, Provider: c.Provider, Name: c.Name, Config: destinationOrEmpty(c.Config),
		SecretHint: c.Hint, CreatedAt: rfc3339(c.CreatedAt), UpdatedAt: rfc3339(c.UpdatedAt),
	}
}

// ListConnections lists connections, optionally of one provider.
func (s *Service) ListConnections(ctx context.Context, providerName string) ([]ConnectionView, error) {
	cs, err := s.d.Store.Connections().List(ctx, s.d.OwnerID, providerName)
	if err != nil {
		return nil, Unavailable(err)
	}
	out := make([]ConnectionView, 0, len(cs))
	for _, c := range cs {
		out = append(out, connView(c))
	}
	return out, nil
}

func (s *Service) connection(ctx context.Context, id string) (domain.Connection, error) {
	c, err := s.d.Store.Connections().Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Connection{}, NotFound("connection")
	}
	if err != nil {
		return domain.Connection{}, Unavailable(err)
	}
	if c.OwnerID != "" && c.OwnerID != s.d.OwnerID {
		return domain.Connection{}, NotFound("connection")
	}
	return c, nil
}

// GetConnection returns one connection.
func (s *Service) GetConnection(ctx context.Context, id string) (ConnectionView, error) {
	c, err := s.connection(ctx, id)
	if err != nil {
		return ConnectionView{}, err
	}
	return connView(c), nil
}

func validateConnectionSecret(providerName, secret string, fe fieldErrors, field string) {
	if secret == "" {
		fe.add(field, "is required")
		return
	}
	if len(secret) > maxConnectionSecretLen {
		fe.add(field, "must be at most %d bytes", maxConnectionSecretLen)
		return
	}
	if re, ok := secretFormats[providerName]; ok && !re.MatchString(secret) {
		// The value is deliberately not echoed back.
		fe.add(field, "does not look like a valid %s credential", providerName)
	}
}

func validateConnectionConfig(cfg json.RawMessage, fe fieldErrors) json.RawMessage {
	t := bytes.TrimSpace(cfg)
	if len(t) == 0 || string(t) == "null" {
		return json.RawMessage("{}")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(t, &obj); err != nil || obj == nil {
		fe.add("config", "must be a JSON object")
		return nil
	}
	if len(t) > maxConnectionConfigBytes {
		fe.add("config", "must be at most %d bytes", maxConnectionConfigBytes)
		return nil
	}
	return normalizeDest(t)
}

// CreateConnection stores a new named credential. The secret is encrypted and
// is never returned.
func (s *Service) CreateConnection(ctx context.Context, in ConnectionCreate) (ConnectionView, error) {
	fe := fieldErrors{}
	name := strings.TrimSpace(in.Name)
	if n := len([]rune(name)); n < 1 || n > maxNameLen {
		fe.add("name", "must be 1 to %d characters", maxNameLen)
	}
	meta, ok := s.d.Providers.Meta(in.Provider)
	switch {
	case !ok:
		fe.add("provider", "provider disabled or unknown")
	case !meta.NeedsConnection:
		fe.add("provider", "this provider does not use connections")
	default:
		validateConnectionSecret(in.Provider, in.Secret, fe, "secret")
	}
	cfg := validateConnectionConfig(in.Config, fe)
	if verr := fe.err(); verr != nil {
		return ConnectionView{}, verr
	}
	now := s.now()
	id := domain.NewID()
	enc, err := s.seal(in.Secret, "connections", "secret_blob", id)
	if err != nil {
		return ConnectionView{}, Internal(err)
	}
	secrets.RegisterSecret(in.Secret)
	c := domain.Connection{
		ID: id, OwnerID: s.d.OwnerID, Provider: in.Provider, Name: name, Config: cfg,
		Secret: enc, Hint: hintOf(in.Secret), CreatedAt: now, UpdatedAt: now,
	}
	if err := s.d.Store.Connections().Create(ctx, c); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return ConnectionView{}, Conflict("a connection with this name already exists", map[string]string{"name": "already exists"})
		}
		return ConnectionView{}, Unavailable(err)
	}
	s.log.Info("connection created", "connection_id", id, "provider", in.Provider)
	return connView(c), nil
}

// PatchConnection renames a connection or replaces its non-secret config.
func (s *Service) PatchConnection(ctx context.Context, id string, p ConnectionPatch) (ConnectionView, error) {
	c, err := s.connection(ctx, id)
	if err != nil {
		return ConnectionView{}, err
	}
	fe := fieldErrors{}
	if p.Name != nil {
		c.Name = strings.TrimSpace(*p.Name)
		if n := len([]rune(c.Name)); n < 1 || n > maxNameLen {
			fe.add("name", "must be 1 to %d characters", maxNameLen)
		}
	}
	if t := bytes.TrimSpace(p.Config); len(t) > 0 {
		if cfg := validateConnectionConfig(p.Config, fe); cfg != nil {
			c.Config = cfg
		}
	}
	if verr := fe.err(); verr != nil {
		return ConnectionView{}, verr
	}
	c.UpdatedAt = s.now()
	if err := s.d.Store.Connections().Update(ctx, c); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			return ConnectionView{}, NotFound("connection")
		case errors.Is(err, store.ErrConflict):
			return ConnectionView{}, Conflict("a connection with this name already exists", map[string]string{"name": "already exists"})
		}
		return ConnectionView{}, Unavailable(err)
	}
	return connView(c), nil
}

// SetConnectionSecret replaces the credential (token rotation).
func (s *Service) SetConnectionSecret(ctx context.Context, id, secret string) (ConnectionView, error) {
	c, err := s.connection(ctx, id)
	if err != nil {
		return ConnectionView{}, err
	}
	fe := fieldErrors{}
	validateConnectionSecret(c.Provider, secret, fe, "secret")
	if verr := fe.err(); verr != nil {
		return ConnectionView{}, verr
	}
	enc, err := s.seal(secret, "connections", "secret_blob", c.ID)
	if err != nil {
		return ConnectionView{}, Internal(err)
	}
	secrets.RegisterSecret(secret)
	if err := s.d.Store.Connections().SetSecret(ctx, c.ID, enc, hintOf(secret)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ConnectionView{}, NotFound("connection")
		}
		return ConnectionView{}, Unavailable(err)
	}
	c.Hint = hintOf(secret)
	c.UpdatedAt = s.now()
	s.dests.drop(destKey(c.Provider, c.ID))
	s.log.Info("connection secret replaced", "connection_id", c.ID)
	return connView(c), nil
}

// DeleteConnection removes a connection; it answers conflict while an endpoint
// still references it.
func (s *Service) DeleteConnection(ctx context.Context, id string) error {
	c, err := s.connection(ctx, id)
	if err != nil {
		return err
	}
	if err := s.d.Store.Connections().Delete(ctx, id); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			return NotFound("connection")
		case errors.Is(err, store.ErrConflict):
			return Conflict("connection is still used by an endpoint", map[string]string{"connection": "in use"})
		}
		return Unavailable(err)
	}
	s.dests.drop(destKey(c.Provider, c.ID))
	s.log.Info("connection deleted", "connection_id", id)
	return nil
}

// VerifyConnection asks the provider whether the stored credential works. A
// failing credential is a successful call with ok=false and a sanitised message.
func (s *Service) VerifyConnection(ctx context.Context, id string) (VerifyResult, error) {
	c, err := s.connection(ctx, id)
	if err != nil {
		return VerifyResult{}, err
	}
	p, ok := s.d.Providers.Get(c.Provider)
	if !ok {
		return VerifyResult{OK: false, Message: "provider disabled"}, nil
	}
	v, ok := p.(provider.ConnectionVerifier)
	if !ok {
		return VerifyResult{OK: false, Message: "this provider does not support verification"}, nil
	}
	secret, err := s.open(c.Secret, "connections", "secret_blob", c.ID)
	if err != nil {
		s.log.Error("open connection secret", "connection_id", c.ID, "err", secrets.SanitizeError(err))
		return VerifyResult{}, Internal(errors.New("cannot decrypt the stored credential"))
	}
	secrets.RegisterSecret(secret.Reveal())
	vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	info, verr := v.VerifyConnection(vctx, secret)
	if verr != nil {
		msg := secrets.SanitizeError(verr).Error()
		if len(msg) > maxVerifyMessageLen {
			msg = msg[:maxVerifyMessageLen]
		}
		return VerifyResult{OK: false, Message: msg}, nil
	}
	return VerifyResult{OK: true, Info: info}, nil
}
