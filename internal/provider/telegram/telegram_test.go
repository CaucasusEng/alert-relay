package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// canaryToken is a fake token that satisfies the real token shape.
const canaryToken = "123456789:CANARYcanaryCANARYcanary_-abcdEFGH"

// recordedRequest is one request seen by the fake Bot API.
type recordedRequest struct {
	Method string
	Path   string
	Body   map[string]any
	Raw    string
}

// fakeAPI is a scripted Bot API: each request pops the next handler step; the
// last step repeats.
type fakeAPI struct {
	t     *testing.T
	mu    sync.Mutex
	reqs  []recordedRequest
	steps []func(w http.ResponseWriter, r *http.Request)
	srv   *httptest.Server
}

func newFakeAPI(t *testing.T, steps ...func(w http.ResponseWriter, r *http.Request)) *fakeAPI {
	t.Helper()
	f := &fakeAPI{t: t, steps: steps}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	rec := recordedRequest{Method: r.Method, Path: r.URL.Path, Raw: string(raw)}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &rec.Body)
	}
	f.mu.Lock()
	idx := len(f.reqs)
	f.reqs = append(f.reqs, rec)
	step := f.steps[min(idx, len(f.steps)-1)]
	f.mu.Unlock()
	step(w, r)
}

func (f *fakeAPI) requests() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedRequest(nil), f.reqs...)
}

func reply(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

const okBody = `{"ok":true,"result":{"message_id":42}}`

func newProvider(t *testing.T, f *fakeAPI, mutate ...func(*Options)) *Provider {
	t.Helper()
	opts := Options{APIBaseURL: f.srv.URL, HTTPTimeout: 5 * time.Second}
	for _, m := range mutate {
		m(&opts)
	}
	p, err := New(opts)
	require.NoError(t, err)
	return p
}

func dest(cfg string) provider.Destination {
	return provider.Destination{
		EndpointID:   "ep1",
		ConnectionID: "conn1",
		Config:       json.RawMessage(cfg),
		Secret:       secrets.Secret(canaryToken),
	}
}

const baseCfg = `{"chat_id":"-1001234567890"}`

func htmlMsg(text string) provider.Message {
	return provider.Message{Text: text, Dialect: domain.DialectTelegramHTML, DeliveryID: "d1", Attempt: 1}
}

// kindOf extracts the SendError of err.
func sendErr(t *testing.T, err error) *provider.SendError {
	t.Helper()
	require.Error(t, err)
	se, ok := errors.AsType[*provider.SendError](err)
	require.True(t, ok, "want *provider.SendError, got %T", err)
	return se
}

func TestSend_RequestJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		cfg    string
		msg    provider.Message
		assert func(t *testing.T, body map[string]any, raw string)
	}{
		{
			name: "full config html",
			cfg:  `{"chat_id":"-1001234567890","parse_mode":"HTML","thread_id":12,"disable_web_page_preview":true}`,
			msg:  htmlMsg("<b>hi</b>"),
			assert: func(t *testing.T, body map[string]any, raw string) {
				assert.Equal(t, float64(-1001234567890), body["chat_id"])
				assert.Equal(t, float64(12), body["message_thread_id"])
				assert.Equal(t, "HTML", body["parse_mode"])
				assert.Equal(t, "<b>hi</b>", body["text"])
				lpo, ok := body["link_preview_options"].(map[string]any)
				require.True(t, ok, "link_preview_options missing: %s", raw)
				assert.Equal(t, true, lpo["is_disabled"])
				assert.NotContains(t, body, "disable_web_page_preview", "removed in Bot API 7.0")
			},
		},
		{
			name: "defaults send neither thread nor preview options",
			cfg:  baseCfg,
			msg:  htmlMsg("x"),
			assert: func(t *testing.T, body map[string]any, _ string) {
				assert.Equal(t, "HTML", body["parse_mode"])
				assert.NotContains(t, body, "message_thread_id")
				assert.NotContains(t, body, "link_preview_options")
				assert.NotContains(t, body, "disable_web_page_preview")
			},
		},
		{
			name: "markdownv2 dialect",
			cfg:  `{"chat_id":"-1001234567890","parse_mode":"MarkdownV2"}`,
			msg:  provider.Message{Text: "*x*", Dialect: domain.DialectTelegramMDV2},
			assert: func(t *testing.T, body map[string]any, _ string) {
				assert.Equal(t, "MarkdownV2", body["parse_mode"])
			},
		},
		{
			name: "plain dialect sends no parse_mode",
			cfg:  `{"chat_id":"-1001234567890","parse_mode":"none"}`,
			msg:  provider.Message{Text: "a < b", Dialect: domain.DialectPlain},
			assert: func(t *testing.T, body map[string]any, _ string) {
				assert.NotContains(t, body, "parse_mode")
			},
		},
		{
			name: "message dialect wins over config",
			cfg:  `{"chat_id":"-1001234567890","parse_mode":"HTML"}`,
			msg:  provider.Message{Text: "a < b", Dialect: domain.DialectPlain},
			assert: func(t *testing.T, body map[string]any, _ string) {
				assert.NotContains(t, body, "parse_mode")
			},
		},
		{
			name: "empty dialect falls back to config",
			cfg:  `{"chat_id":"-1001234567890","parse_mode":"MarkdownV2"}`,
			msg:  provider.Message{Text: "x"},
			assert: func(t *testing.T, body map[string]any, _ string) {
				assert.Equal(t, "MarkdownV2", body["parse_mode"])
			},
		},
		{
			name: "username chat id is a string",
			cfg:  `{"chat_id":"@alerts_channel"}`,
			msg:  htmlMsg("x"),
			assert: func(t *testing.T, body map[string]any, _ string) {
				assert.Equal(t, "@alerts_channel", body["chat_id"])
			},
		},
		{
			name: "integer chat id in config",
			cfg:  `{"chat_id":-100123}`,
			msg:  htmlMsg("x"),
			assert: func(t *testing.T, body map[string]any, _ string) {
				assert.Equal(t, float64(-100123), body["chat_id"])
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeAPI(t, reply(200, okBody))
			p := newProvider(t, f)
			res, err := p.Send(t.Context(), dest(tc.cfg), tc.msg)
			require.NoError(t, err)
			assert.Equal(t, "42", res.ProviderMessageID)
			assert.Empty(t, res.Detail)
			assert.Empty(t, res.DestinationPatch)

			reqs := f.requests()
			require.Len(t, reqs, 1)
			assert.Equal(t, http.MethodPost, reqs[0].Method)
			assert.Equal(t, "/bot"+canaryToken+"/sendMessage", reqs[0].Path)
			tc.assert(t, reqs[0].Body, reqs[0].Raw)
		})
	}
}

