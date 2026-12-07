package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/provider"
)

var _ provider.DestinationLister = (*Provider)(nil)

const (
	// updatesLimit is the getUpdates page size (the Bot API maximum).
	updatesLimit = 100
	// maxChatLookups bounds the getChat calls of one listing.
	maxChatLookups = 20
	// chatLookupTTL is how long a getChat answer (or miss) is remembered.
	chatLookupTTL = 10 * time.Minute
	// maxChatLookupCache bounds the remembered answers.
	maxChatLookupCache = 1000
	// shortListThreshold is the entry count below which shortListNote is added.
	shortListThreshold = 5
)

// shortListNote is the plain-language hint for an empty or short list: a bot
// cannot list its chats, it only learns about the ones that reached it.
const shortListNote = "Telegram only shows chats that have written to your bot. " +
	"Send any message to your bot, or add it to your group, then press Refresh."

// webhookNote explains why getUpdates is unavailable.
const webhookNote = "This bot has a webhook set, so Telegram does not share its recent chats. " +
	"Only chats already used by your endpoints are shown; type any other chat id by hand."

// updatesRequest is the getUpdates body. offset is deliberately absent: updates
// are never confirmed, so nothing is consumed for any other reader of the bot.
type updatesRequest struct {
	Limit          int      `json:"limit"`
	Timeout        int      `json:"timeout"`
	AllowedUpdates []string `json:"allowed_updates"`
}

type tgChat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

type tgUpdate struct {
	Message      *struct{ Chat tgChat } `json:"message"`
	ChannelPost  *struct{ Chat tgChat } `json:"channel_post"`
	MyChatMember *struct {
		Chat          tgChat `json:"chat"`
		NewChatMember struct {
			Status string `json:"status"`
		} `json:"new_chat_member"`
	} `json:"my_chat_member"`
}

// chatLookup is one remembered getChat outcome.
type chatLookup struct {
	info provider.DestinationInfo
	ok   bool // false: the lookup failed (remembered to stay within the budget)
	at   time.Time
}

// lookupCache is a small TTL cache of getChat answers keyed by connection+chat.
type lookupCache struct {
	mu sync.Mutex
	m  map[string]chatLookup
}

func (c *lookupCache) get(key string, now time.Time) (chatLookup, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	if !ok || now.Sub(v.at) >= chatLookupTTL {
		return chatLookup{}, false
	}
	return v, true
}

func (c *lookupCache) put(key string, v chatLookup, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]chatLookup{}
	}
	if len(c.m) >= maxChatLookupCache {
		for k, e := range c.m {
			if now.Sub(e.at) >= chatLookupTTL {
				delete(c.m, k)
			}
		}
		if len(c.m) >= maxChatLookupCache {
			clear(c.m)
		}
	}
	c.m[key] = v
}

// ListDestinations implements provider.DestinationLister. A bot cannot list its
// chats, so the list is built from (a) the pending getUpdates (never confirmed)
// and (b) the chat ids already used by endpoints on the connection, whose names
// are resolved with at most maxChatLookups getChat calls (remembered 10 min).
// A webhook makes getUpdates answer 409: the list then holds (b) only, with a
// note. The token is only used to build requests and never leaves this method.
func (p *Provider) ListDestinations(ctx context.Context, req provider.DestinationRequest) (provider.DestinationResult, error) {
	token := req.Secret.Reveal()
	if err := checkToken(token); err != nil {
		return provider.DestinationResult{}, err
	}

	found, webhook, err := p.pendingChats(ctx, token)
	if err != nil {
		return provider.DestinationResult{}, err
	}

	items := make([]provider.DestinationInfo, 0, len(found)+len(req.KnownIDs))
	seen := make(map[string]struct{}, len(found)+len(req.KnownIDs))
	for _, c := range found {
		seen[c.Value] = struct{}{}
		items = append(items, c)
	}
	lookups := 0
	for _, id := range req.KnownIDs {
		id = strings.TrimSpace(id)
		if _, dup := seen[id]; dup || id == "" {
			continue
		}
		seen[id] = struct{}{}
		info, used := p.resolveKnown(ctx, token, req.ConnectionID, id, lookups < maxChatLookups)
		if used {
			lookups++
		}
		items = append(items, info)
	}

	res := provider.DestinationResult{Items: items}
	var notes []string
	if webhook {
		notes = append(notes, webhookNote)
	}
	if len(items) < shortListThreshold {
		notes = append(notes, shortListNote)
	}
	res.Note = strings.Join(notes, " ")
	return res, nil
}

