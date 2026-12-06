package queuetest_test

import (
	"os"
	"testing"

	"github.com/NoobforAl/alert-relay/internal/queue/queuetest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	queuetest.ShutdownRedis()
	os.Exit(code)
}

func TestContract_Local(t *testing.T)       { queuetest.RunContract(t, queuetest.LocalBackend()) }
func TestContract_RedisMemory(t *testing.T) { queuetest.RunContract(t, queuetest.MemoryBackend()) }
func TestContract_RedisReal(t *testing.T)   { queuetest.RunContract(t, queuetest.RedisBackend()) }

func TestChaos_RedisMemory(t *testing.T) { queuetest.RunChaos(t, queuetest.MemoryBackend()) }
func TestChaos_RedisContainer(t *testing.T) {
	queuetest.RunChaos(t, queuetest.ServerBackend())
}
