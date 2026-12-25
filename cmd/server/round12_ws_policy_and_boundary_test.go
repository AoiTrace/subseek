package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	"github.com/gorilla/websocket"
)

// statefulWSAgent models a realistic subseek-agent enforcing role and xray_mode policies:
//   - Only transitions policy on agent.register_ack (ignores ops.exec xray.stop for ModeDisabled).
//   - Entering !full or xray_mode=="disabled" stops Xray and clears active credentials.
//   - Rejects xray.config.sync with {OK:false, Error:"forbidden / disabled"} while disabled.
type statefulWSAgent struct {
	conn     *websocket.Conn
	serverID int64

	mu             sync.Mutex
	role           string
	xrayMode       string
	xrayRunning    bool
	configVersion  int64
	configHash     string
	activeUsers    map[string]bool
	syncRejections int
	ackCount       int
	events         []string
	received       []agenthub.Envelope
	closed         chan struct{}
}

func dialStatefulWSAgent(t *testing.T, wsBaseURL string, srvID int64, token, secret, initRole, initXrayMode string) *statefulWSAgent {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(wsBaseURL, "http") + "/api/agent/ws"
	hdr := signAgentHTTP(token, secret, http.MethodGet, "/api/agent/ws", nil)
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("WS dial failed (http=%d): %v", code, err)
	}
	a := &statefulWSAgent{
		conn:        conn,
		serverID:    srvID,
		role:        initRole,
		xrayMode:    initXrayMode,
		activeUsers: make(map[string]bool),
		closed:      make(chan struct{}),
	}
	go a.readLoop()
	t.Cleanup(func() {
		_ = conn.Close()
		<-a.closed
	})
	return a
}

func (a *statefulWSAgent) allowsXrayLocked() bool {
	return a.role == agenthub.RoleFull && a.xrayMode != agenthub.XrayDisabled
}

