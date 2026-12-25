package nodesync

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

// TestR304_WireGuardPoolExhaustedSkipsInsteadOfIndexZero verifies R3-04 across URIs, builders, and Syncer.
func TestR304_WireGuardPoolExhaustedSkipsInsteadOfIndexZero(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "r304.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()
	db := repo.DB()

	wgPriv, _, err := xraywizard.GenerateWireGuardKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	// /30 subnet has only 1 assignable peer IP: 10.77.0.2/32 (10.77.0.0 net, .1 server, .3 broadcast).
	settingsJSON := `{"secretKey":"` + wgPriv + `","address":["10.77.0.1/30"],"mtu":1420}`

	_, err = db.Exec(`
		ALTER TABLE packages ADD COLUMN bind_all_nodes INTEGER NOT NULL DEFAULT 0;
		INSERT INTO users (username, password_hash, role, created_at, updated_at) VALUES
			('admin', 'h', 'admin', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u1', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u2', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
		INSERT INTO servers (id, name, host, region, token_hash, token_prefix, hmac_secret_enc)
		VALUES (1, 'WG-30', 'wg30.example.com', 'US', 'h1', 'p1', 'e1');
		INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, transport, security, port, settings_json, stream_json, enabled)
		VALUES (9, 1, 'wg-9', 'WG-30', 'wireguard', 'raw', 'none', 51820, ?, '{}', 1);
		INSERT INTO packages (id, name, enabled, bind_all_nodes) VALUES (1, 'WG-Pkg', 1, 1);
		INSERT INTO user_packages (id, username, package_id, credential_email, credential_uuid, credential_secret, status, expires_at) VALUES
			(1, 'u1', 1, 'p1-u1', 'uuid-1', 'wg-secret-1', 'active', '2099-01-01 00:00:00'),
			(2, 'u2', 1, 'p2-u2', 'uuid-2', 'wg-secret-2', 'active', '2099-01-01 00:00:00');
	`, settingsJSON)
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}

	// Pre-allocate u1 so the /30 pool is completely exhausted.
	alloc1, err := xraywizard.AllocateOrGetWireGuardPeerDB(ctx, db, 9, []string{"10.77.0.1/30"}, "p1-u1", 1, "wg-secret-1")
	if err != nil {
		t.Fatalf("pre-allocate u1: %v", err)
	}

	// 1. ListUserInboundURIs returns u1 with its real allocation and skips u2 (never emits colliding index-0 IP).
	items, err := ListUserInboundURIs(ctx, db, URIFilter{InboundID: 9}, nil)
	if err != nil {
		t.Fatalf("ListUserInboundURIs: %v", err)
	}
	if len(items) != 1 || items[0].CredentialEmail != "p1-u1" {
		t.Fatalf("R3-04: expected only p1-u1 URI when /30 exhausted (skipping p2-u2), got %+v", items)
	}
	wantIP := strings.TrimSuffix(alloc1.AllowedIPs[0], "/32")
	if !strings.Contains(items[0].URI, "address="+wantIP+"%2F32") {
		t.Fatalf("expected u1 allocated IP %s in URI, got %s", wantIP, items[0].URI)
	}

	// 2. All builders must refuse index-0 fallback when RequireAllocatedPeer=true and no persisted peer exists.
	unallocSpec := InboundProxySpec{
		InboundID:    9,
		ServerID:     1,
		Tag:          "wg-9",
		Name:         "WG-30",
		Host:         "wg30.example.com",
		Port:         51820,
		Protocol:     "wireguard",
		SettingsJSON: settingsJSON,
		Credential: UserCredential{
			Email:                "p2-u2",
			Password:             "wg-secret-2",
			RequireAllocatedPeer: true,
		},
	}
	if _, err := BuildClashProxy(unallocSpec); !errors.Is(err, ErrWireGuardAllocationFailed) {
		t.Fatalf("BuildClashProxy must return ErrWireGuardAllocationFailed, got %v", err)
	}
	if _, err := BuildSingBoxOutbound(unallocSpec); !errors.Is(err, ErrWireGuardAllocationFailed) {
		t.Fatalf("BuildSingBoxOutbound must return ErrWireGuardAllocationFailed, got %v", err)
	}
	if _, err := BuildWireGuardConfig(unallocSpec); !errors.Is(err, ErrWireGuardAllocationFailed) {
		t.Fatalf("BuildWireGuardConfig must return ErrWireGuardAllocationFailed, got %v", err)
	}
	if _, err := BuildShareURIWithError(unallocSpec); !errors.Is(err, ErrWireGuardAllocationFailed) {
		t.Fatalf("BuildShareURIWithError must return ErrWireGuardAllocationFailed, got %v", err)
	}

	// 3. Unmanaged preview (RequireAllocatedPeer=false) still works for wizard drafts.
	previewSpec := unallocSpec
	previewSpec.Credential.RequireAllocatedPeer = false
	if _, err := BuildClashProxy(previewSpec); err != nil {
		t.Fatalf("unmanaged draft preview should remain supported, got %v", err)
	}

	// 4. Syncer.SyncRoutedExitNode for u2 fails with ErrWireGuardAllocationFailed and leaves no bogus node.
	enc, _ := agenthub.NewAESGCMEncryptor([]byte("r304-test-key-12345"))
	srvID := int64(1)
	exitStore := xraywizard.NewSQLUserExitStore(db, enc)
	syncer := NewSyncer(repo, xraywizard.NewSQLInboundStore(db), agenthub.NewSQLServerStore(db), exitStore)
	u2Exit := &xraywizard.UserExitRecord{
		Username: "u2", Name: "U2Exit", ServerID: &srvID, ExitType: "server_landing",
		OutboundTag: "re-u2", SilentBind: false, Enabled: true,
	}
	if err := exitStore.CreateUserExit(ctx, u2Exit, ""); err != nil {
		t.Fatal(err)
	}
	if err := syncer.SyncRoutedExitNode(ctx, u2Exit.ID); !errors.Is(err, ErrWireGuardAllocationFailed) {
		t.Fatalf("SyncRoutedExitNode must return ErrWireGuardAllocationFailed on exhausted pool, got %v", err)
	}
	if node, _ := syncer.findNodeByRoutedExit(ctx, u2Exit.ID); node != nil {
		t.Fatalf("must not leave routed exit node on WG allocation failure: %+v", node)
	}

	// 5. Syncer.SyncInbound fails explicitly when admin holds an unallocated package on exhausted /30.
	if _, err := db.Exec(`INSERT INTO user_packages (id, username, package_id, credential_email, credential_uuid, credential_secret, status, expires_at) VALUES (3, 'admin', 1, 'p3-admin', 'uuid-3', 'wg-secret-3', 'active', '2099-01-01 00:00:00')`); err != nil {
		t.Fatal(err)
	}
	if err := syncer.SyncInbound(ctx, 9); !errors.Is(err, ErrWireGuardAllocationFailed) {
		t.Fatalf("SyncInbound must return ErrWireGuardAllocationFailed on exhausted pool, got %v", err)
	}
}

