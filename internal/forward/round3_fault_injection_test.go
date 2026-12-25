package forward

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

type notFoundBillingStub struct {
	missingPkgID int64
	errToReturn  error
	base         BillingDeductor
}

func (s *notFoundBillingStub) GetForwardMultiplier(ctx context.Context, userPackageID int64) (float64, error) {
	if userPackageID == s.missingPkgID {
		return 1.0, s.errToReturn
	}
	return s.base.GetForwardMultiplier(ctx, userPackageID)
}

func (s *notFoundBillingStub) ShouldBillLandingHop(ctx context.Context, userPackageID int64) (bool, error) {
	if userPackageID == s.missingPkgID {
		return false, s.errToReturn
	}
	if lp, ok := s.base.(LandingHopBillingPolicy); ok {
		return lp.ShouldBillLandingHop(ctx, userPackageID)
	}
	return false, nil
}

func (s *notFoundBillingStub) DeductForwardTraffic(ctx context.Context, req ForwardBillingDeduction) (ForwardBillingResult, error) {
	if req.UserPackageID == s.missingPkgID {
		return ForwardBillingResult{}, s.errToReturn
	}
	return s.base.DeductForwardTraffic(ctx, req)
}

func waitUntil(t *testing.T, timeout time.Duration, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(msg)
}

