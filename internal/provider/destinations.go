package provider

import (
	"context"
	"errors"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// DestinationKind classifies one pickable destination.
type DestinationKind string

// The kinds a DestinationLister may report.
const (
	DestContact    DestinationKind = "contact"    // WhatsApp person
	DestGroup      DestinationKind = "group"      // WhatsApp or Telegram group
	DestPrivate    DestinationKind = "private"    // Telegram one-to-one chat
	DestSupergroup DestinationKind = "supergroup" // Telegram supergroup
	DestChannel    DestinationKind = "channel"    // Telegram channel
)

// IsGroupLike reports whether k is a multi-person destination (listed first).
func (k DestinationKind) IsGroupLike() bool {
	return k == DestGroup || k == DestSupergroup || k == DestChannel
}

// DestinationInfo is one entry of the destination picker.
type DestinationInfo struct {
	// Value is the exact string to store in the destination config: the
	// Telegram chat_id, or the WhatsApp "to" (digits, or <id>@g.us).
	Value string
	Kind  DestinationKind
	// Name is a display name. It is untrusted text controlled by other people.
	Name string
	// Detail is short extra text, e.g. "@username", "+49151...", "Group".
	Detail string
}

// DestinationRequest carries what a lister needs besides the context.
type DestinationRequest struct {
	// ConnectionID identifies the connection (Telegram), "" otherwise.
	ConnectionID string
	// Secret is the decrypted connection credential (Telegram bot token). It is
	// never logged or returned.
	Secret secrets.Secret
	// KnownIDs are destination values already used by endpoints on the same
	// connection (Telegram chat ids). A lister may resolve their names.
	KnownIDs []string
}

// DestinationResult is the unfiltered, unsorted answer of a lister.
type DestinationResult struct {
	Items []DestinationInfo
	// Note is a plain-language hint for the admin ("" when nothing to add).
	Note string
}

// DestinationLister is an optional interface of a Provider: it enumerates the
// destinations the account behind the provider can reach, so the UI can offer a
// picker instead of a free-text field. A listing must honour ctx, fail fast and
// never return secrets or raw upstream bodies in its error. A provider that is
// not connected returns an error for which errors.Is(err, ErrNotConnected)
// holds, without contacting the upstream service.
type DestinationLister interface {
	ListDestinations(ctx context.Context, req DestinationRequest) (DestinationResult, error)
}

// ErrDestinationDenied is wrapped by a lister when the upstream service
// rejected the credential (Telegram 401/404): the admin must fix the connection.
var ErrDestinationDenied = errors.New("credential rejected by the provider")
