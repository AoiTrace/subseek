package handler

import (
	"context"
	"net/http"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/storage"
)

func TestRound15C404UpdateServerModeSwitchTriggersConfigChanged(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "r15_srv.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()
	db := repo.DB()
	_, _ = db.Exec(`INSERT INTO users (username, password_hash, role, created_at, updated_at) VALUES ('admin', 'h', 'admin', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)

	tokens := auth.NewTokenStore(time.Hour)
	adminTok, _, _ := tokens.Issue("admin")
	userRepo := &fakeUserRepo{users: map[string]auth.User{
		"admin": {Username: "admin", Role: "admin", IsActive: true},
	}}
	enc, err := agenthub.NewAESGCMEncryptor([]byte("r15-handler-key-123"))
	if err != nil {
		t.Fatal(err)
	}
	store := agenthub.NewSQLServerStore(db)
	hub, err := agenthub.NewHub(agenthub.HubOptions{Store: store, Encryptor: enc})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	var calledIDs []int64
	mux := http.NewServeMux()
	NewServerHandler(hub, store, enc, "http://127.0.0.1:8080").
		WithConfigChanged(func(_ context.Context, serverID int64) {
			calledIDs = append(calledIDs, serverID)
		}).
		RegisterRoutes(mux, tokens, userRepo)

	srv := &agenthub.ServerRecord{
		Name: "mode-switch", Host: "203.0.113.10", Role: agenthub.RoleFull, CommMode: agenthub.CommWS, XrayMode: agenthub.XrayEmbedded,
		TokenHash: agenthub.HashToken("r15-tok"), TokenPrefix: "r15", HMACSecretEnc: "enc",
	}
	if err := store.CreateServer(ctx, srv); err != nil {
		t.Fatal(err)
	}

	// Switch embedded -> external (both xray-capable): MUST trigger onConfigChanged.
	resp1 := doServerJSONReq(mux, http.MethodPut, "/api/servers/"+strconv.FormatInt(srv.ID, 10), adminTok, map[string]any{
		"name":      srv.Name,
		"host":      srv.Host,
		"role":      agenthub.RoleFull,
		"comm_mode": agenthub.CommWS,
		"xray_mode": agenthub.XrayExternal,
	})
	if resp1.Code != http.StatusOK {
		t.Fatalf("PUT embedded->external status=%d body=%s", resp1.Code, resp1.Body.String())
	}
	if len(calledIDs) != 1 || calledIDs[0] != srv.ID {
		t.Fatalf("C4-04 BUG: expected onConfigChanged called on embedded->external, got %v", calledIDs)
	}

	// Same mode (external -> external): must NOT re-trigger.
	resp2 := doServerJSONReq(mux, http.MethodPut, "/api/servers/"+strconv.FormatInt(srv.ID, 10), adminTok, map[string]any{
		"name":      srv.Name + "-renamed",
		"host":      srv.Host,
		"role":      agenthub.RoleFull,
		"comm_mode": agenthub.CommWS,
		"xray_mode": agenthub.XrayExternal,
	})
	if resp2.Code != http.StatusOK {
		t.Fatalf("PUT external->external status=%d body=%s", resp2.Code, resp2.Body.String())
	}
	if len(calledIDs) != 1 {
		t.Fatalf("expected onConfigChanged NOT called on unchanged mode, got %v", calledIDs)
	}

	// Switch external -> embedded: MUST trigger onConfigChanged again.
	resp3 := doServerJSONReq(mux, http.MethodPut, "/api/servers/"+strconv.FormatInt(srv.ID, 10), adminTok, map[string]any{
		"name":      srv.Name,
		"host":      srv.Host,
		"role":      agenthub.RoleFull,
		"comm_mode": agenthub.CommWS,
		"xray_mode": agenthub.XrayEmbedded,
	})
	if resp3.Code != http.StatusOK {
		t.Fatalf("PUT external->embedded status=%d body=%s", resp3.Code, resp3.Body.String())
	}
	if len(calledIDs) != 2 || calledIDs[1] != srv.ID {
		t.Fatalf("C4-04 BUG: expected onConfigChanged called on external->embedded, got %v", calledIDs)
	}
}
