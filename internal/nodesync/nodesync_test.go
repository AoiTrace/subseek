package nodesync

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	_ "modernc.org/sqlite"
)

func TestBuildClashProxyAndURILosslessProtocols(t *testing.T) {
	realPriv, realPub, err := xraywizard.GenerateRealityKeyPair()
	if err != nil {
		t.Fatalf("generate reality keypair: %v", err)
	}
	wgPriv, wgPub, err := xraywizard.GenerateWireGuardKeyPair()
	if err != nil {
		t.Fatalf("generate wg keypair: %v", err)
	}
	ssSrvKey, _ := xraywizard.GenerateSS2022Key("2022-blake3-aes-128-gcm")
	ssUserKey, _ := xraywizard.GenerateSS2022Key("2022-blake3-aes-128-gcm")

	t.Run("VLESS Reality derives pubkey from privateKey", func(t *testing.T) {
		spec := InboundProxySpec{
			Name:         "HK-Reality",
			Host:         "hk.example.com",
			Port:         443,
			Protocol:     "vless",
			Transport:    "raw",
			Security:     "reality",
			SettingsJSON: `{"clients":[{"id":"11111111-1111-4111-8111-111111111111","flow":"xtls-rprx-vision","email":"u1"}]}`,
			StreamJSON:   `{"network":"raw","security":"reality","realitySettings":{"privateKey":"` + realPriv + `","serverNames":["www.microsoft.com"],"shortIds":["a1b2c3d4"]}}`,
		}
		p, err := BuildClashProxy(spec)
		if err != nil {
			t.Fatalf("BuildClashProxy: %v", err)
		}
		if p["type"] != "vless" || p["flow"] != "xtls-rprx-vision" || p["tls"] != true || p["servername"] != "www.microsoft.com" {
			t.Fatalf("unexpected vless reality proxy: %+v", p)
		}
		ro, ok := p["reality-opts"].(map[string]any)
		if !ok || ro["public-key"] != realPub || ro["short-id"] != "a1b2c3d4" {
			t.Fatalf("expected derived public-key %s, got %+v", realPub, ro)
		}
		uri := BuildShareURI(spec)
		if !strings.HasPrefix(uri, "vless://") || !strings.Contains(uri, "pbk="+realPub) || !strings.Contains(uri, "flow=xtls-rprx-vision") {
			t.Fatalf("unexpected vless reality uri: %s", uri)
		}
	})

	t.Run("VLESS XHTTP preserves downloadSettings", func(t *testing.T) {
		spec := InboundProxySpec{
			Name:         "US-XHTTP",
			Host:         "us.example.com",
			Port:         443,
			Protocol:     "vless",
			Transport:    "xhttp",
			Security:     "tls",
			SettingsJSON: `{"clients":[{"id":"22222222-2222-4222-8222-222222222222"}]}`,
			StreamJSON: `{
				"network":"xhttp","security":"tls",
				"tlsSettings":{"serverName":"cdn.example.com","alpn":["h2"]},
				"xhttpSettings":{"path":"/split","host":"cdn.example.com","mode":"packet-up","extra":{"downloadSettings":{"address":"dl.example.com","port":8443,"security":"tls"}}}
			}`,
		}
		p, err := BuildClashProxy(spec)
		if err != nil {
			t.Fatalf("BuildClashProxy: %v", err)
		}
		if p["network"] != "xhttp" {
			t.Fatalf("expected network=xhttp, got %v", p["network"])
		}
		xo, _ := p["xhttp-opts"].(map[string]any)
		if xo["path"] != "/split" || xo["host"] != "cdn.example.com" || xo["mode"] != "packet-up" {
			t.Fatalf("unexpected xhttp-opts: %+v", xo)
		}
		extra, _ := xo["extra"].(map[string]any)
		if extra == nil || extra["downloadSettings"] == nil {
			t.Fatalf("missing extra.downloadSettings: %+v", xo)
		}
		if xo["download-settings"] == nil {
			t.Fatalf("missing download-settings mirror: %+v", xo)
		}
		uri := BuildShareURI(spec)
		if !strings.Contains(uri, "type=xhttp") || !strings.Contains(uri, "downloadSettings") {
			t.Fatalf("unexpected xhttp uri: %s", uri)
		}
	})

	t.Run("WS gRPC HTTPUpgrade transports", func(t *testing.T) {
		wsProxy, err := BuildClashProxy(InboundProxySpec{
			Name: "VMess-WS", Host: "ws.example.com", Port: 443, Protocol: "vmess", Transport: "ws", Security: "tls",
			SettingsJSON: `{"clients":[{"id":"33333333-3333-4333-8333-333333333333"}]}`,
			StreamJSON:   `{"network":"ws","security":"tls","wsSettings":{"path":"/vm","host":"h.example.com"},"tlsSettings":{"serverName":"s.example.com","alpn":["http/1.1"]}}`,
		})
		if err != nil {
			t.Fatalf("ws: %v", err)
		}
		wsOpts, _ := wsProxy["ws-opts"].(map[string]any)
		hdrs, _ := wsOpts["headers"].(map[string]any)
		if wsOpts["path"] != "/vm" || hdrs["Host"] != "h.example.com" {
			t.Fatalf("unexpected ws-opts: %+v", wsOpts)
		}

		grpcProxy, err := BuildClashProxy(InboundProxySpec{
			Name: "Trojan-gRPC", Host: "gr.example.com", Port: 443, Protocol: "trojan", Transport: "grpc", Security: "tls",
			SettingsJSON: `{"clients":[{"password":"pw"}]}`,
			StreamJSON:   `{"network":"grpc","security":"tls","grpcSettings":{"serviceName":"my-svc"},"tlsSettings":{"serverName":"gr.example.com"}}`,
		})
		if err != nil {
			t.Fatalf("grpc: %v", err)
		}
		go_, _ := grpcProxy["grpc-opts"].(map[string]any)
		if go_["grpc-service-name"] != "my-svc" || grpcProxy["sni"] != "gr.example.com" {
			t.Fatalf("unexpected grpc proxy: %+v", grpcProxy)
		}

		huProxy, err := BuildClashProxy(InboundProxySpec{
			Name: "VLESS-HU", Host: "hu.example.com", Port: 443, Protocol: "vless", Transport: "httpupgrade", Security: "tls",
			SettingsJSON: `{"clients":[{"id":"44444444-4444-4444-8444-444444444444"}]}`,
			StreamJSON:   `{"network":"httpupgrade","security":"tls","httpupgradeSettings":{"path":"/up","host":"up.example.com"}}`,
		})
		if err != nil {
			t.Fatalf("httpupgrade: %v", err)
		}
		huOpts, _ := huProxy["ws-opts"].(map[string]any)
		if huProxy["network"] != "ws" || huOpts["v2ray-http-upgrade"] != true || huOpts["path"] != "/up" {
			t.Fatalf("unexpected httpupgrade proxy: %+v", huProxy)
		}
	})

	t.Run("Hysteria2 AnyTLS Snell Mieru Naive SS2022 WireGuard", func(t *testing.T) {
		hy, err := BuildClashProxy(InboundProxySpec{
			Name: "Hy2", Host: "hy.example.com", Port: 443, PortRange: "20000-30000", Protocol: "hysteria", Transport: "hysteria", Security: "tls",
			SettingsJSON: `{"version":2,"users":[{"auth":"hy-pass"}]}`,
			StreamJSON:   `{"network":"hysteria","security":"tls","tlsSettings":{"serverName":"hy.example.com"},"hysteriaSettings":{"bandwidth":{"up":"100 mbps","down":"500 mbps"}},"finalmask":{"udp":[{"type":"salamander","settings":{"password":"obfs-pw"}}]}}`,
		})
		if err != nil || hy["type"] != "hysteria2" || hy["ports"] != "20000-30000" || hy["obfs"] != "salamander" || hy["obfs-password"] != "obfs-pw" || hy["up"] != "100 mbps" || hy["down"] != "500 mbps" {
			t.Fatalf("unexpected hy2 proxy: %+v err=%v", hy, err)
		}

		anyPlain, _ := BuildClashProxy(InboundProxySpec{
			Name: "AnyTLS", Host: "a.example.com", Port: 443, Protocol: "anytls", Security: "tls",
			SettingsJSON: `{"users":[{"password":"apw"}]}`, StreamJSON: `{"security":"tls","tlsSettings":{"serverName":"a.example.com","alpn":["h2"]}}`,
		})
		if _, hasNet := anyPlain["network"]; hasNet {
			t.Fatalf("plain AnyTLS must not set network marker: %+v", anyPlain)
		}

		anyReality, _ := BuildClashProxy(InboundProxySpec{
			Name: "AnyTLS-R", Host: "a.example.com", Port: 443, Protocol: "anytls", Security: "reality",
			SettingsJSON: `{"users":[{"password":"apw"}]}`,
			StreamJSON:   `{"security":"reality","realitySettings":{"privateKey":"` + realPriv + `","serverNames":["www.apple.com"],"shortIds":["1234abcd"]}}`,
		})
		ro, _ := anyReality["reality-opts"].(map[string]any)
		if anyReality["network"] != "tcp" || ro["public-key"] != realPub {
			t.Fatalf("unexpected AnyTLS+REALITY proxy: %+v", anyReality)
		}

		for _, ver := range []int{4, 5, 6} {
			sn, err := BuildClashProxy(InboundProxySpec{
				Name: "Snell", Host: "sn.example.com", Port: 8443, Protocol: "snell",
				SettingsJSON: `{"users":[{"psk":"sn-psk","version":` + string(rune('0'+ver)) + `,"obfs_mode":"http","obfs_host":"bing.com"}]}`,
			})
			if err != nil || sn["type"] != "snell" || sn["version"] != ver || sn["psk"] != "sn-psk" {
				t.Fatalf("snell v%d mismatch: %+v err=%v", ver, sn, err)
			}
		}

		miSpec := InboundProxySpec{
			Name: "Mieru-UDP", Host: "m.example.com", Port: 2999, PortRange: "2999-3010", Protocol: "mieru", Transport: "udp",
			SettingsJSON: `{"transport":"UDP","users":[{"username":"mu","password":"mp"}]}`,
		}
		mi, err := BuildClashProxy(miSpec)
		if err != nil || mi["type"] != "mieru" || mi["transport"] != "UDP" || mi["port-range"] != "2999-3010" || mi["username"] != "mu" {
			t.Fatalf("unexpected mieru proxy: %+v err=%v", mi, err)
		}
		if uri := BuildShareURI(miSpec); !strings.HasPrefix(uri, "mierus://") || !strings.Contains(uri, "protocol=UDP") {
			t.Fatalf("unexpected mieru uri: %s", uri)
		}

		naiveSpec := InboundProxySpec{
			Name: "Naive", Host: "n.example.com", Port: 443, Protocol: "naive", Security: "tls",
			SettingsJSON: `{"users":[{"username":"nu","password":"np"}]}`,
			StreamJSON:   `{"security":"tls","tlsSettings":{"serverName":"n.example.com","alpn":["h2","http/1.1"]}}`,
		}
		nv, err := BuildClashProxy(naiveSpec)
		if err != nil || nv["type"] != "http" || nv["tls"] != true || nv["sni"] != "n.example.com" {
			t.Fatalf("unexpected naive proxy: %+v err=%v", nv, err)
		}
		if uri := BuildShareURI(naiveSpec); !strings.HasPrefix(uri, "naive+https://nu:np@n.example.com:443") {
			t.Fatalf("unexpected naive uri: %s", uri)
		}

		ss, err := BuildClashProxy(InboundProxySpec{
			Name: "SS2022", Host: "ss.example.com", Port: 8388, Protocol: "shadowsocks",
			SettingsJSON: `{"method":"2022-blake3-aes-128-gcm","password":"` + ssSrvKey + `","clients":[{"password":"` + ssUserKey + `"}]}`,
		})
		if err != nil || ss["type"] != "ss" || ss["password"] != ssSrvKey+":"+ssUserKey || ss["udp"] != true {
			t.Fatalf("unexpected ss2022 proxy: %+v err=%v", ss, err)
		}

		wantWGPriv, _, wantWGAllowed, _ := xraywizard.DeriveWireGuardClientIdentity("client-priv-key", 0, []string{"10.0.0.2/24"})
		wg, err := BuildClashProxy(InboundProxySpec{
			Name: "WG", Host: "wg.example.com", Port: 51820, Protocol: "wireguard",
			SettingsJSON: `{"secretKey":"` + wgPriv + `","address":["10.0.0.2/24"],"mtu":1380,"reserved":[1,2,3]}`,
			Credential:   UserCredential{Password: "client-priv-key"},
		})
		if err != nil || wg["type"] != "wireguard" || wg["public-key"] != wgPub || wg["ip"] != strings.TrimSuffix(wantWGAllowed[0], "/32") || wg["mtu"] != 1380 || wg["private-key"] != wantWGPriv {
			t.Fatalf("unexpected wireguard proxy: %+v err=%v", wg, err)
		}
	})
}

func TestLegacySchemaUpgradeIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// Pre-Phase3 minimal nodes and servers tables without new columns.
	_, err = db.Exec(`
		CREATE TABLE nodes (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL, node_name TEXT NOT NULL);
		CREATE TABLE servers (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL);
	`)
	if err != nil {
		t.Fatalf("seed legacy tables: %v", err)
	}
	if err := storage.EnsurePhase3Schema(db); err != nil {
		t.Fatalf("first EnsurePhase3Schema: %v", err)
	}
	if err := storage.EnsurePhase3Schema(db); err != nil {
		t.Fatalf("second EnsurePhase3Schema: %v", err)
	}
	_ = db.Close()

	// Fresh TrafficRepository initialization also passes cleanly with idempotent migration.
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()

	ctx := context.Background()
	exp := time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC)
	srv, err := repo.CreateServer(ctx, storage.Server{
		Name:                   "Tokyo Edge",
		Host:                   "jp.example.com",
		Region:                 "JP",
		DDNSEnabled:            true,
		IPv6Enabled:            true,
		SelfStealEnabled:       true,
		HideIP:                 true,
		ExpiresAt:              &exp,
		RenewalPrice:           99.5,
		RenewalCurrency:        "CNY",
		RenewalCycle:           "yearly",
		TrafficCalibratedBytes: 1024 * 1024,
	}, "raw-agent-token-xyz")
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	got, err := repo.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if !got.DDNSEnabled || !got.IPv6Enabled || !got.SelfStealEnabled || !got.HideIP || got.RenewalPrice != 99.5 || got.RenewalCurrency != "CNY" || got.RenewalCycle != "yearly" || got.TrafficCalibratedBytes != 1024*1024 || got.ExpiresAt == nil || !got.ExpiresAt.Equal(exp) {
		t.Fatalf("server phase 3 fields mismatch: %+v", got)
	}
}

