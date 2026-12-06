package webtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type listBody struct {
	Items []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"items"`
	NextCursor string `json:"next_cursor"`
	Total      int    `json:"total"`
}

func getList(t *testing.T, s *Server, query string) (int, listBody) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.listDeliveries(rec, httptest.NewRequest(http.MethodGet, "/api/v1/deliveries?"+query, nil))
	var b listBody
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &b))
	}
	return rec.Code, b
}

// The fake must page like the real API, or the browser tests prove nothing about paging.
func TestFake_DeliveryPaging(t *testing.T) {
	t.Parallel()
	s := New(Options{})
	s.Seed()
	s.SeedBulk(58) // 60 messages in all

	seen := map[string]bool{}
	cursor, pages := "", 0
	for {
		code, b := getList(t, s, "limit=25&cursor="+cursor)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, 60, b.Total, "total ignores limit and cursor")
		for _, it := range b.Items {
			assert.False(t, seen[it.ID], "a row appears on one page only")
			seen[it.ID] = true
		}
		pages++
		if b.NextCursor == "" {
			assert.LessOrEqual(t, len(b.Items), 25)
			break
		}
		assert.Len(t, b.Items, 25, "full pages until the last")
		cursor = b.NextCursor
	}
	assert.Equal(t, 3, pages)
	assert.Len(t, seen, 60)
}

func TestFake_DeliveryFiltersAndLimits(t *testing.T) {
	t.Parallel()
	s := New(Options{})
	s.Seed()
	s.SeedBulk(40)

	_, dead := getList(t, s, "status=dead&limit=3")
	assert.Len(t, dead.Items, 3)
	assert.Greater(t, dead.Total, 3, "total counts every match")
	for _, it := range dead.Items {
		assert.Equal(t, "dead", it.Status)
	}
	_, all := getList(t, s, "")
	assert.Equal(t, 42, all.Total)
	assert.Empty(t, all.NextCursor, "default limit 50 fits all")

	code, _ := getList(t, s, "limit=0")
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	code, _ = getList(t, s, "cursor=not-a-cursor")
	assert.Equal(t, http.StatusUnprocessableEntity, code)
}

func TestFake_DashboardWindows(t *testing.T) {
	t.Parallel()
	s := New(Options{})
	s.Seed()
	s.SeedBulk(100)
	count := func(win string) (int, int) {
		rec := httptest.NewRecorder()
		s.dashboard(rec, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard?window="+win, nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var d struct {
			Messages struct{ Total, Failed int }
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &d))
		return d.Messages.Total, d.Messages.Failed
	}
	day, _ := count("24h")
	week, _ := count("7d")
	assert.Less(t, day, week, "a longer window sees more messages")
	assert.Positive(t, day)

	rec := httptest.NewRecorder()
	s.dashboard(rec, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard?window=1y", nil))
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
}
