package agenthub

import (
	"bytes"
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

	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/gorilla/websocket"
)

func TestRemediationP003StatsRetention30Days(t *testing.T) {
	const want = 30 * 24 * 3600
	if statsReportRetentionSec < want {
		t.Fatalf("statsReportRetentionSec = %d, want >= %d (30 days)", statsReportRetentionSec, want)
	}
}

func TestRemediationP009SplitCompositeEmailCanonicalAndLegacy(t *testing.T) {
	cases := []struct {
		raw      string
		wantTag  string
		wantBase string
	}{
		{"vless-hk::p1-alice", "vless-hk", "p1-alice"},
		{"vless-hk~~p1-alice", "vless-hk", "p1-alice"},
		{"~0.p1-alice", "", "p1-alice"},
		{"tag~c1~~u~c2~t3", "tag:1", "u:2~3"},
		{"tag~t~c1~~p1~t~calice", "tag~:1", "p1~:alice"},
		{"~0.u~t~c1", "", "u~:1"},
		{"  ~0.u~calice  ", "", "u:alice"},
		{"plain-user", "", "plain-user"},
	}
	for _, tc := range cases {
		tag, base := splitCompositeEmail(tc.raw)
		if tag != tc.wantTag || base != tc.wantBase {
			t.Errorf("splitCompositeEmail(%q) = (%q, %q), want (%q, %q)", tc.raw, tag, base, tc.wantTag, tc.wantBase)
		}
	}
}

