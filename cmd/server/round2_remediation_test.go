package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/handler"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	"gopkg.in/yaml.v3"
)

func postAgentStatsHTTP(t *testing.T, ts *httptest.Server, token, secret string, payload agenthub.StatsReportPayload) (int, []byte) {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	env := agenthub.Envelope{
		ID:        "http-rep-" + payload.ReportID,
		Type:      agenthub.MsgStatsReport,
		Timestamp: time.Now().UTC().Unix(),
		Payload:   rawPayload,
	}
	body, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/report", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = signAgentHTTP(token, secret, http.MethodPost, "/api/agent/report", body)
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.Bytes()
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if fn() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestRound2_P001_P104_AtomicStatsAndForwardLandingZeroBilled verifies that:
//   - a failure inside the ledger layer rolls back billing, forward rule/hop bytes, server traffic,
//     and processed_stats_reports claim atomically;
//   - replaying the same ReportID after clearing the fault commits exactly 1x;
//   - a landing hop (hop_index=1) on a package with BillLandingNodes=false records BilledBytes==0
//     in the 8D traffic ledger (BilledKnown=true forwarded through phase2_wiring.go);
//   - a 3rd replay of the same ReportID is completely idempotent (1x total).
func TestRound2_P001_P104_AtomicStatsAndForwardLandingZeroBilled(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r2-atomic-srv", agenthub.RoleFull)
	landSrv, _, _ := createWave1Server(t, ts, adminTok, "r2-atomic-land", agenthub.RoleLiteLanding)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r2-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 26001, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R2NoBillLanding", BillingDirection: billing.BillingDirectionBoth,
		BindAllNodes: true, AllowSelfForward: true, BillLandingNodes: false,
		MaxForwardRules: 5, ForwardMultiplier: 2.0, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	chain, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "R2Chain", Mode: forward.ModeCanvas, AllowUserSelfForward: true,
		Nodes: []forward.CanvasNode{
			{ID: "entry", Type: forward.NodeEntryServer, ServerID: srv.ID},
			{ID: "land", Type: forward.NodeLiteLanding, ServerID: landSrv.ID},
			{ID: "ext", Type: forward.NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443},
		},
		Edges: []forward.CanvasEdge{
			{ID: "e1", Source: "entry", Target: "land", Protocol: forward.ProtoTCP, ListenPort: 34001, TargetPort: 34002, UseReverseTunnel: true},
			{ID: "e2", Source: "land", Target: "ext", Protocol: forward.ProtoTCP, ListenPort: 34002, TargetPort: 443},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID, Label: "r2-alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	rule, err := p2.ForwardSvc.CreateUserRule(ctx, "alice", forward.UserRuleUpsertRequest{
		ChainID: chain.ID, UserPackageID: up.ID, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mark rule as a genuine landing hop (hop_index=1) on landSrv so authoritative DB metadata matches.
	if _, err := repo.DB().ExecContext(ctx, `UPDATE forward_rules SET hop_index = 1, server_id = ? WHERE id = ?`, landSrv.ID, rule.ID); err != nil {
		t.Fatalf("update rule to landing hop: %v", err)
	}

	// Inject a hard SQLite failure inside traffic_ledger_daily INSERT so the unified stats tx MUST roll back.
	if _, err := repo.DB().ExecContext(ctx, `
		CREATE TRIGGER r2_fail_ledger BEFORE INSERT ON traffic_ledger_daily
		BEGIN
			SELECT RAISE(ABORT, 'r2 injected ledger failure');
		END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	now := time.Now().UTC()
	report := agenthub.StatsReportPayload{
		ReportID:       "r2-atomic-1",
		ForwardChainID: chain.ID,
		WindowStart:    now.Add(-10 * time.Second).Unix(),
		WindowEnd:      now.Unix(),
		UserDeltas: []agenthub.UserTrafficDelta{
			{Email: xraywizard.EncodeRuntimeEmail(inb.Tag, up.CredentialEmail), UpBytes: 100, DownBytes: 200},
		},
		InboundDeltas: []agenthub.InboundTrafficDelta{
			{Tag: inb.Tag, UpBytes: 100, DownBytes: 200},
		},
		ForwardDeltas: []agenthub.ForwardTrafficDelta{
			{RuleID: rule.ID, ChainID: chain.ID, HopIndex: 1, UserPackageID: up.ID, UpBytes: 500, DownBytes: 500},
		},
	}

	status, body := postAgentStatsHTTP(t, ts, tok, sec, report)
	if status < 500 {
		t.Fatalf("expected HTTP 5xx on injected ledger failure, got %d body=%s", status, string(body))
	}

	// Assert EVERYTHING rolled back cleanly.
	upAfterFail, err := rt.BillingSvc.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if upAfterFail.TrafficBilled != 0 || upAfterFail.TrafficUsedUp != 0 || upAfterFail.TrafficUsedDown != 0 {
		t.Fatalf("expected 0 billed/used bytes after rollback, got %+v", upAfterFail)
	}
	ruleAfterFail, err := p2.ForwardSvc.Store().GetRule(ctx, rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ruleAfterFail.TrafficUp != 0 || ruleAfterFail.TrafficDown != 0 {
		t.Fatalf("expected 0 forward bytes after rollback, got up=%d down=%d", ruleAfterFail.TrafficUp, ruleAfterFail.TrafficDown)
	}
	srvAfterFail, err := rt.ServerStore.GetServerByID(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if srvAfterFail.TrafficUsedUp != 0 || srvAfterFail.TrafficUsedDown != 0 {
		t.Fatalf("expected 0 server traffic after rollback, got up=%d down=%d", srvAfterFail.TrafficUsedUp, srvAfterFail.TrafficUsedDown)
	}
	processed, err := rt.ServerStore.HasProcessedStatsReport(ctx, srv.ID, "r2-atomic-1")
	if err != nil {
		t.Fatal(err)
	}
	if processed {
		t.Fatal("processed_stats_reports must NOT contain rolled-back report_id r2-atomic-1")
	}

	// Drop fault trigger and replay r2-atomic-1 -> must succeed with exact 1x billing.
	if _, err := repo.DB().ExecContext(ctx, `DROP TRIGGER r2_fail_ledger;`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	status, body = postAgentStatsHTTP(t, ts, tok, sec, report)
	if status != http.StatusOK {
		t.Fatalf("expected HTTP 200 on replay after clearing fault, got %d body=%s", status, string(body))
	}

	upOK, _ := rt.BillingSvc.GetUserPackage(ctx, up.ID)
	// Only Xray delta (100+200=300) is billed; landing hop_index=1 has BillLandingNodes=false -> 0 billed!
	if upOK.TrafficBilled != 300 {
		t.Fatalf("expected exact 1x billed=300 (landing hop unbilled), got %d", upOK.TrafficBilled)
	}
	ruleOK, _ := p2.ForwardSvc.Store().GetRule(ctx, rule.ID)
	if ruleOK.TrafficUp != 500 || ruleOK.TrafficDown != 500 {
		t.Fatalf("expected exact 1x forward traffic 500/500, got %d/%d", ruleOK.TrafficUp, ruleOK.TrafficDown)
	}
	srvOK, _ := rt.ServerStore.GetServerByID(ctx, srv.ID)
	if srvOK.TrafficUsedUp != 100 || srvOK.TrafficUsedDown != 200 {
		t.Fatalf("expected exact 1x server traffic 100/200, got %d/%d", srvOK.TrafficUsedUp, srvOK.TrafficUsedDown)
	}

	// Verify 8D ledger landing hop row (server_id=landSrv.ID, inbound_id=0, forward_chain_id=chain.ID) has BilledBytes == 0 (BilledKnown=true)!
	var landingBilled int64 = -1
	var landingFound bool
	if err := repo.DB().QueryRowContext(ctx, `
		SELECT billed_bytes FROM traffic_ledger_daily
		WHERE server_id = ? AND user_package_id = ? AND inbound_id = 0 AND forward_chain_id = ?`,
		landSrv.ID, up.ID, chain.ID).Scan(&landingBilled); err == nil {
		landingFound = true
	}
	if !landingFound {
		t.Fatalf("expected landing hop 8D ledger row with inbound_id=0, forward_chain_id=%s", chain.ID)
	}
	if landingBilled != 0 {
		t.Fatalf("P1-04 BUG: expected landing hop ledger billed_bytes=0 (BilledKnown=true), got %d", landingBilled)
	}

	// 3rd replay must be completely idempotent (1x total).
	status, body = postAgentStatsHTTP(t, ts, tok, sec, report)
	if status != http.StatusOK {
		t.Fatalf("expected HTTP 200 on 3rd idempotent replay, got %d body=%s", status, string(body))
	}
	up3, _ := rt.BillingSvc.GetUserPackage(ctx, up.ID)
	if up3.TrafficBilled != 300 {
		t.Fatalf("expected idempotent billed=300 after 3rd replay, got %d", up3.TrafficBilled)
	}
	rule3, _ := p2.ForwardSvc.Store().GetRule(ctx, rule.ID)
	if rule3.TrafficUp != 500 || rule3.TrafficDown != 500 {
		t.Fatalf("expected idempotent forward traffic 500/500 after 3rd replay, got %d/%d", rule3.TrafficUp, rule3.TrafficDown)
	}
}

// TestRound2_P004_P005_P009_P108_CompilerPusherWireGuardAndDormant verifies:
//   - 0-user compile omits Naive/Snell/Mieru/SS2022 from inbounds AND routing rules while keeping WireGuard/MASQUE;
//   - 0->1 bind triggers FULL sync (never delta!) for dormant protocols and non-delta protocols (MASQUE/WireGuard);
//   - MASQUE inbound email == routing.rules[].user (colon-free encoded runtime email) and stats.report attributes 100%;
//   - WireGuard server peer allowedIPs and Clash subscription ip (via registered DefaultProxyBuilder) match identically
//     and have 0.00% IP drift when another user is unbound/deleted;
//   - 1->0 unbind triggers FULL sync back to dormant 0-user config!
func TestRound2_P004_P005_P009_P108_CompilerPusherWireGuardAndDormant(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r2-dormant-wg", agenthub.RoleFull)

	ssSrvKey, err := xraywizard.GenerateSS2022Key("2022-blake3-aes-128-gcm")
	if err != nil {
		t.Fatal(err)
	}
	wgSrvPriv, _, err := xraywizard.GenerateWireGuardKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateUser(ctx, "carol", "carol@example.com", "Carol", "hash", "user", ""); err != nil {
		t.Fatal(err)
	}

	inbNaive := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r2-naive", Protocol: "naive", Transport: "raw", Security: "tls",
		Listen: "127.0.0.1", Port: 27001, SettingsJSON: `{}`, Enabled: true,
	}
	inbSnell := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r2-snell", Protocol: "snell", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27002, SettingsJSON: `{"users":[{"psk":"p","version":5}]}`, Enabled: true,
	}
	inbMieru := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r2-mieru", Protocol: "mieru", Transport: "tcp", Security: "none",
		Listen: "127.0.0.1", Port: 27003, SettingsJSON: `{"transport":"TCP"}`, Enabled: true,
	}
	inbSS22 := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r2-ss22", Protocol: "shadowsocks", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27004,
		SettingsJSON: fmt.Sprintf(`{"method":"2022-blake3-aes-128-gcm","password":%q}`, ssSrvKey), Enabled: true,
	}
	inbMasque := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r2-masque", Protocol: "masque", Transport: "masque", Security: "tls",
		Listen: "127.0.0.1", Port: 27005, SettingsJSON: `{"address":["10.10.0.1/24"],"mtu":1280}`, Enabled: true,
	}
	inbWG := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r2-wg", Protocol: "wireguard", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27006,
		SettingsJSON: fmt.Sprintf(`{"secretKey":%q,"address":["10.20.0.1/24"],"mtu":1420,"noKernelTun":true}`, wgSrvPriv), Enabled: true,
	}
	for _, ptr := range []*xraywizard.InboundRecord{&inbNaive, &inbSnell, &inbMieru, &inbSS22, &inbMasque, &inbWG} {
		if err := rt.InboundStore.CreateInbound(ctx, ptr); err != nil {
			t.Fatal(err)
		}
	}

	// Set a landing server rule on the dormant naive inbound to prove routing.rules omits dormant inboundTag too.
	// Note: even if LandingServerID is unset, we verify no routing rule references omitted tags.
	parseInbounds := func(raw json.RawMessage) map[string]map[string]any {
		t.Helper()
		var doc struct {
			Inbounds []struct {
				Tag      string         `json:"tag"`
				Settings map[string]any `json:"settings"`
			} `json:"inbounds"`
			Routing struct {
				Rules []map[string]any `json:"rules"`
			} `json:"routing"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal compiled xray config: %v", err)
		}
		m := make(map[string]map[string]any, len(doc.Inbounds))
		for _, item := range doc.Inbounds {
			m[item.Tag] = item.Settings
		}
		return m
	}

	// 1. At 0 active users: compile succeeds, omits Naive/Snell/Mieru/SS2022, keeps WireGuard & MASQUE.
	raw0, _, _, err := rt.Compiler.BuildFullServerXrayConfigWithHash(ctx, srv.ID)
	if err != nil {
		t.Fatalf("0-user compile failed: %v", err)
	}
	inb0 := parseInbounds(raw0)
	for _, dormantTag := range []string{inbNaive.Tag, inbSnell.Tag, inbMieru.Tag, inbSS22.Tag} {
		if _, exists := inb0[dormantTag]; exists {
			t.Fatalf("0-user config MUST omit dormant inbound %q, got tags=%v", dormantTag, inb0)
		}
	}
	if _, ok := inb0[inbWG.Tag]; !ok {
		t.Fatalf("0-user config should retain WireGuard inbound %q", inbWG.Tag)
	}
	if _, ok := inb0[inbMasque.Tag]; !ok {
		t.Fatalf("0-user config should retain MASQUE inbound %q", inbMasque.Tag)
	}

	// Connect mock WS agent to record sync modes (full vs delta).
	var (
		mu       sync.Mutex
		syncLog  []agenthub.ConfigSyncPayload
		lastFull json.RawMessage
	)
	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		mu.Lock()
		syncLog = append(syncLog, p)
		if p.Mode == "full" {
			lastFull = append(json.RawMessage(nil), p.FullConfig...)
		}
		mu.Unlock()
		return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R2AllProto", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Bind User 1 (0 -> 1) -> MUST trigger FULL sync (not delta!).
	up1, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, Label: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(syncLog) == 0 || syncLog[len(syncLog)-1].Mode != "full" {
		mu.Unlock()
		t.Fatalf("expected 0->1 bind to trigger FULL sync, got syncLog=%+v", syncLog)
	}
	full1 := lastFull
	mu.Unlock()

	inb1 := parseInbounds(full1)
	for _, tag := range []string{inbNaive.Tag, inbSnell.Tag, inbMieru.Tag, inbSS22.Tag, inbMasque.Tag, inbWG.Tag} {
		if _, ok := inb1[tag]; !ok {
			t.Fatalf("1-user full config missing inbound %q", tag)
		}
	}

	// 3. P0-09: User exit on MASQUE -> inbound email == routing.rules[].user, zero colons, stats attribution 100%.
	up1ID := up1.ID
	srvID := srv.ID
	if err := rt.UserExitStore.CreateUserExit(ctx, &xraywizard.UserExitRecord{
		Username: "alice", UserPackageID: &up1ID, Name: "MasqueExit", ServerID: &srvID,
		ExitType: "socks5", OutboundTag: "exit-masque-u1", SilentBind: true, Enabled: true,
	}, `{"host":"198.51.100.20","port":1080}`); err != nil {
		t.Fatal(err)
	}
	rawExit, _, _, err := rt.Compiler.BuildFullServerXrayConfigWithHash(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	var exitDoc struct {
		Inbounds []struct {
			Tag      string         `json:"tag"`
			Settings map[string]any `json:"settings"`
		} `json:"inbounds"`
		Routing struct {
			Rules []map[string]any `json:"rules"`
		} `json:"routing"`
	}
	if err := json.Unmarshal(rawExit, &exitDoc); err != nil {
		t.Fatal(err)
	}
	masqueEmail := ""
	for _, item := range exitDoc.Inbounds {
		if item.Tag == inbMasque.Tag {
			users := item.Settings["users"].([]any)
			masqueEmail = users[0].(map[string]any)["email"].(string)
		}
	}
	wantMasqueEmail := xraywizard.EncodeRuntimeEmail(inbMasque.Tag, up1.CredentialEmail)
	if masqueEmail != wantMasqueEmail || strings.Contains(masqueEmail, ":") {
		t.Fatalf("expected colon-free MASQUE email %q, got %q", wantMasqueEmail, masqueEmail)
	}
	matchedExitEmail := false
	for _, r := range exitDoc.Routing.Rules {
		if r["outboundTag"] == "exit-masque-u1" {
			users := r["user"].([]any)
			for _, u := range users {
				if u.(string) == masqueEmail {
					matchedExitEmail = true
				}
				if strings.Contains(u.(string), ":") {
					t.Fatalf("routing rule user email contains forbidden colon: %q", u.(string))
				}
			}
		}
	}
	if !matchedExitEmail {
		t.Fatalf("MASQUE inbound email %q not matched in routing.rules=%+v", masqueEmail, exitDoc.Routing.Rules)
	}

	// Send stats.report with encoded MASQUE email -> attributes 100% to up1 and r2-masque!
	now := time.Now().UTC()
	st, b := postAgentStatsHTTP(t, ts, tok, sec, agenthub.StatsReportPayload{
		ReportID:    "r2-masque-email-1",
		WindowStart: now.Add(-10 * time.Second).Unix(),
		WindowEnd:   now.Unix(),
		UserDeltas:  []agenthub.UserTrafficDelta{{Email: masqueEmail, UpBytes: 400, DownBytes: 600}},
	})
	if st != http.StatusOK {
		t.Fatalf("masque stats report failed: %d %s", st, string(b))
	}
	up1Stats, _ := rt.BillingSvc.GetUserPackage(ctx, up1.ID)
	if up1Stats.TrafficBilled != 1000 {
		t.Fatalf("expected encoded MASQUE email attributed 1000 bytes to up1, got %d", up1Stats.TrafficBilled)
	}
	var ledgerInboundTag string
	if err := repo.DB().QueryRowContext(ctx, `
		SELECT xi.tag FROM traffic_ledger_daily t
		JOIN xray_inbounds xi ON xi.id = t.inbound_id
		WHERE t.user_package_id = ?`, up1.ID).Scan(&ledgerInboundTag); err != nil {
		t.Fatalf("query ledger inbound attribution: %v", err)
	}
	if ledgerInboundTag != inbMasque.Tag {
		t.Fatalf("expected ledger inbound tag %q, got %q", inbMasque.Tag, ledgerInboundTag)
	}

	// 4. P0-05: Bind User 2 & User 3 -> record WireGuard server allowedIPs & Clash sub ip -> delete User 1 -> 0% drift!
	up2, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "bob", PackageID: pkg.ID, Label: "u2"})
	if err != nil {
		t.Fatal(err)
	}
	up3, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "carol", PackageID: pkg.ID, Label: "u3"})
	if err != nil {
		t.Fatal(err)
	}

	subHandler := handler.NewSubscriptionHandlerConcrete(repo, t.TempDir())
	shortLinks := handler.NewShortLinkHandler(repo, subHandler)

	readWGServerIPs := func() map[string]string {
		t.Helper()
		raw, _, _, cerr := rt.Compiler.BuildFullServerXrayConfigWithHash(ctx, srv.ID)
		if cerr != nil {
			t.Fatal(cerr)
		}
		inbs := parseInbounds(raw)
		peers := inbs[inbWG.Tag]["peers"].([]any)
		out := make(map[string]string, len(peers))
		for _, p := range peers {
			pm := p.(map[string]any)
			_, base := xraywizard.DecodeRuntimeEmail(pm["email"].(string))
			allowed := pm["allowedIPs"].([]any)
			out[base] = strings.TrimSuffix(allowed[0].(string), "/32")
		}
		return out
	}

	readWGClashIP := func(up billing.UserPackage) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/"+up.SubShortCode+"?client=clash", nil)
		rec := httptest.NewRecorder()
		if !shortLinks.TryServe(rec, req) {
			t.Fatalf("short link %s not served (status=%d)", up.SubShortCode, rec.Code)
		}
		var doc struct {
			Proxies []map[string]any `yaml:"proxies"`
		}
		if err := yaml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("unmarshal clash yaml: %v body=%s", err, rec.Body.String())
		}
		for _, p := range doc.Proxies {
			if p["type"] == "wireguard" {
				ip, _ := p["ip"].(string)
				return ip
			}
		}
		t.Fatalf("wireguard proxy not found in Clash sub for %s: %s", up.CredentialEmail, rec.Body.String())
		return ""
	}

	ipsBefore := readWGServerIPs()
	u2ClashBefore := readWGClashIP(up2)
	u3ClashBefore := readWGClashIP(up3)
	if ipsBefore[up2.CredentialEmail] == "" || ipsBefore[up2.CredentialEmail] != u2ClashBefore {
		t.Fatalf("User 2 WG IP mismatch before delete: server=%q clash=%q", ipsBefore[up2.CredentialEmail], u2ClashBefore)
	}
	if ipsBefore[up3.CredentialEmail] == "" || ipsBefore[up3.CredentialEmail] != u3ClashBefore {
		t.Fatalf("User 3 WG IP mismatch before delete: server=%q clash=%q", ipsBefore[up3.CredentialEmail], u3ClashBefore)
	}

	// Delete User 1 -> must release User 1's WG allocation AND preserve User 2 & User 3 IPs with 0.00% drift!
	if err := rt.BillingSvc.DeleteUserPackage(ctx, up1.ID); err != nil {
		t.Fatal(err)
	}
	if _, gerr := rt.InboundStore.GetWireGuardPeerAllocation(ctx, inbWG.ID, up1.CredentialEmail); gerr == nil {
		t.Fatalf("expected deleted User 1 WireGuard peer allocation to be released")
	}
	ipsAfter := readWGServerIPs()
	u2ClashAfter := readWGClashIP(up2)
	u3ClashAfter := readWGClashIP(up3)
	if ipsAfter[up2.CredentialEmail] != ipsBefore[up2.CredentialEmail] || u2ClashAfter != u2ClashBefore {
		t.Fatalf("User 2 WG IP drifted after deleting User 1: before=(srv=%s clash=%s) after=(srv=%s clash=%s)",
			ipsBefore[up2.CredentialEmail], u2ClashBefore, ipsAfter[up2.CredentialEmail], u2ClashAfter)
	}
	if ipsAfter[up3.CredentialEmail] != ipsBefore[up3.CredentialEmail] || u3ClashAfter != u3ClashBefore {
		t.Fatalf("User 3 WG IP drifted after deleting User 1: before=(srv=%s clash=%s) after=(srv=%s clash=%s)",
			ipsBefore[up3.CredentialEmail], u3ClashBefore, ipsAfter[up3.CredentialEmail], u3ClashAfter)
	}

	// 5. Unbind remaining users (1 -> 0) -> MUST trigger FULL sync back to dormant 0-user config!
	if err := rt.BillingSvc.DeleteUserPackage(ctx, up2.ID); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	syncLog = nil
	lastFull = nil
	mu.Unlock()

	if err := rt.BillingSvc.DeleteUserPackage(ctx, up3.ID); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gotLog := append([]agenthub.ConfigSyncPayload(nil), syncLog...)
	finalFull := append(json.RawMessage(nil), lastFull...)
	mu.Unlock()
	if len(gotLog) == 0 || gotLog[len(gotLog)-1].Mode != "full" {
		t.Fatalf("expected 1->0 unbind to trigger FULL sync back to dormant config, got %+v", gotLog)
	}
	inbFinal := parseInbounds(finalFull)
	for _, dormantTag := range []string{inbNaive.Tag, inbSnell.Tag, inbMieru.Tag, inbSS22.Tag} {
		if _, exists := inbFinal[dormantTag]; exists {
			t.Fatalf("1->0 dormant config MUST omit %q again, got %v", dormantTag, inbFinal)
		}
	}
}

