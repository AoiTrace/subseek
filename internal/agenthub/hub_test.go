package agenthub

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	_ "modernc.org/sqlite"
)

const testServersSchema = `
CREATE TABLE IF NOT EXISTS server_groups (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS servers (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    name                TEXT NOT NULL,
    host                TEXT NOT NULL,
    agent_domain        TEXT NOT NULL DEFAULT '',
    backup_master_urls  TEXT NOT NULL DEFAULT '[]',
    group_id            INTEGER REFERENCES server_groups(id) ON DELETE SET NULL,
    role                TEXT NOT NULL DEFAULT 'full' CHECK (role IN ('full','monitor_only','lite_landing')),
    comm_mode           TEXT NOT NULL DEFAULT 'ws' CHECK (comm_mode IN ('ws','http','pull')),
    xray_mode           TEXT NOT NULL DEFAULT 'embedded' CHECK (xray_mode IN ('embedded','external','disabled')),
    token_hash          TEXT NOT NULL UNIQUE,
    token_prefix        TEXT NOT NULL DEFAULT '',
    hmac_secret_enc     TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'offline' CHECK (status IN ('online','offline','upgrading','error')),
    agent_version       TEXT NOT NULL DEFAULT '',
    xray_version        TEXT NOT NULL DEFAULT '',
    region              TEXT NOT NULL DEFAULT '',
    traffic_source      TEXT NOT NULL DEFAULT 'xray' CHECK (traffic_source IN ('xray','nic')),
    traffic_unit        INTEGER NOT NULL DEFAULT 1024 CHECK (traffic_unit IN (1000,1024)),
    traffic_direction   TEXT NOT NULL DEFAULT 'both' CHECK (traffic_direction IN ('up','down','both','max')),
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up     INTEGER NOT NULL DEFAULT 0,
    traffic_used_down   INTEGER NOT NULL DEFAULT 0,
    reset_cycle         TEXT NOT NULL DEFAULT 'monthly' CHECK (reset_cycle IN ('none','daily','weekly','monthly','quarterly','yearly')),
    reset_day           INTEGER NOT NULL DEFAULT 1,
    last_reset_at       DATETIME,
    last_seen_at        DATETIME,
    config_version      INTEGER NOT NULL DEFAULT 0,
    capabilities_json   TEXT NOT NULL DEFAULT '{}',
    metrics_json        TEXT NOT NULL DEFAULT '{}',
    sort_order          INTEGER NOT NULL DEFAULT 0,
    remark              TEXT NOT NULL DEFAULT '',
    ddns_enabled        INTEGER NOT NULL DEFAULT 0,
    ipv6_enabled        INTEGER NOT NULL DEFAULT 0,
    self_steal_enabled  INTEGER NOT NULL DEFAULT 0,
    hide_ip             INTEGER NOT NULL DEFAULT 0,
    expires_at          DATETIME,
    renewal_price       REAL NOT NULL DEFAULT 0,
    renewal_currency    TEXT NOT NULL DEFAULT 'CNY',
    renewal_cycle       TEXT NOT NULL DEFAULT 'monthly',
    traffic_calibrated_bytes INTEGER NOT NULL DEFAULT 0,
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);`

func setupTestHub(t *testing.T) (*Hub, *SQLServerStore, *AESGCMEncryptor, *httptest.Server) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA foreign_keys=ON;"); err != nil {
		t.Fatalf("pragma: %v", err)
	}
	if _, err := db.Exec(testServersSchema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	store := NewSQLServerStore(db)
	enc, err := NewAESGCMEncryptor([]byte("test-master-secret-key-for-agenthub"))
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	hub, err := NewHub(HubOptions{
		Store:     store,
		Encryptor: enc,
	})
	if err != nil {
		t.Fatalf("hub: %v", err)
	}
	mux := http.NewServeMux()
	RegisterAgentRoutes(mux, hub)
	mux.HandleFunc("GET /api/servers/{id}/ops/{taskId}/stream", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		hub.HandleOpsStreamSSE(w, r, id, r.PathValue("taskId"))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		hub.Close()
		ts.Close()
	})
	return hub, store, enc, ts
}

