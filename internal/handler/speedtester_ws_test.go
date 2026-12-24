package handler

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/AoiTrace/subseek/internal/storage"
)

func newTestSpeedTesterServer(t *testing.T) (*SpeedTesterWSHandler, *httptest.Server, int64, string) {
	t.Helper()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "speedtester.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	token := "test-token-123456"
	id, err := repo.CreateSpeedTester(context.Background(), "home-node", hashSpeedTesterToken(token), "admin")
	if err != nil {
		t.Fatalf("CreateSpeedTester: %v", err)
	}

	wsHandler := NewSpeedTesterWSHandler(repo)
	srv := httptest.NewServer(wsHandler)
	t.Cleanup(srv.Close)
	return wsHandler, srv, id, token
}

func dialTestSpeedTester(t *testing.T, srv *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?token=" + token
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws %s: %v", wsURL, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}

func TestSpeedTesterWS_RapidReconnectPreservesNewConnection(t *testing.T) {
	h, srv, testerID, token := newTestSpeedTesterServer(t)

	prev := dialTestSpeedTester(t, srv, token)
	waitForCondition(t, time.Second, "initial tester online", func() bool {
		return h.Online(testerID)
	})

	var latest *websocket.Conn
	for i := 0; i < 15; i++ {
		next := dialTestSpeedTester(t, srv, token)
		_ = prev.Close()
		prev = next
		latest = next
	}

	// Allow all superseded ServeHTTP goroutines to run their defer cleanup.
	time.Sleep(80 * time.Millisecond)

	if !h.Online(testerID) {
		t.Fatalf("expected tester %d to remain online after rapid reconnects", testerID)
	}

	// Ensure the surviving connection is the newest one by dispatching a job to it.
	errCh := make(chan error, 1)
	go func() {
		_, err := h.Dispatch(context.Background(), testerID, "proxies: []", 1024, "https://example.com", 1, true)
		errCh <- err
	}()

	_ = latest.SetReadDeadline(time.Now().Add(time.Second))
	_, data, err := latest.ReadMessage()
	if err != nil {
		t.Fatalf("latest conn failed to receive dispatched job: %v", err)
	}
	var msg stWSMsg
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("unmarshal job: %v", err)
	}
	if err := latest.WriteJSON(stWSMsg{Type: "result", JobID: msg.JobID, Status: "ok", LatencyMs: 42}); err != nil {
		t.Fatalf("write result: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("Dispatch returned unexpected error: %v", err)
	}
}

func TestSpeedTesterWS_DisconnectMidJobFailsImmediately(t *testing.T) {
	h, srv, testerID, token := newTestSpeedTesterServer(t)

	conn := dialTestSpeedTester(t, srv, token)
	waitForCondition(t, time.Second, "tester online", func() bool {
		return h.Online(testerID)
	})

	start := make(chan time.Time, 1)
	errCh := make(chan error, 1)
	go func() {
		_, err := h.Dispatch(context.Background(), testerID, "proxies: []", 1024, "https://example.com", 1, true)
		errCh <- err
	}()

	// Wait until the job has actually been delivered so Dispatch is blocked waiting for a result.
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("conn read job: %v", err)
	}
	var msg stWSMsg
	if err := json.Unmarshal(data, &msg); err != nil || msg.Type != "run" {
		t.Fatalf("expected run message, got %q (err=%v)", string(data), err)
	}

	start <- time.Now()
	_ = conn.Close()

	select {
	case err := <-errCh:
		elapsed := time.Since(<-start)
		if err == nil {
			t.Fatalf("expected error after disconnect, got nil")
		}
		if elapsed >= 200*time.Millisecond {
			t.Fatalf("expected immediate failure (<200ms), took %v (err=%v)", elapsed, err)
		}
		if !strings.Contains(err.Error(), "断开") {
			t.Fatalf("expected disconnect error message, got %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("Dispatch hung after tester disconnect instead of failing immediately")
	}
}

func newPipeWebSocketConn(t *testing.T) *websocket.Conn {
	t.Helper()
	clientSide, serverSide := net.Pipe()
	t.Cleanup(func() {
		_ = clientSide.Close()
		_ = serverSide.Close()
	})

	// Complete the HTTP 101 handshake, then intentionally stop reading so writes stall.
	handshakeDone := make(chan struct{})
	go func() {
		defer close(handshakeDone)
		req, err := http.ReadRequest(bufio.NewReader(serverSide))
		if err != nil {
			return
		}
		key := req.Header.Get("Sec-WebSocket-Key")
		sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		accept := base64.StdEncoding.EncodeToString(sum[:])
		resp := "HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
		_, _ = serverSide.Write([]byte(resp))
	}()

	dialer := websocket.Dialer{
		NetDialContext: func(context.Context, string, string) (net.Conn, error) {
			return clientSide, nil
		},
	}
	wsConn, _, err := dialer.Dial("ws://pipe.local/", nil)
	if err != nil {
		t.Fatalf("pipe websocket dial: %v", err)
	}
	<-handshakeDone
	t.Cleanup(func() { _ = wsConn.Close() })
	return wsConn
}

func TestSpeedTesterWS_StalledSendRespectsContextDeadline(t *testing.T) {
	h := &SpeedTesterWSHandler{}
	wsConn := newPipeWebSocketConn(t)
	const testerID int64 = 99
	tc := newTesterConn(testerID, wsConn)
	h.conns.Store(testerID, tc)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()

	start := time.Now()
	errCh := make(chan error, 1)
	go func() {
		_, err := h.Dispatch(ctx, testerID, "proxies: []", 1024, "https://example.com", 1, true)
		errCh <- err
	}()

	select {
	case err := <-errCh:
		elapsed := time.Since(start)
		if err == nil {
			t.Fatalf("expected deadline error on stalled send, got nil")
		}
		if elapsed >= 500*time.Millisecond {
			t.Fatalf("stalled send took too long: %v (err=%v)", elapsed, err)
		}
		if !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(strings.ToLower(err.Error()), "timeout") {
			t.Fatalf("expected deadline/timeout error, got %v", err)
		}
	case <-time.After(600 * time.Millisecond):
		t.Fatalf("Dispatch hung on stalled write instead of honoring context deadline")
	}
}
