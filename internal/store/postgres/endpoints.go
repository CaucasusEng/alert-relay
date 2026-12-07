package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type endpointRepo struct{ s *Store }

const endpointCols = `id, owner_id, name, source, service, connection_id, destination, template, enabled,
 auth_mode, auth_config, repeat_suppress_seconds, rate_limit_per_min, timezone, created_at, updated_at, tags`

func scanEndpoint(r scanner) (domain.Endpoint, error) {
	var (
		e                    domain.Endpoint
		source               string
		conn                 *string
		dest, authMode, auth string
		repeatSecs           int64
		created, updated     int64
		tagsRaw              *string
	)
	if err := r.Scan(&e.ID, &e.OwnerID, &e.Name, &source, &e.Service, &conn, &dest, &e.Template, &e.Enabled,
		&authMode, &auth, &repeatSecs, &e.RateLimitPerMin, &e.Timezone, &created, &updated, &tagsRaw); err != nil {
		return domain.Endpoint{}, err
	}
	e.Source = domain.SourceKind(source)
	if conn != nil {
		e.ConnectionID = *conn
	}
	e.Destination = json.RawMessage(dest)
	if err := json.Unmarshal([]byte(auth), &e.Auth); err != nil {
		return domain.Endpoint{}, fmt.Errorf("postgres: decode endpoint auth_config: %w", err)
	}
	e.Auth.Mode = domain.AuthMode(authMode)
	e.RepeatSuppress = time.Duration(repeatSecs) * time.Second
	e.CreatedAt = fromMS(created)
	e.UpdatedAt = fromMS(updated)
	var terr error
	if e.Tags, terr = store.DecodeTags(tagsRaw); terr != nil {
		return domain.Endpoint{}, fmt.Errorf("postgres: endpoint tags: %w", terr)
	}
	return e, nil
}

// endpointArgs validates e and returns its JSON column values.
func endpointArgs(e domain.Endpoint) (dest, auth string, tags any, err error) {
	if dest, err = jsonText("endpoint destination", e.Destination); err != nil {
		return "", "", nil, err
	}
	raw, err := json.Marshal(e.Auth)
	if err != nil {
		return "", "", nil, fmt.Errorf("store: encode endpoint auth: %w", err)
	}
	if e.RepeatSuppress < 0 || e.RateLimitPerMin < 0 {
		return "", "", nil, errors.New("store: negative endpoint limit")
	}
	if tags, err = store.EncodeTags(e.Tags); err != nil {
		return "", "", nil, err
	}
	return dest, string(raw), tags, nil
}

func (r endpointRepo) Create(ctx context.Context, e domain.Endpoint) error {
	dest, auth, tags, err := endpointArgs(e)
	if err != nil {
		return err
	}
	if e.OwnerID == "" {
		e.OwnerID = domain.DefaultOwnerID
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = r.s.now()
	}
	if e.UpdatedAt.IsZero() {
		e.UpdatedAt = e.CreatedAt
	}
	_, err = r.s.pool.Exec(ctx, `INSERT INTO endpoints (`+endpointCols+`)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`,
		e.ID, e.OwnerID, e.Name, string(e.Source), e.Service, nullStr(e.ConnectionID), dest, e.Template,
		e.Enabled, string(e.Auth.Mode), auth, int64(e.RepeatSuppress/time.Second), e.RateLimitPerMin,
		e.Timezone, ms(e.CreatedAt), ms(e.UpdatedAt), tags)
	if err != nil {
		return fmt.Errorf("postgres: create endpoint: %w", mapErr(err, store.ErrNotFound))
	}
	return nil
}

func (r endpointRepo) Get(ctx context.Context, id string) (domain.Endpoint, error) {
	e, err := scanEndpoint(r.s.pool.QueryRow(ctx, `SELECT `+endpointCols+` FROM endpoints WHERE id = $1`, id))
	if err != nil {
		return domain.Endpoint{}, fmt.Errorf("postgres: get endpoint: %w", mapErr(err, store.ErrConflict))
	}
	return e, nil
}

