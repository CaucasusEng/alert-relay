package source_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/source"
)

func TestCheckObject(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		body    string
		want    string
		invalid bool
	}{
		{"object", `{"a":1}`, `{"a":1}`, false},
		{"whitespace trimmed", " \n{\"a\":1}\t", `{"a":1}`, false},
		{"BOM stripped", "\xEF\xBB\xBF{}", `{}`, false},
		{"empty", ``, ``, true},
		{"blank", " ", ``, true},
		{"array", `[]`, ``, true},
		{"null", `null`, ``, true},
		{"cut", `{"a"`, ``, true},
		{"two objects", `{}{}`, ``, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := source.CheckObject([]byte(tc.body))
			if tc.invalid {
				require.ErrorIs(t, err, source.ErrInvalidPayload)
				assert.NotContains(t, err.Error(), tc.body+"x")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
		})
	}
}

func TestFlexString(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		`"text"`: "text", `12`: "12", `1.50`: "1.50", `-3`: "-3", `true`: "true", `false`: "false",
		`null`: "", `{"a":1}`: "", `[1]`: "", `""`: "", `"a\u0000b"`: "a\x00b",
	}
	for in, want := range tests {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			var s source.FlexString
			require.NoError(t, json.Unmarshal([]byte(in), &s))
			assert.Equal(t, want, s.String())
		})
	}
}

func TestFlexInt64(t *testing.T) {
	t.Parallel()
	tests := map[string]int64{
		`7`: 7, `-7`: -7, `"7"`: 7, `" 7 "`: 7, `7.9`: 7, `"7.9"`: 7, `1e3`: 1000, `0`: 0,
		`"x"`: 0, `""`: 0, `null`: 0, `true`: 0, `{}`: 0, `[]`: 0,
		`1e30`: 0, `-1e30`: 0, `9223372036854775807`: 9223372036854775807,
	}
	for in, want := range tests {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			var n source.FlexInt64
			require.NoError(t, json.Unmarshal([]byte(in), &n))
			assert.Equal(t, want, n.Int64())
		})
	}
}

func TestFlexTime(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	tests := []struct {
		in   string
		want time.Time
	}{
		{`"2026-12-04T09:00:00Z"`, base},
		{`"2026-12-04T09:00:00.5Z"`, base.Add(500 * time.Millisecond)},
		{`"2026-12-04T12:30:00+03:30"`, base},
		{`"2026-12-04T04:00:00-05:00"`, base},
		{`"2026-12-04T09:00:00"`, base},
		{`"2026-12-04T09:00:00.25"`, base.Add(250 * time.Millisecond)},
		{` "2026-12-04T09:00:00Z" `, base},
		{`"0001-01-01T00:00:00Z"`, time.Time{}},
		{`"0001-01-01T03:30:00+03:30"`, time.Time{}},
		{`"0000-12-31T23:59:59Z"`, time.Time{}},
		{`""`, time.Time{}},
		{`"yesterday"`, time.Time{}},
		{`"2026-12-04"`, time.Time{}},
		{`1733302800`, time.Time{}},
		{`null`, time.Time{}},
		{`{}`, time.Time{}},
		{`true`, time.Time{}},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()
			var ft source.FlexTime
			require.NoError(t, json.Unmarshal([]byte(tc.in), &ft))
			got := ft.Time()
			assert.True(t, tc.want.Equal(got), "got %v want %v", got, tc.want)
			if !got.IsZero() {
				assert.Equal(t, time.UTC, got.Location())
			}
		})
	}
}

func TestStringMap(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]map[string]string{
		`{"a":"x","b":1,"c":true,"d":null,"e":{"k":[1, 2]},"f":[ "z" ]}`: {"a": "x", "b": "1", "c": "true", "d": "", "e": `{"k":[1,2]}`, "f": `["z"]`},
		`{}`:                {},
		`null`:              {},
		`[]`:                {},
		`"str"`:             {},
		`7`:                 {},
		`{"a":1,"a":"2"}`:   {"a": "2"},
		"{\"k\xff\":\"v\"}": {"k�": "v"},
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			var m source.StringMap
			require.NoError(t, json.Unmarshal([]byte(in), &m))
			require.NotNil(t, m.Map())
			assert.Equal(t, want, m.Map())
		})
	}
	var nilMap source.StringMap
	assert.NotNil(t, nilMap.Map())
}

func TestSanitizeUTF8(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "ok", source.SanitizeUTF8("ok"))
	assert.Equal(t, "a�b", source.SanitizeUTF8("a\xffb"))
}

func TestStringifyRaw(t *testing.T) {
	t.Parallel()
	assert.Empty(t, source.StringifyRaw(nil))
	assert.Empty(t, source.StringifyRaw([]byte("  ")))
	assert.Equal(t, "x", source.StringifyRaw([]byte(` "x" `)))
	assert.Equal(t, `{"a":1}`, source.StringifyRaw([]byte(`{ "a" : 1 }`)))
}
