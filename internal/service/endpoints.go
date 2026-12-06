package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/provider/telegram"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/tags"
)

// Limits of the endpoint fields.
const (
	maxNameLen               = 100
	minRepeatSuppressSeconds = 60
	maxRepeatSuppressSeconds = 2592000
	minReplayWindowSeconds   = 10
	maxReplayWindowSeconds   = 3600
	maxGraceSeconds          = 604800
	maxAuthFieldLen          = 128
)

// AuthInput is the auth object of an endpoint (request and response).
type AuthInput struct {
	Mode                string `json:"mode"`
	Username            string `json:"username,omitempty"`
	HeaderName          string `json:"header_name,omitempty"`
	SignatureHeader     string `json:"signature_header,omitempty"`
	TimestampHeader     string `json:"timestamp_header,omitempty"`
	ReplayWindowSeconds int    `json:"replay_window_seconds,omitempty"`
}

// EndpointCreate is the body of POST /api/v1/endpoints.
type EndpointCreate struct {
	Name                  string          `json:"name"`
	Source                string          `json:"source"`
	Service               string          `json:"service"`
	ConnectionID          string          `json:"connection_id"`
	Destination           json.RawMessage `json:"destination"`
	Template              string          `json:"template"`
	Enabled               *bool           `json:"enabled"`
	Auth                  AuthInput       `json:"auth"`
	RepeatSuppressSeconds int             `json:"repeat_suppress_seconds"`
	// LegacyRateLimitPerMin is the removed per-endpoint rate limit. It is
	// accepted and ignored so that older clients keep working; valid alerts are
	// never rate limited.
	LegacyRateLimitPerMin json.RawMessage `json:"rate_limit_per_min,omitempty"`
	Timezone              string          `json:"timezone"`
	// Tags are the endpoint default webhook tags (max 20); see package tags.
	Tags map[string]string `json:"tags"`
}

// EndpointPatch is the body of PATCH /api/v1/endpoints/{id}: any subset of the
// create fields. destination is an RFC 7386 merge patch over the stored one.
type EndpointPatch struct {
	Name                  *string         `json:"name"`
	Source                *string         `json:"source"`
	Service               *string         `json:"service"`
	ConnectionID          *string         `json:"connection_id"`
	Destination           json.RawMessage `json:"destination"`
	Template              *string         `json:"template"`
	Enabled               *bool           `json:"enabled"`
	Auth                  *AuthInput      `json:"auth"`
	RepeatSuppressSeconds *int            `json:"repeat_suppress_seconds"`
	// LegacyRateLimitPerMin is accepted and ignored (see EndpointInput).
	LegacyRateLimitPerMin json.RawMessage `json:"rate_limit_per_min,omitempty"`
	Timezone              *string         `json:"timezone"`
	// Tags replaces the whole default tag set when present ({} clears it).
	Tags map[string]string `json:"tags"`
}

// EndpointView is the endpoint object of the API. It never carries a secret.
type EndpointView struct {
	ID                      string          `json:"id"`
	Name                    string          `json:"name"`
	Source                  string          `json:"source"`
	Service                 string          `json:"service"`
	URL                     string          `json:"url"`
	ConnectionID            string          `json:"connection_id"`
	Destination             json.RawMessage `json:"destination"`
	Template                string          `json:"template"`
	Enabled                 bool            `json:"enabled"`
	Auth                    AuthInput       `json:"auth"`
	SecretHint              string          `json:"secret_hint"`
	PreviousSecretExpiresAt *string         `json:"previous_secret_expires_at"`
	RepeatSuppressSeconds   int             `json:"repeat_suppress_seconds"`
	Timezone                string          `json:"timezone"`
	// Tags are the default webhook tags of the endpoint; always an object.
	Tags      map[string]string `json:"tags"`
	CreatedAt string            `json:"created_at"`
	UpdatedAt string            `json:"updated_at"`
	// Warnings lists configuration weaknesses the operator should know about; it
	// is always an array (empty when there is none).
	Warnings []Warning `json:"warnings"`
	// Stats is filled by GetEndpoint and ListEndpoints only.
	Stats *EndpointStats `json:"stats,omitempty"`
}

// WarningHMACNoReplayProtection is the code of the warning for an HMAC endpoint
// without a timestamp header.
const WarningHMACNoReplayProtection = "hmac_no_replay_protection"

// Warning is one advisory item: a stable machine code and a plain-text message.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Line, Column, Key and Suggest are set by template warnings (unknown_label,
	// unknown_annotation, unknown_tag and the lint warnings); omitted otherwise.
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Key     string `json:"key,omitempty"`
	Suggest string `json:"suggest,omitempty"`
}

