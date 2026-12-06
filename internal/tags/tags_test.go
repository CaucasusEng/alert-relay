package tags

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidName(t *testing.T) {
	t.Parallel()
	long32 := "a" + strings.Repeat("b", 31)
	for name, want := range map[string]bool{
		"env": true, "a": true, "team_name": true, "x1": true, "a_1_b": true, long32: true,
		"": false, "Env": false, "1env": false, "_env": false, "env-name": false, "env.name": false,
		"env name": false, "über": false, long32 + "c": false, "env\n": false,
	} {
		assert.Equal(t, want, ValidName(name), "%q", name)
	}
}

func TestNormalize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in, norm, reason string
	}{
		{"env", "env", ""},
		{"ENV", "env", ""},
		{"Team_Name", "team_name", ""},
		{"1x", "1x", ReasonInvalidName},
		{"a-b", "a-b", ReasonInvalidName},
		{"", "", ReasonInvalidName},
		{"Token", "token", ReasonReserved},
		{"API_KEY", "api_key", ReasonReserved},
	} {
		norm, reason := Normalize(tc.in)
		assert.Equal(t, tc.norm, norm, tc.in)
		assert.Equal(t, tc.reason, reason, tc.in)
	}
}

func TestReservedNames(t *testing.T) {
	t.Parallel()
	want := []string{"api_key", "apikey", "auth", "authorization", "key", "passwd", "password", "secret", "signature", "token"}
	assert.Equal(t, want, ReservedNames())
	for _, n := range want {
		assert.True(t, IsReserved(n), n)
		_, reason := Normalize(n)
		assert.Equal(t, ReasonReserved, reason, n)
	}
	assert.False(t, IsReserved("keys"))
	assert.False(t, IsReserved("env"))
}

func TestCleanValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, in, want string
		ok             bool
	}{
		{"plain", "prod", "prod", true},
		{"unicode", "Zürich ☂", "Zürich ☂", true},
		{"spaces inside kept", "a b", "a b", true},
		{"trimmed", "  prod  ", "prod", true},
		{"controls stripped", "pr\x00o\x07d\r\n\t", "prod", true},
		{"newline injection", "prod\nfake: line", "prodfake: line", true},
		{"line separator stripped", "a b", "ab", true},
		{"invalid utf8 stripped", "pr\xffod", "prod", true},
		{"empty", "", "", false},
		{"only controls", "\x01\x02\n", "", false},
		{"only spaces", "   ", "", false},
		{"128 runes ok", strings.Repeat("é", 128), strings.Repeat("é", 128), true},
		{"129 runes too long", strings.Repeat("é", 129), "", false},
	} {
		got, ok := CleanValue(tc.in)
		assert.Equal(t, tc.ok, ok, tc.name)
		assert.Equal(t, tc.want, got, tc.name)
	}
}

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(kv); i += 2 {
		h.Add(kv[i], kv[i+1])
	}
	return h
}

func TestMerge_SourcesAndPrecedence(t *testing.T) {
	t.Parallel()
	defaults := map[string]string{"env": "default", "team": "default", "region": "eu"}
	q := url.Values{"env": {"query"}, "team": {"query"}, "extra": {"q"}}
	h := hdr("X-Alert-Relay-Tag-Env", "header", "x-alert-relay-tag-Zone", "z1")

	got, drops := Merge(defaults, q, h)
	assert.Empty(t, drops)
	assert.Equal(t, map[string]string{
		"env":    "header", // header beats query beats default
		"team":   "query",  // query beats default
		"region": "eu",     // default survives
		"extra":  "q",
		"zone":   "z1", // header names are case-insensitive
	}, got)
}

func TestMerge_Table(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 129)
	tests := []struct {
		name     string
		defaults map[string]string
		query    url.Values
		header   http.Header
		want     map[string]string
		drops    []Drop
	}{
		{name: "nothing", want: nil},
		{name: "query only", query: url.Values{"env": {"prod"}, "team": {"db"}}, want: map[string]string{"env": "prod", "team": "db"}},
		{name: "repeated query arg: last wins", query: url.Values{"env": {"a", "b", "c"}}, want: map[string]string{"env": "c"}},
		{name: "names lower-cased", query: url.Values{"ENV": {"prod"}}, want: map[string]string{"env": "prod"}},
		{name: "invalid name dropped", query: url.Values{"1bad": {"v"}, "ok": {"v"}}, want: map[string]string{"ok": "v"},
			drops: []Drop{{Name: "1bad", Reason: ReasonInvalidName}}},
		{name: "hyphen name dropped", query: url.Values{"a-b": {"v"}}, want: nil,
			drops: []Drop{{Name: "a-b", Reason: ReasonInvalidName}}},
		{name: "empty value dropped", query: url.Values{"env": {""}}, want: nil,
			drops: []Drop{{Name: "env", Reason: ReasonInvalidValue}}},
		{name: "long value dropped", query: url.Values{"env": {long}}, want: nil,
			drops: []Drop{{Name: "env", Reason: ReasonInvalidValue}}},
		{name: "control chars stripped not dropped", query: url.Values{"env": {"pr\x00od"}}, want: map[string]string{"env": "prod"}},
		{name: "reserved dropped", query: url.Values{"token": {"abc"}, "password": {"p"}, "env": {"x"}}, want: map[string]string{"env": "x"},
			drops: []Drop{{Name: "password", Reason: ReasonReserved}, {Name: "token", Reason: ReasonReserved}}},
		{name: "reserved via header dropped", header: hdr("X-Alert-Relay-Tag-Authorization", "Bearer abc"), want: nil,
			drops: []Drop{{Name: "authorization", Reason: ReasonReserved}}},
		{name: "header prefix only is ignored", header: hdr("X-Alert-Relay-Tag-", "v", "X-Other", "v"), want: nil},
		{name: "unrelated headers ignored", header: hdr("Authorization", "Bearer x", "Content-Type", "application/json"), want: nil},
		{name: "invalid default dropped", defaults: map[string]string{"Bad Name": "v", "ok": "v"}, want: map[string]string{"ok": "v"},
			drops: []Drop{{Name: "bad name", Reason: ReasonInvalidName}}},
		{name: "header overrides query overrides default",
			defaults: map[string]string{"a": "d"}, query: url.Values{"a": {"q"}}, header: hdr("X-Alert-Relay-Tag-A", "h"),
			want: map[string]string{"a": "h"}},
		{name: "repeated header: last wins", header: http.Header{"X-Alert-Relay-Tag-Env": {"one", "two"}},
			want: map[string]string{"env": "two"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, drops := Merge(tc.defaults, tc.query, tc.header)
			assert.Equal(t, tc.want, got)
			assert.ElementsMatch(t, tc.drops, drops)
		})
	}
}

