package redisq_test

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/queue/queuetest"
	"github.com/NoobforAl/alert-relay/internal/queue/redisq"
)

func TestMain(m *testing.M) {
	code := m.Run()
	queuetest.ShutdownRedis()
	os.Exit(code)
}

func TestMemoryClient_Contract(t *testing.T) {
	t.Parallel()
	queuetest.RunClientSuite(t, func(*testing.T) redisq.Client { return redisq.NewMemory() })
}

func TestGoRedisClient_Contract(t *testing.T) {
	t.Parallel()
	addr := queuetest.RedisAddr(t)
	queuetest.RunClientSuite(t, func(t *testing.T) redisq.Client {
		c, err := redisq.NewGoRedis(redisq.Options{
			Addr: addr, KeyPrefix: queuetest.UniquePrefix(t),
			DialTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
		})
		require.NoError(t, err)
		return c
	})
}

func TestGoRedisClient_StoresOnlyTheDueSet(t *testing.T) {
	t.Parallel()
	addr := queuetest.RedisAddr(t)
	prefix := queuetest.UniquePrefix(t)
	c, err := redisq.NewGoRedis(redisq.Options{Addr: addr, KeyPrefix: prefix, DialTimeout: time.Second})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	require.NoError(t, c.Set(t.Context(), []redisq.Member{{ID: "d1", Score: 1}, {ID: "d2", Score: 2}}))
	_, err = c.Take(t.Context(), 10, 20, 5)
	require.NoError(t, err)
	assert.Equal(t, []string{prefix + "due"}, queuetest.Keys(t, addr, prefix), "the key layout is exactly <prefix>due")
	assert.EqualValues(t, 2, queuetest.ZCard(t, addr, prefix))
	queuetest.Flush(t, addr, prefix)
	assert.Empty(t, queuetest.Keys(t, addr, prefix))
}

func TestNewGoRedis_RequiresAnAddress(t *testing.T) {
	t.Parallel()
	_, err := redisq.NewGoRedis(redisq.Options{})
	require.Error(t, err)
}

func TestDueKey(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "alert-relay:due", redisq.DueKey("alert-relay:"))
}
