package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type removeCall struct {
	Email   string
	Targets []InboundTarget
}

type upsertCall struct {
	Cred    UserCredential
	Targets []InboundTarget
}

type fakePusher struct {
	mu          sync.Mutex
	removes     []removeCall
	upserts     []upsertCall
	failRemove  bool
	failUpsert  bool
}

func (f *fakePusher) RemoveUserFromServers(_ context.Context, email string, targets []InboundTarget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRemove {
		return errors.New("simulated remove failure")
	}
	cp := append([]InboundTarget(nil), targets...)
	f.removes = append(f.removes, removeCall{Email: email, Targets: cp})
	return nil
}

func (f *fakePusher) UpsertUserOnServers(_ context.Context, cred UserCredential, targets []InboundTarget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failUpsert {
		return errors.New("simulated upsert failure")
	}
	cp := append([]InboundTarget(nil), targets...)
	f.upserts = append(f.upserts, upsertCall{Cred: cred, Targets: cp})
	return nil
}

type fakeRateHook struct {
	mu      sync.Mutex
	changed []int64
	removed []string
}

func (h *fakeRateHook) OnUserPackageChanged(_ context.Context, id int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.changed = append(h.changed, id)
	return nil
}

func (h *fakeRateHook) OnUserPackageRemoved(_ context.Context, email string, _ []int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removed = append(h.removed, email)
	return nil
}

func setupTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "billing_test.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	schema := `
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;
PRAGMA foreign_keys=ON;

CREATE TABLE users (
    username TEXT PRIMARY KEY,
    password_hash TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'user',
    is_active INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE servers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    host TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE
);

CREATE TABLE xray_inbounds (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id INTEGER NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    tag TEXT NOT NULL,
    remark TEXT NOT NULL DEFAULT '',
    protocol TEXT NOT NULL,
    transport TEXT NOT NULL DEFAULT 'raw',
    security TEXT NOT NULL DEFAULT 'none',
    listen TEXT NOT NULL DEFAULT '0.0.0.0',
    port INTEGER NOT NULL,
    port_range TEXT NOT NULL DEFAULT '',
    settings_json TEXT NOT NULL DEFAULT '{}',
    stream_json TEXT NOT NULL DEFAULT '{}',
    traffic_multiplier REAL NOT NULL DEFAULT 1.0,
    enabled INTEGER NOT NULL DEFAULT 1,
    UNIQUE(server_id, tag)
);

CREATE TABLE packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    billing_direction TEXT NOT NULL DEFAULT 'both',
    duration_days INTEGER NOT NULL DEFAULT 30,
    reset_mode TEXT NOT NULL DEFAULT 'bind_day',
    reset_day INTEGER NOT NULL DEFAULT 1,
    speed_limit_mbps REAL NOT NULL DEFAULT 0,
    device_limit INTEGER NOT NULL DEFAULT 0,
    online_ip_limit INTEGER NOT NULL DEFAULT 0,
    ip_exceed_action TEXT NOT NULL DEFAULT 'reject',
    fallback_package_id INTEGER REFERENCES packages(id) ON DELETE SET NULL,
    allow_routed_exit INTEGER NOT NULL DEFAULT 0,
    max_routed_exits INTEGER NOT NULL DEFAULT 0,
    allow_self_forward INTEGER NOT NULL DEFAULT 0,
    max_forward_rules INTEGER NOT NULL DEFAULT 0,
    forward_multiplier REAL NOT NULL DEFAULT 1.0,
    enabled INTEGER NOT NULL DEFAULT 1,
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE user_packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE,
    package_id INTEGER NOT NULL REFERENCES packages(id) ON DELETE RESTRICT,
    label TEXT NOT NULL DEFAULT '',
    credential_email TEXT NOT NULL UNIQUE,
    credential_uuid TEXT NOT NULL,
    credential_secret TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up INTEGER NOT NULL DEFAULT 0,
    traffic_used_down INTEGER NOT NULL DEFAULT 0,
    traffic_billed INTEGER NOT NULL DEFAULT 0,
    speed_override_mbps REAL NOT NULL DEFAULT -1,
    device_override INTEGER NOT NULL DEFAULT -1,
    online_ip_override INTEGER NOT NULL DEFAULT -1,
    sub_short_code TEXT NOT NULL DEFAULT '',
    started_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at DATETIME,
    cycle_reset_at DATETIME,
    degraded_to_id INTEGER REFERENCES user_packages(id) ON DELETE SET NULL,
    credentials_synced INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE package_node_settings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    package_id INTEGER NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
    inbound_id INTEGER NOT NULL REFERENCES xray_inbounds(id) ON DELETE CASCADE,
    custom_name TEXT NOT NULL DEFAULT '',
    sort_order INTEGER NOT NULL DEFAULT 0,
    multiplier_override REAL NOT NULL DEFAULT -1,
    speed_override_mbps REAL NOT NULL DEFAULT -1,
    enabled INTEGER NOT NULL DEFAULT 1,
    UNIQUE(package_id, inbound_id)
);

