package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/metrics"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/queue"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// DemoPrefix starts the name of every object the demo dataset creates. It is how
// "dev demo --reset" finds exactly its own rows and nothing else.
const DemoPrefix = "Demo: "

// demoSettingKey is the settings row that records a seeded demo dataset.
const demoSettingKey = "demo.seed"

// DemoBotToken is the fake Telegram token of the demo connection.
const DemoBotToken = "000000000:DEMO-FAKE-TOKEN-not-a-real-bot" // #nosec G101 -- a fake value

// DemoLogin is the sign-in hint printed with the summary (deploy/config.dev.yaml).
const DemoLogin = "admin / dev-password"

// DemoOptions configures DevDemo.
type DemoOptions struct {
	// Reset deletes the demo objects first (and only them), then seeds again.
	Reset bool
	// Now is the clock the 7 days of history end at (default time.Now).
	Now func() time.Time
}

// DemoEndpoint describes one demo endpoint in the summary.
type DemoEndpoint struct {
	ID      string
	Name    string
	Source  domain.SourceKind
	Service string
	Enabled bool
	// Path is the ingest path, "/webhook/<service>/<id>".
	Path string
	// Secret is the bearer secret in plaintext (a throwaway demo value that is
	// also stored encrypted; DevDemo decrypts it again on a repeated run).
	Secret     string
	Deliveries int
	Requests   int
}

// DemoResult is the summary of one DevDemo run.
type DemoResult struct {
	// AlreadySeeded is true when the demo dataset existed and Reset was not set:
	// nothing was changed.
	AlreadySeeded bool
	// Reset is true when the previous demo dataset was removed first.
	Reset                  bool
	RemovedEndpoints       int
	RemovedConnections     int
	Connection             string
	Endpoints              []DemoEndpoint
	Skipped                []string
	DeliveriesByStatus     map[domain.DeliveryStatus]int
	RequestsByOutcome      map[domain.RequestOutcome]int
	Attempts               int
	HistoryFrom, HistoryTo time.Time
}

// demoMarker is the JSON stored under demoSettingKey.
type demoMarker struct {
	Version      int       `json:"version"`
	Seeded       bool      `json:"seeded"`
	SeededAt     time.Time `json:"seeded_at"`
	ConnectionID string    `json:"connection_id,omitempty"`
	EndpointIDs  []string  `json:"endpoint_ids,omitempty"`
}

// DevDemo fills the configured database with a demo dataset that gives every
// admin screen realistic content: a Telegram connection, endpoints in every
// state (healthy, failing, dead-lettered, disabled, auto-detect, routing rules,
// custom templates, repeat suppression, WhatsApp when enabled) and about 60
// deliveries with their attempts and request-log rows spread over the last 7
// days. DEV ONLY: it refuses a configuration whose listeners are not loopback.
//
// The rows come out of the real pipeline (parse, route, suppress, render,
// enqueue) driven with an injected clock and are then moved through their states
// with the real OutboxRepo (claim and settle), so statuses, attempt history and
// timestamps agree. Rows that stay pending are parked at least 6 hours in the
// future so a running development server never sends them to Telegram with the
// fake bot token.
//
// Without Reset the call is idempotent: when the dataset exists it only reports
// it. With Reset the objects named with DemoPrefix are deleted (cascading rules,
// secrets, deliveries, requests) and seeded again; nothing else is touched.
func DevDemo(ctx context.Context, cfg *config.Config, opts DemoOptions) (DemoResult, error) {
	if !cfg.LoopbackOnly() {
		return DemoResult{}, errors.New("dev demo refuses to run: server.listen and metrics.listen must bind loopback addresses only")
	}
	if !cfg.Telegram.Enabled {
		return DemoResult{}, errors.New("dev demo needs telegram.enabled=true (the demo endpoints use Telegram)")
	}
	box, err := boxFromConfig(cfg)
	if err != nil {
		return DemoResult{}, err
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return DemoResult{}, err
	}
	defer func() { _ = st.Close() }() //nolint:contextcheck // Close uses its own bounded context
	if err := st.Migrate(ctx); err != nil {
		return DemoResult{}, err
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}

	var res DemoResult
	eps, conns, err := demoObjects(ctx, st)
	if err != nil {
		return DemoResult{}, err
	}
	if opts.Reset {
		res.Reset = true
		if res.RemovedEndpoints, res.RemovedConnections, err = removeDemo(ctx, st, eps, conns); err != nil {
			return DemoResult{}, err
		}
	} else if len(eps) > 0 || len(conns) > 0 {
		res.AlreadySeeded = true
		if err := summarizeDemo(ctx, cfg, st, box, &res, now()); err != nil {
			return DemoResult{}, err
		}
		return res, nil
	}

	sd := &demoSeeder{ctx: ctx, cfg: cfg, st: st, box: box, now: now().UTC().Truncate(time.Second)}
	if err := sd.run(&res); err != nil {
		// Never leave a half-seeded dataset behind: the next run would report it as done.
		eps, conns, lerr := demoObjects(context.WithoutCancel(ctx), st)
		if lerr == nil {
			_, _, _ = removeDemo(context.WithoutCancel(ctx), st, eps, conns)
		}
		return DemoResult{}, err
	}
	if err := summarizeDemo(ctx, cfg, st, box, &res, sd.now); err != nil {
		return DemoResult{}, err
	}
	res.HistoryFrom, res.HistoryTo = sd.now.Add(-7*24*time.Hour), sd.now
	return res, nil
}

