package agenthub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestRound15R403RateLimitAckCallbackWSAndHTTP(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedServer(t, store, enc, RoleFull, CommWS)

	ackCh := make(chan RateLimitAckPayload, 2)
	hub.OnRateLimitAck(func(serverID int64, ack RateLimitAckPayload) {
		if serverID == srv.ID {
			ackCh <- ack
		}
	})

	// 1. WS path delivers ratelimit.ack.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "r15-rlack-ws-nonce-0001"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	rawAck1, _ := json.Marshal(RateLimitAckPayload{OK: true, Version: 11, Applied: 3})
	env1, _ := json.Marshal(Envelope{ID: "rl-ack-1", Type: MsgRateLimitAck, ServerID: srv.ID, Payload: rawAck1})
	if err := conn.WriteMessage(websocket.TextMessage, env1); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ackCh:
		if !got.OK || got.Version != 11 || got.Applied != 3 {
			t.Fatalf("unexpected WS ratelimit.ack: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WS ratelimit.ack callback")
	}

	// 2. HTTP /api/agent/report path delivers ratelimit.ack.
	rawAck2, _ := json.Marshal(RateLimitAckPayload{OK: false, Version: 12, Applied: 0, Error: "apply failed"})
	body, _ := json.Marshal([]Envelope{{ID: "rl-ack-2", Type: MsgRateLimitAck, ServerID: srv.ID, Payload: rawAck2}})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/report", bytes.NewReader(body))
	req.Header = signHeaders(rawTok, secret, http.MethodPost, "/api/agent/report", body, time.Now(), "r15-rlack-http-nonce-02")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP report ratelimit.ack status=%d", resp.StatusCode)
	}
	select {
	case got := <-ackCh:
		if got.OK || got.Version != 12 || got.Error != "apply failed" {
			t.Fatalf("unexpected HTTP ratelimit.ack: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP ratelimit.ack callback")
	}
}

func TestRound15R403PullConfigRateLimitVersionContext(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	_, rawTok, secret := seedServer(t, store, enc, RoleFull, CommPull)

	type seen struct {
		ver int64
		ok  bool
	}
	gotCh := make(chan seen, 2)
	hub.SetPullConfigProvider(func(ctx context.Context, serverID int64, clientVersion int64) (*PullConfigResponse, error) {
		v, ok := PullRateLimitVersionFromContext(ctx)
		gotCh <- seen{ver: v, ok: ok}
		return &PullConfigResponse{UpToDate: true, Version: clientVersion, Role: RoleFull, XrayMode: XrayEmbedded}, nil
	})

	req1, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=3&ratelimit_version=9", nil)
	req1.Header = signHeaders(rawTok, secret, http.MethodGet, "/api/agent/config", nil, time.Now(), "r15-pull-rlv-nonce-0001")
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp1.Body.Close()
	if got := <-gotCh; !got.ok || got.ver != 9 {
		t.Fatalf("expected PullRateLimitVersion (9, true), got %+v", got)
	}

	req2, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=3", nil)
	req2.Header = signHeaders(rawTok, secret, http.MethodGet, "/api/agent/config", nil, time.Now(), "r15-pull-rlv-nonce-0002")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if got := <-gotCh; got.ok || got.ver != 0 {
		t.Fatalf("expected PullRateLimitVersion (0, false) when omitted, got %+v", got)
	}
}

