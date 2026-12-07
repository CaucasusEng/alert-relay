package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	// minRateLimitDefer is the shortest deferral after a provider 429.
	minRateLimitDefer = time.Second
	// notConnectedBase and notConnectedCap shape the not-connected deferral:
	// min(cap, base * 2^k) with k consecutive deferrals.
	notConnectedBase = 2 * time.Second
	notConnectedCap  = 60 * time.Second
	// transientDefer is the wait after an infrastructure error (connection
	// lookup failed) that is not the provider's fault.
	transientDefer = 5 * time.Second
	// settleRetries is the number of Settle attempts on a transient store error
	// before the lease is left to expire (which re-sends the message).
	settleRetries = 3
)

// worker consumes claimed rows until the claimer closes the work channel.
func (e *Engine) worker() {
	for d := range e.work {
		e.handle(d)
		// A freed worker slot lets the claimer refill at once instead of waiting
		// for the next tick; without it throughput would be capped at
		// workers per poll interval.
		e.Wake()
	}
}

// attemptInfo describes one attempt for the settlement and the attempt log.
type attemptInfo struct {
	outcome   domain.AttemptOutcome // "" = not recorded
	attemptNo int                   // log position override; 0 = d.Attempts+1
	kind      string                // domain LastErrorKind value
	err       error                 // already sanitized
	code      string
	http      int
	started   time.Time
	dur       time.Duration
}

// handle runs one claimed delivery through the steps.
func (e *Engine) handle(d domain.Delivery) {
	ctx := e.workCtx
	if e.stopping.Load() || ctx.Err() != nil {
		e.release(d, "shutdown before start")
		return
	}
	now := e.d.Now()
	log := e.log.With("delivery_id", d.ID, "endpoint_id", d.EndpointID, "provider", d.Provider)

	// 1. expired
	if expired(d, now) {
		e.settleDead(d, log, "expired", attemptInfo{
			outcome: domain.AttemptExpired, kind: "", err: errors.New("delivery expired (queue.max_age)"), started: now,
		})
		return
	}

	// 2. provider
	p, ok := e.d.Providers.Get(d.Provider)
	if !ok {
		e.settleDead(d, log, "permanent", attemptInfo{
			outcome: domain.AttemptPermanent, kind: "permanent", err: errors.New("provider not registered"), code: "no_provider", started: now,
		})
		return
	}

	// 3. destination and credentials
	dest := provider.Destination{EndpointID: d.EndpointID, ConnectionID: d.ConnectionID, Config: d.Destination}
	if d.ConnectionID != "" {
		conn, err := e.connection(ctx, d.ConnectionID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			e.settleDead(d, log, "permanent", attemptInfo{
				outcome: domain.AttemptPermanent, kind: "permanent", err: errors.New("connection deleted"), code: "no_connection", started: now,
			})
			return
		case err != nil:
			if ctx.Err() != nil {
				e.release(d, "shutdown during connection lookup")
				return
			}
			log.Warn("connection lookup failed", "err", e.d.Sanitize(err))
			e.settleDefer(d, log, now.Add(e.jittered(transientDefer)), attemptInfo{}, "")
			return
		}
		secret, err := e.openSecret(conn)
		if err != nil {
			e.settleDead(d, log, "permanent", attemptInfo{
				outcome: domain.AttemptPermanent, kind: "permanent", err: errors.New("connection secret cannot be decrypted"), code: "secret_open", started: now,
			})
			return
		}
		dest.Secret = secret
	}

	// 4. destination config
	if err := p.ValidateConfig(d.Destination); err != nil {
		e.settleDead(d, log, "permanent", attemptInfo{
			outcome: domain.AttemptPermanent, kind: "permanent", err: fmt.Errorf("invalid destination config: %w", e.d.Sanitize(err)), code: "invalid_config", started: now,
		})
		return
	}

	// 5. per-destination limiter
	var specs []provider.LimitSpec
	if rl, ok := p.(provider.RateLimited); ok {
		specs = rl.RateLimits(dest)
	}
	if len(specs) > 0 {
		wait, cancel := e.d.Limiter.Reserve(specs, now)
		if wait > e.cfg.MaxInlineWait {
			cancel()
			e.settleDefer(d, log, now.Add(wait), attemptInfo{}, "")
			return
		}
		if wait > 0 && !sleepCtx(ctx, wait) {
			cancel()
			e.release(d, "shutdown while waiting for a rate-limit token")
			return
		}
	}

	// 6. send
	started := e.d.Now()
	sendCtx, cancelSend := context.WithTimeout(ctx, e.cfg.SendTimeout)
	res, err := e.safeSend(sendCtx, p, dest, provider.Message{
		Text:       d.Message,
		Dialect:    d.Dialect,
		DeliveryID: d.ID,
		Attempt:    d.Attempts + 1,
		IsTest:     d.IsTest,
	})
	cancelSend()
	dur := e.d.Now().Sub(started)

	if err == nil {
		e.onDelivered(d, log, res, started, dur)
		return
	}
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		e.release(d, "shutdown during send")
		return
	}
	e.onSendError(d, log, err, specs, started, dur)
}

