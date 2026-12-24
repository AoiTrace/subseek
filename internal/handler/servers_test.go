package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/acme"
	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	_ "modernc.org/sqlite"
)

type fakeUserRepo struct {
	users map[string]auth.User
}

func (f *fakeUserRepo) GetUser(_ context.Context, username string) (auth.User, error) {
	u, ok := f.users[username]
	if !ok {
		return auth.User{}, sql.ErrNoRows
	}
	return u, nil
}

const fullTestSchema = `
CREATE TABLE users (username TEXT PRIMARY KEY, password_hash TEXT NOT NULL DEFAULT '', role TEXT NOT NULL DEFAULT 'user', is_active INTEGER NOT NULL DEFAULT 1);
CREATE TABLE user_tokens (token TEXT PRIMARY KEY, username TEXT NOT NULL);
CREATE TABLE server_groups (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, description TEXT NOT NULL DEFAULT '', sort_order INTEGER NOT NULL DEFAULT 0, created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP);
CREATE TABLE servers (
    id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL, agent_domain TEXT NOT NULL DEFAULT '',
    backup_master_urls TEXT NOT NULL DEFAULT '[]', group_id INTEGER, role TEXT NOT NULL DEFAULT 'full',
    comm_mode TEXT NOT NULL DEFAULT 'ws', xray_mode TEXT NOT NULL DEFAULT 'embedded', token_hash TEXT NOT NULL UNIQUE,
    token_prefix TEXT NOT NULL DEFAULT '', hmac_secret_enc TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'offline',
    agent_version TEXT NOT NULL DEFAULT '', xray_version TEXT NOT NULL DEFAULT '', region TEXT NOT NULL DEFAULT '',
    traffic_source TEXT NOT NULL DEFAULT 'xray', traffic_unit INTEGER NOT NULL DEFAULT 1024, traffic_direction TEXT NOT NULL DEFAULT 'both',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0, traffic_used_up INTEGER NOT NULL DEFAULT 0, traffic_used_down INTEGER NOT NULL DEFAULT 0,
    reset_cycle TEXT NOT NULL DEFAULT 'monthly', reset_day INTEGER NOT NULL DEFAULT 1, last_reset_at DATETIME, last_seen_at DATETIME,
    config_version INTEGER NOT NULL DEFAULT 0, capabilities_json TEXT NOT NULL DEFAULT '{}', metrics_json TEXT NOT NULL DEFAULT '{}',
    sort_order INTEGER NOT NULL DEFAULT 0, remark TEXT NOT NULL DEFAULT '',
    ddns_enabled INTEGER NOT NULL DEFAULT 0, ipv6_enabled INTEGER NOT NULL DEFAULT 0,
    self_steal_enabled INTEGER NOT NULL DEFAULT 0, hide_ip INTEGER NOT NULL DEFAULT 0,
    expires_at DATETIME, renewal_price REAL NOT NULL DEFAULT 0,
    renewal_currency TEXT NOT NULL DEFAULT 'CNY', renewal_cycle TEXT NOT NULL DEFAULT 'monthly',
    traffic_calibrated_bytes INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE load_balancers (
    id INTEGER PRIMARY KEY AUTOINCREMENT, tag TEXT NOT NULL UNIQUE, name TEXT NOT NULL, strategy TEXT NOT NULL DEFAULT 'roundRobin',
    selector_json TEXT NOT NULL DEFAULT '[]', fallback_tag TEXT NOT NULL DEFAULT '', probe_url TEXT NOT NULL DEFAULT '',
    probe_interval TEXT NOT NULL DEFAULT '1m', enabled INTEGER NOT NULL DEFAULT 1, created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE xray_inbounds (
    id INTEGER PRIMARY KEY AUTOINCREMENT, server_id INTEGER NOT NULL, tag TEXT NOT NULL, remark TEXT NOT NULL DEFAULT '',
    protocol TEXT NOT NULL, transport TEXT NOT NULL DEFAULT 'raw', security TEXT NOT NULL DEFAULT 'none', listen TEXT NOT NULL DEFAULT '0.0.0.0',
    port INTEGER NOT NULL, port_range TEXT NOT NULL DEFAULT '', settings_json TEXT NOT NULL DEFAULT '{}', stream_json TEXT NOT NULL DEFAULT '{}',
    sniffing_json TEXT NOT NULL DEFAULT '{}', self_steal_domain TEXT NOT NULL DEFAULT '', self_steal_sock TEXT NOT NULL DEFAULT '',
    landing_server_id INTEGER, landing_balancer_id INTEGER, traffic_multiplier REAL NOT NULL DEFAULT 1.0, rate_limit_mbps REAL NOT NULL DEFAULT 0,
    is_claimed INTEGER NOT NULL DEFAULT 0, enabled INTEGER NOT NULL DEFAULT 1, version INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, UNIQUE(server_id, tag)
);
CREATE TABLE reality_domains (
    id INTEGER PRIMARY KEY AUTOINCREMENT, domain TEXT NOT NULL UNIQUE, region_hint TEXT NOT NULL DEFAULT '', category TEXT NOT NULL DEFAULT 'general',
    last_latency_ms INTEGER NOT NULL DEFAULT -1, last_tls_ok INTEGER NOT NULL DEFAULT 0, last_checked_at DATETIME, checked_by_srv INTEGER,
    enabled INTEGER NOT NULL DEFAULT 1, created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE acme_certificates (
    id INTEGER PRIMARY KEY AUTOINCREMENT, domain TEXT NOT NULL UNIQUE, san_domains_json TEXT NOT NULL DEFAULT '[]',
    provider TEXT NOT NULL DEFAULT 'letsencrypt', key_type TEXT NOT NULL DEFAULT 'ec256', challenge_type TEXT NOT NULL DEFAULT 'dns01',
    dns_provider TEXT NOT NULL DEFAULT '', dns_credentials_enc TEXT NOT NULL DEFAULT '', webroot_path TEXT NOT NULL DEFAULT '',
    cert_pem_enc TEXT NOT NULL DEFAULT '', key_pem_enc TEXT NOT NULL DEFAULT '', issuer TEXT NOT NULL DEFAULT '',
    fingerprint_sha256 TEXT NOT NULL DEFAULT '', not_before DATETIME, not_after DATETIME, auto_renew INTEGER NOT NULL DEFAULT 1,
    renew_before_days INTEGER NOT NULL DEFAULT 30, status TEXT NOT NULL DEFAULT 'pending', last_error TEXT NOT NULL DEFAULT '',
    deploy_targets_json TEXT NOT NULL DEFAULT '[]', created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE packages (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, allow_routed_exit INTEGER NOT NULL DEFAULT 0, max_routed_exits INTEGER NOT NULL DEFAULT 0);
CREATE TABLE user_packages (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL, package_id INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'active');
CREATE TABLE user_exits (
    id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL, user_package_id INTEGER, name TEXT NOT NULL DEFAULT '',
    server_id INTEGER, exit_type TEXT NOT NULL, target_config_enc TEXT NOT NULL DEFAULT '', target_server_id INTEGER,
    target_balancer_id INTEGER, outbound_tag TEXT NOT NULL UNIQUE, silent_bind INTEGER NOT NULL DEFAULT 1, enabled INTEGER NOT NULL DEFAULT 1,
    remark TEXT NOT NULL DEFAULT '', created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);`

