package render

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// plainProblems walks the type graph of typ and reports every construct that
// is not plain data: methods, pointers, interfaces, funcs, channels,
// unexported fields, non-string map keys.
func plainProblems(typ reflect.Type, path string, seen map[reflect.Type]bool) []string {
	var out []string
	var walk func(t reflect.Type, path string)
	walk = func(t reflect.Type, path string) {
		if seen[t] {
			return
		}
		seen[t] = true
		if t.NumMethod() > 0 || reflect.PointerTo(t).NumMethod() > 0 {
			out = append(out, fmt.Sprintf("%s: type %s has methods", path, t))
		}
		switch t.Kind() {
		case reflect.String, reflect.Bool,
			reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
			reflect.Float32, reflect.Float64:
		case reflect.Struct:
			for f := range t.Fields() {
				if !f.IsExported() {
					out = append(out, fmt.Sprintf("%s.%s: unexported field", path, f.Name))
					continue
				}
				walk(f.Type, path+"."+f.Name)
			}
		case reflect.Slice, reflect.Array:
			walk(t.Elem(), path+"[]")
		case reflect.Map:
			if t.Key().Kind() != reflect.String {
				out = append(out, fmt.Sprintf("%s: map key %s is not a string", path, t.Key()))
			}
			walk(t.Elem(), path+"[k]")
		default:
			out = append(out, fmt.Sprintf("%s: disallowed kind %s", path, t.Kind()))
		}
	}
	walk(typ, path)
	return out
}

type withMethod int

func (withMethod) String() string { return "x" }

func TestDataIsPlain(t *testing.T) {
	t.Parallel()
	for _, typ := range []reflect.Type{
		reflect.TypeFor[Data](), reflect.TypeFor[AlertData](), reflect.TypeFor[KV](), reflect.TypeFor[Markup](),
	} {
		assert.Empty(t, plainProblems(typ, typ.Name(), map[reflect.Type]bool{}), typ.Name())
	}
}

func TestDataIsPlain_WalkerCatchesViolations(t *testing.T) {
	t.Parallel()
	type withPtr struct{ P *int }
	type withIface struct{ I any }
	type withFunc struct{ F func() }
	type withTime struct{ T time.Time }
	type withUnexported struct{ x int } //nolint:unused // the field is the point
	type withIntKey struct{ M map[int]string }
	type withMeth struct{ M withMethod }
	type withChan struct{ C chan int }
	for name, typ := range map[string]reflect.Type{
		"pointer": reflect.TypeFor[withPtr](), "interface": reflect.TypeFor[withIface](),
		"func": reflect.TypeFor[withFunc](), "time.Time": reflect.TypeFor[withTime](),
		"unexported": reflect.TypeFor[withUnexported](), "int key": reflect.TypeFor[withIntKey](),
		"method": reflect.TypeFor[withMeth](), "chan": reflect.TypeFor[withChan](),
	} {
		assert.NotEmpty(t, plainProblems(typ, name, map[reflect.Type]bool{}), name)
	}
}

// TestHelpers_ReturnTypesAreLimited checks the rule that helpers only
// return string, Markup, int, int64, bool, []string, []KV, map[string]string
// (and any, for limit).
func TestHelpers_ReturnTypesAreLimited(t *testing.T) {
	t.Parallel()
	allowed := []reflect.Type{
		reflect.TypeFor[string](), reflect.TypeFor[Markup](), reflect.TypeFor[int](), reflect.TypeFor[int64](),
		reflect.TypeFor[bool](), reflect.TypeFor[[]string](), reflect.TypeFor[[]KV](),
		reflect.TypeFor[map[string]string](), reflect.TypeFor[any](),
	}
	for name, fn := range (&execState{}).funcMap() {
		ft := reflect.TypeOf(fn)
		require.Equal(t, reflect.Func, ft.Kind(), name)
		require.GreaterOrEqual(t, ft.NumOut(), 1, name)
		assert.True(t, slices.Contains(allowed, ft.Out(0)), "%s returns %s", name, ft.Out(0))
		if ft.Out(0) == reflect.TypeFor[any]() {
			assert.Equal(t, "limit", name)
		}
	}
}

func TestPrepare_StatusTitleCounts(t *testing.T) {
	t.Parallel()
	g := loadAM(t, "grouped")
	p := prepare(testReq(g, "x"), fixedNow, time.UTC)
	b := p.base
	assert.Equal(t, "firing", b.Status)
	assert.Equal(t, Counts{Firing: 2, Resolved: 1, Total: 3}, b.Counts)
	assert.Equal(t, "[FIRING:2, RESOLVED:1] DiskSpaceLow", b.Title)
	assert.Equal(t, "alertmanager", b.Source)
	assert.Equal(t, "ops", b.Endpoint.Name)
	assert.Equal(t, "2026-12-04T09:10:00Z", b.Now)
	assert.Equal(t, int64(1796375400), b.NowUnix)
	assert.Equal(t, "UTC", b.Timezone)
	assert.Equal(t, "some alerts resolved", b.NotificationReason)
	// firing first, resolved last; 1-based indices
	require.Len(t, p.alerts, 3)
	assert.Equal(t, []string{"firing", "firing", "resolved"},
		[]string{p.alerts[0].Status, p.alerts[1].Status, p.alerts[2].Status})
	for i, a := range p.alerts {
		assert.Equal(t, i+1, a.Index)
	}
}

