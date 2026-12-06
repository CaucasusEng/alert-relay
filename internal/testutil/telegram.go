package testutil

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TelegramRequest is one request received by FakeTelegram.
type TelegramRequest struct {
	HTTPMethod string
	Path       string // /bot<token>/sendMessage
	Token      string // the bot token taken from the path (use fake tokens in tests)
	APIMethod  string // sendMessage, getMe, ...
	Header     http.Header
	RawBody    []byte
	JSON       map[string]any // decoded body, nil when it was not a JSON object

	// Convenience fields extracted from JSON (zero when absent).
	ChatID         string // chat_id rendered as a string (numbers and strings both)
	Text           string
	ParseMode      string
	ThreadID       string
	PreviewDisable bool // link_preview_options.is_disabled
}

// TelegramStep is one scripted response. The zero value is a plain success.
type TelegramStep struct {
	// Status and Body are written as-is when set (Body is raw JSON text).
	Status int
	Body   string
	Header http.Header
	// Hang holds the request open until the client gives up (timeout tests).
	Hang bool
	// Drop closes the connection without writing a response (network error).
	Drop bool
	// Gate holds the request until the channel is closed, then answers with a
	// normal success. If the client gives up first the request just ends.
	Gate <-chan struct{}
}

// TGOK is a successful sendMessage response (the default).
func TGOK() TelegramStep { return TelegramStep{} }

// TGError is a Telegram API error with an HTTP status and description.
func TGError(code int, description string) TelegramStep {
	return TelegramStep{Status: code, Body: fmt.Sprintf(`{"ok":false,"error_code":%d,"description":%s}`, code, jsonString(description))}
}

// TGRateLimited is a 429 with parameters.retry_after seconds (and the
// Retry-After header, as the real Bot API sends both).
func TGRateLimited(retryAfterSeconds int) TelegramStep {
	return TelegramStep{
		Status: http.StatusTooManyRequests,
		Body: fmt.Sprintf(`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after %d","parameters":{"retry_after":%d}}`,
			retryAfterSeconds, retryAfterSeconds),
		Header: http.Header{"Retry-After": {strconv.Itoa(retryAfterSeconds)}},
	}
}

// TGMigrated is the 400 returned when a group was upgraded to a supergroup,
// carrying parameters.migrate_to_chat_id.
func TGMigrated(newChatID int64) TelegramStep {
	return TelegramStep{
		Status: http.StatusBadRequest,
		Body: fmt.Sprintf(`{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":%d}}`,
			newChatID),
	}
}

// TGParseError is the 400 for markup Telegram cannot parse.
func TGParseError() TelegramStep {
	return TGError(http.StatusBadRequest, "Bad Request: can't parse entities: Unsupported start tag \"x\" at byte offset 0")
}

// TGChatNotFound is the permanent 400 for an unknown chat.
func TGChatNotFound() TelegramStep {
	return TGError(http.StatusBadRequest, "Bad Request: chat not found")
}

// TGServerError is a 5xx with a minimal error body.
func TGServerError(code int) TelegramStep { return TGError(code, "Internal Server Error") }

// TGMalformed is a 200 whose body is not valid JSON.
func TGMalformed() TelegramStep { return TelegramStep{Status: http.StatusOK, Body: "<html>not json"} }

// TGHang never answers (the client must time out).
func TGHang() TelegramStep { return TelegramStep{Hang: true} }

// TGGate holds the request until gate is closed, then answers 200 OK.
func TGGate(gate <-chan struct{}) TelegramStep { return TelegramStep{Gate: gate} }

// TGDrop closes the connection without a response.
func TGDrop() TelegramStep { return TelegramStep{Drop: true} }

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// FakeTelegram is an httptest server speaking the subset of the Telegram Bot
// API the relay uses (sendMessage, getMe). It records every request and plays
// scripted responses. Safe for concurrent use.
type FakeTelegram struct {
	srv *httptest.Server

	mu        sync.Mutex
	requests  []TelegramRequest
	global    []TelegramStep
	perChat   map[string][]TelegramStep
	wantToken string
	nextMsgID int
	changed   chan struct{}
	done      chan struct{}
}

// NewFakeTelegram starts the server and closes it at test cleanup.
func NewFakeTelegram(t testing.TB) *FakeTelegram {
	t.Helper()
	f := &FakeTelegram{
		perChat:   map[string][]TelegramStep{},
		nextMsgID: 1000,
		changed:   make(chan struct{}),
		done:      make(chan struct{}),
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(func() {
		close(f.done) // release hanging handlers before Close waits for them
		f.srv.Close()
	})
	return f
}

// URL is the base URL (no trailing slash); the API path is /bot<token>/<method>.
func (f *FakeTelegram) URL() string { return f.srv.URL }

// Client returns an http.Client that talks to the fake server.
func (f *FakeTelegram) Client() *http.Client { return f.srv.Client() }

// RequireToken makes every request with another token answer 401 Unauthorized.
func (f *FakeTelegram) RequireToken(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wantToken = token
}

// Script appends responses consumed first-in first-out by any request that has
// no chat-specific step queued. Once empty, requests succeed.
func (f *FakeTelegram) Script(steps ...TelegramStep) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.global = append(f.global, steps...)
}

