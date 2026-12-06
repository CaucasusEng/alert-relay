package security

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
)

// Regression: the WhatsApp pairing SSE stream re-validates its admin
// session every poll tick (about 1 s) and ends with a final "closed" event once
// the session is gone (logout here; expiry, idle timeout and password change
// take the same path).
func TestSSEClosesAfterLogout(t *testing.T) {
	env := startEnv(t, func(c *config.Config) { c.WhatsApp.Enabled = true })
	s := login(t, env, "admin", "dev-password", nil)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.BaseURL()+"/api/v1/whatsapp/events", nil)
	require.NoError(t, err)
	req.Header.Set("Cookie", s.cookie.Name+"="+s.cookie.Value)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, 200, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))

	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	waitFor := func(prefix string, d time.Duration) bool {
		timer := time.After(d)
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					return false
				}
				if strings.HasPrefix(l, prefix) {
					return true
				}
			case <-timer:
				return false
			}
		}
	}
	require.True(t, waitFor("event: status", 5*time.Second), "stream opened with a status frame")

	out := s.api(t, http.MethodPost, "/api/v1/auth/logout", "{}", nil)
	require.Less(t, out.Status, 300)
	require.Equal(t, 401, s.api(t, http.MethodGet, "/api/v1/whatsapp/status", "", nil).Status, "the session is dead for new requests")

	assert.True(t, waitFor("event: closed", 5*time.Second), "the stream is closed with a final closed event")
	select {
	case _, ok := <-lines:
		if ok { // only the closed event's data line and blank line may follow
			for range lines {
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream was not closed after the closed event")
	}
}