func TestSend_ErrorMapping(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		status    int
		body      string
		header    map[string]string
		kind      provider.ErrorKind
		code      string
		retry     time.Duration
		errSubstr string
	}{
		{name: "400 chat not found", status: 400, body: `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`,
			kind: provider.KindPermanent, code: "telegram_400", errSubstr: "chat not found"},
		{name: "400 message too long", status: 400, body: `{"ok":false,"error_code":400,"description":"Bad Request: message is too long"}`,
			kind: provider.KindPermanent, code: "telegram_400", errSubstr: "too long"},
		{name: "400 thread not found", status: 400, body: `{"ok":false,"error_code":400,"description":"Bad Request: message thread not found"}`,
			kind: provider.KindPermanent, code: "telegram_400"},
		{name: "401 unauthorized", status: 401, body: `{"ok":false,"error_code":401,"description":"Unauthorized"}`,
			kind: provider.KindPermanent, code: "telegram_401", errSubstr: "Unauthorized"},
		{name: "403 bot blocked", status: 403, body: `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`,
			kind: provider.KindPermanent, code: "telegram_403"},
		{name: "404 not found", status: 404, body: `{"ok":false,"error_code":404,"description":"Not Found"}`,
			kind: provider.KindPermanent, code: "telegram_404"},
		{name: "429 with retry_after", status: 429,
			body: `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`,
			kind: provider.KindRateLimited, code: "telegram_429", retry: 7 * time.Second},
		{name: "429 retry_after zero floors to 1s", status: 429,
			body: `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":0}}`,
			kind: provider.KindRateLimited, code: "telegram_429", retry: time.Second},
		{name: "429 header fallback", status: 429, header: map[string]string{"Retry-After": "9"},
			body: `{"ok":false,"error_code":429,"description":"Too Many Requests"}`,
			kind: provider.KindRateLimited, code: "telegram_429", retry: 9 * time.Second},
		{name: "429 fractional retry_after rounds up", status: 429,
			body: `{"ok":false,"error_code":429,"parameters":{"retry_after":2.2}}`,
			kind: provider.KindRateLimited, code: "telegram_429", retry: 3 * time.Second},
		{name: "500", status: 500, body: `{"ok":false,"error_code":500,"description":"Internal Server Error"}`,
			kind: provider.KindRetryable, code: "telegram_500"},
		{name: "502 html body", status: 502, body: `<html>Bad Gateway</html>`,
			kind: provider.KindRetryable, code: "telegram_502", errSubstr: "Bad Gateway"},
		{name: "503 empty body", status: 503, body: ``, kind: provider.KindRetryable, code: "telegram_503"},
		{name: "408", status: 408, body: ``, kind: provider.KindRetryable, code: "telegram_408"},
		{name: "409 other 4xx permanent", status: 409, body: `{"ok":false,"error_code":409,"description":"Conflict"}`,
			kind: provider.KindPermanent, code: "telegram_409"},
		{name: "200 not json", status: 200, body: `not json at all`,
			kind: provider.KindRetryable, code: "telegram_malformed"},
		{name: "200 empty body", status: 200, body: ``,
			kind: provider.KindRetryable, code: "telegram_malformed"},
		{name: "200 truncated json", status: 200, body: `{"ok":tru`,
			kind: provider.KindRetryable, code: "telegram_malformed"},
		{name: "200 ok false body error_code", status: 200,
			body: `{"ok":false,"error_code":403,"description":"Forbidden: bot was kicked"}`,
			kind: provider.KindPermanent, code: "telegram_403"},
		{name: "429 inside 200 envelope", status: 200,
			body: `{"ok":false,"error_code":429,"parameters":{"retry_after":4}}`,
			kind: provider.KindRateLimited, code: "telegram_429", retry: 4 * time.Second},
		{name: "oversized body is malformed", status: 200, body: `{"ok":true,"pad":"` + strings.Repeat("a", maxResponseBytes) + `"}`,
			kind: provider.KindRetryable, code: "telegram_malformed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			p := newProvider(t, f)
			res, err := p.Send(t.Context(), dest(baseCfg), htmlMsg("hello"))
			se := sendErr(t, err)
			assert.Equal(t, provider.Result{}, res)
			assert.Equal(t, tc.kind, se.Kind)
			assert.Equal(t, tc.code, se.Code)
			assert.Equal(t, tc.retry, se.RetryAfter)
			if tc.errSubstr != "" {
				assert.Contains(t, se.Error(), tc.errSubstr)
			}
			gotKind, gotAfter := provider.Classify(err)
			assert.Equal(t, tc.kind, gotKind)
			assert.Equal(t, tc.retry, gotAfter)
			assert.Len(t, f.requests(), 1, "no retry inside the adapter for this failure")
		})
	}
}

