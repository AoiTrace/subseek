package agenthub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

const (
	maxAgentBodyBytes      = 8 << 20 // 8 MiB
	defaultHeartbeatSec    = 10
	defaultStatsSec        = 10
	defaultPullSec         = 30
	defaultWSPingInterval  = 25 * time.Second
	defaultWSPongTimeout   = 60 * time.Second
	defaultWSWriteTimeout  = 10 * time.Second
	defaultLongPollMax     = 30 * time.Second
	defaultOpsBufferSize   = 512
	defaultQueueCap        = 256
	defaultRequestTimeout  = 20 * time.Second
	liteLandingMaxProbeCon = 4
	defaultProbeCon        = 16
	maxProbeCon            = 32
	maxInboundQueueFrames  = 8192
	maxInboundQueueBytes   = 64 << 20 // 64 MiB
)

var (
	ErrUnknownTask       = errors.New("ops task not found")
	ErrRequestClosed     = errors.New("hub closed")
	ErrSyncQueuedOffline    = errors.New("agenthub: command queued for offline or non-ws agent")
	ErrAgentSyncRejected    = errors.New("agenthub: agent rejected xray config sync")
	errInvalidReportPayload = errors.New("agenthub: invalid report payload")
)

// StatsCallback receives aggregated telemetry reported by any agent.
type StatsCallback func(serverID int64, report StatsReportPayload)

// StatsCallbackE receives aggregated telemetry with transactional error signaling before stats.report_ack.
type StatsCallbackE func(ctx context.Context, serverID int64, report StatsReportPayload) error

// HeartbeatCallback receives periodic metrics from any agent.
type HeartbeatCallback func(serverID int64, hb HeartbeatPayload)

// ForwardStatusCallback receives forward.status updates reported by any agent.
type ForwardStatusCallback func(serverID int64, status ForwardStatusPayload)

// TunnelSyncResultCallback receives tunnel.sync_result frames reported by any agent.
type TunnelSyncResultCallback func(serverID int64, raw json.RawMessage)

// ConfigSyncResultCallback receives xray.config.sync_result frames (and confirmed heartbeats).
type ConfigSyncResultCallback func(serverID int64, res ConfigSyncResultPayload)

// PullConfigProvider supplies full configuration and rate limit snapshots to Pull-mode agents.
type PullConfigProvider func(ctx context.Context, serverID int64, clientVersion int64) (*PullConfigResponse, error)

// HubOptions configures the central AgentHub.
type HubOptions struct {
	Store           ServerStore
	Encryptor       Encryptor
	TimestampWindow time.Duration
	NonceTTL        time.Duration
	WSPingInterval  time.Duration
	WSPongTimeout   time.Duration
	CheckOrigin     func(r *http.Request) bool
	OpsBufferSize   int
	Now             func() time.Time
}

// Hub coordinates WS, HTTP long-poll, and Pull mode agents plus SSE ops streams.
type Hub struct {
	store           ServerStore
	encryptor       Encryptor
	nonces          *NonceCache
	timestampWindow time.Duration
	wsPingInterval  time.Duration
	wsPongTimeout   time.Duration
	opsBufferSize   int
	now             func() time.Time
	upgrader        websocket.Upgrader

	mu             sync.RWMutex
	wsSessions     map[int64]*wsSession
	queues         map[int64]*commandQueue
	pendingReplies map[string]chan Envelope
	snapshots      map[int64]*ServerSnapshot
	opsTasks                  map[string]*opsStreamHub
	statsCallbacksE           []StatsCallbackE
	statsLocks                map[int64]*sync.Mutex
	hbCallbacks               []HeartbeatCallback
	forwardStatusCallbacks    []ForwardStatusCallback
	tunnelSyncCallbacks       []TunnelSyncResultCallback
	configSyncResultCallbacks []ConfigSyncResultCallback
	seenReports               map[int64]map[string]int64
	pullProvider              PullConfigProvider
	seqCounter     atomic.Uint64
	closed         atomic.Bool
}

type inboundQueueItem struct {
	env  Envelope
	size int
}

// inboundQueue is a non-blocking, bounded-memory FIFO deque per WebSocket session so
// burst stats.report / agent.heartbeat frames never stall wsReadPump or delay RPC replies.
type inboundQueue struct {
	mu     sync.Mutex
	items  []inboundQueueItem
	head   int
	bytes  int
	closed bool
	notify chan struct{}
}

func newInboundQueue() *inboundQueue {
	return &inboundQueue{
		items:  make([]inboundQueueItem, 0, 64),
		notify: make(chan struct{}, 1),
	}
}

func (q *inboundQueue) push(env Envelope, size int) bool {
	if size < 0 {
		size = 0
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	if len(q.items)-q.head >= maxInboundQueueFrames || q.bytes+size > maxInboundQueueBytes {
		q.mu.Unlock()
		return false
	}
	q.items = append(q.items, inboundQueueItem{env: env, size: size})
	q.bytes += size
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
	return true
}

func (q *inboundQueue) pop(done <-chan struct{}) (Envelope, bool) {
	for {
		q.mu.Lock()
		if q.head < len(q.items) {
			item := q.items[q.head]
			q.items[q.head] = inboundQueueItem{}
			q.head++
			q.bytes -= item.size
			if q.bytes < 0 {
				q.bytes = 0
			}
			if q.head == len(q.items) {
				q.items = q.items[:0]
				q.head = 0
			} else if q.head >= 256 && q.head*2 >= len(q.items) {
				remaining := copy(q.items, q.items[q.head:])
				for i := remaining; i < len(q.items); i++ {
					q.items[i] = inboundQueueItem{}
				}
				q.items = q.items[:remaining]
				q.head = 0
			}
			q.mu.Unlock()
			return item.env, true
		}
		if q.closed {
			q.mu.Unlock()
			return Envelope{}, false
		}
		q.mu.Unlock()
		select {
		case <-done:
			return Envelope{}, false
		case <-q.notify:
		}
	}
}

func (q *inboundQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

type wsSession struct {
	serverID     int64
	role         string
	conn         *websocket.Conn
	send         chan []byte
	inboundQueue *inboundQueue
	done         chan struct{}
	once         sync.Once
	seq          atomic.Uint64
}

func (s *wsSession) close() {
	s.once.Do(func() {
		s.inboundQueue.close()
		close(s.done)
		_ = s.conn.Close()
	})
}

type commandQueue struct {
	mu     sync.Mutex
	items  []Envelope
	notify chan struct{}
}

func newCommandQueue() *commandQueue {
	return &commandQueue{
		items:  make([]Envelope, 0, 16),
		notify: make(chan struct{}),
	}
}

func (q *commandQueue) push(env Envelope) {
	q.mu.Lock()
	if len(q.items) >= defaultQueueCap {
		q.items = append(q.items[:0], q.items[1:]...)
	}
	q.items = append(q.items, env)
	ch := q.notify
	q.notify = make(chan struct{})
	q.mu.Unlock()
	close(ch)
}

func (q *commandQueue) drain() []Envelope {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	out := make([]Envelope, len(q.items))
	copy(out, q.items)
	q.items = q.items[:0]
	return out
}

func (q *commandQueue) waitCh() <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.notify
}

type opsStreamHub struct {
	mu       sync.Mutex
	serverID int64
	taskID   string
	op       string
	buf      []OpsStreamPayload
	maxBuf   int
	subs     map[chan OpsStreamPayload]struct{}
	done     bool
	created  time.Time
}

func newOpsStreamHub(serverID int64, taskID, op string, maxBuf int) *opsStreamHub {
	if maxBuf <= 0 {
		maxBuf = defaultOpsBufferSize
	}
	return &opsStreamHub{
		serverID: serverID,
		taskID:   taskID,
		op:       op,
		buf:      make([]OpsStreamPayload, 0, 32),
		maxBuf:   maxBuf,
		subs:     make(map[chan OpsStreamPayload]struct{}),
		created:  time.Now(),
	}
}

func (t *opsStreamHub) publish(ev OpsStreamPayload) {
	t.mu.Lock()
	if len(t.buf) >= t.maxBuf {
		t.buf = append(t.buf[:0], t.buf[1:]...)
	}
	t.buf = append(t.buf, ev)
	if ev.Done {
		t.done = true
	}
	subs := make([]chan OpsStreamPayload, 0, len(t.subs))
	for ch := range t.subs {
		subs = append(subs, ch)
	}
	t.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- ev:
		default:
			// Slow SSE clients do not stall agent reporting; they can catch up via after_seq.
		}
		if ev.Done {
			t.mu.Lock()
			if _, ok := t.subs[ch]; ok {
				delete(t.subs, ch)
				close(ch)
			}
			t.mu.Unlock()
		}
	}
}

