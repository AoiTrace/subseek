package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func TestRound15R403RateLimitDirtyClearedOnlyOnAck(t *testing.T) {
	t.Run("ws_requires_matching_ratelimit_ack", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r15-rl-ws", agenthub.RoleFull, agenthub.CommWS, agenthub.XrayEmbedded)

		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r15-ws", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 35101, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}
		agent := attachAckingWSAgent(t, ts.URL, rt, srv, tok, sec)

		if err := rt.ServerStore.MarkServerDirty(ctx, srv.ID, "ratelimit", "r15_ws_test"); err != nil {
			t.Fatal(err)
		}
		rt.flushOutbox(ctx, srv.ID)

		rlEnv := agent.waitFor(t, agenthub.MsgRateLimitPush, 3*time.Second)
		var rlPayload agenthub.RateLimitPushPayload
		if err := json.Unmarshal(rlEnv.Payload, &rlPayload); err != nil {
			t.Fatal(err)
		}
		if !rlPayload.ReplaceAll || rlPayload.Version <= 0 {
			t.Fatalf("expected ReplaceAll ratelimit.push with positive version, got %+v", rlPayload)
		}

		// Before ratelimit.ack, dirty marker MUST remain persisted.
		time.Sleep(100 * time.Millisecond)
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("R4-03 BUG: WS ratelimit dirty cleared before ratelimit.ack! got=%d", got)
		}

		// Failed or stale ack MUST NOT clear dirty marker.
		for _, badAck := range []agenthub.RateLimitAckPayload{
			{OK: false, Version: rlPayload.Version, Error: "boom"},
			{OK: true, Version: rlPayload.Version - 1, Applied: 0},
		} {
			rawBad, _ := json.Marshal(badAck)
			if err := agent.writeJSON(agenthub.Envelope{
				ID: "bad-ack-" + itoa64(badAck.Version), Type: agenthub.MsgRateLimitAck, ServerID: srv.ID, ReplyTo: rlEnv.ID, Payload: rawBad,
			}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(100 * time.Millisecond)
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("R4-03 BUG: bad/stale ratelimit.ack cleared dirty marker! got=%d", got)
		}

		// Simulate concurrent new dirty write while ack for rlPayload.Version arrives.
		if err := rt.ServerStore.MarkServerDirty(ctx, srv.ID, "ratelimit", "newer_mutation"); err != nil {
			t.Fatal(err)
		}
		rawOK, _ := json.Marshal(agenthub.RateLimitAckPayload{OK: true, Version: rlPayload.Version, Applied: 1})
		if err := agent.writeJSON(agenthub.Envelope{
			ID: "ok-ack-stale-wm", Type: agenthub.MsgRateLimitAck, ServerID: srv.ID, ReplyTo: rlEnv.ID, Payload: rawOK,
		}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("R4-03 BUG: ack for older snapshot wiped newer dirty write! got=%d", got)
		}

		// Flush again and send matching OK ack -> NOW dirty clears cleanly.
		rt.flushOutbox(ctx, srv.ID)
		rlEnv2 := agent.waitFor(t, agenthub.MsgRateLimitPush, 3*time.Second)
		var rlPayload2 agenthub.RateLimitPushPayload
		if err := json.Unmarshal(rlEnv2.Payload, &rlPayload2); err != nil {
			t.Fatal(err)
		}
		rawOK2, _ := json.Marshal(agenthub.RateLimitAckPayload{OK: true, Version: rlPayload2.Version, Applied: 1})
		if err := agent.writeJSON(agenthub.Envelope{
			ID: "ok-ack-2", Type: agenthub.MsgRateLimitAck, ServerID: srv.ID, ReplyTo: rlEnv2.ID, Payload: rawOK2,
		}); err != nil {
			t.Fatal(err)
		}
		waitForCondition(t, 3*time.Second, "ratelimit dirty cleared after matching WS ratelimit.ack", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID) == 0
		})
	})

	t.Run("http_requires_ratelimit_ack_via_report", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r15-rl-http", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r15-http", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 35102, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}
		rt.NotifyServerConfigChanged(ctx, srv.ID)

		cmds := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=r15-h1", tok, sec)
		var rlEnv *agenthub.Envelope
		var rlPayload agenthub.RateLimitPushPayload
		for i := range cmds {
			if cmds[i].Type == agenthub.MsgRateLimitPush {
				rlEnv = &cmds[i]
				_ = json.Unmarshal(cmds[i].Payload, &rlPayload)
			}
		}
		if rlEnv == nil || !rlPayload.ReplaceAll {
			t.Fatalf("expected HTTP ReplaceAll ratelimit.push command, got %+v", cmds)
		}

		// Draining GET /api/agent/commands MUST NOT clear dirty marker!
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("R4-03 BUG: HTTP GET /commands cleared ratelimit dirty before ratelimit.ack! got=%d", got)
		}

		// Sending matching ratelimit.ack via POST /api/agent/report clears it.
		rawAck, _ := json.Marshal(agenthub.RateLimitAckPayload{OK: true, Version: rlPayload.Version, Applied: 1})
		st, raw := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", tok, sec, []agenthub.Envelope{
			{ID: "http-rl-ack", Type: agenthub.MsgRateLimitAck, ServerID: srv.ID, ReplyTo: rlEnv.ID, Payload: rawAck},
		})
		if st != http.StatusOK {
			t.Fatalf("POST /api/agent/report status=%d body=%s", st, string(raw))
		}
		waitForCondition(t, 3*time.Second, "HTTP ratelimit dirty cleared after ratelimit.ack", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID) == 0
		})
	})

	t.Run("pull_version_stable_and_clears_only_on_ratelimit_version_ack", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r15-rl-pull", agenthub.RoleFull, agenthub.CommPull, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r15-pull", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 35103, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		// Steady-state polling without changes MUST NOT bump RateLimits.Version.
		pInit1 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0", tok, sec)
		pInit2 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(pInit1.Version), tok, sec)
		if pInit1.RateLimits == nil || pInit2.RateLimits == nil {
			t.Fatalf("expected RateLimits in pull responses: %+v %+v", pInit1, pInit2)
		}
		if pInit2.RateLimits.Version != pInit1.RateLimits.Version {
			t.Fatalf("R4-01 BUG: steady-state pull bumped ratelimit version from %d to %d", pInit1.RateLimits.Version, pInit2.RateLimits.Version)
		}

		// Trigger real change (dirty marker set).
		rt.NotifyServerConfigChanged(ctx, srv.ID)
		pDirty := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(pInit1.Version)+"&ratelimit_version="+itoa64(pInit1.RateLimits.Version), tok, sec)
		if pDirty.RateLimits == nil || pDirty.RateLimits.Version <= pInit1.RateLimits.Version {
			t.Fatalf("expected bumped ratelimit version after change: before=%d after=%+v", pInit1.RateLimits.Version, pDirty.RateLimits)
		}

		// Poll without confirming new ratelimit_version MUST NOT clear dirty.
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("R4-03 BUG: Pull cleared ratelimit dirty before agent confirmed ratelimit_version! got=%d", got)
		}

		// Confirming old version MUST NOT clear dirty.
		_ = pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(pDirty.Version)+"&ratelimit_version="+itoa64(pInit1.RateLimits.Version), tok, sec)
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("R4-03 BUG: Pull cleared ratelimit dirty on stale ratelimit_version! got=%d", got)
		}

		// Confirming current version clears dirty cleanly and does NOT bump version further.
		pAck := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(pDirty.Version)+"&ratelimit_version="+itoa64(pDirty.RateLimits.Version), tok, sec)
		if pAck.RateLimits == nil || pAck.RateLimits.Version != pDirty.RateLimits.Version {
			t.Fatalf("expected version stable at %d after ack poll, got %+v", pDirty.RateLimits.Version, pAck.RateLimits)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 0 {
			t.Fatalf("expected ratelimit dirty cleared after Pull confirmed ratelimit_version=%d, got %d", pDirty.RateLimits.Version, got)
		}
	})
}

