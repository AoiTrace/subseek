package forward

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/AoiTrace/subseek/internal/agenthub"
)

func TestRound15_C403_UnknownPositiveRevisionQuarantined(t *testing.T) {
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

	led := &mockLedger{}
	svc, err := NewService(Deps{DB: db, Ledger: led, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	chain, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "R15-C403-Chain", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 39001, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	rule, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: 201, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateUserRule(ctx, "alice", rule.ID, UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: 202, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Unknown positive revision 999 (2000 B raw) must be quarantined: neither Package A nor Package B billed, no error.
	if _, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{
			RuleID:        rule.ID,
			Revision:      999,
			ChainID:       chain.ID,
			HopIndex:      0,
			UserPackageID: 202,
			UpBytes:       800,
			DownBytes:     1200,
		},
	}); err != nil {
		t.Fatalf("expected no error quarantining unknown revision 999, got %v", err)
	}

	var billedA, billedB int64
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 201`).Scan(&billedA)
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 202`).Scan(&billedB)
	if billedA != 0 || billedB != 0 {
		t.Fatalf("C4-03 BUG: unknown revision 999 misbilled package! billedA=%d billedB=%d (want 0, 0)", billedA, billedB)
	}
	gotRule, err := svc.Store().GetRule(ctx, rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRule.TrafficUp != 800 || gotRule.TrafficDown != 1200 || gotRule.BilledBytes != 0 {
		t.Fatalf("C4-03: expected raw bytes accumulated (800/1200) and billed_bytes=0, got up=%d down=%d billed=%d",
			gotRule.TrafficUp, gotRule.TrafficDown, gotRule.BilledBytes)
	}
	if len(led.entries) != 1 || led.entries[0].UserPackageID != 0 || led.entries[0].BilledBytes != 0 || !led.entries[0].BilledKnown {
		t.Fatalf("C4-03: expected quarantined ledger entry (UserPackageID=0, BilledBytes=0, BilledKnown=true), got %+v", led.entries)
	}

	// 2. Real historical revision 1 (1000 B * 2.0 = 2000 B) still bills Package A only.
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
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 201`).Scan(&billedA)
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 202`).Scan(&billedB)
	if billedA != 2000 || billedB != 0 {
		t.Fatalf("C4-03: expected rev=1 to bill A=2000 B=0, got billedA=%d billedB=%d", billedA, billedB)
	}

	// 3. Legacy revision 0 still uses current rule attribution (Package B).
	if _, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{
			RuleID:    rule.ID,
			Revision:  0,
			ChainID:   chain.ID,
			HopIndex:  0,
			UpBytes:   100,
			DownBytes: 200,
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 201`).Scan(&billedA)
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 202`).Scan(&billedB)
	if billedA != 2000 || billedB != 600 {
		t.Fatalf("C4-03: expected legacy rev=0 to bill B=600 (A=2000), got billedA=%d billedB=%d", billedA, billedB)
	}
}