func setupW3HandlerTest(t *testing.T) (*http.ServeMux, *sql.DB, string, string, string, string) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(fullTestSchema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	_, _ = db.Exec(`INSERT INTO users (username, role) VALUES ('admin', 'admin'), ('alice', 'user'), ('bob', 'user')`)
	_, _ = db.Exec(`INSERT INTO packages (id, name, allow_routed_exit, max_routed_exits) VALUES (1, 'Pro', 1, 1)`)
	_, _ = db.Exec(`INSERT INTO user_packages (id, username, package_id, status) VALUES (10, 'alice', 1, 'active')`)
	t.Cleanup(func() { _ = db.Close() })

	tokens := auth.NewTokenStore(time.Hour)
	adminTok, _, _ := tokens.Issue("admin")
	aliceTok, _, _ := tokens.Issue("alice")
	bobTok, _, _ := tokens.Issue("bob")
	userRepo := &fakeUserRepo{users: map[string]auth.User{
		"admin": {Username: "admin", Role: "admin", IsActive: true},
		"alice": {Username: "alice", Role: "user", IsActive: true},
		"bob":   {Username: "bob", Role: "user", IsActive: true},
	}}
	enc, _ := agenthub.NewAESGCMEncryptor([]byte("handler-test-master-key"))
	srvStore := agenthub.NewSQLServerStore(db)
	hub, _ := agenthub.NewHub(agenthub.HubOptions{Store: srvStore, Encryptor: enc})
	t.Cleanup(hub.Close)

	inbStore := xraywizard.NewSQLInboundStore(db)
	exitStore := xraywizard.NewSQLUserExitStore(db, enc)
	realityStore := xraywizard.NewSQLRealityDomainStore(db)
	pool := xraywizard.NewRealityPoolService(realityStore, hub, agenthub.SSRFOptions{SkipDNSLookup: true})
	acmeStore := acme.NewSQLACMEStore(db, enc)
	acmeSvc, _ := acme.NewService(acme.ServiceOptions{Store: acmeStore, Encryptor: enc, Deployer: hub})

	uploadDir := t.TempDir()
	migrator := NewSQLLegacyMigrator(db, uploadDir)

	mux := http.NewServeMux()
	RegisterServerRoutes(mux, tokens, userRepo, hub, srvStore, enc, "https://master.example.com", agenthub.SSRFOptions{SkipDNSLookup: true})
	RegisterXrayInboundRoutes(mux, tokens, userRepo, inbStore, exitStore, hub)
	RegisterRealityDomainRoutes(mux, tokens, userRepo, pool)
	RegisterACMERoutes(mux, tokens, userRepo, acmeSvc)
	RegisterUserExitRoutes(mux, tokens, userRepo, exitStore, NewSQLUserExitQuotaChecker(db), NewSQLKnownUsersLister(db), agenthub.SSRFOptions{SkipDNSLookup: true})
	RegisterMigrateMMWRoutes(mux, tokens, userRepo, migrator, hub, inbStore, uploadDir)

	return mux, db, adminTok, aliceTok, bobTok, uploadDir
}

