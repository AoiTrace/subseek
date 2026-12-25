package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/handler"
	"github.com/AoiTrace/subseek/internal/ratelimit"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	"github.com/gorilla/websocket"
)

func signAgentHTTP(token, secret, method, path string, body []byte) http.Header {
	ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	nonce := fmt.Sprintf("nonce-%d", time.Now().UnixNano())
	sig := agenthub.SignRequest(secret, ts, nonce, method, path, body)
	h := http.Header{}
	h.Set(agenthub.HeaderAgentToken, token)
	h.Set(agenthub.HeaderTimestamp, ts)
	h.Set(agenthub.HeaderNonce, nonce)
	h.Set(agenthub.HeaderSignature, sig)
	return h
}

func doAdminJSON(t *testing.T, client *http.Client, baseURL, token, method, path string, body any) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req, err := http.NewRequest(method, baseURL+path, &buf)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(auth.AuthHeader, token)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var out bytes.Buffer
	_, _ = out.ReadFrom(resp.Body)
	return resp.StatusCode, out.Bytes()
}

type fakeHijackFlushWriter struct {
	httptest.ResponseRecorder
	flushed  bool
	hijacked bool
}

func (f *fakeHijackFlushWriter) Flush() {
	f.flushed = true
	f.ResponseRecorder.Flush()
}

func (f *fakeHijackFlushWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	f.hijacked = true
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, bufio.NewReadWriter(bufio.NewReader(c1), bufio.NewWriter(c1)), nil
}

func TestOperationAuditMiddleware_PreservesHijackAndFlush(t *testing.T) {
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatalf("repo: %v", err)
	}
	defer repo.Close()
	tokens := auth.NewTokenStore(time.Hour)

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Fatalf("ResponseWriter lost http.Flusher")
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatalf("ResponseWriter lost http.Hijacker")
		}
		fl.Flush()
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Fatalf("Hijack failed: %v", err)
		}
		_ = conn.Close()
	})
	mw := handler.OperationAuditMiddleware(inner, repo, tokens)
	fw := &fakeHijackFlushWriter{ResponseRecorder: *httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodPost, "/api/admin/sse-test", nil)
	mw.ServeHTTP(fw, req)
	if !fw.flushed || !fw.hijacked {
		t.Fatalf("expected flushed=%v hijacked=%v to both be true", fw.flushed, fw.hijacked)
	}
}

func TestReservedFrontendRoutes_ContainsAllSubseekPages(t *testing.T) {
	required := []string{
		"xray-servers",
		"packages",
		"redeem-codes",
		"user-exits",
		"certificates",
		"traffic-ledger",
		"migrate-legacy",
	}
	for _, r := range required {
		if !reservedFrontendRoutes[r] {
			t.Errorf("reservedFrontendRoutes missing %q", r)
		}
	}
}

