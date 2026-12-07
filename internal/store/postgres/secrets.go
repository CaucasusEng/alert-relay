package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type secretRepo struct{ s *Store }

const labelPrimary = "primary"

const endpointKeyCols = `id, endpoint_id, label, secret_blob, secret_key_id, hint, created_at, expires_at`

func scanEndpointSecret(r scanner) (domain.EndpointSecret, error) {
	var (
		es               domain.EndpointSecret
		created, expires int64
	)
	if err := r.Scan(&es.ID, &es.EndpointID, &es.Label, &es.Enc.Blob, &es.Enc.KeyID, &es.Hint, &created, &expires); err != nil {
		return domain.EndpointSecret{}, err
	}
	es.CreatedAt = fromMS(created)
	es.ExpiresAt = fromMS(expires)
	return es, nil
}

// Active returns the primary secret first, then a previous one that has not
// expired at now.
func (r secretRepo) Active(ctx context.Context, endpointID string, now time.Time) ([]domain.EndpointSecret, error) {
	out, err := queryAll(ctx, r.s.pool, scanEndpointSecret, `SELECT `+endpointKeyCols+` FROM endpoint_secrets
 WHERE endpoint_id = $1 AND (label = 'primary' OR expires_at = 0 OR expires_at > $2)
 ORDER BY CASE label WHEN 'primary' THEN 0 ELSE 1 END`, endpointID, ms(now))
	if err != nil {
		return nil, fmt.Errorf("postgres: list active secrets: %w", err)
	}
	return out, nil
}

// Rotate demotes the current primary to "previous" (replacing any older
// previous) and inserts newPrimary, all in one transaction.
func (r secretRepo) Rotate(ctx context.Context, newPrimary domain.EndpointSecret, previousExpiresAt time.Time) error {
	if len(newPrimary.Enc.Blob) == 0 || newPrimary.Enc.KeyID == "" {
		return fmt.Errorf("store: rotate needs an encrypted secret with a key id")
	}
	if newPrimary.ID == "" {
		newPrimary.ID = domain.NewID()
	}
	if newPrimary.CreatedAt.IsZero() {
		newPrimary.CreatedAt = r.s.now()
	}
	err := r.s.withTx(ctx, func(tx pgx.Tx) error {
		// Serialise rotations of one endpoint (the endpoint row is the mutex).
		if _, err := tx.Exec(ctx, `SELECT 1 FROM endpoints WHERE id = $1 FOR UPDATE`, newPrimary.EndpointID); err != nil {
			return fmt.Errorf("lock endpoint row: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM endpoint_secrets WHERE endpoint_id = $1 AND label = 'previous'`,
			newPrimary.EndpointID); err != nil {
			return fmt.Errorf("delete previous secret: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE endpoint_secrets SET label = 'previous', expires_at = $1
 WHERE endpoint_id = $2 AND label = 'primary'`, ms(previousExpiresAt), newPrimary.EndpointID); err != nil {
			return fmt.Errorf("demote primary secret: %w", err)
		}
		_, err := tx.Exec(ctx, `INSERT INTO endpoint_secrets (`+endpointKeyCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			newPrimary.ID, newPrimary.EndpointID, labelPrimary, newPrimary.Enc.Blob, newPrimary.Enc.KeyID,
			newPrimary.Hint, ms(newPrimary.CreatedAt), ms(newPrimary.ExpiresAt))
		return mapErr(err, store.ErrNotFound)
	})
	if err != nil {
		return fmt.Errorf("postgres: rotate endpoint secret: %w", err)
	}
	return nil
}

// FinishRotation deletes the previous secret immediately (no error when there
// is none).
func (r secretRepo) FinishRotation(ctx context.Context, endpointID string) error {
	if _, err := r.s.pool.Exec(ctx,
		`DELETE FROM endpoint_secrets WHERE endpoint_id = $1 AND label = 'previous'`, endpointID); err != nil {
		return fmt.Errorf("postgres: finish secret rotation: %w", err)
	}
	return nil
}
