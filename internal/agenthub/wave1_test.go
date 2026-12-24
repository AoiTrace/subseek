package agenthub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWave1C04UnifiedPersistentConfigVersions(t *testing.T) {
	ctx := context.Background()
	_, store, enc, _ := setupTestHub(t)
	srv, _, _ := seedServer(t, store, enc, RoleFull, CommWS)

	// Start from config_version = 3 (seeded by seedServer).
	v1, changed, err := store.EnsureFullConfigVersion(ctx, srv.ID, "hash-a")
	if err != nil {
		t.Fatalf("EnsureFullConfigVersion(hash-a): %v", err)
	}
	if !changed || v1 != 4 {
		t.Fatalf("expected (4, true), got (%d, %v)", v1, changed)
	}

	// Same hash must NOT increment version.
	v2, changed, err := store.EnsureFullConfigVersion(ctx, srv.ID, "hash-a")
	if err != nil {
		t.Fatalf("EnsureFullConfigVersion(hash-a repeat): %v", err)
	}
	if changed || v2 != 4 {
		t.Fatalf("expected (4, false), got (%d, %v)", v2, changed)
	}

	// Delta sync shares the EXACT SAME monotonic sequence (4 -> 5), not UnixMilli!
	base, next, err := store.NextDeltaConfigVersion(ctx, srv.ID)
	if err != nil {
		t.Fatalf("NextDeltaConfigVersion: %v", err)
	}
	if base != 4 || next != 5 {
		t.Fatalf("expected (base=4, next=5), got (%d, %d)", base, next)
	}

	// Because delta dirtied last_config_hash, full sync with old hash-a must increment (5 -> 6).
	v3, changed, err := store.EnsureFullConfigVersion(ctx, srv.ID, "hash-a")
	if err != nil {
		t.Fatalf("EnsureFullConfigVersion after delta: %v", err)
	}
	if !changed || v3 != 6 {
		t.Fatalf("expected (6, true) after delta dirtied hash, got (%d, %v)", v3, changed)
	}

	got, err := store.GetServerByID(ctx, srv.ID)
	if err != nil {
		t.Fatalf("GetServerByID: %v", err)
	}
	if got.ConfigVersion != 6 || got.LastConfigHash != "hash-a" {
		t.Fatalf("unexpected persisted server state: ver=%d hash=%q", got.ConfigVersion, got.LastConfigHash)
	}
}

