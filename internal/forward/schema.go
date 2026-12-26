package forward

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const forwardSchemaSQL = `
CREATE TABLE IF NOT EXISTS forward_chains (
    id                      TEXT PRIMARY KEY,
    name                    TEXT NOT NULL,
    mode                    TEXT NOT NULL DEFAULT 'classic' CHECK (mode IN ('classic','canvas')),
    description             TEXT NOT NULL DEFAULT '',
    nodes_json              TEXT NOT NULL DEFAULT '[]',
    edges_json              TEXT NOT NULL DEFAULT '[]',
    compiled_hops_json      TEXT NOT NULL DEFAULT '[]',
    entry_domain            TEXT NOT NULL DEFAULT '',
    dns_provider            TEXT NOT NULL DEFAULT 'manual' CHECK (dns_provider IN ('manual','cloudflare','webhook')),
    dns_config_enc          TEXT NOT NULL DEFAULT '',
    dns_record_id           TEXT NOT NULL DEFAULT '',
    dns_last_verified_at    DATETIME,
    engine_preference       TEXT NOT NULL DEFAULT 'auto' CHECK (engine_preference IN ('auto','nftables','iptables','relay')),
    real_ip_mode            TEXT NOT NULL DEFAULT 'none' CHECK (real_ip_mode IN ('','none','proxy_v1','proxy_v2','toa')),
    uoa_enabled             INTEGER NOT NULL DEFAULT 0,
    sticky_ip               INTEGER NOT NULL DEFAULT 0,
    sticky_ttl_sec          INTEGER NOT NULL DEFAULT 300,
    allow_user_self_forward INTEGER NOT NULL DEFAULT 0,
    enabled                 INTEGER NOT NULL DEFAULT 1,
    status                  TEXT NOT NULL DEFAULT 'draft',
    last_sync_error         TEXT NOT NULL DEFAULT '',
    last_synced_at          DATETIME,
    config_version          INTEGER NOT NULL DEFAULT 0,
    created_at              DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at              DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_forward_chains_mode ON forward_chains(mode);
CREATE INDEX IF NOT EXISTS idx_forward_chains_self ON forward_chains(allow_user_self_forward, enabled);

CREATE TABLE IF NOT EXISTS forward_rules (
    id                    TEXT PRIMARY KEY,
    chain_id              TEXT REFERENCES forward_chains(id) ON DELETE CASCADE,
    hop_index             INTEGER NOT NULL DEFAULT 0,
    server_id             INTEGER NOT NULL,
    owner_username        TEXT NOT NULL DEFAULT '',
    user_package_id       INTEGER NOT NULL DEFAULT 0,
    listen_addr           TEXT NOT NULL DEFAULT '0.0.0.0',
    listen_port           INTEGER NOT NULL,
    port_end              INTEGER NOT NULL DEFAULT 0,
    target_host           TEXT NOT NULL,
    targets_json          TEXT NOT NULL DEFAULT '[]',
    target_port           INTEGER NOT NULL,
    target_port_end       INTEGER NOT NULL DEFAULT 0,
    protocol              TEXT NOT NULL DEFAULT 'both' CHECK (protocol IN ('tcp','udp','both')),
    speed_limit_bps       INTEGER NOT NULL DEFAULT 0,
    max_conns             INTEGER NOT NULL DEFAULT 0,
    proxy_protocol        TEXT NOT NULL DEFAULT '',
    accept_proxy_protocol INTEGER NOT NULL DEFAULT 0,
    real_ip_mode          TEXT NOT NULL DEFAULT 'none' CHECK (real_ip_mode IN ('','none','proxy_v1','proxy_v2','toa')),
    uoa_enabled           INTEGER NOT NULL DEFAULT 0,
    sticky_ip             INTEGER NOT NULL DEFAULT 0,
    sticky_ttl_sec        INTEGER NOT NULL DEFAULT 300,
    tunnel_id             TEXT NOT NULL DEFAULT '',
    traffic_up            INTEGER NOT NULL DEFAULT 0,
    traffic_down          INTEGER NOT NULL DEFAULT 0,
    billed_bytes          INTEGER NOT NULL DEFAULT 0,
    active_conns          INTEGER NOT NULL DEFAULT 0,
    enabled               INTEGER NOT NULL DEFAULT 1,
    status_reason         TEXT NOT NULL DEFAULT '',
    remark                TEXT NOT NULL DEFAULT '',
    revision              INTEGER NOT NULL DEFAULT 1,
    created_at            DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at            DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_forward_rules_chain ON forward_rules(chain_id);
CREATE INDEX IF NOT EXISTS idx_forward_rules_server ON forward_rules(server_id, enabled);
CREATE INDEX IF NOT EXISTS idx_forward_rules_owner ON forward_rules(owner_username);
CREATE INDEX IF NOT EXISTS idx_forward_rules_user_pkg ON forward_rules(user_package_id);

CREATE TABLE IF NOT EXISTS forward_rule_revisions (
    rule_id            TEXT NOT NULL,
    revision           INTEGER NOT NULL,
    owner_username     TEXT NOT NULL DEFAULT '',
    user_package_id    INTEGER NOT NULL DEFAULT 0,
    package_id         INTEGER NOT NULL DEFAULT 0,
    chain_id           TEXT NOT NULL DEFAULT '',
    hop_index          INTEGER NOT NULL DEFAULT 0,
    server_id          INTEGER NOT NULL DEFAULT 0,
    traffic_multiplier REAL NOT NULL DEFAULT 1.0,
    bill_landing_nodes INTEGER NOT NULL DEFAULT 0,
    created_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (rule_id, revision)
);
CREATE INDEX IF NOT EXISTS idx_fwd_rule_rev_upkg ON forward_rule_revisions(user_package_id);

CREATE TABLE IF NOT EXISTS dirty_forward_servers (
    server_id              INTEGER PRIMARY KEY,
    reason                 TEXT NOT NULL DEFAULT '',
    updated_at             DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    forward_dirty_seq      INTEGER NOT NULL DEFAULT 0,
    tunnel_dirty_seq       INTEGER NOT NULL DEFAULT 0,
    needs_tunnel_sync      INTEGER NOT NULL DEFAULT 0,
    dispatched_fwd_version INTEGER NOT NULL DEFAULT 0,
    dispatched_fwd_seq     INTEGER NOT NULL DEFAULT 0,
    dispatched_tun_version INTEGER NOT NULL DEFAULT 0,
    dispatched_tun_seq     INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS forward_server_sequences (
    server_id        INTEGER PRIMARY KEY,
    last_fwd_seq     INTEGER NOT NULL DEFAULT 0,
    acked_fwd_seq    INTEGER NOT NULL DEFAULT 0,
    last_tun_seq     INTEGER NOT NULL DEFAULT 0,
    acked_tun_seq    INTEGER NOT NULL DEFAULT 0,
    last_fwd_version INTEGER NOT NULL DEFAULT 0,
    last_tun_version INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS forward_tunnels (
    id                 TEXT PRIMARY KEY,
    chain_id           TEXT REFERENCES forward_chains(id) ON DELETE CASCADE,
    name               TEXT NOT NULL DEFAULT '',
    entry_server_id    INTEGER NOT NULL,
    landing_server_id  INTEGER NOT NULL,
    entry_host         TEXT NOT NULL DEFAULT '',
    listen_addr        TEXT NOT NULL DEFAULT '0.0.0.0',
    listen_port        INTEGER NOT NULL,
    token_hash         TEXT NOT NULL,
    token_prefix       TEXT NOT NULL DEFAULT '',
    token_enc          TEXT NOT NULL,
    enable_socks5_exit INTEGER NOT NULL DEFAULT 1,
    local_socks5_addr  TEXT NOT NULL DEFAULT '127.0.0.1:1080',
    allowed_targets_json TEXT NOT NULL DEFAULT '["*"]',
    bind_forwards_json TEXT NOT NULL DEFAULT '[]',
    status             TEXT NOT NULL DEFAULT 'pending',
    enabled            INTEGER NOT NULL DEFAULT 1,
    last_sync_error    TEXT NOT NULL DEFAULT '',
    created_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_forward_tunnels_chain ON forward_tunnels(chain_id);
CREATE INDEX IF NOT EXISTS idx_forward_tunnels_entry ON forward_tunnels(entry_server_id);
CREATE INDEX IF NOT EXISTS idx_forward_tunnels_landing ON forward_tunnels(landing_server_id);

CREATE TABLE IF NOT EXISTS forward_link_tests (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    chain_id          TEXT NOT NULL REFERENCES forward_chains(id) ON DELETE CASCADE,
    test_type         TEXT NOT NULL CHECK (test_type IN ('probe','iperf3')),
    hop_id            TEXT NOT NULL DEFAULT '',
    source_server_id  INTEGER NOT NULL DEFAULT 0,
    target_server_id  INTEGER NOT NULL DEFAULT 0,
    target_host       TEXT NOT NULL DEFAULT '',
    target_port       INTEGER NOT NULL DEFAULT 0,
    protocol          TEXT NOT NULL DEFAULT 'tcp',
    ok                INTEGER NOT NULL DEFAULT 0,
    min_ms            REAL NOT NULL DEFAULT 0,
    avg_ms            REAL NOT NULL DEFAULT 0,
    p50_ms            REAL NOT NULL DEFAULT 0,
    p95_ms            REAL NOT NULL DEFAULT 0,
    jitter_ms         REAL NOT NULL DEFAULT 0,
    loss_pct          REAL NOT NULL DEFAULT 0,
    mbps_up           REAL NOT NULL DEFAULT 0,
    mbps_down         REAL NOT NULL DEFAULT 0,
    bytes_transferred INTEGER NOT NULL DEFAULT 0,
    retransmits       INTEGER NOT NULL DEFAULT 0,
    rtt_ms            REAL NOT NULL DEFAULT 0,
    engine            TEXT NOT NULL DEFAULT '',
    error_msg         TEXT NOT NULL DEFAULT '',
    summary_json      TEXT NOT NULL DEFAULT '{}',
    created_at        DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_forward_link_tests_chain ON forward_link_tests(chain_id, created_at DESC);
`

