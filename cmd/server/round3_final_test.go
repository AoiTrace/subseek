package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func TestRound3P1SmallWireGuardSubnetPullAndCoLocatedVLESSRevoke(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r3-p1-wg", agenthub.RoleFull)

	wgPriv, _, err := xraywizard.GenerateWireGuardKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	wgInb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "wg-30", Protocol: "wireguard", Transport: "raw", Security: "none",
		Listen: "0.0.0.0", Port: 28100,
		SettingsJSON: `{"secretKey":"` + wgPriv + `","address":["10.77.0.1/30"],"mtu":1420}`,
		TrafficMultiplier: 1.0, Enabled: true,
	}
	vlessInb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "vless-co", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 28101, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &wgInb); err != nil {
		t.Fatal(err)
	}
	if err := rt.InboundStore.CreateInbound(ctx, &vlessInb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R3-P1-Pkg", BillingDirection: billing.BillingDirectionBoth,
		TrafficLimitBytes: 10000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up1, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}
	up2, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "bob", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Full server Xray config compile MUST succeed even with /30 WG + 2 active users.
	raw, _, _, _, err := rt.Compiler.BuildFullServerXrayConfigWithSnapshot(ctx, srv.ID)
	if err != nil {
		t.Fatalf("CRIT-01 BUG: BuildFullServerXrayConfigWithSnapshot failed on /30 WG with 2 users: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	inbs, _ := doc["inbounds"].([]any)
	foundWG := false
	for _, item := range inbs {
		m, _ := item.(map[string]any)
		if m["tag"] == "wg-30" {
			foundWG = true
			settings, _ := m["settings"].(map[string]any)
			peers, _ := settings["peers"].([]any)
			if len(peers) != 1 {
				t.Fatalf("expected 1 allocated WG peer on /30 subnet, got %d: %+v", len(peers), peers)
			}
		}
	}
	if !foundWG {
		t.Fatalf("wg-30 inbound missing from compiled config")
	}

	// 2. Pull GET /api/agent/config MUST return HTTP 200 (not 500).
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=0", nil)
	req.Header = signAgentHTTP(tok, sec, http.MethodGet, "/api/agent/config", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CRIT-01 BUG: GET /api/agent/config returned HTTP %d, want 200", resp.StatusCode)
	}

	// 3. Fallback defense: inject a local compile error on the co-located static inbound so
	//    syncFullConfirmed fails locally before sending/queueing, and verify
	//    RemoveUserFromServersConfirmed STILL sends delta removal for co-located VLESS!
	rt.Compiler.mu.Lock()
	rt.Compiler.extraCreds = func(_ context.Context, _ int64, inboundTag string) ([]activeCredRow, error) {
		if inboundTag == wgInb.Tag {
			return nil, errors.New("injected static inbound compile failure")
		}
		return nil, nil
	}
	rt.Compiler.mu.Unlock()
	defer func() {
		rt.Compiler.mu.Lock()
		rt.Compiler.extraCreds = nil
		rt.Compiler.mu.Unlock()
	}()
	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	var vlessRemoved atomic.Bool
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		if p.Mode == "delta" && p.Delta != nil {
			for _, rm := range p.Delta.RemoveUsers {
				if rm.InboundTag == "vless-co" && rm.Email == xraywizard.EncodeRuntimeEmail("vless-co", up2.CredentialEmail) {
					vlessRemoved.Store(true)
				}
			}
		}
		return &agenthub.ConfigSyncResultPayload{OK: true, OpID: p.OpID, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})
	pusher := newHubBillingPusher(rt.Compiler.db, rt.Hub, rt.Compiler).withServerStore(rt.ServerStore)
	outcomes, rmErr := pusher.RemoveUserFromServersConfirmed(ctx, up2.CredentialEmail, []billing.InboundTarget{
		{ServerID: srv.ID, InboundID: wgInb.ID, InboundTag: wgInb.Tag, Protocol: wgInb.Protocol},
		{ServerID: srv.ID, InboundID: vlessInb.ID, InboundTag: vlessInb.Tag, Protocol: vlessInb.Protocol},
	})
	if rmErr == nil || outcomes[srv.ID].Applied {
		t.Fatalf("expected full sync compile failure to keep server %d unapplied/retryable, got outcomes=%+v err=%v", srv.ID, outcomes, rmErr)
	}
	if !vlessRemoved.Load() {
		t.Fatalf("CRIT-01 BUG: broken co-located static inbound blocked VLESS delta revocation for %s (u1=%s)", up2.CredentialEmail, up1.CredentialEmail)
	}
}

