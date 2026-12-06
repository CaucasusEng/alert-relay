package testutil

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
)

// Compile-time proof that FakeProvider implements every provider capability the
// e2e and queue tests rely on.
var (
	_ provider.Provider    = (*FakeProvider)(nil)
	_ provider.Lifecycle   = (*FakeProvider)(nil)
	_ provider.Pairing     = (*FakeProvider)(nil)
	_ provider.RateLimited = (*FakeProvider)(nil)
)

// SendStep is one scripted outcome of FakeProvider.Send.
type SendStep struct {
	// Result is returned when Err is nil.
	Result provider.Result
	// Err is returned from Send. Build it with provider.Retryable, Permanent,
	// RateLimitedErr or NotConnected (or use the Step helpers below).
	Err error
	// Block, when non-nil, makes Send wait until it is closed (or ctx is done)
	// before answering. Use it to hold a delivery in flight.
	Block <-chan struct{}
}

// StepOK is a successful send with the given provider message id.
func StepOK(messageID string) SendStep {
	return SendStep{Result: provider.Result{ProviderMessageID: messageID}}
}

// StepRetryable is a counted, retryable failure.
func StepRetryable(msg string) SendStep {
	return SendStep{Err: provider.Retryable(errors.New(msg), "fake_5xx")}
}

// StepPermanent is a failure that dead-letters the delivery.
func StepPermanent(msg string) SendStep {
	return SendStep{Err: provider.Permanent(errors.New(msg), "fake_403")}
}

// StepRateLimited is a provider throttle (not counted) with the given wait.
func StepRateLimited(after time.Duration) SendStep {
	return SendStep{Err: provider.RateLimitedErr(after, errors.New("rate limited"), "fake_429")}
}

// StepNotConnected is the typed not-connected failure (deferral, not counted).
func StepNotConnected(reason string) SendStep {
	return SendStep{Err: provider.NotConnected(reason)}
}

// SendCall is one recorded Send invocation.
type SendCall struct {
	Dest provider.Destination
	Msg  provider.Message
	At   time.Time
}

// FakeProvider is a scriptable provider.Provider that also implements
// Lifecycle, Pairing and RateLimited, with call recording on every method. It
// is safe for concurrent use. The zero value is not usable; call
// NewFakeProvider.
type FakeProvider struct {
	mu   sync.Mutex
	name string

	maxLen   int
	template func(domain.SourceKind) string
	escape   func(string) string
	validate func(json.RawMessage) error
	now      func() time.Time

	script  []SendStep
	def     SendStep
	calls   []SendCall
	changed chan struct{} // closed and replaced on every recorded Send

	// Lifecycle.
	status            provider.ProviderStatus
	startErr, stopErr error
	starts, stops     int
	// Pairing.
	pairingEvents []provider.PairingEvent
	pairingErr    error
	logoutErr     error
	pairStarts    int
	logouts       int
	// RateLimited.
	limits      []provider.LimitSpec
	limitCalls  []provider.Destination
	validations []json.RawMessage
}

// NewFakeProvider returns a provider named name that succeeds on every Send
// until scripted otherwise. Defaults: 4096-unit messages, identity Escape, a
// template "fake:<source>", ValidateConfig accepting any JSON object, state
// "connected".
func NewFakeProvider(name string) *FakeProvider {
	return &FakeProvider{
		name:    name,
		maxLen:  4096,
		now:     time.Now,
		changed: make(chan struct{}),
		def:     StepOK("fake-msg"),
		template: func(s domain.SourceKind) string {
			return "fake:" + string(s)
		},
		escape: func(s string) string { return s },
		validate: func(cfg json.RawMessage) error {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(cfg, &obj); err != nil {
				return fmt.Errorf("destination config must be a JSON object: %w", err)
			}
			return nil
		},
		status: provider.ProviderStatus{State: string(domain.WAConnected), Detail: "fake"},
	}
}

// SetClock sets the clock used to timestamp recorded calls (default time.Now).
func (f *FakeProvider) SetClock(now func() time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = now
}

// SetMaxMessageLength sets the value MaxMessageLength returns.
func (f *FakeProvider) SetMaxMessageLength(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.maxLen = n
}

// SetEscape replaces the Escape function.
func (f *FakeProvider) SetEscape(fn func(string) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.escape = fn
}

// SetValidator replaces ValidateConfig.
func (f *FakeProvider) SetValidator(fn func(json.RawMessage) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.validate = fn
}

// SetDefaultTemplate replaces DefaultTemplate.
func (f *FakeProvider) SetDefaultTemplate(fn func(domain.SourceKind) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.template = fn
}

// Script appends scripted Send outcomes, consumed first-in first-out.
func (f *FakeProvider) Script(steps ...SendStep) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script = append(f.script, steps...)
}

// SetDefault sets the outcome used once the script is exhausted.
func (f *FakeProvider) SetDefault(step SendStep) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.def = step
}

// Calls returns a copy of the recorded Send calls in order.
func (f *FakeProvider) Calls() []SendCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SendCall(nil), f.calls...)
}

// CallCount returns the number of recorded Send calls.
func (f *FakeProvider) CallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// Texts returns the message text of every recorded Send, in order.
func (f *FakeProvider) Texts() []string {
	calls := f.Calls()
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.Msg.Text
	}
	return out
}