func TestRound15R404PolicyDivergedEmbeddedExternal(t *testing.T) {
	extSrv := &ServerRecord{Role: RoleFull, XrayMode: XrayExternal}
	embSrv := &ServerRecord{Role: RoleFull, XrayMode: XrayEmbedded}
	if !policyDiverged(extSrv, HeartbeatPayload{XrayMode: XrayEmbedded, XrayRunning: true}) {
		t.Fatal("R4-04 BUG: expected policyDiverged true for external vs embedded")
	}
	if !policyDiverged(embSrv, HeartbeatPayload{XrayMode: XrayExternal, XrayRunning: true}) {
		t.Fatal("R4-04 BUG: expected policyDiverged true for embedded vs external")
	}
	if policyDiverged(extSrv, HeartbeatPayload{XrayMode: XrayExternal, XrayRunning: true}) {
		t.Fatal("expected policyDiverged false when modes match")
	}
	if policyDiverged(extSrv, HeartbeatPayload{XrayMode: "", XrayRunning: true}) {
		t.Fatal("expected policyDiverged false when heartbeat omits xray_mode")
	}

	// End-to-end WS heartbeat: server expects external, agent heartbeats embedded -> must NOT overwrite DB and must push register_ack(external).
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedCustomServer(t, store, enc, "r15-ext-node", RoleFull, CommWS, XrayExternal)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "r15-r404-ws-nonce-00001"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	hbRaw, _ := json.Marshal(HeartbeatPayload{XrayMode: XrayEmbedded, XrayRunning: true, ConfigVersion: 1})
	hbEnv, _ := json.Marshal(Envelope{ID: "hb-div-1", Type: MsgAgentHeartbeat, ServerID: srv.ID, Payload: hbRaw})
	if err := conn.WriteMessage(websocket.TextMessage, hbEnv); err != nil {
		t.Fatal(err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("R4-04 BUG: expected corrective agent.register_ack for embedded vs external, read err=%v", err)
	}
	var env Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatal(err)
	}
	if env.Type != MsgAgentRegisterAck {
		t.Fatalf("expected %s, got %s", MsgAgentRegisterAck, env.Type)
	}
	var ack RegisterAckPayload
	_ = json.Unmarshal(env.Payload, &ack)
	if ack.XrayMode != XrayExternal {
		t.Fatalf("expected corrective register_ack xray_mode=%q, got %q", XrayExternal, ack.XrayMode)
	}
	latest, err := store.GetServerByID(context.Background(), srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.XrayMode != XrayExternal {
		t.Fatalf("R4-04 BUG: heartbeat overwrote DB servers.xray_mode to %q, want %q", latest.XrayMode, XrayExternal)
	}
}

type blockingRegisterStore struct {
	*SQLServerStore
	regEntered chan struct{}
	regRelease chan struct{}
	regOnce    sync.Once
	orderMu    sync.Mutex
	order      []string
	regBlocked atomic.Bool
}

func (s *blockingRegisterStore) UpdateServerRegister(ctx context.Context, id int64, agentVersion, xrayVersion, xrayMode, capsJSON string, configVersion int64, lastSeen time.Time) error {
	s.orderMu.Lock()
	s.order = append(s.order, "register")
	s.orderMu.Unlock()
	if s.regBlocked.Load() {
		s.regOnce.Do(func() { close(s.regEntered) })
		<-s.regRelease
	}
	return s.SQLServerStore.UpdateServerRegister(ctx, id, agentVersion, xrayVersion, xrayMode, capsJSON, configVersion, lastSeen)
}

func (s *blockingRegisterStore) UpdateServerHeartbeat(ctx context.Context, id int64, status, agentVersion, xrayVersion, xrayMode, metricsJSON string, configVersion int64, lastSeen time.Time) error {
	s.orderMu.Lock()
	s.order = append(s.order, "heartbeat")
	s.orderMu.Unlock()
	return s.SQLServerStore.UpdateServerHeartbeat(ctx, id, status, agentVersion, xrayVersion, xrayMode, metricsJSON, configVersion, lastSeen)
}

func TestRound1582WSReadPumpZeroDBAccessAndFIFO(t *testing.T) {
	_, baseStore, enc, _ := setupTestHub(t)
	store := &blockingRegisterStore{
		SQLServerStore: baseStore,
		regEntered:     make(chan struct{}),
		regRelease:     make(chan struct{}),
	}
	store.regBlocked.Store(true)

	hub, err := NewHub(HubOptions{Store: store, Encryptor: enc})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	mux := http.NewServeMux()
	RegisterAgentRoutes(mux, hub)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	srv, rawTok, secret := seedServer(t, baseStore, enc, RoleFull, CommWS)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, signHeaders(rawTok, secret, http.MethodGet, "/api/agent/ws", nil, time.Now(), "r15-82-ws-nonce-0000001"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for !hub.HasActiveWSSession(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// Send agent.register (blocks inside UpdateServerRegister) followed by agent.heartbeat.
	regRaw, _ := json.Marshal(RegisterPayload{AgentVersion: "1.0.0", XrayMode: XrayEmbedded, ConfigVersion: 0})
	regEnv, _ := json.Marshal(Envelope{ID: "reg-1", Type: MsgAgentRegister, ServerID: srv.ID, Payload: regRaw})
	if err := conn.WriteMessage(websocket.TextMessage, regEnv); err != nil {
		t.Fatal(err)
	}
	select {
	case <-store.regEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("UpdateServerRegister never entered")
	}

	hbRaw, _ := json.Marshal(HeartbeatPayload{XrayMode: XrayEmbedded, XrayRunning: true, ConfigVersion: 1})
	hbEnv, _ := json.Marshal(Envelope{ID: "hb-after-reg", Type: MsgAgentHeartbeat, ServerID: srv.ID, Payload: hbRaw})
	if err := conn.WriteMessage(websocket.TextMessage, hbEnv); err != nil {
		t.Fatal(err)
	}

	// While UpdateServerRegister is blocked in wsInboundWorker, wsReadPump MUST NOT be blocked:
	// an inline RPC (ScanXrayInbounds) must round-trip cleanly!
	scanDone := make(chan error, 1)
	go func() {
		_, err := hub.ScanXrayInbounds(context.Background(), srv.ID, false, 600*time.Millisecond)
		scanDone <- err
	}()
	_ = conn.SetReadDeadline(time.Now().Add(600 * time.Millisecond))
	_, data, rerr := conn.ReadMessage()
	if rerr != nil {
		close(store.regRelease)
		t.Fatalf("failed to read scan request on agent side: %v", rerr)
	}
	var scanReq Envelope
	_ = json.Unmarshal(data, &scanReq)
	respPayload, _ := json.Marshal(ScanResultPayload{Inbounds: []ScannedInbound{}})
	respEnv, _ := json.Marshal(Envelope{ID: "scan-r15", Type: MsgXrayInboundsScanResp, ReplyTo: scanReq.ID, Payload: respPayload})
	if err := conn.WriteMessage(websocket.TextMessage, respEnv); err != nil {
		close(store.regRelease)
		t.Fatal(err)
	}
	if err := <-scanDone; err != nil {
		close(store.regRelease)
		t.Fatalf("8.2 BUG: blocked UpdateServerRegister stalled wsReadPump! scan err=%v", err)
	}

	// Release register and verify register ran strictly BEFORE heartbeat (FIFO preserved).
	close(store.regRelease)
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		store.orderMu.Lock()
		n := len(store.order)
		store.orderMu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	store.orderMu.Lock()
	gotOrder := append([]string(nil), store.order...)
	store.orderMu.Unlock()
	if len(gotOrder) < 2 || gotOrder[0] != "register" || gotOrder[1] != "heartbeat" {
		t.Fatalf("expected FIFO order [register heartbeat], got %v", gotOrder)
	}
}