// authWarnings returns the warnings of an endpoint's auth configuration.
func authWarnings(a domain.EndpointAuth) []Warning {
	if a.Mode == domain.AuthHMAC && a.TimestampHeader == "" {
		return []Warning{{
			Code: WarningHMACNoReplayProtection,
			Message: "This HMAC endpoint has no timestamp header, so a signed request cannot be told apart from a replay of it. " +
				"The relay rejects an identical signature seen again within the replay window, but cannot reject a replay after that. " +
				"Configure a timestamp header if the sender supports one.",
		}}
	}
	return []Warning{}
}

// RotationResult is returned once by a secret rotation.
type RotationResult struct {
	Secret            string  `json:"secret"`
	SecretHint        string  `json:"secret_hint"`
	PreviousExpiresAt *string `json:"previous_expires_at"`
}

// EndpointURL is the public webhook URL of an endpoint.
func EndpointURL(baseURL string, ep domain.Endpoint) string {
	return strings.TrimRight(baseURL, "/") + "/webhook/" + ep.Service + "/" + ep.ID
}

func authToDomain(a AuthInput) domain.EndpointAuth {
	return domain.EndpointAuth{
		Mode: domain.AuthMode(a.Mode), Username: a.Username, HeaderName: a.HeaderName,
		SignatureHeader: a.SignatureHeader, TimestampHeader: a.TimestampHeader,
		ReplayWindow: time.Duration(a.ReplayWindowSeconds) * time.Second,
	}
}

func authFromDomain(a domain.EndpointAuth) AuthInput {
	return AuthInput{
		Mode: string(a.Mode), Username: a.Username, HeaderName: a.HeaderName,
		SignatureHeader: a.SignatureHeader, TimestampHeader: a.TimestampHeader,
		ReplayWindowSeconds: int(a.ReplayWindow / time.Second),
	}
}

// ListEndpoints returns every endpoint of the owner.
func (s *Service) ListEndpoints(ctx context.Context, baseURL string) ([]EndpointView, error) {
	eps, err := s.d.Store.Endpoints().List(ctx, s.d.OwnerID)
	if err != nil {
		return nil, Unavailable(err)
	}
	stats, serr := s.statsFor(ctx, eps)
	if serr != nil {
		return nil, serr
	}
	out := make([]EndpointView, 0, len(eps))
	for _, ep := range eps {
		v, verr := s.view(ctx, ep, baseURL)
		if verr != nil {
			return nil, verr
		}
		st := stats[ep.ID]
		v.Stats = &st
		out = append(out, v)
	}
	return out, nil
}

// GetEndpoint returns one endpoint.
func (s *Service) GetEndpoint(ctx context.Context, id, baseURL string) (EndpointView, error) {
	ep, err := s.endpoint(ctx, id)
	if err != nil {
		return EndpointView{}, err
	}
	v, err := s.view(ctx, ep, baseURL)
	if err != nil {
		return EndpointView{}, err
	}
	stats, err := s.statsFor(ctx, []domain.Endpoint{ep})
	if err != nil {
		return EndpointView{}, err
	}
	st := stats[ep.ID]
	v.Stats = &st
	return v, nil
}

// endpoint loads an endpoint owned by the configured owner.
func (s *Service) endpoint(ctx context.Context, id string) (domain.Endpoint, error) {
	ep, err := s.d.Store.Endpoints().Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Endpoint{}, NotFound("endpoint")
	}
	if err != nil {
		return domain.Endpoint{}, Unavailable(err)
	}
	if ep.OwnerID != "" && ep.OwnerID != s.d.OwnerID {
		return domain.Endpoint{}, NotFound("endpoint")
	}
	return ep, nil
}

func (s *Service) view(ctx context.Context, ep domain.Endpoint, baseURL string) (EndpointView, error) {
	rows, err := s.d.Store.Secrets().Active(ctx, ep.ID, s.now())
	if err != nil {
		return EndpointView{}, Unavailable(err)
	}
	v := EndpointView{
		ID: ep.ID, Name: ep.Name, Source: string(ep.Source), Service: ep.Service, URL: EndpointURL(baseURL, ep),
		ConnectionID: ep.ConnectionID, Destination: destinationOrEmpty(ep.Destination), Template: ep.Template,
		Enabled: ep.Enabled, Auth: authFromDomain(ep.Auth),
		RepeatSuppressSeconds: int(ep.RepeatSuppress / time.Second),
		Timezone:              ep.Timezone, CreatedAt: rfc3339(ep.CreatedAt), UpdatedAt: rfc3339(ep.UpdatedAt),
		Tags:     tagsOrEmpty(ep.Tags),
		Warnings: authWarnings(ep.Auth),
	}
	for _, r := range rows {
		switch r.Label {
		case "primary":
			v.SecretHint = r.Hint
		case "previous":
			v.PreviousSecretExpiresAt = rfc3339Ptr(r.ExpiresAt)
		}
	}
	return v, nil
}

