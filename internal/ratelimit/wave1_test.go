package ratelimit

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func setupWave1RLDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "rl_w1.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	schema := `
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;
PRAGMA foreign_keys=ON;

CREATE TABLE users (username TEXT PRIMARY KEY);
CREATE TABLE servers (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE);
CREATE TABLE xray_inbounds (id INTEGER PRIMARY KEY AUTOINCREMENT, server_id INTEGER NOT NULL, tag TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1);
CREATE TABLE packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    speed_limit_mbps REAL NOT NULL DEFAULT 0,
    device_limit INTEGER NOT NULL DEFAULT 0,
    online_ip_limit INTEGER NOT NULL DEFAULT 0,
    ip_exceed_action TEXT NOT NULL DEFAULT 'reject',
    bind_all_nodes INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE user_packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL,
    package_id INTEGER NOT NULL,
    credential_email TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL DEFAULT 'active',
    speed_override_mbps REAL NOT NULL DEFAULT -1,
    device_override INTEGER NOT NULL DEFAULT -1,
    online_ip_override INTEGER NOT NULL DEFAULT -1,
    expires_at DATETIME
);
CREATE TABLE package_node_settings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    package_id INTEGER NOT NULL,
    inbound_id INTEGER NOT NULL,
    speed_override_mbps REAL NOT NULL DEFAULT -1,
    enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE ratelimit_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scope TEXT NOT NULL, scope_id INTEGER NOT NULL DEFAULT 0, mode TEXT NOT NULL,
    threshold_mbps REAL NOT NULL, sustain_seconds INTEGER NOT NULL DEFAULT 30,
    window_seconds INTEGER NOT NULL DEFAULT 60, burst_count INTEGER NOT NULL DEFAULT 3,
    limit_mbps REAL NOT NULL, duration_seconds INTEGER NOT NULL DEFAULT 300,
    cooldown_seconds INTEGER NOT NULL DEFAULT 60, enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(scope, scope_id, mode)
);
CREATE TABLE speed_limit_audits (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id INTEGER, user_package_id INTEGER, username TEXT NOT NULL,
    credential_email TEXT NOT NULL DEFAULT '', rule_id INTEGER, trigger_mode TEXT NOT NULL,
    observed_mbps REAL NOT NULL DEFAULT 0, applied_limit_mbps REAL NOT NULL DEFAULT 0,
    duration_seconds INTEGER NOT NULL DEFAULT 0, action TEXT NOT NULL, detail TEXT NOT NULL DEFAULT '',
    triggered_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, expires_at DATETIME
);

INSERT INTO users VALUES ('alice'), ('bob');
INSERT INTO servers VALUES (1, 'HK', 'hk.example', 't1'), (2, 'JP', 'jp.example', 't2');
INSERT INTO xray_inbounds VALUES (1, 1, 'inb-a', 1), (2, 1, 'inb-b', 1), (3, 2, 'inb-c', 1);
INSERT INTO packages VALUES (1, 'BindAll', 50, 5, 2, 'reject', 1, 1);
-- Override inbound 1 to 10 Mbps and inbound 2 to 100 Mbps on server 1; inbound 3 on server 2 has no row (bind_all_nodes=1)!
INSERT INTO package_node_settings VALUES (1, 1, 1, 10, 1), (2, 1, 2, 100, 1);
INSERT INTO user_packages VALUES (1, 'alice', 1, 'p1-alice', 'active', -1, -1, -1, '2099-01-01 00:00:00');
INSERT INTO user_packages VALUES (2, 'bob', 1, 'p2-bob', 'degraded', -1, -1, -1, '2099-01-01 00:00:00');
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	return db
}

func TestWave1R05R06SnapshotBindAllNodesAndMultiInboundMerge(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	pusher := &fakePusher{}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	// R-06: bind_all_nodes=1 must include server 2 even with no package_node_settings row!
	if err := svc.PushUserPackage(ctx, 1); err != nil {
		t.Fatalf("PushUserPackage: %v", err)
	}
	evs := pusher.drain()
	if len(evs) != 2 {
		t.Fatalf("expected pushes to BOTH server 1 and server 2 (bind_all_nodes=1), got %+v", evs)
	}
	if evs[0].ServerID != 1 || evs[0].Payload.Users[0].SpeedLimitBPS != MbpsToBytesPerSec(10) {
		t.Fatalf("expected server 1 strictest 10 Mbps, got %+v", evs[0])
	}
	if evs[1].ServerID != 2 || evs[1].Payload.Users[0].SpeedLimitBPS != MbpsToBytesPerSec(50) {
		t.Fatalf("expected server 2 inherit package 50 Mbps, got %+v", evs[1])
	}

	// R-05: BuildServerSnapshot on server 1 must emit ONE entry per email (active + degraded) with strictest 10 Mbps!
	snap, err := svc.BuildServerSnapshot(ctx, 1)
	if err != nil {
		t.Fatalf("BuildServerSnapshot: %v", err)
	}
	if len(snap.Users) != 2 {
		t.Fatalf("expected 2 unique users (alice active + bob degraded), got %+v", snap.Users)
	}
	for _, u := range snap.Users {
		if u.SpeedLimitBPS != MbpsToBytesPerSec(10) {
			t.Fatalf("expected snapshot user %s speed 10 Mbps matching Push, got %+v", u.Email, u)
		}
	}

	// Disable inbound 1 in package_node_settings -> server 1 falls back to inbound 2 (100 Mbps).
	_, _ = db.Exec(`UPDATE package_node_settings SET enabled = 0 WHERE id = 1`)
	snap2, err := svc.BuildServerSnapshot(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap2.Users) != 2 || snap2.Users[0].SpeedLimitBPS != MbpsToBytesPerSec(100) {
		t.Fatalf("expected fallback to inbound 2 (100 Mbps), got %+v", snap2.Users)
	}
}

