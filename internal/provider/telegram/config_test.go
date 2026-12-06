package telegram

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

func TestValidateConfig(t *testing.T) {
	t.Parallel()
	p, err := New(Options{})
	require.NoError(t, err)

	tests := []struct {
		name  string
		cfg   string
		field string // "" = valid
	}{
		{"minimal numeric string", `{"chat_id":"-1001234567890"}`, ""},
		{"positive user id", `{"chat_id":"123456789"}`, ""},
		{"integer chat id", `{"chat_id":-1001234567890}`, ""},
		{"username", `{"chat_id":"@ops_alerts"}`, ""},
		{"full", `{"chat_id":"-1001","parse_mode":"MarkdownV2","thread_id":12,"disable_web_page_preview":true}`, ""},
		{"parse_mode none", `{"chat_id":"-1001","parse_mode":"none"}`, ""},
		{"parse_mode HTML explicit", `{"chat_id":"-1001","parse_mode":"HTML"}`, ""},
		{"thread zero", `{"chat_id":"-1001","thread_id":0}`, ""},
		{"thread max", `{"chat_id":"-1001","thread_id":2147483647}`, ""},

		{"nil", ``, "chat_id"},
		{"empty object", `{}`, "chat_id"},
		{"null", `null`, "chat_id"},
		{"empty chat id", `{"chat_id":""}`, "chat_id"},
		{"null chat id", `{"chat_id":null}`, "chat_id"},
		{"zero chat id", `{"chat_id":"0"}`, "chat_id"},
		{"float chat id", `{"chat_id":1.5}`, "chat_id"},
		{"bool chat id", `{"chat_id":true}`, "chat_id"},
		{"chat id with spaces", `{"chat_id":" -1001"}`, "chat_id"},
		{"chat id text", `{"chat_id":"general"}`, "chat_id"},
		{"short username", `{"chat_id":"@abc"}`, "chat_id"},
		{"username with dash", `{"chat_id":"@my-channel"}`, "chat_id"},
		{"huge numeric", `{"chat_id":"1234567890123456789012"}`, "chat_id"},
		{"legacy Markdown", `{"chat_id":"-1001","parse_mode":"Markdown"}`, "parse_mode"},
		{"lowercase html", `{"chat_id":"-1001","parse_mode":"html"}`, "parse_mode"},
		{"negative thread", `{"chat_id":"-1001","thread_id":-1}`, "thread_id"},
		{"huge thread", `{"chat_id":"-1001","thread_id":2147483648}`, "thread_id"},
		{"thread as string", `{"chat_id":"-1001","thread_id":"12"}`, "thread_id"},
		{"preview as string", `{"chat_id":"-1001","disable_web_page_preview":"yes"}`, "disable_web_page_preview"},
		{"unknown field", `{"chat_id":"-1001","bot_token":"x"}`, "bot_token"},
		{"trailing data", `{"chat_id":"-1001"} {"chat_id":"-1002"}`, ""},
		{"array", `[]`, ""},
		{"not json", `chat_id=-1001`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := p.ValidateConfig(json.RawMessage(tc.cfg))
			wantValid := tc.field == "" && tc.name != "trailing data" && tc.name != "array" && tc.name != "not json"
			if wantValid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			ce, ok := err.(*ConfigError) //nolint:errorlint // ParseConfig returns the concrete type directly
			require.True(t, ok, "want *ConfigError, got %T", err)
			assert.Equal(t, tc.field, ce.Field)
			assert.NotEmpty(t, ce.Msg)
		})
	}
}

func TestParseConfig_Normalises(t *testing.T) {
	t.Parallel()
	cfg, err := ParseConfig(json.RawMessage(`{"chat_id":-100123,"thread_id":7,"disable_web_page_preview":true}`))
	require.NoError(t, err)
	assert.Equal(t, Config{ChatID: "-100123", ThreadID: 7, DisableWebPagePreview: true}, cfg)
	assert.Equal(t, int64(-100123), cfg.wireChatID())
	assert.True(t, cfg.isGroupLike())

	cfg, err = ParseConfig(json.RawMessage(`{"chat_id":"42"}`))
	require.NoError(t, err)
	assert.False(t, cfg.isGroupLike())
}

func TestDialect(t *testing.T) {
	t.Parallel()
	p, err := New(Options{})
	require.NoError(t, err)
	tests := []struct {
		name string
		cfg  string
		want domain.Dialect
	}{
		{"default html", `{"chat_id":"-1"}`, domain.DialectTelegramHTML},
		{"explicit html", `{"chat_id":"-1","parse_mode":"HTML"}`, domain.DialectTelegramHTML},
		{"markdownv2", `{"chat_id":"-1","parse_mode":"MarkdownV2"}`, domain.DialectTelegramMDV2},
		{"none is plain", `{"chat_id":"-1","parse_mode":"none"}`, domain.DialectPlain},
		{"invalid config falls back to html", `{"chat_id":"-1","parse_mode":"bogus"}`, domain.DialectTelegramHTML},
		{"empty config", ``, domain.DialectTelegramHTML},
		{"garbage", `{`, domain.DialectTelegramHTML},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, p.Dialect(json.RawMessage(tc.cfg)), tc.name)
	}
}