func destinationOrEmpty(d json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(d)) == 0 {
		return json.RawMessage("{}")
	}
	return d
}

// CreateEndpoint validates and stores a new endpoint with a fresh secret and
// returns the plaintext secret, which is never retrievable again.
func (s *Service) CreateEndpoint(ctx context.Context, in EndpointCreate, baseURL string) (EndpointView, string, error) {
	id, err := newEndpointID()
	if err != nil {
		return EndpointView{}, "", Internal(err)
	}
	now := s.now()
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	ep := domain.Endpoint{
		ID: id, OwnerID: s.d.OwnerID, Name: strings.TrimSpace(in.Name), Source: domain.SourceKind(in.Source),
		Service: in.Service, ConnectionID: in.ConnectionID, Destination: normalizeDest(in.Destination),
		Template: in.Template, Enabled: enabled, Auth: authToDomain(in.Auth),
		RepeatSuppress: time.Duration(in.RepeatSuppressSeconds) * time.Second,
		Timezone:       in.Timezone, Tags: in.Tags, CreatedAt: now, UpdatedAt: now,
	}
	if verr := s.validateEndpoint(ctx, ep); verr != nil {
		return EndpointView{}, "", verr
	}
	ep.Tags, _ = tags.Validate(ep.Tags) // lower-cased, canonical; validated above
	secret, err := newSecretValue()
	if err != nil {
		return EndpointView{}, "", Internal(err)
	}
	row, err := s.secretRow(ep.ID, "primary", secret, time.Time{}, now)
	if err != nil {
		return EndpointView{}, "", Internal(err)
	}
	if err := s.d.Store.Endpoints().Create(ctx, ep); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return EndpointView{}, "", Conflict("an endpoint with this name already exists", map[string]string{"name": "already exists"})
		}
		return EndpointView{}, "", Unavailable(err)
	}
	if err := s.d.Store.Secrets().Rotate(ctx, row, time.Time{}); err != nil {
		// An endpoint must not be left without a usable secret.
		if derr := s.d.Store.Endpoints().Delete(context.WithoutCancel(ctx), ep.ID); derr != nil {
			s.log.Error("cleanup after failed secret insert", "endpoint_id", ep.ID, "err", derr)
		}
		return EndpointView{}, "", Unavailable(err)
	}
	s.invalidate(ep.ID)
	s.log.Info("endpoint created", "endpoint_id", ep.ID, "service", ep.Service, "source", string(ep.Source))
	v, err := s.view(ctx, ep, baseURL)
	if err != nil {
		return EndpointView{}, "", err
	}
	return s.withTemplateWarnings(ctx, v, ep), secret, nil
}

func (s *Service) secretRow(endpointID, label, plain string, expires, now time.Time) (domain.EndpointSecret, error) {
	rowID := domain.NewID()
	enc, err := s.seal(plain, "endpoint_secrets", "secret_blob", rowID)
	if err != nil {
		return domain.EndpointSecret{}, err
	}
	return domain.EndpointSecret{
		ID: rowID, EndpointID: endpointID, Label: label, Enc: enc, Hint: hintOf(plain), CreatedAt: now, ExpiresAt: expires,
	}, nil
}

func normalizeDest(raw json.RawMessage) json.RawMessage {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, t); err != nil {
		return t
	}
	return buf.Bytes()
}

