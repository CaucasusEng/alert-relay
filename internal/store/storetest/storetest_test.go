package storetest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tbl(name string, cols map[string]Column, pk []string, uniques []string, idx ...Index) Table {
	t := Table{Name: name, Columns: cols, PK: pk, Uniques: uniques, Indexes: map[string]Index{}}
	for _, i := range idx {
		t.Indexes[i.Name] = i
	}
	return t
}

func baseSchema() Schema {
	return Schema{
		"endpoints": tbl("endpoints",
			map[string]Column{"id": {"id", "text", true}, "name": {"name", "text", true}, "enabled": {"enabled", "integer", true}},
			[]string{"id"}, []string{"owner_id,name"},
			Index{Name: "idx_endpoints_connection", Columns: []string{"connection_id"}},
			Index{Name: "uq_dedupe", Columns: []string{"dedupe_key"}, Unique: true, Partial: true}),
	}
}

func TestCompareSchemas_Identical(t *testing.T) {
	t.Parallel()
	assert.Empty(t, CompareSchemas(baseSchema(), baseSchema(), "a", "b"))
}

func TestCompareSchemas_ReportsEveryKindOfDrift(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(Schema)
		want   string
	}{
		{"missing table", func(s Schema) { delete(s, "endpoints") }, "table endpoints exists in a but not in b"},
		{"extra table", func(s Schema) { s["extra"] = tbl("extra", nil, nil, nil) }, "table extra exists in b but not in a"},
		{"missing column", func(s Schema) { delete(s["endpoints"].Columns, "name") }, "column name exists in a but not in b"},
		{"column type", func(s Schema) { s["endpoints"].Columns["name"] = Column{"name", "integer", true} }, "column name type text (a) vs integer (b)"},
		{"nullability", func(s Schema) { s["endpoints"].Columns["name"] = Column{"name", "text", false} }, "column name not-null true (a) vs false (b)"},
		{"primary key", func(s Schema) {
			tb := s["endpoints"]
			tb.PK = []string{"id", "name"}
			s["endpoints"] = tb
		}, "primary key (id) in a vs (id,name) in b"},
		{"unique constraint", func(s Schema) {
			tb := s["endpoints"]
			tb.Uniques = nil
			s["endpoints"] = tb
		}, "unique constraints"},
		{"missing index", func(s Schema) { delete(s["endpoints"].Indexes, "idx_endpoints_connection") }, "index idx_endpoints_connection exists in a but not in b"},
		{"index columns", func(s Schema) {
			s["endpoints"].Indexes["idx_endpoints_connection"] = Index{Name: "idx_endpoints_connection", Columns: []string{"x"}}
		}, "index idx_endpoints_connection columns"},
		{"index uniqueness", func(s Schema) {
			s["endpoints"].Indexes["uq_dedupe"] = Index{Name: "uq_dedupe", Columns: []string{"dedupe_key"}, Partial: true}
		}, "index uq_dedupe unique true (a) vs false (b)"},
		{"index predicate", func(s Schema) {
			s["endpoints"].Indexes["uq_dedupe"] = Index{Name: "uq_dedupe", Columns: []string{"dedupe_key"}, Unique: true}
		}, "index uq_dedupe partial true (a) vs false (b)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := baseSchema()
			tc.mutate(b)
			diffs := CompareSchemas(baseSchema(), b, "a", "b")
			require.NotEmpty(t, diffs)
			assert.Contains(t, strings.Join(diffs, "\n"), tc.want)
		})
	}
}

func TestNormaliseTypes(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "integer", normaliseSQLiteType("INTEGER"))
	assert.Equal(t, "text", normaliseSQLiteType("TEXT"))
	assert.Equal(t, "blob", normaliseSQLiteType("BLOB"))
	for pg, want := range map[string]string{"bigint": "integer", "boolean": "integer", "text": "text", "jsonb": "text", "bytea": "blob"} {
		assert.Equal(t, want, normalisePostgresType(pg), pg)
	}
}

func TestWithSearchPath(t *testing.T) {
	t.Parallel()
	got, err := withSearchPath("postgres://u:p@localhost:5432/db?sslmode=disable", "ar_x")
	require.NoError(t, err)
	assert.Contains(t, got, "search_path=ar_x")
	assert.Contains(t, got, "sslmode=disable")
	got, err = withSearchPath("host=localhost dbname=db", "ar_x")
	require.NoError(t, err)
	assert.Equal(t, "host=localhost dbname=db search_path=ar_x", got)
}

func TestPostgresHarness_RequireSwitch(t *testing.T) {
	t.Setenv(EnvRequirePG, "1")
	assert.True(t, PostgresRequired())
	t.Setenv(EnvRequirePG, "")
	assert.False(t, PostgresRequired())
	t.Setenv(EnvRequirePG, "0")
	assert.False(t, PostgresRequired())
}

func TestBigText_ExactSizeAndValidUTF8(t *testing.T) {
	t.Parallel()
	for _, n := range []int{1, 7, 1024, 64 * 1024} {
		s := bigText(n)
		assert.Len(t, s, n)
		assert.True(t, validUTF8(s))
		assert.NotContains(t, s, "\x00")
	}
}

func TestShortID_Unique(t *testing.T) {
	t.Parallel()
	assert.NotEqual(t, shortID(), shortID())
}