func TestWave1R07SeparateBaseAndTempSpeedLimitBPS(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	pusher := &fakePusher{}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	exp := now.Add(2 * time.Minute)
	pkg := PackageLimitDefaults{SpeedLimitMbps: 50, DeviceLimit: 5, OnlineIPLimit: 2, IPExceedAction: IPExceedReject}
	user := UserLimitOverride{CredentialEmail: "p1-alice", SpeedOverrideMbps: -1, DeviceOverride: -1, OnlineIPOverride: -1}
	temp := &ActiveTempLimit{LimitMbps: 5, ExpiresAt: exp}

	eff := MergeEffectiveLimit(pkg, user, -1, temp, now)
	if eff.SpeedLimitBPS != MbpsToBytesPerSec(50) {
		t.Fatalf("expected base SpeedLimitBPS=50 Mbps (%d), got %d", MbpsToBytesPerSec(50), eff.SpeedLimitBPS)
	}
	if eff.TempSpeedLimitBPS != MbpsToBytesPerSec(5) {
		t.Fatalf("expected TempSpeedLimitBPS=5 Mbps (%d), got %d", MbpsToBytesPerSec(5), eff.TempSpeedLimitBPS)
	}
	if eff.TempUntilUnix != exp.Unix() {
		t.Fatalf("expected TempUntilUnix=%d, got %d", exp.Unix(), eff.TempUntilUnix)
	}
	if eff.EffectiveSpeedBPS(now) != MbpsToBytesPerSec(5) {
		t.Fatalf("expected active effective speed 5 Mbps, got %d", eff.EffectiveSpeedBPS(now))
	}
	if eff.EffectiveSpeedBPS(exp) != MbpsToBytesPerSec(50) {
		t.Fatalf("expected reverted base speed 50 Mbps at expiry, got %d", eff.EffectiveSpeedBPS(exp))
	}

	// Verify dynamic SpeedMonitor push & BuildServerSnapshot both carry base SpeedLimitBPS + TempSpeedLimitBPS.
	_, err := svc.CreateRule(ctx, Rule{
		Scope: ScopeGlobal, Mode: ModeBurst,
		ThresholdMbps: 20, WindowSeconds: 60, BurstCount: 1,
		LimitMbps: 5, DurationSeconds: 120, CooldownSeconds: 30, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	audits, err := svc.EvaluateSpeedReport(ctx, SpeedReport{
		ServerID: 2, WindowStart: now, WindowEnd: now,
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(40)}},
	})
	if err != nil || len(audits) != 1 {
		t.Fatalf("expected 1 applied audit, got %+v err=%v", audits, err)
	}
	evs := pusher.drain()
	var srv2Push *PushUserLimit
	for i := range evs {
		if evs[i].ServerID == 2 && len(evs[i].Payload.Users) == 1 {
			u := evs[i].Payload.Users[0]
			srv2Push = &u
		}
	}
	if srv2Push == nil {
		t.Fatalf("expected server 2 push, got %+v", evs)
	}
	if srv2Push.SpeedLimitBPS != MbpsToBytesPerSec(50) || srv2Push.TempSpeedLimitBPS != MbpsToBytesPerSec(5) || srv2Push.TempUntilUnix == 0 {
		t.Fatalf("expected base=50 Mbps temp=5 Mbps with TempUntilUnix, got %+v", *srv2Push)
	}

	snap, err := svc.BuildServerSnapshot(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Users[0].SpeedLimitBPS != MbpsToBytesPerSec(50) || snap.Users[0].TempSpeedLimitBPS != MbpsToBytesPerSec(5) || snap.Users[0].TempUntilUnix == 0 {
		t.Fatalf("expected snapshot base=50 Mbps temp=5 Mbps, got %+v", snap.Users[0])
	}
}
