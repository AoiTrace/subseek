package storage

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const subseekSchemaSQL = `
-- 1. Server groups
CREATE TABLE IF NOT EXISTS server_groups (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 2. Remote servers (full / monitor_only / lite_landing and ws / http / pull)
CREATE TABLE IF NOT EXISTS servers (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    name                TEXT NOT NULL,
    host                TEXT NOT NULL,
    agent_domain        TEXT NOT NULL DEFAULT '',
    backup_master_urls  TEXT NOT NULL DEFAULT '[]',
    group_id            INTEGER REFERENCES server_groups(id) ON DELETE SET NULL,
    role                TEXT NOT NULL DEFAULT 'full' CHECK (role IN ('full','monitor_only','lite_landing')),
    comm_mode           TEXT NOT NULL DEFAULT 'ws' CHECK (comm_mode IN ('ws','http','pull')),
    xray_mode           TEXT NOT NULL DEFAULT 'embedded' CHECK (xray_mode IN ('embedded','external','disabled')),
    token_hash          TEXT NOT NULL UNIQUE,
    token_prefix        TEXT NOT NULL DEFAULT '',
    hmac_secret_enc     TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'offline' CHECK (status IN ('online','offline','upgrading','error')),
    agent_version       TEXT NOT NULL DEFAULT '',
    xray_version        TEXT NOT NULL DEFAULT '',
    region              TEXT NOT NULL DEFAULT '',
    traffic_source      TEXT NOT NULL DEFAULT 'xray' CHECK (traffic_source IN ('xray','nic')),
    traffic_unit        INTEGER NOT NULL DEFAULT 1024 CHECK (traffic_unit IN (1000,1024)),
    traffic_direction   TEXT NOT NULL DEFAULT 'both' CHECK (traffic_direction IN ('up','down','both','max')),
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up     INTEGER NOT NULL DEFAULT 0,
    traffic_used_down   INTEGER NOT NULL DEFAULT 0,
    reset_cycle         TEXT NOT NULL DEFAULT 'monthly' CHECK (reset_cycle IN ('none','daily','weekly','monthly','quarterly','yearly')),
    reset_day           INTEGER NOT NULL DEFAULT 1,
    last_reset_at       DATETIME,
    last_seen_at        DATETIME,
    config_version      INTEGER NOT NULL DEFAULT 0,
    capabilities_json   TEXT NOT NULL DEFAULT '{}',
    metrics_json        TEXT NOT NULL DEFAULT '{}',
    sort_order          INTEGER NOT NULL DEFAULT 0,
    remark              TEXT NOT NULL DEFAULT '',
    ddns_enabled        INTEGER NOT NULL DEFAULT 0,
    ipv6_enabled        INTEGER NOT NULL DEFAULT 0,
    self_steal_enabled  INTEGER NOT NULL DEFAULT 0,
    hide_ip             INTEGER NOT NULL DEFAULT 0,
    expires_at          DATETIME,
    renewal_price       REAL NOT NULL DEFAULT 0,
    renewal_currency    TEXT NOT NULL DEFAULT 'CNY',
    renewal_cycle       TEXT NOT NULL DEFAULT 'monthly',
    traffic_calibrated_bytes INTEGER NOT NULL DEFAULT 0,
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_servers_group ON servers(group_id);
CREATE INDEX IF NOT EXISTS idx_servers_status ON servers(status);

-- 3. Global shared load balancers
CREATE TABLE IF NOT EXISTS load_balancers (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    tag             TEXT NOT NULL UNIQUE,
    name            TEXT NOT NULL,
    strategy        TEXT NOT NULL DEFAULT 'roundRobin' CHECK (strategy IN ('random','roundRobin','leastPing','leastLoad')),
    selector_json   TEXT NOT NULL DEFAULT '[]',
    fallback_tag    TEXT NOT NULL DEFAULT '',
    probe_url       TEXT NOT NULL DEFAULT '',
    probe_interval  TEXT NOT NULL DEFAULT '1m',
    enabled         INTEGER NOT NULL DEFAULT 1,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 4. Xray inbounds (31+ protocol combos, self-steal, landing bindings, claimed legacy inbounds)
CREATE TABLE IF NOT EXISTS xray_inbounds (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id           INTEGER NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    tag                 TEXT NOT NULL,
    remark              TEXT NOT NULL DEFAULT '',
    protocol            TEXT NOT NULL,
    transport           TEXT NOT NULL DEFAULT 'raw',
    security            TEXT NOT NULL DEFAULT 'none',
    listen              TEXT NOT NULL DEFAULT '0.0.0.0',
    port                INTEGER NOT NULL,
    port_range          TEXT NOT NULL DEFAULT '',
    settings_json       TEXT NOT NULL DEFAULT '{}',
    stream_json         TEXT NOT NULL DEFAULT '{}',
    sniffing_json       TEXT NOT NULL DEFAULT '{}',
    self_steal_domain   TEXT NOT NULL DEFAULT '',
    self_steal_sock     TEXT NOT NULL DEFAULT '',
    landing_server_id   INTEGER REFERENCES servers(id) ON DELETE SET NULL,
    landing_balancer_id INTEGER REFERENCES load_balancers(id) ON DELETE SET NULL,
    traffic_multiplier  REAL NOT NULL DEFAULT 1.0,
    rate_limit_mbps     REAL NOT NULL DEFAULT 0,
    is_claimed          INTEGER NOT NULL DEFAULT 0,
    enabled             INTEGER NOT NULL DEFAULT 1,
    version             INTEGER NOT NULL DEFAULT 1,
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(server_id, tag)
);
CREATE INDEX IF NOT EXISTS idx_inbounds_server ON xray_inbounds(server_id);
CREATE INDEX IF NOT EXISTS idx_inbounds_port ON xray_inbounds(server_id, port);

-- 5. Shared REALITY preferred SNI domain pool
CREATE TABLE IF NOT EXISTS reality_domains (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    domain          TEXT NOT NULL UNIQUE,
    region_hint     TEXT NOT NULL DEFAULT '',
    category        TEXT NOT NULL DEFAULT 'general',
    last_latency_ms INTEGER NOT NULL DEFAULT -1,
    last_tls_ok     INTEGER NOT NULL DEFAULT 0,
    last_checked_at DATETIME,
    checked_by_srv  INTEGER REFERENCES servers(id) ON DELETE SET NULL,
    enabled         INTEGER NOT NULL DEFAULT 1,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 6. ACME certificates and deployment records
CREATE TABLE IF NOT EXISTS acme_certificates (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    domain              TEXT NOT NULL,
    san_domains_json    TEXT NOT NULL DEFAULT '[]',
    provider            TEXT NOT NULL DEFAULT 'letsencrypt' CHECK (provider IN ('letsencrypt','zerossl')),
    key_type            TEXT NOT NULL DEFAULT 'ec256' CHECK (key_type IN ('ec256','ec384','rsa2048','rsa4096')),
    challenge_type      TEXT NOT NULL DEFAULT 'dns01' CHECK (challenge_type IN ('dns01','standalone','webroot')),
    dns_provider        TEXT NOT NULL DEFAULT '',
    dns_credentials_enc TEXT NOT NULL DEFAULT '',
    webroot_path        TEXT NOT NULL DEFAULT '',
    cert_pem_enc        TEXT NOT NULL DEFAULT '',
    key_pem_enc         TEXT NOT NULL DEFAULT '',
    issuer              TEXT NOT NULL DEFAULT '',
    fingerprint_sha256  TEXT NOT NULL DEFAULT '',
    not_before          DATETIME,
    not_after           DATETIME,
    auto_renew          INTEGER NOT NULL DEFAULT 1,
    renew_before_days   INTEGER NOT NULL DEFAULT 30,
    status              TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','issued','renewing','failed','revoked')),
    last_error          TEXT NOT NULL DEFAULT '',
    deploy_targets_json TEXT NOT NULL DEFAULT '[]',
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_acme_domain ON acme_certificates(domain);

-- 7. Package templates
CREATE TABLE IF NOT EXISTS packages (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    name                TEXT NOT NULL UNIQUE,
    description         TEXT NOT NULL DEFAULT '',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    billing_direction   TEXT NOT NULL DEFAULT 'both' CHECK (billing_direction IN ('down','both')),
    duration_days       INTEGER NOT NULL DEFAULT 30,
    reset_mode          TEXT NOT NULL DEFAULT 'bind_day' CHECK (reset_mode IN ('none','bind_day','fixed_day')),
    reset_day           INTEGER NOT NULL DEFAULT 1,
    speed_limit_mbps    REAL NOT NULL DEFAULT 0,
    device_limit        INTEGER NOT NULL DEFAULT 0,
    online_ip_limit     INTEGER NOT NULL DEFAULT 0,
    ip_exceed_action    TEXT NOT NULL DEFAULT 'reject' CHECK (ip_exceed_action IN ('reject','kick_oldest')),
    fallback_package_id INTEGER REFERENCES packages(id) ON DELETE SET NULL,
    allow_routed_exit   INTEGER NOT NULL DEFAULT 0,
    max_routed_exits    INTEGER NOT NULL DEFAULT 0,
    allow_self_forward  INTEGER NOT NULL DEFAULT 0,
    max_forward_rules   INTEGER NOT NULL DEFAULT 0,
    forward_multiplier  REAL NOT NULL DEFAULT 1.0,
    enabled             INTEGER NOT NULL DEFAULT 1,
    sort_order          INTEGER NOT NULL DEFAULT 0,
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 8. User package instances (multi-package per user with isolated credentials and cycle baselines)
CREATE TABLE IF NOT EXISTS user_packages (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    username            TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE,
    package_id          INTEGER NOT NULL REFERENCES packages(id) ON DELETE RESTRICT,
    label               TEXT NOT NULL DEFAULT '',
    credential_email    TEXT NOT NULL UNIQUE,
    credential_uuid     TEXT NOT NULL,
    credential_secret   TEXT NOT NULL,
    status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','expired','exhausted','disabled','degraded')),
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up     INTEGER NOT NULL DEFAULT 0,
    traffic_used_down   INTEGER NOT NULL DEFAULT 0,
    traffic_billed      INTEGER NOT NULL DEFAULT 0,
    speed_override_mbps REAL NOT NULL DEFAULT -1,
    device_override     INTEGER NOT NULL DEFAULT -1,
    online_ip_override  INTEGER NOT NULL DEFAULT -1,
    sub_short_code      TEXT NOT NULL DEFAULT '',
    started_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at          DATETIME,
    cycle_reset_at      DATETIME,
    degraded_to_id      INTEGER REFERENCES user_packages(id) ON DELETE SET NULL,
    credentials_synced  INTEGER NOT NULL DEFAULT 0,
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_user_packages_user ON user_packages(username);
CREATE INDEX IF NOT EXISTS idx_user_packages_status_exp ON user_packages(status, expires_at);

-- 9. Package-to-inbound bindings with custom names, order, multipliers, and speed overrides
CREATE TABLE IF NOT EXISTS package_node_settings (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    package_id          INTEGER NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
    inbound_id          INTEGER NOT NULL REFERENCES xray_inbounds(id) ON DELETE CASCADE,
    custom_name         TEXT NOT NULL DEFAULT '',
    sort_order          INTEGER NOT NULL DEFAULT 0,
    multiplier_override REAL NOT NULL DEFAULT -1,
    speed_override_mbps REAL NOT NULL DEFAULT -1,
    enabled             INTEGER NOT NULL DEFAULT 1,
    UNIQUE(package_id, inbound_id)
);
CREATE INDEX IF NOT EXISTS idx_pkg_node_pkg ON package_node_settings(package_id);

-- 10. Automatic rate-limit rules (global / package / user_package)
CREATE TABLE IF NOT EXISTS ratelimit_rules (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    scope               TEXT NOT NULL CHECK (scope IN ('global','package','user_package')),
    scope_id            INTEGER NOT NULL DEFAULT 0,
    mode                TEXT NOT NULL CHECK (mode IN ('sustained','burst')),
    threshold_mbps      REAL NOT NULL,
    sustain_seconds     INTEGER NOT NULL DEFAULT 30,
    window_seconds      INTEGER NOT NULL DEFAULT 60,
    burst_count         INTEGER NOT NULL DEFAULT 3,
    limit_mbps          REAL NOT NULL,
    duration_seconds    INTEGER NOT NULL DEFAULT 300,
    cooldown_seconds    INTEGER NOT NULL DEFAULT 60,
    enabled             INTEGER NOT NULL DEFAULT 1,
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(scope, scope_id, mode)
);

-- 11. Automatic rate-limit audit logs
CREATE TABLE IF NOT EXISTS speed_limit_audits (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id           INTEGER REFERENCES servers(id) ON DELETE SET NULL,
    user_package_id     INTEGER REFERENCES user_packages(id) ON DELETE SET NULL,
    username            TEXT NOT NULL,
    credential_email    TEXT NOT NULL DEFAULT '',
    rule_id             INTEGER REFERENCES ratelimit_rules(id) ON DELETE SET NULL,
    trigger_mode        TEXT NOT NULL CHECK (trigger_mode IN ('sustained','burst','manual')),
    observed_mbps       REAL NOT NULL DEFAULT 0,
    applied_limit_mbps  REAL NOT NULL DEFAULT 0,
    duration_seconds    INTEGER NOT NULL DEFAULT 0,
    action              TEXT NOT NULL CHECK (action IN ('applied','expired','released','override')),
    detail              TEXT NOT NULL DEFAULT '',
    triggered_at        DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at          DATETIME
);
CREATE INDEX IF NOT EXISTS idx_speed_audits_time ON speed_limit_audits(triggered_at DESC);
CREATE INDEX IF NOT EXISTS idx_speed_audits_user ON speed_limit_audits(username, triggered_at DESC);

-- 12. User-dedicated exits and per-user routed outbounds
CREATE TABLE IF NOT EXISTS user_exits (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    username            TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE,
    user_package_id     INTEGER REFERENCES user_packages(id) ON DELETE CASCADE,
    name                TEXT NOT NULL DEFAULT '',
    server_id           INTEGER REFERENCES servers(id) ON DELETE CASCADE,
    exit_type           TEXT NOT NULL CHECK (exit_type IN ('socks5','http','wireguard','ss','vless','server_landing','balancer')),
    target_config_enc   TEXT NOT NULL DEFAULT '',
    target_server_id    INTEGER REFERENCES servers(id) ON DELETE SET NULL,
    target_balancer_id  INTEGER REFERENCES load_balancers(id) ON DELETE SET NULL,
    outbound_tag        TEXT NOT NULL UNIQUE,
    silent_bind         INTEGER NOT NULL DEFAULT 1,
    enabled             INTEGER NOT NULL DEFAULT 1,
    remark              TEXT NOT NULL DEFAULT '',
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_user_exits_user ON user_exits(username);

-- 13. Redeem codes and invitations
CREATE TABLE IF NOT EXISTS redeem_codes (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    code            TEXT NOT NULL UNIQUE,
    purpose         TEXT NOT NULL CHECK (purpose IN ('register','renew','bind_package')),
    package_id      INTEGER REFERENCES packages(id) ON DELETE SET NULL,
    duration_days   INTEGER NOT NULL DEFAULT 30,
    traffic_bytes   INTEGER NOT NULL DEFAULT 0,
    max_uses        INTEGER NOT NULL DEFAULT 1,
    used_count      INTEGER NOT NULL DEFAULT 0,
    batch_tag       TEXT NOT NULL DEFAULT '',
    expires_at      DATETIME,
    created_by      TEXT NOT NULL DEFAULT '',
    used_by_json    TEXT NOT NULL DEFAULT '[]',
    enabled         INTEGER NOT NULL DEFAULT 1,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_redeem_batch ON redeem_codes(batch_tag);

-- 14. 8-dimensional traffic ledger: daily aggregate table
CREATE TABLE IF NOT EXISTS traffic_ledger_daily (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    ledger_date         TEXT NOT NULL,
    server_id           INTEGER NOT NULL DEFAULT 0,
    username            TEXT NOT NULL DEFAULT '',
    user_package_id     INTEGER NOT NULL DEFAULT 0,
    inbound_id          INTEGER NOT NULL DEFAULT 0,
    forward_chain_id    TEXT NOT NULL DEFAULT '',
    uplink_bytes        INTEGER NOT NULL DEFAULT 0,
    downlink_bytes      INTEGER NOT NULL DEFAULT 0,
    billed_bytes        INTEGER NOT NULL DEFAULT 0,
    peak_up_bps         INTEGER NOT NULL DEFAULT 0,
    peak_down_bps       INTEGER NOT NULL DEFAULT 0,
    unattributed_bytes  INTEGER NOT NULL DEFAULT 0,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id)
);
CREATE INDEX IF NOT EXISTS idx_ledger_daily_date ON traffic_ledger_daily(ledger_date DESC);
CREATE INDEX IF NOT EXISTS idx_ledger_daily_server ON traffic_ledger_daily(server_id, ledger_date DESC);
CREATE INDEX IF NOT EXISTS idx_ledger_daily_user ON traffic_ledger_daily(username, ledger_date DESC);

-- 15. 8-dimensional traffic ledger: client IP and hop-by-hop detail table
CREATE TABLE IF NOT EXISTS traffic_ledger_ip_hops (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    ledger_date     TEXT NOT NULL,
    server_id       INTEGER NOT NULL DEFAULT 0,
    username        TEXT NOT NULL DEFAULT '',
    user_package_id INTEGER NOT NULL DEFAULT 0,
    inbound_id      INTEGER NOT NULL DEFAULT 0,
    client_ip       TEXT NOT NULL,
    ip_region       TEXT NOT NULL DEFAULT '',
    hop_index       INTEGER NOT NULL DEFAULT 0,
    hop_server_id   INTEGER NOT NULL DEFAULT 0,
    uplink_bytes    INTEGER NOT NULL DEFAULT 0,
    downlink_bytes  INTEGER NOT NULL DEFAULT 0,
    conn_count      INTEGER NOT NULL DEFAULT 0,
    peak_bps        INTEGER NOT NULL DEFAULT 0,
    first_seen_at   DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, user_package_id, inbound_id, client_ip, hop_index, hop_server_id)
);
CREATE INDEX IF NOT EXISTS idx_ledger_ip_date ON traffic_ledger_ip_hops(ledger_date DESC, username);
`

