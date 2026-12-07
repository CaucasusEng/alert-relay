package sqlite

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	msqlite "modernc.org/sqlite"

	"github.com/NoobforAl/alert-relay/internal/store"
)

// sqliteConstraint is the primary result code SQLITE_CONSTRAINT.
const sqliteConstraint = 19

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

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// nullStr maps "" to NULL (used for dedupe_key, connection_id and payload).
func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// jsonText returns raw as a JSON text column value; empty means "{}". Invalid
// JSON is rejected before it reaches the CHECK constraint.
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
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	var se *msqlite.Error
	if errors.As(err, &se) && se.Code()&0xff == sqliteConstraint {
		msg := se.Error()
		switch {
		case strings.Contains(msg, "FOREIGN KEY"):
			return fmt.Errorf("%w: foreign key", fkErr)
		case strings.Contains(msg, "UNIQUE"), strings.Contains(msg, "PRIMARY KEY"):
			return fmt.Errorf("%w: unique constraint", store.ErrConflict)
		}
	}
	return err
}

// withTx runs fn in one transaction on the write pool (BEGIN IMMEDIATE through
// _txlock=immediate). fn must use only the tx: the pool has a single
// connection, so touching the pool inside fn would deadlock.
func (s *Store) withTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: begin transaction: %w", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlite: commit transaction: %w", err)
	}
	return nil
}

// scanner is satisfied by *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// queryer is satisfied by *sql.DB and *sql.Tx.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// queryAll runs q and scans every row with scan; rows are always closed before
// it returns, so it is safe inside a transaction.
func queryAll[T any](ctx context.Context, db queryer, scan func(scanner) (T, error), q string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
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

// affected returns the rows affected by res, or ErrNotFound when zero.
func affected(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	if res == nil {
		return 0, errors.New("no exec result")
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected: %w", err)
	}
	return n, nil
}

func mustAffect(res sql.Result, err error, fkErr error) error {
	n, err := affected(res, err)
	if err != nil {
		return mapErr(err, fkErr)
	}
	if n == 0 {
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

// placeholders returns "?,?,?" for n values.
func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