func TestRound15_C403_ResolveRuleBillingSnapshotPropagatesDBError(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	store := NewStore(db)

	// 1. Closed/rolled-back tx error MUST propagate directly from resolveRuleBillingSnapshotTx and recordRuleRevisionTx.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.resolveRuleBillingSnapshotTx(ctx, tx, 101, false); err == nil {
		t.Fatalf("C4-03 BUG: expected resolveRuleBillingSnapshotTx to propagate DB/tx error, got nil")
	}
	err = store.recordRuleRevisionTx(ctx, tx, RuleRecord{
		ID: "r-closed-tx", Revision: 1, OwnerUsername: "alice", UserPackageID: 101,
		ServerID: 1, ListenPort: 39010, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	}, formatSQLiteTime(store.now()))
	if err == nil {
		t.Fatalf("C4-03 BUG: expected recordRuleRevisionTx to propagate DB/tx error, got nil")
	}

	// 2. Real SQL failure during snapshot lookup in CreateRule MUST roll back and write no fake revision row.
	if _, err := db.ExecContext(ctx, `ALTER TABLE user_packages RENAME COLUMN package_id TO broken_pkg_id`); err != nil {
		t.Fatal(err)
	}
	err = store.CreateRule(ctx, RuleRecord{
		ID: "r-sql-err", ServerID: 1, OwnerUsername: "alice", UserPackageID: 101,
		ListenPort: 39011, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	})
	if err == nil {
		t.Fatalf("C4-03 BUG: expected CreateRule to fail and roll back on snapshot query error, got nil")
	}
	var revCnt, ruleCnt int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM forward_rule_revisions WHERE rule_id = 'r-sql-err'`).Scan(&revCnt)
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM forward_rules WHERE id = 'r-sql-err'`).Scan(&ruleCnt)
	if revCnt != 0 || ruleCnt != 0 {
		t.Fatalf("C4-03 BUG: expected rollback with 0 rows, got rules=%d revisions=%d", ruleCnt, revCnt)
	}

	// Restore column name for missing-package checks.
	if _, err := db.ExecContext(ctx, `ALTER TABLE user_packages RENAME COLUMN broken_pkg_id TO package_id`); err != nil {
		t.Fatal(err)
	}

	// 3. Enabled rule referencing nonexistent user_package_id MUST fail with ErrNotFound (no fake snapshot).
	err = store.CreateRule(ctx, RuleRecord{
		ID: "r-missing-pkg-en", ServerID: 1, OwnerUsername: "alice", UserPackageID: 99999,
		ListenPort: 39012, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("C4-03 BUG: expected ErrNotFound for enabled rule with missing user_package, got %v", err)
	}
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM forward_rule_revisions WHERE rule_id = 'r-missing-pkg-en'`).Scan(&revCnt)
	if revCnt != 0 {
		t.Fatalf("C4-03 BUG: expected 0 revision rows for rejected enabled rule, got %d", revCnt)
	}

	// 4. Disabled rule referencing deleted/missing user_package_id is allowed to record package_id=0 snapshot.
	if err := store.CreateRule(ctx, RuleRecord{
		ID: "r-missing-pkg-dis", ServerID: 1, OwnerUsername: "alice", UserPackageID: 99999,
		ListenPort: 39013, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: false,
	}); err != nil {
		t.Fatalf("expected disabled rule with missing user_package allowed, got %v", err)
	}
	disRev, err := store.GetRuleRevision(ctx, "r-missing-pkg-dis", 1)
	if err != nil || disRev.PackageID != 0 {
		t.Fatalf("expected package_id=0 snapshot for disabled rule, got %+v err=%v", disRev, err)
	}
}

func TestRound15_C405_StaleForwardAckDoesNotClearNewerTaskAndKeepsTunnelDirty(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	enc := newTestEncryptor()
	disp := &mockDispatcher{}
	svc, err := NewService(Deps{DB: db, Encryptor: enc, Dispatcher: disp, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "R15-C405-StaleAck", Mode: ModeClassic, AutoSync: false,
		Classic: &ClassicForwardSpec{
			EntryServerID: 1, TargetType: NodeLiteLanding, TargetServerID: 3,
			ListenPort: 39100, TargetPort: 1080, Protocol: ProtoTCP, UseReverseTunnel: true,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Round 1 hydration on server 3 -> capture fwdVer1 & tunVer1.
	if err := svc.HydrateServerOutbox(ctx, 3, false); err != nil {
		t.Fatalf("HydrateServerOutbox v1: %v", err)
	}
	var fwdVer1, tunVer1 int64
	for _, c := range disp.snapshotCalls() {
		if c.ServerID != 3 {
			continue
		}
		switch c.MsgType {
		case MsgForwardSync:
			fwdVer1 = c.Payload.(AgentForwardSyncPayload).Version
		case MsgTunnelSync:
			tunVer1 = c.Payload.(AgentTunnelSyncPayload).Version
		}
	}
	if fwdVer1 <= 0 || tunVer1 <= 0 {
		t.Fatalf("expected positive fwdVer1 and tunVer1, got fwd=%d tun=%d", fwdVer1, tunVer1)
	}

	// Concurrent new forward mutation on server 3 bumps forward_dirty_seq.
	if err := svc.Store().CreateRule(ctx, RuleRecord{
		ID: "r15-s3-newer", ServerID: 3, ListenPort: 39101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Round 2 hydration -> capture fwdVer2.
	disp.mu.Lock()
	disp.calls = nil
	disp.mu.Unlock()
	if err := svc.HydrateServerOutbox(ctx, 3, false); err != nil {
		t.Fatalf("HydrateServerOutbox v2: %v", err)
	}
	var fwdVer2 int64
	for _, c := range disp.snapshotCalls() {
		if c.ServerID == 3 && c.MsgType == MsgForwardSync {
			fwdVer2 = c.Payload.(AgentForwardSyncPayload).Version
		}
	}
	if fwdVer2 <= fwdVer1 {
		t.Fatalf("expected fwdVer2 (%d) > fwdVer1 (%d)", fwdVer2, fwdVer1)
	}

	// Late ACK for v1 MUST NOT clear server 3's newer v2 dirty task (verify forward_dirty_seq directly)!
	svc.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: fwdVer1, ActiveEngine: "relay"})
	var fSeq, tSeq, needTun int
	if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = 3`).Scan(&fSeq, &tSeq, &needTun); err != nil {
		t.Fatalf("C4-05 BUG: stale ACK for v1 removed server 3 dirty row: %v", err)
	}
	if fSeq <= 0 {
		t.Fatalf("C4-05 BUG: stale ACK for v1 cleared forward_dirty_seq (fSeq=%d tSeq=%d needTun=%d)", fSeq, tSeq, needTun)
	}

	// Unversioned forward.status (Version: 0) must never clear dirty state or forward_dirty_seq either.
	svc.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: 0, ActiveEngine: "relay"})
	if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = 3`).Scan(&fSeq, &tSeq, &needTun); err != nil {
		t.Fatalf("C4-05 BUG: unversioned forward.status removed server 3 dirty row: %v", err)
	}
	if fSeq <= 0 {
		t.Fatalf("C4-05 BUG: unversioned forward.status cleared forward_dirty_seq (fSeq=%d tSeq=%d needTun=%d)", fSeq, tSeq, needTun)
	}

	// ACK for v2 clears forward_dirty_seq ONLY; tunnel dirty task MUST remain!
	svc.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: fwdVer2, ActiveEngine: "relay"})
	if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = 3`).Scan(&fSeq, &tSeq, &needTun); err != nil {
		t.Fatalf("C4-05 BUG: v2 forward ACK cleared server 3 even though tunnel sync is unACKed: %v", err)
	}
	if fSeq != 0 || (tSeq == 0 && needTun == 0) {
		t.Fatalf("C4-05 BUG: expected fSeq==0 and tunnel dirty remaining after v2 forward ACK, got fSeq=%d tSeq=%d needTun=%d", fSeq, tSeq, needTun)
	}

	// Matching tunnel.sync_result clears tunnel capability and removes the dirty row completely.
	svc.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tunVer1})
	dirtyFinal, err := svc.Store().ListDirtyServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sid := range dirtyFinal {
		if sid == 3 {
			t.Fatalf("C4-05 BUG: expected server 3 dirty row removed after both fwd & tun ACKs, dirty=%v", dirtyFinal)
		}
	}
}