func (t *opsStreamHub) subscribe(afterSeq uint64) (replay []OpsStreamPayload, ch chan OpsStreamPayload, done bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, ev := range t.buf {
		if ev.Seq > afterSeq {
			replay = append(replay, ev)
		}
	}
	if t.done {
		return replay, nil, true
	}
	ch = make(chan OpsStreamPayload, 64)
	t.subs[ch] = struct{}{}
	return replay, ch, false
}

func (t *opsStreamHub) unsubscribe(ch chan OpsStreamPayload) {
	if ch == nil {
		return
	}
	t.mu.Lock()
	if _, ok := t.subs[ch]; ok {
		delete(t.subs, ch)
		close(ch)
	}
	t.mu.Unlock()
}

// NewHub constructs a Hub instance.
func NewHub(opts HubOptions) (*Hub, error) {
	if opts.Store == nil {
		return nil, errors.New("agenthub: Store is required")
	}
	if opts.Encryptor == nil {
		return nil, errors.New("agenthub: Encryptor is required")
	}
	tsWin := opts.TimestampWindow
	if tsWin <= 0 {
		tsWin = DefaultTimestampWindow
	}
	pingInt := opts.WSPingInterval
	if pingInt <= 0 {
		pingInt = defaultWSPingInterval
	}
	pongTimeout := opts.WSPongTimeout
	if pongTimeout <= 0 {
		pongTimeout = defaultWSPongTimeout
	}
	bufSz := opts.OpsBufferSize
	if bufSz <= 0 {
		bufSz = defaultOpsBufferSize
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	checkOrigin := opts.CheckOrigin
	if checkOrigin == nil {
		// Non-browser agents do not send Origin headers; allow empty Origin and reject mismatched browser origins.
		checkOrigin = func(r *http.Request) bool {
			return r.Header.Get("Origin") == ""
		}
	}
	return &Hub{
		store:           opts.Store,
		encryptor:       opts.Encryptor,
		nonces:          NewNonceCache(opts.NonceTTL),
		timestampWindow: tsWin,
		wsPingInterval:  pingInt,
		wsPongTimeout:   pongTimeout,
		opsBufferSize:   bufSz,
		now:             nowFn,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  8192,
			WriteBufferSize: 8192,
			CheckOrigin:     checkOrigin,
		},
		wsSessions:     make(map[int64]*wsSession),
		queues:         make(map[int64]*commandQueue),
		pendingReplies: make(map[string]chan Envelope),
		snapshots:      make(map[int64]*ServerSnapshot),
		opsTasks:       make(map[string]*opsStreamHub),
		statsLocks:     make(map[int64]*sync.Mutex),
	}, nil
}

// Close disconnects all active WebSocket sessions and unblocks waiters.
func (h *Hub) Close() {
	if h.closed.Swap(true) {
		return
	}
	h.mu.Lock()
	sessions := make([]*wsSession, 0, len(h.wsSessions))
	for _, s := range h.wsSessions {
		sessions = append(sessions, s)
	}
	h.wsSessions = make(map[int64]*wsSession)
	for id, ch := range h.pendingReplies {
		close(ch)
		delete(h.pendingReplies, id)
	}
	h.mu.Unlock()
	for _, s := range sessions {
		s.close()
	}
}

// OnStatsReport registers a downstream consumer for agent stats.report telemetry.
func (h *Hub) OnStatsReport(fn StatsCallback) {
	if fn == nil {
		return
	}
	h.OnStatsReportE(func(_ context.Context, serverID int64, report StatsReportPayload) error {
		fn(serverID, report)
		return nil
	})
}

// OnStatsReportE registers a synchronous downstream consumer whose error prevents
// claiming ReportID and suppresses stats.report_ack (HTTP 5xx) so the agent retries safely.
func (h *Hub) OnStatsReportE(fn StatsCallbackE) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.statsCallbacksE = append(h.statsCallbacksE, fn)
	h.mu.Unlock()
}

func (h *Hub) getServerStatsLock(serverID int64) *sync.Mutex {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.statsLocks == nil {
		h.statsLocks = make(map[int64]*sync.Mutex)
	}
	mu, ok := h.statsLocks[serverID]
	if !ok {
		mu = &sync.Mutex{}
		h.statsLocks[serverID] = mu
	}
	return mu
}

// OnHeartbeat registers a downstream consumer for agent heartbeat metrics.
func (h *Hub) OnHeartbeat(fn HeartbeatCallback) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.hbCallbacks = append(h.hbCallbacks, fn)
	h.mu.Unlock()
}

// OnForwardStatus registers a downstream consumer for agent forward.status updates.
func (h *Hub) OnForwardStatus(fn ForwardStatusCallback) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.forwardStatusCallbacks = append(h.forwardStatusCallbacks, fn)
	h.mu.Unlock()
}

// OnTunnelSyncResult registers a downstream consumer for agent tunnel.sync_result frames.
func (h *Hub) OnTunnelSyncResult(fn TunnelSyncResultCallback) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.tunnelSyncCallbacks = append(h.tunnelSyncCallbacks, fn)
	h.mu.Unlock()
}

// OnConfigSyncResult registers a downstream consumer for xray.config.sync_result and heartbeat confirmations.
func (h *Hub) OnConfigSyncResult(cb ConfigSyncResultCallback) {
	if cb == nil {
		return
	}
	h.mu.Lock()
	h.configSyncResultCallbacks = append(h.configSyncResultCallbacks, cb)
	h.mu.Unlock()
}

func (h *Hub) fireConfigSyncResultCallbacks(serverID int64, res ConfigSyncResultPayload) {
	h.mu.RLock()
	cbs := append([]ConfigSyncResultCallback(nil), h.configSyncResultCallbacks...)
	h.mu.RUnlock()
	for _, cb := range cbs {
		cb(serverID, res)
	}
}

func (h *Hub) hasStatsReport(ctx context.Context, serverID int64, reportID string) (bool, error) {
	id := strings.TrimSpace(reportID)
	if id == "" {
		return false, nil
	}
	if checker, ok := h.store.(StatsReportChecker); ok {
		return checker.HasProcessedStatsReport(ctx, serverID, id)
	}
	if _, ok := h.store.(StatsReportDeduper); ok {
		return false, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seenReports == nil {
		return false, nil
	}
	_, exists := h.seenReports[serverID][id]
	return exists, nil
}

func (h *Hub) processStatsReport(ctx context.Context, srv *ServerRecord, rep StatsReportPayload, replyTo string, now time.Time) (*Envelope, error) {
	mu := h.getServerStatsLock(srv.ID)
	mu.Lock()
	defer mu.Unlock()

	if runner, ok := h.store.(StatsTxRunner); ok {
		alreadyProcessed, err := runner.RunInStatsTx(ctx, srv.ID, rep.ReportID, now.Unix(), func(txCtx context.Context) error {
			return h.ingestStatsReportTx(txCtx, srv, rep)
		})
		if err != nil {
			return nil, err
		}
		if !alreadyProcessed {
			h.updateStatsSnapshot(srv, rep, now)
		}
		if strings.TrimSpace(rep.ReportID) != "" {
			return h.buildStatsReportAck(srv.ID, replyTo, rep.ReportID, now), nil
		}
		return nil, nil
	}

	dup, err := h.hasStatsReport(ctx, srv.ID, rep.ReportID)
	if err != nil {
		return nil, err
	}
	if dup {
		return h.buildStatsReportAck(srv.ID, replyTo, rep.ReportID, now), nil
	}
	if err := h.ingestStatsReport(ctx, srv, rep, now); err != nil {
		return nil, err
	}
	if _, err := h.claimStatsReport(ctx, srv.ID, rep.ReportID, now.Unix()); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rep.ReportID) != "" {
		return h.buildStatsReportAck(srv.ID, replyTo, rep.ReportID, now), nil
	}
	return nil, nil
}

