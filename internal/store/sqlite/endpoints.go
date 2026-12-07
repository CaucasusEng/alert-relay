package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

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
		conn                 sql.NullString
		dest, authMode, auth string
		enabled              int
		repeatSecs           int64
		created, updated     int64
		tagsRaw              *string
	)
	if err := r.Scan(&e.ID, &e.OwnerID, &e.Name, &source, &e.Service, &conn, &dest, &e.Template, &enabled,
		&authMode, &auth, &repeatSecs, &e.RateLimitPerMin, &e.Timezone, &created, &updated, &tagsRaw); err != nil {
		return domain.Endpoint{}, err
	}
	e.Source = domain.SourceKind(source)
	e.ConnectionID = conn.String
	e.Destination = json.RawMessage(dest)
	e.Enabled = enabled != 0
	if err := json.Unmarshal([]byte(auth), &e.Auth); err != nil {
		return domain.Endpoint{}, fmt.Errorf("sqlite: decode endpoint auth_config: %w", err)
	}
	e.Auth.Mode = domain.AuthMode(authMode)
	e.RepeatSuppress = time.Duration(repeatSecs) * time.Second
	e.CreatedAt = fromMS(created)
	e.UpdatedAt = fromMS(updated)
	var terr error
	if e.Tags, terr = store.DecodeTags(tagsRaw); terr != nil {
		return domain.Endpoint{}, fmt.Errorf("sqlite: endpoint tags: %w", terr)
	}
	return e, nil
}

// endpointArgs validates e and returns its column values after id and owner_id.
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
	now := r.s.now()
	if e.OwnerID == "" {
		e.OwnerID = domain.DefaultOwnerID
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = now
	}
	if e.UpdatedAt.IsZero() {
		e.UpdatedAt = e.CreatedAt
	}
	_, err = r.s.wdb.ExecContext(ctx, `INSERT INTO endpoints (`+endpointCols+`)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.ID, e.OwnerID, e.Name, string(e.Source), e.Service, nullStr(e.ConnectionID), dest, e.Template,
		b2i(e.Enabled), string(e.Auth.Mode), auth, int64(e.RepeatSuppress/time.Second), e.RateLimitPerMin,
		e.Timezone, ms(e.CreatedAt), ms(e.UpdatedAt), tags)
	if err != nil {
		return fmt.Errorf("sqlite: create endpoint: %w", mapErr(err, store.ErrNotFound))
	}
	return nil
}

func (r endpointRepo) Get(ctx context.Context, id string) (domain.Endpoint, error) {
	e, err := scanEndpoint(r.s.rdb.QueryRowContext(ctx, `SELECT `+endpointCols+` FROM endpoints WHERE id = ?`, id))
	if err != nil {
		return domain.Endpoint{}, fmt.Errorf("sqlite: get endpoint: %w", mapErr(err, store.ErrConflict))
	}
	return e, nil
}

// List returns the endpoints of ownerID ("" = every owner) ordered by creation.
func (r endpointRepo) List(ctx context.Context, ownerID string) ([]domain.Endpoint, error) {
	q := `SELECT ` + endpointCols + ` FROM endpoints`
	var args []any
	if ownerID != "" {
		q += ` WHERE owner_id = ?`
		args = append(args, ownerID)
	}
	q += ` ORDER BY created_at, id`
	rows, err := r.s.rdb.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list endpoints: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Endpoint
	for rows.Next() {
		e, err := scanEndpoint(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlite: list endpoints: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: list endpoints: %w", err)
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
	res, err := r.s.wdb.ExecContext(ctx, `UPDATE endpoints SET name = ?, source = ?, service = ?, connection_id = ?,
 destination = ?, template = ?, enabled = ?, auth_mode = ?, auth_config = ?, repeat_suppress_seconds = ?,
 rate_limit_per_min = ?, timezone = ?, updated_at = ?, tags = ? WHERE id = ?`,
		e.Name, string(e.Source), e.Service, nullStr(e.ConnectionID), dest, e.Template, b2i(e.Enabled),
		string(e.Auth.Mode), auth, int64(e.RepeatSuppress/time.Second), e.RateLimitPerMin, e.Timezone,
		ms(e.UpdatedAt), tags, e.ID)
	if err = mustAffect(res, err, store.ErrNotFound); err != nil {
		return fmt.Errorf("sqlite: update endpoint: %w", err)
	}
	return nil
}

// PatchDestination applies an RFC 7386 merge patch to the destination column in
// one statement (SQLite json_patch implements the same algorithm).
func (r endpointRepo) PatchDestination(ctx context.Context, id string, patch json.RawMessage) error {
	if !json.Valid(patch) {
		return errors.New("store: destination patch is not valid JSON")
	}
	res, err := r.s.wdb.ExecContext(ctx,
		`UPDATE endpoints SET destination = json_patch(destination, ?), updated_at = ? WHERE id = ?`,
		string(patch), ms(r.s.now()), id)
	if err = mustAffect(res, err, store.ErrConflict); err != nil {
		return fmt.Errorf("sqlite: patch endpoint destination: %w", err)
	}
	return nil
}

func (r endpointRepo) Delete(ctx context.Context, id string) error {
	res, err := r.s.wdb.ExecContext(ctx, `DELETE FROM endpoints WHERE id = ?`, id)
	if err = mustAffect(res, err, store.ErrConflict); err != nil {
		return fmt.Errorf("sqlite: delete endpoint: %w", err)
	}
	return nil
}
