package nodesync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func TestProxySS2022CamelCaseSnellAndWireGuardDerivation(t *testing.T) {
	ssSrvKey, _ := xraywizard.GenerateSS2022Key("2022-blake3-aes-128-gcm")
	rawSecret := "user-ss-secret-24-chars!"
	wantDerived, err := xraywizard.DeriveSS2022UserKey("2022-blake3-aes-128-gcm", rawSecret)
	if err != nil {
		t.Fatalf("DeriveSS2022UserKey: %v", err)
	}
	ssSpec := InboundProxySpec{
		Name:         "SS2022-Derived",
		Host:         "ss.example.com",
		Port:         8388,
		Protocol:     "shadowsocks",
		SettingsJSON: `{"method":"2022-blake3-aes-128-gcm","password":"` + ssSrvKey + `"}`,
		Credential:   UserCredential{Password: rawSecret},
	}
	ssProxy, err := BuildClashProxy(ssSpec)
	if err != nil {
		t.Fatalf("BuildClashProxy ss2022: %v", err)
	}
	wantCombined := ssSrvKey + ":" + wantDerived
	if ssProxy["password"] != wantCombined {
		t.Fatalf("SS2022 Clash password mismatch: got %v want %s", ssProxy["password"], wantCombined)
	}
	ssURI := BuildShareURI(ssSpec)
	wantEnc := base64.RawURLEncoding.EncodeToString([]byte("2022-blake3-aes-128-gcm:" + wantCombined))
	if !strings.Contains(ssURI, wantEnc) {
		t.Fatalf("SS2022 URI mismatch: got %s want token %s", ssURI, wantEnc)
	}

	// Snell reads both camelCase and legacy snake_case.
	snCamel, err := BuildClashProxy(InboundProxySpec{
		Name: "Snell-Camel", Host: "sn.example.com", Port: 9443, Protocol: "snell",
		SettingsJSON: `{"users":[{"psk":"sn-psk","version":5,"obfsMode":"tls","obfsHost":"bing.com"}],"shadowTls":{"password":"spw","handshake":"www.microsoft.com:443"}}`,
	})
	if err != nil {
		t.Fatalf("BuildClashProxy snell camelCase: %v", err)
	}
	obfsOpts, _ := snCamel["obfs-opts"].(map[string]any)
	pluginOpts, _ := snCamel["plugin-opts"].(map[string]any)
	if obfsOpts["mode"] != "tls" || obfsOpts["host"] != "bing.com" || pluginOpts["password"] != "spw" || pluginOpts["host"] != "www.microsoft.com" {
		t.Fatalf("snell camelCase extraction failed: %+v", snCamel)
	}

	snSnake, err := BuildClashProxy(InboundProxySpec{
		Name: "Snell-Snake", Host: "sn.example.com", Port: 9444, Protocol: "snell",
		SettingsJSON: `{"users":[{"psk":"sn-psk","version":4,"obfs_mode":"http","obfs_host":"apple.com"}],"shadow_tls":{"password":"spw2","handshake":"www.apple.com:443"}}`,
	})
	if err != nil {
		t.Fatalf("BuildClashProxy snell snake_case: %v", err)
	}
	obfsSnake, _ := snSnake["obfs-opts"].(map[string]any)
	pluginSnake, _ := snSnake["plugin-opts"].(map[string]any)
	if obfsSnake["mode"] != "http" || obfsSnake["host"] != "apple.com" || pluginSnake["password"] != "spw2" || pluginSnake["host"] != "www.apple.com" {
		t.Fatalf("snell snake_case extraction failed: %+v", snSnake)
	}

	// WireGuard derives clamped key and /32 IP when cred.Password is not a 32-byte key.
	wgPriv, wgPub, _ := xraywizard.GenerateWireGuardKeyPair()
	wantClientPriv, _, wantAllowed, _ := xraywizard.DeriveWireGuardClientIdentity("wg-user-secret", 0, []string{"10.40.0.1/24"})
	wgProxy, err := BuildClashProxy(InboundProxySpec{
		Name: "WG-Derived", Host: "wg.example.com", Port: 51820, Protocol: "wireguard",
		SettingsJSON: `{"secretKey":"` + wgPriv + `","address":["10.40.0.1/24"],"mtu":1420}`,
		Credential:   UserCredential{Password: "wg-user-secret"},
	})
	if err != nil {
		t.Fatalf("BuildClashProxy wg derived: %v", err)
	}
	wantIP := strings.TrimSuffix(wantAllowed[0], "/32")
	if wgProxy["private-key"] != wantClientPriv || wgProxy["public-key"] != wgPub || wgProxy["ip"] != wantIP {
		t.Fatalf("wg derived mismatch: got %+v want priv=%s pub=%s ip=%s", wgProxy, wantClientPriv, wgPub, wantIP)
	}

	// Valid 32-byte WireGuard client key is preserved verbatim.
	realClientPriv, _, _ := xraywizard.GenerateWireGuardKeyPair()
	wgRaw, err := BuildClashProxy(InboundProxySpec{
		Name: "WG-Raw", Host: "wg.example.com", Port: 51820, Protocol: "wireguard",
		SettingsJSON: `{"secretKey":"` + wgPriv + `","address":["10.40.0.1/24"]}`,
		Credential:   UserCredential{Password: realClientPriv},
	})
	if err != nil || wgRaw["private-key"] != realClientPriv || wgRaw["ip"] != "10.40.0.1" {
		t.Fatalf("wg valid 32-byte key mismatch: %+v err=%v", wgRaw, err)
	}
}

