package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// Repeat suppression.

type repeatRepo struct{ s *Store }

// Seen returns the subset of hashes with an unexpired mark for the endpoint.
func (r repeatRepo) Seen(ctx context.Context, endpointID string, hashes []string, now time.Time) (map[string]bool, error) {
	seen := make(map[string]bool)
	if len(hashes) == 0 {
		return seen, nil
	}
	found, err := queryAll(ctx, r.s.pool, scanString, `SELECT state_hash FROM repeat_state
 WHERE endpoint_id = $1 AND expires_at > $2 AND state_hash = ANY($3)`, endpointID, ms(now), hashes)
	if err != nil {
		return nil, fmt.Errorf("postgres: read repeat state: %w", err)
	}
	for _, h := range found {
		seen[h] = true
	}
	return seen, nil
}

// WhatsApp display state.

type whatsappRepo struct{ s *Store }

const waRowID = "default"

const waCols = `id, owner_id, state, jid, phone, push_name, platform, reason, last_error, paired_at,
 last_connected_at, last_disconnected_at, logged_out_at, updated_at`

// Get returns the single session row, or a zero-state value when none was
// saved yet (never ErrNotFound).
func (r whatsappRepo) Get(ctx context.Context) (domain.WhatsAppSession, error) {
	var (
		w                                    domain.WhatsAppSession
		state                                string
		paired, connected, disconnected, out int64
		updated                              int64
	)
	err := r.s.pool.QueryRow(ctx, `SELECT `+waCols+` FROM whatsapp_sessions WHERE id = $1`, waRowID).
		Scan(&w.ID, &w.OwnerID, &state, &w.JID, &w.Phone, &w.PushName, &w.Platform, &w.Reason, &w.LastError,
			&paired, &connected, &disconnected, &out, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.WhatsAppSession{ID: waRowID, OwnerID: domain.DefaultOwnerID, State: domain.WADisconnected}, nil
	}
	if err != nil {
		return domain.WhatsAppSession{}, fmt.Errorf("postgres: get whatsapp session: %w", err)
	}
	w.State = domain.WhatsAppState(state)
	w.PairedAt = fromMS(paired)
	w.LastConnectedAt = fromMS(connected)
	w.LastDisconnectedAt = fromMS(disconnected)
	w.LoggedOutAt = fromMS(out)
	w.UpdatedAt = fromMS(updated)
	return w, nil
}

// Save upserts the single row (its id is always "default" in v1).
func (r whatsappRepo) Save(ctx context.Context, w domain.WhatsAppSession) error {
	if w.OwnerID == "" {
		w.OwnerID = domain.DefaultOwnerID
	}
	if w.State == "" {
		w.State = domain.WADisconnected
	}
	if w.UpdatedAt.IsZero() {
		w.UpdatedAt = r.s.now()
	}
	_, err := r.s.pool.Exec(ctx, `INSERT INTO whatsapp_sessions (`+waCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
 ON CONFLICT (id) DO UPDATE SET owner_id = excluded.owner_id, state = excluded.state, jid = excluded.jid,
  phone = excluded.phone, push_name = excluded.push_name, platform = excluded.platform, reason = excluded.reason,
  last_error = excluded.last_error, paired_at = excluded.paired_at, last_connected_at = excluded.last_connected_at,
  last_disconnected_at = excluded.last_disconnected_at, logged_out_at = excluded.logged_out_at,
  updated_at = excluded.updated_at`,
		waRowID, w.OwnerID, string(w.State), w.JID, w.Phone, w.PushName, w.Platform, w.Reason, w.LastError,
		ms(w.PairedAt), ms(w.LastConnectedAt), ms(w.LastDisconnectedAt), ms(w.LoggedOutAt), ms(w.UpdatedAt))
	if err != nil {
		return fmt.Errorf("postgres: save whatsapp session: %w", mapErr(err, store.ErrNotFound))
	}
	return nil
}

// Users.

type userRepo struct{ s *Store }

// EnsureDefault sets the username of the seeded default user and returns it.
func (r userRepo) EnsureDefault(ctx context.Context, username string) (domain.User, error) {
	var (
		u       domain.User
		created int64
	)
	err := r.s.pool.QueryRow(ctx, `UPDATE users SET username = $1 WHERE id = $2 RETURNING id, username, created_at`,
		username, domain.DefaultOwnerID).Scan(&u.ID, &u.Username, &created)
	if err != nil {
		return domain.User{}, fmt.Errorf("postgres: ensure default user: %w", mapErr(err, store.ErrConflict))
	}
	u.CreatedAt = fromMS(created)
	return u, nil
}

// Admin sessions.

type sessionRepo struct{ s *Store }

func (r sessionRepo) Create(ctx context.Context, a domain.AdminSession) error {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = r.s.now()
	}
	if a.LastSeenAt.IsZero() {
		a.LastSeenAt = a.CreatedAt
	}
	_, err := r.s.pool.Exec(ctx, `INSERT INTO admin_sessions (id_hash, user_id, csrf_token, created_at,
 last_seen_at, expires_at, remote_ip, user_agent) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		a.IDHash, a.UserID, a.CSRFToken, ms(a.CreatedAt), ms(a.LastSeenAt), ms(a.ExpiresAt), a.RemoteIP, a.UserAgent)
	if err != nil {
		return fmt.Errorf("postgres: create admin session: %w", mapErr(err, store.ErrNotFound))
	}
	return nil
}

