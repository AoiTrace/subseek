package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
)

type stubUserRepo struct {
	users map[string]auth.User
}

func (r *stubUserRepo) GetUser(_ context.Context, username string) (auth.User, error) {
	u, ok := r.users[username]
	if !ok {
		return auth.User{}, sql.ErrNoRows
	}
	return u, nil
}

type w4TestEnv struct {
	db         *sql.DB
	mux        *http.ServeMux
	tokens     *auth.TokenStore
	userRepo   *stubUserRepo
	adminToken string
	aliceToken string
	bobToken   string
}

func newW4TestEnv(t *testing.T) *w4TestEnv {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "handler_w4.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	schema := `
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;
PRAGMA foreign_keys=ON;

CREATE TABLE users (username TEXT PRIMARY KEY, role TEXT NOT NULL DEFAULT 'user', is_active INTEGER NOT NULL DEFAULT 1);
CREATE TABLE servers (
    id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE,
    traffic_direction TEXT NOT NULL DEFAULT 'both', traffic_limit_bytes INTEGER NOT NULL DEFAULT 10000,
    traffic_used_up INTEGER NOT NULL DEFAULT 1000, traffic_used_down INTEGER NOT NULL DEFAULT 2000,
    reset_cycle TEXT NOT NULL DEFAULT 'monthly', reset_day INTEGER NOT NULL DEFAULT 1, sort_order INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE xray_inbounds (
    id INTEGER PRIMARY KEY AUTOINCREMENT, server_id INTEGER NOT NULL, tag TEXT NOT NULL, remark TEXT NOT NULL DEFAULT '',
    protocol TEXT NOT NULL, transport TEXT NOT NULL DEFAULT 'raw', security TEXT NOT NULL DEFAULT 'none',
    listen TEXT NOT NULL DEFAULT '0.0.0.0', port INTEGER NOT NULL, port_range TEXT NOT NULL DEFAULT '',
    settings_json TEXT NOT NULL DEFAULT '{}', stream_json TEXT NOT NULL DEFAULT '{}',
    traffic_multiplier REAL NOT NULL DEFAULT 1.0, enabled INTEGER NOT NULL DEFAULT 1, UNIQUE(server_id, tag)
);
CREATE TABLE packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, description TEXT NOT NULL DEFAULT '',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0, billing_direction TEXT NOT NULL DEFAULT 'both',
    duration_days INTEGER NOT NULL DEFAULT 30, reset_mode TEXT NOT NULL DEFAULT 'bind_day', reset_day INTEGER NOT NULL DEFAULT 1,
    speed_limit_mbps REAL NOT NULL DEFAULT 0, device_limit INTEGER NOT NULL DEFAULT 0, online_ip_limit INTEGER NOT NULL DEFAULT 0,
    ip_exceed_action TEXT NOT NULL DEFAULT 'reject', fallback_package_id INTEGER,
    allow_routed_exit INTEGER NOT NULL DEFAULT 0, max_routed_exits INTEGER NOT NULL DEFAULT 0,
    allow_self_forward INTEGER NOT NULL DEFAULT 0, max_forward_rules INTEGER NOT NULL DEFAULT 0,
    forward_multiplier REAL NOT NULL DEFAULT 1.0, enabled INTEGER NOT NULL DEFAULT 1, sort_order INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE user_packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL, package_id INTEGER NOT NULL,
    label TEXT NOT NULL DEFAULT '', credential_email TEXT NOT NULL UNIQUE, credential_uuid TEXT NOT NULL,
    credential_secret TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active', traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up INTEGER NOT NULL DEFAULT 0, traffic_used_down INTEGER NOT NULL DEFAULT 0, traffic_billed INTEGER NOT NULL DEFAULT 0,
    speed_override_mbps REAL NOT NULL DEFAULT -1, device_override INTEGER NOT NULL DEFAULT -1, online_ip_override INTEGER NOT NULL DEFAULT -1,
    sub_short_code TEXT NOT NULL DEFAULT '', started_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, expires_at DATETIME,
    cycle_reset_at DATETIME, degraded_to_id INTEGER, credentials_synced INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE package_node_settings (
    id INTEGER PRIMARY KEY AUTOINCREMENT, package_id INTEGER NOT NULL, inbound_id INTEGER NOT NULL,
    custom_name TEXT NOT NULL DEFAULT '', sort_order INTEGER NOT NULL DEFAULT 0,
    multiplier_override REAL NOT NULL DEFAULT -1, speed_override_mbps REAL NOT NULL DEFAULT -1,
    enabled INTEGER NOT NULL DEFAULT 1, UNIQUE(package_id, inbound_id)
);
CREATE TABLE redeem_codes (
    id INTEGER PRIMARY KEY AUTOINCREMENT, code TEXT NOT NULL UNIQUE, purpose TEXT NOT NULL, package_id INTEGER,
    duration_days INTEGER NOT NULL DEFAULT 30, traffic_bytes INTEGER NOT NULL DEFAULT 0, max_uses INTEGER NOT NULL DEFAULT 1,
    used_count INTEGER NOT NULL DEFAULT 0, batch_tag TEXT NOT NULL DEFAULT '', expires_at DATETIME,
    created_by TEXT NOT NULL DEFAULT '', used_by_json TEXT NOT NULL DEFAULT '[]', enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE ratelimit_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT, scope TEXT NOT NULL, scope_id INTEGER NOT NULL DEFAULT 0, mode TEXT NOT NULL,
    threshold_mbps REAL NOT NULL, sustain_seconds INTEGER NOT NULL DEFAULT 30, window_seconds INTEGER NOT NULL DEFAULT 60,
    burst_count INTEGER NOT NULL DEFAULT 3, limit_mbps REAL NOT NULL, duration_seconds INTEGER NOT NULL DEFAULT 300,
    cooldown_seconds INTEGER NOT NULL DEFAULT 60, enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(scope, scope_id, mode)
);
CREATE TABLE speed_limit_audits (
    id INTEGER PRIMARY KEY AUTOINCREMENT, server_id INTEGER, user_package_id INTEGER, username TEXT NOT NULL,
    credential_email TEXT NOT NULL DEFAULT '', rule_id INTEGER, trigger_mode TEXT NOT NULL,
    observed_mbps REAL NOT NULL DEFAULT 0, applied_limit_mbps REAL NOT NULL DEFAULT 0, duration_seconds INTEGER NOT NULL DEFAULT 0,
    action TEXT NOT NULL, detail TEXT NOT NULL DEFAULT '', triggered_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, expires_at DATETIME
);
CREATE TABLE traffic_ledger_daily (
    id INTEGER PRIMARY KEY AUTOINCREMENT, ledger_date TEXT NOT NULL, server_id INTEGER NOT NULL DEFAULT 0,
    username TEXT NOT NULL DEFAULT '', user_package_id INTEGER NOT NULL DEFAULT 0, inbound_id INTEGER NOT NULL DEFAULT 0,
    forward_chain_id TEXT NOT NULL DEFAULT '', uplink_bytes INTEGER NOT NULL DEFAULT 0, downlink_bytes INTEGER NOT NULL DEFAULT 0,
    billed_bytes INTEGER NOT NULL DEFAULT 0, peak_up_bps INTEGER NOT NULL DEFAULT 0, peak_down_bps INTEGER NOT NULL DEFAULT 0,
    unattributed_bytes INTEGER NOT NULL DEFAULT 0, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id)
);
CREATE TABLE traffic_ledger_ip_hops (
    id INTEGER PRIMARY KEY AUTOINCREMENT, ledger_date TEXT NOT NULL, server_id INTEGER NOT NULL DEFAULT 0,
    username TEXT NOT NULL DEFAULT '', user_package_id INTEGER NOT NULL DEFAULT 0, inbound_id INTEGER NOT NULL DEFAULT 0,
    client_ip TEXT NOT NULL, ip_region TEXT NOT NULL DEFAULT '', hop_index INTEGER NOT NULL DEFAULT 0,
    hop_server_id INTEGER NOT NULL DEFAULT 0, uplink_bytes INTEGER NOT NULL DEFAULT 0, downlink_bytes INTEGER NOT NULL DEFAULT 0,
    conn_count INTEGER NOT NULL DEFAULT 0, peak_bps INTEGER NOT NULL DEFAULT 0,
    first_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, last_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, user_package_id, inbound_id, client_ip, hop_index, hop_server_id)
);

