package app

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"strconv"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// demoOwner is the lease owner of the settlements the demo performs.
const demoOwner = "dev-demo"

// demoParkAfter is how far in the future still-pending rows are parked: a running
// development server never claims them, so the fake bot token never reaches Telegram.
const demoParkAfter = 6*time.Hour + 30*time.Minute

const (
	demoExpectInvalid      = "invalid"
	demoExpectUnrecognized = "unrecognized"
)

// demoRand is a small deterministic random source: the same seed gives the same
// dataset shape on every run.
type demoRand struct{ r *rand.Rand }

func newDemoRand(seed uint64) demoRand {
	return demoRand{r: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))} // #nosec G404 -- demo data, not security
}

func (d demoRand) intn(n int) int { return d.r.IntN(n) }

func (d demoRand) between(lo, hi time.Duration) time.Duration {
	return lo + time.Duration(d.r.Int64N(int64(hi-lo)+1))
}

// fateKind says what happens to a pending delivery after it was enqueued.
type fateKind int

const (
	fateDelivered    fateKind = iota // delivered, after `retries` retryable failures and optionally a 429
	fateRetrying                     // `retries` retryable failures, then parked pending
	fateDeadPerm                     // one permanent failure
	fateExhausted                    // every attempt fails, last one dead-letters
	fateCancelled                    // one retryable failure, then cancelled by an admin
	fateWAConnecting                 // deferred twice: the WhatsApp provider is not connected
)

type demoFate struct {
	kind        fateKind
	retries     int
	rateLimited bool
	err         demoSendErr
}

// demoSendErr is one failure text a provider can report (sanitized, no secrets).
type demoSendErr struct {
	text string
	code string
	http int
	dur  time.Duration
}

var (
	errBadGateway = demoSendErr{"telegram 502: Bad Gateway", "telegram_502", 502, 480 * time.Millisecond}
	errServer     = demoSendErr{"telegram 500: Internal Server Error", "telegram_500", 500, 310 * time.Millisecond}
	errTimeout    = demoSendErr{"telegram request failed: context deadline exceeded (Client.Timeout exceeded while awaiting headers)", "telegram_timeout", 0, 10 * time.Second}
	errNetwork    = demoSendErr{"telegram request failed: dial tcp: lookup api.telegram.org: no such host", "telegram_network", 0, 2100 * time.Millisecond}

	errChatNotFound = demoSendErr{"telegram 400: Bad Request: chat not found", "telegram_400", 400, 190 * time.Millisecond}
	errParse        = demoSendErr{"telegram 400: Bad Request: can't parse entities: Unsupported start tag \"disk\" at byte offset 61", "telegram_400", 400, 205 * time.Millisecond}
)

var retryErrs = []demoSendErr{errBadGateway, errTimeout, errServer, errNetwork}

// demoEvent is one webhook request of the history.
type demoEvent struct {
	at   time.Time
	ep   *demoEP
	body []byte
	// ua overrides the endpoint's User-Agent; "-" sends none.
	ua     string
	fate   demoFate
	expect string
}

func (s *demoSeeder) add(ev demoEvent) { s.events = append(s.events, ev) }

func delivered(retries int) demoFate { return demoFate{kind: fateDelivered, retries: retries} }

// settle moves one pending delivery through its fate with the real OutboxRepo.
func (s *demoSeeder) settle(d domain.Delivery, f demoFate) error {
	t := d.CreatedAt.Add(s.rng.between(300*time.Millisecond, 2*time.Second))
	var err error
	switch f.kind {
	case fateDelivered:
		if f.rateLimited {
			if t, err = s.rateLimited(d.ID, t); err != nil {
				return err
			}
		}
		for i := 1; i <= f.retries; i++ {
			if t, err = s.retry(d.ID, t, i, false); err != nil {
				return err
			}
		}
		return s.deliver(d.ID, t)
	case fateRetrying:
		for i := 1; i < f.retries; i++ {
			if t, err = s.retry(d.ID, t, i, false); err != nil {
				return err
			}
		}
		_, err = s.retry(d.ID, t, f.retries, true)
		return err
	case fateDeadPerm:
		return s.dead(d.ID, t, f.err)
	case fateExhausted:
		for i := 1; i < d.MaxAttempts; i++ {
			if t, err = s.retry(d.ID, t, i, false); err != nil {
				return err
			}
		}
		return s.exhaust(d.ID, t)
	case fateCancelled:
		if _, err = s.retry(d.ID, t, 1, true); err != nil {
			return err
		}
		return s.outbox.Cancel(s.ctx, d.ID)
	case fateWAConnecting:
		if t, err = s.deferNotConnected(d.ID, t, false); err != nil {
			return err
		}
		_, err = s.deferNotConnected(d.ID, t, true)
		return err
	}
	return fmt.Errorf("unknown demo fate %d", f.kind)
}

