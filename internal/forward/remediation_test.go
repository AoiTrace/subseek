package forward

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/storage"
)

type failingLedger struct {
	err error
}

func (f *failingLedger) RecordForwardTraffic(context.Context, ForwardLedgerEntry) error {
	return f.err
}

func TestRemediationP002UpdateUserRuleCrossPackageAndQuota(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	_, err := db.ExecContext(ctx, `
		ALTER TABLE packages ADD COLUMN allowed_forward_chains_json TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE packages ADD COLUMN bill_landing_nodes INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE user_packages ADD COLUMN credentials_synced INTEGER NOT NULL DEFAULT 1;
		INSERT INTO packages (id, name, allow_self_forward, max_forward_rules, forward_multiplier, traffic_limit_bytes, speed_limit_mbps)
		VALUES (3, 'PkgB', 1, 1, 2.0, 100000, 100);
		INSERT INTO user_packages (id, username, package_id, label, status, traffic_limit_bytes, speed_override_mbps, expires_at)
		VALUES (104, 'alice', 3, 'Alice-B', 'active', 0, -1, '2099-01-01 00:00:00');
	`)
	if err != nil {
		t.Fatal(err)
	}

	disp := &mockDispatcher{}
	svc, err := NewService(Deps{DB: db, Dispatcher: disp, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	chainA, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "ChainA", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 33001, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create rule on Package A (101).
	rule, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Update rule switching to Package B (104).
	updated, err := svc.UpdateUserRule(ctx, "alice", rule.ID, UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 104, TargetHost: "93.184.216.34", TargetPort: 8443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatalf("UpdateUserRule switch to pkgB: %v", err)
	}
	if updated.UserPackageID != 104 {
		t.Fatalf("P0-02 BUG: rule.UserPackageID = %d, want 104 (persisted in SQLite)", updated.UserPackageID)
	}

	// Re-query directly from DB.
	var dbPkgID int64
	if err := db.QueryRowContext(ctx, `SELECT user_package_id FROM forward_rules WHERE id = ?`, rule.ID).Scan(&dbPkgID); err != nil {
		t.Fatal(err)
	}
	if dbPkgID != 104 {
		t.Fatalf("P0-02 BUG: SQLite user_package_id = %d, want 104", dbPkgID)
	}

	// Now Package B is at max_forward_rules = 1. Create a rule on Package A, then try migrating it to Package B -> MUST fail ErrQuotaExceeded!
	rule2, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 9443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateUserRule(ctx, "alice", rule2.ID, UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 104, TargetHost: "93.184.216.34", TargetPort: 9443, Protocol: ProtoTCP,
	}); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("P0-02 BUG: expected ErrQuotaExceeded migrating rule2 into full Package B, got %v", err)
	}
}

func TestRemediationP104LandingHopLedgerZeroBilledAndErrorPropagated(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	_, err := db.ExecContext(ctx, `
		ALTER TABLE packages ADD COLUMN allowed_forward_chains_json TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE packages ADD COLUMN bill_landing_nodes INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE user_packages ADD COLUMN credentials_synced INTEGER NOT NULL DEFAULT 1;
	`)
	if err != nil {
		t.Fatal(err)
	}
	led := &mockLedger{}
	svc, err := NewService(Deps{DB: db, Ledger: led, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}

	_ = svc.Store().CreateRule(ctx, RuleRecord{
		ID: "r-hop0", HopIndex: 0, ServerID: 1, OwnerUsername: "alice", UserPackageID: 101,
		ListenPort: 34001, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	})
	_ = svc.Store().CreateRule(ctx, RuleRecord{
		ID: "r-hop1", HopIndex: 1, ServerID: 2, OwnerUsername: "alice", UserPackageID: 101,
		ListenPort: 34002, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	})

	if _, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{RuleID: "r-hop0", HopIndex: 0, UserPackageID: 101, UpBytes: 400, DownBytes: 600},
		{RuleID: "r-hop1", HopIndex: 1, UserPackageID: 101, UpBytes: 400, DownBytes: 600},
	}); err != nil {
		t.Fatal(err)
	}
	if len(led.entries) != 2 {
		t.Fatalf("expected 2 ledger entries, got %d", len(led.entries))
	}
	if led.entries[0].BilledBytes != 2500 {
		t.Fatalf("expected hop 0 ledger BilledBytes=2500, got %d", led.entries[0].BilledBytes)
	}
	if led.entries[1].BilledBytes != 0 || !led.entries[1].BilledKnown {
		t.Fatalf("P1-04 BUG: expected landing hop 1 ledger BilledBytes=0 BilledKnown=true when bill_landing_nodes=0, got %+v", led.entries[1])
	}
	r1, _ := svc.Store().GetRule(ctx, "r-hop1")
	if r1.BilledBytes != 0 {
		t.Fatalf("P1-04 BUG: expected landing hop 1 rule BilledBytes=0, got %d", r1.BilledBytes)
	}

	// Ledger error MUST be returned (not swallowed with _ =).
	svcFail, err := NewService(Deps{DB: db, Ledger: &failingLedger{err: errors.New("ledger down")}, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svcFail.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{RuleID: "r-hop0", HopIndex: 0, UserPackageID: 101, UpBytes: 10, DownBytes: 10},
	}); err == nil {
		t.Fatalf("expected IngestForwardDeltas to propagate ledger error, got nil")
	}
}