func TestRound15_C405_DeleteLastTunnelAcrossRestartEmitsEmptyTunnelSync(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	enc := newTestEncryptor()

	svc1, err := NewService(Deps{DB: db, Encryptor: enc, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	chain, _, err := svc1.CreateChain(ctx, ChainUpsertRequest{
		Name: "R15-C405-DeleteLastTunnel", Mode: ModeClassic, AutoSync: false,
		Classic: &ClassicForwardSpec{
			EntryServerID: 1, TargetType: NodeLiteLanding, TargetServerID: 3,
			ListenPort: 39200, TargetPort: 1080, Protocol: ProtoTCP, UseReverseTunnel: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Physically delete the chain (and its sole forward_tunnels row) before any sync ACK.
	if err := svc1.DeleteChain(ctx, chain.ID); err != nil {
		t.Fatal(err)
	}
	var tunnelRows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM forward_tunnels`).Scan(&tunnelRows); err != nil {
		t.Fatal(err)
	}
	if tunnelRows != 0 {
		t.Fatalf("expected 0 rows in forward_tunnels after DeleteChain, got %d", tunnelRows)
	}
	_ = svc1.Close()

	// Simulate Master restart: fresh Service instance with empty in-memory state.
	disp2 := &mockDispatcher{}
	svc2, err := NewService(Deps{DB: db, Encryptor: enc, Dispatcher: disp2, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc2.Close() }()

	if err := svc2.HydrateServerOutbox(ctx, 3, false); err != nil {
		t.Fatalf("HydrateServerOutbox(3, false): %v", err)
	}
	var fwdCalls, tunCalls int
	var fwdVer, tunVer int64
	var gotEmptyTunnel bool
	for _, c := range disp2.snapshotCalls() {
		if c.ServerID != 3 {
			continue
		}
		switch c.MsgType {
		case MsgForwardSync:
			fwdCalls++
			fwdVer = c.Payload.(AgentForwardSyncPayload).Version
		case MsgTunnelSync:
			tunCalls++
			p := c.Payload.(AgentTunnelSyncPayload)
			tunVer = p.Version
			if len(p.Servers) == 0 && len(p.Clients) == 0 {
				gotEmptyTunnel = true
			}
		}
	}
	if fwdCalls != 1 || tunCalls != 1 || !gotEmptyTunnel || tunVer <= 0 {
		t.Fatalf("C4-05 BUG: after restart post-DeleteChain expected fwd=1 and empty tun=1, got fwd=%d tun=%d empty=%v tunVer=%d",
			fwdCalls, tunCalls, gotEmptyTunnel, tunVer)
	}

	// forward ACK alone must NOT clear server 3's empty tunnel teardown intent.
	svc2.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: fwdVer, ActiveEngine: "relay"})
	var cnt int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = 3`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("C4-05 BUG: forward ACK cleared server 3 before empty tunnel.sync ACK (cnt=%d err=%v)", cnt, err)
	}
	// tunnel.sync_result ACK clears it completely.
	svc2.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tunVer})
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = 3`).Scan(&cnt); err != nil || cnt != 0 {
		t.Fatalf("C4-05 BUG: server 3 still dirty after matching tunnel.sync_result (cnt=%d err=%v)", cnt, err)
	}

	// Server 1 also must emit empty tunnel.sync on FlushDirtyServers after restart.
	disp2.mu.Lock()
	disp2.calls = nil
	disp2.onReqFn = func(_ context.Context, _ int64, msgType string, payload any) (json.RawMessage, error) {
		if msgType == MsgForwardSync {
			p := payload.(AgentForwardSyncPayload)
			raw, _ := json.Marshal(AgentForwardStatusPayload{OK: true, Version: p.Version, ActiveEngine: "relay"})
			return raw, nil
		}
		return nil, nil
	}
	disp2.mu.Unlock()
	if err := svc2.FlushDirtyServers(ctx); err != nil {
		t.Fatalf("FlushDirtyServers: %v", err)
	}
	var s1EmptyTun bool
	var s1TunVer int64
	for _, c := range disp2.snapshotCalls() {
		if c.ServerID == 1 && c.MsgType == MsgTunnelSync {
			p := c.Payload.(AgentTunnelSyncPayload)
			s1TunVer = p.Version
			if len(p.Servers) == 0 && len(p.Clients) == 0 {
				s1EmptyTun = true
			}
		}
	}
	if !s1EmptyTun || s1TunVer <= 0 {
		t.Fatalf("C4-05 BUG: FlushDirtyServers did not emit empty tunnel.sync for entry server 1 after restart")
	}
	svc2.HandleTunnelSyncResult(ctx, 1, AgentTunnelSyncResult{OK: true, Version: s1TunVer})
	if dirty, _ := svc2.Store().ListDirtyServers(ctx); len(dirty) != 0 {
		t.Fatalf("expected all dirty servers cleared after server 1 tunnel ACK, got %v", dirty)
	}

	// Verify terminal role-forbidden error clears dirty row without infinite retries.
	if err := svc2.Store().MarkServersDirty(ctx, []int64{3}, "role-test"); err != nil {
		t.Fatal(err)
	}
	disp2.mu.Lock()
	disp2.onReqFn = func(_ context.Context, serverID int64, _ string, _ any) (json.RawMessage, error) {
		if serverID == 3 {
			return nil, agenthub.ErrRoleForbidden
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	disp2.mu.Unlock()
	_ = svc2.FlushDirtyServers(ctx)
	if dirty, _ := svc2.Store().ListDirtyServers(ctx); len(dirty) != 0 {
		t.Fatalf("expected terminal role-forbidden dirty row cleared, got %v", dirty)
	}
}

func TestRound15_R405_ActiveQuotaPredicateAndReenableBypassGuard(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	_, err := db.ExecContext(ctx, `
		ALTER TABLE packages ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE packages ADD COLUMN allowed_forward_chains_json TEXT NOT NULL DEFAULT '[]';
		ALTER TABLE packages ADD COLUMN bill_landing_nodes INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE user_packages ADD COLUMN credentials_synced INTEGER NOT NULL DEFAULT 1;
		UPDATE packages SET max_forward_rules = 1 WHERE id = 1;
	`)
	if err != nil {
		t.Fatal(err)
	}

	svc, err := NewService(Deps{DB: db, Dispatcher: &mockDispatcher{}, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	chainA, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "R405-ChainA", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 39301, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	chainB, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "R405-ChainB", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 39302, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Alice creates 1 rule on chainA (1/1).
	rOld, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Disable package template and reconcile -> rOld disabled.
	if _, err := db.ExecContext(ctx, `UPDATE packages SET enabled = 0 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if disabled, err := svc.ReconcilePackageByID(ctx, 1); err != nil || disabled != 1 {
		t.Fatalf("expected 1 rule disabled on package disable, got disabled=%d err=%v", disabled, err)
	}

	// 3. Re-enable package template with max_forward_rules = 1 -> quota used MUST be 0, creating on chainB MUST succeed!
	if _, err := db.ExecContext(ctx, `UPDATE packages SET enabled = 1, max_forward_rules = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	q, err := svc.GetUserQuota(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	var used int = -1
	for _, p := range q.Packages {
		if p.UserPackageID == 101 {
			used = p.UsedForwardRules
		}
	}
	if used != 0 {
		t.Fatalf("R4-05 BUG: expected UsedForwardRules=0 after old rule disabled, got %d", used)
	}
	rNew, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainB.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 8443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatalf("R4-05 BUG: expected CreateUserRule on chainB to succeed (1/1), got %v", err)
	}

	// 4. Bypass guard A: re-enabling disabled rOld (migrating to valid chainB or staying on chainA) MUST fail ErrQuotaExceeded!
	enabledTrue := true
	if _, err := svc.UpdateUserRule(ctx, "alice", rOld.ID, UserRuleUpsertRequest{
		ChainID: chainB.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: &enabledTrue,
	}); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("R4-05 BYPASS: expected ErrQuotaExceeded re-enabling rOld while at 1/1, got %v", err)
	}

	// 5. Normal edit of active rule rNew at 1/1 MUST still succeed.
	if _, err := svc.UpdateUserRule(ctx, "alice", rNew.ID, UserRuleUpsertRequest{
		ChainID: chainB.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 9443, Protocol: ProtoTCP, Enabled: &enabledTrue,
	}); err != nil {
		t.Fatalf("expected editing active rule rNew at 1/1 to succeed, got %v", err)
	}

	// 6. Bypass guard B: revoke chainB self-forward so rNew (still enabled=1) becomes inactive (used=0),
	// create rThird on chainA (1/1), then try migrating rNew onto chainA -> MUST fail ErrQuotaExceeded!
	if _, _, err := svc.UpdateChain(ctx, chainB.ID, ChainUpsertRequest{
		Name: "R405-ChainB", Mode: ModeClassic, AllowUserSelfForward: false, AutoSync: false,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 39302, Protocol: ProtoTCP},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 10443, Protocol: ProtoTCP,
	}); err != nil {
		t.Fatalf("expected CreateUserRule rThird on chainA after chainB revoked, got %v", err)
	}
	if _, err := svc.UpdateUserRule(ctx, "alice", rNew.ID, UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 9443, Protocol: ProtoTCP, Enabled: &enabledTrue,
	}); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("R4-05 BYPASS: expected ErrQuotaExceeded migrating inactive-chain rNew to chainA while at 1/1, got %v", err)
	}
}