func TestSend_ParseEntitiesFallsBackToPlainOnce(t *testing.T) {
	t.Parallel()
	const parseErr = `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: Unsupported start tag \"x\" at byte offset 3"}`

	t.Run("fallback succeeds", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(400, parseErr), reply(200, okBody))
		p := newProvider(t, f)
		res, err := p.Send(t.Context(), dest(`{"chat_id":"-100123","disable_web_page_preview":true,"thread_id":5}`),
			htmlMsg(`<b>5 &lt; 6</b> <a href="https://example.test/x">log</a>`))
		require.NoError(t, err)
		assert.Equal(t, "fallback_plain", res.Detail)
		assert.Equal(t, "42", res.ProviderMessageID)

		reqs := f.requests()
		require.Len(t, reqs, 2)
		assert.Equal(t, "HTML", reqs[0].Body["parse_mode"])
		assert.NotContains(t, reqs[1].Body, "parse_mode")
		assert.Equal(t, "5 < 6 log (https://example.test/x)", reqs[1].Body["text"])
		// Everything else is preserved on the retry.
		assert.Equal(t, reqs[0].Body["chat_id"], reqs[1].Body["chat_id"])
		assert.Equal(t, float64(5), reqs[1].Body["message_thread_id"])
		assert.Contains(t, reqs[1].Body, "link_preview_options")
	})

	t.Run("second failure is permanent", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(400, parseErr))
		p := newProvider(t, f)
		_, err := p.Send(t.Context(), dest(baseCfg), htmlMsg("<b>x"))
		se := sendErr(t, err)
		assert.Equal(t, provider.KindPermanent, se.Kind)
		assert.Equal(t, "telegram_400", se.Code)
		assert.Len(t, f.requests(), 2, "exactly one fallback")
	})

	t.Run("markdownv2 fallback strips escapes", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(400, parseErr), reply(200, okBody))
		p := newProvider(t, f)
		msg := provider.Message{Text: `*bold* 1\.5 \_x\_ [log](https://example.test/a)`, Dialect: domain.DialectTelegramMDV2}
		res, err := p.Send(t.Context(), dest(`{"chat_id":"-100123","parse_mode":"MarkdownV2"}`), msg)
		require.NoError(t, err)
		assert.Equal(t, "fallback_plain", res.Detail)
		assert.Equal(t, "bold 1.5 _x_ log (https://example.test/a)", f.requests()[1].Body["text"])
	})

	t.Run("plain text parse error is not retried", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(400, parseErr))
		p := newProvider(t, f)
		_, err := p.Send(t.Context(), dest(`{"chat_id":"-100123","parse_mode":"none"}`),
			provider.Message{Text: "x", Dialect: domain.DialectPlain})
		assert.Equal(t, provider.KindPermanent, sendErr(t, err).Kind)
		assert.Len(t, f.requests(), 1)
	})
}