// List returns the endpoints of ownerID ("" = every owner) ordered by creation.
func (r endpointRepo) List(ctx context.Context, ownerID string) ([]domain.Endpoint, error) {
	var w where
	if ownerID != "" {
		w.add("owner_id = %s", ownerID)
	}
	out, err := queryAll(ctx, r.s.pool, scanEndpoint,
		`SELECT `+endpointCols+` FROM endpoints`+w.sql()+` ORDER BY created_at, id`, w.args...) //nolint:gosec // G202: clauses are constants with bound values
	if err != nil {
		return nil, fmt.Errorf("postgres: list endpoints: %w", err)
	}
	return out, nil
}

// Update rewrites every mutable column (owner and creation time are kept).
func (r endpointRepo) Update(ctx context.Context, e domain.Endpoint) error {
	dest, auth, tags, err := endpointArgs(e)
	if err != nil {
		return err
	}
	if e.UpdatedAt.IsZero() {
		e.UpdatedAt = r.s.now()
	}
	tag, err := r.s.pool.Exec(ctx, `UPDATE endpoints SET name = $1, source = $2, service = $3, connection_id = $4,
 destination = $5, template = $6, enabled = $7, auth_mode = $8, auth_config = $9, repeat_suppress_seconds = $10,
 rate_limit_per_min = $11, timezone = $12, updated_at = $13, tags = $14 WHERE id = $15`,
		e.Name, string(e.Source), e.Service, nullStr(e.ConnectionID), dest, e.Template, e.Enabled,
		string(e.Auth.Mode), auth, int64(e.RepeatSuppress/time.Second), e.RateLimitPerMin, e.Timezone,
		ms(e.UpdatedAt), tags, e.ID)
	if err = mustAffect(tag, err, store.ErrNotFound); err != nil {
		return fmt.Errorf("postgres: update endpoint: %w", err)
	}
	return nil
}

// PatchDestination applies an RFC 7386 merge patch to the destination column.
// The row is locked for the read-modify-write so concurrent patches compose.
func (r endpointRepo) PatchDestination(ctx context.Context, id string, patch json.RawMessage) error {
	if !json.Valid(patch) {
		return errors.New("store: destination patch is not valid JSON")
	}
	err := r.s.withTx(ctx, func(tx pgx.Tx) error {
		var cur string
		if err := tx.QueryRow(ctx, `SELECT destination FROM endpoints WHERE id = $1 FOR UPDATE`, id).Scan(&cur); err != nil {
			return mapErr(err, store.ErrConflict)
		}
		merged, err := mergePatch([]byte(cur), patch)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE endpoints SET destination = $1, updated_at = $2 WHERE id = $3`,
			string(merged), ms(r.s.now()), id)
		if err != nil {
			return fmt.Errorf("update destination: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("postgres: patch endpoint destination: %w", err)
	}
	return nil
}

// mergePatch applies an RFC 7386 JSON merge patch to target. Numbers keep their
// exact text (json.Number), so large chat ids survive.
func mergePatch(target, patch []byte) ([]byte, error) {
	dec := func(b []byte) (any, error) {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			return nil, fmt.Errorf("decode JSON: %w", err)
		}
		return v, nil
	}
	t, err := dec(target)
	if err != nil {
		return nil, fmt.Errorf("store: decode destination: %w", err)
	}
	p, err := dec(patch)
	if err != nil {
		return nil, fmt.Errorf("store: decode destination patch: %w", err)
	}
	out, err := json.Marshal(applyMergePatch(t, p))
	if err != nil {
		return nil, fmt.Errorf("store: encode merged destination: %w", err)
	}
	return out, nil
}

func applyMergePatch(target, patch any) any {
	pm, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	tm, ok := target.(map[string]any)
	if !ok {
		tm = map[string]any{}
	}
	for k, v := range pm {
		if v == nil {
			delete(tm, k)
			continue
		}
		tm[k] = applyMergePatch(tm[k], v)
	}
	return tm
}

func (r endpointRepo) Delete(ctx context.Context, id string) error {
	tag, err := r.s.pool.Exec(ctx, `DELETE FROM endpoints WHERE id = $1`, id)
	if err = mustAffect(tag, err, store.ErrConflict); err != nil {
		return fmt.Errorf("postgres: delete endpoint: %w", err)
	}
	return nil
}
