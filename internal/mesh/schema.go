package mesh

import (
	"context"
	"database/sql"
	"fmt"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS mesh_config (
    id                    INTEGER PRIMARY KEY CHECK (id = 1),
    enabled               INTEGER NOT NULL DEFAULT 0,
    managed_process       INTEGER NOT NULL DEFAULT 0,
    headscale_binary_path TEXT NOT NULL DEFAULT 'headscale',
    server_url            TEXT NOT NULL DEFAULT '',
    listen_addr           TEXT NOT NULL DEFAULT '127.0.0.1:8085',
    metrics_addr          TEXT NOT NULL DEFAULT '127.0.0.1:9090',
    grpc_listen_addr      TEXT NOT NULL DEFAULT '127.0.0.1:50443',
    base_domain           TEXT NOT NULL DEFAULT 'mesh.subseek.internal',
    ip_prefix_v4          TEXT NOT NULL DEFAULT '100.64.0.0/10',
    ip_prefix_v6          TEXT NOT NULL DEFAULT 'fd7a:115c:a1e0::/48',
    derp_enabled          INTEGER NOT NULL DEFAULT 0,
    derp_region_id        INTEGER NOT NULL DEFAULT 900,
    derp_region_code      TEXT NOT NULL DEFAULT 'subseek',
    derp_region_name      TEXT NOT NULL DEFAULT 'Subseek Embedded DERP',
    derp_hostname         TEXT NOT NULL DEFAULT '',
    derp_stun_port        INTEGER NOT NULL DEFAULT 3478,
    derp_port             INTEGER NOT NULL DEFAULT 443,
    derp_ipv4             TEXT NOT NULL DEFAULT '',
    derp_ipv6             TEXT NOT NULL DEFAULT '',
    external_api_url      TEXT NOT NULL DEFAULT '',
    external_api_key_enc  TEXT NOT NULL DEFAULT '',
    acl_policy_json       TEXT NOT NULL DEFAULT '',
    updated_at            DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS mesh_preauth_keys (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    label      TEXT NOT NULL DEFAULT '',
    user_name  TEXT NOT NULL DEFAULT 'default',
    key_hash   TEXT NOT NULL UNIQUE,
    key_prefix TEXT NOT NULL DEFAULT '',
    reusable   INTEGER NOT NULL DEFAULT 0,
    ephemeral  INTEGER NOT NULL DEFAULT 0,
    tags_json  TEXT NOT NULL DEFAULT '[]',
    expires_at DATETIME,
    used_count INTEGER NOT NULL DEFAULT 0,
    revoked_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS mesh_nodes (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    name                 TEXT NOT NULL UNIQUE,
    given_name           TEXT NOT NULL DEFAULT '',
    user_name            TEXT NOT NULL DEFAULT 'default',
    ipv4                 TEXT NOT NULL DEFAULT '',
    ipv6                 TEXT NOT NULL DEFAULT '',
    public_key           TEXT NOT NULL DEFAULT '',
    approved             INTEGER NOT NULL DEFAULT 0,
    routes_json          TEXT NOT NULL DEFAULT '[]',
    approved_routes_json TEXT NOT NULL DEFAULT '[]',
    tags_json            TEXT NOT NULL DEFAULT '[]',
    online               INTEGER NOT NULL DEFAULT 0,
    last_seen_at         DATETIME,
    expires_at           DATETIME,
    expired              INTEGER NOT NULL DEFAULT 0,
    created_at           DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at           DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
`

// EnsureSchema creates mesh tables idempotently and seeds the default disabled config row.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("mesh EnsureSchema: nil db")
	}
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("mesh EnsureSchema: %w", err)
	}
	_, err := db.ExecContext(ctx, `
		INSERT OR IGNORE INTO mesh_config (id, enabled, managed_process, derp_enabled, acl_policy_json)
		VALUES (1, 0, 0, 0, ?)`, DefaultACLPolicy)
	if err != nil {
		return fmt.Errorf("mesh EnsureSchema seed: %w", err)
	}
	return nil
}
