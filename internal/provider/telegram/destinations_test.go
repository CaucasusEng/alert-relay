package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// botRouter answers by Bot API method (the last path segment).
func botRouter(t *testing.T, byMethod map[string]func(http.ResponseWriter, *http.Request)) *fakeAPI {
	t.Helper()
	return newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		h, ok := byMethod[method]
		if !ok {
			reply(404, `{"ok":false,"error_code":404,"description":"Not Found"}`)(w, r)
			return
		}
		h(w, r)
	})
}

func listReq(ids ...string) provider.DestinationRequest {
	return provider.DestinationRequest{ConnectionID: "conn1", Secret: secrets.Secret(canaryToken), KnownIDs: ids}
}

func (f *fakeAPI) countMethod(m string) int {
	n := 0
	for _, r := range f.requests() {
		if strings.HasSuffix(r.Path, "/"+m) {
			n++
		}
	}
	return n
}

func updatesBody(updates string) string { return `{"ok":true,"result":[` + updates + `]}` }

const richUpdates = `
 {"update_id":1,"message":{"message_id":1,"chat":{"id":123456789,"type":"private","first_name":"Anna","last_name":"Smith","username":"anna_s"}}},
 {"update_id":2,"message":{"message_id":2,"chat":{"id":123456789,"type":"private","first_name":"Anna","last_name":"Smith","username":"anna_s"}}},
 {"update_id":3,"channel_post":{"message_id":3,"chat":{"id":-1001111111111,"type":"channel","title":"News <b>feed</b>","username":"newsfeed"}}},
 {"update_id":4,"my_chat_member":{"chat":{"id":-1002222222222,"type":"supergroup","title":"Ops Room"},"new_chat_member":{"status":"administrator"}}},
 {"update_id":5,"my_chat_member":{"chat":{"id":-4444444,"type":"group","title":"Old group"},"new_chat_member":{"status":"member"}}},
 {"update_id":6,"my_chat_member":{"chat":{"id":-4444444,"type":"group","title":"Old group"},"new_chat_member":{"status":"kicked"}}},
 {"update_id":7,"my_chat_member":{"chat":{"id":777,"type":"private","first_name":"Blocker"},"new_chat_member":{"status":"kicked"}}},
 {"update_id":8,"message":{"message_id":8,"chat":{"id":888,"type":"sender"}}},
 {"update_id":9,"message":{"message_id":9,"chat":{"id":999,"type":"private","username":"only_user"}}},
 {"update_id":10,"edited_message":{"message_id":9,"chat":{"id":5,"type":"private"}}}`

func TestListDestinations_UpdatesShapes(t *testing.T) {
	t.Parallel()
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){
		"getUpdates": reply(200, updatesBody(richUpdates)),
	})
	p := newProvider(t, f)
	res, err := p.ListDestinations(t.Context(), listReq())
	require.NoError(t, err)

	byValue := map[string]provider.DestinationInfo{}
	for _, it := range res.Items {
		byValue[it.Value] = it
	}
	require.Len(t, res.Items, 4, "%+v", res.Items)
	assert.Equal(t, provider.DestinationInfo{Value: "123456789", Kind: provider.DestPrivate, Name: "Anna Smith", Detail: "@anna_s"}, byValue["123456789"])
	assert.Equal(t, provider.DestinationInfo{Value: "-1001111111111", Kind: provider.DestChannel, Name: "News <b>feed</b>", Detail: "@newsfeed"}, byValue["-1001111111111"])
	assert.Equal(t, provider.DestinationInfo{Value: "-1002222222222", Kind: provider.DestSupergroup, Name: "Ops Room"}, byValue["-1002222222222"])
	assert.Equal(t, provider.DestinationInfo{Value: "999", Kind: provider.DestPrivate, Name: "@only_user", Detail: "@only_user"}, byValue["999"])
	assert.NotContains(t, byValue, "-4444444", "a chat the bot was kicked from is dropped")
	assert.NotContains(t, byValue, "777")
	assert.NotContains(t, byValue, "888", "unknown chat types are skipped")
	assert.Contains(t, res.Note, "Send any message to your bot", "four entries is a short list")
}