// demoObjects lists the endpoints and connections whose names carry DemoPrefix.
func demoObjects(ctx context.Context, st store.Store) ([]domain.Endpoint, []domain.Connection, error) {
	all, err := st.Endpoints().List(ctx, domain.DefaultOwnerID)
	if err != nil {
		return nil, nil, fmt.Errorf("list endpoints: %w", err)
	}
	var eps []domain.Endpoint
	for _, e := range all {
		if strings.HasPrefix(e.Name, DemoPrefix) {
			eps = append(eps, e)
		}
	}
	allc, err := st.Connections().List(ctx, domain.DefaultOwnerID, "")
	if err != nil {
		return nil, nil, fmt.Errorf("list connections: %w", err)
	}
	var conns []domain.Connection
	for _, c := range allc {
		if strings.HasPrefix(c.Name, DemoPrefix) {
			conns = append(conns, c)
		}
	}
	return eps, conns, nil
}

// removeDemo deletes the given demo endpoints (rules, secrets, deliveries,
// attempts, requests and repeat state go with them) and then the demo
// connections, and clears the marker.
func removeDemo(ctx context.Context, st store.Store, eps []domain.Endpoint, conns []domain.Connection) (nEp, nConn int, err error) {
	for _, e := range eps {
		if !strings.HasPrefix(e.Name, DemoPrefix) {
			return nEp, nConn, fmt.Errorf("refusing to delete %q: not a demo endpoint", e.Name)
		}
		if err := st.Endpoints().Delete(ctx, e.ID); err != nil {
			return nEp, nConn, fmt.Errorf("delete demo endpoint %q: %w", e.Name, err)
		}
		nEp++
	}
	for _, c := range conns {
		if !strings.HasPrefix(c.Name, DemoPrefix) {
			return nEp, nConn, fmt.Errorf("refusing to delete %q: not a demo connection", c.Name)
		}
		if err := st.Connections().Delete(ctx, c.ID); err != nil {
			return nEp, nConn, fmt.Errorf("delete demo connection %q: %w", c.Name, err)
		}
		nConn++
	}
	if err := st.Settings().Set(ctx, demoSettingKey, json.RawMessage(`{"version":1,"seeded":false}`)); err != nil {
		return nEp, nConn, fmt.Errorf("clear demo marker: %w", err)
	}
	return nEp, nConn, nil
}