// TestT06_RuleMigrationLateDeltaBillsOldPackage verifies immutable forward_rule_revisions (C3-04 / T-06).
func TestT06_RuleMigrationLateDeltaBillsOldPackage(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	_, err := db.ExecContext(ctx, `
		ALTER TABLE packages ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE packages ADD COLUMN allowed_forward_chains_json TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE packages ADD COLUMN bill_landing_nodes INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE user_packages ADD COLUMN credentials_synced INTEGER NOT NULL DEFAULT 1;
		INSERT INTO packages (id, name, enabled, allow_self_forward, max_forward_rules, forward_multiplier, traffic_limit_bytes, speed_limit_mbps)
		VALUES (3, 'PkgA-2x', 1, 1, 5, 2.0, 100000, 100),
		       (4, 'PkgB-2x', 1, 1, 5, 2.0, 100000, 100);
		INSERT INTO user_packages (id, username, package_id, label, status, traffic_limit_bytes, speed_override_mbps, expires_at)
		VALUES (201, 'alice', 3, 'Alice-A', 'active', 100000, -1, '2099-01-01 00:00:00'),
		       (202, 'alice', 4, 'Alice-B', 'active', 100000, -1, '2099-01-01 00:00:00');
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
		Name: "T06-Chain", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 35001, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Verify compiled rule starts at revision 1 and SaveChainArtifacts bumps it to revision 2.
	compiledRules, err := svc.Store().ListRules(ctx, chain.ID, "", 1)
	if err != nil || len(compiledRules) != 1 || compiledRules[0].Revision != 1 {
		t.Fatalf("expected compiled rule revision=1, got %+v err=%v", compiledRules, err)
	}
	if _, _, err := svc.UpdateChain(ctx, chain.ID, ChainUpsertRequest{
		Name: "T06-Chain-Updated", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 35001, Protocol: ProtoTCP},
	}); err != nil {
		t.Fatal(err)
	}
	compiledAfter, err := svc.Store().ListRules(ctx, chain.ID, "", 1)
	if err != nil || len(compiledAfter) != 1 || compiledAfter[0].Revision != 2 {
		t.Fatalf("expected compiled rule bumped to revision=2 on SaveChainArtifacts, got %+v err=%v", compiledAfter, err)
	}

	// Create user rule on Package A (201) -> revision 1.
	rule, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: 201, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rule.Revision != 1 {
		t.Fatalf("expected new user rule revision=1, got %d", rule.Revision)
	}
	p1, err := svc.BuildServerForwardPayload(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var foundRev1 bool
	for _, r := range p1.Rules {
		if r.ID == rule.ID && r.Revision == 1 {
			foundRev1 = true
		}
	}
	if !foundRev1 {
		t.Fatalf("expected BuildServerForwardPayload to emit revision=1 for %s, got %+v", rule.ID, p1.Rules)
	}

	// Migrate rule to Package B (202) -> revision 2.
	updated, err := svc.UpdateUserRule(ctx, "alice", rule.ID, UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: 202, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != 2 {
		t.Fatalf("expected migrated rule revision=2, got %d", updated.Revision)
	}
	p2, err := svc.BuildServerForwardPayload(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var foundRev2 bool
	for _, r := range p2.Rules {
		if r.ID == rule.ID && r.Revision == 2 {
			foundRev2 = true
		}
	}
	if !foundRev2 {
		t.Fatalf("expected BuildServerForwardPayload to emit revision=2 for %s, got %+v", rule.ID, p2.Rules)
	}

	// Late delta generated during Package A era (revision 1) — even if client sends forged UserPackageID=202,
	// authoritative forward_rule_revisions(rule.ID, 1) must charge Package A (201) 2000 bytes and B (202) 0 bytes.
	if _, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{
			RuleID:        rule.ID,
			Revision:      1,
			ChainID:       chain.ID,
			HopIndex:      0,
			UserPackageID: 202,
			UpBytes:       400,
			DownBytes:     600,
		},
	}); err != nil {
		t.Fatal(err)
	}

	var billedA, billedB int64
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 201`).Scan(&billedA)
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 202`).Scan(&billedB)
	if billedA != 2000 || billedB != 0 {
		t.Fatalf("T-06: expected billedA=2000 billedB=0, got billedA=%d billedB=%d", billedA, billedB)
	}

	// Subsequent delta at revision 2 charges Package B (202) 600 bytes and leaves Package A (201) at 2000.
	if _, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{
			RuleID:        rule.ID,
			Revision:      2,
			ChainID:       chain.ID,
			HopIndex:      0,
			UserPackageID: 201, // forged old package id ignored in favor of revision 2 snapshot
			UpBytes:       100,
			DownBytes:     200,
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 201`).Scan(&billedA)
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 202`).Scan(&billedB)
	if billedA != 2000 || billedB != 600 {
		t.Fatalf("T-06: after rev=2 expected billedA=2000 billedB=600, got billedA=%d billedB=%d", billedA, billedB)
	}
}

// TestEnsureSchema_UpgradesLegacyRulesAndBackfillsRevisions verifies idempotent migration of legacy forward_rules.
func TestEnsureSchema_UpgradesLegacyRulesAndBackfillsRevisions(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy_fwd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.ExecContext(ctx, `
		CREATE TABLE packages (
			id INTEGER PRIMARY KEY,
			forward_multiplier REAL NOT NULL DEFAULT 1.0,
			bill_landing_nodes INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE user_packages (
			id INTEGER PRIMARY KEY,
			package_id INTEGER NOT NULL
		);
		CREATE TABLE forward_rules (
			id TEXT PRIMARY KEY,
			chain_id TEXT,
			hop_index INTEGER NOT NULL DEFAULT 0,
			server_id INTEGER NOT NULL,
			owner_username TEXT NOT NULL DEFAULT '',
			user_package_id INTEGER NOT NULL DEFAULT 0,
			listen_addr TEXT NOT NULL DEFAULT '0.0.0.0',
			listen_port INTEGER NOT NULL,
			port_end INTEGER NOT NULL DEFAULT 0,
			target_host TEXT NOT NULL,
			targets_json TEXT NOT NULL DEFAULT '[]',
			target_port INTEGER NOT NULL,
			target_port_end INTEGER NOT NULL DEFAULT 0,
			protocol TEXT NOT NULL DEFAULT 'both',
			speed_limit_bps INTEGER NOT NULL DEFAULT 0,
			max_conns INTEGER NOT NULL DEFAULT 0,
			proxy_protocol TEXT NOT NULL DEFAULT '',
			accept_proxy_protocol INTEGER NOT NULL DEFAULT 0,
			real_ip_mode TEXT NOT NULL DEFAULT 'none',
			uoa_enabled INTEGER NOT NULL DEFAULT 0,
			sticky_ip INTEGER NOT NULL DEFAULT 0,
			sticky_ttl_sec INTEGER NOT NULL DEFAULT 300,
			tunnel_id TEXT NOT NULL DEFAULT '',
			traffic_up INTEGER NOT NULL DEFAULT 0,
			traffic_down INTEGER NOT NULL DEFAULT 0,
			billed_bytes INTEGER NOT NULL DEFAULT 0,
			active_conns INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			status_reason TEXT NOT NULL DEFAULT '',
			remark TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		);
		INSERT INTO packages (id, forward_multiplier, bill_landing_nodes) VALUES (7, 3.5, 1);
		INSERT INTO user_packages (id, package_id) VALUES (70, 7);
		INSERT INTO forward_rules (id, chain_id, hop_index, server_id, owner_username, user_package_id, listen_port, target_host, target_port)
		VALUES ('legacy-1', 'c-1', 1, 2, 'alice', 70, 30001, '93.184.216.34', 443);
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatalf("first EnsureSchema: %v", err)
	}
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
	rev, err := NewStore(db).GetRuleRevision(ctx, "legacy-1", 1)
	if err != nil {
		t.Fatalf("GetRuleRevision backfill: %v", err)
	}
	if rev.UserPackageID != 70 || rev.PackageID != 7 || rev.TrafficMultiplier != 3.5 || !rev.BillLandingNodes || rev.ServerID != 2 || rev.HopIndex != 1 {
		t.Fatalf("unexpected backfilled revision: %+v", rev)
	}
}

