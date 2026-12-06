package source_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/NoobforAl/alert-relay/internal/source"
)

func TestProbe_Invalid(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"empty": "", "null": "null", "array": "[]", "number": "1", "string": `"x"`,
		"cut": `{"a":`, "trailing": `{} {}`, "html": "<a>",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := source.NewProbe([]byte(body))
			assert.False(t, p.Valid())
			assert.False(t, p.Has("a"))
			_, ok := p.String("a")
			assert.False(t, ok)
			assert.False(t, p.IsNumber("a"))
			assert.False(t, p.IsArray("a"))
			assert.False(t, p.AnyAlertHasKey("a", "alerts"))
		})
	}
}

func TestProbe_Accessors(t *testing.T) {
	t.Parallel()
	p := source.NewProbe([]byte("\xEF\xBB\xBF " + `{"s":"x","n":-1.5e3,"z":0,"b":true,"nul":null,"arr":[1],"obj":{},"e":"","alerts":[]}`))
	assert.True(t, p.Valid())

	assert.True(t, p.Has("s"))
	assert.True(t, p.Has("nul"), "presence even for null")
	assert.True(t, p.Has("e"), "presence even for the empty string")
	assert.False(t, p.Has("missing"))
	assert.False(t, p.Has("S"), "keys are case sensitive")

	v, ok := p.String("s")
	assert.True(t, ok)
	assert.Equal(t, "x", v)
	v, ok = p.String("e")
	assert.True(t, ok)
	assert.Empty(t, v)
	for _, k := range []string{"n", "b", "nul", "arr", "obj", "missing"} {
		_, ok = p.String(k)
		assert.False(t, ok, k)
	}

	assert.True(t, p.IsNumber("n"))
	assert.True(t, p.IsNumber("z"))
	for _, k := range []string{"s", "b", "nul", "arr", "obj", "missing"} {
		assert.False(t, p.IsNumber(k), k)
	}

	assert.True(t, p.IsArray("arr"))
	assert.True(t, p.IsArray("alerts"))
	for _, k := range []string{"s", "n", "nul", "obj", "missing"} {
		assert.False(t, p.IsArray(k), k)
	}
}

func TestProbe_DuplicateKeysLastWins(t *testing.T) {
	t.Parallel()
	p := source.NewProbe([]byte(`{"v":"a","v":"b","k":1,"k":"x"}`))
	v, _ := p.String("v")
	assert.Equal(t, "b", v)
	assert.False(t, p.IsNumber("k"))
}

func TestProbe_AnyAlertHasKey(t *testing.T) {
	t.Parallel()
	elems := func(n int, last string) string {
		parts := make([]string, 0, n+1)
		for range n {
			parts = append(parts, `{"labels":{}}`)
		}
		parts = append(parts, last)
		return `{"alerts":[` + strings.Join(parts, ",") + `]}`
	}
	tests := []struct {
		name string
		body string
		keys []string
		want bool
	}{
		{"no alerts key", `{}`, []string{"ruleUID"}, false},
		{"alerts not an array", `{"alerts":{"ruleUID":1}}`, []string{"ruleUID"}, false},
		{"empty array", `{"alerts":[]}`, []string{"ruleUID"}, false},
		{"present with value", `{"alerts":[{"ruleUID":"x"}]}`, []string{"ruleUID"}, true},
		{"present with null", `{"alerts":[{"values":null}]}`, []string{"values"}, true},
		{"present with empty string", `{"alerts":[{"imageURL":""}]}`, []string{"imageURL"}, true},
		{"any of several keys", `{"alerts":[{"panelURL":""}]}`, []string{"silenceURL", "panelURL"}, true},
		{"absent key", `{"alerts":[{"labels":{"ruleUID":"x"}}]}`, []string{"ruleUID"}, false},
		{"no keys asked", `{"alerts":[{"a":1}]}`, nil, false},
		{"non-object elements skipped", `{"alerts":[1,"x",null,[],{"ruleUID":1}]}`, []string{"ruleUID"}, true},
		{"5th element is inspected", elems(4, `{"ruleUID":1}`), []string{"ruleUID"}, true},
		{"6th element is not", elems(5, `{"ruleUID":1}`), []string{"ruleUID"}, false},
		{"keys with escapes", `{"alerts":[{"ruleUID":1}]}`, []string{"ruleUID"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, source.NewProbe([]byte(tc.body)).AnyAlertHasKey(tc.keys...))
		})
	}
}
