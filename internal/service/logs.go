package service

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const messagePreviewRunes = 200

// Page is the generic keyset page of list responses.
type Page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
}

// CountedPage is a keyset page that also says how many rows match the filters in all (ignoring the
// limit and the cursor), so a screen can show "26 to 50 of 240".
type CountedPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
	Total      int64  `json:"total"`
}

// ListParams are the raw query parameters shared by the log listings.
type ListParams struct {
	EndpointID string
	Status     string // comma separated
	Outcome    string // comma separated
	Since      string
	Until      string
	IsTest     string
	Limit      string
	Cursor     string
}

// DeliveryView is one row of the delivery log.
type DeliveryView struct {
	ID                string  `json:"id"`
	EndpointID        string  `json:"endpoint_id"`
	RequestID         string  `json:"request_id"`
	RuleName          string  `json:"rule_name"`
	Provider          string  `json:"provider"`
	Source            string  `json:"source"`
	Status            string  `json:"status"`
	Attempts          int     `json:"attempts"`
	MaxAttempts       int     `json:"max_attempts"`
	AlertCount        int     `json:"alert_count"`
	GroupKey          string  `json:"group_key"`
	MessagePreview    string  `json:"message_preview"`
	LastError         string  `json:"last_error"`
	DeadReason        string  `json:"dead_reason"`
	ProviderMessageID string  `json:"provider_message_id"`
	IsTest            bool    `json:"is_test"`
	NextAttemptAt     *string `json:"next_attempt_at"`
	CreatedAt         string  `json:"created_at"`
	UpdatedAt         string  `json:"updated_at"`
	DeliveredAt       *string `json:"delivered_at"`
}

// AttemptView is one entry of attempts_log.
type AttemptView struct {
	AttemptNo    int    `json:"attempt_no"`
	StartedAt    string `json:"started_at"`
	DurationMS   int64  `json:"duration_ms"`
	Outcome      string `json:"outcome"`
	ErrorKind    string `json:"error_kind"`
	Error        string `json:"error"`
	ProviderCode string `json:"provider_code"`
	HTTPStatus   int    `json:"http_status"`
}

// DeliveryDetail is GET /deliveries/{id}: the row plus message, destination and attempts.
type DeliveryDetail struct {
	DeliveryView
	Message     string          `json:"message"`
	Dialect     string          `json:"dialect"`
	RuleID      string          `json:"rule_id"`
	Destination json.RawMessage `json:"destination"`
	AttemptsLog []AttemptView   `json:"attempts_log"`
	// Tags are the webhook tags of the request that produced this delivery
	// (empty when the request row is gone).
	Tags map[string]string `json:"tags"`
}

// RequestView is one row of the ingest log (without the payload).
type RequestView struct {
	ID              string `json:"id"`
	EndpointID      string `json:"endpoint_id"`
	ReceivedAt      string `json:"received_at"`
	RemoteIP        string `json:"remote_ip"`
	Method          string `json:"method"`
	ContentLength   int64  `json:"content_length"`
	UserAgent       string `json:"user_agent"`
	SourceRequested string `json:"source_requested"`
	SourceDetected  string `json:"source_detected"`
	DetectOutcome   string `json:"detect_outcome"`
	DetectScore     int    `json:"detect_score"`
	Format          string `json:"format"`
	Outcome         string `json:"outcome"`
	HTTPStatus      int    `json:"http_status"`
	AlertCount      int    `json:"alert_count"`
	FiringCount     int    `json:"firing_count"`
	GroupKey        string `json:"group_key"`
	TruncatedAlerts int    `json:"truncated_alerts"`
	Error           string `json:"error"`
	DurationMS      int64  `json:"duration_ms"`
	// Tags are the effective webhook tags of the request; always an object.
	Tags map[string]string `json:"tags"`
}

// RequestDetail adds the retained payload (null once purged).
type RequestDetail struct {
	RequestView
	Payload *string `json:"payload"`
}

func deliveryView(d domain.Delivery) DeliveryView {
	v := DeliveryView{
		ID: d.ID, EndpointID: d.EndpointID, RequestID: d.RequestID, RuleName: d.RuleName, Provider: d.Provider,
		Source: string(d.Source), Status: string(d.Status), Attempts: d.Attempts, MaxAttempts: d.MaxAttempts,
		AlertCount: d.AlertCount, GroupKey: d.GroupKey, MessagePreview: trimOneLine(d.Message, messagePreviewRunes),
		LastError: d.LastError, DeadReason: d.DeadReason, ProviderMessageID: d.ProviderMessageID, IsTest: d.IsTest,
		CreatedAt: rfc3339(d.CreatedAt), UpdatedAt: rfc3339(d.UpdatedAt), DeliveredAt: rfc3339Ptr(d.DeliveredAt),
	}
	if d.Status == domain.DeliveryPending {
		v.NextAttemptAt = rfc3339Ptr(d.NextAttemptAt)
	}
	return v
}

