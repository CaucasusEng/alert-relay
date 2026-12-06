package redisq

import (
	"context"
	"errors"
)

// ErrClosed is returned by a Client after Close.
var ErrClosed = errors.New("redisq: client closed")

// Member is one entry of the due set: a delivery id and its score, the due time
// in unix milliseconds.
type Member struct {
	ID    string
	Score int64
}

// Client is the set of operations the dispatcher needs on the due set. Every
// implementation must make Take atomic: two concurrent Take calls never return
// the same id while its visibility timeout is running.
type Client interface {
	// Take returns up to n ids with score <= now (lowest score first) and, in the
	// same atomic step, moves their score to visibleAt so they are invisible to
	// other Take calls until then.
	Take(ctx context.Context, now, visibleAt int64, n int) ([]string, error)
	// Set inserts the members or overwrites their scores.
	Set(ctx context.Context, members []Member) error
	// Lower inserts missing members and lowers the score of known ones; it never
	// raises a score.
	Lower(ctx context.Context, members []Member) error
	// Remove deletes ids; unknown ids are ignored.
	Remove(ctx context.Context, ids ...string) error
	// Ping checks the connection.
	Ping(ctx context.Context) error
	// Close releases the connection.
	Close() error
}
