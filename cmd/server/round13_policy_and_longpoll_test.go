package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
)

func TestRound13_C12_03_ScanInboundsOnXrayDisabledReturns403Immediately(t *testing.T) {
	modes := []string{agenthub.CommWS, agenthub.CommHTTP, agenthub.CommPull}
	for _, comm := range modes {
		t.Run("comm_"+comm, func(t *testing.T) {
			_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
			srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r13-scan-"+comm, agenthub.RoleFull, comm, agenthub.XrayDisabled)

			var wsAgent *statefulWSAgent
			if comm == agenthub.CommWS {
				wsAgent = dialStatefulWSAgent(t, ts.URL, srv.ID, tok, sec, agenthub.RoleFull, agenthub.XrayDisabled)
				waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
					return rt.Hub.IsServerConnected(srv.ID)
				})
			}

			start := time.Now()
			st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/inbounds/scan", map[string]any{
				"include_users": true,
				"timeout_sec":   2,
			})
			elapsed := time.Since(start)

			if st != http.StatusForbidden {
				t.Fatalf("C12-03 BUG (%s): POST /inbounds/scan on full+disabled got status=%d after %v (body=%s), want 403 immediately",
					comm, st, elapsed, string(raw))
			}
			if elapsed >= 500*time.Millisecond {
				t.Fatalf("C12-03 BUG (%s): POST /inbounds/scan took %v, want < 500ms", comm, elapsed)
			}

			if wsAgent != nil {
				time.Sleep(50 * time.Millisecond)
				if wsAgent.hasReceived(agenthub.MsgXrayInboundsScan) {
					t.Fatalf("C12-03 BUG (%s): WS agent received forbidden %s frame", comm, agenthub.MsgXrayInboundsScan)
				}
			} else if comm == agenthub.CommHTTP {
				cmds := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=r13-scan", tok, sec)
				for _, env := range cmds {
					if env.Type == agenthub.MsgXrayInboundsScan {
						t.Fatalf("C12-03 BUG (http): queued forbidden %s frame", agenthub.MsgXrayInboundsScan)
					}
				}
			} else {
				resp := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0&boot_id=r13-scan", tok, sec)
				for _, env := range resp.PendingCommands {
					if env.Type == agenthub.MsgXrayInboundsScan {
						t.Fatalf("C12-03 BUG (pull): queued forbidden %s frame", agenthub.MsgXrayInboundsScan)
					}
				}
			}
		})
	}
}

func TestRound13_C12_03_XrayCommandsForbiddenOnXrayDisabledLiveWS(t *testing.T) {
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r13-disabled-ws", agenthub.RoleFull, agenthub.CommWS, agenthub.XrayDisabled)

	agent := dialStatefulWSAgent(t, ts.URL, srv.ID, tok, sec, agenthub.RoleFull, agenthub.XrayDisabled)
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	// 1. xray-mode switch must be rejected with 403.
	st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/xray-mode", map[string]any{
		"target_mode": agenthub.XrayEmbedded,
	})
	if st != http.StatusForbidden {
		t.Errorf("C12-03 BUG: POST /xray-mode on full+disabled got status=%d body=%s, want 403", st, string(raw))
	}

	// 2. ratelimit-push must be rejected with 403.
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/ratelimit-push", map[string]any{
		"version":     1,
		"replace_all": true,
		"users":       []any{},
	})
	if st != http.StatusForbidden {
		t.Errorf("C12-03 BUG: POST /ratelimit-push on full+disabled got status=%d body=%s, want 403", st, string(raw))
	}

	// 3. All xray.* ops.exec operations must be rejected with 403.
	for _, op := range []string{
		agenthub.OpXrayInstall,
		agenthub.OpXrayStart,
		agenthub.OpXrayStop,
		agenthub.OpXrayRestart,
		agenthub.OpXrayUninstall,
	} {
		st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/ops", map[string]any{
			"op": op,
		})
		if st != http.StatusForbidden {
			t.Errorf("C12-03 BUG: POST /ops (%s) on full+disabled got status=%d body=%s, want 403", op, st, string(raw))
		}
	}

	// 4. Positive controls: nginx.reload and agent.upgrade must still succeed on full+disabled.
	for _, op := range []string{agenthub.OpNginxReload, agenthub.OpAgentUpgrade} {
		st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/ops", map[string]any{
			"op": op,
		})
		if st != http.StatusAccepted {
			t.Errorf("expected POST /ops (%s) on full+disabled to return 202, got status=%d body=%s", op, st, string(raw))
		}
	}

	waitForCondition(t, 2*time.Second, "allowed ops delivered over WS", func() bool {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		foundReload, foundUpgrade := false, false
		for _, env := range agent.received {
			switch env.Type {
			case agenthub.MsgXrayModeSwitch, agenthub.MsgRateLimitPush:
				t.Errorf("C12-03 BUG: WS agent received forbidden frame %s", env.Type)
			case agenthub.MsgOpsExec:
				var p agenthub.OpsExecPayload
				_ = json.Unmarshal(env.Payload, &p)
				switch p.Op {
				case agenthub.OpNginxReload:
					foundReload = true
				case agenthub.OpAgentUpgrade:
					foundUpgrade = true
				default:
					t.Errorf("C12-03 BUG: WS agent received forbidden ops.exec op=%q", p.Op)
				}
			}
		}
		return foundReload && foundUpgrade
	})
}

