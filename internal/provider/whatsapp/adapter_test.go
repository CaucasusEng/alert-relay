package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/render"
)

func dest(cfg string) provider.Destination {
	return provider.Destination{EndpointID: "ep1", Config: json.RawMessage(cfg)}
}

func msg(text string) provider.Message {
	return provider.Message{Text: text, Dialect: domain.DialectWhatsApp, DeliveryID: "d1", Attempt: 1}
}

func TestParseRecipient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string // JID string; "" = error
	}{
		{"digits", "15550001111", "15550001111@s.whatsapp.net"},
		{"plus", "+15550001111", "15550001111@s.whatsapp.net"},
		{"formatted", "+1 (555) 000-1111", "15550001111@s.whatsapp.net"},
		{"spaces around", "  +49 151 2345 6789  ", "4915123456789@s.whatsapp.net"},
		{"minimum length", "1234567", "1234567@s.whatsapp.net"},
		{"maximum length", "123456789012345", "123456789012345@s.whatsapp.net"},
		{"group old style", "123456789-1234567890@g.us", "123456789-1234567890@g.us"},
		{"group new style", "120363025246125486@g.us", "120363025246125486@g.us"},

		{"empty", "", ""},
		{"blank", "   ", ""},
		{"too short", "123456", ""},
		{"too long", "1234567890123456", ""},
		{"leading zero", "0155500011112", ""},
		{"double plus", "++15550001111", ""},
		{"inner plus", "1555+0001111", ""},
		{"letters", "1555000abcd", ""},
		{"dot separators", "1.555.000.1111", ""},
		{"bare server like string", "s.whatsapp.net", ""},
		{"user jid", "15550001111@s.whatsapp.net", ""},
		{"lid jid", "15550001111@lid", ""},
		{"agent device jid", "15550001111:12@s.whatsapp.net", ""},
		{"group without user", "@g.us", ""},
		{"group letters", "abc-123@g.us", ""},
		{"group double dash", "123-456-789@g.us", ""},
		{"group trailing dash", "123-@g.us", ""},
		{"group wrong server", "123-456@g.com", ""},
		{"group uppercase server", "123-456@G.US", ""},
		{"group with space", "123 456@g.us", ""},
		{"broadcast", "status@broadcast", ""},
		{"newsletter", "120363025246125486@newsletter", ""},
		{"two at signs", "123@g.us@g.us", ""},
		{"overlong group", strings.Repeat("1", 70) + "@g.us", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			jid, err := ParseRecipient(tc.in)
			if tc.want == "" {
				require.Error(t, err)
				assert.ErrorIs(t, err, ErrInvalidRecipient)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, jid.String())
			if jid.Server == types.GroupServer {
				assert.NotEmpty(t, jid.User)
			}
		})
	}
}

func FuzzParseRecipient(f *testing.F) {
	for _, s := range []string{"+1 555", "123-456@g.us", "@", "", "a@b@c", "0", "123:4@s.whatsapp.net"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		jid, err := ParseRecipient(s)
		if err != nil {
			return
		}
		// Whatever is accepted is a plain user or a group JID, never a server-only JID.
		if jid.User == "" || (jid.Server != types.DefaultUserServer && jid.Server != types.GroupServer) {
			t.Fatalf("accepted %q as %v", s, jid)
		}
		if jid.Device != 0 {
			t.Fatalf("accepted a device JID: %q", s)
		}
	})
}

func TestValidateConfig(t *testing.T) {
	t.Parallel()
	p := newHarness(t).p
	tests := []struct {
		name  string
		cfg   string
		field string // "" = valid
	}{
		{"phone", `{"to":"+15550001111"}`, ""},
		{"group", `{"to":"123456789-1234567890@g.us"}`, ""},
		{"explicit text", `{"to":"15550001111","message_type":"text"}`, ""},

		{"empty", ``, "to"},
		{"empty object", `{}`, "to"},
		{"blank to", `{"to":"  "}`, "to"},
		{"bad to", `{"to":"hello"}`, "to"},
		{"number to", `{"to":15550001111}`, "to"},
		{"null to", `{"to":null}`, "to"},
		{"message type", `{"to":"15550001111","message_type":"image"}`, "message_type"},
		{"unknown field", `{"to":"15550001111","chat_id":"1"}`, "chat_id"},
		{"trailing", `{"to":"15550001111"} {}`, ""},
		{"array", `[]`, ""},
		{"garbage", `{`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := p.ValidateConfig(json.RawMessage(tc.cfg))
			valid := tc.field == "" && tc.name != "trailing" && tc.name != "array" && tc.name != "garbage"
			if valid {
				require.NoError(t, err)
				return
			}
			ce, ok := errors.AsType[*ConfigError](err)
			require.True(t, ok, "want *ConfigError, got %T (%v)", err, err)
			assert.Equal(t, tc.field, ce.Field)
			assert.NotEmpty(t, ce.Msg)
		})
	}
}

