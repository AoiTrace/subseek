package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/ledger"
	"github.com/AoiTrace/subseek/internal/mcp"
	"github.com/AoiTrace/subseek/internal/storage"
)

func newPhase3HandlerEnv(t *testing.T) (*storage.TrafficRepository, *http.ServeMux, *auth.TokenStore, string, string, string, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "p3_handler.db")
	repo, err := storage.NewTrafficRepository(dbPath)
	if err != nil {
		t.Fatalf("repo: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	ctx := context.Background()
	_ = repo.CreateUser(ctx, "admin", "adm@t.local", "Admin", "h", storage.RoleAdmin, "")
	_ = repo.CreateUser(ctx, "alice", "a@t.local", "Alice", "h", storage.RoleUser, "")
	_ = repo.CreateUser(ctx, "bob", "b@t.local", "Bob", "h", storage.RoleUser, "")

	tokens := auth.NewTokenStore(time.Hour)
	admTok, _, _ := tokens.Issue("admin")
	aliceTok, _, _ := tokens.Issue("alice")
	bobTok, _, _ := tokens.Issue("bob")
	return repo, http.NewServeMux(), tokens, dbPath, admTok, aliceTok, bobTok
}

type repoAuthAdapter struct {
	repo *storage.TrafficRepository
}

func (a repoAuthAdapter) GetUser(ctx context.Context, username string) (auth.User, error) {
	u, err := a.repo.GetUser(ctx, username)
	if err != nil {
		return auth.User{}, err
	}
	return auth.User{Username: u.Username, Role: u.Role, IsActive: u.IsActive}, nil
}

func TestPhase3SettingsDBAndTaskClear(t *testing.T) {
	ctx := context.Background()
	repo, mux, tokens, dbPath, admTok, aliceTok, _ := newPhase3HandlerEnv(t)
	userRepo := repoAuthAdapter{repo: repo}
	db := repo.DB()

	RegisterPhase3SettingsRoutes(mux, tokens, userRepo, repo, dbPath)
	mux.Handle("/api/admin/tasks/", auth.RequireAdmin(tokens, userRepo, NewTaskLogHandler(repo)))

	// Extended settings round-trip + menu policy.
	ext := DefaultExtendedSystemSettings()
	ext.ProtocolFilters.AllowNaive = true
	ext.UserDefaults.VisibleMenus = []string{"/", "/packages"}
	rec := doJSONReq(mux, http.MethodPut, "/api/admin/system-settings/extended", admTok, ext)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT extended: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(mux, http.MethodGet, "/api/user/menu-policy", aliceTok, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/packages") {
		t.Fatalf("GET menu-policy: %d %s", rec.Code, rec.Body.String())
	}

	// Seed servers, inbounds, daily ledger (including 1 orphan inbound row and 1 old row), and task runs.
	_, err := db.ExecContext(ctx, `
		INSERT INTO servers (id, name, host, token_hash) VALUES (1, 'S1', '1.1.1.1', 'tok1');
		INSERT INTO xray_inbounds (id, server_id, tag, protocol, port) VALUES (1, 1, 'v1', 'vless', 443);
		INSERT INTO traffic_ledger_daily (ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id, uplink_bytes, downlink_bytes, billed_bytes) VALUES
		  ('2020-01-01', 1, 'alice', 1, 1, '', 100, 200, 300),
		  ('2026-12-20', 1, 'alice', 1, 999, '', 100, 200, 300),
		  ('2026-12-20', 1, 'alice', 1, 1, '', 500, 500, 1000);
		INSERT INTO task_runs (task_name, status, started_at) VALUES
		  ('traffic_collector', 'running', '2026-12-24 00:00:00'),
		  ('wal_checkpoint', 'ok', '2026-12-24 00:00:00'),
		  ('daily_snapshot', 'error', '2026-12-24 00:00:00');
	`)
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}

	// DB stats + retention + cleanup (orphan + expired removed, healthy row kept).
	rec = doJSONReq(mux, http.MethodGet, "/api/admin/system-settings/database-stats", admTok, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "traffic_ledger_daily") {
		t.Fatalf("db stats: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(mux, http.MethodPut, "/api/admin/system-settings/database-retention", admTok, DatabaseRetentionSettings{
		LedgerDailyDays: 30, TrafficRecordsDays: 30, IPHopsDays: 7,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("retention: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(mux, http.MethodPost, "/api/admin/system-settings/database-cleanup", admTok, map[string]any{
		"clean_orphans": true, "checkpoint": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("cleanup: %d %s", rec.Code, rec.Body.String())
	}
	var remaining int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM traffic_ledger_daily`).Scan(&remaining)
	if remaining != 1 {
		t.Fatalf("expected 1 healthy ledger row left after cleanup, got %d (resp=%s)", remaining, rec.Body.String())
	}

	// Clear completed task runs keeps running row.
	rec = doJSONReq(mux, http.MethodPost, "/api/admin/tasks/runs/clear", admTok, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":2`) {
		t.Fatalf("clear tasks: %d %s", rec.Code, rec.Body.String())
	}
	var taskLeft int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_runs`).Scan(&taskLeft)
	if taskLeft != 1 {
		t.Fatalf("expected 1 running task kept, got %d", taskLeft)
	}
}

func TestPhase3UserFeaturesQRAPITokensWhitelistAndDashboard(t *testing.T) {
	ctx := context.Background()
	repo, mux, tokens, _, admTok, aliceTok, bobTok := newPhase3HandlerEnv(t)
	userRepo := repoAuthAdapter{repo: repo}
	db := repo.DB()

	if err := billing.EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := ledger.EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := mcp.EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}

	billSvc := billing.NewService(billing.NewSQLStore(db), nil)
	mcpSvc, err := mcp.NewService(mcp.Deps{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ledSvc := ledger.NewService(ledger.NewSQLStore(db), nil, ledger.WithClock(func() time.Time { return now }))

	RegisterPhase3UserFeatureRoutes(mux, tokens, userRepo, repo, billSvc, mcpSvc, nil)
	RegisterPackageRoutes(mux, tokens, userRepo, billSvc)
	RegisterTrafficLedgerRoutes(mux, tokens, userRepo, ledSvc)
	mux.Handle("/api/admin/users/create", auth.RequireAdmin(tokens, userRepo, NewUserCreateHandler(repo)))
	defer SetDefaultUserCreatePackageBinder(nil)
	SetDefaultUserCreatePackageBinder(func(c context.Context, username string, packageID int64, durationDays *int) error {
		_, err := billSvc.BindUserPackage(c, billing.BindUserPackageRequest{
			Username: username, PackageID: packageID, DurationDays: durationDays,
		})
		return err
	})

	// Seed server (with renewal expiry), inbound, package, and ledger data.
	srvExp := now.AddDate(0, 0, 5).Format("2006-01-02 15:04:05")
	_, err = db.ExecContext(ctx, `
		INSERT INTO servers (id, name, host, token_hash, expires_at, renewal_price, renewal_currency, renewal_cycle)
		VALUES (1, 'HK-Main', 'hk.example', 'tok1', ?, 99.5, 'USD', 'monthly');
		INSERT INTO xray_inbounds (id, server_id, tag, protocol, port, traffic_multiplier, enabled)
		VALUES (1, 1, 'vless-hk', 'vless', 443, 2.0, 1);
	`, srvExp)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := billSvc.CreatePackage(ctx, billing.Package{Name: "P1", TrafficLimitBytes: 10000, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	// 1. User creation with initial_package_id.
	rec := doJSONReq(mux, http.MethodPost, "/api/admin/users/create", admTok, map[string]any{
		"username": "charlie", "email": "c@t.local", "initial_package_id": pkg.ID, "duration_days": 15,
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"bound_package_id":`) {
		t.Fatalf("create user with initial pkg: %d %s", rec.Code, rec.Body.String())
	}

	// 2. QR login single-use & concurrent replay prevention.
	rec = doJSONReq(mux, http.MethodPost, "/api/user/qr-login", aliceTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("qr-login issue: %d %s", rec.Code, rec.Body.String())
	}
	var qrResp struct {
		Token    string `json:"token"`
		DeepLink string `json:"deep_link"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &qrResp)
	if qrResp.Token == "" || !strings.HasPrefix(qrResp.DeepLink, "subseek://login") {
		t.Fatalf("unexpected qr issue resp: %+v", qrResp)
	}
	var (
		okCount atomic.Int32
		wg      sync.WaitGroup
	)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := doJSONReq(mux, http.MethodPost, "/api/login/qr", "", map[string]any{"token": qrResp.Token})
			if r.Code == http.StatusOK {
				okCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 1 {
		t.Fatalf("QR token replay breach: expected exactly 1 success, got %d", okCount.Load())
	}

	// 3. Regular user API token scope escalation blocked, safe read-only allowed + IDOR delete blocked.
	for _, badScope := range []string{"servers:write", "packages:write", "servers:read", "users:read", "forward:write"} {
		rec = doJSONReq(mux, http.MethodPost, "/api/user/api-tokens", aliceTok, mcp.CreateTokenRequest{
			Name: "bad", Scopes: []string{badScope},
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for user requesting scope %s, got %d (%s)", badScope, rec.Code, rec.Body.String())
		}
	}
	rec = doJSONReq(mux, http.MethodPost, "/api/user/api-tokens", aliceTok, mcp.CreateTokenRequest{
		Name: "readonly-agent", Scopes: []string{mcp.ScopeMCPConnect, mcp.ScopePackagesRead, mcp.ScopeLedgerRead},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for safe user token, got %d (%s)", rec.Code, rec.Body.String())
	}
	var tokResp struct {
		Token     mcp.APIToken `json:"token"`
		RawToken  string       `json:"raw_token"`
		MCPPrompt string       `json:"mcp_prompt"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tokResp)
	if !strings.HasPrefix(tokResp.RawToken, "ssk_") || !strings.Contains(tokResp.MCPPrompt, tokResp.RawToken) {
		t.Fatalf("unexpected user api token resp: %+v", tokResp)
	}
	// Bob cannot delete Alice's API token.
	rec = doJSONReq(mux, http.MethodDelete, "/api/user/api-tokens/"+strconv.FormatInt(tokResp.Token.ID, 10), bobTok, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-user API token delete, got %d", rec.Code)
	}

	// 4. Client dynamic IP whitelist direct-add URL & subscription enforcement.
	rec = doJSONReq(mux, http.MethodPost, "/api/user/ip-whitelist", aliceTok, map[string]any{"action": "rotate_token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate whitelist token: %d %s", rec.Code, rec.Body.String())
	}
	var wlTok struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &wlTok)
	req := httptest.NewRequest(http.MethodGet, "/api/public/ip-whitelist/"+wlTok.Token, nil)
	req.Header.Set("X-Real-IP", "203.0.113.55")
	pubRec := httptest.NewRecorder()
	mux.ServeHTTP(pubRec, req)
	if pubRec.Code != http.StatusOK || !strings.Contains(pubRec.Body.String(), "203.0.113.55") {
		t.Fatalf("public ip whitelist add: %d %s", pubRec.Code, pubRec.Body.String())
	}
	// Enable IP whitelist enforcement and verify allowed vs rejected public IPs.
	ext := DefaultExtendedSystemSettings()
	ext.Security.IPWhitelistEnabled = true
	extRaw, _ := json.Marshal(ext)
	_ = repo.SetSystemSetting(ctx, settingPhase3Extended, string(extRaw))
	rBad := httptest.NewRequest(http.MethodGet, "/api/clash/subscribe", nil)
	rBad.Header.Set("X-Real-IP", "198.51.100.77")
	if !rejectByClientIPWhitelist(httptest.NewRecorder(), rBad, repo, "alice") {
		t.Fatalf("expected non-whitelisted public IP to be rejected")
	}
	rGood := httptest.NewRequest(http.MethodGet, "/api/clash/subscribe", nil)
	rGood.Header.Set("X-Real-IP", "203.0.113.55")
	if rejectByClientIPWhitelist(httptest.NewRecorder(), rGood, repo, "alice") {
		t.Fatalf("expected whitelisted IP to be allowed")
	}

	// 5. Reset credentials IDOR check on user packages.
	aliceUP, _ := billSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	rec = doJSONReq(mux, http.MethodPost, "/api/user/packages/"+strconv.FormatInt(aliceUP.ID, 10)+"/reset-credentials", bobTok, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-user credential reset, got %d", rec.Code)
	}
	rec = doJSONReq(mux, http.MethodPost, "/api/user/packages/"+strconv.FormatInt(aliceUP.ID, 10)+"/reset-credentials", aliceTok, map[string]any{"rotate_short_code": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice self credential reset failed: %d %s", rec.Code, rec.Body.String())
	}

	// 6. Home 4 views + renewal calendar + hourly peak + unweighted ledger + users overview.
	_ = ledSvc.IngestStatsReport(ctx, ledger.StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []ledger.UserDelta{
			{Email: aliceUP.CredentialEmail, InboundTag: "vless-hk", UpBytes: 100, DownBytes: 200, BilledBytes: 600, PeakUpBPS: 5000, PeakDownBPS: 10000},
		},
	})
	for _, path := range []string{
		"/api/traffic-dashboard/users",
		"/api/traffic-dashboard/users/alice/nodes",
		"/api/traffic-dashboard/nodes",
		"/api/traffic-dashboard/servers",
		"/api/traffic-dashboard/renewal-calendar?days=10",
		"/api/traffic-ledger?dimension=user&weighted=false",
		"/api/traffic-ledger?dimension=peak_speed&granularity=hourly",
		"/api/admin/users/overview",
	} {
		rec = doJSONReq(mux, http.MethodGet, path, admTok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", path, rec.Code, rec.Body.String())
		}
		if strings.Contains(path, "renewal-calendar") && !strings.Contains(rec.Body.String(), "99.5") {
			t.Fatalf("expected server renewal price in renewal calendar: %s", rec.Body.String())
		}
		if strings.Contains(path, "granularity=hourly") && !strings.Contains(rec.Body.String(), "ledger_hour") {
			t.Fatalf("expected ledger_hour in hourly peak ledger: %s", rec.Body.String())
		}
		if strings.Contains(path, "weighted=false") && !strings.Contains(rec.Body.String(), `"raw_total_bytes":300`) {
			t.Fatalf("expected raw_total_bytes=300 in unweighted ledger: %s", rec.Body.String())
		}
	}
}
