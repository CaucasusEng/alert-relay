package render

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
)

var update = flag.Bool("update", false, "rewrite the golden files under testdata/golden")

// assertGolden compares got with testdata/golden/<rel>; with -update it
// rewrites the file instead.
func assertGolden(t *testing.T, rel, got string) {
	t.Helper()
	path := repoFile("testdata", "golden", filepath.FromSlash(rel))
	if *update {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(got), 0o600))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "missing golden file; run: go test ./internal/render -update")
	assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), got)
}

// goldenProviders are the providers whose default templates are golden-tested.
var goldenProviders = []struct {
	name    string
	dialect domain.Dialect
	maxLen  int
}{
	{"telegram", domain.DialectTelegramHTML, 4000},
	{"whatsapp", domain.DialectWhatsApp, 4096},
}

// TestGolden_DefaultTemplates renders every fixture of testdata/ through the
// default template of every provider for the fixture's own source (UTC, fixed
// clock): testdata/golden/<provider>/<source>/<fixture>.txt.
func TestGolden_DefaultTemplates(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for _, p := range goldenProviders {
		for _, source := range []string{"alertmanager", "grafana"} {
			names := fixtureNames(t, source)
			require.GreaterOrEqual(t, len(names), 5, "all %s fixtures are covered", source)
			for _, name := range names {
				t.Run(p.name+"/"+source+"/"+name, func(t *testing.T) {
					t.Parallel()
					r := testReq(loadFixture(t, source, name), defaults.Get(p.name, source))
					r.Dialect, r.MaxLen = p.dialect, p.maxLen
					res, err := e.Render(t.Context(), r)
					require.NoError(t, err)
					assert.False(t, res.Fallback)
					assert.False(t, res.Truncated)
					assert.LessOrEqual(t, res.VisibleLen, p.maxLen)
					if p.dialect == domain.DialectTelegramHTML {
						assert.True(t, markupBalanced(res.Text))
						assert.True(t, noDanglingAmp(res.Text))
					}
					assertGolden(t, p.name+"/"+source+"/"+name+".txt", res.Text)
				})
			}
		}
	}
}

// TestGolden_TelegramGenericEqualsAlertmanager checks that the generic
// template is the Alertmanager one for the shared fixtures.
func TestGolden_TelegramGenericEqualsAlertmanager(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for _, name := range []string{"v4_firing", "grouped", "truncated"} {
		g := loadAM(t, name)
		a, err := e.Render(t.Context(), testReq(g, defaults.Get("telegram", "alertmanager")))
		require.NoError(t, err)
		b, err := e.Render(t.Context(), testReq(g, defaults.Get("telegram", "generic")))
		require.NoError(t, err)
		assert.Equal(t, a.Text, b.Text, name)
	}
}

func TestGolden_LargeGroupSummary(t *testing.T) {
	t.Parallel()
	res, err := testEngine().Render(t.Context(), testReq(bigGroup(500), defaults.Get("telegram", "alertmanager")))
	require.NoError(t, err)
	assertGolden(t, "telegram/alertmanager/_summarized_500.txt", res.Text)
	assert.Equal(t, domain.DialectTelegramHTML, res.Dialect)
}
