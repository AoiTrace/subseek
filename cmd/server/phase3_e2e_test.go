package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/handler"
	"github.com/AoiTrace/subseek/internal/ledger"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/web"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	"gopkg.in/yaml.v3"
)

func parseUUID16(t *testing.T, s string) [16]byte {
	t.Helper()
	clean := strings.ReplaceAll(strings.TrimSpace(s), "-", "")
	raw, err := hex.DecodeString(clean)
	if err != nil || len(raw) != 16 {
		t.Fatalf("invalid uuid %q: err=%v len=%d", s, err, len(raw))
	}
	var out [16]byte
	copy(out[:], raw)
	return out
}

// vlessHTTPGet performs a real HTTP/1.1 GET over a VLESS (raw/none) TCP tunnel.
func vlessHTTPGet(proxyAddr string, userUUID [16]byte, targetHost string, targetPort int, reqPath string) (string, error) {
	conn, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	var hdr bytes.Buffer
	hdr.WriteByte(0x00) // VLESS version 0
	hdr.Write(userUUID[:])
	hdr.WriteByte(0x00) // addons length 0
	hdr.WriteByte(0x01) // command: TCP
	_ = binary.Write(&hdr, binary.BigEndian, uint16(targetPort))

	if ip := net.ParseIP(targetHost); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			hdr.WriteByte(0x01) // IPv4
			hdr.Write(ip4)
		} else {
			hdr.WriteByte(0x03) // IPv6
			hdr.Write(ip.To16())
		}
	} else {
		hdr.WriteByte(0x02) // domain
		hdr.WriteByte(byte(len(targetHost)))
		hdr.WriteString(targetHost)
	}

	reqLine := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s:%d\r\nConnection: close\r\n\r\n", reqPath, targetHost, targetPort)
	hdr.WriteString(reqLine)
	if _, err := conn.Write(hdr.Bytes()); err != nil {
		return "", err
	}

	br := bufio.NewReader(conn)
	respVer, err := br.ReadByte()
	if err != nil {
		return "", fmt.Errorf("read vless response version: %w", err)
	}
	if respVer != 0x00 {
		return "", fmt.Errorf("unexpected vless response version: %d", respVer)
	}
	addonLen, err := br.ReadByte()
	if err != nil {
		return "", fmt.Errorf("read vless addon len: %w", err)
	}
	if addonLen > 0 {
		if _, err := io.CopyN(io.Discard, br, int64(addonLen)); err != nil {
			return "", fmt.Errorf("discard vless addons: %w", err)
		}
	}

	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return "", fmt.Errorf("read tunneled http response: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read tunneled http body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return string(body), nil
}

