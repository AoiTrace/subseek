package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
)

func TestRound15Forward_C403_UnknownRevisionQuarantinedEndToEnd(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r15-c403-srv", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)

	pkgA, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R15-C403-A", BillingDirection: billing.BillingDirectionBoth,
		TrafficLimitBytes: 100000, SpeedLimitMbps: 100, AllowSelfForward: true,
		MaxForwardRules: 5, ForwardMultiplier: 2.0, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pkgB, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R15-C403-B", BillingDirection: billing.BillingDirectionBoth,
		TrafficLimitBytes: 100000, SpeedLimitMbps: 100, AllowSelfForward: true,
		MaxForwardRules: 5, ForwardMultiplier: 2.0, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	upA, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkgA.ID, Label: "A"})
	if err != nil {
		t.Fatal(err)
	}
	upB, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkgB.ID, Label: "B"})
	if err != nil {
		t.Fatal(err)
	}

	chain, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "R15-C403-Chain", Mode: forward.ModeClassic, AllowUserSelfForward: true,
		Classic: &forward.ClassicForwardSpec{
			EntryServerID: srv.ID, TargetType: forward.NodeExternalTarget,
			TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 39501, Protocol: forward.ProtoTCP,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rule, err := p2.ForwardSvc.CreateUserRule(ctx, "alice", forward.UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: upA.ID, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p2.ForwardSvc.UpdateUserRule(ctx, "alice", rule.ID, forward.UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: upB.ID, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP,
	}); err != nil {
		t.Fatal(err)
	}

	postStats := func(id string, rev int64, reportedUpkgID, upBts, downBts int64) {
		t.Helper()
		now := time.Now().UTC().Unix()
		repRaw, _ := json.Marshal(agenthub.StatsReportPayload{
			WindowStart: now - 10,
			WindowEnd:   now,
			ForwardDeltas: []agenthub.ForwardTrafficDelta{
				{RuleID: rule.ID, Revision: rev, ChainID: chain.ID, HopIndex: 0, UserPackageID: reportedUpkgID, UpBytes: upBts, DownBytes: downBts},
			},
		})
		st, raw := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", tok, sec, []agenthub.Envelope{
			{ID: id, Type: agenthub.MsgStatsReport, Timestamp: now, ServerID: srv.ID, Payload: repRaw},
		})
		if st != http.StatusOK {
			t.Fatalf("stats.report %s status=%d body=%s", id, st, string(raw))
		}
	}

	// Unknown positive revision 999 must return HTTP 200 and bill neither A nor B.
	postStats("r15-c403-unknown", 999, upB.ID, 800, 1200)
	gotA, _ := rt.BillingStore.GetUserPackage(ctx, upA.ID)
	gotB, _ := rt.BillingStore.GetUserPackage(ctx, upB.ID)
	if gotA.TrafficBilled != 0 || gotB.TrafficBilled != 0 {
		t.Fatalf("C4-03 E2E BUG: unknown revision 999 misbilled! A=%d B=%d", gotA.TrafficBilled, gotB.TrafficBilled)
	}
	gotRule, err := p2.ForwardSvc.Store().GetRule(ctx, rule.ID)
	if err != nil || gotRule.TrafficUp != 800 || gotRule.TrafficDown != 1200 || gotRule.BilledBytes != 0 {
		t.Fatalf("C4-03 E2E: expected raw bytes 800/1200 billed=0, got %+v err=%v", gotRule, err)
	}

	// Valid historical revision 1 must still bill A=2000 and B=0.
	postStats("r15-c403-rev1", 1, upB.ID, 400, 600)
	gotA, _ = rt.BillingStore.GetUserPackage(ctx, upA.ID)
	gotB, _ = rt.BillingStore.GetUserPackage(ctx, upB.ID)
	if gotA.TrafficBilled != 2000 || gotB.TrafficBilled != 0 {
		t.Fatalf("C4-03 E2E: expected rev=1 to bill A=2000 B=0, got A=%d B=%d", gotA.TrafficBilled, gotB.TrafficBilled)
	}
}