func TestWave1C05SyncXrayConfigConfirmed(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	// 1. Offline server -> queued, ErrSyncQueuedOffline.
	if hub.HasActiveWSSession(srv.ID) {
		t.Fatalf("expected server offline initially")
	}
	res, err := hub.SyncXrayConfigConfirmed(ctx, srv.ID, ConfigSyncPayload{
		Mode: "delta",
		Delta: &ConfigDelta{
			RemoveUsers: []RemoveUserDelta{{InboundTag: "vless-1", Email: "p1-alice"}},
		},
	}, time.Second)
	if !errors.Is(err, ErrSyncQueuedOffline) || res != nil {
		t.Fatalf("expected (nil, ErrSyncQueuedOffline), got (%+v, %v)", res, err)
	}

	// Connect WS agent.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	headers := signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "0000000000000000000000000000c051")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	// Wait until session is registered.
	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !hub.HasActiveWSSession(srv.ID) {
		t.Fatalf("expected active WS session")
	}

	// Track config sync result callbacks.
	var cbMu sync.Mutex
	var cbResults []ConfigSyncResultPayload
	hub.OnConfigSyncResult(func(serverID int64, r ConfigSyncResultPayload) {
		if serverID == srv.ID {
			cbMu.Lock()
			cbResults = append(cbResults, r)
			cbMu.Unlock()
		}
	})

	// Drain the command that was queued while offline (ver 4) before testing online RPC replies.
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	queuedData := make([]byte, 0)
	_, queuedData, err = conn.ReadMessage()
	if err != nil {
		t.Fatalf("expected queued offline xray.config.sync flushed on reconnect: %v", err)
	}
	var queuedEnv Envelope
	if err := json.Unmarshal(queuedData, &queuedEnv); err != nil || queuedEnv.Type != MsgXrayConfigSync {
		t.Fatalf("expected queued %s on reconnect, got %s (err=%v)", MsgXrayConfigSync, queuedEnv.Type, err)
	}
	_ = conn.SetReadDeadline(time.Time{})

	// Responder goroutine: first online RPC reply OK:false/NeedFullSync:true, second reply OK:true.
	var writeMu sync.Mutex
	var replyCount atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, data, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(data, &env) != nil || env.Type != MsgXrayConfigSync {
				continue
			}
			var req ConfigSyncPayload
			_ = json.Unmarshal(env.Payload, &req)
			n := replyCount.Add(1)
			var payload ConfigSyncResultPayload
			if n == 1 {
				payload = ConfigSyncResultPayload{OK: false, Version: req.Version, NeedFullSync: true, Error: "inbound missing"}
			} else {
				payload = ConfigSyncResultPayload{OK: true, Version: req.Version, Applied: 1, ConfigHash: req.ConfigHash}
			}
			raw, _ := json.Marshal(payload)
			reply := Envelope{ID: "r-" + env.ID, Type: MsgXrayConfigSyncResult, ReplyTo: env.ID, Payload: raw}
			rb, _ := json.Marshal(reply)
			writeMu.Lock()
			_ = conn.WriteMessage(websocket.TextMessage, rb)
			writeMu.Unlock()
		}
	}()

	// 2. Rejected sync preserves NeedFullSync and returns ErrAgentSyncRejected.
	res, err = hub.SyncXrayConfigConfirmed(ctx, srv.ID, ConfigSyncPayload{
		Mode: "delta",
		Delta: &ConfigDelta{
			RemoveUsers: []RemoveUserDelta{{InboundTag: "vless-1", Email: "p1-alice"}},
		},
	}, 2*time.Second)
	if !errors.Is(err, ErrAgentSyncRejected) || res == nil || !res.NeedFullSync {
		t.Fatalf("expected ErrAgentSyncRejected with NeedFullSync=true, got (%+v, %v)", res, err)
	}

	// 3. Accepted sync succeeds and triggers OnConfigSyncResult once.
	res, err = hub.SyncXrayConfigConfirmed(ctx, srv.ID, ConfigSyncPayload{
		Mode:       "full",
		ConfigHash: "hash-full-1",
		FullConfig: json.RawMessage(`{}`),
	}, 2*time.Second)
	if err != nil || res == nil || !res.OK || res.Applied != 1 {
		t.Fatalf("expected confirmed OK result, got (%+v, %v)", res, err)
	}

	// 4. Heartbeat with XrayRunning=true & ConfigVersion>0 also triggers callback.
	hbPayload, _ := json.Marshal(HeartbeatPayload{XrayRunning: true, ConfigVersion: 42, ConfigHash: "hb-hash"})
	hbEnv, _ := json.Marshal(Envelope{ID: "hb-1", Type: MsgAgentHeartbeat, Payload: hbPayload})
	writeMu.Lock()
	_ = conn.WriteMessage(websocket.TextMessage, hbEnv)
	writeMu.Unlock()

	time.Sleep(100 * time.Millisecond)
	cbMu.Lock()
	gotCBs := append([]ConfigSyncResultPayload(nil), cbResults...)
	cbMu.Unlock()
	if len(gotCBs) < 3 {
		t.Fatalf("expected >=3 config sync result callbacks (reject, ok, heartbeat), got %+v", gotCBs)
	}
	if !gotCBs[len(gotCBs)-1].OK || gotCBs[len(gotCBs)-1].Version != 42 {
		t.Fatalf("expected final callback from heartbeat ver=42, got %+v", gotCBs[len(gotCBs)-1])
	}
}

