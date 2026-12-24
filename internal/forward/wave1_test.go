package forward

import (
	"context"
	"errors"
	"testing"
)

type stubForwardBillingSvc struct {
	mult        float64
	billLanding bool
	degraded    bool
	exhausted   bool
	expired     bool
	reason      string
	calls       []ForwardBillingDeduction
}

func (s *stubForwardBillingSvc) GetUserPackageForwardPolicy(context.Context, int64) (float64, bool, error) {
	return s.mult, s.billLanding, nil
}

func (s *stubForwardBillingSvc) DeductForwardUsage(_ context.Context, userPackageID, upBytes, downBytes, billedBytes int64) (bool, bool, bool, string, error) {
	s.calls = append(s.calls, ForwardBillingDeduction{
		UserPackageID: userPackageID,
		UpBytes:       upBytes,
		DownBytes:     downBytes,
		BilledBytes:   billedBytes,
	})
	return s.exhausted, s.expired, s.degraded, s.reason, nil
}

func TestWave1C11AllowedForwardChainsAndReconcile(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	// Add billing extension columns to test DB.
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

	chainA, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "ChainA", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 31001, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	chainB, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
		Name: "ChainB", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 31002, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Restrict package 1 to ONLY chainA.
	_, err = db.ExecContext(ctx, `UPDATE packages SET allowed_forward_chains_json = ? WHERE id = 1`, `["`+chainA.ID+`"]`)
	if err != nil {
		t.Fatal(err)
	}

	// 1. GetUserQuota filters AuthorizedChains to ONLY chainA.
	q, err := svc.GetUserQuota(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(q.AuthorizedChains) != 1 || q.AuthorizedChains[0].ID != chainA.ID {
		t.Fatalf("expected only chainA authorized, got %+v", q.AuthorizedChains)
	}
	if len(q.Packages[0].AllowedForwardChains) != 1 || q.Packages[0].AllowedForwardChains[0] != chainA.ID {
		t.Fatalf("expected AllowedForwardChains=[%s], got %+v", chainA.ID, q.Packages[0].AllowedForwardChains)
	}

	// 2. CreateUserRule on unauthorized chainB MUST return ErrForbidden.
	if _, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainB.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for chainB, got %v", err)
	}

	// 3. CreateUserRule on chainA succeeds.
	rule, err := svc.CreateUserRule(ctx, "alice", UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	})
	if err != nil {
		t.Fatalf("CreateUserRule chainA: %v", err)
	}

	// 4. UpdateUserRule attempting to switch to unauthorized chainB MUST return ErrForbidden.
	if _, err := svc.UpdateUserRule(ctx, "alice", rule.ID, UserRuleUpsertRequest{
		ChainID: chainB.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden switching to chainB, got %v", err)
	}

	// 5. ReconcilePackageAuthorization narrowing allowed chains to [chainB] disables rule on chainA and syncs!
	beforeCalls := len(disp.snapshotCalls())
	disabled, err := svc.ReconcilePackageAuthorization(ctx, 1, true, []string{chainB.ID})
	if err != nil || disabled != 1 {
		t.Fatalf("expected disabled=1 err=nil, got disabled=%d err=%v", disabled, err)
	}
	afterRule, _ := svc.Store().GetRule(ctx, rule.ID)
	if afterRule.Enabled {
		t.Fatalf("expected rule on chainA disabled after reconcile")
	}
	if len(disp.snapshotCalls()) <= beforeCalls {
		t.Fatalf("expected SyncServer dispatched after reconcile")
	}
}