func seedServer(t *testing.T, store *SQLServerStore, enc *AESGCMEncryptor, role, commMode string) (*ServerRecord, string, string) {
	t.Helper()
	rawToken, tokenHash, prefix, err := GenerateToken()
	if err != nil {
		t.Fatalf("gen token: %v", err)
	}
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatalf("gen secret: %v", err)
	}
	encSecret, err := enc.Encrypt(secret)
	if err != nil {
		t.Fatalf("encrypt secret: %v", err)
	}
	rec := &ServerRecord{
		Name:             "srv-" + role,
		Host:             "203.0.113.10",
		AgentDomain:      "agent.example.com",
		BackupMasterURLs: []string{"https://b1.example.com", "https://b2.example.com"},
		Role:             role,
		CommMode:         commMode,
		XrayMode:         XrayEmbedded,
		TokenHash:        tokenHash,
		TokenPrefix:      prefix,
		HMACSecretEnc:    encSecret,
		ConfigVersion:    3,
	}
	if err := store.CreateServer(context.Background(), rec); err != nil {
		t.Fatalf("create server: %v", err)
	}
	return rec, rawToken, secret
}

func signHeaders(token, secret, method, path string, body []byte, ts time.Time, nonce string) http.Header {
	tsStr := strconv.FormatInt(ts.Unix(), 10)
	sig := SignRequest(secret, tsStr, nonce, method, path, body)
	h := http.Header{}
	h.Set(HeaderAgentToken, token)
	h.Set(HeaderTimestamp, tsStr)
	h.Set(HeaderNonce, nonce)
	h.Set(HeaderSignature, sig)
	return h
}

func TestAuthAndAntiReplay(t *testing.T) {
	_, store, enc, ts := setupTestHub(t)
	_, token, secret := seedServer(t, store, enc, RoleFull, CommHTTP)

	body := []byte(`{"cpu_pct":12.5}`)
	path := "/api/agent/heartbeat"

	doReq := func(hdr http.Header) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(body))
		req.Header = hdr
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do req: %v", err)
		}
		return resp
	}

	// Valid request succeeds.
	nonce := "0123456789abcdef0123456789abcdef"
	resp := doReq(signHeaders(token, secret, http.MethodPost, path, body, time.Now(), nonce))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	// Replayed nonce rejected with 409.
	resp = doReq(signHeaders(token, secret, http.MethodPost, path, body, time.Now(), nonce))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on replay, got %d", resp.StatusCode)
	}

	// Expired timestamp (±301s) rejected with 401.
	resp = doReq(signHeaders(token, secret, http.MethodPost, path, body, time.Now().Add(-301*time.Second), "abcdef0123456789abcdef0123456789"))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on expired timestamp, got %d", resp.StatusCode)
	}

	// Tampered body / invalid signature rejected with 401 (and does not consume nonce).
	goodNonce := "fedcba9876543210fedcba9876543210"
	badHdr := signHeaders(token, secret, http.MethodPost, path, []byte(`{"cpu_pct":99.0}`), time.Now(), goodNonce)
	resp = doReq(badHdr)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bad signature, got %d", resp.StatusCode)
	}
	// Same nonce with valid signature must still succeed.
	resp = doReq(signHeaders(token, secret, http.MethodPost, path, body, time.Now(), goodNonce))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after bogus request did not poison nonce, got %d", resp.StatusCode)
	}
}