// TestR11_URIsAndSyncerAuthorizationParity verifies R-11 (no NOT EXISTS leak + full parity with syncer.go).
func TestR11_URIsAndSyncerAuthorizationParity(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "r11_parity.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()
	db := repo.DB()

	_, err = db.Exec(`
		ALTER TABLE packages ADD COLUMN bind_all_nodes INTEGER NOT NULL DEFAULT 0;
		INSERT INTO users (username, password_hash, role, created_at, updated_at) VALUES
			('admin', 'h', 'admin', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u-empty', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u-disabled-pkg', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u-expired', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u-overquota', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u-degraded', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u-bindall', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
		INSERT INTO servers (id, name, host, region, token_hash, token_prefix, hmac_secret_enc)
		VALUES (1, 'Node1', 'n1.example.com', 'JP', 'h1', 'p1', 'e1');
		INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, transport, security, port, settings_json, stream_json, enabled) VALUES
			(1, 1, 'inb-1', 'Inb-1', 'vless', 'raw', 'tls', 443, '{"clients":[{"id":"00000000-0000-4000-8000-000000000001"}]}', '{"network":"raw","security":"tls"}', 1),
			(2, 1, 'inb-2', 'Inb-2', 'vless', 'raw', 'tls', 8443, '{"clients":[{"id":"00000000-0000-4000-8000-000000000002"}]}', '{"network":"raw","security":"tls"}', 1),
			(3, 1, 'inb-3', 'Inb-3-Off', 'vless', 'raw', 'tls', 9443, '{"clients":[{"id":"00000000-0000-4000-8000-000000000003"}]}', '{"network":"raw","security":"tls"}', 0);
		INSERT INTO packages (id, name, enabled, bind_all_nodes, traffic_limit_bytes) VALUES
			(1, 'EmptyUnbound', 1, 0, 10000),
			(2, 'DisabledPkg', 0, 1, 10000),
			(3, 'ScopedInb1', 1, 0, 10000),
			(4, 'BindAllMinus2', 1, 1, 10000);
		INSERT INTO package_node_settings (package_id, inbound_id, enabled) VALUES
			(3, 1, 1),
			(4, 2, 0);
		INSERT INTO user_packages (id, username, package_id, credential_email, credential_uuid, credential_secret, status, expires_at, traffic_limit_bytes, traffic_billed) VALUES
			(10, 'u-empty',        1, 'p10', '10000000-0000-4000-8000-000000000010', 's', 'active',   '2099-01-01 00:00:00', 0,    0),
			(11, 'u-disabled-pkg', 2, 'p11', '10000000-0000-4000-8000-000000000011', 's', 'active',   '2099-01-01 00:00:00', 0,    0),
			(12, 'u-expired',      3, 'p12', '10000000-0000-4000-8000-000000000012', 's', 'active',   '2020-01-01 00:00:00', 0,    0),
			(13, 'u-overquota',    3, 'p13', '10000000-0000-4000-8000-000000000013', 's', 'active',   '2099-01-01 00:00:00', 1000, 1000),
			(14, 'u-degraded',     3, 'p14', '10000000-0000-4000-8000-000000000014', 's', 'degraded', '2099-01-01 00:00:00', 0,    500),
			(15, 'u-bindall',      4, 'p15', '10000000-0000-4000-8000-000000000015', 's', 'active',   '2099-01-01 00:00:00', 0,    0);
	`)
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}

	enc, _ := agenthub.NewAESGCMEncryptor([]byte("r11-parity-test-key"))
	syncer := NewSyncer(repo, xraywizard.NewSQLInboundStore(db), agenthub.NewSQLServerStore(db), xraywizard.NewSQLUserExitStore(db, enc))

	items, err := ListUserInboundURIs(ctx, db, URIFilter{}, nil)
	if err != nil {
		t.Fatalf("ListUserInboundURIs: %v", err)
	}
	uriSet := map[string]bool{}
	for _, it := range items {
		key := it.Username + ":" + it.InboundTag
		uriSet[key] = true
	}

	want := map[string]bool{
		"u-degraded:inb-1": true,
		"u-bindall:inb-1":  true,
	}
	if len(uriSet) != len(want) {
		t.Fatalf("R-11: ListUserInboundURIs mismatch: got %v want %v", uriSet, want)
	}
	for k := range want {
		if !uriSet[k] {
			t.Fatalf("R-11: missing expected URI %s in %v", k, uriSet)
		}
	}

	// Verify syncer.lookupCredentialForInbound matches ListUserInboundURIs for every (user, inbound) pair!
	users := []string{"u-empty", "u-disabled-pkg", "u-expired", "u-overquota", "u-degraded", "u-bindall"}
	inbounds := []struct {
		id  int64
		tag string
	}{{1, "inb-1"}, {2, "inb-2"}, {3, "inb-3"}}
	for _, u := range users {
		for _, inb := range inbounds {
			_, _, ok := syncer.lookupCredentialForInbound(ctx, u, inb.id, nil)
			key := u + ":" + inb.tag
			if ok != want[key] {
				t.Fatalf("R-11: syncer.lookupCredentialForInbound(%s, %s) = %v, want %v", u, inb.tag, ok, want[key])
			}
		}
	}
}

