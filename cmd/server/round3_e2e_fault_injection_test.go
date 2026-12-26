package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/federation"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/handler"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	"gopkg.in/yaml.v3"
)

// TestRound3_E2E_T04_C306_TombstoneOpIDFullHashAndRenewal verifies end-to-end through full wiring:
//   - An undispatched pending revocation tombstone is NEVER cleared by an unrelated user's delta ACK;
//   - SyncServerFullConfigConfirmed rejects an empty ConfigHash ACK and never settles tombstones;
//   - Heartbeat with empty ConfigHash never settles pending tombstones and triggers a full sync;
//   - Full sync ACK with matching non-empty ConfigHash settles only tombstones with created_seq <= snapshot_seq;
//   - Renewing an exhausted package supersedes its stale revocation tombstone before reconnect replay;
//   - Async OnConfigSyncResult with NeedFullSync=true triggers a full sync.
func TestRound3_E2E_T04_C306_TombstoneOpIDFullHashAndRenewal(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r3-c306-srv", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r3-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27001, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R3-C306-Pkg", BillingDirection: billing.BillingDirectionBoth,
		TrafficLimitBytes: 1000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	upAlice, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID, Label: "c306-alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	upBob, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "bob", PackageID: pkg.ID, Label: "c306-bob",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Insert an undispatched pending revocation tombstone for an offline user credential.
	pendingEmail := "undispatched-u1@subseek.local"
	seq1, err := repo.DB().ExecContext(ctx, `
		INSERT INTO billing_sync_seq (id, seq) VALUES (1, 1)
		ON CONFLICT(id) DO UPDATE SET seq = seq + 1`)
	if err != nil {
		t.Fatal(err)
	}
	_ = seq1
	var curSeq int64
	if err := repo.DB().QueryRowContext(ctx, `SELECT seq FROM billing_sync_seq WHERE id = 1`).Scan(&curSeq); err != nil {
		t.Fatal(err)
	}
	nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	if _, err := repo.DB().ExecContext(ctx, `
		INSERT INTO credential_revocation_tasks
			(user_package_id, username, server_id, inbound_id, inbound_tag, protocol, credential_email, required_version, created_seq, dispatched_op_id, dispatched_version, status, retry_count, last_error, created_at, updated_at)
		VALUES (0, 'ghost', ?, ?, ?, 'vless', ?, 0, ?, '', 0, 'pending', 0, '', ?, ?)`,
		srv.ID, inb.ID, inb.Tag, pendingEmail, curSeq, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}

	// 2. Connect WS agent and acknowledge an unrelated delta sync for Bob.
	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	var (
		mu             sync.Mutex
		returnEmptyHsh bool
		fullStarted    = make(chan int64, 4)
		releaseFull    chan struct{}
		fullSyncCount  atomic.Int32
	)
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		mu.Lock()
		emptyHash := returnEmptyHsh
		rel := releaseFull
		mu.Unlock()
		if p.Mode == "full" {
			fullSyncCount.Add(1)
			select {
			case fullStarted <- p.Version:
			default:
			}
			if rel != nil {
				<-rel
			}
			h := p.ConfigHash
			if emptyHash {
				h = ""
			}
			return &agenthub.ConfigSyncResultPayload{
				OK:         true,
				OpID:       p.OpID,
				Version:    p.Version,
				ConfigHash: h,
			}
		}
		return &agenthub.ConfigSyncResultPayload{
			OK:      true,
			OpID:    p.OpID,
			Version: p.Version,
		}
	})
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	// Unrelated delta sync for Bob must NOT settle pendingEmail's undispatched pending tombstone.
	_, err = rt.BillingSvc.UpdateUserPackage(ctx, upBob.ID, billing.UpdateUserPackageRequest{
		Status: strPtr(billing.StatusDisabled),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Give async callback worker time to process Bob's delta sync_result.
	time.Sleep(150 * time.Millisecond)

	pendingAfterDelta, err := rt.BillingStore.ListPendingRevocations(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundUndispatched := false
	for _, tk := range pendingAfterDelta {
		if tk.CredentialEmail == pendingEmail && tk.Status == billing.RevocationPending {
			foundUndispatched = true
		}
	}
	if !foundUndispatched {
		t.Fatalf("T-04/C3-06 failed: unrelated delta ACK cleared undispatched pending tombstone %s (remaining=%+v)", pendingEmail, pendingAfterDelta)
	}

	// 3. Full sync ACK with empty ConfigHash MUST be rejected and MUST NOT settle pending tombstones.
	mu.Lock()
	returnEmptyHsh = true
	mu.Unlock()
	if _, _, ferr := rt.Compiler.SyncServerFullConfigConfirmed(ctx, srv.ID); !errors.Is(ferr, agenthub.ErrAgentSyncRejected) {
		t.Fatalf("C3-06 failed: expected ErrAgentSyncRejected on empty ConfigHash full ACK, got %v", ferr)
	}
	pendingAfterEmptyHash, err := rt.BillingStore.ListPendingRevocations(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	stillPending := false
	for _, tk := range pendingAfterEmptyHash {
		if tk.CredentialEmail == pendingEmail {
			stillPending = true
		}
	}
	if !stillPending {
		t.Fatalf("C3-06 failed: empty ConfigHash full ACK settled pending tombstone %s", pendingEmail)
	}

	// 4. Heartbeat with empty ConfigHash MUST NOT settle pending tombstones and must trigger full sync.
	//    Expire the 10s heartbeat debounce left by step 3 so the empty-ConfigHash branch itself runs.
	rt.Compiler.mu.Lock()
	rt.Compiler.lastSync[srv.ID] = time.Now().Add(-15 * time.Second)
	rt.Compiler.mu.Unlock()
	_, wantVer, wantHash, _, err := rt.Compiler.BuildFullServerXrayConfigWithSnapshot(ctx, srv.ID)
	if err != nil {
		t.Fatalf("BuildFullServerXrayConfigWithSnapshot: %v", err)
	}
	_ = wantHash
	beforeHBFull := fullSyncCount.Load()
	rt.Compiler.maybeAutoSyncOnHeartbeat(ctx, srv.ID, agenthub.HeartbeatPayload{
		XrayRunning:   true,
		XrayMode:      agenthub.XrayEmbedded,
		ConfigVersion: wantVer,
		ConfigHash:    "",
	})
	if fullSyncCount.Load() <= beforeHBFull {
		t.Fatalf("C3-06 failed: heartbeat with empty ConfigHash skipped full sync")
	}
	pendingAfterEmptyHB, err := rt.BillingStore.ListPendingRevocations(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	stillPending = false
	for _, tk := range pendingAfterEmptyHB {
		if tk.CredentialEmail == pendingEmail {
			stillPending = true
		}
	}
	if !stillPending {
		t.Fatalf("C3-06 failed: heartbeat with empty ConfigHash settled pending tombstone %s", pendingEmail)
	}

	// 5. Full sync ACK with matching non-empty ConfigHash settles created_seq <= snapshot_seq
	//    while leaving a tombstone created AFTER snapshot_seq was captured!
	lateEmail := "late-after-snapshot@subseek.local"
	rel := make(chan struct{})
	mu.Lock()
	returnEmptyHsh = false
	releaseFull = rel
	mu.Unlock()
	// Drain fullStarted channel.
	for len(fullStarted) > 0 {
		<-fullStarted
	}
	fullDone := make(chan error, 1)
	go func() {
		_, _, ferr := rt.Compiler.SyncServerFullConfigConfirmed(ctx, srv.ID)
		fullDone <- ferr
	}()
	select {
	case <-fullStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for full sync to start")
	}
	// Create a tombstone AFTER snapshot_seq was captured while full sync is in flight.
	if _, err := repo.DB().ExecContext(ctx, `
		INSERT INTO billing_sync_seq (id, seq) VALUES (1, 1)
		ON CONFLICT(id) DO UPDATE SET seq = seq + 1`); err != nil {
		t.Fatal(err)
	}
	var lateSeq int64
	if err := repo.DB().QueryRowContext(ctx, `SELECT seq FROM billing_sync_seq WHERE id = 1`).Scan(&lateSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB().ExecContext(ctx, `
		INSERT INTO credential_revocation_tasks
			(user_package_id, username, server_id, inbound_id, inbound_tag, protocol, credential_email, required_version, created_seq, dispatched_op_id, dispatched_version, status, retry_count, last_error, created_at, updated_at)
		VALUES (0, 'late', ?, ?, ?, 'vless', ?, 0, ?, '', 0, 'pending', 0, '', ?, ?)`,
		srv.ID, inb.ID, inb.Tag, lateEmail, lateSeq, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	close(rel)
	if ferr := <-fullDone; ferr != nil {
		t.Fatalf("matching full sync failed: %v", ferr)
	}
	mu.Lock()
	releaseFull = nil
	mu.Unlock()
	time.Sleep(150 * time.Millisecond)

	rem, err := rt.BillingStore.ListPendingRevocations(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundOld := false
	foundLate := false
	for _, tk := range rem {
		if tk.CredentialEmail == pendingEmail {
			foundOld = true
		}
		if tk.CredentialEmail == lateEmail {
			foundLate = true
		}
	}
	if foundOld {
		t.Fatalf("C3-06 failed: expected pre-snapshot tombstone %s to be settled by valid full ACK", pendingEmail)
	}
	if !foundLate {
		t.Fatalf("C3-06 failed: valid full ACK wrongly settled post-snapshot tombstone %s (lateSeq=%d)", lateEmail, lateSeq)
	}

	// 6. Renewal supersedes stale revocation tombstone so reconnect replay never removes renewed user.
	// Exhaust Alice offline first.
	if _, err := rt.BillingSvc.ApplyStatsReport(ctx, billing.StatsReport{
		ServerID: srv.ID, WindowStart: time.Now().Add(-5 * time.Second), WindowEnd: time.Now(),
		UserDeltas: []billing.UserTrafficDelta{{Email: upAlice.CredentialEmail, InboundTag: inb.Tag, UpBytes: 1500}},
	}); err != nil {
		t.Fatal(err)
	}
	// Mark Alice's task back to pending to simulate offline queued revocation before renewal.
	if _, err := repo.DB().ExecContext(ctx, `
		UPDATE credential_revocation_tasks
		SET status = 'pending', dispatched_op_id = '', dispatched_version = 0
		WHERE credential_email = ?`, upAlice.CredentialEmail); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.BillingSvc.RenewUserPackage(ctx, upAlice.ID, billing.RenewUserPackageRequest{
		AddTraffic: 5000,
	}); err != nil {
		t.Fatal(err)
	}
	var aliceRemoved atomic.Bool
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		if p.Mode == "delta" && p.Delta != nil {
			for _, rm := range p.Delta.RemoveUsers {
				if strings.Contains(rm.Email, upAlice.CredentialEmail) {
					aliceRemoved.Store(true)
				}
			}
		}
		return &agenthub.ConfigSyncResultPayload{OK: true, OpID: p.OpID, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	if err := rt.BillingSvc.ReplayPendingRevocations(ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	if aliceRemoved.Load() {
		t.Fatalf("T-04/C3-06 failed: replay removed renewed user %s", upAlice.CredentialEmail)
	}

	// 7. Async NeedFullSync on xray.config.sync_result triggers a full sync.
	beforeNeedFull := fullSyncCount.Load()
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		if p.Mode == "full" {
			fullSyncCount.Add(1)
		}
		return &agenthub.ConfigSyncResultPayload{OK: true, OpID: p.OpID, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	needFullRaw, _ := json.Marshal(agenthub.ConfigSyncResultPayload{
		OK:           false,
		OpID:         "async-need-full-op",
		Version:      wantVer + 1,
		NeedFullSync: true,
		Error:        "external dynamic unsupported",
	})
	if err := agent.writeJSON(agenthub.Envelope{
		ID: "sr-need-full", Type: agenthub.MsgXrayConfigSyncResult, Timestamp: time.Now().UTC().Unix(),
		ServerID: srv.ID, Payload: needFullRaw,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 3*time.Second, "async NeedFullSync triggers full config push", func() bool {
		return fullSyncCount.Load() > beforeNeedFull
	})

	// 8. Offline delta revocation binds real OpID + dispatched_version and settles strictly via matching OpID ACK.
	srvOff, _, _ := createWave1Server(t, ts, adminTok, "r3-c306-offline", agenthub.RoleFull)
	inbOff := xraywizard.InboundRecord{
		ServerID: srvOff.ID, Tag: "r3-off-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27002, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inbOff); err != nil {
		t.Fatal(err)
	}
	pkgOff, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R3-C306-Off", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	upOff, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "bob", PackageID: pkgOff.ID, Label: "off-bob",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.BillingSvc.DeleteUserPackage(ctx, upOff.ID); err != nil {
		t.Fatal(err)
	}
	var (
		dispStatus string
		dispOpID   string
		dispVer    int64
	)
	if err := repo.DB().QueryRowContext(ctx, `
		SELECT status, dispatched_op_id, dispatched_version
		FROM credential_revocation_tasks
		WHERE server_id = ? AND credential_email = ?
		ORDER BY id DESC LIMIT 1`, srvOff.ID, upOff.CredentialEmail).Scan(&dispStatus, &dispOpID, &dispVer); err != nil {
		t.Fatal(err)
	}
	if dispStatus != billing.RevocationDispatched || dispOpID == "" || dispVer <= 0 {
		t.Fatalf("C3-06 failed: expected offline delta revocation bound to real OpID (status=dispatched), got status=%q opID=%q ver=%d", dispStatus, dispOpID, dispVer)
	}
	// Wrong OpID must NOT settle the dispatched tombstone.
	if err := rt.BillingSvc.AcknowledgeDeltaConfigOp(ctx, srvOff.ID, "wrong-op-id", dispVer); err != nil {
		t.Fatal(err)
	}
	if remOff, _ := rt.BillingStore.ListPendingRevocations(ctx, srvOff.ID); len(remOff) != 1 {
		t.Fatalf("C3-06 failed: wrong OpID settled dispatched tombstone (rem=%+v)", remOff)
	}
	// Matching (opID, version) settles it cleanly.
	if err := rt.BillingSvc.AcknowledgeDeltaConfigOp(ctx, srvOff.ID, dispOpID, dispVer); err != nil {
		t.Fatal(err)
	}
	if remOff, _ := rt.BillingStore.ListPendingRevocations(ctx, srvOff.ID); len(remOff) != 0 {
		t.Fatalf("C3-06 failed: matching (opID, version) did not settle dispatched tombstone (rem=%+v)", remOff)
	}

	// 9. R3-02 + R4-03: ratelimit dirty marker for online srv is flushed and cleared after ratelimit.ack,
	// while offline srvOff retains its durable ratelimit dirty marker until it reconnects (Round 9 P3a).
	go func() {
		for {
			select {
			case env := <-agent.received:
				if env.Type == agenthub.MsgRateLimitPush {
					var rl agenthub.RateLimitPushPayload
					if json.Unmarshal(env.Payload, &rl) == nil {
						ackRaw, _ := json.Marshal(agenthub.RateLimitAckPayload{
							OK:      true,
							Version: rl.Version,
							Applied: len(rl.Users),
						})
						_ = agent.writeJSON(agenthub.Envelope{
							ID:        "rl-ack-" + env.ID,
							Type:      agenthub.MsgRateLimitAck,
							Timestamp: time.Now().UTC().Unix(),
							ServerID:  srv.ID,
							ReplyTo:   env.ID,
							Payload:   ackRaw,
						})
					}
				}
			case <-agent.closed:
				return
			}
		}
	}()
	if err := rt.ServerStore.MarkServerDirty(ctx, srv.ID, "ratelimit", "injected_push_failure"); err != nil {
		t.Fatal(err)
	}
	rt.triggerOutboxFlush(srv.ID)
	waitForCondition(t, 3*time.Second, "online srv ratelimit dirty outbox cleared after flush and ack", func() bool {
		dirty, derr := rt.ServerStore.ListDirtyServers(ctx, "ratelimit")
		if derr != nil {
			return false
		}
		hasOnline, hasOffline := false, false
		for _, d := range dirty {
			if d.ServerID == srv.ID {
				hasOnline = true
			}
			if d.ServerID == srvOff.ID {
				hasOffline = true
			}
		}
		return !hasOnline && hasOffline
	})
}

// TestRound3_E2E_T06_T07_R307_ForwardRevisionDeleteCascadeAndPackageDisable verifies:
//   - T-06 (C3-04): Switching a rule from package A to package B then reporting late traffic
//     with revision=1 bills package A (2000) and leaves package B at 0;
//   - T-07 (C3-05): Deleting package B disables its forward_rules in the SAME tx (status_reason='package_deleted'),
//     and subsequent HTTP /api/agent/report containing deleted-rule traffic + normal user traffic returns HTTP 200;
//   - R3-07: Disabling a package template immediately disables its existing user forward rules.
func TestRound3_E2E_T06_T07_R307_ForwardRevisionDeleteCascadeAndPackageDisable(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r3-fwd-srv", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r3-fwd-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27011, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkgA, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R3-PkgA", BillingDirection: billing.BillingDirectionBoth,
		BindAllNodes: true, AllowSelfForward: true, MaxForwardRules: 5, ForwardMultiplier: 2.0, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pkgB, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R3-PkgB", BillingDirection: billing.BillingDirectionBoth,
		BindAllNodes: true, AllowSelfForward: true, MaxForwardRules: 5, ForwardMultiplier: 2.0, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	chain, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "R3FwdChain", Mode: forward.ModeClassic, AllowUserSelfForward: true,
		Nodes: []forward.CanvasNode{
			{ID: "entry", Type: forward.NodeEntryServer, ServerID: srv.ID},
			{ID: "ext", Type: forward.NodeExternalTarget, TargetHost: "203.0.113.10", TargetPort: 443},
		},
		Edges: []forward.CanvasEdge{
			{ID: "e1", Source: "entry", Target: "ext", Protocol: forward.ProtoTCP, ListenPort: 35001, TargetPort: 443},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	upA, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkgA.ID, Label: "fwd-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	upB, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkgB.ID, Label: "fwd-b",
	})
	if err != nil {
		t.Fatal(err)
	}
	upBob, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "bob", PackageID: pkgB.ID, Label: "bob-del",
	})
	if err != nil {
		t.Fatal(err)
	}

	// T-06: Create rule under package A (revision=1), then move rule to package B (revision=2).
	ruleA, err := p2.ForwardSvc.CreateUserRule(ctx, "alice", forward.UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: upA.ID, TargetHost: "203.0.113.10", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ruleA.Revision != 1 {
		t.Fatalf("expected initial rule revision 1, got %d", ruleA.Revision)
	}
	ruleAMoved, err := p2.ForwardSvc.UpdateUserRule(ctx, "alice", ruleA.ID, forward.UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: upB.ID, TargetHost: "203.0.113.10", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ruleAMoved.Revision <= ruleA.Revision {
		t.Fatalf("expected revision to increment on package switch, got %d -> %d", ruleA.Revision, ruleAMoved.Revision)
	}

	now := time.Now().UTC().Unix()
	code, body := postAgentStatsHTTP(t, ts, tok, sec, agenthub.StatsReportPayload{
		ReportID:    "r3-t06-late-rev1",
		WindowStart: now - 10,
		WindowEnd:   now,
		ForwardDeltas: []agenthub.ForwardTrafficDelta{
			{RuleID: ruleA.ID, Revision: ruleA.Revision, ChainID: chain.ID, HopIndex: 0, UpBytes: 600, DownBytes: 400},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("T-06 report failed: HTTP %d body=%s", code, string(body))
	}
	upAAfter, _ := rt.BillingSvc.GetUserPackage(ctx, upA.ID)
	upBAfter, _ := rt.BillingSvc.GetUserPackage(ctx, upB.ID)
	if upAAfter.TrafficBilled != 2000 || upBAfter.TrafficBilled != 0 {
		t.Fatalf("T-06/C3-04 failed: want pkgA=2000 pkgB=0, got pkgA=%d pkgB=%d", upAAfter.TrafficBilled, upBAfter.TrafficBilled)
	}

	// T-07: Create Bob's rule on upBob, delete upBob, assert same-tx disable + HTTP 200 late report.
	ruleBob, err := p2.ForwardSvc.CreateUserRule(ctx, "bob", forward.UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: upBob.ID, TargetHost: "203.0.113.20", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.BillingSvc.DeleteUserPackage(ctx, upBob.ID); err != nil {
		t.Fatal(err)
	}
	var enabled int
	var reason string
	if err := repo.DB().QueryRowContext(ctx, `SELECT enabled, COALESCE(status_reason,'') FROM forward_rules WHERE id = ?`, ruleBob.ID).Scan(&enabled, &reason); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || reason != "package_deleted" {
		t.Fatalf("T-07/C3-05 failed: expected forward_rule disabled with status_reason=package_deleted immediately after DeleteUserPackage, got enabled=%d reason=%q", enabled, reason)
	}

	code2, body2 := postAgentStatsHTTP(t, ts, tok, sec, agenthub.StatsReportPayload{
		ReportID:    "r3-t07-deleted-pkg-late",
		WindowStart: now - 5,
		WindowEnd:   now,
		ForwardDeltas: []agenthub.ForwardTrafficDelta{
			{RuleID: ruleBob.ID, Revision: ruleBob.Revision, ChainID: chain.ID, HopIndex: 0, UpBytes: 500, DownBytes: 500},
		},
		UserDeltas: []agenthub.UserTrafficDelta{
			{Email: upA.CredentialEmail, InboundTag: inb.Tag, UpBytes: 100, DownBytes: 200},
		},
	})
	if code2 != http.StatusOK {
		t.Fatalf("T-07/C3-05 failed: expected HTTP 200, got %d body=%s", code2, string(body2))
	}
	upAAfter2, _ := rt.BillingSvc.GetUserPackage(ctx, upA.ID)
	if upAAfter2.TrafficBilled != 2300 {
		t.Fatalf("T-07/C3-05 failed: expected normal user Alice billed=2300, got %d", upAAfter2.TrafficBilled)
	}

	// R3-07: Disabling package B template immediately disables ruleAMoved via ReconcilePackageByID.
	pkgBDisabled := pkgB
	pkgBDisabled.Enabled = false
	if _, err := rt.BillingSvc.UpdatePackage(ctx, pkgBDisabled); err != nil {
		t.Fatal(err)
	}
	var movedEnabled int
	if err := repo.DB().QueryRowContext(ctx, `SELECT enabled FROM forward_rules WHERE id = ?`, ruleAMoved.ID).Scan(&movedEnabled); err != nil {
		t.Fatal(err)
	}
	if movedEnabled != 0 {
		t.Fatalf("R3-07 failed: expected disabling package B template to disable forward rule %s", ruleAMoved.ID)
	}
}

// TestRound3_E2E_81_FederationTrafficErrorRollsBackStatsTx verifies that a failure writing
// federation share traffic rolls back the entire RunInStatsTx atomically (user billing + ReportID claim).
func TestRound3_E2E_81_FederationTrafficErrorRollsBackStatsTx(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r3-fed-srv", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "fed1-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27021, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R3-Fed-Pkg", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID, Label: "fed-alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	shResp, err := p2.FederationSvc.CreateShare(ctx, federation.CreateShareRequest{
		Name: "R3Share", ShareType: federation.ShareTypeServer, ServerID: srv.ID,
		FixedInboundPrefix: "fed1-", ServerMultiplier: 1.0, MaxInbounds: 5, PortStart: 20000, PortEnd: 30000,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Inject a SQLite trigger that fails federation_shares traffic updates.
	if _, err := repo.DB().ExecContext(ctx, `
		CREATE TRIGGER fail_fed_traffic
		BEFORE UPDATE ON federation_shares
		BEGIN
			SELECT RAISE(ABORT, 'injected federation traffic failure');
		END`); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Unix()
	repID := "r3-fed-rollback-1"
	code, body := postAgentStatsHTTP(t, ts, tok, sec, agenthub.StatsReportPayload{
		ReportID:    repID,
		WindowStart: now - 10,
		WindowEnd:   now,
		UserDeltas: []agenthub.UserTrafficDelta{
			{Email: up.CredentialEmail, InboundTag: inb.Tag, UpBytes: 300, DownBytes: 700},
		},
		InboundDeltas: []agenthub.InboundTrafficDelta{
			{Tag: "fed1-vless", UpBytes: 300, DownBytes: 700},
		},
	})
	if code == http.StatusOK {
		t.Fatalf("Section 8.1 failed: expected non-200 on federation traffic write failure, got 200 body=%s", string(body))
	}
	claimed, err := rt.ServerStore.HasProcessedStatsReport(ctx, srv.ID, repID)
	if err != nil {
		t.Fatal(err)
	}
	if claimed {
		t.Fatalf("Section 8.1 failed: ReportID %s was claimed despite federation traffic failure", repID)
	}
	upAfterFail, _ := rt.BillingSvc.GetUserPackage(ctx, up.ID)
	if upAfterFail.TrafficBilled != 0 {
		t.Fatalf("Section 8.1 failed: user billing was not rolled back (got %d)", upAfterFail.TrafficBilled)
	}

	// Drop fault trigger and retry the same ReportID -> commits atomically exactly 1x.
	if _, err := repo.DB().ExecContext(ctx, `DROP TRIGGER fail_fed_traffic`); err != nil {
		t.Fatal(err)
	}
	code2, body2 := postAgentStatsHTTP(t, ts, tok, sec, agenthub.StatsReportPayload{
		ReportID:    repID,
		WindowStart: now - 10,
		WindowEnd:   now,
		UserDeltas: []agenthub.UserTrafficDelta{
			{Email: up.CredentialEmail, InboundTag: inb.Tag, UpBytes: 300, DownBytes: 700},
		},
		InboundDeltas: []agenthub.InboundTrafficDelta{
			{Tag: "fed1-vless", UpBytes: 300, DownBytes: 700},
		},
	})
	if code2 != http.StatusOK {
		t.Fatalf("retry after dropping trigger failed: HTTP %d body=%s", code2, string(body2))
	}
	upAfterOK, _ := rt.BillingSvc.GetUserPackage(ctx, up.ID)
	if upAfterOK.TrafficBilled != 1000 {
		t.Fatalf("expected alice billed=1000 after retry, got %d", upAfterOK.TrafficBilled)
	}
	sh, err := p2.FederationSvc.GetShare(ctx, shResp.Share.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sh.TrafficUsedUp != 300 || sh.TrafficUsedDown != 700 {
		t.Fatalf("expected federation share traffic (300,700), got (%d,%d)", sh.TrafficUsedUp, sh.TrafficUsedDown)
	}
}

// TestRound3_E2E_R304_WireGuardExhaustedNeverFallsBackToIndex0 verifies that on a /30
// WireGuard inbound (1 usable client IP), user 1 gets the unique peer IP while user 2 skips
// the exhausted WireGuard node (never receiving colliding index-0 IP) and still gets VLESS.
func TestRound3_E2E_R304_WireGuardExhaustedNeverFallsBackToIndex0(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	srv, _, _ := createWave1Server(t, ts, adminTok, "r3-wg-srv", agenthub.RoleFull)

	wgSrvPriv, _, err := xraywizard.GenerateWireGuardKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	inbWG := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r3-wg-30", Protocol: "wireguard", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27031, TrafficMultiplier: 1.0, Enabled: true,
		SettingsJSON: `{"secretKey":"` + wgSrvPriv + `","address":["10.88.0.1/30"]}`,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inbWG); err != nil {
		t.Fatal(err)
	}
	inbVLESS := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r3-wg-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27032, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inbVLESS); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R3-WG-30", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up1, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID, Label: "wg-u1",
	})
	if err != nil {
		t.Fatal(err)
	}
	up2, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "bob", PackageID: pkg.ID, Label: "wg-u2",
	})
	if err != nil {
		t.Fatal(err)
	}

	subHandler := handler.NewSubscriptionHandlerConcrete(repo, t.TempDir())
	shortLinks := handler.NewShortLinkHandler(repo, subHandler)

	fetchProxies := func(up billing.UserPackage) (int, []map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/"+up.SubShortCode+"?client=clash", nil)
		rec := httptest.NewRecorder()
		if !shortLinks.TryServe(rec, req) {
			t.Fatalf("short link %s not served (status=%d)", up.SubShortCode, rec.Code)
		}
		var doc struct {
			Proxies []map[string]any `yaml:"proxies"`
		}
		if err := yaml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("unmarshal clash yaml: %v body=%s", err, rec.Body.String())
		}
		return rec.Code, doc.Proxies
	}

	code1, p1 := fetchProxies(up1)
	if code1 != http.StatusOK {
		t.Fatalf("user 1 sub returned %d", code1)
	}
	u1WGIP := ""
	u1HasVLESS := false
	for _, p := range p1 {
		if p["type"] == "wireguard" {
			u1WGIP, _ = p["ip"].(string)
		}
		if p["type"] == "vless" {
			u1HasVLESS = true
		}
	}
	if u1WGIP == "" || !u1HasVLESS {
		t.Fatalf("expected user 1 to have valid WG IP and VLESS node, got wg=%q vless=%v proxies=%+v", u1WGIP, u1HasVLESS, p1)
	}

	code2, p2 := fetchProxies(up2)
	if code2 != http.StatusOK {
		t.Fatalf("R3-04 failed: user 2 sub returned %d", code2)
	}
	u2HasVLESS := false
	for _, p := range p2 {
		if p["type"] == "wireguard" {
			t.Fatalf("R3-04 failed: user 2 received exhausted WireGuard proxy (ip=%v, u1=%s)", p["ip"], u1WGIP)
		}
		if p["type"] == "vless" {
			u2HasVLESS = true
		}
	}
	if !u2HasVLESS {
		t.Fatalf("R3-04 failed: user 2 lost valid VLESS node when WireGuard pool exhausted (proxies=%+v)", p2)
	}

	// Also verify WireGuard-only package produces zero WireGuard proxies for user 2 (no index-0 leak).
	pkgWGOnly, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R3-WG-Only", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: false, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.BillingSvc.SetPackageNodes(ctx, pkgWGOnly.ID, []billing.PackageNodeSetting{
		{InboundID: inbWG.ID, Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}
	upWGOnly, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "bob", PackageID: pkgWGOnly.ID, Label: "wg-only-u2",
	})
	if err != nil {
		t.Fatal(err)
	}
	codeOnly, pOnly := fetchProxies(upWGOnly)
	if codeOnly != http.StatusOK {
		t.Fatalf("R3-04 WG-only sub returned %d", codeOnly)
	}
	for _, p := range pOnly {
		if p["type"] == "wireguard" {
			t.Fatalf("R3-04 failed: WG-only exhausted user received WireGuard proxy (ip=%v, u1=%s)", p["ip"], u1WGIP)
		}
	}
}

func strPtr(s string) *string { return &s }
