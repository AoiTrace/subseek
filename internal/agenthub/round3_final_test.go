package agenthub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/gorilla/websocket"
)

func TestRound3REQ04HubCloseWaitsForSessionWorkers(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	entered := make(chan struct{})
	var workerExited atomic.Bool
	hub.OnHeartbeat(func(serverID int64, _ HeartbeatPayload) {
		if serverID == srv.ID {
			close(entered)
			time.Sleep(150 * time.Millisecond)
			workerExited.Store(true)
		}
	})

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "000000000000000000000000req04001"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	hbEnv, _ := json.Marshal(Envelope{
		ID:      "hb-req04",
		Type:    MsgAgentHeartbeat,
		Payload: json.RawMessage(`{"xray_running":false}`),
	})
	if err := conn.WriteMessage(websocket.TextMessage, hbEnv); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat worker never entered")
	}

	hub.Close()
	if !workerExited.Load() {
		t.Fatalf("REQ-04 BUG: Hub.Close() returned while wsInboundWorker was still running")
	}
}

func TestRound3REQ02AgentHubStoreNoDeadlockInsideSingleConnTx(t *testing.T) {
	ctx := context.Background()
	_, store, enc, _ := setupTestHub(t)
	srv, _, _ := seedServer(t, store, enc, RoleFull, CommWS)

	txCtxTimeout, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := store.db.BeginTx(txCtxTimeout, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	txCtx := storage.WithTx(txCtxTimeout, tx)

	if _, err := store.ListServerGroups(txCtx); err != nil {
		t.Fatalf("REQ-02 BUG: ListServerGroups failed inside MaxOpenConns(1) tx: %v", err)
	}
	if err := store.UpdateServerStatus(txCtx, srv.ID, StatusOnline, time.Now().UTC()); err != nil {
		t.Fatalf("REQ-02 BUG: UpdateServerStatus failed inside MaxOpenConns(1) tx: %v", err)
	}
}
