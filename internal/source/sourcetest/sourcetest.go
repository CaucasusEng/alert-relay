package sourcetest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// DefaultMaxAlerts is the ingest.max_alerts default used by the output
// invariant on the alert count.
const DefaultMaxAlerts = 500

// Violations returns every output invariant that g breaks; an empty
// result means g is a well-formed parser output. body is the input the group
// was parsed from. It is used by CheckInvariants and by fuzz targets that
// prefer to fail with t.Fatalf themselves.
func Violations(g domain.AlertGroup, body []byte) []string {
	var v []string
	add := func(format string, args ...any) { v = append(v, fmt.Sprintf(format, args...)) }

	if g.Source == "" || g.Source == domain.SourceAuto {
		add("Source must be a concrete source, got %q", g.Source)
	}
	if g.Format == "" {
		add("Format is empty")
	}
	if !validStatus(g.Status) {
		add("group Status %q is not firing or resolved", g.Status)
	}
	for name, m := range map[string]map[string]string{
		"GroupLabels":       g.GroupLabels,
		"CommonLabels":      g.CommonLabels,
		"CommonAnnotations": g.CommonAnnotations,
	} {
		if m == nil {
			add("%s is nil", name)
		}
		checkMapUTF8(name, m, add)
	}
	checkMapUTF8("RouteLabels", g.RouteLabels, add)
	if g.TruncatedAlerts < 0 {
		add("TruncatedAlerts is negative: %d", g.TruncatedAlerts)
	}
	if limit := max(len(body), DefaultMaxAlerts); len(g.Alerts) > limit {
		add("%d alerts exceeds max(len(input), max_alerts) = %d", len(g.Alerts), limit)
	}
	for _, s := range []struct{ name, val string }{
		{"Source", string(g.Source)}, {"Format", g.Format}, {"Receiver", g.Receiver},
		{"GroupKey", g.GroupKey}, {"ExternalURL", g.ExternalURL}, {"Version", g.Version},
		{"NotificationReason", g.NotificationReason}, {"Title", g.Title},
		{"State", g.State}, {"Message", g.Message},
	} {
		if !utf8.ValidString(s.val) {
			add("%s is not valid UTF-8", s.name)
		}
	}
	for i, a := range g.Alerts {
		checkAlert(i, a, add)
	}
	return v
}

func checkAlert(i int, a domain.Alert, add func(string, ...any)) {
	if !validStatus(a.Status) {
		add("alert %d Status %q is not firing or resolved", i, a.Status)
	}
	if a.Labels == nil {
		add("alert %d Labels is nil", i)
	}
	if a.Annotations == nil {
		add("alert %d Annotations is nil", i)
	}
	checkMapUTF8(fmt.Sprintf("alert %d Labels", i), a.Labels, add)
	checkMapUTF8(fmt.Sprintf("alert %d Annotations", i), a.Annotations, add)
	if !a.EndsAt.IsZero() && a.EndsAt.Year() <= 1 {
		add("alert %d EndsAt %v is not zero but year <= 1", i, a.EndsAt)
	}
	if !a.StartsAt.IsZero() && a.StartsAt.Year() <= 1 {
		add("alert %d StartsAt %v is not zero but year <= 1", i, a.StartsAt)
	}
	for name, ts := range map[string]time.Time{"StartsAt": a.StartsAt, "EndsAt": a.EndsAt} {
		if !ts.IsZero() && ts.Location() != time.UTC {
			add("alert %d %s is not in UTC", i, name)
		}
	}
	for _, s := range []struct{ name, val string }{
		{"GeneratorURL", a.GeneratorURL}, {"Fingerprint", a.Fingerprint},
		{"SilenceURL", a.SilenceURL}, {"DashboardURL", a.DashboardURL},
		{"PanelURL", a.PanelURL}, {"ImageURL", a.ImageURL},
		{"ValueString", a.ValueString}, {"RuleUID", a.RuleUID},
	} {
		if !utf8.ValidString(s.val) {
			add("alert %d %s is not valid UTF-8", i, s.name)
		}
	}
	for k := range a.Values {
		if !utf8.ValidString(k) {
			add("alert %d Values key is not valid UTF-8", i)
		}
	}
}

func validStatus(s domain.AlertStatus) bool {
	return s == domain.StatusFiring || s == domain.StatusResolved
}

func checkMapUTF8(name string, m map[string]string, add func(string, ...any)) {
	for k, val := range m {
		if !utf8.ValidString(k) || !utf8.ValidString(val) {
			add("%s contains invalid UTF-8", name)
			return
		}
	}
}

// CheckInvariants fails t for every output invariant g breaks:
// Source and Format set; group and alert Status firing or resolved; Labels,
// Annotations, GroupLabels, CommonLabels and CommonAnnotations non-nil; EndsAt
// zero or after year 1; no invalid UTF-8; len(Alerts) at most
// max(len(body), 500). body is the input g was parsed from. Every parser's
// tests and fuzz targets use it.
func CheckInvariants(t testing.TB, g domain.AlertGroup, body []byte) {
	t.Helper()
	for _, msg := range Violations(g, body) {
		t.Errorf("invariant violated: %s", msg)
	}
}

// ModuleRoot returns the repository root (the directory holding go.mod),
// found by walking up from the test's working directory.
func ModuleRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

// Testdata returns the bytes of testdata/<name>.json in the repository, for
// example Testdata(t, "alertmanager/v4_firing").
func Testdata(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ModuleRoot(t), "testdata", filepath.FromSlash(name)+".json"))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}