const sqliteTimeLayout = "2006-01-02 15:04:05"

var sqliteTimeParseLayouts = []string{
	sqliteTimeLayout,
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02",
}

// EnsureSchema idempotently initializes all forward orchestration SQLite tables, columns, indexes, and revision backfills.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("%w: db is nil", ErrInvalidInput)
	}
	if _, err := db.ExecContext(ctx, forwardSchemaSQL); err != nil {
		return fmt.Errorf("forward: ensure schema: %w", err)
	}
	if err := ensureForwardRulesRevisionColumn(ctx, db); err != nil {
		return fmt.Errorf("forward: ensure revision column: %w", err)
	}
	if err := ensureDirtyForwardServerColumns(ctx, db); err != nil {
		return fmt.Errorf("forward: ensure dirty_forward_servers columns: %w", err)
	}
	if err := ensureForwardServerSequencesBaseline(ctx, db); err != nil {
		return fmt.Errorf("forward: ensure forward_server_sequences baseline: %w", err)
	}
	if err := backfillRuleRevisions(ctx, db); err != nil {
		return fmt.Errorf("forward: backfill rule revisions: %w", err)
	}
	return nil
}

func ensureDirtyForwardServerColumns(ctx context.Context, db *sql.DB) error {
	cols := schemaTableColumns(ctx, db, "dirty_forward_servers")
	addCols := []struct {
		name string
		ddl  string
	}{
		{"forward_dirty_seq", `ALTER TABLE dirty_forward_servers ADD COLUMN forward_dirty_seq INTEGER NOT NULL DEFAULT 0`},
		{"tunnel_dirty_seq", `ALTER TABLE dirty_forward_servers ADD COLUMN tunnel_dirty_seq INTEGER NOT NULL DEFAULT 0`},
		{"needs_tunnel_sync", `ALTER TABLE dirty_forward_servers ADD COLUMN needs_tunnel_sync INTEGER NOT NULL DEFAULT 0`},
		{"dispatched_fwd_version", `ALTER TABLE dirty_forward_servers ADD COLUMN dispatched_fwd_version INTEGER NOT NULL DEFAULT 0`},
		{"dispatched_fwd_seq", `ALTER TABLE dirty_forward_servers ADD COLUMN dispatched_fwd_seq INTEGER NOT NULL DEFAULT 0`},
		{"dispatched_tun_version", `ALTER TABLE dirty_forward_servers ADD COLUMN dispatched_tun_version INTEGER NOT NULL DEFAULT 0`},
		{"dispatched_tun_seq", `ALTER TABLE dirty_forward_servers ADD COLUMN dispatched_tun_seq INTEGER NOT NULL DEFAULT 0`},
	}
	for _, c := range addCols {
		if cols[c.name] {
			continue
		}
		if _, err := db.ExecContext(ctx, c.ddl); err != nil {
			return err
		}
	}
	// Legacy upgrade compatibility: rows created before dual-capability seq columns
	// had all seq/flag fields at 0; treat them as pending forward sync (seq = 1).
	_, err := db.ExecContext(ctx, `
		UPDATE dirty_forward_servers
		SET forward_dirty_seq = 1
		WHERE forward_dirty_seq = 0 AND tunnel_dirty_seq = 0 AND needs_tunnel_sync = 0`)
	return err
}

