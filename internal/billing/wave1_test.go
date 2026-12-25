package billing

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type confirmedFakePusher struct {
	mu             sync.Mutex
	upsertOutcomes map[int64]SyncServerOutcome
	removeOutcomes map[int64]SyncServerOutcome
	upsertCalls    []InboundTarget
	removeCalls    []InboundTarget
}

func (c *confirmedFakePusher) RemoveUserFromServers(context.Context, string, []InboundTarget) error {
	return errors.New("should use confirmed method")
}

func (c *confirmedFakePusher) UpsertUserOnServers(context.Context, UserCredential, []InboundTarget) error {
	return errors.New("should use confirmed method")
}

func (c *confirmedFakePusher) RemoveUserFromServersConfirmed(_ context.Context, _ string, targets []InboundTarget) (map[int64]SyncServerOutcome, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeCalls = append(c.removeCalls, targets...)
	out := make(map[int64]SyncServerOutcome)
	for _, t := range targets {
		if oc, ok := c.removeOutcomes[t.ServerID]; ok {
			out[t.ServerID] = oc
		} else {
			out[t.ServerID] = SyncServerOutcome{Version: 1, Applied: true}
		}
	}
	return out, nil
}

func (c *confirmedFakePusher) UpsertUserOnServersConfirmed(_ context.Context, _ UserCredential, targets []InboundTarget) (map[int64]SyncServerOutcome, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.upsertCalls = append(c.upsertCalls, targets...)
	out := make(map[int64]SyncServerOutcome)
	for _, t := range targets {
		if oc, ok := c.upsertOutcomes[t.ServerID]; ok {
			out[t.ServerID] = oc
		} else {
			out[t.ServerID] = SyncServerOutcome{Version: 1, Applied: true}
		}
	}
	return out, nil
}

func TestWave1C01ListActiveInboundCredentialsAndBundle(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), nil, WithClock(func() time.Time { return now }))

	// Add bob, charlie, dave.
	_, _ = db.ExecContext(ctx, `INSERT INTO users VALUES ('bob','user',1),('charlie','user',1),('dave','user',1)`)

	bindAllPkg, err := svc.CreatePackage(ctx, Package{Name: "BindAll", BindAllNodes: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	disabledPkg, err := svc.CreatePackage(ctx, Package{Name: "DisabledPkg", BindAllNodes: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	// Exclude inbound 2 explicitly for bindAllPkg.
	if err := svc.SetPackageNodes(ctx, bindAllPkg.ID, []PackageNodeSetting{
		{InboundID: 2, Enabled: false, MultiplierOverride: -1, SpeedOverrideMbps: -1},
	}); err != nil {
		t.Fatal(err)
	}

	future := now.Add(24 * time.Hour)
	past := now.Add(-time.Hour)
	upActive, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: bindAllPkg.ID, ExpiresAt: &future})
	upDegraded, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "bob", PackageID: bindAllPkg.ID, ExpiresAt: &future})
	_, _ = db.ExecContext(ctx, `UPDATE user_packages SET status = 'degraded' WHERE id = ?`, upDegraded.ID)
	upExpired, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "charlie", PackageID: bindAllPkg.ID, ExpiresAt: &past})
	upDisabledPkg, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "dave", PackageID: disabledPkg.ID, ExpiresAt: &future})
	_, _ = db.ExecContext(ctx, `UPDATE packages SET enabled = 0 WHERE id = ?`, disabledPkg.ID)

	// Inbound 1: active + degraded included; expired + disabledPkg excluded.
	creds1, err := svc.ListActiveInboundCredentials(ctx, 1, now)
	if err != nil {
		t.Fatalf("ListActiveInboundCredentials(1): %v", err)
	}
	if len(creds1) != 2 || creds1[0].UserPackageID != upActive.ID || creds1[1].UserPackageID != upDegraded.ID {
		t.Fatalf("expected [active, degraded] on inbound 1, got %+v", creds1)
	}

	// Inbound 2: explicitly disabled in package_node_settings -> 0 creds.
	creds2, err := svc.ListActiveInboundCredentials(ctx, 2, now)
	if err != nil {
		t.Fatalf("ListActiveInboundCredentials(2): %v", err)
	}
	if len(creds2) != 0 {
		t.Fatalf("expected 0 creds on explicitly excluded inbound 2, got %+v", creds2)
	}

	// Disabled inbound -> 0 creds.
	_, _ = db.ExecContext(ctx, `UPDATE xray_inbounds SET enabled = 0 WHERE id = 1`)
	credsDisabled, _ := svc.ListActiveInboundCredentials(ctx, 1, now)
	if len(credsDisabled) != 0 {
		t.Fatalf("expected 0 creds when inbound disabled, got %+v", credsDisabled)
	}
	_, _ = db.ExecContext(ctx, `UPDATE xray_inbounds SET enabled = 1 WHERE id = 1`)

	// Bundle checks: disabled package returns empty nodes; expired returns empty nodes.
	bundleDis, err := svc.BuildUserPackageSubscriptionBundle(ctx, upDisabledPkg.ID)
	if err != nil || bundleDis.Status != StatusDisabled || len(bundleDis.Nodes) != 0 {
		t.Fatalf("expected disabled empty bundle, got (%+v, %v)", bundleDis, err)
	}
	bundleExp, err := svc.BuildUserPackageSubscriptionBundle(ctx, upExpired.ID)
	if err != nil || bundleExp.Status != StatusExpired || len(bundleExp.Nodes) != 0 {
		t.Fatalf("expected expired empty bundle, got (%+v, %v)", bundleExp, err)
	}
}

