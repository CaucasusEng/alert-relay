package redisq

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"
)

// takeScript atomically moves up to ARGV[3] due members (score <= ARGV[1]) to
// the visibility score ARGV[2] and returns them. It runs as one unit on the
// server, so concurrent takers (also from other instances) never get the same
// id while its visibility timeout runs.
const takeScript = `
local ids = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, tonumber(ARGV[3]))
for i = 1, #ids do
  redis.call('ZADD', KEYS[1], ARGV[2], ids[i])
end
return ids
`

// Options configures the go-redis client. Password is a secret: it is only ever
// handed to go-redis and never formatted into an error or a log line.
type Options struct {
	Addr         string
	Username     string
	Password     string
	DB           int
	TLS          *tls.Config // nil: plain TCP
	KeyPrefix    string      // the due set lives at KeyPrefix + "due"
	DialTimeout  time.Duration
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
}

// GoRedis is the go-redis implementation of Client.
type GoRedis struct {
	rdb    *redis.Client
	key    string
	take   *redis.Script
	redact string
}

var (
	_           Client = (*GoRedis)(nil)
	silenceOnce sync.Once
)

// DueKey returns the name of the due sorted set for a key prefix.
func DueKey(prefix string) string { return prefix + "due" }

// NewGoRedis builds the client. It does not connect: the first command dials.
func NewGoRedis(o Options) (*GoRedis, error) {
	if o.Addr == "" {
		return nil, errors.New("redisq: address is required")
	}
	// go-redis logs pool and dial errors through the process-wide standard
	// logger, bypassing slog, redaction and the rate limit. The Dispatcher
	// reports every failure itself (sanitised, once per interval), so silence it.
	silenceOnce.Do(func() { redis.SetLogger(&logging.VoidLogger{}) })
	rdb := redis.NewClient(&redis.Options{
		Addr:         o.Addr,
		Username:     o.Username,
		Password:     o.Password,
		DB:           o.DB,
		TLSConfig:    o.TLS,
		DialTimeout:  o.DialTimeout,
		ReadTimeout:  o.ReadTimeout,
		WriteTimeout: o.WriteTimeout,
		// One dial attempt and no command retries: the dispatcher has its own
		// failure handling and must never stall a worker or an ingest request
		// for several timeouts in a row.
		DialerRetries:         1,
		MaxRetries:            -1,
		ContextTimeoutEnabled: true,
		PoolSize:              8,
	})
	return &GoRedis{rdb: rdb, key: DueKey(o.KeyPrefix), take: redis.NewScript(takeScript), redact: o.Password}, nil
}

// Take implements Client.
func (g *GoRedis) Take(ctx context.Context, now, visibleAt int64, n int) ([]string, error) {
	res, err := g.take.Run(ctx, g.rdb, []string{g.key}, strconv.FormatInt(now, 10), strconv.FormatInt(visibleAt, 10), n).StringSlice()
	if err != nil {
		return nil, g.wrap("take", err)
	}
	return res, nil
}

// Set implements Client.
func (g *GoRedis) Set(ctx context.Context, members []Member) error {
	if len(members) == 0 {
		return nil
	}
	if err := g.rdb.ZAdd(ctx, g.key, zs(members)...).Err(); err != nil {
		return g.wrap("set", err)
	}
	return nil
}

// Lower implements Client (ZADD LT: add or lower, never raise).
func (g *GoRedis) Lower(ctx context.Context, members []Member) error {
	if len(members) == 0 {
		return nil
	}
	if err := g.rdb.ZAddArgs(ctx, g.key, redis.ZAddArgs{LT: true, Members: zs(members)}).Err(); err != nil {
		return g.wrap("lower", err)
	}
	return nil
}

// Remove implements Client.
func (g *GoRedis) Remove(ctx context.Context, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	if err := g.rdb.ZRem(ctx, g.key, args...).Err(); err != nil {
		return g.wrap("remove", err)
	}
	return nil
}

// Ping implements Client.
func (g *GoRedis) Ping(ctx context.Context) error {
	if err := g.rdb.Ping(ctx).Err(); err != nil {
		return g.wrap("ping", err)
	}
	return nil
}

// Close implements Client.
func (g *GoRedis) Close() error {
	if err := g.rdb.Close(); err != nil {
		return fmt.Errorf("redisq: close client: %w", err)
	}
	return nil
}

func zs(members []Member) []redis.Z {
	out := make([]redis.Z, len(members))
	for i, m := range members {
		out[i] = redis.Z{Score: float64(m.Score), Member: m.ID}
	}
	return out
}

// wrap names the operation and drops the password from the message: go-redis
// error text can quote server replies and addresses, never the secret, but the
// guarantee is cheap to make explicit.
func (g *GoRedis) wrap(op string, err error) error {
	return fmt.Errorf("redis %s: %w", op, scrubbed{err: err, secret: g.redact})
}

// scrubbed hides a secret in an error message while keeping the chain intact.
type scrubbed struct {
	err    error
	secret string
}

func (s scrubbed) Error() string { return redactString(s.err.Error(), s.secret) }
func (s scrubbed) Unwrap() error { return s.err }

// TLSConfig builds the client TLS configuration of queue.redis.tls.*: TLS 1.2
// or newer, the system roots or the PEM bundle in caFile, and serverName for
// verification when the address is an IP or an alias.
func TLSConfig(caFile, serverName string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName}
	if caFile != "" {
		pem, err := os.ReadFile(caFile) // #nosec G304 -- operator-provided path
		if err != nil {
			return nil, errors.New("redisq: cannot read the CA file")
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("redisq: the CA file contains no PEM certificate")
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}
