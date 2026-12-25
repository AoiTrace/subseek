package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/federation"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/handler"
	"github.com/AoiTrace/subseek/internal/mcp"
	"github.com/AoiTrace/subseek/internal/probe"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/tgbot"
	"github.com/AoiTrace/subseek/internal/web"
)

func findSubseekAgentRepo(t *testing.T) string {
	t.Helper()
	var candidates []string
	if envDir := strings.TrimSpace(os.Getenv("SUBSEEK_AGENT_DIR")); envDir != "" {
		candidates = append(candidates, envDir)
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates,
			filepath.Join(wd, "..", "..", "..", "subseek-agent"),
			filepath.Join(wd, "..", "subseek-agent"),
		)
	}
	candidates = append(candidates,
		filepath.Join("..", "..", "..", "subseek-agent"),
		filepath.Join("..", "subseek-agent"),
	)
	for _, c := range candidates {
		if info, err := os.Stat(filepath.Join(c, "cmd", "subseek-agent", "main.go")); err == nil && !info.IsDir() {
			abs, _ := filepath.Abs(c)
			return abs
		}
	}
	t.Skip("subseek-agent sibling repo not found")
	return ""
}

func buildRealAgentBinary(t *testing.T) string {
	t.Helper()
	repoDir := findSubseekAgentRepo(t)
	binPath := filepath.Join(t.TempDir(), "subseek-agent")
	if runtime.GOOS == "windows" {
		binPath += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", binPath, "./cmd/subseek-agent")
	cmd.Dir = repoDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build subseek-agent failed: %v\n%s", err, string(out))
	}
	return binPath
}

type syncedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startRealAgent(t *testing.T, ctx context.Context, binPath, masterURL, role, token, secret string, serverID int64) (*exec.Cmd, *syncedBuffer) {
	t.Helper()
	tmpDir := t.TempDir()
	cfg := map[string]any{
		"server_id":              serverID,
		"token":                  token,
		"secret":                 secret,
		"role":                   role,
		"mode":                   "ws",
		"master_url":             masterURL,
		"heartbeat_interval_sec": 1,
		"stats_interval_sec":     1,
		"pull_interval_sec":      5,
		"xray_mode":              "embedded",
		"forward_engine":         "relay",
		"state_file":             filepath.Join(tmpDir, "state.json"),
		"geodata_dir":            filepath.Join(tmpDir, "geodata"),
		"xray_conf_dir":          filepath.Join(tmpDir, "confdir"),
		"nginx_conf_dir":         filepath.Join(tmpDir, "nginx"),
		"nginx_cert_dir":         filepath.Join(tmpDir, "certs"),
	}
	cfgPath := filepath.Join(tmpDir, "agent.json")
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("write agent config: %v", err)
	}
	cmd := exec.CommandContext(ctx, binPath, "-config", cfgPath)
	var logs syncedBuffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start subseek-agent: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	return cmd, &logs
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("alloc tcp port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func freeBothPort(t *testing.T) int {
	t.Helper()
	for range 30 {
		p := freeTCPPort(t)
		pc, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			_ = pc.Close()
			return p
		}
	}
	t.Fatalf("failed to allocate free TCP+UDP port")
	return 0
}

func startLocalEchoServers(t *testing.T) (port int, closeFn func()) {
	t.Helper()
	var tcpLn net.Listener
	var udpPC net.PacketConn
	for range 30 {
		p := freeTCPPort(t)
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			continue
		}
		pc, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			_ = ln.Close()
			continue
		}
		tcpLn, udpPC, port = ln, pc, p
		break
	}
	if tcpLn == nil {
		t.Fatalf("failed to start dual TCP+UDP echo server")
	}
	go func() {
		for {
			conn, err := tcpLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(conn)
		}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, err := udpPC.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = udpPC.WriteTo(buf[:n], addr)
		}
	}()
	return port, func() {
		_ = tcpLn.Close()
		_ = udpPC.Close()
	}
}

func signTGWebAppInitData(botToken string, userID int64, username string, authDate time.Time) string {
	userJSON, _ := json.Marshal(map[string]any{
		"id":         userID,
		"first_name": "Alice",
		"username":   username,
	})
	params := map[string]string{
		"auth_date":   strconv.FormatInt(authDate.UTC().Unix(), 10),
		"query_id":    "AAHdF6IQAAAAAN0XohDhrOrc",
		"user":        string(userJSON),
		"start_param": "subseek",
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+params[k])
	}
	dataCheck := strings.Join(lines, "\n")

	secMAC := hmac.New(sha256.New, []byte("WebAppData"))
	secMAC.Write([]byte(botToken))
	secret := secMAC.Sum(nil)

	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(dataCheck))
	sig := hex.EncodeToString(mac.Sum(nil))

	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	q.Set("hash", sig)
	return q.Encode()
}