func TestSend_NotConnectedFailsFastWithTypedError(t *testing.T) {
	t.Parallel()
	states := []struct {
		name  string
		setup func(h *harness)
	}{
		{"not started", func(*harness) {}},
		{"unpaired", func(h *harness) { h.start() }},
		{"connecting", func(h *harness) { h.factory.linked = newLinkedFake(); h.start() }},
		{"pairing", func(h *harness) {
			h.start()
			_, err := h.p.StartPairing(context.Background())
			require.NoError(t, err)
		}},
		{"logged out", func(h *harness) {
			c := h.connectLinked()
			c.emit(newLoggedOut())
		}},
		{"stream replaced", func(h *harness) {
			c := h.connectLinked()
			c.emit(newStreamReplaced())
		}},
	}
	for _, tc := range states {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			tc.setup(h)
			start := time.Now()
			res, err := h.p.Send(t.Context(), dest(`{"to":"+15550001111"}`), msg("hi"))
			assert.Less(t, time.Since(start), time.Second, "Send never waits for a connection")
			assert.Equal(t, provider.Result{}, res)

			require.Error(t, err)
			assert.ErrorIs(t, err, provider.ErrNotConnected)
			kind, after := provider.Classify(err)
			assert.Equal(t, provider.KindNotConnected, kind)
			assert.Zero(t, after)
			se, ok := errors.AsType[*provider.SendError](err)
			require.True(t, ok)
			assert.Equal(t, "not_connected", se.Code)
		})
	}
}

func TestSend_Success(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	res, err := h.p.Send(t.Context(), dest(`{"to":"+1 (555) 000-2222"}`), msg("*hello*"))
	require.NoError(t, err)
	assert.Equal(t, "3EB0FAKEID", res.ProviderMessageID)
	c.mu.Lock()
	defer c.mu.Unlock()
	require.Len(t, c.sent, 1)
	assert.Equal(t, "15550002222@s.whatsapp.net", c.sent[0].To.String())
	assert.Equal(t, "*hello*", c.sent[0].Text)

	g := newHarness(t)
	gc := g.connectLinked()
	_, err = g.p.Send(t.Context(), dest(`{"to":"123-456@g.us"}`), msg("x"))
	require.NoError(t, err)
	gc.mu.Lock()
	defer gc.mu.Unlock()
	assert.Equal(t, "123-456@g.us", gc.sent[0].To.String())
}

func TestSend_InputErrorsArePermanent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.connectLinked()
	tests := []struct {
		name string
		d    provider.Destination
		m    provider.Message
		code string
	}{
		{"bad config", dest(`{"to":""}`), msg("x"), "whatsapp_config"},
		{"unknown field", dest(`{"to":"15550001111","x":1}`), msg("x"), "whatsapp_config"},
		{"empty text", dest(`{"to":"15550001111"}`), msg(" \n"), "whatsapp_empty"},
	}
	for _, tc := range tests {
		_, err := h.p.Send(t.Context(), tc.d, tc.m)
		kind, _ := provider.Classify(err)
		assert.Equal(t, provider.KindPermanent, kind, tc.name)
		se, _ := errors.AsType[*provider.SendError](err)
		require.NotNil(t, se)
		assert.Equal(t, tc.code, se.Code, tc.name)
	}
}

func TestSend_ErrorMapping(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		kind provider.ErrorKind
		code string
	}{
		{"not connected", whatsmeow.ErrNotConnected, provider.KindNotConnected, "not_connected"},
		{"not logged in", fmt.Errorf("wrapped: %w", whatsmeow.ErrNotLoggedIn), provider.KindNotConnected, "not_connected"},
		{"ad jid", whatsmeow.ErrRecipientADJID, provider.KindPermanent, "whatsapp_recipient"},
		{"broadcast", whatsmeow.ErrBroadcastListUnsupported, provider.KindPermanent, "whatsapp_recipient"},
		{"unknown server", whatsmeow.ErrUnknownServer, provider.KindPermanent, "whatsapp_recipient"},
		{"timeout", context.DeadlineExceeded, provider.KindRetryable, "whatsapp_send"},
		{"other", errTest, provider.KindRetryable, "whatsapp_send"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			c := h.connectLinked()
			c.sendErr = tc.err
			_, err := h.p.Send(t.Context(), dest(`{"to":"15550001111"}`), msg("hi"))
			kind, _ := provider.Classify(err)
			assert.Equal(t, tc.kind, kind)
			se, ok := errors.AsType[*provider.SendError](err)
			require.True(t, ok)
			assert.Equal(t, tc.code, se.Code)
		})
	}
}