func TestRound13_C12_03_SyncConfigForbiddenWithoutMutatingVersion(t *testing.T) {
	cases := []struct {
		name     string
		role     string
		xrayMode string
		commMode string
	}{
		{name: "monitor_only_disabled", role: agenthub.RoleMonitorOnly, xrayMode: agenthub.XrayDisabled, commMode: agenthub.CommHTTP},
		{name: "lite_landing_disabled", role: agenthub.RoleLiteLanding, xrayMode: agenthub.XrayDisabled, commMode: agenthub.CommHTTP},
		{name: "full_disabled_ws", role: agenthub.RoleFull, xrayMode: agenthub.XrayDisabled, commMode: agenthub.CommWS},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
			srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r13-sync-"+tc.name, tc.role, tc.commMode, tc.xrayMode)

			var wsAgent *statefulWSAgent
			if tc.commMode == agenthub.CommWS {
				wsAgent = dialStatefulWSAgent(t, ts.URL, srv.ID, tok, sec, tc.role, tc.xrayMode)
				waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
					return rt.Hub.IsServerConnected(srv.ID)
				})
			}

			payloads := []map[string]any{
				{"mode": "full", "config_hash": "hash-should-not-persist", "full_config": map[string]any{}},
				{"mode": "full", "full_config": map[string]any{}},
				{"mode": "delta", "delta": map[string]any{}},
			}
			for i, body := range payloads {
				st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/sync-config", body)
				if st != http.StatusForbidden {
					t.Errorf("C12-03 BUG (%s payload %d): POST /sync-config got status=%d body=%s, want 403", tc.name, i, st, string(raw))
				}
			}

			latest, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if latest.ConfigVersion != 0 || latest.LastConfigHash != "" {
				t.Fatalf("C12-03 BUG (%s): servers DB mutated to config_version=%d last_config_hash=%q, want 0 and empty",
					tc.name, latest.ConfigVersion, latest.LastConfigHash)
			}

			if wsAgent != nil {
				time.Sleep(50 * time.Millisecond)
				if wsAgent.hasReceived(agenthub.MsgXrayConfigSync) {
					t.Fatalf("C12-03 BUG (%s): WS agent received forbidden xray.config.sync", tc.name)
				}
			} else {
				cmds := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=r13-sync", tok, sec)
				for _, env := range cmds {
					if env.Type == agenthub.MsgXrayConfigSync {
						t.Fatalf("C12-03 BUG (%s): HTTP agent received forbidden xray.config.sync", tc.name)
					}
				}
			}
		})
	}
}