func (h *Hub) claimStatsReport(ctx context.Context, serverID int64, reportID string, nowUnix int64) (bool, error) {
	id := strings.TrimSpace(reportID)
	if id == "" {
		return false, nil
	}
	if deduper, ok := h.store.(StatsReportDeduper); ok {
		return deduper.ClaimStatsReport(ctx, serverID, id, nowUnix)
	}
	if nowUnix <= 0 {
		nowUnix = h.now().Unix()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seenReports == nil {
		h.seenReports = make(map[int64]map[string]int64)
	}
	bySrv := h.seenReports[serverID]
	if bySrv == nil {
		bySrv = make(map[string]int64)
		h.seenReports[serverID] = bySrv
	}
	if _, exists := bySrv[id]; exists {
		return true, nil
	}
	bySrv[id] = nowUnix
	cutoff := nowUnix - statsReportRetentionSec
	for k, ts := range bySrv {
		if ts < cutoff {
			delete(bySrv, k)
		}
	}
	return false, nil
}

func (h *Hub) buildStatsReportAck(srvID int64, replyTo, reportID string, now time.Time) *Envelope {
	payload, _ := json.Marshal(StatsReportAckPayload{ReportID: reportID, OK: true})
	return &Envelope{
		ID:        uuid.NewString(),
		Type:      MsgStatsReportAck,
		Seq:       h.seqCounter.Add(1),
		Timestamp: now.Unix(),
		ServerID:  srvID,
		ReplyTo:   replyTo,
		Payload:   payload,
	}
}

// SetPullConfigProvider sets the generator for Pull-mode config responses.
func (h *Hub) SetPullConfigProvider(fn PullConfigProvider) {
	h.mu.Lock()
	h.pullProvider = fn
	h.mu.Unlock()
}

// RegisterAgentRoutes mounts all 6 Master <-> Agent endpoints onto mux.
func RegisterAgentRoutes(mux *http.ServeMux, h *Hub) {
	mux.HandleFunc("GET /api/agent/ws", h.HandleWS)
	mux.HandleFunc("POST /api/agent/heartbeat", h.HandleHeartbeat)
	mux.HandleFunc("GET /api/agent/commands", h.HandleCommands)
	mux.HandleFunc("POST /api/agent/report", h.HandleReport)
	mux.HandleFunc("GET /api/agent/config", h.HandlePullConfig)
	mux.HandleFunc("POST /api/agent/pull-report", h.HandlePullReport)
}

func (h *Hub) extractAndVerify(r *http.Request) (*ServerRecord, []byte, error) {
	var body []byte
	if r.Body != nil {
		defer r.Body.Close()
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, maxAgentBodyBytes+1))
		if err != nil {
			return nil, nil, err
		}
		if len(body) > maxAgentBodyBytes {
			return nil, nil, errors.New("request body exceeds limit")
		}
	}
	hdr := Headers{
		Token:     strings.TrimSpace(r.Header.Get(HeaderAgentToken)),
		Timestamp: strings.TrimSpace(r.Header.Get(HeaderTimestamp)),
		Nonce:     strings.TrimSpace(r.Header.Get(HeaderNonce)),
		Signature: strings.TrimSpace(r.Header.Get(HeaderSignature)),
	}
	if hdr.Token == "" || hdr.Timestamp == "" || hdr.Nonce == "" || hdr.Signature == "" {
		return nil, nil, ErrMissingAuthHeader
	}
	tokenHash := HashToken(hdr.Token)
	srv, err := h.store.GetServerByTokenHash(r.Context(), tokenHash)
	if err != nil {
		if errors.Is(err, ErrServerNotFound) {
			return nil, nil, ErrInvalidToken
		}
		return nil, nil, err
	}
	secret, err := h.encryptor.Decrypt(srv.HMACSecretEnc)
	if err != nil {
		return nil, nil, fmt.Errorf("decrypt server HMAC secret: %w", err)
	}
	if err := VerifyRequest(srv.TokenHash, secret, r.Method, r.URL.Path, body, hdr, h.now(), h.timestampWindow, h.nonces); err != nil {
		return nil, nil, err
	}
	return srv, body, nil
}

func writeAgentJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAuthError(w http.ResponseWriter, err error) {
	status := http.StatusUnauthorized
	switch {
	case errors.Is(err, ErrReplayNonce):
		status = http.StatusConflict
	case errors.Is(err, ErrInvalidTimestamp), errors.Is(err, ErrMissingAuthHeader), errors.Is(err, ErrInvalidToken), errors.Is(err, ErrInvalidSignature), errors.Is(err, ErrInvalidNonce):
		status = http.StatusUnauthorized
	default:
		if strings.Contains(err.Error(), "exceeds limit") {
			status = http.StatusRequestEntityTooLarge
		}
	}
	writeAgentJSON(w, status, map[string]string{"error": err.Error()})
}

func (h *Hub) buildRegisterAck(srv *ServerRecord, agentConfigVer int64) RegisterAckPayload {
	return RegisterAckPayload{
		ServerID:             srv.ID,
		Role:                 srv.Role,
		CommMode:             srv.CommMode,
		XrayMode:             srv.XrayMode,
		AgentDomain:          srv.AgentDomain,
		BackupMasterURLs:     append([]string(nil), srv.BackupMasterURLs...),
		ConfigVersion:        srv.ConfigVersion,
		HeartbeatIntervalSec: defaultHeartbeatSec,
		StatsIntervalSec:     defaultStatsSec,
		PullIntervalSec:      defaultPullSec,
		TrafficLimitBytes:    srv.TrafficLimitBytes,
		NeedConfigSync:       agentConfigVer < srv.ConfigVersion,
	}
}