INSERT INTO users VALUES ('admin', 'admin', 1), ('alice', 'user', 1), ('bob', 'user', 1);
INSERT INTO servers (id, name, host, token_hash) VALUES (1, 'HK-01', 'hk.example', 'tok1');
INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, traffic_multiplier, enabled) VALUES (1, 1, 'vless-hk', 'HK', 'vless', 443, 1.0, 1);
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("schema: %v", err)
	}

	tokens := auth.NewTokenStore(time.Hour)
	adminTok, _, _ := tokens.Issue("admin")
	aliceTok, _, _ := tokens.Issue("alice")
	bobTok, _, _ := tokens.Issue("bob")

	repo := &stubUserRepo{users: map[string]auth.User{
		"admin": {Username: "admin", Role: "admin", IsActive: true},
		"alice": {Username: "alice", Role: "user", IsActive: true},
		"bob":   {Username: "bob", Role: "user", IsActive: true},
	}}

	return &w4TestEnv{
		db:         db,
		mux:        http.NewServeMux(),
		tokens:     tokens,
		userRepo:   repo,
		adminToken: adminTok,
		aliceToken: aliceTok,
		bobToken:   bobTok,
	}
}

func doJSONReq(mux *http.ServeMux, method, path, token string, body any) *httptest.ResponseRecorder {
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

func TestPackageRoutesAuthAndIDOR(t *testing.T) {
	env := newW4TestEnv(t)
	svc := billing.NewService(billing.NewSQLStore(env.db), nil)
	RegisterPackageRoutes(env.mux, env.tokens, env.userRepo, svc)

	// Non-admin cannot access admin package endpoints.
	if rec := doJSONReq(env.mux, http.MethodGet, "/api/admin/packages", env.aliceToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for user on admin packages, got %d", rec.Code)
	}

	// Admin creates package & binds nodes & assigns to alice.
	rec := doJSONReq(env.mux, http.MethodPost, "/api/admin/packages", env.adminToken, billing.Package{
		Name: "Basic", TrafficLimitBytes: 5000, BillingDirection: billing.BillingDirectionBoth, DurationDays: 30, Enabled: true,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create package status %d: %s", rec.Code, rec.Body.String())
	}
	var pkg billing.Package
	_ = json.Unmarshal(rec.Body.Bytes(), &pkg)

	rec = doJSONReq(env.mux, http.MethodPut, "/api/admin/packages/"+strconv.FormatInt(pkg.ID, 10)+"/nodes", env.adminToken, map[string]any{
		"nodes": []billing.PackageNodeSetting{{InboundID: 1, CustomName: "MyHK", SortOrder: 1, MultiplierOverride: 1.0, SpeedOverrideMbps: -1, Enabled: true}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("set package nodes status %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(env.mux, http.MethodPost, "/api/admin/user-packages", env.adminToken, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID, Label: "AlicePlan",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bind user package status %d: %s", rec.Code, rec.Body.String())
	}
	var aliceUP billing.UserPackage
	_ = json.Unmarshal(rec.Body.Bytes(), &aliceUP)
	aliceID := strconv.FormatInt(aliceUP.ID, 10)

	// Bob passes ?username=alice -> MUST NOT see alice's packages!
	rec = doJSONReq(env.mux, http.MethodGet, "/api/user/packages?username=alice", env.bobToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("bob list packages status %d", rec.Code)
	}
	var listResp struct {
		Packages []billing.UserPackage `json:"packages"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if len(listResp.Packages) != 0 {
		t.Fatalf("IDOR leak: bob saw %d packages for ?username=alice", len(listResp.Packages))
	}

	// Bob directly requests alice's package detail and nodes -> MUST get 403!
	if rec := doJSONReq(env.mux, http.MethodGet, "/api/user/packages/"+aliceID, env.bobToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on bob accessing alice package, got %d", rec.Code)
	}
	if rec := doJSONReq(env.mux, http.MethodGet, "/api/user/packages/"+aliceID+"/nodes", env.bobToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on bob accessing alice nodes, got %d", rec.Code)
	}

	// Alice accesses her own nodes -> 200 OK with 1 node.
	rec = doJSONReq(env.mux, http.MethodGet, "/api/user/packages/"+aliceID+"/nodes", env.aliceToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("alice get own nodes status %d: %s", rec.Code, rec.Body.String())
	}
}
