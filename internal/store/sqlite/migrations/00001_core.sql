-- +goose Up
-- All timestamps are INTEGER unix epoch milliseconds (UTC). IDs are TEXT.
-- Booleans are INTEGER 0/1, JSON is TEXT guarded by json_valid().
CREATE TABLE users (
    id          TEXT   PRIMARY KEY,
    username    TEXT   NOT NULL UNIQUE,
    created_at  INTEGER NOT NULL
);
INSERT INTO users (id, username, created_at)
VALUES ('default', 'admin', CAST(strftime('%s', 'now') AS INTEGER) * 1000);

CREATE TABLE connections (
    id             TEXT    PRIMARY KEY,
    owner_id       TEXT    NOT NULL DEFAULT 'default' REFERENCES users (id),
    provider       TEXT    NOT NULL,
    name           TEXT    NOT NULL,
    config               TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(config)),
    secret_blob    BLOB,
    secret_key_id  TEXT,
    secret_hint    TEXT    NOT NULL DEFAULT '',
    created_at     INTEGER  NOT NULL,
    updated_at     INTEGER  NOT NULL,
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
    destination          TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(destination)),
    template                 TEXT    NOT NULL DEFAULT '',
    enabled              INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    auth_mode                TEXT    NOT NULL,
    auth_config          TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(auth_config)),
    repeat_suppress_seconds  INTEGER NOT NULL DEFAULT 0 CHECK (repeat_suppress_seconds >= 0),
    rate_limit_per_min       INTEGER NOT NULL DEFAULT 0 CHECK (rate_limit_per_min >= 0),
    timezone                 TEXT    NOT NULL DEFAULT '',
    created_at               INTEGER  NOT NULL,
    updated_at               INTEGER  NOT NULL,
    CONSTRAINT uq_endpoints_name UNIQUE (owner_id, name)
);
CREATE INDEX idx_endpoints_connection ON endpoints (connection_id);

CREATE TABLE endpoint_secrets (
    id             TEXT   PRIMARY KEY,
    endpoint_id    TEXT   NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    label          TEXT   NOT NULL CHECK (label IN ('primary', 'previous')),
    secret_blob    BLOB  NOT NULL,
    secret_key_id  TEXT   NOT NULL,
    hint           TEXT   NOT NULL DEFAULT '',
    created_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL DEFAULT 0,  -- 0 = never
    CONSTRAINT uq_endpoint_secrets_label UNIQUE (endpoint_id, label)
);

CREATE TABLE rules (
    id                   TEXT    PRIMARY KEY,
    endpoint_id          TEXT    NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    position             INTEGER NOT NULL,
    name                 TEXT    NOT NULL,
    enabled              INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    match_spec           TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(match_spec)),
    action               TEXT    NOT NULL DEFAULT 'deliver' CHECK (action IN ('deliver', 'mute')),
    template             TEXT    NOT NULL DEFAULT '',
    destination_override TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(destination_override)),
    continue_matching    INTEGER NOT NULL DEFAULT 0 CHECK (continue_matching IN (0, 1)),
    mute_until           INTEGER  NOT NULL DEFAULT 0,
    created_at           INTEGER  NOT NULL,
    updated_at           INTEGER  NOT NULL
);
CREATE INDEX idx_rules_endpoint_position ON rules (endpoint_id, position);

CREATE TABLE settings (
    key         TEXT   PRIMARY KEY,
    value                TEXT    NOT NULL CHECK (json_valid(value)),
    updated_at  INTEGER NOT NULL
);

-- +goose Down
DROP TABLE settings;
DROP TABLE rules;
DROP TABLE endpoint_secrets;
DROP TABLE endpoints;
DROP TABLE connections;
DROP TABLE users;