func TestRound15Forward_C405_DualOutboxAndDeleteTunnelAcrossRestart(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	entrySrv, _, _ := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r15-c405-entry", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)
	liteSrv, liteTok, liteSec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r15-c405-lite", agenthub.RoleLiteLanding, agenthub.CommHTTP, agenthub.XrayDisabled)

	chain, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "R15-C405-Chain", Mode: forward.ModeClassic, AutoSync: false,
		Classic: &forward.ClassicForwardSpec{
			EntryServerID: entrySrv.ID, TargetType: forward.NodeLiteLanding, TargetServerID: liteSrv.ID,
			ListenPort: 39600, TargetPort: 1080, Protocol: forward.ProtoTCP, UseReverseTunnel: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Poll round 1 -> capture fwdVer1 and tunVer1.
	cmds1 := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands", liteTok, liteSec)
	var fwdVer1, tunVer1 int64
	for _, env := range cmds1 {
		switch env.Type {
		case agenthub.MsgForwardSync:
			var p forward.AgentForwardSyncPayload
			_ = json.Unmarshal(env.Payload, &p)
			fwdVer1 = p.Version
		case agenthub.MsgTunnelSync:
			var p forward.AgentTunnelSyncPayload
			_ = json.Unmarshal(env.Payload, &p)
			tunVer1 = p.Version
		}
	}
	if fwdVer1 <= 0 || tunVer1 <= 0 {
		t.Fatalf("expected positive fwdVer1 and tunVer1, got fwd=%d tun=%d", fwdVer1, tunVer1)
	}

	// Add newer forward rule on liteSrv -> poll round 2 -> capture fwdVer2.
	if err := p2.ForwardSvc.Store().CreateRule(ctx, forward.RuleRecord{
		ID: "r15-lite-newer", ServerID: liteSrv.ID, ListenPort: 39601, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	cmds2 := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands", liteTok, liteSec)
	var fwdVer2 int64
	for _, env := range cmds2 {
		if env.Type == agenthub.MsgForwardSync {
			var p forward.AgentForwardSyncPayload
			_ = json.Unmarshal(env.Payload, &p)
			fwdVer2 = p.Version
		}
	}
	if fwdVer2 <= fwdVer1 {
		t.Fatalf("expected fwdVer2 (%d) > fwdVer1 (%d)", fwdVer2, fwdVer1)
	}

	reportFwdAck := func(id string, ver int64) {
		t.Helper()
		raw, _ := json.Marshal(agenthub.ForwardStatusPayload{OK: true, Version: ver, ActiveEngine: "relay"})
		st, body := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", liteTok, liteSec, []agenthub.Envelope{
			{ID: id, Type: agenthub.MsgForwardSyncResult, Timestamp: time.Now().UTC().Unix(), ServerID: liteSrv.ID, Payload: raw},
		})
		if st != http.StatusOK {
			t.Fatalf("forward ack %s status=%d body=%s", id, st, string(body))
		}
	}
	reportTunAck := func(id string, ver int64) {
		t.Helper()
		raw, _ := json.Marshal(forward.AgentTunnelSyncResult{OK: true, Version: ver})
		st, body := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", liteTok, liteSec, []agenthub.Envelope{
			{ID: id, Type: agenthub.MsgTunnelSyncResult, Timestamp: time.Now().UTC().Unix(), ServerID: liteSrv.ID, Payload: raw},
		})
		if st != http.StatusOK {
			t.Fatalf("tunnel ack %s status=%d body=%s", id, st, string(body))
		}
	}

	// Stale v1 ACK must NOT clear forward_dirty_seq (or tunnel dirty row) for v2.
	reportFwdAck("r15-ack-fwd-v1", fwdVer1)
	time.Sleep(100 * time.Millisecond)
	var staleFSeq, staleTSeq, staleNeedTun int
	if err := repo.DB().QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = ?`, liteSrv.ID).Scan(&staleFSeq, &staleTSeq, &staleNeedTun); err != nil {
		t.Fatalf("C4-05 E2E BUG: stale v1 forward ACK removed liteSrv dirty row: %v", err)
	}
	if staleFSeq <= 0 {
		t.Fatalf("C4-05 E2E BUG: stale v1 forward ACK cleared forward_dirty_seq (fSeq=%d tSeq=%d needTun=%d)", staleFSeq, staleTSeq, staleNeedTun)
	}

	// v2 forward ACK clears only forward_dirty_seq; tunnel dirty must stay until tunVer1 ACK.
	reportFwdAck("r15-ack-fwd-v2", fwdVer2)
	waitForCondition(t, 2*time.Second, "forward_dirty_seq cleared while tunnel remains", func() bool {
		var fSeq, tSeq, needTun int
		err := repo.DB().QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = ?`, liteSrv.ID).Scan(&fSeq, &tSeq, &needTun)
		return err == nil && fSeq == 0 && (tSeq > 0 || needTun == 1)
	})
	reportTunAck("r15-ack-tun-v1", tunVer1)
	waitForCondition(t, 2*time.Second, "dirty_forward_servers cleared after tunnel ACK", func() bool {
		return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, liteSrv.ID) == 0
	})

	// Delete chain (removing last tunnel row) without tunnel ACK -> simulate master restart via fresh forward.Service.
	if err := p2.ForwardSvc.DeleteChain(ctx, chain.ID); err != nil {
		t.Fatal(err)
	}
	var tunCnt int
	if err := repo.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM forward_tunnels`).Scan(&tunCnt); err != nil || tunCnt != 0 {
		t.Fatalf("expected 0 forward_tunnels rows after DeleteChain, got %d err=%v", tunCnt, err)
	}

	// Drain any queued commands from DeleteChain without ACKing tunnel.sync, then simulate restart.
	_ = pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands", liteTok, liteSec)
	enc := repoEncryptorAdapter{repo: repo}
	capDisp := &captureForwardDispatcher{}
	restartedSvc, err := forward.NewService(forward.Deps{
		DB:                  repo.DB(),
		Encryptor:           enc,
		Dispatcher:          capDisp,
		AllowPrivateTargets: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restartedSvc.Close() }()
	if err := restartedSvc.HydrateServerOutbox(ctx, liteSrv.ID, false); err != nil {
		t.Fatal(err)
	}
	var sawEmptyTun bool
	var delFwdVer, delTunVer int64
	for _, c := range capDisp.calls {
		if c.serverID != liteSrv.ID {
			continue
		}
		switch c.msgType {
		case forward.MsgForwardSync:
			if p, ok := c.payload.(forward.AgentForwardSyncPayload); ok {
				delFwdVer = p.Version
			}
		case forward.MsgTunnelSync:
			if p, ok := c.payload.(forward.AgentTunnelSyncPayload); ok && len(p.Servers) == 0 && len(p.Clients) == 0 {
				sawEmptyTun = true
				delTunVer = p.Version
			}
		}
	}
	if !sawEmptyTun || delFwdVer <= 0 || delTunVer <= 0 {
		t.Fatalf("C4-05 E2E BUG: restarted master did not emit fwd and empty tunnel.sync (fwdVer=%d tunVer=%d empty=%v)", delFwdVer, delTunVer, sawEmptyTun)
	}
	// tunnel ACK alone must clear only tunnel capability while forward_dirty_seq stays pending.
	restartedSvc.HandleTunnelSyncResult(ctx, liteSrv.ID, forward.AgentTunnelSyncResult{OK: true, Version: delTunVer})
	var fSeq, tSeq, needTun int
	if err := repo.DB().QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = ?`, liteSrv.ID).Scan(&fSeq, &tSeq, &needTun); err != nil {
		t.Fatalf("expected forward_dirty_seq still pending after tunnel-only ACK: %v", err)
	}
	if fSeq == 0 || tSeq != 0 || needTun != 0 {
		t.Fatalf("expected fSeq>0 tSeq=0 needTun=0 after tunnel-only ACK, got fSeq=%d tSeq=%d needTun=%d", fSeq, tSeq, needTun)
	}
	// Now forward ACK clears the remaining capability and removes the dirty row.
	restartedSvc.HandleForwardStatus(liteSrv.ID, forward.AgentForwardStatusPayload{OK: true, Version: delFwdVer, ActiveEngine: "relay"})
	if countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, liteSrv.ID) != 0 {
		t.Fatalf("expected liteSrv dirty row cleared after both empty tunnel.sync and forward.sync ACKs")
	}
}