func (s *demoSeeder) claim(id string, at time.Time) error {
	rows, err := s.disp.ClaimIDs(s.ctx, store.ClaimIDsParams{Owner: demoOwner, Now: at, Lease: 2 * time.Minute, IDs: []string{id}})
	if err != nil {
		return fmt.Errorf("claim demo delivery: %w", err)
	}
	if len(rows) != 1 {
		return fmt.Errorf("demo delivery %s was not claimable at %s", id, at.Format(time.RFC3339))
	}
	return nil
}

func (s *demoSeeder) settleRow(st store.Settlement) error {
	st.LeaseOwner = demoOwner
	if err := s.outbox.Settle(s.ctx, st); err != nil {
		return fmt.Errorf("settle demo delivery: %w", err)
	}
	return nil
}

// parked returns a far-future next attempt time (see demoParkAfter).
func (s *demoSeeder) parked() time.Time {
	return s.now.Add(demoParkAfter + s.rng.between(0, 90*time.Minute))
}

func (s *demoSeeder) deliver(id string, at time.Time) error {
	if err := s.claim(id, at); err != nil {
		return err
	}
	dur := s.rng.between(90*time.Millisecond, 700*time.Millisecond)
	s.msgID += 1 + s.rng.intn(7)
	return s.settleRow(store.Settlement{
		DeliveryID: id, Kind: store.SettleDelivered, Now: at.Add(dur), ProviderMessageID: strconv.Itoa(s.msgID),
		Attempt: domain.Attempt{StartedAt: at, Duration: dur, Outcome: domain.AttemptOK, HTTPStatus: 200},
	})
}

// retry records a retryable failure and returns when the next attempt is due.
func (s *demoSeeder) retry(id string, at time.Time, n int, park bool) (time.Time, error) {
	if err := s.claim(id, at); err != nil {
		return at, err
	}
	e := retryErrs[(n+s.rng.intn(len(retryErrs)))%len(retryErrs)]
	end := at.Add(e.dur)
	next := end.Add(s.backoff.Delay(n))
	if park {
		next = s.parked()
	}
	return next, s.settleRow(store.Settlement{
		DeliveryID: id, Kind: store.SettleRetry, Now: end, NextAttemptAt: next,
		LastError: e.text, LastErrorKind: "retryable",
		Attempt: domain.Attempt{StartedAt: at, Duration: e.dur, Outcome: domain.AttemptRetry, ErrorKind: "retryable",
			Error: e.text, ProviderCode: e.code, HTTPStatus: e.http},
	})
}

// rateLimited records a provider 429 (not counted) and returns the retry time.
func (s *demoSeeder) rateLimited(id string, at time.Time) (time.Time, error) {
	if err := s.claim(id, at); err != nil {
		return at, err
	}
	const text = "telegram 429: Too Many Requests: retry after 12"
	dur := 140 * time.Millisecond
	next := at.Add(dur + 12*time.Second)
	return next, s.settleRow(store.Settlement{
		DeliveryID: id, Kind: store.SettleDefer, Now: at.Add(dur), NextAttemptAt: next,
		LastError: text, LastErrorKind: "rate_limited",
		Attempt: domain.Attempt{StartedAt: at, Duration: dur, Outcome: domain.AttemptRateLimited, ErrorKind: "rate_limited",
			Error: text, ProviderCode: "telegram_429", HTTPStatus: 429},
	})
}

