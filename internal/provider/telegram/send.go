package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/provider"
)

// sendMessageRequest is the JSON body of sendMessage. disable_web_page_preview
// is deliberately absent: it was removed in Bot API 7.0 and is expressed as
// link_preview_options.is_disabled.
type sendMessageRequest struct {
	ChatID             any                 `json:"chat_id"`
	MessageThreadID    int64               `json:"message_thread_id,omitempty"`
	Text               string              `json:"text"`
	ParseMode          string              `json:"parse_mode,omitempty"`
	LinkPreviewOptions *linkPreviewOptions `json:"link_preview_options,omitempty"`
}

type linkPreviewOptions struct {
	IsDisabled bool `json:"is_disabled"`
}

// maxSendRequests bounds the requests of one Send: the original, one retry
// after a chat migration and one plain-text fallback (each happens at most once).
const maxSendRequests = 3

// Send implements provider.Provider. It posts one sendMessage and returns:
//
//   - Result{ProviderMessageID} on success;
//   - on 400 "can't parse entities": one retry with the plain visible text and no
//     parse_mode, Detail "fallback_plain" (a second failure is permanent);
//   - on 400 with parameters.migrate_to_chat_id: one retry with the new chat id
//     and Result.DestinationPatch {"chat_id":"<new>"};
//   - a *provider.SendError otherwise (see apiResponse.failure).
//
// The token never appears in the returned error, the Result or any log record.
func (p *Provider) Send(ctx context.Context, dest provider.Destination, msg provider.Message) (provider.Result, error) {
	cfg, err := ParseConfig(dest.Config)
	if err != nil {
		return provider.Result{}, provider.Permanent(err, "telegram_config")
	}
	token := dest.Secret.Reveal()
	if err := checkToken(token); err != nil {
		return provider.Result{}, err
	}
	if strings.TrimSpace(msg.Text) == "" {
		return provider.Result{}, provider.Permanent(errors.New("telegram: message text is empty"), "telegram_empty")
	}

	req := sendMessageRequest{
		ChatID:          cfg.wireChatID(),
		MessageThreadID: cfg.ThreadID,
		Text:            msg.Text,
		ParseMode:       effectiveParseMode(msg.Dialect, cfg),
	}
	if cfg.DisableWebPagePreview {
		req.LinkPreviewOptions = &linkPreviewOptions{IsDisabled: true}
	}
	originalMode := req.ParseMode

	var res provider.Result
	var details []string
	migrated, fellBack := false, false

	for range maxSendRequests {
		resp, err := p.call(ctx, token, http.MethodPost, "sendMessage", req)
		if err != nil {
			return provider.Result{}, err
		}
		serr := resp.failure()
		if serr == nil {
			res.ProviderMessageID = messageID(resp.body.Result)
			res.Detail = strings.Join(details, ",")
			p.log.DebugContext(ctx, "telegram message sent",
				"delivery_id", msg.DeliveryID, "attempt", msg.Attempt, "detail", res.Detail)
			return res, nil
		}

		if newID, ok := resp.migratedChatID(); ok && !migrated {
			migrated = true
			req.ChatID = newID
			res.DestinationPatch = patchChatID(newID)
			details = append(details, "migrated_chat_id")
			p.log.InfoContext(ctx, "telegram chat migrated", "delivery_id", msg.DeliveryID)
			continue
		}
		if resp.isParseError() && !fellBack && req.ParseMode != "" {
			fellBack = true
			req.Text = stripMarkup(msg.Text, originalMode)
			req.ParseMode = ""
			details = append(details, "fallback_plain")
			p.log.WarnContext(ctx, "telegram markup rejected, retrying as plain text", "delivery_id", msg.DeliveryID)
			continue
		}

		p.log.DebugContext(ctx, "telegram send failed",
			"delivery_id", msg.DeliveryID, "attempt", msg.Attempt, "status", resp.status, "code", serr.Code)
		return provider.Result{}, serr
	}
	// Unreachable: after both special cases were used the loop returns above.
	return provider.Result{}, provider.Retryable(errors.New("telegram: send retry limit reached"), "telegram_retry_limit")
}

// messageID extracts result.message_id; "" if absent (the send still succeeded).
func messageID(result json.RawMessage) string {
	var m struct {
		MessageID int64 `json:"message_id"`
	}
	if json.Unmarshal(result, &m) != nil || m.MessageID == 0 {
		return ""
	}
	return strconv.FormatInt(m.MessageID, 10)
}