CREATE TABLE redeem_codes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    code TEXT NOT NULL UNIQUE,
    purpose TEXT NOT NULL,
    package_id INTEGER REFERENCES packages(id) ON DELETE SET NULL,
    duration_days INTEGER NOT NULL DEFAULT 30,
    traffic_bytes INTEGER NOT NULL DEFAULT 0,
    max_uses INTEGER NOT NULL DEFAULT 1,
    used_count INTEGER NOT NULL DEFAULT 0,
    batch_tag TEXT NOT NULL DEFAULT '',
    expires_at DATETIME,
    created_by TEXT NOT NULL DEFAULT '',
    used_by_json TEXT NOT NULL DEFAULT '[]',
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO users (username) VALUES ('alice'), ('bob');
INSERT INTO servers (id, name, host, token_hash) VALUES
    (1, 'HK-01', 'hk1.example.com', 'tok1'),
    (2, 'JP-01', 'jp1.example.com', 'tok2'),
    (3, 'US-Fallback', 'us1.example.com', 'tok3');
INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, transport, security, port, traffic_multiplier, enabled) VALUES
    (1, 1, 'vless-hk', 'HK VLESS', 'vless', 'raw', 'reality', 443, 1.5, 1),
    (2, 2, 'trojan-jp', 'JP Trojan', 'trojan', 'ws', 'tls', 8443, 2.0, 1),
    (3, 3, 'vless-us', 'US Slow', 'vless', 'raw', 'reality', 443, 1.0, 1);
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("init schema: %v", err)
	}
	return db
}