func requestView(r domain.RequestLog) RequestView {
	return RequestView{
		ID: r.ID, EndpointID: r.EndpointID, ReceivedAt: rfc3339(r.ReceivedAt), RemoteIP: r.RemoteIP, Method: r.Method,
		ContentLength: r.ContentLength, UserAgent: r.UserAgent, SourceRequested: string(r.SourceRequested),
		SourceDetected: string(r.SourceDetected), DetectOutcome: r.DetectOutcome, DetectScore: r.DetectScore,
		Format: r.Format, Outcome: string(r.Outcome), HTTPStatus: r.HTTPStatus, AlertCount: r.AlertCount,
		FiringCount: r.FiringCount, GroupKey: r.GroupKey, TruncatedAlerts: r.TruncatedAlerts, Error: r.Error,
		DurationMS: r.DurationMS, Tags: tagsOrEmpty(r.Tags),
	}
}

func parsePage(p ListParams, fe fieldErrors) store.Page {
	pg := store.Page{Limit: 50, Cursor: p.Cursor}
	if p.Limit != "" {
		n, err := strconv.Atoi(p.Limit)
		if err != nil || n < 1 || n > 200 {
			fe.add("limit", "must be an integer between 1 and 200")
		} else {
			pg.Limit = n
		}
	}
	return pg
}

func parseTime(field, v string, fe fieldErrors) time.Time {
	if v == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		fe.add(field, "must be an RFC 3339 timestamp")
		return time.Time{}
	}
	return t.UTC()
}

func splitList(v string) []string {
	if v == "" {
		return nil
	}
	var out []string
	for part := range strings.SplitSeq(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// listError maps a bad-query failure into bad_request: query parameter errors
// are 400, not 422.
func queryError(fe fieldErrors) *Error {
	if len(fe) == 0 {
		return nil
	}
	e := BadRequest("invalid query parameter")
	e.Fields = fe
	return e
}

func listFailure(err error) *Error {
	if strings.Contains(err.Error(), "invalid cursor") {
		return &Error{Code: CodeBadRequest, Message: "invalid query parameter", Fields: map[string]string{"cursor": "is not valid"}}
	}
	return Unavailable(err)
}

var deliveryStatuses = map[domain.DeliveryStatus]struct{}{
	domain.DeliveryPending: {}, domain.DeliveryLeased: {}, domain.DeliveryDelivered: {}, domain.DeliveryDead: {},
	domain.DeliveryMuted: {}, domain.DeliverySuppressed: {}, domain.DeliveryCancelled: {},
}

var requestOutcomes = map[domain.RequestOutcome]struct{}{
	domain.RequestAccepted: {}, domain.RequestDuplicate: {}, domain.RequestSuppressed: {}, domain.RequestMuted: {},
	domain.RequestUnrecognized: {}, domain.RequestInvalid: {}, domain.RequestBackpressure: {},
	domain.RequestRateLimited: {}, domain.RequestError: {},
}

// ListDeliveries lists the delivery log with filters and keyset pagination.
func (s *Service) ListDeliveries(ctx context.Context, p ListParams) (CountedPage[DeliveryView], error) {
	fe := fieldErrors{}
	f := store.DeliveryFilter{EndpointID: p.EndpointID}
	for _, st := range splitList(p.Status) {
		ds := domain.DeliveryStatus(st)
		if _, ok := deliveryStatuses[ds]; !ok {
			fe.add("status", "unknown status %q", st)
			break
		}
		f.Status = append(f.Status, ds)
	}
	f.Since, f.Until = parseTime("since", p.Since, fe), parseTime("until", p.Until, fe)
	if p.IsTest != "" {
		b, err := strconv.ParseBool(p.IsTest)
		if err != nil {
			fe.add("is_test", "must be true or false")
		} else {
			f.IsTest = &b
		}
	}
	pg := parsePage(p, fe)
	if qe := queryError(fe); qe != nil {
		return CountedPage[DeliveryView]{}, qe
	}
	res, err := s.d.Store.Outbox().List(ctx, f, pg)
	if err != nil {
		return CountedPage[DeliveryView]{}, listFailure(err)
	}
	counts, err := s.d.Store.Outbox().CountByStatus(ctx, f)
	if err != nil {
		return CountedPage[DeliveryView]{}, listFailure(err)
	}
	out := CountedPage[DeliveryView]{Items: make([]DeliveryView, 0, len(res.Items)), NextCursor: res.NextCursor, Total: sumCounts(counts)}
	for _, d := range res.Items {
		out.Items = append(out.Items, deliveryView(d))
	}
	return out, nil
}

// GetDelivery returns one delivery with its attempt log.
func (s *Service) GetDelivery(ctx context.Context, id string) (DeliveryDetail, error) {
	d, attempts, err := s.d.Store.Outbox().Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return DeliveryDetail{}, NotFound("delivery")
	}
	if err != nil {
		return DeliveryDetail{}, Unavailable(err)
	}
	det := DeliveryDetail{
		DeliveryView: deliveryView(d), Message: d.Message, Dialect: string(d.Dialect), RuleID: d.RuleID,
		Destination: destinationOrEmpty(d.Destination), AttemptsLog: make([]AttemptView, 0, len(attempts)),
		Tags: map[string]string{},
	}
	if d.RequestID != "" {
		if rq, rerr := s.d.Store.Requests().Get(ctx, d.RequestID); rerr == nil {
			det.Tags = tagsOrEmpty(rq.Tags)
		}
	}
	for _, a := range attempts {
		det.AttemptsLog = append(det.AttemptsLog, AttemptView{
			AttemptNo: a.AttemptNo, StartedAt: rfc3339(a.StartedAt), DurationMS: a.Duration.Milliseconds(),
			Outcome: string(a.Outcome), ErrorKind: a.ErrorKind, Error: a.Error, ProviderCode: a.ProviderCode,
			HTTPStatus: a.HTTPStatus,
		})
	}
	return det, nil
}

// RetryDelivery requeues a dead or cancelled delivery.
func (s *Service) RetryDelivery(ctx context.Context, id string) (DeliveryDetail, error) {
	if err := s.d.Store.Outbox().Requeue(ctx, id); err != nil {
		return DeliveryDetail{}, transitionErr(err, "only dead or cancelled deliveries can be retried")
	}
	if s.d.Queue != nil {
		s.d.Queue.Wake()
	}
	s.log.Info("delivery requeued", "delivery_id", id)
	return s.GetDelivery(ctx, id)
}

// CancelDelivery cancels a pending delivery.
func (s *Service) CancelDelivery(ctx context.Context, id string) (DeliveryDetail, error) {
	if err := s.d.Store.Outbox().Cancel(ctx, id); err != nil {
		return DeliveryDetail{}, transitionErr(err, "only pending deliveries can be cancelled")
	}
	s.log.Info("delivery cancelled", "delivery_id", id)
	return s.GetDelivery(ctx, id)
}

func transitionErr(err error, conflictMsg string) *Error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return NotFound("delivery")
	case errors.Is(err, store.ErrConflict):
		return Conflict(conflictMsg, map[string]string{"status": "does not allow this action"})
	}
	return Unavailable(err)
}

