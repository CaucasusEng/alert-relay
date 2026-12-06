package e2e

import (
	"testing"
)

// The queue.driver=redis variants of the main slice scenarios. They run the very
// same scenario bodies as the local (SQLite) tests with the Redis Tune added.
// Each test gets its own key prefix on the shared test Redis; they skip without
// Redis and fail with ALERT_RELAY_REQUIRE_REDIS=1 (see queuetest.RedisAddr).

func redisTunes(t *testing.T) []Tune { return []Tune{Redis(t)} }

func TestSliceRedis_FixturesDeliverTheGoldenMessage(t *testing.T) {
	t.Parallel()
	sliceFixturesDeliverTheGoldenMessage(t, redisTunes)
}

func TestSliceRedis_IdenticalRetryIsADuplicate(t *testing.T) {
	t.Parallel()
	sliceIdenticalRetryIsADuplicate(t, Redis(t))
}

func TestSliceRedis_TelegramRateLimitDefersWithoutBurningAttempts(t *testing.T) {
	t.Parallel()
	sliceTelegramRateLimitDefers(t, Redis(t))
}

func TestSliceRedis_TelegramServerErrorRetriesWithBackoff(t *testing.T) {
	t.Parallel()
	sliceTelegramServerErrorRetries(t, Redis(t))
}

func TestSliceRedis_TelegramPermanentErrorsDeadLetter(t *testing.T) {
	t.Parallel()
	slicePermanentErrors(t, redisTunes)
}

func TestSliceRedis_TelegramRepeatedFailuresExhaust(t *testing.T) {
	t.Parallel()
	sliceTelegramRepeatedFailuresExhaust(t, Redis(t))
}

func TestSliceRedis_TelegramMarkupRejectedFallsBackToPlainText(t *testing.T) {
	t.Parallel()
	sliceTelegramMarkupFallback(t, Redis(t))
}

func TestSliceRedis_TelegramChatMigrationPatchesTheDestination(t *testing.T) {
	t.Parallel()
	sliceTelegramChatMigration(t, Redis(t))
}

func TestSliceRedis_BackpressureAnswers503WithRetryAfter(t *testing.T) {
	t.Parallel()
	sliceBackpressureAnswers503(t, Redis(t))
}

func TestSliceRedis_ShutdownDrainsAnInflightSend(t *testing.T) {
	t.Parallel()
	sliceShutdownDrainsAnInflightSend(t, Redis(t))
}

func TestSliceRedis_RestartCompletesAPendingDelivery(t *testing.T) {
	t.Parallel()
	sliceRestartCompletesAPendingDelivery(t, Redis(t))
}

func TestSliceRedis_SecretsNeverReachTheLogs(t *testing.T) {
	t.Parallel()
	sliceSecretsNeverReachTheLogs(t, Redis(t))
}