func TestListDestinations_RequestHasNoOffsetAndIsBounded(t *testing.T) {
	t.Parallel()
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){
		"getUpdates": reply(200, updatesBody("")),
	})
	p := newProvider(t, f)
	_, err := p.ListDestinations(t.Context(), listReq())
	require.NoError(t, err)

	reqs := f.requests()
	require.Len(t, reqs, 1)
	r := reqs[0]
	assert.Equal(t, http.MethodPost, r.Method)
	assert.True(t, strings.HasSuffix(r.Path, "/getUpdates"))
	assert.NotContains(t, r.Body, "offset", "updates must never be confirmed")
	assert.EqualValues(t, 100, r.Body["limit"])
	assert.EqualValues(t, 0, r.Body["timeout"])
	assert.Equal(t, []any{"message", "channel_post", "my_chat_member"}, r.Body["allowed_updates"])
}

func TestListDestinations_RejoinedChatShowsAgain(t *testing.T) {
	t.Parallel()
	body := updatesBody(`
	 {"update_id":1,"my_chat_member":{"chat":{"id":-5,"type":"group","title":"Back"},"new_chat_member":{"status":"left"}}},
	 {"update_id":2,"message":{"message_id":1,"chat":{"id":-5,"type":"group","title":"Back again"}}}`)
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){"getUpdates": reply(200, body)})
	res, err := newProvider(t, f).ListDestinations(t.Context(), listReq())
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	assert.Equal(t, "Back again", res.Items[0].Name)
}

func TestListDestinations_WebhookFallsBackToKnownChats(t *testing.T) {
	t.Parallel()
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){
		"getUpdates": reply(409, `{"ok":false,"error_code":409,"description":"Conflict: can't use getUpdates method while webhook is active; use deleteWebhook to delete the webhook first"}`),
		"getChat":    reply(200, `{"ok":true,"result":{"id":-1001234567890,"type":"supergroup","title":"Prod Alerts","username":"prodalerts"}}`),
	})
	p := newProvider(t, f)
	res, err := p.ListDestinations(t.Context(), listReq("-1001234567890", "-1001234567890", ""))
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	assert.Equal(t, provider.DestinationInfo{Value: "-1001234567890", Kind: provider.DestSupergroup, Name: "Prod Alerts", Detail: "@prodalerts"}, res.Items[0])
	assert.Contains(t, res.Note, "webhook")
	assert.Equal(t, 1, f.countMethod("getChat"))
	assert.Equal(t, 1, f.countMethod("getUpdates"))
}

func TestListDestinations_KnownChatsAreMergedAndBounded(t *testing.T) {
	t.Parallel()
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){
		"getUpdates": reply(200, updatesBody(`{"update_id":1,"message":{"message_id":1,"chat":{"id":42,"type":"private","first_name":"Known"}}}`)),
		"getChat": func(w http.ResponseWriter, r *http.Request) {
			reply(200, `{"ok":true,"result":{"id":-100,"type":"group","title":"Resolved"}}`)(w, r)
		},
	})
	p := newProvider(t, f)
	ids := []string{"42"} // already in the updates: no getChat for it
	for i := range 30 {
		ids = append(ids, fmt.Sprintf("-100%d", i+1))
	}
	res, err := p.ListDestinations(t.Context(), listReq(ids...))
	require.NoError(t, err)
	assert.Equal(t, maxChatLookups, f.countMethod("getChat"), "getChat is bounded")
	assert.Len(t, res.Items, 31, "unresolved ids are still listed")
	var unresolved int
	for _, it := range res.Items {
		if it.Detail == "used by an endpoint" {
			unresolved++
			assert.Equal(t, it.Value, it.Name)
		}
	}
	assert.Equal(t, 10, unresolved)

	// A second listing reuses the remembered answers: only the 10 left over are asked.
	_, err = p.ListDestinations(t.Context(), listReq(ids...))
	require.NoError(t, err)
	assert.Equal(t, maxChatLookups+10, f.countMethod("getChat"))
}

