package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func TestRound16_DedicatedXrayModeSwitchWSAndHTTPPullNotRevertedByHeartbeat(t *testing.T) {
	const msgXrayModeSwitchResult = "xray.mode.switch_result"

	t.Run("ws_mode_switch_lifecycle_and_rollback", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r16-ms-ws", agenthub.RoleFull, agenthub.CommWS, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r16-ws", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 36101, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}
		agent := attachAckingWSAgent(t, ts.URL, rt, srv, tok, sec)

		// Drain any initial frames so subsequent assertions target the mode switch cleanly.
		drainReceived := func() {
			for {
				select {
				case <-agent.received:
				default:
					return
				}
			}
		}
		drainReceived()

		type httpRes struct {
			status int
			body   []byte
		}
		switchDone := make(chan httpRes, 1)
		go func() {
			st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/xray-mode", map[string]any{
				"target_mode":    agenthub.XrayExternal,
				"merge_confdir":  true,
				"ensure_geodata": true,
			})
			switchDone <- httpRes{status: st, body: raw}
		}()

		swEnv := agent.waitFor(t, agenthub.MsgXrayModeSwitch, 3*time.Second)
		var swPayload agenthub.ModeSwitchPayload
		if err := json.Unmarshal(swEnv.Payload, &swPayload); err != nil {
			t.Fatal(err)
		}
		if swPayload.TargetMode != agenthub.XrayExternal {
			t.Fatalf("expected target_mode=external, got %+v", swPayload)
		}

		// While WS mode switch RPC is in flight, a heartbeat reporting external must NOT trigger corrective register_ack(embedded).
		hbRaw, _ := json.Marshal(agenthub.HeartbeatPayload{XrayMode: agenthub.XrayExternal, XrayRunning: true, ConfigVersion: 1})
		if err := agent.writeJSON(agenthub.Envelope{
			ID: "r16-ws-hb-inflight", Type: agenthub.MsgAgentHeartbeat, ServerID: srv.ID, Payload: hbRaw,
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case env := <-agent.received:
			if env.Type == agenthub.MsgAgentRegisterAck {
				var ack agenthub.RegisterAckPayload
				_ = json.Unmarshal(env.Payload, &ack)
				if ack.XrayMode == agenthub.XrayEmbedded {
					t.Fatalf("R16 P1 BUG: in-flight WS heartbeat triggered corrective register_ack(embedded) during authorized switch!")
				}
			}
		case <-time.After(150 * time.Millisecond):
		}

		// Agent completes switch and returns xray.mode.switch_result.
		resRaw, _ := json.Marshal(map[string]any{
			"ok":             true,
			"active_mode":    agenthub.XrayExternal,
			"geodata_ready":  true,
			"need_full_sync": true,
		})
		if err := agent.writeJSON(agenthub.Envelope{
			ID: "r16-ws-sw-ok", Type: msgXrayModeSwitchResult, ServerID: srv.ID, ReplyTo: swEnv.ID, Payload: resRaw,
		}); err != nil {
			t.Fatal(err)
		}

		res := <-switchDone
		if res.status != http.StatusAccepted {
			t.Fatalf("expected 202 from WS xray-mode switch, got %d body=%s", res.status, string(res.body))
		}

		// DB must now persist external.
		gotSrv, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotSrv.XrayMode != agenthub.XrayExternal {
			t.Fatalf("R16 P1 BUG: servers.xray_mode=%q after successful xray.mode.switch, want %q", gotSrv.XrayMode, agenthub.XrayExternal)
		}

		// NeedFullSync must trigger a full xray.config.sync push for the new mode.
		syncEnv := agent.waitFor(t, agenthub.MsgXrayConfigSync, 3*time.Second)
		var syncPayload agenthub.ConfigSyncPayload
		if err := json.Unmarshal(syncEnv.Payload, &syncPayload); err != nil {
			t.Fatal(err)
		}
		if syncPayload.Mode != "full" {
			t.Fatalf("expected full xray.config.sync after mode switch, got mode=%q", syncPayload.Mode)
		}

		// Subsequent heartbeats reporting external must NEVER trigger policyDiverged rollback.
		drainReceived()
		for i := 0; i < 3; i++ {
			if err := agent.writeJSON(agenthub.Envelope{
				ID: "r16-ws-hb-post-" + itoa64(int64(i)), Type: agenthub.MsgAgentHeartbeat, ServerID: srv.ID, Payload: hbRaw,
			}); err != nil {
				t.Fatal(err)
			}
		}
		deadline := time.After(250 * time.Millisecond)
		for {
			select {
			case env := <-agent.received:
				if env.Type == agenthub.MsgAgentRegisterAck {
					var ack agenthub.RegisterAckPayload
					_ = json.Unmarshal(env.Payload, &ack)
					if ack.XrayMode != agenthub.XrayExternal {
						t.Fatalf("R16 P1 BUG: post-switch WS heartbeat reverted xray_mode to %q!", ack.XrayMode)
					}
				}
			case <-deadline:
				goto wsRollbackCheck
			}
		}

	wsRollbackCheck:
		// Failed/rolled-back mode switch back to embedded must NOT change DB and must return non-2xx error.
		rbDone := make(chan httpRes, 1)
		go func() {
			st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/xray-mode", map[string]any{
				"target_mode":    agenthub.XrayEmbedded,
				"merge_confdir":  true,
				"ensure_geodata": true,
			})
			rbDone <- httpRes{status: st, body: raw}
		}()

		rbEnv := agent.waitFor(t, agenthub.MsgXrayModeSwitch, 3*time.Second)
		rbRaw, _ := json.Marshal(map[string]any{
			"ok":          false,
			"active_mode": agenthub.XrayExternal,
			"rolled_back": true,
			"error":       "confdir preflight failed",
		})
		if err := agent.writeJSON(agenthub.Envelope{
			ID: "r16-ws-sw-fail", Type: msgXrayModeSwitchResult, ServerID: srv.ID, ReplyTo: rbEnv.ID, Payload: rbRaw,
		}); err != nil {
			t.Fatal(err)
		}
		rbRes := <-rbDone
		if rbRes.status < 400 || !strings.Contains(string(rbRes.body), "confdir preflight failed") {
			t.Fatalf("expected >=400 with error message on rolled-back WS switch, got status=%d body=%s", rbRes.status, string(rbRes.body))
		}
		afterRB, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterRB.XrayMode != agenthub.XrayExternal {
			t.Fatalf("expected servers.xray_mode kept at %q after rollback, got %q", agenthub.XrayExternal, afterRB.XrayMode)
		}
	})

	t.Run("http_mode_switch_no_premature_switch_and_no_revert", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r16-ms-http", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r16-http", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 36102, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/xray-mode", map[string]any{
			"target_mode":    agenthub.XrayExternal,
			"merge_confdir":  true,
			"ensure_geodata": true,
		})
		if st != http.StatusAccepted {
			t.Fatalf("POST /xray-mode (http) status=%d body=%s", st, string(raw))
		}

		postHB := func(mode string) agenthub.RegisterAckPayload {
			t.Helper()
			st, body := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, agenthub.HeartbeatPayload{
				XrayMode: mode, XrayRunning: true, ConfigVersion: 0,
			})
			if st != http.StatusOK {
				t.Fatalf("heartbeat status=%d body=%s", st, string(body))
			}
			var ack agenthub.RegisterAckPayload
			if err := json.Unmarshal(body, &ack); err != nil {
				t.Fatal(err)
			}
			return ack
		}

		// Before agent executes xray.mode.switch, heartbeat MUST still return embedded (no premature bare-switch).
		if ack := postHB(agenthub.XrayEmbedded); ack.XrayMode != agenthub.XrayEmbedded {
			t.Fatalf("R16 P1 BUG: HTTP heartbeat prematurely returned xray_mode=%q before xray.mode.switch executed!", ack.XrayMode)
		}

		cmds := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=r16-http", tok, sec)
		var swEnv *agenthub.Envelope
		for i := range cmds {
			if cmds[i].Type == agenthub.MsgXrayModeSwitch {
				swEnv = &cmds[i]
			}
		}
		if swEnv == nil {
			t.Fatalf("expected queued %s command for HTTP server, got %+v", agenthub.MsgXrayModeSwitch, cmds)
		}

		// Agent has switched and heartbeats external before switch_result arrives -> must NOT revert to embedded!
		if ack := postHB(agenthub.XrayExternal); ack.XrayMode != agenthub.XrayExternal {
			t.Fatalf("R16 P1 BUG: HTTP in-flight heartbeat reverted xray_mode to %q!", ack.XrayMode)
		}

		// Agent sends xray.mode.switch_result OK.
		okRaw, _ := json.Marshal(map[string]any{
			"ok":             true,
			"active_mode":    agenthub.XrayExternal,
			"geodata_ready":  true,
			"need_full_sync": true,
		})
		st, raw = postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", tok, sec, []agenthub.Envelope{
			{ID: "r16-http-sw-ok", Type: msgXrayModeSwitchResult, ServerID: srv.ID, ReplyTo: swEnv.ID, Payload: okRaw},
		})
		if st != http.StatusOK {
			t.Fatalf("report switch_result status=%d body=%s", st, string(raw))
		}

		gotSrv, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotSrv.XrayMode != agenthub.XrayExternal {
			t.Fatalf("R16 P1 BUG: HTTP servers.xray_mode=%q after switch_result OK, want external", gotSrv.XrayMode)
		}
		// Subsequent heartbeats MUST stay external.
		for i := 0; i < 3; i++ {
			if ack := postHB(agenthub.XrayExternal); ack.XrayMode != agenthub.XrayExternal {
				t.Fatalf("R16 P1 BUG: HTTP post-switch heartbeat #%d reverted xray_mode to %q!", i, ack.XrayMode)
			}
		}
		// NeedFullSync should enqueue/dirty full config sync for the new mode.
		waitForCondition(t, 2*time.Second, "HTTP mode switch triggers full config sync", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'xray_full'`, srv.ID) == 1
		})

		// Failed rollback must keep servers.xray_mode at external.
		st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/xray-mode", map[string]any{
			"target_mode":    agenthub.XrayEmbedded,
			"merge_confdir":  true,
			"ensure_geodata": true,
		})
		if st != http.StatusAccepted {
			t.Fatalf("POST /xray-mode rollback (http) status=%d body=%s", st, string(raw))
		}
		cmds2 := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=r16-http", tok, sec)
		var rbEnv *agenthub.Envelope
		for i := range cmds2 {
			if cmds2[i].Type == agenthub.MsgXrayModeSwitch {
				rbEnv = &cmds2[i]
			}
		}
		if rbEnv == nil {
			t.Fatalf("expected second xray.mode.switch command, got %+v", cmds2)
		}
		failRaw, _ := json.Marshal(map[string]any{
			"ok":          false,
			"active_mode": agenthub.XrayExternal,
			"rolled_back": true,
			"error":       "confdir preflight failed",
		})
		st, raw = postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", tok, sec, []agenthub.Envelope{
			{ID: "r16-http-sw-fail", Type: msgXrayModeSwitchResult, ServerID: srv.ID, ReplyTo: rbEnv.ID, Payload: failRaw},
		})
		if st != http.StatusOK {
			t.Fatalf("report rollback switch_result status=%d body=%s", st, string(raw))
		}
		afterRB, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterRB.XrayMode != agenthub.XrayExternal {
			t.Fatalf("expected HTTP servers.xray_mode kept at external on rollback, got %q", afterRB.XrayMode)
		}
		if ack := postHB(agenthub.XrayExternal); ack.XrayMode != agenthub.XrayExternal {
			t.Fatalf("expected heartbeat ack external after failed switch back, got %q", ack.XrayMode)
		}
	})

	t.Run("pull_mode_switch_no_premature_switch_and_no_revert", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r16-ms-pull", agenthub.RoleFull, agenthub.CommPull, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r16-pull", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 36103, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/xray-mode", map[string]any{
			"target_mode":    agenthub.XrayExternal,
			"merge_confdir":  true,
			"ensure_geodata": true,
		})
		if st != http.StatusAccepted {
			t.Fatalf("POST /xray-mode (pull) status=%d body=%s", st, string(raw))
		}

		// Before executing xray.mode.switch, Pull config MUST still report embedded while delivering PendingCommands.
		pull1 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0&xray_mode=embedded&boot_id=r16-pull", tok, sec)
		if pull1.XrayMode != agenthub.XrayEmbedded {
			t.Fatalf("R16 P1 BUG: Pull /api/agent/config prematurely returned xray_mode=%q before xray.mode.switch executed!", pull1.XrayMode)
		}
		var swEnv *agenthub.Envelope
		for i := range pull1.PendingCommands {
			if pull1.PendingCommands[i].Type == agenthub.MsgXrayModeSwitch {
				swEnv = &pull1.PendingCommands[i]
			}
		}
		if swEnv == nil {
			t.Fatalf("expected xray.mode.switch in Pull PendingCommands, got %+v", pull1.PendingCommands)
		}

		// In-flight pull reporting external must NOT revert back to embedded.
		pullInFlight := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(pull1.Version)+"&xray_mode=external&boot_id=r16-pull", tok, sec)
		if pullInFlight.XrayMode != agenthub.XrayExternal {
			t.Fatalf("R16 P1 BUG: Pull in-flight config reverted xray_mode to %q!", pullInFlight.XrayMode)
		}

		// Report switch_result OK via /api/agent/pull-report.
		okRaw, _ := json.Marshal(map[string]any{
			"ok":             true,
			"active_mode":    agenthub.XrayExternal,
			"geodata_ready":  true,
			"need_full_sync": true,
		})
		st, raw = postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/pull-report", tok, sec, []agenthub.Envelope{
			{ID: "r16-pull-sw-ok", Type: msgXrayModeSwitchResult, ServerID: srv.ID, ReplyTo: swEnv.ID, Payload: okRaw},
		})
		if st != http.StatusOK {
			t.Fatalf("pull-report switch_result status=%d body=%s", st, string(raw))
		}

		gotSrv, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotSrv.XrayMode != agenthub.XrayExternal {
			t.Fatalf("R16 P1 BUG: Pull servers.xray_mode=%q after switch_result OK, want external", gotSrv.XrayMode)
		}

		waitForCondition(t, 2*time.Second, "Pull mode switch triggers full config sync", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'xray_full'`, srv.ID) == 1
		})

		// Post-switch pulls and heartbeats must stay external.
		for i := 0; i < 2; i++ {
			p := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(pull1.Version)+"&xray_mode=external&boot_id=r16-pull", tok, sec)
			if p.XrayMode != agenthub.XrayExternal {
				t.Fatalf("R16 P1 BUG: Pull post-switch #%d reverted xray_mode to %q!", i, p.XrayMode)
			}
			st, hbBody := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, agenthub.HeartbeatPayload{
				XrayMode: agenthub.XrayExternal, XrayRunning: true, ConfigVersion: pull1.Version,
			})
			if st != http.StatusOK {
				t.Fatalf("heartbeat status=%d body=%s", st, string(hbBody))
			}
			var ack agenthub.RegisterAckPayload
			_ = json.Unmarshal(hbBody, &ack)
			if ack.XrayMode != agenthub.XrayExternal {
				t.Fatalf("R16 P1 BUG: Pull post-switch heartbeat #%d reverted xray_mode to %q!", i, ack.XrayMode)
			}
		}

		// Failed rollback on Pull keeps external.
		st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/xray-mode", map[string]any{
			"target_mode":    agenthub.XrayEmbedded,
			"merge_confdir":  true,
			"ensure_geodata": true,
		})
		if st != http.StatusAccepted {
			t.Fatalf("POST /xray-mode rollback (pull) status=%d body=%s", st, string(raw))
		}
		pullRB := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(pull1.Version)+"&xray_mode=external&boot_id=r16-pull", tok, sec)
		var rbEnv *agenthub.Envelope
		for i := range pullRB.PendingCommands {
			if pullRB.PendingCommands[i].Type == agenthub.MsgXrayModeSwitch {
				rbEnv = &pullRB.PendingCommands[i]
			}
		}
		if rbEnv == nil {
			t.Fatalf("expected second xray.mode.switch in Pull PendingCommands, got %+v", pullRB.PendingCommands)
		}
		failRaw, _ := json.Marshal(map[string]any{
			"ok":          false,
			"active_mode": agenthub.XrayExternal,
			"rolled_back": true,
			"error":       "confdir preflight failed",
		})
		st, raw = postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/pull-report", tok, sec, []agenthub.Envelope{
			{ID: "r16-pull-sw-fail", Type: msgXrayModeSwitchResult, ServerID: srv.ID, ReplyTo: rbEnv.ID, Payload: failRaw},
		})
		if st != http.StatusOK {
			t.Fatalf("pull-report rollback switch_result status=%d body=%s", st, string(raw))
		}
		afterRB, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterRB.XrayMode != agenthub.XrayExternal {
			t.Fatalf("expected Pull servers.xray_mode kept at external on rollback, got %q", afterRB.XrayMode)
		}
	})
}