type captureCall struct {
	serverID int64
	msgType  string
	payload  any
}

type captureForwardDispatcher struct {
	calls []captureCall
}

func (d *captureForwardDispatcher) DispatchCommand(_ context.Context, serverID int64, msgType string, payload any) (string, error) {
	d.calls = append(d.calls, captureCall{serverID: serverID, msgType: msgType, payload: payload})
	return "ok", nil
}

func (d *captureForwardDispatcher) RequestCommand(_ context.Context, serverID int64, msgType string, payload any, _ time.Duration) (json.RawMessage, error) {
	d.calls = append(d.calls, captureCall{serverID: serverID, msgType: msgType, payload: payload})
	return nil, nil
}

func TestRound15Forward_R405_QuotaReuseAndReenableBypassGuardEndToEnd(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	srv, _, _ := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r15-r405-srv", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)

	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R15-R405-Pkg", BillingDirection: billing.BillingDirectionBoth,
		TrafficLimitBytes: 100000, SpeedLimitMbps: 100, AllowSelfForward: true,
		MaxForwardRules: 1, ForwardMultiplier: 1.0, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, Label: "R405"})
	if err != nil {
		t.Fatal(err)
	}
	chainA, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "R15-R405-A", Mode: forward.ModeClassic, AllowUserSelfForward: true,
		Classic: &forward.ClassicForwardSpec{
			EntryServerID: srv.ID, TargetType: forward.NodeExternalTarget,
			TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 39701, Protocol: forward.ProtoTCP,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	chainB, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "R15-R405-B", Mode: forward.ModeClassic, AllowUserSelfForward: true,
		Classic: &forward.ClassicForwardSpec{
			EntryServerID: srv.ID, TargetType: forward.NodeExternalTarget,
			TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 39702, Protocol: forward.ProtoTCP,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	rOld, err := p2.ForwardSvc.CreateUserRule(ctx, "alice", forward.UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: up.ID, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Disable package via billing service (hook disables rOld) -> re-enable package with max_forward_rules=1.
	pkgDis := pkg
	pkgDis.Enabled = false
	if _, err := rt.BillingSvc.UpdatePackage(ctx, pkgDis); err != nil {
		t.Fatal(err)
	}
	pkgRe := pkg
	pkgRe.Enabled = true
	pkgRe.MaxForwardRules = 1
	if _, err := rt.BillingSvc.UpdatePackage(ctx, pkgRe); err != nil {
		t.Fatal(err)
	}

	q, err := p2.ForwardSvc.GetUserQuota(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	used := -1
	for _, p := range q.Packages {
		if p.UserPackageID == up.ID {
			used = p.UsedForwardRules
		}
	}
	if used != 0 {
		t.Fatalf("R4-05 E2E BUG: expected UsedForwardRules=0, got %d", used)
	}
	if _, err := p2.ForwardSvc.CreateUserRule(ctx, "alice", forward.UserRuleUpsertRequest{
		ChainID: chainB.ID, UserPackageID: up.ID, TargetHost: "93.184.216.34", TargetPort: 8443, Protocol: forward.ProtoTCP,
	}); err != nil {
		t.Fatalf("R4-05 E2E BUG: expected new rule creation on chainB allowed, got %v", err)
	}

	enabledTrue := true
	if _, err := p2.ForwardSvc.UpdateUserRule(ctx, "alice", rOld.ID, forward.UserRuleUpsertRequest{
		ChainID: chainB.ID, UserPackageID: up.ID, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP, Enabled: &enabledTrue,
	}); !errors.Is(err, forward.ErrQuotaExceeded) {
		t.Fatalf("R4-05 E2E BYPASS: expected ErrQuotaExceeded re-enabling rOld, got %v", err)
	}
}
