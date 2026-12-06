package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// moduleRoot walks up from the working directory to the directory with go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "go.mod not found")
		dir = parent
	}
}

// TestDocsCoverage checks that every config key is documented in the README.
// It skips while the README does not exist yet.
func TestDocsCoverage(t *testing.T) {
	readme := filepath.Join(moduleRoot(t), "docs", "webhook", "README.md")
	data, err := os.ReadFile(readme)
	if err != nil {
		t.Skipf("docs/webhook/README.md not found; skipping the config-key documentation check: %v", err)
	}
	text := string(data)
	var missing []string
	for _, key := range Keys() {
		if !strings.Contains(text, "`"+key+"`") {
			missing = append(missing, key)
		}
	}
	assert.Empty(t, missing, "config keys not documented in docs/webhook/README.md (write each as `key`)")
}