func extractUsersFromFullConfig(raw json.RawMessage) map[string]bool {
	users := make(map[string]bool)
	if len(raw) == 0 {
		return users
	}
	var cfg struct {
		Inbounds []struct {
			Settings struct {
				Clients []struct {
					Email string `json:"email"`
				} `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return users
	}
	for _, inb := range cfg.Inbounds {
		for _, c := range inb.Settings.Clients {
			if e := strings.TrimSpace(c.Email); e != "" {
				users[e] = true
			}
		}
	}
	return users
}

func (a *statefulWSAgent) readLoop() {
	defer close(a.closed)
	for {
		_, data, err := a.conn.ReadMessage()
		if err != nil {
			return
		}
		var env agenthub.Envelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		switch env.Type {
		case agenthub.MsgAgentRegisterAck:
			var ack agenthub.RegisterAckPayload
			if json.Unmarshal(env.Payload, &ack) == nil {
				a.mu.Lock()
				a.role = ack.Role
				a.xrayMode = ack.XrayMode
				a.ackCount++
				a.events = append(a.events, fmt.Sprintf("register_ack:%s:%s", ack.Role, ack.XrayMode))
				if !a.allowsXrayLocked() {
					a.xrayRunning = false
					a.configVersion = 0
					a.configHash = ""
					a.activeUsers = make(map[string]bool)
				}
				a.received = append(a.received, env)
				a.mu.Unlock()
			}
		case agenthub.MsgXrayConfigSync:
			var p agenthub.ConfigSyncPayload
			_ = json.Unmarshal(env.Payload, &p)
			var res agenthub.ConfigSyncResultPayload
			a.mu.Lock()
			if !a.allowsXrayLocked() {
				a.syncRejections++
				a.events = append(a.events, fmt.Sprintf("config_sync_rejected:%s:%s", a.role, a.xrayMode))
				res = agenthub.ConfigSyncResultPayload{
					OK:    false,
					OpID:  p.OpID,
					Error: "forbidden / disabled",
				}
			} else {
				a.events = append(a.events, fmt.Sprintf("config_sync:%d", p.Version))
				if p.Mode == "full" {
					a.activeUsers = extractUsersFromFullConfig(p.FullConfig)
				}
				a.xrayRunning = true
				a.configVersion = p.Version
				a.configHash = p.ConfigHash
				res = agenthub.ConfigSyncResultPayload{
					OK:         true,
					OpID:       p.OpID,
					Version:    p.Version,
					ConfigHash: p.ConfigHash,
				}
			}
			a.received = append(a.received, env)
			a.mu.Unlock()
			raw, _ := json.Marshal(res)
			_ = a.writeJSON(agenthub.Envelope{
				ID:        fmt.Sprintf("r12-reply-%d", time.Now().UnixNano()),
				Type:      agenthub.MsgXrayConfigSyncResult,
				Timestamp: time.Now().UTC().Unix(),
				ServerID:  a.serverID,
				ReplyTo:   env.ID,
				Payload:   raw,
			})
		default:
			a.mu.Lock()
			a.received = append(a.received, env)
			a.mu.Unlock()
		}
	}
}

func (a *statefulWSAgent) writeJSON(v any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conn.WriteJSON(v)
}

func (a *statefulWSAgent) snapshot() (role, xrayMode string, running bool, users map[string]bool, ver int64, hash string, acks, rejections int, events []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	u := make(map[string]bool, len(a.activeUsers))
	for k, v := range a.activeUsers {
		u[k] = v
	}
	ev := append([]string(nil), a.events...)
	return a.role, a.xrayMode, a.xrayRunning, u, a.configVersion, a.configHash, a.ackCount, a.syncRejections, ev
}

func (a *statefulWSAgent) hasReceived(msgType string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.received {
		if e.Type == msgType {
			return true
		}
	}
	return false
}

func hasUserEmailContaining(users map[string]bool, needle string) bool {
	for e := range users {
		if strings.Contains(e, needle) {
			return true
		}
	}
	return false
}

func setupRound12ServerWithAlice(t *testing.T, rt *SubseekRuntime, tsURL string, cli *http.Client, adminTok, name string, port int) (agenthub.ServerRecord, string, string, billing.UserPackage) {
	t.Helper()
	ctx := context.Background()
	srv, tok, sec := createRound11Server(t, tsURL, cli, adminTok, name, agenthub.RoleFull, agenthub.CommWS, agenthub.XrayEmbedded)
	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "vless-" + name, Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: port, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "Pkg-" + name, TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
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
	return srv, tok, sec, up
}

func TestRound12_C11_01_LiveWSDemotionStopsXrayAndClearsCredentials(t *testing.T) {
	cases := []struct {
		name         string
		targetRole   string
		targetXray   string
		directStore  bool
		wantSnapRole string
		wantSnapXray string
		port         int
	}{
		{
			name:         "http_demote_to_lite_landing",
			targetRole:   agenthub.RoleLiteLanding,
			targetXray:   agenthub.XrayEmbedded,
			wantSnapRole: agenthub.RoleLiteLanding,
			wantSnapXray: agenthub.XrayEmbedded,
			port:         32101,
		},
		{
			name:         "http_demote_to_xray_disabled",
			targetRole:   agenthub.RoleFull,
			targetXray:   agenthub.XrayDisabled,
			wantSnapRole: agenthub.RoleFull,
			wantSnapXray: agenthub.XrayDisabled,
			port:         32102,
		},
		{
			name:         "direct_store_demote_heartbeat_self_heal",
			targetRole:   agenthub.RoleLiteLanding,
			targetXray:   agenthub.XrayEmbedded,
			directStore:  true,
			wantSnapRole: agenthub.RoleLiteLanding,
			wantSnapXray: agenthub.XrayEmbedded,
			port:         32103,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
			srv, tok, sec, up := setupRound12ServerWithAlice(t, rt, ts.URL, ts.Client(), adminTok, "r12-c11-01-"+tc.name, tc.port)

			agent := dialStatefulWSAgent(t, ts.URL, srv.ID, tok, sec, agenthub.RoleFull, agenthub.XrayEmbedded)
			waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
				return rt.Hub.IsServerConnected(srv.ID)
			})
			rt.NotifyServerConfigChanged(ctx, srv.ID)
			waitForCondition(t, 3*time.Second, "initial xray running with alice", func() bool {
				_, _, running, users, _, _, _, _, _ := agent.snapshot()
				return running && hasUserEmailContaining(users, up.CredentialEmail)
			})
			_, _, _, _, ver, hash, _, _, _ := agent.snapshot()

			if tc.directStore {
				latest, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
				if err != nil {
					t.Fatal(err)
				}
				latest.Role = tc.targetRole
				latest.XrayMode = tc.targetXray
				if err := rt.ServerStore.UpdateServer(ctx, latest); err != nil {
					t.Fatal(err)
				}
				hbRaw, _ := json.Marshal(agenthub.HeartbeatPayload{
					XrayMode:      agenthub.XrayEmbedded,
					XrayRunning:   true,
					ConfigVersion: ver,
					ConfigHash:    hash,
				})
				if err := agent.writeJSON(agenthub.Envelope{
					ID:        "hb-c11-01-" + tc.name,
					Type:      agenthub.MsgAgentHeartbeat,
					Timestamp: time.Now().UTC().Unix(),
					ServerID:  srv.ID,
					Payload:   hbRaw,
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
					"name":      srv.Name,
					"host":      srv.Host,
					"role":      tc.targetRole,
					"comm_mode": agenthub.CommWS,
					"xray_mode": tc.targetXray,
				})
				if st != http.StatusOK {
					t.Fatalf("PUT /api/servers/%d status=%d body=%s", srv.ID, st, string(raw))
				}
			}

			waitForCondition(t, 2*time.Second, "demoted WS agent receives register_ack and disables Xray", func() bool {
				role, xm, running, users, _, _, acks, _, _ := agent.snapshot()
				return acks >= 1 && role == tc.targetRole && xm == tc.targetXray && !running && len(users) == 0
			})

			snap, ok := rt.Hub.GetLiveSnapshot(srv.ID)
			if !ok {
				t.Fatalf("expected live snapshot for server %d", srv.ID)
			}
			if snap.Role != tc.wantSnapRole || snap.XrayMode != tc.wantSnapXray {
				t.Fatalf("live snapshot policy got role=%q xray_mode=%q, want role=%q xray_mode=%q",
					snap.Role, snap.XrayMode, tc.wantSnapRole, tc.wantSnapXray)
			}
		})
	}
}

func TestRound12_C11_02_LiveWSPromotionAcksBeforeConfigSyncNoRejections(t *testing.T) {
	cases := []struct {
		name        string
		demoteRole  string
		demoteXray  string
		directStore bool
		port        int
	}{
		{
			name:       "http_promote_from_lite_landing",
			demoteRole: agenthub.RoleLiteLanding,
			demoteXray: agenthub.XrayEmbedded,
			port:       32201,
		},
		{
			name:       "http_promote_from_xray_disabled",
			demoteRole: agenthub.RoleFull,
			demoteXray: agenthub.XrayDisabled,
			port:       32202,
		},
		{
			name:        "direct_store_promote_heartbeat_self_heal",
			demoteRole:  agenthub.RoleLiteLanding,
			demoteXray:  agenthub.XrayEmbedded,
			directStore: true,
			port:        32203,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
			srv, tok, sec, up := setupRound12ServerWithAlice(t, rt, ts.URL, ts.Client(), adminTok, "r12-c11-02-"+tc.name, tc.port)

			// Demote while offline so the agent starts in ModeDisabled.
			st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
				"name":      srv.Name,
				"host":      srv.Host,
				"role":      tc.demoteRole,
				"comm_mode": agenthub.CommWS,
				"xray_mode": tc.demoteXray,
			})
			if st != http.StatusOK {
				t.Fatalf("demote status=%d body=%s", st, string(raw))
			}

			agent := dialStatefulWSAgent(t, ts.URL, srv.ID, tok, sec, tc.demoteRole, agenthub.XrayDisabled)
			waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
				return rt.Hub.IsServerConnected(srv.ID)
			})

			if tc.directStore {
				latest, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
				if err != nil {
					t.Fatal(err)
				}
				latest.Role = agenthub.RoleFull
				latest.XrayMode = agenthub.XrayEmbedded
				if err := rt.ServerStore.UpdateServer(ctx, latest); err != nil {
					t.Fatal(err)
				}
				hbRaw, _ := json.Marshal(agenthub.HeartbeatPayload{
					XrayMode:      agenthub.XrayDisabled,
					XrayRunning:   false,
					ConfigVersion: 0,
				})
				if err := agent.writeJSON(agenthub.Envelope{
					ID:        "hb-c11-02-" + tc.name,
					Type:      agenthub.MsgAgentHeartbeat,
					Timestamp: time.Now().UTC().Unix(),
					ServerID:  srv.ID,
					Payload:   hbRaw,
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
					"name":      srv.Name,
					"host":      srv.Host,
					"role":      agenthub.RoleFull,
					"comm_mode": agenthub.CommWS,
					"xray_mode": agenthub.XrayEmbedded,
				})
				if st != http.StatusOK {
					t.Fatalf("promote status=%d body=%s", st, string(raw))
				}
			}

			waitForCondition(t, 3*time.Second, "promoted agent accepts sync with alice and clears dirty", func() bool {
				role, xm, running, users, _, _, acks, rejections, events := agent.snapshot()
				if rejections > 0 {
					t.Fatalf("unexpected xray.config.sync rejections (%d); events=%v", rejections, events)
				}
				if acks < 1 || role != agenthub.RoleFull || xm != agenthub.XrayEmbedded || !running || !hasUserEmailContaining(users, up.CredentialEmail) {
					return false
				}
				dirtyCnt := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'xray_full'`, srv.ID)
				upNow, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
				return err == nil && dirtyCnt == 0 && upNow.CredentialsSynced
			})

			_, _, _, _, _, _, _, rejections, events := agent.snapshot()
			if rejections != 0 {
				t.Fatalf("expected 0 rejections, got %d; events=%v", rejections, events)
			}
			ackIdx, syncIdx := -1, -1
			for i, ev := range events {
				if ackIdx == -1 && strings.HasPrefix(ev, "register_ack:full:embedded") {
					ackIdx = i
				}
				if syncIdx == -1 && strings.HasPrefix(ev, "config_sync:") {
					syncIdx = i
				}
			}
			if ackIdx == -1 || syncIdx == -1 || ackIdx >= syncIdx {
				t.Fatalf("expected register_ack strictly before config_sync, events=%v", events)
			}
		})
	}
}

