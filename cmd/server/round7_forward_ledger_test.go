package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/ledger"
)

func TestRound7REQ04SpeedOverrideReconcilesForwardRules(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r7-fwd-speed", agenthub.RoleFull)

	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	type syncedRuleSnapshot struct {
		ID  string
		Bps int64
		Rev int64
	}
	var (
		mu      sync.Mutex
		synced  []syncedRuleSnapshot
	)
	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		for {
			select {
			case <-doneCh:
				return
			case <-agent.closed:
				return
			case env := <-agent.received:
				if env.Type != forward.MsgForwardSync {
					continue
				}
				var p forward.AgentForwardSyncPayload
				if err := json.Unmarshal(env.Payload, &p); err == nil {
					mu.Lock()
					for _, r := range p.Rules {
						synced = append(synced, syncedRuleSnapshot{ID: r.ID, Bps: r.SpeedLimitBps, Rev: r.Revision})
					}
					mu.Unlock()
				}
				raw, _ := json.Marshal(forward.AgentForwardStatusPayload{OK: true})
				_ = agent.writeJSON(agenthub.Envelope{
					ID:        "r7-reply-" + env.ID,
					Type:      agenthub.MsgForwardSyncResult,
					Timestamp: time.Now().UTC().Unix(),
					ServerID:  srv.ID,
					ReplyTo:   env.ID,
					Payload:   raw,
				})
			}
		}
	}()

	chain, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "R7SpeedChain", Mode: forward.ModeClassic, AllowUserSelfForward: true,
		Classic: &forward.ClassicForwardSpec{
			EntryServerID: srv.ID,
			TargetType:    forward.NodeExternalTarget,
			TargetHost:    "93.184.216.34",
			TargetPort:    443,
			ListenPort:    34101,
			Protocol:      forward.ProtoTCP,
		},
	})
	if err != nil {
		t.Fatalf("CreateChain: %v", err)
	}

	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name:              "R7-100M",
		BillingDirection:  billing.BillingDirectionBoth,
		TrafficLimitBytes: 1_000_000,
		SpeedLimitMbps:    100,
		AllowSelfForward:  true,
		MaxForwardRules:   5,
		ForwardMultiplier: 1.0,
		Enabled:           true,
	})
	if err != nil {
		t.Fatalf("CreatePackage: %v", err)
	}

	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username:  "alice",
		PackageID: pkg.ID,
		Label:     "r7-speed",
	})
	if err != nil {
		t.Fatalf("BindUserPackage: %v", err)
	}

	rule, err := p2.ForwardSvc.CreateUserRule(ctx, "alice", forward.UserRuleUpsertRequest{
		ChainID:       chain.ID,
		UserPackageID: up.ID,
		TargetHost:    "93.184.216.34",
		TargetPort:    443,
		Protocol:      forward.ProtoTCP,
	})
	if err != nil {
		t.Fatalf("CreateUserRule: %v", err)
	}
	if rule.SpeedLimitBps != 12_500_000 || rule.Revision != 1 {
		t.Fatalf("initial rule mismatch: got speed=%d rev=%d, want 12500000 rev=1", rule.SpeedLimitBps, rule.Revision)
	}

	// 1. Update SpeedOverrideMbps = 20 -> speed_limit_bps = 2_500_000, revision = 2, snapshot persisted, entry server flushed.
	override20 := 20.0
	if _, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{
		SpeedOverrideMbps: &override20,
	}); err != nil {
		t.Fatalf("UpdateUserPackage(20Mbps): %v", err)
	}

	gotAfter20, err := p2.ForwardSvc.Store().GetRule(ctx, rule.ID)
	if err != nil {
		t.Fatalf("GetRule after 20Mbps: %v", err)
	}
	if gotAfter20.SpeedLimitBps != 2_500_000 || gotAfter20.Revision != 2 {
		t.Fatalf("REQ-04 BUG: after SpeedOverrideMbps=20 expected speed=2500000 rev=2, got speed=%d rev=%d", gotAfter20.SpeedLimitBps, gotAfter20.Revision)
	}
	rev2, err := p2.ForwardSvc.Store().GetRuleRevision(ctx, rule.ID, 2)
	if err != nil || rev2 == nil {
		t.Fatalf("REQ-04 BUG: expected forward_rule_revisions snapshot for rev=2, got rev=%+v err=%v", rev2, err)
	}

	waitForCondition(t, 3*time.Second, "forward.sync flushed 2500000 bps", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range synced {
			if s.ID == rule.ID && s.Bps == 2_500_000 && s.Rev == 2 {
				return true
			}
		}
		return false
	})

	// 2. Clear SpeedOverrideMbps = -1 -> restores package default 100 Mbps (12_500_000), revision = 3, entry server flushed.
	clearOverride := -1.0
	if _, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{
		SpeedOverrideMbps: &clearOverride,
	}); err != nil {
		t.Fatalf("UpdateUserPackage(-1): %v", err)
	}

	gotAfterClear, err := p2.ForwardSvc.Store().GetRule(ctx, rule.ID)
	if err != nil {
		t.Fatalf("GetRule after clear: %v", err)
	}
	if gotAfterClear.SpeedLimitBps != 12_500_000 || gotAfterClear.Revision != 3 {
		t.Fatalf("REQ-04 BUG: after SpeedOverrideMbps=-1 expected speed=12500000 rev=3, got speed=%d rev=%d", gotAfterClear.SpeedLimitBps, gotAfterClear.Revision)
	}
	var revCount int
	if err := repo.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM forward_rule_revisions WHERE rule_id = ?`, rule.ID).Scan(&revCount); err != nil {
		t.Fatal(err)
	}
	if revCount != 3 {
		t.Fatalf("expected 3 revision snapshots in forward_rule_revisions, got %d", revCount)
	}

	waitForCondition(t, 3*time.Second, "forward.sync flushed 12500000 bps rev 3", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range synced {
			if s.ID == rule.ID && s.Bps == 12_500_000 && s.Rev == 3 {
				return true
			}
		}
		return false
	})
}

func TestRound7REQ03LedgerByteConservationE2E(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	srv1, _, _ := createWave1Server(t, ts, adminTok, "r7-hop-0", agenthub.RoleFull)
	srv2, _, _ := createWave1Server(t, ts, adminTok, "r7-hop-1", agenthub.RoleFull)

	now := time.Now().UTC()
	if err := rt.LedgerSvc.IngestStatsReport(ctx, ledger.StatsReport{
		ServerID:    srv1.ID,
		WindowStart: now.Add(-10 * time.Second),
		WindowEnd:   now,
		UserDeltas: []ledger.UserDelta{
			{
				Username: "alice", UserPackageID: 101,
				UpBytes: 1000, DownBytes: 2000, BilledBytes: 3000, BilledKnown: true,
				OnlineIPs: nil,
				Hops:      []ledger.HopEntry{{HopIndex: 0, HopServerID: srv1.ID}},
			},
			{
				Username: "alice", UserPackageID: 101,
				UpBytes: 1000, DownBytes: 2000, BilledBytes: 0, BilledKnown: true,
				OnlineIPs: nil,
				Hops:      []ledger.HopEntry{{HopIndex: 1, HopServerID: srv2.ID}},
			},
			{
				Username: "bob", UserPackageID: 202,
				UpBytes: 1000, DownBytes: 2000, BilledBytes: 3000, BilledKnown: true,
				OnlineIPs: []string{"1.1.1.1", "8.8.8.8", "9.9.9.9"},
				Hops:      []ledger.HopEntry{{HopIndex: 0, HopServerID: srv1.ID}},
			},
		},
	}); err != nil {
		t.Fatalf("IngestStatsReport: %v", err)
	}

	hopPage, err := rt.LedgerSvc.QueryLedger(ctx, ledger.Filter{Dimension: ledger.DimHopChain})
	if err != nil {
		t.Fatalf("QueryLedger hop_chain: %v", err)
	}
	if hopPage.Total != 3 {
		t.Fatalf("expected 3 hop_chain rows, got %d (%+v)", hopPage.Total, hopPage.Rows)
	}
	for _, r := range hopPage.Rows {
		if r.Username == "bob" && (r.UplinkBytes != 1000 || r.DownlinkBytes != 2000 || r.BilledBytes != 3000) {
			t.Fatalf("REQ-03 BUG: multi-IP hop inflated bob's bytes: %+v", r)
		}
		if r.Username == "alice" && r.HopIndex == 0 && (r.UplinkBytes != 1000 || r.DownlinkBytes != 2000 || r.BilledBytes != 3000) {
			t.Fatalf("REQ-03 BUG: empty-IP hop 0 mismatch: %+v", r)
		}
		if r.Username == "alice" && r.HopIndex == 1 && (r.UplinkBytes != 1000 || r.DownlinkBytes != 2000 || r.BilledBytes != 0) {
			t.Fatalf("REQ-03 BUG: empty-IP hop 1 mismatch: %+v", r)
		}
	}

	ipPage, err := rt.LedgerSvc.QueryLedger(ctx, ledger.Filter{Dimension: ledger.DimIP})
	if err != nil {
		t.Fatalf("QueryLedger ip: %v", err)
	}
	if ipPage.Total != 3 || len(ipPage.Rows) != 3 {
		t.Fatalf("expected exactly 3 DimIP rows (no empty IP), got total=%d rows=%+v", ipPage.Total, ipPage.Rows)
	}
	var sumUp, sumDown int64
	for _, r := range ipPage.Rows {
		if r.ClientIP == "" {
			t.Fatalf("REQ-03 BUG: empty client_ip leaked into DimIP: %+v", r)
		}
		sumUp += r.UplinkBytes
		sumDown += r.DownlinkBytes
	}
	if sumUp != 1000 || sumDown != 2000 {
		t.Fatalf("REQ-03 BUG: DimIP byte sum inflated: up=%d down=%d", sumUp, sumDown)
	}
}