// pendingChats reads getUpdates (no offset) and folds the updates, in order,
// into one entry per chat. A chat the bot left or was removed from is dropped
// unless a later update shows it is back. webhook is true on HTTP 409.
func (p *Provider) pendingChats(ctx context.Context, token string) (_ []provider.DestinationInfo, webhook bool, _ error) {
	resp, err := p.call(ctx, token, http.MethodPost, "getUpdates", updatesRequest{
		Limit:          updatesLimit,
		Timeout:        0,
		AllowedUpdates: []string{"message", "channel_post", "my_chat_member"},
	})
	if err != nil {
		return nil, false, err
	}
	if resp.effectiveStatus() == http.StatusConflict {
		return nil, true, nil
	}
	if serr := resp.failure(); serr != nil {
		return nil, false, destinationError("getUpdates", serr)
	}

	var updates []tgUpdate
	if err := json.Unmarshal(resp.body.Result, &updates); err != nil {
		return nil, false, provider.Retryable(errors.New("telegram: malformed getUpdates result"), "telegram_malformed")
	}

	type chatState struct {
		info    provider.DestinationInfo
		removed bool
	}
	order := make([]string, 0, len(updates))
	state := make(map[string]*chatState, len(updates))
	touch := func(c tgChat, removed bool) {
		info, ok := chatInfo(c)
		if !ok {
			return
		}
		if st, have := state[info.Value]; have {
			st.info, st.removed = info, removed
			return
		}
		state[info.Value] = &chatState{info: info, removed: removed}
		order = append(order, info.Value)
	}
	for _, u := range updates {
		switch {
		case u.Message != nil:
			touch(u.Message.Chat, false)
		case u.ChannelPost != nil:
			touch(u.ChannelPost.Chat, false)
		case u.MyChatMember != nil:
			s := u.MyChatMember.NewChatMember.Status
			touch(u.MyChatMember.Chat, s == "left" || s == "kicked")
		}
	}
	out := make([]provider.DestinationInfo, 0, len(order))
	for _, v := range order {
		if st, ok := state[v]; ok && !st.removed {
			out = append(out, st.info)
		}
	}
	p.log.DebugContext(ctx, "telegram destinations fetched", "updates", len(updates), "chats", len(out))
	return out, false, nil
}

// destinationError maps a failed listing call to an error that carries no
// upstream body. A rejected credential wraps provider.ErrDestinationDenied.
func destinationError(method string, serr *provider.SendError) error {
	switch serr.HTTPStatus {
	case http.StatusUnauthorized, http.StatusNotFound:
		return fmt.Errorf("telegram %s: %w", method, provider.ErrDestinationDenied)
	}
	return fmt.Errorf("telegram %s: %w", method, serr)
}

// resolveKnown names a chat id already used by an endpoint. It reports whether
// a getChat call was spent. canCall is false once the budget is exhausted.
func (p *Provider) resolveKnown(ctx context.Context, token, connID, id string, canCall bool) (provider.DestinationInfo, bool) {
	fallback := guessKnown(id)
	key := connID + "|" + id
	now := p.now()
	if connID != "" {
		if v, ok := p.lookups.get(key, now); ok {
			if v.ok {
				return v.info, false
			}
			return fallback, false
		}
	}
	if !canCall || ctx.Err() != nil {
		return fallback, false
	}
	var chatID any = id
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		chatID = n
	}
	resp, err := p.call(ctx, token, http.MethodPost, "getChat", map[string]any{"chat_id": chatID})
	if err != nil || resp.failure() != nil {
		// Remember the miss (bad id, bot removed, throttled) so a refresh does
		// not retry it on every click.
		if connID != "" {
			p.lookups.put(key, chatLookup{at: now}, now)
		}
		return fallback, true
	}
	var c tgChat
	if json.Unmarshal(resp.body.Result, &c) != nil {
		return fallback, true
	}
	info, ok := chatInfo(c)
	if !ok {
		return fallback, true
	}
	info.Value = id // store exactly what the endpoint uses (may be "@name")
	if connID != "" {
		p.lookups.put(key, chatLookup{info: info, ok: true, at: now}, now)
	}
	return info, true
}

// guessKnown builds an entry for a chat id whose name could not be resolved.
func guessKnown(id string) provider.DestinationInfo {
	kind := provider.DestGroup
	switch {
	case strings.HasPrefix(id, "@"):
		kind = provider.DestChannel
	case strings.HasPrefix(id, "-100"):
		kind = provider.DestSupergroup
	case !strings.HasPrefix(id, "-"):
		kind = provider.DestPrivate
	}
	return provider.DestinationInfo{Value: id, Kind: kind, Name: id, Detail: "used by an endpoint"}
}

// chatInfo converts a Bot API chat. Unknown chat types are skipped.
func chatInfo(c tgChat) (provider.DestinationInfo, bool) {
	if c.ID == 0 {
		return provider.DestinationInfo{}, false
	}
	var kind provider.DestinationKind
	switch c.Type {
	case "private":
		kind = provider.DestPrivate
	case "group":
		kind = provider.DestGroup
	case "supergroup":
		kind = provider.DestSupergroup
	case "channel":
		kind = provider.DestChannel
	default:
		return provider.DestinationInfo{}, false
	}
	value := strconv.FormatInt(c.ID, 10)
	name := strings.TrimSpace(c.Title)
	if name == "" {
		name = strings.TrimSpace(strings.TrimSpace(c.FirstName) + " " + strings.TrimSpace(c.LastName))
	}
	detail := ""
	if c.Username != "" {
		detail = "@" + c.Username
	}
	if name == "" {
		name = firstNonEmpty(detail, value)
	}
	return provider.DestinationInfo{Value: value, Kind: kind, Name: name, Detail: detail}, true
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