func TestSubseekWiring_EndToEndClosedLoop(t *testing.T) {
	t.Setenv("SUBSEEK_ALLOW_LOOPBACK_AGENT", "1")
	t.Setenv("SUBSEEK_MASTER_URL", "http://127.0.0.1:0")

	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatalf("repo: %v", err)
	}
	defer repo.Close()

	if err := repo.CreateUser(ctx, "admin", "admin@example.com", "Admin", "hash", "admin", ""); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := repo.CreateUser(ctx, "alice", "alice@example.com", "Alice", "hash", "user", ""); err != nil {
		t.Fatalf("create alice: %v", err)
	}

	// Enable silent mode with timeout 0 to ensure /api/agent/* bypasses silent mode!
	sysCfg, _ := repo.GetSystemConfig(ctx)
	sysCfg.SilentMode = true
	sysCfg.SilentModeTimeout = 0
	if err := repo.UpdateSystemConfig(ctx, sysCfg); err != nil {
		t.Fatalf("update system config: %v", err)
	}

	tokenStore := auth.NewTokenStore(time.Hour)
	adminTok, _, err := tokenStore.Issue("admin")
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	userRepo := auth.NewRepositoryAdapter(repo)
	mux := http.NewServeMux()
	allowed := []string{"*"}

	rt, err := wireSubseekServices(ctx, mux, repo, tokenStore, userRepo, allowed)
	if err != nil {
		t.Fatalf("wireSubseekServices: %v", err)
	}
	defer rt.Stop()

	silent := handler.NewSilentModeManager(repo, tokenStore)
	wrapped := withCORS(silent.Middleware(handler.OperationAuditMiddleware(mux, repo, tokenStore)), allowed)
	ts := httptest.NewServer(wrapped)
	defer ts.Close()

	// 1. Create server via HTTP API
	status, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers", map[string]any{
		"name":      "wsl-node-1",
		"host":      "127.0.0.1",
		"role":      agenthub.RoleFull,
		"comm_mode": agenthub.CommWS,
		"xray_mode": agenthub.XrayEmbedded,
	})
	if status != http.StatusCreated {
		t.Fatalf("create server status=%d body=%s", status, string(raw))
	}
	var srvResp struct {
		Server     agenthub.ServerRecord `json:"server"`
		AgentToken string                `json:"agent_token"`
		HMACSecret string                `json:"hmac_secret"`
	}
	if err := json.Unmarshal(raw, &srvResp); err != nil {
		t.Fatalf("unmarshal server: %v", err)
	}

	// 2. Connect Agent via WebSocket (even with silent_mode=true and timeout=0!)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	hdr := signAgentHTTP(srvResp.AgentToken, srvResp.HMACSecret, http.MethodGet, "/api/agent/ws", nil)
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("WS dial failed (http=%d): %v", code, err)
	}
	defer conn.Close()

	var writeMu sync.Mutex
	writeWS := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteJSON(v)
	}
	received := make(chan agenthub.Envelope, 32)
	go func() {
		for {
			_, data, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var env agenthub.Envelope
			if json.Unmarshal(data, &env) == nil {
				if env.Type == agenthub.MsgXrayConfigSync {
					var p agenthub.ConfigSyncPayload
					_ = json.Unmarshal(env.Payload, &p)
					ackRaw, _ := json.Marshal(agenthub.ConfigSyncResultPayload{
						OK:         true,
						Version:    p.Version,
						ConfigHash: p.ConfigHash,
					})
					_ = writeWS(agenthub.Envelope{
						ID:        fmt.Sprintf("ack-%d", time.Now().UnixNano()),
						Type:      agenthub.MsgXrayConfigSyncResult,
						Timestamp: time.Now().UTC().Unix(),
						ServerID:  srvResp.Server.ID,
						ReplyTo:   env.ID,
						Payload:   ackRaw,
					})
				}
				received <- env
			}
		}
	}()

	regPayload, _ := json.Marshal(agenthub.RegisterPayload{
		AgentVersion: "0.1.0-test",
		Role:         agenthub.RoleFull,
		XrayMode:     agenthub.XrayEmbedded,
		XrayVersion:  "embedded",
		OS:           "linux",
		Arch:         "amd64",
		Hostname:     "wsl-test",
		Capabilities: []string{"xray.embedded", "ratelimit"},
	})
	if err := writeWS(agenthub.Envelope{
		ID:        "reg-1",
		Type:      agenthub.MsgAgentRegister,
		Timestamp: time.Now().UTC().Unix(),
		ServerID:  srvResp.Server.ID,
		Payload:   regPayload,
	}); err != nil {
		t.Fatalf("write register: %v", err)
	}

	var backlog []agenthub.Envelope
	waitForMatch := func(want string, match func(agenthub.Envelope) bool) agenthub.Envelope {
		t.Helper()
		for i, env := range backlog {
			if env.Type == want && (match == nil || match(env)) {
				backlog = append(backlog[:i], backlog[i+1:]...)
				return env
			}
		}
		deadline := time.After(5 * time.Second)
		for {
			select {
			case env := <-received:
				if env.Type == want && (match == nil || match(env)) {
					return env
				}
				if env.Type != want {
					backlog = append(backlog, env)
				}
			case <-deadline:
				t.Fatalf("timed out waiting for matching envelope type %q", want)
			}
		}
	}
	waitForType := func(want string) agenthub.Envelope {
		t.Helper()
		return waitForMatch(want, nil)
	}
	waitForType(agenthub.MsgAgentRegisterAck)

	// Send heartbeat -> verify server online in /api/servers/{id}/live
	hbPayload, _ := json.Marshal(agenthub.HeartbeatPayload{
		UptimeSec: 120,
		CPUPct:    12.5,
		MemUsed:   100,
		MemTotal:  1000,
		XrayMode:  agenthub.XrayEmbedded,
	})
	_ = writeWS(agenthub.Envelope{
		ID:        "hb-1",
		Type:      agenthub.MsgAgentHeartbeat,
		Timestamp: time.Now().UTC().Unix(),
		ServerID:  srvResp.Server.ID,
		Payload:   hbPayload,
	})

	deadline := time.Now().Add(3 * time.Second)
	for {
		st, body := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodGet, fmt.Sprintf("/api/servers/%d/live", srvResp.Server.ID), nil)
		if st == http.StatusOK && strings.Contains(string(body), `"status":"online"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not become online: status=%d body=%s", st, string(body))
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 3. Create VLESS inbound via API -> triggers full Xray config sync over WS!
	status, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/xray/inbounds", map[string]any{
		"server_id":          srvResp.Server.ID,
		"tag":                "vless-e2e",
		"remark":             "VLESS E2E",
		"traffic_multiplier": 1.5,
		"enabled":            true,
		"build": xraywizard.BuildRequest{
			Tag:       "vless-e2e",
			Listen:    "127.0.0.1",
			Port:      18443,
			Protocol:  "vless",
			Transport: "raw",
			Security:  "none",
		},
	})
	if status != http.StatusCreated {
		t.Fatalf("create inbound status=%d body=%s", status, string(raw))
	}
	var inbResp struct {
		Inbound xraywizard.InboundRecord `json:"inbound"`
	}
	_ = json.Unmarshal(raw, &inbResp)

	syncEnv := waitForMatch(agenthub.MsgXrayConfigSync, func(env agenthub.Envelope) bool {
		var p agenthub.ConfigSyncPayload
		return json.Unmarshal(env.Payload, &p) == nil &&
			p.Mode == "full" &&
			strings.Contains(string(p.FullConfig), "statsUserUplink") &&
			strings.Contains(string(p.FullConfig), "vless-e2e")
	})
	var syncPayload agenthub.ConfigSyncPayload
	if err := json.Unmarshal(syncEnv.Payload, &syncPayload); err != nil {
		t.Fatalf("unmarshal sync payload: %v", err)
	}

	// 4. Create package, attach inbound, bind alice's UserPackage, create sustained SpeedMonitor rule.
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name:              "TestPkg",
		TrafficLimitBytes: 10000,
		BillingDirection:  billing.BillingDirectionBoth,
		DurationDays:      30,
		SpeedLimitMbps:    20,
		OnlineIPLimit:     2,
		IPExceedAction:    billing.IPExceedReject,
		Enabled:           true,
	})
	if err != nil {
		t.Fatalf("create package: %v", err)
	}
	if err := rt.BillingSvc.SetPackageNodes(ctx, pkg.ID, []billing.PackageNodeSetting{
		{InboundID: inbResp.Inbound.ID, Enabled: true, MultiplierOverride: -1, SpeedOverrideMbps: -1},
	}); err != nil {
		t.Fatalf("replace package nodes: %v", err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username:  "alice",
		PackageID: pkg.ID,
		Label:     "alice-main",
	})
	if err != nil {
		t.Fatalf("bind user package: %v", err)
	}

	// Drain async bootstrap / SetPackageNodes empty snapshots until BindUserPackage frames arrive.
	waitForMatch(agenthub.MsgXrayConfigSync, func(env agenthub.Envelope) bool {
		return strings.Contains(string(env.Payload), up.CredentialEmail)
	})
	waitForMatch(agenthub.MsgRateLimitPush, func(env agenthub.Envelope) bool {
		return strings.Contains(string(env.Payload), up.CredentialEmail)
	})

	// Also verify Pull-mode GET /api/agent/config returns compiled full config + rate_limits.
	pullHdr := signAgentHTTP(srvResp.AgentToken, srvResp.HMACSecret, http.MethodGet, "/api/agent/config", nil)
	pullReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=0", nil)
	pullReq.Header = pullHdr
	pullResp, err := ts.Client().Do(pullReq)
	if err != nil {
		t.Fatalf("pull config: %v", err)
	}
	var pullData agenthub.PullConfigResponse
	_ = json.NewDecoder(pullResp.Body).Decode(&pullData)
	_ = pullResp.Body.Close()
	if pullData.UpToDate || !strings.Contains(string(pullData.Config), up.CredentialUUID) {
		t.Fatalf("expected pull config to include user UUID %s, got up_to_date=%v cfg=%s", up.CredentialUUID, pullData.UpToDate, string(pullData.Config))
	}

	// Create instant sustained SpeedMonitor rule (threshold 1 Mbps, sustain 1s -> limit 0.5 Mbps).
	if _, err := rt.RateLimitSvc.CreateRule(ctx, ratelimit.Rule{
		Scope:           ratelimit.ScopeGlobal,
		Mode:            ratelimit.ModeSustained,
		ThresholdMbps:   1,
		SustainSeconds:  1,
		LimitMbps:       0.5,
		DurationSeconds: 60,
		CooldownSeconds: 0,
		Enabled:         true,
	}); err != nil {
		t.Fatalf("create rule: %v", err)
	}

	// 5. Send stats.report over WS -> triggers billing + SpeedMonitor ratelimit.push + 8D ledger!
	t0 := time.Now().UTC().Add(-10 * time.Second).Unix()
	t1 := time.Now().UTC().Unix()
	repPayload, _ := json.Marshal(agenthub.StatsReportPayload{
		WindowStart: t0,
		WindowEnd:   t1,
		UserDeltas: []agenthub.UserTrafficDelta{
			{
				Email:       up.CredentialEmail,
				UpBytes:     1000,
				DownBytes:   2000,
				PeakUpBps:   5_000_000,
				PeakDownBps: 5_000_000,
				ActiveConns: 1,
				OnlineIPs:   []string{"203.0.113.10"},
			},
		},
		InboundDeltas: []agenthub.InboundTrafficDelta{
			{Tag: "vless-e2e", UpBytes: 1000, DownBytes: 2000},
		},
		NICDelta: agenthub.NICDelta{Rx: 1500, Tx: 2500},
	})
	_ = writeWS(agenthub.Envelope{
		ID:        "stats-1",
		Type:      agenthub.MsgStatsReport,
		Timestamp: t1,
		ServerID:  srvResp.Server.ID,
		Payload:   repPayload,
	})

	// Wait for SpeedMonitor-triggered ratelimit.push (with temp_until_unix > 0).
	waitForMatch(agenthub.MsgRateLimitPush, func(env agenthub.Envelope) bool {
		return strings.Contains(string(env.Payload), up.CredentialEmail) &&
			strings.Contains(string(env.Payload), `"temp_until_unix"`)
	})

	// Wait for billing & 8D ledger callbacks to finish committing.
	billDeadline := time.Now().Add(3 * time.Second)
	for {
		updatedUP, gerr := rt.BillingSvc.GetUserPackage(ctx, up.ID)
		if gerr == nil && updatedUP.TrafficBilled == 4500 {
			break
		}
		if time.Now().After(billDeadline) {
			got := int64(-1)
			if gerr == nil {
				got = updatedUP.TrafficBilled
			}
			t.Fatalf("expected traffic_billed=4500, got %d (err=%v)", got, gerr)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify SpeedMonitor wrote speed_limit_audits.
	audits, totalAudits, aerr := rt.RateLimitSvc.ListAudits(ctx, ratelimit.AuditFilter{UserPackageID: up.ID})
	if aerr != nil || totalAudits < 1 || len(audits) < 1 {
		t.Fatalf("expected speed_limit_audits >= 1, got total=%d err=%v", totalAudits, aerr)
	}

	// Verify 8D ledger persisted user dimension & NIC reconciliation row!
	ledgerDeadline := time.Now().Add(3 * time.Second)
	for {
		st, ledgerRaw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodGet, "/api/traffic-ledger?dimension=user", nil)
		if st == http.StatusOK && strings.Contains(string(ledgerRaw), "alice") {
			break
		}
		if time.Now().After(ledgerDeadline) {
			t.Fatalf("expected ledger user alice: status=%d body=%s", st, string(ledgerRaw))
		}
		time.Sleep(25 * time.Millisecond)
	}
	stUn, unRaw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodGet, "/api/traffic-ledger?dimension=unattributed", nil)
	if stUn != http.StatusOK || !strings.Contains(string(unRaw), "1000") {
		t.Fatalf("expected NIC reconciliation unattributed delta=1000 (4000-3000): status=%d body=%s", stUn, string(unRaw))
	}

	// 6. Expire UserPackage and call POST /api/admin/packages/enforce -> delta.remove_users pushed over WS!
	past := time.Now().UTC().Add(-time.Hour)
	if _, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{
		ExpiresAt: &past,
	}); err != nil {
		t.Fatalf("expire user package: %v", err)
	}
	st, enfRaw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/admin/packages/enforce", nil)
	if st != http.StatusOK {
		t.Fatalf("enforce status=%d body=%s", st, string(enfRaw))
	}
	rmEnv := waitForType(agenthub.MsgXrayConfigSync)
	if !strings.Contains(string(rmEnv.Payload), `"remove_users"`) || !strings.Contains(string(rmEnv.Payload), up.CredentialEmail) {
		t.Fatalf("expected delta.remove_users for %s, got %s", up.CredentialEmail, string(rmEnv.Payload))
	}
}