func TestMultiPackageCarpoolingAndBillingPrecision(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	pusher := &fakePusher{}
	hook := &fakeRateHook{}
	now := time.Date(2026, 1, 31, 10, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }), WithRateLimitHook(hook))

	pkgDown, err := svc.CreatePackage(ctx, Package{
		Name: "DownOnly", TrafficLimitBytes: 10000, BillingDirection: BillingDirectionDown,
		DurationDays: 30, ResetMode: ResetModeBindDay, ResetDay: 1, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create pkgDown: %v", err)
	}
	if err := svc.SetPackageNodes(ctx, pkgDown.ID, []PackageNodeSetting{
		{InboundID: 1, CustomName: "VIP-HK", SortOrder: 20, MultiplierOverride: -1, SpeedOverrideMbps: -1, Enabled: true},     // inherits 1.5x
		{InboundID: 2, CustomName: "Cheap-JP", SortOrder: 10, MultiplierOverride: 0.5, SpeedOverrideMbps: -1, Enabled: true}, // overrides 2.0x -> 0.5x
	}); err != nil {
		t.Fatalf("set nodes pkgDown: %v", err)
	}

	pkgBoth, err := svc.CreatePackage(ctx, Package{
		Name: "BothWay", TrafficLimitBytes: 50000, BillingDirection: BillingDirectionBoth,
		DurationDays: 30, ResetMode: ResetModeFixedDay, ResetDay: 15, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create pkgBoth: %v", err)
	}
	if err := svc.SetPackageNodes(ctx, pkgBoth.ID, []PackageNodeSetting{
		{InboundID: 1, CustomName: "Both-HK", SortOrder: 1, MultiplierOverride: 2.0, SpeedOverrideMbps: -1, Enabled: true},
	}); err != nil {
		t.Fatalf("set nodes pkgBoth: %v", err)
	}

	legacyUUID := "11111111-2222-3333-4444-555555555555"
	up1, err := svc.BindUserPackage(ctx, BindUserPackageRequest{
		Username: "alice", PackageID: pkgDown.ID, Label: "Main", CredentialUUID: legacyUUID, SubShortCode: "alice-main",
	})
	if err != nil {
		t.Fatalf("bind up1: %v", err)
	}
	up2, err := svc.BindUserPackage(ctx, BindUserPackageRequest{
		Username: "alice", PackageID: pkgBoth.ID, Label: "Backup", SubShortCode: "alice-bak",
	})
	if err != nil {
		t.Fatalf("bind up2: %v", err)
	}

	if up1.CredentialEmail != fmt.Sprintf("p%d-alice", up1.ID) {
		t.Fatalf("unexpected email1: %s", up1.CredentialEmail)
	}
	if up2.CredentialEmail != fmt.Sprintf("p%d-alice", up2.ID) || up1.CredentialEmail == up2.CredentialEmail {
		t.Fatalf("expected unique email2, got %s", up2.CredentialEmail)
	}
	if up1.CredentialUUID != legacyUUID {
		t.Fatalf("legacy UUID not preserved: %s", up1.CredentialUUID)
	}
	if up2.CredentialUUID == legacyUUID {
		t.Fatalf("expected independent UUID for second package")
	}
	// Verify Jan 31 bind_day clamps to Feb 28!
	if up1.CycleResetAt == nil || up1.CycleResetAt.Month() != time.February || up1.CycleResetAt.Day() != 28 {
		t.Fatalf("expected Feb 28 clamped reset, got %v", up1.CycleResetAt)
	}

	// Build subscription nodes for up1: sorted by sort_order (10 Cheap-JP before 20 VIP-HK), injected with up1 creds.
	nodes, err := svc.BuildUserPackageSubscriptionNodes(ctx, up1.ID)
	if err != nil {
		t.Fatalf("build nodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(nodes))
	}
	if nodes[0].Name != "Cheap-JP" || nodes[0].Multiplier != 0.5 || nodes[0].ClientConfig["password"] != up1.CredentialSecret {
		t.Fatalf("unexpected node[0]: %+v", nodes[0])
	}
	if nodes[1].Name != "VIP-HK" || nodes[1].Multiplier != 1.5 || nodes[1].ClientConfig["uuid"] != legacyUUID {
		t.Fatalf("unexpected node[1]: %+v", nodes[1])
	}

	// Apply stats:
	// up1 down-only on inbound 1 (server 1, tag vless-hk, inherit 1.5x): up=500, down=1000 => billed = 1000 * 1.5 = 1500
	if _, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID: 1,
		UserDeltas: []UserTrafficDelta{
			{Email: up1.CredentialEmail, InboundTag: "vless-hk", UpBytes: 500, DownBytes: 1000},
			{Email: up2.CredentialEmail, InboundTag: "vless-hk", UpBytes: 300, DownBytes: 700}, // both * 2.0 = 2000
		},
	}); err != nil {
		t.Fatalf("apply report server 1: %v", err)
	}
	// up1 down-only on inbound 2 (server 2, tag trojan-jp, override 0.5x): up=400, down=800 => billed = 800 * 0.5 = 400
	if _, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID: 2,
		UserDeltas: []UserTrafficDelta{
			{Email: up1.CredentialEmail, InboundTag: "trojan-jp", UpBytes: 400, DownBytes: 800},
		},
	}); err != nil {
		t.Fatalf("apply report server 2: %v", err)
	}

	got1, _ := svc.GetUserPackage(ctx, up1.ID)
	got2, _ := svc.GetUserPackage(ctx, up2.ID)
	if got1.TrafficBilled != 1900 || got1.TrafficUsedUp != 900 || got1.TrafficUsedDown != 1800 {
		t.Fatalf("unexpected up1 usage: billed=%d up=%d down=%d", got1.TrafficBilled, got1.TrafficUsedUp, got1.TrafficUsedDown)
	}
	if got2.TrafficBilled != 2000 {
		t.Fatalf("unexpected up2 billed: %d", got2.TrafficBilled)
	}
}