// ScriptChat appends responses used only for requests whose chat_id equals
// chatID; they take precedence over the global script.
func (f *FakeTelegram) ScriptChat(chatID string, steps ...TelegramStep) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.perChat[chatID] = append(f.perChat[chatID], steps...)
}

// Requests returns every request received so far, in order.
func (f *FakeTelegram) Requests() []TelegramRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]TelegramRequest(nil), f.requests...)
}

// Sends returns only the sendMessage requests.
func (f *FakeTelegram) Sends() []TelegramRequest {
	var out []TelegramRequest
	for _, r := range f.Requests() {
		if r.APIMethod == "sendMessage" {
			out = append(out, r)
		}
	}
	return out
}

// Texts returns the text of every sendMessage request, in order.
func (f *FakeTelegram) Texts() []string {
	sends := f.Sends()
	out := make([]string, len(sends))
	for i, r := range sends {
		out[i] = r.Text
	}
	return out
}

// WaitForRequests blocks until at least n requests were received or ctx is
// done. It waits on a notification channel, not on a timer.
func (f *FakeTelegram) WaitForRequests(ctx context.Context, n int) error {
	for {
		f.mu.Lock()
		got, ch := len(f.requests), f.changed
		f.mu.Unlock()
		if got >= n {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return fmt.Errorf("waiting for %d telegram requests, got %d: %w", n, got, ctx.Err())
		}
	}
}

// Reset clears recorded requests and scripts.
func (f *FakeTelegram) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests, f.global = nil, nil
	f.perChat = map[string][]TelegramStep{}
}

func (f *FakeTelegram) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	rec := TelegramRequest{HTTPMethod: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), RawBody: body}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/bot"); ok {
		rec.Token, rec.APIMethod, _ = strings.Cut(rest, "/")
	}
	var obj map[string]any
	if json.Unmarshal(body, &obj) == nil {
		rec.JSON = obj
		rec.ChatID = anyString(obj["chat_id"])
		rec.Text = anyString(obj["text"])
		rec.ParseMode = anyString(obj["parse_mode"])
		rec.ThreadID = anyString(obj["message_thread_id"])
		if lp, ok := obj["link_preview_options"].(map[string]any); ok {
			rec.PreviewDisable, _ = lp["is_disabled"].(bool)
		}
	}

	f.mu.Lock()
	f.requests = append(f.requests, rec)
	close(f.changed)
	f.changed = make(chan struct{})
	step := TGOK()
	want := f.wantToken
	// A request with the wrong token is rejected before it can consume a script step.
	if want == "" || rec.Token == want {
		if q := f.perChat[rec.ChatID]; len(q) > 0 {
			step, f.perChat[rec.ChatID] = q[0], q[1:]
		} else if len(f.global) > 0 {
			step, f.global = f.global[0], f.global[1:]
		}
	}
	msgID := f.nextMsgID
	f.nextMsgID++
	f.mu.Unlock()

	if want != "" && rec.Token != want {
		writeTG(w, TGError(http.StatusUnauthorized, "Unauthorized"))
		return
	}
	switch {
	case step.Gate != nil:
		select {
		case <-step.Gate:
			writeTG(w, f.okResponse(rec, msgID))
		case <-r.Context().Done():
		case <-f.done:
		}
	case step.Hang:
		select {
		case <-r.Context().Done():
		case <-f.done:
		}
	case step.Drop:
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	case step.Status != 0 || step.Body != "":
		writeTG(w, step)
	default:
		writeTG(w, f.okResponse(rec, msgID))
	}
}

func (f *FakeTelegram) okResponse(rec TelegramRequest, msgID int) TelegramStep {
	switch rec.APIMethod {
	case "getMe":
		return TelegramStep{Status: http.StatusOK, Body: `{"ok":true,"result":{"id":123456,"is_bot":true,"first_name":"Fake","username":"fake_bot"}}`}
	case "sendMessage":
		chat := rec.ChatID
		if _, err := strconv.ParseInt(chat, 10, 64); err != nil {
			chat = "0"
		}
		return TelegramStep{Status: http.StatusOK, Body: fmt.Sprintf(
			`{"ok":true,"result":{"message_id":%d,"date":1796374800,"chat":{"id":%s,"type":"supergroup"},"text":%s}}`,
			msgID, chat, jsonString(rec.Text))}
	default:
		return TGError(http.StatusNotFound, "Not Found")
	}
}

func writeTG(w http.ResponseWriter, s TelegramStep) {
	for k, vs := range s.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	status := s.Status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, s.Body)
}

// anyString renders a decoded JSON scalar (string or number) as a string.
func anyString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}
