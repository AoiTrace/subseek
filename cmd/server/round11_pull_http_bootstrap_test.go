package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func createRound11Server(t *testing.T, tsURL string, cli *http.Client, adminTok, name, role, commMode, xrayMode string) (agenthub.ServerRecord, string, string) {
	t.Helper()
	st, raw := doAdminJSON(t, cli, tsURL, adminTok, http.MethodPost, "/api/servers", map[string]any{
		"name":      name,
		"host":      "127.0.0.1",
		"role":      role,
		"comm_mode": commMode,
		"xray_mode": xrayMode,
	})
	if st != http.StatusCreated {
		t.Fatalf("create server %s status=%d body=%s", name, st, string(raw))
	}
	var created struct {
		Server     agenthub.ServerRecord `json:"server"`
		AgentToken string                `json:"agent_token"`
		HMACSecret string                `json:"hmac_secret"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode created server %s: %v", name, err)
	}
	return created.Server, created.AgentToken, created.HMACSecret
}

func countCmdTypes(cmds []agenthub.Envelope) (xrayCount, rlCount, fwdCount, tunCount int) {
	for _, env := range cmds {
		switch env.Type {
		case agenthub.MsgXrayConfigSync:
			xrayCount++
		case agenthub.MsgRateLimitPush:
			rlCount++
		case agenthub.MsgForwardSync:
			fwdCount++
		case agenthub.MsgTunnelSync:
			tunCount++
		}
	}
	return
}

func ackForwardSync(t *testing.T, cli *http.Client, baseURL, tok, sec string, serverID int64, cmds []agenthub.Envelope) {
	t.Helper()
	var reports []agenthub.Envelope
	nowUnix := time.Now().UTC().Unix()
	stamp := time.Now().UTC().Format("150405.000000000")
	for _, env := range cmds {
		switch env.Type {
		case agenthub.MsgForwardSync:
			var fwd agenthub.ForwardSyncPayload
			if err := json.Unmarshal(env.Payload, &fwd); err != nil {
				t.Fatalf("decode forward.sync payload: %v", err)
			}
			fwdResRaw, _ := json.Marshal(agenthub.ForwardStatusPayload{OK: true, Version: fwd.Version, ActiveEngine: "relay"})
			reports = append(reports, agenthub.Envelope{
				ID:        "r11-fwd-ack-" + stamp + "-" + itoa64(fwd.Version),
				Type:      agenthub.MsgForwardSyncResult,
				Timestamp: nowUnix,
				ServerID:  serverID,
				ReplyTo:   env.ID,
				Payload:   fwdResRaw,
			})
		case agenthub.MsgTunnelSync:
			var tun forward.AgentTunnelSyncPayload
			if err := json.Unmarshal(env.Payload, &tun); err != nil {
				t.Fatalf("decode tunnel.sync payload: %v", err)
			}
			activeServers := make([]string, 0, len(tun.Servers))
			for _, s := range tun.Servers {
				if s.Enabled {
					activeServers = append(activeServers, s.TunnelID)
				}
			}
			connectedClients := make([]string, 0, len(tun.Clients))
			for _, c := range tun.Clients {
				if c.Enabled {
					connectedClients = append(connectedClients, c.TunnelID)
				}
			}
			tunResRaw, _ := json.Marshal(forward.AgentTunnelSyncResult{
				OK:               true,
				Version:          tun.Version,
				ActiveServers:    activeServers,
				ConnectedClients: connectedClients,
			})
			reports = append(reports, agenthub.Envelope{
				ID:        "r11-tun-ack-" + stamp + "-" + itoa64(tun.Version),
				Type:      agenthub.MsgTunnelSyncResult,
				Timestamp: nowUnix,
				ServerID:  serverID,
				ReplyTo:   env.ID,
				Payload:   tunResRaw,
			})
		}
	}
	if len(reports) == 0 {
		t.Fatalf("ackForwardSync: no forward.sync or tunnel.sync commands found for server %d", serverID)
	}
	st, raw := postSignedAgent(t, cli, baseURL, "/api/agent/report", tok, sec, reports)
	if st != http.StatusOK {
		t.Fatalf("POST /api/agent/report forward/tunnel ack status=%d body=%s", st, string(raw))
	}
}

func pollPullConfig(t *testing.T, cli *http.Client, baseURL, pathWithQuery, tok, sec string) agenthub.PullConfigResponse {
	t.Helper()
	st, raw := getSignedAgent(t, cli, baseURL, pathWithQuery, tok, sec)
	if st != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", pathWithQuery, st, string(raw))
	}
	var resp agenthub.PullConfigResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode PullConfigResponse %s: %v", pathWithQuery, err)
	}
	return resp
}

func pollHTTPCommands(t *testing.T, cli *http.Client, baseURL, pathWithQuery, tok, sec string) []agenthub.Envelope {
	t.Helper()
	st, raw := getSignedAgent(t, cli, baseURL, pathWithQuery, tok, sec)
	if st != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", pathWithQuery, st, string(raw))
	}
	var resp struct {
		Commands []agenthub.Envelope `json:"commands"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode commands %s: %v", pathWithQuery, err)
	}
	return resp.Commands
}

