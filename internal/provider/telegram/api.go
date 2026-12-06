package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NoobforAl/alert-relay/internal/provider"
)

// maxDescriptionRunes bounds the Telegram description copied into an error.
const maxDescriptionRunes = 200

// apiBody is the Bot API envelope: {ok, result | description, error_code, parameters}.
type apiBody struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter      float64 `json:"retry_after"`
		MigrateToChatID int64   `json:"migrate_to_chat_id"`
	} `json:"parameters"`
}

// apiResponse is one decoded Bot API answer.
type apiResponse struct {
	status     int
	retryAfter string // raw Retry-After header, if any
	body       apiBody
	decoded    bool // body parsed as the JSON envelope
	token      string
}

// call performs one Bot API request. A returned error is already a sanitised
// *provider.SendError for transport-level failures; HTTP-level failures are
// reported through apiResponse.failure.
func (p *Provider) call(ctx context.Context, token, httpMethod, apiMethod string, payload any) (*apiResponse, error) {
	var body []byte
	if payload != nil {
		var err error
		if body, err = json.Marshal(payload); err != nil {
			return nil, provider.Permanent(errors.New("telegram: cannot encode request"), "telegram_encode")
		}
	}
	req, err := p.newRequest(ctx, token, httpMethod, apiMethod, body)
	if err != nil {
		return nil, provider.Permanent(sanitizeError(err, token), "telegram_request")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, p.transportError(ctx, err, token)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, p.transportError(ctx, err, token)
	}
	out := &apiResponse{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After"), token: token}
	if len(raw) <= maxResponseBytes && json.Unmarshal(raw, &out.body) == nil {
		out.decoded = true
	}
	return out, nil
}

// transportError classifies a failure to complete the HTTP exchange. The
// request URL (hence the token) is stripped; timeouts and cancellation keep
// their errors.Is identity.
func (p *Provider) transportError(ctx context.Context, err error, token string) error {
	clean := sanitizeError(err, token)
	code := "telegram_network"
	if isTimeout(err) {
		code = "telegram_timeout"
	}
	p.log.DebugContext(ctx, "telegram transport error", "code", code, "err", clean)
	return provider.Retryable(fmt.Errorf("telegram request failed: %w", clean), code)
}

// failure maps a non-success answer to a typed SendError, or nil on success.
// Mapping: 429 rate limited with retry_after; 5xx, 408, redirects and
// malformed bodies retryable; every other 4xx (400, 401, 403, 404, ...) permanent.
func (r *apiResponse) failure() *provider.SendError {
	if r.status == http.StatusOK {
		switch {
		case !r.decoded:
			return r.newError(provider.KindRetryable, "telegram_malformed", "malformed response body", 0)
		case r.body.OK:
			return nil
		}
	}
	status := r.status
	if status == http.StatusOK { // ok:false inside a 200 envelope
		status = r.body.ErrorCode
	}
	desc := r.description(status)
	code := "telegram_" + strconv.Itoa(status)

	switch {
	case status == http.StatusTooManyRequests:
		after := r.retryAfterDuration()
		e := r.newError(provider.KindRateLimited, code, desc, status)
		e.RetryAfter = after
		return e
	case status == http.StatusRequestTimeout, status >= 500 && status <= 599:
		return r.newError(provider.KindRetryable, code, desc, status)
	case status >= 400 && status <= 499:
		return r.newError(provider.KindPermanent, code, desc, status)
	case status >= 300 && status <= 399:
		// The base URL is operator-controlled and fixed: a redirect is a
		// misconfiguration the operator can fix, so keep the alert retrying.
		return r.newError(provider.KindRetryable, "telegram_redirect", "unexpected redirect from the Bot API base URL", status)
	default:
		return r.newError(provider.KindRetryable, "telegram_unexpected", desc, status)
	}
}

func (r *apiResponse) newError(kind provider.ErrorKind, code, desc string, status int) *provider.SendError {
	text := "telegram"
	if status > 0 {
		text += " " + strconv.Itoa(status)
	}
	text += ": " + desc
	return &provider.SendError{
		Kind:       kind,
		Err:        errors.New(text),
		Code:       code,
		HTTPStatus: r.httpStatus(status),
	}
}

func (r *apiResponse) httpStatus(status int) int {
	if r.status != http.StatusOK {
		return r.status
	}
	return status
}

// description returns a bounded, redacted, single-line explanation.
func (r *apiResponse) description(status int) string {
	d := ""
	if r.decoded {
		d = r.body.Description
	}
	if d == "" {
		d = http.StatusText(status)
	}
	if d == "" {
		d = "request failed"
	}
	d = redactText(strings.Join(strings.Fields(d), " "), r.token)
	if utf8.RuneCountInString(d) > maxDescriptionRunes {
		d = string([]rune(d)[:maxDescriptionRunes]) + "..."
	}
	return d
}

// retryAfterDuration is parameters.retry_after (fallback: Retry-After header),
// at least one second.
func (r *apiResponse) retryAfterDuration() time.Duration {
	secs := 0.0
	if r.decoded {
		secs = r.body.Parameters.RetryAfter
	}
	if secs <= 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(r.retryAfter)); err == nil && n > 0 {
			secs = float64(n)
		}
	}
	secs = math.Ceil(secs)
	if secs < 1 {
		secs = 1
	}
	if secs > float64(24*time.Hour/time.Second) {
		secs = float64(24 * time.Hour / time.Second)
	}
	return time.Duration(secs) * time.Second
}

// effectiveStatus is the HTTP status, or the envelope's error_code when the
// body reports ok:false inside an HTTP 200.
func (r *apiResponse) effectiveStatus() int {
	if r.status == http.StatusOK && r.decoded && !r.body.OK {
		return r.body.ErrorCode
	}
	return r.status
}

// isParseError reports a 400 caused by invalid markup. Telegram's wording is
// "Bad Request: can't parse entities: ..." with variants for specific tags.
func (r *apiResponse) isParseError() bool {
	if r.effectiveStatus() != http.StatusBadRequest {
		return false
	}
	d := strings.ToLower(r.body.Description)
	for _, marker := range []string{"can't parse entities", "can't find end of", "unsupported start tag", "unmatched end tag"} {
		if strings.Contains(d, marker) {
			return true
		}
	}
	return false
}

// migratedChatID returns parameters.migrate_to_chat_id of a 400 answer.
func (r *apiResponse) migratedChatID() (int64, bool) {
	if !r.decoded || r.body.Parameters.MigrateToChatID == 0 {
		return 0, false
	}
	if r.effectiveStatus() != http.StatusBadRequest {
		return 0, false
	}
	return r.body.Parameters.MigrateToChatID, true
}
