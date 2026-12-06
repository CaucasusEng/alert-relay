package queuetest

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Environment variables and constants of the Redis harness (the Postgres
// harness of storetest is the model).
const (
	// EnvRedisAddr names an existing Redis server (host:port) to test against.
	// The tests never flush it: every test uses its own random key prefix.
	// Tests that stop Redis (chaos) always start their own container instead.
	EnvRedisAddr = "ALERT_RELAY_TEST_REDIS_ADDR"
	// EnvRequireRedis, when "1", turns "no Redis available" from a skip into a
	// failure (CI sets it so the Redis jobs cannot silently skip).
	EnvRequireRedis = "ALERT_RELAY_REQUIRE_REDIS"
	// RedisImage is the container image used when EnvRedisAddr is unset. The
	// deploy/docker-compose.yml pins the same tag by digest.
	RedisImage = "redis:7-alpine"
	// SkipMessage is the skip text when neither an address nor Docker is available.
	SkipMessage = "no Redis: set ALERT_RELAY_TEST_REDIS_ADDR or start Docker"
)

// redisShared is the process-wide Redis: the address from the environment, or
// one container started on first use and reused by every test of the process.
var redisShared struct {
	once      sync.Once
	addr      string
	reason    string
	container testcontainers.Container
}

// RedisRequired reports whether ALERT_RELAY_REQUIRE_REDIS=1.
func RedisRequired() bool { return os.Getenv(EnvRequireRedis) == "1" }

// RedisAddr returns the address of the shared Redis, starting a container on
// first use. The test skips when Redis is unavailable, and fails instead with
// ALERT_RELAY_REQUIRE_REDIS=1. Isolate tests with UniquePrefix, never FLUSHALL.
func RedisAddr(t testing.TB) string {
	t.Helper()
	addr, reason := sharedRedis()
	if addr == "" {
		unavailable(t, reason)
	}
	return addr
}

// ShutdownRedis terminates the shared container, if one was started. Call it
// from TestMain after m.Run(); it is optional because Ryuk reaps the container
// when the test process exits.
func ShutdownRedis() {
	if redisShared.container == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = redisShared.container.Terminate(ctx)
	redisShared.container = nil
}

// UniquePrefix returns a key prefix no other test uses.
func UniquePrefix(t testing.TB) string {
	t.Helper()
	return "t-" + domain.NewID() + ":"
}

func unavailable(t testing.TB, reason string) {
	t.Helper()
	if RedisRequired() {
		t.Fatalf("Redis is required (%s=1) but unavailable: %s", EnvRequireRedis, reason)
	}
	t.Skip(reason)
}

func sharedRedis() (addr, reason string) {
	redisShared.once.Do(func() {
		if v := os.Getenv(EnvRedisAddr); v != "" {
			redisShared.addr = v
			return
		}
		ctr, hostPort, err := startRedisContainer(0)
		if err != nil {
			redisShared.reason = fmt.Sprintf("%s (%v)", SkipMessage, err)
			return
		}
		redisShared.container, redisShared.addr = ctr, hostPort
	})
	return redisShared.addr, redisShared.reason
}

// startRedisContainer starts redis:7-alpine if the Docker daemon is healthy.
// With hostPort 0 Docker picks the published port; a fixed hostPort keeps the
// address stable across stop and start (the chaos tests).
func startRedisContainer(hostPort int) (testcontainers.Container, string, error) {
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		return nil, "", fmt.Errorf("docker provider: %w", err)
	}
	defer func() { _ = provider.Close() }()
	hctx, hcancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer hcancel()
	if err := provider.Health(hctx); err != nil {
		return nil, "", fmt.Errorf("docker is not healthy: %w", err)
	}

	port := "6379/tcp"
	var pin func(*container.HostConfig)
	if hostPort != 0 {
		pin = func(hc *container.HostConfig) {
			hc.PortBindings = network.PortMap{
				network.MustParsePort(port): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: strconv.Itoa(hostPort)}},
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Image:              RedisImage,
		ExposedPorts:       []string{port},
		HostConfigModifier: pin,
		// No persistence: a restarted container comes back empty, like a flushed Redis.
		Cmd:        []string{"redis-server", "--save", "", "--appendonly", "no"},
		WaitingFor: wait.ForLog("Ready to accept connections").WithStartupTimeout(2 * time.Minute),
		Started:    true,
	})
	if err != nil {
		if ctr != nil {
			_ = ctr.Terminate(context.Background())
		}
		return nil, "", fmt.Errorf("start %s: %w", RedisImage, err)
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		_ = ctr.Terminate(context.Background())
		return nil, "", fmt.Errorf("container host: %w", err)
	}
	mapped, err := ctr.MappedPort(ctx, port)
	if err != nil {
		_ = ctr.Terminate(context.Background())
		return nil, "", fmt.Errorf("container port: %w", err)
	}
	return ctr, net.JoinHostPort(host, mapped.Port()), nil
}

