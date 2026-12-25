package billing

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func newRound8BillingDB(t *testing.T, withRoleCols bool) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "round8_billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	serversDDL := `CREATE TABLE servers (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE);`
	if withRoleCols {
		serversDDL = `CREATE TABLE servers (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL, role TEXT NOT NULL DEFAULT 'full', xray_mode TEXT NOT NULL DEFAULT 'embedded', token_hash TEXT NOT NULL UNIQUE);`
	}
	ddl := `
PRAGMA journal_mode=WAL;
CREATE TABLE users (username TEXT PRIMARY KEY, role TEXT NOT NULL DEFAULT 'user', is_active INTEGER NOT NULL DEFAULT 1);
` + serversDDL + `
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
INSERT INTO users VALUES ('alice', 'user', 1);
`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestRound8SQLServerXrayEligibilityPredicate(t *testing.T) {
	ctx := context.Background()
	db := newRound8BillingDB(t, true)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO servers (id, name, host, role, xray_mode, token_hash) VALUES
			(1, 'Full', 'full.example', 'full', 'embedded', 't1'),
			(2, 'Lite', 'lite.example', 'lite_landing', 'embedded', 't2'),
			(3, 'Mon',  'mon.example',  'monitor_only', 'disabled', 't3'),
			(4, 'Dis',  'dis.example',  'full', 'disabled', 't4');
		INSERT INTO xray_inbounds (id, server_id, tag, protocol, port, enabled) VALUES
			(10, 1, 'inb-full', 'vless', 443, 1),
			(20, 2, 'inb-lite', 'vless', 444, 1),
			(30, 3, 'inb-mon',  'vless', 445, 1),
			(40, 4, 'inb-dis',  'socks', 1080, 1),
			(50, 99, 'inb-del', 'vless', 446, 1);
	`); err != nil {
		t.Fatal(err)
	}

	store := NewSQLStore(db)
	now := time.Now().UTC()
	pkgAll, err := store.CreatePackage(ctx, Package{Name: "BindAll", BindAllNodes: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	pkgExp, err := store.CreatePackage(ctx, Package{Name: "Explicit", BindAllNodes: false, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReplacePackageNodes(ctx, pkgExp.ID, []PackageNodeSetting{
		{InboundID: 10, Enabled: true},
		{InboundID: 20, Enabled: true},
		{InboundID: 30, Enabled: true},
		{InboundID: 40, Enabled: true},
		{InboundID: 50, Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}

	upAll, err := store.CreateUserPackage(ctx, UserPackage{
		Username: "alice", PackageID: pkgAll.ID, CredentialUUID: "u1", CredentialSecret: "s1", Status: StatusActive, StartedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		pkgID int64
	}{
		{"bind_all", pkgAll.ID},
		{"explicit", pkgExp.ID},
	} {
		targets, err := store.GetInboundTargets(ctx, tc.pkgID)
		if err != nil {
			t.Fatalf("%s GetInboundTargets: %v", tc.name, err)
		}
		if len(targets) != 1 || targets[0].ServerID != 1 || targets[0].InboundID != 10 {
			t.Fatalf("%s GetInboundTargets expected only server 1 inbound 10, got %+v", tc.name, targets)
		}
		nodes, err := store.ListPackageNodes(ctx, tc.pkgID)
		if err != nil {
			t.Fatalf("%s ListPackageNodes: %v", tc.name, err)
		}
		if len(nodes) != 1 || nodes[0].ServerID != 1 || nodes[0].InboundID != 10 {
			t.Fatalf("%s ListPackageNodes expected only server 1 inbound 10, got %+v", tc.name, nodes)
		}
		adminNodes, err := store.ListPackageNodesAdmin(ctx, tc.pkgID)
		if err != nil {
			t.Fatalf("%s ListPackageNodesAdmin: %v", tc.name, err)
		}
		if len(adminNodes) < 4 {
			t.Fatalf("%s ListPackageNodesAdmin expected admin entries preserved, got %d", tc.name, len(adminNodes))
		}
	}

	for _, inbID := range []int64{20, 30, 40, 50} {
		creds, err := store.ListActiveInboundCredentials(ctx, inbID, now)
		if err != nil {
			t.Fatalf("ListActiveInboundCredentials(%d): %v", inbID, err)
		}
		if len(creds) != 0 {
			t.Fatalf("expected 0 active creds on ineligible inbound %d, got %+v", inbID, creds)
		}
	}
	if creds, err := store.ListActiveInboundCredentials(ctx, 10, now); err != nil || len(creds) != 1 {
		t.Fatalf("expected 1 active cred on eligible inbound 10, got %+v err=%v", creds, err)
	}

	for _, srv := range []struct {
		id  int64
		tag string
	}{
		{2, "inb-lite"}, {3, "inb-mon"}, {4, "inb-dis"}, {99, "inb-del"},
	} {
		ok, err := store.IsCredentialAuthorizedOnTarget(ctx, srv.id, srv.tag, upAll.CredentialEmail, now)
		if err != nil {
			t.Fatalf("IsCredentialAuthorizedOnTarget(%d,%s): %v", srv.id, srv.tag, err)
		}
		if ok {
			t.Fatalf("expected unauthorized on ineligible server %d tag %s", srv.id, srv.tag)
		}
	}
	if ok, err := store.IsCredentialAuthorizedOnTarget(ctx, 1, "inb-full", upAll.CredentialEmail, now); err != nil || !ok {
		t.Fatalf("expected authorized on server 1 tag inb-full, got ok=%v err=%v", ok, err)
	}

	// Seed stale user_package_server_syncs rows pointing at non-Xray/deleted servers and disable package.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO user_package_server_syncs (user_package_id, server_id, action, state, updated_at) VALUES
			(?, 2, 'upsert', 'applied', ?),
			(?, 4, 'upsert', 'applied', ?),
			(?, 99, 'upsert', 'applied', ?)`,
		upAll.ID, formatTime(now), upAll.ID, formatTime(now), upAll.ID, formatTime(now)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.SetUserPackageStatusCAS(ctx, upAll.ID, StatusActive, StatusDisabled, now); err != nil {
		t.Fatal(err)
	}
	pending, err := store.ListPendingRevocations(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ServerID != 1 {
		t.Fatalf("expected only server 1 revocation enqueued, got %+v", pending)
	}
}

func TestRound8MinimalServersSchemaCompatibility(t *testing.T) {
	ctx := context.Background()
	db := newRound8BillingDB(t, false)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO servers (id, name, host, token_hash) VALUES (1, 'Legacy', 'leg.example', 't1');
		INSERT INTO xray_inbounds (id, server_id, tag, protocol, port, enabled) VALUES (10, 1, 'inb-leg', 'vless', 443, 1);
	`); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatalf("EnsureSchema on minimal servers table: %v", err)
	}
	store := NewSQLStore(db)
	pkg, err := store.CreatePackage(ctx, Package{Name: "LegacyPkg", BindAllNodes: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	targets, err := store.GetInboundTargets(ctx, pkg.ID)
	if err != nil || len(targets) != 1 || targets[0].ServerID != 1 {
		t.Fatalf("expected minimal servers schema to stay eligible, got %+v err=%v", targets, err)
	}
}