func doServerJSONReq(mux *http.ServeMux, method, path, token string, body any) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(auth.AuthHeader, token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestHandlerAuthSSRFAndServerLifecycle(t *testing.T) {
	mux, _, adminTok, aliceTok, _, _ := setupW3HandlerTest(t)

	// Unauthenticated & non-admin rejected on admin endpoints.
	if r := doServerJSONReq(mux, "GET", "/api/servers", "", nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", r.Code)
	}
	if r := doServerJSONReq(mux, "GET", "/api/servers", aliceTok, nil); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d", r.Code)
	}
	if r := doServerJSONReq(mux, "GET", "/api/xray/matrix", aliceTok, nil); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on xray matrix, got %d", r.Code)
	}

	// SSRF rejected on backup_master_urls.
	bad := doServerJSONReq(mux, "POST", "/api/servers", adminTok, map[string]any{
		"name": "s1", "host": "1.2.3.4", "backup_master_urls": []string{"http://169.254.169.254/latest"},
	})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on SSRF backup URL, got %d: %s", bad.Code, bad.Body.String())
	}

	// Valid server creation returns token once and install_script.
	ok := doServerJSONReq(mux, "POST", "/api/servers", adminTok, map[string]any{
		"name": "edge-hk", "host": "203.0.113.1", "role": "monitor_only", "comm_mode": "ws",
		"agent_domain": "agent.example.com", "backup_master_urls": []string{"https://b1.example.com"},
	})
	if ok.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", ok.Code, ok.Body.String())
	}
	var created struct {
		Server        agenthub.ServerRecord `json:"server"`
		AgentToken    string                `json:"agent_token"`
		InstallScript string                `json:"install_script"`
	}
	_ = json.Unmarshal(ok.Body.Bytes(), &created)
	if created.AgentToken == "" || created.InstallScript == "" {
		t.Fatalf("expected token and install script on create")
	}

	// monitor_only role blocks xray.install ops.
	forbiddenOp := doServerJSONReq(mux, "POST", fmt.Sprintf("/api/servers/%d/ops", created.Server.ID), adminTok, map[string]any{
		"op": agenthub.OpXrayInstall,
	})
	if forbiddenOp.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for monitor_only xray.install, got %d", forbiddenOp.Code)
	}

	// Matrix returns >= 31 combinations.
	mat := doServerJSONReq(mux, "GET", "/api/xray/matrix", adminTok, nil)
	if mat.Code != http.StatusOK {
		t.Fatalf("expected 200 on matrix, got %d", mat.Code)
	}
	var matOut xraywizard.ProtocolMatrixResponse
	_ = json.Unmarshal(mat.Body.Bytes(), &matOut)
	if matOut.TotalCombinations < 31 {
		t.Fatalf("expected >= 31 combos, got %d", matOut.TotalCombinations)
	}
}