func TestRolePermissionMatrix(t *testing.T) {
	// full allows everything whitelisted
	if err := CheckRolePermission(RoleFull, MsgXrayConfigSync, ""); err != nil {
		t.Fatalf("full should allow config sync: %v", err)
	}
	if err := CheckRolePermission(RoleFull, MsgOpsExec, OpXrayInstall); err != nil {
		t.Fatalf("full should allow xray.install: %v", err)
	}
	if err := CheckRolePermission(RoleFull, MsgOpsExec, "rm.rf"); !errors.Is(err, ErrOpNotAllowed) {
		t.Fatalf("expected ErrOpNotAllowed, got %v", err)
	}

	// monitor_only blocks xray.* and mutating forward/tunnel/iperf3 commands, but allows read-only probes & nginx.deploy
	if err := CheckRolePermission(RoleMonitorOnly, MsgXrayConfigSync, ""); !errors.Is(err, ErrRoleForbidden) {
		t.Fatalf("monitor_only must forbid xray.config.sync")
	}
	if err := CheckRolePermission(RoleMonitorOnly, MsgOpsExec, OpXrayInstall); !errors.Is(err, ErrRoleForbidden) {
		t.Fatalf("monitor_only must forbid xray.install")
	}
	for _, forbidden := range []string{MsgForwardSync, MsgTunnelSync, MsgForwardIperf3} {
		if err := CheckRolePermission(RoleMonitorOnly, forbidden, ""); !errors.Is(err, ErrRoleForbidden) {
			t.Fatalf("monitor_only must forbid %s", forbidden)
		}
	}
	for _, allowed := range []string{MsgProbeNetcheck, MsgForwardHopProbe, MsgRealityProbe} {
		if err := CheckRolePermission(RoleMonitorOnly, allowed, ""); err != nil {
			t.Fatalf("monitor_only should allow %s: %v", allowed, err)
		}
	}
	if err := CheckRolePermission(RoleMonitorOnly, MsgOpsExec, OpNginxReload); err != nil {
		t.Fatalf("monitor_only should allow nginx.reload: %v", err)
	}

	// lite_landing allows agent.*, reality.probe, probe.netcheck, forward/tunnel/hop_probe/iperf3, ops.exec(agent.upgrade)
	if err := CheckRolePermission(RoleLiteLanding, MsgXrayModeSwitch, ""); !errors.Is(err, ErrRoleForbidden) {
		t.Fatalf("lite_landing must forbid xray.mode.switch")
	}
	if err := CheckRolePermission(RoleLiteLanding, MsgOpsExec, OpNginxInstall); !errors.Is(err, ErrRoleForbidden) {
		t.Fatalf("lite_landing must forbid nginx.install")
	}
	if err := CheckRolePermission(RoleLiteLanding, MsgOpsExec, OpAgentUpgrade); err != nil {
		t.Fatalf("lite_landing should allow agent.upgrade: %v", err)
	}
	for _, allowed := range []string{MsgRealityProbe, MsgForwardSync, MsgTunnelSync, MsgForwardHopProbe, MsgForwardIperf3, MsgProbeNetcheck} {
		if err := CheckRolePermission(RoleLiteLanding, allowed, ""); err != nil {
			t.Fatalf("lite_landing should allow %s: %v", allowed, err)
		}
		if err := CheckRolePermission(RoleFull, allowed, ""); err != nil {
			t.Fatalf("full should allow %s: %v", allowed, err)
		}
	}
}

func TestBackupMasterURLsAndSSRF(t *testing.T) {
	ctx := context.Background()
	six := []string{
		"https://m1.example.com", "https://m2.example.com", "https://m3.example.com",
		"https://m4.example.com", "https://m5.example.com", "https://m6.example.com",
	}
	if _, err := ValidateBackupMasterURLs(ctx, six, SSRFOptions{SkipDNSLookup: true}); !errors.Is(err, ErrTooManyBackupURLs) {
		t.Fatalf("expected ErrTooManyBackupURLs, got %v", err)
	}
	blocked := []string{
		"http://127.0.0.1:8080",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1",
		"http://172.16.5.4",
		"http://192.168.1.1",
		"http://[::1]:8080",
		"http://[fc00::1]",
		"http://localhost:8080",
		"ftp://example.com",
	}
	for _, u := range blocked {
		if _, err := ValidateExternalURL(ctx, u); err == nil {
			t.Errorf("expected SSRF/scheme block for %s", u)
		}
	}
	valid, err := ValidateBackupMasterURLs(ctx, []string{"https://b1.example.com", "https://b2.example.com"}, SSRFOptions{SkipDNSLookup: true})
	if err != nil || len(valid) != 2 {
		t.Fatalf("expected valid backup URLs, got %v err=%v", valid, err)
	}
}

