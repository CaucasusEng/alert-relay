package redisq_test

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/queue/queuetest"
	"github.com/NoobforAl/alert-relay/internal/queue/redisq"
)

// aclSetup creates a least-privilege ACL user for prefix on the shared Redis,
// exactly as the README recommends, and removes it afterwards.
func aclSetup(t *testing.T, addr, prefix, user, pass string) {
	t.Helper()
	admin := redis.NewClient(&redis.Options{Addr: addr, DialerRetries: 1, MaxRetries: -1})
	t.Cleanup(func() {
		_ = admin.Do(context.Background(), "ACL", "DELUSER", user).Err()
		_ = admin.Close()
	})
	err := admin.Do(t.Context(), "ACL", "SETUSER", user, "on", ">"+pass, "~"+prefix+"*",
		"+@connection", "+zadd", "+zrem", "+zrangebyscore", "+eval", "+evalsha").Err()
	require.NoError(t, err)
}

func TestGoRedis_WorksWithTheDocumentedLeastPrivilegeACLUser(t *testing.T) {
	t.Parallel()
	addr := queuetest.RedisAddr(t)
	prefix := queuetest.UniquePrefix(t)
	user, pass := "relay-"+prefix[2:len(prefix)-1], "acl-password-canary-0123456789"
	aclSetup(t, addr, prefix, user, pass)

	queuetest.RunClientSuite(t, func(t *testing.T) redisq.Client {
		c, err := redisq.NewGoRedis(redisq.Options{
			// A sub-prefix per client: the ACL pattern covers them all.
			Addr: addr, Username: user, Password: pass, KeyPrefix: prefix + queuetest.UniquePrefix(t),
			DialTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		})
		require.NoError(t, err)
		return c
	})
}

func TestGoRedis_WrongPasswordFailsWithoutEchoingIt(t *testing.T) {
	t.Parallel()
	addr := queuetest.RedisAddr(t)
	prefix := queuetest.UniquePrefix(t)
	user, pass := "relay-"+prefix[2:len(prefix)-1], "right-password-0123456789"
	aclSetup(t, addr, prefix, user, pass)

	const wrong = "wrong-password-canary-0123456789"
	c, err := redisq.NewGoRedis(redisq.Options{Addr: addr, Username: user, Password: wrong, KeyPrefix: prefix, DialTimeout: time.Second})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	err = c.Ping(t.Context())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), wrong, "the client scrubs the password from its errors")
	assert.Contains(t, err.Error(), "WRONGPASS")

	// Through the dispatcher the text is also run through the shared sanitiser.
	d, err := redisq.NewDispatcher(t.Context(), redisq.DispatcherOptions{Client: c, LeaseTimeout: time.Minute, Redact: []string{wrong}})
	require.NoError(t, err)
	assert.False(t, d.Status().Up)
	assert.NotContains(t, d.Status().Detail, wrong)
}

func TestGoRedis_ACLUserCannotTouchOtherKeys(t *testing.T) {
	t.Parallel()
	addr := queuetest.RedisAddr(t)
	prefix := queuetest.UniquePrefix(t)
	user, pass := "relay-"+prefix[2:len(prefix)-1], "acl-password-0123456789"
	aclSetup(t, addr, prefix, user, pass)

	// A client with another prefix is refused: the ACL is the isolation boundary
	// between deployments sharing one Redis.
	c, err := redisq.NewGoRedis(redisq.Options{Addr: addr, Username: user, Password: pass, KeyPrefix: "other-" + prefix, DialTimeout: time.Second})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	err = c.Set(t.Context(), []redisq.Member{{ID: "x", Score: 1}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "NOPERM")
}

func TestGoRedis_TLSWithPrivateCA(t *testing.T) {
	t.Parallel()
	srv := queuetest.StartTLSServer(t)

	run := func(t *testing.T, caFile, serverName string) (redisq.Client, error) {
		t.Helper()
		cfg, err := redisq.TLSConfig(caFile, serverName)
		require.NoError(t, err)
		c, err := redisq.NewGoRedis(redisq.Options{
			Addr: srv.Addr, TLS: cfg, KeyPrefix: queuetest.UniquePrefix(t),
			DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		return c, c.Ping(t.Context())
	}

	t.Run("verified with the CA and the server name", func(t *testing.T) {
		t.Parallel()
		c, err := run(t, srv.CAFile, srv.ServerName)
		require.NoError(t, err)
		require.NoError(t, c.Set(t.Context(), []redisq.Member{{ID: "a", Score: 1}}))
		ids, err := c.Take(t.Context(), 10, 20, 5)
		require.NoError(t, err)
		assert.Equal(t, []string{"a"}, ids)
	})
	t.Run("verified against the address host when no server name is set", func(t *testing.T) {
		t.Parallel()
		_, err := run(t, srv.CAFile, "")
		require.NoError(t, err, "the test certificate also covers the address host (localhost or 127.0.0.1)")
	})
	t.Run("an unknown CA is refused", func(t *testing.T) {
		t.Parallel()
		other := queuetest.StartTLSServer(t) // a different CA
		_, err := run(t, other.CAFile, srv.ServerName)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "certificate")
	})
	t.Run("a wrong server name is refused", func(t *testing.T) {
		t.Parallel()
		_, err := run(t, srv.CAFile, "wrong.example.org")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "certificate")
	})
	t.Run("plain TCP to a TLS port fails", func(t *testing.T) {
		t.Parallel()
		c, err := redisq.NewGoRedis(redisq.Options{Addr: srv.Addr, KeyPrefix: "p:", DialTimeout: time.Second, ReadTimeout: time.Second})
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		require.Error(t, c.Ping(t.Context()))
	})
}

func TestTLSConfig_Errors(t *testing.T) {
	t.Parallel()
	_, err := redisq.TLSConfig("/no/such/ca.pem", "")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "/no/such", "no path details beyond the message")

	cfg, err := redisq.TLSConfig("", "redis.internal")
	require.NoError(t, err)
	assert.Equal(t, "redis.internal", cfg.ServerName)
	assert.GreaterOrEqual(t, int(cfg.MinVersion), 0x0303, "TLS 1.2 or newer")
	assert.False(t, cfg.InsecureSkipVerify)
}