func TestRound11_CA10_C01_PullModeRestartRecoversForwardAndTunnel(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)

	fullSrv, fullTok, fullSec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r11-pull-full", agenthub.RoleFull, agenthub.CommPull, agenthub.XrayEmbedded)
	liteSrv, liteTok, liteSec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r11-pull-lite", agenthub.RoleLiteLanding, agenthub.CommPull, agenthub.XrayDisabled)

	inb := xraywizard.InboundRecord{
		ServerID: fullSrv.ID, Tag: "vless-r11-pull", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 31101, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}

	enabled := true
	if _, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name:     "r11-pull-tunnel-chain",
		Mode:     forward.ModeClassic,
		Enabled:  &enabled,
		AutoSync: false,
		Classic: &forward.ClassicForwardSpec{
			EntryServerID:    fullSrv.ID,
			TargetType:       forward.NodeLiteLanding,
			TargetServerID:   liteSrv.ID,
			ListenPort:       31110,
			TargetPort:       1080,
			Protocol:         forward.ProtoTCP,
			UseReverseTunnel: true,
		},
	}); err != nil {
		t.Fatalf("CreateChain: %v", err)
	}

	// 1. Initial boot (boot-1) hydrates forward.sync + tunnel.sync for both full and lite_landing.
	fullResp1 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0&boot_id=boot-1", fullTok, fullSec)
	_, _, fFwd1, fTun1 := countCmdTypes(fullResp1.PendingCommands)
	if fFwd1 != 1 || fTun1 != 1 {
		t.Fatalf("full initial pull expected fwd=1 tun=1, got fwd=%d tun=%d", fFwd1, fTun1)
	}
	liteResp1 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0&boot_id=boot-1", liteTok, liteSec)
	_, _, lFwd1, lTun1 := countCmdTypes(liteResp1.PendingCommands)
	if lFwd1 != 1 || lTun1 != 1 {
		t.Fatalf("lite initial pull expected fwd=1 tun=1, got fwd=%d tun=%d", lFwd1, lTun1)
	}

	// 2. ACKs clear dirty_forward_servers on both servers.
	ackForwardSync(t, ts.Client(), ts.URL, fullTok, fullSec, fullSrv.ID, fullResp1.PendingCommands)
	ackForwardSync(t, ts.Client(), ts.URL, liteTok, liteSec, liteSrv.ID, liteResp1.PendingCommands)
	waitForCondition(t, 3*time.Second, "dirty_forward_servers cleared for both pull servers", func() bool {
		return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id IN (?, ?)`, fullSrv.ID, liteSrv.ID) == 0
	})

	// 3. Steady-state polls with same boot_id return 0 forward.sync / tunnel.sync.
	fullSteady := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(fullResp1.Version)+"&boot_id=boot-1", fullTok, fullSec)
	if _, _, f, tun := countCmdTypes(fullSteady.PendingCommands); f != 0 || tun != 0 {
		t.Fatalf("full steady pull expected fwd=0 tun=0, got fwd=%d tun=%d", f, tun)
	}
	liteSteady := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0&boot_id=boot-1", liteTok, liteSec)
	if _, _, f, tun := countCmdTypes(liteSteady.PendingCommands); f != 0 || tun != 0 {
		t.Fatalf("lite steady pull expected fwd=0 tun=0, got fwd=%d tun=%d", f, tun)
	}

	// 4. Cold-boot restart with new boot_id=boot-2 recovers forward.sync + tunnel.sync on the FIRST poll.
	fullBoot2 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0&boot_id=boot-2", fullTok, fullSec)
	if _, _, f, tun := countCmdTypes(fullBoot2.PendingCommands); f != 1 || tun != 1 {
		t.Fatalf("full boot-2 restart expected fwd=1 tun=1, got fwd=%d tun=%d", f, tun)
	}
	liteBoot2 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0&boot_id=boot-2", liteTok, liteSec)
	if _, _, f, tun := countCmdTypes(liteBoot2.PendingCommands); f != 1 || tun != 1 {
		t.Fatalf("lite boot-2 restart expected fwd=1 tun=1, got fwd=%d tun=%d", f, tun)
	}

	// 5. Legacy restart without boot_id:
	//    - RoleFull: version drops from >0 back to 0.
	//    - RoleLiteLanding: version stays 0, heartbeat UptimeSec drops.
	t.Run("legacy_without_boot_id", func(t *testing.T) {
		legFull, legFullTok, legFullSec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r11-pull-leg-full", agenthub.RoleFull, agenthub.CommPull, agenthub.XrayEmbedded)
		legLite, legLiteTok, legLiteSec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r11-pull-leg-lite", agenthub.RoleLiteLanding, agenthub.CommPull, agenthub.XrayDisabled)

		inbLeg := xraywizard.InboundRecord{
			ServerID: legFull.ID, Tag: "vless-r11-leg", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 31121, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inbLeg); err != nil {
			t.Fatal(err)
		}
		en := true
		if _, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
			Name:     "r11-pull-leg-chain",
			Mode:     forward.ModeClassic,
			Enabled:  &en,
			AutoSync: false,
			Classic: &forward.ClassicForwardSpec{
				EntryServerID:    legFull.ID,
				TargetType:       forward.NodeLiteLanding,
				TargetServerID:   legLite.ID,
				ListenPort:       31130,
				TargetPort:       1080,
				Protocol:         forward.ProtoTCP,
				UseReverseTunnel: true,
			},
		}); err != nil {
			t.Fatalf("CreateChain legacy: %v", err)
		}

		// Initial polls + ACKs.
		f1 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0", legFullTok, legFullSec)
		if _, _, f, tun := countCmdTypes(f1.PendingCommands); f != 1 || tun != 1 {
			t.Fatalf("legacy full initial expected fwd=1 tun=1, got fwd=%d tun=%d", f, tun)
		}
		l1 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0", legLiteTok, legLiteSec)
		if _, _, f, tun := countCmdTypes(l1.PendingCommands); f != 1 || tun != 1 {
			t.Fatalf("legacy lite initial expected fwd=1 tun=1, got fwd=%d tun=%d", f, tun)
		}
		ackForwardSync(t, ts.Client(), ts.URL, legFullTok, legFullSec, legFull.ID, f1.PendingCommands)
		ackForwardSync(t, ts.Client(), ts.URL, legLiteTok, legLiteSec, legLite.ID, l1.PendingCommands)
		waitForCondition(t, 3*time.Second, "legacy dirty cleared", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id IN (?, ?)`, legFull.ID, legLite.ID) == 0
		})

		// Steady state.
		fSteady := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(f1.Version), legFullTok, legFullSec)
		if _, _, f, tun := countCmdTypes(fSteady.PendingCommands); f != 0 || tun != 0 {
			t.Fatalf("legacy full steady expected fwd=0 tun=0, got fwd=%d tun=%d", f, tun)
		}
		st, _ := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", legLiteTok, legLiteSec, map[string]any{
			"uptime_sec":     120,
			"config_version": 0,
		})
		if st != http.StatusOK {
			t.Fatalf("legacy lite steady heartbeat status=%d", st)
		}
		lSteady := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0", legLiteTok, legLiteSec)
		if _, _, f, tun := countCmdTypes(lSteady.PendingCommands); f != 0 || tun != 0 {
			t.Fatalf("legacy lite steady expected fwd=0 tun=0, got fwd=%d tun=%d", f, tun)
		}

		// Legacy restarts.
		fRestart := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0", legFullTok, legFullSec)
		if _, _, f, tun := countCmdTypes(fRestart.PendingCommands); f != 1 || tun != 1 {
			t.Fatalf("legacy full restart (version=0) expected fwd=1 tun=1, got fwd=%d tun=%d", f, tun)
		}
		st, _ = postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", legLiteTok, legLiteSec, map[string]any{
			"uptime_sec":     3,
			"config_version": 0,
		})
		if st != http.StatusOK {
			t.Fatalf("legacy lite restart heartbeat status=%d", st)
		}
		lRestart := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0", legLiteTok, legLiteSec)
		if _, _, f, tun := countCmdTypes(lRestart.PendingCommands); f != 1 || tun != 1 {
			t.Fatalf("legacy lite restart (uptime drop) expected fwd=1 tun=1, got fwd=%d tun=%d", f, tun)
		}
	})
}