func TestWebSocketSessionRPCAndSSE(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srv, token, secret := seedServer(t, store, enc, RoleFull, CommWS)

	var gotStatsMu sync.Mutex
	var gotStats []StatsReportPayload
	hub.OnStatsReport(func(serverID int64, report StatsReportPayload) {
		gotStatsMu.Lock()
		defer gotStatsMu.Unlock()
		if serverID == srv.ID {
			gotStats = append(gotStats, report)
		}
	})

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	hdr := signHeaders(token, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "11112222333344445555666677778888")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	// Send agent.register and verify agent.register_ack includes backup_master_urls & agent_domain.
	regPayload, _ := json.Marshal(RegisterPayload{
		AgentVersion: "1.0.0", Role: RoleFull, XrayMode: XrayEmbedded, ConfigVersion: 1,
		Capabilities: []string{"embedded_xray", "reality_probe"},
	})
	if err := conn.WriteJSON(Envelope{ID: "reg-1", Type: MsgAgentRegister, Seq: 1, Timestamp: time.Now().Unix(), Payload: regPayload}); err != nil {
		t.Fatalf("write register: %v", err)
	}
	var ackEnv Envelope
	if err := conn.ReadJSON(&ackEnv); err != nil {
		t.Fatalf("read ack: %v", err)
	}
	if ackEnv.Type != MsgAgentRegisterAck || ackEnv.ReplyTo != "reg-1" {
		t.Fatalf("unexpected ack: %+v", ackEnv)
	}
	var ack RegisterAckPayload
	_ = json.Unmarshal(ackEnv.Payload, &ack)
	if ack.AgentDomain != "agent.example.com" || len(ack.BackupMasterURLs) != 2 || !ack.NeedConfigSync {
		t.Fatalf("unexpected register_ack payload: %+v", ack)
	}

	// Send stats.report and verify callback + live snapshot.
	statsRaw, _ := json.Marshal(StatsReportPayload{
		UserDeltas: []UserTrafficDelta{{
			Email: "p1-alice", UpBytes: 100, DownBytes: 400, PeakDownBps: 50000,
			ActiveConns: 2, OnlineIPs: []string{"1.2.3.4", "5.6.7.8"},
		}},
	})
	if err := conn.WriteJSON(Envelope{ID: "st-1", Type: MsgStatsReport, Seq: 2, Timestamp: time.Now().Unix(), Payload: statsRaw}); err != nil {
		t.Fatalf("write stats: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, ok := hub.GetLiveSnapshot(srv.ID); ok && len(snap.OnlineUsers) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	gotStatsMu.Lock()
	if len(gotStats) != 1 || gotStats[0].UserDeltas[0].DownBytes != 400 {
		t.Fatalf("stats callback mismatch: %+v", gotStats)
	}
	gotStatsMu.Unlock()

	// Start ops task and stream ops.stream frames to SSE subscriber (including replay!).
	taskID, err := hub.StartOpsTask(context.Background(), srv.ID, OpGeodataUpdate, map[string]string{"source": "default"})
	if err != nil {
		t.Fatalf("start ops: %v", err)
	}
	var execEnv Envelope
	if err := conn.ReadJSON(&execEnv); err != nil {
		t.Fatalf("read ops.exec: %v", err)
	}
	if execEnv.Type != MsgOpsExec {
		t.Fatalf("expected ops.exec, got %s", execEnv.Type)
	}

	// Publish first line BEFORE SSE subscribes to verify disconnect replay.
	stream1, _ := json.Marshal(OpsStreamPayload{TaskID: taskID, Seq: 1, Stream: "stdout", Line: "downloading geoip.dat", Progress: 50})
	_ = conn.WriteJSON(Envelope{ID: "op-1", Type: MsgOpsStream, Seq: 3, Timestamp: time.Now().Unix(), Payload: stream1})
	time.Sleep(50 * time.Millisecond)

	sseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, fmt.Sprintf("%s/api/servers/%d/ops/%s/stream", ts.URL, srv.ID, taskID), nil)
	sseDone := make(chan string, 1)
	go func() {
		resp, err := http.DefaultClient.Do(sseReq)
		if err != nil {
			sseDone <- "ERR:" + err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		sseDone <- string(b)
	}()

	time.Sleep(50 * time.Millisecond)
	stream2, _ := json.Marshal(OpsStreamPayload{TaskID: taskID, Seq: 2, Stream: "status", Line: "done", Progress: 100, Done: true, ExitCode: 0})
	_ = conn.WriteJSON(Envelope{ID: "op-2", Type: MsgOpsStream, Seq: 4, Timestamp: time.Now().Unix(), Payload: stream2})

	sseBody := <-sseDone
	if !strings.Contains(sseBody, "downloading geoip.dat") || !strings.Contains(sseBody, "event: done") {
		t.Fatalf("unexpected SSE body: %s", sseBody)
	}

	// Verify RequestCommand RPC round-trip (xray.inbounds.scan).
	scanDone := make(chan *ScanResultPayload, 1)
	scanErr := make(chan error, 1)
	go func() {
		res, err := hub.ScanXrayInbounds(context.Background(), srv.ID, true, 3*time.Second)
		if err != nil {
			scanErr <- err
			return
		}
		scanDone <- res
	}()
	var scanReqEnv Envelope
	if err := conn.ReadJSON(&scanReqEnv); err != nil {
		t.Fatalf("read scan req: %v", err)
	}
	respPayload, _ := json.Marshal(ScanResultPayload{Inbounds: []ScannedInbound{{Tag: "vless-in", Protocol: "vless", Port: 443}}})
	_ = conn.WriteJSON(Envelope{ID: "scan-resp", Type: MsgXrayInboundsScanResp, ReplyTo: scanReqEnv.ID, Payload: respPayload})
	select {
	case err := <-scanErr:
		t.Fatalf("scan rpc error: %v", err)
	case res := <-scanDone:
		if len(res.Inbounds) != 1 || res.Inbounds[0].Tag != "vless-in" {
			t.Fatalf("unexpected scan result: %+v", res)
		}
	}
}

func TestHTTPAndPullModes(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srvHTTP, tokHTTP, secHTTP := seedServer(t, store, enc, RoleLiteLanding, CommHTTP)
	srvPull, tokPull, secPull := seedServer(t, store, enc, RoleFull, CommPull)

	// Queue command for HTTP long-poll (and verify lite_landing probe concurrency capped at 4).
	go func() {
		time.Sleep(40 * time.Millisecond)
		_, _ = hub.DispatchCommand(context.Background(), srvHTTP.ID, MsgForwardSync, ForwardSyncPayload{Version: 1, PreferredEngine: "auto"})
	}()
	cmdReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/commands?wait=2", nil)
	cmdReq.Header = signHeaders(tokHTTP, secHTTP, http.MethodGet, "/api/agent/commands", nil, time.Now(), "aaaa1111bbbb2222cccc3333dddd4444")
	cmdResp, err := http.DefaultClient.Do(cmdReq)
	if err != nil {
		t.Fatalf("http commands: %v", err)
	}
	defer cmdResp.Body.Close()
	var cmdOut struct {
		Commands []Envelope `json:"commands"`
	}
	_ = json.NewDecoder(cmdResp.Body).Decode(&cmdOut)
	if len(cmdOut.Commands) != 1 || cmdOut.Commands[0].Type != MsgForwardSync {
		t.Fatalf("expected 1 queued forward.sync, got %+v", cmdOut.Commands)
	}

	// Verify Pull config endpoint + Pull report endpoint.
	hub.SetPullConfigProvider(func(ctx context.Context, serverID int64, clientVersion int64) (*PullConfigResponse, error) {
		return &PullConfigResponse{
			UpToDate: clientVersion >= 10,
			Version:  10,
			Role:     RoleFull,
			Config:   json.RawMessage(`{"inbounds":[]}`),
		}, nil
	})
	pullReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=5", nil)
	pullReq.Header = signHeaders(tokPull, secPull, http.MethodGet, "/api/agent/config", nil, time.Now(), "eeee1111ffff2222aaaa3333bbbb4444")
	pullResp, err := http.DefaultClient.Do(pullReq)
	if err != nil {
		t.Fatalf("pull config: %v", err)
	}
	defer pullResp.Body.Close()
	var pullOut PullConfigResponse
	_ = json.NewDecoder(pullResp.Body).Decode(&pullOut)
	if pullOut.UpToDate || pullOut.Version != 10 {
		t.Fatalf("unexpected pull config: %+v", pullOut)
	}

	// Pull report posts stats.report.
	reportBody, _ := json.Marshal(Envelope{
		ID:      "pr-1",
		Type:    MsgStatsReport,
		Payload: json.RawMessage(`{"user_deltas":[{"email":"u1","up_bytes":10,"down_bytes":20,"active_conns":1,"online_ips":["9.9.9.9"]}]}`),
	})
	repReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/pull-report", bytes.NewReader(reportBody))
	repReq.Header = signHeaders(tokPull, secPull, http.MethodPost, "/api/agent/pull-report", reportBody, time.Now(), "1234567890abcdef1234567890abcdef")
	repResp, err := http.DefaultClient.Do(repReq)
	if err != nil {
		t.Fatalf("pull report: %v", err)
	}
	defer repResp.Body.Close()
	if repResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on pull report, got %d", repResp.StatusCode)
	}
	updated, _ := store.GetServerByID(context.Background(), srvPull.ID)
	if updated.TrafficUsedUp != 10 || updated.TrafficUsedDown != 20 {
		t.Fatalf("expected traffic 10/20 persisted, got %d/%d", updated.TrafficUsedUp, updated.TrafficUsedDown)
	}

	// Install script quotes values safely.
	script, err := GenerateInstallScript(srvHTTP, "https://master.example.com", "tok'evil", "sec")
	if err != nil || !strings.Contains(script, `tok'\''evil`) || !strings.Contains(script, "SUBSEEK_BACKUP_MASTER_URLS") {
		t.Fatalf("unexpected install script: err=%v script=%s", err, script)
	}
}

func TestLiteLandingProbeConcurrencyClamped(t *testing.T) {
	hub, store, enc, _ := setupTestHub(t)
	srv, _, _ := seedServer(t, store, enc, RoleLiteLanding, CommHTTP)

	q := hub.getOrCreateQueue(srv.ID)
	waitCh := q.waitCh()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = hub.ProbeReality(context.Background(), srv.ID, []string{"www.cloudflare.com"}, 16, 200)
	}()
	select {
	case <-waitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for probe command to be queued")
	}
	cmds := q.drain()
	if len(cmds) != 1 {
		t.Fatalf("expected 1 probe command queued, got %d", len(cmds))
	}
	var payload RealityProbePayload
	_ = json.Unmarshal(cmds[0].Payload, &payload)
	if payload.Concurrency != 4 {
		t.Fatalf("expected lite_landing concurrency clamped to 4, got %d", payload.Concurrency)
	}
	<-done
}