// TestT07_DeletedPackageDisablesInTxAndLateStatsNo500 verifies C3-05 / T-07 and dirty server persistence.
func TestT07_DeletedPackageDisablesInTxAndLateStatsNo500(t *testing.T) {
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
	led := &mockLedger{}
	baseBilling := NewSQLBillingDeductor(NewStore(db))
	stubBilling := &notFoundBillingStub{
		missingPkgID: 102,
		errToReturn:  errors.New("billing: resource not found"),
		base:         baseBilling,
	}
	svc, err := NewService(Deps{DB: db, Dispatcher: disp, Ledger: led, Billing: stubBilling, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}

	chain, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "T07-Chain", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 35002, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	bobRule, err := svc.CreateUserRule(ctx, "bob", UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: 102, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	aliceRule, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 8443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Delete bob's package in the SAME transaction as HandleUserPackageDeletedTx.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	hooks := storage.NewTxCommitHooks()
	txCtx := storage.WithTxCommitHooks(storage.WithTx(ctx, tx), hooks)
	srvs, cnt, err := svc.HandleUserPackageDeletedTx(txCtx, 102)
	if err != nil || cnt != 1 || len(srvs) != 1 || srvs[0] != 1 {
		_ = tx.Rollback()
		t.Fatalf("HandleUserPackageDeletedTx: srvs=%v cnt=%d err=%v", srvs, cnt, err)
	}
	if _, err := tx.ExecContext(txCtx, `DELETE FROM user_packages WHERE id = 102`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	// Verify inside tx before commit: dirty_forward_servers contains server 1.
	dirtyInTx, err := svc.Store().ListDirtyServers(txCtx)
	if err != nil || len(dirtyInTx) != 1 || dirtyInTx[0] != 1 {
		_ = tx.Rollback()
		t.Fatalf("expected dirty_forward_servers=[1] inside tx, got %v err=%v", dirtyInTx, err)
	}
	// Simulate agent temporarily offline during commit flush -> dirty marker MUST persist!
	disp.onReqFn = func(_ context.Context, _ int64, msgType string, _ any) (json.RawMessage, error) {
		if msgType == MsgForwardSync {
			return nil, errors.New("agent offline")
		}
		return nil, nil
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	beforeCalls := len(disp.snapshotCalls())
	hooks.Run()
	waitUntil(t, 2*time.Second, func() bool {
		return len(disp.snapshotCalls()) > beforeCalls
	}, "expected async FlushDirtyServers attempt after commit")
	dirtyAfterFail, err := svc.Store().ListDirtyServers(ctx)
	if err != nil || len(dirtyAfterFail) != 1 || dirtyAfterFail[0] != 1 {
		t.Fatalf("expected server 1 to remain dirty after SyncServer failure, got %v err=%v", dirtyAfterFail, err)
	}
	// Agent comes back online -> FlushDirtyServers clears dirty marker!
	disp.onReqFn = func(_ context.Context, _ int64, msgType string, _ any) (json.RawMessage, error) {
		if msgType == MsgForwardSync {
			return json.RawMessage(`{"ok":true}`), nil
		}
		return nil, nil
	}
	if err := svc.FlushDirtyServers(ctx); err != nil {
		t.Fatalf("FlushDirtyServers recovery: %v", err)
	}
	dirtyAfterOK, err := svc.Store().ListDirtyServers(ctx)
	if err != nil || len(dirtyAfterOK) != 0 {
		t.Fatalf("expected dirty_forward_servers empty after successful flush, got %v err=%v", dirtyAfterOK, err)
	}

	bobAfterTx, err := svc.Store().GetRule(ctx, bobRule.ID)
	if err != nil || bobAfterTx.Enabled || bobAfterTx.StatusReason != "package_deleted" {
		t.Fatalf("expected bob rule disabled with package_deleted in same tx, got %+v err=%v", bobAfterTx, err)
	}

	// 2. Late delta for deleted package 102 (revision 1) mixed with normal user 101 must succeed without HTTP 500!
	rep, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{RuleID: bobRule.ID, Revision: 1, ChainID: chain.ID, HopIndex: 0, UserPackageID: 102, UpBytes: 500, DownBytes: 500},
		{RuleID: aliceRule.ID, Revision: 1, ChainID: chain.ID, HopIndex: 0, UserPackageID: 101, UpBytes: 200, DownBytes: 200},
	})
	if err != nil {
		t.Fatalf("T-07: late delta for deleted package aborted whole batch: %v", err)
	}
	if rep.Processed != 2 {
		t.Fatalf("T-07: expected Processed=2, got %d", rep.Processed)
	}
	var aliceBilled int64
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 101`).Scan(&aliceBilled)
	if aliceBilled != 1000 {
		t.Fatalf("T-07: expected alice billed=1000, got %d", aliceBilled)
	}
	if len(led.entries) != 2 || led.entries[0].BilledBytes != 2500 {
		t.Fatalf("T-07: expected late delta recorded in ledger with historical mult (2500), got %+v", led.entries)
	}

	// 3. Non-not-found billing errors (e.g. disk I/O error) MUST NOT be swallowed.
	ioBilling := &notFoundBillingStub{
		missingPkgID: 101,
		errToReturn:  errors.New("sqlite disk I/O error"),
		base:         baseBilling,
	}
	svcIO, err := NewService(Deps{DB: db, Dispatcher: disp, Ledger: led, Billing: ioBilling, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svcIO.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{RuleID: aliceRule.ID, ChainID: chain.ID, HopIndex: 0, UserPackageID: 101, UpBytes: 10, DownBytes: 10},
	}); err == nil {
		t.Fatalf("expected non-not-found billing I/O error propagated, got nil")
	}

	// 4. HandleUserPackageStateTx disables rules for suspended status in tx.
	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	hooks2 := storage.NewTxCommitHooks()
	txCtx2 := storage.WithTxCommitHooks(storage.WithTx(ctx, tx2), hooks2)
	_, cnt2, err := svc.HandleUserPackageStateTx(txCtx2, 101, 1, "suspended")
	if err != nil || cnt2 != 1 {
		_ = tx2.Rollback()
		t.Fatalf("HandleUserPackageStateTx suspended: cnt=%d err=%v", cnt2, err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	hooks2.Run()
	waitUntil(t, 2*time.Second, func() bool {
		ds, derr := svc.Store().ListDirtyServers(ctx)
		return derr == nil && len(ds) == 0
	}, "expected dirty servers cleared after HandleUserPackageStateTx commit flush")
}

// TestR307_DisabledPackageTemplateAndChainSelfForwardExcludedFromPayload verifies R3-07 unified predicate & reconcile.
func TestR307_DisabledPackageTemplateAndChainSelfForwardExcludedFromPayload(t *testing.T) {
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
	chainA, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "R307-ChainA", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 35010, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	chainB, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "R307-ChainB", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 35011, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	rule, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Disable package template (packages.enabled = 0) directly.
	if _, err := db.ExecContext(ctx, `UPDATE packages SET enabled = 0 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	payload, err := svc.BuildServerForwardPayload(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range payload.Rules {
		if r.ID == rule.ID {
			t.Fatalf("R3-07: disabled package template rule %s still included in BuildServerForwardPayload", rule.ID)
		}
	}
	quota, err := svc.GetUserQuota(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range quota.Packages {
		if p.PackageID == 1 && p.AllowSelfForward {
			t.Fatalf("R3-07: disabled package template still reports AllowSelfForward=true in GetUserQuota")
		}
	}
	if _, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 8443, Protocol: ProtoTCP,
	}); err == nil {
		t.Fatalf("R3-07: expected CreateUserRule rejected when packages.enabled=0")
	}

	// ReconcilePackageByID disables existing rule and flushes server 1.
	beforeSync := len(disp.snapshotCalls())
	disabled, err := svc.ReconcilePackageByID(ctx, 1)
	if err != nil || disabled != 1 {
		t.Fatalf("R3-07: expected ReconcilePackageByID disabled=1 err=nil, got disabled=%d err=%v", disabled, err)
	}
	if len(disp.snapshotCalls()) <= beforeSync {
		t.Fatalf("R3-07: expected SyncServer dispatched by ReconcilePackageByID")
	}
	rAfter, _ := svc.Store().GetRule(ctx, rule.ID)
	if rAfter.Enabled || rAfter.StatusReason != "package_policy_revoked" {
		t.Fatalf("R3-07: expected rule disabled with package_policy_revoked, got %+v", rAfter)
	}

	// 2. Re-enable package template, create fresh rule on chainA, then disable chainA allow_user_self_forward.
	if _, err := db.ExecContext(ctx, `UPDATE packages SET enabled = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	rule2, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	beforeChainDis := len(disp.snapshotCalls())
	if _, _, err := svc.UpdateChain(ctx, chainA.ID, ChainUpsertRequest{
		Name: "R307-ChainA", Mode: ModeClassic, AllowUserSelfForward: false, AutoSync: false,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 35010, Protocol: ProtoTCP},
	}); err != nil {
		t.Fatal(err)
	}
	if len(disp.snapshotCalls()) <= beforeChainDis {
		t.Fatalf("R3-07: expected UpdateChain revoking allow_user_self_forward to sync affected server")
	}
	payload2, err := svc.BuildServerForwardPayload(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range payload2.Rules {
		if r.ID == rule2.ID {
			t.Fatalf("R3-07: rule %s on chain with allow_user_self_forward=0 still included in BuildServerForwardPayload", rule2.ID)
		}
	}
	r2After, _ := svc.Store().GetRule(ctx, rule2.ID)
	if r2After.StatusReason != "chain_self_forward_disabled" {
		t.Fatalf("R3-07: expected status_reason=chain_self_forward_disabled, got %q", r2After.StatusReason)
	}

	// 3. Re-enable chainA self-forward, narrow allowed_forward_chains_json to [chainB] -> excluded immediately!
	if _, _, err := svc.UpdateChain(ctx, chainA.ID, ChainUpsertRequest{
		Name: "R307-ChainA", Mode: ModeClassic, AllowUserSelfForward: true, AutoSync: false,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 35010, Protocol: ProtoTCP},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE packages SET allowed_forward_chains_json = ? WHERE id = 1`, `["`+chainB.ID+`"]`); err != nil {
		t.Fatal(err)
	}
	payload3, err := svc.BuildServerForwardPayload(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range payload3.Rules {
		if r.ID == rule2.ID {
			t.Fatalf("R3-07: rule %s outside allowed_forward_chains_json still included in BuildServerForwardPayload", rule2.ID)
		}
	}
}