func TestSyncChainSurfacesDegradedAndErrorFromAgentSyncResult(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	disp := &mockDispatcher{
		onReqFn: func(_ context.Context, _ int64, msgType string, _ any) (json.RawMessage, error) {
			if msgType == MsgForwardSync {
				return json.RawMessage(`{"ok":false,"error":"bind failed: address already in use","rules":[{"id":"r1","active":false,"state":"degraded","error":"rollback bind failed"}]}`), nil
			}
			return nil, nil
		},
	}
	svc, err := NewService(Deps{DB: db, Dispatcher: disp, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	chain, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "ConflictChain", Mode: ModeClassic, AutoSync: false,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 33010, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	synced, err := svc.SyncChain(ctx, chain.ID)
	if err != nil {
		t.Fatalf("SyncChain: %v", err)
	}
	if synced.Status != StatusDegraded || !strings.Contains(synced.LastSyncError, "rollback bind failed") {
		t.Fatalf("expected chain status=degraded with rollback error, got status=%q err=%q", synced.Status, synced.LastSyncError)
	}

	disp.onReqFn = func(_ context.Context, _ int64, msgType string, _ any) (json.RawMessage, error) {
		if msgType == MsgForwardSync {
			return json.RawMessage(`{"ok":false,"error":"listen tcp :33010: bind: address already in use"}`), nil
		}
		return nil, nil
	}
	syncedErr, err := svc.SyncChain(ctx, chain.ID)
	if err != nil {
		t.Fatalf("SyncChain error case: %v", err)
	}
	if syncedErr.Status != StatusError || !strings.Contains(syncedErr.LastSyncError, "address already in use") {
		t.Fatalf("expected chain status=error with bind error, got status=%q err=%q", syncedErr.Status, syncedErr.LastSyncError)
	}
}

func TestUpdateChainAutoSyncPreservesDegradedErrorAndDisabledStatus(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	disp := &mockDispatcher{
		onReqFn: func(_ context.Context, _ int64, msgType string, _ any) (json.RawMessage, error) {
			if msgType == MsgForwardSync {
				return json.RawMessage(`{"ok":false,"error":"bind failed","rules":[{"id":"r1","active":false,"state":"degraded","error":"rollback bind failed"}]}`), nil
			}
			return nil, nil
		},
	}
	svc, err := NewService(Deps{DB: db, Dispatcher: disp, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	chain, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "UpdateChainStatus", Mode: ModeClassic, AutoSync: false,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 33020, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Degraded rule returned by agent during UpdateChain(AutoSync: true) must NOT be reported as synced.
	updDeg, _, err := svc.UpdateChain(ctx, chain.ID, ChainUpsertRequest{
		Name: "UpdateChainStatus", Mode: ModeClassic, AutoSync: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 33020, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatalf("UpdateChain degraded: %v", err)
	}
	if updDeg.Status != StatusDegraded || !strings.Contains(updDeg.LastSyncError, "rollback bind failed") {
		t.Fatalf("UpdateChain degraded status lost: got status=%q err=%q", updDeg.Status, updDeg.LastSyncError)
	}

	// 2. Non-OK forward.sync_result without degraded rules must surface StatusError.
	disp.onReqFn = func(_ context.Context, _ int64, msgType string, _ any) (json.RawMessage, error) {
		if msgType == MsgForwardSync {
			return json.RawMessage(`{"ok":false,"error":"listen tcp :33020: bind: address already in use"}`), nil
		}
		return nil, nil
	}
	updErr, _, err := svc.UpdateChain(ctx, chain.ID, ChainUpsertRequest{
		Name: "UpdateChainStatus", Mode: ModeClassic, AutoSync: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 33020, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatalf("UpdateChain error: %v", err)
	}
	if updErr.Status != StatusError || !strings.Contains(updErr.LastSyncError, "address already in use") {
		t.Fatalf("UpdateChain error status lost: got status=%q err=%q", updErr.Status, updErr.LastSyncError)
	}

	// 3. Disabled chain with AutoSync: true must remain StatusDisabled even when agent reports ok=true.
	disp.onReqFn = func(_ context.Context, _ int64, msgType string, _ any) (json.RawMessage, error) {
		if msgType == MsgForwardSync {
			return json.RawMessage(`{"ok":true}`), nil
		}
		return nil, nil
	}
	disabled := false
	updDis, _, err := svc.UpdateChain(ctx, chain.ID, ChainUpsertRequest{
		Name: "UpdateChainStatus", Mode: ModeClassic, Enabled: &disabled, AutoSync: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 33020, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatalf("UpdateChain disabled: %v", err)
	}
	if updDis.Status != StatusDisabled {
		t.Fatalf("UpdateChain disabled status overwritten: got status=%q err=%q", updDis.Status, updDis.LastSyncError)
	}
}

func TestRound6REQ02FlushDirtyClearsTerminalErrors(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	disp := &mockDispatcher{
		onReqFn: func(_ context.Context, serverID int64, _ string, _ any) (json.RawMessage, error) {
			switch serverID {
			case 1:
				return nil, agenthub.ErrServerNotFound
			case 2:
				return nil, agenthub.ErrRoleForbidden
			case 3:
				return nil, ErrNotFound
			default:
				return nil, errors.New("temporary offline timeout")
			}
		},
	}
	svc, err := NewService(Deps{DB: db, Dispatcher: disp, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}

	assertOnlyServer4Dirty := func(phase string) {
		t.Helper()
		entries, err := svc.Store().listDirtyServerEntries(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].ServerID != 4 {
			t.Fatalf("%s: expected only transient server 4 dirty, got %+v", phase, entries)
		}
	}

	if err := svc.Store().MarkServersDirty(ctx, []int64{1, 2, 3, 4}, "seed"); err != nil {
		t.Fatal(err)
	}
	_ = svc.FlushDirtyServers(ctx)
	assertOnlyServer4Dirty("FlushDirtyServers")

	if err := svc.Store().MarkServersDirty(ctx, []int64{1, 2, 3, 4}, "seed2"); err != nil {
		t.Fatal(err)
	}
	_ = svc.flushDirtyServerIDs(ctx, []int64{1, 2, 3, 4}, nil)
	assertOnlyServer4Dirty("flushDirtyServerIDs")
}

func TestRevisionSnapshotLandingHopRespectsBillLandingNodes(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	_, err := db.ExecContext(ctx, `
		ALTER TABLE packages ADD COLUMN allowed_forward_chains_json TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE packages ADD COLUMN bill_landing_nodes INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE user_packages ADD COLUMN credentials_synced INTEGER NOT NULL DEFAULT 1;
		UPDATE packages SET forward_multiplier = 1.0, bill_landing_nodes = 0 WHERE id = 1;
		INSERT INTO packages (id, name, allow_self_forward, max_forward_rules, forward_multiplier, bill_landing_nodes, traffic_limit_bytes, speed_limit_mbps)
		VALUES (3, 'PkgBillLanding', 1, 2, 1.0, 1, 100000, 100);
		INSERT INTO user_packages (id, username, package_id, label, status, traffic_limit_bytes, speed_override_mbps, expires_at)
		VALUES (104, 'alice', 3, 'Alice-BillLanding', 'active', 100000, -1, '2099-01-01 00:00:00');
	`)
	if err != nil {
		t.Fatal(err)
	}

	led := &mockLedger{}
	svc, err := NewService(Deps{DB: db, Ledger: led, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}

	rules := []RuleRecord{
		{ID: "r-nobill-h0", HopIndex: 0, ServerID: 1, OwnerUsername: "alice", UserPackageID: 101, ListenPort: 35001, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true},
		{ID: "r-nobill-h1", HopIndex: 1, ServerID: 2, OwnerUsername: "alice", UserPackageID: 101, ListenPort: 35002, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true},
		{ID: "r-bill-h0", HopIndex: 0, ServerID: 1, OwnerUsername: "alice", UserPackageID: 104, ListenPort: 35003, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true},
		{ID: "r-bill-h1", HopIndex: 1, ServerID: 2, OwnerUsername: "alice", UserPackageID: 104, ListenPort: 35004, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true},
	}
	for _, r := range rules {
		if err := svc.Store().CreateRule(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	rNoBill, err := svc.Store().GetRule(ctx, "r-nobill-h1")
	if err != nil {
		t.Fatal(err)
	}
	rBill, err := svc.Store().GetRule(ctx, "r-bill-h1")
	if err != nil {
		t.Fatal(err)
	}
	if rNoBill.Revision < 1 || rBill.Revision < 1 {
		t.Fatalf("expected persisted revisions >= 1, got nobill=%d bill=%d", rNoBill.Revision, rBill.Revision)
	}

	if _, err := svc.IngestForwardDeltas(ctx, 2, []ForwardDelta{
		{RuleID: rNoBill.ID, Revision: rNoBill.Revision, HopIndex: 1, UserPackageID: 101, UpBytes: 4000, DownBytes: 8000},
		{RuleID: rBill.ID, Revision: rBill.Revision, HopIndex: 1, UserPackageID: 104, UpBytes: 4000, DownBytes: 8000},
	}); err != nil {
		t.Fatal(err)
	}

	gotNoBill, err := svc.Store().GetRule(ctx, rNoBill.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotBill, err := svc.Store().GetRule(ctx, rBill.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotNoBill.BilledBytes != 0 {
		t.Fatalf("M-02: expected bill_landing_nodes=false landing hop billed_bytes=0, got %d", gotNoBill.BilledBytes)
	}
	if gotBill.BilledBytes != 12000 {
		t.Fatalf("expected bill_landing_nodes=true landing hop billed_bytes=12000, got %d", gotBill.BilledBytes)
	}

	var pkg101Billed, pkg104Billed int64
	if err := db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 101`).Scan(&pkg101Billed); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 104`).Scan(&pkg104Billed); err != nil {
		t.Fatal(err)
	}
	if pkg101Billed != 0 {
		t.Fatalf("expected user_package 101 traffic_billed=0, got %d", pkg101Billed)
	}
	if pkg104Billed != 12000 {
		t.Fatalf("expected user_package 104 traffic_billed=12000, got %d", pkg104Billed)
	}
}

func TestRound7REQ04ReconcileUserPackageLimitsTx(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	_, err := db.ExecContext(ctx, `
		ALTER TABLE packages ADD COLUMN allowed_forward_chains_json TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE packages ADD COLUMN bill_landing_nodes INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE user_packages ADD COLUMN credentials_synced INTEGER NOT NULL DEFAULT 1;
	`)
	if err != nil {
		t.Fatal(err)
	}

	disp := &mockDispatcher{}
	svc, err := NewService(Deps{DB: db, Dispatcher: disp, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	chain, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "R7LimitsChain", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{
			EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 36001, Protocol: ProtoTCP,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	activeRule, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	disabledRule, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 8443, Protocol: ProtoTCP, Enabled: &disabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if activeRule.SpeedLimitBps != 12_500_000 || activeRule.Revision != 1 {
		t.Fatalf("unexpected initial rule state: speed=%d rev=%d", activeRule.SpeedLimitBps, activeRule.Revision)
	}

	runLimitTx := func(override float64) ([]int64, error) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		hooks := storage.NewTxCommitHooks()
		txCtx := storage.WithTxCommitHooks(storage.WithTx(ctx, tx), hooks)
		if _, err := tx.ExecContext(txCtx, `UPDATE user_packages SET speed_override_mbps = ? WHERE id = 101`, override); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		srvs, err := svc.ReconcileUserPackageLimitsTx(txCtx, 101, 1)
		if err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		hooks.Run()
		return srvs, nil
	}

	// 1. Set speed_override_mbps = 20 -> speed_limit_bps = 2_500_000, rev = 2, snapshot saved.
	srvs, err := runLimitTx(20)
	if err != nil {
		t.Fatalf("runLimitTx(20): %v", err)
	}
	if len(srvs) != 1 || srvs[0] != 1 {
		t.Fatalf("expected server [1] reconciled, got %v", srvs)
	}
	got20, err := svc.Store().GetRule(ctx, activeRule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got20.SpeedLimitBps != 2_500_000 || got20.Revision != 2 {
		t.Fatalf("expected active rule 2500000 rev 2, got speed=%d rev=%d", got20.SpeedLimitBps, got20.Revision)
	}
	if rev2, err := svc.Store().GetRuleRevision(ctx, activeRule.ID, 2); err != nil || rev2 == nil {
		t.Fatalf("expected revision snapshot 2, got %+v err=%v", rev2, err)
	}
	gotDis, err := svc.Store().GetRule(ctx, disabledRule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotDis.Revision != 1 || gotDis.SpeedLimitBps != 12_500_000 {
		t.Fatalf("expected disabled rule untouched, got speed=%d rev=%d", gotDis.SpeedLimitBps, gotDis.Revision)
	}

	// 2. Repeating the same override must be a no-op (no unnecessary revision bump).
	srvsNoop, err := runLimitTx(20)
	if err != nil {
		t.Fatalf("runLimitTx(20 noop): %v", err)
	}
	if len(srvsNoop) != 0 {
		t.Fatalf("expected no dirty servers on noop override, got %v", srvsNoop)
	}
	gotNoop, _ := svc.Store().GetRule(ctx, activeRule.ID)
	if gotNoop.Revision != 2 {
		t.Fatalf("expected rev unchanged at 2, got %d", gotNoop.Revision)
	}

	// 3. Clear speed_override_mbps = -1 -> restores 100 Mbps (12_500_000), rev = 3.
	if _, err := runLimitTx(-1); err != nil {
		t.Fatalf("runLimitTx(-1): %v", err)
	}
	gotClear, _ := svc.Store().GetRule(ctx, activeRule.ID)
	if gotClear.SpeedLimitBps != 12_500_000 || gotClear.Revision != 3 {
		t.Fatalf("expected restored 12500000 rev 3, got speed=%d rev=%d", gotClear.SpeedLimitBps, gotClear.Revision)
	}

	// 4. Unlimited speed_override_mbps = 0 -> speed_limit_bps = 0, rev = 4.
	if _, err := runLimitTx(0); err != nil {
		t.Fatalf("runLimitTx(0): %v", err)
	}
	gotZero, _ := svc.Store().GetRule(ctx, activeRule.ID)
	if gotZero.SpeedLimitBps != 0 || gotZero.Revision != 4 {
		t.Fatalf("expected unlimited 0 rev 4, got speed=%d rev=%d", gotZero.SpeedLimitBps, gotZero.Revision)
	}

	// Wait briefly for async flush calls to finish before verifying dirty servers clear.
	if err := svc.FlushDirtyServers(ctx); err != nil {
		t.Fatalf("FlushDirtyServers: %v", err)
	}
	dirty, err := svc.Store().ListDirtyServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 0 {
		t.Fatalf("expected dirty_forward_servers empty after flush, got %v", dirty)
	}
	var matchedRule *AgentForwardRule
	for _, c := range disp.snapshotCalls() {
		if c.ServerID == 1 && c.MsgType == MsgForwardSync {
			if p, ok := c.Payload.(AgentForwardSyncPayload); ok {
				for i := range p.Rules {
					if p.Rules[i].ID == activeRule.ID {
						cp := p.Rules[i]
						matchedRule = &cp
					}
				}
			}
		}
	}
	if matchedRule == nil || matchedRule.SpeedLimitBps != 0 || matchedRule.Revision != 4 {
		t.Fatalf("expected final forward.sync for %s with speed=0 rev=4, got %+v", activeRule.ID, matchedRule)
	}
}
