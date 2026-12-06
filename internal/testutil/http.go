package testutil

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Response is a fully read HTTP response, safe to inspect after the connection
// is gone.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// JSON decodes the body into v and fails the test on error.
func (r Response) JSON(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decode response body %q: %v", r.Body, err)
	}
}

// String returns the body as a string.
func (r Response) String() string { return string(r.Body) }

// NewRequest builds a request bound to the test context. body may be nil;
// header may be nil. The URL may be a full URL or a path (for Serve).
func NewRequest(t testing.TB, method, url string, body []byte, header http.Header) *http.Request {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, rd)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, url, err)
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	return req
}

// Do sends req with a client (nil means a client with a 10 s timeout that does
// not follow redirects) and reads the whole response.
func Do(t testing.TB, client *http.Client, req *http.Request) Response {
	t.Helper()
	if client == nil {
		client = &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	resp, err := client.Do(req) // #nosec G704 -- test helper: the URL is a test server the caller started
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL.Redacted(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return Response{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: b}
}

// PostJSON posts body with Content-Type application/json plus extra headers.
func PostJSON(t testing.TB, url string, body []byte, extra http.Header) Response {
	t.Helper()
	h := http.Header{"Content-Type": {"application/json"}}
	maps.Copy(h, extra)
	return Do(t, nil, NewRequest(t, http.MethodPost, url, body, h))
}

// Get issues a GET with optional headers.
func Get(t testing.TB, url string, header http.Header) Response {
	t.Helper()
	return Do(t, nil, NewRequest(t, http.MethodGet, url, nil, header))
}

// Serve runs req through h in-process (no network) and returns the response.
func Serve(t testing.TB, h http.Handler, req *http.Request) Response {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read recorded body: %v", err)
	}
	return Response{Status: res.StatusCode, Header: res.Header.Clone(), Body: b}
}

// NewServer starts an httptest server for h and closes it at test cleanup.
func NewServer(t testing.TB, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// BasicAuth returns the Authorization header value for HTTP Basic.
func BasicAuth(user, secret string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+secret))
}

// BearerAuth returns the Authorization header value for a bearer secret.
func BearerAuth(secret string) string { return "Bearer " + secret }

// HMACSignature computes the Grafana webhook signature (PAYLOADS.md 1.4):
// lowercase hex HMAC-SHA256 over body, or over "<timestamp>:<body>" when
// timestamp is not empty. No "sha256=" prefix.
func HMACSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	if timestamp != "" {
		mac.Write([]byte(timestamp))
		mac.Write([]byte(":"))
	}
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}
