package billing

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRemediationP006FullSyncDoesNotAckNewerVersion(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	svc := NewService(store, nil, WithClock(func() time.Time { return now }))

	pkg, err := svc.CreatePackage(ctx, Package{Name: "SyncVer", BindAllNodes: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	up20, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx, `INSERT INTO users VALUES ('bob', 'user', 1)`)
	up21, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "bob", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}

	// T1: up20 requires v20, T2: concurrent bind up21 requires v21 (credentials_synced=false until ack).
	_ = store.SetUserPackageCredentialsSynced(ctx, up20.ID, false)
	_ = store.SetUserPackageCredentialsSynced(ctx, up21.ID, false)
	if _, err := store.RecordUserPackageServerSyncs(ctx, up20.ID, []int64{1}, []UserPackageServerSync{
		{UserPackageID: up20.ID, ServerID: 1, Action: "upsert", RequiredVersion: 20, State: SyncStatePending},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordUserPackageServerSyncs(ctx, up21.ID, []int64{1}, []UserPackageServerSync{
		{UserPackageID: up21.ID, ServerID: 1, Action: "upsert", RequiredVersion: 21, State: SyncStatePending},
	}); err != nil {
		t.Fatal(err)
	}

	// T3: full sync v20 ACK arrives -> MUST ack v20, MUST leave v21 pending!
	snapSeq, err := store.CurrentSyncSeq(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AcknowledgeFullConfigSnapshot(ctx, 1, 20, 20, "hash-20", "hash-20", snapSeq); err != nil {
		t.Fatal(err)
	}

	syncs20, _ := store.ListUserPackageServerSyncs(ctx, up20.ID)
	if len(syncs20) != 1 || syncs20[0].State != SyncStateApplied {
		t.Fatalf("expected v20 row applied, got %+v", syncs20)
	}
	syncs21, _ := store.ListUserPackageServerSyncs(ctx, up21.ID)
	if len(syncs21) != 1 || syncs21[0].State != SyncStatePending {
		t.Fatalf("P0-06 BUG: full sync v20 falsely marked required_version=21 as %+v", syncs21)
	}
	got21, _ := store.GetUserPackage(ctx, up21.ID)
	if got21.CredentialsSynced {
		t.Fatalf("P0-06 BUG: up21 credentials_synced must stay false after full sync v20 ACK")
	}
}

func TestRemediationP007OfflineRevocationPreservedOnDowngradeAndDelete(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Server 1 (A, offline) has inbound 1; Server 2 (B, online) has inbound 3.
	_, _ = db.ExecContext(ctx, `INSERT INTO servers (id, name, host, token_hash) VALUES (2, 'SrvB', 'b.example', 't2')`)
	_, _ = db.ExecContext(ctx, `INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, traffic_multiplier, enabled) VALUES (3, 2, 'inb-b', 'B', 'vless', 443, 1.0, 1)`)
	_, _ = db.ExecContext(ctx, `INSERT INTO users VALUES ('bob', 'user', 1)`)

	pusher := &confirmedFakePusher{
		upsertOutcomes: map[int64]SyncServerOutcome{
			1: {Version: 10, Applied: true},
			2: {Version: 1, Applied: true},
		},
		removeOutcomes: map[int64]SyncServerOutcome{
			1: {Version: 11, Queued: true, Err: errors.New("server A offline")},
			2: {Version: 2, Applied: true},
		},
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	svc := NewService(store, pusher, WithClock(func() time.Time { return now }))

	pkg2, _ := svc.CreatePackage(ctx, Package{Name: "Pkg2-B", Enabled: true})
	_ = svc.SetPackageNodes(ctx, pkg2.ID, []PackageNodeSetting{{InboundID: 3, MultiplierOverride: -1, SpeedOverrideMbps: -1, Enabled: true}})
	pkg2ID := pkg2.ID
	pkg1, _ := svc.CreatePackage(ctx, Package{Name: "Pkg1-A", TrafficLimitBytes: 1000, FallbackPackageID: &pkg2ID, Enabled: true})
	_ = svc.SetPackageNodes(ctx, pkg1.ID, []PackageNodeSetting{{InboundID: 1, MultiplierOverride: -1, SpeedOverrideMbps: -1, Enabled: true}})

	up1, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg1.ID})
	up2, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "bob", PackageID: pkg1.ID})

	// User 1 downgrades from Pkg1 (Server A offline) to Pkg2 (Server B online).
	if _, err := svc.ApplyStatsReport(ctx, StatsReport{
		ServerID: 1, ServerRole: "full", WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserTrafficDelta{{Email: up1.CredentialEmail, InboundTag: "inb-1x", UpBytes: 500, DownBytes: 500}},
	}); err != nil {
		t.Fatal(err)
	}
	syncs1, _ := store.ListUserPackageServerSyncs(ctx, up1.ID)
	foundSrvA := false
	for _, s := range syncs1 {
		if s.ServerID == 1 && s.Action == "remove" && s.State != SyncStateApplied {
			foundSrvA = true
		}
	}
	if !foundSrvA {
		t.Fatalf("P0-07 BUG: Server A unacked remove row was pruned/lost after downgrade! got %+v", syncs1)
	}

	// User 2 deleted via DeleteUserPackage while Server A is offline.
	if err := svc.DeleteUserPackage(ctx, up2.ID); err != nil {
		t.Fatal(err)
	}
	// Verify persistent revocation tombstone table has pending rows for BOTH users on Server 1.
	var pendingCnt int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = 1 AND status != 'applied' AND credential_email IN (?, ?)`,
		up1.CredentialEmail, up2.CredentialEmail).Scan(&pendingCnt); err != nil {
		t.Fatalf("P0-07 BUG: credential_revocation_tasks query failed: %v", err)
	}
	if pendingCnt != 2 {
		t.Fatalf("expected 2 pending revocation tombstones on Server A (alice+bob), got %d", pendingCnt)
	}

	// Bring Server A online, first failing ACK -> tombstones MUST stay unapplied!
	pusher.mu.Lock()
	pusher.removeCalls = nil
	pusher.removeOutcomes = map[int64]SyncServerOutcome{
		1: {Version: 12, Applied: false, Err: errors.New("still failing")},
	}
	pusher.mu.Unlock()
	if err := svc.ReplayPendingRevocations(ctx, 1); err == nil {
		t.Fatalf("expected ReplayPendingRevocations to return error while Server A rejects")
	}
	stillPending, _ := store.ListPendingRevocations(ctx, 1)
	if len(stillPending) != 2 {
		t.Fatalf("expected 2 tombstones to remain unapplied before Server A ACK, got %+v", stillPending)
	}

	// Now Server A ACKs -> receives removals for BOTH alice and bob, tombstones transition to applied!
	pusher.mu.Lock()
	pusher.removeCalls = nil
	pusher.removeOutcomes = map[int64]SyncServerOutcome{
		1: {Version: 13, Applied: true},
	}
	pusher.mu.Unlock()
	if err := svc.ReplayPendingRevocations(ctx, 1); err != nil {
		t.Fatalf("ReplayPendingRevocations after Server A online: %v", err)
	}
	afterPending, _ := store.ListPendingRevocations(ctx, 1)
	if len(afterPending) != 0 {
		t.Fatalf("expected 0 pending tombstones after Server A ACK, got %+v", afterPending)
	}
	var appliedWithAck int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = 1 AND status = 'applied' AND acked_at IS NOT NULL`).Scan(&appliedWithAck)
	if appliedWithAck != 2 {
		t.Fatalf("expected 2 applied tombstones with acked_at set, got %d", appliedWithAck)
	}
}

