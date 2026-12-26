package agenthub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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
	defaultQueueCap           = 256
	defaultRequestTimeout     = 20 * time.Second
	defaultModeSwitchTimeout  = 30 * time.Second
	liteLandingMaxProbeCon = 4
	defaultProbeCon        = 16
	maxProbeCon            = 32
	maxInboundQueueFrames  = 8192
	maxInboundQueueBytes   = 64 << 20 // 64 MiB
)

var (
	ErrUnknownTask          = errors.New("ops task not found")
	ErrRequestClosed        = errors.New("hub closed")
	ErrSyncQueuedOffline    = errors.New("agenthub: command queued for offline or non-ws agent")
	ErrAgentSyncRejected    = errors.New("agenthub: agent rejected xray config sync")
	ErrModeSwitchRejected   = errors.New("agenthub: agent rejected xray mode switch")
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

// NginxDeployResultCallback receives nginx.deploy_result frames reported by any agent.
type NginxDeployResultCallback func(serverID int64, res NginxDeployResultPayload)

// ConfigSyncResultCallback receives xray.config.sync_result frames (and confirmed heartbeats).
type ConfigSyncResultCallback func(serverID int64, res ConfigSyncResultPayload)

// RateLimitAckCallback receives ratelimit.ack frames reported by any agent.
type RateLimitAckCallback func(serverID int64, ack RateLimitAckPayload)

// XrayModeSwitchSuccessCallback is invoked after an authorized xray.mode.switch persists a new mode.
type XrayModeSwitchSuccessCallback func(serverID int64, activeMode string, needFullSync bool)

type pendingModeSwitch struct {
	cmdID      string
	targetMode string
	syncWait   bool
}

// AgentRegisterCallback receives agent.register frames (and cold-boot HTTP reconnect heartbeats).
type AgentRegisterCallback func(serverID int64, reg RegisterPayload)

// BeforeQueueDrainHook hydrates durable SQLite-backed commands before HTTP/Pull queue draining.
type BeforeQueueDrainHook func(ctx context.Context, srv *ServerRecord, coldBoot bool, isPull bool)

// QueueDrainedHook observes envelopes actually served to an HTTP/Pull agent.
type QueueDrainedHook func(ctx context.Context, srv *ServerRecord, cmds []Envelope)

// PullConfigProvider supplies full configuration and rate limit snapshots to Pull-mode agents.
type PullConfigProvider func(ctx context.Context, serverID int64, clientVersion int64) (*PullConfigResponse, error)

type pullRateLimitVersionKey struct{}

// WithPullRateLimitVersion attaches the Pull agent's reported ratelimit_version query parameter to ctx.
func WithPullRateLimitVersion(ctx context.Context, version int64) context.Context {
	return context.WithValue(ctx, pullRateLimitVersionKey{}, version)
}

// PullRateLimitVersionFromContext returns the Pull agent's reported ratelimit_version if provided.
func PullRateLimitVersionFromContext(ctx context.Context) (int64, bool) {
	if ctx == nil {
		return 0, false
	}
	v, ok := ctx.Value(pullRateLimitVersionKey{}).(int64)
	return v, ok
}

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
	syncCBWorkers             map[int64]*serverCallbackWorker
	statsCallbacksE           []StatsCallbackE
	statsLocks                map[int64]*sync.Mutex
	hbCallbacks               []HeartbeatCallback
	forwardStatusCallbacks    []ForwardStatusCallback
	tunnelSyncCallbacks       []TunnelSyncResultCallback
	nginxDeployCallbacks      []NginxDeployResultCallback
	configSyncResultCallbacks  []ConfigSyncResultCallback
	rateLimitAckCallbacks      []RateLimitAckCallback
	modeSwitchSuccessCallbacks []XrayModeSwitchSuccessCallback
	pendingModeSwitches        map[int64]pendingModeSwitch
	registerCallbacks          []AgentRegisterCallback
	beforeQueueDrain          BeforeQueueDrainHook
	onQueueDrained            QueueDrainedHook
	seenReports               map[int64]map[string]int64
	pullProvider              PullConfigProvider
	sessWG                    sync.WaitGroup
	cbWG                      sync.WaitGroup
	seqCounter                atomic.Uint64
	closed                    atomic.Bool
}

const maxConfigSyncCallbackQueue = 4096

type serverCallbackWorker struct {
	mu     sync.Mutex
	items  []func()
	closed bool
	notify chan struct{}
}

func newServerCallbackWorker() *serverCallbackWorker {
	return &serverCallbackWorker{
		items:  make([]func(), 0, 16),
		notify: make(chan struct{}, 1),
	}
}

func (w *serverCallbackWorker) push(fn func()) bool {
	if fn == nil {
		return false
	}
	w.mu.Lock()
	if w.closed || len(w.items) >= maxConfigSyncCallbackQueue {
		w.mu.Unlock()
		return false
	}
	w.items = append(w.items, fn)
	w.mu.Unlock()
	select {
	case w.notify <- struct{}{}:
	default:
	}
	return true
}

func (w *serverCallbackWorker) drain() ([]func(), bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.items) == 0 {
		return nil, w.closed
	}
	out := make([]func(), len(w.items))
	copy(out, w.items)
	w.items = w.items[:0]
	return out, w.closed
}

func (w *serverCallbackWorker) close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	select {
	case w.notify <- struct{}{}:
	default:
	}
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

func replaceableCommandKind(env Envelope) string {
	switch env.Type {
	case MsgAgentRegisterAck:
		return MsgAgentRegisterAck
	case MsgXrayModeSwitch:
		return MsgXrayModeSwitch
	case MsgForwardSync:
		return "forward.sync"
	case MsgTunnelSync:
		return "tunnel.sync"
	case MsgRateLimitPush:
		if len(env.Payload) > 0 {
			var p RateLimitPushPayload
			if json.Unmarshal(env.Payload, &p) == nil && p.ReplaceAll {
				return "ratelimit.push.replace_all"
			}
		}
	case MsgXrayConfigSync:
		if len(env.Payload) > 0 {
			var p ConfigSyncPayload
			if json.Unmarshal(env.Payload, &p) == nil && p.Mode == "full" {
				return "xray.config.sync.full"
			}
		}
	}
	return ""
}