func TestRound15R403FlushOutboxPerServerConcurrency(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)

	slowSrv, slowTok, slowSec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r15-slow", agenthub.RoleFull, agenthub.CommWS, agenthub.XrayEmbedded)
	fastSrv, fastTok, fastSec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r15-fast", agenthub.RoleFull, agenthub.CommWS, agenthub.XrayEmbedded)

	for i, sid := range []int64{slowSrv.ID, fastSrv.ID} {
		inb := xraywizard.InboundRecord{
			ServerID: sid, Tag: "vless-conc-" + itoa64(int64(i)), Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 35200 + i, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}
	}
	// Seed a package so rate limit snapshots exist.
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R15ConcPkg", TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID}); err != nil {
		t.Fatal(err)
	}

	// Slow agent stalls xray.config.sync ACK; fast agent replies immediately.
	slowAgent := dialMockWSAgent(t, ts.URL, slowSrv.ID, slowTok, slowSec)
	var slowEntered atomic.Bool
	slowRelease := make(chan struct{})
	slowAgent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		slowEntered.Store(true)
		<-slowRelease
		return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	fastAgent := attachAckingWSAgent(t, ts.URL, rt, fastSrv, fastTok, fastSec)
	waitForCondition(t, 3*time.Second, "slow agent connected", func() bool {
		return rt.Hub.IsServerConnected(slowSrv.ID)
	})

	if err := rt.ServerStore.MarkServerDirty(ctx, slowSrv.ID, "xray_full", "slow"); err != nil {
		t.Fatal(err)
	}
	if err := rt.ServerStore.MarkServerDirty(ctx, fastSrv.ID, "xray_full", "fast"); err != nil {
		t.Fatal(err)
	}

	flushDone := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(flushDone)
		fCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		rt.flushOutbox(fCtx, 0)
	}()

	// Fast server MUST finish syncing & clear its dirty marker while slow server is STILL blocked!
	waitForCondition(t, 1*time.Second, "fast server clears dirty while slow server blocked", func() bool {
		return slowEntered.Load() &&
			countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'xray_full'`, fastSrv.ID) == 0
	})
	elapsed := time.Since(start)
	close(slowRelease)
	<-flushDone
	_ = fastAgent
	if elapsed > 1*time.Second {
		t.Fatalf("R4-03 BUG: fast server took %v (blocked by slow server)", elapsed)
	}
}
