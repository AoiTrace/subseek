package agenthub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/gorilla/websocket"
)

// R3-02: RunInStatsTx must release statsMu strictly after tx.Commit() and BEFORE hooks.Run().
func TestRound3R02StatsMuReleasedBeforeCommitHooksRun(t *testing.T) {
	ctx := context.Background()
	_, store, enc, _ := setupTestHub(t)
	srv, _, _ := seedServer(t, store, enc, RoleFull, CommHTTP)

	hookStarted := make(chan struct{})
	reenterDone := make(chan error, 1)

	_, err := store.RunInStatsTx(ctx, srv.ID, "r3-02-rep-1", time.Now().Unix(), func(txCtx context.Context) error {
		storage.OnTxCommit(txCtx, func() {
			close(hookStarted)
			// If statsMu is still held during hooks.Run(), TryLock() will return false immediately!
			if store.statsMu.TryLock() {
				store.statsMu.Unlock()
				reenterDone <- nil
			} else {
				reenterDone <- errors.New("R3-02 BUG: statsMu is still held while hooks.Run() executes")
			}
		})
		return nil
	})
	if err != nil {
		t.Fatalf("RunInStatsTx: %v", err)
	}
	select {
	case <-hookStarted:
	case <-time.After(time.Second):
		t.Fatal("commit hook did not run")
	}
	if herr := <-reenterDone; herr != nil {
		t.Fatal(herr)
	}
}

// 8.2: Slow OnConfigSyncResult callbacks must NOT block wsReadPump from reading subsequent replies/frames.
func TestRound382SlowConfigSyncResultCallbackDoesNotBlockReadPump(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	cbEntered := make(chan struct{})
	releaseCB := make(chan struct{})
	var cbCount atomic.Int32
	hub.OnConfigSyncResult(func(serverID int64, res ConfigSyncResultPayload) {
		if serverID != srv.ID {
			return
		}
		if cbCount.Add(1) == 1 {
			close(cbEntered)
			<-releaseCB
		}
	})

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "00000000000000000000000000r38201"))
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer func() {
		close(releaseCB)
		_ = conn.Close()
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// Send first xray.config.sync_result that parks inside the slow callback.
	p1, _ := json.Marshal(ConfigSyncResultPayload{OK: true, Version: 1, Applied: 1})
	raw1, _ := json.Marshal(Envelope{ID: "res-1", Type: MsgXrayConfigSyncResult, Payload: p1})
	if err := conn.WriteMessage(websocket.TextMessage, raw1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cbEntered:
	case <-time.After(time.Second):
		t.Fatal("slow callback never entered")
	}

	// While callback 1 is blocked, wsReadPump MUST still read and deliver RPC reply for RequestCommand!
	var writeMu sync.Mutex
	scanDone := make(chan error, 1)
	go func() {
		_, err := hub.ScanXrayInbounds(context.Background(), srv.ID, false, 400*time.Millisecond)
		scanDone <- err
	}()

	// Read the xray.inbounds.scan command and reply promptly.
	_ = conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	_, data, rerr := conn.ReadMessage()
	if rerr != nil {
		t.Fatalf("agent failed to read scan request: %v", rerr)
	}
	var scanReq Envelope
	if err := json.Unmarshal(data, &scanReq); err != nil {
		t.Fatal(err)
	}
	respPayload, _ := json.Marshal(ScanResultPayload{Inbounds: []ScannedInbound{}})
	respEnv, _ := json.Marshal(Envelope{ID: "scan-resp-1", Type: MsgXrayInboundsScanResp, ReplyTo: scanReq.ID, Payload: respPayload})
	writeMu.Lock()
	_ = conn.WriteMessage(websocket.TextMessage, respEnv)
	writeMu.Unlock()

	if err := <-scanDone; err != nil {
		t.Fatalf("8.2 BUG: slow OnConfigSyncResult callback blocked wsReadPump! scan err=%v", err)
	}
}

// R3-06: HandlePullConfig must prune queued ratelimit.push commands with version <= snapshot.Version
// when resp.RateLimits.ReplaceAll == true.
func TestRound3R06PullPrunesStaleQueuedRateLimitPush(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommPull)

	hub.SetPullConfigProvider(func(_ context.Context, serverID int64, clientVersion int64) (*PullConfigResponse, error) {
		return &PullConfigResponse{
			UpToDate: true,
			Version:  5,
			Role:     RoleFull,
			XrayMode: XrayEmbedded,
			RateLimits: &RateLimitPushPayload{
				Version:    10,
				ReplaceAll: true,
				Users:      []UserRateLimit{},
			},
		}, nil
	})

	if _, err := hub.PushRateLimits(ctx, srv.ID, RateLimitPushPayload{Version: 9}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.PushRateLimits(ctx, srv.ID, RateLimitPushPayload{Version: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.PushRateLimits(ctx, srv.ID, RateLimitPushPayload{Version: 11}); err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=5", nil)
	req.Header = signHeaders(rawTok, secret, http.MethodGet, "/api/agent/config", nil, time.Now(), "00000000000000000000000000r30601")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out PullConfigResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.PendingCommands) != 1 {
		t.Fatalf("R3-06 BUG: expected only ratelimit.push v11 remaining, got %d: %+v", len(out.PendingCommands), out.PendingCommands)
	}
	var p RateLimitPushPayload
	_ = json.Unmarshal(out.PendingCommands[0].Payload, &p)
	if p.Version != 11 {
		t.Fatalf("R3-06 BUG: expected remaining ratelimit.push v11, got v%d", p.Version)
	}
}

// C3-06: SyncXrayConfigConfirmed must NOT backfill missing res.Version with req.Version.
func TestRound3C306SyncXrayConfigConfirmedRejectsMissingVersion(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "00000000000000000000000000c30601"))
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
		// Reply OK=true with MISSING Version (0)!
		raw, _ := json.Marshal(ConfigSyncResultPayload{OK: true, Version: 0, Applied: 1})
		reply, _ := json.Marshal(Envelope{ID: "r-" + env.ID, Type: MsgXrayConfigSyncResult, ReplyTo: env.ID, Payload: raw})
		_ = conn.WriteMessage(websocket.TextMessage, reply)
	}()

	res, err := hub.SyncXrayConfigConfirmed(ctx, srv.ID, ConfigSyncPayload{
		Mode:    "delta",
		Version: 7,
		Delta:   &ConfigDelta{},
	}, time.Second)
	<-done
	if !errors.Is(err, ErrAgentSyncRejected) {
		t.Fatalf("C3-06 BUG: expected ErrAgentSyncRejected when agent omits version, got res=%+v err=%v", res, err)
	}
}

