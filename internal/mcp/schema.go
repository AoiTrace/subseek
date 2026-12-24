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
    owner_username   TEXT NOT NULL DEFAULT '',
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
	if err := ensureAPITokensOwnerColumn(ctx, db); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `
		INSERT OR IGNORE INTO mcp_settings (id, enabled, server_name, session_ttl_sec)
		VALUES (1, 0, 'subseek', 3600)`); err != nil {
		return fmt.Errorf("mcp EnsureSchema seed: %w", err)
	}
	return nil
}

func ensureAPITokensOwnerColumn(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(api_tokens)`)
	if err != nil {
		return err
	}
	hasOwner := false
	for rows.Next() {
		var (
			cid        int
			name, typ  string
			notNull    int
			dflt       sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &primaryKey); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "owner_username" {
			hasOwner = true
		}
	}
	_ = rows.Close()
	if !hasOwner {
		if _, err := db.ExecContext(ctx, `ALTER TABLE api_tokens ADD COLUMN owner_username TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("mcp EnsureSchema owner_username: %w", err)
		}
	}
	_, _ = db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_api_tokens_owner ON api_tokens(owner_username)`)
	return nil
}
