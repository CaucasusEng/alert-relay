package storetest

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/store"
)

// Column is one table column in dialect-neutral form.
type Column struct {
	Name    string
	Type    string // logical type: integer | text | blob
	NotNull bool   // primary-key columns are always reported as NOT NULL
}

// Index is one explicitly created index (CREATE INDEX), not a PK or a
// constraint-backed index.
type Index struct {
	Name    string
	Columns []string
	Unique  bool
	Partial bool // has a WHERE predicate (the predicate text is dialect specific and not compared)
}

// Table is one table in dialect-neutral form.
type Table struct {
	Name    string
	Columns map[string]Column
	PK      []string
	// Uniques lists UNIQUE constraints as comma-joined column lists.
	Uniques []string
	Indexes map[string]Index
}

// Schema maps table name to Table. Bookkeeping tables (goose_db_version,
// whatsmeow_*, sqlite_*) are excluded by Introspect.
type Schema map[string]Table

// scanRows runs query and calls each for every row; the rows are always closed.
func scanRows(ctx context.Context, db *sql.DB, query string, each func(*sql.Rows) error) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := each(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// skipTable reports whether a table is outside the application schema.
func skipTable(name string) bool {
	return name == "goose_db_version" || strings.HasPrefix(name, "whatsmeow_") || strings.HasPrefix(name, "sqlite_")
}

// Introspect reads the application schema through db. dialect is
// store.Store.Dialect(): "sqlite" (pragma functions) or "postgres"
// (information_schema plus pg_index for explicit indexes).
func Introspect(ctx context.Context, db *sql.DB, dialect string) (Schema, error) {
	switch dialect {
	case "sqlite":
		return introspectSQLite(ctx, db)
	case "postgres":
		return introspectPostgres(ctx, db)
	default:
		return nil, fmt.Errorf("introspect: unknown dialect %q", dialect)
	}
}

func introspectSQLite(ctx context.Context, db *sql.DB) (Schema, error) {
	var names []string
	err := scanRows(ctx, db, `SELECT name FROM sqlite_master WHERE type = 'table'`, func(r *sql.Rows) error {
		var n string
		if err := r.Scan(&n); err != nil {
			return err
		}
		if !skipTable(n) {
			names = append(names, n)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}

	out := Schema{}
	for _, n := range names {
		tb := Table{Name: n, Columns: map[string]Column{}, Indexes: map[string]Index{}}
		if err := sqliteColumns(ctx, db, &tb); err != nil {
			return nil, err
		}
		if err := sqliteIndexes(ctx, db, &tb); err != nil {
			return nil, err
		}
		out[n] = tb
	}
	return out, nil
}

func sqliteColumns(ctx context.Context, db *sql.DB, tb *Table) error {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info("%s")`, tb.Name))
	if err != nil {
		return fmt.Errorf("table_info %s: %w", tb.Name, err)
	}
	defer func() { _ = rows.Close() }()
	type pkCol struct {
		name string
		ord  int
	}
	var pks []pkCol
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan table_info %s: %w", tb.Name, err)
		}
		c := Column{Name: name, Type: normaliseSQLiteType(typ), NotNull: notnull == 1 || pk > 0}
		tb.Columns[name] = c
		if pk > 0 {
			pks = append(pks, pkCol{name, pk})
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("table_info %s: %w", tb.Name, err)
	}
	sort.Slice(pks, func(i, j int) bool { return pks[i].ord < pks[j].ord })
	for _, p := range pks {
		tb.PK = append(tb.PK, p.name)
	}
	return nil
}

func sqliteIndexes(ctx context.Context, db *sql.DB, tb *Table) error {
	type idx struct {
		name           string
		unique, origin string
		partial        int
	}
	var list []idx
	err := scanRows(ctx, db, fmt.Sprintf(`PRAGMA index_list("%s")`, tb.Name), func(r *sql.Rows) error {
		var (
			seq     int
			i       idx
			unique  int
			origin  string
			partial int
		)
		if err := r.Scan(&seq, &i.name, &unique, &origin, &partial); err != nil {
			return err
		}
		i.unique, i.origin, i.partial = fmt.Sprint(unique), origin, partial
		list = append(list, i)
		return nil
	})
	if err != nil {
		return fmt.Errorf("index_list %s: %w", tb.Name, err)
	}

	for _, i := range list {
		if i.origin == "pk" {
			continue
		}
		cols, err := sqliteIndexColumns(ctx, db, i.name)
		if err != nil {
			return err
		}
		switch i.origin {
		case "u":
			tb.Uniques = append(tb.Uniques, strings.Join(cols, ","))
		default:
			tb.Indexes[i.name] = Index{Name: i.name, Columns: cols, Unique: i.unique == "1", Partial: i.partial == 1}
		}
	}
	sort.Strings(tb.Uniques)
	return nil
}

func sqliteIndexColumns(ctx context.Context, db *sql.DB, index string) ([]string, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA index_info("%s")`, index))
	if err != nil {
		return nil, fmt.Errorf("index_info %s: %w", index, err)
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var (
			seqno, cid int
			name       sql.NullString
		)
		if err := rows.Scan(&seqno, &cid, &name); err != nil {
			return nil, fmt.Errorf("scan index_info %s: %w", index, err)
		}
		cols = append(cols, name.String)
	}
	return cols, rows.Err()
}

func normaliseSQLiteType(t string) string {
	switch strings.ToUpper(strings.TrimSpace(t)) {
	case "INTEGER", "INT", "BIGINT", "BOOLEAN":
		return "integer"
	case "TEXT", "VARCHAR", "JSON", "JSONB":
		return "text"
	case "BLOB":
		return "blob"
	default:
		return strings.ToLower(t)
	}
}

func normalisePostgresType(t string) string {
	switch strings.ToLower(t) {
	case "bigint", "integer", "smallint", "boolean":
		return "integer"
	case "text", "character varying", "character", "jsonb", "json":
		return "text"
	case "bytea":
		return "blob"
	default:
		return strings.ToLower(t)
	}
}

func introspectPostgres(ctx context.Context, db *sql.DB) (Schema, error) {
	out := Schema{}
	// Tables.
	err := scanRows(ctx, db, `SELECT table_name FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`, func(r *sql.Rows) error {
		var n string
		if err := r.Scan(&n); err != nil {
			return err
		}
		if !skipTable(n) {
			out[n] = Table{Name: n, Columns: map[string]Column{}, Indexes: map[string]Index{}}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}

	// Columns.
	err = scanRows(ctx, db, `SELECT table_name, column_name, data_type, is_nullable
		FROM information_schema.columns WHERE table_schema = current_schema()
		ORDER BY table_name, ordinal_position`, func(r *sql.Rows) error {
		var table, col, typ, nullable string
		if err := r.Scan(&table, &col, &typ, &nullable); err != nil {
			return err
		}
		if tb, ok := out[table]; ok {
			tb.Columns[col] = Column{Name: col, Type: normalisePostgresType(typ), NotNull: nullable == "NO"}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list columns: %w", err)
	}

	// Primary keys and UNIQUE constraints, columns in key order.
	type ckey struct{ table, name, kind string }
	cols := map[ckey][]string{}
	var order []ckey
	err = scanRows(ctx, db, `SELECT tc.table_name, tc.constraint_name, tc.constraint_type, kcu.column_name
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
		  ON kcu.constraint_name = tc.constraint_name AND kcu.table_schema = tc.table_schema AND kcu.table_name = tc.table_name
		WHERE tc.table_schema = current_schema() AND tc.constraint_type IN ('PRIMARY KEY', 'UNIQUE')
		ORDER BY tc.table_name, tc.constraint_name, kcu.ordinal_position`, func(r *sql.Rows) error {
		var k ckey
		var col string
		if err := r.Scan(&k.table, &k.name, &k.kind, &col); err != nil {
			return err
		}
		if _, ok := cols[k]; !ok {
			order = append(order, k)
		}
		cols[k] = append(cols[k], col)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list constraints: %w", err)
	}
	for _, k := range order {
		tb, ok := out[k.table]
		if !ok {
			continue
		}
		if k.kind == "PRIMARY KEY" {
			tb.PK = cols[k]
			for _, c := range cols[k] {
				col := tb.Columns[c]
				col.NotNull = true
				tb.Columns[c] = col
			}
		} else {
			tb.Uniques = append(tb.Uniques, strings.Join(cols[k], ","))
		}
		out[k.table] = tb
	}
	for name, tb := range out {
		sort.Strings(tb.Uniques)
		out[name] = tb
	}

	// Explicit indexes: everything that is neither a PK nor backs a constraint.
	irows, err := db.QueryContext(ctx, `SELECT t.relname, i.relname, ix.indisunique, (ix.indpred IS NOT NULL),
			array_to_string(ARRAY(
				SELECT a.attname
				FROM unnest(string_to_array(ix.indkey::text, ' ')::int2[]) WITH ORDINALITY AS k(attnum, ord)
				JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum
				ORDER BY k.ord), ',')
		FROM pg_index ix
		JOIN pg_class t ON t.oid = ix.indrelid
		JOIN pg_class i ON i.oid = ix.indexrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE n.nspname = current_schema() AND NOT ix.indisprimary
		  AND NOT EXISTS (SELECT 1 FROM pg_constraint c WHERE c.conindid = ix.indexrelid)`)
	if err != nil {
		return nil, fmt.Errorf("list indexes: %w", err)
	}
	defer func() { _ = irows.Close() }()
	for irows.Next() {
		var table, name, colList string
		var unique, partial bool
		if err := irows.Scan(&table, &name, &unique, &partial, &colList); err != nil {
			return nil, fmt.Errorf("scan index: %w", err)
		}
		if tb, ok := out[table]; ok {
			tb.Indexes[name] = Index{Name: name, Columns: strings.Split(colList, ","), Unique: unique, Partial: partial}
		}
	}
	return out, irows.Err()
}

// CompareSchemas returns one human-readable line per difference between two
// schemas; empty means parity. nameA and nameB label the sides in the lines.
func CompareSchemas(a, b Schema, nameA, nameB string) []string {
	var diffs []string
	addf := func(format string, args ...any) { diffs = append(diffs, fmt.Sprintf(format, args...)) }

	for _, name := range sortedKeys(a) {
		if _, ok := b[name]; !ok {
			addf("table %s exists in %s but not in %s", name, nameA, nameB)
		}
	}
	for _, name := range sortedKeys(b) {
		ta, ok := a[name]
		if !ok {
			addf("table %s exists in %s but not in %s", name, nameB, nameA)
			continue
		}
		tb := b[name]
		diffs = append(diffs, compareTable(ta, tb, nameA, nameB)...)
	}
	return diffs
}

func compareTable(a, b Table, nameA, nameB string) []string {
	var diffs []string
	addf := func(format string, args ...any) {
		diffs = append(diffs, fmt.Sprintf("table %s: ", a.Name)+fmt.Sprintf(format, args...))
	}
	for _, c := range sortedKeys(a.Columns) {
		cb, ok := b.Columns[c]
		if !ok {
			addf("column %s exists in %s but not in %s", c, nameA, nameB)
			continue
		}
		ca := a.Columns[c]
		if ca.Type != cb.Type {
			addf("column %s type %s (%s) vs %s (%s)", c, ca.Type, nameA, cb.Type, nameB)
		}
		if ca.NotNull != cb.NotNull {
			addf("column %s not-null %v (%s) vs %v (%s)", c, ca.NotNull, nameA, cb.NotNull, nameB)
		}
	}
	for _, c := range sortedKeys(b.Columns) {
		if _, ok := a.Columns[c]; !ok {
			addf("column %s exists in %s but not in %s", c, nameB, nameA)
		}
	}
	if !slices.Equal(a.PK, b.PK) {
		addf("primary key (%s) in %s vs (%s) in %s", strings.Join(a.PK, ","), nameA, strings.Join(b.PK, ","), nameB)
	}
	ua, ub := slices.Clone(a.Uniques), slices.Clone(b.Uniques)
	sort.Strings(ua)
	sort.Strings(ub)
	if !slices.Equal(ua, ub) {
		addf("unique constraints %v in %s vs %v in %s", ua, nameA, ub, nameB)
	}
	for _, n := range sortedKeys(a.Indexes) {
		ib, ok := b.Indexes[n]
		if !ok {
			addf("index %s exists in %s but not in %s", n, nameA, nameB)
			continue
		}
		ia := a.Indexes[n]
		if !slices.Equal(ia.Columns, ib.Columns) {
			addf("index %s columns %v (%s) vs %v (%s)", n, ia.Columns, nameA, ib.Columns, nameB)
		}
		if ia.Unique != ib.Unique {
			addf("index %s unique %v (%s) vs %v (%s)", n, ia.Unique, nameA, ib.Unique, nameB)
		}
		if ia.Partial != ib.Partial {
			addf("index %s partial %v (%s) vs %v (%s)", n, ia.Partial, nameA, ib.Partial, nameB)
		}
	}
	for _, n := range sortedKeys(b.Indexes) {
		if _, ok := a.Indexes[n]; !ok {
			addf("index %s exists in %s but not in %s", n, nameB, nameA)
		}
	}
	return diffs
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// RunSchemaParity is the body of TestSchemaParity: it opens one store per
// dialect, introspects both through their WhatsmeowDB handles and requires
// identical tables, columns (name, logical type, nullability), primary keys,
// unique constraints and explicit indexes.
//
// It lives where both constructors are importable (store/postgres test files):
//
//	func TestSchemaParity(t *testing.T) {
//		storetest.RunSchemaParity(t, newSQLiteStore, newPostgresStore)
//	}
//
// newPostgres must call PostgresDSN, so the test skips (or fails with
// ALERT_RELAY_REQUIRE_PG=1) when no Postgres is available. The SQLite store is
// opened only after Postgres is known to be available.
func RunSchemaParity(t *testing.T, newSQLite, newPostgres func(t *testing.T) store.Store) {
	t.Helper()
	pg := newPostgres(t) // skips or fails first when Postgres is unavailable
	lite := newSQLite(t)
	require.Equal(t, "postgres", pg.Dialect())
	require.Equal(t, "sqlite", lite.Dialect())

	load := func(s store.Store) Schema {
		db, _ := s.WhatsmeowDB()
		require.NotNil(t, db)
		sc, err := Introspect(t.Context(), db, s.Dialect())
		require.NoError(t, err)
		return sc
	}
	sa, sb := load(lite), load(pg)
	require.GreaterOrEqual(t, len(sa), 12, "the introspection found the application tables")
	diffs := CompareSchemas(sa, sb, "sqlite", "postgres")
	assert.Empty(t, diffs, "schema drift between dialects:\n%s", strings.Join(diffs, "\n"))
}
