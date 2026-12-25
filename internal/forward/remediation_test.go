package forward

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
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
