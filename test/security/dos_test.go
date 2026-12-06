package security

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/testutil"
	"github.com/NoobforAl/alert-relay/test/e2e"
)

// Load shedding on the ingest path.

func uniqueBody(t *testing.T, n int) []byte {
	t.Helper()
	return bytes.ReplaceAll(amBody(t), []byte("7a3c91d5e02b48f6"), []byte(fmt.Sprintf("%016x", 0xa000+n)))
}

// there is no per-endpoint rate limit. A burst of valid authenticated
// alerts from one client to one endpoint is accepted in full; only queue
// backpressure (below) may shed it.
func TestValidAlertBurstIsNeverRateLimited(t *testing.T) {
	env := startEnv(t)
	const n = 2000
	for i := range n {
		r := env.Send(e2e.Webhook{Body: uniqueBody(t, i)})
		require.Equal(t, http.StatusAccepted, r.Status, "alert %d: %s", i, r.String())
	}
}

func TestQueueBackpressureSheds(t *testing.T) {
	env := startEnv(t, func(c *config.Config) { c.Queue.MaxDepth = 10 })
	steps := make([]testutil.TelegramStep, 40)
	for i := range steps {
		steps[i] = testutil.TGRateLimited(3600) // every send is deferred: the backlog only grows
	}
	env.TG.Script(steps...)
	var accepted, shed int
	for i := range 30 {
		r := env.Send(e2e.Webhook{Body: uniqueBody(t, 100+i)})
		switch r.Status {
		case http.StatusAccepted:
			accepted++
		case http.StatusServiceUnavailable:
			shed++
			assert.NotEmpty(t, r.Header.Get("Retry-After"))
		default:
			t.Fatalf("unexpected status %d: %s", r.Status, r.String())
		}
		time.Sleep(60 * time.Millisecond) // let the queue stats refresh
	}
	t.Logf("accepted=%d shed=%d (max_depth=10)", accepted, shed)
	assert.Positive(t, shed, "a full queue answers 503 + Retry-After instead of growing without bound")
	assert.LessOrEqual(t, accepted, 10+5, "the backlog stays near max_depth")
}