func TestMerge_Limit(t *testing.T) {
	t.Parallel()
	q := url.Values{}
	for i := range 30 {
		q.Set(fmt.Sprintf("t%02d", i), "v")
	}
	got, drops := Merge(nil, q, nil)
	require.Len(t, got, MaxTags)
	require.Len(t, drops, 10)
	for _, d := range drops {
		assert.Equal(t, ReasonLimit, d.Reason)
	}
	// Names are taken in sorted order, so the result is deterministic.
	assert.Contains(t, got, "t00")
	assert.Contains(t, got, "t19")
	assert.NotContains(t, got, "t20")

	// Overriding an existing name never counts against the limit.
	defaults := map[string]string{}
	for i := range MaxTags {
		defaults[fmt.Sprintf("d%02d", i)] = "v"
	}
	got, drops = Merge(defaults, url.Values{"d00": {"changed"}, "zz": {"new"}}, nil)
	assert.Equal(t, "changed", got["d00"])
	assert.NotContains(t, got, "zz")
	assert.Equal(t, []Drop{{Name: "zz", Reason: ReasonLimit}}, drops)
}

func TestMerge_HostileNamesAreClippedForLogs(t *testing.T) {
	t.Parallel()
	evil := "x\nINJECT" + strings.Repeat("y", 200)
	_, drops := Merge(nil, url.Values{evil: {"v"}}, nil)
	require.Len(t, drops, 1)
	assert.NotContains(t, drops[0].Name, "\n")
	assert.LessOrEqual(t, len(drops[0].Name), 40)
}

func TestMerge_DoesNotMutateInputs(t *testing.T) {
	t.Parallel()
	defaults := map[string]string{"env": "d"}
	got, _ := Merge(defaults, url.Values{"env": {"q"}}, nil)
	got["env"] = "changed"
	assert.Equal(t, "d", defaults["env"])
}

func TestValidate(t *testing.T) {
	t.Parallel()
	many := map[string]string{}
	for i := range MaxTags + 1 {
		many[fmt.Sprintf("t%02d", i)] = "v"
	}
	tests := []struct {
		name     string
		in       map[string]string
		want     map[string]string
		problems []string // keys of the problems map
	}{
		{name: "nil", in: nil, want: nil},
		{name: "empty", in: map[string]string{}, want: nil},
		{name: "valid, names lower-cased", in: map[string]string{"Env": "prod", "team": "db"}, want: map[string]string{"env": "prod", "team": "db"}},
		{name: "bad name", in: map[string]string{"a-b": "v"}, want: nil, problems: []string{"a-b"}},
		{name: "reserved", in: map[string]string{"Secret": "v"}, want: nil, problems: []string{"Secret"}},
		{name: "empty value", in: map[string]string{"env": ""}, want: nil, problems: []string{"env"}},
		{name: "control chars in value are an error here", in: map[string]string{"env": "a\nb"}, want: nil, problems: []string{"env"}},
		{name: "surrounding space is an error here", in: map[string]string{"env": " a"}, want: nil, problems: []string{"env"}},
		{name: "too long", in: map[string]string{"env": strings.Repeat("x", 129)}, want: nil, problems: []string{"env"}},
		{name: "case-insensitive duplicate", in: map[string]string{"env": "a", "ENV": "b"}, want: map[string]string{"env": "b"}, problems: []string{"env"}},
		{name: "too many", in: many, want: func() map[string]string { c, _ := Validate(many); return c }(), problems: []string{""}},
		{name: "one bad does not hide the good ones", in: map[string]string{"ok": "v", "1x": "v"}, want: map[string]string{"ok": "v"}, problems: []string{"1x"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clean, problems := Validate(tc.in)
			keys := make([]string, 0, len(problems))
			for k := range problems {
				keys = append(keys, k)
			}
			assert.ElementsMatch(t, tc.problems, keys)
			assert.Equal(t, tc.want, clean)
		})
	}
}

func TestSorted(t *testing.T) {
	t.Parallel()
	assert.Equal(t, [][2]string{{"a", "1"}, {"b", "2"}}, Sorted(map[string]string{"b": "2", "a": "1"}))
	assert.Empty(t, Sorted(nil))
}