// summarizeDemo fills the endpoint list and the counts of res from the database.
func summarizeDemo(ctx context.Context, cfg *config.Config, st store.Store, box secrets.Box, res *DemoResult, now time.Time) error {
	eps, conns, err := demoObjects(ctx, st)
	if err != nil {
		return err
	}
	if len(conns) > 0 {
		res.Connection = conns[0].Name
	}
	res.DeliveriesByStatus = map[domain.DeliveryStatus]int{}
	res.RequestsByOutcome = map[domain.RequestOutcome]int{}
	sort.Slice(eps, func(i, j int) bool {
		return eps[i].CreatedAt.Before(eps[j].CreatedAt) || (eps[i].CreatedAt.Equal(eps[j].CreatedAt) && eps[i].Name < eps[j].Name)
	})
	for _, e := range eps {
		de := DemoEndpoint{ID: e.ID, Name: e.Name, Source: e.Source, Service: e.Service, Enabled: e.Enabled, Path: "/webhook/" + e.Service + "/" + e.ID}
		active, err := st.Secrets().Active(ctx, e.ID, now)
		if err != nil {
			return fmt.Errorf("load endpoint secret: %w", err)
		}
		for _, a := range active {
			if a.Label != "primary" {
				continue
			}
			plain, err := box.Open(a.Enc.KeyID, a.Enc.Blob, secrets.SecretAAD("endpoint_secrets", "secret_blob", a.ID))
			if err != nil {
				return fmt.Errorf("open demo endpoint secret: %w", err)
			}
			de.Secret = string(plain)
		}
		cursor := ""
		for {
			page, err := st.Outbox().List(ctx, store.DeliveryFilter{EndpointID: e.ID}, store.Page{Limit: 200, Cursor: cursor})
			if err != nil {
				return fmt.Errorf("list demo deliveries: %w", err)
			}
			for _, d := range page.Items {
				de.Deliveries++
				res.DeliveriesByStatus[d.Status]++
				_, attempts, err := st.Outbox().Get(ctx, d.ID)
				if err != nil {
					return fmt.Errorf("get demo delivery: %w", err)
				}
				res.Attempts += len(attempts)
			}
			if cursor = page.NextCursor; cursor == "" {
				break
			}
		}
		for {
			page, err := st.Requests().List(ctx, store.RequestFilter{EndpointID: e.ID}, store.Page{Limit: 200, Cursor: cursor})
			if err != nil {
				return fmt.Errorf("list demo requests: %w", err)
			}
			for _, r := range page.Items {
				de.Requests++
				res.RequestsByOutcome[r.Outcome]++
			}
			if cursor = page.NextCursor; cursor == "" {
				break
			}
		}
		res.Endpoints = append(res.Endpoints, de)
	}
	if len(res.Endpoints) > 0 && !cfg.WhatsApp.Enabled && len(res.Skipped) == 0 {
		found := false
		for _, e := range res.Endpoints {
			found = found || e.Service == "whatsapp"
		}
		if !found {
			res.Skipped = append(res.Skipped, DemoPrefix+"On-call WhatsApp: whatsapp.enabled is false")
		}
	}
	return nil
}

// demoClock is the injectable clock of the demo pipeline. tick advances one
// millisecond per call so request durations are small but not zero.
type demoClock struct{ t time.Time }

func (c *demoClock) tick() time.Time { c.t = c.t.Add(time.Millisecond); return c.t }
func (c *demoClock) peek() time.Time { return c.t }

// demoEP is a seeded endpoint with the sender identity of its traffic.
type demoEP struct {
	ep     domain.Endpoint
	secret string
	ip, ua string
}

// demoSeeder builds and replays the dataset.
type demoSeeder struct {
	ctx  context.Context //nolint:containedctx // a short-lived helper of one DevDemo call
	cfg  *config.Config
	st   managedStore
	box  secrets.Box
	now  time.Time
	clk  demoClock
	pipe pipeline.Pipeline

	rng     demoRand
	outbox  store.OutboxRepo
	disp    store.DispatchRepo
	backoff queue.Backoff
	eps     map[string]*demoEP
	events  []demoEvent
	msgID   int
}

func (s *demoSeeder) run(res *DemoResult) error {
	disp, ok := s.st.Outbox().(store.DispatchRepo)
	if !ok {
		return errors.New("the store cannot claim deliveries by id")
	}
	s.outbox, s.disp = s.st.Outbox(), disp
	s.rng = newDemoRand(20261204)
	s.backoff = queue.NewBackoff(queue.BackoffConfig{
		Initial: s.cfg.Queue.Backoff.Initial, Max: s.cfg.Queue.Backoff.Max,
		Multiplier: s.cfg.Queue.Backoff.Multiplier, Jitter: s.cfg.Queue.Backoff.Jitter,
	})
	s.eps = map[string]*demoEP{}
	s.msgID = 4100

	pipe, err := s.buildPipeline()
	if err != nil {
		return err
	}
	s.pipe = pipe

	connID, err := s.createConnection()
	if err != nil {
		return err
	}
	res.Connection = DemoPrefix + "Ops bot"
	if err := s.createEndpoints(connID, res); err != nil {
		return err
	}
	s.plan()
	if err := s.replay(); err != nil {
		return err
	}
	ids := make([]string, 0, len(s.eps))
	for _, e := range s.eps {
		ids = append(ids, e.ep.ID)
	}
	sort.Strings(ids)
	raw, _ := json.Marshal(demoMarker{Version: 1, Seeded: true, SeededAt: s.now, ConnectionID: connID, EndpointIDs: ids})
	if err := s.st.Settings().Set(s.ctx, demoSettingKey, raw); err != nil {
		return fmt.Errorf("write demo marker: %w", err)
	}
	return nil
}