func (q *commandQueue) push(env Envelope) {
	q.mu.Lock()
	kind := replaceableCommandKind(env)
	if kind == "xray.config.sync.full" && len(env.Payload) > 0 {
		var p ConfigSyncPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			q.items = filterStaleConfigSyncCommands(q.items, p.Version)
		}
	} else if kind == "ratelimit.push.replace_all" && len(env.Payload) > 0 {
		var p RateLimitPushPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			q.items = filterStaleRateLimitCommands(q.items, p.Version)
		}
	}
	if kind != "" {
		for i := range q.items {
			if replaceableCommandKind(q.items[i]) == kind {
				q.items[i] = env
				ch := q.notify
				q.notify = make(chan struct{})
				q.mu.Unlock()
				close(ch)
				return
			}
		}
	}
	if len(q.items) >= defaultQueueCap {
		q.items = append(q.items[:0], q.items[1:]...)
	}
	q.items = append(q.items, env)
	ch := q.notify
	q.notify = make(chan struct{})
	q.mu.Unlock()
	close(ch)
}

func commandAllowedForServer(srv *ServerRecord, env Envelope) bool {
	if srv == nil {
		return false
	}
	op := ""
	if env.Type == MsgOpsExec && len(env.Payload) > 0 {
		var p OpsExecPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			op = p.Op
		}
	}
	return CheckServerCommandPermission(srv, env.Type, op) == nil
}

func filterCommandsForServer(srv *ServerRecord, cmds []Envelope) []Envelope {
	if len(cmds) == 0 {
		return cmds
	}
	out := make([]Envelope, 0, len(cmds))
	for _, env := range cmds {
		if commandAllowedForServer(srv, env) {
			out = append(out, env)
		}
	}
	return out
}

func (q *commandQueue) dropDisallowed(srv *ServerRecord) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return
	}
	out := q.items[:0]
	for _, env := range q.items {
		if commandAllowedForServer(srv, env) {
			out = append(out, env)
		}
	}
	for i := len(out); i < len(q.items); i++ {
		q.items[i] = Envelope{}
	}
	q.items = out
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
		opsTasks:            make(map[string]*opsStreamHub),
		syncCBWorkers:       make(map[int64]*serverCallbackWorker),
		statsLocks:          make(map[int64]*sync.Mutex),
		pendingModeSwitches: make(map[int64]pendingModeSwitch),
	}, nil
}

// Close disconnects all active WebSocket sessions, waits for session pumps and workers,
// unblocks waiters, and stops async callback workers.
func (h *Hub) Close() {
	if h.closed.Swap(true) {
		h.sessWG.Wait()
		h.cbWG.Wait()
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
	h.sessWG.Wait()

	h.mu.Lock()
	workers := make([]*serverCallbackWorker, 0, len(h.syncCBWorkers))
	for _, w := range h.syncCBWorkers {
		workers = append(workers, w)
	}
	h.syncCBWorkers = make(map[int64]*serverCallbackWorker)
	h.mu.Unlock()
	for _, w := range workers {
		w.close()
	}
	h.cbWG.Wait()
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

// OnNginxDeployResult registers a downstream consumer for agent nginx.deploy_result frames.
func (h *Hub) OnNginxDeployResult(fn NginxDeployResultCallback) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.nginxDeployCallbacks = append(h.nginxDeployCallbacks, fn)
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

// OnRateLimitAck registers a downstream consumer for agent ratelimit.ack frames.
func (h *Hub) OnRateLimitAck(cb RateLimitAckCallback) {
	if cb == nil {
		return
	}
	h.mu.Lock()
	h.rateLimitAckCallbacks = append(h.rateLimitAckCallbacks, cb)
	h.mu.Unlock()
}

// OnXrayModeSwitchSuccess registers a downstream consumer invoked after an authorized xray.mode.switch completes.
func (h *Hub) OnXrayModeSwitchSuccess(fn XrayModeSwitchSuccessCallback) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.modeSwitchSuccessCallbacks = append(h.modeSwitchSuccessCallbacks, fn)
	h.mu.Unlock()
}

// OnAgentRegister registers an async callback invoked on WS/HTTP agent.register and cold-boot HTTP reconnect heartbeats.
func (h *Hub) OnAgentRegister(fn AgentRegisterCallback) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.registerCallbacks = append(h.registerCallbacks, fn)
	h.mu.Unlock()
}

// SetBeforeQueueDrain sets a hook invoked before HandleCommands / HandlePullConfig drains commandQueue.
func (h *Hub) SetBeforeQueueDrain(fn BeforeQueueDrainHook) {
	h.mu.Lock()
	h.beforeQueueDrain = fn
	h.mu.Unlock()
}

