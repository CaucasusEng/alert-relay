package redisq

import (
	"context"
	"errors"
	"sort"
	"sync"
)

// ErrInjected is the error a Memory client returns while it is set down.
var ErrInjected = errors.New("redisq: injected failure (connection refused)")

// Memory is an in-process Client with the semantics of the Redis one. It backs
// the fast unit tests and can simulate an outage (SetDown) and a flush (Flush).
type Memory struct {
	mu     sync.Mutex
	scores map[string]int64
	down   bool
	closed bool
	calls  map[string]int
}

// NewMemory returns an empty, reachable Memory client.
func NewMemory() *Memory {
	return &Memory{scores: map[string]int64{}, calls: map[string]int{}}
}

var _ Client = (*Memory)(nil)

// SetDown makes every operation fail with ErrInjected (true) or work again.
func (m *Memory) SetDown(down bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.down = down
}

// Flush forgets every member (FLUSHALL).
func (m *Memory) Flush() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.scores)
}

// Score returns the score of id and whether it is present.
func (m *Memory) Score(id string) (int64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.scores[id]
	return s, ok
}

// Len is the number of members.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.scores)
}

// Calls returns how often an operation ("take", "set", "lower", "remove",
// "ping") was attempted, failed attempts included.
func (m *Memory) Calls(op string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls[op]
}

// enter records the call and reports the failure to inject, if any.
func (m *Memory) enter(op string) error {
	m.calls[op]++
	if m.closed {
		return ErrClosed
	}
	if m.down {
		return ErrInjected
	}
	return nil
}

// Take implements Client.
func (m *Memory) Take(_ context.Context, now, visibleAt int64, n int) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.enter("take"); err != nil {
		return nil, err
	}
	type kv struct {
		id    string
		score int64
	}
	var due []kv
	for id, s := range m.scores {
		if s <= now {
			due = append(due, kv{id, s})
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if due[i].score != due[j].score {
			return due[i].score < due[j].score
		}
		return due[i].id < due[j].id
	})
	if n >= 0 && len(due) > n {
		due = due[:n]
	}
	out := make([]string, len(due))
	for i, d := range due {
		out[i] = d.id
		m.scores[d.id] = visibleAt
	}
	return out, nil
}

// Set implements Client.
func (m *Memory) Set(_ context.Context, members []Member) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.enter("set"); err != nil {
		return err
	}
	for _, mb := range members {
		m.scores[mb.ID] = mb.Score
	}
	return nil
}

// Lower implements Client.
func (m *Memory) Lower(_ context.Context, members []Member) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.enter("lower"); err != nil {
		return err
	}
	for _, mb := range members {
		if cur, ok := m.scores[mb.ID]; !ok || mb.Score < cur {
			m.scores[mb.ID] = mb.Score
		}
	}
	return nil
}

// Remove implements Client.
func (m *Memory) Remove(_ context.Context, ids ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.enter("remove"); err != nil {
		return err
	}
	for _, id := range ids {
		delete(m.scores, id)
	}
	return nil
}

// Ping implements Client.
func (m *Memory) Ping(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enter("ping")
}

// Close implements Client.
func (m *Memory) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}
