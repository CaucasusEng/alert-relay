package domain

import (
	"encoding/json"
	"time"
	"uuid"
)

// DefaultOwnerID is the single seeded owner (users.id) of the single-admin model.
const DefaultOwnerID = "default"

// NewID returns a time-ordered UUIDv7 used as primary key of internal rows.
func NewID() string { return uuid.NewV7().String() }

// AuthMode selects how an ingest request proves its identity.
type AuthMode string

// The ingest authentication modes.
const (
	AuthBasic  AuthMode = "basic"  // Authorization: Basic base64(username:secret)
	AuthBearer AuthMode = "bearer" // Authorization: Bearer <secret>
	AuthHeader AuthMode = "header" // <HeaderName>: <secret>
	AuthHMAC   AuthMode = "hmac"   // Grafana HMAC-SHA256 hex signature
)

// EndpointAuth is the non-secret part of ingest authentication.
type EndpointAuth struct {
	Mode            AuthMode      `json:"mode"`
	Username        string        `json:"username,omitempty"`         // basic
	HeaderName      string        `json:"header_name,omitempty"`      // header
	SignatureHeader string        `json:"signature_header,omitempty"` // hmac, default X-Grafana-Alerting-Signature
	TimestampHeader string        `json:"timestamp_header,omitempty"` // hmac, optional
	ReplayWindow    time.Duration `json:"replay_window,omitempty"`    // hmac with timestamp, default ingest.replay_window
}

// Endpoint is one webhook receiver.
type Endpoint struct {
	ID      string // 128-bit random hex, unguessable: it is part of the public URL
	OwnerID string // reserved for multi-user; DefaultOwnerID today
	Name    string
	Source  SourceKind // grafana | alertmanager | auto
	Service string     // provider name: telegram | whatsapp | ...
	// ConnectionID references a shared named connection (Telegram bot token).
	// Empty for providers without credentials (whatsapp).
	ConnectionID string
	// Destination is the provider-typed, validated configuration
	// (Telegram: chat_id, parse_mode, ...). Never contains secrets.
	Destination json.RawMessage
	// Template is the endpoint template; "" means "provider default for the source".
	Template string
	Enabled  bool
	Auth     EndpointAuth
	// RepeatSuppress is the repeat-suppression window; 0 disables it (default).
	RepeatSuppress time.Duration
	// RateLimitPerMin is RESERVED and never read: valid alerts are not rate
	// limited. The column stays to avoid a migration; nothing writes a nonzero
	// value.
	RateLimitPerMin int
	// Timezone is an IANA name used by the date helpers; "" = render.timezone.
	Timezone string
	// Tags are the endpoint's default webhook tags (validated, at most 20);
	// URL args and X-Alert-Relay-Tag-* headers of a request override them.
	// nil when none.
	Tags      map[string]string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// EncryptedSecret is an AES-GCM blob plus the id of the key that sealed it.
type EncryptedSecret struct {
	KeyID string
	Blob  []byte // nonce(12) || ciphertext || tag(16)
}

// EndpointSecret is one valid ingest secret. During rotation an endpoint has two
// rows: label "primary" and label "previous" (the latter with ExpiresAt set).
type EndpointSecret struct {
	ID         string
	EndpointID string
	Label      string // "primary" | "previous"
	Enc        EncryptedSecret
	Hint       string // last 4 characters of the secret, for display only
	CreatedAt  time.Time
	ExpiresAt  time.Time // zero = never
}

// Connection is a shared, named credential set for a provider.
type Connection struct {
	ID                   string
	OwnerID              string
	Provider             string
	Name                 string
	Config               json.RawMessage // non-secret settings
	Secret               EncryptedSecret // e.g. Telegram bot token; zero for providers without one
	Hint                 string
	CreatedAt, UpdatedAt time.Time
}

// RuleAction is what a matching rule does.
type RuleAction string

// The rule actions.
const (
	ActionDeliver RuleAction = "deliver"
	ActionMute    RuleAction = "mute"
)

// Op is a condition operator.
type Op string

// The condition operators.
const (
	OpEq        Op = "eq"
	OpNe        Op = "ne"
	OpIn        Op = "in"
	OpNotIn     Op = "not_in"
	OpRe        Op = "re"
	OpNotRe     Op = "not_re"
	OpContains  Op = "contains"
	OpExists    Op = "exists"
	OpNotExists Op = "not_exists"
)

// Condition tests one field. Field grammar: "label.<name>", "annotation.<name>",
// "group_label.<name>", "common_label.<name>", "tag.<name>" (a webhook tag, see
// AlertGroup.Tags; the name is a valid tag name), "receiver", "status".
type Condition struct {
	Field  string   `json:"field"`
	Op     Op       `json:"op"`
	Value  string   `json:"value,omitempty"`  // eq, ne, re, not_re, contains
	Values []string `json:"values,omitempty"` // in, not_in
}

// Match selects alerts. All populated parts are ANDed.
type Match struct {
	Sources    []SourceKind `json:"sources,omitempty"` // empty = any source
	Status     AlertStatus  `json:"status,omitempty"`  // "" = any
	Conditions []Condition  `json:"conditions,omitempty"`
}

// Rule is an ordered routing rule of one endpoint.
type Rule struct {
	ID         string
	EndpointID string
	Position   int // ascending = evaluated first
	Name       string
	Enabled    bool
	Match      Match
	Action     RuleAction
	// Template overrides the endpoint template; "" inherits.
	Template string
	// DestinationOverride is a JSON object merged over Endpoint.Destination
	// (RFC 7386 merge-patch semantics), then validated by the provider.
	DestinationOverride json.RawMessage
	// Continue keeps evaluating later rules for the matched alerts.
	Continue  bool
	MuteUntil time.Time // zero = mute until the rule is changed (action=mute only)
	CreatedAt time.Time
	UpdatedAt time.Time
}

// DeliveryPlan is the routing output for one rule: the subset of alerts the
// rule claimed, with the effective template and destination.
type DeliveryPlan struct {
	RuleID      string // "" for the implicit default rule
	RuleName    string // "default" for the implicit default rule
	Action      RuleAction
	Group       AlertGroup // sub-group: Alerts subset, Status/Common* recomputed
	Template    string     // effective template text ("" = provider default)
	Destination json.RawMessage
}
