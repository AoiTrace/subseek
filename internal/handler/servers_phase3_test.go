package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/nodesync"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	"github.com/gorilla/websocket"
)

func setupPhase3B1Mux(t *testing.T) (*http.ServeMux, *httptest.Server, *storage.TrafficRepository, *agenthub.Hub, *agenthub.SQLServerStore, *agenthub.AESGCMEncryptor, string, string, *[]int64) {
	t.Helper()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "b1.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	db := repo.DB()
	_, err = db.Exec(`
		INSERT INTO users (username, password_hash, role, created_at, updated_at) VALUES
		('admin', 'h', 'admin', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
		('alice', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
		INSERT INTO packages (id, name, allow_routed_exit, max_routed_exits) VALUES (1, 'Pro', 1, 2);
		INSERT INTO user_packages (id, username, package_id, credential_email, credential_uuid, credential_secret, status)
		VALUES (100, 'alice', 1, 'p100-alice', 'cccccccc-cccc-4ccc-8ccc-cccccccccccc', 'alice-secret', 'active');
	`)
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}

	tokens := auth.NewTokenStore(time.Hour)
	adminTok, _, _ := tokens.Issue("admin")
	aliceTok, _, _ := tokens.Issue("alice")
	userRepo := &fakeUserRepo{users: map[string]auth.User{
		"admin": {Username: "admin", Role: "admin", IsActive: true},
		"alice": {Username: "alice", Role: "user", IsActive: true},
	}}

	enc, _ := agenthub.NewAESGCMEncryptor([]byte("phase3-b1-test-master-key"))
	srvStore := agenthub.NewSQLServerStore(db)
	hub, _ := agenthub.NewHub(agenthub.HubOptions{Store: srvStore, Encryptor: enc})
	t.Cleanup(hub.Close)

	inbStore := xraywizard.NewSQLInboundStore(db)
	exitStore := xraywizard.NewSQLUserExitStore(db, enc)
	syncer := nodesync.NewSyncer(repo, inbStore, srvStore, exitStore)

	var configChangedIDs []int64
	onChanged := func(_ context.Context, serverID int64) {
		configChangedIDs = append(configChangedIDs, serverID)
	}

	mux := http.NewServeMux()
	srvHandler := NewServerHandler(hub, srvStore, enc, "https://master.example.com", agenthub.SSRFOptions{SkipDNSLookup: true}).
		WithNodeSyncer(syncer).
		WithInboundStore(inbStore).
		WithConfigChanged(onChanged)
	srvHandler.RegisterRoutes(mux, tokens, userRepo)
	srvHandler.RegisterInboundScanClaimRoutes(mux, tokens, userRepo)

	NewXrayInboundHandler(inbStore, exitStore, hub, onChanged).
		WithNodeSyncer(syncer).
		RegisterRoutes(mux, tokens, userRepo)

	NewUserExitHandler(exitStore, NewSQLUserExitQuotaChecker(db), NewSQLKnownUsersLister(db), agenthub.SSRFOptions{SkipDNSLookup: true}).
		WithNodeSyncer(syncer).
		WithConfigChanged(onChanged).
		RegisterRoutes(mux, tokens, userRepo)

	nodesH := NewConfigurableNodesHandler(repo, t.TempDir()).
		WithInboundStore(inbStore).
		WithNodeSyncer(syncer).
		WithConfigChanged(onChanged).
		WithEntryResolver(func(_ context.Context, _ int64, _ string, _ int) (string, int, bool) {
			return "relay.example.com", 10443, true
		})
	mux.Handle("/api/admin/nodes", auth.RequireAdmin(tokens, userRepo, nodesH))
	mux.Handle("/api/admin/nodes/", auth.RequireAdmin(tokens, userRepo, nodesH))

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return mux, ts, repo, hub, srvStore, enc, adminTok, aliceTok, &configChangedIDs
}