func expired(d domain.Delivery, now time.Time) bool {
	return !d.ExpiresAt.IsZero() && !now.Before(d.ExpiresAt)
}

// safeSend calls Provider.Send and turns a panic into a retryable failure
// (code "panic"). The panic value is dropped: it could echo credentials.
func (e *Engine) safeSend(ctx context.Context, p provider.Provider, dest provider.Destination, msg provider.Message) (res provider.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			e.log.Error("provider panicked", "provider", p.Name(), "delivery_id", msg.DeliveryID, "panic_type", fmt.Sprintf("%T", r))
			res, err = provider.Result{}, provider.Retryable(errors.New("provider panicked"), "panic")
		}
	}()
	return p.Send(ctx, dest, msg)
}

// onDelivered settles a successful send and applies a destination patch.
func (e *Engine) onDelivered(d domain.Delivery, log slogger, res provider.Result, started time.Time, dur time.Duration) {
	now := e.d.Now()
	s := e.settlement(d, store.SettleDelivered, now)
	s.ProviderMessageID = res.ProviderMessageID
	e.fill(d, &s, attemptInfo{outcome: domain.AttemptOK, started: started, dur: dur})
	err := e.settle(s)
	e.d.Metrics.DeliveryDuration(d.Provider, "delivered", dur)
	switch {
	case err == nil:
		e.depth.Add(-1)
		e.d.Metrics.DeliveryResult(d.Provider, "delivered")
		log.Info("delivery delivered", "attempt", d.Attempts+1, "outcome", "ok", "duration_ms", dur.Milliseconds())
	case errors.Is(err, store.ErrLeaseLost):
		log.Warn("lease lost after send", "outcome", "ok")
	default:
		log.Error("settle failed after a successful send; the message may be sent again", "err", e.d.Sanitize(err))
	}

	if len(res.DestinationPatch) > 0 {
		pctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
		defer cancel()
		if perr := e.d.Store.Endpoints().PatchDestination(pctx, d.EndpointID, res.DestinationPatch); perr != nil {
			log.Warn("destination patch failed", "err", e.d.Sanitize(perr))
		}
	}
}

// onSendError maps a failed Send to a settlement per the table.
func (e *Engine) onSendError(d domain.Delivery, log slogger, err error, specs []provider.LimitSpec, started time.Time, dur time.Duration) {
	kind, retryAfter := provider.Classify(err)
	clean := e.d.Sanitize(err)
	info := attemptInfo{err: clean, started: started, dur: dur}
	if se, ok := errors.AsType[*provider.SendError](err); ok {
		info.code, info.http = se.Code, se.HTTPStatus
	}
	e.d.Metrics.DeliveryDuration(d.Provider, resultLabel(kind), dur)
	now := e.d.Now()

	switch kind {
	case provider.KindPermanent:
		info.outcome, info.kind = domain.AttemptPermanent, "permanent"
		e.settleDead(d, log, "permanent", info)

	case provider.KindRateLimited:
		wait := max(retryAfter, minRateLimitDefer)
		until := now.Add(wait)
		for _, sp := range specs {
			e.d.Limiter.Block(sp.Key, until)
		}
		info.outcome, info.kind = domain.AttemptRateLimited, "rate_limited"
		e.settleDefer(d, log, until, info, "rate_limited")

	case provider.KindNotConnected:
		info.outcome, info.kind = domain.AttemptDeferred, "not_connected"
		info.err = clean
		k, attemptNo := e.consecutiveDeferrals(d)
		if attemptNo > 0 {
			info.attemptNo = attemptNo
		}
		base := min(notConnectedCap, notConnectedBase<<min(k, 5))
		e.settleDefer(d, log, now.Add(e.jittered(base)), info, "not_connected")

	default: // provider.KindRetryable
		info.outcome, info.kind = domain.AttemptRetry, "retryable"
		maxAttempts := d.MaxAttempts
		if maxAttempts <= 0 {
			maxAttempts = e.cfg.MaxAttempts
		}
		if d.Attempts+1 >= maxAttempts {
			info.outcome = domain.AttemptExhausted
			e.settleDead(d, log, "exhausted", info)
			return
		}
		delay := max(e.d.Backoff.Delay(d.Attempts+1), retryAfter)
		s := e.settlement(d, store.SettleRetry, now)
		s.NextAttemptAt = now.Add(delay)
		e.fill(d, &s, info)
		e.finish(d, log, s, "retry", info, "delivery will be retried")
		e.d.Metrics.DeliveryRetry(d.Provider)
	}
}