func TestRound13_R12_01_LongPollReloadsServerOnPromotion(t *testing.T) {
	t.Run("promotion_single_parked_poll_keeps_nginx_deploy", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r13-r12-01-promo-det", agenthub.RoleLiteLanding, agenthub.CommHTTP, agenthub.XrayDisabled)

		cmdsCh := make(chan []agenthub.Envelope, 1)
		go func() {
			cmdsCh <- pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?wait=5&boot_id=r13-p1", tok, sec)
		}()
		time.Sleep(150 * time.Millisecond)

		// Promote server in DB before dispatching nginx.deploy (exact state after PUT commits).
		latest, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		latest.Role = agenthub.RoleFull
		latest.XrayMode = agenthub.XrayEmbedded
		if err := rt.ServerStore.UpdateServer(ctx, latest); err != nil {
			t.Fatal(err)
		}

		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/nginx-deploy", map[string]any{
			"site_id":        "site-r13",
			"domain":         "example.com",
			"config_content": "server {}",
			"reload":         false,
		})
		if st != http.StatusAccepted {
			t.Fatalf("POST /nginx-deploy status=%d body=%s", st, string(raw))
		}

		select {
		case cmds := <-cmdsCh:
			hasNginx := false
			for _, env := range cmds {
				if env.Type == agenthub.MsgNginxDeploy {
					hasNginx = true
				}
			}
			if !hasNginx {
				t.Fatalf("R12-01 BUG: parked long-poll dropped nginx.deploy after promotion; got cmds=%+v", cmds)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for promoted long-poll")
		}
	})

	t.Run("http_put_promote_and_nginx_deploy_zero_loss", func(t *testing.T) {
		_, _, adminTok, _, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r13-r12-01-promo-http", agenthub.RoleLiteLanding, agenthub.CommHTTP, agenthub.XrayDisabled)

		cmdsCh := make(chan []agenthub.Envelope, 1)
		go func() {
			cmdsCh <- pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?wait=5&boot_id=r13-p2", tok, sec)
		}()
		time.Sleep(150 * time.Millisecond)

		start := time.Now()
		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
			"name":      srv.Name,
			"host":      srv.Host,
			"role":      agenthub.RoleFull,
			"comm_mode": agenthub.CommHTTP,
			"xray_mode": agenthub.XrayEmbedded,
		})
		if st != http.StatusOK {
			t.Fatalf("PUT promote status=%d body=%s", st, string(raw))
		}
		st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers/"+itoa64(srv.ID)+"/nginx-deploy", map[string]any{
			"site_id":        "site-r13-http",
			"domain":         "example.com",
			"config_content": "server {}",
			"reload":         false,
		})
		if st != http.StatusAccepted {
			t.Fatalf("POST /nginx-deploy status=%d body=%s", st, string(raw))
		}

		select {
		case cmds := <-cmdsCh:
			if time.Since(start) >= 2*time.Second {
				t.Fatalf("expected long-poll to wake immediately on promote, took %v", time.Since(start))
			}
			hasAck, hasNginx := false, false
			for _, env := range cmds {
				if env.Type == agenthub.MsgAgentRegisterAck {
					var ack agenthub.RegisterAckPayload
					if err := json.Unmarshal(env.Payload, &ack); err != nil {
						t.Fatal(err)
					}
					if ack.Role == agenthub.RoleFull && ack.XrayMode == agenthub.XrayEmbedded {
						hasAck = true
					}
				}
				if env.Type == agenthub.MsgNginxDeploy {
					hasNginx = true
				}
			}
			if !hasNginx {
				// PUT's SyncServerSessionPolicy may wake the parked poll microseconds before POST /nginx-deploy runs.
				cmds2 := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=r13-p2", tok, sec)
				for _, env := range cmds2 {
					if env.Type == agenthub.MsgNginxDeploy {
						hasNginx = true
					}
				}
			}
			if !hasAck || !hasNginx {
				t.Fatalf("R12-01 BUG: missing commands after promotion: hasAck=%v hasNginx=%v cmds=%+v", hasAck, hasNginx, cmds)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for promoted long-poll")
		}
	})
}

func TestRound13_R12_01_LongPollReloadsServerOnDemotion(t *testing.T) {
	_, _, adminTok, _, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r13-r12-01-demote", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)

	cmdsCh := make(chan []agenthub.Envelope, 1)
	go func() {
		cmdsCh <- pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?wait=5&boot_id=r13-d1", tok, sec)
	}()
	time.Sleep(150 * time.Millisecond)

	// Demote via Admin API while long-poll is parked.
	st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
		"name":      srv.Name,
		"host":      srv.Host,
		"role":      agenthub.RoleLiteLanding,
		"comm_mode": agenthub.CommHTTP,
		"xray_mode": agenthub.XrayDisabled,
	})
	if st != http.StatusOK {
		t.Fatalf("PUT demote status=%d body=%s", st, string(raw))
	}
	select {
	case cmds := <-cmdsCh:
		for _, env := range cmds {
			if env.Type == agenthub.MsgNginxDeploy || env.Type == agenthub.MsgXrayConfigSync {
				t.Fatalf("R12-01 BUG: demoted long-poll leaked forbidden command %s", env.Type)
			}
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for demoted long-poll")
	}
}