// TestREQ_CA3_01_ReconcileAllContinuesOnWireGuardPoolExhaustedAndCleansStaleAdminNode verifies REQ-CA3-01:
// when an admin holds an unallocated package on a full /30 WireGuard inbound, SyncInbound removes only
// the stale admin managed node (without cascading into other users' routed exits) and ReconcileAll
// continues reconciling subsequent inbounds, orphan nodes, and routed user_exits while returning the error.
func TestREQ_CA3_01_ReconcileAllContinuesOnWireGuardPoolExhaustedAndCleansStaleAdminNode(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "req_ca3_01.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()
	db := repo.DB()

	wgPriv, _, err := xraywizard.GenerateWireGuardKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	wgSettings := `{"secretKey":"` + wgPriv + `","address":["10.77.0.1/30"],"mtu":1420}`

	_, err = db.Exec(`
		ALTER TABLE packages ADD COLUMN bind_all_nodes INTEGER NOT NULL DEFAULT 0;
		INSERT INTO users (username, password_hash, role, created_at, updated_at) VALUES
			('admin', 'h', 'admin', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('alice', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
		INSERT INTO servers (id, name, host, region, token_hash, token_prefix, hmac_secret_enc)
		VALUES (1, 'WG-Server', 'wg.example.com', 'US', 'h1', 'p1', 'e1');
		INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, transport, security, port, settings_json, stream_json, enabled)
		VALUES (1, 1, 'wg-1', 'WG-30', 'wireguard', 'raw', 'none', 51820, ?, '{}', 1);
	`, wgSettings)
	if err != nil {
		t.Fatalf("seed initial wg inbound: %v", err)
	}

	enc, _ := agenthub.NewAESGCMEncryptor([]byte("req-ca3-01-test-key"))
	exitStore := xraywizard.NewSQLUserExitStore(db, enc)
	syncer := NewSyncer(repo, xraywizard.NewSQLInboundStore(db), agenthub.NewSQLServerStore(db), exitStore)

	// Step 1: Before any packages are bound, SyncInbound creates a stale admin node (no client privkey / server IP).
	if err := syncer.SyncInbound(ctx, 1); err != nil {
		t.Fatalf("initial SyncInbound(1) failed: %v", err)
	}
	staleAdminNode, err := syncer.findNodeByManagedInbound(ctx, 1)
	if err != nil || staleAdminNode == nil {
		t.Fatalf("expected initial stale admin node for inbound 1, got node=%+v err=%v", staleAdminNode, err)
	}

	// Step 2: Bind alice and admin to bind_all_nodes=1 package; alice takes the sole /30 IP (10.77.0.2).
	_, err = db.Exec(`
		INSERT INTO packages (id, name, enabled, bind_all_nodes) VALUES (1, 'All-Pkg', 1, 1);
		INSERT INTO user_packages (id, username, package_id, credential_email, credential_uuid, credential_secret, status, expires_at) VALUES
			(1, 'alice', 1, 'p1-alice', 'uuid-alice', 'wg-secret-alice', 'active', '2099-01-01 00:00:00'),
			(2, 'admin', 1, 'p2-admin', 'uuid-admin', 'wg-secret-admin', 'active', '2099-01-01 00:00:00');
		INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, transport, security, port, settings_json, stream_json, enabled)
		VALUES (2, 1, 'vless-2', 'VLESS-OK', 'vless', 'raw', 'tls', 443, '{"clients":[{"id":"00000000-0000-4000-8000-000000000002"}]}', '{"network":"raw","security":"tls"}', 1);
	`)
	if err != nil {
		t.Fatalf("seed packages and vless inbound: %v", err)
	}
	if _, err := xraywizard.AllocateOrGetWireGuardPeerDB(ctx, db, 1, []string{"10.77.0.1/30"}, "p1-alice", 1, "wg-secret-alice"); err != nil {
		t.Fatalf("pre-allocate alice: %v", err)
	}

	// Step 3: Insert an orphaned managed node (managed_inbound_id = 999) and a non-silent user_exit for alice.
	orphanInbID := int64(999)
	orphanNode, err := repo.CreateNode(ctx, storage.Node{
		Username:         "admin",
		RawURL:           "vless://orphan",
		NodeName:         "Orphan-999",
		Protocol:         "vless",
		ParsedConfig:     "{}",
		ClashConfig:      "{}",
		Enabled:          true,
		Tag:              "WG-Server",
		Tags:             []string{"WG-Server"},
		ManagedInboundID: &orphanInbID,
	})
	if err != nil {
		t.Fatalf("create orphan node: %v", err)
	}
	srvID := int64(1)
	aliceExit := &xraywizard.UserExitRecord{
		Username: "alice", Name: "AliceExit", ServerID: &srvID, ExitType: "server_landing",
		OutboundTag: "re-alice", SilentBind: false, Enabled: true,
	}
	if err := exitStore.CreateUserExit(ctx, aliceExit, ""); err != nil {
		t.Fatalf("create alice user exit: %v", err)
	}

	// Step 4: ReconcileAll returns ErrWireGuardAllocationFailed AND still finishes all other reconciliation steps.
	err = syncer.ReconcileAll(ctx)
	if !errors.Is(err, ErrWireGuardAllocationFailed) {
		t.Fatalf("expected ErrWireGuardAllocationFailed from ReconcileAll, got %v", err)
	}

	if node, nerr := syncer.findNodeByManagedInbound(ctx, 1); nerr != nil || node != nil {
		t.Fatalf("REQ-CA3-01: expected stale admin WG node to be deleted, got node=%+v err=%v", node, nerr)
	}
	if node, nerr := syncer.findNodeByManagedInbound(ctx, 2); nerr != nil || node == nil {
		t.Fatalf("REQ-CA3-01: expected normal VLESS inbound 2 node to be synced, got node=%+v err=%v", node, nerr)
	}
	if _, oerr := repo.GetNode(ctx, orphanNode.ID, "admin"); !errors.Is(oerr, storage.ErrNodeNotFound) {
		t.Fatalf("REQ-CA3-01: expected orphan managed_inbound_id=999 node to be deleted, got err=%v", oerr)
	}
	aliceExitNode, aerr := syncer.findNodeByRoutedExit(ctx, aliceExit.ID)
	if aerr != nil || aliceExitNode == nil {
		t.Fatalf("REQ-CA3-01: expected alice non-silent user_exit node to be created and retained, got node=%+v err=%v", aliceExitNode, aerr)
	}

	// Step 5: Re-running SyncInbound(1) must not delete alice's routed exit attached to inbound 1.
	if err := syncer.SyncInbound(ctx, 1); !errors.Is(err, ErrWireGuardAllocationFailed) {
		t.Fatalf("expected ErrWireGuardAllocationFailed from SyncInbound(1), got %v", err)
	}
	if node, nerr := syncer.findNodeByRoutedExit(ctx, aliceExit.ID); nerr != nil || node == nil {
		t.Fatalf("REQ-CA3-01: SyncInbound(1) must not cascade-delete alice routed exit node, got node=%+v err=%v", node, nerr)
	}
}
