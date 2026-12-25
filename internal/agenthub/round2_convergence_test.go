package agenthub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestRound2CA1C03CompiledSnapshotsPersistAndTrim(t *testing.T) {
	ctx := context.Background()
	_, store, enc, _ := setupTestHub(t)
	srv, _, _ := seedServer(t, store, enc, RoleFull, CommPull)

	wantV1 := srv.ConfigVersion + 1
	v1, changed, err := store.EnsureFullConfigVersionWithSnapshot(ctx, srv.ID, "hash-1", 10)
	if err != nil || !changed || v1 != wantV1 {
		t.Fatalf("EnsureFullConfigVersionWithSnapshot v1: ver=%d want=%d changed=%v err=%v", v1, wantV1, changed, err)
	}
	// Repeating same hash with higher snapshotSeq must refresh snapshot_seq without bumping version.
	v1b, changed2, err := store.EnsureFullConfigVersionWithSnapshot(ctx, srv.ID, "hash-1", 25)
	if err != nil || changed2 || v1b != v1 {
		t.Fatalf("repeat same hash: ver=%d changed=%v err=%v", v1b, changed2, err)
	}
	// Simulate master restart with a brand new SQLServerStore on the same *sql.DB.
	restartedStore := NewSQLServerStore(store.db)
	gotHash, gotSeq, found, err := restartedStore.LookupCompiledSnapshot(ctx, srv.ID, v1)
	if err != nil || !found || gotHash != "hash-1" || gotSeq != 25 {
		t.Fatalf("CA1-C03 BUG: LookupCompiledSnapshot after restart got hash=%q seq=%d found=%v err=%v", gotHash, gotSeq, found, err)
	}

	// Write 69 more distinct versions (70 total) and verify automatic trimming keeps only the latest 64.
	var lastVer int64
	for i := 2; i <= 70; i++ {
		v, _, err := restartedStore.EnsureFullConfigVersionWithSnapshot(ctx, srv.ID, fmt.Sprintf("hash-%d", i), int64(i))
		if err != nil {
			t.Fatal(err)
		}
		lastVer = v
	}
	_, _, oldFound, err := restartedStore.LookupCompiledSnapshot(ctx, srv.ID, v1)
	if err != nil || oldFound {
		t.Fatalf("expected version %d trimmed after 70 snapshots, found=%v err=%v", v1, oldFound, err)
	}
	h70, s70, found70, err := restartedStore.LookupCompiledSnapshot(ctx, srv.ID, lastVer)
	if err != nil || !found70 || h70 != "hash-70" || s70 != 70 {
		t.Fatalf("expected version %d retained, got hash=%q seq=%d found=%v err=%v", lastVer, h70, s70, found70, err)
	}
}

func TestRound2M2SyncXrayConfigConfirmedRejectsEmptyFullConfigHash(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "000000000000000000000000000m2001"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, data, rerr := conn.ReadMessage()
		if rerr != nil {
			return
		}
		var env Envelope
		if json.Unmarshal(data, &env) != nil {
			return
		}
		// Reply OK=true with matching version but EMPTY ConfigHash!
		raw, _ := json.Marshal(ConfigSyncResultPayload{OK: true, Version: 3, ConfigHash: ""})
		reply, _ := json.Marshal(Envelope{ID: "r-" + env.ID, Type: MsgXrayConfigSyncResult, ReplyTo: env.ID, Payload: raw})
		_ = conn.WriteMessage(websocket.TextMessage, reply)
	}()

	_, _, res, err := hub.SyncXrayConfigConfirmedWithMeta(ctx, srv.ID, ConfigSyncPayload{
		Mode:       "full",
		Version:    3,
		ConfigHash: "expected-full-hash",
		FullConfig: json.RawMessage(`{"inbounds":[]}`),
	}, time.Second)
	<-done
	if !errors.Is(err, ErrAgentSyncRejected) {
		t.Fatalf("M2 BUG: expected ErrAgentSyncRejected on empty full ConfigHash ACK, got res=%+v err=%v", res, err)
	}
}

func TestRound2CA1R05SlowTunnelAndForwardCallbacksDoNotBlockReadPump(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	tunnelEntered := make(chan struct{})
	release := make(chan struct{})
	var tCount atomic.Int32
	hub.OnTunnelSyncResult(func(serverID int64, _ json.RawMessage) {
		if serverID == srv.ID && tCount.Add(1) == 1 {
			close(tunnelEntered)
			<-release
		}
	})
	hub.OnForwardStatus(func(serverID int64, _ ForwardStatusPayload) {
		if serverID == srv.ID {
			<-release
		}
	})

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "00000000000000000000000000r05001"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		close(release)
		_ = conn.Close()
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	rawTunnel, _ := json.Marshal(Envelope{ID: "tun-1", Type: MsgTunnelSyncResult, Payload: json.RawMessage(`{"ok":true}`)})
	if err := conn.WriteMessage(websocket.TextMessage, rawTunnel); err != nil {
		t.Fatal(err)
	}
	select {
	case <-tunnelEntered:
	case <-time.After(time.Second):
		t.Fatal("OnTunnelSyncResult never entered")
	}

	rawFwd, _ := json.Marshal(Envelope{ID: "fwd-1", Type: MsgForwardStatus, Payload: json.RawMessage(`{"engine":"nftables"}`)})
	if err := conn.WriteMessage(websocket.TextMessage, rawFwd); err != nil {
		t.Fatal(err)
	}

	// While both tunnel & forward callbacks are blocked, wsReadPump MUST still deliver RPC reply!
	var writeMu sync.Mutex
	scanDone := make(chan error, 1)
	go func() {
		_, err := hub.ScanXrayInbounds(context.Background(), srv.ID, false, 400*time.Millisecond)
		scanDone <- err
	}()

	_ = conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	_, data, rerr := conn.ReadMessage()
	if rerr != nil {
		t.Fatalf("agent failed to read scan request: %v", rerr)
	}
	var scanReq Envelope
	_ = json.Unmarshal(data, &scanReq)
	respPayload, _ := json.Marshal(ScanResultPayload{Inbounds: []ScannedInbound{}})
	respEnv, _ := json.Marshal(Envelope{ID: "scan-resp-r05", Type: MsgXrayInboundsScanResp, ReplyTo: scanReq.ID, Payload: respPayload})
	writeMu.Lock()
	_ = conn.WriteMessage(websocket.TextMessage, respEnv)
	writeMu.Unlock()

	if err := <-scanDone; err != nil {
		t.Fatalf("CA1-R05 BUG: slow tunnel/forward callback blocked wsReadPump! err=%v", err)
	}
}