func TestFetchAgentLogsAndInboundTag(t *testing.T) {
	// Verify UserTrafficDelta.InboundTag JSON contract.
	delta := UserTrafficDelta{Email: "p1-alice", InboundTag: "vless-hk-443", UpBytes: 12, DownBytes: 34}
	rawDelta, err := json.Marshal(delta)
	if err != nil {
		t.Fatalf("marshal delta: %v", err)
	}
	if !strings.Contains(string(rawDelta), `"inbound_tag":"vless-hk-443"`) {
		t.Fatalf("expected inbound_tag in json, got %s", string(rawDelta))
	}
	var roundTrip UserTrafficDelta
	if err := json.Unmarshal(rawDelta, &roundTrip); err != nil || roundTrip.InboundTag != "vless-hk-443" {
		t.Fatalf("round-trip failed: %+v err=%v", roundTrip, err)
	}

	hub, store, enc, ts := setupTestHub(t)
	srv, token, secret := seedServer(t, store, enc, RoleMonitorOnly, CommWS)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	hdr := signHeaders(token, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "99998888777766665555444433332222")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	// Wait for session registration.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !hub.IsServerConnected(srv.ID) {
		time.Sleep(10 * time.Millisecond)
	}

	// Success RPC round-trip (monitor_only role must also be allowed).
	logsDone := make(chan *AgentLogsResponse, 1)
	logsErr := make(chan error, 1)
	go func() {
		res, err := hub.FetchAgentLogs(context.Background(), srv.ID, AgentLogsRequest{Lines: 50, Level: "INFO", Query: "xray"}, 2*time.Second)
		if err != nil {
			logsErr <- err
			return
		}
		logsDone <- res
	}()

	var reqEnv Envelope
	if err := conn.ReadJSON(&reqEnv); err != nil {
		t.Fatalf("read agent.logs: %v", err)
	}
	if reqEnv.Type != MsgAgentLogs {
		t.Fatalf("expected %s, got %s", MsgAgentLogs, reqEnv.Type)
	}
	var sentReq AgentLogsRequest
	_ = json.Unmarshal(reqEnv.Payload, &sentReq)
	if sentReq.Lines != 50 || sentReq.Level != "INFO" || sentReq.Query != "xray" {
		t.Fatalf("unexpected logs request: %+v", sentReq)
	}
	respPayload, _ := json.Marshal(AgentLogsResponse{
		OK:       true,
		Lines:    []AgentLogEntry{{Time: "2026-12-24T15:00:00Z", Level: "INFO", Source: "agent", Msg: "xray started"}},
		RawLines: []string{"INFO xray started"},
	})
	_ = conn.WriteJSON(Envelope{ID: "log-resp-1", Type: MsgAgentLogsResp, ReplyTo: reqEnv.ID, Payload: respPayload})

	select {
	case err := <-logsErr:
		t.Fatalf("fetch agent logs error: %v", err)
	case res := <-logsDone:
		if !res.OK || len(res.Lines) != 1 || res.Lines[0].Msg != "xray started" {
			t.Fatalf("unexpected logs response: %+v", res)
		}
	}

	// Timeout returns wrapped deadline exceeded error.
	if _, err := hub.FetchAgentLogs(context.Background(), srv.ID, AgentLogsRequest{Lines: 10}, 60*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded on timeout, got %v", err)
	}
}

