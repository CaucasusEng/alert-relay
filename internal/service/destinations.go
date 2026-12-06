package service

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// Destination picker limits.
const (
	// destCacheTTL is how long a listing is served from memory.
	destCacheTTL = 60 * time.Second
	// destMaxItems caps one response.
	destMaxItems = 500
	// destMaxKnownIDs caps the endpoint chat ids handed to a lister.
	destMaxKnownIDs = 100
	// destMaxNameRunes bounds name and detail text.
	destMaxNameRunes = 100
	// destMaxValueBytes bounds a value before it is accepted.
	destMaxValueBytes = 128

	destTimeoutWhatsApp = 10 * time.Second
	destTimeoutTelegram = 25 * time.Second

	// destRefreshWhatsApp: WhatsApp is ban-sensitive, so a forced refresh is
	// honoured at most this often.
	destRefreshWhatsApp = 15 * time.Second
	destRefreshTelegram = 5 * time.Second

	serviceWhatsApp = "whatsapp"
	serviceTelegram = "telegram"
)

// DestinationQuery selects a listing.
type DestinationQuery struct {
	Service      string // telegram | whatsapp
	ConnectionID string // telegram only
	Q            string // optional case-insensitive filter
	Refresh      bool   // bypass the cache (throttled)
}

// DestinationItem is one picker entry. Name is untrusted text.
type DestinationItem struct {
	Value  string `json:"value"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

// DestinationList is the GET /destinations answer.
type DestinationList struct {
	Items     []DestinationItem `json:"items"`
	Note      string            `json:"note"`
	FetchedAt string            `json:"fetched_at"`
	Cached    bool              `json:"cached"`
}

// destKey is the cache key of one listing.
func destKey(service, connectionID string) string { return service + "|" + connectionID }

// destEntry is the cached listing of one key. mu serialises fetches so that
// concurrent callers share one upstream query.
type destEntry struct {
	mu        sync.Mutex
	have      bool
	items     []DestinationItem // sorted, unfiltered
	note      string
	fetchedAt time.Time

	failAt  time.Time
	failErr *Error
}

// destCache holds the entries; its zero value is ready to use.
type destCache struct {
	mu sync.Mutex
	m  map[string]*destEntry
}

func (c *destCache) entry(key string) *destEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*destEntry{}
	}
	e := c.m[key]
	if e == nil {
		e = &destEntry{}
		c.m[key] = e
	}
	return e
}

func (c *destCache) drop(key string) {
	c.mu.Lock()
	delete(c.m, key)
	c.mu.Unlock()
}

// ListDestinations returns the destinations the connected account can reach.
//
// WhatsApp is ban-sensitive: a listing is cached for 60 s per process, a forced
// refresh is honoured at most once per 15 s (otherwise the cache answers) and
// nothing is queried while the session is not connected. Telegram caches for
// 60 s per connection and honours a refresh at most once per 5 s.
func (s *Service) ListDestinations(ctx context.Context, q DestinationQuery) (DestinationList, error) {
	svc := strings.ToLower(strings.TrimSpace(q.Service))
	lister, err := s.destinationLister(svc)
	if err != nil {
		return DestinationList{}, err
	}
	display := svc
	if m, ok := s.d.Providers.Meta(svc); ok && m.DisplayName != "" {
		display = m.DisplayName
	}

	connID := strings.TrimSpace(q.ConnectionID)
	var conn domain.Connection
	switch svc {
	case serviceTelegram:
		if connID == "" {
			return DestinationList{}, ValidationError(map[string]string{"connection_id": "is required for telegram"})
		}
		if conn, err = s.connection(ctx, connID); err != nil {
			return DestinationList{}, err
		}
		if conn.Provider != svc {
			return DestinationList{}, ValidationError(map[string]string{"connection_id": "is not a telegram connection"})
		}
	default:
		connID = "" // WhatsApp has one session per process
	}

	ent := s.dests.entry(destKey(svc, connID))
	ent.mu.Lock()
	defer ent.mu.Unlock()

	now := s.now()
	throttle := destRefreshTelegram
	timeout := destTimeoutTelegram
	if svc == serviceWhatsApp {
		throttle, timeout = destRefreshWhatsApp, destTimeoutWhatsApp
	}
	if ent.have {
		age := now.Sub(ent.fetchedAt)
		if age < destCacheTTL && (!q.Refresh || age < throttle) {
			return s.destView(ent, q.Q, true), nil
		}
	}
	if ent.failErr != nil && now.Sub(ent.failAt) < throttle {
		return DestinationList{}, ent.failErr
	}

	req := provider.DestinationRequest{ConnectionID: connID}
	if svc == serviceTelegram {
		secret, oerr := s.open(conn.Secret, "connections", "secret_blob", conn.ID)
		if oerr != nil {
			s.log.Error("open connection secret", "connection_id", conn.ID, "err", secrets.SanitizeError(oerr))
			return DestinationList{}, Internal(errors.New("cannot decrypt the stored credential"))
		}
		secrets.RegisterSecret(secret.Reveal())
		req.Secret = secret
		req.KnownIDs, err = s.knownChatIDs(ctx, conn.ID)
		if err != nil {
			return DestinationList{}, err
		}
	}

	lctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, lerr := lister.ListDestinations(lctx, req)
	if lerr != nil {
		derr := destinationFailure(display, svc, lerr)
		if derr.Code != CodeNotConnected && ctx.Err() == nil {
			ent.failAt, ent.failErr = now, derr
		}
		return DestinationList{}, derr
	}

	ent.have, ent.fetchedAt, ent.failErr = true, now, nil
	ent.items, ent.note = normalizeDestinations(res.Items), cleanNote(res.Note)
	return s.destView(ent, q.Q, false), nil
}

// destinationLister finds the provider for svc and requires the optional
// interface.
func (s *Service) destinationLister(svc string) (provider.DestinationLister, error) {
	invalid := ValidationError(map[string]string{"service": "must be telegram or whatsapp"})
	if svc != serviceTelegram && svc != serviceWhatsApp {
		return nil, invalid
	}
	p, ok := s.d.Providers.Get(svc)
	if !ok {
		return nil, ValidationError(map[string]string{"service": svc + " is not enabled"})
	}
	l, ok := p.(provider.DestinationLister)
	if !ok {
		return nil, invalid
	}
	return l, nil
}

// destinationFailure turns a lister error into the API error. The message is
// fixed text: upstream wording and credentials never reach the response.
func destinationFailure(display, svc string, err error) *Error {
	if errors.Is(err, provider.ErrNotConnected) {
		return &Error{Code: CodeNotConnected, Err: err,
			Message: "WhatsApp is not connected. Pair your phone on the WhatsApp page first, or wait until it reconnects."}
	}
	denied := errors.Is(err, provider.ErrDestinationDenied)
	if se, ok := errors.AsType[*provider.SendError](err); ok && se.Kind == provider.KindPermanent {
		denied = denied || se.HTTPStatus == 0 // token missing or malformed
	}
	if denied && svc == serviceTelegram {
		return &Error{Code: CodeProviderUnavailable, Err: err,
			Message: "Telegram rejected the bot token. Check the connection and press Verify."}
	}
	return &Error{Code: CodeProviderUnavailable, Err: err,
		Message: display + " did not answer. Try again in a moment."}
}

// knownChatIDs returns the chat ids of the endpoints that use connID.
func (s *Service) knownChatIDs(ctx context.Context, connID string) ([]string, error) {
	eps, err := s.d.Store.Endpoints().List(ctx, s.d.OwnerID)
	if err != nil {
		return nil, Unavailable(err)
	}
	var ids []string
	seen := map[string]struct{}{}
	for _, ep := range eps {
		if ep.ConnectionID != connID || ep.Service != serviceTelegram {
			continue
		}
		id := destinationChatID(ep.Destination)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		if len(ids) == destMaxKnownIDs {
			break
		}
	}
	return ids, nil
}

// destinationChatID reads chat_id (a string or an integer) from a Telegram
// destination config; "" when absent.
func destinationChatID(raw json.RawMessage) string {
	var d struct {
		ChatID json.RawMessage `json:"chat_id"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return ""
	}
	var str string
	if json.Unmarshal(d.ChatID, &str) == nil {
		return strings.TrimSpace(str)
	}
	var n json.Number
	if json.Unmarshal(d.ChatID, &n) == nil {
		return n.String()
	}
	return ""
}