func TestSend_MigrateToChatID(t *testing.T) {
	t.Parallel()
	const migrate = `{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-1009876543210}}`

	t.Run("retries once with new id and returns patch", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(400, migrate), reply(200, okBody))
		p := newProvider(t, f)
		res, err := p.Send(t.Context(), dest(`{"chat_id":"-12345"}`), htmlMsg("x"))
		require.NoError(t, err)
		assert.Equal(t, "42", res.ProviderMessageID)
		assert.JSONEq(t, `{"chat_id":"-1009876543210"}`, string(res.DestinationPatch))
		assert.Equal(t, "migrated_chat_id", res.Detail)
		reqs := f.requests()
		require.Len(t, reqs, 2)
		assert.Equal(t, float64(-12345), reqs[0].Body["chat_id"])
		assert.Equal(t, float64(-1009876543210), reqs[1].Body["chat_id"])
	})

	t.Run("migration then parse fallback", func(t *testing.T) {
		t.Parallel()
		parseErr := `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: x"}`
		f := newFakeAPI(t, reply(400, migrate), reply(400, parseErr), reply(200, okBody))
		p := newProvider(t, f)
		res, err := p.Send(t.Context(), dest(`{"chat_id":"-12345"}`), htmlMsg("<b>x</b>"))
		require.NoError(t, err)
		assert.Equal(t, "migrated_chat_id,fallback_plain", res.Detail)
		assert.JSONEq(t, `{"chat_id":"-1009876543210"}`, string(res.DestinationPatch))
		assert.Len(t, f.requests(), 3)
	})

	t.Run("repeated migration is not followed twice", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(400, migrate))
		p := newProvider(t, f)
		res, err := p.Send(t.Context(), dest(`{"chat_id":"-12345"}`), htmlMsg("x"))
		assert.Equal(t, provider.KindPermanent, sendErr(t, err).Kind)
		assert.Empty(t, res.DestinationPatch, "no patch on failure")
		assert.Len(t, f.requests(), 2)
	})

	t.Run("429 after migration is rate limited", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(400, migrate),
			reply(429, `{"ok":false,"error_code":429,"parameters":{"retry_after":3}}`))
		p := newProvider(t, f)
		_, err := p.Send(t.Context(), dest(`{"chat_id":"-12345"}`), htmlMsg("x"))
		kind, after := provider.Classify(err)
		assert.Equal(t, provider.KindRateLimited, kind)
		assert.Equal(t, 3*time.Second, after)
	})
}