func TestRound11_CA10_C02_PullConfigSkipsNonXrayServers(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)

	cases := []struct {
		name     string
		role     string
		xrayMode string
	}{
		{"lite_landing", agenthub.RoleLiteLanding, agenthub.XrayEmbedded},
		{"monitor_only", agenthub.RoleMonitorOnly, agenthub.XrayEmbedded},
		{"full_xray_disabled", agenthub.RoleFull, agenthub.XrayDisabled},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r11-c02-"+tc.name, tc.role, agenthub.CommPull, tc.xrayMode)
			resp := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0", tok, sec)

			if !resp.UpToDate {
				t.Fatalf("expected UpToDate=true for %s, got false", tc.name)
			}
			if resp.Version != 0 {
				t.Fatalf("expected Version=0 for %s, got %d", tc.name, resp.Version)
			}
			if len(resp.Config) != 0 {
				t.Fatalf("expected Config=nil for %s, got %s", tc.name, string(resp.Config))
			}
			if resp.RateLimits != nil {
				t.Fatalf("expected RateLimits=nil for %s, got %+v", tc.name, resp.RateLimits)
			}
			got, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
			if err != nil {
				t.Fatalf("GetServerByID: %v", err)
			}
			if got.ConfigVersion != 0 {
				t.Fatalf("expected DB servers.config_version=0 for %s, got %d", tc.name, got.ConfigVersion)
			}
			if snaps := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM server_compiled_snapshots WHERE server_id = ?`, srv.ID); snaps != 0 {
				t.Fatalf("expected 0 server_compiled_snapshots for %s, got %d", tc.name, snaps)
			}
		})
	}
}

func TestRound11_CA10_R01_HTTPNonXraySteadyStateNoBootstrapStormAndRestartRecovers(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)

	nonXrayCases := []struct {
		name     string
		role     string
		xrayMode string
		port     int
	}{
		{"http_lite_landing", agenthub.RoleLiteLanding, agenthub.XrayEmbedded, 31210},
		{"http_full_disabled", agenthub.RoleFull, agenthub.XrayDisabled, 31211},
	}

	setupNonXrayFwdTarget := func(t *testing.T, name string, role, xrayMode string, port int) (agenthub.ServerRecord, string, string) {
		t.Helper()
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, name, role, agenthub.CommHTTP, xrayMode)
		if role == agenthub.RoleLiteLanding {
			entrySrv, _, _ := createRound11Server(t, ts.URL, ts.Client(), adminTok, name+"-entry", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)
			enabled := true
			if _, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
				Name:     "r11-r01-chain-" + name,
				Mode:     forward.ModeClassic,
				Enabled:  &enabled,
				AutoSync: false,
				Classic: &forward.ClassicForwardSpec{
					EntryServerID:    entrySrv.ID,
					TargetType:       forward.NodeLiteLanding,
					TargetServerID:   srv.ID,
					ListenPort:       port,
					TargetPort:       1080,
					Protocol:         forward.ProtoTCP,
					UseReverseTunnel: true,
				},
			}); err != nil {
				t.Fatalf("CreateChain(%s): %v", name, err)
			}
		} else {
			createRound9ForwardChain(t, ctx, p2, srv.ID, "r11-r01-chain-"+name, port, 8443, false)
		}
		return srv, tok, sec
	}

	for _, tc := range nonXrayCases {
		t.Run(tc.name+"_with_boot_id", func(t *testing.T) {
			srv, tok, sec := setupNonXrayFwdTarget(t, "r11-r01-"+tc.name, tc.role, tc.xrayMode, tc.port)

			// Tick 1: heartbeat + commands immediately delivers forward.sync (fwd=1).
			st, raw := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
				"boot_id":        "h-1",
				"uptime_sec":     10,
				"config_version": 0,
			})
			if st != http.StatusOK {
				t.Fatalf("tick 1 heartbeat status=%d body=%s", st, string(raw))
			}
			cmds1 := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=h-1", tok, sec)
			if x, rl, f, _ := countCmdTypes(cmds1); x != 0 || rl != 0 || f != 1 {
				t.Fatalf("tick 1 expected xray=0 rl=0 fwd=1, got xray=%d rl=%d fwd=%d", x, rl, f)
			}
			ackForwardSync(t, ts.Client(), ts.URL, tok, sec, srv.ID, cmds1)
			waitForCondition(t, 3*time.Second, "dirty_forward_servers cleared", func() bool {
				return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, srv.ID) == 0
			})

			// Ticks 2, 3, 4: steady-state with ConfigVersion=0 and same boot_id must return 0 forward.sync.
			for tick := 2; tick <= 4; tick++ {
				st, raw = postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
					"boot_id":        "h-1",
					"uptime_sec":     tick * 10,
					"config_version": 0,
				})
				if st != http.StatusOK {
					t.Fatalf("tick %d heartbeat status=%d body=%s", tick, st, string(raw))
				}
				cmds := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=h-1", tok, sec)
				if _, _, f, _ := countCmdTypes(cmds); f != 0 {
					t.Fatalf("steady tick %d expected fwd=0, got %d", tick, f)
				}
			}

			// Restart with new boot_id=h-2 on heartbeat; even if /commands omits boot_id, it delivers fwd=1 on Tick 1.
			st, raw = postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
				"boot_id":        "h-2",
				"uptime_sec":     2,
				"config_version": 0,
			})
			if st != http.StatusOK {
				t.Fatalf("restart heartbeat status=%d body=%s", st, string(raw))
			}
			cmdsRestart := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands", tok, sec)
			if _, _, f, _ := countCmdTypes(cmdsRestart); f != 1 {
				t.Fatalf("restart tick 1 expected fwd=1, got %d", f)
			}
		})

		t.Run(tc.name+"_without_boot_id", func(t *testing.T) {
			srv, tok, sec := setupNonXrayFwdTarget(t, "r11-r01-legacy-"+tc.name, tc.role, tc.xrayMode, tc.port+10)

			// Tick 1: delivers fwd=1.
			postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
				"uptime_sec":     10,
				"config_version": 0,
			})
			cmds1 := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands", tok, sec)
			if _, _, f, _ := countCmdTypes(cmds1); f != 1 {
				t.Fatalf("legacy tick 1 expected fwd=1, got %d", f)
			}
			ackForwardSync(t, ts.Client(), ts.URL, tok, sec, srv.ID, cmds1)
			waitForCondition(t, 3*time.Second, "legacy dirty_forward_servers cleared", func() bool {
				return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, srv.ID) == 0
			})

			// Ticks 2, 3, 4: ConfigVersion=0 with increasing uptime_sec must NOT re-fire bootstrap.
			for tick := 2; tick <= 4; tick++ {
				postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
					"uptime_sec":     tick * 10,
					"config_version": 0,
				})
				cmds := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands", tok, sec)
				if _, _, f, _ := countCmdTypes(cmds); f != 0 {
					t.Fatalf("legacy steady tick %d expected fwd=0, got %d", tick, f)
				}
			}

			// Wait briefly to confirm async OnAgentRegister didn't enqueue a delayed forward.sync storm.
			time.Sleep(100 * time.Millisecond)
			cmdsAfter := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands", tok, sec)
			if _, _, f, _ := countCmdTypes(cmdsAfter); f != 0 {
				t.Fatalf("delayed storm check expected fwd=0, got %d", f)
			}
		})
	}

	t.Run("http_full_active_restart_coalesces_on_tick1", func(t *testing.T) {
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r11-r01-full", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r11-http", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 31250, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}
		pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
			Name: "R11-HTTP-Full", TrafficLimitBytes: 100000, SpeedLimitMbps: 10, BindAllNodes: true, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
			Username: "alice", PackageID: pkg.ID,
		}); err != nil {
			t.Fatal(err)
		}
		createRound9ForwardChain(t, ctx, p2, srv.ID, "r11-r01-full-chain", 31251, 8443, false)

		// Tick 1 (cold boot xf-1): synchronously delivers coalesced xray=1, rl=1, fwd=1.
		postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
			"boot_id":        "xf-1",
			"uptime_sec":     5,
			"config_version": 0,
		})
		cmds1 := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=xf-1", tok, sec)
		x1, rl1, f1, _ := countCmdTypes(cmds1)
		if x1 != 1 || rl1 != 1 || f1 != 1 {
			t.Fatalf("full HTTP tick 1 expected xray=1 rl=1 fwd=1, got xray=%d rl=%d fwd=%d", x1, rl1, f1)
		}
		var xrayCfg agenthub.ConfigSyncPayload
		var rlPayload agenthub.RateLimitPushPayload
		var rlEnvID string
		var fwdPayload agenthub.ForwardSyncPayload
		var fwdEnvID string
		var tunPayloads []struct {
			envID   string
			payload forward.AgentTunnelSyncPayload
		}
		for _, env := range cmds1 {
			switch env.Type {
			case agenthub.MsgXrayConfigSync:
				_ = json.Unmarshal(env.Payload, &xrayCfg)
			case agenthub.MsgRateLimitPush:
				_ = json.Unmarshal(env.Payload, &rlPayload)
				rlEnvID = env.ID
			case agenthub.MsgForwardSync:
				_ = json.Unmarshal(env.Payload, &fwdPayload)
				fwdEnvID = env.ID
			case agenthub.MsgTunnelSync:
				var tun forward.AgentTunnelSyncPayload
				_ = json.Unmarshal(env.Payload, &tun)
				tunPayloads = append(tunPayloads, struct {
					envID   string
					payload forward.AgentTunnelSyncPayload
				}{envID: env.ID, payload: tun})
			}
		}
		nowUnix := time.Now().UTC().Unix()
		xrayResRaw, _ := json.Marshal(agenthub.ConfigSyncResultPayload{OK: true, OpID: xrayCfg.OpID, Version: xrayCfg.Version, ConfigHash: xrayCfg.ConfigHash})
		rlAckRaw, _ := json.Marshal(agenthub.RateLimitAckPayload{OK: true, Version: rlPayload.Version, Applied: len(rlPayload.Users)})
		fwdResRaw, _ := json.Marshal(agenthub.ForwardStatusPayload{OK: true, Version: fwdPayload.Version, ActiveEngine: "relay"})
		reports := []agenthub.Envelope{
			{ID: "r11-x-ack", Type: agenthub.MsgXrayConfigSyncResult, Timestamp: nowUnix, ServerID: srv.ID, ReplyTo: xrayCfg.OpID, Payload: xrayResRaw},
			{ID: "r11-rl-ack", Type: agenthub.MsgRateLimitAck, Timestamp: nowUnix, ServerID: srv.ID, ReplyTo: rlEnvID, Payload: rlAckRaw},
			{ID: "r11-f-ack", Type: agenthub.MsgForwardSyncResult, Timestamp: nowUnix, ServerID: srv.ID, ReplyTo: fwdEnvID, Payload: fwdResRaw},
		}
		for _, tp := range tunPayloads {
			activeServers := make([]string, 0, len(tp.payload.Servers))
			for _, s := range tp.payload.Servers {
				if s.Enabled {
					activeServers = append(activeServers, s.TunnelID)
				}
			}
			connectedClients := make([]string, 0, len(tp.payload.Clients))
			for _, c := range tp.payload.Clients {
				if c.Enabled {
					connectedClients = append(connectedClients, c.TunnelID)
				}
			}
			tunResRaw, _ := json.Marshal(forward.AgentTunnelSyncResult{
				OK:               true,
				Version:          tp.payload.Version,
				ActiveServers:    activeServers,
				ConnectedClients: connectedClients,
			})
			reports = append(reports, agenthub.Envelope{
				ID: "r11-t-ack-" + tp.envID, Type: agenthub.MsgTunnelSyncResult, Timestamp: nowUnix, ServerID: srv.ID, ReplyTo: tp.envID, Payload: tunResRaw,
			})
		}
		st, raw := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", tok, sec, reports)
		if st != http.StatusOK {
			t.Fatalf("ack report status=%d body=%s", st, string(raw))
		}
		waitForCondition(t, 3*time.Second, "full HTTP dirty rows cleared", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ?`, srv.ID) == 0 &&
				countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, srv.ID) == 0
		})

		// Tick 2 steady-state returns 0 commands.
		postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
			"boot_id":        "xf-1",
			"uptime_sec":     20,
			"config_version": xrayCfg.Version,
			"xray_running":   true,
			"config_hash":    xrayCfg.ConfigHash,
		})
		cmds2 := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=xf-1", tok, sec)
		if x, rl, f, _ := countCmdTypes(cmds2); x != 0 || rl != 0 || f != 0 {
			t.Fatalf("full HTTP steady tick 2 expected 0 cmds, got xray=%d rl=%d fwd=%d", x, rl, f)
		}

		// Cold-boot restart (boot_id=xf-2) immediately delivers coalesced xray=1, rl=1, fwd=1 on Tick 1.
		postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
			"boot_id":        "xf-2",
			"uptime_sec":     1,
			"config_version": 0,
		})
		cmdsRestart := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=xf-2", tok, sec)
		xr, rlr, fr, _ := countCmdTypes(cmdsRestart)
		if xr != 1 || rlr != 1 || fr != 1 {
			t.Fatalf("full HTTP restart tick 1 expected xray=1 rl=1 fwd=1, got xray=%d rl=%d fwd=%d", xr, rlr, fr)
		}
	})
}