// normalizeDestinations cleans every entry (names are untrusted), drops
// duplicates and invalid values, and sorts: groups and channels first, then by
// name (case-insensitive), then by value.
func normalizeDestinations(in []provider.DestinationInfo) []DestinationItem {
	out := make([]DestinationItem, 0, len(in))
	groupLike := map[string]bool{}
	seen := make(map[string]struct{}, len(in))
	for _, it := range in {
		v := strings.TrimSpace(it.Value)
		if v == "" || len(v) > destMaxValueBytes || !utf8.ValidString(v) || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		name := cleanText(it.Name)
		if name == "" {
			name = v
		}
		out = append(out, DestinationItem{Value: v, Kind: string(it.Kind), Name: name, Detail: cleanText(it.Detail)})
		groupLike[v] = it.Kind.IsGroupLike()
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ga, gb := groupLike[a.Value], groupLike[b.Value]; ga != gb {
			return ga
		}
		if la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name); la != lb {
			return la < lb
		}
		return a.Value < b.Value
	})
	return out
}

// cleanText makes untrusted display text safe to store and show: control and
// bidirectional-override characters are removed, whitespace is collapsed and the
// length is bounded. It is not HTML-escaped (the UI renders it as text).
func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unicode.IsControl(r), isInvisibleFormat(r):
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if utf8.RuneCountInString(out) > destMaxNameRunes {
		out = string([]rune(out)[:destMaxNameRunes])
	}
	return out
}

// isInvisibleFormat reports bidirectional overrides and zero-width characters
// that can reorder or hide text; ZWJ and ZWNJ stay (emoji and scripts need them).
func isInvisibleFormat(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return r == 0x200b || r == 0x200e || r == 0x200f || r == 0x061c || r == 0xfeff || r == 0x2060
}

func cleanNote(s string) string {
	if utf8.RuneCountInString(s) > 400 {
		s = string([]rune(s)[:400])
	}
	return strings.TrimSpace(s)
}

// destView applies q and the cap to the cached entry. The caller holds ent.mu.
func (s *Service) destView(ent *destEntry, q string, cached bool) DestinationList {
	q = strings.ToLower(strings.TrimSpace(q))
	items := make([]DestinationItem, 0, min(len(ent.items), destMaxItems))
	truncated := false
	for _, it := range ent.items {
		if q != "" && !matches(it, q) {
			continue
		}
		if len(items) == destMaxItems {
			truncated = true
			break
		}
		items = append(items, it)
	}
	note := ent.note
	if truncated {
		if note != "" {
			note += " "
		}
		note += "Only the first 500 entries are shown; type in the search box to narrow the list."
	}
	return DestinationList{Items: items, Note: note, FetchedAt: rfc3339(ent.fetchedAt), Cached: cached}
}

func matches(it DestinationItem, q string) bool {
	return strings.Contains(strings.ToLower(it.Name), q) ||
		strings.Contains(strings.ToLower(it.Detail), q) ||
		strings.Contains(strings.ToLower(it.Value), q)
}