// buildPipeline assembles the production pipeline stages around the store with
// the demo clock. The providers are registered but never started: nothing here
// sends a message.
func (s *demoSeeder) buildPipeline() (pipeline.Pipeline, error) {
	log := slog.New(slog.DiscardHandler)
	cfg := s.cfg
	srcs, err := newSourceRegistry(cfg, log)
	if err != nil {
		return nil, err
	}
	w := &wiring{r: &Runner{cfg: cfg, log: log, metrics: metrics.NewNoop()}, st: s.st}
	provs, err := newProviderRegistry(cfg, log, w.buildWhatsApp)
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(cfg.Render.Timezone)
	if err != nil {
		return nil, fmt.Errorf("render.timezone: %w", err)
	}
	engine := render.NewEngine(render.Options{
		Timeout: cfg.Render.Timeout, MaxTemplateBytes: cfg.Render.MaxTemplateBytes,
		MaxOutputBytes: cfg.Render.MaxOutputBytes, MaxSteps: cfg.Render.MaxSteps,
		MaxConcurrency: cfg.Render.MaxConcurrency, Location: loc, DisableEmoji: !cfg.Render.Emoji,
	})
	router := routing.New(
		routing.WithLogger(log),
		routing.WithDestinationValidator(func(service string, raw json.RawMessage) error {
			p, ok := provs.Get(service)
			if !ok {
				return fmt.Errorf("provider %q is not registered", service)
			}
			return p.ValidateConfig(raw)
		}),
	)
	return pipeline.New(pipeline.Deps{
		Parser:     pipeline.NewParser(srcs),
		Router:     router,
		Suppressor: pipeline.NewSuppressor(s.st.Repeat()),
		Renderer: dialectRenderer{
			inner:     pipeline.NewRenderer(pipeline.RendererConfig{Engine: engine, Providers: provs, DefaultLocation: loc, Now: s.clk.peek}),
			providers: provs,
		},
		Store:             s.st,
		Logger:            log,
		Now:               s.clk.tick,
		MaxAttempts:       cfg.Queue.MaxAttempts,
		MaxAge:            cfg.Queue.MaxAge,
		IdempotencyWindow: cfg.Dedupe.IdempotencyWindow,
		RetryAfter:        cfg.Queue.RetryAfter,
		StorePayloads:     cfg.Ingest.StorePayloads,
	})
}

func (s *demoSeeder) createConnection() (string, error) {
	id := domain.NewID()
	keyID, blob, err := s.box.Seal([]byte(DemoBotToken), secrets.SecretAAD("connections", "secret_blob", id))
	if err != nil {
		return "", fmt.Errorf("encrypt demo bot token: %w", err)
	}
	created := s.now.Add(-7 * 24 * time.Hour)
	err = s.st.Connections().Create(s.ctx, domain.Connection{
		ID: id, OwnerID: domain.DefaultOwnerID, Provider: "telegram", Name: DemoPrefix + "Ops bot",
		Config: json.RawMessage(`{}`), Secret: domain.EncryptedSecret{KeyID: keyID, Blob: blob},
		Hint: hint(DemoBotToken), CreatedAt: created, UpdatedAt: created,
	})
	if err != nil {
		return "", seedError("create demo connection", err)
	}
	return id, nil
}

// demoEndpointTemplate is the custom endpoint template of the Infrastructure
// endpoint (Telegram HTML dialect).
const demoEndpointTemplate = `{{ statusEmoji .Status }} {{ bold .Endpoint.Name }}
{{ .Counts.Firing }} firing, {{ .Counts.Resolved }} resolved
{{- range .Alerts }}
{{ statusEmoji .Status }} {{ bold .Name }}{{ with .Labels.severity }} [{{ . }}]{{ end }}{{ with .Labels.instance }} on {{ code . }}{{ end }}
{{- with .Annotations.summary }}
{{ . | oneline | truncate 200 }}{{ end }}
{{- end }}`