func ensureForwardServerSequencesBaseline(ctx context.Context, db *sql.DB) error {
	cols := schemaTableColumns(ctx, db, "forward_server_sequences")
	addCols := []struct {
		name string
		ddl  string
	}{
		{"last_fwd_version", `ALTER TABLE forward_server_sequences ADD COLUMN last_fwd_version INTEGER NOT NULL DEFAULT 0`},
		{"last_tun_version", `ALTER TABLE forward_server_sequences ADD COLUMN last_tun_version INTEGER NOT NULL DEFAULT 0`},
	}
	for _, c := range addCols {
		if cols[c.name] {
			continue
		}
		if _, err := db.ExecContext(ctx, c.ddl); err != nil {
			return err
		}
	}
	_, err := db.ExecContext(ctx, `
		INSERT INTO forward_server_sequences (server_id, last_fwd_seq, last_tun_seq, last_fwd_version, last_tun_version)
		SELECT server_id, forward_dirty_seq, tunnel_dirty_seq, dispatched_fwd_version, dispatched_tun_version
		FROM dirty_forward_servers
		WHERE forward_dirty_seq > 0 OR tunnel_dirty_seq > 0 OR dispatched_fwd_version > 0 OR dispatched_tun_version > 0
		ON CONFLICT(server_id) DO UPDATE SET
			last_fwd_seq = MAX(forward_server_sequences.last_fwd_seq, excluded.last_fwd_seq),
			last_tun_seq = MAX(forward_server_sequences.last_tun_seq, excluded.last_tun_seq),
			last_fwd_version = MAX(forward_server_sequences.last_fwd_version, excluded.last_fwd_version),
			last_tun_version = MAX(forward_server_sequences.last_tun_version, excluded.last_tun_version)`)
	return err
}