func TestSyncerLifecyclePreserveTagsCascadeAndURIs(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()

	db := repo.DB()
	_, err = db.Exec(`INSERT INTO users (username, password_hash, role, created_at, updated_at) VALUES ('admin', 'h', 'admin', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP), ('alice', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}
	enc, _ := agenthub.NewAESGCMEncryptor([]byte("nodesync-test-key"))
	srvStore := agenthub.NewSQLServerStore(db)
	inbStore := xraywizard.NewSQLInboundStore(db)
	exitStore := xraywizard.NewSQLUserExitStore(db, enc)

	srv := &agenthub.ServerRecord{
		Name: "HK-Main", Host: "hk.example.com", Region: "HK",
		TokenHash: agenthub.HashToken("tok-1"), TokenPrefix: "tok-1", HMACSecretEnc: "enc",
	}
	if err := srvStore.CreateServer(ctx, srv); err != nil {
		t.Fatalf("create server: %v", err)
	}

	inb := &xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "vless-443", Remark: "HK Reality 443",
		Protocol: "vless", Transport: "raw", Security: "reality", Port: 443,
		SettingsJSON: `{"clients":[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","flow":"xtls-rprx-vision"}]}`,
		StreamJSON:   `{"network":"raw","security":"reality","realitySettings":{"serverNames":["www.cloudflare.com"],"publicKey":"PUBKEY123","shortIds":["deadbeef"]}}`,
		Enabled:      true,
	}
	if err := inbStore.CreateInbound(ctx, inb); err != nil {
		t.Fatalf("create inbound: %v", err)
	}

	syncer := NewSyncer(repo, inbStore, srvStore, exitStore)
	if err := syncer.SyncInbound(ctx, inb.ID); err != nil {
		t.Fatalf("SyncInbound: %v", err)
	}

	nodes, err := repo.ListNodes(ctx, "admin")
	if err != nil || len(nodes) != 1 {
		t.Fatalf("expected 1 synced node, got %d err=%v", len(nodes), err)
	}
	managedNode := nodes[0]
	if managedNode.ManagedServerID == nil || *managedNode.ManagedServerID != srv.ID || managedNode.ManagedInboundID == nil || *managedNode.ManagedInboundID != inb.ID {
		t.Fatalf("managed ids missing: %+v", managedNode)
	}

	// Create a sibling relay node referencing managedNode via chain_proxy_node_id and relay_group_node_ids.
	relayNode, err := repo.CreateNode(ctx, storage.Node{
		Username: "admin", NodeName: "Relay-1", Protocol: "ss",
		RawURL: "ss://YWVzLTEyOC1nY206cHc@1.2.3.4:8388#Relay-1", ClashConfig: `{"name":"Relay-1","type":"ss","server":"1.2.3.4","port":8388}`,
		Enabled: true, Tag: "manual", Tags: []string{"manual"}, ChainProxyNodeID: &managedNode.ID,
	})
	if err != nil {
		t.Fatalf("create relay node: %v", err)
	}
	relayGroupNode, err := repo.CreateNode(ctx, storage.Node{
		Username: "admin", NodeName: "RelayGrp-1", Protocol: "ss",
		RawURL: "ss://YWVzLTEyOC1nY206cHc@1.2.3.5:8388#RelayGrp-1", ClashConfig: `{"name":"RelayGrp-1","type":"ss","server":"1.2.3.5","port":8388}`,
		Enabled: true, Tag: "manual", Tags: []string{"manual"}, RelayGroupName: "GRP", RelayGroupNodeIDs: []int64{managedNode.ID},
	})
	if err != nil {
		t.Fatalf("create relay group node: %v", err)
	}

	// Admin customizes managed node tags, flag prefix, probe_enabled, and chain_proxy_node_id.
	managedNode.NodeName = "🇭🇰 MyCustomHK"
	managedNode.Tags = []string{"premium", "hk-vip"}
	managedNode.Tag = "premium"
	managedNode.ChainProxyNodeID = &relayNode.ID
	if _, err := repo.UpdateNode(ctx, managedNode); err != nil {
		t.Fatalf("customize managed node: %v", err)
	}
	_, _ = db.Exec(`UPDATE nodes SET probe_enabled = 1 WHERE id = ?`, managedNode.ID)

	// Update inbound port/security and re-sync. Admin customizations MUST be preserved!
	inb.Port = 8443
	inb.Enabled = false
	if err := inbStore.UpdateInbound(ctx, inb); err != nil {
		t.Fatalf("update inbound: %v", err)
	}
	if err := syncer.SyncInbound(ctx, inb.ID); err != nil {
		t.Fatalf("re-SyncInbound: %v", err)
	}

	refreshed, err := repo.GetNode(ctx, managedNode.ID, "admin")
	if err != nil {
		t.Fatalf("get refreshed node: %v", err)
	}
	if refreshed.NodeName != "🇭🇰 MyCustomHK" || !refreshed.ProbeEnabled || refreshed.ChainProxyNodeID == nil || *refreshed.ChainProxyNodeID != relayNode.ID {
		t.Fatalf("customizations lost: %+v", refreshed)
	}
	if refreshed.Enabled != false {
		t.Fatalf("expected enabled=false refreshed from inbound")
	}
	tagSet := map[string]bool{}
	for _, tg := range refreshed.Tags {
		tagSet[tg] = true
	}
	if !tagSet["premium"] || !tagSet["hk-vip"] || !tagSet["HK-Main"] {
		t.Fatalf("expected custom tags + server tag preserved, got %v", refreshed.Tags)
	}
	var cfg map[string]any
	_ = json.Unmarshal([]byte(refreshed.ClashConfig), &cfg)
	if int(cfg["port"].(float64)) != 8443 {
		t.Fatalf("expected port updated to 8443, got %v", cfg["port"])
	}

	// Seed alice's authorized package binding so routed exit resolves a real parent inbound and credential.
	_, err = db.Exec(`
		INSERT INTO packages (id, name) VALUES (1, 'Starter');
		INSERT INTO package_node_settings (package_id, inbound_id, enabled) VALUES (1, ?, 1);
		INSERT INTO user_packages (id, username, package_id, credential_email, credential_uuid, credential_secret, status)
		VALUES (10, 'alice', 1, 'p10-alice', 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb', 'secret-10', 'active');
	`, inb.ID)
	if err != nil {
		t.Fatalf("seed package: %v", err)
	}
	// Re-enable inbound while testing routed exit node creation (disabled inbounds are never valid parents).
	inb.Enabled = true
	if err := inbStore.UpdateInbound(ctx, inb); err != nil {
		t.Fatalf("re-enable inbound: %v", err)
	}

	// Non-silent routed exit creates virtual child node; flipping silent_bind=true removes it.
	ex := &xraywizard.UserExitRecord{
		Username: "alice", Name: "JP-Home", ServerID: &srv.ID, ExitType: "server_landing",
		OutboundTag: "re-alice-jp", SilentBind: false, Enabled: true,
	}
	if err := exitStore.CreateUserExit(ctx, ex, ""); err != nil {
		t.Fatalf("create exit: %v", err)
	}
	if err := syncer.SyncRoutedExitNode(ctx, ex.ID); err != nil {
		t.Fatalf("SyncRoutedExitNode: %v", err)
	}
	allNodes, _ := repo.ListNodes(ctx, "admin")
	var foundExitNode bool
	for _, n := range allNodes {
		if n.RoutedUserExitID != nil && *n.RoutedUserExitID == ex.ID && n.RoutedParentInboundID != nil && *n.RoutedParentInboundID == inb.ID {
			foundExitNode = true
		}
	}
	if !foundExitNode {
		t.Fatalf("expected virtual routed exit child node")
	}
	ex.SilentBind = true
	_ = exitStore.UpdateUserExit(ctx, ex, nil)
	if err := syncer.SyncRoutedExitNode(ctx, ex.ID); err != nil {
		t.Fatalf("SyncRoutedExitNode silent: %v", err)
	}
	allNodes, _ = repo.ListNodes(ctx, "admin")
	for _, n := range allNodes {
		if n.RoutedUserExitID != nil && *n.RoutedUserExitID == ex.ID {
			t.Fatalf("expected silent_bind exit virtual node removed")
		}
	}

	// Re-create non-silent exit, then test RemoveInboundNodes cascades both managed & child nodes and prunes sibling references.
	ex.SilentBind = false
	_ = exitStore.UpdateUserExit(ctx, ex, nil)
	_ = syncer.SyncRoutedExitNode(ctx, ex.ID)
	if err := syncer.RemoveInboundNodes(ctx, inb.ID); err != nil {
		t.Fatalf("RemoveInboundNodes: %v", err)
	}
	relayAfter, _ := repo.GetNode(ctx, relayNode.ID, "admin")
	if relayAfter.ChainProxyNodeID != nil {
		t.Fatalf("expected chain_proxy_node_id pruned, got %v", *relayAfter.ChainProxyNodeID)
	}
	grpAfter, _ := repo.GetNode(ctx, relayGroupNode.ID, "admin")
	if len(grpAfter.RelayGroupNodeIDs) != 0 || grpAfter.RelayGroupName != "" {
		t.Fatalf("expected relay group pruned when emptied, got name=%q ids=%v", grpAfter.RelayGroupName, grpAfter.RelayGroupNodeIDs)
	}
	allNodes, _ = repo.ListNodes(ctx, "admin")
	for _, n := range allNodes {
		if n.ManagedInboundID != nil || n.RoutedParentInboundID != nil {
			t.Fatalf("expected managed and child nodes removed, found %+v", n)
		}
	}

	// Test ReconcileAll + AddFlagsToAll + ListUserInboundURIs.
	inb.Enabled = true
	_ = inbStore.UpdateInbound(ctx, inb)
	if err := syncer.ReconcileAll(ctx); err != nil {
		t.Fatalf("ReconcileAll: %v", err)
	}
	us1, un1, err := syncer.AddFlagsToAll(ctx, nil)
	if err != nil || us1 == 0 || un1 == 0 {
		t.Fatalf("expected flags added, got servers=%d nodes=%d err=%v", us1, un1, err)
	}
	us2, _, err := syncer.AddFlagsToAll(ctx, nil)
	if err != nil || us2 != 0 {
		t.Fatalf("expected AddFlagsToAll idempotent, got %d err=%v", us2, err)
	}

	// Verify ListUserInboundURIs with EntryResolver using the authorized package seeded above.
	items, err := ListUserInboundURIs(ctx, db, URIFilter{Username: "alice", ServerID: srv.ID}, func(_ context.Context, _ int64, _ string, _ int) (string, int, bool) {
		return "entry.example.com", 9443, true
	})
	if err != nil || len(items) != 1 {
		t.Fatalf("expected 1 URI item, got %d err=%v", len(items), err)
	}
	if !items[0].EntryRewritten || items[0].Host != "entry.example.com" || items[0].Port != 9443 || !strings.Contains(items[0].URI, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb@entry.example.com:9443") {
		t.Fatalf("unexpected URI item: %+v", items[0])
	}

	// RemoveServerNodes deletes remaining managed & child nodes.
	if err := syncer.RemoveServerNodes(ctx, srv.ID); err != nil {
		t.Fatalf("RemoveServerNodes: %v", err)
	}
	allNodes, _ = repo.ListNodes(ctx, "admin")
	for _, n := range allNodes {
		if n.ManagedServerID != nil && *n.ManagedServerID == srv.ID {
			t.Fatalf("expected server node removed, found %+v", n)
		}
	}
}