func startPhase3MasterServer(t *testing.T) (
	repo *storage.TrafficRepository,
	adminTok string,
	rt *SubseekRuntime,
	p2 *Phase2Runtime,
	ts *httptest.Server,
) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	subscribeDir := filepath.Join(tmp, "subscribes")
	if err := os.MkdirAll(subscribeDir, 0o755); err != nil {
		t.Fatalf("mkdir subscribes: %v", err)
	}
	var err error
	repo, err = storage.NewTrafficRepository(filepath.Join(tmp, "traffic.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	if err := repo.CreateUser(ctx, "admin", "admin@example.com", "Admin", "hash", "admin", ""); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sysCfg, _ := repo.GetSystemConfig(ctx)
	sysCfg.EnableSubInfoNodes = true
	sysCfg.SubInfoV2RayOnly = false
	sysCfg.EnableSubTrafficHeader = true
	if err := repo.UpdateSystemConfig(ctx, sysCfg); err != nil {
		t.Fatalf("UpdateSystemConfig: %v", err)
	}

	tokenStore := auth.NewTokenStore(time.Hour)
	adminTok, _, err = tokenStore.Issue("admin")
	if err != nil {
		t.Fatalf("issue admin token: %v", err)
	}
	userRepo := auth.NewRepositoryAdapter(repo)
	mux := http.NewServeMux()
	mux.Handle("/api/admin/users", auth.RequireAdmin(tokenStore, userRepo, handler.NewUserListHandler(repo)))
	mux.Handle("/api/admin/users/create", auth.RequireAdmin(tokenStore, userRepo, handler.NewUserCreateHandler(repo)))
	mux.Handle("/api/admin/users/", auth.RequireAdmin(tokenStore, userRepo, handler.NewUserSubscriptionsHandler(repo)))
	nodesHandler := handler.NewConfigurableNodesHandler(repo, subscribeDir)
	mux.Handle("/api/admin/nodes", auth.RequireAdmin(tokenStore, userRepo, nodesHandler))
	mux.Handle("/api/admin/nodes/", auth.RequireAdmin(tokenStore, userRepo, nodesHandler))
	subscriptionHandler := handler.NewSubscriptionHandlerConcrete(repo, subscribeDir)
	mux.Handle("/api/clash/subscribe", handler.NewSubscriptionEndpoint(tokenStore, repo, subscribeDir))
	shortLinkHandler := handler.NewShortLinkHandler(repo, subscriptionHandler)

	speedTesterWS := handler.NewSpeedTesterWSHandler(repo)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.Trim(r.URL.Path, "/")
		if len(path) >= 2 && isAlphanumeric(path) && !reservedFrontendRoutes[path] {
			if shortLinkHandler.TryServe(w, r) {
				return
			}
		}
		web.Handler().ServeHTTP(w, r)
	})

	allowed := []string{"*"}
	rt, err = wireSubseekServices(ctx, mux, repo, tokenStore, userRepo, allowed)
	if err != nil {
		t.Fatalf("wireSubseekServices: %v", err)
	}
	p2, err = wirePhase2Services(ctx, mux, repo, tokenStore, userRepo, rt, speedTesterWS, allowed)
	if err != nil {
		rt.Stop()
		t.Fatalf("wirePhase2Services: %v", err)
	}
	rt.Phase2 = p2
	subscriptionHandler.SetBillingService(rt.BillingSvc)
	subscriptionHandler.SetInboundEntryResolver(p2.ForwardSvc)
	nodesHandler.
		WithInboundStore(rt.InboundStore).
		WithNodeSyncer(rt.NodeSyncer).
		WithConfigChanged(func(ctx context.Context, serverID int64) {
			_ = rt.Compiler.SyncServerFullConfig(ctx, serverID)
		}).
		WithEntryResolver(p2.ForwardSvc.ResolveInboundEntry)

	ts = httptest.NewServer(withCORS(mux, allowed))
	t.Cleanup(func() {
		ts.Close()
		rt.Stop()
		_ = repo.Close()
		handler.SetDefaultBillingService(nil)
		handler.SetDefaultInboundEntryResolver(nil)
		handler.SetDefaultProxyBuilder(nil)
		handler.SetDefaultTrafficDashboardHub(nil)
		handler.SetDefaultUserCreatePackageBinder(nil)
	})
	return repo, adminTok, rt, p2, ts
}

func waitTCPListen(t *testing.T, addr string, timeout time.Duration, logs *bytes.Buffer) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("port %s did not start listening within %s\nagent logs:\n%s", addr, timeout, logs.String())
}