// HandleWS upgrades authenticated WebSocket agent connections and manages read/write pumps.
func (h *Hub) HandleWS(w http.ResponseWriter, r *http.Request) {
	if h.closed.Load() {
		writeAgentJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hub shutting down"})
		return
	}
	srv, _, err := h.extractAndVerify(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	sess := &wsSession{
		serverID:     srv.ID,
		role:         srv.Role,
		conn:         conn,
		send:         make(chan []byte, 512),
		inboundQueue: newInboundQueue(),
		done:         make(chan struct{}),
	}

	h.mu.Lock()
	old := h.wsSessions[srv.ID]
	h.wsSessions[srv.ID] = sess
	snap := h.ensureSnapshotLocked(srv)
	snap.Connected = true
	snap.Status = StatusOnline
	snap.LastSeenAt = h.now()
	h.mu.Unlock()
	if old != nil {
		old.close()
	}

	_ = h.store.UpdateServerStatus(r.Context(), srv.ID, StatusOnline, h.now())

	// Flush any commands queued while the agent was offline.
	if q := h.getQueue(srv.ID); q != nil {
		for _, env := range q.drain() {
			if raw, err := json.Marshal(env); err == nil {
				select {
				case sess.send <- raw:
				default:
				}
			}
		}
	}

	go h.wsWritePump(sess)
	go h.wsInboundWorker(r.Context(), srv, sess)
	h.wsReadPump(r.Context(), srv, sess)

	// Cleanup on disconnect (only if this session is still the active one).
	h.mu.Lock()
	if h.wsSessions[srv.ID] == sess {
		delete(h.wsSessions, srv.ID)
		if snap := h.snapshots[srv.ID]; snap != nil {
			snap.Connected = false
			snap.Status = StatusOffline
		}
		h.mu.Unlock()
		_ = h.store.UpdateServerStatus(context.Background(), srv.ID, StatusOffline, h.now())
	} else {
		h.mu.Unlock()
	}
	sess.close()
}

func (h *Hub) wsWritePump(sess *wsSession) {
	ticker := time.NewTicker(h.wsPingInterval)
	defer func() {
		ticker.Stop()
		sess.close()
	}()
	for {
		select {
		case <-sess.done:
			return
		case msg := <-sess.send:
			_ = sess.conn.SetWriteDeadline(time.Now().Add(defaultWSWriteTimeout))
			if err := sess.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-ticker.C:
			_ = sess.conn.SetWriteDeadline(time.Now().Add(defaultWSWriteTimeout))
			if err := sess.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (h *Hub) wsInboundWorker(ctx context.Context, srv *ServerRecord, sess *wsSession) {
	for {
		env, ok := sess.inboundQueue.pop(sess.done)
		if !ok {
			return
		}
		ack, err := h.processIncomingEnvelope(ctx, srv, env)
		if err != nil || ack == nil {
			continue
		}
		raw, merr := json.Marshal(ack)
		if merr != nil {
			continue
		}
		// Never drop MsgStatsReportAck via default:; wait for write pump or session close.
		select {
		case sess.send <- raw:
		case <-sess.done:
			return
		}
	}
}

func isInlineRPCReplyType(msgType string) bool {
	switch msgType {
	case MsgXrayConfigSyncResult,
		MsgXrayInboundsScanResp,
		MsgAgentLogsResp,
		MsgRealityProbeResp,
		MsgForwardSyncResult,
		MsgTunnelSyncResult,
		MsgForwardHopProbeResp,
		MsgForwardIperf3Resp,
		MsgProbeNetcheckResp,
		MsgOpsStream:
		return true
	default:
		return false
	}
}

func (h *Hub) wsReadPump(ctx context.Context, srv *ServerRecord, sess *wsSession) {
	sess.conn.SetReadLimit(maxAgentBodyBytes)
	_ = sess.conn.SetReadDeadline(time.Now().Add(h.wsPongTimeout))
	sess.conn.SetPongHandler(func(string) error {
		return sess.conn.SetReadDeadline(time.Now().Add(h.wsPongTimeout))
	})
	for {
		_, data, err := sess.conn.ReadMessage()
		if err != nil {
			return
		}
		_ = sess.conn.SetReadDeadline(time.Now().Add(h.wsPongTimeout))
		var env Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		env.ServerID = srv.ID
		// Deliver RPC replies inline and non-blockingly immediately so wsReadPump
		// can never stall behind queued stats/heartbeat frames.
		if env.ReplyTo != "" || isInlineRPCReplyType(env.Type) {
			if ack, err := h.processIncomingEnvelope(ctx, srv, env); err == nil && ack != nil {
				if raw, merr := json.Marshal(ack); merr == nil {
					select {
					case sess.send <- raw:
					case <-sess.done:
						return
					default:
					}
				}
			}
			continue
		}
		// Offload stats reports and heartbeats into the non-blocking bounded FIFO deque
		// so wsReadPump immediately continues reading xray.config.sync_result frames.
		if env.Type == MsgStatsReport || env.Type == MsgAgentHeartbeat {
			if !sess.inboundQueue.push(env, len(data)) {
				// Hard memory/frame cap hit: disconnect slow session so the agent retries unacked reports.
				return
			}
			continue
		}
		if ack, err := h.processIncomingEnvelope(ctx, srv, env); err == nil && ack != nil {
			if raw, merr := json.Marshal(ack); merr == nil {
				select {
				case sess.send <- raw:
				case <-sess.done:
					return
				default:
				}
			}
		}
	}
}

func (h *Hub) ensureSnapshotLocked(srv *ServerRecord) *ServerSnapshot {
	snap, ok := h.snapshots[srv.ID]
	if !ok {
		snap = &ServerSnapshot{
			ServerID:    srv.ID,
			Status:      srv.Status,
			CommMode:    srv.CommMode,
			Role:        srv.Role,
			XrayMode:    srv.XrayMode,
			OnlineUsers: make(map[string]OnlineUserSnapshot),
		}
		h.snapshots[srv.ID] = snap
	}
	snap.CommMode = srv.CommMode
	snap.Role = srv.Role
	return snap
}

func (h *Hub) processIncomingEnvelope(ctx context.Context, srv *ServerRecord, env Envelope) (*Envelope, error) {
	now := h.now()
	// Deliver RPC response to any waiting caller.
	if env.ReplyTo != "" {
		h.mu.Lock()
		ch, ok := h.pendingReplies[env.ReplyTo]
		if ok {
			delete(h.pendingReplies, env.ReplyTo)
		}
		h.mu.Unlock()
		if ok {
			select {
			case ch <- env:
			default:
			}
		}
	}

	switch env.Type {
	case MsgAgentRegister:
		var reg RegisterPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &reg); err != nil {
				return nil, err
			}
		}
		capsJSON, _ := json.Marshal(reg.Capabilities)
		xrayMode := reg.XrayMode
		if xrayMode == "" {
			xrayMode = srv.XrayMode
		}
		_ = h.store.UpdateServerRegister(ctx, srv.ID, reg.AgentVersion, reg.XrayVersion, xrayMode, string(capsJSON), reg.ConfigVersion, now)
		if latest, err := h.store.GetServerByID(ctx, srv.ID); err == nil {
			srv = latest
		}
		h.mu.Lock()
		snap := h.ensureSnapshotLocked(srv)
		snap.Status = StatusOnline
		snap.XrayMode = xrayMode
		snap.LastSeenAt = now
		h.mu.Unlock()

		ackPayload, _ := json.Marshal(h.buildRegisterAck(srv, reg.ConfigVersion))
		return &Envelope{
			ID:        uuid.NewString(),
			Type:      MsgAgentRegisterAck,
			Seq:       h.seqCounter.Add(1),
			Timestamp: now.Unix(),
			ServerID:  srv.ID,
			ReplyTo:   env.ID,
			Payload:   ackPayload,
		}, nil

	case MsgAgentHeartbeat:
		var hb HeartbeatPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &hb); err != nil {
				return nil, err
			}
		}
		h.ingestHeartbeat(ctx, srv, hb, now)
		return nil, nil

	case MsgStatsReport:
		var rep StatsReportPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &rep); err != nil {
				return nil, fmt.Errorf("%w: %v", errInvalidReportPayload, err)
			}
		}
		return h.processStatsReport(ctx, srv, rep, env.ID, now)

	case MsgXrayConfigSyncResult:
		var res ConfigSyncResultPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &res); err != nil {
				return nil, err
			}
		}
		h.fireConfigSyncResultCallbacks(srv.ID, res)
		return nil, nil

	case MsgOpsStream:
		var stream OpsStreamPayload
		if err := json.Unmarshal(env.Payload, &stream); err != nil {
			return nil, err
		}
		h.publishOpsEvent(srv.ID, stream)
		return nil, nil

	case MsgForwardStatus, MsgForwardSyncResult:
		var fs ForwardStatusPayload
		if err := json.Unmarshal(env.Payload, &fs); err != nil {
			return nil, err
		}
		h.mu.Lock()
		snap := h.ensureSnapshotLocked(srv)
		snap.ForwardStatus = &fs
		snap.LastSeenAt = now
		cbs := append([]ForwardStatusCallback(nil), h.forwardStatusCallbacks...)
		h.mu.Unlock()
		for _, cb := range cbs {
			cb(srv.ID, fs)
		}
		return nil, nil

	case MsgTunnelSyncResult:
		h.mu.RLock()
		cbs := append([]TunnelSyncResultCallback(nil), h.tunnelSyncCallbacks...)
		h.mu.RUnlock()
		for _, cb := range cbs {
			cb(srv.ID, append(json.RawMessage(nil), env.Payload...))
		}
		return nil, nil
	}
	return nil, nil
}