func TestSend_SocketClosedIsNotConnected(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	c.Disconnect() // the socket died but the Disconnected event has not arrived yet
	_, err := h.p.Send(t.Context(), dest(`{"to":"15550001111"}`), msg("hi"))
	assert.ErrorIs(t, err, provider.ErrNotConnected)
}

func TestRateLimits(t *testing.T) {
	t.Parallel()
	p := newHarness(t).p
	specs := p.RateLimits(dest(`{"to":"15550001111"}`))
	require.Len(t, specs, 3)
	assert.Equal(t, provider.LimitSpec{Key: "wa:session", Every: 4 * time.Second, Burst: 1, Jitter: 2 * time.Second}, specs[0])
	assert.Equal(t, provider.LimitSpec{Key: "wa:session:minute", Every: 6 * time.Second, Burst: 3}, specs[1])
	assert.Equal(t, provider.LimitSpec{Key: "wa:session:day", Every: 172800 * time.Millisecond, Burst: 20}, specs[2])

	q := newHarness(t, func(o *Options) {
		o.Limits = LimitOptions{MinInterval: 10 * time.Second, Jitter: 3 * time.Second, PerMinute: 4, DailyCap: 100}
	}).p
	specs = q.RateLimits(provider.Destination{})
	assert.Equal(t, 10*time.Second, specs[0].Every)
	assert.Equal(t, 3*time.Second, specs[0].Jitter)
	assert.Equal(t, 15*time.Second, specs[1].Every)
	assert.Equal(t, 864*time.Second, specs[2].Every)
}

func TestProviderBasics(t *testing.T) {
	t.Parallel()
	p := newHarness(t).p
	assert.Equal(t, "whatsapp", p.Name())
	assert.Equal(t, 4096, p.MaxMessageLength())
	assert.Equal(t, domain.DialectWhatsApp, p.Dialect(nil))
	for _, src := range []domain.SourceKind{domain.SourceGrafana, domain.SourceAlertmanager, "zabbix", ""} {
		assert.Contains(t, p.DefaultTemplate(src), "{{", "source %q", src)
	}
	assert.Equal(t, 100, newHarness(t, func(o *Options) { o.MaxMessageLength = 100 }).p.MaxMessageLength())
	assert.Equal(t, 65536, newHarness(t, func(o *Options) { o.MaxMessageLength = 1 << 30 }).p.MaxMessageLength())

	m := Meta()
	assert.False(t, m.NeedsConnection)
	assert.Equal(t, "WhatsApp", m.DisplayName)
	require.Len(t, m.Fields, 2)
	assert.Equal(t, "to", m.Fields[0].Key)
	assert.True(t, m.Fields[0].Required)
}

func TestEscapeMatchesRender(t *testing.T) {
	t.Parallel()
	p := newHarness(t).p
	f := render.FormatterFor(domain.DialectWhatsApp, nil)
	for _, in := range []string{"", "plain", "*bold* _it_ ~s~ `c`", "snake_case_name", "a * b", "https://e.test/a_b_c?x=1", "emoji 🔥_x_"} {
		assert.Equal(t, f.Escape(in), p.Escape(in), "input %q", in)
	}
}

func TestNew_Validation(t *testing.T) {
	t.Parallel()
	_, err := New(Options{})
	require.Error(t, err, "Sessions is required")
	_, err = New(Options{Sessions: &fakeSessions{}, Dialect: "sqlite"})
	require.Error(t, err, "a nil database handle is rejected")
	_, err = New(Options{Sessions: &fakeSessions{}, Dialect: "mysql"})
	require.Error(t, err)
}

// The device name is a process-wide setting of the library, so this test does not
// run in parallel and puts the previous value back.
func TestNew_DeviceName(t *testing.T) {
	prev := store.DeviceProps.Os
	t.Cleanup(func() { store.DeviceProps.Os = prev })

	_, err := New(Options{Sessions: &fakeSessions{}, factory: &fakeFactory{}})
	require.NoError(t, err)
	assert.Equal(t, *prev, *store.DeviceProps.Os, "without a name the library default stays")

	_, err = New(Options{Sessions: &fakeSessions{}, factory: &fakeFactory{}, DeviceName: "Team Alerts"})
	require.NoError(t, err)
	assert.Equal(t, "Team Alerts", *store.DeviceProps.Os)
}