func resultLabel(k provider.ErrorKind) string {
	switch k {
	case provider.KindPermanent:
		return "dead"
	case provider.KindRateLimited, provider.KindNotConnected:
		return "deferred"
	default:
		return "retry"
	}
}

// consecutiveDeferrals counts the deferred attempts at the tail of the attempt
// log (k of the not-connected schedule) and returns the log position of the
// attempt being settled. On a lookup failure it answers 0, 0 and the schedule
// restarts at its base delay.
func (e *Engine) consecutiveDeferrals(d domain.Delivery) (k, attemptNo int) {
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	_, attempts, err := e.d.Store.Outbox().Get(ctx, d.ID)
	if err != nil {
		return 0, 0
	}
	for _, a := range slices.Backward(attempts) {
		if a.Outcome != domain.AttemptDeferred {
			break
		}
		k++
	}
	return k, len(attempts) + 1
}

// jittered spreads d over [0.75d, d) so a cap stays a cap.
func (e *Engine) jittered(d time.Duration) time.Duration {
	return time.Duration(float64(d) * (0.75 + 0.25*e.d.Rand()))
}

// settlement returns a Settlement with the identity fields filled.
func (e *Engine) settlement(d domain.Delivery, kind store.SettleKind, now time.Time) store.Settlement {
	return store.Settlement{DeliveryID: d.ID, LeaseOwner: e.owner, Kind: kind, Now: now}
}

// fill copies the attempt into the settlement. An empty outcome means the
// attempt is not recorded (limiter deferral, release).
func (e *Engine) fill(d domain.Delivery, s *store.Settlement, a attemptInfo) {
	if a.outcome == "" {
		return
	}
	msg := ""
	if a.err != nil {
		msg = truncateError(a.err.Error())
	}
	no := d.Attempts + 1
	if a.attemptNo > 0 {
		no = a.attemptNo
	}
	s.Attempt = domain.Attempt{
		DeliveryID:   d.ID,
		AttemptNo:    no,
		StartedAt:    a.started,
		Duration:     a.dur,
		Outcome:      a.outcome,
		ErrorKind:    a.kind,
		Error:        msg,
		ProviderCode: a.code,
		HTTPStatus:   a.http,
	}
	if a.outcome != domain.AttemptOK {
		s.LastError, s.LastErrorKind = msg, a.kind
	}
}

// settleDead dead-letters d with the given reason.
func (e *Engine) settleDead(d domain.Delivery, log slogger, reason string, a attemptInfo) {
	s := e.settlement(d, store.SettleDead, e.d.Now())
	s.DeadReason = reason
	e.fill(d, &s, a)
	if e.finish(d, log, s, "dead", a, "delivery dead-lettered") {
		e.depth.Add(-1)
		e.d.Metrics.DeadLetter(d.Provider, reason)
	}
}