func TestWave1C05ConfirmedSyncAndConvergence(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Add server 2 and inbound on server 2.
	_, _ = db.ExecContext(ctx, `INSERT INTO servers (id, name, host, token_hash) VALUES (2, 'JP', 'jp.example', 't2')`)
	_, _ = db.ExecContext(ctx, `INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, traffic_multiplier, enabled) VALUES (3, 2, 'inb-jp', 'JP', 'vless', 443, 1.0, 1)`)

	pusher := &confirmedFakePusher{
		upsertOutcomes: map[int64]SyncServerOutcome{
			1: {OpID: "op-srv1", Version: 10, Queued: true, Err: errors.New("offline")},
			2: {Version: 20, Applied: false, Err: errors.New("rejected")},
		},
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	svc := NewService(store, pusher, WithClock(func() time.Time { return now }))

	pkg, _ := svc.CreatePackage(ctx, Package{Name: "MultiSrv", BindAllNodes: true, Enabled: true})
	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}
	if up.CredentialsSynced {
		t.Fatalf("expected credentials_synced=false when servers are queued/failed")
	}

	// Ack server 1 at required version 10 via delta op -> still false because server 2 is failed.
	if err := svc.AcknowledgeDeltaConfigOp(ctx, 1, "op-srv1", 10); err != nil {
		t.Fatal(err)
	}
	cur, _ := svc.GetUserPackage(ctx, up.ID)
	if cur.CredentialsSynced {
		t.Fatalf("expected credentials_synced=false while server 2 unapplied")
	}

	// Ack server 2 at lower full snapshot version 19 -> still false.
	snapSeq, err := store.CurrentSyncSeq(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AcknowledgeFullConfigSnapshot(ctx, 2, 19, 19, "hash-19", "hash-19", snapSeq); err != nil {
		t.Fatal(err)
	}
	cur, _ = svc.GetUserPackage(ctx, up.ID)
	if cur.CredentialsSynced {
		t.Fatalf("expected credentials_synced=false for stale version ack")
	}

	// Ack server 2 at required full snapshot version 20 -> all applied -> true!
	if err := svc.AcknowledgeFullConfigSnapshot(ctx, 2, 20, 20, "hash-20", "hash-20", snapSeq); err != nil {
		t.Fatal(err)
	}
	cur, _ = svc.GetUserPackage(ctx, up.ID)
	if !cur.CredentialsSynced {
		t.Fatalf("expected credentials_synced=true after both servers acked")
	}

	// Disable package with failed removal -> ListEnforceableUserPackages MUST include disabled unsynced!
	pusher.removeOutcomes = map[int64]SyncServerOutcome{
		1: {Version: 11, Applied: true},
		2: {Version: 21, Applied: false, Err: errors.New("timeout")},
	}
	disabled := StatusDisabled
	if _, err := svc.UpdateUserPackage(ctx, up.ID, UpdateUserPackageRequest{Status: &disabled}); err != nil {
		t.Fatal(err)
	}
	cur, _ = svc.GetUserPackage(ctx, up.ID)
	if cur.CredentialsSynced {
		t.Fatalf("expected credentials_synced=false after partial remove failure")
	}
	enf, err := store.ListEnforceableUserPackages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range enf {
		if item.ID == up.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected disabled unsynced user package in ListEnforceableUserPackages")
	}

	// Retry via ScanAndEnforce with server 2 now succeeding -> converges to synced!
	pusher.mu.Lock()
	pusher.removeCalls = nil
	pusher.removeOutcomes = map[int64]SyncServerOutcome{
		1: {Version: 12, Applied: true},
		2: {Version: 22, Applied: true},
	}
	pusher.mu.Unlock()
	if _, err := svc.ScanAndEnforce(ctx); err != nil {
		t.Fatal(err)
	}
	cur, _ = svc.GetUserPackage(ctx, up.ID)
	if !cur.CredentialsSynced {
		t.Fatalf("expected credentials_synced=true after ScanAndEnforce retry")
	}
	// Only unapplied server 2 should have been retried.
	pusher.mu.Lock()
	for _, tCall := range pusher.removeCalls {
		if tCall.ServerID == 1 {
			pusher.mu.Unlock()
			t.Fatalf("did not expect already-applied server 1 to be retried on remove")
		}
	}
	pusher.mu.Unlock()
}

func TestWave1C08NoConcurrentTrafficRollback(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	_ = EnsureSchema(ctx, db)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	svc := NewService(store, nil, WithClock(func() time.Time { return now }))

	pkg, _ := svc.CreatePackage(ctx, Package{Name: "NoClobber", ResetMode: ResetModeBindDay, Enabled: true})
	up, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, Label: "Initial"})

	const giB = int64(1 << 30)
	// Seed 100 GiB usage.
	if _, err := store.AddUserPackageUsage(ctx, up.ID, 40*giB, 60*giB, 100*giB, now); err != nil {
		t.Fatal(err)
	}

	// Simulate stale snapshot read BEFORE concurrent StatsReport (+2 GiB -> 102 GiB).
	stale, err := store.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserTrafficDelta{{Email: up.CredentialEmail, InboundTag: "inb-1x", UpBytes: 1 * giB, DownBytes: 1 * giB}},
	}); err != nil {
		t.Fatal(err)
	}

	// Updating stale struct directly via store.UpdateUserPackage MUST NOT roll back usage!
	stale.Label = "EditedLabel"
	if _, err := store.UpdateUserPackage(ctx, stale); err != nil {
		t.Fatal(err)
	}
	// FixAllUserPackageCycles MUST NOT roll back usage!
	_, _ = db.ExecContext(ctx, `UPDATE user_packages SET cycle_reset_at = '2020-01-01 00:00:00' WHERE id = ?`, up.ID)
	if _, err := svc.FixAllUserPackageCycles(ctx); err != nil {
		t.Fatal(err)
	}
	// RenewUserPackage with ResetUsage:false MUST NOT roll back usage!
	if _, err := svc.RenewUserPackage(ctx, up.ID, RenewUserPackageRequest{AddDays: 30, ResetUsage: false}); err != nil {
		t.Fatal(err)
	}

	after, err := svc.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Label != "EditedLabel" {
		t.Fatalf("expected label updated, got %q", after.Label)
	}
	if after.TrafficBilled != 102*giB || after.TrafficUsedUp != 41*giB || after.TrafficUsedDown != 61*giB {
		t.Fatalf("concurrent traffic rollback detected! got up=%d down=%d billed=%d (want 41/61/102 GiB)",
			after.TrafficUsedUp, after.TrafficUsedDown, after.TrafficBilled)
	}

	// RenewUserPackage with ResetUsage:true DOES reset usage to 0.
	resetUP, err := svc.RenewUserPackage(ctx, up.ID, RenewUserPackageRequest{AddDays: 0, ResetUsage: true})
	if err != nil {
		t.Fatal(err)
	}
	if resetUP.TrafficBilled != 0 || resetUP.TrafficUsedUp != 0 || resetUP.TrafficUsedDown != 0 {
		t.Fatalf("expected reset usage to 0, got %+v", resetUP)
	}
}