func TestExpiryExhaustionImmediateRevokeAndFallbackDowngrade(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	pusher := &fakePusher{}
	hook := &fakeRateHook{}
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }), WithRateLimitHook(hook))

	// Fallback package uses ONLY inbound 3 (server 3).
	fbPkg, err := svc.CreatePackage(ctx, Package{
		Name: "FallbackSlow", TrafficLimitBytes: 100000, BillingDirection: BillingDirectionBoth,
		DurationDays: 0, ResetMode: ResetModeNone, SpeedLimitMbps: 2, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create fbPkg: %v", err)
	}
	if err := svc.SetPackageNodes(ctx, fbPkg.ID, []PackageNodeSetting{
		{InboundID: 3, CustomName: "Slow-US", SortOrder: 1, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true},
	}); err != nil {
		t.Fatalf("set fb nodes: %v", err)
	}

	// Main package with NO fallback (uses inbounds 1 & 2).
	hardPkg, err := svc.CreatePackage(ctx, Package{
		Name: "HardCap", TrafficLimitBytes: 1000, BillingDirection: BillingDirectionBoth,
		DurationDays: 10, ResetMode: ResetModeBindDay, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create hardPkg: %v", err)
	}
	_ = svc.SetPackageNodes(ctx, hardPkg.ID, []PackageNodeSetting{
		{InboundID: 1, SortOrder: 1, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true},
		{InboundID: 2, SortOrder: 2, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true},
	})

	// Package WITH fallback (uses inbounds 1, 2, 3 -> fallback only keeps 3!).
	fbID := fbPkg.ID
	softPkg, err := svc.CreatePackage(ctx, Package{
		Name: "SoftFallback", TrafficLimitBytes: 1000, BillingDirection: BillingDirectionBoth,
		DurationDays: 10, ResetMode: ResetModeBindDay, FallbackPackageID: &fbID, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create softPkg: %v", err)
	}
	_ = svc.SetPackageNodes(ctx, softPkg.ID, []PackageNodeSetting{
		{InboundID: 1, SortOrder: 1, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true},
		{InboundID: 2, SortOrder: 2, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true},
		{InboundID: 3, SortOrder: 3, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true},
	})

	upHard, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: hardPkg.ID})
	upSoft, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "bob", PackageID: softPkg.ID})
	upExp, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: hardPkg.ID, Label: "WillExpire"})

	// Clear initial bind upserts so assertions are crisp.
	pusher.mu.Lock()
	pusher.removes = nil
	pusher.upserts = nil
	pusher.mu.Unlock()

	// Exhaust upHard -> immediate remove from server 1 & 2, subscription nodes become empty.
	res, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID:   1,
		UserDeltas: []UserTrafficDelta{{Email: upHard.CredentialEmail, InboundTag: "vless-hk", UpBytes: 600, DownBytes: 500}},
	})
	if err != nil {
		t.Fatalf("exhaust upHard: %v", err)
	}
	if res.EnforceReport == nil || res.EnforceReport.ExhaustCount != 1 {
		t.Fatalf("expected 1 exhausted, got %+v", res.EnforceReport)
	}
	gotHard, _ := svc.GetUserPackage(ctx, upHard.ID)
	if gotHard.Status != StatusExhausted {
		t.Fatalf("expected exhausted, got %s", gotHard.Status)
	}
	nodes, _ := svc.BuildUserPackageSubscriptionNodes(ctx, upHard.ID)
	if len(nodes) != 0 {
		t.Fatalf("exhausted package must return empty nodes, got %d", len(nodes))
	}
	pusher.mu.Lock()
	if len(pusher.removes) != 1 || pusher.removes[0].Email != upHard.CredentialEmail || len(pusher.removes[0].Targets) != 2 {
		t.Fatalf("expected hard revoke on 2 targets, got %+v", pusher.removes)
	}
	pusher.removes = nil
	pusher.mu.Unlock()

	// Renew exhausted upHard -> restores active & re-upserts credentials.
	renewed, err := svc.RenewUserPackage(ctx, upHard.ID, RenewUserPackageRequest{AddTraffic: 5000, ResetUsage: false})
	if err != nil {
		t.Fatalf("renew upHard: %v", err)
	}
	if renewed.Status != StatusActive {
		t.Fatalf("expected restored active status, got %s", renewed.Status)
	}
	pusher.mu.Lock()
	if len(pusher.upserts) != 1 || pusher.upserts[0].Cred.CredentialEmail != upHard.CredentialEmail {
		t.Fatalf("expected upsert after renew, got %+v", pusher.upserts)
	}
	pusher.upserts = nil
	pusher.mu.Unlock()

	// Exhaust upSoft -> degrades to fbPkg, removes from servers 1 & 2, keeps/upserts on server 3!
	res2, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID:   1,
		UserDeltas: []UserTrafficDelta{{Email: upSoft.CredentialEmail, InboundTag: "vless-hk", UpBytes: 1200, DownBytes: 0}},
	})
	if err != nil {
		t.Fatalf("exhaust upSoft: %v", err)
	}
	if res2.EnforceReport == nil || res2.EnforceReport.DegradeCount != 1 {
		t.Fatalf("expected 1 degraded, got %+v", res2.EnforceReport)
	}
	gotSoft, _ := svc.GetUserPackage(ctx, upSoft.ID)
	if gotSoft.Status != StatusDegraded || gotSoft.PackageID != fbPkg.ID {
		t.Fatalf("expected degraded to fbPkg %d, got status=%s pkg=%d", fbPkg.ID, gotSoft.Status, gotSoft.PackageID)
	}
	pusher.mu.Lock()
	if len(pusher.removes) != 1 || len(pusher.removes[0].Targets) != 2 {
		t.Fatalf("expected remove diff of 2 non-fallback targets, got %+v", pusher.removes)
	}
	if len(pusher.upserts) != 1 || len(pusher.upserts[0].Targets) != 1 || pusher.upserts[0].Targets[0].InboundTag != "vless-us" {
		t.Fatalf("expected upsert on fallback target vless-us, got %+v", pusher.upserts)
	}
	pusher.removes = nil
	pusher.upserts = nil
	pusher.mu.Unlock()

	// Advance time past expiry for upExp (and renewed upHard) -> ScanAndEnforce revokes credentials.
	now = now.Add(11 * 24 * time.Hour)
	enforced, err := svc.ScanAndEnforce(ctx)
	if err != nil {
		t.Fatalf("scan enforce: %v", err)
	}
	if enforced.ExpiredCount != 2 {
		t.Fatalf("expected 2 expired, got %+v", enforced)
	}
	gotExp, _ := svc.GetUserPackage(ctx, upExp.ID)
	if gotExp.Status != StatusExpired {
		t.Fatalf("expected expired, got %s", gotExp.Status)
	}
}

