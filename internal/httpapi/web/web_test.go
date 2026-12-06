package web_test

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/httpapi/web"
	"github.com/NoobforAl/alert-relay/internal/httpapi/web/webtest"
)

// pagePaths are the concrete URLs of every server-rendered page.
var pagePaths = []string{
	"/", "/endpoints", "/endpoints/new", "/endpoints/abc123", "/deliveries", "/deliveries/d1", "/requests/r1",
	"/whatsapp", "/settings", "/help",
}

func newServer(t *testing.T, wa bool) *httptest.Server {
	t.Helper()
	s := webtest.New(webtest.Options{WhatsAppEnabled: wa})
	h, err := s.Handler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, srv *httptest.Server, path string, authed bool) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, http.NoBody)
	require.NoError(t, err)
	if authed {
		req.AddCookie(&http.Cookie{Name: "ar_session", Value: "ok"})
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(b)
}

func TestPages_RequireLogin(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	for _, p := range append([]string{"/"}, pagePaths...) {
		resp, _ := get(t, srv, p, false)
		assert.Equal(t, http.StatusSeeOther, resp.StatusCode, p)
		assert.Equal(t, "/login", resp.Header.Get("Location"), p)
	}
}

func TestPages_SmokeStatusHeadersAndCaching(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	for _, p := range append([]string{"/login"}, pagePaths...) {
		resp, body := get(t, srv, p, p != "/login")
		require.Equal(t, http.StatusOK, resp.StatusCode, p)
		assert.Equal(t, "text/html; charset=utf-8", resp.Header.Get("Content-Type"), p)
		assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"), p)
		csp := resp.Header.Get("Content-Security-Policy")
		assert.Contains(t, csp, "script-src 'self'", p)
		assert.Contains(t, csp, "style-src 'self'", p)
		assert.NotContains(t, csp, "unsafe-inline", p)
		assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"), p)
		assert.Contains(t, body, "<title>", p)
		assert.Contains(t, body, `lang="en"`, p)
		assert.Contains(t, body, `name="viewport"`, p)
	}
}

func TestPages_LoginRedirectsAndAliases(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	for path, want := range map[string]string{"/connections": "/settings#bots", "/system": "/settings#status"} {
		resp, _ := get(t, srv, path, true)
		assert.Equal(t, http.StatusSeeOther, resp.StatusCode, path)
		assert.Equal(t, want, resp.Header.Get("Location"), path)
	}
}

func TestPages_NavHasAtMostFiveItems(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	_, body := get(t, srv, "/endpoints", true)
	nav := body[strings.Index(body, "<nav"):strings.Index(body, "</nav>")]
	assert.Equal(t, 5, strings.Count(nav, "<li>"))
	for _, label := range []string{"Home", "Endpoints", "Messages", "WhatsApp", "Settings"} {
		assert.Contains(t, nav, ">"+label+"<")
	}
	assert.NotContains(t, nav, ">Help<", "Help is a header link, so a phone tab bar keeps five tabs")
	assert.Contains(t, nav, `aria-current="page"`)
	assert.Contains(t, body, `class="help-link" href="/help"`)
	assert.Contains(t, body, `class="brand" href="/"`)
}

func TestPages_WhatsAppDisabledShowsHowToTurnItOn(t *testing.T) {
	t.Parallel()
	srv := newServer(t, false)
	for _, p := range []string{"/endpoints", "/whatsapp"} {
		_, body := get(t, srv, p, true)
		nav := body[strings.Index(body, "<nav"):strings.Index(body, "</nav>")]
		assert.Equal(t, 5, strings.Count(nav, "<li>"), p)
		assert.Contains(t, nav, ">WhatsApp<", p)
	}
	resp, body := get(t, srv, "/whatsapp", true)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	for _, want := range []string{
		"Turned off", "WhatsApp sending is switched off on this server.", "whatsapp.enabled: true",
		"ALERT_RELAY_WHATSAPP__ENABLED=true", "Restart Alert Relay", "dedicated number", `href="/help#h-whatsapp"`,
	} {
		assert.Contains(t, body, want)
	}
	assert.NotContains(t, body, "whatsapp.js", "the turned-off page makes no WhatsApp API calls")
	assert.NotContains(t, body, "We can't find that page")
	_, help := get(t, srv, "/help", true)
	assert.Contains(t, help, `id="h-whatsapp"`)
}