func startMasterTestServer(t *testing.T, name string) (
	repo *storage.TrafficRepository,
	tokenStore *auth.TokenStore,
	adminTok string,
	aliceTok string,
	rt *SubseekRuntime,
	p2 *Phase2Runtime,
	ts *httptest.Server,
) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), name+".db")
	var err error
	repo, err = storage.NewTrafficRepository(dbPath)
	if err != nil {
		t.Fatalf("NewTrafficRepository(%s): %v", name, err)
	}
	if err := repo.CreateUser(ctx, "admin", "admin@example.com", "Admin", "hash", "admin", ""); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := repo.CreateUser(ctx, "alice", "alice@example.com", "Alice", "hash", "user", ""); err != nil {
		t.Fatalf("create alice: %v", err)
	}
	tokenStore = auth.NewTokenStore(time.Hour)
	adminTok, _, err = tokenStore.Issue("admin")
	if err != nil {
		t.Fatalf("issue admin token: %v", err)
	}
	aliceTok, _, err = tokenStore.Issue("alice")
	if err != nil {
		t.Fatalf("issue alice token: %v", err)
	}
	userRepo := auth.NewRepositoryAdapter(repo)
	mux := http.NewServeMux()
	speedTesterWS := handler.NewSpeedTesterWSHandler(repo)
	mux.Handle("/api/speedtest/tester/ws", speedTesterWS)
	mux.Handle("/", web.Handler())

	allowed := []string{"*"}
	rt, err = wireSubseekServices(ctx, mux, repo, tokenStore, userRepo, allowed)
	if err != nil {
		t.Fatalf("wireSubseekServices(%s): %v", name, err)
	}
	p2, err = wirePhase2Services(ctx, mux, repo, tokenStore, userRepo, rt, speedTesterWS, allowed)
	if err != nil {
		rt.Stop()
		t.Fatalf("wirePhase2Services(%s): %v", name, err)
	}
	rt.Phase2 = p2

	silent := handler.NewSilentModeManager(repo, tokenStore)
	silent.SetProbeDisguiseCheck(func() bool {
		m, merr := p2.ProbeSvc.GetPublicMode(context.Background())
		return merr == nil && m.DisguiseMode
	})
	wrapped := withCORS(silent.Middleware(handler.OperationAuditMiddleware(mux, repo, tokenStore)), allowed)
	ts = httptest.NewServer(wrapped)
	t.Cleanup(func() {
		ts.Close()
		rt.Stop()
		_ = repo.Close()
	})
	return repo, tokenStore, adminTok, aliceTok, rt, p2, ts
}

