package forward

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

func TestRound2CA1C04PolicyChangeAndDegradeAdvanceRevisionAndGuardLateDelta(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	_, err := db.ExecContext(ctx, `
		ALTER TABLE packages ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE packages ADD COLUMN allowed_forward_chains_json TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE packages ADD COLUMN bill_landing_nodes INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE user_packages ADD COLUMN credentials_synced INTEGER NOT NULL DEFAULT 1;
		INSERT INTO packages (id, name, enabled, allow_self_forward, max_forward_rules, forward_multiplier, traffic_limit_bytes, speed_limit_mbps, bill_landing_nodes)
		VALUES (3, 'Main-1x', 1, 1, 5, 1.0, 10000, 100, 0),
		       (4, 'Fallback-2x', 1, 1, 5, 2.0, 500, 20, 1);
		INSERT INTO user_packages (id, username, package_id, label, status, traffic_limit_bytes, speed_override_mbps, expires_at)
		VALUES (301, 'alice', 3, 'Alice-Main', 'active', 10000, -1, '2099-01-01 00:00:00');
	`)
	if err != nil {
		t.Fatal(err)
	}

	disp := &mockDispatcher{}
	led := &mockLedger{}
	svc, err := NewService(Deps{DB: db, Dispatcher: disp, Ledger: led, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}

	chain, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "C04-Chain", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 36001, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	rule, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: 301, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rule.Revision != 1 {
		t.Fatalf("want rev=1, got %d", rule.Revision)
	}

	// 1. Update package 3 multiplier 1.0 -> 3.0, bill_landing_nodes 0 -> 1, speed_limit_mbps 100 -> 40.
	if _, err := db.ExecContext(ctx, `UPDATE packages SET forward_multiplier = 3.0, bill_landing_nodes = 1, speed_limit_mbps = 40 WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReconcilePackageByID(ctx, 3); err != nil {
		t.Fatalf("ReconcilePackageByID: %v", err)
	}
	afterPolicy, err := svc.Store().GetRule(ctx, rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterPolicy.Revision != 2 || afterPolicy.SpeedLimitBps != int64(math.Round(40*125000)) {
		t.Fatalf("CA1-C04 BUG: expected rev=2 speed=5000000 after policy change, got rev=%d speed=%d", afterPolicy.Revision, afterPolicy.SpeedLimitBps)
	}
	rev2, err := svc.Store().GetRuleRevision(ctx, rule.ID, 2)
	if err != nil || rev2.TrafficMultiplier != 3.0 || !rev2.BillLandingNodes || rev2.PackageID != 3 {
		t.Fatalf("CA1-C04 BUG: unexpected rev2 snapshot %+v err=%v", rev2, err)
	}

	// 2. Simulate DegradeUserPackage switching user_package 301 from package 3 to fallback package 4 (limit 500, mult 2.0, speed 20).
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE user_packages SET package_id = 4, status = 'degraded', traffic_limit_bytes = 500, traffic_billed = 0 WHERE id = 301`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, _, err := svc.HandleUserPackageStateTx(storage.WithTx(ctx, tx), 301, 4, "degraded"); err != nil {
		_ = tx.Rollback()
		t.Fatalf("HandleUserPackageStateTx degraded: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	afterDegrade, err := svc.Store().GetRule(ctx, rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterDegrade.Revision != 3 || afterDegrade.SpeedLimitBps != int64(math.Round(20*125000)) {
		t.Fatalf("CA1-C04 BUG: expected rev=3 speed=2500000 after degrade, got rev=%d speed=%d", afterDegrade.Revision, afterDegrade.SpeedLimitBps)
	}
	rev3, err := svc.Store().GetRuleRevision(ctx, rule.ID, 3)
	if err != nil || rev3.PackageID != 4 || rev3.TrafficMultiplier != 2.0 || !rev3.BillLandingNodes {
		t.Fatalf("CA1-C04 BUG: unexpected rev3 snapshot after degrade: %+v err=%v", rev3, err)
	}

	// 3. Late report from main package era (revision=1, package_id=3, billed=600 > fallback limit 500) must NOT kill fallback package 2!
	if _, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{RuleID: rule.ID, Revision: 1, ChainID: chain.ID, HopIndex: 0, UpBytes: 300, DownBytes: 300},
	}); err != nil {
		t.Fatalf("IngestForwardDeltas late rev=1: %v", err)
	}
	var fbStatus string
	var fbBilled int64
	_ = db.QueryRowContext(ctx, `SELECT status, traffic_billed FROM user_packages WHERE id = 301`).Scan(&fbStatus, &fbBilled)
	if fbStatus != "degraded" || fbBilled != 0 {
		t.Fatalf("CA1-C04 BUG: late main-package delta corrupted fallback package! status=%q billed=%d", fbStatus, fbBilled)
	}
	// Rule counters and ledger MUST still record the late delta.
	if len(led.entries) != 1 || led.entries[0].BilledBytes != 600 {
		t.Fatalf("expected late delta recorded in ledger (600), got %+v", led.entries)
	}
}

func TestRound2CA1R02SaveChainArtifactsMonotonicRevisionAfterDeleteRecreate(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	if _, err := db.ExecContext(ctx, `INSERT INTO servers (id, name, host) VALUES (99, 'srv-99', '198.51.100.99')`); err != nil {
		t.Fatal(err)
	}
	led := &mockLedger{}
	svc, err := NewService(Deps{DB: db, Ledger: led, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}

	chain := ChainRecord{ID: "chain-r02", Name: "R02", Mode: ModeClassic, Enabled: true}
	hopRuleS2 := RuleRecord{
		ID: "hop-r02-0", ChainID: chain.ID, HopIndex: 0, ServerID: 2,
		ListenPort: 37001, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	}
	if err := svc.Store().SaveChainArtifacts(ctx, chain, []RuleRecord{hopRuleS2}, nil); err != nil {
		t.Fatal(err)
	}
	// Delete hop rule by saving empty rule list.
	if err := svc.Store().SaveChainArtifacts(ctx, chain, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Re-add SAME deterministic rule ID on Server 99!
	hopRuleS99 := hopRuleS2
	hopRuleS99.ServerID = 99
	if err := svc.Store().SaveChainArtifacts(ctx, chain, []RuleRecord{hopRuleS99}, nil); err != nil {
		t.Fatal(err)
	}
	gotRule, err := svc.Store().GetRule(ctx, hopRuleS2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRule.Revision != 2 {
		t.Fatalf("CA1-R02 BUG: recreated deterministic rule got revision=%d, want 2 (MAX historical + 1)", gotRule.Revision)
	}
	rev2, err := svc.Store().GetRuleRevision(ctx, hopRuleS2.ID, 2)
	if err != nil || rev2.ServerID != 99 {
		t.Fatalf("CA1-R02 BUG: rev2 snapshot server_id=%d err=%v, want 99", rev2.ServerID, err)
	}
	if _, err := svc.IngestForwardDeltas(ctx, 99, []ForwardDelta{
		{RuleID: hopRuleS2.ID, Revision: 2, ChainID: chain.ID, HopIndex: 0, UpBytes: 100, DownBytes: 200},
	}); err != nil {
		t.Fatal(err)
	}
	if len(led.entries) != 1 || led.entries[0].HopServerID != 99 {
		t.Fatalf("CA1-R02 BUG: expected ledger HopServerID=99, got %+v", led.entries)
	}
}

func TestRound2CA1R05AndM3DirtyOutboxAndConcurrentCAS(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	_, err := db.ExecContext(ctx, `
		ALTER TABLE packages ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1;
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

	// 1. Direct store CreateRule / UpdateRule (migrating 1 -> 2) / DeleteRule persist dirty_forward_servers.
	r := RuleRecord{
		ID: "dir-r1", ServerID: 1, ListenPort: 38001, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	}
	if err := svc.Store().CreateRule(ctx, r); err != nil {
		t.Fatal(err)
	}
	dirty, _ := svc.Store().ListDirtyServers(ctx)
	if len(dirty) != 1 || dirty[0] != 1 {
		t.Fatalf("CA1-R05 BUG: expected dirty=[1] after CreateRule, got %v", dirty)
	}
	_ = svc.Store().ClearDirtyServer(ctx, 1)

	r.ServerID = 2
	if err := svc.Store().UpdateRule(ctx, r); err != nil {
		t.Fatal(err)
	}
	dirty, _ = svc.Store().ListDirtyServers(ctx)
	if len(dirty) != 2 {
		t.Fatalf("CA1-R05 BUG: expected both old(1) and new(2) servers dirty after UpdateRule, got %v", dirty)
	}
	_ = svc.Store().ClearDirtyServer(ctx, 1)
	_ = svc.Store().ClearDirtyServer(ctx, 2)

	if err := svc.Store().DeleteRule(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	dirty, _ = svc.Store().ListDirtyServers(ctx)
	if len(dirty) != 1 || dirty[0] != 2 {
		t.Fatalf("CA1-R05 BUG: expected dirty=[2] after DeleteRule, got %v", dirty)
	}
	_ = svc.Store().ClearDirtyServer(ctx, 2)

	// 2. DeleteChain keeps dirty marker when agent push fails.
	chain, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "DelChainOutbox", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 38002, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	disp.onReqFn = func(_ context.Context, _ int64, msgType string, _ any) (json.RawMessage, error) {
		if msgType == MsgForwardSync {
			return nil, errors.New("offline")
		}
		return nil, nil
	}
	if err := svc.DeleteChain(ctx, chain.ID); err != nil {
		t.Fatal(err)
	}
	dirty, _ = svc.Store().ListDirtyServers(ctx)
	if len(dirty) != 1 || dirty[0] != 1 {
		t.Fatalf("CA1-R05 BUG: expected server 1 to remain dirty after DeleteChain sync failure, got %v", dirty)
	}

	// 3. M3 killer: concurrent rule update during slow FlushDirtyServers MUST NOT lose the newer dirty marker!
	syncEntered := make(chan struct{})
	releaseSync := make(chan struct{})
	var syncCount atomic.Int32
	disp.onReqFn = func(_ context.Context, serverID int64, msgType string, _ any) (json.RawMessage, error) {
		if msgType == MsgForwardSync && serverID == 1 {
			if syncCount.Add(1) == 1 {
				close(syncEntered)
				<-releaseSync
			}
			return json.RawMessage(`{"ok":true}`), nil
		}
		return nil, nil
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = svc.FlushDirtyServers(ctx)
	}()
	select {
	case <-syncEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("slow FlushDirtyServers never entered SyncForward")
	}
	// Ensure RFC3339Nano timestamp advances cleanly before concurrent CreateRule.
	time.Sleep(2 * time.Millisecond)
	if err := svc.Store().CreateRule(ctx, RuleRecord{
		ID: "m3-concurrent", ServerID: 1, ListenPort: 38003, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	}); err != nil {
		close(releaseSync)
		t.Fatal(err)
	}
	close(releaseSync)
	wg.Wait()

	dirtyAfterSlow, _ := svc.Store().ListDirtyServers(ctx)
	if len(dirtyAfterSlow) != 1 || dirtyAfterSlow[0] != 1 {
		t.Fatalf("M3 BUG: slow FlushDirtyServers cleared concurrent newer dirty marker! got %v", dirtyAfterSlow)
	}
	if err := svc.FlushDirtyServers(ctx); err != nil {
		t.Fatal(err)
	}
	if syncCount.Load() != 2 {
		t.Fatalf("M3 BUG: expected second FlushDirtyServers to re-push latest rule, syncCount=%d", syncCount.Load())
	}
	if dirtyFinal, _ := svc.Store().ListDirtyServers(ctx); len(dirtyFinal) != 0 {
		t.Fatalf("expected dirty cleared after second flush, got %v", dirtyFinal)
	}

	// 4. IngestForwardDeltas must NOT synchronously block stats commit on slow FlushDirtyServers!
	if _, err := db.ExecContext(ctx, `UPDATE user_packages SET traffic_billed = 99999 WHERE id = 101`); err != nil {
		t.Fatal(err)
	}
	blockCh := make(chan struct{})
	disp.onReqFn = func(_ context.Context, _ int64, msgType string, _ any) (json.RawMessage, error) {
		if msgType == MsgForwardSync {
			<-blockCh
			return json.RawMessage(`{"ok":true}`), nil
		}
		return nil, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
			{RuleID: "m3-concurrent", ChainID: "", HopIndex: 0, UserPackageID: 101, UpBytes: 10, DownBytes: 10},
		})
		done <- err
	}()
	select {
	case err := <-done:
		close(blockCh)
		if err != nil {
			t.Fatalf("IngestForwardDeltas: %v", err)
		}
	case <-time.After(300 * time.Millisecond):
		close(blockCh)
		t.Fatal("CA1-R05 BUG: IngestForwardDeltas synchronously blocked on slow FlushDirtyServers")
	}
}