func TestWave1C09DeductForwardUsageUnified(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	_ = EnsureSchema(ctx, db)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	pusher := &recordingPusher{}
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	fbAllow, _ := svc.CreatePackage(ctx, Package{Name: "FBAllow", TrafficLimitBytes: 5000, AllowSelfForward: true, Enabled: true})
	fbDeny, _ := svc.CreatePackage(ctx, Package{Name: "FBDeny", TrafficLimitBytes: 5000, AllowSelfForward: false, Enabled: true})
	fbAllowID, fbDenyID := fbAllow.ID, fbDeny.ID

	mainAllow, _ := svc.CreatePackage(ctx, Package{Name: "MainAllow", TrafficLimitBytes: 1000, AllowSelfForward: true, FallbackPackageID: &fbAllowID, Enabled: true})
	mainDeny, _ := svc.CreatePackage(ctx, Package{Name: "MainDeny", TrafficLimitBytes: 1000, AllowSelfForward: true, FallbackPackageID: &fbDenyID, Enabled: true})
	mainHard, _ := svc.CreatePackage(ctx, Package{Name: "MainHard", TrafficLimitBytes: 1000, AllowSelfForward: true, Enabled: true})

	_, _ = db.ExecContext(ctx, `INSERT INTO users VALUES ('u2','user',1),('u3','user',1)`)
	upAllow, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: mainAllow.ID})
	upDeny, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "u2", PackageID: mainDeny.ID})
	upHard, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "u3", PackageID: mainHard.ID})

	// 1. Degrade to fallback that allows self-forward -> degraded=true, exhausted=false.
	ex, exp, deg, _, err := svc.DeductForwardUsage(ctx, upAllow.ID, 500, 500, 1000)
	if err != nil || !deg || ex || exp {
		t.Fatalf("expected degraded=true exhausted=false, got ex=%v exp=%v deg=%v err=%v", ex, exp, deg, err)
	}
	cur, _ := svc.GetUserPackage(ctx, upAllow.ID)
	if cur.Status != StatusDegraded || cur.PackageID != fbAllowID {
		t.Fatalf("expected degraded onto FBAllow, got %+v", cur)
	}

	// 2. Degrade to fallback that disallows self-forward -> degraded=true, exhausted=true.
	ex, _, deg, reason, err := svc.DeductForwardUsage(ctx, upDeny.ID, 500, 500, 1000)
	if err != nil || !deg || !ex || reason == "" {
		t.Fatalf("expected degraded=true exhausted=true, got ex=%v deg=%v reason=%q err=%v", ex, deg, reason, err)
	}

	// 3. Hard revoke when no fallback -> exhausted=true and credentials removed.
	ex, _, deg, _, err = svc.DeductForwardUsage(ctx, upHard.ID, 500, 500, 1000)
	if err != nil || !ex || deg {
		t.Fatalf("expected exhausted=true degraded=false, got ex=%v deg=%v err=%v", ex, deg, err)
	}
	curHard, _ := svc.GetUserPackage(ctx, upHard.ID)
	if curHard.Status != StatusExhausted {
		t.Fatalf("expected status exhausted, got %s", curHard.Status)
	}
}

