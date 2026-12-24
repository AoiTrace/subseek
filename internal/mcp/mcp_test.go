package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

type fakeProvider struct{}

func (fakeProvider) ListServers(context.Context) (any, error) {
	return []map[string]any{{"id": 1, "name": "HK-1", "status": "online"}}, nil
}
func (fakeProvider) GetServerMetrics(_ context.Context, id int64) (any, error) {
	return map[string]any{"server_id": id, "cpu_pct": 12.5}, nil
}
func (fakeProvider) ListInbounds(context.Context, int64) (any, error) {
	return []map[string]any{{"tag": "vless-443"}}, nil
}
func (fakeProvider) CreateInbound(_ context.Context, args json.RawMessage) (any, error) {
	return map[string]any{"created": true, "args": string(args)}, nil
}
func (fakeProvider) ListPackages(context.Context) (any, error) {
	return []map[string]any{{"id": 1, "name": "Pro"}}, nil
}
func (fakeProvider) ListUserPackages(context.Context, string) (any, error) {
	return []map[string]any{{"username": "alice"}}, nil
}
func (fakeProvider) GetLedgerSummary(_ context.Context, days int) (any, error) {
	return map[string]any{"days": days, "total_bytes": 4096}, nil
}
func (fakeProvider) ListForwardChains(context.Context) (any, error) {
	return []map[string]any{{"id": "c1"}}, nil
}
func (fakeProvider) CreateForwardRule(context.Context, json.RawMessage) (any, error) {
	return map[string]any{"created": true}, nil
}
func (fakeProvider) GetProbeInsights(context.Context) (any, error) {
	return []map[string]any{{"node": "HK-1", "ok": true}}, nil
}

func openMCPTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "mcp.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if err := EnsureSchema(context.Background(), db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return db
}

func postMCP(t *testing.T, handler http.Handler, token, sessionID, accept string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if sessionID != "" {
		req.Header.Set(HeaderSessionID, sessionID)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestMCPStreamableFlowScopesAndDisabledZeroOverhead(t *testing.T) {
	ctx := context.Background()
	db := openMCPTestDB(t)
	before := runtime.NumGoroutine()

	svc, err := NewService(Deps{DB: db, Provider: fakeProvider{}})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("expected zero background goroutines (before=%d after=%d)", before, after)
	}

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, func(h http.Handler) http.Handler { return h })

	// 1. Browser GET /mcp with Accept: text/html redirects to /mcp-center.
	browserReq := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	browserReq.Header.Set("Accept", "text/html")
	browserRec := httptest.NewRecorder()
	mux.ServeHTTP(browserRec, browserReq)
	if browserRec.Code != http.StatusFound || browserRec.Header().Get("Location") != "/mcp-center" {
		t.Fatalf("expected 302 redirect to /mcp-center, got %d %q", browserRec.Code, browserRec.Header().Get("Location"))
	}

	// 2. Disabled by default -> 503.
	rec := postMCP(t, mux, "ssk_dummy", "", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when MCP disabled, got %d", rec.Code)
	}

	// Enable MCP and issue read-only scoped token.
	en := true
	if _, err := svc.UpdateConfig(ctx, UpdateConfigRequest{Enabled: &en}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	tokResp, err := svc.CreateToken(ctx, CreateTokenRequest{
		Name:   "Read Only Agent",
		Scopes: []string{ScopeMCPConnect, ScopeServersRead, ScopeLedgerRead},
	})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if !strings.HasPrefix(tokResp.RawToken, "ssk_") {
		t.Fatalf("expected ssk_ token prefix, got %s", tokResp.RawToken)
	}

	// Verify only SHA-256 hash stored.
	var storedHash string
	if err := db.QueryRowContext(ctx, `SELECT token_hash FROM api_tokens WHERE id = ?`, tokResp.Token.ID).Scan(&storedHash); err != nil {
		t.Fatalf("query token_hash: %v", err)
	}
	if storedHash == tokResp.RawToken || storedHash != hashToken(tokResp.RawToken) {
		t.Fatalf("raw token leaked into DB")
	}

	// 3. Initialize -> gets Mcp-Session-Id.
	initRec := postMCP(t, mux, tokResp.RawToken, "", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	if initRec.Code != http.StatusOK {
		t.Fatalf("initialize expected 200, got %d: %s", initRec.Code, initRec.Body.String())
	}
	sessionID := initRec.Header().Get(HeaderSessionID)
	if sessionID == "" {
		t.Fatalf("expected Mcp-Session-Id header")
	}

	// 4. notifications/initialized -> 202.
	notifRec := postMCP(t, mux, tokResp.RawToken, sessionID, "", map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if notifRec.Code != http.StatusAccepted {
		t.Fatalf("notifications/initialized expected 202, got %d", notifRec.Code)
	}

	// 5. tools/list over SSE Accept header.
	listRec := postMCP(t, mux, tokResp.RawToken, sessionID, "text/event-stream", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(listRec.Body.String(), "list_servers") {
		t.Fatalf("unexpected tools/list SSE response: code=%d ct=%s body=%s", listRec.Code, listRec.Header().Get("Content-Type"), listRec.Body.String())
	}

	// 6. Authorized tool call (servers:read).
	okRec := postMCP(t, mux, tokResp.RawToken, sessionID, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params":  map[string]any{"name": "list_servers"},
	})
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), "HK-1") {
		t.Fatalf("expected HK-1 from list_servers, got %d: %s", okRec.Code, okRec.Body.String())
	}

	// 7. Unauthorized tool call (missing inbounds:write) -> JSON-RPC -32003.
	denyRec := postMCP(t, mux, tokResp.RawToken, sessionID, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params":  map[string]any{"name": "create_inbound", "arguments": map[string]any{"server_id": 1}},
	})
	var denyRPC rpcResponse
	if err := json.Unmarshal(denyRec.Body.Bytes(), &denyRPC); err != nil {
		t.Fatalf("decode denyRPC: %v", err)
	}
	if denyRPC.Error == nil || denyRPC.Error.Code != -32003 {
		t.Fatalf("expected -32003 scope denial, got %+v", denyRPC)
	}

	// 8. DELETE /mcp terminates session.
	delReq := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
	delReq.Header.Set("Authorization", "Bearer "+tokResp.RawToken)
	delReq.Header.Set(HeaderSessionID, sessionID)
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /mcp expected 204, got %d", delRec.Code)
	}

	// 9. Revoking token immediately blocks calls.
	if err := svc.RevokeToken(ctx, tokResp.Token.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	revRec := postMCP(t, mux, tokResp.RawToken, "", "", map[string]any{"jsonrpc": "2.0", "id": 5, "method": "ping"})
	if revRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after revoke, got %d", revRec.Code)
	}
}