type realityDomainSeed struct {
	domain     string
	regionHint string
	category   string
}

var defaultRealityDomainSeeds = []realityDomainSeed{
	{domain: "www.microsoft.com", regionHint: "global", category: "microsoft"},
	{domain: "learn.microsoft.com", regionHint: "global", category: "microsoft"},
	{domain: "azure.microsoft.com", regionHint: "global", category: "microsoft"},
	{domain: "www.apple.com", regionHint: "global", category: "apple"},
	{domain: "swcdn.apple.com", regionHint: "global", category: "apple"},
	{domain: "apps.apple.com", regionHint: "global", category: "apple"},
	{domain: "aws.amazon.com", regionHint: "global", category: "aws"},
	{domain: "d1.awsstatic.com", regionHint: "global", category: "aws"},
	{domain: "www.amazon.com", regionHint: "global", category: "aws"},
	{domain: "www.mozilla.org", regionHint: "global", category: "mozilla"},
	{domain: "addons.mozilla.org", regionHint: "global", category: "mozilla"},
	{domain: "www.cloudflare.com", regionHint: "global", category: "cloudflare"},
	{domain: "www.intel.com", regionHint: "global", category: "enterprise"},
	{domain: "www.amd.com", regionHint: "global", category: "enterprise"},
	{domain: "www.nvidia.com", regionHint: "global", category: "enterprise"},
	{domain: "www.oracle.com", regionHint: "global", category: "enterprise"},
	{domain: "www.cisco.com", regionHint: "global", category: "enterprise"},
	{domain: "www.adobe.com", regionHint: "global", category: "enterprise"},
}