func TestRound3DirtySyncServersOutboxAndForwardRevision(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	// Transactional mark rolls back cleanly when enclosing tx fails.
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkServerDirty(storage.WithTx(ctx, tx), srv.ID, "forward", "rollback-test"); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	_ = tx.Rollback()
	if list, err := store.ListDirtyServers(ctx, "forward"); err != nil || len(list) != 0 {
		t.Fatalf("expected rolled-back dirty mark absent, got %+v err=%v", list, err)
	}

	// Commit dirty mark, then bump it; clearing with older maxUpdatedAt must NOT delete newer mark.
	if err := store.MarkServerDirty(ctx, srv.ID, "forward", "first"); err != nil {
		t.Fatal(err)
	}
	list1, err := store.ListDirtyServers(ctx, "forward")
	if err != nil || len(list1) != 1 || list1[0].Reason != "first" {
		t.Fatalf("unexpected list1: %+v err=%v", list1, err)
	}
	if err := store.MarkServerDirty(ctx, srv.ID, "forward", "second"); err != nil {
		t.Fatal(err)
	}
	if err := store.ClearServerDirty(ctx, srv.ID, "forward", list1[0].UpdatedAt); err != nil {
		t.Fatal(err)
	}
	list2, err := store.ListDirtyServers(ctx, "forward")
	if err != nil || len(list2) != 1 || list2[0].Reason != "second" {
		t.Fatalf("stale ClearServerDirty deleted newer mark! list2=%+v err=%v", list2, err)
	}
	if err := store.ClearServerDirty(ctx, srv.ID, "forward", list2[0].UpdatedAt); err != nil {
		t.Fatal(err)
	}
	if list3, err := store.ListDirtyServers(ctx, "forward"); err != nil || len(list3) != 0 {
		t.Fatalf("expected dirty mark cleared, got %+v err=%v", list3, err)
	}

	// ForwardTrafficDelta.Revision lossless JSON round-trip.
	rawDelta, err := json.Marshal(ForwardTrafficDelta{RuleID: "r1", Revision: 7, UpBytes: 100, DownBytes: 200})
	if err != nil {
		t.Fatal(err)
	}
	var decoded ForwardTrafficDelta
	if err := json.Unmarshal(rawDelta, &decoded); err != nil || decoded.Revision != 7 {
		t.Fatalf("ForwardTrafficDelta.Revision lost in JSON round-trip: %+v err=%v", decoded, err)
	}

	// SyncXrayConfigConfirmedWithMeta preserves OpID and populates ReplyTo/OpID in callback.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "00000000000000000000000000meta01"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	gotOp := make(chan ConfigSyncResultPayload, 1)
	hub.OnConfigSyncResult(func(serverID int64, res ConfigSyncResultPayload) {
		if serverID == srv.ID {
			gotOp <- res
		}
	})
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
		var req ConfigSyncPayload
		_ = json.Unmarshal(env.Payload, &req)
		raw, _ := json.Marshal(ConfigSyncResultPayload{OK: true, Version: req.Version, Applied: 1})
		reply, _ := json.Marshal(Envelope{ID: "r-" + env.ID, Type: MsgXrayConfigSyncResult, ReplyTo: env.ID, Payload: raw})
		_ = conn.WriteMessage(websocket.TextMessage, reply)
	}()

	opID, ver, res, err := hub.SyncXrayConfigConfirmedWithMeta(ctx, srv.ID, ConfigSyncPayload{
		Mode: "delta", Version: 12, Delta: &ConfigDelta{},
	}, time.Second)
	<-done
	if err != nil || opID == "" || ver != 12 || res == nil || res.OpID != opID || res.ReplyTo != opID {
		t.Fatalf("unexpected SyncXrayConfigConfirmedWithMeta result: opID=%q ver=%d res=%+v err=%v", opID, ver, res, err)
	}
	select {
	case cbRes := <-gotOp:
		if cbRes.OpID != opID || cbRes.ReplyTo != opID {
			t.Fatalf("callback missing OpID/ReplyTo: got %+v want %q", cbRes, opID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for async OnConfigSyncResult callback")
	}
}
