package render

import (
	"testing"
	"time"

	"github.com/NoobforAl/alert-relay/internal/render/defaults"
)

// typicalBudget is the acceptance bound for a typical render.
const typicalBudget = 5 * time.Millisecond

func benchRender(b *testing.B, name string, n int) {
	b.Helper()
	e := newEngine(Options{})
	g := loadAM(b, name)
	if n > 0 {
		g = bigGroup(n)
	}
	r := testReq(g, defaults.Get("telegram", "alertmanager"))
	ctx := b.Context()
	if _, err := e.Render(ctx, r); err != nil { // warm the parse cache
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := e.Render(ctx, r); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	perOp := time.Duration(int64(b.Elapsed()) / int64(max(b.N, 1)))
	if perOp > typicalBudget {
		b.Fatalf("%v per render exceeds the %v budget", perOp, typicalBudget)
	}
}

// BenchmarkRender_Typical is a three-alert Alertmanager group through the
// default Telegram template (one pass, warm cache).
func BenchmarkRender_Typical(b *testing.B) { benchRender(b, "grouped", 0) }

// BenchmarkRender_Single is the one-alert case.
func BenchmarkRender_Single(b *testing.B) { benchRender(b, "v4_firing", 0) }

// BenchmarkRender_Summarised500 renders 500 alerts down to 4000 units, i.e.
// the worst realistic fitting case (several passes).
func BenchmarkRender_Summarised500(b *testing.B) {
	e := newEngine(Options{})
	r := testReq(bigGroup(500), defaults.Get("telegram", "alertmanager"))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := e.Render(b.Context(), r); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkRender_ColdParse includes parsing, checking and rewriting.
func BenchmarkRender_ColdParse(b *testing.B) {
	g := loadAM(b, "grouped")
	src := defaults.Get("telegram", "alertmanager")
	b.ReportAllocs()
	for b.Loop() {
		e := newEngine(Options{})
		if _, err := e.Render(b.Context(), testReq(g, src)); err != nil {
			b.Fatal(err)
		}
	}
}