// settleDefer reschedules d without counting an attempt. A deferral that
// would outlive the row is turned into an expiry. label is the
// attempt-log kind for the metric; "" marks an unrecorded limiter deferral.
func (e *Engine) settleDefer(d domain.Delivery, log slogger, next time.Time, a attemptInfo, label string) {
	now := e.d.Now()
	if expired(d, now) {
		e.settleDead(d, log, "expired", attemptInfo{
			outcome: domain.AttemptExpired, err: errors.New("delivery expired (queue.max_age)"), started: now,
		})
		return
	}
	s := e.settlement(d, store.SettleDefer, now)
	s.NextAttemptAt = next
	e.fill(d, &s, a)
	if label == "" {
		// Limiter wait or infrastructure hiccup: nothing is recorded, nothing is logged above debug.
		if err := e.settle(s); err != nil {
			e.logSettleError(log, err)
			return
		}
		e.d.Metrics.DeliveryResult(d.Provider, "deferred")
		log.Debug("delivery deferred", "next_attempt_at", next)
		return
	}
	e.finish(d, log, s, "deferred", a, "delivery deferred")
}

// finish settles s, then emits the metric and log line of a recorded outcome.
// It reports whether the settlement was applied.
func (e *Engine) finish(d domain.Delivery, log slogger, s store.Settlement, result string, a attemptInfo, msg string) bool {
	if err := e.settle(s); err != nil {
		e.logSettleError(log, err)
		return false
	}
	e.d.Metrics.DeliveryResult(d.Provider, result)
	attrs := []any{"attempt", s.Attempt.AttemptNo, "outcome", string(a.outcome), "duration_ms", a.dur.Milliseconds()}
	if a.err != nil {
		attrs = append(attrs, "err", a.err)
	}
	if a.code != "" {
		attrs = append(attrs, "code", a.code)
	}
	switch result {
	case "dead":
		attrs = append(attrs, "reason", s.DeadReason)
		log.Error(msg, attrs...)
	default:
		log.Warn(msg, append(attrs, "next_attempt_at", s.NextAttemptAt)...)
	}
	return true
}

func (e *Engine) logSettleError(log slogger, err error) {
	if errors.Is(err, store.ErrLeaseLost) {
		log.Warn("lease lost, result dropped")
		return
	}
	log.Error("settle failed", "err", e.d.Sanitize(err))
}

// release returns d to pending without counting an attempt (shutdown).
func (e *Engine) release(d domain.Delivery, why string) {
	s := e.settlement(d, store.SettleRelease, e.d.Now())
	s.NextAttemptAt = s.Now
	if err := e.settle(s); err != nil {
		e.logSettleError(e.log.With("delivery_id", d.ID), err)
		return
	}
	e.log.Debug("delivery released", "delivery_id", d.ID, "reason", why)
}

// settle applies s on a context detached from the worker context, retrying a
// transient store error a few times. ErrLeaseLost is final.
func (e *Engine) settle(s store.Settlement) error {
	var err error
	for i := range settleRetries {
		ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
		err = e.d.Store.Outbox().Settle(ctx, s)
		cancel()
		if err == nil || errors.Is(err, store.ErrLeaseLost) {
			e.afterSettle(s, err)
			return err
		}
		if i < settleRetries-1 {
			time.Sleep(time.Duration(i+1) * 250 * time.Millisecond)
		}
	}
	return err
}

// connection returns the delivery's connection through a 30 s cache.
func (e *Engine) connection(ctx context.Context, id string) (domain.Connection, error) {
	now := e.d.Now()
	e.connMu.Lock()
	c, ok := e.conns[id]
	e.connMu.Unlock()
	if ok && now.Sub(c.fetched) < connCacheTTL {
		return c.conn, nil
	}
	conn, err := e.d.Store.Connections().Get(ctx, id)
	if err != nil {
		return domain.Connection{}, err
	}
	e.connMu.Lock()
	e.conns[id] = cachedConn{conn: conn, fetched: now}
	e.connMu.Unlock()
	return conn, nil
}

// slogger is the logger type of the worker helpers.
type slogger = *slog.Logger

// openSecret decrypts the secret of conn. A connection without a stored
// secret yields the empty secret.
func (e *Engine) openSecret(conn domain.Connection) (secrets.Secret, error) {
	if e.d.OpenSecret != nil {
		return e.d.OpenSecret(conn)
	}
	if len(conn.Secret.Blob) == 0 {
		return "", nil
	}
	if e.d.Box == nil {
		return "", errors.New("queue: no secret box configured")
	}
	plain, err := e.d.Box.Open(conn.Secret.KeyID, conn.Secret.Blob, secrets.SecretAAD("connections", "secret_blob", conn.ID))
	if err != nil {
		return "", fmt.Errorf("open connection secret: %w", err)
	}
	return secrets.Secret(plain), nil
}