func (h *Hub) ingestHeartbeat(ctx context.Context, srv *ServerRecord, hb HeartbeatPayload, now time.Time) {
	metricsJSON, _ := json.Marshal(hb)
	_ = h.store.UpdateServerHeartbeat(ctx, srv.ID, StatusOnline, hb.XrayMode, string(metricsJSON), hb.ConfigVersion, now)
	h.mu.Lock()
	snap := h.ensureSnapshotLocked(srv)
	snap.Status = StatusOnline
	snap.Metrics = hb
	if hb.XrayMode != "" {
		snap.XrayMode = hb.XrayMode
	}
	snap.LastSeenAt = now
	cbs := append([]HeartbeatCallback(nil), h.hbCallbacks...)
	h.mu.Unlock()
	for _, cb := range cbs {
		cb(srv.ID, hb)
	}
	if hb.XrayRunning && hb.ConfigVersion > 0 {
		h.fireConfigSyncResultCallbacks(srv.ID, ConfigSyncResultPayload{
			OK:         true,
			Version:    hb.ConfigVersion,
			ConfigHash: hb.ConfigHash,
		})
	}
}

func unescapeRuntimeEmailPart(s string) string {
	if !strings.ContainsRune(s, '~') {
		return strings.TrimSpace(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '~' && i+1 < len(s) {
			switch s[i+1] {
			case 't':
				b.WriteByte('~')
				i++
				continue
			case 'c':
				b.WriteByte(':')
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return strings.TrimSpace(b.String())
}

// splitCompositeEmail decodes both canonical Contract 1 ("~~" / "~0." with ~t->~ and ~c->:)
// and legacy ("::") composite runtime emails back into (inboundTag, baseEmail).
func splitCompositeEmail(raw string) (inboundTag, baseEmail string) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "~0.") {
		return "", unescapeRuntimeEmailPart(raw[3:])
	}
	if idx := strings.Index(raw, "~~"); idx > 0 {
		return unescapeRuntimeEmailPart(raw[:idx]), unescapeRuntimeEmailPart(raw[idx+2:])
	}
	if idx := strings.Index(raw, "::"); idx > 0 {
		return strings.TrimSpace(raw[:idx]), strings.TrimSpace(raw[idx+2:])
	}
	return "", raw
}

func (h *Hub) ingestStatsReportTx(ctx context.Context, srv *ServerRecord, rep StatsReportPayload) error {
	h.mu.RLock()
	cbs := append([]StatsCallbackE(nil), h.statsCallbacksE...)
	h.mu.RUnlock()

	for _, cb := range cbs {
		if err := cb(ctx, srv.ID, rep); err != nil {
			return err
		}
	}

	var totalUp, totalDown int64
	if srv.TrafficSource == "nic" {
		totalUp = rep.NICDelta.Rx
		totalDown = rep.NICDelta.Tx
	} else {
		for _, u := range rep.UserDeltas {
			totalUp += u.UpBytes
			totalDown += u.DownBytes
		}
		if totalUp == 0 && totalDown == 0 && len(rep.InboundDeltas) > 0 {
			for _, inb := range rep.InboundDeltas {
				totalUp += inb.UpBytes
				totalDown += inb.DownBytes
			}
		}
	}
	if totalUp > 0 || totalDown > 0 {
		if err := h.store.AddServerTraffic(ctx, srv.ID, totalUp, totalDown); err != nil {
			return err
		}
	}
	return nil
}

func (h *Hub) updateStatsSnapshot(srv *ServerRecord, rep StatsReportPayload, now time.Time) {
	h.mu.Lock()
	snap := h.ensureSnapshotLocked(srv)
	snap.LastSeenAt = now
	snap.Status = StatusOnline
	updated := make(map[string]OnlineUserSnapshot, len(rep.UserDeltas))
	ipSets := make(map[string]map[string]struct{}, len(rep.UserDeltas))
	for _, u := range rep.UserDeltas {
		if u.ActiveConns <= 0 && len(u.OnlineIPs) == 0 && u.PeakUpBps <= 0 && u.PeakDownBps <= 0 {
			continue
		}
		_, baseEmail := splitCompositeEmail(u.Email)
		if baseEmail == "" {
			continue
		}
		cur := updated[baseEmail]
		cur.Email = baseEmail
		cur.ActiveConns += u.ActiveConns
		cur.PeakUpBps += u.PeakUpBps
		cur.PeakDownBps += u.PeakDownBps
		cur.UpdatedAt = now.Unix()
		seen := ipSets[baseEmail]
		if seen == nil {
			seen = make(map[string]struct{}, len(u.OnlineIPs))
			ipSets[baseEmail] = seen
		}
		for _, rawIP := range u.OnlineIPs {
			ip := strings.TrimSpace(rawIP)
			if ip == "" {
				continue
			}
			if _, exists := seen[ip]; exists {
				continue
			}
			seen[ip] = struct{}{}
			cur.OnlineIPs = append(cur.OnlineIPs, ip)
		}
		updated[baseEmail] = cur
	}
	snap.OnlineUsers = updated
	h.mu.Unlock()
}

func (h *Hub) ingestStatsReport(ctx context.Context, srv *ServerRecord, rep StatsReportPayload, now time.Time) error {
	if err := h.ingestStatsReportTx(ctx, srv, rep); err != nil {
		return err
	}
	h.updateStatsSnapshot(srv, rep, now)
	return nil
}

func (h *Hub) publishOpsEvent(serverID int64, ev OpsStreamPayload) {
	h.mu.Lock()
	task, ok := h.opsTasks[ev.TaskID]
	if !ok {
		task = newOpsStreamHub(serverID, ev.TaskID, "", h.opsBufferSize)
		h.opsTasks[ev.TaskID] = task
	}
	h.mu.Unlock()
	if task.serverID != serverID {
		return
	}
	task.publish(ev)
}

// HandleHeartbeat processes HTTP-mode agent heartbeats (POST /api/agent/heartbeat).
func (h *Hub) HandleHeartbeat(w http.ResponseWriter, r *http.Request) {
	srv, body, err := h.extractAndVerify(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	var hb HeartbeatPayload
	// Accept either raw HeartbeatPayload or Envelope wrapping HeartbeatPayload.
	var env Envelope
	if err := json.Unmarshal(body, &env); err == nil && env.Type == MsgAgentHeartbeat && len(env.Payload) > 0 {
		if err := json.Unmarshal(env.Payload, &hb); err != nil {
			writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid heartbeat payload"})
			return
		}
	} else if err := json.Unmarshal(body, &hb); err != nil {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid heartbeat body"})
		return
	}
	h.ingestHeartbeat(r.Context(), srv, hb, h.now())
	writeAgentJSON(w, http.StatusOK, h.buildRegisterAck(srv, hb.ConfigVersion))
}

// HandleCommands supports HTTP-mode immediate or long-poll command retrieval (GET /api/agent/commands).
func (h *Hub) HandleCommands(w http.ResponseWriter, r *http.Request) {
	srv, _, err := h.extractAndVerify(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	q := h.getOrCreateQueue(srv.ID)
	if cmds := q.drain(); len(cmds) > 0 {
		writeAgentJSON(w, http.StatusOK, map[string]any{"commands": cmds})
		return
	}
	waitSec := 0
	if raw := r.URL.Query().Get("wait"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			waitSec = n
		}
	}
	waitDur := time.Duration(waitSec) * time.Second
	if waitDur > defaultLongPollMax {
		waitDur = defaultLongPollMax
	}
	if waitDur > 0 {
		timer := time.NewTimer(waitDur)
		defer timer.Stop()
		select {
		case <-q.waitCh():
		case <-timer.C:
		case <-r.Context().Done():
			return
		}
	}
	cmds := q.drain()
	if cmds == nil {
		cmds = []Envelope{}
	}
	writeAgentJSON(w, http.StatusOK, map[string]any{"commands": cmds})
}

// HandleReport processes HTTP-mode agent reports (POST /api/agent/report).
func (h *Hub) HandleReport(w http.ResponseWriter, r *http.Request) {
	srv, body, err := h.extractAndVerify(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	h.handleReportBody(w, r, srv, body)
}

// HandlePullReport processes Pull-mode agent telemetry/report uploads (POST /api/agent/pull-report).
func (h *Hub) HandlePullReport(w http.ResponseWriter, r *http.Request) {
	srv, body, err := h.extractAndVerify(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	h.handleReportBody(w, r, srv, body)
}

func (h *Hub) handleReportBody(w http.ResponseWriter, r *http.Request, srv *ServerRecord, body []byte) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": "empty report body"})
		return
	}
	var envs []Envelope
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &envs); err != nil {
			writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid report array"})
			return
		}
	} else {
		var env Envelope
		if err := json.Unmarshal(trimmed, &env); err == nil && env.Type != "" {
			envs = []Envelope{env}
		} else {
			// Fallback: direct StatsReportPayload.
			var rep StatsReportPayload
			if err := json.Unmarshal(trimmed, &rep); err != nil {
				writeAgentJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid report payload"})
				return
			}
			now := h.now()
			ack, derr := h.processStatsReport(r.Context(), srv, rep, "", now)
			if derr != nil {
				writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"error": derr.Error()})
				return
			}
			acks := make([]Envelope, 0, 1)
			if ack != nil {
				acks = append(acks, *ack)
			}
			writeAgentJSON(w, http.StatusOK, map[string]any{"ok": true, "processed": 1, "acks": acks})
			return
		}
	}
	acks := make([]Envelope, 0)
	for _, env := range envs {
		env.ServerID = srv.ID
		ack, err := h.processIncomingEnvelope(r.Context(), srv, env)
		if err != nil {
			status := http.StatusBadRequest
			if env.Type == MsgStatsReport && !errors.Is(err, errInvalidReportPayload) {
				status = http.StatusInternalServerError
			}
			writeAgentJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		if ack != nil {
			acks = append(acks, *ack)
		}
	}
	writeAgentJSON(w, http.StatusOK, map[string]any{"ok": true, "processed": len(envs), "acks": acks})
}