// PatchEndpoint applies a partial update.
func (s *Service) PatchEndpoint(ctx context.Context, id string, p EndpointPatch, baseURL string) (EndpointView, error) {
	ep, err := s.endpoint(ctx, id)
	if err != nil {
		return EndpointView{}, err
	}
	fe := fieldErrors{}
	if p.Service != nil && *p.Service != ep.Service {
		fe.add("service", "cannot be changed; create a new endpoint")
	}
	if p.Name != nil {
		ep.Name = strings.TrimSpace(*p.Name)
	}
	if p.Source != nil {
		ep.Source = domain.SourceKind(*p.Source)
	}
	if p.ConnectionID != nil {
		ep.ConnectionID = *p.ConnectionID
	}
	if dest := normalizeDest(p.Destination); dest != nil {
		merged, merr := routing.MergePatch(ep.Destination, dest)
		if merr != nil {
			fe.add("destination", "must be a JSON object")
		} else {
			ep.Destination = merged
		}
	}
	if p.Template != nil {
		ep.Template = *p.Template
	}
	if p.Enabled != nil {
		ep.Enabled = *p.Enabled
	}
	if p.Auth != nil {
		a := *p.Auth
		if a.Mode == "" {
			a.Mode = string(ep.Auth.Mode)
		}
		if domain.AuthMode(a.Mode) != ep.Auth.Mode {
			fe.add("auth.mode", "cannot be changed; rotate the secret or create a new endpoint")
		}
		ep.Auth = authToDomain(a)
		ep.Auth.Mode = domain.AuthMode(a.Mode)
	}
	if p.RepeatSuppressSeconds != nil {
		ep.RepeatSuppress = time.Duration(*p.RepeatSuppressSeconds) * time.Second
	}
	ep.RateLimitPerMin = 0 // reserved column, never read: do not carry a legacy value forward
	if p.Tags != nil {
		ep.Tags = p.Tags
	}
	if p.Timezone != nil {
		ep.Timezone = *p.Timezone
	}
	if len(fe) > 0 {
		return EndpointView{}, ValidationError(fe)
	}
	if verr := s.validateEndpoint(ctx, ep); verr != nil {
		return EndpointView{}, verr
	}
	ep.Tags, _ = tags.Validate(ep.Tags) // lower-cased, canonical; validated above
	ep.UpdatedAt = s.now()
	if err := s.d.Store.Endpoints().Update(ctx, ep); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			return EndpointView{}, NotFound("endpoint")
		case errors.Is(err, store.ErrConflict):
			return EndpointView{}, Conflict("an endpoint with this name already exists", map[string]string{"name": "already exists"})
		}
		return EndpointView{}, Unavailable(err)
	}
	s.invalidate(ep.ID)
	s.log.Info("endpoint updated", "endpoint_id", ep.ID)
	v, err := s.view(ctx, ep, baseURL)
	if err != nil {
		return EndpointView{}, err
	}
	return s.withTemplateWarnings(ctx, v, ep), nil
}

// DeleteEndpoint removes an endpoint with its rules, secrets, deliveries and requests.
func (s *Service) DeleteEndpoint(ctx context.Context, id string) error {
	if _, err := s.endpoint(ctx, id); err != nil {
		return err
	}
	if err := s.d.Store.Endpoints().Delete(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return NotFound("endpoint")
		}
		return Unavailable(err)
	}
	s.invalidate(id)
	s.log.Info("endpoint deleted", "endpoint_id", id)
	return nil
}

// RotateSecret creates a new primary secret. For grace seconds > 0 the old
// primary stays valid as "previous" until the grace period ends; 0 keeps no
// previous secret. The plaintext is returned once.
func (s *Service) RotateSecret(ctx context.Context, id string, graceSeconds int) (RotationResult, error) {
	if graceSeconds < 0 || graceSeconds > maxGraceSeconds {
		return RotationResult{}, ValidationError(map[string]string{"grace_seconds": fmt.Sprintf("must be between 0 and %d", maxGraceSeconds)})
	}
	if _, err := s.endpoint(ctx, id); err != nil {
		return RotationResult{}, err
	}
	secret, err := newSecretValue()
	if err != nil {
		return RotationResult{}, Internal(err)
	}
	now := s.now()
	row, err := s.secretRow(id, "primary", secret, time.Time{}, now)
	if err != nil {
		return RotationResult{}, Internal(err)
	}
	expires := now.Add(time.Duration(graceSeconds) * time.Second)
	if err := s.d.Store.Secrets().Rotate(ctx, row, expires); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return RotationResult{}, NotFound("endpoint")
		}
		return RotationResult{}, Unavailable(err)
	}
	res := RotationResult{Secret: secret, SecretHint: row.Hint}
	if graceSeconds == 0 {
		if err := s.d.Store.Secrets().FinishRotation(ctx, id); err != nil {
			return RotationResult{}, Unavailable(err)
		}
	} else {
		res.PreviousExpiresAt = rfc3339Ptr(expires)
	}
	s.invalidate(id)
	s.log.Info("endpoint secret rotated", "endpoint_id", id, "grace_seconds", graceSeconds)
	return res, nil
}

