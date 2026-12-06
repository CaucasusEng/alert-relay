package adminauth

import (
	"sync"
	"time"
)

const (
	// knownAddrTTL is how long a successful login keeps its address "known".
	knownAddrTTL = 7 * 24 * time.Hour
	// knownAddrMax bounds the table; only authenticated logins insert, so it is
	// not attacker controlled, but it is bounded anyway.
	knownAddrMax = 4096
)

// knownAddrs remembers client keys (ratelimit.ClientKey) that recently logged
// in successfully. While the login limiters are under pressure, requests from a
// known address are still processed, so an attacker cannot lock the admin out
// of the address they normally use. Memory only: after a restart the first
// login from a new address is subject to the pressure limits.
type knownAddrs struct {
	mu   sync.Mutex
	seen map[string]time.Time // guarded by mu
}

func newKnownAddrs() *knownAddrs { return &knownAddrs{seen: make(map[string]time.Time)} }

func (k *knownAddrs) has(key string, now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	at, ok := k.seen[key]
	if ok && now.Sub(at) > knownAddrTTL {
		delete(k.seen, key)
		return false
	}
	return ok
}

func (k *knownAddrs) add(key string, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.seen[key]; !ok && len(k.seen) >= knownAddrMax {
		// Drop one arbitrary entry (Go randomises map order): O(1), and the
		// table only ever holds addresses that proved the password.
		for victim := range k.seen {
			delete(k.seen, victim)
			break
		}
	}
	k.seen[key] = now
}
