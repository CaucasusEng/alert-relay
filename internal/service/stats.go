package service

import (
	"context"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	statsWindow   = 24 * time.Hour
	statsPageSize = 200
	// statsMaxPages caps the rows scanned per query (statsMaxPages * statsPageSize),
	// so a very busy relay shows counts that saturate instead of slowing the list.
	statsMaxPages = 5
)

// EndpointStats is the per-endpoint summary shown in the endpoint list. It is
// derived from the delivery and request logs of the last 24 hours with a
// bounded number of queries per call (see statsFor), so on a very busy relay
// the counters saturate at the scan cap.
type EndpointStats struct {
	// LastRequestAt is the newest authenticated request, or null when none is
	// among the newest rows scanned.
	LastRequestAt *string `json:"last_request_at"`
	// Delivered24h and Dead24h count deliveries created in the last 24 hours.
	Delivered24h int `json:"delivered_24h"`
	Dead24h      int `json:"dead_24h"`
	// Pending counts deliveries waiting to be sent (any age).
	Pending int `json:"pending"`
	// LastDeliveryStatus is the status of the newest delivery of the last 24
	// hours, "" when there is none.
	LastDeliveryStatus string `json:"last_delivery_status"`
}

// statsFor computes the stats of eps with three grouped scans, independent of
// the number of endpoints: deliveries of the last 24 hours, pending deliveries
// and the newest requests. With one endpoint the scans are filtered to it, so
// the single-endpoint view is exact up to the cap.
func (s *Service) statsFor(ctx context.Context, eps []domain.Endpoint) (map[string]EndpointStats, error) {
	out := make(map[string]EndpointStats, len(eps))
	want := make(map[string]struct{}, len(eps))
	for _, ep := range eps {
		out[ep.ID] = EndpointStats{}
		want[ep.ID] = struct{}{}
	}
	if len(eps) == 0 {
		return out, nil
	}
	only := ""
	if len(eps) == 1 {
		only = eps[0].ID
	}
	now := s.now()

	err := scanDeliveries(ctx, s.d.Store.Outbox(), store.DeliveryFilter{EndpointID: only, Since: now.Add(-statsWindow)}, func(d domain.Delivery) {
		if _, ok := want[d.EndpointID]; !ok {
			return
		}
		st := out[d.EndpointID]
		if st.LastDeliveryStatus == "" {
			st.LastDeliveryStatus = string(d.Status)
		}
		switch d.Status {
		case domain.DeliveryDelivered:
			st.Delivered24h++
		case domain.DeliveryDead:
			st.Dead24h++
		}
		out[d.EndpointID] = st
	})
	if err != nil {
		return nil, Unavailable(err)
	}
	err = scanDeliveries(ctx, s.d.Store.Outbox(), store.DeliveryFilter{EndpointID: only, Status: []domain.DeliveryStatus{domain.DeliveryPending}}, func(d domain.Delivery) {
		if _, ok := want[d.EndpointID]; ok {
			st := out[d.EndpointID]
			st.Pending++
			out[d.EndpointID] = st
		}
	})
	if err != nil {
		return nil, Unavailable(err)
	}
	// Newest requests: one page is enough to date the busy endpoints; an idle
	// endpoint further back shows null.
	page, err := s.d.Store.Requests().List(ctx, store.RequestFilter{EndpointID: only}, store.Page{Limit: statsPageSize})
	if err != nil {
		return nil, Unavailable(err)
	}
	for _, r := range page.Items {
		if _, ok := want[r.EndpointID]; !ok {
			continue
		}
		if st := out[r.EndpointID]; st.LastRequestAt == nil {
			st.LastRequestAt = rfc3339Ptr(r.ReceivedAt)
			out[r.EndpointID] = st
		}
	}
	return out, nil
}

func scanDeliveries(ctx context.Context, repo store.OutboxRepo, f store.DeliveryFilter, fn func(domain.Delivery)) error {
	cursor := ""
	for range statsMaxPages {
		res, err := repo.List(ctx, f, store.Page{Limit: statsPageSize, Cursor: cursor})
		if err != nil {
			return err
		}
		for _, d := range res.Items {
			fn(d)
		}
		if res.NextCursor == "" {
			return nil
		}
		cursor = res.NextCursor
	}
	return nil
}
