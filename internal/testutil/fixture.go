package testutil

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
)

var (
	rootOnce sync.Once
	rootDir  string
	rootErr  error
)

// ModuleRoot returns the absolute path of the repository root (the directory
// holding go.mod), resolved from this source file so it works from any package
// directory and any working directory.
func ModuleRoot(t testing.TB) string {
	t.Helper()
	rootOnce.Do(func() {
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			rootErr = errors.New("cannot resolve the testutil source path")
			return
		}
		dir := filepath.Dir(file)
		for {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				rootDir = dir
				return
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				rootErr = errors.New("go.mod not found above " + filepath.Dir(file))
				return
			}
			dir = parent
		}
	})
	if rootErr != nil {
		t.Fatalf("module root: %v", rootErr)
	}
	return rootDir
}

// TestdataDir returns <module root>/testdata.
func TestdataDir(t testing.TB) string {
	t.Helper()
	return filepath.Join(ModuleRoot(t), "testdata")
}

// fixturePath resolves "alertmanager/v4_firing" (extension optional) below
// testdata/ and rejects names that would escape it.
func fixturePath(t testing.TB, name string) string {
	t.Helper()
	clean := filepath.ToSlash(filepath.Clean(name))
	if filepath.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") {
		t.Fatalf("fixture name %q must be relative to testdata/", name)
	}
	if filepath.Ext(clean) == "" {
		clean += ".json"
	}
	return filepath.Join(TestdataDir(t), filepath.FromSlash(clean))
}

// Fixture loads a payload fixture from the repository testdata/ directory, for
// example Fixture(t, "alertmanager/v4_firing") reads testdata/alertmanager/v4_firing.json.
// The returned bytes are a fresh copy the caller may modify.
func Fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(fixturePath(t, name))
	if err != nil {
		t.Fatalf("fixture %q: %v", name, err)
	}
	return b
}

// FixtureNames lists the fixture names below testdata/<dir> (for example
// "alertmanager"), as "<dir>/<file without extension>", sorted.
func FixtureNames(t testing.TB, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(TestdataDir(t), filepath.FromSlash(dir)))
	if err != nil {
		t.Fatalf("fixture dir %q: %v", dir, err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		out = append(out, dir+"/"+strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(out)
	return out
}

// Sender user agents from docs/webhook/PAYLOADS.md.
const (
	// UserAgentGrafana is sent verbatim by Grafana webhook contact points.
	UserAgentGrafana = "Grafana"
	// UserAgentAlertmanager is what Alertmanager v0.35.1 sends.
	UserAgentAlertmanager = "Alertmanager/0.35.1"
)

// FixtureHeader returns the request headers a real sender would attach to the
// fixture (PAYLOADS.md sections 1 and 2): Content-Type and the sender's
// User-Agent, derived from the fixture's directory. Authentication headers are
// not included; tests add them for the endpoint under test.
func FixtureHeader(t testing.TB, name string) http.Header {
	t.Helper()
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	switch dir, _, _ := strings.Cut(filepath.ToSlash(name), "/"); dir {
	case "grafana":
		h.Set("User-Agent", UserAgentGrafana)
	case "alertmanager":
		h.Set("User-Agent", UserAgentAlertmanager)
	default:
		t.Fatalf("FixtureHeader: unknown fixture directory %q in %q", dir, name)
	}
	return h
}

// Golden returns the expected rendered text from testdata/golden/<rel>, for
// example Golden(t, "telegram/alertmanager/v4_firing"). It is read-only: the
// render package owns -update. CRLF is normalised to LF.
func Golden(t testing.TB, rel string) string {
	t.Helper()
	clean := filepath.ToSlash(filepath.Clean(rel))
	if filepath.IsAbs(rel) || clean == ".." || strings.HasPrefix(clean, "../") {
		t.Fatalf("golden name %q must be relative to testdata/golden/", rel)
	}
	if filepath.Ext(clean) == "" {
		clean += ".txt"
	}
	b, err := os.ReadFile(filepath.Join(TestdataDir(t), "golden", filepath.FromSlash(clean)))
	if err != nil {
		t.Fatalf("golden %q: %v", rel, err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}
