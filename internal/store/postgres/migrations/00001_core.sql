-- +goose Up
-- All timestamps are BIGINT unix epoch milliseconds (UTC). IDs are TEXT.
CREATE TABLE users (
    id          TEXT   PRIMARY KEY,
    username    TEXT   NOT NULL UNIQUE,
    created_at  BIGINT NOT NULL
);
INSERT INTO users (id, username, created_at)
VALUES ('default', 'admin', (extract(epoch FROM now()) * 1000)::BIGINT);

CREATE TABLE connections (
    id             TEXT    PRIMARY KEY,
    owner_id       TEXT    NOT NULL DEFAULT 'default' REFERENCES users (id),
    provider       TEXT    NOT NULL,
    name           TEXT    NOT NULL,
    config         JSONB   NOT NULL DEFAULT '{}',
    secret_blob    BYTEA,
    secret_key_id  TEXT,
    secret_hint    TEXT    NOT NULL DEFAULT '',
    created_at     BIGINT  NOT NULL,
    updated_at     BIGINT  NOT NULL,
    CONSTRAINT uq_connections_name UNIQUE (owner_id, provider, name),
    CONSTRAINT ck_connections_secret CHECK ((secret_blob IS NULL) = (secret_key_id IS NULL))
);

CREATE TABLE endpoints (
    id                       TEXT    PRIMARY KEY,
    owner_id                 TEXT    NOT NULL DEFAULT 'default' REFERENCES users (id),
    name                     TEXT    NOT NULL,
    source                   TEXT    NOT NULL,
    service                  TEXT    NOT NULL,
    connection_id            TEXT    REFERENCES connections (id) ON DELETE RESTRICT,
    destination              JSONB   NOT NULL DEFAULT '{}',
    template                 TEXT    NOT NULL DEFAULT '',
    enabled                  BOOLEAN NOT NULL DEFAULT TRUE,
    auth_mode                TEXT    NOT NULL,
    auth_config              JSONB   NOT NULL DEFAULT '{}',
    repeat_suppress_seconds  INTEGER NOT NULL DEFAULT 0 CHECK (repeat_suppress_seconds >= 0),
    rate_limit_per_min       INTEGER NOT NULL DEFAULT 0 CHECK (rate_limit_per_min >= 0),
    timezone                 TEXT    NOT NULL DEFAULT '',
    created_at               BIGINT  NOT NULL,
    updated_at               BIGINT  NOT NULL,
    CONSTRAINT uq_endpoints_name UNIQUE (owner_id, name)
);
CREATE INDEX idx_endpoints_connection ON endpoints (connection_id);

CREATE TABLE endpoint_secrets (
    id             TEXT   PRIMARY KEY,
    endpoint_id    TEXT   NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    label          TEXT   NOT NULL CHECK (label IN ('primary', 'previous')),
    secret_blob    BYTEA  NOT NULL,
    secret_key_id  TEXT   NOT NULL,
    hint           TEXT   NOT NULL DEFAULT '',
    created_at     BIGINT NOT NULL,
    expires_at     BIGINT NOT NULL DEFAULT 0,  -- 0 = never
    CONSTRAINT uq_endpoint_secrets_label UNIQUE (endpoint_id, label)
);

CREATE TABLE rules (
    id                   TEXT    PRIMARY KEY,
    endpoint_id          TEXT    NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    position             INTEGER NOT NULL,
    name                 TEXT    NOT NULL,
    enabled              BOOLEAN NOT NULL DEFAULT TRUE,
    match_spec           JSONB   NOT NULL DEFAULT '{}',
    action               TEXT    NOT NULL DEFAULT 'deliver' CHECK (action IN ('deliver', 'mute')),
    template             TEXT    NOT NULL DEFAULT '',
    destination_override JSONB   NOT NULL DEFAULT '{}',
    continue_matching    BOOLEAN NOT NULL DEFAULT FALSE,
    mute_until           BIGINT  NOT NULL DEFAULT 0,
    created_at           BIGINT  NOT NULL,
    updated_at           BIGINT  NOT NULL
);
CREATE INDEX idx_rules_endpoint_position ON rules (endpoint_id, position);

CREATE TABLE settings (
    key         TEXT   PRIMARY KEY,
    value       JSONB  NOT NULL,
    updated_at  BIGINT NOT NULL
);

-- +goose Down
DROP TABLE settings;
DROP TABLE rules;
DROP TABLE endpoint_secrets;
DROP TABLE endpoints;
DROP TABLE connections;
DROP TABLE users;