// demoDiskTemplate is the template of the disk rule of the Infrastructure endpoint.
const demoDiskTemplate = `Disk alert: {{ .Counts.Firing }} firing, {{ .Counts.Resolved }} resolved
{{- range .Alerts }}
{{ statusEmoji .Status }} {{ code .Labels.instance }}: {{ .Annotations.summary | oneline }}
{{- end }}`

func (s *demoSeeder) createEndpoints(connID string, res *DemoResult) error {
	tg := func(chat string, extra string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"chat_id":%q%s}`, chat, extra))
	}
	created := s.now.Add(-7 * 24 * time.Hour)
	specs := []struct {
		key      string
		ep       domain.Endpoint
		ip, ua   string
		rules    []domain.Rule
		inactive bool
	}{
		{key: "grafana", ip: "10.20.0.14", ua: "Grafana", ep: domain.Endpoint{
			Name: DemoPrefix + "Production Grafana", Source: domain.SourceGrafana, Service: "telegram", ConnectionID: connID,
			Destination: tg("-1001234567890", `,"parse_mode":"HTML"`), Enabled: true}},
		{key: "infra", ip: "10.20.0.31", ua: "Alertmanager/0.35.1", ep: domain.Endpoint{
			Name: DemoPrefix + "Infrastructure Alertmanager", Source: domain.SourceAlertmanager, Service: "telegram", ConnectionID: connID,
			Destination: tg("-1001234567890", `,"parse_mode":"HTML"`), Template: demoEndpointTemplate,
			RepeatSuppress: 5 * time.Minute, Enabled: true},
			rules: []domain.Rule{
				{Name: "Mute the Watchdog heartbeat", Enabled: true, Action: domain.ActionMute, Match: domain.Match{
					Conditions: []domain.Condition{{Field: "label.alertname", Op: domain.OpEq, Value: "Watchdog"}}}},
				{Name: "Critical alerts to the on-call chat", Enabled: true, Action: domain.ActionDeliver,
					Match:               domain.Match{Conditions: []domain.Condition{{Field: "label.severity", Op: domain.OpEq, Value: "critical"}}},
					DestinationOverride: json.RawMessage(`{"chat_id":"-1009876543210"}`)},
				{Name: "Disk alerts with a compact template", Enabled: true, Action: domain.ActionDeliver,
					Match:    domain.Match{Conditions: []domain.Condition{{Field: "label.alertname", Op: domain.OpRe, Value: "Disk.*|Filesystem.*"}}},
					Template: demoDiskTemplate},
			}},
		{key: "staging", ip: "10.30.0.8", ua: "", ep: domain.Endpoint{
			Name: DemoPrefix + "Staging (auto-detect)", Source: domain.SourceAuto, Service: "telegram", ConnectionID: connID,
			Destination: tg("-1001234567890", `,"thread_id":42`), Enabled: true}},
		{key: "billing", ip: "10.20.0.52", ua: "Alertmanager/0.35.1", ep: domain.Endpoint{
			Name: DemoPrefix + "Billing", Source: domain.SourceAlertmanager, Service: "telegram", ConnectionID: connID,
			Destination: tg("-1005550001111", `,"parse_mode":"MarkdownV2"`), Timezone: "Europe/London", Enabled: true}},
		{key: "old", ip: "10.20.0.77", ua: "Alertmanager/0.35.1", inactive: true, ep: domain.Endpoint{
			Name: DemoPrefix + "Old test endpoint", Source: domain.SourceAlertmanager, Service: "telegram", ConnectionID: connID,
			Destination: tg("123456789", ""), Enabled: false}},
	}
	if s.cfg.WhatsApp.Enabled {
		specs = append(specs, struct {
			key      string
			ep       domain.Endpoint
			ip, ua   string
			rules    []domain.Rule
			inactive bool
		}{key: "whatsapp", ip: "10.20.0.31", ua: "Alertmanager/0.35.1", ep: domain.Endpoint{
			Name: DemoPrefix + "On-call WhatsApp", Source: domain.SourceAlertmanager, Service: "whatsapp",
			Destination: json.RawMessage(`{"to":"+15555550123"}`), Enabled: true}})
	} else {
		res.Skipped = append(res.Skipped, DemoPrefix+"On-call WhatsApp: whatsapp.enabled is false")
	}

	for i, sp := range specs {
		ep := sp.ep
		ep.ID = randomHex16()
		ep.OwnerID = domain.DefaultOwnerID
		ep.Auth = domain.EndpointAuth{Mode: domain.AuthBearer}
		ep.CreatedAt = created.Add(time.Duration(i) * time.Minute)
		ep.UpdatedAt = ep.CreatedAt
		if err := s.st.Endpoints().Create(s.ctx, ep); err != nil {
			return seedError("create demo endpoint "+ep.Name, err)
		}
		secret := randomSecret()
		secID := domain.NewID()
		keyID, blob, err := s.box.Seal([]byte(secret), secrets.SecretAAD("endpoint_secrets", "secret_blob", secID))
		if err != nil {
			return fmt.Errorf("encrypt demo endpoint secret: %w", err)
		}
		if err := s.st.Secrets().Rotate(s.ctx, domain.EndpointSecret{
			ID: secID, EndpointID: ep.ID, Label: "primary", Enc: domain.EncryptedSecret{KeyID: keyID, Blob: blob},
			Hint: hint(secret), CreatedAt: ep.CreatedAt,
		}, time.Time{}); err != nil {
			return seedError("store demo endpoint secret", err)
		}
		for pos, r := range sp.rules {
			r.ID, r.EndpointID, r.Position = domain.NewID(), ep.ID, pos
			r.CreatedAt, r.UpdatedAt = ep.CreatedAt, ep.CreatedAt
			if err := routing.ValidateRule(r); err != nil {
				return fmt.Errorf("demo rule %q: %w", r.Name, err)
			}
			if err := s.st.Rules().Create(s.ctx, r); err != nil {
				return seedError("create demo rule", err)
			}
		}
		s.eps[sp.key] = &demoEP{ep: ep, secret: secret, ip: sp.ip, ua: sp.ua}
	}
	return nil
}

// replay sends every planned event through the pipeline in time order and
// settles the pending rows it produced.
func (s *demoSeeder) replay() error {
	sort.SliceStable(s.events, func(i, j int) bool { return s.events[i].at.Before(s.events[j].at) })
	for _, ev := range s.events {
		if err := s.send(ev); err != nil {
			return err
		}
	}
	return nil
}

func (s *demoSeeder) send(ev demoEvent) error {
	hdr := http.Header{"Content-Type": {"application/json"}}
	ua := ev.ua
	if ua == "" {
		ua = ev.ep.ua
	}
	if ua != "" && ua != "-" {
		hdr.Set("User-Agent", ua)
	}
	received := ev.at.UTC()
	// The pipeline takes "now" from the clock: a few milliseconds after the request arrived.
	s.clk.t = received.Add(time.Duration(4+s.rng.intn(40)) * time.Millisecond)
	out, err := s.pipe.Handle(s.ctx, pipeline.Request{
		RequestID: domain.NewID(), Endpoint: ev.ep.ep, Header: hdr, Body: ev.body,
		RemoteIP: ev.ep.ip, Method: http.MethodPost, ReceivedAt: received,
	})
	switch ev.expect {
	case "":
		if err != nil {
			return fmt.Errorf("demo event for %q at %s: %w", ev.ep.ep.Name, received.Format(time.RFC3339), err)
		}
	case demoExpectInvalid:
		if !errors.Is(err, pipeline.ErrInvalidPayload) {
			return fmt.Errorf("demo event for %q: expected an invalid payload, got: %w", ev.ep.ep.Name, err)
		}
		return nil
	case demoExpectUnrecognized:
		if !errors.Is(err, pipeline.ErrUnrecognized) {
			return fmt.Errorf("demo event for %q: expected an unrecognized payload, got: %w", ev.ep.ep.Name, err)
		}
		return nil
	}
	first := true
	for _, id := range out.DeliveryIDs {
		d, _, err := s.outbox.Get(s.ctx, id)
		if err != nil {
			return fmt.Errorf("get demo delivery: %w", err)
		}
		if d.Status != domain.DeliveryPending {
			continue
		}
		f := demoFate{kind: fateDelivered}
		if first {
			f, first = ev.fate, false
		}
		if err := s.settle(d, f); err != nil {
			return err
		}
	}
	return nil
}

// randomHex16 returns 128 random bits as hex (the endpoint id).
func randomHex16() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand never fails on supported platforms
	return hex.EncodeToString(b[:])
}

// randomSecret returns 256 random bits as base64url (the demo bearer secret).
func randomSecret() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
