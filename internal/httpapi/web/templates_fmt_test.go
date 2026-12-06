package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/httpapi/web/webfmt"
)

type openAuth struct{}

func (openAuth) RequirePage(string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return next }
}

// rewritten copies the embedded files with every template passed through fn.
func rewritten(t *testing.T, fn func(string) string) fs.FS {
	t.Helper()
	out := fstest.MapFS{}
	require.NoError(t, fs.WalkDir(assetFS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, rerr := fs.ReadFile(assetFS(), p)
		require.NoError(t, rerr)
		if strings.HasPrefix(p, "templates/") {
			b = []byte(fn(string(b)))
		}
		out[p] = &fstest.MapFile{Data: b}
		return nil
	}))
	return out
}

func pageBody(t *testing.T, h *Handler, path string) string {
	t.Helper()
	mux := http.NewServeMux()
	h.Mount(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code, path)
	return rec.Body.String()
}

// TestNormalize_DoesNotChangeAnyRenderedPage proves the template normaliser (make fmt-web) is safe:
// run over every template, each page renders to the very same bytes, and after a normalise followed
// by a deliberate mess of trailing white space and tabs it comes back to the same output again.
func TestNormalize_DoesNotChangeAnyRenderedPage(t *testing.T) {
	t.Parallel()
	deps := Deps{Auth: openAuth{}, WhatsAppEnabled: true, Version: "test"}
	plain, err := New(deps)
	require.NoError(t, err)
	normal, err := newFromFS(deps, rewritten(t, webfmt.Normalize))
	require.NoError(t, err)
	messy, err := newFromFS(deps, rewritten(t, func(s string) string {
		return webfmt.Normalize(strings.ReplaceAll(strings.ReplaceAll(s, "\n  ", "\n\t"), "\n", "  \r\n"))
	}))
	require.NoError(t, err)
	for _, p := range []string{"/login", "/", "/endpoints", "/endpoints/new", "/endpoints/abc", "/deliveries", "/deliveries/abc", "/requests/abc", "/whatsapp", "/settings", "/help"} {
		want := pageBody(t, plain, p)
		assert.Equal(t, want, pageBody(t, normal, p), "%s: Normalize leaves the output identical", p)
		assert.Equal(t, want, pageBody(t, messy, p), "%s: a messy copy normalises back to the same output", p)
	}
}

// TestTemplatesAreNormalised fails when a template was edited without running make fmt-web.
func TestTemplatesAreNormalised(t *testing.T) {
	t.Parallel()
	require.NoError(t, fs.WalkDir(assetFS(), "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, rerr := fs.ReadFile(assetFS(), p)
		require.NoError(t, rerr)
		assert.Equal(t, webfmt.Normalize(string(b)), string(b), "%s: run make fmt-web", p)
		return nil
	}))
}
