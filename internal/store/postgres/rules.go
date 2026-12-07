package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type ruleRepo struct{ s *Store }

const ruleCols = `id, endpoint_id, position, name, enabled, match_spec, action, template,
 destination_override, continue_matching, mute_until, created_at, updated_at`

func scanRule(r scanner) (domain.Rule, error) {
	var (
		ru               domain.Rule
		spec, action     string
		override         string
		mute             int64
		created, updated int64
	)
	if err := r.Scan(&ru.ID, &ru.EndpointID, &ru.Position, &ru.Name, &ru.Enabled, &spec, &action, &ru.Template,
		&override, &ru.Continue, &mute, &created, &updated); err != nil {
		return domain.Rule{}, err
	}
	if err := json.Unmarshal([]byte(spec), &ru.Match); err != nil {
		return domain.Rule{}, fmt.Errorf("postgres: decode rule match_spec: %w", err)
	}
	ru.Action = domain.RuleAction(action)
	ru.DestinationOverride = json.RawMessage(override)
	ru.MuteUntil = fromMS(mute)
	ru.CreatedAt = fromMS(created)
	ru.UpdatedAt = fromMS(updated)
	return ru, nil
}

func ruleArgs(ru domain.Rule) (spec, override, action string, err error) {
	raw, err := json.Marshal(ru.Match)
	if err != nil {
		return "", "", "", fmt.Errorf("store: encode rule match: %w", err)
	}
	if override, err = jsonText("rule destination override", ru.DestinationOverride); err != nil {
		return "", "", "", err
	}
	action = string(ru.Action)
	if action == "" {
		action = string(domain.ActionDeliver)
	}
	return string(raw), override, action, nil
}

// List returns the rules of an endpoint ordered by position.
func (r ruleRepo) List(ctx context.Context, endpointID string) ([]domain.Rule, error) {
	out, err := queryAll(ctx, r.s.pool, scanRule,
		`SELECT `+ruleCols+` FROM rules WHERE endpoint_id = $1 ORDER BY position, id`, endpointID)
	if err != nil {
		return nil, fmt.Errorf("postgres: list rules: %w", err)
	}
	return out, nil
}

func (r ruleRepo) Get(ctx context.Context, id string) (domain.Rule, error) {
	ru, err := scanRule(r.s.pool.QueryRow(ctx, `SELECT `+ruleCols+` FROM rules WHERE id = $1`, id))
	if err != nil {
		return domain.Rule{}, fmt.Errorf("postgres: get rule: %w", mapErr(err, store.ErrConflict))
	}
	return ru, nil
}

// Create inserts a rule; Position < 0 appends (max+1 within the endpoint).
func (r ruleRepo) Create(ctx context.Context, ru domain.Rule) error {
	spec, override, action, err := ruleArgs(ru)
	if err != nil {
		return err
	}
	if ru.ID == "" {
		ru.ID = domain.NewID()
	}
	now := r.s.now()
	if ru.CreatedAt.IsZero() {
		ru.CreatedAt = now
	}
	if ru.UpdatedAt.IsZero() {
		ru.UpdatedAt = ru.CreatedAt
	}
	err = r.s.withTx(ctx, func(tx pgx.Tx) error {
		pos := ru.Position
		if pos < 0 {
			// Lock the endpoint row so concurrent appends get distinct positions.
			if _, txErr := tx.Exec(ctx, `SELECT 1 FROM endpoints WHERE id = $1 FOR UPDATE`, ru.EndpointID); txErr != nil {
				return fmt.Errorf("lock endpoint row: %w", txErr)
			}
			if txErr := tx.QueryRow(ctx,
				`SELECT COALESCE(MAX(position), -1) + 1 FROM rules WHERE endpoint_id = $1`, ru.EndpointID).
				Scan(&pos); txErr != nil {
				return fmt.Errorf("next rule position: %w", txErr)
			}
		}
		_, txErr := tx.Exec(ctx, `INSERT INTO rules (`+ruleCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			ru.ID, ru.EndpointID, pos, ru.Name, ru.Enabled, spec, action, ru.Template, override,
			ru.Continue, ms(ru.MuteUntil), ms(ru.CreatedAt), ms(ru.UpdatedAt))
		return mapErr(txErr, store.ErrNotFound)
	})
	if err != nil {
		return fmt.Errorf("postgres: create rule: %w", err)
	}
	return nil
}

// Update rewrites every column except endpoint, position and creation time
// (positions change only through Reorder).
func (r ruleRepo) Update(ctx context.Context, ru domain.Rule) error {
	spec, override, action, err := ruleArgs(ru)
	if err != nil {
		return err
	}
	if ru.UpdatedAt.IsZero() {
		ru.UpdatedAt = r.s.now()
	}
	tag, err := r.s.pool.Exec(ctx, `UPDATE rules SET name = $1, enabled = $2, match_spec = $3, action = $4,
 template = $5, destination_override = $6, continue_matching = $7, mute_until = $8, updated_at = $9 WHERE id = $10`,
		ru.Name, ru.Enabled, spec, action, ru.Template, override, ru.Continue, ms(ru.MuteUntil),
		ms(ru.UpdatedAt), ru.ID)
	if err = mustAffect(tag, err, store.ErrConflict); err != nil {
		return fmt.Errorf("postgres: update rule: %w", err)
	}
	return nil
}

func (r ruleRepo) Delete(ctx context.Context, id string) error {
	tag, err := r.s.pool.Exec(ctx, `DELETE FROM rules WHERE id = $1`, id)
	if err = mustAffect(tag, err, store.ErrConflict); err != nil {
		return fmt.Errorf("postgres: delete rule: %w", err)
	}
	return nil
}

// Reorder rewrites positions 0..n-1. orderedIDs must be exactly the rule ids of
// the endpoint (any other set fails with ErrConflict and changes nothing).
func (r ruleRepo) Reorder(ctx context.Context, endpointID string, orderedIDs []string) error {
	err := r.s.withTx(ctx, func(tx pgx.Tx) error {
		existing, err := queryAll(ctx, tx, scanString,
			`SELECT id FROM rules WHERE endpoint_id = $1 ORDER BY id FOR UPDATE`, endpointID)
		if err != nil {
			return err
		}
		slices.Sort(existing) // Go byte order, independent of the collation
		want := slices.Clone(orderedIDs)
		slices.Sort(want)
		if !slices.Equal(want, existing) {
			return fmt.Errorf("%w: ordered ids differ from the endpoint's rule ids", store.ErrConflict)
		}
		now := ms(r.s.now())
		for i, id := range orderedIDs {
			if _, err := tx.Exec(ctx,
				`UPDATE rules SET position = $1, updated_at = $2 WHERE id = $3 AND endpoint_id = $4`,
				i, now, id, endpointID); err != nil {
				return fmt.Errorf("update rule position: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("postgres: reorder rules: %w", err)
	}
	return nil
}
