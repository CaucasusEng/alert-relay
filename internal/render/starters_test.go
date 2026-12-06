package render

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
)

func TestStarters_Shape(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"telegram", "whatsapp"} {
		for _, src := range []string{"alertmanager", "grafana", "generic", "auto", ""} {
			st := defaults.Starters(p, src)
			require.Len(t, st, 3, "%s/%s", p, src)
			assert.Equal(t, []string{"minimal", "standard", "detailed"}, []string{st[0].ID, st[1].ID, st[2].ID})
			for _, s := range st {
				assert.NotEmpty(t, s.Name)
				assert.NotEmpty(t, s.Description)
				assert.NotEmpty(t, s.Template)
				assert.NotContains(t, s.Template, "\r")
			}
			assert.Equal(t, defaults.Get(p, src), st[1].Template, "standard is the built-in default")
		}
	}
	assert.Nil(t, defaults.Starters("nope", "grafana"))
	assert.Nil(t, defaults.Starters("../x", "grafana"))
}

// Every starter checks clean (no errors and no warnings) and renders through
// the real engine for every fixture of its source; the output is golden.
func TestStarters_LintAndGolden(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for _, p := range goldenProviders {
		for _, source := range []string{"alertmanager", "grafana"} {
			for _, s := range defaults.Starters(p.name, source) {
				t.Run(p.name+"/"+source+"/"+s.ID, func(t *testing.T) {
					t.Parallel()
					ws, err := e.Validate(s.Template)
					require.NoError(t, err)
					if s.ID != "standard" {
						assert.Empty(t, ws, "starters have no lint warnings")
					}
					for _, name := range fixtureNames(t, source) {
						r := testReq(loadFixture(t, source, name), s.Template)
						r.Dialect, r.MaxLen = p.dialect, p.maxLen
						res, err := e.Render(t.Context(), r)
						require.NoError(t, err, name)
						assert.False(t, res.Fallback, name)
						assert.False(t, res.Truncated, name)
						assert.LessOrEqual(t, res.VisibleLen, p.maxLen, name)
						if p.dialect == domain.DialectTelegramHTML {
							assert.True(t, markupBalanced(res.Text), name)
							assert.True(t, noDanglingAmp(res.Text), name)
						}
						assertGolden(t, "starters/"+p.name+"/"+source+"/"+s.ID+"/"+name+".txt", res.Text)
					}
				})
			}
		}
	}
}

// The starters only read keys that exist, so checking them against the keys of
// their own fixtures gives no key warnings.
func TestStarters_NoKeyWarnings(t *testing.T) {
	t.Parallel()
	e := testEngine()
	known := KnownKeys{Labels: []string{"severity", "instance", "job"}, Annotations: []string{"summary", "description"}, Tags: []string{"env"}, Observed: true}
	for _, s := range defaults.Starters("telegram", "alertmanager") {
		ws, err := e.ValidateWithKnown(s.Template, known)
		require.NoError(t, err)
		assert.Empty(t, keyCodes(ws), s.ID)
	}
}