func TestWave1C07IdempotentStatsReportAndAck(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	var statsCalls atomic.Int32
	hub.OnStatsReport(func(serverID int64, rep StatsReportPayload) {
		if serverID == srv.ID {
			statsCalls.Add(1)
		}
	})

	// Test over HTTP /api/agent/report (same idempotency path).
	rep := StatsReportPayload{
		ReportID:    "rep-001",
		WindowStart: 1000,
		WindowEnd:   1010,
		UserDeltas:  []UserTrafficDelta{{Email: "p1-alice", UpBytes: 100, DownBytes: 200}},
	}
	repJSON, _ := json.Marshal(rep)
	envJSON, _ := json.Marshal(Envelope{ID: "env-1", Type: MsgStatsReport, Payload: repJSON})

	sendReport := func(nonce string) map[string]any {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/report", bytes.NewReader(envJSON))
		req.Header = signHeaders(rawTok, secret, http.MethodPost, "/api/agent/report", envJSON, time.Now(), nonce)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post report: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unexpected status: %d", resp.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}

	out1 := sendReport("0000000000000000000000000000c071")
	out2 := sendReport("0000000000000000000000000000c072")

	if got := statsCalls.Load(); got != 1 {
		t.Fatalf("expected stats callback invoked exactly once on duplicate report_id, got %d", got)
	}
	latest, err := store.GetServerByID(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.TrafficUsedUp != 100 || latest.TrafficUsedDown != 200 {
		t.Fatalf("expected zero double-charging (100/200), got %d/%d", latest.TrafficUsedUp, latest.TrafficUsedDown)
	}

	for idx, out := range []map[string]any{out1, out2} {
		acksRaw, ok := out["acks"].([]any)
		if !ok || len(acksRaw) != 1 {
			t.Fatalf("report #%d missing stats.report_ack in acks: %+v", idx+1, out)
		}
		ackBytes, _ := json.Marshal(acksRaw[0])
		var ackEnv Envelope
		_ = json.Unmarshal(ackBytes, &ackEnv)
		if ackEnv.Type != MsgStatsReportAck {
			t.Fatalf("report #%d expected type %s, got %s", idx+1, MsgStatsReportAck, ackEnv.Type)
		}
		var ackPayload StatsReportAckPayload
		_ = json.Unmarshal(ackEnv.Payload, &ackPayload)
		if !ackPayload.OK || ackPayload.ReportID != "rep-001" {
			t.Fatalf("report #%d unexpected ack payload: %+v", idx+1, ackPayload)
		}
	}

	// Test over WS as well.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "0000000000000000000000000000c073"))
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	rep2 := StatsReportPayload{
		ReportID:   "rep-ws-002",
		UserDeltas: []UserTrafficDelta{{Email: "p1-alice", UpBytes: 50, DownBytes: 75}},
	}
	rep2JSON, _ := json.Marshal(rep2)
	wsEnvJSON, _ := json.Marshal(Envelope{ID: "ws-env-2", Type: MsgStatsReport, Payload: rep2JSON})

	for i := 0; i < 2; i++ {
		if err := conn.WriteMessage(websocket.TextMessage, wsEnvJSON); err != nil {
			t.Fatalf("ws write #%d: %v", i, err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("ws read ack #%d: %v", i, err)
		}
		var ackEnv Envelope
		if err := json.Unmarshal(data, &ackEnv); err != nil || ackEnv.Type != MsgStatsReportAck {
			t.Fatalf("ws expected %s, got %s (err=%v)", MsgStatsReportAck, ackEnv.Type, err)
		}
		var ap StatsReportAckPayload
		_ = json.Unmarshal(ackEnv.Payload, &ap)
		if !ap.OK || ap.ReportID != "rep-ws-002" {
			t.Fatalf("unexpected ws ack payload: %+v", ap)
		}
	}
	if got := statsCalls.Load(); got != 2 {
		t.Fatalf("expected total 2 stats callbacks (1 HTTP + 1 WS), got %d", got)
	}
	latest, _ = store.GetServerByID(ctx, srv.ID)
	if latest.TrafficUsedUp != 150 || latest.TrafficUsedDown != 275 {
		t.Fatalf("expected 150/275 after WS dedup, got %d/%d", latest.TrafficUsedUp, latest.TrafficUsedDown)
	}
}

func TestWave1C07TransactionalAckRetryAndDedup(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	var (
		attempts atomic.Int32
		commits  atomic.Int32
	)
	hub.OnStatsReportE(func(_ context.Context, serverID int64, rep StatsReportPayload) error {
		if serverID != srv.ID {
			return nil
		}
		if attempts.Add(1) == 1 {
			return errors.New("simulated db failure")
		}
		commits.Add(1)
		return nil
	})

	// --- HTTP path: 1st fails (non-200, not claimed), 2nd succeeds (200 + ack), 3rd dedup (200 + ack, no re-commit) ---
	httpRep, _ := json.Marshal(StatsReportPayload{
		ReportID:   "rep-tx-http-1",
		UserDeltas: []UserTrafficDelta{{Email: "p1-alice", UpBytes: 300, DownBytes: 400}},
	})
	httpEnv, _ := json.Marshal(Envelope{ID: "env-tx-1", Type: MsgStatsReport, Payload: httpRep})
	post := func(nonce string) (int, map[string]any) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/report", bytes.NewReader(httpEnv))
		req.Header = signHeaders(rawTok, secret, http.MethodPost, "/api/agent/report", httpEnv, time.Now(), nonce)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post report: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	code1, out1 := post("0000000000000000000000000000c081")
	if code1 < 500 || out1["acks"] != nil {
		t.Fatalf("expected HTTP 5xx with no acks on callback error, got status=%d body=%+v", code1, out1)
	}
	if dup, err := store.HasProcessedStatsReport(ctx, srv.ID, "rep-tx-http-1"); err != nil || dup {
		t.Fatalf("failed report must NOT be claimed (dup=%v err=%v)", dup, err)
	}
	latest, _ := store.GetServerByID(ctx, srv.ID)
	if latest.TrafficUsedUp != 0 || latest.TrafficUsedDown != 0 {
		t.Fatalf("failed report must NOT increment server traffic, got %d/%d", latest.TrafficUsedUp, latest.TrafficUsedDown)
	}

	code2, out2 := post("0000000000000000000000000000c082")
	if code2 != http.StatusOK || len(out2["acks"].([]any)) != 1 {
		t.Fatalf("expected HTTP 200 with 1 ack on retry, got status=%d body=%+v", code2, out2)
	}
	code3, out3 := post("0000000000000000000000000000c083")
	if code3 != http.StatusOK || len(out3["acks"].([]any)) != 1 {
		t.Fatalf("expected HTTP 200 with 1 ack on duplicate, got status=%d body=%+v", code3, out3)
	}
	if got := commits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 commit after fail+retry+dup, got %d", got)
	}
	latest, _ = store.GetServerByID(ctx, srv.ID)
	if latest.TrafficUsedUp != 300 || latest.TrafficUsedDown != 400 {
		t.Fatalf("expected server traffic 300/400 (no double count), got %d/%d", latest.TrafficUsedUp, latest.TrafficUsedDown)
	}

	// --- WS path: 1st fails (no ack, not claimed), 2nd succeeds (ack), 3rd dedup (ack, no re-commit) ---
	attempts.Store(0)
	commits.Store(0)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "0000000000000000000000000000c084"))
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	wsRep, _ := json.Marshal(StatsReportPayload{
		ReportID:   "rep-tx-ws-1",
		UserDeltas: []UserTrafficDelta{{Email: "p1-alice", UpBytes: 100, DownBytes: 150}},
	})
	wsEnv, _ := json.Marshal(Envelope{ID: "env-tx-ws-1", Type: MsgStatsReport, Payload: wsRep})

	wsAcks := make(chan Envelope, 8)
	wsDone := make(chan struct{})
	go func() {
		defer close(wsDone)
		for {
			_, data, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(data, &env) == nil {
				wsAcks <- env
			}
		}
	}()
	defer func() {
		_ = conn.Close()
		<-wsDone
	}()

	if err := conn.WriteMessage(websocket.TextMessage, wsEnv); err != nil {
		t.Fatalf("ws write #1: %v", err)
	}
	select {
	case env := <-wsAcks:
		t.Fatalf("expected NO stats.report_ack on failed WS report, got %+v", env)
	case <-time.After(200 * time.Millisecond):
	}
	if dup, _ := store.HasProcessedStatsReport(ctx, srv.ID, "rep-tx-ws-1"); dup {
		t.Fatalf("failed WS report must NOT be claimed")
	}

	for i := 0; i < 2; i++ {
		if err := conn.WriteMessage(websocket.TextMessage, wsEnv); err != nil {
			t.Fatalf("ws write retry #%d: %v", i+1, err)
		}
		select {
		case ack := <-wsAcks:
			if ack.Type != MsgStatsReportAck {
				t.Fatalf("expected %s, got %s", MsgStatsReportAck, ack.Type)
			}
			var ap StatsReportAckPayload
			_ = json.Unmarshal(ack.Payload, &ap)
			if !ap.OK || ap.ReportID != "rep-tx-ws-1" {
				t.Fatalf("unexpected ws ack #%d: %+v", i+1, ap)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for ws ack #%d", i+1)
		}
	}
	if got := commits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 WS commit after fail+retry+dup, got %d", got)
	}
	latest, _ = store.GetServerByID(ctx, srv.ID)
	if latest.TrafficUsedUp != 400 || latest.TrafficUsedDown != 550 {
		t.Fatalf("expected server traffic 400/550 after WS retry+dedup, got %d/%d", latest.TrafficUsedUp, latest.TrafficUsedDown)
	}
}
