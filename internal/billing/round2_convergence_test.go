package billing

import (
	"context"
	"testing"
	"time"
)

func TestRound2CA1C02AdminRevocationPathsPersistTombstones(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Add a second inbound on server 2 for explicit node binding/unbinding assertions.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO servers (id, name, host, token_hash) VALUES (2, 'srv-2', '198.51.100.2', 'tok-2');
		INSERT INTO xray_inbounds (id, server_id, tag, protocol, port, traffic_multiplier, enabled)
		VALUES (10, 2, 'inb-s2', 'vless', 443, 1.0, 1);
	`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	// Simulate crash before RPC by running with pusher == nil for tombstone persistence assertions.
	svc := NewService(store, nil, WithClock(func() time.Time { return now }))

	pkg, err := svc.CreatePackage(ctx, Package{
		Name:              "BindAllPkg",
		TrafficLimitBytes: 10000,
		BindAllNodes:      true,
		Enabled:           true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.SetUserPackageCredentialsSynced(ctx, up.ID, true)

	// 1. SetPackageNodes disables inbound 10 under bind_all_nodes -> must enqueue durable tombstone for server 2 / inb-s2!
	if err := svc.SetPackageNodes(ctx, pkg.ID, []PackageNodeSetting{
		{InboundID: 10, Enabled: false},
	}); err != nil {
		t.Fatalf("SetPackageNodes disable node: %v", err)
	}
	pending, err := store.ListPendingRevocations(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].InboundTag != "inb-s2" || pending[0].CredentialEmail != up.CredentialEmail {
		t.Fatalf("CA1-C02 BUG: expected durable pending tombstone on server 2/inb-s2 after SetPackageNodes disable, got %+v", pending)
	}

	// Re-enable inbound 10 -> must supersede tombstone and mark credentials_synced=0.
	if err := svc.SetPackageNodes(ctx, pkg.ID, []PackageNodeSetting{
		{InboundID: 10, Enabled: true},
	}); err != nil {
		t.Fatalf("SetPackageNodes re-enable node: %v", err)
	}
	pendingAfterReAdd, _ := store.ListPendingRevocations(ctx, 2)
	if len(pendingAfterReAdd) != 0 {
		t.Fatalf("CA1-C02 BUG: expected server 2 tombstone superseded on node re-add, got %+v", pendingAfterReAdd)
	}
	upAfterReAdd, _ := store.GetUserPackage(ctx, up.ID)
	if upAfterReAdd.CredentialsSynced {
		t.Fatalf("CA1-C02 BUG: expected credentials_synced=false after adding node")
	}

	// 2. UpdatePackage turning bind_all_nodes true -> false (with no explicit nodes) -> must enqueue tombstones for ALL old targets.
	pkgNoBindAll := pkg
	pkgNoBindAll.BindAllNodes = false
	if _, err := svc.UpdatePackage(ctx, pkgNoBindAll); err != nil {
		t.Fatalf("UpdatePackage bind_all_nodes=false: %v", err)
	}
	// Restore explicit node binding for step 3 test? First assert server 1 (inb-1x) got tombstone!
	pendingS1, _ := store.ListPendingRevocations(ctx, 1)
	if len(pendingS1) == 0 {
		t.Fatalf("CA1-C02 BUG: expected pending tombstone on server 1 after bind_all_nodes true->false")
	}

	// Re-enable bind_all_nodes=true, then disable package template (Enabled true->false).
	pkgBindAll := pkg
	pkgBindAll.BindAllNodes = true
	if _, err := svc.UpdatePackage(ctx, pkgBindAll); err != nil {
		t.Fatal(err)
	}
	pendingS1, _ = store.ListPendingRevocations(ctx, 1)
	if len(pendingS1) != 0 {
		t.Fatalf("expected server 1 tombstone superseded after bind_all_nodes=true, got %+v", pendingS1)
	}
	pkgDisabled := pkg
	pkgDisabled.Enabled = false
	if _, err := svc.UpdatePackage(ctx, pkgDisabled); err != nil {
		t.Fatalf("UpdatePackage enabled=false: %v", err)
	}
	pendingAll, _ := store.ListPendingRevocations(ctx, 0)
	if len(pendingAll) < 2 {
		t.Fatalf("CA1-C02 BUG: expected tombstones for all bound targets after disabling package template, got %+v", pendingAll)
	}

	// Re-enable package template -> supersedes tombstones and marks credentials_synced=0.
	pkgReEn := pkg
	pkgReEn.Enabled = true
	if _, err := svc.UpdatePackage(ctx, pkgReEn); err != nil {
		t.Fatal(err)
	}
	if left, _ := store.ListPendingRevocations(ctx, 0); len(left) != 0 {
		t.Fatalf("expected tombstones superseded after re-enabling package template, got %+v", left)
	}

	// 3. SetUserPackageStatusCAS (admin manual disable) must persist tombstones INSIDE the same tx (even with nil pusher!).
	disabled := StatusDisabled
	if _, err := svc.UpdateUserPackage(ctx, up.ID, UpdateUserPackageRequest{Status: &disabled}); err != nil {
		t.Fatalf("UpdateUserPackage disabled: %v", err)
	}
	pendingDisabled, _ := store.ListPendingRevocations(ctx, 0)
	if len(pendingDisabled) < 2 {
		t.Fatalf("CA1-C02 BUG: expected durable tombstones persisted in SetUserPackageStatusCAS tx for disabled user_package, got %+v", pendingDisabled)
	}

	// 4. Verify RPC replay fires when pusher is attached on SetPackageNodes / UpdatePackage.
	pusher := &confirmedFakePusher{
		removeOutcomes: map[int64]SyncServerOutcome{
			1: {Version: 2, Applied: true},
			2: {Version: 2, Applied: true},
		},
	}
	svcPush := NewService(store, pusher, WithClock(func() time.Time { return now }))
	active := StatusActive
	if _, err := svcPush.UpdateUserPackage(ctx, up.ID, UpdateUserPackageRequest{Status: &active}); err != nil {
		t.Fatal(err)
	}
	pusher.mu.Lock()
	pusher.removeCalls = nil
	pusher.mu.Unlock()
	if err := svcPush.SetPackageNodes(ctx, pkg.ID, []PackageNodeSetting{{InboundID: 10, Enabled: false}}); err != nil {
		t.Fatal(err)
	}
	pusher.mu.Lock()
	rmCount := len(pusher.removeCalls)
	pusher.mu.Unlock()
	if rmCount == 0 {
		t.Fatalf("CA1-C02 BUG: expected SetPackageNodes to immediately replay removal RPC on server 2")
	}
}

func TestRound2CA1S02AuthGenerationFence(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	pusher := &confirmedFakePusher{
		removeOutcomes: map[int64]SyncServerOutcome{1: {Version: 5, Applied: true}},
	}
	svc := NewService(store, pusher, WithClock(func() time.Time { return now }))

	pkg, err := svc.CreatePackage(ctx, Package{
		Name: "AuthGenPkg", TrafficLimitBytes: 10000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID: up.ID, Username: up.Username, ServerID: 1, InboundID: 1, InboundTag: "inb-1x",
		Protocol: "vless", CredentialEmail: up.CredentialEmail, Status: RevocationPending,
	}}, now)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("EnqueueRevocationTasks: %+v err=%v", tasks, err)
	}
	var storedGen int64
	if err := db.QueryRowContext(ctx, `SELECT auth_generation FROM credential_revocation_tasks WHERE id = ?`, tasks[0].ID).Scan(&storedGen); err != nil {
		t.Fatalf("CA1-S02 BUG: credential_revocation_tasks missing auth_generation column: %v", err)
	}
	if storedGen != up.AuthGeneration {
		t.Fatalf("CA1-S02 BUG: want task auth_generation=%d, got %d", up.AuthGeneration, storedGen)
	}

	// Bump user_package auth_generation (simulating re-authorization) and verify ReplayPendingRevocations supersedes it.
	if _, err := db.ExecContext(ctx, `UPDATE user_packages SET auth_generation = auth_generation + 1 WHERE id = ?`, up.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReplayPendingRevocations(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var st string
	if err := db.QueryRowContext(ctx, `SELECT status FROM credential_revocation_tasks WHERE id = ?`, tasks[0].ID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st != RevocationSuperseded {
		t.Fatalf("CA1-S02 BUG: expected tombstone superseded by auth_generation fence, got %q", st)
	}
	pusher.mu.Lock()
	rm := len(pusher.removeCalls)
	pusher.mu.Unlock()
	if rm != 0 {
		t.Fatalf("CA1-S02 BUG: expected 0 remove RPCs for superseded tombstone, got %d", rm)
	}

	// Also verify AcknowledgeFullConfigSnapshot marks higher-auth_generation tombstones superseded.
	tasks2, err := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID: up.ID, Username: up.Username, ServerID: 1, InboundID: 1, InboundTag: "inb-1x",
		Protocol: "vless", CredentialEmail: up.CredentialEmail, Status: RevocationPending,
	}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE user_packages SET auth_generation = auth_generation + 1 WHERE id = ?`, up.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcknowledgeFullConfigSnapshot(ctx, 1, 10, 10, "hash-10", "hash-10", tasks2[0].CreatedSeq, now); err != nil {
		t.Fatal(err)
	}
	var st2, lastErr2 string
	if err := db.QueryRowContext(ctx, `SELECT status, last_error FROM credential_revocation_tasks WHERE id = ?`, tasks2[0].ID).Scan(&st2, &lastErr2); err != nil {
		t.Fatal(err)
	}
	if st2 != RevocationSuperseded || lastErr2 != "superseded_by_auth_generation" {
		t.Fatalf("CA1-S02 BUG: AcknowledgeFullConfigSnapshot status=%q last_error=%q, want superseded/superseded_by_auth_generation", st2, lastErr2)
	}
}

func TestRound2CA1C04DeductForwardUsageForPackageCAS(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := NewSQLStore(db)
	svc := NewService(store, nil)

	pkgMain, err := svc.CreatePackage(ctx, Package{Name: "Main", TrafficLimitBytes: 1000, BindAllNodes: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	pkgFallback, err := svc.CreatePackage(ctx, Package{Name: "Fallback", TrafficLimitBytes: 500, BindAllNodes: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkgFallback.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Late delta from pkgMain era must NOT deduct quota on pkgFallback or exhaust it!
	ex, exp, deg, reason, err := svc.DeductForwardUsageForPackage(ctx, up.ID, pkgMain.ID, 300, 300, 600)
	if err != nil || ex || exp || deg {
		t.Fatalf("CA1-C04 BUG: stale package delta caused ex=%v exp=%v deg=%v reason=%q err=%v", ex, exp, deg, reason, err)
	}
	after, err := store.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.TrafficBilled != 0 || after.Status != StatusActive {
		t.Fatalf("CA1-C04 BUG: fallback package mutated by old-generation delta: %+v", after)
	}
}
