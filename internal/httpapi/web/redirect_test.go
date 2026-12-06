package web_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// safeNextHarness loads login.js in a stubbed browser and prints
// AR.safeNext(next, origin) for each case as a JSON array.
const safeNextHarness = `
const vm = require('node:vm');
const fs = require('node:fs');
const cases = JSON.parse(process.argv[3]);
const el = () => ({ addEventListener() {}, elements: {}, hidden: true, querySelector() { return {}; } });
const AR = { api() {} };
const ctx = {
  window: { AR },
  document: { getElementById: el },
  location: { search: '', origin: 'http://localhost:8080' },
  URL, URLSearchParams,
};
vm.runInNewContext(fs.readFileSync(process.argv[2], 'utf8'), ctx);
process.stdout.write(JSON.stringify(cases.map((c) => AR.safeNext(c, 'http://localhost:8080'))));
`

// TestLogin_NextRedirectIsSameOrigin checks that browsers drop
// tab and newline characters while parsing a URL, so "/<TAB>/evil.example"
// must never reach location.href.
func TestLogin_NextRedirectIsSameOrigin(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; login redirect check skipped")
	}
	cases := []struct{ in, want string }{
		{"/endpoints/abc", "/endpoints/abc"},
		{"/deliveries?status=dead&endpoint=x#top", "/deliveries?status=dead&endpoint=x#top"},
		{"", "/"},
		{"/login", "/"},
		{"/login?next=/x", "/"},
		{"//evil.example", "/"},
		{"/\t/evil.example", "/"},
		{"/\n/evil.example", "/"},
		{"/\r/evil.example", "/"},
		{"\t//evil.example", "/"},
		{"/" + string(rune(92)) + "evil.example", "/"},
		{string(rune(92)) + string(rune(92)) + "evil.example", "/"},
		{"https://evil.example/", "/"},
		{"http://localhost:8080.evil.example/", "/"},
		{"http://localhost:8081/", "/"},
		{"javascript:alert(1)", "/"},
		{"data:text/html,x", "/"},
		{"/a\u0085b", "/"},
		{"http://localhost:8080/settings?x=1", "/settings?x=1"},
	}
	in := make([]string, len(cases))
	for i, c := range cases {
		in[i] = c.in
	}
	payload, err := json.Marshal(in)
	require.NoError(t, err)
	harness := filepath.Join(t.TempDir(), "harness.js")
	require.NoError(t, os.WriteFile(harness, []byte(safeNextHarness), 0o600))
	out, err := exec.CommandContext(t.Context(), node, harness, filepath.Join("static", "login.js"), string(payload)).CombinedOutput() //nolint:gosec // test-controlled arguments
	require.NoError(t, err, string(out))
	var got []string
	require.NoError(t, json.Unmarshal(out, &got), string(out))
	require.Len(t, got, len(cases))
	for i, c := range cases {
		assert.Equal(t, c.want, got[i], "next=%q", c.in)
	}
}

var navSink = regexp.MustCompile(`(?:location\.(?:href|search)\s*=[^=]|location\.(?:assign|replace)\s*\(|window\.open\s*\()([^;\n]*)`)

// TestStatic_NavigationTargetsAreFixed makes sure no script navigates to a
// value that is not a fixed site path: the only dynamic target is the
// validated next() of login.js, and /login?next= builds from a path.
func TestStatic_NavigationTargetsAreFixed(t *testing.T) {
	t.Parallel()
	fixed := regexp.MustCompile(`^\s*\(?\s*['"]/[^'"]*['"]\s*(\+\s*encodeURIComponent\([A-Za-z_.]+\))?\s*\)?\s*$`)
	for name, src := range staticFiles(t) {
		if !strings.HasSuffix(name, ".js") {
			continue
		}
		for _, m := range navSink.FindAllStringSubmatch(src, -1) {
			target := strings.TrimRight(strings.TrimSpace(m[1]), ") ")
			if strings.HasSuffix(name, "/login.js") && strings.TrimSpace(m[1]) == "next()" {
				continue
			}
			assert.Regexp(t, fixed, m[1], "%s: navigation to %q must be a fixed path", name, target)
		}
	}
}
