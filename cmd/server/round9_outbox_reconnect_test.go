package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func createRound9ForwardChain(t *testing.T, ctx context.Context, p2 *Phase2Runtime, srvID int64, name string, listenPort, targetPort int, autoSync bool) *forward.ChainRecord {
	t.Helper()
	enabled := true
	chain, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name:     name,
		Mode:     "canvas",
		Enabled:  &enabled,
		AutoSync: autoSync,
		Nodes: []forward.CanvasNode{
			{ID: "n1", Type: forward.NodeEntryServer, ServerID: srvID},
			{ID: "n2", Type: forward.NodeExternalTarget, TargetHost: "1.1.1.1", TargetPort: targetPort},
		},
		Edges: []forward.CanvasEdge{
			{ID: "e1", Source: "n1", Target: "n2", Protocol: forward.ProtoTCP, ListenPort: listenPort, TargetPort: targetPort},
		},
	})
	if err != nil {
		t.Fatalf("CreateChain(%s): %v", name, err)
	}
	return chain
}

func TestRound9P1HeartbeatAndRegisterNeverClobberAdminXrayDisabled(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r9-p1-node", agenthub.RoleFull)

	agent := attachAckingWSAgent(t, ts.URL, rt, srv, tok, sec)

	// Admin disables Xray on the connected server.
	st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
		"name":      srv.Name,
		"host":      srv.Host,
		"role":      agenthub.RoleFull,
		"comm_mode": agenthub.CommWS,
		"xray_mode": agenthub.XrayDisabled,
	})
	if st != http.StatusOK {
		t.Fatalf("PUT /api/servers/%d status=%d body=%s", srv.ID, st, string(raw))
	}

	// Connected server must immediately receive agent.register_ack with xray_mode=disabled.
	disableAckEnv := agent.waitFor(t, agenthub.MsgAgentRegisterAck, 3*time.Second)
	var disableAck agenthub.RegisterAckPayload
	if err := json.Unmarshal(disableAckEnv.Payload, &disableAck); err != nil {
		t.Fatalf("decode register_ack: %v", err)
	}
	if disableAck.XrayMode != agenthub.XrayDisabled {
		t.Fatalf("expected agent.register_ack xray_mode=%q, got %q", agenthub.XrayDisabled, disableAck.XrayMode)
	}

	// Agent heartbeat reports runtime embedded + running; must NEVER clobber admin's disabled policy.
	hbRaw, _ := json.Marshal(agenthub.HeartbeatPayload{
		XrayMode:      agenthub.XrayEmbedded,
		XrayRunning:   true,
		ConfigVersion: 99,
		ConfigHash:    "stale-hash",
	})
	if err := agent.writeJSON(agenthub.Envelope{
		ID:        "hb-r9-p1",
		Type:      agenthub.MsgAgentHeartbeat,
		Timestamp: time.Now().UTC().Unix(),
		ServerID:  srv.ID,
		Payload:   hbRaw,
	}); err != nil {
		t.Fatalf("write heartbeat: %v", err)
	}

	// Also send HTTP heartbeat to verify both HTTP response and DB stay disabled.
	httpHBReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/heartbeat", nil)
	_ = httpHBReq
	httpHBStatus, httpHBRaw := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, agenthub.HeartbeatPayload{
		XrayMode:      agenthub.XrayEmbedded,
		XrayRunning:   true,
		ConfigVersion: 99,
		ConfigHash:    "stale-hash",
	})
	if httpHBStatus != http.StatusOK {
		t.Fatalf("HTTP heartbeat status=%d body=%s", httpHBStatus, string(httpHBRaw))
	}
	var httpAck agenthub.RegisterAckPayload
	if err := json.Unmarshal(httpHBRaw, &httpAck); err != nil {
		t.Fatalf("decode HTTP heartbeat ack: %v", err)
	}
	if httpAck.XrayMode != agenthub.XrayDisabled {
		t.Fatalf("HTTP heartbeat ack xray_mode=%q, want %q", httpAck.XrayMode, agenthub.XrayDisabled)
	}

	// Agent sends agent.register reporting embedded; register_ack must return disabled.
	regRaw, _ := json.Marshal(agenthub.RegisterPayload{
		AgentVersion:  "1.0.0",
		XrayVersion:   "25.0.0",
		XrayMode:      agenthub.XrayEmbedded,
		ConfigVersion: 0,
	})
	if err := agent.writeJSON(agenthub.Envelope{
		ID:        "reg-r9-p1",
		Type:      agenthub.MsgAgentRegister,
		Timestamp: time.Now().UTC().Unix(),
		ServerID:  srv.ID,
		Payload:   regRaw,
	}); err != nil {
		t.Fatalf("write register: %v", err)
	}
	ackEnv := agent.waitFor(t, agenthub.MsgAgentRegisterAck, 3*time.Second)
	var ack agenthub.RegisterAckPayload
	if err := json.Unmarshal(ackEnv.Payload, &ack); err != nil {
		t.Fatalf("decode register_ack: %v", err)
	}
	if ack.XrayMode != agenthub.XrayDisabled {
		t.Fatalf("agent.register_ack xray_mode=%q, want %q", ack.XrayMode, agenthub.XrayDisabled)
	}

	latest, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
	if err != nil {
		t.Fatalf("GetServerByID: %v", err)
	}
	if latest.XrayMode != agenthub.XrayDisabled {
		t.Fatalf("DB servers.xray_mode clobbered to %q, want %q", latest.XrayMode, agenthub.XrayDisabled)
	}
	if snap, ok := rt.Hub.GetLiveSnapshot(srv.ID); !ok || snap.XrayMode != agenthub.XrayDisabled {
		t.Fatalf("live snapshot xray_mode=%q (ok=%v), want %q", snap.XrayMode, ok, agenthub.XrayDisabled)
	}
}

