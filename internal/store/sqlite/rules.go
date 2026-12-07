package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

type ruleRepo struct{ s *Store }

const ruleCols = `id, endpoint_id, position, name, enabled, match_spec, action, template,
 destination_override, continue_matching, mute_until, created_at, updated_at`

func scanRule(r scanner) (domain.Rule, error) {
	var (
		ru               domain.Rule
		enabled, cont    int
		spec, action     string
		override         string
		mute             int64
		created, updated int64
	)
	if err := r.Scan(&ru.ID, &ru.EndpointID, &ru.Position, &ru.Name, &enabled, &spec, &action, &ru.Template,
		&override, &cont, &mute, &created, &updated); err != nil {
		return domain.Rule{}, err
	}
	if err := json.Unmarshal([]byte(spec), &ru.Match); err != nil {
		return domain.Rule{}, fmt.Errorf("sqlite: decode rule match_spec: %w", err)
	}
	ru.Enabled = enabled != 0
	ru.Action = domain.RuleAction(action)
	ru.DestinationOverride = json.RawMessage(override)
	ru.Continue = cont != 0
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
	rows, err := r.s.rdb.QueryContext(ctx,
		`SELECT `+ruleCols+` FROM rules WHERE endpoint_id = ? ORDER BY position, id`, endpointID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list rules: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Rule
	for rows.Next() {
		ru, err := scanRule(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlite: list rules: %w", err)
		}
		out = append(out, ru)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: list rules: %w", err)
	}
	return out, nil
}

func (r ruleRepo) Get(ctx context.Context, id string) (domain.Rule, error) {
	ru, err := scanRule(r.s.rdb.QueryRowContext(ctx, `SELECT `+ruleCols+` FROM rules WHERE id = ?`, id))
	if err != nil {
		return domain.Rule{}, fmt.Errorf("sqlite: get rule: %w", mapErr(err, store.ErrConflict))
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
	err = r.s.withTx(ctx, func(tx *sql.Tx) error {
		if ru.Position < 0 {
			if txErr := tx.QueryRowContext(ctx,
				`SELECT COALESCE(MAX(position), -1) + 1 FROM rules WHERE endpoint_id = ?`, ru.EndpointID).
				Scan(&ru.Position); txErr != nil {
				return fmt.Errorf("next rule position: %w", txErr)
			}
		}
		_, txErr := tx.ExecContext(ctx, `INSERT INTO rules (`+ruleCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ru.ID, ru.EndpointID, ru.Position, ru.Name, b2i(ru.Enabled), spec, action, ru.Template, override,
			b2i(ru.Continue), ms(ru.MuteUntil), ms(ru.CreatedAt), ms(ru.UpdatedAt))
		return mapErr(txErr, store.ErrNotFound)
	})
	if err != nil {
		return fmt.Errorf("sqlite: create rule: %w", err)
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
	res, err := r.s.wdb.ExecContext(ctx, `UPDATE rules SET name = ?, enabled = ?, match_spec = ?, action = ?,
 template = ?, destination_override = ?, continue_matching = ?, mute_until = ?, updated_at = ? WHERE id = ?`,
		ru.Name, b2i(ru.Enabled), spec, action, ru.Template, override, b2i(ru.Continue), ms(ru.MuteUntil),
		ms(ru.UpdatedAt), ru.ID)
	if err = mustAffect(res, err, store.ErrConflict); err != nil {
		return fmt.Errorf("sqlite: update rule: %w", err)
	}
	return nil
}

func (r ruleRepo) Delete(ctx context.Context, id string) error {
	res, err := r.s.wdb.ExecContext(ctx, `DELETE FROM rules WHERE id = ?`, id)
	if err = mustAffect(res, err, store.ErrConflict); err != nil {
		return fmt.Errorf("sqlite: delete rule: %w", err)
	}
	return nil
}

// Reorder rewrites positions 0..n-1. orderedIDs must be exactly the rule ids of
// the endpoint (any other set fails with ErrConflict and changes nothing).
func (r ruleRepo) Reorder(ctx context.Context, endpointID string, orderedIDs []string) error {
	err := r.s.withTx(ctx, func(tx *sql.Tx) error {
		existing, err := queryAll(ctx, tx, scanString, `SELECT id FROM rules WHERE endpoint_id = ?`, endpointID)
		if err != nil {
			return err
		}
		want := slices.Clone(orderedIDs)
		slices.Sort(want)
		slices.Sort(existing)
		if !slices.Equal(want, existing) {
			return fmt.Errorf("%w: ordered ids differ from the endpoint's rule ids", store.ErrConflict)
		}
		now := ms(r.s.now())
		for i, id := range orderedIDs {
			if _, err := tx.ExecContext(ctx,
				`UPDATE rules SET position = ?, updated_at = ? WHERE id = ? AND endpoint_id = ?`,
				i, now, id, endpointID); err != nil {
				return fmt.Errorf("update rule position: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sqlite: reorder rules: %w", err)
	}
	return nil
}