func schemaTableExists(ctx context.Context, db *sql.DB, table string) bool {
	var name string
	err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name)
	return err == nil && name != ""
}

func schemaTableColumns(ctx context.Context, db *sql.DB, table string) map[string]bool {
	cols := make(map[string]bool)
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return cols
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid, notNull, pk int
			name, typ        string
			dflt             sql.NullString
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			break
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return cols
}

func ensureForwardRulesRevisionColumn(ctx context.Context, db *sql.DB) error {
	cols := schemaTableColumns(ctx, db, "forward_rules")
	if cols["revision"] {
		return nil
	}
	_, err := db.ExecContext(ctx, `ALTER TABLE forward_rules ADD COLUMN revision INTEGER NOT NULL DEFAULT 1`)
	return err
}

func backfillRuleRevisions(ctx context.Context, db *sql.DB) error {
	hasUp := schemaTableExists(ctx, db, "user_packages")
	hasPkg := schemaTableExists(ctx, db, "packages")
	if hasUp && hasPkg {
		pkgCols := schemaTableColumns(ctx, db, "packages")
		multExpr := "1.0"
		if pkgCols["forward_multiplier"] {
			multExpr = "CASE WHEN COALESCE(p.forward_multiplier, 1.0) <= 0 THEN 1.0 WHEN p.forward_multiplier < 0.1 THEN 0.1 WHEN p.forward_multiplier > 100.0 THEN 100.0 ELSE p.forward_multiplier END"
		}
		billExpr := "0"
		if pkgCols["bill_landing_nodes"] {
			billExpr = "COALESCE(p.bill_landing_nodes, 0)"
		}
		query := `
			INSERT OR IGNORE INTO forward_rule_revisions (
				rule_id, revision, owner_username, user_package_id, package_id,
				chain_id, hop_index, server_id, traffic_multiplier, bill_landing_nodes, created_at
			)
			SELECT
				fr.id,
				CASE WHEN fr.revision > 0 THEN fr.revision ELSE 1 END,
				COALESCE(fr.owner_username, ''),
				COALESCE(fr.user_package_id, 0),
				COALESCE(up.package_id, 0),
				COALESCE(fr.chain_id, ''),
				COALESCE(fr.hop_index, 0),
				COALESCE(fr.server_id, 0),
				` + multExpr + `,
				` + billExpr + `,
				COALESCE(fr.created_at, CURRENT_TIMESTAMP)
			FROM forward_rules fr
			LEFT JOIN user_packages up ON up.id = fr.user_package_id
			LEFT JOIN packages p ON p.id = up.package_id`
		_, err := db.ExecContext(ctx, query)
		return err
	}
	_, err := db.ExecContext(ctx, `
		INSERT OR IGNORE INTO forward_rule_revisions (
			rule_id, revision, owner_username, user_package_id, package_id,
			chain_id, hop_index, server_id, traffic_multiplier, bill_landing_nodes, created_at
		)
		SELECT
			fr.id,
			CASE WHEN fr.revision > 0 THEN fr.revision ELSE 1 END,
			COALESCE(fr.owner_username, ''),
			COALESCE(fr.user_package_id, 0),
			0,
			COALESCE(fr.chain_id, ''),
			COALESCE(fr.hop_index, 0),
			COALESCE(fr.server_id, 0),
			1.0,
			0,
			COALESCE(fr.created_at, CURRENT_TIMESTAMP)
		FROM forward_rules fr`)
	return err
}

func formatSQLiteTime(t time.Time) string {
	return t.UTC().Format(sqliteTimeLayout)
}

func formatNullableSQLiteTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return formatSQLiteTime(*t)
}

func parseSQLiteTime(raw string) time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}
	}
	for _, layout := range sqliteTimeParseLayouts {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

func parseSQLiteTimePtr(raw sql.NullString) *time.Time {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	t := parseSQLiteTime(raw.String)
	if t.IsZero() {
		return nil
	}
	return &t
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