func TestSend_Timeout(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	f := newFakeAPI(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })
	p := newProvider(t, f, func(o *Options) { o.HTTPTimeout = 100 * time.Millisecond })

	_, err := p.Send(t.Context(), dest(baseCfg), htmlMsg("x"))
	se := sendErr(t, err)
	assert.Equal(t, provider.KindRetryable, se.Kind)
	assert.Equal(t, "telegram_timeout", se.Code)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), canaryToken)
}

func TestSend_ContextCancelled(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t, reply(200, okBody))
	p := newProvider(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := p.Send(ctx, dest(baseCfg), htmlMsg("x"))
	se := sendErr(t, err)
	assert.Equal(t, provider.KindRetryable, se.Kind)
	assert.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), canaryToken)
	assert.Empty(t, f.requests())
}

func TestSend_NetworkErrorIsRetryable(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t, reply(200, okBody))
	p := newProvider(t, f)
	f.srv.Close() // connection refused

	_, err := p.Send(t.Context(), dest(baseCfg), htmlMsg("x"))
	se := sendErr(t, err)
	assert.Equal(t, provider.KindRetryable, se.Kind)
	assert.Equal(t, "telegram_network", se.Code)
	assert.NotContains(t, err.Error(), canaryToken)
	assert.NotContains(t, err.Error(), "/bot")
}

func TestSend_DoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	target := newFakeAPI(t, reply(200, okBody))
	f := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.srv.URL+"/stolen/"+canaryToken)
		w.WriteHeader(http.StatusFound)
	})
	p := newProvider(t, f)

	_, err := p.Send(t.Context(), dest(baseCfg), htmlMsg("x"))
	se := sendErr(t, err)
	assert.Equal(t, provider.KindRetryable, se.Kind)
	assert.Equal(t, "telegram_redirect", se.Code)
	assert.Equal(t, http.StatusFound, se.HTTPStatus)
	assert.Empty(t, target.requests(), "redirect target must never be contacted")
	assert.NotContains(t, err.Error(), canaryToken)
}

func TestSend_InputValidation(t *testing.T) {
	t.Parallel()
	f := newFakeAPI(t, reply(200, okBody))
	p := newProvider(t, f)

	tests := []struct {
		name string
		d    provider.Destination
		msg  provider.Message
		code string
	}{
		{"invalid config", dest(`{"chat_id":""}`), htmlMsg("x"), "telegram_config"},
		{"empty token", func() provider.Destination { d := dest(baseCfg); d.Secret = ""; return d }(), htmlMsg("x"), "telegram_no_token"},
		{"token with path chars", func() provider.Destination {
			d := dest(baseCfg)
			d.Secret = "123456789:abc/../../evil?x=1"
			return d
		}(), htmlMsg("x"), "telegram_bad_token"},
		{"empty text", dest(baseCfg), htmlMsg("  \n"), "telegram_empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := p.Send(t.Context(), tc.d, tc.msg)
			se := sendErr(t, err)
			assert.Equal(t, provider.KindPermanent, se.Kind)
			assert.Equal(t, tc.code, se.Code)
			assert.NotContains(t, err.Error(), "evil")
		})
	}
	assert.Empty(t, f.requests(), "invalid input never reaches the network")
}

