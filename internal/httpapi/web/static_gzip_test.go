package web_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawDo sends one request without letting the Go client add or undo Accept-Encoding.
func rawDo(t *testing.T, method, url string, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, http.NoBody)
	require.NoError(t, err)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, b
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	require.NoError(t, err)
	out, err := io.ReadAll(zr)
	require.NoError(t, err)
	return out
}

// firstHashedAsset returns the hashed URL of an asset of the given type from the login page.
func firstHashedAsset(t *testing.T, srv string, ext string) string {
	t.Helper()
	_, body := rawDo(t, http.MethodGet, srv+"/login", nil)
	for _, m := range assetRef.FindAllStringSubmatch(string(body), -1) {
		if strings.HasSuffix(m[1], ext) {
			return m[1]
		}
	}
	require.FailNow(t, "no "+ext+" asset on the login page")
	return ""
}

func TestStatic_GzipNegotiation(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	plainResp, plain := rawDo(t, http.MethodGet, srv.URL+firstHashedAsset(t, srv.URL, ".css"), nil)
	require.Equal(t, http.StatusOK, plainResp.StatusCode)
	css := firstHashedAsset(t, srv.URL, ".css")
	js := firstHashedAsset(t, srv.URL, ".js")

	cases := []struct {
		name   string
		accept string // "-" = header absent
		gzip   bool
	}{
		{"gzip", "gzip", true},
		{"list with gzip", "br, gzip, deflate", true},
		{"gzip with quality", "gzip;q=0.5", true},
		{"upper case", "GZIP", true},
		{"star", "*", true},
		{"gzip beats star q=0", "gzip, *;q=0", true},
		{"missing", "-", false},
		{"identity only", "identity", false},
		{"gzip q=0", "gzip;q=0", false},
		{"gzip q=0.0 in a list", "br, gzip;q=0.0", false},
		{"star q=0", "*;q=0", false},
		{"gzip refused beats star", "gzip;q=0, *", false},
		{"other codings only", "br, deflate", false},
		{"garbage quality", "gzip;q=abc", false},
		{"empty", "", false},
	}
	for _, url := range []string{css, js} {
		for _, c := range cases {
			hdr := map[string]string{"Accept-Encoding": c.accept}
			if c.accept == "-" {
				hdr = nil
			}
			resp, body := rawDo(t, http.MethodGet, srv.URL+url, hdr)
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s %s", url, c.name)
			assert.Equal(t, "Accept-Encoding", resp.Header.Get("Vary"), "%s %s: Vary is sent either way", url, c.name)
			assert.Equal(t, "public, max-age=31536000, immutable", resp.Header.Get("Cache-Control"), "%s %s", url, c.name)
			assert.NotEmpty(t, resp.Header.Get("ETag"), "%s %s", url, c.name)
			if c.gzip {
				assert.Equal(t, "gzip", resp.Header.Get("Content-Encoding"), "%s %s", url, c.name)
				assert.Equal(t, int64(len(body)), resp.ContentLength, "%s %s: Content-Length is the compressed size", url, c.name)
				assert.Contains(t, resp.Header.Get("Content-Type"), "text/", "%s %s", url, c.name)
				assert.Less(t, len(body), len(gunzip(t, body)), "%s %s: smaller than the plain file", url, c.name)
			} else {
				assert.Empty(t, resp.Header.Get("Content-Encoding"), "%s %s", url, c.name)
			}
		}
	}

	// The compressed answer decodes to exactly the plain file, and the two have different ETags.
	zr, zb := rawDo(t, http.MethodGet, srv.URL+css, map[string]string{"Accept-Encoding": "gzip"})
	assert.Equal(t, plain, gunzip(t, zb))
	assert.NotEqual(t, plainResp.Header.Get("ETag"), zr.Header.Get("ETag"))
	assert.Equal(t, int64(len(plain)), plainResp.ContentLength)
}

func TestStatic_GzipConditionalAndHead(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	url := srv.URL + firstHashedAsset(t, srv.URL, ".js")

	// A cached copy revalidates against the ETag of the variant it holds.
	zr, _ := rawDo(t, http.MethodGet, url, map[string]string{"Accept-Encoding": "gzip"})
	pr, _ := rawDo(t, http.MethodGet, url, nil)
	zetag, petag := zr.Header.Get("ETag"), pr.Header.Get("ETag")
	resp, body := rawDo(t, http.MethodGet, url, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": zetag})
	assert.Equal(t, http.StatusNotModified, resp.StatusCode)
	assert.Empty(t, body)
	assert.Equal(t, "Accept-Encoding", resp.Header.Get("Vary"))
	resp, _ = rawDo(t, http.MethodGet, url, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": petag})
	assert.Equal(t, http.StatusOK, resp.StatusCode, "the plain ETag does not match the gzip variant")

	// HEAD: same headers as GET, no body, and the Content-Length of the variant.
	for _, accept := range []string{"gzip", ""} {
		hdr := map[string]string{"Accept-Encoding": accept}
		get, gbody := rawDo(t, http.MethodGet, url, hdr)
		head, hbody := rawDo(t, http.MethodHead, url, hdr)
		assert.Equal(t, http.StatusOK, head.StatusCode)
		assert.Empty(t, hbody)
		assert.Equal(t, get.Header.Get("Content-Encoding"), head.Header.Get("Content-Encoding"), "accept=%q", accept)
		assert.Equal(t, get.Header.Get("ETag"), head.Header.Get("ETag"), "accept=%q", accept)
		assert.Equal(t, get.Header.Get("Vary"), head.Header.Get("Vary"), "accept=%q", accept)
		assert.Equal(t, int64(len(gbody)), head.ContentLength, "accept=%q", accept)
	}
}

// A range is served from the plain file: byte offsets must mean the same thing for every client.
func TestStatic_RangeSkipsCompression(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	url := srv.URL + firstHashedAsset(t, srv.URL, ".js")
	_, plain := rawDo(t, http.MethodGet, url, nil)
	resp, body := rawDo(t, http.MethodGet, url, map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"})
	assert.Equal(t, http.StatusPartialContent, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("Content-Encoding"))
	assert.Equal(t, plain[:10], body)
	assert.Equal(t, "Accept-Encoding", resp.Header.Get("Vary"))
}

// Pages are never compressed here (they hold per-user text) and carry no Vary: Accept-Encoding.
func TestPages_AreNotCompressed(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	for _, p := range append([]string{"/login"}, pagePaths...) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+p, http.NoBody)
		require.NoError(t, err)
		req.Header.Set("Accept-Encoding", "gzip")
		req.AddCookie(&http.Cookie{Name: "ar_session", Value: "ok"})
		client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
		resp, err := client.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Empty(t, resp.Header.Get("Content-Encoding"), p)
	}
}

// The favicon is tiny: it is served as it is when gzip would not make it smaller, never larger.
func TestStatic_GzipNeverGrowsAFile(t *testing.T) {
	t.Parallel()
	srv := newServer(t, true)
	for _, f := range []string{"/static/favicon.svg", "/static/app.css"} {
		plain, pb := rawDo(t, http.MethodGet, srv.URL+f, nil)
		z, zb := rawDo(t, http.MethodGet, srv.URL+f, map[string]string{"Accept-Encoding": "gzip"})
		require.Equal(t, http.StatusOK, z.StatusCode, f)
		assert.LessOrEqual(t, len(zb), len(pb), f)
		if z.Header.Get("Content-Encoding") == "" {
			assert.Equal(t, pb, zb, f)
		}
		assert.Equal(t, "no-cache", plain.Header.Get("Cache-Control"), f)
	}
}