func TestWave1R03BillLandingNodesAndR08SettledDeltasAndO02Metrics(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	_ = EnsureSchema(ctx, db)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

	var hookedPkg Package
	svc := NewService(NewSQLStore(db), nil, WithClock(func() time.Time { return now }), WithPackageUpdateHook(func(_ context.Context, pkg Package) {
		hookedPkg = pkg
	}))

	pkgB, _ := svc.CreatePackage(ctx, Package{Name: "PkgB", TrafficLimitBytes: 10000, BillingDirection: BillingDirectionBoth, Enabled: true})
	pkgBID := pkgB.ID
	pkgA, _ := svc.CreatePackage(ctx, Package{
		Name: "PkgA", TrafficLimitBytes: 100, BillingDirection: BillingDirectionBoth,
		FallbackPackageID: &pkgBID, BillLandingNodes: false, BindAllNodes: true, Enabled: true,
	})
	if err := svc.SetPackageNodes(ctx, pkgA.ID, []PackageNodeSetting{
		{InboundID: 1, MultiplierOverride: 3.0, SpeedOverrideMbps: -1, Enabled: true},
		{InboundID: 2, MultiplierOverride: 0.5, SpeedOverrideMbps: -1, Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}
	// Verify UpdatePackage hook fires.
	pkgA.Description = "updated"
	if _, err := svc.UpdatePackage(ctx, pkgA); err != nil {
		t.Fatal(err)
	}
	if hookedPkg.ID != pkgA.ID || hookedPkg.Description != "updated" {
		t.Fatalf("expected package update hook invoked, got %+v", hookedPkg)
	}

	up, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkgA.ID})

	// 1. lite_landing with BillLandingNodes=false -> skips deduction, BilledKnown=true, BilledBytes=0.
	landRes, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID: 1, ServerRole: "lite_landing", WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserTrafficDelta{{Email: up.CredentialEmail, InboundTag: "inb-1x", UpBytes: 100, DownBytes: 100}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if landRes.SkippedLandingUsers != 1 || landRes.TotalBilled != 0 {
		t.Fatalf("expected lite_landing skip, got %+v", landRes)
	}
	if len(landRes.SettledDeltas) != 1 || !landRes.SettledDeltas[0].BilledKnown || landRes.SettledDeltas[0].BilledBytes != 0 {
		t.Fatalf("expected SettledDelta with BilledKnown=true BilledBytes=0, got %+v", landRes.SettledDeltas)
	}

	// 2. full server report triggers downgrade from PkgA (3x) to PkgB; SettledDeltas MUST record 3x (600 bytes) + untagged (1x, Unattributed=true).
	res, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID: 1, ServerRole: "full", WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserTrafficDelta{
			{Email: up.CredentialEmail, InboundTag: "inb-1x", UpBytes: 100, DownBytes: 100}, // 200 * 3.0 = 600 -> triggers degrade to PkgB!
			{Email: up.CredentialEmail, InboundTag: "", UpBytes: 50, DownBytes: 50},        // untagged -> 1.0x = 100, Unattributed=true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.SettledDeltas) != 2 {
		t.Fatalf("expected 2 settled deltas, got %+v", res.SettledDeltas)
	}
	if res.SettledDeltas[0].PackageID != pkgA.ID || res.SettledDeltas[0].Multiplier != 3.0 || res.SettledDeltas[0].BilledBytes != 600 || !res.SettledDeltas[0].BilledKnown {
		t.Fatalf("expected delta[0] settled at PkgA 3x=600, got %+v", res.SettledDeltas[0])
	}
	if !res.SettledDeltas[1].BilledKnown || !res.SettledDeltas[1].Unattributed || res.SettledDeltas[1].BilledBytes != 100 {
		t.Fatalf("expected delta[1] untagged unattributed 1x=100, got %+v", res.SettledDeltas[1])
	}

	// 3. Batch telemetry metrics populated.
	metrics := svc.StatsMetrics()
	if metrics.ReportsProcessed < 2 || metrics.BatchesCommitted < 1 || metrics.BatchErrors != 0 {
		t.Fatalf("unexpected batch metrics: %+v", metrics)
	}
}