func filterStaleConfigSyncCommands(cmds []Envelope, fullConfigVersion int64) []Envelope {
	if len(cmds) == 0 || fullConfigVersion <= 0 {
		return cmds
	}
	out := make([]Envelope, 0, len(cmds))
	for _, env := range cmds {
		if env.Type == MsgXrayConfigSync && len(env.Payload) > 0 {
			var p ConfigSyncPayload
			if json.Unmarshal(env.Payload, &p) == nil && p.Version > 0 && p.Version <= fullConfigVersion {
				continue
			}
		}
		out = append(out, env)
	}
	return out
}

// HandlePullConfig returns incremental or full config for Pull-mode agents (GET /api/agent/config?version=<v>).
func (h *Hub) HandlePullConfig(w http.ResponseWriter, r *http.Request) {
	srv, _, err := h.extractAndVerify(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	var clientVer int64
	if raw := r.URL.Query().Get("version"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			clientVer = v
		}
	}
	h.mu.RLock()
	provider := h.pullProvider
	h.mu.RUnlock()

	var resp *PullConfigResponse
	if provider != nil {
		resp, err = provider(r.Context(), srv.ID, clientVer)
		if err != nil {
			writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	pending := h.getOrCreateQueue(srv.ID).drain()
	if resp == nil {
		resp = &PullConfigResponse{
			UpToDate:             clientVer >= srv.ConfigVersion,
			Version:              srv.ConfigVersion,
			Role:                 srv.Role,
			XrayMode:             srv.XrayMode,
			AgentDomain:          srv.AgentDomain,
			BackupMasterURLs:     append([]string(nil), srv.BackupMasterURLs...),
			HeartbeatIntervalSec: defaultHeartbeatSec,
			StatsIntervalSec:     defaultStatsSec,
			PullIntervalSec:      defaultPullSec,
		}
	}
	if len(resp.Config) > 0 && resp.Version > 0 {
		pending = filterStaleConfigSyncCommands(pending, resp.Version)
	}
	if len(pending) > 0 {
		resp.PendingCommands = pending
		resp.UpToDate = false
	}
	writeAgentJSON(w, http.StatusOK, resp)
}

// HandleOpsStreamSSE broadcasts real-time ops.stream events over text/event-stream with replay support.
func (h *Hub) HandleOpsStreamSSE(w http.ResponseWriter, r *http.Request, serverID int64, taskID string) {
	h.mu.RLock()
	task, ok := h.opsTasks[taskID]
	h.mu.RUnlock()
	if !ok || task.serverID != serverID {
		writeAgentJSON(w, http.StatusNotFound, map[string]string{"error": ErrUnknownTask.Error()})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	var afterSeq uint64
	if raw := r.URL.Query().Get("after_seq"); raw != "" {
		afterSeq, _ = strconv.ParseUint(raw, 10, 64)
	} else if raw := r.Header.Get("Last-Event-ID"); raw != "" {
		afterSeq, _ = strconv.ParseUint(raw, 10, 64)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	replay, ch, done := task.subscribe(afterSeq)
	defer task.unsubscribe(ch)

	writeEvent := func(ev OpsStreamPayload) bool {
		b, err := json.Marshal(ev)
		if err != nil {
			return false
		}
		eventName := "ops"
		if ev.Done {
			eventName = "done"
		}
		_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, eventName, string(b))
		if err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	for _, ev := range replay {
		if !writeEvent(ev) {
			return
		}
	}
	if done {
		return
	}
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			if !writeEvent(ev) {
				return
			}
			if ev.Done {
				return
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (h *Hub) getQueue(serverID int64) *commandQueue {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.queues[serverID]
}

func (h *Hub) getOrCreateQueue(serverID int64) *commandQueue {
	h.mu.Lock()
	defer h.mu.Unlock()
	q, ok := h.queues[serverID]
	if !ok {
		q = newCommandQueue()
		h.queues[serverID] = q
	}
	return q
}

func (h *Hub) buildAndSend(ctx context.Context, serverID int64, msgType, op string, payload any) (*ServerRecord, Envelope, error) {
	if h.closed.Load() {
		return nil, Envelope{}, ErrRequestClosed
	}
	srv, err := h.store.GetServerByID(ctx, serverID)
	if err != nil {
		return nil, Envelope{}, err
	}
	if err := CheckRolePermission(srv.Role, msgType, op); err != nil {
		return nil, Envelope{}, err
	}
	var raw json.RawMessage
	if payload != nil {
		raw, err = json.Marshal(payload)
		if err != nil {
			return nil, Envelope{}, err
		}
	}
	env := Envelope{
		ID:        uuid.NewString(),
		Type:      msgType,
		Seq:       h.seqCounter.Add(1),
		Timestamp: h.now().Unix(),
		ServerID:  serverID,
		Payload:   raw,
	}
	h.mu.RLock()
	sess := h.wsSessions[serverID]
	h.mu.RUnlock()

	if sess != nil {
		env.Seq = sess.seq.Add(1)
		data, err := json.Marshal(env)
		if err != nil {
			return nil, Envelope{}, err
		}
		select {
		case sess.send <- data:
			return srv, env, nil
		default:
			// Backpressure fallback: persist into command queue.
		}
	}
	h.getOrCreateQueue(serverID).push(env)
	return srv, env, nil
}

// DispatchCommand checks role permissions and sends or queues a control command, returning its msg ID.
func (h *Hub) DispatchCommand(ctx context.Context, serverID int64, msgType string, payload any) (string, error) {
	op := ""
	if p, ok := payload.(OpsExecPayload); ok {
		op = p.Op
	} else if p, ok := payload.(*OpsExecPayload); ok && p != nil {
		op = p.Op
	}
	_, env, err := h.buildAndSend(ctx, serverID, msgType, op, payload)
	if err != nil {
		return "", err
	}
	return env.ID, nil
}

// RequestCommand dispatches a command and waits for the matching reply_to envelope.
func (h *Hub) RequestCommand(ctx context.Context, serverID int64, msgType string, payload any, timeout time.Duration) (Envelope, error) {
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	op := ""
	if p, ok := payload.(OpsExecPayload); ok {
		op = p.Op
	}
	srv, err := h.store.GetServerByID(ctx, serverID)
	if err != nil {
		return Envelope{}, err
	}
	if err := CheckRolePermission(srv.Role, msgType, op); err != nil {
		return Envelope{}, err
	}
	var raw json.RawMessage
	if payload != nil {
		raw, err = json.Marshal(payload)
		if err != nil {
			return Envelope{}, err
		}
	}
	msgID := uuid.NewString()
	replyCh := make(chan Envelope, 1)
	h.mu.Lock()
	h.pendingReplies[msgID] = replyCh
	sess := h.wsSessions[serverID]
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pendingReplies, msgID)
		h.mu.Unlock()
	}()

	env := Envelope{
		ID:        msgID,
		Type:      msgType,
		Seq:       h.seqCounter.Add(1),
		Timestamp: h.now().Unix(),
		ServerID:  serverID,
		Payload:   raw,
	}
	if sess != nil {
		env.Seq = sess.seq.Add(1)
		data, err := json.Marshal(env)
		if err != nil {
			return Envelope{}, err
		}
		select {
		case sess.send <- data:
		default:
			h.getOrCreateQueue(serverID).push(env)
		}
	} else {
		h.getOrCreateQueue(serverID).push(env)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case resp, ok := <-replyCh:
		if !ok {
			return Envelope{}, ErrRequestClosed
		}
		return resp, nil
	case <-reqCtx.Done():
		return Envelope{}, reqCtx.Err()
	}
}

// SwitchXrayMode commands an agent to hot-switch between embedded and external Xray.
func (h *Hub) SwitchXrayMode(ctx context.Context, serverID int64, req ModeSwitchPayload) (string, error) {
	if req.TargetMode != XrayEmbedded && req.TargetMode != XrayExternal {
		return "", fmt.Errorf("%w: %q", ErrInvalidXrayMode, req.TargetMode)
	}
	return h.DispatchCommand(ctx, serverID, MsgXrayModeSwitch, req)
}

// SyncXrayConfig increments server config_version and dispatches full/delta xray.config.sync.
func (h *Hub) SyncXrayConfig(ctx context.Context, serverID int64, req ConfigSyncPayload) (string, error) {
	if req.Mode != "full" && req.Mode != "delta" {
		return "", fmt.Errorf("invalid sync mode %q: expected full or delta", req.Mode)
	}
	if req.Version <= 0 {
		if req.Mode == "delta" {
			base, next, err := h.store.NextDeltaConfigVersion(ctx, serverID)
			if err != nil {
				return "", err
			}
			if req.BaseVersion == 0 {
				req.BaseVersion = base
			}
			req.Version = next
		} else if req.ConfigHash != "" {
			ver, _, err := h.store.EnsureFullConfigVersion(ctx, serverID, req.ConfigHash)
			if err != nil {
				return "", err
			}
			req.Version = ver
		} else {
			ver, err := h.store.IncrementConfigVersion(ctx, serverID)
			if err != nil {
				return "", err
			}
			req.Version = ver
		}
	}
	return h.DispatchCommand(ctx, serverID, MsgXrayConfigSync, req)
}

// HasActiveWSSession reports whether serverID currently has an active WebSocket control session.
func (h *Hub) HasActiveWSSession(serverID int64) bool {
	return h.IsServerConnected(serverID)
}

// SyncXrayConfigConfirmed sends xray.config.sync and waits for the agent's business ACK when connected via WS.
// For offline or HTTP/Pull servers, it queues the command and returns (nil, ErrSyncQueuedOffline).
func (h *Hub) SyncXrayConfigConfirmed(ctx context.Context, serverID int64, req ConfigSyncPayload, timeout time.Duration) (*ConfigSyncResultPayload, error) {
	if req.Mode != "full" && req.Mode != "delta" {
		return nil, fmt.Errorf("invalid sync mode %q: expected full or delta", req.Mode)
	}
	if req.Version <= 0 {
		if req.Mode == "delta" {
			base, next, err := h.store.NextDeltaConfigVersion(ctx, serverID)
			if err != nil {
				return nil, err
			}
			if req.BaseVersion == 0 {
				req.BaseVersion = base
			}
			req.Version = next
		} else if req.ConfigHash != "" {
			ver, _, err := h.store.EnsureFullConfigVersion(ctx, serverID, req.ConfigHash)
			if err != nil {
				return nil, err
			}
			req.Version = ver
		} else {
			ver, err := h.store.IncrementConfigVersion(ctx, serverID)
			if err != nil {
				return nil, err
			}
			req.Version = ver
		}
	}
	if !h.HasActiveWSSession(serverID) {
		if _, err := h.DispatchCommand(ctx, serverID, MsgXrayConfigSync, req); err != nil {
			return nil, err
		}
		return nil, ErrSyncQueuedOffline
	}
	resp, err := h.RequestCommand(ctx, serverID, MsgXrayConfigSync, req, timeout)
	if err != nil {
		return nil, err
	}
	var res ConfigSyncResultPayload
	if len(resp.Payload) > 0 {
		if err := json.Unmarshal(resp.Payload, &res); err != nil {
			return nil, fmt.Errorf("decode xray.config.sync_result: %w", err)
		}
	}
	if res.Version <= 0 {
		res.Version = req.Version
	}
	if !res.OK {
		return &res, fmt.Errorf("%w: %s", ErrAgentSyncRejected, res.Error)
	}
	if resp.Type != MsgXrayConfigSyncResult {
		h.fireConfigSyncResultCallbacks(serverID, res)
	}
	return &res, nil
}

// ScanXrayInbounds asks an agent to scan currently running Xray inbounds for claiming.
func (h *Hub) ScanXrayInbounds(ctx context.Context, serverID int64, includeUsers bool, timeout time.Duration) (*ScanResultPayload, error) {
	resp, err := h.RequestCommand(ctx, serverID, MsgXrayInboundsScan, ScanInboundsPayload{IncludeUsers: includeUsers}, timeout)
	if err != nil {
		return nil, err
	}
	var out ScanResultPayload
	if err := json.Unmarshal(resp.Payload, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FetchAgentLogs requests recent ring-buffer logs from an online agent via agent.logs / agent.logs_result.
func (h *Hub) FetchAgentLogs(ctx context.Context, serverID int64, req AgentLogsRequest, timeout ...time.Duration) (*AgentLogsResponse, error) {
	if req.Lines <= 0 {
		req.Lines = 200
	}
	if req.Lines > 2000 {
		req.Lines = 2000
	}
	req.Level = strings.TrimSpace(req.Level)
	req.Query = strings.TrimSpace(req.Query)
	to := 10 * time.Second
	if len(timeout) > 0 && timeout[0] > 0 {
		to = timeout[0]
	}
	resp, err := h.RequestCommand(ctx, serverID, MsgAgentLogs, req, to)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("fetch agent logs timed out: %w", err)
		}
		return nil, err
	}
	var out AgentLogsResponse
	if len(resp.Payload) > 0 {
		if err := json.Unmarshal(resp.Payload, &out); err != nil {
			return nil, fmt.Errorf("decode agent logs response: %w", err)
		}
	}
	if out.Lines == nil {
		out.Lines = []AgentLogEntry{}
	}
	if out.RawLines == nil {
		out.RawLines = []string{}
	}
	return &out, nil
}

// PushRateLimits hot-pushes merged rate limit rules to an agent.
func (h *Hub) PushRateLimits(ctx context.Context, serverID int64, req RateLimitPushPayload) (string, error) {
	return h.DispatchCommand(ctx, serverID, MsgRateLimitPush, req)
}

// ProbeReality dispatches 16-concurrency Reality domain probing (clamped to <=4 for lite_landing).
func (h *Hub) ProbeReality(ctx context.Context, serverID int64, domains []string, concurrency, timeoutMs int) (*RealityProbeResponse, error) {
	srv, err := h.store.GetServerByID(ctx, serverID)
	if err != nil {
		return nil, err
	}
	for _, d := range domains {
		if err := ValidateDomainHost(ctx, d, SSRFOptions{SkipDNSLookup: true}); err != nil {
			return nil, fmt.Errorf("invalid probe domain %q: %w", d, err)
		}
	}
	if concurrency <= 0 {
		concurrency = defaultProbeCon
	}
	if concurrency > maxProbeCon {
		concurrency = maxProbeCon
	}
	if srv.Role == RoleLiteLanding && concurrency > liteLandingMaxProbeCon {
		concurrency = liteLandingMaxProbeCon
	}
	if timeoutMs <= 0 {
		timeoutMs = 3000
	}
	payload := RealityProbePayload{
		TaskID:      uuid.NewString(),
		Domains:     domains,
		Concurrency: concurrency,
		TimeoutMs:   timeoutMs,
	}
	resp, err := h.RequestCommand(ctx, serverID, MsgRealityProbe, payload, time.Duration(timeoutMs+5000)*time.Millisecond)
	if err != nil {
		return nil, err
	}
	var out RealityProbeResponse
	if err := json.Unmarshal(resp.Payload, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeployNginx pushes Nginx site configs, self-steal sockets, and ACME certificates atomically.
func (h *Hub) DeployNginx(ctx context.Context, serverID int64, req NginxDeployPayload) (string, error) {
	return h.DispatchCommand(ctx, serverID, MsgNginxDeploy, req)
}

// SyncForwards dispatches port forwarding rules with auto-fallback engine configuration.
func (h *Hub) SyncForwards(ctx context.Context, serverID int64, req ForwardSyncPayload) (string, error) {
	return h.DispatchCommand(ctx, serverID, MsgForwardSync, req)
}

// StartOpsTask creates a ring-buffered SSE stream and dispatches a whitelisted ops.exec command.
func (h *Hub) StartOpsTask(ctx context.Context, serverID int64, op string, params map[string]string) (string, error) {
	taskID := uuid.NewString()
	task := newOpsStreamHub(serverID, taskID, op, h.opsBufferSize)
	h.mu.Lock()
	h.opsTasks[taskID] = task
	h.mu.Unlock()

	payload := OpsExecPayload{
		TaskID: taskID,
		Op:     op,
		Params: params,
	}
	_, _, err := h.buildAndSend(ctx, serverID, MsgOpsExec, op, payload)
	if err != nil {
		h.mu.Lock()
		delete(h.opsTasks, taskID)
		h.mu.Unlock()
		return "", err
	}
	task.publish(OpsStreamPayload{
		TaskID:   taskID,
		Seq:      0,
		Stream:   "status",
		Line:     "dispatched " + op,
		Progress: 0,
		Done:     false,
	})
	return taskID, nil
}

// GetLiveSnapshot returns a deep copy of live telemetry and online users/IPs for a server.
func (h *Hub) GetLiveSnapshot(serverID int64) (ServerSnapshot, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	snap, ok := h.snapshots[serverID]
	if !ok {
		return ServerSnapshot{}, false
	}
	cp := *snap
	cp.OnlineUsers = make(map[string]OnlineUserSnapshot, len(snap.OnlineUsers))
	for k, v := range snap.OnlineUsers {
		ips := make([]string, len(v.OnlineIPs))
		copy(ips, v.OnlineIPs)
		v.OnlineIPs = ips
		cp.OnlineUsers[k] = v
	}
	if snap.ForwardStatus != nil {
		fs := *snap.ForwardStatus
		if fs.RuleBytes != nil {
			rb := make(map[string]int64, len(fs.RuleBytes))
			for k, v := range fs.RuleBytes {
				rb[k] = v
			}
			fs.RuleBytes = rb
		}
		cp.ForwardStatus = &fs
	}
	return cp, true
}

// IsServerConnected reports whether a server currently holds an active WebSocket session.
func (h *Hub) IsServerConnected(serverID int64) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := h.wsSessions[serverID]
	return ok
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// GenerateInstallScript emits a shell-safe subseek-agent bootstrap script including backup master URLs and agent_domain.
func GenerateInstallScript(srv *ServerRecord, masterURL, rawToken, hmacSecret string) (string, error) {
	if srv == nil {
		return "", errors.New("server record required")
	}
	if masterURL == "" {
		return "", errors.New("masterURL required")
	}
	effectiveMaster := masterURL
	if srv.AgentDomain != "" {
		effectiveMaster = "https://" + srv.AgentDomain
	}
	backupCSV := strings.Join(srv.BackupMasterURLs, ",")
	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("set -euo pipefail\n\n")
	fmt.Fprintf(&b, "SUBSEEK_MASTER_URL=%s\n", shellSingleQuote(effectiveMaster))
	fmt.Fprintf(&b, "SUBSEEK_AGENT_DOMAIN=%s\n", shellSingleQuote(srv.AgentDomain))
	fmt.Fprintf(&b, "SUBSEEK_BACKUP_MASTER_URLS=%s\n", shellSingleQuote(backupCSV))
	fmt.Fprintf(&b, "SUBSEEK_SERVER_ID=%s\n", shellSingleQuote(strconv.FormatInt(srv.ID, 10)))
	fmt.Fprintf(&b, "SUBSEEK_SERVER_ROLE=%s\n", shellSingleQuote(srv.Role))
	fmt.Fprintf(&b, "SUBSEEK_COMM_MODE=%s\n", shellSingleQuote(srv.CommMode))
	fmt.Fprintf(&b, "SUBSEEK_XRAY_MODE=%s\n", shellSingleQuote(srv.XrayMode))
	fmt.Fprintf(&b, "SUBSEEK_AGENT_TOKEN=%s\n", shellSingleQuote(rawToken))
	fmt.Fprintf(&b, "SUBSEEK_HMAC_SECRET=%s\n", shellSingleQuote(hmacSecret))
	b.WriteString("\ninstall -d -m 700 /etc/subseek-agent\n")
	b.WriteString("cat > /etc/subseek-agent/config.env <<EOF\n")
	b.WriteString("MASTER_URL=${SUBSEEK_MASTER_URL}\n")
	b.WriteString("AGENT_DOMAIN=${SUBSEEK_AGENT_DOMAIN}\n")
	b.WriteString("BACKUP_MASTER_URLS=${SUBSEEK_BACKUP_MASTER_URLS}\n")
	b.WriteString("SERVER_ID=${SUBSEEK_SERVER_ID}\n")
	b.WriteString("ROLE=${SUBSEEK_SERVER_ROLE}\n")
	b.WriteString("COMM_MODE=${SUBSEEK_COMM_MODE}\n")
	b.WriteString("XRAY_MODE=${SUBSEEK_XRAY_MODE}\n")
	b.WriteString("AGENT_TOKEN=${SUBSEEK_AGENT_TOKEN}\n")
	b.WriteString("HMAC_SECRET=${SUBSEEK_HMAC_SECRET}\n")
	b.WriteString("EOF\n")
	b.WriteString("chmod 600 /etc/subseek-agent/config.env\n")
	b.WriteString("echo \"Configured subseek-agent for server ${SUBSEEK_SERVER_ID} (${SUBSEEK_COMM_MODE}/${SUBSEEK_SERVER_ROLE})\"\n")
	return b.String(), nil
}
