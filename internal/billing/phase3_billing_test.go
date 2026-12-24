package billing

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type recordingPusher struct {
	mu      sync.Mutex
	upserts []UserCredential
	removes []string
}

func (p *recordingPusher) RemoveUserFromServers(_ context.Context, email string, targets []InboundTarget) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for range targets {
		p.removes = append(p.removes, email)
	}
	return nil
}

func (p *recordingPusher) UpsertUserOnServers(_ context.Context, cred UserCredential, targets []InboundTarget) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for range targets {
		p.upserts = append(p.upserts, cred)
	}
	return nil
}

func newPhase3BillingDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "p3_billing.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	ddl := `
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;
PRAGMA foreign_keys=ON;

CREATE TABLE users (username TEXT PRIMARY KEY, role TEXT NOT NULL DEFAULT 'user', is_active INTEGER NOT NULL DEFAULT 1);
CREATE TABLE servers (
    id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE
);
CREATE TABLE xray_inbounds (
    id INTEGER PRIMARY KEY AUTOINCREMENT, server_id INTEGER NOT NULL, tag TEXT NOT NULL, remark TEXT NOT NULL DEFAULT '',
    protocol TEXT NOT NULL, transport TEXT NOT NULL DEFAULT 'raw', security TEXT NOT NULL DEFAULT 'none',
    listen TEXT NOT NULL DEFAULT '0.0.0.0', port INTEGER NOT NULL, port_range TEXT NOT NULL DEFAULT '',
    settings_json TEXT NOT NULL DEFAULT '{}', stream_json TEXT NOT NULL DEFAULT '{}',
    traffic_multiplier REAL NOT NULL DEFAULT 1.0, enabled INTEGER NOT NULL DEFAULT 1, UNIQUE(server_id, tag)
);
CREATE TABLE packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, description TEXT NOT NULL DEFAULT '',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0, billing_direction TEXT NOT NULL DEFAULT 'both',
    duration_days INTEGER NOT NULL DEFAULT 30, reset_mode TEXT NOT NULL DEFAULT 'bind_day', reset_day INTEGER NOT NULL DEFAULT 1,
    speed_limit_mbps REAL NOT NULL DEFAULT 0, device_limit INTEGER NOT NULL DEFAULT 0, online_ip_limit INTEGER NOT NULL DEFAULT 0,
    ip_exceed_action TEXT NOT NULL DEFAULT 'reject', fallback_package_id INTEGER,
    allow_routed_exit INTEGER NOT NULL DEFAULT 0, max_routed_exits INTEGER NOT NULL DEFAULT 0,
    allow_self_forward INTEGER NOT NULL DEFAULT 0, max_forward_rules INTEGER NOT NULL DEFAULT 0,
    forward_multiplier REAL NOT NULL DEFAULT 1.0, enabled INTEGER NOT NULL DEFAULT 1, sort_order INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE user_packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL, package_id INTEGER NOT NULL,
    label TEXT NOT NULL DEFAULT '', credential_email TEXT NOT NULL UNIQUE, credential_uuid TEXT NOT NULL,
    credential_secret TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active', traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up INTEGER NOT NULL DEFAULT 0, traffic_used_down INTEGER NOT NULL DEFAULT 0, traffic_billed INTEGER NOT NULL DEFAULT 0,
    speed_override_mbps REAL NOT NULL DEFAULT -1, device_override INTEGER NOT NULL DEFAULT -1, online_ip_override INTEGER NOT NULL DEFAULT -1,
    sub_short_code TEXT NOT NULL DEFAULT '', started_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, expires_at DATETIME,
    cycle_reset_at DATETIME, degraded_to_id INTEGER, credentials_synced INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE package_node_settings (
    id INTEGER PRIMARY KEY AUTOINCREMENT, package_id INTEGER NOT NULL, inbound_id INTEGER NOT NULL,
    custom_name TEXT NOT NULL DEFAULT '', sort_order INTEGER NOT NULL DEFAULT 0,
    multiplier_override REAL NOT NULL DEFAULT -1, speed_override_mbps REAL NOT NULL DEFAULT -1,
    enabled INTEGER NOT NULL DEFAULT 1, UNIQUE(package_id, inbound_id)
);
CREATE TABLE redeem_codes (
    id INTEGER PRIMARY KEY AUTOINCREMENT, code TEXT NOT NULL UNIQUE, purpose TEXT NOT NULL, package_id INTEGER,
    duration_days INTEGER NOT NULL DEFAULT 30, traffic_bytes INTEGER NOT NULL DEFAULT 0, max_uses INTEGER NOT NULL DEFAULT 1,
    used_count INTEGER NOT NULL DEFAULT 0, batch_tag TEXT NOT NULL DEFAULT '', expires_at DATETIME,
    created_by TEXT NOT NULL DEFAULT '', used_by_json TEXT NOT NULL DEFAULT '[]', enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO users VALUES ('alice', 'user', 1);
INSERT INTO servers (id, name, host, token_hash) VALUES (1, 'HK', 'hk.example', 't1');
INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, traffic_multiplier, enabled) VALUES
  (1, 1, 'inb-1x', 'HK-1x', 'vless', 443, 1.0, 1),
  (2, 1, 'inb-2x', 'HK-2x', 'vless', 8443, 2.0, 1);
