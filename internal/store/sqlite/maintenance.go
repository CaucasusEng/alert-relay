package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type maintenanceRepo struct{ s *Store }

const defaultPurgeBatch = 1000

// terminalStatuses lists the outbox states that retention may delete.
const terminalStatuses = `('delivered','dead','muted','suppressed','cancelled')`

// Purge runs one retention batch, every step bounded by BatchSize,
// then a passive WAL checkpoint. Pending and leased rows are never touched.
func (m maintenanceRepo) Purge(ctx context.Context, p store.PurgeParams) (store.PurgeResult, error) {
	batch := p.BatchSize
	if batch <= 0 {
		batch = defaultPurgeBatch
	}
	now := ms(p.Now)
	var res store.PurgeResult

	err := m.s.withTx(ctx, func(tx *sql.Tx) error {
		steps := []struct {
			dst *int64
			q   string
			arg []any
		}{
			{&res.Deliveries, `DELETE FROM deliveries WHERE id IN (SELECT id FROM deliveries
 WHERE status IN ` + terminalStatuses + ` AND updated_at < ? LIMIT ?)`, []any{ms(p.DeliveriesBefore), batch}},
			{&res.Requests, `DELETE FROM requests WHERE id IN (SELECT id FROM requests
 WHERE received_at < ? LIMIT ?)`, []any{ms(p.RequestsBefore), batch}},
			{&res.Payloads, `UPDATE requests SET payload = NULL WHERE id IN (SELECT id FROM requests
 WHERE payload IS NOT NULL AND received_at < ? LIMIT ?)`, []any{ms(p.PayloadsBefore), batch}},
			{&res.DedupeKeys, `UPDATE deliveries SET dedupe_key = NULL WHERE id IN (SELECT id FROM deliveries
 WHERE dedupe_key IS NOT NULL AND created_at < ? LIMIT ?)`, []any{ms(p.DedupeBefore), batch}},
			{&res.AdminSessions, `DELETE FROM admin_sessions WHERE id_hash IN (SELECT id_hash FROM admin_sessions
 WHERE expires_at <= ? LIMIT ?)`, []any{now, batch}},
			{&res.RepeatState, `DELETE FROM repeat_state WHERE rowid IN (SELECT rowid FROM repeat_state
 WHERE expires_at <= ? LIMIT ?)`, []any{now, batch}},
			{&res.EndpointSecrets, `DELETE FROM endpoint_secrets WHERE id IN (SELECT id FROM endpoint_secrets
 WHERE label = 'previous' AND expires_at <> 0 AND expires_at <= ? LIMIT ?)`, []any{now, batch}},
		}
		for _, st := range steps {
			r, err := tx.ExecContext(ctx, st.q, st.arg...)
			if err != nil {
				return fmt.Errorf("purge: %w", err)
			}
			if *st.dst, err = r.RowsAffected(); err != nil {
				return fmt.Errorf("purge rows affected: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return store.PurgeResult{}, fmt.Errorf("sqlite: purge: %w", err)
	}

	// Housekeeping: keep the WAL from growing. The result row
	// (busy, log, checkpointed) is irrelevant for a passive checkpoint.
	var busy, logFrames, ckpt int
	if err := m.s.wdb.QueryRowContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &logFrames, &ckpt); err != nil {
		return res, fmt.Errorf("sqlite: wal checkpoint: %w", err)
	}
	return res, nil
}

// SecretsNotUsingKey lists up to limit encrypted values whose key id differs
// from keyID: endpoint secrets first, then connections.
func (m maintenanceRepo) SecretsNotUsingKey(ctx context.Context, keyID string, limit int) ([]store.SecretRef, error) {
	if limit <= 0 {
		return nil, nil
	}
	var out []store.SecretRef
	for _, src := range []struct {
		kind store.SecretKind
		q    string
	}{
		{store.SecretEndpoint, `SELECT id, secret_key_id, secret_blob FROM endpoint_secrets
 WHERE secret_key_id <> ?1 ORDER BY id LIMIT ?2`},
		{store.SecretConnection, `SELECT id, secret_key_id, secret_blob FROM connections
 WHERE secret_key_id IS NOT NULL AND secret_key_id <> ?1 ORDER BY id LIMIT ?2`},
	} {
		room := limit - len(out)
		if room <= 0 {
			break
		}
		refs, err := queryAll(ctx, m.s.rdb, func(r scanner) (store.SecretRef, error) {
			ref := store.SecretRef{Kind: src.kind}
			err := r.Scan(&ref.ID, &ref.Enc.KeyID, &ref.Enc.Blob)
			return ref, err
		}, src.q, keyID, room)
		if err != nil {
			return nil, fmt.Errorf("sqlite: list secrets not using key: %w", err)
		}
		out = append(out, refs...)
	}
	return out, nil
}

// UpdateSecret replaces the encrypted value of one row.
func (m maintenanceRepo) UpdateSecret(ctx context.Context, ref store.SecretRef, enc domain.EncryptedSecret) error {
	if len(enc.Blob) == 0 || enc.KeyID == "" {
		return fmt.Errorf("store: update secret needs both blob and key id")
	}
	var q string
	switch ref.Kind {
	case store.SecretEndpoint:
		q = `UPDATE endpoint_secrets SET secret_blob = ?, secret_key_id = ? WHERE id = ?`
	case store.SecretConnection:
		q = `UPDATE connections SET secret_blob = ?, secret_key_id = ? WHERE id = ?`
	default:
		return fmt.Errorf("store: unknown secret kind %q", ref.Kind)
	}
	res, err := m.s.wdb.ExecContext(ctx, q, enc.Blob, enc.KeyID, ref.ID)
	if err = mustAffect(res, err, store.ErrConflict); err != nil {
		return fmt.Errorf("sqlite: update secret: %w", err)
	}
	return nil
}

// KeyIDsInUse returns every distinct key id stored in the database, sorted.
func (m maintenanceRepo) KeyIDsInUse(ctx context.Context) ([]string, error) {
	rows, err := m.s.rdb.QueryContext(ctx, `SELECT secret_key_id FROM endpoint_secrets
 UNION SELECT secret_key_id FROM connections WHERE secret_key_id IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list key ids: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("sqlite: list key ids: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: list key ids: %w", err)
	}
	slices.Sort(ids)
	return ids, nil
}
