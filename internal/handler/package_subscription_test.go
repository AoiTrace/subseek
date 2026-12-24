package handler

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/storage"
	"gopkg.in/yaml.v3"
)

func TestDynamicPackageSubscriptionPipeline(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "pkgsub.db")
	repo, err := storage.NewTrafficRepository(dbPath)
	if err != nil {
		t.Fatalf("repo: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	db := repo.DB()
	if err := billing.EnsureSchema(ctx, db); err != nil {
		t.Fatalf("billing EnsureSchema: %v", err)
	}
	if err := forward.EnsureSchema(ctx, db); err != nil {
		t.Fatalf("forward EnsureSchema: %v", err)
	}

	if err := repo.CreateUser(ctx, "alice", "a@t.local", "alice", "h", storage.RoleUser, ""); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateUser(ctx, "staticuser", "s@t.local", "staticuser", "h", storage.RoleUser, ""); err != nil {
		t.Fatal(err)
	}
	aliceToken, err := repo.GetOrCreateUserToken(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	staticToken, err := repo.GetOrCreateUserToken(ctx, "staticuser")
	if err != nil {
		t.Fatal(err)
	}
	aliceShort, _ := repo.GetEffectiveUserShortCode(ctx, "alice")

	// Seed static file for staticuser (zero regression check).
	baseDir := filepath.Join(dir, "subscribes")
	_ = os.MkdirAll(baseDir, 0o755)
	staticYAML := "proxies:\n  - {name: StaticSS, type: ss, server: 8.8.8.8, port: 443, cipher: aes-128-gcm, password: secret}\nproxy-groups:\n  - {name: PROXY, type: select, proxies: [StaticSS]}\nrules:\n  - MATCH,PROXY\n"
	_ = os.WriteFile(filepath.Join(baseDir, "static.yaml"), []byte(staticYAML), 0o644)
	sf, err := repo.CreateSubscribeFile(ctx, storage.SubscribeFile{
		Name: "static-sub", Type: storage.SubscribeTypeCreate, Filename: "static.yaml",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = repo.SetUserSubscriptions(ctx, "staticuser", []int64{sf.ID})

	// Generate real X25519 key pair to verify Reality public-key derivation from privateKey.
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	privB64 := base64.RawURLEncoding.EncodeToString(priv.Bytes())
	wantPubB64 := base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes())

	// Seed servers & inbounds (VLESS Reality, Snell v6, AnyTLS Reality, Hy2).
	_, err = db.ExecContext(ctx, `
		INSERT INTO servers (id, name, host, token_hash) VALUES
		  (1, 'Entry', '1.1.1.1', 'th1'),
		  (2, 'Landing', '198.51.100.20', 'th2');
		INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, transport, security, port, settings_json, stream_json, traffic_multiplier, enabled) VALUES
		  (1, 2, 'vless-reality', 'JP-Reality', 'vless', 'tcp', 'reality', 443,
		    '{"flow":"xtls-rprx-vision"}',
		    '{"network":"tcp","security":"reality","realitySettings":{"serverNames":["www.microsoft.com"],"privateKey":"`+privB64+`","shortIds":["abcd1234"],"fingerprint":"chrome"}}',
		    1.5, 1),
		  (2, 2, 'snell-v6', 'JP-Snell6', 'snell', 'tcp', 'none', 8443, '{"version":6}', '{}', 1.0, 1),
		  (3, 2, 'anytls-r', 'JP-AnyTLS-R', 'anytls', 'tcp', 'reality', 9443, '{}',
		    '{"security":"reality","realitySettings":{"serverNames":["www.apple.com"],"publicKey":"`+wantPubB64+`"}}', 1.0, 1);
	`)
	if err != nil {
		t.Fatalf("seed servers/inbounds: %v", err)
	}

	// Seed enabled forward chain targeting inbound 1 (rewrite 198.51.100.20:443 -> cdn-entry.example.com:31001).
	nodesJSON, _ := json.Marshal([]forward.CanvasNode{
		{ID: "n1", Type: forward.NodeEntryServer, ServerID: 1},
		{ID: "n2", Type: forward.NodeXrayInbound, InboundID: 1, ServerID: 2},
	})
	hopsJSON, _ := json.Marshal([]forward.CompiledHop{
		{HopID: "h0", HopIndex: 0, SourceNodeID: "n1", TargetNodeID: "n2", SourceServerID: 1, TargetServerID: 2, TargetHost: "198.51.100.20", TargetPort: 443, ListenPort: 31001},
	})
	if _, err := db.ExecContext(ctx, `
		INSERT INTO forward_chains (id, name, mode, nodes_json, edges_json, compiled_hops_json, entry_domain, enabled, status)
		VALUES ('chain1', 'Entry->JP', 'classic', ?, '[]', ?, 'cdn-entry.example.com', 1, 'active')`,
		string(nodesJSON), string(hopsJSON)); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	fixedExpire := now.Add(30 * 24 * time.Hour)
	billSvc := billing.NewService(billing.NewSQLStore(db), nil, billing.WithClock(func() time.Time { return now }))
	fwdSvc, err := forward.NewService(forward.Deps{DB: db})
	if err != nil {
		t.Fatal(err)
	}

	pkg, err := billSvc.CreatePackage(ctx, billing.Package{
		Name: "Pro", TrafficLimitBytes: 10000, BillingDirection: billing.BillingDirectionBoth,
		DurationDays: 30, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	aliceUP, err := billSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID, Label: "Pro1", SubShortCode: "alicesub1", ExpiresAt: &fixedExpire,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Record traffic: raw up=400, down=600 -> 1000 * 1.5 = 1500 billed.
	if _, err := billSvc.ApplyStatsReport(ctx, billing.StatsReport{
		ServerID: 2, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []billing.UserTrafficDelta{{Email: aliceUP.CredentialEmail, InboundTag: "vless-reality", UpBytes: 400, DownBytes: 600}},
	}); err != nil {
		t.Fatal(err)
	}

	// Enable info nodes & multiplier suffix in system settings.
	sysCfg, _ := repo.GetSystemConfig(ctx)
	sysCfg.EnableSubInfoNodes = true
	sysCfg.SubInfoTrafficPrefix = "⌛剩余流量"
	sysCfg.SubInfoExpirePrefix = "📅过期时间"
	_ = repo.UpdateSystemConfig(ctx, sysCfg)

	store := auth.NewTokenStore(time.Hour)
	subConcrete := NewSubscriptionHandlerConcrete(repo, baseDir)
	subConcrete.SetBillingService(billSvc)
	subConcrete.SetInboundEntryResolver(fwdSvc)
	subEndpoint := &subscriptionEndpoint{tokens: store, repo: repo, inner: subConcrete}
	shortHandler := NewShortLinkHandler(repo, subConcrete)

	// 1. Static user (no user_packages) remains 100% compatible.
	rec := httptest.NewRecorder()
	subEndpoint.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/clash/subscribe?token="+staticToken+"&filename=static.yaml", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "StaticSS") {
		t.Fatalf("static user regression: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Dynamic Clash subscription via token (no subscribe_files needed!).
	rec = httptest.NewRecorder()
	subEndpoint.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/clash/subscribe?token="+aliceToken+"&t=clash", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("clash dynamic sub failed: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// Check exact subscription-userinfo header: upload + download == 1500, total == 10000.
	ui := rec.Header().Get("subscription-userinfo")
	if !strings.Contains(ui, "upload=600; download=900; total=10000; expire="+strconv.FormatInt(fixedExpire.Unix(), 10)) {
		t.Fatalf("unexpected subscription-userinfo: %q", ui)
	}
	// Check credential UUID injected, forward entry rewritten on JP-Reality, landing IP hidden for that node, SNI kept, derived pubkey present, [1.5x] & info nodes!
	if !strings.Contains(body, aliceUP.CredentialUUID) {
		t.Fatalf("missing user package UUID in clash output")
	}
	var parsed map[string]any
	if err := yaml.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid clash yaml: %v", err)
	}
	foundReality := false
	for _, item := range parsed["proxies"].([]any) {
		pm := item.(map[string]any)
		if name, _ := pm["name"].(string); strings.Contains(name, "JP-Reality") {
			foundReality = true
			if pm["server"] != "cdn-entry.example.com" || intValue(pm["port"]) != 31001 {
				t.Fatalf("forward entry rewrite wrong on JP-Reality: %+v", pm)
			}
			if pm["servername"] != "www.microsoft.com" {
				t.Fatalf("SNI lost after forward entry rewrite: %+v", pm)
			}
			ro, _ := pm["reality-opts"].(map[string]any)
			if ro["public-key"] != wantPubB64 {
				t.Fatalf("reality derived pubkey missing on JP-Reality: %+v", pm)
			}
			if !strings.Contains(name, "[1.5x]") {
				t.Fatalf("multiplier suffix [1.5x] missing: %q", name)
			}
		}
	}
	if !foundReality {
		t.Fatalf("JP-Reality missing from clash output: %s", body)
	}
	// Verify proxy-groups actually contain JP-Reality [1.5x]!
	foundInGroup := false
	for _, item := range parsed["proxy-groups"].([]any) {
		gm := item.(map[string]any)
		if gm["name"] == "🚀 节点选择" {
			for _, ref := range gm["proxies"].([]any) {
				if s, _ := ref.(string); strings.Contains(s, "JP-Reality") {
					foundInGroup = true
				}
			}
		}
	}
	if !foundInGroup {
		t.Fatalf("proxy-group 🚀 节点选择 did not include dynamic JP-Reality node: %s", body)
	}
	if !strings.Contains(body, "⌛剩余流量") || !strings.Contains(body, "📅过期时间") {
		t.Fatalf("virtual info nodes missing: %s", body)
	}
	// Snell v6 must be filtered out of Clash YAML.
	if strings.Contains(body, "JP-Snell6") {
		t.Fatalf("snell v6 must be filtered out for Clash")
	}

	// 3. Multi-client conversions (sing-box, surge, loon, quanx->qx, v2ray, subseek, shadowrocket, stash, egern, surfboard, uri).
	for _, ct := range []string{"subseek", "sing-box", "surge", "loon", "quanx", "v2ray", "shadowrocket", "stash", "egern", "surfboard", "uri"} {
		rec = httptest.NewRecorder()
		subEndpoint.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/clash/subscribe?token="+aliceToken+"&t="+ct, nil))
		if rec.Code != http.StatusOK || len(rec.Body.Bytes()) == 0 {
			t.Fatalf("client conversion failed for t=%s: code=%d body=%s", ct, rec.Code, rec.Body.String())
		}
	}

	// 4. Protocol filter toggle: disable allow_surge_vless -> surge hides VLESS node.
	ext := DefaultExtendedSystemSettings()
	ext.ProtocolFilters.AllowSurgeVLESS = false
	extRaw, _ := json.Marshal(ext)
	_ = repo.SetSystemSetting(ctx, settingPhase3Extended, string(extRaw))
	rec = httptest.NewRecorder()
	subEndpoint.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/clash/subscribe?token="+aliceToken+"&t=surge", nil))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "JP-Reality") {
		t.Fatalf("expected VLESS filtered out on surge when allow_surge_vless=false, got code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Short links: standalone sub_short_code and direct userShortCode (no static file needed!).
	rec = httptest.NewRecorder()
	if !shortHandler.TryServe(rec, httptest.NewRequest(http.MethodGet, "/alicesub1?t=clash", nil)) {
		t.Fatalf("standalone sub_short_code did not match")
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "cdn-entry.example.com") {
		t.Fatalf("standalone sub_short_code output wrong: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	if !shortHandler.TryServe(rec, httptest.NewRequest(http.MethodGet, "/"+aliceShort+"?t=clash", nil)) {
		t.Fatalf("direct userShortCode did not match")
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "cdn-entry.example.com") {
		t.Fatalf("direct userShortCode output wrong: %d %s", rec.Code, rec.Body.String())
	}

	// 6. Cutoff when all packages expired/exhausted -> tokenInvalidYAML ("⚠️ 订阅已过期").
	disabled := billing.StatusDisabled
	if _, err := billSvc.UpdateUserPackage(ctx, aliceUP.ID, billing.UpdateUserPackageRequest{Status: &disabled}); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	subEndpoint.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/clash/subscribe?token="+aliceToken+"&t=clash", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "订阅已过期") {
		t.Fatalf("expected tokenInvalidYAML when all packages disabled, got code=%d body=%s", rec.Code, rec.Body.String())
	}
}
