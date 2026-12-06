package whatsapp

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"go.mau.fi/whatsmeow/types"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
)

var _ provider.DestinationLister = (*Provider)(nil)

// shortListNote is shown when the picker has few entries. whatsmeow has no
// chat-list API: conversations only arrive through history sync, which this
// application does not store.
const shortListNote = "WhatsApp only shares people and groups your phone knows about; " +
	"if someone is missing, type their number."

// shortListThreshold is the entry count below which shortListNote is attached.
const shortListThreshold = 5

// ListDestinations implements provider.DestinationLister. It answers from the
// linked account only: the groups it joined (one server query) and the contacts
// in the local whatsmeow store (no network). It never contacts WhatsApp while
// the session is not connected, and returns the typed NotConnected error then.
func (p *Provider) ListDestinations(ctx context.Context, _ provider.DestinationRequest) (provider.DestinationResult, error) {
	p.mu.Lock()
	c, state, reason, started := p.client, p.state, p.reason, p.started
	p.mu.Unlock()
	if !started || c == nil || state != domain.WAConnected || !c.IsConnected() {
		return provider.DestinationResult{}, provider.NotConnected(notConnectedText(state, reason))
	}

	self, _ := c.StoreID()
	contacts, err := c.KnownContacts(ctx)
	if err != nil {
		return provider.DestinationResult{}, fmt.Errorf("whatsapp: read contacts: %w", err)
	}
	groups, err := c.JoinedGroups(ctx)
	if err != nil {
		return provider.DestinationResult{}, fmt.Errorf("whatsapp: list groups: %w", err)
	}

	items := make([]provider.DestinationInfo, 0, len(groups)+len(contacts))
	for _, g := range groups {
		if info, ok := groupInfo(g); ok {
			items = append(items, info)
		}
	}
	seen := make(map[string]struct{}, len(contacts))
	for jid, ci := range contacts {
		info, ok := contactInfo(jid, ci, self)
		if !ok {
			continue
		}
		if _, dup := seen[info.Value]; dup {
			continue
		}
		seen[info.Value] = struct{}{}
		items = append(items, info)
	}
	res := provider.DestinationResult{Items: items}
	if len(items) < shortListThreshold {
		res.Note = shortListNote
	}
	return res, nil
}

// groupInfo converts a joined group; groups without a usable JID are skipped.
func groupInfo(g *types.GroupInfo) (provider.DestinationInfo, bool) {
	if g == nil || g.JID.Server != types.GroupServer || g.JID.User == "" {
		return provider.DestinationInfo{}, false
	}
	value := g.JID.String()
	if !validGroupJID(value) { // only what ParseRecipient would accept
		return provider.DestinationInfo{}, false
	}
	name := strings.TrimSpace(g.Name)
	if name == "" {
		name = value
	}
	detail := "Group"
	if n := max(g.ParticipantCount, len(g.Participants)); n > 0 {
		detail += " · " + strconv.Itoa(n) + " members"
	}
	return provider.DestinationInfo{Value: value, Kind: provider.DestGroup, Name: name, Detail: detail}, true
}

// contactInfo converts a stored contact. Only real person JIDs on the
// s.whatsapp.net server qualify: not this account, not a linked device, not the
// status broadcast, not a LID entry without a phone mapping, not a bot.
func contactInfo(jid types.JID, ci types.ContactInfo, self types.JID) (provider.DestinationInfo, bool) {
	if jid.Server != types.DefaultUserServer || jid.Device != 0 || jid.RawAgent != 0 || jid.IsBot() {
		return provider.DestinationInfo{}, false
	}
	if !isPhoneUser(jid.User) {
		return provider.DestinationInfo{}, false
	}
	if self.User != "" && jid.User == self.User {
		return provider.DestinationInfo{}, false
	}
	name := firstNonBlank(ci.FullName, ci.PushName, ci.BusinessName, ci.FirstName)
	if name == "" {
		name = jid.User
	}
	return provider.DestinationInfo{
		Value: jid.User, Kind: provider.DestContact, Name: name, Detail: "+" + jid.User,
	}, true
}

// isPhoneUser reports whether u is an E.164 number without "+" that
// ParseRecipient accepts (7 to 15 digits, no leading zero).
func isPhoneUser(u string) bool {
	return len(u) >= minPhoneDigits && len(u) <= maxPhoneDigits && u[0] != '0' && allDigits(u)
}

func firstNonBlank(ss ...string) string {
	for _, s := range ss {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return ""
}