// deferNotConnected records a deferral because the provider is not connected.
func (s *demoSeeder) deferNotConnected(id string, at time.Time, park bool) (time.Time, error) {
	if err := s.claim(id, at); err != nil {
		return at, err
	}
	const text = "provider not connected: disconnected"
	dur := 3 * time.Millisecond
	next := at.Add(dur + 2*time.Second)
	if park {
		next = s.parked()
	}
	return next, s.settleRow(store.Settlement{
		DeliveryID: id, Kind: store.SettleDefer, Now: at.Add(dur), NextAttemptAt: next,
		LastError: text, LastErrorKind: "not_connected",
		Attempt: domain.Attempt{StartedAt: at, Duration: dur, Outcome: domain.AttemptDeferred, ErrorKind: "not_connected",
			Error: text, ProviderCode: "not_connected"},
	})
}

func (s *demoSeeder) dead(id string, at time.Time, e demoSendErr) error {
	if err := s.claim(id, at); err != nil {
		return err
	}
	return s.settleRow(store.Settlement{
		DeliveryID: id, Kind: store.SettleDead, Now: at.Add(e.dur), DeadReason: "permanent",
		LastError: e.text, LastErrorKind: "permanent",
		Attempt: domain.Attempt{StartedAt: at, Duration: e.dur, Outcome: domain.AttemptPermanent, ErrorKind: "permanent",
			Error: e.text, ProviderCode: e.code, HTTPStatus: e.http},
	})
}

func (s *demoSeeder) exhaust(id string, at time.Time) error {
	if err := s.claim(id, at); err != nil {
		return err
	}
	e := errBadGateway
	return s.settleRow(store.Settlement{
		DeliveryID: id, Kind: store.SettleDead, Now: at.Add(e.dur), DeadReason: "exhausted",
		LastError: e.text, LastErrorKind: "retryable",
		Attempt: domain.Attempt{StartedAt: at, Duration: e.dur, Outcome: domain.AttemptExhausted, ErrorKind: "retryable",
			Error: e.text, ProviderCode: e.code, HTTPStatus: e.http},
	})
}

// hourWeights is the daily traffic shape (local hour of day): quiet nights, a
// morning ramp, busy office hours, a tail in the evening.
var hourWeights = [24]float64{
	0.25, 0.2, 0.2, 0.25, 0.3, 0.4, 0.8, 1.4, 2.0, 2.4, 2.4, 2.2,
	1.6, 1.8, 2.4, 2.4, 2.2, 1.8, 1.2, 1.0, 0.8, 0.6, 0.5, 0.35,
}

