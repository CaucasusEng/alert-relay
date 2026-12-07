package domain

import (
	"encoding/json"
	"time"
)

// Dialect is the markup dialect of a rendered message.
type Dialect string

// The message markup dialects.
const (
	DialectPlain        Dialect = "plain"
	DialectTelegramHTML Dialect = "telegram_html"
	DialectTelegramMDV2 Dialect = "telegram_markdownv2"
	DialectWhatsApp     Dialect = "whatsapp"
	// DialectCustom is used for providers that supply only Provider.Escape.
	DialectCustom Dialect = "custom"
)

// DeliveryStatus is the outbox state. Terminal states: delivered, dead,
// muted, suppressed, cancelled.
type DeliveryStatus string

// The delivery states.
const (
	DeliveryPending    DeliveryStatus = "pending"
	DeliveryLeased     DeliveryStatus = "leased"
	DeliveryDelivered  DeliveryStatus = "delivered"
	DeliveryDead       DeliveryStatus = "dead"
	DeliveryMuted      DeliveryStatus = "muted"      // matched a mute rule; logged, never sent
	DeliverySuppressed DeliveryStatus = "suppressed" // repeat suppression; logged, never sent
	DeliveryCancelled  DeliveryStatus = "cancelled"  // cancelled by an admin
)

// Delivery is one outbox row: one message for one destination.
type Delivery struct {
	ID           string
	EndpointID   string
	RequestID    string // ingest log row; "" if purged
	RuleID       string // "" = default rule
	RuleName     string
	Provider     string
	ConnectionID string
	// Destination is the merged, validated destination snapshot taken at
	// enqueue time (later endpoint edits do not change pending deliveries).
	Destination json.RawMessage
	Message     string // rendered text, final, already fitted to the length limit
	Dialect     Dialect
	Source      SourceKind
	GroupKey    string
	AlertCount  int

	Status        DeliveryStatus
	Attempts      int // counted failures so far
	MaxAttempts   int
	NextAttemptAt time.Time
	LeaseOwner    string
	LeaseUntil    time.Time
	// DedupeKey is the retry-idempotency key (section 8). Unique while set; the
	// maintenance job clears it after the idempotency window.
	DedupeKey string
	IsTest    bool

	LastError         string // sanitized, <= 1 KiB
	LastErrorKind     string // "retryable" | "permanent" | "rate_limited" | "not_connected"
	DeadReason        string // "permanent" | "exhausted" | "expired"
	ProviderMessageID string

	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeliveredAt time.Time
	ExpiresAt   time.Time // CreatedAt + queue.max_age
}

// AttemptOutcome classifies one send attempt.
type AttemptOutcome string

// The send attempt outcomes.
const (
	AttemptOK          AttemptOutcome = "ok"
	AttemptRetry       AttemptOutcome = "retry"        // counted failure, rescheduled
	AttemptPermanent   AttemptOutcome = "permanent"    // dead-lettered
	AttemptDeferred    AttemptOutcome = "deferred"     // not counted (not connected / limiter)
	AttemptRateLimited AttemptOutcome = "rate_limited" // provider 429, not counted
	AttemptExhausted   AttemptOutcome = "exhausted"    // last counted failure, dead-lettered
	AttemptExpired     AttemptOutcome = "expired"      // older than max_age, dead-lettered
)

// Attempt is one row of the per-delivery attempt log.
type Attempt struct {
	ID           string
	DeliveryID   string
	AttemptNo    int // 1-based, counts every attempt including deferred ones
	StartedAt    time.Time
	Duration     time.Duration
	Outcome      AttemptOutcome
	ErrorKind    string
	Error        string // sanitized, <= 1 KiB
	ProviderCode string // e.g. "telegram_403"
	HTTPStatus   int    // 0 if not applicable
}

// RequestOutcome is the final disposition of an ingest request.
type RequestOutcome string

// The ingest request outcomes.
const (
	RequestAccepted     RequestOutcome = "accepted"
	RequestDuplicate    RequestOutcome = "duplicate"
	RequestSuppressed   RequestOutcome = "suppressed"
	RequestMuted        RequestOutcome = "muted"
	RequestUnrecognized RequestOutcome = "unrecognized"
	RequestInvalid      RequestOutcome = "invalid"
	RequestBackpressure RequestOutcome = "backpressure"
	RequestRateLimited  RequestOutcome = "rate_limited"
	RequestError        RequestOutcome = "error"
)

// RequestLog is the ingest log row ("request received, detected source, ...").
// Only requests that passed authentication are logged.
type RequestLog struct {
	ID              string // = request id (UUIDv7)
	EndpointID      string
	ReceivedAt      time.Time
	RemoteIP        string
	Method          string
	ContentLength   int64
	UserAgent       string // truncated to 200 bytes
	SourceRequested SourceKind
	SourceDetected  SourceKind
	DetectOutcome   string // explicit | grafana | alertmanager | ambiguous | fallback
	DetectScore     int
	Format          string
	Outcome         RequestOutcome
	HTTPStatus      int
	AlertCount      int
	FiringCount     int
	GroupKey        string
	TruncatedAlerts int
	Error           string
	Payload         string // raw body if valid UTF-8 and ingest.store_payloads; NULLed by retention
	DurationMS      int64
	// Tags are the effective webhook tags of the request; nil when none.
	Tags map[string]string
}

// WhatsAppState is the connection state machine value (section 11).
type WhatsAppState string

// The WhatsApp connection states.
const (
	WADisconnected WhatsAppState = "disconnected"
	WAPairing      WhatsAppState = "pairing"
	WAConnected    WhatsAppState = "connected"
	WALoggedOut    WhatsAppState = "logged_out"
)

// WhatsAppSession is the display/persistence row (single row, id "default").
// Device keys live in whatsmeow's own tables, not here.
type WhatsAppSession struct {
	ID                 string
	OwnerID            string
	State              WhatsAppState
	JID                string
	Phone              string
	PushName           string
	Platform           string
	Reason             string // logged_out reason, ban/outdated notes
	LastError          string
	PairedAt           time.Time
	LastConnectedAt    time.Time
	LastDisconnectedAt time.Time
	LoggedOutAt        time.Time
	UpdatedAt          time.Time
}

// User is the future multi-user anchor. Today exactly one row: DefaultOwnerID.
type User struct {
	ID        string
	Username  string
	CreatedAt time.Time
}

// AdminSession is a server-side admin login session.
type AdminSession struct {
	IDHash     string // hex(sha256(cookie token)); the token itself is never stored
	UserID     string
	CSRFToken  string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	RemoteIP   string
	UserAgent  string
}
