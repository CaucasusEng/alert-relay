package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/NoobforAl/alert-relay/internal/store"
)

// SQLSTATE codes the store maps or retries on.
const (
	pgUniqueViolation     = "23505"
	pgForeignKeyViolation = "23503"
	pgSerializationFail   = "40001"
	pgDeadlockDetected    = "40P01"
)

// ms converts a time to unix milliseconds; the zero time is stored as 0
// ("absent").
func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// fromMS converts stored unix milliseconds back to a UTC time; 0 is the zero time.
func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v).UTC()
}

// nullStr maps "" to NULL (dedupe_key, connection_id and payload).
func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// jsonText returns raw as a JSON column value; empty means "{}". Invalid JSON is
// rejected before it reaches the database.
func jsonText(what string, raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "{}", nil
	}
	if !json.Valid(raw) {
		return "", fmt.Errorf("store: %s is not valid JSON", what)
	}
	return string(raw), nil
}

// mapErr translates driver errors to the store sentinels. fkErr is the sentinel
// returned for a foreign-key violation (a missing parent on insert is
// store.ErrNotFound, a blocked delete is store.ErrConflict).
func mapErr(err, fkErr error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pe.Code {
		case pgForeignKeyViolation:
			return fmt.Errorf("%w: foreign key", fkErr)
		case pgUniqueViolation:
			return fmt.Errorf("%w: unique constraint", store.ErrConflict)
		}
	}
	return err
}

func retryable(err error) bool {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	return ok && (pe.Code == pgDeadlockDetected || pe.Code == pgSerializationFail)
}

const txAttempts = 3

// withTx runs fn in one transaction. A deadlock or serialization failure rolls
// the transaction back and runs fn again (up to txAttempts), so fn must not
// keep state between runs.
func (s *Store) withTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	var err error
	for attempt := 1; attempt <= txAttempts; attempt++ {
		err = s.runTx(ctx, fn)
		if err == nil || !retryable(err) || ctx.Err() != nil {
			return err
		}
	}
	return err
}

func (s *Store) runTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("postgres: begin transaction: %w", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("postgres: commit transaction: %w", err)
	}
	return nil
}

// scanner is satisfied by pgx.Row and pgx.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// queryAll runs q and scans every row with scan; rows are always closed before
// it returns, so it is safe inside a transaction.
func queryAll[T any](ctx context.Context, db querier, scan func(scanner) (T, error), q string, args ...any) ([]T, error) {
	rows, err := db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}
	return out, nil
}

func scanString(r scanner) (string, error) {
	var s string
	err := r.Scan(&s)
	return s, err
}

// mustAffect fails with ErrNotFound when the command touched no row.
func mustAffect(tag pgconn.CommandTag, err, fkErr error) error {
	if err != nil {
		return mapErr(err, fkErr)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

// Pagination.

const (
	defaultPageLimit = 50
	maxPageLimit     = 200
)

func clampLimit(n int) int {
	switch {
	case n <= 0:
		return defaultPageLimit
	case n > maxPageLimit:
		return maxPageLimit
	}
	return n
}

// encodeCursor builds the opaque keyset cursor (sort timestamp in ms + id).
func encodeCursor(tsMS int64, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(tsMS, 10) + "|" + id))
}

func decodeCursor(c string) (int64, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return 0, "", errors.New("store: invalid cursor")
	}
	tsStr, id, ok := strings.Cut(string(raw), "|")
	if !ok {
		return 0, "", errors.New("store: invalid cursor")
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return 0, "", errors.New("store: invalid cursor")
	}
	return ts, id, nil
}

// where accumulates WHERE clauses with numbered placeholders.
type where struct {
	clauses []string
	args    []any
}

// add appends a clause; every "%s" in format is replaced by the placeholder of
// the corresponding value.
func (w *where) add(format string, vals ...any) {
	ph := make([]any, len(vals))
	for i, v := range vals {
		w.args = append(w.args, v)
		ph[i] = "$" + strconv.Itoa(len(w.args))
	}
	w.clauses = append(w.clauses, fmt.Sprintf(format, ph...))
}

// sql returns " WHERE a AND b" or "".
func (w *where) sql() string {
	if len(w.clauses) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(w.clauses, " AND ")
}

// arg registers a standalone value and returns its placeholder.
func (w *where) arg(v any) string {
	w.args = append(w.args, v)
	return "$" + strconv.Itoa(len(w.args))
}
