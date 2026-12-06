package whatsapp

import (
	"context"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// subscriberBuffer is the per-subscriber event buffer.
const subscriberBuffer = 8

// hub fans one pairing session out to any number of subscribers (web tabs and
// the terminal). Publishing never blocks: a subscriber that does not keep up
// loses QR events, but always receives the terminal event. The latest QR is
// kept in memory only, with its expiry, and is cleared on every terminal event.
type hub struct {
	now func() time.Time

	mu       sync.Mutex
	subs     map[*subscriber]struct{}
	latest   *provider.PairingEvent
	latestAt time.Time
	done     bool
	terminal *provider.PairingEvent
}

type subscriber struct {
	ch chan provider.PairingEvent
}

func newHub(now func() time.Time) *hub {
	if now == nil {
		now = time.Now
	}
	return &hub{now: now, subs: make(map[*subscriber]struct{})}
}

// subscribe attaches a subscriber. The channel immediately carries the latest
// unexpired QR (or, for a finished hub, the terminal event) and is closed when
// the hub finishes or ctx is done.
func (h *hub) subscribe(ctx context.Context) <-chan provider.PairingEvent {
	s := &subscriber{ch: make(chan provider.PairingEvent, subscriberBuffer)}
	h.mu.Lock()
	if h.done {
		if h.terminal != nil {
			s.ch <- *h.terminal
		}
		close(s.ch)
		h.mu.Unlock()
		return s.ch
	}
	if ev, ok := h.currentQRLocked(); ok {
		s.ch <- ev
	}
	h.subs[s] = struct{}{}
	h.mu.Unlock()

	go func() {
		<-ctx.Done()
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[s]; ok {
			delete(h.subs, s)
			close(s.ch)
		}
	}()
	return s.ch
}

// currentQR returns the latest QR event with its remaining lifetime.
func (h *hub) currentQR() (provider.PairingEvent, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.currentQRLocked()
}

func (h *hub) currentQRLocked() (provider.PairingEvent, bool) {
	if h.latest == nil {
		return provider.PairingEvent{}, false
	}
	ev := *h.latest
	if ev.ExpiresIn > 0 {
		ev.ExpiresIn -= h.now().Sub(h.latestAt)
		if ev.ExpiresIn <= 0 {
			return provider.PairingEvent{}, false
		}
	}
	return ev, true
}

// publish delivers ev to every subscriber. A QR replaces the cached latest;
// success, timeout and error clear it.
func (h *hub) publish(ev provider.PairingEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return
	}
	terminal := ev.Type != provider.PairingQR
	if terminal {
		h.latest = nil
	} else {
		cp := ev
		h.latest = &cp
		h.latestAt = h.now()
	}
	for s := range h.subs {
		select {
		case s.ch <- ev:
		default:
			if terminal { // never lose the outcome: drop the oldest QR instead
				select {
				case <-s.ch:
				default:
				}
				select {
				case s.ch <- ev:
				default:
				}
			}
		}
	}
}

// finish closes every subscriber channel. It is idempotent. terminal, when
// non-nil, is replayed to late subscribers.
func (h *hub) finish(terminal *provider.PairingEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return
	}
	h.done = true
	h.latest = nil
	h.terminal = terminal
	for s := range h.subs {
		close(s.ch)
		delete(h.subs, s)
	}
}

// qrEvent builds the PairingQR event; the code is also registered with the
// secrets scrubber so a stray log line cannot leak it.
func qrEvent(code string, expires time.Duration) provider.PairingEvent {
	secrets.RegisterSecret(code)
	return provider.PairingEvent{Type: provider.PairingQR, Code: secrets.Secret(code), ExpiresIn: expires}
}