// WaitForCalls blocks until at least n Send calls were recorded or ctx is done
// (no polling and no sleeping: it waits on a notification channel).
func (f *FakeProvider) WaitForCalls(ctx context.Context, n int) error {
	for {
		f.mu.Lock()
		if len(f.calls) >= n {
			f.mu.Unlock()
			return nil
		}
		ch := f.changed
		f.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return fmt.Errorf("waiting for %d sends, got %d: %w", n, f.CallCount(), ctx.Err())
		}
	}
}

// Reset clears recorded calls, the script and every counter (not the config).
func (f *FakeProvider) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script, f.calls, f.limitCalls, f.validations = nil, nil, nil, nil
	f.starts, f.stops, f.pairStarts, f.logouts = 0, 0, 0, 0
}

// Name implements provider.Provider.
func (f *FakeProvider) Name() string { return f.name }

// ValidateConfig implements provider.Provider and records the config.
func (f *FakeProvider) ValidateConfig(cfg json.RawMessage) error {
	f.mu.Lock()
	f.validations = append(f.validations, append(json.RawMessage(nil), cfg...))
	fn := f.validate
	f.mu.Unlock()
	return fn(cfg)
}

// Validated returns every config ValidateConfig saw.
func (f *FakeProvider) Validated() []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]json.RawMessage(nil), f.validations...)
}

// DefaultTemplate implements provider.Provider.
func (f *FakeProvider) DefaultTemplate(source domain.SourceKind) string {
	f.mu.Lock()
	fn := f.template
	f.mu.Unlock()
	return fn(source)
}

// MaxMessageLength implements provider.Provider.
func (f *FakeProvider) MaxMessageLength() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxLen
}

// Escape implements provider.Provider.
func (f *FakeProvider) Escape(text string) string {
	f.mu.Lock()
	fn := f.escape
	f.mu.Unlock()
	return fn(text)
}

// Send implements provider.Provider: it records the call, then plays the next
// scripted step (or the default).
func (f *FakeProvider) Send(ctx context.Context, dest provider.Destination, msg provider.Message) (provider.Result, error) {
	f.mu.Lock()
	step := f.def
	if len(f.script) > 0 {
		step = f.script[0]
		f.script = f.script[1:]
	}
	f.calls = append(f.calls, SendCall{Dest: dest, Msg: msg, At: f.now()})
	close(f.changed)
	f.changed = make(chan struct{})
	f.mu.Unlock()

	if step.Block != nil {
		select {
		case <-step.Block:
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return provider.Result{}, err
	}
	if step.Err != nil {
		return provider.Result{}, step.Err
	}
	return step.Result, nil
}

// SetStatus sets what Status returns.
func (f *FakeProvider) SetStatus(s provider.ProviderStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = s
}

// SetLifecycleErrors makes Start and Stop return the given errors.
func (f *FakeProvider) SetLifecycleErrors(start, stop error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startErr, f.stopErr = start, stop
}

// Start implements provider.Lifecycle.
func (f *FakeProvider) Start(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	return f.startErr
}

// Stop implements provider.Lifecycle.
func (f *FakeProvider) Stop(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	return f.stopErr
}

// Status implements provider.Lifecycle.
func (f *FakeProvider) Status() provider.ProviderStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

// LifecycleCalls returns how often Start and Stop were called.
func (f *FakeProvider) LifecycleCalls() (starts, stops int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts, f.stops
}

// SetPairing scripts StartPairing: the events are delivered in order on a
// buffered channel that is closed after the last one; err, when non-nil, is
// returned by StartPairing instead.
func (f *FakeProvider) SetPairing(events []provider.PairingEvent, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pairingEvents, f.pairingErr = events, err
}

// SetLogoutError makes Logout return err.
func (f *FakeProvider) SetLogoutError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logoutErr = err
}

// StartPairing implements provider.Pairing.
func (f *FakeProvider) StartPairing(context.Context) (<-chan provider.PairingEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pairStarts++
	if f.pairingErr != nil {
		return nil, f.pairingErr
	}
	ch := make(chan provider.PairingEvent, len(f.pairingEvents))
	for _, ev := range f.pairingEvents {
		ch <- ev
	}
	close(ch)
	return ch, nil
}

// Logout implements provider.Pairing; on success the status becomes logged_out.
func (f *FakeProvider) Logout(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logouts++
	if f.logoutErr != nil {
		return f.logoutErr
	}
	f.status = provider.ProviderStatus{State: string(domain.WALoggedOut), Detail: "logged out", Since: f.now()}
	return nil
}

// PairingCalls returns how often StartPairing and Logout were called.
func (f *FakeProvider) PairingCalls() (starts, logouts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pairStarts, f.logouts
}

// SetRateLimits sets the buckets RateLimits returns.
func (f *FakeProvider) SetRateLimits(specs ...provider.LimitSpec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = specs
}

// RateLimits implements provider.RateLimited and records the destination.
func (f *FakeProvider) RateLimits(dest provider.Destination) []provider.LimitSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limitCalls = append(f.limitCalls, dest)
	return append([]provider.LimitSpec(nil), f.limits...)
}

// RateLimitCalls returns the destinations RateLimits was asked about.
func (f *FakeProvider) RateLimitCalls() []provider.Destination {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]provider.Destination(nil), f.limitCalls...)
}