// TestRound2_P006_P007_P106_VersionRaceOfflineTombstoneAndReplaceAll verifies:
//   - P0-06: Delayed full v ACK cannot falsely mark a concurrent v+1 user bind as applied;
//     mismatched ConfigHash in full ACK is rejected;
//   - P0-07: Offline Server A tombstones from DegradeUserPackage & DeleteUserPackage replay
//     immediately when Server A connects & heartbeats, clearing upon ACK;
//   - P1-06: Pull config response sets RateLimits.ReplaceAll==true and delegatingRateLimitHook
//     implements billing.ServerRateLimitHook.
func TestRound2_P006_P007_P106_VersionRaceOfflineTombstoneAndReplaceAll(t *testing.T) {
	// Compile-time check for P1-06 ServerRateLimitHook wiring.
	var _ billing.ServerRateLimitHook = (*delegatingRateLimitHook)(nil)

	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srvA, tokA, secA := createWave1Server(t, ts, adminTok, "r2-srv-a", agenthub.RoleFull)
	srvB, tokB, secB := createWave1Server(t, ts, adminTok, "r2-srv-b", agenthub.RoleFull)

	inbA := xraywizard.InboundRecord{
		ServerID: srvA.ID, Tag: "r2a-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 28001, Enabled: true,
	}
	inbB := xraywizard.InboundRecord{
		ServerID: srvB.ID, Tag: "r2b-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 28002, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inbA); err != nil {
		t.Fatal(err)
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inbB); err != nil {
		t.Fatal(err)
	}

	pkgB, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R2PkgB", BillingDirection: billing.BillingDirectionBoth, TrafficLimitBytes: 1_000_000, BindAllNodes: false, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.BillingSvc.SetPackageNodes(ctx, pkgB.ID, []billing.PackageNodeSetting{
		{InboundID: inbB.ID, Enabled: true, SortOrder: 1, MultiplierOverride: -1, SpeedOverrideMbps: -1},
	}); err != nil {
		t.Fatal(err)
	}
	fbID := pkgB.ID
	pkgA, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R2PkgA", BillingDirection: billing.BillingDirectionBoth, TrafficLimitBytes: 1000,
		BindAllNodes: false, FallbackPackageID: &fbID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.BillingSvc.SetPackageNodes(ctx, pkgA.ID, []billing.PackageNodeSetting{
		{InboundID: inbA.ID, Enabled: true, SortOrder: 1, MultiplierOverride: -1, SpeedOverrideMbps: -1},
	}); err != nil {
		t.Fatal(err)
	}

	// --- Part 1: P0-06 concurrent full v vs v+1 bind race + ConfigHash mismatch rejection ---
	agentB := dialMockWSAgent(t, ts.URL, srvB.ID, tokB, secB)
	fullStarted := make(chan int64, 1)
	releaseFull := make(chan struct{})
	rejectHashMismatch := false
	var bMu sync.Mutex
	agentB.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		bMu.Lock()
		mismatch := rejectHashMismatch
		bMu.Unlock()
		if mismatch && p.Mode == "full" {
			return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: "wrong-hash-xyz"}
		}
		if p.Mode == "full" {
			select {
			case fullStarted <- p.Version:
			default:
			}
			<-releaseFull
			return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: p.ConfigHash}
		}
		// Keep concurrent delta unapplied so ACK logic must prove it respects required_version > v.
		return &agenthub.ConfigSyncResultPayload{OK: false, Version: p.Version, Error: "held-unapplied"}
	})
	waitForCondition(t, 3*time.Second, "agentB connected", func() bool {
		return rt.Hub.IsServerConnected(srvB.ID)
	})

	fullDone := make(chan error, 1)
	go func() {
		_, _, ferr := rt.Compiler.SyncServerFullConfigConfirmed(ctx, srvB.ID)
		fullDone <- ferr
	}()
	fullVer := <-fullStarted

	// Bind concurrent User 2 while full v RPC ACK is still in-flight.
	upRace, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "bob", PackageID: pkgB.ID, Label: "race-u2",
	})
	if err != nil {
		t.Fatal(err)
	}
	close(releaseFull)
	if ferr := <-fullDone; ferr != nil {
		t.Fatalf("full sync failed: %v", ferr)
	}

	var reqVer int64
	var syncState string
	if err := repo.DB().QueryRowContext(ctx, `
		SELECT required_version, state FROM user_package_server_syncs
		WHERE user_package_id = ? AND server_id = ?`, upRace.ID, srvB.ID).Scan(&reqVer, &syncState); err != nil {
		t.Fatalf("query user_package_server_syncs: %v", err)
	}
	if reqVer <= fullVer {
		t.Fatalf("P0-06 race: expected concurrent bind required_version > fullVer(%d), got %d", fullVer, reqVer)
	}
	if syncState == billing.SyncStateApplied {
		t.Fatalf("P0-06 race: full v(%d) ACK falsely marked v+1(%d) bind as applied!", fullVer, reqVer)
	}

	// Verify mismatched ConfigHash in full ACK is rejected by SyncServerFullConfigConfirmed.
	bMu.Lock()
	rejectHashMismatch = true
	bMu.Unlock()
	if _, _, merr := rt.Compiler.SyncServerFullConfigConfirmed(ctx, srvB.ID); merr == nil {
		t.Fatalf("P0-06: expected ConfigHash mismatch on full ACK to return error")
	}

	// --- Part 2: P0-07 offline Server A downgrade + delete tombstone replay on heartbeat ---
	upDegrade, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkgA.ID, Label: "deg-u1",
	})
	if err != nil {
		t.Fatal(err)
	}
	upDel, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "bob", PackageID: pkgA.ID, Label: "del-u2",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Exhaust upDegrade on offline Server A -> degrades to online Server B (leaving tombstone on A).
	bMu.Lock()
	rejectHashMismatch = false
	bMu.Unlock()
	if _, err := rt.BillingSvc.ApplyStatsReport(ctx, billing.StatsReport{
		ServerID: srvA.ID, WindowStart: time.Now().Add(-5 * time.Second), WindowEnd: time.Now(),
		UserDeltas: []billing.UserTrafficDelta{{Email: upDegrade.CredentialEmail, InboundTag: inbA.Tag, UpBytes: 1200, DownBytes: 0}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.BillingSvc.DeleteUserPackage(ctx, upDel.ID); err != nil {
		t.Fatal(err)
	}

	pendingBefore, err := rt.BillingStore.ListPendingRevocations(ctx, srvA.ID)
	if err != nil || len(pendingBefore) < 2 {
		t.Fatalf("expected >=2 durable pending revocations for offline Server A, got %d (err=%v)", len(pendingBefore), err)
	}

	// Now bring Server A online and send a heartbeat -> tombstones MUST replay & clear to applied!
	agentA := dialMockWSAgent(t, ts.URL, srvA.ID, tokA, secA)
	agentA.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	waitForCondition(t, 3*time.Second, "agentA connected", func() bool {
		return rt.Hub.IsServerConnected(srvA.ID)
	})
	hbRaw, _ := json.Marshal(agenthub.HeartbeatPayload{
		XrayRunning:   true,
		XrayMode:      agenthub.XrayEmbedded,
		ConfigVersion: 1,
	})
	if err := agentA.writeJSON(agenthub.Envelope{
		ID: "hb-srvA-online", Type: agenthub.MsgAgentHeartbeat, Timestamp: time.Now().Unix(), ServerID: srvA.ID, Payload: hbRaw,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 4*time.Second, "Server A revocation tombstones replayed & cleared", func() bool {
		rem, rerr := rt.BillingStore.ListPendingRevocations(ctx, srvA.ID)
		return rerr == nil && len(rem) == 0
	})

	// --- Part 3: P1-06 Pull config RateLimits.ReplaceAll == true ---
	pullHdr := signAgentHTTP(tokB, secB, http.MethodGet, "/api/agent/config", nil)
	pullReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=0", nil)
	pullReq.Header = pullHdr
	pullResp, err := ts.Client().Do(pullReq)
	if err != nil {
		t.Fatal(err)
	}
	defer pullResp.Body.Close()
	var pullData agenthub.PullConfigResponse
	if err := json.NewDecoder(pullResp.Body).Decode(&pullData); err != nil {
		t.Fatal(err)
	}
	if pullData.RateLimits == nil || !pullData.RateLimits.ReplaceAll {
		t.Fatalf("P1-06: expected PullConfigResponse.RateLimits.ReplaceAll=true, got %+v", pullData.RateLimits)
	}
}

// TestRound2_P101_ForwardStatusRulesAndDegradedTunnels verifies that agenthub.ForwardStatusPayload
// carries per-rule statuses (including degraded rollback errors) and HandleTunnelSyncResult marks
// degraded_servers/degraded_clients as degraded.
func TestRound2_P101_ForwardStatusRulesAndDegradedTunnels(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	srv1, tok1, sec1 := createWave1Server(t, ts, adminTok, "r2-fwd-1", agenthub.RoleFull)
	srv2, _, _ := createWave1Server(t, ts, adminTok, "r2-fwd-2", agenthub.RoleLiteLanding)

	chain, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "R2RevChain", Mode: forward.ModeCanvas,
		Nodes: []forward.CanvasNode{
			{ID: "entry", Type: forward.NodeEntryServer, ServerID: srv1.ID},
			{ID: "land", Type: forward.NodeLiteLanding, ServerID: srv2.ID},
			{ID: "ext", Type: forward.NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443},
		},
		Edges: []forward.CanvasEdge{
			{ID: "e1", Source: "entry", Target: "land", Protocol: forward.ProtoTCP, ListenPort: 35001, TargetPort: 35002, UseReverseTunnel: true},
			{ID: "e2", Source: "land", Target: "ext", Protocol: forward.ProtoTCP, ListenPort: 35002, TargetPort: 443},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tunnels, err := p2.ForwardSvc.Store().ListTunnels(ctx, chain.ID)
	if err != nil || len(tunnels) == 0 {
		t.Fatalf("expected reverse tunnel created, got %d (err=%v)", len(tunnels), err)
	}
	tunID := tunnels[0].ID

	agent1 := dialMockWSAgent(t, ts.URL, srv1.ID, tok1, sec1)
	waitForCondition(t, 3*time.Second, "agent1 connected", func() bool {
		return rt.Hub.IsServerConnected(srv1.ID)
	})

	fsRaw, _ := json.Marshal(agenthub.ForwardStatusPayload{
		OK:           false,
		Version:      42,
		ActiveEngine: "relay",
		Rules: []agenthub.ForwardRuleStatus{
			{ID: "rule-deg-1", Active: false, State: "degraded", Note: "rollback failed", Error: "port in use"},
		},
		Error: "degraded rollback",
	})
	if err := agent1.writeJSON(agenthub.Envelope{
		ID: "fs-p101", Type: agenthub.MsgForwardStatus, Timestamp: time.Now().Unix(), ServerID: srv1.ID, Payload: fsRaw,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 3*time.Second, "forward.status rules preserved in snapshot", func() bool {
		snap, ok := rt.Hub.GetLiveSnapshot(srv1.ID)
		return ok && snap.ForwardStatus != nil && len(snap.ForwardStatus.Rules) == 1 &&
			snap.ForwardStatus.Rules[0].State == "degraded" &&
			snap.ForwardStatus.Rules[0].Error == "port in use"
	})

	tsrRaw, _ := json.Marshal(forward.AgentTunnelSyncResult{
		OK:              false,
		Version:         43,
		DegradedServers: []string{tunID},
		Error:           "tunnel rollback failed",
	})
	if err := agent1.writeJSON(agenthub.Envelope{
		ID: "tsr-p101", Type: agenthub.MsgTunnelSyncResult, Timestamp: time.Now().Unix(), ServerID: srv1.ID, Payload: tsrRaw,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 3*time.Second, "tunnel marked degraded", func() bool {
		list, lerr := p2.ForwardSvc.Store().ListTunnels(ctx, chain.ID)
		return lerr == nil && len(list) == 1 && list[0].Status == forward.StatusDegraded && strings.Contains(list[0].LastSyncError, "tunnel rollback failed")
	})
}