func TestSyncerAuthorizedCredentialAndNoBogusRoutedNode(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "r11.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()

	db := repo.DB()
	_, err = db.Exec(`
		ALTER TABLE packages ADD COLUMN bind_all_nodes INTEGER NOT NULL DEFAULT 0;
		INSERT INTO users (username, password_hash, role, created_at, updated_at) VALUES
			('admin', 'h', 'admin', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('alice', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('bob', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
		INSERT INTO packages (id, name, enabled, bind_all_nodes) VALUES
			(1, 'Restricted-Pkg', 1, 0),
			(2, 'Authorized-Pkg', 1, 0),
			(3, 'Expired-Pkg', 1, 1);
	`)
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}
	enc, _ := agenthub.NewAESGCMEncryptor([]byte("r11-test-key-12345"))
	srvStore := agenthub.NewSQLServerStore(db)
	inbStore := xraywizard.NewSQLInboundStore(db)
	exitStore := xraywizard.NewSQLUserExitStore(db, enc)

	srv := &agenthub.ServerRecord{
		Name: "JP-Main", Host: "jp.example.com", Region: "JP",
		TokenHash: agenthub.HashToken("tok-r11"), TokenPrefix: "tok-r11", HMACSecretEnc: "enc",
	}
	if err := srvStore.CreateServer(ctx, srv); err != nil {
		t.Fatalf("create server: %v", err)
	}

	inb1 := &xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "inb-restricted", Remark: "Restricted",
		Protocol: "vless", Transport: "raw", Security: "tls", Port: 443,
		SettingsJSON: `{"clients":[{"id":"00000000-0000-4000-8000-000000000001"}]}`,
		StreamJSON:   `{"network":"raw","security":"tls","tlsSettings":{"serverName":"jp.example.com"}}`,
		Enabled:      true,
	}
	inb2 := &xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "inb-authorized", Remark: "Authorized",
		Protocol: "vless", Transport: "raw", Security: "tls", Port: 8443,
		SettingsJSON: `{"clients":[{"id":"00000000-0000-4000-8000-000000000002"}]}`,
		StreamJSON:   `{"network":"raw","security":"tls","tlsSettings":{"serverName":"jp.example.com"}}`,
		Enabled:      true,
	}
	if err := inbStore.CreateInbound(ctx, inb1); err != nil {
		t.Fatalf("create inb1: %v", err)
	}
	if err := inbStore.CreateInbound(ctx, inb2); err != nil {
		t.Fatalf("create inb2: %v", err)
	}

	_, err = db.Exec(`
		INSERT INTO package_node_settings (package_id, inbound_id, enabled) VALUES (2, ?, 1);
		-- Admin has package 1 (not bound to inb2), expired package 3, and active package 2 (bound to inb2).
		INSERT INTO user_packages (id, username, package_id, credential_email, credential_uuid, credential_secret, status, expires_at) VALUES
			(10, 'admin', 1, 'p10-admin', 'aaaaaaaa-0000-4000-8000-000000000010', 'sec10', 'active', NULL),
			(11, 'admin', 3, 'p11-admin', 'aaaaaaaa-0000-4000-8000-000000000011', 'sec11', 'active', '2020-01-01 00:00:00'),
			(12, 'admin', 2, 'p12-admin', 'aaaaaaaa-0000-4000-8000-000000000012', 'sec12', 'active', '2099-01-01 00:00:00'),
			-- Alice only has degraded package 2 (bound to inb2, NOT inb1).
			(20, 'alice', 2, 'p20-alice', 'bbbbbbbb-0000-4000-8000-000000000020', 'sec20', 'degraded', '2099-01-01 00:00:00'),
			-- Bob only has unauthorized package 1.
			(30, 'bob', 1, 'p30-bob', 'cccccccc-0000-4000-8000-000000000030', 'sec30', 'active', '2099-01-01 00:00:00');
	`, inb2.ID)
	if err != nil {
		t.Fatalf("seed package bindings: %v", err)
	}

	syncer := NewSyncer(repo, inbStore, srvStore, exitStore)

	// SyncInbound for inb2 must select admin's authorized package 12, NOT package 10 or expired 11.
	if err := syncer.SyncInbound(ctx, inb2.ID); err != nil {
		t.Fatalf("SyncInbound inb2: %v", err)
	}
	node2, err := syncer.findNodeByManagedInbound(ctx, inb2.ID)
	if err != nil || node2 == nil {
		t.Fatalf("expected managed node for inb2: node=%+v err=%v", node2, err)
	}
	var cfg2 map[string]any
	_ = json.Unmarshal([]byte(node2.ClashConfig), &cfg2)
	if cfg2["uuid"] != "aaaaaaaa-0000-4000-8000-000000000012" {
		t.Fatalf("SyncInbound picked wrong admin credential: %+v", cfg2)
	}

	// SyncRoutedExitNode for alice must skip inb1 (unauthorized), select inb2 (authorized), and inject alice's UUID.
	aliceExit := &xraywizard.UserExitRecord{
		Username: "alice", Name: "AliceExit", ServerID: &srv.ID, ExitType: "server_landing",
		OutboundTag: "re-alice", SilentBind: false, Enabled: true,
	}
	if err := exitStore.CreateUserExit(ctx, aliceExit, ""); err != nil {
		t.Fatalf("create alice exit: %v", err)
	}
	if err := syncer.SyncRoutedExitNode(ctx, aliceExit.ID); err != nil {
		t.Fatalf("SyncRoutedExitNode alice: %v", err)
	}
	aliceNode, err := syncer.findNodeByRoutedExit(ctx, aliceExit.ID)
	if err != nil || aliceNode == nil {
		t.Fatalf("expected alice routed node: node=%+v err=%v", aliceNode, err)
	}
	if aliceNode.RoutedParentInboundID == nil || *aliceNode.RoutedParentInboundID != inb2.ID {
		t.Fatalf("expected alice routed node bound to inb2 (%d), got %+v", inb2.ID, aliceNode.RoutedParentInboundID)
	}
	var aCfg map[string]any
	_ = json.Unmarshal([]byte(aliceNode.ClashConfig), &aCfg)
	if aCfg["uuid"] != "bbbbbbbb-0000-4000-8000-000000000020" || int(aCfg["port"].(float64)) != 8443 {
		t.Fatalf("alice routed exit missing real credential/port: %+v", aCfg)
	}

	// SyncRoutedExitNode for bob (unauthorized) must return error AND create NO bogus node.
	bobExit := &xraywizard.UserExitRecord{
		Username: "bob", Name: "BobExit", ServerID: &srv.ID, ExitType: "server_landing",
		OutboundTag: "re-bob", SilentBind: false, Enabled: true,
	}
	if err := exitStore.CreateUserExit(ctx, bobExit, ""); err != nil {
		t.Fatalf("create bob exit: %v", err)
	}
	err = syncer.SyncRoutedExitNode(ctx, bobExit.ID)
	if !errors.Is(err, ErrRoutedExitNoAuthorizedInbound) {
		t.Fatalf("expected ErrRoutedExitNoAuthorizedInbound for bob, got %v", err)
	}
	bobNode, _ := syncer.findNodeByRoutedExit(ctx, bobExit.ID)
	if bobNode != nil {
		t.Fatalf("must NOT create bogus routed placeholder node for bob: %+v", bobNode)
	}

	// Revoking alice's authorization and re-syncing MUST remove the stale virtual node.
	_, _ = db.Exec(`UPDATE package_node_settings SET enabled = 0 WHERE package_id = 2 AND inbound_id = ?`, inb2.ID)
	err = syncer.SyncRoutedExitNode(ctx, aliceExit.ID)
	if !errors.Is(err, ErrRoutedExitNoAuthorizedInbound) {
		t.Fatalf("expected ErrRoutedExitNoAuthorizedInbound after revoke, got %v", err)
	}
	aliceAfter, _ := syncer.findNodeByRoutedExit(ctx, aliceExit.ID)
	if aliceAfter != nil {
		t.Fatalf("expected stale alice virtual node deleted after revoke, found %+v", aliceAfter)
	}
}
