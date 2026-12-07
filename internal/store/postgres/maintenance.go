package postgres

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type maintenanceRepo struct{ s *Store }

const defaultPurgeBatch = 1000

// terminalStatuses lists the outbox states that retention may delete.
const terminalStatuses = `('delivered','dead','muted','suppressed','cancelled')`

// Purge runs one retention batch, every step bounded by BatchSize.
// Pending and leased rows are never touched. Rows locked by a concurrent
// transaction are skipped and picked up by the next batch.
func (m maintenanceRepo) Purge(ctx context.Context, p store.PurgeParams) (store.PurgeResult, error) {
	batch := p.BatchSize
	if batch <= 0 {
		batch = defaultPurgeBatch
	}
	now := ms(p.Now)
	var res store.PurgeResult

	err := m.s.withTx(ctx, func(tx pgx.Tx) error {
		res = store.PurgeResult{}
		steps := []struct {
			dst *int64
			q   string
			arg []any
		}{
			{&res.Deliveries, `DELETE FROM deliveries WHERE id IN (SELECT id FROM deliveries
 WHERE status IN ` + terminalStatuses + ` AND updated_at < $1 LIMIT $2 FOR UPDATE SKIP LOCKED)`,
				[]any{ms(p.DeliveriesBefore), batch}},
			{&res.Requests, `DELETE FROM requests WHERE id IN (SELECT id FROM requests
 WHERE received_at < $1 LIMIT $2 FOR UPDATE SKIP LOCKED)`, []any{ms(p.RequestsBefore), batch}},
			{&res.Payloads, `UPDATE requests SET payload = NULL WHERE id IN (SELECT id FROM requests
 WHERE payload IS NOT NULL AND received_at < $1 LIMIT $2 FOR UPDATE SKIP LOCKED)`, []any{ms(p.PayloadsBefore), batch}},
			{&res.DedupeKeys, `UPDATE deliveries SET dedupe_key = NULL WHERE id IN (SELECT id FROM deliveries
 WHERE dedupe_key IS NOT NULL AND created_at < $1 LIMIT $2 FOR UPDATE SKIP LOCKED)`, []any{ms(p.DedupeBefore), batch}},
			{&res.AdminSessions, `DELETE FROM admin_sessions WHERE id_hash IN (SELECT id_hash FROM admin_sessions
 WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED)`, []any{now, batch}},
			{&res.RepeatState, `DELETE FROM repeat_state WHERE ctid IN (SELECT ctid FROM repeat_state
 WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED)`, []any{now, batch}},
			{&res.EndpointSecrets, `DELETE FROM endpoint_secrets WHERE id IN (SELECT id FROM endpoint_secrets
 WHERE label = 'previous' AND expires_at <> 0 AND expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED)`, []any{now, batch}},
		}
		for _, st := range steps {
			tag, err := tx.Exec(ctx, st.q, st.arg...)
			if err != nil {
				return fmt.Errorf("purge: %w", err)
			}
			*st.dst = tag.RowsAffected()
		}
		return nil
	})
	if err != nil {
		return store.PurgeResult{}, fmt.Errorf("postgres: purge: %w", err)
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
 WHERE secret_key_id <> $1 ORDER BY id LIMIT $2`},
		{store.SecretConnection, `SELECT id, secret_key_id, secret_blob FROM connections
 WHERE secret_key_id IS NOT NULL AND secret_key_id <> $1 ORDER BY id LIMIT $2`},
	} {
		room := limit - len(out)
		if room <= 0 {
			break
		}
		refs, err := queryAll(ctx, m.s.pool, func(r scanner) (store.SecretRef, error) {
			ref := store.SecretRef{Kind: src.kind}
			err := r.Scan(&ref.ID, &ref.Enc.KeyID, &ref.Enc.Blob)
			return ref, err
		}, src.q, keyID, room)
		if err != nil {
			return nil, fmt.Errorf("postgres: list secrets not using key: %w", err)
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
		q = `UPDATE endpoint_secrets SET secret_blob = $1, secret_key_id = $2 WHERE id = $3`
	case store.SecretConnection:
		q = `UPDATE connections SET secret_blob = $1, secret_key_id = $2 WHERE id = $3`
	default:
		return fmt.Errorf("store: unknown secret kind %q", ref.Kind)
	}
	tag, err := m.s.pool.Exec(ctx, q, enc.Blob, enc.KeyID, ref.ID)
	if err = mustAffect(tag, err, store.ErrConflict); err != nil {
		return fmt.Errorf("postgres: update secret: %w", err)
	}
	return nil
}

// KeyIDsInUse returns every distinct key id stored in the database, sorted.
func (m maintenanceRepo) KeyIDsInUse(ctx context.Context) ([]string, error) {
	ids, err := queryAll(ctx, m.s.pool, scanString, `SELECT secret_key_id FROM endpoint_secrets
 UNION SELECT secret_key_id FROM connections WHERE secret_key_id IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("postgres: list key ids: %w", err)
	}
	slices.Sort(ids)
	return ids, nil
}