func TestRound9P2ReEnableOfflineAndOnlineServerReconcilesCredentialsSyncedAndOutbox(t *testing.T) {
	t.Run("offline_promote", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, _, _ := createWave1Server(t, ts, adminTok, "r9-p2-off", agenthub.RoleFull)

		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-p2-off", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 29101, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}
		pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
			Name: "R9-P2-Off", TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
			Username: "alice", PackageID: pkg.ID,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Demote offline server to monitor_only/disabled -> clears sync rows & converges credentials_synced=true.
		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
			"name": srv.Name, "host": srv.Host, "role": agenthub.RoleMonitorOnly,
			"comm_mode": agenthub.CommWS, "xray_mode": agenthub.XrayDisabled,
		})
		if st != http.StatusOK {
			t.Fatalf("demote status=%d body=%s", st, string(raw))
		}
		upDemoted, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !upDemoted.CredentialsSynced {
			t.Fatalf("precondition: expected credentials_synced=true after demote")
		}

		// Re-enable server while offline.
		st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
			"name": srv.Name, "host": srv.Host, "role": agenthub.RoleFull,
			"comm_mode": agenthub.CommWS, "xray_mode": agenthub.XrayEmbedded,
		})
		if st != http.StatusOK {
			t.Fatalf("promote status=%d body=%s", st, string(raw))
		}

		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'xray_full'`, srv.ID); got != 1 {
			t.Fatalf("expected xray_full dirty row after offline promote, got %d", got)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("expected ratelimit dirty row after offline promote, got %d", got)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM user_package_server_syncs WHERE user_package_id = ? AND server_id = ? AND action = 'upsert' AND state = 'pending'`, up.ID, srv.ID); got != 1 {
			t.Fatalf("expected pending upsert sync row after offline promote, got %d", got)
		}
		upPromoted, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
		if err != nil {
			t.Fatal(err)
		}
		if upPromoted.CredentialsSynced {
			t.Fatalf("expected credentials_synced=false after offline promote of server with active package")
		}
	})

	t.Run("online_promote", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createWave1Server(t, ts, adminTok, "r9-p2-on", agenthub.RoleFull)

		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-p2-on", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 29102, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}
		pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
			Name: "R9-P2-On", TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
			Username: "alice", PackageID: pkg.ID,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Demote while offline, then connect WS agent and promote back to full/embedded.
		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
			"name": srv.Name, "host": srv.Host, "role": agenthub.RoleLiteLanding,
			"comm_mode": agenthub.CommWS, "xray_mode": agenthub.XrayEmbedded,
		})
		if st != http.StatusOK {
			t.Fatalf("demote status=%d body=%s", st, string(raw))
		}
		agent := attachAckingWSAgent(t, ts.URL, rt, srv, tok, sec)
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

		st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
			"name": srv.Name, "host": srv.Host, "role": agenthub.RoleFull,
			"comm_mode": agenthub.CommWS, "xray_mode": agenthub.XrayEmbedded,
		})
		if st != http.StatusOK {
			t.Fatalf("promote status=%d body=%s", st, string(raw))
		}

		waitForCondition(t, 4*time.Second, "online promote converges credentials_synced and dirty rows", func() bool {
			u, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
			if err != nil || !u.CredentialsSynced {
				return false
			}
			dirty := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ?`, srv.ID)
			return dirty == 0
		})
	})
}

func TestRound9P3aOfflineOutboxSurvivesFlushWithoutWipingSQLiteDirtyRows(t *testing.T) {
	t.Run("ws_offline_retains_until_reconnect_ack", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
		srv, tok, sec := createWave1Server(t, ts, adminTok, "r9-p3a-ws", agenthub.RoleFull)

		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-p3a", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 29201, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}
		pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
			Name: "R9-P3a-WS", TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
			Username: "alice", PackageID: pkg.ID,
		}); err != nil {
			t.Fatal(err)
		}
		createRound9ForwardChain(t, ctx, p2, srv.ID, "r9-p3a-fwd", 29210, 8443, false)

		// Trigger config/ratelimit notify while server is offline.
		rt.NotifyServerConfigChanged(ctx, srv.ID)

		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'xray_full'`, srv.ID); got != 1 {
			t.Fatalf("expected xray_full dirty row persisted when offline, got %d", got)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("expected ratelimit dirty row persisted when offline, got %d", got)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, srv.ID); got != 1 {
			t.Fatalf("expected dirty_forward_servers row persisted when offline, got %d", got)
		}

		// Multiple flushes while offline MUST keep all durable outbox rows intact in SQLite!
		rt.flushOutbox(ctx, srv.ID)
		rt.flushOutbox(ctx, srv.ID)
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'xray_full'`, srv.ID); got != 1 {
			t.Fatalf("flushOutbox wiped xray_full dirty row while server offline! got %d", got)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, srv.ID); got != 1 {
			t.Fatalf("flushOutbox wiped ratelimit dirty row while server offline! got %d", got)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, srv.ID); got != 1 {
			t.Fatalf("flushOutbox wiped dirty_forward_servers row while server offline! got %d", got)
		}

		// Now connect WS agent that ACKs xray.config.sync, ratelimit.push, forward.sync, and tunnel.sync.
		agent := attachAckingWSAgent(t, ts.URL, rt, srv, tok, sec)
		go func() {
			for {
				select {
				case env := <-agent.received:
					switch env.Type {
					case agenthub.MsgForwardSync:
						var fwd agenthub.ForwardSyncPayload
						if json.Unmarshal(env.Payload, &fwd) == nil {
							resRaw, _ := json.Marshal(agenthub.ForwardStatusPayload{OK: true, Version: fwd.Version, ActiveEngine: "relay"})
							_ = agent.writeJSON(agenthub.Envelope{
								ID:        "fwd-ack-" + env.ID,
								Type:      agenthub.MsgForwardSyncResult,
								Timestamp: time.Now().UTC().Unix(),
								ServerID:  srv.ID,
								ReplyTo:   env.ID,
								Payload:   resRaw,
							})
						}
					case agenthub.MsgTunnelSync:
						var tun forward.AgentTunnelSyncPayload
						if json.Unmarshal(env.Payload, &tun) == nil {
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
							resRaw, _ := json.Marshal(forward.AgentTunnelSyncResult{
								OK:               true,
								Version:          tun.Version,
								ActiveServers:    activeServers,
								ConnectedClients: connectedClients,
							})
							_ = agent.writeJSON(agenthub.Envelope{
								ID:        "tun-ack-" + env.ID,
								Type:      agenthub.MsgTunnelSyncResult,
								Timestamp: time.Now().UTC().Unix(),
								ServerID:  srv.ID,
								ReplyTo:   env.ID,
								Payload:   resRaw,
							})
						}
					case agenthub.MsgRateLimitPush:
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

		rt.flushOutbox(ctx, srv.ID)
		waitForCondition(t, 4*time.Second, "all dirty markers cleared after WS reconnect + ACK", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ?`, srv.ID) == 0 &&
				countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, srv.ID) == 0
		})
	})

	t.Run("http_and_pull_modes_clear_dirty_on_delivery_and_ack", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)

		// HTTP-mode server.
		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers", map[string]any{
			"name": "r9-p3a-http", "host": "127.0.0.1", "role": agenthub.RoleFull,
			"comm_mode": agenthub.CommHTTP, "xray_mode": agenthub.XrayEmbedded,
		})
		if st != http.StatusCreated {
			t.Fatalf("create http server status=%d body=%s", st, string(raw))
		}
		var httpCreated struct {
			Server     agenthub.ServerRecord `json:"server"`
			AgentToken string                `json:"agent_token"`
			HMACSecret string                `json:"hmac_secret"`
		}
		if err := json.Unmarshal(raw, &httpCreated); err != nil {
			t.Fatal(err)
		}
		httpSrv := httpCreated.Server
		inbHTTP := xraywizard.InboundRecord{
			ServerID: httpSrv.ID, Tag: "vless-http", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 29221, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inbHTTP); err != nil {
			t.Fatal(err)
		}
		createRound9ForwardChain(t, ctx, p2, httpSrv.ID, "r9-http-fwd", 29222, 8443, false)
		rt.NotifyServerConfigChanged(ctx, httpSrv.ID)
		rt.flushOutbox(ctx, httpSrv.ID)
		rt.flushOutbox(ctx, httpSrv.ID)

		// Before polling, dirty rows remain persisted.
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ?`, httpSrv.ID); got != 2 {
			t.Fatalf("HTTP server dirty_sync_servers=%d before poll, want 2", got)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, httpSrv.ID); got != 1 {
			t.Fatalf("HTTP server dirty_forward_servers=%d before poll, want 1", got)
		}

		cmdSt, cmdRaw := getSignedAgent(t, ts.Client(), ts.URL, "/api/agent/commands", httpCreated.AgentToken, httpCreated.HMACSecret)
		if cmdSt != http.StatusOK {
			t.Fatalf("GET /api/agent/commands status=%d body=%s", cmdSt, string(cmdRaw))
		}
		var cmdResp struct {
			Commands []agenthub.Envelope `json:"commands"`
		}
		if err := json.Unmarshal(cmdRaw, &cmdResp); err != nil {
			t.Fatal(err)
		}
		var xrayCfg agenthub.ConfigSyncPayload
		var rlPayload agenthub.RateLimitPushPayload
		var rlEnvID string
		var fwdPayload agenthub.ForwardSyncPayload
		var fwdEnvID string
		xrayCount, rlCount, fwdCount := 0, 0, 0
		for _, env := range cmdResp.Commands {
			switch env.Type {
			case agenthub.MsgXrayConfigSync:
				xrayCount++
				_ = json.Unmarshal(env.Payload, &xrayCfg)
			case agenthub.MsgRateLimitPush:
				rlCount++
				_ = json.Unmarshal(env.Payload, &rlPayload)
				rlEnvID = env.ID
			case agenthub.MsgForwardSync:
				fwdCount++
				_ = json.Unmarshal(env.Payload, &fwdPayload)
				fwdEnvID = env.ID
			}
		}
		if xrayCount != 1 || rlCount != 1 || fwdCount != 1 {
			t.Fatalf("expected coalesced singleton commands xray=1 rl=1 fwd=1, got xray=%d rl=%d fwd=%d", xrayCount, rlCount, fwdCount)
		}
		// R4-03: ratelimit dirty MUST remain retained after HTTP command delivery until agent reports ratelimit.ack.
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, httpSrv.ID); got != 1 {
			t.Fatalf("expected ratelimit dirty retained after HTTP command delivery before ack, got %d", got)
		}

		// Report xray + ratelimit + forward ACKs via POST /api/agent/report.
		nowUnix := time.Now().UTC().Unix()
		xrayResRaw, _ := json.Marshal(agenthub.ConfigSyncResultPayload{OK: true, OpID: xrayCfg.OpID, Version: xrayCfg.Version, ConfigHash: xrayCfg.ConfigHash})
		rlAckRaw, _ := json.Marshal(agenthub.RateLimitAckPayload{OK: true, Version: rlPayload.Version, Applied: len(rlPayload.Users)})
		fwdResRaw, _ := json.Marshal(agenthub.ForwardStatusPayload{OK: true, Version: fwdPayload.Version, ActiveEngine: "relay"})
		repSt, repRaw := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/report", httpCreated.AgentToken, httpCreated.HMACSecret, []agenthub.Envelope{
			{ID: "ack-x", Type: agenthub.MsgXrayConfigSyncResult, Timestamp: nowUnix, ServerID: httpSrv.ID, ReplyTo: xrayCfg.OpID, Payload: xrayResRaw},
			{ID: "ack-rl", Type: agenthub.MsgRateLimitAck, Timestamp: nowUnix, ServerID: httpSrv.ID, ReplyTo: rlEnvID, Payload: rlAckRaw},
			{ID: "ack-f", Type: agenthub.MsgForwardSyncResult, Timestamp: nowUnix, ServerID: httpSrv.ID, ReplyTo: fwdEnvID, Payload: fwdResRaw},
		})
		if repSt != http.StatusOK {
			t.Fatalf("POST /api/agent/report status=%d body=%s", repSt, string(repRaw))
		}
		waitForCondition(t, 3*time.Second, "HTTP xray_full, ratelimit, and forward dirty cleared on ACK", func() bool {
			return countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ?`, httpSrv.ID) == 0 &&
				countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, httpSrv.ID) == 0
		})

		// Pull-mode server.
		st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers", map[string]any{
			"name": "r9-p3a-pull", "host": "127.0.0.1", "role": agenthub.RoleFull,
			"comm_mode": agenthub.CommPull, "xray_mode": agenthub.XrayEmbedded,
		})
		if st != http.StatusCreated {
			t.Fatalf("create pull server status=%d body=%s", st, string(raw))
		}
		var pullCreated struct {
			Server     agenthub.ServerRecord `json:"server"`
			AgentToken string                `json:"agent_token"`
			HMACSecret string                `json:"hmac_secret"`
		}
		if err := json.Unmarshal(raw, &pullCreated); err != nil {
			t.Fatal(err)
		}
		pullSrv := pullCreated.Server
		inbPull := xraywizard.InboundRecord{
			ServerID: pullSrv.ID, Tag: "vless-pull", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 29231, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inbPull); err != nil {
			t.Fatal(err)
		}
		rt.NotifyServerConfigChanged(ctx, pullSrv.ID)
		pullSt, pullRaw := getSignedAgent(t, ts.Client(), ts.URL, "/api/agent/config?version=0", pullCreated.AgentToken, pullCreated.HMACSecret)
		if pullSt != http.StatusOK {
			t.Fatalf("GET /api/agent/config status=%d body=%s", pullSt, string(pullRaw))
		}
		var pullResp agenthub.PullConfigResponse
		if err := json.Unmarshal(pullRaw, &pullResp); err != nil {
			t.Fatal(err)
		}
		if pullResp.RateLimits == nil || !pullResp.RateLimits.ReplaceAll || pullResp.RateLimits.Version <= 0 {
			t.Fatalf("expected PullConfigResponse.RateLimits ReplaceAll=true with positive version, got %+v", pullResp.RateLimits)
		}
		// R4-03: Pull ratelimit dirty MUST remain persisted until follow-up poll confirms ratelimit_version.
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, pullSrv.ID); got != 1 {
			t.Fatalf("expected ratelimit dirty retained after initial Pull delivery before version ack, got %d", got)
		}
		pullAckSt, pullAckRaw := getSignedAgent(t, ts.Client(), ts.URL, "/api/agent/config?version="+itoa64(pullResp.Version)+"&ratelimit_version="+itoa64(pullResp.RateLimits.Version), pullCreated.AgentToken, pullCreated.HMACSecret)
		if pullAckSt != http.StatusOK {
			t.Fatalf("GET /api/agent/config ack status=%d body=%s", pullAckSt, string(pullAckRaw))
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'ratelimit'`, pullSrv.ID); got != 0 {
			t.Fatalf("expected ratelimit dirty cleared after Pull config confirmed ratelimit_version=%d, got %d", pullResp.RateLimits.Version, got)
		}
	})
}

func TestRound9P3bAgentRestartReconnectRestoresXrayRateLimitsAndForwardRelays(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r9-p3b-node", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "vless-p3b", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 29301, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R9-P3b", TrafficLimitBytes: 100000, SpeedLimitMbps: 10, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID,
	}); err != nil {
		t.Fatal(err)
	}
	createRound9ForwardChain(t, ctx, p2, srv.ID, "r9-p3b-fwd", 29310, 8443, false)

	// Reconnect as a cold-booted WS agent with empty in-memory state (ConfigVersion=0, XrayRunning=false).
	agent := attachAckingWSAgent(t, ts.URL, rt, srv, tok, sec)
	regRaw, _ := json.Marshal(agenthub.RegisterPayload{
		AgentVersion:  "1.0.0",
		XrayVersion:   "25.0.0",
		XrayMode:      agenthub.XrayEmbedded,
		ConfigVersion: 0,
	})
	if err := agent.writeJSON(agenthub.Envelope{
		ID:        "reg-cold-boot",
		Type:      agenthub.MsgAgentRegister,
		Timestamp: time.Now().UTC().Unix(),
		ServerID:  srv.ID,
		Payload:   regRaw,
	}); err != nil {
		t.Fatalf("write register: %v", err)
	}

	var sawXray, sawRL, sawFwd bool
	deadline := time.After(5 * time.Second)
	for !(sawXray && sawRL && sawFwd) {
		select {
		case env := <-agent.received:
			switch env.Type {
			case agenthub.MsgXrayConfigSync:
				var p agenthub.ConfigSyncPayload
				if json.Unmarshal(env.Payload, &p) == nil && p.Mode == "full" {
					sawXray = true
				}
			case agenthub.MsgRateLimitPush:
				var p agenthub.RateLimitPushPayload
				if json.Unmarshal(env.Payload, &p) == nil && p.ReplaceAll {
					sawRL = true
				}
			case agenthub.MsgForwardSync:
				var p agenthub.ForwardSyncPayload
				if json.Unmarshal(env.Payload, &p) == nil && len(p.Rules) > 0 {
					sawFwd = true
				}
			}
		case <-deadline:
			t.Fatalf("cold-boot reconnect bootstrap missing frames: xray=%v ratelimit=%v forward=%v", sawXray, sawRL, sawFwd)
		}
	}
}

func TestRound9P4TrafficRepositoryUpdateServerDemoteAndPromoteSettlesBillingState(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, _, _ := createWave1Server(t, ts, adminTok, "r9-p4-node", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "vless-p4", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 29401, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R9-P4", TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	disabled := billing.StatusDisabled
	if _, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{
		Status: &disabled,
	}); err != nil {
		t.Fatal(err)
	}
	if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = ? AND status IN ('pending','dispatched','failed')`, srv.ID); got == 0 {
		t.Fatalf("precondition failed: expected pending revocation on srv=%d", srv.ID)
	}

	// Demote via TrafficRepository.UpdateServer directly!
	stSrv, err := repo.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	stSrv.XrayMode = storage.ServerXrayModeDisabled
	if _, err := repo.UpdateServer(ctx, stSrv); err != nil {
		t.Fatalf("TrafficRepository.UpdateServer(demote): %v", err)
	}
	if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = ? AND status IN ('pending','dispatched','failed')`, srv.ID); got != 0 {
		t.Fatalf("expected 0 unapplied revocations after TrafficRepository.UpdateServer demote, got %d", got)
	}
	if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = ? AND status = ?`, srv.ID, billing.RevocationSuperseded); got == 0 {
		t.Fatalf("expected revocations marked superseded after TrafficRepository.UpdateServer demote")
	}
	if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM user_package_server_syncs WHERE server_id = ?`, srv.ID); got != 0 {
		t.Fatalf("expected 0 sync rows after TrafficRepository.UpdateServer demote, got %d", got)
	}
	upAfterDemote, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !upAfterDemote.CredentialsSynced {
		t.Fatalf("expected credentials_synced=true after TrafficRepository.UpdateServer demote")
	}

	// Re-activate package, then promote back via TrafficRepository.UpdateServer.
	active := billing.StatusActive
	if _, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{
		Status: &active,
	}); err != nil {
		t.Fatal(err)
	}
	stSrv.XrayMode = storage.ServerXrayModeEmbedded
	if _, err := repo.UpdateServer(ctx, stSrv); err != nil {
		t.Fatalf("TrafficRepository.UpdateServer(promote): %v", err)
	}
	if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind IN ('xray_full','ratelimit')`, srv.ID); got != 2 {
		t.Fatalf("expected 2 dirty_sync_servers rows after TrafficRepository.UpdateServer promote, got %d", got)
	}
	if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM user_package_server_syncs WHERE user_package_id = ? AND server_id = ? AND action = 'upsert' AND state = 'pending'`, up.ID, srv.ID); got != 1 {
		t.Fatalf("expected pending upsert sync row after TrafficRepository.UpdateServer promote, got %d", got)
	}
	upAfterPromote, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if upAfterPromote.CredentialsSynced {
		t.Fatalf("expected credentials_synced=false after TrafficRepository.UpdateServer promote")
	}
}

func postSignedAgent(t *testing.T, cli *http.Client, baseURL, path, tok, sec string, body any) (int, []byte) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewReader(raw))
	req.Header = signAgentHTTP(tok, sec, http.MethodPost, path, raw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func getSignedAgent(t *testing.T, cli *http.Client, baseURL, pathWithQuery, tok, sec string) (int, []byte) {
	t.Helper()
	pathOnly := pathWithQuery
	for i := 0; i < len(pathWithQuery); i++ {
		if pathWithQuery[i] == '?' {
			pathOnly = pathWithQuery[:i]
			break
		}
	}
	req, _ := http.NewRequest(http.MethodGet, baseURL+pathWithQuery, nil)
	req.Header = signAgentHTTP(tok, sec, http.MethodGet, pathOnly, nil)
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", pathWithQuery, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}