func doJSONReq(t *testing.T, client *http.Client, method, fullURL string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode json: %v", err)
		}
	}
	req, err := http.NewRequest(method, fullURL, &buf)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, fullURL, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func TestPhase2_DualProcessEndToEnd(t *testing.T) {
	t.Setenv("SUBSEEK_ALLOW_LOOPBACK_AGENT", "1")
	t.Setenv("SUBSEEK_MASTER_URL", "http://127.0.0.1:0")

	ctx, cancelAll := context.WithCancel(context.Background())
	defer cancelAll()

	// Build real compiled subseek-agent binary.
	agentBin := buildRealAgentBinary(t)

	// Start Owner Master and Consumer Master.
	ownerRepo, _, ownerAdminTok, ownerAliceTok, ownerRT, ownerP2, ownerTS := startMasterTestServer(t, "owner")
	_, _, consAdminTok, _, _, consP2, consTS := startMasterTestServer(t, "consumer")

	// Zero-idle-overhead assertion right after boot (before enabling any optional loops).
	if ownerP2.TGBotSvc.ActiveWorkerCount() != 0 {
		t.Fatalf("expected 0 tgbot workers at idle boot, got %d", ownerP2.TGBotSvc.ActiveWorkerCount())
	}
	if ownerP2.ProbeSvc.SchedulerRunning() {
		t.Fatalf("expected probe scheduler stopped at idle boot")
	}
	if ownerP2.SpeedbenchSvc.ActiveBatchWorkers() != 0 {
		t.Fatalf("expected 0 speedbench workers at idle boot, got %d", ownerP2.SpeedbenchSvc.ActiveBatchWorkers())
	}
	if st := ownerP2.MeshSvc.Status(ctx); st.Running || st.SupervisorOn {
		t.Fatalf("expected mesh disabled at idle boot, got %+v", st)
	}

	// 1. Register Entry (full) & Landing (lite_landing) servers on Owner Master and launch real agents.
	createServer := func(name, role string) (agenthub.ServerRecord, string, string) {
		st, raw := doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/servers", map[string]any{
			"name":      name,
			"host":      "127.0.0.1",
			"role":      role,
			"comm_mode": agenthub.CommWS,
			"xray_mode": agenthub.XrayEmbedded,
		})
		if st != http.StatusCreated {
			t.Fatalf("create server %s status=%d body=%s", name, st, string(raw))
		}
		var resp struct {
			Server     agenthub.ServerRecord `json:"server"`
			AgentToken string                `json:"agent_token"`
			HMACSecret string                `json:"hmac_secret"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode server: %v", err)
		}
		return resp.Server, resp.AgentToken, resp.HMACSecret
	}

	entrySrv, entryTok, entrySec := createServer("e2e-entry", agenthub.RoleFull)
	landSrv, landTok, landSec := createServer("e2e-landing", agenthub.RoleLiteLanding)

	_, entryLogs := startRealAgent(t, ctx, agentBin, ownerTS.URL, agenthub.RoleFull, entryTok, entrySec, entrySrv.ID)
	_, landLogs := startRealAgent(t, ctx, agentBin, ownerTS.URL, agenthub.RoleLiteLanding, landTok, landSec, landSrv.ID)

	waitOnline := func(srvID int64, logs *syncedBuffer) agenthub.ServerRecord {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if srv, err := ownerRT.ServerStore.GetServerByID(ctx, srvID); err == nil &&
				srv.Status == agenthub.StatusOnline && srv.XrayVersion != "" && ownerRT.Hub.IsServerConnected(srvID) {
				return *srv
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("server %d did not come online in time\nagent logs:\n%s", srvID, logs.String())
		return agenthub.ServerRecord{}
	}

	entryOnline := waitOnline(entrySrv.ID, entryLogs)
	landOnline := waitOnline(landSrv.ID, landLogs)

	// Verify XrayVersion purity (NO mmwx, starts with embedded-xray/).
	for _, srv := range []agenthub.ServerRecord{entryOnline, landOnline} {
		if !strings.HasPrefix(srv.XrayVersion, "embedded-xray/") {
			t.Fatalf("server %s expected XrayVersion prefix embedded-xray/, got %q", srv.Name, srv.XrayVersion)
		}
		if strings.Contains(strings.ToLower(srv.XrayVersion), "mmwx") {
			t.Fatalf("server %s XrayVersion contains forbidden mmwx string: %q", srv.Name, srv.XrayVersion)
		}
	}

	// 2. M1: Forwarding (TCP+UDP real bytes), User Self-Forward, Hop Probe, iperf3, ForwardDeltas attribution.
	echoPort, closeEcho := startLocalEchoServers(t)
	defer closeEcho()

	adminFwdPort := freeBothPort(t)
	userFwdPort := freeBothPort(t)
	hopChainPort := freeTCPPort(t)

	// Create package with allow_self_forward=true and forward_multiplier=2.0.
	pkg, err := ownerRT.BillingSvc.CreatePackage(ctx, billing.Package{
		Name:              "ForwardPro",
		TrafficLimitBytes: 10_000_000,
		BillingDirection:  billing.BillingDirectionBoth,
		DurationDays:      30,
		SpeedLimitMbps:    100,
		AllowSelfForward:  true,
		MaxForwardRules:   5,
		ForwardMultiplier: 2.0,
		Enabled:           true,
	})
	if err != nil {
		t.Fatalf("CreatePackage: %v", err)
	}
	userPkg, err := ownerRT.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username:  "alice",
		PackageID: pkg.ID,
		Label:     "alice-fwd",
	})
	if err != nil {
		t.Fatalf("BindUserPackage: %v", err)
	}

	enabledTrue := true
	// Classic entry -> external echo chain (allows user self-forward rules).
	st, raw := doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/forward/chains", map[string]any{
		"name":                    "e2e-echo-chain",
		"mode":                    forward.ModeClassic,
		"allow_user_self_forward": true,
		"engine_preference":       forward.EngineRelay,
		"enabled":                 enabledTrue,
		"auto_sync":               true,
		"classic": map[string]any{
			"entry_server_id": entrySrv.ID,
			"target_type":     forward.NodeExternalTarget,
			"target_host":     "127.0.0.1",
			"target_port":     echoPort,
			"listen_port":     adminFwdPort,
			"protocol":        forward.ProtoBoth,
		},
	})
	if st != http.StatusCreated {
		t.Fatalf("create forward chain status=%d body=%s", st, string(raw))
	}
	var chainResp struct {
		Chain forward.ChainRecord `json:"chain"`
	}
	if err := json.Unmarshal(raw, &chainResp); err != nil {
		t.Fatalf("decode chain: %v", err)
	}

	// User creates self-forward rule on the authorized entry chain (2.0x forward_multiplier!).
	st, raw = doJSONReq(t, ownerTS.Client(), http.MethodPost, ownerTS.URL+"/api/user/forward/rules",
		map[string]string{auth.AuthHeader: ownerAliceTok},
		map[string]any{
			"user_package_id": userPkg.ID,
			"chain_id":        chainResp.Chain.ID,
			"protocol":        forward.ProtoBoth,
			"listen_port":     userFwdPort,
			"target_host":     "127.0.0.1",
			"target_port":     echoPort,
			"remark":          "alice-echo",
		},
	)
	if st != http.StatusCreated {
		t.Fatalf("create user forward rule status=%d body=%s", st, string(raw))
	}
	var aliceRule forward.RuleRecord
	if err := json.Unmarshal(raw, &aliceRule); err != nil {
		t.Fatalf("decode user rule: %v", err)
	}

	// Verify real TCP & UDP bytes flow through the live subseek-agent relay port!
	verifyEchoTCP := func(port int, payload string) {
		t.Helper()
		var conn net.Conn
		var dialErr error
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			conn, dialErr = net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
			if dialErr == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if dialErr != nil {
			t.Fatalf("TCP dial forward port %d failed: %v\nagent logs:\n%s", port, dialErr, entryLogs.String())
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := conn.Write([]byte(payload)); err != nil {
			t.Fatalf("TCP write forward port %d: %v", port, err)
		}
		buf := make([]byte, len(payload))
		if _, err := io.ReadFull(conn, buf); err != nil {
			t.Fatalf("TCP read echo port %d: %v", port, err)
		}
		if string(buf) != payload {
			t.Fatalf("TCP echo mismatch: got %q want %q", string(buf), payload)
		}
	}
	verifyEchoUDP := func(port int, payload string) {
		t.Helper()
		conn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port})
		if err != nil {
			t.Fatalf("UDP dial port %d: %v", port, err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := conn.Write([]byte(payload)); err != nil {
			t.Fatalf("UDP write port %d: %v", port, err)
		}
		buf := make([]byte, len(payload)+64)
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatalf("UDP read echo port %d: %v", port, err)
		}
		if string(buf[:n]) != payload {
			t.Fatalf("UDP echo mismatch: got %q want %q", string(buf[:n]), payload)
		}
	}

	verifyEchoTCP(adminFwdPort, "subseek-m1-admin-tcp-echo-12345")
	verifyEchoUDP(adminFwdPort, "subseek-m1-admin-udp-echo-12345")
	verifyEchoTCP(userFwdPort, strings.Repeat("A", 1024))
	verifyEchoUDP(userFwdPort, "subseek-m1-user-udp-echo-67890")

	// Hop Probe RPC through Master -> real live Entry subseek-agent.
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost,
		"/api/admin/forward/chains/"+chainResp.Chain.ID+"/probe",
		map[string]any{"samples": 3, "timeout_ms": 2000})
	if st != http.StatusOK {
		t.Fatalf("probe chain status=%d body=%s", st, string(raw))
	}
	var probeRep forward.ChainProbeReport
	if err := json.Unmarshal(raw, &probeRep); err != nil || len(probeRep.Results) == 0 || !probeRep.Results[0].OK {
		t.Fatalf("expected successful hop_probe result, got body=%s err=%v", string(raw), err)
	}

	// Entry -> Landing chain for real iperf3 (builtin-tcp fallback) throughput benchmark!
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/forward/chains", map[string]any{
		"name":              "e2e-entry-landing",
		"mode":              forward.ModeClassic,
		"engine_preference": forward.EngineRelay,
		"enabled":           enabledTrue,
		"auto_sync":         true,
		"classic": map[string]any{
			"entry_server_id":  entrySrv.ID,
			"target_type":      forward.NodeLiteLanding,
			"target_server_id": landSrv.ID,
			"target_port":      echoPort,
			"listen_port":      hopChainPort,
			"protocol":         forward.ProtoTCP,
		},
	})
	if st != http.StatusCreated {
		t.Fatalf("create entry-landing chain status=%d body=%s", st, string(raw))
	}
	var elChainResp struct {
		Chain forward.ChainRecord `json:"chain"`
	}
	_ = json.Unmarshal(raw, &elChainResp)

	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost,
		"/api/admin/forward/chains/"+elChainResp.Chain.ID+"/iperf3",
		map[string]any{"duration_sec": 1, "streams": 1})
	if st != http.StatusOK {
		t.Fatalf("iperf3 chain status=%d body=%s", st, string(raw))
	}
	var iperfRep forward.ChainIperf3Report
	if err := json.Unmarshal(raw, &iperfRep); err != nil || len(iperfRep.Results) == 0 || !iperfRep.Results[0].OK {
		t.Fatalf("expected successful iperf3/builtin-tcp result, got body=%s err=%v", string(raw), err)
	}

	// Wait for live agent stats.report (Master register_ack sets default 10s stats interval).
	fwdDeadline := time.Now().Add(20 * time.Second)
	for {
		upNow, _ := ownerRT.BillingSvc.GetUserPackage(ctx, userPkg.ID)
		ruleNow, _ := ownerP2.ForwardSvc.Store().GetRule(ctx, aliceRule.ID)
		if upNow.TrafficBilled > 0 && ruleNow != nil && ruleNow.BilledBytes > 0 {
			wantBilled := (ruleNow.TrafficUp + ruleNow.TrafficDown) * 2
			if ruleNow.BilledBytes != wantBilled {
				t.Fatalf("expected 2.0x forward_multiplier billed=%d, got %d (up=%d down=%d)",
					wantBilled, ruleNow.BilledBytes, ruleNow.TrafficUp, ruleNow.TrafficDown)
			}
			break
		}
		if time.Now().After(fwdDeadline) {
			t.Fatalf("timed out waiting for ForwardDeltas billing: upBilled=%d rule=%+v\nagent logs:\n%s",
				upNow.TrafficBilled, ruleNow, entryLogs.String())
		}
		time.Sleep(150 * time.Millisecond)
	}
	stLedger, ledgerRaw := doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodGet, "/api/traffic-ledger?dimension=forward", nil)
	if stLedger != http.StatusOK || !strings.Contains(string(ledgerRaw), chainResp.Chain.ID) {
		t.Fatalf("expected 8D ledger forward entry for %s: status=%d body=%s", chainResp.Chain.ID, stLedger, string(ledgerRaw))
	}

	// 3. M2: Live agent probe.netcheck, disguise mode, token protection, and zero IP leakage.
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPut, "/api/admin/probe-center/settings", map[string]any{
		"enabled":               true,
		"disguise_mode":         true,
		"require_token_for_api": true,
		"site_title":            "Edge Telemetry",
		"schedule_enabled":      false,
	})
	if st != http.StatusOK {
		t.Fatalf("update probe settings status=%d body=%s", st, string(raw))
	}
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/probe-center/token/rotate", nil)
	if st != http.StatusOK {
		t.Fatalf("rotate probe token status=%d body=%s", st, string(raw))
	}
	var rotResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(raw, &rotResp)

	st, raw = doJSONReq(t, ownerTS.Client(), http.MethodGet, ownerTS.URL+"/api/public/probe-mode", nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"disguise_mode":true`) {
		t.Fatalf("probe-mode status=%d body=%s", st, string(raw))
	}
	st, _ = doJSONReq(t, ownerTS.Client(), http.MethodGet, ownerTS.URL+"/api/public/probe-servers", nil, nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("expected 401 without probe token, got %d", st)
	}
	st, raw = doJSONReq(t, ownerTS.Client(), http.MethodGet, ownerTS.URL+"/api/public/probe-servers",
		map[string]string{probe.HeaderProbeToken: rotResp.Token}, nil)
	if st != http.StatusOK {
		t.Fatalf("probe-servers with token status=%d body=%s", st, string(raw))
	}
	if strings.Contains(string(raw), "127.0.0.1") || strings.Contains(string(raw), strconv.Itoa(adminFwdPort)) {
		t.Fatalf("public probe-servers leaked raw IP/port: %s", string(raw))
	}

	falseVal := false
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/probe-center/netcheck", probe.NetcheckRunRequest{
		ServerID:       entrySrv.ID,
		RunCNPing:      &falseVal,
		RunReturnRoute: &falseVal,
		RunMediaUnlock: &falseVal,
		GFWTargets: []probe.GFWTarget{
			{NodeKey: "local-echo", Host: "127.0.0.1", Port: echoPort, Protocol: "tcp"},
		},
		TimeoutMs: 2000,
	})
	if st != http.StatusOK {
		t.Fatalf("probe netcheck status=%d body=%s", st, string(raw))
	}
	var ncSummary probe.NetcheckRunSummary
	if err := json.Unmarshal(raw, &ncSummary); err != nil || ncSummary.CheckedServers != 1 {
		t.Fatalf("expected checked_servers=1, got body=%s err=%v", string(raw), err)
	}

	// 4. M3: TG Mini App initData HMAC auth, redeem code, targeted announcements, template diff preview.
	const testBotToken = "123456789:AAH_TEST_SUBSEEK_BOT_TOKEN"
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPut, "/api/admin/tgbot/config", map[string]any{
		"bot_enabled":      true,
		"bot_mode":         tgbot.ModeWebhook,
		"bot_token":        testBotToken,
		"reminder_enabled": false,
	})
	if st != http.StatusOK {
		t.Fatalf("update tgbot config status=%d body=%s", st, string(raw))
	}
	if ownerP2.TGBotSvc.ActiveWorkerCount() != 0 {
		t.Fatalf("webhook mode with reminders disabled must run 0 workers, got %d", ownerP2.TGBotSvc.ActiveWorkerCount())
	}
	bindRes, err := ownerP2.TGBotSvc.CreateBindToken(ctx, "alice")
	if err != nil {
		t.Fatalf("CreateBindToken: %v", err)
	}
	if _, err := ownerP2.TGBotSvc.ConsumeBindToken(ctx, bindRes.Token, 99887766, "alice_tg", "Alice"); err != nil {
		t.Fatalf("ConsumeBindToken: %v", err)
	}
	initData := signTGWebAppInitData(testBotToken, 99887766, "alice_tg", time.Now())
	st, raw = doJSONReq(t, ownerTS.Client(), http.MethodPost, ownerTS.URL+"/api/tg-app/auth", nil, map[string]any{
		"init_data": initData,
	})
	if st != http.StatusOK {
		t.Fatalf("tg-app auth status=%d body=%s", st, string(raw))
	}
	var tgAuth struct {
		Bound bool   `json:"bound"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &tgAuth); err != nil || !tgAuth.Bound || tgAuth.Token == "" {
		t.Fatalf("unexpected tg-app auth response: %s", string(raw))
	}

	codes, err := ownerRT.BillingSvc.GenerateRedeemCodes(ctx, billing.GenerateRedeemCodesRequest{
		Count:        1,
		Purpose:      "renew",
		DurationDays: 15,
		TrafficBytes: 500_000,
		MaxUses:      1,
	})
	if err != nil {
		t.Fatalf("GenerateRedeemCodes: %v", err)
	}
	st, raw = doJSONReq(t, ownerTS.Client(), http.MethodPost, ownerTS.URL+"/api/tg-app/redeem",
		map[string]string{"Authorization": "Bearer " + tgAuth.Token},
		map[string]any{"code": codes[0].Code, "user_package_id": userPkg.ID})
	if st != http.StatusOK {
		t.Fatalf("tg-app redeem status=%d body=%s", st, string(raw))
	}

	// Targeted announcements isolation.
	st, _ = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/announcements", map[string]any{
		"title":              "For ForwardPro Only",
		"content":            "Maintenance window tonight",
		"scope":              tgbot.ScopePackages,
		"target_package_ids": []int64{pkg.ID},
		"category":           tgbot.CategoryMaintenance,
	})
	if st != http.StatusCreated {
		t.Fatalf("create matching announcement status=%d", st)
	}
	st, _ = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/announcements", map[string]any{
		"title":              "Hidden Other Package Notice",
		"content":            "Should not leak to alice",
		"scope":              tgbot.ScopePackages,
		"target_package_ids": []int64{999999},
		"category":           tgbot.CategoryGeneral,
	})
	if st != http.StatusCreated {
		t.Fatalf("create hidden announcement status=%d", st)
	}
	st, raw = doJSONReq(t, ownerTS.Client(), http.MethodGet, ownerTS.URL+"/api/tg-app/announcements",
		map[string]string{"Authorization": "Bearer " + tgAuth.Token}, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), "For ForwardPro Only") || strings.Contains(string(raw), "Hidden Other Package Notice") {
		t.Fatalf("unexpected scoped announcements for alice: status=%d body=%s", st, string(raw))
	}

	// Template diff preview API.
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/speedbench/template-diff", map[string]any{
		"format":       "clash",
		"sample_count": 2,
	})
	if st != http.StatusOK || !strings.Contains(string(raw), `"injected_nodes":2`) {
		t.Fatalf("template-diff status=%d body=%s", st, string(raw))
	}

	// 5. M4: Owner <-> Consumer ECDH Federation (+ X-Subseek-Fed-Auth), MCP /mcp, Branding first-paint HTML.
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/federation/shares", map[string]any{
		"name":                 "Shared Entry",
		"share_type":           federation.ShareTypeServer,
		"server_id":            entrySrv.ID,
		"fixed_inbound_prefix": "myx-",
		"traffic_limit_bytes":  10_000_000,
		"server_multiplier":    1.0,
		"max_inbounds":         3,
		"port_start":           24000,
		"port_end":             24100,
		"allowed_protocols":    []string{"vless"},
	})
	if st != http.StatusCreated {
		t.Fatalf("create share status=%d body=%s", st, string(raw))
	}
	var shareResp federation.CreateShareResponse
	_ = json.Unmarshal(raw, &shareResp)

	st, raw = doAdminJSON(t, consTS.Client(), consTS.URL, consAdminTok, http.MethodPost, "/api/admin/federation/peers", map[string]any{
		"name":                 "Owner Node",
		"owner_url":            ownerTS.URL,
		"token":                shareResp.Token,
		"fixed_inbound_prefix": "myx-",
		"sync_enabled":         false,
	})
	if st != http.StatusCreated {
		t.Fatalf("create consumer peer status=%d body=%s", st, string(raw))
	}
	var peer federation.Peer
	_ = json.Unmarshal(raw, &peer)

	// Consumer creates myx-e2e-vless inbound -> materializes in Owner's InboundStore!
	st, raw = doAdminJSON(t, consTS.Client(), consTS.URL, consAdminTok, http.MethodPost,
		fmt.Sprintf("/api/admin/federation/peers/%d/inbounds", peer.ID),
		federation.Inbound{Tag: "myx-e2e-vless", Protocol: "vless", Port: 24010, Enabled: true})
	if st != http.StatusOK {
		t.Fatalf("peer create myx- inbound status=%d body=%s", st, string(raw))
	}
	ownerInbs, _ := ownerRT.InboundStore.ListInbounds(ctx, entrySrv.ID)
	foundFed := false
	for _, inb := range ownerInbs {
		if inb.Tag == "myx-e2e-vless" {
			foundFed = true
		}
	}
	if !foundFed {
		t.Fatalf("expected myx-e2e-vless to materialize in owner InboundStore, got %+v", ownerInbs)
	}

	// Regression: push federated user credential via /api/admin/federation/peers/{id}/users
	// and verify Owner's XrayConfigCompiler loads & decrypts federation_users.secret_enc cleanly.
	st, raw = doAdminJSON(t, consTS.Client(), consTS.URL, consAdminTok, http.MethodPost,
		fmt.Sprintf("/api/admin/federation/peers/%d/users", peer.ID),
		map[string]any{
			"users": []federation.UserCredential{
				{
					InboundTag: "myx-e2e-vless",
					Email:      "fed-bob@example.com",
					UUID:       "11111111-2222-3333-4444-555555555555",
					Secret:     "fed-secret-123",
					Protocol:   "vless",
					Enabled:    true,
				},
			},
		})
	if st != http.StatusOK {
		t.Fatalf("peer sync federated user status=%d body=%s", st, string(raw))
	}
	cfgJSON, _, err := ownerRT.Compiler.BuildFullServerXrayConfig(ctx, entrySrv.ID)
	if err != nil {
		t.Fatalf("BuildFullServerXrayConfig failed with federated user: %v", err)
	}
	if !strings.Contains(string(cfgJSON), "fed-bob@example.com") || !strings.Contains(string(cfgJSON), "11111111-2222-3333-4444-555555555555") {
		t.Fatalf("expected compiled Xray config to contain federated user email and UUID, got %s", string(cfgJSON))
	}

	// Non-myx- prefix MUST be rejected with 403.
	st, raw = doAdminJSON(t, consTS.Client(), consTS.URL, consAdminTok, http.MethodPost,
		fmt.Sprintf("/api/admin/federation/peers/%d/inbounds", peer.ID),
		federation.Inbound{Tag: "evil-hijack", Protocol: "vless", Port: 24011, Enabled: true})
	if st == http.StatusOK || !strings.Contains(string(raw), "403") {
		t.Fatalf("expected prefix hijack rejected with 403, got status=%d body=%s", st, string(raw))
	}

	// Delete myx-e2e-vless -> removed from Owner's InboundStore.
	st, raw = doAdminJSON(t, consTS.Client(), consTS.URL, consAdminTok, http.MethodDelete,
		fmt.Sprintf("/api/admin/federation/peers/%d/inbounds?tag=myx-e2e-vless", peer.ID), nil)
	if st != http.StatusOK {
		t.Fatalf("peer delete myx- inbound status=%d body=%s", st, string(raw))
	}
	ownerInbsAfter, _ := ownerRT.InboundStore.ListInbounds(ctx, entrySrv.ID)
	for _, inb := range ownerInbsAfter {
		if inb.Tag == "myx-e2e-vless" {
			t.Fatalf("expected myx-e2e-vless removed from owner InboundStore")
		}
	}

	// MCP /mcp Streamable HTTP (initialize -> tools/list -> tools/call scoped enforcement).
	st, _ = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPut, "/api/admin/mcp/config", map[string]any{
		"enabled":     true,
		"server_name": "subseek-e2e",
	})
	if st != http.StatusOK {
		t.Fatalf("enable mcp status=%d", st)
	}
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/api-tokens", map[string]any{
		"name":        "e2e-reader",
		"scopes":      []string{mcp.ScopeMCPConnect, mcp.ScopeServersRead},
		"expiry_days": 1,
	})
	if st != http.StatusCreated {
		t.Fatalf("create mcp token status=%d body=%s", st, string(raw))
	}
	var tokResp mcp.CreateTokenResponse
	_ = json.Unmarshal(raw, &tokResp)

	mcpHdr := map[string]string{"Authorization": "Bearer " + tokResp.RawToken, "Content-Type": "application/json"}
	initReq, _ := http.NewRequest(http.MethodPost, ownerTS.URL+"/mcp", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)))
	for k, v := range mcpHdr {
		initReq.Header.Set(k, v)
	}
	initResp, err := ownerTS.Client().Do(initReq)
	if err != nil {
		t.Fatalf("mcp initialize: %v", err)
	}
	sessID := initResp.Header.Get(mcp.HeaderSessionID)
	initBody, _ := io.ReadAll(initResp.Body)
	_ = initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK || sessID == "" || !strings.Contains(string(initBody), "subseek-e2e") {
		t.Fatalf("unexpected mcp initialize response: status=%d sess=%q body=%s", initResp.StatusCode, sessID, string(initBody))
	}
	mcpHdr[mcp.HeaderSessionID] = sessID

	st, raw = doJSONReq(t, ownerTS.Client(), http.MethodPost, ownerTS.URL+"/mcp", mcpHdr,
		map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if st != http.StatusOK || !strings.Contains(string(raw), "list_servers") {
		t.Fatalf("mcp tools/list status=%d body=%s", st, string(raw))
	}
	st, raw = doJSONReq(t, ownerTS.Client(), http.MethodPost, ownerTS.URL+"/mcp", mcpHdr,
		map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{"name": "list_servers", "arguments": map[string]any{}}})
	if st != http.StatusOK || !strings.Contains(string(raw), "e2e-entry") {
		t.Fatalf("mcp list_servers status=%d body=%s", st, string(raw))
	}
	st, raw = doJSONReq(t, ownerTS.Client(), http.MethodPost, ownerTS.URL+"/mcp", mcpHdr,
		map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": map[string]any{"name": "list_inbounds", "arguments": map[string]any{}}})
	if st != http.StatusOK || !strings.Contains(string(raw), "-32003") {
		t.Fatalf("expected mcp scope denial -32003 for list_inbounds, got status=%d body=%s", st, string(raw))
	}

	// Branding: blackgold theme, sanitized custom.css, and first-paint index.html transform!
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPut, "/api/admin/branding", map[string]any{
		"site_title":         "Subseek Gold",
		"default_theme":      "blackgold",
		"custom_css_enabled": true,
	})
	if st != http.StatusOK {
		t.Fatalf("update branding status=%d body=%s", st, string(raw))
	}
	st, raw = doAdminJSON(t, ownerTS.Client(), ownerTS.URL, ownerAdminTok, http.MethodPost, "/api/admin/branding/css-profiles", map[string]any{
		"name":        "gold-layer",
		"source_type": "inline",
		"inline_css":  "</style><script>alert(1)</script>.brand-ok { color: gold; }",
		"enabled":     true,
		"sort_order":  1,
	})
	if st != http.StatusCreated {
		t.Fatalf("create css profile status=%d body=%s", st, string(raw))
	}
	st, cssRaw := doJSONReq(t, ownerTS.Client(), http.MethodGet, ownerTS.URL+"/api/public/custom.css", nil, nil)
	if st != http.StatusOK || !strings.Contains(string(cssRaw), ".brand-ok") || strings.Contains(strings.ToLower(string(cssRaw)), "<script") || strings.Contains(strings.ToLower(string(cssRaw)), "</style") {
		t.Fatalf("unexpected sanitized custom.css: status=%d body=%s", st, string(cssRaw))
	}
	st, indexRaw := doJSONReq(t, ownerTS.Client(), http.MethodGet, ownerTS.URL+"/", nil, nil)
	if st != http.StatusOK || !strings.Contains(string(indexRaw), "<title>Subseek Gold</title>") || !strings.Contains(string(indexRaw), `content="blackgold"`) || !strings.Contains(string(indexRaw), "/api/public/custom.css") {
		t.Fatalf("unexpected first-paint index.html branding: status=%d body=%s", st, string(indexRaw))
	}

	// Verify Silent Mode allows external protocols even when timeout=0!
	sysCfg, _ := ownerRepo.GetSystemConfig(ctx)
	sysCfg.SilentMode = true
	sysCfg.SilentModeTimeout = 0
	if err := ownerRepo.UpdateSystemConfig(ctx, sysCfg); err != nil {
		t.Fatalf("enable silent mode: %v", err)
	}
	for _, pubURL := range []string{
		ownerTS.URL + "/api/public/probe-mode",
		ownerTS.URL + "/api/public/branding",
		ownerTS.URL + "/api/tg-app/auth",
		ownerTS.URL + "/mcp",
		ownerTS.URL + "/api/child/status",
	} {
		req, _ := http.NewRequest(http.MethodGet, pubURL, nil)
		resp, err := ownerTS.Client().Do(req)
		if err != nil {
			t.Fatalf("silent mode check %s: %v", pubURL, err)
		}
		_ = resp.Body.Close()
		if resp.Header.Get("X-Silent-Mode") == "true" {
			t.Fatalf("silent mode wrongly blocked %s (status=%d)", pubURL, resp.StatusCode)
		}
	}

	// Ensure unused helper check stays happy cleanly.
	_ = consP2
	_ = ownerAliceTok
}

func TestPhase2_ZeroIdleOverhead(t *testing.T) {
	t.Setenv("SUBSEEK_ALLOW_LOOPBACK_AGENT", "1")
	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "idle.db"))
	if err != nil {
		t.Fatalf("repo: %v", err)
	}
	defer repo.Close()

	tokenStore := auth.NewTokenStore(time.Hour)
	userRepo := auth.NewRepositoryAdapter(repo)
	mux := http.NewServeMux()
	rt, err := wireSubseekServices(ctx, mux, repo, tokenStore, userRepo, []string{"*"})
	if err != nil {
		t.Fatalf("wireSubseekServices: %v", err)
	}
	defer rt.Stop()
	before := runtime.NumGoroutine()
	p2, err := wirePhase2Services(ctx, mux, repo, tokenStore, userRepo, rt, nil, []string{"*"})
	if err != nil {
		t.Fatalf("wirePhase2Services: %v", err)
	}
	rt.Phase2 = p2
	after := runtime.NumGoroutine()
	if p2.TGBotSvc.ActiveWorkerCount() != 0 || p2.ProbeSvc.SchedulerRunning() || p2.SpeedbenchSvc.ActiveBatchWorkers() != 0 {
		t.Fatalf("disabled peripheral services reported active workers")
	}
	if after > before {
		t.Fatalf("expected 0 background goroutines spawned by disabled Phase 2 modules (before=%d after=%d)", before, after)
	}
}