func TestPages_WhatsAppEnabledLoadsTheConnectionPage(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	resp, body := get(t, srv, "/whatsapp", true)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, body, `id="root"`)
	assert.Contains(t, body, "whatsapp.")
	assert.NotContains(t, body, "switched off")
}

// The list of people and groups lives on four pages; each must load the script that draws it.
func TestPages_DestinationListIsWiredIntoItsPages(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	for _, p := range []string{"/whatsapp", "/settings", "/endpoints/new", "/endpoints/abc"} {
		_, body := get(t, srv, p, true)
		assert.Contains(t, body, "/static/destinations.", "%s loads destinations.js", p)
	}
	_, help := get(t, srv, "/help", true)
	for _, want := range []string{"See chats this bot can reach", "Send alerts here", "Copy id", "Change"} {
		assert.Contains(t, help, want)
	}
}

// The prefilled new-endpoint form must not trust its address: the guards stay in the script.
func TestStatic_PrefillGuards(t *testing.T) {
	t.Parallel()
	js := staticFiles(t)["static/endpoint-new.js"]
	require.NotEmpty(t, js)
	for _, want := range []string{"svc !== 'whatsapp' && svc !== 'telegram'", "to.length > 200", "trim()", "chat_id: to"} {
		assert.Contains(t, js, want)
	}
}

func TestPages_EndpointIDIsEscaped(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	_, body := get(t, srv, "/endpoints/%22%3E%3Cscript%3Ealert(1)%3C%2Fscript%3E", true)
	assert.NotContains(t, body, "<script>alert")
	assert.Contains(t, body, "&#34;&gt;&lt;script&gt;")
}

func TestPages_HeadHasNoBody(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodHead, srv.URL+"/help", http.NoBody)
	require.NoError(t, err)
	req.AddCookie(&http.Cookie{Name: "ar_session", Value: "ok"})
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, b)
}

var (
	inlineScript = regexp.MustCompile(`(?is)<script\b[^>]*>`)
	srcAttr      = regexp.MustCompile(`(?is)\bsrc\s*=`)
	styleAttr    = regexp.MustCompile(`(?i)\sstyle\s*=`)
	styleTag     = regexp.MustCompile(`(?i)<style\b`)
	eventAttr    = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	jsURL        = regexp.MustCompile(`(?i)javascript:`)
	external     = regexp.MustCompile(`(?i)(src|href)\s*=\s*"(https?:)?//`)
)

// TestServedHTML_NoInlineScriptOrStyle scans every served page for anything the
// strict CSP would block: inline scripts, style attributes, <style> tags,
// inline event handlers, javascript: URLs and external resources.
func TestServedHTML_NoInlineScriptOrStyle(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	for _, p := range append([]string{"/login"}, pagePaths...) {
		_, body := get(t, srv, p, p != "/login")
		for _, tag := range inlineScript.FindAllString(body, -1) {
			assert.Regexp(t, srcAttr, tag, "%s: inline <script> %q", p, tag)
		}
		assert.False(t, styleAttr.MatchString(body), "%s: style= attribute", p)
		assert.False(t, styleTag.MatchString(body), "%s: <style> element", p)
		assert.False(t, eventAttr.MatchString(body), "%s: inline event handler", p)
		assert.False(t, jsURL.MatchString(body), "%s: javascript: URL", p)
		assert.False(t, external.MatchString(body), "%s: external resource", p)
	}
}

// staticFiles reads the embedded assets from the source tree (the tests run in
// the package directory).
func staticFiles(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir("static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, rerr := os.ReadFile(p)
		require.NoError(t, rerr)
		out[filepath.ToSlash(p)] = string(b)
		return nil
	}))
	require.NotEmpty(t, out)
	return out
}

// TestStatic_NoUnsafePatterns keeps the JS and CSS CSP-clean and free of
// external requests: data is only inserted as text, never as markup.
func TestStatic_NoUnsafePatterns(t *testing.T) {
	t.Parallel()
	forbiddenJS := []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "setAttribute('style'", `setAttribute("style"`, "localStorage", "sessionStorage"}
	for name, src := range staticFiles(t) {
		switch {
		case strings.HasSuffix(name, ".js"):
			for _, f := range forbiddenJS {
				// destinations.js keeps the names it has shown for this browser session (and only
				// those) in sessionStorage, so a stored chat shows its name without a request.
				if f == "sessionStorage" && strings.HasSuffix(name, "destinations.js") {
					continue
				}
				// core.js is the one place that remembers small settings (page size, chosen
				// window) in localStorage, through AR.pref and AR.setPref.
				if f == "localStorage" && strings.HasSuffix(name, "core.js") {
					continue
				}
				assert.NotContains(t, src, f, name)
			}
			assert.NotRegexp(t, `https?://`, src, "%s must not reference external hosts", name)
		case strings.HasSuffix(name, ".css"):
			assert.NotRegexp(t, `(?i)@import|url\(\s*["']?https?:|//[a-z0-9.-]+\.[a-z]{2,}/`, src, name)
			assert.Less(t, len(src), 40<<10, "keep the stylesheet small")
		}
	}
}