func TestIngestStatsReportAggregatesMultiInboundOnlineUsers(t *testing.T) {
	hub, store, enc, _ := setupTestHub(t)
	srv, _, _ := seedServer(t, store, enc, RoleFull, CommWS)

	rep := StatsReportPayload{
		WindowStart: time.Now().Add(-10 * time.Second).Unix(),
		WindowEnd:   time.Now().Unix(),
		UserDeltas: []UserTrafficDelta{
			{
				Email:       "vless-1x::p1-alice",
				InboundTag:  "vless-1x",
				UpBytes:     100,
				DownBytes:   200,
				PeakUpBps:   1000,
				PeakDownBps: 2000,
				ActiveConns: 2,
				OnlineIPs:   []string{"203.0.113.10", "203.0.113.11"},
			},
			{
				Email:       "vless-2x::p1-alice",
				InboundTag:  "vless-2x",
				UpBytes:     300,
				DownBytes:   400,
				PeakUpBps:   3000,
				PeakDownBps: 4000,
				ActiveConns: 3,
				OnlineIPs:   []string{"203.0.113.11", "203.0.113.12"},
			},
			{
				Email:       "p1-bob",
				InboundTag:  "vless-1x",
				PeakUpBps:   500,
				PeakDownBps: 0,
				ActiveConns: 0,
			},
		},
	}

	hub.ingestStatsReport(context.Background(), srv, rep, time.Now().UTC())
	snap, ok := hub.GetLiveSnapshot(srv.ID)
	if !ok {
		t.Fatalf("expected live snapshot for server %d", srv.ID)
	}
	alice, ok := snap.OnlineUsers["p1-alice"]
	if !ok {
		t.Fatalf("expected aggregated p1-alice entry, got %+v", snap.OnlineUsers)
	}
	if alice.ActiveConns != 5 || alice.PeakUpBps != 4000 || alice.PeakDownBps != 6000 {
		t.Fatalf("unexpected aggregated metrics for p1-alice: %+v", alice)
	}
	if strings.Join(alice.OnlineIPs, ",") != "203.0.113.10,203.0.113.11,203.0.113.12" {
		t.Fatalf("expected deduplicated merged IPs, got %+v", alice.OnlineIPs)
	}
	bob, ok := snap.OnlineUsers["p1-bob"]
	if !ok || bob.PeakUpBps != 500 {
		t.Fatalf("expected bps-only p1-bob entry, got %+v", snap.OnlineUsers)
	}
}