func TestPhase3FullClosedLoopE2E(t *testing.T) {
	t.Setenv("SUBSEEK_ALLOW_LOOPBACK_AGENT", "1")
	t.Setenv("SUBSEEK_MASTER_URL", "http://127.0.0.1:0")

	ctx, cancelAll := context.WithCancel(context.Background())
	defer cancelAll()

	agentBin := buildRealAgentBinary(t)
	repo, adminTok, rt, _, ts := startPhase3MasterServer(t)

	// Local target HTTP server serving exact payloads per path.
	payload10K := strings.Repeat("A", 10240)
	payload20K := strings.Repeat("B", 20480)
	payload40K := strings.Repeat("C", 40960)
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/10k":
			_, _ = io.WriteString(w, payload10K)
		case "/20k":
			_, _ = io.WriteString(w, payload20K)
		case "/40k":
			_, _ = io.WriteString(w, payload40K)
		default:
			_, _ = io.WriteString(w, "phase3-ok")
		}
	}))
	defer targetSrv.Close()
	targetHost, targetPortStr, err := net.SplitHostPort(strings.TrimPrefix(targetSrv.URL, "http://"))
	if err != nil {
		t.Fatalf("parse target addr: %v", err)
	}
	var targetPort int
	_, _ = fmt.Sscanf(targetPortStr, "%d", &targetPort)

	// =========================================================================
	// Stage 1: Server + Dual-multiplier Xray inbounds -> nodes bidirectional sync
	// =========================================================================
	expiresAt := time.Now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339)
	st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers", map[string]any{
		"name":             "p3-main",
		"host":             "127.0.0.1",
		"role":             agenthub.RoleFull,
		"comm_mode":        agenthub.CommWS,
		"xray_mode":        agenthub.XrayEmbedded,
		"expires_at":       expiresAt,
		"renewal_price":    99.5,
		"renewal_currency": "CNY",
		"renewal_cycle":    "monthly",
	})
	if st != http.StatusCreated {
		t.Fatalf("create server failed: status=%d body=%s", st, string(raw))
	}
	var srvResp struct {
		Server     agenthub.ServerRecord `json:"server"`
		AgentToken string                `json:"agent_token"`
		HMACSecret string                `json:"hmac_secret"`
	}
	if err := json.Unmarshal(raw, &srvResp); err != nil {
		t.Fatalf("decode server: %v", err)
	}
	srvID := srvResp.Server.ID

	portA := freeTCPPort(t)
	portB := freeTCPPort(t)
	for portB == portA {
		portB = freeTCPPort(t)
	}
	entryPort := freeTCPPort(t)
	for entryPort == portA || entryPort == portB {
		entryPort = freeTCPPort(t)
	}

	createInbound := func(tag, remark string, port int, mult float64) xraywizard.InboundRecord {
		t.Helper()
		st, body := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/xray/inbounds", map[string]any{
			"server_id": srvID,
			"build": map[string]any{
				"tag":       tag,
				"remark":    remark,
				"listen":    "127.0.0.1",
				"port":      port,
				"protocol":  "vless",
				"transport": "raw",
				"security":  "none",
			},
			"traffic_multiplier": mult,
			"enabled":            true,
		})
		if st != http.StatusCreated {
			t.Fatalf("create inbound %s status=%d body=%s", tag, st, string(body))
		}
		var out struct {
			Inbound xraywizard.InboundRecord `json:"inbound"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode inbound %s: %v", tag, err)
		}
		return out.Inbound
	}

	inbA := createInbound("vless-1x", "Alpha-1x", portA, 1.0)
	inbB := createInbound("vless-2x", "Beta-2x", portB, 2.0)

	// Assert nodes table auto-synced both inbounds with full Clash config.
	type nodeDTO struct {
		ID               int64    `json:"id"`
		NodeName         string   `json:"node_name"`
		ClashConfig      string   `json:"clash_config"`
		Tags             []string `json:"tags"`
		ManagedServerID  *int64   `json:"managed_server_id"`
		ManagedInboundID *int64   `json:"managed_inbound_id"`
	}
	listNodes := func() []nodeDTO {
		t.Helper()
		st, body := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodGet, "/api/admin/nodes", nil)
		if st != http.StatusOK {
			t.Fatalf("GET /api/admin/nodes status=%d body=%s", st, string(body))
		}
		var resp struct {
			Nodes []nodeDTO `json:"nodes"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("decode nodes: %v", err)
		}
		return resp.Nodes
	}
	nodes := listNodes()
	var nodeA, nodeB *nodeDTO
	for i := range nodes {
		if nodes[i].ManagedInboundID != nil && *nodes[i].ManagedInboundID == inbA.ID {
			nodeA = &nodes[i]
		}
		if nodes[i].ManagedInboundID != nil && *nodes[i].ManagedInboundID == inbB.ID {
			nodeB = &nodes[i]
		}
	}
	if nodeA == nil || nodeB == nil {
		t.Fatalf("expected both inbounds auto-synced into nodes, got %+v", nodes)
	}
	if nodeA.ManagedServerID == nil || *nodeA.ManagedServerID != srvID || strings.TrimSpace(nodeA.ClashConfig) == "" {
		t.Fatalf("nodeA missing managed metadata or clash_config: %+v", nodeA)
	}
	if nodeB.ManagedServerID == nil || *nodeB.ManagedServerID != srvID || strings.TrimSpace(nodeB.ClashConfig) == "" {
		t.Fatalf("nodeB missing managed metadata or clash_config: %+v", nodeB)
	}

	// Tag Node A, then update Inbound A remark -> custom tag MUST be preserved.
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, fmt.Sprintf("/api/admin/nodes/%d", nodeA.ID), map[string]any{
		"tags": []string{"vip-custom", "keep-me"},
	})
	if st != http.StatusOK {
		t.Fatalf("tag nodeA status=%d body=%s", st, string(raw))
	}
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, fmt.Sprintf("/api/xray/inbounds/%d", inbA.ID), map[string]any{
		"server_id": srvID,
		"build": map[string]any{
			"tag":       "vless-1x",
			"remark":    "Alpha-1x-Updated",
			"listen":    "127.0.0.1",
			"port":      portA,
			"protocol":  "vless",
			"transport": "raw",
			"security":  "none",
		},
		"traffic_multiplier": 1.0,
		"enabled":            true,
	})
	if st != http.StatusOK {
		t.Fatalf("update inboundA status=%d body=%s", st, string(raw))
	}
	nodesAfter := listNodes()
	var nodeAAfter *nodeDTO
	for i := range nodesAfter {
		if nodesAfter[i].ID == nodeA.ID {
			nodeAAfter = &nodesAfter[i]
		}
	}
	if nodeAAfter == nil || !slices.Contains(nodeAAfter.Tags, "vip-custom") || !slices.Contains(nodeAAfter.Tags, "keep-me") {
		t.Fatalf("expected custom tags preserved after inbound update, got %+v", nodeAAfter)
	}

	// =========================================================================
	// Stage 2: Forward chain + Package + User bind + Real subseek-agent process
	// =========================================================================
	enabledTrue := true
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/admin/forward/chains", map[string]any{
		"name":              "p3-entry-to-inbA",
		"mode":              forward.ModeClassic,
		"entry_domain":      "127.0.0.1",
		"engine_preference": forward.EngineRelay,
		"enabled":           enabledTrue,
		"auto_sync":         true,
		"classic": map[string]any{
			"entry_server_id":   srvID,
			"target_type":       forward.NodeXrayInbound,
			"target_inbound_id": inbA.ID,
			"target_host":       "127.0.0.1",
			"target_port":       portA,
			"listen_port":       entryPort,
			"protocol":          forward.ProtoTCP,
		},
	})
	if st != http.StatusCreated {
		t.Fatalf("create forward chain status=%d body=%s", st, string(raw))
	}

	const pkgLimit int64 = 100000
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/admin/packages", map[string]any{
		"name":                "Phase3Quota100K",
		"traffic_limit_bytes": pkgLimit,
		"billing_direction":   billing.BillingDirectionBoth,
		"duration_days":       30,
		"speed_limit_mbps":    0,
		"enabled":             true,
	})
	if st != http.StatusCreated {
		t.Fatalf("create package status=%d body=%s", st, string(raw))
	}
	var pkg billing.Package
	if err := json.Unmarshal(raw, &pkg); err != nil {
		t.Fatalf("decode package: %v", err)
	}

	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, fmt.Sprintf("/api/admin/packages/%d/nodes", pkg.ID), map[string]any{
		"nodes": []map[string]any{
			{"inbound_id": inbA.ID, "custom_name": "Node-A", "sort_order": 1, "multiplier_override": -1, "speed_override_mbps": -1, "enabled": true},
			{"inbound_id": inbB.ID, "custom_name": "Node-B", "sort_order": 2, "multiplier_override": -1, "speed_override_mbps": -1, "enabled": true},
		},
	})
	if st != http.StatusOK {
		t.Fatalf("bind package nodes status=%d body=%s", st, string(raw))
	}

	// Create user bob directly bound to pkg via POST /api/admin/users/create!
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/admin/users/create", map[string]any{
		"username":           "bob",
		"email":              "bob@example.com",
		"nickname":           "Bob",
		"password":           "BobSecret!234",
		"initial_package_id": pkg.ID,
	})
	if st != http.StatusOK {
		t.Fatalf("create user bob with initial_package_id status=%d body=%s", st, string(raw))
	}
	bobUPs, err := rt.BillingSvc.ListUserPackages(ctx, "bob")
	if err != nil || len(bobUPs) != 1 {
		t.Fatalf("expected 1 bound user_package for bob, got %+v err=%v", bobUPs, err)
	}
	bobUP := bobUPs[0]
	if bobUP.SubShortCode == "" {
		t.Fatalf("expected auto-generated sub_short_code on bound user_package, got %+v", bobUP)
	}
	bobSubToken, err := repo.GetOrCreateUserToken(ctx, "bob")
	if err != nil {
		t.Fatalf("GetOrCreateUserToken(bob): %v", err)
	}

	// Verify aligned /api/admin/users/overview fields & /reset-token & QR login roundtrip.
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodGet, "/api/admin/users/overview", nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/admin/users/overview status=%d body=%s", st, string(raw))
	}
	var ovResp struct {
		Users []map[string]any `json:"users"`
	}
	if err := json.Unmarshal(raw, &ovResp); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	var bobOv map[string]any
	for _, u := range ovResp.Users {
		if u["username"] == "bob" {
			bobOv = u
		}
	}
	if bobOv == nil || bobOv["primary_package_name"] != "Phase3Quota100K" || int(bobOv["active_package_count"].(float64)) != 1 || bobOv["traffic_limit_bytes"] == nil {
		t.Fatalf("unexpected bob overview fields: %+v", bobOv)
	}
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/admin/users/bob/reset-token", nil)
	if st != http.StatusOK {
		t.Fatalf("POST /api/admin/users/bob/reset-token status=%d body=%s", st, string(raw))
	}
	var resetTokResp struct {
		Token         string `json:"token"`
		UserShortCode string `json:"user_short_code"`
	}
	if err := json.Unmarshal(raw, &resetTokResp); err != nil || resetTokResp.Token == "" || resetTokResp.Token == bobSubToken {
		t.Fatalf("expected rotated token, got %s err=%v", string(raw), err)
	}
	bobSubToken = resetTokResp.Token

	// QR login issue -> exchange via qr_token.
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/user/qr-login", nil)
	if st != http.StatusOK {
		t.Fatalf("POST /api/user/qr-login status=%d body=%s", st, string(raw))
	}
	var qrIssue struct {
		Token    string `json:"token"`
		QRToken  string `json:"qr_token"`
		LoginURL string `json:"login_url"`
	}
	if err := json.Unmarshal(raw, &qrIssue); err != nil || qrIssue.QRToken == "" || !strings.Contains(qrIssue.LoginURL, "/login?qr_token=") {
		t.Fatalf("unexpected qr-login response: %s", string(raw))
	}
	st, raw = doJSONReq(t, ts.Client(), http.MethodPost, ts.URL+"/api/login/qr", nil, map[string]any{"qr_token": qrIssue.QRToken})
	if st != http.StatusOK || !strings.Contains(string(raw), `"token":`) {
		t.Fatalf("POST /api/login/qr with qr_token failed: status=%d body=%s", st, string(raw))
	}

	// Start real subseek-agent process connecting via WS.
	_, agentLogs := startRealAgent(t, ctx, agentBin, ts.URL, agenthub.RoleFull, srvResp.AgentToken, srvResp.HMACSecret, srvID)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if srv, err := rt.ServerStore.GetServerByID(ctx, srvID); err == nil && srv.Status == agenthub.StatusOnline && rt.Hub.IsServerConnected(srvID) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !rt.Hub.IsServerConnected(srvID) {
		t.Fatalf("agent failed to connect\nagent logs:\n%s", agentLogs.String())
	}

	waitTCPListen(t, fmt.Sprintf("127.0.0.1:%d", portA), 15*time.Second, agentLogs)
	waitTCPListen(t, fmt.Sprintf("127.0.0.1:%d", portB), 15*time.Second, agentLogs)
	waitTCPListen(t, fmt.Sprintf("127.0.0.1:%d", entryPort), 15*time.Second, agentLogs)

	// Verify live agent logs RPC.
	st, raw = doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodGet, fmt.Sprintf("/api/servers/%d/logs?lines=50", srvID), nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/servers/%d/logs status=%d body=%s", srvID, st, string(raw))
	}
	var logsResp agenthub.AgentLogsResponse
	if err := json.Unmarshal(raw, &logsResp); err != nil || !logsResp.OK || (len(logsResp.Lines) == 0 && len(logsResp.RawLines) == 0) {
		t.Fatalf("expected non-empty agent logs, got status=%d body=%s err=%v", st, string(raw), err)
	}

	// =========================================================================
	// Stage 3: Multi-client subscription fetch + forward rewrite + real proxy traffic
	// =========================================================================
	fetchSub := func(path string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatalf("new req %s: %v", path, err)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, body
	}

	clashResp, clashBody := fetchSub("/" + bobUP.SubShortCode + "?t=clash")
	if clashResp.StatusCode != http.StatusOK {
		t.Fatalf("clash sub status=%d body=%s", clashResp.StatusCode, string(clashBody))
	}
	userInfo := clashResp.Header.Get("subscription-userinfo")
	if !strings.Contains(userInfo, "total=100000") || !strings.Contains(userInfo, "expire=") {
		t.Fatalf("unexpected subscription-userinfo header: %q", userInfo)
	}

	var clashDoc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(clashBody, &clashDoc); err != nil {
		t.Fatalf("parse clash yaml: %v\nbody:\n%s", err, string(clashBody))
	}
	var foundInfoNode, foundNodeA, foundNodeB bool
	var parsedEntryHost string
	var parsedEntryPort int
	var parsedUUID string
	for _, p := range clashDoc.Proxies {
		name, _ := p["name"].(string)
		if strings.Contains(name, "⌛剩余流量") || strings.Contains(name, "📅过期时间") {
			foundInfoNode = true
		}
		if strings.HasPrefix(name, "Node-A") {
			foundNodeA = true
			parsedEntryHost, _ = p["server"].(string)
			parsedEntryPort = toInt(p["port"])
			parsedUUID, _ = p["uuid"].(string)
		}
		if strings.HasPrefix(name, "Node-B") {
			foundNodeB = true
			if !strings.Contains(name, "[2x]") {
				t.Fatalf("expected Node-B to contain [2x] multiplier tag, got %q", name)
			}
			if u, _ := p["uuid"].(string); u != bobUP.CredentialUUID {
				t.Fatalf("Node-B uuid mismatch: got %q want %q", u, bobUP.CredentialUUID)
			}
			if gotPort := toInt(p["port"]); gotPort != portB {
				t.Fatalf("Node-B port mismatch: got %d want %d", gotPort, portB)
			}
		}
	}
	if !foundInfoNode || !foundNodeA || !foundNodeB {
		t.Fatalf("missing expected clash nodes (info=%v A=%v B=%v)\nproxies=%+v", foundInfoNode, foundNodeA, foundNodeB, clashDoc.Proxies)
	}
	if parsedEntryHost != "127.0.0.1" || parsedEntryPort != entryPort || parsedUUID != bobUP.CredentialUUID {
		t.Fatalf("Node-A forward rewrite or uuid mismatch: host=%q port=%d(want %d) uuid=%q(want %q)",
			parsedEntryHost, parsedEntryPort, entryPort, parsedUUID, bobUP.CredentialUUID)
	}

	// Verify sing-box JSON subscription.
	sbResp, sbBody := fetchSub("/api/clash/subscribe?token=" + bobSubToken + "&t=sing-box")
	if sbResp.StatusCode != http.StatusOK {
		t.Fatalf("sing-box sub status=%d body=%s", sbResp.StatusCode, string(sbBody))
	}
	var sbDoc struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(sbBody, &sbDoc); err != nil {
		t.Fatalf("parse sing-box json: %v\nbody:\n%s", err, string(sbBody))
	}
	sbMatchedA := false
	for _, ob := range sbDoc.Outbounds {
		if ob["type"] == "vless" && ob["uuid"] == bobUP.CredentialUUID && ob["server"] == "127.0.0.1" && toInt(ob["server_port"]) == entryPort {
			sbMatchedA = true
		}
	}
	if !sbMatchedA {
		t.Fatalf("expected sing-box VLESS outbound rewritten to 127.0.0.1:%d with bob UUID, got %s", entryPort, string(sbBody))
	}

	// Verify v2ray & surge subscriptions return valid HTTP 200 content.
	v2Resp, v2Body := fetchSub("/api/clash/subscribe?token=" + bobSubToken + "&t=v2ray")
	if v2Resp.StatusCode != http.StatusOK {
		t.Fatalf("v2ray sub status=%d body=%s", v2Resp.StatusCode, string(v2Body))
	}
	decodedV2, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(v2Body)))
	if err != nil || !strings.Contains(string(decodedV2), bobUP.CredentialUUID) {
		t.Fatalf("expected valid base64 v2ray sub containing bob UUID, err=%v decoded=%q", err, string(decodedV2))
	}
	surgeResp, surgeBody := fetchSub("/api/clash/subscribe?token=" + bobSubToken + "&t=surge")
	if surgeResp.StatusCode != http.StatusOK || strings.TrimSpace(string(surgeBody)) == "" {
		t.Fatalf("surge sub status=%d body=%s", surgeResp.StatusCode, string(surgeBody))
	}

	// =========================================================================
	// Stage 4: Concurrent dual-inbound billing + 8D node ledger + instant cutoff
	// =========================================================================
	bobUUIDBytes := parseUUID16(t, parsedUUID)
	entryAddr := fmt.Sprintf("%s:%d", parsedEntryHost, parsedEntryPort)
	inboundBAddr := fmt.Sprintf("127.0.0.1:%d", portB)

	// Send initial requests concurrently through forward->A (1x, 10KB) and B (2x, 20KB) in the same stats window.
	var wg sync.WaitGroup
	var errA, errB error
	var bodyA, bodyB string
	wg.Add(2)
	go func() {
		defer wg.Done()
		bodyA, errA = vlessHTTPGet(entryAddr, bobUUIDBytes, targetHost, targetPort, "/10k")
	}()
	go func() {
		defer wg.Done()
		bodyB, errB = vlessHTTPGet(inboundBAddr, bobUUIDBytes, targetHost, targetPort, "/20k")
	}()
	wg.Wait()
	if errA != nil || bodyA != payload10K {
		t.Fatalf("proxy via forward chain entryPort->portA failed: err=%v len=%d/%d\nagent logs:\n%s",
			errA, len(bodyA), len(payload10K), agentLogs.String())
	}
	if errB != nil || bodyB != payload20K {
		t.Fatalf("proxy via inboundB failed: err=%v len=%d/%d\nagent logs:\n%s",
			errB, len(bodyB), len(payload20K), agentLogs.String())
	}

	// Wait for agent stats.report to deliver both inbound A and B rows to 8D ledger.
	var rowA, rowB *ledger.LedgerRow
	billDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(billDeadline) {
		st, lRaw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodGet, "/api/traffic-ledger?dimension=node", nil)
		if st == http.StatusOK {
			var page ledger.LedgerPage
			if json.Unmarshal(lRaw, &page) == nil {
				rowA, rowB = nil, nil
				for i := range page.Rows {
					r := &page.Rows[i]
					if r.InboundTag == "vless-1x" && r.DownlinkBytes >= int64(len(payload10K)) {
						rowA = r
					}
					if r.InboundTag == "vless-2x" && r.DownlinkBytes >= int64(len(payload20K)) {
						rowB = r
					}
				}
				if rowA != nil && rowB != nil {
					break
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if rowA == nil || rowB == nil {
		_, lRaw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodGet, "/api/traffic-ledger?dimension=node", nil)
		t.Fatalf("expected both vless-1x and vless-2x rows in node ledger, got %s\nagent logs:\n%s", string(lRaw), agentLogs.String())
	}

	wantBilledA := rowA.UplinkBytes + rowA.DownlinkBytes
	wantBilledB := (rowB.UplinkBytes + rowB.DownlinkBytes) * 2
	if rowA.BilledBytes != wantBilledA {
		t.Fatalf("vless-1x billed mismatch: got %d want %d (up=%d down=%d)", rowA.BilledBytes, wantBilledA, rowA.UplinkBytes, rowA.DownlinkBytes)
	}
	if rowB.BilledBytes != wantBilledB {
		t.Fatalf("vless-2x billed mismatch: got %d want %d (up=%d down=%d)", rowB.BilledBytes, wantBilledB, rowB.UplinkBytes, rowB.DownlinkBytes)
	}
	upMid, err := rt.BillingSvc.GetUserPackage(ctx, bobUP.ID)
	if err != nil {
		t.Fatalf("GetUserPackage mid: %v", err)
	}
	if upMid.TrafficBilled != rowA.BilledBytes+rowB.BilledBytes {
		t.Fatalf("UserPackage.TrafficBilled mismatch: got %d want %d (A=%d B=%d)",
			upMid.TrafficBilled, rowA.BilledBytes+rowB.BilledBytes, rowA.BilledBytes, rowB.BilledBytes)
	}

	// Push traffic via 2.0x inbound B to exceed 100,000 bytes total billed.
	bodyOver, errOver := vlessHTTPGet(inboundBAddr, bobUUIDBytes, targetHost, targetPort, "/40k")
	if errOver != nil || bodyOver != payload40K {
		t.Fatalf("over-quota proxy via inboundB failed: err=%v len=%d/%d", errOver, len(bodyOver), len(payload40K))
	}

	exhaustDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(exhaustDeadline) {
		upNow, _ := rt.BillingSvc.GetUserPackage(ctx, bobUP.ID)
		if upNow.Status == billing.StatusExhausted {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	upFinal, _ := rt.BillingSvc.GetUserPackage(ctx, bobUP.ID)
	if upFinal.Status != billing.StatusExhausted {
		t.Fatalf("expected user package status=exhausted, got %q (billed=%d limit=%d)\nagent logs:\n%s",
			upFinal.Status, upFinal.TrafficBilled, pkgLimit, agentLogs.String())
	}

	// Verify live delta.remove_users revoked credential on subseek-agent.
	revokeDeadline := time.Now().Add(5 * time.Second)
	for {
		_, errA2 := vlessHTTPGet(entryAddr, bobUUIDBytes, targetHost, targetPort, "/")
		_, errB2 := vlessHTTPGet(inboundBAddr, bobUUIDBytes, targetHost, targetPort, "/")
		if errA2 != nil && errB2 != nil {
			break
		}
		if time.Now().After(revokeDeadline) {
			t.Fatalf("expected revoked credential to fail on both inbounds after exhaustion (errA=%v errB=%v)", errA2, errB2)
		}
		time.Sleep(150 * time.Millisecond)
	}

	// Verify immediate subscription cutoff on both short code and token endpoints.
	for _, subPath := range []string{
		"/" + bobUP.SubShortCode + "?t=clash",
		"/api/clash/subscribe?token=" + bobSubToken,
	} {
		resp, body := fetchSub(subPath)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "⚠️ 订阅已过期") {
			t.Fatalf("expected exhausted subscription %s to return tokenInvalidYAML, got status=%d body=%s",
				subPath, resp.StatusCode, string(body))
		}
	}
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}