func TestUserRoutedExitsIDORAndQuota(t *testing.T) {
	mux, _, adminTok, aliceTok, bobTok, _ := setupW3HandlerTest(t)

	// Bob has no package with allow_routed_exit -> 403.
	if r := doServerJSONReq(mux, "POST", "/api/user/routed-exits", bobTok, map[string]any{
		"exit_type": "server_landing", "name": "bob-exit",
	}); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bob without quota, got %d", r.Code)
	}

	// Alice cannot create raw custom proxy exit (only server_landing/balancer).
	if r := doServerJSONReq(mux, "POST", "/api/user/routed-exits", aliceTok, map[string]any{
		"exit_type": "socks5", "name": "raw",
	}); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for user socks5 exit, got %d", r.Code)
	}

	// Alice creates 1 routed exit (within quota 1/1).
	cr := doServerJSONReq(mux, "POST", "/api/user/routed-exits", aliceTok, map[string]any{
		"exit_type": "server_landing", "name": "alice-jp", "username": "bob", // spoofed username ignored
	})
	if cr.Code != http.StatusCreated {
		t.Fatalf("expected 201 for alice, got %d: %s", cr.Code, cr.Body.String())
	}
	var exitRec xraywizard.UserExitRecord
	_ = json.Unmarshal(cr.Body.Bytes(), &exitRec)
	if exitRec.Username != "alice" {
		t.Fatalf("spoofed username must be ignored; got %s", exitRec.Username)
	}

	// Second exit exceeds max_routed_exits=1 -> 403.
	if r := doServerJSONReq(mux, "POST", "/api/user/routed-exits", aliceTok, map[string]any{
		"exit_type": "balancer", "name": "alice-2",
	}); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when exceeding quota, got %d", r.Code)
	}

	// Bob tries to DELETE or PUT Alice's exit -> 403 IDOR block!
	if r := doServerJSONReq(mux, "DELETE", fmt.Sprintf("/api/user/routed-exits/%d", exitRec.ID), bobTok, nil); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 IDOR delete block, got %d", r.Code)
	}
	if r := doServerJSONReq(mux, "PUT", fmt.Sprintf("/api/user/routed-exits/%d", exitRec.ID), bobTok, map[string]any{"exit_type": "server_landing"}); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 IDOR update block, got %d", r.Code)
	}

	// Admin batch parse & import.
	bp := doServerJSONReq(mux, "POST", "/api/admin/user-exits/batch-parse", adminTok, map[string]any{
		"text": "socks5://u1:p1@198.51.100.20:1080#alice-home",
	})
	if bp.Code != http.StatusOK {
		t.Fatalf("batch parse failed: %d", bp.Code)
	}
	var parsedOut struct {
		Items []xraywizard.ParsedUserExitLine `json:"items"`
	}
	_ = json.Unmarshal(bp.Body.Bytes(), &parsedOut)
	if len(parsedOut.Items) != 1 || parsedOut.Items[0].MatchedUser != "alice" {
		t.Fatalf("unexpected auto-pair: %+v", parsedOut.Items)
	}
}

