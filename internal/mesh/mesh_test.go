package mesh

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type stubEnc struct{}

func (stubEnc) Encrypt(s string) (string, error) {
	return base64.StdEncoding.EncodeToString([]byte(s)), nil
}
func (stubEnc) Decrypt(s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	return string(b), err
}

func openMeshTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "mesh.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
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

func TestMeshDisabledByDefaultZeroOverhead(t *testing.T) {
	ctx := context.Background()
	db := openMeshTestDB(t)
	before := runtime.NumGoroutine()

	svc, err := NewService(Deps{
		DB:        db,
		Encryptor: stubEnc{},
		DataDir:   t.TempDir(),
		LookPath:  func(string) (string, error) { return "", errors.New("not found") },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	st := svc.Status(ctx)
	if st.Enabled || st.Mode != "disabled" || st.SupervisorOn || st.BinaryFound {
		t.Fatalf("unexpected default status: %+v", st)
	}
	if _, err := svc.GetDERPMap(ctx); err != ErrDERPDisabled {
		t.Fatalf("expected ErrDERPDisabled when off, got %v", err)
	}
	if _, err := svc.Start(ctx); err != ErrDisabled {
		t.Fatalf("expected ErrDisabled when starting while disabled, got %v", err)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("expected zero goroutines when disabled (before=%d after=%d)", before, after)
	}
}

func TestMeshLifecycleKeysNodesACLAndDERP(t *testing.T) {
	ctx := context.Background()
	db := openMeshTestDB(t)
	svc, err := NewService(Deps{
		DB:        db,
		Encryptor: stubEnc{},
		DataDir:   t.TempDir(),
		LookPath:  func(string) (string, error) { return "", errors.New("missing") },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	en := true
	derpEn := true
	srvURL := "https://mesh.example.com"
	host := "derp.example.com"
	apiKey := "hs-secret-api-key"
	cfg, err := svc.UpdateConfig(ctx, UpdateConfigRequest{
		Enabled:        &en,
		DERPEnabled:    &derpEn,
		ServerURL:      &srvURL,
		DERPHostname:   &host,
		ExternalAPIKey: &apiKey,
	})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if !cfg.Enabled || !cfg.DERPEnabled || !cfg.HasExternalAPIKey {
		t.Fatalf("unexpected updated config: %+v", cfg)
	}

	st, err := svc.Start(ctx)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !st.SupervisorOn || st.Mode != "derp_only" {
		t.Fatalf("unexpected active status: %+v", st)
	}

	// Verify DERP map HTTP endpoint.
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, func(h http.Handler) http.Handler { return h })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/public/mesh/derp.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 DERP map, got %d", rec.Code)
	}
	var dm DERPMap
	if err := json.Unmarshal(rec.Body.Bytes(), &dm); err != nil {
		t.Fatalf("decode DERP map: %v", err)
	}
	reg := dm.Regions["900"]
	if reg.RegionID != 900 || len(reg.Nodes) != 1 || reg.Nodes[0].HostName != "derp.example.com" {
		t.Fatalf("unexpected DERP map: %+v", dm)
	}

	// Pre-Auth Key stored as SHA-256 only.
	keyResp, err := svc.CreatePreAuthKey(ctx, CreatePreAuthKeyRequest{
		Label:       "Edge Nodes",
		UserName:    "ops",
		Reusable:    true,
		Tags:        []string{"tag:agent"},
		ExpiryHours: 24,
	})
	if err != nil {
		t.Fatalf("CreatePreAuthKey: %v", err)
	}
	if !strings.HasPrefix(keyResp.RawKey, "hskey_") {
		t.Fatalf("unexpected raw key: %s", keyResp.RawKey)
	}
	var storedHash string
	if err := db.QueryRowContext(ctx, `SELECT key_hash FROM mesh_preauth_keys WHERE id = ?`, keyResp.Key.ID).Scan(&storedHash); err != nil {
		t.Fatalf("query key_hash: %v", err)
	}
	if storedHash == keyResp.RawKey {
		t.Fatalf("raw pre-auth key must not be persisted")
	}

	// Node CRUD + approve + expire.
	n, err := svc.CreateNode(ctx, UpsertNodeRequest{
		Name:   "agent-jp-1",
		IPv4:   "100.64.0.12",
		Routes: []string{"10.10.0.0/24"},
		Tags:   []string{"tag:agent"},
		Online: true,
	})
	if err != nil {
		t.Fatalf("CreateNode: %v", err)
	}
	n, err = svc.ApproveNode(ctx, n.ID, nil)
	if err != nil || !n.Approved || len(n.ApprovedRoutes) != 1 {
		t.Fatalf("ApproveNode failed: %+v err=%v", n, err)
	}
	n, err = svc.ExpireNode(ctx, n.ID)
	if err != nil || !n.Expired || n.Online {
		t.Fatalf("ExpireNode failed: %+v err=%v", n, err)
	}

	// ACL validation.
	if res := ValidateACLPolicy(`{"acls":[{"action":"deny","src":["*"],"dst":["*:*"]}]}`); res.Valid {
		t.Fatalf("expected invalid ACL action rejected")
	}
	if _, err := svc.UpdateACL(ctx, `{"acls":[{"action":"accept","src":["tag:agent"],"dst":["tag:exit:443"]}]}`); err != nil {
		t.Fatalf("UpdateACL valid: %v", err)
	}

	// Join command quoting.
	cmd := BuildJoinCommand(srvURL, JoinCommandRequest{
		AuthKey:       "hskey_abc'def",
		Hostname:      "hk-node",
		AdvertiseTags: []string{"agent"},
		AcceptRoutes:  true,
	})
	if !strings.Contains(cmd, "--login-server='https://mesh.example.com'") || !strings.Contains(cmd, "tag:agent") {
		t.Fatalf("unexpected join command: %s", cmd)
	}

	// Disable and confirm supervisor exits cleanly.
	dis := false
	_, _ = svc.UpdateConfig(ctx, UpdateConfigRequest{Enabled: &dis})
	time.Sleep(10 * time.Millisecond)
	if svc.Status(ctx).SupervisorOn {
		t.Fatalf("expected supervisor stopped after disabling")
	}
}