func dialTestAgent(t *testing.T, tsURL, token, secret string) *websocket.Conn {
	t.Helper()
	tsStr := fmt.Sprintf("%d", time.Now().Unix())
	nonce := "1234567890abcdef1234567890abcdef"
	sig := agenthub.SignRequest(secret, tsStr, nonce, http.MethodGet, "/api/agent/ws", nil)
	hdr := http.Header{}
	hdr.Set(agenthub.HeaderAgentToken, token)
	hdr.Set(agenthub.HeaderTimestamp, tsStr)
	hdr.Set(agenthub.HeaderNonce, nonce)
	hdr.Set(agenthub.HeaderSignature, sig)
	wsURL := "ws" + strings.TrimPrefix(tsURL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial ws agent: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestPhase3ServerFieldsScanClaimLogsAndBatch(t *testing.T) {
	mux, ts, repo, hub, _, _, adminTok, _, changed := setupPhase3B1Mux(t)

	// Create server with all 9 Phase 3 fields.
	cr := doServerJSONReq(mux, "POST", "/api/servers", adminTok, map[string]any{
		"name":                     "HK-Edge",
		"host":                     "198.51.100.10",
		"region":                   "HK",
		"ddns_enabled":             true,
		"ipv6_enabled":             true,
		"self_steal_enabled":       true,
		"hide_ip":                  true,
		"expires_at":               "2027-06-30",
		"renewal_price":            128.5,
		"renewal_currency":         "USD",
		"renewal_cycle":            "yearly",
		"traffic_calibrated_bytes": 5368709120,
	})
	if cr.Code != http.StatusCreated {
		t.Fatalf("create server failed: %d %s", cr.Code, cr.Body.String())
	}
	var created struct {
		Server     agenthub.ServerRecord `json:"server"`
		AgentToken string                `json:"agent_token"`
		HMACSecret string                `json:"hmac_secret"`
	}
	_ = json.Unmarshal(cr.Body.Bytes(), &created)
	srv := created.Server
	if !srv.DDNSEnabled || !srv.IPv6Enabled || !srv.SelfStealEnabled || !srv.HideIP || srv.RenewalPrice != 128.5 || srv.RenewalCurrency != "USD" || srv.RenewalCycle != "yearly" || srv.TrafficCalibratedBytes != 5368709120 || srv.ExpiresAt == nil {
		t.Fatalf("phase 3 create fields mismatch: %+v", srv)
	}

	// Partial update clears expires_at when null, preserves omitted fields.
	upd := doServerJSONReq(mux, "PUT", fmt.Sprintf("/api/servers/%d", srv.ID), adminTok, map[string]any{
		"name":       "HK-Edge",
		"host":       "198.51.100.10",
		"region":     "HK",
		"expires_at": nil,
	})
	if upd.Code != http.StatusOK {
		t.Fatalf("update server failed: %d %s", upd.Code, upd.Body.String())
	}
	var updated agenthub.ServerRecord
	_ = json.Unmarshal(upd.Body.Bytes(), &updated)
	if updated.ExpiresAt != nil || !updated.DDNSEnabled || updated.RenewalPrice != 128.5 {
		t.Fatalf("partial update behavior mismatch: %+v", updated)
	}

	// Connect mock WS agent for scan & logs.
	conn := dialTestAgent(t, ts.URL, created.AgentToken, created.HMACSecret)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !hub.IsServerConnected(srv.ID) {
		time.Sleep(10 * time.Millisecond)
	}

	// Seed one existing inbound on port 443 to test already_managed & port_conflict detection.
	inbRec := doServerJSONReq(mux, "POST", "/api/xray/inbounds", adminTok, map[string]any{
		"server_id": srv.ID,
		"build": map[string]any{
			"tag": "vless-main", "protocol": "vless", "transport": "raw", "security": "reality", "port": 443,
		},
	})
	if inbRec.Code != http.StatusCreated {
		t.Fatalf("create inbound failed: %d %s", inbRec.Code, inbRec.Body.String())
	}

	// Scan remote inbounds via WS mock.
	scanCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		scanCh <- doServerJSONReq(mux, "POST", fmt.Sprintf("/api/servers/%d/inbounds/scan", srv.ID), adminTok, map[string]any{"include_users": true})
	}()
	var scanEnv agenthub.Envelope
	if err := conn.ReadJSON(&scanEnv); err != nil {
		t.Fatalf("agent read scan: %v", err)
	}
	scanPayload, _ := json.Marshal(agenthub.ScanResultPayload{
		Inbounds: []agenthub.ScannedInbound{
			{Tag: "vless-main", Protocol: "vless", Port: 443},
			{Tag: "trojan-conflict", Protocol: "trojan", Port: 443},
			{Tag: "ss-legacy", Protocol: "shadowsocks", Port: 8388},
		},
	})
	_ = conn.WriteJSON(agenthub.Envelope{ID: "sr1", Type: agenthub.MsgXrayInboundsScanResp, ReplyTo: scanEnv.ID, Payload: scanPayload})
	scanResp := <-scanCh
	if scanResp.Code != http.StatusOK {
		t.Fatalf("scan endpoint failed: %d %s", scanResp.Code, scanResp.Body.String())
	}
	var scanOut struct {
		Inbounds []scannedInboundDTO `json:"inbounds"`
	}
	_ = json.Unmarshal(scanResp.Body.Bytes(), &scanOut)
	if len(scanOut.Inbounds) != 3 || !scanOut.Inbounds[0].AlreadyManaged || !scanOut.Inbounds[1].PortConflict || scanOut.Inbounds[2].AlreadyManaged || scanOut.Inbounds[2].PortConflict {
		t.Fatalf("unexpected scan conflict annotations: %+v", scanOut.Inbounds)
	}

	// Claim ss-legacy -> creates is_claimed=1 inbound AND syncs into nodes.
	claimResp := doServerJSONReq(mux, "POST", fmt.Sprintf("/api/servers/%d/inbounds/claim", srv.ID), adminTok, map[string]any{
		"inbounds": []map[string]any{
			{"tag": "ss-legacy", "protocol": "shadowsocks", "port": 8388, "settings_json": `{"method":"aes-128-gcm","clients":[{"password":"pw1"}]}`},
			{"tag": "vless-main", "protocol": "vless", "port": 443},
		},
	})
	if claimResp.Code != http.StatusOK {
		t.Fatalf("claim failed: %d %s", claimResp.Code, claimResp.Body.String())
	}
	var claimOut struct {
		Claimed []xraywizard.InboundRecord `json:"claimed"`
		Skipped []map[string]string        `json:"skipped"`
	}
	_ = json.Unmarshal(claimResp.Body.Bytes(), &claimOut)
	if len(claimOut.Claimed) != 1 || !claimOut.Claimed[0].IsClaimed || len(claimOut.Skipped) != 1 {
		t.Fatalf("unexpected claim output: %+v", claimOut)
	}
	nodes, _ := repo.ListNodes(context.Background(), "admin")
	if len(nodes) != 2 {
		t.Fatalf("expected 2 synced nodes (created + claimed), got %d", len(nodes))
	}

	// GET /api/servers/{id}/logs round-trip.
	logCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		logCh <- doServerJSONReq(mux, "GET", fmt.Sprintf("/api/servers/%d/logs?lines=100&level=INFO&q=boot", srv.ID), adminTok, nil)
	}()
	var logEnv agenthub.Envelope
	if err := conn.ReadJSON(&logEnv); err != nil {
		t.Fatalf("agent read logs req: %v", err)
	}
	logPayload, _ := json.Marshal(agenthub.AgentLogsResponse{
		OK:       true,
		Lines:    []agenthub.AgentLogEntry{{Time: "2026-12-24T15:00:00Z", Level: "INFO", Source: "agent", Msg: "boot complete"}},
		RawLines: []string{"INFO boot complete"},
	})
	_ = conn.WriteJSON(agenthub.Envelope{ID: "lr1", Type: agenthub.MsgAgentLogsResp, ReplyTo: logEnv.ID, Payload: logPayload})
	logResp := <-logCh
	if logResp.Code != http.StatusOK || !strings.Contains(logResp.Body.String(), "boot complete") {
		t.Fatalf("logs endpoint failed: %d %s", logResp.Code, logResp.Body.String())
	}

	// Batch upgrade, geodata, add-flags.
	upBatch := doServerJSONReq(mux, "POST", "/api/servers/batch/upgrade", adminTok, map[string]any{})
	if upBatch.Code != http.StatusAccepted || !strings.Contains(upBatch.Body.String(), `"triggered":1`) {
		t.Fatalf("batch upgrade failed: %d %s", upBatch.Code, upBatch.Body.String())
	}
	geoBatch := doServerJSONReq(mux, "POST", "/api/servers/batch/geodata", adminTok, map[string]any{})
	if geoBatch.Code != http.StatusAccepted || !strings.Contains(geoBatch.Body.String(), `"triggered":1`) {
		t.Fatalf("batch geodata failed: %d %s", geoBatch.Code, geoBatch.Body.String())
	}
	flagBatch := doServerJSONReq(mux, "POST", "/api/servers/batch/add-flags", adminTok, map[string]any{})
	if flagBatch.Code != http.StatusOK || !strings.Contains(flagBatch.Body.String(), `"updated_servers":1`) {
		t.Fatalf("batch add-flags failed: %d %s", flagBatch.Code, flagBatch.Body.String())
	}

	// Deleting server cascades managed nodes.
	delResp := doServerJSONReq(mux, "DELETE", fmt.Sprintf("/api/servers/%d", srv.ID), adminTok, nil)
	if delResp.Code != http.StatusOK {
		t.Fatalf("delete server failed: %d %s", delResp.Code, delResp.Body.String())
	}
	nodesAfter, _ := repo.ListNodes(context.Background(), "admin")
	if len(nodesAfter) != 0 {
		t.Fatalf("expected all managed nodes removed after server delete, got %d", len(nodesAfter))
	}
	if len(*changed) == 0 {
		t.Fatalf("expected onConfigChanged invoked")
	}
}

