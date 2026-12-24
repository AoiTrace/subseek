package probe

import (
	"context"
	"database/sql"
	"fmt"
)

const probeSchemaSQL = `
-- 1. Probe portal & disguise mode configuration (singleton row id = 1)
CREATE TABLE IF NOT EXISTS probe_portal_settings (
    id                        INTEGER PRIMARY KEY CHECK (id = 1),
    enabled                   INTEGER NOT NULL DEFAULT 1,
    disguise_mode             INTEGER NOT NULL DEFAULT 0,
    require_token_for_api     INTEGER NOT NULL DEFAULT 1,
    probe_token_hash          TEXT NOT NULL DEFAULT '',
    probe_token_prefix        TEXT NOT NULL DEFAULT '',
    site_title                TEXT NOT NULL DEFAULT 'Subseek Status',
    globe_enabled             INTEGER NOT NULL DEFAULT 1,
    ping_alert_loss_pct       REAL NOT NULL DEFAULT 5.0,
    ping_alert_p95_ms         REAL NOT NULL DEFAULT 220.0,
    ping_alert_jitter_ms      REAL NOT NULL DEFAULT 40.0,
    gfw_consensus_min_sources INTEGER NOT NULL DEFAULT 2,
    gfw_auto_announce         INTEGER NOT NULL DEFAULT 1,
    schedule_enabled          INTEGER NOT NULL DEFAULT 0,
    schedule_interval_sec     INTEGER NOT NULL DEFAULT 300,
    updated_at                DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 2. Historical telemetry samples for public/admin series and burn-rate / peak insights
CREATE TABLE IF NOT EXISTS probe_server_samples (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id   INTEGER NOT NULL,
    sampled_at  DATETIME NOT NULL,
    cpu_pct     REAL NOT NULL DEFAULT 0,
    mem_pct     REAL NOT NULL DEFAULT 0,
    disk_pct    REAL NOT NULL DEFAULT 0,
    load1       REAL NOT NULL DEFAULT 0,
    net_rx_bps  REAL NOT NULL DEFAULT 0,
    net_tx_bps  REAL NOT NULL DEFAULT 0,
    used_bytes  INTEGER NOT NULL DEFAULT 0,
    limit_bytes INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_probe_samples_srv_time ON probe_server_samples(server_id, sampled_at DESC);

-- 3. Multi-province China telecom/unicom/mobile ping metrics (historical)
CREATE TABLE IF NOT EXISTS probe_cn_pings (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id  INTEGER NOT NULL,
    target_id  TEXT NOT NULL,
    province   TEXT NOT NULL DEFAULT '',
    carrier    TEXT NOT NULL DEFAULT '',
    min_ms     REAL NOT NULL DEFAULT 0,
    avg_ms     REAL NOT NULL DEFAULT 0,
    p50_ms     REAL NOT NULL DEFAULT 0,
    p95_ms     REAL NOT NULL DEFAULT 0,
    jitter_ms  REAL NOT NULL DEFAULT 0,
    loss_pct   REAL NOT NULL DEFAULT 0,
    checked_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_probe_cn_pings_srv_time ON probe_cn_pings(server_id, checked_at DESC);
CREATE INDEX IF NOT EXISTS idx_probe_cn_pings_srv_target ON probe_cn_pings(server_id, target_id, checked_at DESC);

-- 4. Latest ISP return routes per server and carrier
CREATE TABLE IF NOT EXISTS probe_return_routes (
    server_id    INTEGER NOT NULL,
    carrier      TEXT NOT NULL,
    route_code   TEXT NOT NULL DEFAULT '',
    route_label  TEXT NOT NULL DEFAULT '',
    asn          TEXT NOT NULL DEFAULT '',
    hops_json    TEXT NOT NULL DEFAULT '[]',
    checked_at   DATETIME NOT NULL,
    PRIMARY KEY (server_id, carrier)
);

-- 5. Latest 24-item media / AI / exchange unlock statuses per server
CREATE TABLE IF NOT EXISTS probe_media_unlocks (
    server_id   INTEGER NOT NULL,
    item_id     TEXT NOT NULL,
    name        TEXT NOT NULL DEFAULT '',
    category    TEXT NOT NULL DEFAULT 'streaming',
    status      TEXT NOT NULL DEFAULT 'unknown',
    region      TEXT NOT NULL DEFAULT '',
    prev_status TEXT NOT NULL DEFAULT '',
    prev_region TEXT NOT NULL DEFAULT '',
    latency_ms  INTEGER NOT NULL DEFAULT 0,
    detail      TEXT NOT NULL DEFAULT '',
    checked_at  DATETIME NOT NULL,
    PRIMARY KEY (server_id, item_id)
);
CREATE INDEX IF NOT EXISTS idx_probe_media_cat ON probe_media_unlocks(category);

-- 6. Ping P50/P95/jitter/loss threshold alert events
CREATE TABLE IF NOT EXISTS probe_alerts (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id    INTEGER NOT NULL,
    server_name  TEXT NOT NULL DEFAULT '',
    alert_type   TEXT NOT NULL,
    target_id    TEXT NOT NULL DEFAULT '',
    province     TEXT NOT NULL DEFAULT '',
    carrier      TEXT NOT NULL DEFAULT '',
    metric_value REAL NOT NULL DEFAULT 0,
    threshold    REAL NOT NULL DEFAULT 0,
    severity     TEXT NOT NULL DEFAULT 'warning',
    message      TEXT NOT NULL DEFAULT '',
    acknowledged INTEGER NOT NULL DEFAULT 0,
    created_at   DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_probe_alerts_time ON probe_alerts(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_probe_alerts_srv_type ON probe_alerts(server_id, alert_type, target_id, created_at DESC);

-- 7. Multi-source GFW block/recovery consensus state machine
CREATE TABLE IF NOT EXISTS probe_gfw_states (
    node_key           TEXT PRIMARY KEY,
    server_id          INTEGER NOT NULL DEFAULT 0,
    server_name        TEXT NOT NULL DEFAULT '',
    state              TEXT NOT NULL DEFAULT 'normal' CHECK (state IN ('normal','blocked')),
    blocked_sources    INTEGER NOT NULL DEFAULT 0,
    reachable_sources  INTEGER NOT NULL DEFAULT 0,
    total_sources      INTEGER NOT NULL DEFAULT 0,
    consecutive_blocks INTEGER NOT NULL DEFAULT 0,
    consecutive_ok     INTEGER NOT NULL DEFAULT 0,
    sources_json       TEXT NOT NULL DEFAULT '{}',
    last_transition_at DATETIME,
    last_announced_at  DATETIME,
    updated_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 8. Immutable audit log of GFW block/recovery consensus events
CREATE TABLE IF NOT EXISTS probe_gfw_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    node_key        TEXT NOT NULL,
    server_id       INTEGER NOT NULL DEFAULT 0,
    server_name     TEXT NOT NULL DEFAULT '',
    previous_state  TEXT NOT NULL,
    new_state       TEXT NOT NULL,
    action          TEXT NOT NULL CHECK (action IN ('blocked','recovered')),
    blocked_sources INTEGER NOT NULL DEFAULT 0,
    reach_sources   INTEGER NOT NULL DEFAULT 0,
    sources_summary TEXT NOT NULL DEFAULT '',
    detail          TEXT NOT NULL DEFAULT '',
    announced       INTEGER NOT NULL DEFAULT 0,
    occurred_at     DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_probe_gfw_events_time ON probe_gfw_events(occurred_at DESC);
`

// EnsureSchema creates all internal/probe tables idempotently and initializes the singleton settings row.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("probe schema requires non-nil *sql.DB")
	}
	if _, err := db.ExecContext(ctx, probeSchemaSQL); err != nil {
		return fmt.Errorf("create probe schema: %w", err)
	}
	_, err := db.ExecContext(ctx, `
		INSERT OR IGNORE INTO probe_portal_settings (
			id, enabled, disguise_mode, require_token_for_api,
			probe_token_hash, probe_token_prefix, site_title, globe_enabled,
			ping_alert_loss_pct, ping_alert_p95_ms, ping_alert_jitter_ms,
			gfw_consensus_min_sources, gfw_auto_announce,
			schedule_enabled, schedule_interval_sec
		) VALUES (1, 1, 0, 1, '', '', ?, 1, ?, ?, ?, ?, 1, 0, ?)
	`,
		DefaultSiteTitle,
		DefaultPingAlertLossPct,
		DefaultPingAlertP95Ms,
		DefaultPingAlertJitterMs,
		DefaultGFWMinSources,
		DefaultScheduleIntervalSec,
	)
	if err != nil {
		return fmt.Errorf("seed probe portal settings: %w", err)
	}
	return nil
}