func TestWave1R03ForwardLandingHopBillingPolicyAndC09Adapter(t *testing.T) {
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
	led := &mockLedger{}
	svc, err := NewService(Deps{DB: db, Dispatcher: disp, Ledger: led, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}

	// Seed entry hop (hop_index=0) and downstream landing hop (hop_index=1) rules for alice (pkg 1, mult 2.5, bill_landing_nodes=0).
	_ = svc.Store().CreateRule(ctx, RuleRecord{
		ID: "r-hop0", HopIndex: 0, ServerID: 1, OwnerUsername: "alice", UserPackageID: 101,
		ListenPort: 32001, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	})
	_ = svc.Store().CreateRule(ctx, RuleRecord{
		ID: "r-hop1", HopIndex: 1, ServerID: 2, OwnerUsername: "alice", UserPackageID: 101,
		ListenPort: 32002, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	})

	// bill_landing_nodes = 0: hop 0 bills (1000 * 2.5 = 2500), hop 1 skips deduction, BOTH hit rule counters & ledger!
	if _, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{RuleID: "r-hop0", HopIndex: 0, UserPackageID: 101, UpBytes: 400, DownBytes: 600},
		{RuleID: "r-hop1", HopIndex: 1, UserPackageID: 101, UpBytes: 400, DownBytes: 600},
	}); err != nil {
		t.Fatal(err)
	}
	var billed int64
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 101`).Scan(&billed)
	if billed != 2500 {
		t.Fatalf("expected only hop 0 deducted (2500), got %d", billed)
	}
	r1, _ := svc.Store().GetRule(ctx, "r-hop1")
	if r1.TrafficUp != 400 || r1.TrafficDown != 600 {
		t.Fatalf("expected hop 1 rule counters updated, got %+v", r1)
	}
	if len(led.entries) != 2 {
		t.Fatalf("expected both hops recorded in ledger, got %d", len(led.entries))
	}

	// bill_landing_nodes = 1: hop 1 ALSO deducts!
	_, _ = db.ExecContext(ctx, `UPDATE packages SET bill_landing_nodes = 1 WHERE id = 1`)
	if _, err := svc.IngestForwardDeltas(ctx, 2, []ForwardDelta{
		{RuleID: "r-hop1", HopIndex: 1, UserPackageID: 101, UpBytes: 400, DownBytes: 600},
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.QueryRowContext(ctx, `SELECT traffic_billed FROM user_packages WHERE id = 101`).Scan(&billed)
	if billed != 5000 {
		t.Fatalf("expected hop 1 billed when bill_landing_nodes=1 (5000), got %d", billed)
	}

	// Exhausting via standalone SQLBillingDeductor sets credentials_synced = 0.
	if _, err := svc.IngestForwardDeltas(ctx, 1, []ForwardDelta{
		{RuleID: "r-hop0", HopIndex: 0, UserPackageID: 101, UpBytes: 2000, DownBytes: 2000}, // +10000 -> exhausted
	}); err != nil {
		t.Fatal(err)
	}
	var status string
	var synced int
	_ = db.QueryRowContext(ctx, `SELECT status, credentials_synced FROM user_packages WHERE id = 101`).Scan(&status, &synced)
	if status != "exhausted" || synced != 0 {
		t.Fatalf("expected status=exhausted credentials_synced=0, got status=%s synced=%d", status, synced)
	}

	// C-09 adapter delegates cleanly to ForwardBillingService.
	stub := &stubForwardBillingSvc{mult: 1.5, billLanding: true, degraded: true, exhausted: false}
	adapter := NewBillingServiceAdapter(stub)
	m, err := adapter.GetForwardMultiplier(ctx, 101)
	if err != nil || m != 1.5 {
		t.Fatalf("expected adapter multiplier 1.5, got %v err=%v", m, err)
	}
	res, err := adapter.DeductForwardTraffic(ctx, ForwardBillingDeduction{UserPackageID: 101, UpBytes: 10, DownBytes: 10, BilledBytes: 30})
	if err != nil || res.Exhausted || len(stub.calls) != 1 {
		t.Fatalf("unexpected adapter result: %+v calls=%d err=%v", res, len(stub.calls), err)
	}
	if lp, ok := adapter.(LandingHopBillingPolicy); !ok {
		t.Fatalf("expected adapter to implement LandingHopBillingPolicy")
	} else if bill, err := lp.ShouldBillLandingHop(ctx, 101); err != nil || !bill {
		t.Fatalf("expected ShouldBillLandingHop=true, got %v err=%v", bill, err)
	}
}