func TestPhase3BidirectionalNodesSyncUserExitsAndURIs(t *testing.T) {
	mux, _, repo, _, _, _, adminTok, aliceTok, changed := setupPhase3B1Mux(t)

	// Create server & inbound -> auto-synced into /api/admin/nodes.
	crSrv := doServerJSONReq(mux, "POST", "/api/servers", adminTok, map[string]any{
		"name": "SG-Node", "host": "sg.example.com", "region": "SG",
	})
	var srvOut struct {
		Server agenthub.ServerRecord `json:"server"`
	}
	_ = json.Unmarshal(crSrv.Body.Bytes(), &srvOut)
	srvID := srvOut.Server.ID

	crInb := doServerJSONReq(mux, "POST", "/api/xray/inbounds", adminTok, map[string]any{
		"server_id": srvID,
		"build": map[string]any{
			"tag": "sg-vless", "protocol": "vless", "transport": "raw", "security": "reality", "port": 443,
		},
	})
	var inbOut struct {
		Inbound xraywizard.InboundRecord `json:"inbound"`
	}
	_ = json.Unmarshal(crInb.Body.Bytes(), &inbOut)
	inbID := inbOut.Inbound.ID

	// GET /api/admin/nodes exposes managed_server_id and managed_inbound_id.
	listResp := doServerJSONReq(mux, "GET", "/api/admin/nodes", adminTok, nil)
	if listResp.Code != http.StatusOK {
		t.Fatalf("list nodes failed: %d", listResp.Code)
	}
	var listOut struct {
		Nodes []nodeDTO `json:"nodes"`
	}
	_ = json.Unmarshal(listResp.Body.Bytes(), &listOut)
	if len(listOut.Nodes) != 1 || listOut.Nodes[0].ManagedInboundID == nil || *listOut.Nodes[0].ManagedInboundID != inbID || listOut.Nodes[0].ManagedServerID == nil || *listOut.Nodes[0].ManagedServerID != srvID {
		t.Fatalf("expected managed node DTO fields, got %+v", listOut.Nodes)
	}
	nodeID := listOut.Nodes[0].ID

	// Before binding package 1 to the inbound, R-11 requires /api/admin/nodes/uris to return empty.
	unauthURIResp := doServerJSONReq(mux, "GET", fmt.Sprintf("/api/admin/nodes/uris?username=alice&server_id=%d&inbound_id=%d", srvID, inbID), adminTok, nil)
	if unauthURIResp.Code != http.StatusOK {
		t.Fatalf("list unbound uris failed: %d %s", unauthURIResp.Code, unauthURIResp.Body.String())
	}
	var unauthURIOut struct {
		Items []nodesync.UserInboundURIItem `json:"items"`
	}
	_ = json.Unmarshal(unauthURIResp.Body.Bytes(), &unauthURIOut)
	if len(unauthURIOut.Items) != 0 {
		t.Fatalf("expected 0 URIs before binding package_node_settings (R-11), got %+v", unauthURIOut.Items)
	}

	// Bind alice's package 1 to the created inbound so URI matrix and routed exit resolve an authorized parent inbound and real credential.
	if _, err := repo.DB().Exec(`INSERT INTO package_node_settings (package_id, inbound_id, enabled) VALUES (1, ?, 1)`, inbID); err != nil {
		t.Fatalf("bind package_node_settings: %v", err)
	}

	// GET /api/admin/nodes/uris returns per-user credential URI rewritten by EntryResolver.
	uriResp := doServerJSONReq(mux, "GET", fmt.Sprintf("/api/admin/nodes/uris?username=alice&server_id=%d&inbound_id=%d", srvID, inbID), adminTok, nil)
	if uriResp.Code != http.StatusOK {
		t.Fatalf("list uris failed: %d %s", uriResp.Code, uriResp.Body.String())
	}
	var uriOut struct {
		Items []nodesync.UserInboundURIItem `json:"items"`
	}
	_ = json.Unmarshal(uriResp.Body.Bytes(), &uriOut)
	if len(uriOut.Items) != 1 || !uriOut.Items[0].EntryRewritten || !strings.Contains(uriOut.Items[0].URI, "cccccccc-cccc-4ccc-8ccc-cccccccccccc@relay.example.com:10443") {
		t.Fatalf("unexpected URI matrix output: %+v", uriOut.Items)
	}

	// Non-silent routed exit creates virtual node in /api/admin/nodes and fires onConfigChanged.
	beforeChanged := len(*changed)
	exResp := doServerJSONReq(mux, "POST", "/api/user/routed-exits", aliceTok, map[string]any{
		"server_id": srvID, "exit_type": "server_landing", "name": "alice-exit",
	})
	if exResp.Code != http.StatusCreated {
		t.Fatalf("create user routed exit failed: %d %s", exResp.Code, exResp.Body.String())
	}
	if len(*changed) <= beforeChanged {
		t.Fatalf("expected onConfigChanged fired on user exit create")
	}
	var exRec xraywizard.UserExitRecord
	_ = json.Unmarshal(exResp.Body.Bytes(), &exRec)
	nodes, _ := repo.ListNodes(context.Background(), "admin")
	if len(nodes) != 2 {
		t.Fatalf("expected managed node + routed exit child node, got %d", len(nodes))
	}

	// Reverse toggle enabled=false on managed node disables underlying inbound.
	tResp := doServerJSONReq(mux, "PUT", fmt.Sprintf("/api/admin/nodes/%d", nodeID), adminTok, map[string]any{"enabled": false})
	if tResp.Code != http.StatusOK {
		t.Fatalf("toggle node failed: %d %s", tResp.Code, tResp.Body.String())
	}
	getInb := doServerJSONReq(mux, "GET", fmt.Sprintf("/api/xray/inbounds/%d", inbID), adminTok, nil)
	var afterToggle xraywizard.InboundRecord
	_ = json.Unmarshal(getInb.Body.Bytes(), &afterToggle)
	if afterToggle.Enabled {
		t.Fatalf("expected underlying inbound disabled via reverse sync")
	}

	// Reverse delete managed node deletes underlying inbound AND routed exit child node.
	dResp := doServerJSONReq(mux, "DELETE", fmt.Sprintf("/api/admin/nodes/%d", nodeID), adminTok, nil)
	if dResp.Code != http.StatusOK {
		t.Fatalf("delete managed node failed: %d %s", dResp.Code, dResp.Body.String())
	}
	if r := doServerJSONReq(mux, "GET", fmt.Sprintf("/api/xray/inbounds/%d", inbID), adminTok, nil); r.Code != http.StatusNotFound {
		t.Fatalf("expected underlying inbound deleted, got %d", r.Code)
	}
	nodesAfterDel, _ := repo.ListNodes(context.Background(), "admin")
	if len(nodesAfterDel) != 0 {
		t.Fatalf("expected child routed exit node cascaded on reverse delete, got %d", len(nodesAfterDel))
	}
	_ = exRec
}