func TestFailedRemoveIsRetriedOnNextScan(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	pusher := &fakePusher{failRemove: true}
	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	pkg, _ := svc.CreatePackage(ctx, Package{
		Name: "RetryPkg", TrafficLimitBytes: 100, DurationDays: 1, ResetMode: ResetModeNone, Enabled: true,
	})
	_ = svc.SetPackageNodes(ctx, pkg.ID, []PackageNodeSetting{{InboundID: 1, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true}})
	up, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})

	now = now.Add(2 * 24 * time.Hour)
	_, _ = svc.ScanAndEnforce(ctx)
	got, _ := svc.GetUserPackage(ctx, up.ID)
	if got.Status != StatusExpired || got.CredentialsSynced {
		t.Fatalf("expected expired with CredentialsSynced=false on push failure, got %s synced=%v", got.Status, got.CredentialsSynced)
	}

	pusher.mu.Lock()
	pusher.failRemove = false
	pusher.mu.Unlock()
	_, _ = svc.ScanAndEnforce(ctx)
	got, _ = svc.GetUserPackage(ctx, up.ID)
	if !got.CredentialsSynced {
		t.Fatalf("expected retry to mark CredentialsSynced=true")
	}
}

func TestRedeemCodesConcurrentNoOversellAndIDOR(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	pusher := &fakePusher{}
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	pkg, err := svc.CreatePackage(ctx, Package{
		Name: "RedeemPkg", TrafficLimitBytes: 2048, DurationDays: 30, ResetMode: ResetModeBindDay, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create pkg: %v", err)
	}
	_ = svc.SetPackageNodes(ctx, pkg.ID, []PackageNodeSetting{{InboundID: 1, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true}})

	// Generate a max_uses=3 bind_package code and race 20 goroutines against it.
	codes, err := svc.GenerateRedeemCodes(ctx, GenerateRedeemCodesRequest{
		Code: "RACE-TEST-01", Purpose: RedeemPurposeBindPackage, PackageID: &pkg.ID,
		DurationDays: 15, TrafficBytes: 4096, MaxUses: 3, BatchTag: "batch1",
	})
	if err != nil || len(codes) != 1 {
		t.Fatalf("generate code: %v", err)
	}

	var okCount atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			user := "alice"
			if idx%2 == 0 {
				user = "bob"
			}
			_, err := svc.RedeemCode(ctx, RedeemRequest{Code: "race-test-01", Username: user})
			if err == nil {
				okCount.Add(1)
			}
		}(i)
	}
	wg.Wait()

	if okCount.Load() != 3 {
		t.Fatalf("expected exactly 3 successful redemptions, got %d", okCount.Load())
	}

	// Verify IDOR on renew code does NOT consume the code.
	alicePkg, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	_, err = svc.GenerateRedeemCodes(ctx, GenerateRedeemCodesRequest{
		Code: "RENEW-ONE", Purpose: RedeemPurposeRenew, DurationDays: 30, TrafficBytes: 1000, MaxUses: 1,
	})
	if err != nil {
		t.Fatalf("gen renew code: %v", err)
	}
	if _, err := svc.RedeemCode(ctx, RedeemRequest{Code: "RENEW-ONE", Username: "bob", UserPackageID: alicePkg.ID}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on cross-user renew, got %v", err)
	}
	// Alice must still be able to redeem it!
	res, err := svc.RedeemCode(ctx, RedeemRequest{Code: "RENEW-ONE", Username: "alice", UserPackageID: alicePkg.ID})
	if err != nil || res.UserPackage == nil {
		t.Fatalf("alice redeem after blocked IDOR failed: %v", err)
	}
}