func TestPrepare_Title(t *testing.T) {
	t.Parallel()
	firing := domain.Alert{Status: domain.StatusFiring, Labels: map[string]string{"alertname": "X"}}
	resolved := domain.Alert{Status: domain.StatusResolved, Labels: map[string]string{"alertname": "Y"}}
	tests := []struct {
		name string
		g    domain.AlertGroup
		want string
	}{
		{"firing, group labels sorted by name",
			domain.AlertGroup{GroupLabels: map[string]string{"b": "two", "a": "one"}, Alerts: []domain.Alert{firing}},
			"[FIRING:1] one two"},
		{"resolved only", domain.AlertGroup{GroupLabels: map[string]string{"a": "v"}, Alerts: []domain.Alert{resolved}},
			"[RESOLVED:1] v"},
		{"no group labels uses first alert name", domain.AlertGroup{Alerts: []domain.Alert{firing, resolved}},
			"[FIRING:1, RESOLVED:1] X"},
		{"no alerts", domain.AlertGroup{}, "[FIRING:0] alert"},
		{"sender title wins", domain.AlertGroup{Title: "From Grafana", Alerts: []domain.Alert{firing}}, "From Grafana"},
		{"blank sender title falls back", domain.AlertGroup{Title: "  ", Alerts: []domain.Alert{firing}}, "[FIRING:1] X"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, prepare(testReq(tt.g, "x"), fixedNow, time.UTC).base.Title)
		})
	}
}

func TestPrepare_GroupStatus(t *testing.T) {
	t.Parallel()
	res := domain.Alert{Status: domain.StatusResolved}
	assert.Equal(t, "resolved", prepare(testReq(domain.AlertGroup{Status: domain.StatusFiring, Alerts: []domain.Alert{res}}, "x"), fixedNow, time.UTC).base.Status)
	assert.Equal(t, "firing", prepare(testReq(domain.AlertGroup{Status: domain.StatusFiring}, "x"), fixedNow, time.UTC).base.Status)
}

func TestPrepare_SortingIsStableBySeverity(t *testing.T) {
	t.Parallel()
	mk := func(name, status, sev string) domain.Alert {
		return domain.Alert{Status: domain.AlertStatus(status), Labels: map[string]string{"alertname": name, "severity": sev}}
	}
	g := domain.AlertGroup{Alerts: []domain.Alert{
		mk("r-crit", "resolved", "critical"),
		mk("f-none-1", "firing", ""),
		mk("f-info", "firing", "info"),
		mk("f-crit-1", "firing", "CRITICAL"),
		mk("f-warn", "firing", "warning"),
		mk("f-err", "firing", "error"),
		mk("f-crit-2", "firing", "critical"),
		mk("f-none-2", "firing", "page"),
	}}
	var got []string
	for _, a := range prepare(testReq(g, "x"), fixedNow, time.UTC).alerts {
		got = append(got, a.Name)
	}
	assert.Equal(t, []string{"f-crit-1", "f-crit-2", "f-err", "f-warn", "f-info", "f-none-1", "f-none-2", "r-crit"}, got)
}

func TestPrepare_AlertFields(t *testing.T) {
	t.Parallel()
	start := fixedNow.Add(-90 * time.Second)
	end := start.Add(30 * time.Second)
	g := domain.AlertGroup{Alerts: []domain.Alert{
		{Status: domain.StatusFiring, Annotations: map[string]string{"summary": "S"}, StartsAt: start},
		{Status: domain.StatusResolved, Labels: map[string]string{"alertname": "R"}, StartsAt: start, EndsAt: end},
		{Status: "", Labels: map[string]string{}},
	}}
	p := prepare(testReq(g, "x"), fixedNow, time.UTC)
	byName := map[string]AlertData{}
	for _, a := range p.alerts {
		byName[a.Name] = a
	}
	f := byName["S"] // name from the summary annotation
	assert.Equal(t, int64(90), f.DurationSeconds)
	assert.False(t, f.Ended)
	assert.Equal(t, "", f.EndsAt)
	assert.Equal(t, int64(0), f.EndsAtUnix)
	assert.Equal(t, start.Format(time.RFC3339), f.StartsAt)
	assert.NotNil(t, f.Labels)
	assert.NotNil(t, f.Values)
	r := byName["R"]
	assert.True(t, r.Ended)
	assert.Equal(t, int64(30), r.DurationSeconds)
	assert.Equal(t, end.Unix(), r.EndsAtUnix)
	unknown := byName["alert"] // no name at all; empty status counts as firing
	assert.Equal(t, "firing", unknown.Status)
	assert.Equal(t, int64(0), unknown.DurationSeconds)
	assert.Equal(t, "", unknown.StartsAt)
}

func TestPass_HiddenMoreAndSplit(t *testing.T) {
	t.Parallel()
	g := loadAM(t, "truncated") // 2 alerts, truncatedAlerts 3
	p := prepare(testReq(g, "x"), fixedNow, time.UTC)
	d := p.pass(1, true)
	assert.Equal(t, 1, d.Hidden)
	assert.Equal(t, 3, d.Truncated)
	assert.Equal(t, 4, d.More)
	assert.True(t, d.Compact)
	assert.Len(t, d.Alerts, 1)
	assert.Len(t, d.Firing, 1)
	assert.Empty(t, d.Resolved)
	assert.Equal(t, 2, d.Counts.Total, "counts always cover the whole group")
	d0 := p.pass(0, false)
	assert.Empty(t, d0.Alerts)
	assert.Equal(t, 5, d0.More)
}
