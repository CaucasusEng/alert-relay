package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type connectionRepo struct{ s *Store }

const connectionCols = `id, owner_id, provider, name, config, secret_blob, secret_key_id, secret_hint, created_at, updated_at`

func scanConnection(r scanner) (domain.Connection, error) {
	var (
		c                domain.Connection
		cfg              string
		blob             []byte
		keyID            *string
		created, updated int64
	)
	if err := r.Scan(&c.ID, &c.OwnerID, &c.Provider, &c.Name, &cfg, &blob, &keyID, &c.Hint, &created, &updated); err != nil {
		return domain.Connection{}, err
	}
	c.Config = json.RawMessage(cfg)
	c.Secret = domain.EncryptedSecret{Blob: blob}
	if keyID != nil {
		c.Secret.KeyID = *keyID
	}
	c.CreatedAt = fromMS(created)
	c.UpdatedAt = fromMS(updated)
	return c, nil
}

// secretCols returns the (blob, key id) column values; a secret is either fully
// present or fully absent (CHECK constraint ck_connections_secret).
func secretCols(enc domain.EncryptedSecret) (blob, keyID any, err error) {
	switch {
	case len(enc.Blob) == 0 && enc.KeyID == "":
		return nil, nil, nil
	case len(enc.Blob) == 0 || enc.KeyID == "":
		return nil, nil, errors.New("store: encrypted secret needs both blob and key id")
	}
	return enc.Blob, enc.KeyID, nil
}

func (r connectionRepo) Create(ctx context.Context, c domain.Connection) error {
	cfg, err := jsonText("connection config", c.Config)
	if err != nil {
		return err
	}
	blob, keyID, err := secretCols(c.Secret)
	if err != nil {
		return err
	}
	if c.OwnerID == "" {
		c.OwnerID = domain.DefaultOwnerID
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = r.s.now()
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	_, err = r.s.pool.Exec(ctx, `INSERT INTO connections (`+connectionCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		c.ID, c.OwnerID, c.Provider, c.Name, cfg, blob, keyID, c.Hint, ms(c.CreatedAt), ms(c.UpdatedAt))
	if err != nil {
		return fmt.Errorf("postgres: create connection: %w", mapErr(err, store.ErrNotFound))
	}
	return nil
}

func (r connectionRepo) Get(ctx context.Context, id string) (domain.Connection, error) {
	c, err := scanConnection(r.s.pool.QueryRow(ctx, `SELECT `+connectionCols+` FROM connections WHERE id = $1`, id))
	if err != nil {
		return domain.Connection{}, fmt.Errorf("postgres: get connection: %w", mapErr(err, store.ErrConflict))
	}
	return c, nil
}

// List filters by owner and provider; an empty value means "any".
func (r connectionRepo) List(ctx context.Context, ownerID, provider string) ([]domain.Connection, error) {
	var w where
	if ownerID != "" {
		w.add("owner_id = %s", ownerID)
	}
	if provider != "" {
		w.add("provider = %s", provider)
	}
	out, err := queryAll(ctx, r.s.pool, scanConnection,
		`SELECT `+connectionCols+` FROM connections`+w.sql()+` ORDER BY created_at, id`, w.args...) //nolint:gosec // G202: clauses are constants with bound values
	if err != nil {
		return nil, fmt.Errorf("postgres: list connections: %w", err)
	}
	return out, nil
}

// Update changes the name and config only.
func (r connectionRepo) Update(ctx context.Context, c domain.Connection) error {
	cfg, err := jsonText("connection config", c.Config)
	if err != nil {
		return err
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = r.s.now()
	}
	tag, err := r.s.pool.Exec(ctx, `UPDATE connections SET name = $1, config = $2, updated_at = $3 WHERE id = $4`,
		c.Name, cfg, ms(c.UpdatedAt), c.ID)
	if err := mustAffect(tag, err, store.ErrConflict); err != nil {
		return fmt.Errorf("postgres: update connection: %w", err)
	}
	return nil
}

func (r connectionRepo) SetSecret(ctx context.Context, id string, enc domain.EncryptedSecret, hint string) error {
	blob, keyID, err := secretCols(enc)
	if err != nil {
		return err
	}
	tag, err := r.s.pool.Exec(ctx,
		`UPDATE connections SET secret_blob = $1, secret_key_id = $2, secret_hint = $3, updated_at = $4 WHERE id = $5`,
		blob, keyID, hint, ms(r.s.now()), id)
	if err := mustAffect(tag, err, store.ErrConflict); err != nil {
		return fmt.Errorf("postgres: set connection secret: %w", err)
	}
	return nil
}

// Delete fails with ErrConflict while an endpoint references the connection
// (ON DELETE RESTRICT).
func (r connectionRepo) Delete(ctx context.Context, id string) error {
	tag, err := r.s.pool.Exec(ctx, `DELETE FROM connections WHERE id = $1`, id)
	if err := mustAffect(tag, err, store.ErrConflict); err != nil {
		return fmt.Errorf("postgres: delete connection: %w", err)
	}
	return nil
}