// ListRequests lists the ingest log.
func (s *Service) ListRequests(ctx context.Context, p ListParams) (CountedPage[RequestView], error) {
	fe := fieldErrors{}
	f := store.RequestFilter{EndpointID: p.EndpointID}
	for _, o := range splitList(p.Outcome) {
		ro := domain.RequestOutcome(o)
		if _, ok := requestOutcomes[ro]; !ok {
			fe.add("outcome", "unknown outcome %q", o)
			break
		}
		f.Outcome = append(f.Outcome, ro)
	}
	f.Since, f.Until = parseTime("since", p.Since, fe), parseTime("until", p.Until, fe)
	pg := parsePage(p, fe)
	if qe := queryError(fe); qe != nil {
		return CountedPage[RequestView]{}, qe
	}
	res, err := s.d.Store.Requests().List(ctx, f, pg)
	if err != nil {
		return CountedPage[RequestView]{}, listFailure(err)
	}
	counts, err := s.d.Store.Requests().CountByOutcome(ctx, f)
	if err != nil {
		return CountedPage[RequestView]{}, listFailure(err)
	}
	out := CountedPage[RequestView]{Items: make([]RequestView, 0, len(res.Items)), NextCursor: res.NextCursor, Total: sumCounts(counts)}
	for _, r := range res.Items {
		out.Items = append(out.Items, requestView(r))
	}
	return out, nil
}

// GetRequest returns one ingest log row with its retained payload.
func (s *Service) GetRequest(ctx context.Context, id string) (RequestDetail, error) {
	r, err := s.d.Store.Requests().Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return RequestDetail{}, NotFound("request")
	}
	if err != nil {
		return RequestDetail{}, Unavailable(err)
	}
	det := RequestDetail{RequestView: requestView(r)}
	if r.Payload != "" {
		p := r.Payload
		det.Payload = &p
	}
	return det, nil
}

// sumCounts adds up the per-status or per-outcome counts of a store query.
func sumCounts[K comparable](m map[K]int64) int64 {
	var n int64
	for _, c := range m {
		n += c
	}
	return n
}
