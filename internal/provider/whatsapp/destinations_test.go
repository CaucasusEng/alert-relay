package whatsapp

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/types"

	"github.com/NoobforAl/alert-relay/internal/provider"
)

func jidOf(user, server string) types.JID { return types.NewJID(user, server) }

func group(user, name string, members int) *types.GroupInfo {
	g := &types.GroupInfo{JID: jidOf(user, types.GroupServer), ParticipantCount: members}
	g.Name = name
	return g
}

func TestListDestinations_NotConnectedNeverQueries(t *testing.T) {
	t.Parallel()
	cases := map[string]func(h *harness) *fakeClient{
		"not started": func(h *harness) *fakeClient { return nil },
		"unpaired":    func(h *harness) *fakeClient { h.start(); return nil },
		"logged out": func(h *harness) *fakeClient {
			c := h.connectLinked()
			c.emit(newLoggedOut())
			return c
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			c := setup(h)
			_, err := h.p.ListDestinations(t.Context(), provider.DestinationRequest{})
			require.Error(t, err)
			assert.ErrorIs(t, err, provider.ErrNotConnected)
			if c != nil {
				c.mu.Lock()
				defer c.mu.Unlock()
				assert.Zero(t, c.groupsCalls, "no server query while not connected")
			}
		})
	}
}

func TestListDestinations_GroupsAndContacts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	c.mu.Lock()
	c.groups = []*types.GroupInfo{
		group("120363025246125486", "Ops <b>team</b>", 12),
		group("123456789-1234567890", "", 0),
		nil,
		{JID: jidOf("123", types.DefaultUserServer)}, // not a group JID
	}
	c.contacts = map[types.JID]types.ContactInfo{
		jidOf("4915112345678", types.DefaultUserServer):                     {FullName: "Anna Full", PushName: "anna"},
		jidOf("4915112345679", types.DefaultUserServer):                     {PushName: "Push Only"},
		jidOf("4915112345680", types.DefaultUserServer):                     {BusinessName: "Biz GmbH"},
		jidOf("4915112345681", types.DefaultUserServer):                     {},
		jidOf("15550001111", types.DefaultUserServer):                       {FullName: "Me"},                 // our own JID
		jidOf("status", types.BroadcastServer):                              {FullName: "Status"},             // status broadcast
		jidOf("1234567890123", types.HiddenUserServer):                      {PushName: "LID only"},           // @lid without a phone
		jidOf("867051314767696", types.BotServer):                           {PushName: "Meta AI"},            // bot
		jidOf("13135550002", types.DefaultUserServer):                       {PushName: "Meta bot by number"}, // bot by number
		{User: "4915112345682", Device: 3, Server: types.DefaultUserServer}: {PushName: "device"},
		jidOf("12345", types.DefaultUserServer):                             {PushName: "too short"},
		jidOf("0123456789", types.DefaultUserServer):                        {PushName: "leading zero"},
		jidOf("49151abc4567", types.DefaultUserServer):                      {PushName: "letters"},
		jidOf("120363025246125486", types.GroupServer):                      {PushName: "group in contacts"},
	}
	c.mu.Unlock()

	res, err := h.p.ListDestinations(t.Context(), provider.DestinationRequest{})
	require.NoError(t, err)

	got := map[string]provider.DestinationInfo{}
	for _, it := range res.Items {
		got[it.Value] = it
	}
	require.Len(t, got, 6, "%+v", res.Items)

	assert.Equal(t, provider.DestinationInfo{Value: "120363025246125486@g.us", Kind: provider.DestGroup,
		Name: "Ops <b>team</b>", Detail: "Group · 12 members"}, got["120363025246125486@g.us"], "names are not escaped")
	assert.Equal(t, provider.DestinationInfo{Value: "123456789-1234567890@g.us", Kind: provider.DestGroup,
		Name: "123456789-1234567890@g.us", Detail: "Group"}, got["123456789-1234567890@g.us"])
	assert.Equal(t, provider.DestinationInfo{Value: "4915112345678", Kind: provider.DestContact,
		Name: "Anna Full", Detail: "+4915112345678"}, got["4915112345678"], "FullName wins")
	assert.Equal(t, "Push Only", got["4915112345679"].Name)
	assert.Equal(t, "Biz GmbH", got["4915112345680"].Name)
	assert.Equal(t, "4915112345681", got["4915112345681"].Name, "falls back to the phone")

	// Every contact value is something the endpoint config accepts.
	for _, it := range res.Items {
		_, err := ParseRecipient(it.Value)
		assert.NoError(t, err, it.Value)
	}
	assert.Empty(t, res.Note, "six entries is not a short list")
}

func TestListDestinations_NoteOnlyWhenShort(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	c.mu.Lock()
	for i := range 7 {
		c.groups = append(c.groups, group("12036302524612548"+string(rune('0'+i)), "G", 3))
	}
	c.mu.Unlock()
	res, err := h.p.ListDestinations(t.Context(), provider.DestinationRequest{})
	require.NoError(t, err)
	assert.Len(t, res.Items, 7)
	assert.Empty(t, res.Note)
}

func TestListDestinations_UpstreamErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	h := newHarness(t)
	c := h.connectLinked()
	c.mu.Lock()
	c.groupsErr = boom
	c.mu.Unlock()
	_, err := h.p.ListDestinations(t.Context(), provider.DestinationRequest{})
	require.ErrorIs(t, err, boom)
	assert.NotErrorIs(t, err, provider.ErrNotConnected)

	c.mu.Lock()
	c.groupsErr, c.contactsErr = nil, boom
	c.mu.Unlock()
	_, err = h.p.ListDestinations(t.Context(), provider.DestinationRequest{})
	require.ErrorIs(t, err, boom)
}

func TestListDestinations_ShortListNote(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.connectLinked()
	res, err := h.p.ListDestinations(t.Context(), provider.DestinationRequest{})
	require.NoError(t, err)
	assert.Empty(t, res.Items)
	assert.Contains(t, res.Note, "type their number")
	assert.Contains(t, res.Note, "people and groups your phone knows about")
}
