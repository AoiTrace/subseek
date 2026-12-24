package branding

import (
	"context"
	"database/sql"
	"fmt"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS branding_config (
    id                     INTEGER PRIMARY KEY CHECK (id = 1),
    site_title             TEXT NOT NULL DEFAULT 'Subseek',
    site_subtitle          TEXT NOT NULL DEFAULT '网络与订阅控制面板',
    site_description       TEXT NOT NULL DEFAULT '',
    logo_url               TEXT NOT NULL DEFAULT '',
    favicon_url            TEXT NOT NULL DEFAULT '',
    footer_text            TEXT NOT NULL DEFAULT 'Powered by Subseek',
    default_theme          TEXT NOT NULL DEFAULT 'glass' CHECK (default_theme IN ('glass','blackgold','flat','anime')),
    wallpaper_opacity      INTEGER NOT NULL DEFAULT 80,
    glass_blur_px          INTEGER NOT NULL DEFAULT 22,
    glass_saturate_pct     INTEGER NOT NULL DEFAULT 150,
    custom_css_enabled     INTEGER NOT NULL DEFAULT 1,
    auto_sync_enabled      INTEGER NOT NULL DEFAULT 0,
    auto_sync_interval_min INTEGER NOT NULL DEFAULT 60,
    updated_at             DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS branding_css_profiles (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT NOT NULL,
    source_type    TEXT NOT NULL DEFAULT 'inline' CHECK (source_type IN ('inline','remote_url')),
    inline_css     TEXT NOT NULL DEFAULT '',
    remote_url     TEXT NOT NULL DEFAULT '',
    cached_css     TEXT NOT NULL DEFAULT '',
    enabled        INTEGER NOT NULL DEFAULT 1,
    sort_order     INTEGER NOT NULL DEFAULT 0,
    last_synced_at DATETIME,
    last_error     TEXT NOT NULL DEFAULT '',
    created_at     DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at     DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_branding_css_sort ON branding_css_profiles(sort_order ASC, id ASC);
`

// EnsureSchema creates branding tables idempotently and seeds the default config row.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("branding EnsureSchema: nil db")
	}
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("branding EnsureSchema: %w", err)
	}
	_, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO branding_config (id) VALUES (1)`)
	if err != nil {
		return fmt.Errorf("branding EnsureSchema seed: %w", err)
	}
	return nil
}
