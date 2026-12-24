package mcp

import (
	"context"
	"database/sql"
	"fmt"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS mcp_settings (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    enabled         INTEGER NOT NULL DEFAULT 0,
    server_name     TEXT NOT NULL DEFAULT 'subseek',
    session_ttl_sec INTEGER NOT NULL DEFAULT 3600,
    updated_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS api_tokens (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    name             TEXT NOT NULL,
    token_hash       TEXT NOT NULL UNIQUE,
    token_prefix     TEXT NOT NULL DEFAULT '',
    scopes_json      TEXT NOT NULL DEFAULT '[]',
    allowed_ips_json TEXT NOT NULL DEFAULT '[]',
    expires_at       DATETIME,
    revoked_at       DATETIME,
    last_used_at     DATETIME,
    last_used_ip     TEXT NOT NULL DEFAULT '',
    created_by       TEXT NOT NULL DEFAULT '',
    created_at       DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_api_tokens_prefix ON api_tokens(token_prefix);
`

// EnsureSchema creates MCP settings and scoped API token tables idempotently (default disabled).
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("mcp EnsureSchema: nil db")
	}
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("mcp EnsureSchema: %w", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT OR IGNORE INTO mcp_settings (id, enabled, server_name, session_ttl_sec)
		VALUES (1, 0, 'subseek', 3600)`); err != nil {
		return fmt.Errorf("mcp EnsureSchema seed: %w", err)
	}
	return nil
}