const sqliteDateTimeLayout = "2006-01-02 15:04:05"

var sqliteDateTimeParseLayouts = []string{
	sqliteDateTimeLayout,
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02",
}

func formatSQLiteTime(t time.Time) string {
	return t.UTC().Format(sqliteDateTimeLayout)
}

func formatNullableSQLiteTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return formatSQLiteTime(*t)
}

func parseSQLiteTime(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range sqliteDateTimeParseLayouts {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

func parseSQLiteTimePtr(raw string) *time.Time {
	if parsed, ok := parseSQLiteTime(raw); ok {
		return &parsed
	}
	return nil
}

func (r *TrafficRepository) migrateSubseekSchema() error {
	if _, err := r.db.Exec(subseekSchemaSQL); err != nil {
		return fmt.Errorf("migrate subseek schema: %w", err)
	}

	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("begin reality domain seed tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`
		INSERT OR IGNORE INTO reality_domains (domain, region_hint, category, enabled)
		VALUES (?, ?, ?, 1)
	`)
	if err != nil {
		return fmt.Errorf("prepare reality domain seed: %w", err)
	}
	defer stmt.Close()

	for _, seed := range defaultRealityDomainSeeds {
		if _, err := stmt.Exec(seed.domain, seed.regionHint, seed.category); err != nil {
			return fmt.Errorf("seed reality domain %s: %w", seed.domain, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reality domain seeds: %w", err)
	}

	return nil
}

type columnSpec struct {
	name       string
	definition string
}

var phase3NodeColumns = []columnSpec{
	{name: "managed_server_id", definition: "INTEGER"},
	{name: "managed_inbound_id", definition: "INTEGER"},
	{name: "routed_parent_inbound_id", definition: "INTEGER"},
	{name: "routed_user_exit_id", definition: "INTEGER"},
}

var phase3ServerColumns = []columnSpec{
	{name: "ddns_enabled", definition: "INTEGER NOT NULL DEFAULT 0"},
	{name: "ipv6_enabled", definition: "INTEGER NOT NULL DEFAULT 0"},
	{name: "self_steal_enabled", definition: "INTEGER NOT NULL DEFAULT 0"},
	{name: "hide_ip", definition: "INTEGER NOT NULL DEFAULT 0"},
	{name: "expires_at", definition: "DATETIME"},
	{name: "renewal_price", definition: "REAL NOT NULL DEFAULT 0"},
	{name: "renewal_currency", definition: "TEXT NOT NULL DEFAULT 'CNY'"},
	{name: "renewal_cycle", definition: "TEXT NOT NULL DEFAULT 'monthly'"},
	{name: "traffic_calibrated_bytes", definition: "INTEGER NOT NULL DEFAULT 0"},
}

var allowedMigrationTables = map[string]struct{}{
	"nodes":   {},
	"servers": {},
}

func tableExists(db *sql.DB, table string) (bool, error) {
	var name string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func ensureTableColumn(db *sql.DB, table, column, definition string) error {
	if _, ok := allowedMigrationTables[table]; !ok {
		return fmt.Errorf("migration table %q is not allowed", table)
	}
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return fmt.Errorf("inspect %s columns: %w", table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			cid        int
			colName    string
			colType    string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &colName, &colType, &notNull, &defaultVal, &pk); err != nil {
			return fmt.Errorf("scan %s table info: %w", table, err)
		}
		if strings.EqualFold(colName, column) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate %s table info: %w", table, err)
	}

	alter := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition)
	if _, err := db.Exec(alter); err != nil {
		return fmt.Errorf("add column %s.%s: %w", table, column, err)
	}
	return nil
}

// EnsurePhase3Schema idempotently adds Phase 3 columns and indexes to nodes and servers.
func EnsurePhase3Schema(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("database handle is nil")
	}

	hasNodes, err := tableExists(db, "nodes")
	if err != nil {
		return fmt.Errorf("check nodes table: %w", err)
	}
	if hasNodes {
		for _, col := range phase3NodeColumns {
			if err := ensureTableColumn(db, "nodes", col.name, col.definition); err != nil {
				return err
			}
		}
		if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_nodes_managed_inbound ON nodes(managed_inbound_id)`); err != nil {
			return fmt.Errorf("create idx_nodes_managed_inbound: %w", err)
		}
		if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_nodes_managed_server ON nodes(managed_server_id)`); err != nil {
			return fmt.Errorf("create idx_nodes_managed_server: %w", err)
		}
	}

	hasServers, err := tableExists(db, "servers")
	if err != nil {
		return fmt.Errorf("check servers table: %w", err)
	}
	if hasServers {
		for _, col := range phase3ServerColumns {
			if err := ensureTableColumn(db, "servers", col.name, col.definition); err != nil {
				return err
			}
		}
	}

	return nil
}

// EnsurePhase3Schema runs the idempotent Phase 3 migration on the repository's database.
func (r *TrafficRepository) EnsurePhase3Schema() error {
	if r == nil || r.db == nil {
		return fmt.Errorf("traffic repository not initialized")
	}
	return EnsurePhase3Schema(r.db)
}
