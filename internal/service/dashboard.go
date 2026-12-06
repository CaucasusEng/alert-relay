package service

import (
	"context"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// dashboardWindows are the accepted values of the dashboard window and their lengths.
var dashboardWindows = map[string]time.Duration{
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
}

// DefaultDashboardWindow is used when the request names no window.
const DefaultDashboardWindow = "24h"

// DashboardMessages counts the messages created in the window (test messages are left out).
type DashboardMessages struct {
	Total     int64 `json:"total"`
	Delivered int64 `json:"delivered"`
	// Waiting is pending plus leased: queued or being sent.
	Waiting int64 `json:"waiting"`
	// Failed is dead: given up on.
	Failed int64 `json:"failed"`
	// Skipped is muted, suppressed and cancelled: deliberately not sent.
	Skipped int64 `json:"skipped"`
}

// DashboardRequests counts the webhook calls received in the window.
type DashboardRequests struct {
	Total    int64 `json:"total"`
	Accepted int64 `json:"accepted"`
	// Ignored is duplicate, suppressed and muted: understood but not sent on.
	Ignored int64 `json:"ignored"`
	// Rejected is unrecognized, invalid, rate_limited, backpressure and error.
	Rejected int64 `json:"rejected"`
}

// DashboardEndpoints counts the endpoints.
type DashboardEndpoints struct {
	Total   int `json:"total"`
	Enabled int `json:"enabled"`
}

// DashboardAlerts counts the alerts that arrived in the window.
type DashboardAlerts struct {
	Received int64 `json:"received"`
}

// Dashboard is GET /dashboard: the numbers behind the home page.
type Dashboard struct {
	Window      string             `json:"window"`
	Since       string             `json:"since"`
	GeneratedAt string             `json:"generated_at"`
	Messages    DashboardMessages  `json:"messages"`
	Requests    DashboardRequests  `json:"requests"`
	Endpoints   DashboardEndpoints `json:"endpoints"`
	Alerts      DashboardAlerts    `json:"alerts"`
}

// Dashboard counts messages, requests, endpoints and alerts of the last window ("24h", "7d" or
// "30d"; empty means 24h). It runs a handful of grouped count queries, so it stays cheap on a busy relay.
func (s *Service) Dashboard(ctx context.Context, window string) (Dashboard, error) {
	if window == "" {
		window = DefaultDashboardWindow
	}
	length, ok := dashboardWindows[window]
	if !ok {
		return Dashboard{}, ValidationError(map[string]string{"window": "must be 24h, 7d or 30d"})
	}
	now := s.now()
	since := now.Add(-length)
	notTest := false

	byStatus, err := s.d.Store.Outbox().CountByStatus(ctx, store.DeliveryFilter{Since: since, IsTest: &notTest})
	if err != nil {
		return Dashboard{}, Unavailable(err)
	}
	rf := store.RequestFilter{Since: since}
	byOutcome, err := s.d.Store.Requests().CountByOutcome(ctx, rf)
	if err != nil {
		return Dashboard{}, Unavailable(err)
	}
	alerts, err := s.d.Store.Requests().AlertCount(ctx, rf)
	if err != nil {
		return Dashboard{}, Unavailable(err)
	}
	eps, err := s.d.Store.Endpoints().List(ctx, s.d.OwnerID)
	if err != nil {
		return Dashboard{}, Unavailable(err)
	}
	enabled := 0
	for _, ep := range eps {
		if ep.Enabled {
			enabled++
		}
	}
	return Dashboard{
		Window:      window,
		Since:       rfc3339(since),
		GeneratedAt: rfc3339(now),
		Messages: DashboardMessages{
			Total:     sumCounts(byStatus),
			Delivered: byStatus[domain.DeliveryDelivered],
			Waiting:   byStatus[domain.DeliveryPending] + byStatus[domain.DeliveryLeased],
			Failed:    byStatus[domain.DeliveryDead],
			Skipped:   byStatus[domain.DeliveryMuted] + byStatus[domain.DeliverySuppressed] + byStatus[domain.DeliveryCancelled],
		},
		Requests: DashboardRequests{
			Total:    sumCounts(byOutcome),
			Accepted: byOutcome[domain.RequestAccepted],
			Ignored:  byOutcome[domain.RequestDuplicate] + byOutcome[domain.RequestSuppressed] + byOutcome[domain.RequestMuted],
			Rejected: byOutcome[domain.RequestUnrecognized] + byOutcome[domain.RequestInvalid] + byOutcome[domain.RequestRateLimited] +
				byOutcome[domain.RequestBackpressure] + byOutcome[domain.RequestError],
		},
		Endpoints: DashboardEndpoints{Total: len(eps), Enabled: enabled},
		Alerts:    DashboardAlerts{Received: alerts},
	}, nil
}
