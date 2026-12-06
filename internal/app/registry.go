package app

// registerComponents is the single registration seam. NewRunner calls it once,
// before Run (unless WithoutWiring is given). Each wiring task adds one line
// here; every component names its Phase and the Runner orders startup and
// reverse shutdown by phase. Routes go on r.Mux, HTTP
// middleware through r.Use, readiness conditions through r.AddReadiness.
//
// Registered today: registerSlice, which wires the store (openStore: SQLite),
// migrations, startup checks, the Alertmanager and Grafana sources, the Telegram
// and (when enabled) WhatsApp providers, render engine, router, suppressor,
// pipeline, ingest route, rate-limit janitors, the admin API with the web UI
// (when admin.enabled), the queue, the Recover/RequestID/AccessLog/
// SecurityHeaders chain and the readiness checks.
//
// This file is intentionally shared: edits are single-line registrations.
func registerComponents(r *Runner) {
	registerSlice(r)
}
