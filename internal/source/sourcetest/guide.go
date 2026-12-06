package sourcetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
)

// GuideCase is one auth mode a guide golden test covers.
type GuideCase struct {
	Name string
	Auth domain.EndpointAuth
	// WantSecret is true when the guide must contain source.SecretPlaceholder
	// (every mode that sends a credential).
	WantSecret bool
}

// CheckGuide renders src's guide for url and every case, compares it with
// <goldenDir>/guide_<case>.txt (rewritten when update is true) and asserts the
// shared guide rules: a title, steps, the secret only as the literal
// placeholder, no unreplaced stray placeholders, and parseable YAML snippets
// when parseYAML is given (it returns an error for invalid YAML).
func CheckGuide(t *testing.T, src source.Guided, url, goldenDir string, update bool, cases []GuideCase, parseYAML func([]byte) error) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			g := src.SetupGuide(url, tc.Auth)
			assert.NotEmpty(t, g.Title)
			assert.NotEmpty(t, g.Steps)
			text := source.FormatGuide(g)

			if tc.WantSecret {
				assert.Contains(t, text, source.SecretPlaceholder)
			}
			for _, sn := range g.Snippets {
				assert.NotEmpty(t, sn.Title)
				assert.NotEmpty(t, sn.Language)
				assert.NotEmpty(t, sn.Content)
				if sn.Language == "yaml" && parseYAML != nil {
					assert.NoError(t, parseYAML([]byte(sn.Content)), "snippet %q must be valid YAML", sn.Title)
				}
			}

			golden := filepath.Join(goldenDir, "guide_"+tc.Name+".txt")
			if update {
				require.NoError(t, os.MkdirAll(goldenDir, 0o750))
				require.NoError(t, os.WriteFile(golden, []byte(text), 0o600))
			}
			want, err := os.ReadFile(golden) // #nosec G304 -- test reads its own golden file
			require.NoError(t, err, "run the package tests with -update")
			assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), text)
		})
	}
}