// OnQueueDrained sets a hook invoked when HandleCommands / HandlePullConfig serves drained envelopes to an agent.
func (h *Hub) OnQueueDrained(fn QueueDrainedHook) {
	h.mu.Lock()
	h.onQueueDrained = fn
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

// enqueueServerCallback dispatches slow downstream DB callbacks onto a per-server
// ordered async worker so wsReadPump never stalls or executes SQLite writes (8.2, CA1-R05).
func (h *Hub) enqueueServerCallback(serverID int64, fn func()) {
	if fn == nil || h.closed.Load() {
		return
	}
	h.mu.Lock()
	if h.closed.Load() {
		h.mu.Unlock()
		return
	}
	if h.syncCBWorkers == nil {
		h.syncCBWorkers = make(map[int64]*serverCallbackWorker)
	}
	w, ok := h.syncCBWorkers[serverID]
	if !ok {
		w = newServerCallbackWorker()
		h.syncCBWorkers[serverID] = w
		h.cbWG.Add(1)
		go h.runServerCallbackWorker(w)
	}
	h.mu.Unlock()
	w.push(fn)
}

func (h *Hub) enqueueConfigSyncResultCallbacks(serverID int64, res ConfigSyncResultPayload) {
	h.enqueueServerCallback(serverID, func() {
		h.fireConfigSyncResultCallbacks(serverID, res)
	})
}

func (h *Hub) runServerCallbackWorker(w *serverCallbackWorker) {
	defer h.cbWG.Done()
	for {
		items, closed := w.drain()
		for _, fn := range items {
			fn()
		}
		if closed {
			return
		}
		<-w.notify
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
			return h.ingestStatsReportTx(txCtx, srv, rep, now)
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

func (h *Hub) effectiveAckXrayMode(srv *ServerRecord, reportedMode string) string {
	if srv == nil {
		return ""
	}
	reportedMode = strings.TrimSpace(reportedMode)
	if serverSupportsXrayPolicy(srv) && reportedMode != "" {
		h.mu.RLock()
		p, ok := h.pendingModeSwitches[srv.ID]
		h.mu.RUnlock()
		if ok && reportedMode == p.targetMode {
			return p.targetMode
		}
	}
	return srv.XrayMode
}

func (h *Hub) clearPendingModeSwitch(serverID int64, cmdID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if cmdID == "" {
		delete(h.pendingModeSwitches, serverID)
		return
	}
	if p, ok := h.pendingModeSwitches[serverID]; ok && p.cmdID == cmdID {
		delete(h.pendingModeSwitches, serverID)
	}
}

func (h *Hub) buildRegisterAck(srv *ServerRecord, agentConfigVer int64, reportedXrayMode string) RegisterAckPayload {
	return RegisterAckPayload{
		ServerID:             srv.ID,
		Role:                 srv.Role,
		CommMode:             srv.CommMode,
		XrayMode:             h.effectiveAckXrayMode(srv, reportedXrayMode),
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
	if h.closed.Load() {
		h.mu.Unlock()
		_ = conn.Close()
		return
	}
	old := h.wsSessions[srv.ID]
	h.wsSessions[srv.ID] = sess
	snap := h.ensureSnapshotLocked(srv)
	snap.Connected = true
	snap.Status = StatusOnline
	snap.LastSeenAt = h.now()
	h.sessWG.Add(3)
	h.mu.Unlock()
	defer h.sessWG.Done()
	if old != nil {
		old.close()
	}

	_ = h.store.UpdateServerStatus(r.Context(), srv.ID, StatusOnline, h.now())

	// Flush any commands queued while the agent was offline (dropping stale commands disallowed by current role/xray_mode).
	if q := h.getQueue(srv.ID); q != nil {
		for _, env := range filterCommandsForServer(srv, q.drain()) {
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
			snap.DrainBootstrapped = false
			snap.DrainedBootID = ""
			snap.RegCallbackFired = false
			snap.RegCallbackBootID = ""
			snap.PendingColdBootDrain = false
		}
		h.mu.Unlock()
		_ = h.store.UpdateServerStatus(context.Background(), srv.ID, StatusOffline, h.now())
	} else {
		h.mu.Unlock()
	}
	sess.close()
}

func (h *Hub) wsWritePump(sess *wsSession) {
	defer h.sessWG.Done()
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
	defer h.sessWG.Done()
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
		MsgXrayModeSwitchResult,
		MsgXrayInboundsScanResp,
		MsgAgentLogsResp,
		MsgRealityProbeResp,
		MsgNginxDeployResult,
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

func (h *Hub) deliverPendingReply(env Envelope) {
	if env.ReplyTo == "" {
		return
	}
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
		// Wake any RPC waiter inline with zero DB I/O before queuing or dispatching.
		if env.ReplyTo != "" {
			h.deliverPendingReply(env)
		}
		// Keep strictly zero-DB inline reply/stream frames on the fast path;
		// offload all DB-touching and ordered control frames (agent.register, agent.heartbeat,
		// stats.report, forward.status, forward.sync_result, ratelimit.ack, etc.) to the
		// per-session FIFO inboundQueue so wsReadPump performs 0 SQLite queries (8.2 / 10.4).
		if isInlineRPCReplyType(env.Type) {
			if ack, err := h.processIncomingEnvelopeWithMode(ctx, srv, env, true); err == nil && ack != nil {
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
		if !sess.inboundQueue.push(env, len(data)) {
			// Hard memory/frame cap hit: disconnect slow session so the agent retries unacked frames.
			return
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
	return h.processIncomingEnvelopeWithMode(ctx, srv, env, false)
}

func (h *Hub) processIncomingEnvelopeWithMode(ctx context.Context, srv *ServerRecord, env Envelope, asyncDB bool) (*Envelope, error) {
	now := h.now()
	// Deliver RPC response to any waiting caller FIRST with zero DB I/O (safe to call redundantly after wsReadPump).
	h.deliverPendingReply(env)

	// Refresh handshake-pinned srv metadata for non-inline inbound frames (skipping
	// MsgOpsStream and inline RPC replies so wsReadPump never blocks on SQLite).
	switch env.Type {
	case MsgAgentRegister, MsgAgentHeartbeat, MsgStatsReport, MsgForwardStatus:
		if srv != nil {
			if latest, err := h.store.GetServerByID(ctx, srv.ID); err == nil && latest != nil {
				srv = latest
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
		snap.XrayMode = srv.XrayMode
		snap.LastSeenAt = now
		regCbs := append([]AgentRegisterCallback(nil), h.registerCallbacks...)
		h.mu.Unlock()

		if len(regCbs) > 0 {
			sid := srv.ID
			regCopy := reg
			h.enqueueServerCallback(sid, func() {
				for _, cb := range regCbs {
					cb(sid, regCopy)
				}
			})
		}

		ackPayload, _ := json.Marshal(h.buildRegisterAck(srv, reg.ConfigVersion, reg.XrayMode))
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

	case MsgXrayModeSwitchResult:
		var res ModeSwitchResultPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &res); err != nil {
				return nil, err
			}
		}
		h.mu.RLock()
		pending, hasPending := h.pendingModeSwitches[srv.ID]
		h.mu.RUnlock()
		if !hasPending || (pending.syncWait && env.ReplyTo != "" && env.ReplyTo == pending.cmdID) {
			return nil, nil
		}
		if asyncDB {
			sid := srv.ID
			replyTo := env.ReplyTo
			h.enqueueServerCallback(sid, func() {
				h.applyModeSwitchResult(context.Background(), sid, replyTo, res)
			})
			return nil, nil
		}
		h.applyModeSwitchResult(ctx, srv.ID, env.ReplyTo, res)
		return nil, nil

	case MsgXrayConfigSyncResult:
		var res ConfigSyncResultPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &res); err != nil {
				return nil, err
			}
		}
		res.ReplyTo = env.ReplyTo
		if strings.TrimSpace(res.OpID) == "" {
			res.OpID = env.ReplyTo
		}
		h.enqueueConfigSyncResultCallbacks(srv.ID, res)
		return nil, nil

	case MsgRateLimitAck:
		var ack RateLimitAckPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &ack); err != nil {
				return nil, err
			}
		}
		if !ack.OK {
			log.Printf("WARN: agent ratelimit.ack failed on server %d (version=%d): %s", srv.ID, ack.Version, ack.Error)
		}
		h.mu.RLock()
		cbs := append([]RateLimitAckCallback(nil), h.rateLimitAckCallbacks...)
		h.mu.RUnlock()
		if len(cbs) > 0 {
			sid := srv.ID
			ackCopy := ack
			h.enqueueServerCallback(sid, func() {
				for _, cb := range cbs {
					cb(sid, ackCopy)
				}
			})
		}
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
		var snap *ServerSnapshot
		if env.Type == MsgForwardSyncResult {
			snap = h.snapshots[srv.ID]
		}
		if snap == nil {
			snap = h.ensureSnapshotLocked(srv)
		}
		snap.ForwardStatus = &fs
		snap.LastSeenAt = now
		cbs := append([]ForwardStatusCallback(nil), h.forwardStatusCallbacks...)
		h.mu.Unlock()
		if len(cbs) > 0 {
			sid := srv.ID
			fsCopy := fs
			h.enqueueServerCallback(sid, func() {
				for _, cb := range cbs {
					cb(sid, fsCopy)
				}
			})
		}
		return nil, nil

	case MsgTunnelSyncResult:
		h.mu.RLock()
		cbs := append([]TunnelSyncResultCallback(nil), h.tunnelSyncCallbacks...)
		h.mu.RUnlock()
		if len(cbs) > 0 {
			sid := srv.ID
			rawCopy := append(json.RawMessage(nil), env.Payload...)
			h.enqueueServerCallback(sid, func() {
				for _, cb := range cbs {
					cb(sid, rawCopy)
				}
			})
		}
		return nil, nil

	case MsgNginxDeployResult:
		var res NginxDeployResultPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &res); err != nil {
				return nil, err
			}
		}
		if !res.OK {
			log.Printf("WARN: agent nginx.deploy_result failed on server %d (site=%q rolled_back=%v): %s",
				srv.ID, res.SiteID, res.RolledBack, res.Error)
		}
		h.mu.RLock()
		cbs := append([]NginxDeployResultCallback(nil), h.nginxDeployCallbacks...)
		h.mu.RUnlock()
		if len(cbs) > 0 {
			sid := srv.ID
			resCopy := res
			h.enqueueServerCallback(sid, func() {
				for _, cb := range cbs {
					cb(sid, resCopy)
				}
			})
		}
		return nil, nil
	}
	return nil, nil
}

func (h *Hub) touchPresenceAndSnapshot(ctx context.Context, srv *ServerRecord, agentVersion, xrayVersion, xrayMode string, now time.Time) *ServerRecord {
	_ = h.store.TouchServerPresence(ctx, srv.ID, agentVersion, xrayVersion, xrayMode, now)
	if latest, err := h.store.GetServerByID(ctx, srv.ID); err == nil {
		srv = latest
	}
	h.mu.Lock()
	snap := h.ensureSnapshotLocked(srv)
	snap.Status = StatusOnline
	snap.XrayMode = srv.XrayMode
	snap.LastSeenAt = now
	h.mu.Unlock()
	return srv
}

func (h *Hub) claimQueueDrainBootstrap(srv *ServerRecord, queryBootID string, pullClientVer int64, isPull bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	snap := h.ensureSnapshotLocked(srv)
	bootID := strings.TrimSpace(queryBootID)
	if bootID == "" {
		bootID = snap.LastObservedBootID
	}
	coldBoot := false
	if bootID != "" {
		coldBoot = snap.DrainedBootID != bootID
		snap.DrainedBootID = bootID
		snap.LastObservedBootID = bootID
		snap.DrainBootstrapped = true
		snap.PendingColdBootDrain = false
	} else {
		if isPull && pullClientVer == 0 && snap.LastPullClientVer > 0 {
			snap.PendingColdBootDrain = true
		}
		coldBoot = !snap.DrainBootstrapped || snap.PendingColdBootDrain
		snap.DrainBootstrapped = true
		snap.PendingColdBootDrain = false
	}
	if isPull && pullClientVer >= 0 {
		snap.LastPullClientVer = pullClientVer
	}
	return coldBoot
}

func policyDiverged(srv *ServerRecord, hb HeartbeatPayload) bool {
	if srv == nil {
		return false
	}
	supportsXray := srv.Role == RoleFull && srv.XrayMode != XrayDisabled
	if !supportsXray && (hb.XrayRunning || (hb.XrayMode != "" && hb.XrayMode != XrayDisabled)) {
		return true
	}
	if supportsXray && hb.XrayMode != "" && hb.XrayMode != srv.XrayMode {
		return true
	}
	return false
}

func (h *Hub) isHeartbeatPolicyDiverged(srv *ServerRecord, hb HeartbeatPayload) bool {
	if !policyDiverged(srv, hb) {
		return false
	}
	if serverSupportsXrayPolicy(srv) && hb.XrayMode != "" {
		h.mu.RLock()
		p, ok := h.pendingModeSwitches[srv.ID]
		h.mu.RUnlock()
		if ok && hb.XrayMode == p.targetMode {
			return false
		}
	}
	return true
}

func (h *Hub) commitModeSwitchSuccess(ctx context.Context, serverID int64, cmdID string, res ModeSwitchResultPayload) error {
	srv, err := h.store.GetServerByID(ctx, serverID)
	if err != nil {
		h.clearPendingModeSwitch(serverID, cmdID)
		return err
	}
	if err := CheckServerCommandPermission(srv, MsgXrayModeSwitch, ""); err != nil {
		h.clearPendingModeSwitch(serverID, cmdID)
		return err
	}
	h.mu.RLock()
	p, ok := h.pendingModeSwitches[serverID]
	h.mu.RUnlock()
	if !ok || p.cmdID != cmdID {
		return nil
	}
	if err := h.store.UpdateServerXrayMode(ctx, serverID, res.ActiveMode); err != nil {
		return err
	}
	h.mu.Lock()
	if cur, exists := h.pendingModeSwitches[serverID]; exists && cur.cmdID == cmdID {
		delete(h.pendingModeSwitches, serverID)
	}
	if snap := h.snapshots[serverID]; snap != nil {
		snap.XrayMode = res.ActiveMode
	}
	cbs := append([]XrayModeSwitchSuccessCallback(nil), h.modeSwitchSuccessCallbacks...)
	h.mu.Unlock()
	if len(cbs) > 0 && (res.NeedFullSync || srv.XrayMode != res.ActiveMode) {
		activeMode := res.ActiveMode
		needFullSync := res.NeedFullSync
		h.enqueueServerCallback(serverID, func() {
			for _, cb := range cbs {
				cb(serverID, activeMode, needFullSync)
			}
		})
	}
	return nil
}

func (h *Hub) applyModeSwitchResult(ctx context.Context, serverID int64, replyTo string, res ModeSwitchResultPayload) {
	h.mu.RLock()
	pending, ok := h.pendingModeSwitches[serverID]
	h.mu.RUnlock()
	if !ok || pending.syncWait {
		return
	}
	if replyTo != "" {
		if replyTo != pending.cmdID {
			return
		}
	} else if res.OK && res.ActiveMode != pending.targetMode {
		return
	}
	if !res.OK {
		log.Printf("WARN: agent xray.mode.switch_result failed on server %d (target=%q active=%q rolled_back=%v): %s",
			serverID, pending.targetMode, res.ActiveMode, res.RolledBack, res.Error)
		h.clearPendingModeSwitch(serverID, pending.cmdID)
		return
	}
	if res.ActiveMode == "" || res.ActiveMode != pending.targetMode {
		log.Printf("WARN: agent xray.mode.switch_result active_mode mismatch on server %d (target=%q active=%q)",
			serverID, pending.targetMode, res.ActiveMode)
		h.clearPendingModeSwitch(serverID, pending.cmdID)
		return
	}
	if err := h.commitModeSwitchSuccess(ctx, serverID, pending.cmdID, res); err != nil {
		log.Printf("WARN: failed persisting xray mode switch on server %d (target=%q): %v",
			serverID, res.ActiveMode, err)
	}
}

// SyncServerSessionPolicy refreshes Hub snapshot/session metadata from the DB and delivers
// an updated agent.register_ack strictly ordered ahead of subsequent WS frames (or coalesced
// into the HTTP commandQueue for CommHTTP servers).
func (h *Hub) SyncServerSessionPolicy(ctx context.Context, serverID int64) error {
	return h.syncServerSessionPolicy(ctx, serverID, true)
}

func (h *Hub) syncServerSessionPolicy(ctx context.Context, serverID int64, clearPendingSwitch bool) error {
	srv, err := h.store.GetServerByID(ctx, serverID)
	if err != nil {
		return err
	}
	h.mu.Lock()
	if clearPendingSwitch {
		delete(h.pendingModeSwitches, serverID)
	}
	snap := h.ensureSnapshotLocked(srv)
	snap.XrayMode = srv.XrayMode
	agentCfgVer := snap.Metrics.ConfigVersion
	sess := h.wsSessions[serverID]
	if sess != nil {
		sess.role = srv.Role
	}
	h.mu.Unlock()

	ackPayload, _ := json.Marshal(h.buildRegisterAck(srv, agentCfgVer, ""))
	ackEnv := Envelope{
		ID:        uuid.NewString(),
		Type:      MsgAgentRegisterAck,
		Seq:       h.seqCounter.Add(1),
		Timestamp: h.now().Unix(),
		ServerID:  serverID,
		Payload:   ackPayload,
	}
	if !serverSupportsXrayPolicy(srv) {
		if q := h.getQueue(serverID); q != nil {
			q.dropDisallowed(srv)
		}
	}
	if sess != nil {
		ackEnv.Seq = sess.seq.Add(1)
		raw, err := json.Marshal(ackEnv)
		if err != nil {
			return err
		}
		select {
		case sess.send <- raw:
		case <-sess.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	} else if srv.CommMode == CommHTTP {
		h.getOrCreateQueue(serverID).push(ackEnv)
	}
	return nil
}

func (h *Hub) ingestHeartbeat(ctx context.Context, srv *ServerRecord, hb HeartbeatPayload, now time.Time) *ServerRecord {
	metricsJSON, _ := json.Marshal(hb)
	_ = h.store.UpdateServerHeartbeat(ctx, srv.ID, StatusOnline, hb.AgentVersion, hb.XrayVersion, hb.XrayMode, string(metricsJSON), hb.ConfigVersion, now)
	if latest, err := h.store.GetServerByID(ctx, srv.ID); err == nil {
		srv = latest
	}
	hbBootID := strings.TrimSpace(hb.BootID)
	h.mu.Lock()
	snap := h.ensureSnapshotLocked(srv)
	prevConfigVer := snap.Metrics.ConfigVersion
	prevUptime := snap.Metrics.UptimeSec
	snap.Status = StatusOnline
	snap.Metrics = hb
	snap.HasHeartbeat = true
	snap.XrayMode = srv.XrayMode
	snap.LastSeenAt = now
	fireColdBootReg := false
	if hbBootID != "" {
		snap.LastObservedBootID = hbBootID
		if snap.RegCallbackBootID != hbBootID {
			snap.RegCallbackBootID = hbBootID
			snap.RegCallbackFired = true
			fireColdBootReg = true
			if snap.DrainedBootID != "" && snap.DrainedBootID != hbBootID {
				snap.PendingColdBootDrain = true
			}
		}
	} else {
		restarted := (prevConfigVer > 0 && hb.ConfigVersion == 0) || (prevUptime > 0 && hb.UptimeSec > 0 && hb.UptimeSec < prevUptime)
		if restarted {
			snap.PendingColdBootDrain = true
			snap.RegCallbackFired = false
		}
		if hb.ConfigVersion == 0 && !snap.RegCallbackFired {
			snap.RegCallbackFired = true
			fireColdBootReg = true
		}
	}
	cbs := append([]HeartbeatCallback(nil), h.hbCallbacks...)
	regCbs := append([]AgentRegisterCallback(nil), h.registerCallbacks...)
	h.mu.Unlock()
	if h.isHeartbeatPolicyDiverged(srv, hb) && h.HasActiveWSSession(srv.ID) {
		if syncErr := h.syncServerSessionPolicy(ctx, srv.ID, false); syncErr != nil {
			log.Printf("WARN: failed syncing diverged session policy for server %d: %v", srv.ID, syncErr)
		}
	}
	for _, cb := range cbs {
		cb(srv.ID, hb)
	}
	if srv.XrayMode != XrayDisabled && srv.Role != RoleMonitorOnly && srv.Role != RoleLiteLanding {
		if hb.XrayRunning && hb.ConfigVersion > 0 {
			h.enqueueConfigSyncResultCallbacks(srv.ID, ConfigSyncResultPayload{
				OK:         true,
				Version:    hb.ConfigVersion,
				ConfigHash: hb.ConfigHash,
			})
		}
	}
	if fireColdBootReg && !h.HasActiveWSSession(srv.ID) && srv.CommMode != CommPull && len(regCbs) > 0 {
		sid := srv.ID
		reg := RegisterPayload{
			BootID:        hbBootID,
			AgentVersion:  strings.TrimSpace(hb.AgentVersion),
			XrayVersion:   strings.TrimSpace(hb.XrayVersion),
			XrayMode:      srv.XrayMode,
			ConfigVersion: hb.ConfigVersion,
		}
		h.enqueueServerCallback(sid, func() {
			for _, cb := range regCbs {
				cb(sid, reg)
			}
		})
	}
	return srv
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

func (h *Hub) ingestStatsReportTx(ctx context.Context, srv *ServerRecord, rep StatsReportPayload, now time.Time) error {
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
	return h.store.TouchServerPresence(ctx, srv.ID, "", "", "", now)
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
	if err := h.ingestStatsReportTx(ctx, srv, rep, now); err != nil {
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
	srv = h.ingestHeartbeat(r.Context(), srv, hb, h.now())
	writeAgentJSON(w, http.StatusOK, h.buildRegisterAck(srv, hb.ConfigVersion, hb.XrayMode))
}

// HandleCommands supports HTTP-mode immediate or long-poll command retrieval (GET /api/agent/commands).
func (h *Hub) HandleCommands(w http.ResponseWriter, r *http.Request) {
	srv, _, err := h.extractAndVerify(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	srv = h.touchPresenceAndSnapshot(r.Context(), srv, "", "", "", h.now())
	coldBoot := h.claimQueueDrainBootstrap(srv, r.URL.Query().Get("boot_id"), -1, false)
	h.mu.RLock()
	beforeHook := h.beforeQueueDrain
	drainedHook := h.onQueueDrained
	h.mu.RUnlock()
	if beforeHook != nil {
		beforeHook(r.Context(), srv, coldBoot, false)
	}
	q := h.getOrCreateQueue(srv.ID)
	if cmds := filterCommandsForServer(srv, q.drain()); len(cmds) > 0 {
		if drainedHook != nil {
			drainedHook(r.Context(), srv, cmds)
		}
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
		if latest, err := h.store.GetServerByID(r.Context(), srv.ID); err == nil && latest != nil {
			srv = latest
		} else if errors.Is(err, ErrServerNotFound) {
			q.drain()
			writeAuthError(w, ErrInvalidToken)
			return
		}
	}
	cmds := filterCommandsForServer(srv, q.drain())
	if len(cmds) > 0 && drainedHook != nil {
		drainedHook(r.Context(), srv, cmds)
	}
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

func filterStaleRateLimitCommands(cmds []Envelope, fullRLVersion int64) []Envelope {
	if len(cmds) == 0 || fullRLVersion <= 0 {
		return cmds
	}
	out := make([]Envelope, 0, len(cmds))
	for _, env := range cmds {
		if env.Type == MsgRateLimitPush && len(env.Payload) > 0 {
			var p RateLimitPushPayload
			if json.Unmarshal(env.Payload, &p) == nil && p.Version <= fullRLVersion {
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
	q := r.URL.Query()
	srv = h.touchPresenceAndSnapshot(
		r.Context(),
		srv,
		strings.TrimSpace(q.Get("agent_version")),
		strings.TrimSpace(q.Get("xray_version")),
		strings.TrimSpace(q.Get("xray_mode")),
		h.now(),
	)
	if rawRun := strings.TrimSpace(q.Get("xray_running")); rawRun != "" {
		if running, perr := strconv.ParseBool(rawRun); perr == nil {
			h.mu.Lock()
			snap := h.ensureSnapshotLocked(srv)
			snap.Metrics.XrayRunning = running
			snap.HasPullXrayStatus = true
			h.mu.Unlock()
		}
	}
	var clientVer int64
	if raw := q.Get("version"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			clientVer = v
		}
	}
	providerCtx := r.Context()
	if rawRLVer := strings.TrimSpace(q.Get("ratelimit_version")); rawRLVer != "" {
		if rlv, err := strconv.ParseInt(rawRLVer, 10, 64); err == nil && rlv >= 0 {
			providerCtx = WithPullRateLimitVersion(providerCtx, rlv)
		}
	}
	h.mu.RLock()
	provider := h.pullProvider
	beforeHook := h.beforeQueueDrain
	drainedHook := h.onQueueDrained
	h.mu.RUnlock()

	var resp *PullConfigResponse
	if provider != nil {
		resp, err = provider(providerCtx, srv.ID, clientVer)
		if err != nil {
			writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	coldBoot := h.claimQueueDrainBootstrap(srv, q.Get("boot_id"), clientVer, true)
	if beforeHook != nil {
		beforeHook(r.Context(), srv, coldBoot, true)
	}
	pending := filterCommandsForServer(srv, h.getOrCreateQueue(srv.ID).drain())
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
	resp.XrayMode = h.effectiveAckXrayMode(srv, q.Get("xray_mode"))
	if len(resp.Config) > 0 && resp.Version > 0 {
		pending = filterStaleConfigSyncCommands(pending, resp.Version)
	}
	if resp.RateLimits != nil && resp.RateLimits.ReplaceAll && resp.RateLimits.Version > 0 {
		pending = filterStaleRateLimitCommands(pending, resp.RateLimits.Version)
	}
	if len(pending) > 0 {
		if drainedHook != nil {
			drainedHook(r.Context(), srv, pending)
		}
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
	return h.buildAndSendWithID(ctx, serverID, uuid.NewString(), msgType, op, payload)
}

func (h *Hub) buildAndSendWithID(ctx context.Context, serverID int64, msgID, msgType, op string, payload any) (*ServerRecord, Envelope, error) {
	srv, env, _, err := h.buildAndSendWithIDDelivery(ctx, serverID, msgID, msgType, op, payload)
	return srv, env, err
}

func extractPayloadOp(payload any) string {
	switch p := payload.(type) {
	case OpsExecPayload:
		return p.Op
	case *OpsExecPayload:
		if p != nil {
			return p.Op
		}
	}
	return ""
}

func (h *Hub) buildAndSendWithIDDelivery(ctx context.Context, serverID int64, msgID, msgType, op string, payload any) (*ServerRecord, Envelope, bool, error) {
	if h.closed.Load() {
		return nil, Envelope{}, false, ErrRequestClosed
	}
	srv, err := h.store.GetServerByID(ctx, serverID)
	if err != nil {
		return nil, Envelope{}, false, err
	}
	if err := CheckServerCommandPermission(srv, msgType, op); err != nil {
		return nil, Envelope{}, false, err
	}
	var raw json.RawMessage
	if payload != nil {
		raw, err = json.Marshal(payload)
		if err != nil {
			return nil, Envelope{}, false, err
		}
	}
	if strings.TrimSpace(msgID) == "" {
		msgID = uuid.NewString()
	}
	env := Envelope{
		ID:        msgID,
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
			return nil, Envelope{}, false, err
		}
		select {
		case sess.send <- data:
			return srv, env, true, nil
		default:
			// Backpressure fallback: persist into command queue.
		}
	}
	h.getOrCreateQueue(serverID).push(env)
	return srv, env, false, nil
}

// DispatchCommand checks role permissions and sends or queues a control command, returning its msg ID.
func (h *Hub) DispatchCommand(ctx context.Context, serverID int64, msgType string, payload any) (string, error) {
	op := extractPayloadOp(payload)
	_, env, err := h.buildAndSend(ctx, serverID, msgType, op, payload)
	if err != nil {
		return "", err
	}
	return env.ID, nil
}

// RequestCommand dispatches a command and waits for the matching reply_to envelope.
func (h *Hub) RequestCommand(ctx context.Context, serverID int64, msgType string, payload any, timeout time.Duration) (Envelope, error) {
	return h.requestCommandWithID(ctx, serverID, uuid.NewString(), msgType, payload, timeout)
}

func (h *Hub) requestCommandWithID(ctx context.Context, serverID int64, msgID, msgType string, payload any, timeout time.Duration) (Envelope, error) {
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	op := extractPayloadOp(payload)
	srv, err := h.store.GetServerByID(ctx, serverID)
	if err != nil {
		return Envelope{}, err
	}
	if err := CheckServerCommandPermission(srv, msgType, op); err != nil {
		return Envelope{}, err
	}
	var raw json.RawMessage
	if payload != nil {
		raw, err = json.Marshal(payload)
		if err != nil {
			return Envelope{}, err
		}
	}
	if strings.TrimSpace(msgID) == "" {
		msgID = uuid.NewString()
	}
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
// For online WS agents it waits for xray.mode.switch_result and persists servers.xray_mode
// only after success. For HTTP/Pull/offline agents it records an authorized pending switch
// intent and queues the command without prematurely mutating servers.xray_mode.
func (h *Hub) SwitchXrayMode(ctx context.Context, serverID int64, req ModeSwitchPayload) (string, error) {
	if h.closed.Load() {
		return "", ErrRequestClosed
	}
	if req.TargetMode != XrayEmbedded && req.TargetMode != XrayExternal {
		return "", fmt.Errorf("%w: %q", ErrInvalidXrayMode, req.TargetMode)
	}
	srv, err := h.store.GetServerByID(ctx, serverID)
	if err != nil {
		return "", err
	}
	if err := CheckServerCommandPermission(srv, MsgXrayModeSwitch, ""); err != nil {
		return "", err
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	cmdID := uuid.NewString()
	env := Envelope{
		ID:        cmdID,
		Type:      MsgXrayModeSwitch,
		Seq:       h.seqCounter.Add(1),
		Timestamp: h.now().Unix(),
		ServerID:  serverID,
		Payload:   raw,
	}

	h.mu.Lock()
	sess := h.wsSessions[serverID]
	if sess == nil {
		h.pendingModeSwitches[serverID] = pendingModeSwitch{cmdID: cmdID, targetMode: req.TargetMode, syncWait: false}
		h.mu.Unlock()
		h.getOrCreateQueue(serverID).push(env)
		return cmdID, nil
	}
	env.Seq = sess.seq.Add(1)
	data, err := json.Marshal(env)
	if err != nil {
		h.mu.Unlock()
		return "", err
	}
	replyCh := make(chan Envelope, 1)
	h.pendingReplies[cmdID] = replyCh
	h.pendingModeSwitches[serverID] = pendingModeSwitch{cmdID: cmdID, targetMode: req.TargetMode, syncWait: true}
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.pendingReplies, cmdID)
		h.mu.Unlock()
	}()

	select {
	case sess.send <- data:
	default:
		h.mu.Lock()
		delete(h.pendingReplies, cmdID)
		if p, ok := h.pendingModeSwitches[serverID]; ok && p.cmdID == cmdID {
			p.syncWait = false
			h.pendingModeSwitches[serverID] = p
		}
		h.mu.Unlock()
		h.getOrCreateQueue(serverID).push(env)
		return cmdID, nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, defaultModeSwitchTimeout)
	defer cancel()
	select {
	case resp, ok := <-replyCh:
		if !ok {
			h.clearPendingModeSwitch(serverID, cmdID)
			return cmdID, ErrRequestClosed
		}
		var res ModeSwitchResultPayload
		if len(resp.Payload) > 0 {
			if err := json.Unmarshal(resp.Payload, &res); err != nil {
				h.clearPendingModeSwitch(serverID, cmdID)
				return cmdID, fmt.Errorf("decode xray.mode.switch_result: %w", err)
			}
		}
		if !res.OK || res.ActiveMode != req.TargetMode {
			h.clearPendingModeSwitch(serverID, cmdID)
			msg := strings.TrimSpace(res.Error)
			if msg == "" {
				if res.RolledBack {
					msg = fmt.Sprintf("switch rolled back (active_mode=%q)", res.ActiveMode)
				} else {
					msg = fmt.Sprintf("unexpected active_mode %q (want %q)", res.ActiveMode, req.TargetMode)
				}
			}
			return cmdID, fmt.Errorf("%w: %s", ErrModeSwitchRejected, msg)
		}
		if err := h.commitModeSwitchSuccess(ctx, serverID, cmdID, res); err != nil {
			h.clearPendingModeSwitch(serverID, cmdID)
			return cmdID, err
		}
		return cmdID, nil
	case <-reqCtx.Done():
		h.clearPendingModeSwitch(serverID, cmdID)
		return cmdID, reqCtx.Err()
	}
}

func (h *Hub) prepareConfigSync(ctx context.Context, serverID int64, req *ConfigSyncPayload) error {
	if req.Mode != "full" && req.Mode != "delta" {
		return fmt.Errorf("invalid sync mode %q: expected full or delta", req.Mode)
	}
	srv, err := h.store.GetServerByID(ctx, serverID)
	if err != nil {
		return err
	}
	if err := CheckServerCommandPermission(srv, MsgXrayConfigSync, ""); err != nil {
		return err
	}
	if req.Version <= 0 {
		if req.Mode == "delta" {
			base, next, err := h.store.NextDeltaConfigVersion(ctx, serverID)
			if err != nil {
				return err
			}
			if req.BaseVersion == 0 {
				req.BaseVersion = base
			}
			req.Version = next
		} else if req.ConfigHash != "" {
			ver, _, err := h.store.EnsureFullConfigVersion(ctx, serverID, req.ConfigHash)
			if err != nil {
				return err
			}
			req.Version = ver
		} else {
			ver, err := h.store.IncrementConfigVersion(ctx, serverID)
			if err != nil {
				return err
			}
			req.Version = ver
		}
	}
	if strings.TrimSpace(req.OpID) == "" {
		req.OpID = uuid.NewString()
	}
	return nil
}

// SyncXrayConfigWithOp allocates version and op_id, dispatches xray.config.sync, and returns (opID, version, err).
func (h *Hub) SyncXrayConfigWithOp(ctx context.Context, serverID int64, req ConfigSyncPayload) (string, int64, error) {
	if err := h.prepareConfigSync(ctx, serverID, &req); err != nil {
		return "", 0, err
	}
	_, env, err := h.buildAndSendWithID(ctx, serverID, req.OpID, MsgXrayConfigSync, "", req)
	if err != nil {
		return "", req.Version, err
	}
	return env.ID, req.Version, nil
}

// SyncXrayConfig increments server config_version and dispatches full/delta xray.config.sync.
func (h *Hub) SyncXrayConfig(ctx context.Context, serverID int64, req ConfigSyncPayload) (string, error) {
	opID, _, err := h.SyncXrayConfigWithOp(ctx, serverID, req)
	return opID, err
}

// HasActiveWSSession reports whether serverID currently has an active WebSocket control session.
func (h *Hub) HasActiveWSSession(serverID int64) bool {
	return h.IsServerConnected(serverID)
}

// SyncXrayConfigConfirmedWithMeta sends xray.config.sync with a stable OpID and returns (opID, version, result, err).
// It never backfills a missing res.Version with req.Version; version mismatch or omission returns ErrAgentSyncRejected.
func (h *Hub) SyncXrayConfigConfirmedWithMeta(ctx context.Context, serverID int64, req ConfigSyncPayload, timeout time.Duration) (string, int64, *ConfigSyncResultPayload, error) {
	if err := h.prepareConfigSync(ctx, serverID, &req); err != nil {
		return "", 0, nil, err
	}
	opID := req.OpID
	if !h.HasActiveWSSession(serverID) {
		if _, _, err := h.buildAndSendWithID(ctx, serverID, opID, MsgXrayConfigSync, "", req); err != nil {
			return opID, req.Version, nil, err
		}
		return opID, req.Version, nil, ErrSyncQueuedOffline
	}
	resp, err := h.requestCommandWithID(ctx, serverID, opID, MsgXrayConfigSync, req, timeout)
	if err != nil {
		return opID, req.Version, nil, err
	}
	var res ConfigSyncResultPayload
	if len(resp.Payload) > 0 {
		if err := json.Unmarshal(resp.Payload, &res); err != nil {
			return opID, req.Version, nil, fmt.Errorf("decode xray.config.sync_result: %w", err)
		}
	}
	res.ReplyTo = resp.ReplyTo
	if strings.TrimSpace(res.OpID) == "" {
		if strings.TrimSpace(resp.ReplyTo) != "" {
			res.OpID = resp.ReplyTo
		} else {
			res.OpID = opID
		}
	}
	if !res.OK {
		return opID, req.Version, &res, fmt.Errorf("%w: %s", ErrAgentSyncRejected, res.Error)
	}
	// C3-06: Strictly reject missing or mismatched version instead of backfilling req.Version.
	if req.Version > 0 && res.Version != req.Version {
		return opID, req.Version, &res, fmt.Errorf("%w: version mismatch (got %d want %d)", ErrAgentSyncRejected, res.Version, req.Version)
	}
	if req.Mode == "full" && strings.TrimSpace(req.ConfigHash) != "" {
		gotHash := strings.TrimSpace(res.ConfigHash)
		wantHash := strings.TrimSpace(req.ConfigHash)
		if gotHash == "" || gotHash != wantHash {
			return opID, req.Version, &res, fmt.Errorf("%w: config_hash mismatch (got %q want %q)", ErrAgentSyncRejected, gotHash, wantHash)
		}
	}
	if resp.Type != MsgXrayConfigSyncResult {
		h.enqueueConfigSyncResultCallbacks(serverID, res)
	}
	return opID, req.Version, &res, nil
}

// SyncXrayConfigConfirmed sends xray.config.sync and waits for the agent's business ACK when connected via WS.
// For offline or HTTP/Pull servers, it queues the command and returns (nil, ErrSyncQueuedOffline).
func (h *Hub) SyncXrayConfigConfirmed(ctx context.Context, serverID int64, req ConfigSyncPayload, timeout time.Duration) (*ConfigSyncResultPayload, error) {
	_, _, res, err := h.SyncXrayConfigConfirmedWithMeta(ctx, serverID, req, timeout)
	return res, err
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

// PushRateLimitsConfirmedDelivery hot-pushes merged rate limit rules and reports whether
// the frame was delivered live to an active WS session (vs queued in volatile memory).
func (h *Hub) PushRateLimitsConfirmedDelivery(ctx context.Context, serverID int64, req RateLimitPushPayload) (string, bool, error) {
	_, env, deliveredLive, err := h.buildAndSendWithIDDelivery(ctx, serverID, uuid.NewString(), MsgRateLimitPush, "", req)
	if err != nil {
		return "", false, err
	}
	return env.ID, deliveredLive, nil
}

// PushRateLimits hot-pushes merged rate limit rules to an agent.
func (h *Hub) PushRateLimits(ctx context.Context, serverID int64, req RateLimitPushPayload) (string, error) {
	id, _, err := h.PushRateLimitsConfirmedDelivery(ctx, serverID, req)
	return id, err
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