func TestRound11_StoppedXrayRecoveryHTTPAndPull(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)

	t.Run("http_steady_state_restarts_stopped_xray", func(t *testing.T) {
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r11-stop-http", agenthub.RoleFull, agenthub.CommHTTP, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r11-stop-http", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 31301, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		// Initial boot + ACK clears dirty rows.
		postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
			"boot_id":        "stop-h1",
			"uptime_sec":     5,
			"config_version": 0,
		})
		cmds1 := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=stop-h1", tok, sec)
		var xrayCfg agenthub.ConfigSyncPayload
		for _, env := range cmds1 {
			if env.Type == agenthub.MsgXrayConfigSync {
				_ = json.Unmarshal(env.Payload, &xrayCfg)
			}
		}
		if xrayCfg.Version <= 0 {
			t.Fatalf("expected initial xray.config.sync, got %+v", cmds1)
		}
		xrayResRaw, _ := json.Marshal(agenthub.ConfigSyncResultPayload{OK: true, OpID: xrayCfg.OpID, Version: xrayCfg.Version, ConfigHash: xrayCfg.ConfigHash})
		st, raw := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", tok, sec, []agenthub.Envelope{
			{ID: "r11-stop-x-ack", Type: agenthub.MsgXrayConfigSyncResult, Timestamp: time.Now().UTC().Unix(), ServerID: srv.ID, ReplyTo: xrayCfg.OpID, Payload: xrayResRaw},
		})
		if st != http.StatusOK {
			t.Fatalf("ack status=%d body=%s", st, string(raw))
		}
		waitForCondition(t, 3*time.Second, "xray_full dirty cleared", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'xray_full'`, srv.ID) == 0
		})

		// Healthy steady state (same boot_id, xray_running=true): 0 commands.
		postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
			"boot_id":        "stop-h1",
			"uptime_sec":     20,
			"config_version": xrayCfg.Version,
			"config_hash":    xrayCfg.ConfigHash,
			"xray_running":   true,
		})
		cmdsHealthy := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=stop-h1", tok, sec)
		if x, _, _, _ := countCmdTypes(cmdsHealthy); x != 0 {
			t.Fatalf("healthy HTTP steady state expected xray=0, got %d", x)
		}

		// Xray process dies while agent stays alive (same boot_id, dirty empty, config_version==ver, xray_running=false).
		postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, map[string]any{
			"boot_id":        "stop-h1",
			"uptime_sec":     35,
			"config_version": xrayCfg.Version,
			"config_hash":    xrayCfg.ConfigHash,
			"xray_running":   false,
		})
		cmdsRestart := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=stop-h1", tok, sec)
		xr, _, _, _ := countCmdTypes(cmdsRestart)
		if xr != 1 {
			t.Fatalf("stopped Xray HTTP steady state expected xray=1, got %d (cmds=%+v)", xr, cmdsRestart)
		}
		var restartPayload agenthub.ConfigSyncPayload
		for _, env := range cmdsRestart {
			if env.Type == agenthub.MsgXrayConfigSync {
				_ = json.Unmarshal(env.Payload, &restartPayload)
			}
		}
		if restartPayload.Mode != "full" {
			t.Fatalf("expected full xray.config.sync to restart stopped Xray, got mode=%q", restartPayload.Mode)
		}
	})

	t.Run("pull_steady_state_restarts_stopped_xray", func(t *testing.T) {
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r11-stop-pull", agenthub.RoleFull, agenthub.CommPull, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r11-stop-pull", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 31302, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		// Initial pull receives version + full config.
		p1 := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0&boot_id=stop-p1", tok, sec)
		if p1.UpToDate || p1.Version <= 0 || len(p1.Config) == 0 {
			t.Fatalf("expected initial pull config, got up_to_date=%v ver=%d cfgLen=%d", p1.UpToDate, p1.Version, len(p1.Config))
		}
		ver := itoa64(p1.Version)

		// Unreported xray_running at version==ver -> UpToDate: true, Config: nil.
		pUnreported := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+ver+"&boot_id=stop-p1", tok, sec)
		if !pUnreported.UpToDate || len(pUnreported.Config) != 0 {
			t.Fatalf("unreported xray_running expected UpToDate=true Config=nil, got up_to_date=%v cfgLen=%d", pUnreported.UpToDate, len(pUnreported.Config))
		}

		// Healthy xray_running=true -> UpToDate: true, Config: nil.
		pHealthy := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+ver+"&boot_id=stop-p1&xray_running=true", tok, sec)
		if !pHealthy.UpToDate || len(pHealthy.Config) != 0 {
			t.Fatalf("xray_running=true expected UpToDate=true Config=nil, got up_to_date=%v cfgLen=%d", pHealthy.UpToDate, len(pHealthy.Config))
		}

		// Query reports xray_running=false -> UpToDate: false with non-empty Config to restart Xray.
		pStopped := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+ver+"&boot_id=stop-p1&xray_running=false", tok, sec)
		if pStopped.UpToDate || len(pStopped.Config) == 0 {
			t.Fatalf("xray_running=false query expected UpToDate=false with Config, got up_to_date=%v cfgLen=%d", pStopped.UpToDate, len(pStopped.Config))
		}

		// Recover to running=true, then verify pull-report heartbeat with xray_running=false also triggers restart on next poll without query flag.
		pRecovered := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+ver+"&boot_id=stop-p1&xray_running=true", tok, sec)
		if !pRecovered.UpToDate || len(pRecovered.Config) != 0 {
			t.Fatalf("recovered xray_running=true expected UpToDate=true Config=nil, got up_to_date=%v cfgLen=%d", pRecovered.UpToDate, len(pRecovered.Config))
		}
		hbRaw, _ := json.Marshal(map[string]any{
			"boot_id":        "stop-p1",
			"uptime_sec":     40,
			"config_version": p1.Version,
			"xray_running":   false,
		})
		st, raw := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/pull-report", tok, sec, []agenthub.Envelope{
			{ID: "r11-pull-hb-stopped", Type: agenthub.MsgAgentHeartbeat, Timestamp: time.Now().UTC().Unix(), ServerID: srv.ID, Payload: hbRaw},
		})
		if st != http.StatusOK {
			t.Fatalf("POST /api/agent/pull-report heartbeat status=%d body=%s", st, string(raw))
		}
		pHBStopped := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version="+ver+"&boot_id=stop-p1", tok, sec)
		if pHBStopped.UpToDate || len(pHBStopped.Config) == 0 {
			t.Fatalf("heartbeat xray_running=false expected UpToDate=false with Config, got up_to_date=%v cfgLen=%d", pHBStopped.UpToDate, len(pHBStopped.Config))
		}
	})
}
