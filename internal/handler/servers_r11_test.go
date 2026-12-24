package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

type failingInboundSyncer struct {
	syncErr      error
	removeErr    error
	reconcileErr error
	reconciled   int
}

func (f *failingInboundSyncer) SyncInbound(context.Context, int64) error        { return f.syncErr }
func (f *failingInboundSyncer) RemoveInboundNodes(context.Context, int64) error { return f.removeErr }
func (f *failingInboundSyncer) ReconcileAll(context.Context) error {
	f.reconciled++
	return f.reconcileErr
}

type failingExitSyncer struct {
	syncErr   error
	removeErr error
}

func (f *failingExitSyncer) SyncRoutedExitNode(context.Context, int64) error   { return f.syncErr }
func (f *failingExitSyncer) RemoveRoutedExitNode(context.Context, int64) error { return f.removeErr }

func TestNodeSyncErrorSurfacedAndReconcileEndpoint(t *testing.T) {
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "r11h.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()
	db := repo.DB()
	_, _ = db.Exec(`
		INSERT INTO users (username, password_hash, role, created_at, updated_at) VALUES
			('admin', 'h', 'admin', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('alice', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
		INSERT INTO packages (id, name, allow_routed_exit, max_routed_exits) VALUES (1, 'Pro', 1, 2);
		INSERT INTO user_packages (id, username, package_id, credential_email, credential_uuid, credential_secret, status)
		VALUES (100, 'alice', 1, 'p100-alice', 'cccccccc-cccc-4ccc-8ccc-cccccccccccc', 'alice-secret', 'active');
	`)
	tokens := auth.NewTokenStore(time.Hour)
	adminTok, _, _ := tokens.Issue("admin")
	aliceTok, _, _ := tokens.Issue("alice")
	userRepo := &fakeUserRepo{users: map[string]auth.User{
		"admin": {Username: "admin", Role: "admin", IsActive: true},
		"alice": {Username: "alice", Role: "user", IsActive: true},
	}}
	enc, _ := agenthub.NewAESGCMEncryptor([]byte("r11-handler-key-123"))
	srvStore := agenthub.NewSQLServerStore(db)
	srv := &agenthub.ServerRecord{
		Name: "US-1", Host: "us.example.com", Region: "US",
		TokenHash: agenthub.HashToken("tok"), TokenPrefix: "tok", HMACSecretEnc: "enc",
	}
	_ = srvStore.CreateServer(context.Background(), srv)
	inbStore := xraywizard.NewSQLInboundStore(db)
	exitStore := xraywizard.NewSQLUserExitStore(db, enc)

	inbSyncer := &failingInboundSyncer{
		syncErr:   errors.New("sync boom"),
		removeErr: errors.New("remove boom"),
	}
	exitSyncer := &failingExitSyncer{
		syncErr:   errors.New("exit sync boom"),
		removeErr: errors.New("exit remove boom"),
	}

	mux := http.NewServeMux()
	NewXrayInboundHandler(inbStore, exitStore, nil).
		WithNodeSyncer(inbSyncer).
		RegisterRoutes(mux, tokens, userRepo)
	NewUserExitHandler(exitStore, NewSQLUserExitQuotaChecker(db), NewSQLKnownUsersLister(db), agenthub.SSRFOptions{SkipDNSLookup: true}).
		WithNodeSyncer(exitSyncer).
		RegisterRoutes(mux, tokens, userRepo)

	crInb := doServerJSONReq(mux, "POST", "/api/xray/inbounds", adminTok, map[string]any{
		"server_id": srv.ID,
		"build":     map[string]any{"tag": "v1", "protocol": "vless", "transport": "raw", "security": "tls", "port": 443},
	})
	if crInb.Code != http.StatusCreated {
		t.Fatalf("create inbound: %d %s", crInb.Code, crInb.Body.String())
	}
	var crOut map[string]any
	_ = json.Unmarshal(crInb.Body.Bytes(), &crOut)
	if crOut["node_sync_error"] != "sync boom" {
		t.Fatalf("expected node_sync_error on inbound create, got %+v", crOut)
	}

	recResp := doServerJSONReq(mux, "POST", "/api/xray/inbounds/reconcile-nodes", adminTok, nil)
	if recResp.Code != http.StatusOK || inbSyncer.reconciled != 1 {
		t.Fatalf("expected reconcile-nodes 200 and called once, got %d count=%d body=%s", recResp.Code, inbSyncer.reconciled, recResp.Body.String())
	}

	exResp := doServerJSONReq(mux, "POST", "/api/user/routed-exits", aliceTok, map[string]any{
		"server_id": srv.ID, "exit_type": "server_landing", "name": "alice-exit",
	})
	if exResp.Code != http.StatusCreated {
		t.Fatalf("create user routed exit: %d %s", exResp.Code, exResp.Body.String())
	}
	var exOut map[string]any
	_ = json.Unmarshal(exResp.Body.Bytes(), &exOut)
	if exOut["node_sync_error"] != "exit sync boom" {
		t.Fatalf("expected node_sync_error on routed exit create, got %+v", exOut)
	}
	// Existing UserExitRecord fields must remain top-level.
	if exOut["outbound_tag"] == nil || exOut["name"] != "alice-exit" {
		t.Fatalf("user exit response shape broken: %+v", exOut)
	}
}