`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatalf("ddl: %v", err)
	}
	return db
}

func TestPhase3DualInboundExactBillingSingleRevoke(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	// Idempotent second call.
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatalf("EnsureSchema 2nd: %v", err)
	}

	pusher := &recordingPusher{}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	pkg, err := svc.CreatePackage(ctx, Package{
		Name:                 "DualKey",
		TrafficLimitBytes:    2500, // 1000*1.0 + 1000*2.0 = 3000 >= 2500
		BillingDirection:     BillingDirectionBoth,
		DurationDays:         30,
		ResetMode:            ResetModeBindDay,
		BindAllNodes:         true,
		BillLandingNodes:     true,
		NaturalDayRenew:      true,
		ClientTemplates:      map[string]string{"clash": "my_clash.yaml", "singbox": "my_sb.json"},
		AllowedForwardChains: []string{"chain-a"},
		Enabled:              true,
	})
	if err != nil {
		t.Fatalf("CreatePackage: %v", err)
	}
	if !pkg.BindAllNodes || !pkg.BillLandingNodes || !pkg.NaturalDayRenew || pkg.ClientTemplates["singbox"] != "my_sb.json" || len(pkg.AllowedForwardChains) != 1 {
		t.Fatalf("extension fields not persisted: %+v", pkg)
	}

	// Overlay custom name on inbound 1; inbound 2 has no row in package_node_settings yet BindAllNodes returns both!
	if err := svc.SetPackageNodes(ctx, pkg.ID, []PackageNodeSetting{
		{InboundID: 1, CustomName: "HK-Renamed", SortOrder: 1, MultiplierOverride: -1, SpeedOverrideMbps: -1, Enabled: true},
	}); err != nil {
		t.Fatalf("SetPackageNodes: %v", err)
	}
	nodes, err := svc.ListPackageNodes(ctx, pkg.ID)
	if err != nil || len(nodes) != 2 {
		t.Fatalf("expected 2 nodes with BindAllNodes=true, got %d err=%v", len(nodes), err)
	}
	if nodes[0].CustomName != "HK-Renamed" {
		t.Fatalf("expected overlay custom name, got %+v", nodes[0])
	}

	// Add a 3rd inbound online -> BindAllNodes automatically includes it!
	if _, err := db.ExecContext(ctx, `INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, traffic_multiplier, enabled) VALUES (3, 1, 'inb-3x', 'HK-3x', 'trojan', 9443, 3.0, 1)`); err != nil {
		t.Fatal(err)
	}
	nodes, _ = svc.ListPackageNodes(ctx, pkg.ID)
	if len(nodes) != 3 {
		t.Fatalf("expected 3 nodes after new inbound, got %d", len(nodes))
	}

	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, SubShortCode: "oldcode1"})
	if err != nil {
		t.Fatalf("BindUserPackage: %v", err)
	}

	// Single stats report contains TWO deltas for the same credential_email with different inbound_tags.
	res, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID:    1,
		WindowStart: now.Add(-10 * time.Second),
		WindowEnd:   now,
		UserDeltas: []UserTrafficDelta{
			{Email: up.CredentialEmail, InboundTag: "inb-1x", UpBytes: 400, DownBytes: 600}, // 1000 * 1.0 = 1000
			{Email: up.CredentialEmail, InboundTag: "inb-2x", UpBytes: 200, DownBytes: 800}, // 1000 * 2.0 = 2000
		},
	})
	if err != nil {
		t.Fatalf("ApplyStatsReport: %v", err)
	}
	if res.TotalBilled != 3000 {
		t.Fatalf("expected exact billed=3000, got %d", res.TotalBilled)
	}
	if res.EnforceReport == nil || res.EnforceReport.ExhaustCount != 1 || len(res.EnforceReport.Actions) != 1 {
		t.Fatalf("expected exactly 1 exhaustion enforcement action, got %+v", res.EnforceReport)
	}

	// NaturalDayRenew aligns expiry to 00:00:00 UTC calendar month.
	renewed, err := svc.RenewUserPackage(ctx, up.ID, RenewUserPackageRequest{AddDays: 30, ResetUsage: true})
	if err != nil {
		t.Fatalf("RenewUserPackage: %v", err)
	}
	if renewed.ExpiresAt == nil || renewed.ExpiresAt.Hour() != 0 || renewed.ExpiresAt.Minute() != 0 || renewed.ExpiresAt.Second() != 0 {
		t.Fatalf("expected natural day 00:00:00 UTC alignment, got %v", renewed.ExpiresAt)
	}
	if renewed.Status != StatusActive {
		t.Fatalf("expected status restored to active, got %s", renewed.Status)
	}

	// Clear cycle_reset_at and test FixAllUserPackageCycles.
	if _, err := db.ExecContext(ctx, `UPDATE user_packages SET cycle_reset_at = '2020-01-01 00:00:00' WHERE id = ?`, up.ID); err != nil {
		t.Fatal(err)
	}
	fixed, err := svc.FixAllUserPackageCycles(ctx)
	if err != nil || fixed != 1 {
		t.Fatalf("FixAllUserPackageCycles got fixed=%d err=%v", fixed, err)
	}
	afterFix, _ := svc.GetUserPackage(ctx, up.ID)
	if afterFix.CycleResetAt == nil || !afterFix.CycleResetAt.After(now) {
		t.Fatalf("expected repaired cycle_reset_at > now, got %v", afterFix.CycleResetAt)
	}

	// ResetUserPackageCredentials rotates UUID, secret, and short code and pushes upsert.
	pusher.mu.Lock()
	beforeUpserts := len(pusher.upserts)
	pusher.mu.Unlock()
	rotated, err := svc.ResetUserPackageCredentials(ctx, up.ID, true)
	if err != nil {
		t.Fatalf("ResetUserPackageCredentials: %v", err)
	}
	if rotated.CredentialUUID == up.CredentialUUID || rotated.CredentialSecret == up.CredentialSecret || rotated.SubShortCode == "oldcode1" {
		t.Fatalf("credentials/shortcode were not rotated: old=(%s,%s,%s) new=(%s,%s,%s)",
			up.CredentialUUID, up.CredentialSecret, up.SubShortCode,
			rotated.CredentialUUID, rotated.CredentialSecret, rotated.SubShortCode)
	}
	pusher.mu.Lock()
	afterUpserts := len(pusher.upserts)
	pusher.mu.Unlock()
	if afterUpserts <= beforeUpserts {
		t.Fatalf("expected credential upsert push after rotation")
	}
}