func TestRemediationP008CASPreventsRevokeAfterConcurrentTopUp(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	svc := NewService(store, nil, WithClock(func() time.Time { return now }))

	future := now.Add(24 * time.Hour)
	pkg, _ := svc.CreatePackage(ctx, Package{Name: "CAS", TrafficLimitBytes: 1000, Enabled: true})
	up, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, ExpiresAt: &future})
	// Push usage to 1000 (at limit) without yet calling enforce.
	if _, err := store.AddUserPackageUsage(ctx, up.ID, 500, 500, 1000, now); err != nil {
		t.Fatal(err)
	}
	// Concurrent top-up raises quota to 5000!
	if _, err := svc.RenewUserPackage(ctx, up.ID, RenewUserPackageRequest{AddTraffic: 4000}); err != nil {
		t.Fatal(err)
	}
	// Stale TransitionStatus to exhausted MUST return (false, nil)!
	transitioned, err := store.TransitionStatus(ctx, up.ID, []string{StatusActive, StatusDegraded}, StatusExhausted, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if transitioned {
		t.Fatalf("P0-08 BUG: CAS TransitionStatus falsely exhausted package after concurrent top-up!")
	}
	// Stale TransitionStatus to expired (expires_at is in future) MUST return (false, nil)!
	transitioned, err = store.TransitionStatus(ctx, up.ID, []string{StatusActive, StatusDegraded}, StatusExpired, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if transitioned {
		t.Fatalf("P0-08 BUG: CAS TransitionStatus falsely expired package with future expires_at!")
	}
	after, _ := store.GetUserPackage(ctx, up.ID)
	if after.Status != StatusActive {
		t.Fatalf("expected status active, got %s", after.Status)
	}

	// DegradeUserPackage MUST also return (false, nil) when quota was topped up.
	fbPkg, _ := svc.CreatePackage(ctx, Package{Name: "FB", Enabled: true})
	if _, deg, derr := store.DegradeUserPackage(ctx, up.ID, []string{StatusActive}, fbPkg, now); derr != nil || deg {
		t.Fatalf("P0-08 BUG: DegradeUserPackage falsely degraded after top-up (deg=%v err=%v)", deg, derr)
	}

	// Interleaved patch metadata edit: admin reads active snapshot -> billing exhausts -> admin edits label -> status stays exhausted!
	_, err = store.AddUserPackageUsage(ctx, up.ID, 2500, 2500, 5000, now)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.TransitionStatus(ctx, up.ID, []string{StatusActive}, StatusExhausted, false, now); err != nil || !ok {
		t.Fatalf("expected exhausted transition (ok=%v err=%v)", ok, err)
	}
	newLabel := "AdminRenamed"
	patched, err := svc.UpdateUserPackage(ctx, up.ID, UpdateUserPackageRequest{Label: &newLabel})
	if err != nil {
		t.Fatal(err)
	}
	if patched.Label != "AdminRenamed" || patched.Status != StatusExhausted {
		t.Fatalf("P0-08 BUG: patch edit clobbered status! got label=%q status=%q", patched.Label, patched.Status)
	}
}

type serverHookSpy struct {
	changedUPs []int64
	removed    []string
	pkgCalls   int
	pkgID      int64
	servers    []int64
	emails     []string
}

func (s *serverHookSpy) OnUserPackageChanged(_ context.Context, id int64) error {
	s.changedUPs = append(s.changedUPs, id)
	return nil
}

func (s *serverHookSpy) OnUserPackageRemoved(_ context.Context, email string, _ []int64) error {
	s.removed = append(s.removed, email)
	return nil
}

func (s *serverHookSpy) OnPackageLimitsOrNodesChanged(_ context.Context, pkgID int64, serverIDs []int64, emails []string) error {
	s.pkgCalls++
	s.pkgID = pkgID
	s.servers = append([]int64(nil), serverIDs...)
	s.emails = append([]string(nil), emails...)
	return nil
}

func TestRemediationP106SetPackageNodesNotifiesRemovedAndAddedServers(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx, `INSERT INTO servers (id, name, host, token_hash) VALUES (2, 'JP', 'jp.example', 't2')`)
	_, _ = db.ExecContext(ctx, `INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, traffic_multiplier, enabled) VALUES (3, 2, 'inb-jp', 'JP', 'vless', 443, 1.0, 1)`)

	spy := &serverHookSpy{}
	svc := NewService(NewSQLStore(db), nil, WithRateLimitHook(spy))

	pkg, _ := svc.CreatePackage(ctx, Package{Name: "MoveSrv", SpeedLimitMbps: 100, Enabled: true})
	_ = svc.SetPackageNodes(ctx, pkg.ID, []PackageNodeSetting{{InboundID: 1, MultiplierOverride: -1, SpeedOverrideMbps: -1, Enabled: true}})
	up, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})

	// Replace inbound 1 (Server 1) with inbound 3 (Server 2).
	spy.pkgCalls = 0
	spy.servers = nil
	if err := svc.SetPackageNodes(ctx, pkg.ID, []PackageNodeSetting{{InboundID: 3, MultiplierOverride: -1, SpeedOverrideMbps: -1, Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	if spy.pkgCalls != 1 {
		t.Fatalf("P1-06 BUG: expected OnPackageLimitsOrNodesChanged invoked once, got %d", spy.pkgCalls)
	}
	has1, has2 := false, false
	for _, sid := range spy.servers {
		if sid == 1 {
			has1 = true
		}
		if sid == 2 {
			has2 = true
		}
	}
	if !has1 || !has2 {
		t.Fatalf("P1-06 BUG: expected union of old server 1 and new server 2, got %v", spy.servers)
	}
	if len(spy.emails) != 1 || spy.emails[0] != up.CredentialEmail {
		t.Fatalf("expected email %q, got %v", up.CredentialEmail, spy.emails)
	}

	// Updating package template speed limit MUST also notify OnPackageLimitsOrNodesChanged.
	spy.pkgCalls = 0
	spy.servers = nil
	pkg.SpeedLimitMbps = 250
	if _, err := svc.UpdatePackage(ctx, pkg); err != nil {
		t.Fatal(err)
	}
	if spy.pkgCalls != 1 || len(spy.servers) != 1 || spy.servers[0] != 2 {
		t.Fatalf("expected UpdatePackage to notify server 2, got calls=%d servers=%v", spy.pkgCalls, spy.servers)
	}
}
