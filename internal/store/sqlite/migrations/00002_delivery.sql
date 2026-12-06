-- +goose Up
CREATE TABLE requests (
    id                TEXT    PRIMARY KEY,                -- request id (UUIDv7)
    endpoint_id       TEXT    NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    received_at       INTEGER  NOT NULL,
    remote_ip         TEXT    NOT NULL DEFAULT '',
    method            TEXT    NOT NULL DEFAULT '',
    content_length    INTEGER  NOT NULL DEFAULT 0,
    user_agent        TEXT    NOT NULL DEFAULT '',
    source_requested  TEXT    NOT NULL DEFAULT '',
    source_detected   TEXT    NOT NULL DEFAULT '',
    detect_outcome    TEXT    NOT NULL DEFAULT '',
    detect_score      INTEGER NOT NULL DEFAULT 0,
    format            TEXT    NOT NULL DEFAULT '',
    outcome           TEXT    NOT NULL,
    http_status       INTEGER NOT NULL,
    alert_count       INTEGER NOT NULL DEFAULT 0,
    firing_count      INTEGER NOT NULL DEFAULT 0,
    group_key         TEXT    NOT NULL DEFAULT '',
    truncated_alerts  INTEGER NOT NULL DEFAULT 0,
    error             TEXT    NOT NULL DEFAULT '',
    payload           TEXT,                               -- raw body; NULLed by retention
    duration_ms       INTEGER  NOT NULL DEFAULT 0
);
CREATE INDEX idx_requests_endpoint_received ON requests (endpoint_id, received_at DESC, id DESC);
CREATE INDEX idx_requests_received          ON requests (received_at);
CREATE INDEX idx_requests_payload           ON requests (received_at) WHERE payload IS NOT NULL;

CREATE TABLE deliveries (
    id                  TEXT    PRIMARY KEY,
    endpoint_id         TEXT    NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    request_id          TEXT    REFERENCES requests (id) ON DELETE SET NULL,
    rule_id             TEXT    NOT NULL DEFAULT '',
    rule_name           TEXT    NOT NULL DEFAULT '',
    provider            TEXT    NOT NULL,
    connection_id       TEXT    NOT NULL DEFAULT '',
    destination          TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(destination)),
    message             TEXT    NOT NULL,
    dialect             TEXT    NOT NULL,
    source              TEXT    NOT NULL,
    group_key           TEXT    NOT NULL DEFAULT '',
    alert_count         INTEGER NOT NULL DEFAULT 0,
    status              TEXT    NOT NULL CHECK (status IN
                          ('pending','leased','delivered','dead','muted','suppressed','cancelled')),
    attempts            INTEGER NOT NULL DEFAULT 0,
    max_attempts        INTEGER NOT NULL,
    next_attempt_at     INTEGER  NOT NULL,
    lease_owner         TEXT    NOT NULL DEFAULT '',
    lease_until         INTEGER  NOT NULL DEFAULT 0,
    dedupe_key          TEXT,
    is_test              INTEGER NOT NULL DEFAULT 0 CHECK (is_test IN (0, 1)),
    last_error          TEXT    NOT NULL DEFAULT '',
    last_error_kind     TEXT    NOT NULL DEFAULT '',
    dead_reason         TEXT    NOT NULL DEFAULT '',
    provider_message_id TEXT    NOT NULL DEFAULT '',
    created_at          INTEGER  NOT NULL,
    updated_at          INTEGER  NOT NULL,
    delivered_at        INTEGER  NOT NULL DEFAULT 0,
    expires_at          INTEGER  NOT NULL
);
-- Retry idempotency: unique while set; the retention job and Enqueue clear it
-- once the idempotency window has passed.
CREATE UNIQUE INDEX uq_deliveries_dedupe ON deliveries (dedupe_key) WHERE dedupe_key IS NOT NULL;
-- Claim path (both are tiny: only live rows are indexed).
CREATE INDEX idx_deliveries_due    ON deliveries (next_attempt_at, id) WHERE status = 'pending';
CREATE INDEX idx_deliveries_leased ON deliveries (lease_until)         WHERE status = 'leased';
-- Admin list and retention.
CREATE INDEX idx_deliveries_endpoint_created ON deliveries (endpoint_id, created_at DESC, id DESC);
CREATE INDEX idx_deliveries_terminal ON deliveries (updated_at)
    WHERE status IN ('delivered','dead','muted','suppressed','cancelled');
CREATE INDEX idx_deliveries_dedupe_clear ON deliveries (created_at) WHERE dedupe_key IS NOT NULL;
CREATE INDEX idx_deliveries_request ON deliveries (request_id);

CREATE TABLE delivery_attempts (
    id             TEXT    PRIMARY KEY,
    delivery_id    TEXT    NOT NULL REFERENCES deliveries (id) ON DELETE CASCADE,
    attempt_no     INTEGER NOT NULL,
    started_at     INTEGER  NOT NULL,
    duration_ms    INTEGER  NOT NULL DEFAULT 0,
    outcome        TEXT    NOT NULL,
    error_kind     TEXT    NOT NULL DEFAULT '',
    error          TEXT    NOT NULL DEFAULT '',
    provider_code  TEXT    NOT NULL DEFAULT '',
    http_status    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_attempts_delivery ON delivery_attempts (delivery_id, attempt_no);

CREATE TABLE repeat_state (
    endpoint_id       TEXT   NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    state_hash        TEXT   NOT NULL,
    last_notified_at  INTEGER NOT NULL,
    expires_at        INTEGER NOT NULL,
    PRIMARY KEY (endpoint_id, state_hash)
);
CREATE INDEX idx_repeat_state_expires ON repeat_state (expires_at);

-- +goose Down
DROP TABLE repeat_state;
DROP TABLE delivery_attempts;
DROP TABLE deliveries;
DROP TABLE requests;