func TestMigrateMMWUploadMagicTraversalAndAttach(t *testing.T) {
	mux, targetDB, adminTok, _, _, uploadDir := setupW3HandlerTest(t)

	// Path traversal rejected.
	if r := doServerJSONReq(mux, "POST", "/api/admin/migrate/mmw/preview", adminTok, map[string]any{
		"db_path": "../../etc/passwd",
	}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on traversal path, got %d", r.Code)
	}

	// Non-SQLite upload rejected.
	var badBuf bytes.Buffer
	mw := multipart.NewWriter(&badBuf)
	fw, _ := mw.CreateFormFile("file", "fake.db")
	_, _ = fw.Write([]byte("not a sqlite file at all"))
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/admin/migrate/mmw/upload", &badBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set(auth.AuthHeader, adminTok)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on non-SQLite magic, got %d", rec.Code)
	}

	// Create valid legacy SQLite db inside uploadDir and execute migration.
	legacyPath := filepath.Join(t.TempDir(), "legacy.db")
	ldb, err := sql.Open("sqlite", legacyPath)
	if err != nil {
		t.Fatalf("create legacy db: %v", err)
	}
	_, _ = ldb.Exec(`CREATE TABLE users (username TEXT PRIMARY KEY, password_hash TEXT NOT NULL, role TEXT NOT NULL);
		INSERT INTO users VALUES ('legacy_user', 'hash123', 'user');
		CREATE TABLE user_tokens (token TEXT PRIMARY KEY, username TEXT NOT NULL);
		INSERT INTO user_tokens VALUES ('SHORTCODE99', 'legacy_user');`)
	_ = ldb.Close()

	rawDB, _ := os.ReadFile(legacyPath)
	var goodBuf bytes.Buffer
	mw2 := multipart.NewWriter(&goodBuf)
	fw2, _ := mw2.CreateFormFile("file", "legacy-v0101.db")
	_, _ = fw2.Write(rawDB)
	_ = mw2.Close()
	req2 := httptest.NewRequest(http.MethodPost, "/api/admin/migrate/mmw/upload", &goodBuf)
	req2.Header.Set("Content-Type", mw2.FormDataContentType())
	req2.Header.Set(auth.AuthHeader, adminTok)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid upload, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var preview MigrationPreview
	_ = json.Unmarshal(rec2.Body.Bytes(), &preview)
	if preview.FileID == "" || preview.ShortCodes != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	// Execute migration and verify short code preserved.
	execRec := doServerJSONReq(mux, "POST", "/api/admin/migrate/mmw/execute", adminTok, map[string]any{
		"file_id": preview.FileID,
	})
	if execRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on execute, got %d: %s", execRec.Code, execRec.Body.String())
	}
	var tokOwner string
	if err := targetDB.QueryRow(`SELECT username FROM user_tokens WHERE token = 'SHORTCODE99'`).Scan(&tokOwner); err != nil || tokOwner != "legacy_user" {
		t.Fatalf("expected SHORTCODE99 preserved for legacy_user, got %q err=%v", tokOwner, err)
	}
	// Symlink inside uploadDir pointing to an external SQLite DB must be rejected.
	linkPath := filepath.Join(uploadDir, "escape.db")
	if err := os.Symlink(legacyPath, linkPath); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	if r := doServerJSONReq(mux, "POST", "/api/admin/migrate/mmw/preview", adminTok, map[string]any{
		"file_id": "escape.db",
	}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on symlink escape preview, got %d: %s", r.Code, r.Body.String())
	}
	if r := doServerJSONReq(mux, "POST", "/api/admin/migrate/mmw/execute", adminTok, map[string]any{
		"db_path": linkPath,
	}); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on symlink escape execute, got %d: %s", r.Code, r.Body.String())
	}
}