func TestRound16_FlushOutboxHTTPLongPollClearsRateLimitDirtyAndSkipsPullChurn(t *testing.T) {
	t.Run("http_long_poll_clears_ratelimit_dirty", func(t *testing.T) {
		ctx := context.Background()
		repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r16-lp-http", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r16-lp", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 36201, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		// Prime boot_id first so the long-poll itself doesn't trigger cold-boot hydration before flushOutbox.
		_ = pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=r16-lp-1", tok, sec)
		// Clear any initial dirty entries from priming so HandleCommands genuinely parks on q.waitCh().
		if _, err := repo.DB().ExecContext(ctx, `DELETE FROM dirty_sync_servers WHERE server_id = ?`, srv.ID); err != nil {
			t.Fatal(err)
		}

		cmdsCh := make(chan []agenthub.Envelope, 1)
		go func() {
			cmdsCh <- pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=r16-lp-1&wait=5", tok, sec)
		}()

		// Give HandleCommands time to pass BeforeQueueDrain and park on q.waitCh().
		time.Sleep(150 * time.Millisecond)
		if err := rt.ServerStore.MarkServerDirty(ctx, srv.ID, "ratelimit", "r16_longpoll_test"); err != nil {
			t.Fatal(err)
		}
		rt.flushOutbox(ctx, srv.ID)

		var cmds []agenthub.Envelope
		select {
		case cmds = <-cmdsCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for HTTP long-poll to wake with ratelimit.push")
		}

		var rlEnv *agenthub.Envelope
		var rlPayload agenthub.RateLimitPushPayload
		for i := range cmds {
			if cmds[i].Type == agenthub.MsgRateLimitPush {
				rlEnv = &cmds[i]
				if err := json.Unmarshal(cmds[i].Payload, &rlPayload); err != nil {
					t.Fatal(err)
				}
			}
		}
		if rlEnv == nil || !rlPayload.ReplaceAll || rlPayload.Version <= 0 {
			t.Fatalf("expected ratelimit.push waking HTTP long-poll, got %+v", cmds)
		}

		ackRaw, _ := json.Marshal(agenthub.RateLimitAckPayload{OK: true, Version: rlPayload.Version, Applied: len(rlPayload.Users)})
		st, body := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", tok, sec, []agenthub.Envelope{
			{ID: "r16-lp-rl-ack", Type: agenthub.MsgRateLimitAck, ServerID: srv.ID, ReplyTo: rlEnv.ID, Payload: ackRaw},
		})
		if st != http.StatusOK {
			t.Fatalf("POST /api/agent/report ratelimit.ack status=%d body=%s", st, string(body))
		}
		waitForCondition(t, 2*time.Second, "HTTP long-poll ratelimit dirty cleared on ack", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID) == 0
		})
	})

	t.Run("pull_skips_outbox_churn_and_clears_on_config_ack", func(t *testing.T) {
		ctx := context.Background()
		repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r16-churn-pull", agenthub.RoleFull, agenthub.CommPull, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r16-churn", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 36202, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		p0 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0", tok, sec)
		if p0.RateLimits == nil {
			t.Fatalf("expected RateLimits in initial pull response, got %+v", p0)
		}

		if err := rt.ServerStore.MarkServerDirty(ctx, srv.ID, "ratelimit", "r16_pull_churn"); err != nil {
			t.Fatal(err)
		}
		if err := rt.ServerStore.MarkServerDirty(ctx, srv.ID, "xray_full", "r16_pull_xray_dirty"); err != nil {
			t.Fatal(err)
		}

		readRLSeq := func() int64 {
			t.Helper()
			var ver int64
			err := repo.DB().QueryRowContext(ctx, `SELECT version FROM ratelimit_version_seq WHERE server_id = ?`, srv.ID).Scan(&ver)
			if err != nil {
				return 0
			}
			return ver
		}
		seqBefore := readRLSeq()

		// Running flushOutbox 3 times on a Pull node MUST NOT bump ratelimit_version_seq or clear dirty.
		for i := 0; i < 3; i++ {
			rt.flushOutbox(ctx, srv.ID)
		}
		seqAfter := readRLSeq()
		if seqAfter != seqBefore {
			t.Fatalf("R16 P3-B BUG: flushOutbox churned Pull ratelimit_version_seq from %d to %d!", seqBefore, seqAfter)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("expected Pull ratelimit dirty retained across flushOutbox, got %d", got)
		}

		// Pull agent fetches updated snapshot via GET /api/agent/config and confirms ratelimit_version.
		p1 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(p0.Version)+"&ratelimit_version="+itoa64(p0.RateLimits.Version), tok, sec)
		if p1.RateLimits == nil || p1.RateLimits.Version <= p0.RateLimits.Version {
			t.Fatalf("expected bumped ratelimit version on Pull fetch, before=%d after=%+v", p0.RateLimits.Version, p1.RateLimits)
		}
		for _, env := range p1.PendingCommands {
			if env.Type == agenthub.MsgRateLimitPush {
				t.Fatalf("R16 P3-B BUG: flushOutbox enqueued unused ratelimit.push command for Pull node: %+v", p1.PendingCommands)
			}
		}
		_ = pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(p0.Version)+"&ratelimit_version="+itoa64(p1.RateLimits.Version), tok, sec)
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 0 {
			t.Fatalf("expected Pull ratelimit dirty cleared after confirming ratelimit_version=%d, got %d", p1.RateLimits.Version, got)
		}
	})
}
