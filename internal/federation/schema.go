package federation

import (
	"context"
	"database/sql"
	"fmt"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS federation_identity (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    public_key      TEXT NOT NULL,
    private_key_enc TEXT NOT NULL,
    updated_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS federation_shares (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    name                 TEXT NOT NULL,
    share_type           TEXT NOT NULL DEFAULT 'server' CHECK (share_type IN ('server','package')),
    server_id            INTEGER NOT NULL DEFAULT 0,
    package_id           INTEGER,
    fixed_inbound_prefix TEXT NOT NULL UNIQUE,
    token_hash           TEXT NOT NULL UNIQUE,
    token_prefix         TEXT NOT NULL DEFAULT '',
    traffic_limit_bytes  INTEGER NOT NULL DEFAULT 0,
    traffic_used_up      INTEGER NOT NULL DEFAULT 0,
    traffic_used_down    INTEGER NOT NULL DEFAULT 0,
    reset_cycle          TEXT NOT NULL DEFAULT 'monthly' CHECK (reset_cycle IN ('none','daily','weekly','monthly')),
    reset_day            INTEGER NOT NULL DEFAULT 1,
    last_reset_at        DATETIME,
    server_multiplier    REAL NOT NULL DEFAULT 1.0,
    max_up_mbps          REAL NOT NULL DEFAULT 0,
    max_down_mbps        REAL NOT NULL DEFAULT 0,
    max_inbounds         INTEGER NOT NULL DEFAULT 10,
    port_start           INTEGER NOT NULL DEFAULT 10000,
    port_end             INTEGER NOT NULL DEFAULT 60000,
    allowed_protocols    TEXT NOT NULL DEFAULT '["vless","vmess","trojan","shadowsocks"]',
    consumer_pub_key     TEXT NOT NULL DEFAULT '',
    enabled              INTEGER NOT NULL DEFAULT 1,
    revoked_at           DATETIME,
    last_seen_at         DATETIME,
    remark               TEXT NOT NULL DEFAULT '',
    created_at           DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at           DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_fed_shares_server ON federation_shares(server_id);

CREATE TABLE IF NOT EXISTS federation_inbounds (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    share_id      INTEGER NOT NULL REFERENCES federation_shares(id) ON DELETE CASCADE,
    tag           TEXT NOT NULL,
    protocol      TEXT NOT NULL,
    transport     TEXT NOT NULL DEFAULT 'raw',
    security      TEXT NOT NULL DEFAULT 'none',
    listen        TEXT NOT NULL DEFAULT '0.0.0.0',
    port          INTEGER NOT NULL,
    settings_json TEXT NOT NULL DEFAULT '{}',
    stream_json   TEXT NOT NULL DEFAULT '{}',
    enabled       INTEGER NOT NULL DEFAULT 1,
    remark        TEXT NOT NULL DEFAULT '',
    created_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(share_id, tag)
);
CREATE INDEX IF NOT EXISTS idx_fed_inbounds_share ON federation_inbounds(share_id);

CREATE TABLE IF NOT EXISTS federation_users (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    share_id    INTEGER NOT NULL REFERENCES federation_shares(id) ON DELETE CASCADE,
    inbound_tag TEXT NOT NULL,
    email       TEXT NOT NULL,
    uuid        TEXT NOT NULL DEFAULT '',
    secret_enc  TEXT NOT NULL DEFAULT '',
    protocol    TEXT NOT NULL DEFAULT '',
    enabled     INTEGER NOT NULL DEFAULT 1,
    updated_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(share_id, inbound_tag, email)
);
CREATE INDEX IF NOT EXISTS idx_fed_users_share ON federation_users(share_id);

CREATE TABLE IF NOT EXISTS federation_peers (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    name                 TEXT NOT NULL,
    owner_url            TEXT NOT NULL,
    token_enc            TEXT NOT NULL,
    token_hash           TEXT NOT NULL UNIQUE,
    token_prefix         TEXT NOT NULL DEFAULT '',
    fixed_inbound_prefix TEXT NOT NULL,
    owner_pub_key        TEXT NOT NULL DEFAULT '',
    is_federated         INTEGER NOT NULL DEFAULT 1 CHECK (is_federated = 1),
    sync_enabled         INTEGER NOT NULL DEFAULT 0,
    status               TEXT NOT NULL DEFAULT 'pending',
    last_error           TEXT NOT NULL DEFAULT '',
    last_sync_at         DATETIME,
    last_status_json     TEXT NOT NULL DEFAULT '{}',
    created_at           DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at           DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS federation_local_node_flags (
    server_id    INTEGER PRIMARY KEY,
    is_federated INTEGER NOT NULL DEFAULT 1,
    peer_id      INTEGER,
    updated_at   DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
`

// EnsureSchema creates all federation tables idempotently.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("federation EnsureSchema: nil db")
	}
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("federation EnsureSchema: %w", err)
	}
	return nil
}
