package sqlite

import (
	"context"
	"database/sql"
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
		keyID            sql.NullString
		created, updated int64
	)
	if err := r.Scan(&c.ID, &c.OwnerID, &c.Provider, &c.Name, &cfg, &blob, &keyID, &c.Hint, &created, &updated); err != nil {
		return domain.Connection{}, err
	}
	c.Config = json.RawMessage(cfg)
	c.Secret = domain.EncryptedSecret{KeyID: keyID.String, Blob: blob}
	c.CreatedAt = fromMS(created)
	c.UpdatedAt = fromMS(updated)
	return c, nil
}

// secretCols returns the (blob, key id) column values; a secret is either fully
// present or fully absent (CHECK constraint ck_connections_secret).
func secretCols(enc domain.EncryptedSecret) (blob any, keyID any, err error) {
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
	_, err = r.s.wdb.ExecContext(ctx, `INSERT INTO connections (`+connectionCols+`) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		c.ID, c.OwnerID, c.Provider, c.Name, cfg, blob, keyID, c.Hint, ms(c.CreatedAt), ms(c.UpdatedAt))
	if err != nil {
		return fmt.Errorf("sqlite: create connection: %w", mapErr(err, store.ErrNotFound))
	}
	return nil
}

func (r connectionRepo) Get(ctx context.Context, id string) (domain.Connection, error) {
	c, err := scanConnection(r.s.rdb.QueryRowContext(ctx, `SELECT `+connectionCols+` FROM connections WHERE id = ?`, id))
	if err != nil {
		return domain.Connection{}, fmt.Errorf("sqlite: get connection: %w", mapErr(err, store.ErrConflict))
	}
	return c, nil
}

// List filters by owner and provider; an empty value means "any".
func (r connectionRepo) List(ctx context.Context, ownerID, provider string) ([]domain.Connection, error) {
	q := `SELECT ` + connectionCols + ` FROM connections WHERE 1 = 1`
	var args []any
	if ownerID != "" {
		q += ` AND owner_id = ?`
		args = append(args, ownerID)
	}
	if provider != "" {
		q += ` AND provider = ?`
		args = append(args, provider)
	}
	q += ` ORDER BY created_at, id`
	rows, err := r.s.rdb.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list connections: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Connection
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlite: list connections: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: list connections: %w", err)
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
	res, err := r.s.wdb.ExecContext(ctx, `UPDATE connections SET name = ?, config = ?, updated_at = ? WHERE id = ?`,
		c.Name, cfg, ms(c.UpdatedAt), c.ID)
	if err = mustAffect(res, err, store.ErrConflict); err != nil {
		return fmt.Errorf("sqlite: update connection: %w", err)
	}
	return nil
}

func (r connectionRepo) SetSecret(ctx context.Context, id string, enc domain.EncryptedSecret, hint string) error {
	blob, keyID, err := secretCols(enc)
	if err != nil {
		return err
	}
	res, err := r.s.wdb.ExecContext(ctx,
		`UPDATE connections SET secret_blob = ?, secret_key_id = ?, secret_hint = ?, updated_at = ? WHERE id = ?`,
		blob, keyID, hint, ms(r.s.now()), id)
	if err = mustAffect(res, err, store.ErrConflict); err != nil {
		return fmt.Errorf("sqlite: set connection secret: %w", err)
	}
	return nil
}

// Delete fails with ErrConflict while an endpoint references the connection
// (ON DELETE RESTRICT).
func (r connectionRepo) Delete(ctx context.Context, id string) error {
	res, err := r.s.wdb.ExecContext(ctx, `DELETE FROM connections WHERE id = ?`, id)
	if err = mustAffect(res, err, store.ErrConflict); err != nil {
		return fmt.Errorf("sqlite: delete connection: %w", err)
	}
	return nil
}