func TestRemediationP006PullPrunesStaleQueuedConfigSync(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommPull)

	hub.SetPullConfigProvider(func(_ context.Context, serverID int64, clientVersion int64) (*PullConfigResponse, error) {
		return &PullConfigResponse{
			UpToDate: false,
			Version:  20,
			Role:     RoleFull,
			XrayMode: XrayEmbedded,
			Config:   json.RawMessage(`{"version":20}`),
		}, nil
	})

	// Queue stale full v18, stale delta v19, exact v20, newer delta v21, and non-sync ratelimit.push.
	if _, err := hub.SyncXrayConfig(ctx, srv.ID, ConfigSyncPayload{Mode: "full", Version: 18, FullConfig: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.SyncXrayConfig(ctx, srv.ID, ConfigSyncPayload{Mode: "delta", Version: 19, Delta: &ConfigDelta{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.SyncXrayConfig(ctx, srv.ID, ConfigSyncPayload{Mode: "delta", Version: 20, Delta: &ConfigDelta{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.SyncXrayConfig(ctx, srv.ID, ConfigSyncPayload{Mode: "delta", Version: 21, Delta: &ConfigDelta{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.PushRateLimits(ctx, srv.ID, RateLimitPushPayload{Version: 1}); err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=10", nil)
	req.Header = signHeaders(rawTok, secret, http.MethodGet, "/api/agent/config", nil, time.Now(), "00000000000000000000000000p00601")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/agent/config: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var out PullConfigResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.PendingCommands) != 2 {
		t.Fatalf("expected only delta v21 and ratelimit.push remaining, got %d: %+v", len(out.PendingCommands), out.PendingCommands)
	}
	var gotV21, gotRL bool
	for _, cmd := range out.PendingCommands {
		switch cmd.Type {
		case MsgXrayConfigSync:
			var p ConfigSyncPayload
			_ = json.Unmarshal(cmd.Payload, &p)
			if p.Version <= 20 {
				t.Fatalf("stale xray.config.sync v%d was NOT pruned!", p.Version)
			}
			if p.Version == 21 {
				gotV21 = true
			}
		case MsgRateLimitPush:
			gotRL = true
		}
	}
	if !gotV21 || !gotRL {
		t.Fatalf("expected gotV21=true gotRL=true, got %v/%v", gotV21, gotRL)
	}
}

func TestRemediationP001AtomicStatsTxRollback(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommHTTP)

	// Create a minimal user_packages table in the same SQLite DB to verify callback 1's SQL write
	// rolls back atomically when callback 2 returns an error.
	if _, err := store.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS test_billing_tx (
			id INTEGER PRIMARY KEY,
			billed INTEGER NOT NULL DEFAULT 0
		);
		INSERT INTO test_billing_tx (id, billed) VALUES (1, 0);
	`); err != nil {
		t.Fatal(err)
	}

	var failSecond atomic.Bool
	failSecond.Store(true)
	var commitCount atomic.Int32

	// Callback 1 writes to test_billing_tx using ambient tx from ctx.
	hub.OnStatsReportE(func(cbCtx context.Context, serverID int64, rep StatsReportPayload) error {
		if serverID != srv.ID {
			return nil
		}
		_, err := storage.DBTXFromContext(cbCtx, store.db).ExecContext(cbCtx, `UPDATE test_billing_tx SET billed = billed + 500 WHERE id = 1`)
		return err
	})
	// Callback 2 simulates Ledger failure on attempt 1.
	hub.OnStatsReportE(func(_ context.Context, serverID int64, rep StatsReportPayload) error {
		if serverID != srv.ID {
			return nil
		}
		if failSecond.Load() {
			return errors.New("simulated ledger failure")
		}
		commitCount.Add(1)
		return nil
	})

	repJSON, _ := json.Marshal(StatsReportPayload{
		ReportID:   "rep-atomic-1",
		UserDeltas: []UserTrafficDelta{{Email: "p1-alice", UpBytes: 200, DownBytes: 300}},
	})
	envJSON, _ := json.Marshal(Envelope{ID: "env-atomic-1", Type: MsgStatsReport, Payload: repJSON})

	post := func(nonce string) (int, map[string]any) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/report", bytes.NewReader(envJSON))
		req.Header = signHeaders(rawTok, secret, http.MethodPost, "/api/agent/report", envJSON, time.Now(), nonce)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// Attempt 1: Ledger fails -> billing write MUST roll back, reportID unclaimed, server traffic 0, no ACK.
	code1, out1 := post("00000000000000000000000000p00101")
	if code1 < 500 || out1["acks"] != nil {
		t.Fatalf("expected 5xx and no acks on ledger fault, got %d %+v", code1, out1)
	}
	var billed int64
	_ = store.db.QueryRowContext(ctx, `SELECT billed FROM test_billing_tx WHERE id = 1`).Scan(&billed)
	if billed != 0 {
		t.Fatalf("PARTIAL COMMIT BUG: expected test_billing_tx.billed == 0 after ledger rollback, got %d", billed)
	}
	if dup, _ := store.HasProcessedStatsReport(ctx, srv.ID, "rep-atomic-1"); dup {
		t.Fatalf("failed report must not be claimed")
	}
	gotSrv, _ := store.GetServerByID(ctx, srv.ID)
	if gotSrv.TrafficUsedUp != 0 || gotSrv.TrafficUsedDown != 0 {
		t.Fatalf("expected server traffic 0/0 after rollback, got %d/%d", gotSrv.TrafficUsedUp, gotSrv.TrafficUsedDown)
	}

	// Attempt 2: clear fault & replay -> ACK returned, settled exact 1x.
	failSecond.Store(false)
	code2, out2 := post("00000000000000000000000000p00102")
	if code2 != http.StatusOK || len(out2["acks"].([]any)) != 1 {
		t.Fatalf("expected 200 with 1 ack on retry, got %d %+v", code2, out2)
	}
	// Attempt 3: duplicate replay -> idempotent ACK, still exact 1x.
	code3, out3 := post("00000000000000000000000000p00103")
	if code3 != http.StatusOK || len(out3["acks"].([]any)) != 1 {
		t.Fatalf("expected 200 with 1 ack on replay, got %d %+v", code3, out3)
	}
	_ = store.db.QueryRowContext(ctx, `SELECT billed FROM test_billing_tx WHERE id = 1`).Scan(&billed)
	if billed != 500 || commitCount.Load() != 1 {
		t.Fatalf("expected billed=500 and commits=1, got billed=%d commits=%d", billed, commitCount.Load())
	}
	gotSrv, _ = store.GetServerByID(ctx, srv.ID)
	if gotSrv.TrafficUsedUp != 200 || gotSrv.TrafficUsedDown != 300 {
		t.Fatalf("expected server traffic 200/300, got %d/%d", gotSrv.TrafficUsedUp, gotSrv.TrafficUsedDown)
	}
}

func TestRemediationP103WSBurstNoDeadlock(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	const totalReports = 150
	var (
		rpcOnce sync.Once
		rpcDone = make(chan error, 1)
		ackMu   sync.Mutex
		acks    = make(map[string]bool, totalReports)
		allAcks = make(chan struct{})
	)

	hub.OnStatsReportE(func(cbCtx context.Context, serverID int64, rep StatsReportPayload) error {
		if serverID != srv.ID {
			return nil
		}
		if rep.ReportID == "burst-1" {
			rpcOnce.Do(func() {
				_, err := hub.SyncXrayConfigConfirmed(cbCtx, srv.ID, ConfigSyncPayload{
					Mode:    "delta",
					Version: 99,
					Delta:   &ConfigDelta{},
				}, 2*time.Second)
				rpcDone <- err
			})
		}
		return nil
	})

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "00000000000000000000000000p10301"))
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	// Wait for WS session registration.
	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !hub.HasActiveWSSession(srv.ID) {
		t.Fatal("WS session not registered")
	}

	var writeMu sync.Mutex
	var syncSent atomic.Bool
	syncReceived := make(chan Envelope, 1)
	// Reader goroutine: captures xray.config.sync (replies only after 150 stats frames burst!) AND records ACKs.
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			_, data, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			switch env.Type {
			case MsgXrayConfigSync:
				if syncSent.CompareAndSwap(false, true) {
					syncReceived <- env
				}
			case MsgStatsReportAck:
				var ap StatsReportAckPayload
				if json.Unmarshal(env.Payload, &ap) == nil && ap.OK {
					ackMu.Lock()
					acks[ap.ReportID] = true
					if len(acks) == totalReports+1 {
						select {
						case <-allAcks:
						default:
							close(allAcks)
						}
					}
					ackMu.Unlock()
				}
			}
		}
	}()

	writeStats := func(id string) {
		repPayload, _ := json.Marshal(StatsReportPayload{
			ReportID:   id,
			UserDeltas: []UserTrafficDelta{{Email: "p1-alice", UpBytes: 1, DownBytes: 1}},
		})
		raw, _ := json.Marshal(Envelope{ID: "e-" + id, Type: MsgStatsReport, Payload: repPayload})
		writeMu.Lock()
		werr := conn.WriteMessage(websocket.TextMessage, raw)
		writeMu.Unlock()
		if werr != nil {
			t.Fatalf("write %s: %v", id, werr)
		}
	}

	// Step 1: send burst-1 so wsInboundWorker blocks inside SyncXrayConfigConfirmed.
	writeStats("burst-1")
	var syncEnv Envelope
	select {
	case syncEnv = <-syncReceived:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for xray.config.sync from burst-1")
	}

	// Step 2: blast 150 more stats.report frames (> 64 fixed channel cap) BEFORE replying to xray.config.sync!
	for i := 2; i <= totalReports+1; i++ {
		writeStats(fmt.Sprintf("burst-%d", i))
	}
	time.Sleep(80 * time.Millisecond)

	// Step 3: now send xray.config.sync_result after all 150 stats frames.
	resPayload, _ := json.Marshal(ConfigSyncResultPayload{OK: true, Version: 99, Applied: 1})
	reply, _ := json.Marshal(Envelope{ID: "r-" + syncEnv.ID, Type: MsgXrayConfigSyncResult, ReplyTo: syncEnv.ID, Payload: resPayload})
	writeMu.Lock()
	_ = conn.WriteMessage(websocket.TextMessage, reply)
	writeMu.Unlock()

	select {
	case err := <-rpcDone:
		if err != nil {
			t.Fatalf("DEADLOCK/TIMEOUT: RPC during 150-frame stats burst failed: %v", err)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("DEADLOCK: RPC did not complete within 1.5s during 150-frame stats burst")
	}

	select {
	case <-allAcks:
	case <-time.After(5 * time.Second):
		ackMu.Lock()
		got := len(acks)
		ackMu.Unlock()
		t.Fatalf("expected %d ACKs, got %d", totalReports+1, got)
	}
	_ = conn.Close()
	<-readDone
}