func TestRound12_C11_02_HTTPModePolicySyncQueuesAckAheadOfConfigSync(t *testing.T) {
	assertSinglePromotedAckBeforeSync := func(t *testing.T, cmds []agenthub.Envelope) {
		t.Helper()
		ackIdx, syncIdx, ackCount := -1, -1, 0
		for i, env := range cmds {
			if env.Type == agenthub.MsgAgentRegisterAck {
				ackCount++
				var ack agenthub.RegisterAckPayload
				if err := json.Unmarshal(env.Payload, &ack); err != nil {
					t.Fatal(err)
				}
				if ack.Role == agenthub.RoleFull && ack.XrayMode == agenthub.XrayEmbedded {
					ackIdx = i
				}
			}
			if env.Type == agenthub.MsgXrayConfigSync && syncIdx == -1 {
				syncIdx = i
			}
		}
		if ackCount != 1 {
			t.Fatalf("expected exactly 1 coalesced register_ack in HTTP commands, got %d (%+v)", ackCount, cmds)
		}
		if ackIdx == -1 || syncIdx == -1 || ackIdx >= syncIdx {
			t.Fatalf("expected promoted register_ack strictly before xray.config.sync in HTTP commands, ackIdx=%d syncIdx=%d", ackIdx, syncIdx)
		}
	}

	t.Run("coalesced_before_poll", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r12-http-coal", agenthub.RoleLiteLanding, agenthub.CommHTTP, agenthub.XrayDisabled)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r12-http-coal", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 32210, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		// Multiple policy updates before poll completes: only 1 latest register_ack sits ahead of xray.config.sync.
		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
			"name": srv.Name, "host": srv.Host, "role": agenthub.RoleMonitorOnly,
			"comm_mode": agenthub.CommHTTP, "xray_mode": agenthub.XrayDisabled,
		})
		if st != http.StatusOK {
			t.Fatalf("intermediate update status=%d body=%s", st, string(raw))
		}
		st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
			"name": srv.Name, "host": srv.Host, "role": agenthub.RoleFull,
			"comm_mode": agenthub.CommHTTP, "xray_mode": agenthub.XrayEmbedded,
		})
		if st != http.StatusOK {
			t.Fatalf("promote status=%d body=%s", st, string(raw))
		}

		cmds := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=b1", tok, sec)
		assertSinglePromotedAckBeforeSync(t, cmds)
	})

	t.Run("long_poll_wakeup_on_promote", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r12-http-wake", agenthub.RoleLiteLanding, agenthub.CommHTTP, agenthub.XrayDisabled)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r12-http-wake", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 32211, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		cmdsCh := make(chan []agenthub.Envelope, 1)
		go func() {
			cmdsCh <- pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?wait=5&boot_id=b1", tok, sec)
		}()
		time.Sleep(150 * time.Millisecond)

		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
			"name": srv.Name, "host": srv.Host, "role": agenthub.RoleFull,
			"comm_mode": agenthub.CommHTTP, "xray_mode": agenthub.XrayEmbedded,
		})
		if st != http.StatusOK {
			t.Fatalf("promote status=%d body=%s", st, string(raw))
		}

		select {
		case cmds := <-cmdsCh:
			hasSync := false
			for _, env := range cmds {
				if env.Type == agenthub.MsgXrayConfigSync {
					hasSync = true
				}
			}
			if !hasSync {
				// Long-poll may wake immediately on register_ack before onConfigChanged finishes compiling xray.config.sync.
				cmds = append(cmds, pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=b1", tok, sec)...)
			}
			assertSinglePromotedAckBeforeSync(t, cmds)
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for HTTP long-poll commands")
		}
	})
}