func TestStatic_JavaScriptSyntax(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; JS syntax check skipped")
	}
	for name := range staticFiles(t) {
		if !strings.HasSuffix(name, ".js") {
			continue
		}
		t.Run(filepath.Base(name), func(t *testing.T) {
			t.Parallel()
			out, err := exec.CommandContext(t.Context(), node, "--check", name).CombinedOutput()
			assert.NoError(t, err, string(out))
		})
	}
}

var assetRef = regexp.MustCompile(`(?:src|href)="(/static/[^"]+)"`)

func TestStatic_HashedAssetsAreCachedForever(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	seen := map[string]bool{}
	for _, p := range append([]string{"/login"}, pagePaths...) {
		_, body := get(t, srv, p, p != "/login")
		refs := assetRef.FindAllStringSubmatch(body, -1)
		require.NotEmpty(t, refs, p)
		for _, m := range refs {
			seen[m[1]] = true
		}
	}
	for ref := range seen {
		resp, body := get(t, srv, ref, false) // assets need no session
		require.Equal(t, http.StatusOK, resp.StatusCode, ref)
		assert.Equal(t, "public, max-age=31536000, immutable", resp.Header.Get("Cache-Control"), ref)
		assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"), ref)
		assert.NotEmpty(t, body, ref)
		switch {
		case strings.HasSuffix(ref, ".css"):
			assert.Contains(t, resp.Header.Get("Content-Type"), "text/css")
		case strings.HasSuffix(ref, ".js"):
			assert.Contains(t, resp.Header.Get("Content-Type"), "text/javascript")
		}
	}

	// A stale hash is a 404 so a cache can never pin old code; an unhashed
	// name works but is never cached for long.
	resp, _ := get(t, srv, "/static/app.0000000000.css", false)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	resp, _ = get(t, srv, "/static/app.css", false)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "no-cache", resp.Header.Get("Cache-Control"))
	resp, _ = get(t, srv, "/static/missing.js", false)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}

// TestTemplates_ParseAndEveryScriptExists covers the template parse step and
// the page table: every referenced script and stylesheet exists.
func TestTemplates_ParseAndEveryScriptExists(t *testing.T) {
	t.Parallel()
	h, err := web.New(web.Deps{Auth: allowAll{}})
	require.NoError(t, err)
	files := map[string]bool{}
	for _, f := range h.StaticFiles() {
		files[f] = true
	}
	for _, need := range []string{"app.css", "core.js", "parts.js", "favicon.svg"} {
		assert.True(t, files[need], need)
	}
	mux := http.NewServeMux()
	h.Mount(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/help", http.NoBody))
	assert.Equal(t, http.StatusOK, rec.Code)
	for _, m := range regexp.MustCompile(`src="/static/([a-z-]+)\.[0-9a-f]{10}\.js"`).FindAllStringSubmatch(rec.Body.String(), -1) {
		assert.True(t, files[m[1]+".js"], m[1])
	}
}

func TestNew_RequiresAuth(t *testing.T) {
	t.Parallel()
	_, err := web.New(web.Deps{})
	require.Error(t, err)
}

type allowAll struct{}

func (allowAll) RequirePage(string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return next }
}

// TestCopy_PlainLanguage guards the "no jargon" requirement for the static
// page text: raw status codes and API terms must not appear in the HTML.
func TestCopy_PlainLanguage(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	banned := regexp.MustCompile(`(?i)\b(json|payload|csrf|http\s?[45]\d\d|stack trace|regex|null|undefined|exception)\b`)
	for _, p := range append([]string{"/login"}, pagePaths...) {
		_, body := get(t, srv, p, p != "/login")
		visible := regexp.MustCompile(`(?s)<(script|head)\b.*?</(script|head)>`).ReplaceAllString(body, "")
		assert.False(t, banned.MatchString(visible), "%s has jargon: %q", p, banned.FindString(visible))
	}
}
