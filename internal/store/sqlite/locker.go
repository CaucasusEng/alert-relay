package sqlite

import (
	"context"
	"sync"
)

// memLocker is the SQLite store.Locker: named in-process locks. A single
// instance is the documented limit of the SQLite backend, so a process-wide
// mutex map is sufficient.
type memLocker struct {
	mu   sync.Mutex
	held map[string]struct{}
}

func newMemLocker() *memLocker { return &memLocker{held: make(map[string]struct{})} }

// TryLock implements store.Locker. The second TryLock of a name fails until
// the first holder calls release. release is idempotent.
func (l *memLocker) TryLock(ctx context.Context, name string) (func(), bool, error) {
	if err := ctx.Err(); err != nil {
		return func() {}, false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, taken := l.held[name]; taken {
		return func() {}, false, nil
	}
	l.held[name] = struct{}{}
	var once sync.Once
	release := func() {
		once.Do(func() {
			l.mu.Lock()
			delete(l.held, name)
			l.mu.Unlock()
		})
	}
	return release, true, nil
}