// Server is a dedicated Redis container that the test may stop and start. It
// always owns its container (never the shared one, never one named by
// EnvRedisAddr), so stopping it cannot disturb other tests.
type Server struct {
	// Addr is the stable host:port of the container.
	Addr string

	t   testing.TB
	ctr testcontainers.Container
}

// StartServer starts a dedicated Redis container for chaos tests and registers
// its removal with t.Cleanup. The test skips without Docker, and fails with
// ALERT_RELAY_REQUIRE_REDIS=1.
func StartServer(t testing.TB) *Server {
	t.Helper()
	hostPort, err := freePort()
	if err != nil {
		t.Fatalf("pick a free port: %v", err)
	}
	ctr, addr, err := startRedisContainer(hostPort)
	if err != nil {
		unavailable(t, fmt.Sprintf("%s (%v)", SkipMessage, err))
	}
	s := &Server{Addr: addr, t: t, ctr: ctr}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = ctr.Terminate(ctx)
	})
	return s
}

// Stop stops the container (Redis becomes unreachable and loses its data).
func (s *Server) Stop() {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	timeout := 5 * time.Second
	if err := s.ctr.Stop(ctx, &timeout); err != nil {
		s.t.Fatalf("stop redis container: %v", err)
	}
}

// Start starts the stopped container again on the same address.
func (s *Server) Start() {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := s.ctr.Start(ctx); err != nil {
		s.t.Fatalf("start redis container: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		c := redis.NewClient(&redis.Options{Addr: s.Addr, DialerRetries: 1, MaxRetries: -1, DialTimeout: time.Second})
		err := c.Ping(ctx).Err()
		_ = c.Close()
		if err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.t.Fatalf("redis did not answer on %s after the restart", s.Addr)
}

// freePort asks the OS for a free TCP port on loopback.
func freePort() (int, error) {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// ZCard returns the number of ids in the due set of prefix on the Redis at addr
// (an assertion helper: what Redis stores is only ids and due times).
func ZCard(t testing.TB, addr, prefix string) int64 {
	t.Helper()
	c := redis.NewClient(&redis.Options{Addr: addr, DialerRetries: 1, MaxRetries: -1})
	defer func() { _ = c.Close() }()
	n, err := c.ZCard(context.Background(), prefix+"due").Result()
	if err != nil {
		t.Fatalf("ZCARD: %v", err)
	}
	return n
}

// Keys lists every key under prefix on the Redis at addr.
func Keys(t testing.TB, addr, prefix string) []string {
	t.Helper()
	c := redis.NewClient(&redis.Options{Addr: addr, DialerRetries: 1, MaxRetries: -1})
	defer func() { _ = c.Close() }()
	keys, err := c.Keys(context.Background(), prefix+"*").Result()
	if err != nil {
		t.Fatalf("KEYS: %v", err)
	}
	return keys
}

// Flush deletes every key under prefix (a prefix-scoped FLUSHALL for the shared
// Redis).
func Flush(t testing.TB, addr, prefix string) {
	t.Helper()
	c := redis.NewClient(&redis.Options{Addr: addr, DialerRetries: 1, MaxRetries: -1})
	defer func() { _ = c.Close() }()
	keys, err := c.Keys(context.Background(), prefix+"*").Result()
	if err != nil {
		t.Fatalf("KEYS: %v", err)
	}
	if len(keys) > 0 {
		if err := c.Del(context.Background(), keys...).Err(); err != nil {
			t.Fatalf("DEL: %v", err)
		}
	}
}