// TestSend_CanaryTokenNeverLeaks drives every failure shape, including servers
// that echo the token back and the transport errors that embed the request URL,
// and asserts the token is in no error, no Result and no log record.
func TestSend_CanaryTokenNeverLeaks(t *testing.T) {
	t.Parallel()
	echo := func(status int) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			// Worst case: the description repeats the request path, token included.
			desc := "Bad Request: bad path " + r.URL.Path + " token " + canaryToken
			body, _ := json.Marshal(map[string]any{"ok": false, "error_code": status, "description": desc})
			w.WriteHeader(status)
			_, _ = w.Write(body)
		}
	}
	slow := make(chan struct{})
	t.Cleanup(func() { close(slow) })

	scenarios := []struct {
		name  string
		steps []func(http.ResponseWriter, *http.Request)
		opts  func(*Options)
		close bool
	}{
		{name: "ok", steps: []func(http.ResponseWriter, *http.Request){reply(200, okBody)}},
		{name: "400 echo", steps: []func(http.ResponseWriter, *http.Request){echo(400)}},
		{name: "401 echo", steps: []func(http.ResponseWriter, *http.Request){echo(401)}},
		{name: "403 echo", steps: []func(http.ResponseWriter, *http.Request){echo(403)}},
		{name: "404 echo", steps: []func(http.ResponseWriter, *http.Request){echo(404)}},
		{name: "429 echo", steps: []func(http.ResponseWriter, *http.Request){echo(429)}},
		{name: "500 echo", steps: []func(http.ResponseWriter, *http.Request){echo(500)}},
		{name: "malformed", steps: []func(http.ResponseWriter, *http.Request){reply(200, "garbage "+canaryToken)}},
		{name: "html 502", steps: []func(http.ResponseWriter, *http.Request){reply(502, "<html>"+canaryToken+"</html>")}},
		{name: "redirect with token", steps: []func(http.ResponseWriter, *http.Request){
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "https://evil.example/bot"+canaryToken+"/sendMessage")
				w.WriteHeader(http.StatusFound)
			}}},
		{name: "parse then echo", steps: []func(http.ResponseWriter, *http.Request){
			reply(400, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities"}`), echo(400)}},
		{name: "connection refused", steps: []func(http.ResponseWriter, *http.Request){reply(200, okBody)}, close: true},
		{name: "timeout", steps: []func(http.ResponseWriter, *http.Request){
			func(_ http.ResponseWriter, r *http.Request) {
				select {
				case <-slow:
				case <-r.Context().Done():
				}
			}}, opts: func(o *Options) { o.HTTPTimeout = 50 * time.Millisecond }},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			var logs syncBuffer
			logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			f := newFakeAPI(t, sc.steps...)
			p := newProvider(t, f, func(o *Options) {
				o.Logger = logger
				if sc.opts != nil {
					sc.opts(o)
				}
			})
			if sc.close {
				f.srv.Close()
			}

			res, err := p.Send(t.Context(), dest(baseCfg), htmlMsg("canary test"))

			var sb strings.Builder
			fmt.Fprintf(&sb, "%#v|%+v|%v|", res, res, res)
			if err != nil {
				fmt.Fprintf(&sb, "%v|%+v|%#v|%q|", err, err, err, err.Error())
				for e := err; e != nil; e = errors.Unwrap(e) { // walk the chain
					fmt.Fprintf(&sb, "%v|%#v|", e, e)
				}
				se := sendErr(t, err)
				fmt.Fprintf(&sb, "%s|%s", se.Code, se.Err)
			}
			sb.WriteString(logs.String())

			out := sb.String()
			assert.NotContains(t, out, canaryToken)
			assert.NotContains(t, out, "CANARYcanary")
			assert.NotContains(t, out, "123456789:")
			assert.NotContains(t, out, "/bot"+canaryToken)
			assert.NotContains(t, out, "canary test", "message text must not be logged")
		})
	}
}