func TestRound3STR01FailedFullSyncMarksDirtyAndNotifyRefreshesRateLimits(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r3-str01", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "str01-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 28201, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}

	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	var rejectFull atomic.Bool
	rejectFull.Store(true)
	var fullSyncCount atomic.Int32
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		if p.Mode == "full" {
			fullSyncCount.Add(1)
			if rejectFull.Load() {
				return &agenthub.ConfigSyncResultPayload{OK: false, OpID: p.OpID, Version: p.Version, Error: "injected reject"}
			}
		}
		return &agenthub.ConfigSyncResultPayload{OK: true, OpID: p.OpID, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	// 1. Failing SyncServerFullConfigConfirmedWithSnapshot MUST NOT update lastSync and MUST mark xray_full dirty.
	_, _, _, _, _, err := rt.Compiler.SyncServerFullConfigConfirmedWithSnapshot(ctx, srv.ID)
	if err == nil || errors.Is(err, agenthub.ErrSyncQueuedOffline) {
		t.Fatalf("expected sync rejection error, got %v", err)
	}
	rt.Compiler.mu.Lock()
	_, hasLastSync := rt.Compiler.lastSync[srv.ID]
	rt.Compiler.mu.Unlock()
	if hasLastSync {
		t.Fatalf("STR-01 BUG: lastSync was written before full sync succeeded")
	}
	dirty, derr := rt.ServerStore.ListDirtyServers(ctx, "xray_full")
	if derr != nil || len(dirty) != 1 || dirty[0].ServerID != srv.ID {
		t.Fatalf("STR-01 BUG: expected xray_full dirty marker for server %d, got %+v err=%v", srv.ID, dirty, derr)
	}

	// 2. Recover agent and run flushOutbox -> must sync xray_full and clear dirty marker.
	rejectFull.Store(false)
	rt.flushOutbox(ctx, srv.ID)
	dirtyAfter, derr := rt.ServerStore.ListDirtyServers(ctx, "xray_full")
	if derr != nil || len(dirtyAfter) != 0 {
		t.Fatalf("STR-01 BUG: expected xray_full dirty marker cleared after flushOutbox, got %+v err=%v", dirtyAfter, derr)
	}
	rt.Compiler.mu.Lock()
	_, hasLastSyncAfter := rt.Compiler.lastSync[srv.ID]
	rt.Compiler.mu.Unlock()
	if !hasLastSyncAfter {
		t.Fatalf("STR-01 BUG: expected lastSync set after confirmed full sync")
	}

	// 3. NotifyServerConfigChanged MUST push both Xray full config and rate-limit snapshot.
	beforeFull := fullSyncCount.Load()
	for len(agent.received) > 0 {
		<-agent.received
	}
	rt.NotifyServerConfigChanged(ctx, srv.ID)
	if fullSyncCount.Load() <= beforeFull {
		t.Fatalf("STR-01 BUG: NotifyServerConfigChanged did not push full xray config")
	}
	gotRL := false
	deadline := time.After(2 * time.Second)
	for !gotRL {
		select {
		case env := <-agent.received:
			if env.Type == agenthub.MsgRateLimitPush {
				gotRL = true
			}
		case <-deadline:
			t.Fatalf("STR-01 BUG: NotifyServerConfigChanged did not push rate-limit snapshot")
		}
	}
}

func TestRound3REQ04SubseekRuntimeStopNoWaitGroupRace(t *testing.T) {
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r3-req04", agenthub.RoleFull)
	_ = dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			rt.trySpawn(func() {
				time.Sleep(time.Millisecond)
			})
		}
	}()
	time.Sleep(5 * time.Millisecond)
	rt.Stop()
	<-done
	// Post-stop trySpawn MUST safely return false without panicking.
	if rt.trySpawn(func() {}) {
		t.Fatalf("expected trySpawn after Stop to return false")
	}
	// Second Stop() must be idempotent.
	rt.Stop()
}
