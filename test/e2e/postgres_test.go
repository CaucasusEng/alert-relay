package e2e

import "testing"

// The Postgres variants of the main slice scenarios. Each test gets a fresh
// throwaway schema; they skip without Postgres and fail with
// ALERT_RELAY_REQUIRE_PG=1 (see storetest.PostgresDSN).

func TestSlicePostgres_FixturesDeliverTheGoldenMessage(t *testing.T) {
	t.Parallel()
	sliceFixturesDeliverTheGoldenMessage(t, func(t *testing.T) []Tune { return []Tune{Postgres(t)} })
}

func TestSlicePostgres_IdenticalRetryIsADuplicate(t *testing.T) {
	t.Parallel()
	sliceIdenticalRetryIsADuplicate(t, Postgres(t))
}

func TestSlicePostgres_RestartCompletesAPendingDelivery(t *testing.T) {
	t.Parallel()
	sliceRestartCompletesAPendingDelivery(t, Postgres(t))
}

func TestTagsPostgres_EndToEnd(t *testing.T) {
	t.Parallel()
	for _, src := range tagSources {
		t.Run(src.name, func(t *testing.T) {
			t.Parallel()
			sliceTagsEndToEnd(t, src.fixture, Postgres(t))
		})
	}
}