func TestSend_ResultAndErrorDoNotContainTokenOnSuccessLogs(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f := newFakeAPI(t, reply(400, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities"}`), reply(200, okBody))
	p := newProvider(t, f, func(o *Options) { o.Logger = logger })
	d := dest(baseCfg)
	// A Destination formatted by a careless caller must not print the secret either.
	assert.NotContains(t, fmt.Sprintf("%v %+v %#v", d, d, d), canaryToken)

	res, err := p.Send(t.Context(), d, htmlMsg("x"))
	require.NoError(t, err)
	assert.NotContains(t, fmt.Sprintf("%#v", res), canaryToken)
	assert.NotEmpty(t, logs.String(), "fallback is logged at warn")
	assert.NotContains(t, logs.String(), canaryToken)
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestVerifyConnection(t *testing.T) {
	t.Parallel()

	t.Run("ok", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(200, `{"ok":true,"result":{"id":1,"is_bot":true,"username":"ops_relay_bot"}}`))
		p := newProvider(t, f)
		info, err := p.VerifyConnection(t.Context(), secrets.Secret(canaryToken))
		require.NoError(t, err)
		assert.Equal(t, "@ops_relay_bot", info)
		reqs := f.requests()
		require.Len(t, reqs, 1)
		assert.Equal(t, http.MethodGet, reqs[0].Method)
		assert.Equal(t, "/bot"+canaryToken+"/getMe", reqs[0].Path)
	})

	failures := []struct {
		name   string
		status int
		body   string
		kind   provider.ErrorKind
	}{
		{"unauthorized", 401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`, provider.KindPermanent},
		{"not found", 404, `{"ok":false,"error_code":404,"description":"Not Found"}`, provider.KindPermanent},
		{"server error", 500, `oops`, provider.KindRetryable},
		{"no username", 200, `{"ok":true,"result":{"id":1}}`, provider.KindRetryable},
		{"malformed", 200, `nope`, provider.KindRetryable},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeAPI(t, reply(tc.status, tc.body))
			p := newProvider(t, f)
			info, err := p.VerifyConnection(t.Context(), secrets.Secret(canaryToken))
			assert.Empty(t, info)
			assert.Equal(t, tc.kind, sendErr(t, err).Kind)
			assert.NotContains(t, err.Error(), canaryToken)
		})
	}

	t.Run("unreachable keeps token out of the error", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(200, okBody))
		p := newProvider(t, f)
		f.srv.Close()
		_, err := p.VerifyConnection(t.Context(), secrets.Secret(canaryToken))
		require.Error(t, err)
		assert.NotContains(t, err.Error(), canaryToken)
	})

	t.Run("empty and malformed token", func(t *testing.T) {
		t.Parallel()
		f := newFakeAPI(t, reply(200, okBody))
		p := newProvider(t, f)
		for _, tok := range []string{"", "a b", "x/y"} {
			_, err := p.VerifyConnection(t.Context(), secrets.Secret(tok))
			assert.Equal(t, provider.KindPermanent, sendErr(t, err).Kind)
		}
		assert.Empty(t, f.requests())
	})
}

func TestNew_BaseURLValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		url  string
		ok   bool
	}{
		{"default", "", true},
		{"https", "https://api.telegram.org", true},
		{"https trailing slash", "https://api.telegram.org/", true},
		{"https local bot api with path", "https://bots.internal.example:8443/prefix", true},
		{"http loopback ip", "http://127.0.0.1:8081", true},
		{"http localhost", "http://localhost:8081", true},
		{"http ipv6 loopback", "http://[::1]:8081", true},
		{"http remote", "http://api.telegram.org", false},
		{"http private", "http://10.0.0.5", false},
		{"ftp", "ftp://api.telegram.org", false},
		{"no scheme", "api.telegram.org", false},
		{"userinfo", "https://user:pw@api.telegram.org", false},
		{"query", "https://api.telegram.org?x=1", false},
		{"fragment", "https://api.telegram.org#x", false},
		{"garbage", "http://[::1", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := New(Options{APIBaseURL: tc.url})
			if tc.ok {
				require.NoError(t, err)
				assert.False(t, strings.HasSuffix(p.base, "/"))
				return
			}
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "pw", "credentials must not be echoed")
		})
	}
}

func TestNew_ClientNeverFollowsRedirectsEvenWithCustomClient(t *testing.T) {
	t.Parallel()
	custom := &http.Client{Timeout: time.Hour, CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	p, err := New(Options{HTTPClient: custom, HTTPTimeout: 2 * time.Second})
	require.NoError(t, err)
	assert.Equal(t, 2*time.Second, p.client.Timeout, "timeout is capped")
	assert.ErrorIs(t, p.client.CheckRedirect(nil, nil), http.ErrUseLastResponse)
	assert.Equal(t, time.Hour, custom.Timeout, "caller's client is not mutated")
}

func TestRateLimits(t *testing.T) {
	t.Parallel()
	p, err := New(Options{})
	require.NoError(t, err)

	byKey := func(specs []provider.LimitSpec) map[string]provider.LimitSpec {
		m := map[string]provider.LimitSpec{}
		for _, s := range specs {
			m[s.Key] = s
		}
		return m
	}

	t.Run("group chat has bot chat and group buckets", func(t *testing.T) {
		t.Parallel()
		specs := p.RateLimits(dest(`{"chat_id":"-1001234567890"}`))
		require.Len(t, specs, 3)
		m := byKey(specs)
		assert.Equal(t, provider.LimitSpec{Key: "tg:bot:conn1", Every: 40 * time.Millisecond, Burst: 25}, m["tg:bot:conn1"])
		assert.Equal(t, provider.LimitSpec{Key: "tg:chat:conn1:-1001234567890", Every: time.Second, Burst: 3}, m["tg:chat:conn1:-1001234567890"])
		assert.Equal(t, provider.LimitSpec{Key: "tg:group:conn1:-1001234567890", Every: 3 * time.Second, Burst: 5}, m["tg:group:conn1:-1001234567890"])
	})

	t.Run("private chat has no group bucket", func(t *testing.T) {
		t.Parallel()
		specs := p.RateLimits(dest(`{"chat_id":"123456"}`))
		require.Len(t, specs, 2)
		assert.Equal(t, "tg:bot:conn1", specs[0].Key)
		assert.Equal(t, "tg:chat:conn1:123456", specs[1].Key)
	})

	t.Run("channel username counts as group", func(t *testing.T) {
		t.Parallel()
		specs := p.RateLimits(dest(`{"chat_id":"@alerts_channel"}`))
		assert.Contains(t, byKey(specs), "tg:group:conn1:@alerts_channel")
	})

	t.Run("invalid config only limits the bot", func(t *testing.T) {
		t.Parallel()
		specs := p.RateLimits(dest(`{"nope":1}`))
		require.Len(t, specs, 1)
		assert.Equal(t, "tg:bot:conn1", specs[0].Key)
	})

	t.Run("configured values", func(t *testing.T) {
		t.Parallel()
		q, err := New(Options{Limits: RateLimitOptions{BotPerSec: 10, ChatPerSec: 2, ChatBurst: 4, GroupPerMin: 30, GroupBurst: 7}})
		require.NoError(t, err)
		m := byKey(q.RateLimits(dest(`{"chat_id":"-1"}`)))
		assert.Equal(t, provider.LimitSpec{Key: "tg:bot:conn1", Every: 100 * time.Millisecond, Burst: 10}, m["tg:bot:conn1"])
		assert.Equal(t, provider.LimitSpec{Key: "tg:chat:conn1:-1", Every: 500 * time.Millisecond, Burst: 4}, m["tg:chat:conn1:-1"])
		assert.Equal(t, provider.LimitSpec{Key: "tg:group:conn1:-1", Every: 2 * time.Second, Burst: 7}, m["tg:group:conn1:-1"])
	})
}

func TestProviderBasics(t *testing.T) {
	t.Parallel()
	p, err := New(Options{})
	require.NoError(t, err)
	assert.Equal(t, "telegram", p.Name())
	assert.Equal(t, 4096, p.MaxMessageLength())
	for _, src := range []domain.SourceKind{domain.SourceGrafana, domain.SourceAlertmanager, "zabbix", ""} {
		assert.Contains(t, p.DefaultTemplate(src), "{{", "source %q", src)
	}

	m := Meta()
	assert.True(t, m.NeedsConnection)
	assert.Equal(t, "Telegram", m.DisplayName)
	keys := make([]string, 0, len(m.Fields))
	for _, f := range m.Fields {
		keys = append(keys, f.Key)
	}
	assert.Equal(t, []string{"chat_id", "parse_mode", "thread_id", "disable_web_page_preview"}, keys)
}

func TestEscape(t *testing.T) {
	t.Parallel()
	p, err := New(Options{})
	require.NoError(t, err)
	tests := []struct{ in, want string }{
		{"", ""},
		{"plain text", "plain text"},
		{"a & b", "a &amp; b"},
		{"<script>alert(1)</script>", "&lt;script&gt;alert(1)&lt;/script&gt;"},
		{`say "hi"`, "say &quot;hi&quot;"},
		{"&lt; already", "&amp;lt; already"},
		{"emoji 🔥 and ünïcode", "emoji 🔥 and ünïcode"},
		{"a>b<c&d\"e", "a&gt;b&lt;c&amp;d&quot;e"},
		{"it's", "it's"},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, p.Escape(tc.in), "input %q", tc.in)
	}
}