// FinishRotation drops the previous secret immediately.
func (s *Service) FinishRotation(ctx context.Context, id string) error {
	if _, err := s.endpoint(ctx, id); err != nil {
		return err
	}
	if err := s.d.Store.Secrets().FinishRotation(ctx, id); err != nil {
		return Unavailable(err)
	}
	s.invalidate(id)
	s.log.Info("endpoint rotation finished", "endpoint_id", id)
	return nil
}

// validateEndpoint applies the field rules and returns a
// validation_failed (or template_error) service error.
func (s *Service) validateEndpoint(ctx context.Context, ep domain.Endpoint) *Error {
	fe := fieldErrors{}
	if n := len([]rune(ep.Name)); n < 1 || n > maxNameLen {
		fe.add("name", "must be 1 to %d characters", maxNameLen)
	}
	s.validateSource(ep, fe)
	prov, meta, provOK := s.providerFor(ep.Service)
	if !provOK {
		fe.add("service", "provider disabled or unknown")
	}
	if provOK {
		s.validateConnection(ctx, ep, meta, fe)
		s.validateDestination(prov, ep.Destination, "destination", fe)
	}
	validateAuth(ep, fe)
	if ep.RepeatSuppress != 0 && (ep.RepeatSuppress%time.Second != 0 ||
		ep.RepeatSuppress < minRepeatSuppressSeconds*time.Second || ep.RepeatSuppress > maxRepeatSuppressSeconds*time.Second) {
		fe.add("repeat_suppress_seconds", "must be 0 or between %d and %d", minRepeatSuppressSeconds, maxRepeatSuppressSeconds)
	}
	if ep.Timezone != "" {
		if _, err := time.LoadLocation(ep.Timezone); err != nil || strings.EqualFold(ep.Timezone, "local") {
			fe.add("timezone", "must be an IANA time zone name such as Europe/Berlin")
		}
	}
	validateTags(ep.Tags, fe)
	templateOnly := len(fe) == 0
	if ep.Template != "" {
		if _, err := s.d.Engine.Validate(ep.Template); err != nil {
			fe.add("template", "%s", templateMessage(err))
			if templateOnly {
				return &Error{Code: CodeTemplate, Message: "template is invalid", Fields: fe}
			}
		}
	}
	return fe.err()
}

func templateMessage(err error) string {
	msg := err.Error()
	if line := templateLine(err); line > 0 {
		// "render: template parse error (line 3): unclosed action" -> "line 3: unclosed action"
		if _, rest, ok := strings.Cut(msg, "): "); ok {
			return fmt.Sprintf("line %d: %s", line, rest)
		}
	}
	return strings.TrimPrefix(msg, "render: ")
}

func (s *Service) providerFor(name string) (provider.Provider, provider.Meta, bool) {
	p, ok := s.d.Providers.Get(name)
	if !ok {
		return nil, provider.Meta{}, false
	}
	m, _ := s.d.Providers.Meta(name)
	return p, m, true
}

func (s *Service) validateSource(ep domain.Endpoint, fe fieldErrors) {
	switch ep.Source {
	case domain.SourceAuto:
	case "":
		fe.add("source", "is required (grafana, alertmanager or auto)")
	default:
		if _, ok := s.d.Sources.Get(ep.Source); !ok {
			fe.add("source", "must be one of the registered sources or auto")
		}
	}
}

func (s *Service) validateConnection(ctx context.Context, ep domain.Endpoint, meta provider.Meta, fe fieldErrors) {
	if !meta.NeedsConnection {
		if ep.ConnectionID != "" {
			fe.add("connection_id", "must be empty: this provider has no connections")
		}
		return
	}
	if ep.ConnectionID == "" {
		fe.add("connection_id", "is required for this provider")
		return
	}
	c, err := s.d.Store.Connections().Get(ctx, ep.ConnectionID)
	if err != nil || c.OwnerID != "" && c.OwnerID != s.d.OwnerID {
		fe.add("connection_id", "connection not found")
		return
	}
	if c.Provider != ep.Service {
		fe.add("connection_id", "connection belongs to a different provider")
	}
}

// validateDestination runs the provider's ValidateConfig and maps its error to
// dotted field paths under prefix.
func (s *Service) validateDestination(p provider.Provider, dest json.RawMessage, prefix string, fe fieldErrors) {
	if t := bytes.TrimSpace(dest); len(t) > 0 && (t[0] != '{') {
		fe.add(prefix, "must be a JSON object")
		return
	}
	cfg := dest
	if len(bytes.TrimSpace(cfg)) == 0 {
		cfg = json.RawMessage("{}")
	}
	if err := p.ValidateConfig(cfg); err != nil {
		destinationFields(prefix, err, fe)
	}
}