func TestCycleResetRestoresExhaustedPackage(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	pusher := &fakePusher{}
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	pkg, err := svc.CreatePackage(ctx, Package{
		Name: "MonthlyFixed", TrafficLimitBytes: 1000, BillingDirection: BillingDirectionBoth,
		DurationDays: 90, ResetMode: ResetModeFixedDay, ResetDay: 15, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create pkg: %v", err)
	}
	_ = svc.SetPackageNodes(ctx, pkg.ID, []PackageNodeSetting{
		{InboundID: 1, SortOrder: 1, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true},
	})
	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	if up.CycleResetAt == nil || up.CycleResetAt.Day() != 15 || up.CycleResetAt.Month() != time.March {
		t.Fatalf("expected Mar 15 reset, got %v", up.CycleResetAt)
	}

	pusher.mu.Lock()
	pusher.removes = nil
	pusher.upserts = nil
	pusher.mu.Unlock()

	// Exhaust quota -> revoked.
	if _, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID:   1,
		UserDeltas: []UserTrafficDelta{{Email: up.CredentialEmail, InboundTag: "vless-hk", UpBytes: 600, DownBytes: 500}},
	}); err != nil {
		t.Fatalf("exhaust: %v", err)
	}
	got, _ := svc.GetUserPackage(ctx, up.ID)
	if got.Status != StatusExhausted {
		t.Fatalf("expected exhausted, got %s", got.Status)
	}

	// Advance to Mar 15 -> cycle reset clears usage, restores active, advances next reset to Apr 15, re-upserts creds!
	now = time.Date(2026, 3, 15, 0, 0, 1, 0, time.UTC)
	rep, err := svc.ScanAndEnforce(ctx)
	if err != nil {
		t.Fatalf("scan reset: %v", err)
	}
	if rep.ResetCount != 1 {
		t.Fatalf("expected 1 reset, got %+v", rep)
	}
	got, _ = svc.GetUserPackage(ctx, up.ID)
	if got.Status != StatusActive || got.TrafficBilled != 0 || got.CycleResetAt == nil || got.CycleResetAt.Month() != time.April || got.CycleResetAt.Day() != 15 {
		t.Fatalf("unexpected post-reset state: %+v", got)
	}
	pusher.mu.Lock()
	upCount := len(pusher.upserts)
	pusher.mu.Unlock()
	if upCount != 1 {
		t.Fatalf("expected 1 upsert after cycle reset restore, got %d", upCount)
	}
}