// times draws n instants in [from, to) from the daily traffic shape (weekends
// are half as busy), sorted ascending.
func (s *demoSeeder) times(n int, from, to time.Time) []time.Time {
	loc, err := time.LoadLocation(s.cfg.Render.Timezone)
	if err != nil {
		loc = time.UTC
	}
	type slot struct {
		start time.Time
		w     float64
	}
	var slots []slot
	var total float64
	for h := from.Truncate(time.Hour); h.Before(to); h = h.Add(time.Hour) {
		l := h.In(loc)
		w := hourWeights[l.Hour()]
		if wd := l.Weekday(); wd == time.Saturday || wd == time.Sunday {
			w /= 2
		}
		slots = append(slots, slot{h, w})
		total += w
	}
	out := make([]time.Time, 0, n)
	for len(out) < n {
		x := s.rng.r.Float64() * total
		for _, sl := range slots {
			if x -= sl.w; x > 0 {
				continue
			}
			t := sl.start.Add(s.rng.between(0, time.Hour-time.Second))
			if t.Before(from) || !t.Before(to) {
				break
			}
			out = append(out, t.Truncate(time.Second))
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

// alertTpl is a family of alerts a demo sender would raise.
type alertTpl struct {
	name, job, folder, severity string
	summary, description        string
	instances                   []string
	lo, hi                      float64
}

func (s *demoSeeder) alert(t alertTpl, start time.Time) demoAlert {
	v := t.lo + s.rng.r.Float64()*(t.hi-t.lo)
	return demoAlert{
		Name: t.name, Instance: t.instances[s.rng.intn(len(t.instances))], Job: t.job, Severity: t.severity,
		Summary: t.summary, Description: t.description, Folder: t.folder, Value: float64(int(v*10)) / 10, Start: start,
	}
}

var (
	grafanaAlerts = []alertTpl{
		{"HighCPU", "node", "Infrastructure", "critical", "CPU usage above 90% for 5m", "CPU usage on the host has stayed above 90% for the last 5 minutes.", []string{"web-01", "web-02", "api-01"}, 91, 99},
		{"ErrorRateHigh", "", "Services", "critical", "HTTP 5xx rate above 5%", "The checkout service answered more than 5% of its requests with a 5xx status for 5 minutes.", []string{"checkout-1", "checkout-2"}, 5.2, 17},
		{"LatencyP99High", "", "Services", "warning", "p99 latency above 800 ms", "The 99th percentile request latency has been above 800 ms for 10 minutes.", []string{"api-gateway"}, 820, 2400},
		{"DiskIOSaturation", "node", "Infrastructure", "warning", "Disk utilisation above 95%", "The data volume has been saturated for 15 minutes.", []string{"db-01", "db-02"}, 95, 99},
		{"PodCrashLooping", "kube", "Kubernetes", "critical", "Pod is crash looping", "The pod restarted more than 5 times in the last 15 minutes.", []string{"worker-7d9f6-x2k4p", "worker-7d9f6-q8m1z"}, 6, 14},
		{"CertificateExpiringSoon", "blackbox", "Infrastructure", "warning", "TLS certificate expires in 7 days", "The certificate of the public endpoint expires in less than 7 days.", []string{"shop.example.com"}, 6, 7},
	}
	amCritical = []alertTpl{
		{"HighCPU", "node", "", "critical", "CPU usage above 90%", "CPU usage on the host has been above 90% for 5 minutes.", []string{"web-01:9100", "web-02:9100", "worker-03:9100"}, 0, 0},
		{"NodeDown", "node", "", "critical", "Node is down", "The node exporter has not answered for 3 minutes.", []string{"db-02:9100", "cache-01:9100"}, 0, 0},
		{"ServiceDown", "blackbox", "", "critical", "Service health check failing", "The HTTP probe has failed for 5 minutes.", []string{"https://api.example.com/healthz"}, 0, 0},
	}
	amDisk = []alertTpl{
		{"DiskSpaceLow", "node", "", "warning", "Less than 15% disk space left", "The root filesystem has less than 15% free space.", []string{"web-03:9100", "db-01:9100", "logs-01:9100"}, 0, 0},
		{"FilesystemFillingUp", "node", "", "warning", "Filesystem predicted to fill in 24h", "At the current rate the data volume is full within a day.", []string{"db-01:9100", "backup-01:9100"}, 0, 0},
	}
	amOther = []alertTpl{
		{"HighMemory", "node", "", "warning", "Memory usage above 85%", "Memory usage has been above 85% for 15 minutes.", []string{"api-01:9100", "api-02:9100"}, 0, 0},
		{"ContainerRestarting", "cadvisor", "", "warning", "Container restarted 3 times in 10 minutes", "The container keeps exiting and is restarted by the orchestrator.", []string{"queue-worker", "mailer"}, 0, 0},
		{"PostgresReplicationLag", "postgres", "", "warning", "Replication lag above 30s", "The replica is more than 30 seconds behind the primary.", []string{"db-replica-1:9187"}, 0, 0},
		{"SlowQueries", "postgres", "", "warning", "Slow queries on the primary", "More than 20 queries per minute take longer than 2 seconds.", []string{"db-primary:9187"}, 0, 0},
	}
	amBilling = []alertTpl{
		{"BillingJobFailed", "billing", "", "critical", "Nightly invoicing job failed", "The invoicing job exited with status 1.", []string{"billing-cron-1"}, 0, 0},
		{"PaymentGatewayErrors", "billing", "", "critical", "Payment gateway error rate above 2%", "The payment provider returns errors for more than 2% of charges.", []string{"payments-api"}, 0, 0},
		{"InvoiceQueueBacklog", "billing", "", "warning", "More than 500 invoices waiting", "The invoice queue has grown for 30 minutes.", []string{"billing-worker-2"}, 0, 0},
		{"StripeWebhookFailures", "billing", "", "warning", "Webhook deliveries are failing", "Stripe webhooks answered with a 5xx status repeatedly.", []string{"billing-web-1"}, 0, 0},
		{"RefundBacklog", "billing", "", "warning", "Refunds are delayed", "Refund requests wait longer than 1 hour.", []string{"billing-worker-1"}, 0, 0},
	}
	amStaging = []alertTpl{
		{"DeployFailed", "ci", "", "warning", "Staging deploy failed", "The latest deploy to staging did not pass the smoke test.", []string{"staging-web-1"}, 0, 0},
		{"HighCPU", "node", "", "warning", "CPU usage above 80%", "CPU usage on the staging host has been above 80% for 10 minutes.", []string{"staging-web-1:9100"}, 0, 0},
		{"SlowQueries", "postgres", "", "warning", "Slow queries on staging", "Queries take longer than 2 seconds on the staging database.", []string{"staging-db:9187"}, 0, 0},
	}
	amWatchdog = alertTpl{"Watchdog", "prometheus", "", "none", "Alerting pipeline heartbeat", "This alert always fires; it proves the alerting pipeline works.", []string{"prometheus:9090"}, 0, 0}
)

// plan lays out the seven days of traffic of every demo endpoint.
func (s *demoSeeder) plan() {
	now := s.now
	histFrom, histTo := now.Add(-7*24*time.Hour+30*time.Minute), now.Add(-7*time.Hour)
	pick := func(p []alertTpl, i int) alertTpl { return p[i%len(p)] }

	// Production Grafana: healthy, many delivered messages.
	g := s.eps["grafana"]
	for i, at := range s.times(6, histFrom, histTo) {
		a := s.alert(pick(grafanaAlerts, i), at)
		fire, res := delivered(0), delivered(0)
		switch i {
		case 0:
			fire = delivered(1)
		case 2:
			fire.rateLimited = true
		case 4:
			res = delivered(2)
		}
		s.add(demoEvent{at: at, ep: g, body: demoPayload(domain.SourceGrafana, a), fate: fire})
		a.End = at.Add(s.rng.between(8*time.Minute, 70*time.Minute))
		s.add(demoEvent{at: a.End, ep: g, body: demoPayload(domain.SourceGrafana, a), fate: res})
		if i == 1 { // the sender retried the same notification
			s.add(demoEvent{at: at.Add(25 * time.Second), ep: g, body: demoPayload(domain.SourceGrafana, a.firing()), fate: delivered(0)})
		}
	}
	s.add(demoEvent{at: now.Add(-3*24*time.Hour - 40*time.Minute), ep: g, body: shiftedFixture("grafana_multi_alert.json", now.Add(-3*24*time.Hour-40*time.Minute)), fate: delivered(0)})
	s.add(demoEvent{at: now.Add(-2*24*time.Hour - 15*time.Minute), ep: g, body: shiftedFixture("grafana_resolved.json", now.Add(-2*24*time.Hour-15*time.Minute)), fate: delivered(1)})
	s.add(demoEvent{at: now.Add(-26 * time.Hour), ep: g, body: demoBodyInvalid, expect: demoExpectInvalid})
	s.add(demoEvent{at: now.Add(-50 * time.Hour), ep: g, body: demoBodyUnrecognized, expect: demoExpectUnrecognized})
	for i, ago := range []time.Duration{95 * time.Minute, 34 * time.Minute, 11 * time.Minute} {
		at := now.Add(-ago)
		s.add(demoEvent{at: at, ep: g, body: demoPayload(domain.SourceGrafana, s.alert(pick(grafanaAlerts, i+1), at)), fate: delivered(0)})
	}

	// Infrastructure Alertmanager: mute rule, routing rule, template rule,
	// custom endpoint template, repeat suppression.
	in := s.eps["infra"]
	wdStart := now.Add(-8 * 24 * time.Hour)
	for k := range 5 {
		at := histFrom.Add(time.Duration(k)*31*time.Hour + 7*time.Minute)
		s.add(demoEvent{at: at, ep: in, body: demoPayload(domain.SourceAlertmanager, s.alert(amWatchdog, wdStart))})
	}
	for i, at := range s.times(2, histFrom, histTo) {
		a := s.alert(pick(amCritical, i), at)
		fire := delivered(0)
		if i == 0 {
			fire = delivered(1)
		}
		s.add(demoEvent{at: at, ep: in, body: demoPayload(domain.SourceAlertmanager, a), fate: fire})
		if i == 0 { // Alertmanager's repeat_interval resends the same state 3 minutes later: suppressed
			s.add(demoEvent{at: at.Add(3 * time.Minute), ep: in, body: demoPayload(domain.SourceAlertmanager, a)})
		}
		a.End = at.Add(s.rng.between(10*time.Minute, 80*time.Minute))
		s.add(demoEvent{at: a.End, ep: in, body: demoPayload(domain.SourceAlertmanager, a), fate: delivered(0)})
	}
	for i, at := range s.times(2, histFrom, histTo) {
		a := s.alert(pick(amDisk, i), at)
		s.add(demoEvent{at: at, ep: in, body: demoPayload(domain.SourceAlertmanager, a), fate: delivered(0)})
		a.End = at.Add(s.rng.between(40*time.Minute, 5*time.Hour))
		s.add(demoEvent{at: a.End, ep: in, body: demoPayload(domain.SourceAlertmanager, a), fate: delivered(0)})
	}
	others := s.times(4, histFrom, histTo)
	for i, at := range others {
		a := s.alert(pick(amOther, i), at)
		fate := delivered(0)
		switch i {
		case 1:
			fate = demoFate{kind: fateCancelled}
		case 2:
			fate = delivered(1)
		}
		s.add(demoEvent{at: at, ep: in, body: demoPayload(domain.SourceAlertmanager, a), fate: fate})
		if i == 3 {
			s.add(demoEvent{at: at.Add(20 * time.Second), ep: in, body: demoPayload(domain.SourceAlertmanager, a)}) // duplicate retry
		}
	}
	at := now.Add(-4*24*time.Hour - 2*time.Hour)
	s.add(demoEvent{at: at, ep: in, body: shiftedFixture("alertmanager_grouped.json", at), fate: delivered(0)})
	at = now.Add(-30 * time.Hour)
	s.add(demoEvent{at: at, ep: in, body: shiftedFixture("alertmanager_resolved.json", at), fate: delivered(0)})
	at = now.Add(-19 * time.Hour)
	s.add(demoEvent{at: at, ep: in, body: demoPayload(domain.SourceAlertmanager,
		s.alert(amCritical[0], at), s.alert(amDisk[0], at), s.alert(amOther[0], at)), fate: delivered(0)}) // one request, three rules
	s.add(demoEvent{at: now.Add(-80 * time.Hour), ep: in, body: demoBodyInvalid, expect: demoExpectInvalid})
	s.add(demoEvent{at: now.Add(-15 * time.Hour), ep: in, body: demoBodyUnrecognized, expect: demoExpectUnrecognized})
	at = now.Add(-2*time.Hour - 10*time.Minute)
	s.add(demoEvent{at: at, ep: in, body: demoPayload(domain.SourceAlertmanager, s.alert(amCritical[2], at)), fate: demoFate{kind: fateRetrying, retries: 2}})
	at = now.Add(-70 * time.Minute)
	s.add(demoEvent{at: at, ep: in, body: demoPayload(domain.SourceAlertmanager, s.alert(amOther[3], at)), fate: demoFate{kind: fateRetrying, retries: 3}})
	at = now.Add(-9 * time.Minute)
	s.add(demoEvent{at: at, ep: in, body: demoPayload(domain.SourceAlertmanager, s.alert(amWatchdog, wdStart))})

	// Staging with auto-detection: mixed senders, the latest alert failed.
	st := s.eps["staging"]
	for i, at := range s.times(5, histFrom, now.Add(-12*time.Hour)) {
		fate := delivered(0)
		if i == 3 {
			fate = delivered(1)
		}
		var body []byte
		switch i % 3 {
		case 0:
			body = demoPayload(domain.SourceGrafana, s.alert(grafanaAlerts[i%len(grafanaAlerts)], at))
		case 1:
			body = demoPayload(domain.SourceAlertmanager, s.alert(pick(amStaging, i), at))
		default:
			body = shiftedFixture("grafana_legacy.json", at)
		}
		ua := "Grafana"
		switch i % 3 {
		case 1:
			ua = "Alertmanager/0.35.1"
		case 2:
			ua = "-" // the legacy Grafana notifier's User-Agent is not claimed
		}
		s.add(demoEvent{at: at, ep: st, body: body, fate: fate, ua: ua})
	}
	at = now.Add(-2*24*time.Hour - 5*time.Hour)
	s.add(demoEvent{at: at, ep: st, body: demoPayload(domain.SourceAlertmanager, s.alert(amStaging[0], at)), fate: demoFate{kind: fateDeadPerm, err: errParse}})
	at = now.Add(-3*time.Hour - 40*time.Minute)
	s.add(demoEvent{at: at, ep: st, body: demoPayload(domain.SourceGrafana, s.alert(grafanaAlerts[1], at)), fate: demoFate{kind: fateExhausted}})
	s.add(demoEvent{at: now.Add(-60 * time.Hour), ep: st, body: demoBodyUnrecognized, expect: demoExpectUnrecognized})
	s.add(demoEvent{at: now.Add(-100 * time.Minute), ep: st, body: []byte(`{"hello": "world"}`), expect: demoExpectUnrecognized})
	s.add(demoEvent{at: now.Add(-37 * time.Hour), ep: st, body: demoBodyInvalid, expect: demoExpectInvalid})

	// Billing: the chat was removed, Telegram answers "chat not found".
	b := s.eps["billing"]
	for i, at := range s.times(3, now.Add(-6*24*time.Hour-12*time.Hour), now.Add(-5*24*time.Hour)) {
		s.add(demoEvent{at: at, ep: b, body: demoPayload(domain.SourceAlertmanager, s.alert(pick(amBilling, i), at)), fate: delivered(0)})
	}
	for i, at := range s.times(4, now.Add(-4*24*time.Hour), now.Add(-3*time.Hour)) {
		s.add(demoEvent{at: at, ep: b, body: demoPayload(domain.SourceAlertmanager, s.alert(pick(amBilling, i+3), at)), fate: demoFate{kind: fateDeadPerm, err: errChatNotFound}})
	}
	at = now.Add(-52 * time.Minute)
	s.add(demoEvent{at: at, ep: b, body: demoPayload(domain.SourceAlertmanager, s.alert(amBilling[0], at)), fate: demoFate{kind: fateDeadPerm, err: errChatNotFound}})

	// Old test endpoint: disabled after a few test alerts.
	o := s.eps["old"]
	for i, at := range s.times(3, now.Add(-6*24*time.Hour), now.Add(-5*24*time.Hour)) {
		s.add(demoEvent{at: at, ep: o, body: demoPayload(domain.SourceAlertmanager, s.alert(pick(amOther, i), at)), fate: delivered(0)})
	}

	// On-call WhatsApp: no device is paired, so everything waits for the connection.
	if w := s.eps["whatsapp"]; w != nil {
		for i, ago := range []time.Duration{175 * time.Minute, 131 * time.Minute, 96 * time.Minute, 41 * time.Minute} {
			at := now.Add(-ago)
			s.add(demoEvent{at: at, ep: w, body: demoPayload(domain.SourceAlertmanager, s.alert(pick(amCritical, i), at)), fate: demoFate{kind: fateWAConnecting}})
		}
	}
}

// firing returns a copy of a without its end time.
func (a demoAlert) firing() demoAlert {
	a.End = time.Time{}
	return a
}
