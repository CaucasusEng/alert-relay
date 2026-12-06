package main

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/spf13/pflag"

	"github.com/NoobforAl/alert-relay/internal/app"
	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
)

// cmdDevDemo implements "alert-relay dev demo [--reset]". DEV ONLY: it fills the
// configured database with a demo dataset so every admin screen has content. The
// gate and the loopback check are the same as for "dev seed".
func cmdDevDemo(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if err := requireAllowDev("dev demo"); err != nil {
		return err
	}
	var reset bool
	return withConfig("dev demo", args, stdout, func(cfg *config.Config) error {
		res, err := app.DevDemo(ctx, cfg, app.DemoOptions{Reset: reset})
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(stderr, "DEV ONLY: demo data. Do not use this command or these values in production.")
		printDemoSummary(stdout, cfg, res)
		return nil
	}, func(fs *pflag.FlagSet) {
		fs.BoolVar(&reset, "reset", false, "delete the demo objects (names starting with \""+app.DemoPrefix+"\") and seed again")
	})
}

func printDemoSummary(w io.Writer, cfg *config.Config, res app.DemoResult) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	switch {
	case res.AlreadySeeded:
		p("Demo data already present (nothing changed). Run with --reset to delete and recreate it.\n")
	case res.Reset:
		p("Removed %d demo endpoints and %d demo connections, then seeded again.\n", res.RemovedEndpoints, res.RemovedConnections)
	default:
		p("Seeded the demo data.\n")
	}
	p("\nConnection: %s (fake bot token)\n", res.Connection)
	base := app.DevBaseURL(cfg)
	p("\nEndpoints (%d), webhook URL and bearer secret (throwaway demo values):\n", len(res.Endpoints))
	for _, e := range res.Endpoints {
		state := string(e.Source)
		if !e.Enabled {
			state += ", disabled"
		}
		p("  %s [%s -> %s]  id %s\n", e.Name, state, e.Service, e.ID)
		p("      %d deliveries, %d requests\n", e.Deliveries, e.Requests)
		p("      url:    %s%s\n      secret: %s\n", base, e.Path, e.Secret)
	}
	for _, s := range res.Skipped {
		p("  skipped %s\n", s)
	}
	if !res.HistoryFrom.IsZero() {
		p("\nHistory: %s to %s\n", res.HistoryFrom.Format("2006-01-02 15:04"), res.HistoryTo.Format("2006-01-02 15:04"))
	}
	total := 0
	for _, n := range res.DeliveriesByStatus {
		total += n
	}
	p("\nDeliveries (%d): %s\n", total, joinCounts(statusCounts(res.DeliveriesByStatus)))
	p("Requests: %s\n", joinCounts(outcomeCounts(res.RequestsByOutcome)))
	p("Attempts: %d\n", res.Attempts)
	p("\nSign in at %s as %s\n", base, app.DemoLogin)
}

func statusCounts(m map[domain.DeliveryStatus]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[string(k)] = v
	}
	return out
}

func outcomeCounts(m map[domain.RequestOutcome]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[string(k)] = v
	}
	return out
}

func joinCounts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var s strings.Builder
	for i, k := range keys {
		if i > 0 {
			s.WriteString(", ")
		}
		fmt.Fprintf(&s, "%s %d", k, m[k])
	}
	return s.String()
}
