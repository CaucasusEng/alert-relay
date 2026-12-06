-- +goose Up
CREATE TABLE admin_sessions (
    id_hash       TEXT   PRIMARY KEY,                 -- hex(sha256(cookie token))
    user_id       TEXT   NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    csrf_token    TEXT   NOT NULL,
    created_at    INTEGER NOT NULL,
    last_seen_at  INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    remote_ip     TEXT   NOT NULL DEFAULT '',
    user_agent    TEXT   NOT NULL DEFAULT ''
);
CREATE INDEX idx_admin_sessions_expires ON admin_sessions (expires_at);
CREATE INDEX idx_admin_sessions_user    ON admin_sessions (user_id);

-- Display/persistence metadata only. Device keys live in whatsmeow_* tables.
CREATE TABLE whatsapp_sessions (
    id                    TEXT   PRIMARY KEY,         -- always 'default' in v1
    owner_id              TEXT   NOT NULL DEFAULT 'default' REFERENCES users (id),
    state                 TEXT   NOT NULL,
    jid                   TEXT   NOT NULL DEFAULT '',
    phone                 TEXT   NOT NULL DEFAULT '',
    push_name             TEXT   NOT NULL DEFAULT '',
    platform              TEXT   NOT NULL DEFAULT '',
    reason                TEXT   NOT NULL DEFAULT '',
    last_error            TEXT   NOT NULL DEFAULT '',
    paired_at             INTEGER NOT NULL DEFAULT 0,
    last_connected_at     INTEGER NOT NULL DEFAULT 0,
    last_disconnected_at  INTEGER NOT NULL DEFAULT 0,
    logged_out_at         INTEGER NOT NULL DEFAULT 0,
    updated_at            INTEGER NOT NULL
);

-- +goose Down
DROP TABLE whatsapp_sessions;
DROP TABLE admin_sessions;