func TestListDestinations_ChatLookupCacheExpiresAndRemembersMisses(t *testing.T) {
	t.Parallel()
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){
		"getUpdates": reply(200, updatesBody("")),
		"getChat":    reply(400, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`),
	})
	p := newProvider(t, f)
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return clock }

	res, err := p.ListDestinations(t.Context(), listReq("-1009"))
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	assert.Equal(t, provider.DestSupergroup, res.Items[0].Kind, "guessed from the -100 prefix")
	_, err = p.ListDestinations(t.Context(), listReq("-1009"))
	require.NoError(t, err)
	assert.Equal(t, 1, f.countMethod("getChat"), "a miss is remembered")

	clock = clock.Add(chatLookupTTL + time.Second)
	_, err = p.ListDestinations(t.Context(), listReq("-1009"))
	require.NoError(t, err)
	assert.Equal(t, 2, f.countMethod("getChat"), "entries expire")
}

func TestListDestinations_GuessKinds(t *testing.T) {
	t.Parallel()
	assert.Equal(t, provider.DestPrivate, guessKnown("123").Kind)
	assert.Equal(t, provider.DestGroup, guessKnown("-123").Kind)
	assert.Equal(t, provider.DestSupergroup, guessKnown("-1001").Kind)
	assert.Equal(t, provider.DestChannel, guessKnown("@mychannel").Kind)
}

func TestListDestinations_AtUsernameKeepsStoredValue(t *testing.T) {
	t.Parallel()
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){
		"getUpdates": reply(200, updatesBody("")),
		"getChat":    reply(200, `{"ok":true,"result":{"id":-100777,"type":"channel","title":"Public","username":"public_chan"}}`),
	})
	res, err := newProvider(t, f).ListDestinations(t.Context(), listReq("@public_chan"))
	require.NoError(t, err)
	require.Len(t, res.Items, 1)
	assert.Equal(t, "@public_chan", res.Items[0].Value, "store exactly what the endpoint uses")
	assert.Equal(t, "Public", res.Items[0].Name)
	assert.Equal(t, "@public_chan", f.requests()[1].Body["chat_id"])
}

func TestListDestinations_Errors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
		denied bool
	}{
		{"unauthorized", 401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`, true},
		{"not found token", 404, `{"ok":false,"error_code":404,"description":"Not Found"}`, true},
		{"server error", 502, `<html>bad gateway</html>`, false},
		{"rate limited", 429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 3","parameters":{"retry_after":3}}`, false},
		{"malformed 200", 200, `not json`, false},
		{"malformed result", 200, `{"ok":true,"result":"nope"}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){"getUpdates": reply(tc.status, tc.body)})
			_, err := newProvider(t, f).ListDestinations(t.Context(), listReq())
			require.Error(t, err)
			assert.Equal(t, tc.denied, errors.Is(err, provider.ErrDestinationDenied))
			assert.NotContains(t, err.Error(), canaryToken)
			assert.NotContains(t, err.Error(), "<html>", "upstream bodies are not echoed")
		})
	}
}

func TestListDestinations_BadTokenNeverCallsOut(t *testing.T) {
	t.Parallel()
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){"getUpdates": reply(200, updatesBody(""))})
	p := newProvider(t, f)
	for _, tok := range []string{"", "has space", "bad/slash"} {
		_, err := p.ListDestinations(t.Context(), provider.DestinationRequest{Secret: secrets.Secret(tok)})
		require.Error(t, err)
		se := sendErr(t, err)
		assert.Equal(t, provider.KindPermanent, se.Kind)
		assert.Zero(t, se.HTTPStatus)
	}
	assert.Empty(t, f.requests())
}

func TestListDestinations_TokenNeverInLogsOrErrors(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){
		"getUpdates": reply(200, updatesBody(richUpdates)),
		"getChat":    reply(500, `{"ok":false,"error_code":500,"description":"oops `+canaryToken+`"}`),
	})
	p := newProvider(t, f, func(o *Options) { o.Logger = logger })
	res, err := p.ListDestinations(t.Context(), listReq("-1001"))
	require.NoError(t, err)
	assert.NotContains(t, fmt.Sprintf("%+v", res), canaryToken)
	assert.NotContains(t, logs.String(), canaryToken)

	down := newFakeAPI(t, reply(200, "{}"))
	url := down.srv.URL
	down.srv.Close()
	p2, err := New(Options{APIBaseURL: url, HTTPTimeout: time.Second, Logger: logger})
	require.NoError(t, err)
	_, err = p2.ListDestinations(t.Context(), listReq())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), canaryToken)
	assert.NotContains(t, logs.String(), canaryToken)
}

func TestListDestinations_ContextCancelled(t *testing.T) {
	t.Parallel()
	f := botRouter(t, map[string]func(http.ResponseWriter, *http.Request){"getUpdates": reply(200, updatesBody(""))})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := newProvider(t, f).ListDestinations(ctx, listReq())
	require.Error(t, err)
}