func destinationFields(prefix string, err error, fe fieldErrors) {
	if ce, ok := errors.AsType[*telegram.ConfigError](err); ok {
		key := prefix
		if ce.Field != "" {
			key = prefix + "." + ce.Field
		}
		fe.add(key, "%s", ce.Msg)
		return
	}
	fe.add(prefix, "%s", err.Error())
}

var forbiddenHeaderPrefixes = []string{"content-", "proxy-"}

func validHeaderName(name string) (ok bool, why string) {
	if name == "" || len(name) > maxAuthFieldLen {
		return false, "must be 1 to 128 characters"
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false, "may contain only letters, digits, '-' and '_'"
		}
	}
	l := strings.ToLower(name)
	if l == "authorization" || l == "host" || l == "cookie" || l == "set-cookie" || l == "x-request-id" {
		return false, "is a reserved header name"
	}
	for _, p := range forbiddenHeaderPrefixes {
		if strings.HasPrefix(l, p) {
			return false, "is a reserved header name"
		}
	}
	return true, ""
}

func validateAuth(ep domain.Endpoint, fe fieldErrors) {
	a := ep.Auth
	forbid := func(field, val string) {
		if val != "" {
			fe.add("auth."+field, "is not used by auth mode %q", string(a.Mode))
		}
	}
	switch a.Mode {
	case domain.AuthBasic:
		if n := len(a.Username); n < 1 || n > maxAuthFieldLen || strings.Contains(a.Username, ":") {
			fe.add("auth.username", "is required (1 to 128 characters, no colon)")
		}
		forbid("header_name", a.HeaderName)
		forbid("signature_header", a.SignatureHeader)
		forbid("timestamp_header", a.TimestampHeader)
	case domain.AuthBearer:
		forbid("username", a.Username)
		forbid("header_name", a.HeaderName)
		forbid("signature_header", a.SignatureHeader)
		forbid("timestamp_header", a.TimestampHeader)
	case domain.AuthHeader:
		if ok, why := validHeaderName(a.HeaderName); !ok {
			fe.add("auth.header_name", "is required and %s", orWhy(why))
		}
		forbid("username", a.Username)
		forbid("signature_header", a.SignatureHeader)
		forbid("timestamp_header", a.TimestampHeader)
	case domain.AuthHMAC:
		if ep.Source != domain.SourceGrafana {
			fe.add("auth.mode", "hmac is only available with source grafana")
		}
		forbid("username", a.Username)
		forbid("header_name", a.HeaderName)
		if a.SignatureHeader != "" {
			if ok, why := validHeaderName(a.SignatureHeader); !ok {
				fe.add("auth.signature_header", "%s", why)
			}
		}
		if a.TimestampHeader != "" {
			if ok, why := validHeaderName(a.TimestampHeader); !ok {
				fe.add("auth.timestamp_header", "%s", why)
			}
		}
		if a.ReplayWindow != 0 {
			secs := int(a.ReplayWindow / time.Second)
			if a.TimestampHeader == "" {
				fe.add("auth.replay_window_seconds", "requires auth.timestamp_header")
			} else if secs < minReplayWindowSeconds || secs > maxReplayWindowSeconds || a.ReplayWindow%time.Second != 0 {
				fe.add("auth.replay_window_seconds", "must be between %d and %d", minReplayWindowSeconds, maxReplayWindowSeconds)
			}
		}
	default:
		fe.add("auth.mode", "must be one of basic, bearer, header, hmac")
	}
	if a.Mode != domain.AuthHMAC && a.ReplayWindow != 0 {
		fe.add("auth.replay_window_seconds", "is only used by auth mode \"hmac\"")
	}
}

func orWhy(why string) string {
	if why == "" {
		return "valid"
	}
	return why
}

// validateTags checks the default tags of an endpoint. Problems use the field
// path "tags.<name>" ("tags" for the count limit).
func validateTags(in map[string]string, fe fieldErrors) {
	_, problems := tags.Validate(in)
	for name, msg := range problems {
		if name == "" {
			fe.add("tags", "%s", msg)
			continue
		}
		fe.add("tags."+name, "%s", msg)
	}
}

// tagsOrEmpty is the JSON form of a tag set: always an object.
func tagsOrEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
