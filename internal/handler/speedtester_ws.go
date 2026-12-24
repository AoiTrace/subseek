package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/AoiTrace/subseek/internal/speedtest"
	"github.com/AoiTrace/subseek/internal/storage"
)

const (
	speedTesterWriteTimeout    = 10 * time.Second
	speedTesterDispatchTimeout = 120 * time.Second
)

type stWSMsg struct {
	Type        string  `json:"type"`
	JobID       string  `json:"job_id,omitempty"`
	ClashConfig string  `json:"clash_config,omitempty"`
	Bytes       int64   `json:"bytes,omitempty"`
	URL         string  `json:"url,omitempty"`
	Threads     int     `json:"threads,omitempty"`
	LatencyOnly bool    `json:"latency_only,omitempty"` // true 仅测真连接延迟(Cloudflare 204)
	DownMbps    float64 `json:"down_mbps,omitempty"`
	LatencyMs   int64   `json:"latency_ms,omitempty"`
	EgressIP    string  `json:"egress_ip,omitempty"`
	Status      string  `json:"status,omitempty"`
	Error       string  `json:"error,omitempty"`
}

type testerConn struct {
	id        int64
	conn      *websocket.Conn
	writeLock chan struct{} // capacity 1 so lock waits can honor done/ctx
	pending   sync.Map
	done      chan struct{}
	closeOnce sync.Once
}

func newTesterConn(id int64, conn *websocket.Conn) *testerConn {
	return &testerConn{
		id:        id,
		conn:      conn,
		writeLock: make(chan struct{}, 1),
		done:      make(chan struct{}),
	}
}

func (tc *testerConn) close() {
	tc.closeOnce.Do(func() {
		close(tc.done)
		_ = tc.conn.Close()
	})
}

func (tc *testerConn) send(ctx context.Context, m stWSMsg) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	select {
	case <-tc.done:
		return errors.New("测速端连接已断开")
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	select {
	case tc.writeLock <- struct{}{}:
	case <-tc.done:
		return errors.New("测速端连接已断开")
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-tc.writeLock }()

	select {
	case <-tc.done:
		return errors.New("测速端连接已断开")
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	clampedToCtx := false
	deadline := time.Now().Add(speedTesterWriteTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
		clampedToCtx = true
	}
	if err := tc.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	if err := tc.conn.WriteMessage(websocket.TextMessage, data); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if clampedToCtx && errors.Is(err, os.ErrDeadlineExceeded) {
			return context.DeadlineExceeded
		}
		return err
	}
	return nil
}

// SpeedTesterWSHandler 管理家用测速端连接。
type SpeedTesterWSHandler struct {
	repo     *storage.TrafficRepository
	upgrader websocket.Upgrader
	conns    sync.Map
}

func NewSpeedTesterWSHandler(repo *storage.TrafficRepository) *SpeedTesterWSHandler {
	return &SpeedTesterWSHandler{
		repo:     repo,
		upgrader: websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }},
	}
}

func (h *SpeedTesterWSHandler) Online(testerID int64) bool {
	_, ok := h.conns.Load(testerID)
	return ok
}

func (h *SpeedTesterWSHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if token == "" {
		http.Error(w, "missing token", http.StatusUnauthorized)
		return
	}
	tester, err := h.repo.GetSpeedTesterByTokenHash(r.Context(), hashSpeedTesterToken(token))
	if err != nil {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	tc := newTesterConn(tester.ID, conn)
	if prev, loaded := h.conns.Swap(tester.ID, tc); loaded {
		prev.(*testerConn).close()
	}
	log.Printf("[SpeedTester] tester %d (%s) connected", tester.ID, tester.Name)
	h.repo.TouchSpeedTester(context.Background(), tester.ID)

	defer func() {
		tc.close()
		h.conns.CompareAndDelete(tester.ID, tc)
		log.Printf("[SpeedTester] tester %d disconnected", tester.ID)
	}()

	conn.SetReadLimit(64 * 1024)
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var msg stWSMsg
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "result":
			if ch, ok := tc.pending.Load(msg.JobID); ok {
				select {
				case ch.(chan stWSMsg) <- msg:
				default:
				}
			}
		case "hello", "ping":
			h.repo.TouchSpeedTester(context.Background(), tester.ID)
			_ = tc.send(context.Background(), stWSMsg{Type: "pong"})
		}
	}
}

// Dispatch 把测速任务派给指定在线测速端，阻塞等结果。
// latencyOnly=true 时只测真延迟(Cloudflare 204),跳过下载。
func (h *SpeedTesterWSHandler) Dispatch(ctx context.Context, testerID int64, clashConfig string, bytes int64, url string, threads int, latencyOnly bool) (speedtest.Result, error) {
	v, ok := h.conns.Load(testerID)
	if !ok {
		return speedtest.Result{}, errors.New("测速端不在线")
	}
	tc := v.(*testerConn)
	jobID := uuid.New().String()
	ch := make(chan stWSMsg, 1)
	tc.pending.Store(jobID, ch)
	defer tc.pending.Delete(jobID)

	callerCtx := ctx
	ctx, cancel := context.WithTimeout(callerCtx, speedTesterDispatchTimeout)
	defer cancel()

	if err := tc.send(ctx, stWSMsg{
		Type: "run", JobID: jobID, ClashConfig: clashConfig,
		Bytes: bytes, URL: url, Threads: threads, LatencyOnly: latencyOnly,
	}); err != nil {
		select {
		case <-tc.done:
			return speedtest.Result{}, errors.New("测速端连接已断开")
		default:
		}
		return speedtest.Result{}, fmt.Errorf("下发任务失败: %w", err)
	}

	select {
	case res := <-ch:
		if res.Status != "ok" {
			return speedtest.Result{LatencyMs: res.LatencyMs, EgressIP: res.EgressIP}, errors.New(res.Error)
		}
		return speedtest.Result{DownMbps: res.DownMbps, LatencyMs: res.LatencyMs, Bytes: bytes, EgressIP: res.EgressIP}, nil
	case <-tc.done:
		return speedtest.Result{}, errors.New("测速端连接已断开")
	case <-ctx.Done():
		if callerCtx.Err() != nil {
			return speedtest.Result{}, callerCtx.Err()
		}
		return speedtest.Result{}, errors.New("测速端响应超时")
	}
}