func TestRound12_R11_01_LiveWSSessionUsesLatestDBServerRecord(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r12-r11-01", agenthub.RoleFull, agenthub.CommWS, agenthub.XrayEmbedded)

	agent := dialStatefulWSAgent(t, ts.URL, srv.ID, tok, sec, agenthub.RoleFull, agenthub.XrayEmbedded)
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	// Admin updates traffic_source ("xray" -> "nic") and role ("full" -> "lite_landing") during live WS session.
	st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srv.ID), map[string]any{
		"name":           srv.Name,
		"host":           srv.Host,
		"role":           agenthub.RoleLiteLanding,
		"comm_mode":      agenthub.CommWS,
		"xray_mode":      agenthub.XrayEmbedded,
		"traffic_source": "nic",
	})
	if st != http.StatusOK {
		t.Fatalf("PUT /api/servers/%d status=%d body=%s", srv.ID, st, string(raw))
	}

	// Send stats.report with both UserDeltas and NICDelta.
	repRaw, _ := json.Marshal(agenthub.StatsReportPayload{
		ReportID:    "r12-rep-1",
		WindowStart: time.Now().UTC().Add(-10 * time.Second).Unix(),
		WindowEnd:   time.Now().UTC().Unix(),
		UserDeltas: []agenthub.UserTrafficDelta{
			{Email: "alice", UpBytes: 100, DownBytes: 200},
		},
		NICDelta: agenthub.NICDelta{Rx: 50000, Tx: 80000},
	})
	if err := agent.writeJSON(agenthub.Envelope{
		ID:        "r12-stats-1",
		Type:      agenthub.MsgStatsReport,
		Timestamp: time.Now().UTC().Unix(),
		ServerID:  srv.ID,
		Payload:   repRaw,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 3*time.Second, "stats.report_ack received", func() bool {
		return agent.hasReceived(agenthub.MsgStatsReportAck)
	})

	// Send forward.status as well to verify ensureSnapshotLocked does not clobber Role back to "full".
	fsRaw, _ := json.Marshal(agenthub.ForwardStatusPayload{OK: true, Version: 1, ActiveEngine: "builtin"})
	if err := agent.writeJSON(agenthub.Envelope{
		ID:        "r12-fwd-1",
		Type:      agenthub.MsgForwardStatus,
		Timestamp: time.Now().UTC().Unix(),
		ServerID:  srv.ID,
		Payload:   fsRaw,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 3*time.Second, "forward.status snapshot recorded", func() bool {
		snap, ok := rt.Hub.GetLiveSnapshot(srv.ID)
		return ok && snap.ForwardStatus != nil
	})

	latest, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.TrafficUsedUp != 50000 || latest.TrafficUsedDown != 80000 {
		t.Fatalf("R11-01 BUG: traffic accounted using stale handshake traffic_source: got up=%d down=%d, want up=50000 down=80000",
			latest.TrafficUsedUp, latest.TrafficUsedDown)
	}
	snap, ok := rt.Hub.GetLiveSnapshot(srv.ID)
	if !ok || snap.Role != agenthub.RoleLiteLanding {
		t.Fatalf("R11-01 BUG: live snapshot role clobbered to %q (ok=%v), want %q", snap.Role, ok, agenthub.RoleLiteLanding)
	}
}

func TestRound12_R11_02_QueueDrainUsesEndpointIsPullNotDBCommMode(t *testing.T) {
	t.Run("probe_2a_pull_endpoint_on_ws_comm_mode", func(t *testing.T) {
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec, _ := setupRound12ServerWithAlice(t, rt, ts.URL, ts.Client(), adminTok, "r12-r11-02-2a", 32301)

		// Poll GET /api/agent/config on a server whose DB comm_mode is "ws".
		resp := pollPullConfig(t, ts.Client(), ts.URL, "/api/agent/config?version=0&boot_id=b1", tok, sec)
		xrayCnt, rlCnt, _, _ := countCmdTypes(resp.PendingCommands)
		dirtyFull := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind = 'xray_full'`, srv.ID)
		if rlCnt != 0 || xrayCnt != 0 || dirtyFull != 0 {
			t.Fatalf("R11-02 Probe 2A BUG: GET /api/agent/config on ws-mode server produced pending xray=%d rl=%d dirty_xray_full=%d",
				xrayCnt, rlCnt, dirtyFull)
		}
	})

	t.Run("probe_2b_http_commands_on_pull_comm_mode_recovers_stopped_xray", func(t *testing.T) {
		ctx := context.Background()
		_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srv, tok, sec := createRound11Server(t, ts.URL, ts.Client(), adminTok, "r12-r11-02-2b", agenthub.RoleFull, agenthub.CommPull, agenthub.XrayEmbedded)
		inb := xraywizard.InboundRecord{
			ServerID: srv.ID, Tag: "vless-r12-2b", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 32302, TrafficMultiplier: 1.0, Enabled: true,
		}
		if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
			t.Fatal(err)
		}

		// Initial HTTP poll + HTTP heartbeat reporting Xray stopped.
		_ = pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=b1", tok, sec)
		st, raw := postSignedAgent(t, ts.Client(), ts.URL, "/api/agent/heartbeat", tok, sec, agenthub.HeartbeatPayload{
			XrayMode:      agenthub.XrayEmbedded,
			XrayRunning:   false,
			ConfigVersion: 0,
		})
		if st != http.StatusOK {
			t.Fatalf("POST /api/agent/heartbeat status=%d body=%s", st, string(raw))
		}

		// Next HTTP poll on same boot_id must recover stopped Xray even though DB comm_mode="pull".
		cmds := pollHTTPCommands(t, ts.Client(), ts.URL, "/api/agent/commands?boot_id=b1", tok, sec)
		xrayCnt, _, _, _ := countCmdTypes(cmds)
		if xrayCnt != 1 {
			t.Fatalf("R11-02 Probe 2B BUG: GET /api/agent/commands stopped-Xray poll on pull-mode server returned xray=%d, want 1", xrayCnt)
		}
	})
}
