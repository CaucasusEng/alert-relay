package queue

// size reports the number of live buckets. Only the tests use it.
func (l *KeyedLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