// Get returns the session, or ErrNotFound when missing or expired at now.
func (r sessionRepo) Get(ctx context.Context, idHash string, now time.Time) (domain.AdminSession, error) {
	var (
		a                          domain.AdminSession
		created, lastSeen, expires int64
	)
	err := r.s.pool.QueryRow(ctx, `SELECT id_hash, user_id, csrf_token, created_at, last_seen_at, expires_at,
 remote_ip, user_agent FROM admin_sessions WHERE id_hash = $1 AND expires_at > $2`, idHash, ms(now)).
		Scan(&a.IDHash, &a.UserID, &a.CSRFToken, &created, &lastSeen, &expires, &a.RemoteIP, &a.UserAgent)
	if err != nil {
		return domain.AdminSession{}, fmt.Errorf("postgres: get admin session: %w", mapErr(err, store.ErrConflict))
	}
	a.CreatedAt = fromMS(created)
	a.LastSeenAt = fromMS(lastSeen)
	a.ExpiresAt = fromMS(expires)
	return a, nil
}

func (r sessionRepo) Touch(ctx context.Context, idHash string, lastSeen, newExpiry time.Time) error {
	tag, err := r.s.pool.Exec(ctx, `UPDATE admin_sessions SET last_seen_at = $1, expires_at = $2 WHERE id_hash = $3`,
		ms(lastSeen), ms(newExpiry), idHash)
	if err := mustAffect(tag, err, store.ErrConflict); err != nil {
		return fmt.Errorf("postgres: touch admin session: %w", err)
	}
	return nil
}

// Delete removes a session; deleting a missing one is not an error.
func (r sessionRepo) Delete(ctx context.Context, idHash string) error {
	if _, err := r.s.pool.Exec(ctx, `DELETE FROM admin_sessions WHERE id_hash = $1`, idHash); err != nil {
		return fmt.Errorf("postgres: delete admin session: %w", err)
	}
	return nil
}

func (r sessionRepo) DeleteForUser(ctx context.Context, userID string) error {
	if _, err := r.s.pool.Exec(ctx, `DELETE FROM admin_sessions WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("postgres: delete admin sessions of user: %w", err)
	}
	return nil
}

// Settings.

type settingsRepo struct{ s *Store }

func (r settingsRepo) Get(ctx context.Context, key string) (json.RawMessage, error) {
	var v string
	if err := r.s.pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, key).Scan(&v); err != nil {
		return nil, fmt.Errorf("postgres: get setting: %w", mapErr(err, store.ErrConflict))
	}
	return json.RawMessage(v), nil
}

func (r settingsRepo) Set(ctx context.Context, key string, value json.RawMessage) error {
	if !json.Valid(value) {
		return errors.New("store: setting value is not valid JSON")
	}
	_, err := r.s.pool.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, $3)
 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, string(value), ms(r.s.now()))
	if err != nil {
		return fmt.Errorf("postgres: set setting: %w", err)
	}
	return nil
}
