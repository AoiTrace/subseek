package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AoiTrace/subseek/internal/acme"
	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/handler"
	"github.com/AoiTrace/subseek/internal/ledger"
	"github.com/AoiTrace/subseek/internal/logger"
	"github.com/AoiTrace/subseek/internal/mcp"
	"github.com/AoiTrace/subseek/internal/nodesync"
	"github.com/AoiTrace/subseek/internal/ratelimit"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

type pendingRateLimitAck struct {
	version     int64
	dirtyBefore int64
}

// SubseekRuntime holds all wired Subseek control-plane services and background loops.
type SubseekRuntime struct {
	Hub           *agenthub.Hub
	ServerStore   *agenthub.SQLServerStore
	InboundStore  *xraywizard.SQLInboundStore
	UserExitStore *xraywizard.SQLUserExitStore
	NodeSyncer    *nodesync.Syncer
	RealityPool   *xraywizard.RealityPoolService
	ACMESvc       *acme.Service
	BillingSvc    *billing.Service
	RateLimitSvc  *ratelimit.Service
	LedgerSvc     *ledger.Service
	BillingStore  *billing.SQLStore
	Compiler      *XrayConfigCompiler
	Phase2        *Phase2Runtime

	pkgHook          *delegatingRateLimitHook
	forwardSvc       atomic.Pointer[forward.Service]
	outboxWake       chan int64
	rlAckMu          sync.Mutex
	rlPendingAcks    map[int64][]pendingRateLimitAck
	outboxInFlightMu sync.Mutex
	outboxInFlight   map[int64]bool
	revokeReplayMu   sync.Mutex
	revokeReplayRun  map[int64]bool
	spawnMu          sync.Mutex
	stopping         bool
	wg               sync.WaitGroup
	cancel           context.CancelFunc
}

func (rt *SubseekRuntime) markServerDirtyLogged(ctx context.Context, serverID int64, kind, reason string) error {
	if rt == nil || rt.ServerStore == nil || serverID <= 0 {
		return nil
	}
	err := rt.ServerStore.MarkServerDirty(ctx, serverID, kind, reason)
	if err != nil {
		logger.Warn("Subseek 写入脏同步标记失败", "server_id", serverID, "kind", kind, "reason", reason, "error", err)
	}
	return err
}

func (rt *SubseekRuntime) clearServerDirtyLogged(ctx context.Context, serverID int64, kind string, maxUpdatedAt int64) error {
	if rt == nil || rt.ServerStore == nil || serverID <= 0 || maxUpdatedAt <= 0 {
		return nil
	}
	err := rt.ServerStore.ClearServerDirty(ctx, serverID, kind, maxUpdatedAt)
	if err != nil {
		logger.Warn("Subseek 清理脏同步标记失败", "server_id", serverID, "kind", kind, "max_updated_at", maxUpdatedAt, "error", err)
	}
	return err
}

func (rt *SubseekRuntime) lookupDirtyUpdatedAt(ctx context.Context, serverID int64, kind string) (int64, bool) {
	if rt == nil || rt.ServerStore == nil || serverID <= 0 {
		return 0, false
	}
	rows, err := rt.ServerStore.ListDirtyServers(ctx, kind)
	if err != nil {
		logger.Warn("Subseek 读取脏同步水位失败", "server_id", serverID, "kind", kind, "error", err)
		return 0, false
	}
	for _, r := range rows {
		if r.ServerID == serverID {
			return r.UpdatedAt, true
		}
	}
	return 0, false
}

func (rt *SubseekRuntime) recordPendingRLAck(serverID, version, dirtyBefore int64) {
	if rt == nil || serverID <= 0 || version <= 0 || dirtyBefore <= 0 {
		return
	}
	rt.rlAckMu.Lock()
	defer rt.rlAckMu.Unlock()
	if rt.rlPendingAcks == nil {
		rt.rlPendingAcks = make(map[int64][]pendingRateLimitAck)
	}
	list := rt.rlPendingAcks[serverID]
	for i := range list {
		if list[i].version == version {
			if dirtyBefore > list[i].dirtyBefore {
				list[i].dirtyBefore = dirtyBefore
			}
			return
		}
	}
	list = append(list, pendingRateLimitAck{version: version, dirtyBefore: dirtyBefore})
	if len(list) > 64 {
		list = list[len(list)-64:]
	}
	rt.rlPendingAcks[serverID] = list
}

func (rt *SubseekRuntime) consumePendingRLAck(serverID, ackVersion int64) (int64, bool) {
	if rt == nil || serverID <= 0 || ackVersion <= 0 {
		return 0, false
	}
	rt.rlAckMu.Lock()
	defer rt.rlAckMu.Unlock()
	list := rt.rlPendingAcks[serverID]
	if len(list) == 0 {
		return 0, false
	}
	var (
		maxBefore int64
		matched   bool
		remaining = list[:0]
	)
	for _, entry := range list {
		if entry.version <= ackVersion {
			matched = true
			if entry.dirtyBefore > maxBefore {
				maxBefore = entry.dirtyBefore
			}
			continue
		}
		remaining = append(remaining, entry)
	}
	if len(remaining) == 0 {
		delete(rt.rlPendingAcks, serverID)
	} else {
		cp := make([]pendingRateLimitAck, len(remaining))
		copy(cp, remaining)
		rt.rlPendingAcks[serverID] = cp
	}
	return maxBefore, matched
}

func (rt *SubseekRuntime) hasPendingRLAckCovering(serverID, dirtyAt, clientRLVer int64) bool {
	if rt == nil || serverID <= 0 {
		return false
	}
	rt.rlAckMu.Lock()
	defer rt.rlAckMu.Unlock()
	for _, entry := range rt.rlPendingAcks[serverID] {
		if entry.version > clientRLVer && entry.dirtyBefore >= dirtyAt {
			return true
		}
	}
	return false
}

func (rt *SubseekRuntime) trySpawn(fn func()) bool {
	if rt == nil || fn == nil {
		return false
	}
	rt.spawnMu.Lock()
	if rt.stopping {
		rt.spawnMu.Unlock()
		return false
	}
	rt.wg.Add(1)
	rt.spawnMu.Unlock()
	go func() {
		defer rt.wg.Done()
		fn()
	}()
	return true
}

func serverSupportsXrayAndRateLimit(srv *agenthub.ServerRecord) bool {
	return srv != nil && storage.ServerSupportsXray(srv.Role, srv.XrayMode)
}

func isTerminalDispatchErr(err error) bool {
	return errors.Is(err, agenthub.ErrRoleForbidden) || errors.Is(err, agenthub.ErrServerNotFound)
}

// NotifyServerConfigChanged synchronizes full Xray config and pushes the latest rate-limit
// snapshot for serverID, persisting durable outbox dirty markers on failure.
func (rt *SubseekRuntime) NotifyServerConfigChanged(ctx context.Context, serverID int64) {
	if rt == nil || serverID <= 0 {
		return
	}
	baseCtx := storage.WithoutTx(ctx)
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if rt.ServerStore != nil {
		srv, err := rt.ServerStore.GetServerByID(baseCtx, serverID)
		if errors.Is(err, agenthub.ErrServerNotFound) {
			return
		}
		if err == nil && !serverSupportsXrayAndRateLimit(srv) {
			return
		}
	}
	needFlush := false
	if rt.Compiler != nil {
		if _, _, err := rt.Compiler.SyncServerFullConfigConfirmed(baseCtx, serverID); err != nil {
			if !isTerminalDispatchErr(err) {
				if !errors.Is(err, agenthub.ErrSyncQueuedOffline) {
					logger.Warn("Subseek 配置变更同步 Xray 配置失败", "server_id", serverID, "error", err)
				}
				_ = rt.markServerDirtyLogged(baseCtx, serverID, "xray_full", err.Error())
				if !errors.Is(err, agenthub.ErrSyncQueuedOffline) {
					needFlush = true
				}
			}
		}
	}
	if rt.Hub != nil && rt.RateLimitSvc != nil {
		rlBefore := time.Now().UTC().UnixNano()
		pushCalled := false
		if _, err := rt.RateLimitSvc.PushServerSnapshot(baseCtx, serverID, func(pCtx context.Context, snap *ratelimit.PushPayload) error {
			pushCalled = true
			rlSnap := toAgentRateLimitPush(snap)
			_, deliveredLive, perr := rt.Hub.PushRateLimitsConfirmedDelivery(pCtx, serverID, *rlSnap)
			if perr != nil {
				if !isTerminalDispatchErr(perr) {
					logger.Warn("Subseek 配置变更推送限速快照失败", "server_id", serverID, "error", perr)
					_ = rt.markServerDirtyLogged(pCtx, serverID, "ratelimit", perr.Error())
					needFlush = true
				}
				return perr
			}
			if !deliveredLive {
				_ = rt.markServerDirtyLogged(pCtx, serverID, "ratelimit", "queued_offline")
				if wm, ok := rt.lookupDirtyUpdatedAt(pCtx, serverID, "ratelimit"); ok {
					rt.recordPendingRLAck(serverID, rlSnap.Version, wm)
				}
			} else {
				rt.recordPendingRLAck(serverID, rlSnap.Version, rlBefore)
			}
			return nil
		}); err != nil && !pushCalled && !isTerminalDispatchErr(err) {
			logger.Warn("Subseek 配置变更构建限速快照失败", "server_id", serverID, "error", err)
			_ = rt.markServerDirtyLogged(baseCtx, serverID, "ratelimit", err.Error())
			needFlush = true
		}
	}
	if needFlush {
		rt.triggerOutboxFlush(serverID)
	}
}

func (rt *SubseekRuntime) bootstrapAgentSession(ctx context.Context, serverID int64) {
	if rt == nil || serverID <= 0 || ctx.Err() != nil {
		return
	}
	baseCtx := storage.WithoutTx(ctx)
	var srv *agenthub.ServerRecord
	if rt.ServerStore != nil {
		var err error
		srv, err = rt.ServerStore.GetServerByID(baseCtx, serverID)
		if err != nil {
			return
		}
	}
	if serverSupportsXrayAndRateLimit(srv) {
		var hasDirtyFull, hasDirtyRL bool
		if rt.ServerStore != nil {
			if dirty, derr := rt.ServerStore.ListDirtyServers(baseCtx, ""); derr == nil {
				for _, d := range dirty {
					if d.ServerID != serverID {
						continue
					}
					if d.Kind == "xray_full" {
						hasDirtyFull = true
					} else if d.Kind == "ratelimit" {
						hasDirtyRL = true
					}
				}
			}
		}
		inboundCount := 0
		if rt.InboundStore != nil {
			if inbs, ierr := rt.InboundStore.ListInbounds(baseCtx, serverID); ierr == nil {
				inboundCount = len(inbs)
			}
		}
		hasXrayState := (srv != nil && srv.ConfigVersion > 0) || inboundCount > 0 || hasDirtyFull
		if hasXrayState && rt.Compiler != nil {
			if _, _, err := rt.Compiler.SyncServerFullConfigConfirmed(baseCtx, serverID); err != nil && !isTerminalDispatchErr(err) && !errors.Is(err, agenthub.ErrSyncQueuedOffline) {
				logger.Warn("Subseek Agent 重连引导同步 Xray 全量配置失败", "server_id", serverID, "error", err)
			}
		}
		if rt.Hub != nil && rt.RateLimitSvc != nil {
			rlBefore := time.Now().UTC().UnixNano()
			_, _ = rt.RateLimitSvc.PushServerSnapshot(baseCtx, serverID, func(pCtx context.Context, snap *ratelimit.PushPayload) error {
				rlSnap := toAgentRateLimitPush(snap)
				if !(hasXrayState || hasDirtyRL || len(rlSnap.Users) > 0) {
					return nil
				}
				if _, deliveredLive, perr := rt.Hub.PushRateLimitsConfirmedDelivery(pCtx, serverID, *rlSnap); (perr != nil && !isTerminalDispatchErr(perr)) || (perr == nil && !deliveredLive) {
					reason := "queued_offline"
					if perr != nil {
						reason = perr.Error()
					}
					_ = rt.markServerDirtyLogged(pCtx, serverID, "ratelimit", reason)
					if perr == nil {
						if wm, ok := rt.lookupDirtyUpdatedAt(pCtx, serverID, "ratelimit"); ok {
							rt.recordPendingRLAck(serverID, rlSnap.Version, wm)
						}
					}
				} else if perr == nil && deliveredLive {
					rt.recordPendingRLAck(serverID, rlSnap.Version, rlBefore)
				}
				return nil
			})
		}
	}
	if fwd := rt.forwardSvc.Load(); fwd != nil && srv != nil && agenthub.CheckRolePermission(srv.Role, agenthub.MsgForwardSync, "") == nil {
		if err := fwd.BootstrapServerSession(baseCtx, serverID); err != nil && !isTerminalDispatchErr(err) {
			logger.Warn("Subseek Agent 重连引导同步转发规则失败", "server_id", serverID, "error", err)
		}
	}
	rt.flushOutbox(baseCtx, serverID)
}

func (rt *SubseekRuntime) setForwardService(svc *forward.Service) {
	if rt == nil {
		return
	}
	rt.forwardSvc.Store(svc)
}

func (rt *SubseekRuntime) triggerOutboxFlush(serverID int64) {
	if rt == nil || rt.outboxWake == nil {
		return
	}
	select {
	case rt.outboxWake <- serverID:
	default:
	}
}

func (rt *SubseekRuntime) tryAcquireRevokeReplay(serverID int64) bool {
	rt.revokeReplayMu.Lock()
	defer rt.revokeReplayMu.Unlock()
	if rt.revokeReplayRun == nil {
		rt.revokeReplayRun = make(map[int64]bool)
	}
	if rt.revokeReplayRun[serverID] {
		return false
	}
	rt.revokeReplayRun[serverID] = true
	return true
}

func (rt *SubseekRuntime) releaseRevokeReplay(serverID int64) {
	rt.revokeReplayMu.Lock()
	delete(rt.revokeReplayRun, serverID)
	rt.revokeReplayMu.Unlock()
}

func (rt *SubseekRuntime) tryAcquireOutboxServer(serverID int64) bool {
	rt.outboxInFlightMu.Lock()
	defer rt.outboxInFlightMu.Unlock()
	if rt.outboxInFlight == nil {
		rt.outboxInFlight = make(map[int64]bool)
	}
	if rt.outboxInFlight[serverID] {
		return false
	}
	rt.outboxInFlight[serverID] = true
	return true
}

func (rt *SubseekRuntime) releaseOutboxServer(serverID int64) {
	rt.outboxInFlightMu.Lock()
	delete(rt.outboxInFlight, serverID)
	rt.outboxInFlightMu.Unlock()
}

func (rt *SubseekRuntime) collectOutboxDirtyServerIDs(ctx context.Context) []int64 {
	seen := make(map[int64]struct{})
	if rt.ServerStore != nil {
		if dirty, err := rt.ServerStore.ListDirtyServers(ctx, ""); err != nil {
			logger.Warn("Subseek 读取脏同步服务器列表失败", "error", err)
		} else {
			for _, d := range dirty {
				if d.ServerID > 0 {
					seen[d.ServerID] = struct{}{}
				}
			}
		}
	}
	if rt.BillingStore != nil {
		if pending, err := rt.BillingStore.ListPendingRevocations(ctx, 0); err != nil {
			logger.Warn("Subseek 读取待重放撤销墓碑列表失败", "error", err)
		} else {
			for _, t := range pending {
				if t.ServerID > 0 {
					seen[t.ServerID] = struct{}{}
				}
			}
		}
	}
	if fwd := rt.forwardSvc.Load(); fwd != nil {
		if fids, err := fwd.ListDirtyServerIDs(ctx); err != nil {
			logger.Warn("Subseek 读取脏转发服务器列表失败", "error", err)
		} else {
			for _, sid := range fids {
				if sid > 0 {
					seen[sid] = struct{}{}
				}
			}
		}
	}
	out := make([]int64, 0, len(seen))
	for sid := range seen {
		out = append(out, sid)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (rt *SubseekRuntime) flushOneServerOutbox(ctx context.Context, serverID int64) {
	if rt == nil || serverID <= 0 || ctx.Err() != nil {
		return
	}
	isPull := false
	if rt.ServerStore != nil {
		if srv, gerr := rt.ServerStore.GetServerByID(ctx, serverID); gerr == nil && srv != nil && srv.CommMode == agenthub.CommPull {
			isPull = true
		}
	}
	if !isPull && rt.ServerStore != nil && rt.Compiler != nil {
		if dirtyFull, err := rt.ServerStore.ListDirtyServers(ctx, "xray_full"); err != nil {
			logger.Warn("Subseek 读取脏 Xray 全量配置服务器列表失败", "server_id", serverID, "error", err)
		} else {
			for _, d := range dirtyFull {
				if ctx.Err() != nil {
					return
				}
				if d.ServerID != serverID {
					continue
				}
				if _, _, serr := rt.Compiler.SyncServerFullConfigConfirmed(ctx, d.ServerID); serr != nil {
					if isTerminalDispatchErr(serr) {
						_ = rt.clearServerDirtyLogged(ctx, d.ServerID, "xray_full", d.UpdatedAt)
						continue
					}
					if !errors.Is(serr, agenthub.ErrSyncQueuedOffline) {
						logger.Warn("Subseek 补偿同步 Xray 全量配置失败", "server_id", d.ServerID, "error", serr)
					}
					continue
				}
				_ = rt.clearServerDirtyLogged(ctx, d.ServerID, "xray_full", d.UpdatedAt)
			}
		}
	}
	if !isPull && rt.ServerStore != nil && rt.Hub != nil && rt.RateLimitSvc != nil {
		if dirtyRL, err := rt.ServerStore.ListDirtyServers(ctx, "ratelimit"); err != nil {
			logger.Warn("Subseek 读取脏限速服务器列表失败", "server_id", serverID, "error", err)
		} else {
			for _, d := range dirtyRL {
				if ctx.Err() != nil {
					return
				}
				if d.ServerID != serverID {
					continue
				}
				if srv, gerr := rt.ServerStore.GetServerByID(ctx, d.ServerID); errors.Is(gerr, agenthub.ErrServerNotFound) || (gerr == nil && !serverSupportsXrayAndRateLimit(srv)) {
					_ = rt.clearServerDirtyLogged(ctx, d.ServerID, "ratelimit", d.UpdatedAt)
					continue
				} else if gerr == nil && srv != nil && srv.CommMode == agenthub.CommPull {
					continue
				}
				pushCalled := false
				if _, serr := rt.RateLimitSvc.PushServerSnapshot(ctx, d.ServerID, func(pCtx context.Context, rlSnap *ratelimit.PushPayload) error {
					pushCalled = true
					snap := toAgentRateLimitPush(rlSnap)
					_, _, perr := rt.Hub.PushRateLimitsConfirmedDelivery(pCtx, d.ServerID, *snap)
					if perr != nil {
						if isTerminalDispatchErr(perr) {
							_ = rt.clearServerDirtyLogged(pCtx, d.ServerID, "ratelimit", d.UpdatedAt)
							return perr
						}
						logger.Warn("Subseek 补偿推送限速快照失败", "server_id", d.ServerID, "error", perr)
						return perr
					}
					// R4-03: Wait for real ratelimit.ack matching snap.Version before clearing d.UpdatedAt,
					// for both live WS delivery and queued/HTTP long-poll delivery.
					rt.recordPendingRLAck(d.ServerID, snap.Version, d.UpdatedAt)
					return nil
				}); serr != nil && !pushCalled {
					if isTerminalDispatchErr(serr) {
						_ = rt.clearServerDirtyLogged(ctx, d.ServerID, "ratelimit", d.UpdatedAt)
						continue
					}
					logger.Warn("Subseek 构建补偿限速快照失败", "server_id", d.ServerID, "error", serr)
					continue
				}
			}
		}
	}
	if fwd := rt.forwardSvc.Load(); fwd != nil && ctx.Err() == nil {
		if ferr := fwd.FlushDirtyServer(ctx, serverID); ferr != nil && !errors.Is(ferr, agenthub.ErrSyncQueuedOffline) {
			logger.Warn("Subseek 补偿冲刷脏转发服务器失败", "server_id", serverID, "error", ferr)
		}
	}
	if rt.BillingSvc != nil && rt.tryAcquireRevokeReplay(serverID) {
		defer rt.releaseRevokeReplay(serverID)
		if rerr := rt.BillingSvc.ReplayPendingRevocations(ctx, serverID); rerr != nil && !errors.Is(rerr, agenthub.ErrSyncQueuedOffline) {
			logger.Warn("Subseek 离线撤销墓碑重放失败", "server_id", serverID, "error", rerr)
		}
	}
}

func (rt *SubseekRuntime) dispatchOutboxAsync(ctx context.Context, serverID int64) {
	if rt == nil || ctx.Err() != nil {
		return
	}
	if serverID > 0 {
		if !rt.tryAcquireOutboxServer(serverID) {
			return
		}
		if !rt.trySpawn(func() {
			defer rt.releaseOutboxServer(serverID)
			fCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			rt.flushOneServerOutbox(fCtx, serverID)
		}) {
			rt.releaseOutboxServer(serverID)
		}
		return
	}
	for _, sid := range rt.collectOutboxDirtyServerIDs(ctx) {
		if ctx.Err() != nil {
			return
		}
		if !rt.tryAcquireOutboxServer(sid) {
			continue
		}
		s := sid
		if !rt.trySpawn(func() {
			defer rt.releaseOutboxServer(s)
			fCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			rt.flushOneServerOutbox(fCtx, s)
		}) {
			rt.releaseOutboxServer(s)
		}
	}
}

func (rt *SubseekRuntime) flushOutbox(ctx context.Context, serverID int64) {
	if rt == nil || ctx.Err() != nil {
		return
	}
	if serverID > 0 {
		if !rt.tryAcquireOutboxServer(serverID) {
			return
		}
		defer rt.releaseOutboxServer(serverID)
		rt.flushOneServerOutbox(ctx, serverID)
		return
	}
	var wg sync.WaitGroup
	// R4-03: Flush every dirty server (sync, ratelimit, forward, revocation) concurrently in its own
	// managed goroutine so one slow server never blocks others.
	for _, sid := range rt.collectOutboxDirtyServerIDs(ctx) {
		if ctx.Err() != nil {
			break
		}
		if !rt.tryAcquireOutboxServer(sid) {
			continue
		}
		s := sid
		wg.Add(1)
		if !rt.trySpawn(func() {
			defer wg.Done()
			defer rt.releaseOutboxServer(s)
			rt.flushOneServerOutbox(ctx, s)
		}) {
			wg.Done()
			rt.releaseOutboxServer(s)
		}
	}
	wg.Wait()
}

func composeXrayEmail(inboundTag, credentialEmail string) string {
	return xraywizard.EncodeRuntimeEmail(inboundTag, credentialEmail)
}

func splitXrayEmail(raw string) (inboundTag, baseEmail string) {
	return xraywizard.DecodeRuntimeEmail(raw)
}

func serverAddrsFromSettings(settingsJSON string) []string {
	if strings.TrimSpace(settingsJSON) == "" {
		return []string{"10.0.0.1/24"}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(settingsJSON), &m); err != nil {
		return []string{"10.0.0.1/24"}
	}
	if arr, ok := m["address"].([]any); ok {
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{"10.0.0.1/24"}
}

func makeNodesyncProxyBridge(inboundStore *xraywizard.SQLInboundStore) handler.ProxyBuilderFunc {
	return func(node billing.SubscriptionNode, info billing.InboundNodeInfo, up billing.UserPackage) (map[string]any, error) {
		transport := strings.TrimSpace(node.Transport)
		if transport == "" {
			transport = strings.TrimSpace(info.Transport)
		}
		security := strings.TrimSpace(node.Security)
		if security == "" {
			security = strings.TrimSpace(info.Security)
		}
		host := strings.TrimSpace(node.ServerHost)
		if host == "" {
			host = strings.TrimSpace(info.ServerHost)
		}
		port := node.Port
		if port <= 0 {
			port = info.Port
		}
		portRange := strings.TrimSpace(node.PortRange)
		if portRange == "" {
			portRange = strings.TrimSpace(info.PortRange)
		}
		flow := ""
		if strings.EqualFold(node.Protocol, "vless") {
			var settings map[string]any
			if strings.TrimSpace(info.SettingsJSON) != "" {
				_ = json.Unmarshal([]byte(info.SettingsJSON), &settings)
			}
			if settings != nil {
				if f, ok := settings["flow"].(string); ok && strings.TrimSpace(f) != "" {
					flow = strings.TrimSpace(f)
				}
			}
			if flow == "" && (strings.EqualFold(transport, "raw") || strings.EqualFold(transport, "tcp") || transport == "") &&
				(strings.EqualFold(security, "reality") || strings.EqualFold(security, "tls")) {
				flow = "xtls-rprx-vision"
			}
		}
		credEmail := nonEmptyStr(node.CredentialEmail, up.CredentialEmail)
		credUUID := nonEmptyStr(node.CredentialUUID, up.CredentialUUID)
		credSecret := nonEmptyStr(node.CredentialSecret, up.CredentialSecret)
		spec := nodesync.InboundProxySpec{
			InboundID:    node.InboundID,
			ServerID:     node.ServerID,
			Tag:          nonEmptyStr(node.InboundTag, info.InboundTag),
			Remark:       info.InboundRemark,
			Name:         nonEmptyStr(node.Name, info.CustomName),
			Host:         host,
			Port:         port,
			PortRange:    portRange,
			Protocol:     nonEmptyStr(node.Protocol, info.Protocol),
			Transport:    transport,
			Security:     security,
			SettingsJSON: info.SettingsJSON,
			StreamJSON:   info.StreamJSON,
			Credential: nodesync.UserCredential{
				Email:                credEmail,
				UUID:                 credUUID,
				Password:             credSecret,
				PSK:                  credSecret,
				Username:             credEmail,
				Flow:                 flow,
				RequireAllocatedPeer: up.ID > 0 || credEmail != "",
			},
		}
		if inboundStore != nil && strings.EqualFold(spec.Protocol, "wireguard") && node.InboundID > 0 && credEmail != "" {
			alloc, err := inboundStore.AllocateOrGetWireGuardPeer(
				context.Background(),
				node.InboundID,
				serverAddrsFromSettings(info.SettingsJSON),
				credEmail,
				up.ID,
				credSecret,
			)
			if err != nil || alloc == nil {
				if err == nil {
					err = errors.New("empty wireguard peer allocation")
				}
				return nil, fmt.Errorf("%w: %v", nodesync.ErrWireGuardAllocationFailed, err)
			}
			spec.Credential.AllocatedAllowedIPs = append([]string(nil), alloc.AllowedIPs...)
			spec.Credential.AllocatedIP = nonEmptyStr(alloc.AllocatedIPv4, alloc.AllocatedIPv6)
			spec.Credential.ClientPrivateKey = alloc.ClientPrivateKey
		}
		return nodesync.BuildClashProxy(spec)
	}
}

func buildNodesyncProxyBridge(node billing.SubscriptionNode, info billing.InboundNodeInfo, up billing.UserPackage) (map[string]any, error) {
	return makeNodesyncProxyBridge(nil)(node, info, up)
}

type delegatingRateLimitHook struct {
	mu   sync.RWMutex
	base billing.RateLimitHook
}

func (d *delegatingRateLimitHook) OnUserPackageChanged(ctx context.Context, userPackageID int64) error {
	d.mu.RLock()
	base := d.base
	d.mu.RUnlock()
	if base != nil {
		return base.OnUserPackageChanged(ctx, userPackageID)
	}
	return nil
}

func (d *delegatingRateLimitHook) OnUserPackageRemoved(ctx context.Context, credentialEmail string, serverIDs []int64) error {
	d.mu.RLock()
	base := d.base
	d.mu.RUnlock()
	if base != nil {
		return base.OnUserPackageRemoved(ctx, credentialEmail, serverIDs)
	}
	return nil
}

func (d *delegatingRateLimitHook) OnPackageLimitsOrNodesChanged(ctx context.Context, packageID int64, affectedServerIDs []int64, userPackageEmails []string) error {
	d.mu.RLock()
	base := d.base
	d.mu.RUnlock()
	if sh, ok := base.(billing.ServerRateLimitHook); ok {
		return sh.OnPackageLimitsOrNodesChanged(ctx, packageID, affectedServerIDs, userPackageEmails)
	}
	return nil
}

// Stop cancels all background schedulers and closes Phase 2 services and AgentHub cleanly.
func (rt *SubseekRuntime) Stop() {
	if rt == nil {
		return
	}
	rt.spawnMu.Lock()
	if rt.stopping {
		rt.spawnMu.Unlock()
		rt.wg.Wait()
		return
	}
	rt.stopping = true
	cancel := rt.cancel
	rt.spawnMu.Unlock()
	if rt.Phase2 != nil {
		rt.Phase2.Stop()
	}
	if rt.Hub != nil {
		rt.Hub.Close()
	}
	if cancel != nil {
		cancel()
	}
	rt.wg.Wait()
}

// repoEncryptorAdapter adapts *storage.TrafficRepository AES-256-GCM encryption
// to agenthub.Encryptor so every module shares .subseek.key / SUBSEEK_MASTER_KEY.
type repoEncryptorAdapter struct {
	repo *storage.TrafficRepository
}

func (a repoEncryptorAdapter) Encrypt(plaintext string) (string, error) {
	return a.repo.EncryptSecret(plaintext)
}

func (a repoEncryptorAdapter) Decrypt(ciphertext string) (string, error) {
	return a.repo.DecryptSecret(ciphertext)
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func subseekSSRFOptions() agenthub.SSRFOptions {
	return agenthub.SSRFOptions{
		AllowLoopback: envBool("SUBSEEK_ALLOW_LOOPBACK_AGENT"),
	}
}

func subseekMasterURL() string {
	for _, key := range []string{"SUBSEEK_MASTER_URL", "PUBLIC_URL"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return strings.TrimRight(v, "/")
		}
	}
	return ""
}

// hubRateLimitPusher bridges ratelimit.AgentPusher onto agenthub.Hub.
type hubRateLimitPusher struct {
	hub         *agenthub.Hub
	serverStore *agenthub.SQLServerStore
	onPush      func(ctx context.Context, serverID, version int64, replaceAll, deliveredLive bool, rlBefore int64)
}

func (p *hubRateLimitPusher) PushRateLimits(ctx context.Context, serverID int64, payload ratelimit.PushPayload) error {
	if p.serverStore != nil && serverID > 0 {
		srv, gerr := p.serverStore.GetServerByID(ctx, serverID)
		if errors.Is(gerr, agenthub.ErrServerNotFound) {
			return nil
		}
		if gerr == nil && !serverSupportsXrayAndRateLimit(srv) {
			return nil
		}
	}
	users := make([]agenthub.UserRateLimit, 0, len(payload.Users))
	for _, u := range payload.Users {
		users = append(users, agenthub.UserRateLimit{
			Email:             u.Email,
			SpeedLimitBps:     u.SpeedLimitBPS,
			TempSpeedLimitBps: u.TempSpeedLimitBPS,
			DeviceLimit:       u.DeviceLimit,
			OnlineIPLimit:     u.OnlineIPLimit,
			IPExceedAction:    u.IPExceedAction,
			TempUntilUnix:     u.TempUntilUnix,
		})
	}
	rlBefore := time.Now().UTC().UnixNano()
	_, deliveredLive, err := p.hub.PushRateLimitsConfirmedDelivery(ctx, serverID, agenthub.RateLimitPushPayload{
		Version:      payload.Version,
		ReplaceAll:   payload.ReplaceAll,
		Users:        users,
		RemoveEmails: append([]string(nil), payload.RemoveEmails...),
	})
	baseCtx := storage.WithoutTx(ctx)
	if err != nil && !isTerminalDispatchErr(err) && p.serverStore != nil && serverID > 0 {
		if merr := p.serverStore.MarkServerDirty(baseCtx, serverID, "ratelimit", err.Error()); merr != nil {
			logger.Warn("Subseek 写入限速脏标记失败", "server_id", serverID, "error", merr)
		}
	} else if err == nil && !deliveredLive && p.serverStore != nil && serverID > 0 {
		if merr := p.serverStore.MarkServerDirty(baseCtx, serverID, "ratelimit", "queued_offline"); merr != nil {
			logger.Warn("Subseek 写入离线限速脏标记失败", "server_id", serverID, "error", merr)
		}
	}
	if err == nil && payload.ReplaceAll && serverID > 0 && p.onPush != nil {
		p.onPush(baseCtx, serverID, payload.Version, payload.ReplaceAll, deliveredLive, rlBefore)
	}
	return err
}

// hubBillingPusher bridges billing.ConfirmedAgentPusher onto agenthub.Hub using delta syncs.
type hubBillingPusher struct {
	db           *sql.DB
	hub          *agenthub.Hub
	serverStore  agenthub.ServerStore
	billingStore *billing.SQLStore
	version      atomic.Int64
	compiler     *XrayConfigCompiler
}

func newHubBillingPusher(db *sql.DB, hub *agenthub.Hub, compiler *XrayConfigCompiler) *hubBillingPusher {
	p := &hubBillingPusher{db: db, hub: hub, compiler: compiler}
	p.version.Store(time.Now().UTC().UnixMilli())
	return p
}

func (p *hubBillingPusher) withServerStore(store agenthub.ServerStore) *hubBillingPusher {
	p.serverStore = store
	return p
}

func (p *hubBillingPusher) withBillingStore(store *billing.SQLStore) *hubBillingPusher {
	p.billingStore = store
	return p
}

func (p *hubBillingPusher) settleIfTerminalServer(ctx context.Context, srvID int64, dispatchErr error) bool {
	if srvID <= 0 {
		return true
	}
	var (
		deleted bool
		reason  string
		settle  bool
	)
	if errors.Is(dispatchErr, agenthub.ErrServerNotFound) {
		deleted = true
		reason = "server_deleted"
		settle = true
	} else if errors.Is(dispatchErr, agenthub.ErrRoleForbidden) {
		reason = "server_role_forbidden"
		settle = true
	}
	if !settle && p.serverStore != nil {
		srv, err := p.serverStore.GetServerByID(ctx, srvID)
		if errors.Is(err, agenthub.ErrServerNotFound) {
			deleted = true
			reason = "server_deleted"
			settle = true
		} else if err == nil && !serverSupportsXrayAndRateLimit(srv) {
			if srv.XrayMode == agenthub.XrayDisabled {
				reason = "server_xray_disabled"
			} else {
				reason = "server_role_" + srv.Role
			}
			settle = true
		}
	}
	if !settle {
		return false
	}
	if p.billingStore != nil {
		baseCtx := storage.WithoutTx(ctx)
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		if err := p.billingStore.PurgeServerSyncState(baseCtx, srvID, deleted, reason, time.Now().UTC()); err != nil {
			logger.Warn("Subseek 终态服务器计费状态清理失败", "server_id", srvID, "deleted", deleted, "error", err)
		}
	}
	return true
}

func (p *hubBillingPusher) nextVersion() int64 {
	return p.version.Add(1)
}

func (p *hubBillingPusher) allocDeltaVersion(ctx context.Context, srvID int64) (baseVer, nextVer int64, err error) {
	if p.compiler != nil {
		svMu := p.compiler.getSnapshotVersionLock(srvID)
		svMu.Lock()
		defer svMu.Unlock()
	}
	if p.serverStore != nil {
		return p.serverStore.NextDeltaConfigVersion(ctx, srvID)
	}
	return 0, p.nextVersion(), nil
}

func (p *hubBillingPusher) syncFullConfirmed(ctx context.Context, srvID int64) billing.SyncServerOutcome {
	if p.settleIfTerminalServer(ctx, srvID, nil) {
		return billing.SyncServerOutcome{Applied: true}
	}
	if p.compiler == nil {
		return billing.SyncServerOutcome{Err: errors.New("xray config compiler unavailable for full sync")}
	}
	opID, fullVer, configHash, snapshotSeq, fullRes, fullErr := p.compiler.SyncServerFullConfigConfirmedWithSnapshot(ctx, srvID)
	if fullErr == nil && fullRes != nil && fullRes.OK {
		return billing.SyncServerOutcome{
			Version:     fullVer,
			OpID:        opID,
			ConfigHash:  configHash,
			IsFullSync:  true,
			SnapshotSeq: snapshotSeq,
			Applied:     true,
		}
	}
	if fullErr == nil && fullRes == nil && p.settleIfTerminalServer(ctx, srvID, nil) {
		return billing.SyncServerOutcome{Applied: true}
	}
	if fullErr != nil && p.settleIfTerminalServer(ctx, srvID, fullErr) {
		return billing.SyncServerOutcome{Applied: true}
	}
	if errors.Is(fullErr, agenthub.ErrSyncQueuedOffline) {
		return billing.SyncServerOutcome{
			Version:     fullVer,
			OpID:        opID,
			ConfigHash:  configHash,
			IsFullSync:  true,
			SnapshotSeq: snapshotSeq,
			Queued:      true,
		}
	}
	return billing.SyncServerOutcome{
		Version:     fullVer,
		OpID:        opID,
		ConfigHash:  configHash,
		IsFullSync:  true,
		SnapshotSeq: snapshotSeq,
		Err:         fullErr,
	}
}

func (p *hubBillingPusher) lookupInboundMeta(ctx context.Context, inboundID int64) (settingsJSON, transport, security string) {
	if p.db == nil || inboundID <= 0 {
		return "{}", "", ""
	}
	if err := p.db.QueryRowContext(ctx, `SELECT settings_json, transport, security FROM xray_inbounds WHERE id = ?`, inboundID).Scan(&settingsJSON, &transport, &security); err != nil {
		return "{}", "", ""
	}
	return settingsJSON, transport, security
}

func resolveVLESSFlow(protocol, settingsJSON, transport, security string) string {
	if !strings.EqualFold(strings.TrimSpace(protocol), "vless") {
		return ""
	}
	var settings map[string]any
	if strings.TrimSpace(settingsJSON) != "" {
		_ = json.Unmarshal([]byte(settingsJSON), &settings)
	}
	if settings != nil {
		if f, ok := settings["flow"].(string); ok && strings.TrimSpace(f) != "" {
			return strings.TrimSpace(f)
		}
	}
	t := strings.ToLower(strings.TrimSpace(transport))
	s := strings.ToLower(strings.TrimSpace(security))
	if (t == "" || t == "raw" || t == "tcp") && (s == "reality" || s == "tls") {
		return "xtls-rprx-vision"
	}
	return ""
}

func (p *hubBillingPusher) syncDeltaConfirmed(ctx context.Context, srvID int64, delta *agenthub.ConfigDelta) billing.SyncServerOutcome {
	if p.settleIfTerminalServer(ctx, srvID, nil) {
		return billing.SyncServerOutcome{Applied: true}
	}
	baseVer, nextVer, err := p.allocDeltaVersion(ctx, srvID)
	if err != nil {
		if p.settleIfTerminalServer(ctx, srvID, err) {
			return billing.SyncServerOutcome{Applied: true}
		}
		return billing.SyncServerOutcome{Err: err}
	}
	opID, sentVer, res, err := p.hub.SyncXrayConfigConfirmedWithMeta(ctx, srvID, agenthub.ConfigSyncPayload{
		Mode:        "delta",
		BaseVersion: baseVer,
		Version:     nextVer,
		Delta:       delta,
	}, 5*time.Second)
	if sentVer <= 0 {
		sentVer = nextVer
	}
	if err != nil && p.settleIfTerminalServer(ctx, srvID, err) {
		return billing.SyncServerOutcome{Applied: true}
	}
	if res != nil && res.NeedFullSync && p.compiler != nil {
		return p.syncFullConfirmed(ctx, srvID)
	}
	if errors.Is(err, agenthub.ErrSyncQueuedOffline) {
		return billing.SyncServerOutcome{Version: sentVer, OpID: opID, Queued: true}
	}
	if err == nil && res != nil && res.OK {
		if res.Version != sentVer {
			return billing.SyncServerOutcome{
				Version: sentVer,
				OpID:    opID,
				Err:     fmt.Errorf("%w: version mismatch (got %d want %d)", agenthub.ErrAgentSyncRejected, res.Version, sentVer),
			}
		}
		return billing.SyncServerOutcome{
			Version: res.Version,
			OpID:    nonEmptyStr(opID, nonEmptyStr(res.OpID, res.ReplyTo)),
			Applied: true,
		}
	}
	return billing.SyncServerOutcome{Version: sentVer, OpID: opID, Err: err}
}

func sortedServerIDsFromMap[V any](m map[int64]V) []int64 {
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (p *hubBillingPusher) UpsertUserOnServersConfirmed(ctx context.Context, cred billing.UserCredential, targets []billing.InboundTarget) (map[int64]billing.SyncServerOutcome, error) {
	byServer := make(map[int64][]agenthub.InboundUserDelta)
	fullSyncServers := make(map[int64]bool)
	for _, t := range targets {
		if t.ServerID <= 0 || t.InboundTag == "" {
			continue
		}
		if fullSyncServers[t.ServerID] {
			continue
		}
		settingsJSON, transport, security := p.lookupInboundMeta(ctx, t.InboundID)
		if !xraywizard.SupportsDynamicAccountDelta(t.Protocol, settingsJSON) {
			fullSyncServers[t.ServerID] = true
			delete(byServer, t.ServerID)
			continue
		}
		if xraywizard.ShouldOmitDormantInbound(t.Protocol, settingsJSON, 0) && p.compiler != nil {
			activeCreds, cerr := p.compiler.listActiveCredsForInbound(ctx, t.InboundID)
			if cerr != nil || len(activeCreds) <= 1 {
				fullSyncServers[t.ServerID] = true
				delete(byServer, t.ServerID)
				continue
			}
		}
		flow := resolveVLESSFlow(t.Protocol, settingsJSON, transport, security)
		composed := composeXrayEmail(t.InboundTag, cred.CredentialEmail)
		acct, err := xraywizard.BuildDeltaAccountJSON(t.Protocol, settingsJSON, transport, security, xraywizard.ProtocolCredInput{
			UserPackageID:    cred.UserPackageID,
			Username:         cred.Username,
			CredentialEmail:  cred.CredentialEmail,
			RuntimeEmail:     composed,
			CredentialUUID:   cred.CredentialUUID,
			CredentialSecret: cred.CredentialSecret,
			Flow:             flow,
			Level:            0,
		})
		if err != nil {
			if errors.Is(err, xraywizard.ErrDynamicDeltaUnsupported) {
				fullSyncServers[t.ServerID] = true
				delete(byServer, t.ServerID)
				continue
			}
			return nil, err
		}
		byServer[t.ServerID] = append(byServer[t.ServerID], agenthub.InboundUserDelta{
			InboundTag: t.InboundTag,
			Email:      composed,
			Protocol:   strings.ToLower(strings.TrimSpace(t.Protocol)),
			Account:    acct,
		})
	}
	allServers := make(map[int64]struct{}, len(byServer)+len(fullSyncServers))
	for srvID := range byServer {
		allServers[srvID] = struct{}{}
	}
	for srvID := range fullSyncServers {
		allServers[srvID] = struct{}{}
	}
	outcomes := make(map[int64]billing.SyncServerOutcome, len(allServers))
	var firstErr error
	for _, srvID := range sortedServerIDsFromMap(allServers) {
		if p.settleIfTerminalServer(ctx, srvID, nil) {
			outcomes[srvID] = billing.SyncServerOutcome{Applied: true}
			continue
		}
		var oc billing.SyncServerOutcome
		if fullSyncServers[srvID] {
			oc = p.syncFullConfirmed(ctx, srvID)
		} else {
			oc = p.syncDeltaConfirmed(ctx, srvID, &agenthub.ConfigDelta{
				UpsertUsers: byServer[srvID],
			})
		}
		if oc.Err != nil && p.settleIfTerminalServer(ctx, srvID, oc.Err) {
			oc = billing.SyncServerOutcome{Applied: true}
		}
		outcomes[srvID] = oc
		if oc.Err != nil && firstErr == nil {
			firstErr = oc.Err
		}
	}
	return outcomes, firstErr
}

func (p *hubBillingPusher) UpsertUserOnServers(ctx context.Context, cred billing.UserCredential, targets []billing.InboundTarget) error {
	_, err := p.UpsertUserOnServersConfirmed(ctx, cred, targets)
	return err
}

func (p *hubBillingPusher) removeDeltaWithFallback(ctx context.Context, srvID int64, removes []agenthub.RemoveUserDelta) billing.SyncServerOutcome {
	oc := p.syncDeltaConfirmed(ctx, srvID, &agenthub.ConfigDelta{
		RemoveUsers: removes,
	})
	// Retry each composite entry individually only when the agent explicitly rejected
	// a multi-inbound batch (e.g. one missing inbound/user cannot block others).
	if !oc.Applied && !oc.Queued && errors.Is(oc.Err, agenthub.ErrAgentSyncRejected) && len(removes) > 1 {
		var (
			srvErr    error
			lastVer   = oc.Version
			allOK     = true
			anyQueued bool
		)
		for _, single := range removes {
			singleOC := p.syncDeltaConfirmed(ctx, srvID, &agenthub.ConfigDelta{
				RemoveUsers: []agenthub.RemoveUserDelta{single},
			})
			if singleOC.Version > lastVer {
				lastVer = singleOC.Version
			}
			if singleOC.Queued {
				anyQueued = true
				allOK = false
				continue
			}
			if !singleOC.Applied {
				allOK = false
				if singleOC.Err != nil && srvErr == nil {
					srvErr = singleOC.Err
				}
			}
		}
		oc = billing.SyncServerOutcome{
			Version: lastVer,
			Applied: allOK,
			Queued:  anyQueued && srvErr == nil,
			Err:     srvErr,
		}
	}
	return oc
}

func (p *hubBillingPusher) RemoveUserFromServersConfirmed(ctx context.Context, credentialEmail string, targets []billing.InboundTarget) (map[int64]billing.SyncServerOutcome, error) {
	compositeByServer := make(map[int64][]agenthub.RemoveUserDelta)
	fullSyncServers := make(map[int64]bool)
	for _, t := range targets {
		if t.ServerID <= 0 || t.InboundTag == "" {
			continue
		}
		settingsJSON, _, _ := p.lookupInboundMeta(ctx, t.InboundID)
		proto := strings.ToLower(strings.TrimSpace(t.Protocol))
		var (
			activeCreds   []activeCredRow
			activeLoaded  bool
			activeLoadErr error
		)
		loadActive := func() ([]activeCredRow, error) {
			if activeLoaded || p.compiler == nil || t.InboundID <= 0 {
				return activeCreds, activeLoadErr
			}
			activeLoaded = true
			activeCreds, activeLoadErr = p.compiler.listActiveCredsForInbound(ctx, t.InboundID)
			return activeCreds, activeLoadErr
		}
		if (proto == "wireguard" || proto == "wg") && p.compiler != nil && t.InboundID > 0 {
			if creds, cerr := loadActive(); cerr == nil {
				stillActive := false
				for _, c := range creds {
					if c.CredentialEmail == credentialEmail {
						stillActive = true
						break
					}
				}
				if !stillActive {
					if sqlInbStore, ok := p.compiler.inboundStore.(*xraywizard.SQLInboundStore); ok {
						_ = sqlInbStore.ReleaseWireGuardPeer(ctx, t.InboundID, credentialEmail)
					}
				}
			}
		}
		if !xraywizard.SupportsDynamicAccountDelta(t.Protocol, settingsJSON) {
			fullSyncServers[t.ServerID] = true
			continue
		}
		if xraywizard.ShouldOmitDormantInbound(t.Protocol, settingsJSON, 0) && p.compiler != nil {
			creds, cerr := loadActive()
			if cerr != nil || len(creds) == 0 {
				fullSyncServers[t.ServerID] = true
				continue
			}
		}
		compositeByServer[t.ServerID] = append(compositeByServer[t.ServerID], agenthub.RemoveUserDelta{
			InboundTag: t.InboundTag,
			Email:      composeXrayEmail(t.InboundTag, credentialEmail),
		})
	}
	allServers := make(map[int64]struct{}, len(compositeByServer)+len(fullSyncServers))
	for srvID := range compositeByServer {
		allServers[srvID] = struct{}{}
	}
	for srvID := range fullSyncServers {
		allServers[srvID] = struct{}{}
	}
	outcomes := make(map[int64]billing.SyncServerOutcome, len(allServers))
	var firstErr error
	for _, srvID := range sortedServerIDsFromMap(allServers) {
		if p.settleIfTerminalServer(ctx, srvID, nil) {
			outcomes[srvID] = billing.SyncServerOutcome{Applied: true}
			continue
		}
		var oc billing.SyncServerOutcome
		if fullSyncServers[srvID] {
			oc = p.syncFullConfirmed(ctx, srvID)
			// CRIT-01 defense in depth: if full sync failed locally before dispatching or queueing
			// (e.g., compile failure on a static inbound), still revoke dynamic-delta inbounds on this server.
			if !oc.Applied && !oc.Queued && oc.OpID == "" && oc.Err != nil && len(compositeByServer[srvID]) > 0 {
				deltaOC := p.removeDeltaWithFallback(ctx, srvID, compositeByServer[srvID])
				if deltaOC.Version > oc.Version {
					oc.Version = deltaOC.Version
				}
				if deltaOC.OpID != "" {
					oc.OpID = deltaOC.OpID
				}
				if deltaOC.Err != nil {
					oc.Err = errors.Join(oc.Err, deltaOC.Err)
				}
			}
		} else {
			oc = p.removeDeltaWithFallback(ctx, srvID, compositeByServer[srvID])
		}
		if oc.Err != nil && p.settleIfTerminalServer(ctx, srvID, oc.Err) {
			oc = billing.SyncServerOutcome{Applied: true}
		}
		outcomes[srvID] = oc
		if oc.Err != nil && firstErr == nil {
			firstErr = oc.Err
		}
	}
	return outcomes, firstErr
}

func (p *hubBillingPusher) RemoveUserFromServers(ctx context.Context, credentialEmail string, targets []billing.InboundTarget) error {
	_, err := p.RemoveUserFromServersConfirmed(ctx, credentialEmail, targets)
	return err
}

// legacyMigratorBridge combines SQLLegacyMigrator.Preview with repo.ImportLegacyBaselineDB.
type legacyMigratorBridge struct {
	previewer *handler.SQLLegacyMigrator
	repo      *storage.TrafficRepository
	uploadDir string
}

func (m *legacyMigratorBridge) Preview(ctx context.Context, dbPath string) (*handler.MigrationPreview, error) {
	return m.previewer.Preview(ctx, dbPath)
}

func (m *legacyMigratorBridge) Execute(ctx context.Context, dbPath string, req handler.MigrationExecuteRequest) (*handler.MigrationResult, error) {
	report, err := m.repo.ImportLegacyBaselineDB(ctx, dbPath, storage.LegacyMigrationOptions{
		AllowedDir:      m.uploadDir,
		TargetPackageID: req.TargetPackageID,
	})
	if err != nil {
		return nil, err
	}
	imported := make(map[string]int, len(report.TableCounts)+1)
	total := 0
	for k, v := range report.TableCounts {
		imported[k] = int(v)
		total += int(v)
	}
	if report.UserPackagesCreated > 0 {
		imported["user_packages"] = int(report.UserPackagesCreated)
		total += int(report.UserPackagesCreated)
	}
	var warnings []string
	if len(report.SkippedMissing) > 0 {
		warnings = append(warnings, "skipped missing legacy tables: "+strings.Join(report.SkippedMissing, ", "))
	}
	return &handler.MigrationResult{
		Imported: imported,
		Total:    total,
		Warnings: warnings,
	}, nil
}

type versionState struct {
	hash    string
	version int64
}

// XrayConfigCompiler builds complete Xray JSON configs combining enabled inbounds,
// active bound user_packages credentials, routing/outbounds/balancers, stats, and policy.
type XrayConfigCompiler struct {
	db            *sql.DB
	serverStore   agenthub.ServerStore
	inboundStore  xraywizard.InboundStore
	userExitStore xraywizard.UserExitStore
	billingStore  *billing.SQLStore
	enc           agenthub.Encryptor
	hub           *agenthub.Hub
	allowLoopback bool

	mu                sync.Mutex
	versions          map[int64]versionState
	lastSync          map[int64]time.Time
	snapshotLocks     map[int64]*sync.Mutex
	extraCreds        func(ctx context.Context, serverID int64, inboundTag string) ([]activeCredRow, error)
	onFullSyncApplied func(ctx context.Context, serverID int64, appliedVer, expectedVer int64, gotHash, wantHash string, snapshotSeq int64)
}

func NewXrayConfigCompiler(
	db *sql.DB,
	serverStore agenthub.ServerStore,
	inboundStore xraywizard.InboundStore,
	userExitStore xraywizard.UserExitStore,
	enc agenthub.Encryptor,
	hub *agenthub.Hub,
	allowLoopback bool,
) *XrayConfigCompiler {
	return &XrayConfigCompiler{
		db:            db,
		serverStore:   serverStore,
		inboundStore:  inboundStore,
		userExitStore: userExitStore,
		enc:           enc,
		hub:           hub,
		allowLoopback: allowLoopback,
		versions:      make(map[int64]versionState),
		lastSync:      make(map[int64]time.Time),
		snapshotLocks: make(map[int64]*sync.Mutex),
	}
}

type compiledSnapshotStore interface {
	EnsureFullConfigVersionWithSnapshot(ctx context.Context, serverID int64, configHash string, snapshotSeq int64) (version int64, changed bool, err error)
	LookupCompiledSnapshot(ctx context.Context, serverID, version int64) (configHash string, snapshotSeq int64, found bool, err error)
}

func (c *XrayConfigCompiler) lookupCompiledFullSnapshot(ctx context.Context, serverID, ver int64) (configHash string, snapshotSeq int64, found bool) {
	if c == nil || c.serverStore == nil || serverID <= 0 || ver <= 0 {
		return "", 0, false
	}
	cs, ok := c.serverStore.(compiledSnapshotStore)
	if !ok {
		return "", 0, false
	}
	hash, seq, ok, err := cs.LookupCompiledSnapshot(ctx, serverID, ver)
	if err != nil || !ok {
		return "", 0, false
	}
	return hash, seq, true
}

// getSnapshotVersionLock returns the per-server mutex serializing DB snapshot reads +
// EnsureFullConfigVersion against concurrent NextDeltaConfigVersion allocations so no
// delta allocated after snapshot capture can ever receive required_version <= compiledVersion.
func (c *XrayConfigCompiler) getSnapshotVersionLock(serverID int64) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snapshotLocks == nil {
		c.snapshotLocks = make(map[int64]*sync.Mutex)
	}
	svMu, ok := c.snapshotLocks[serverID]
	if !ok {
		svMu = &sync.Mutex{}
		c.snapshotLocks[serverID] = svMu
	}
	return svMu
}

// WithBillingStore attaches the canonical billing.SQLStore used to query active inbound credentials.
func (c *XrayConfigCompiler) WithBillingStore(store *billing.SQLStore) *XrayConfigCompiler {
	c.billingStore = store
	return c
}

// SetOnFullSyncApplied registers a callback invoked once a full config snapshot is strictly verified on a server.
func (c *XrayConfigCompiler) SetOnFullSyncApplied(fn func(ctx context.Context, serverID int64, appliedVer, expectedVer int64, gotHash, wantHash string, snapshotSeq int64)) {
	c.mu.Lock()
	c.onFullSyncApplied = fn
	c.mu.Unlock()
}

func (c *XrayConfigCompiler) fireFullSyncApplied(ctx context.Context, serverID int64, appliedVer, expectedVer int64, gotHash, wantHash string, snapshotSeq int64) {
	c.mu.Lock()
	fn := c.onFullSyncApplied
	c.mu.Unlock()
	if fn != nil {
		fn(ctx, serverID, appliedVer, expectedVer, gotHash, wantHash, snapshotSeq)
	}
}

type activeCredRow struct {
	UserPackageID    int64
	Username         string
	CredentialEmail  string
	CredentialUUID   string
	CredentialSecret string
}

func (c *XrayConfigCompiler) listActiveCredsForInbound(ctx context.Context, inboundID int64) ([]activeCredRow, error) {
	if c.billingStore != nil {
		creds, err := c.billingStore.ListActiveInboundCredentials(ctx, inboundID, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		out := make([]activeCredRow, 0, len(creds))
		for _, cred := range creds {
			out = append(out, activeCredRow{
				UserPackageID:    cred.UserPackageID,
				Username:         cred.Username,
				CredentialEmail:  cred.CredentialEmail,
				CredentialUUID:   cred.CredentialUUID,
				CredentialSecret: cred.CredentialSecret,
			})
		}
		return out, nil
	}
	nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	rows, err := c.db.QueryContext(ctx, `
		SELECT up.id, up.username, up.credential_email, up.credential_uuid, up.credential_secret
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		JOIN xray_inbounds xi ON xi.id = ?
		LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = xi.id
		WHERE xi.enabled = 1
		  AND p.enabled = 1
		  AND up.status IN ('active', 'degraded')
		  AND (up.expires_at IS NULL OR up.expires_at = '' OR up.expires_at > ?)
		  AND (p.bind_all_nodes = 1 OR pns.id IS NOT NULL)
		  AND (pns.id IS NULL OR pns.enabled = 1)
		ORDER BY up.id ASC`, inboundID, nowStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activeCredRow
	for rows.Next() {
		var row activeCredRow
		if err := rows.Scan(&row.UserPackageID, &row.Username, &row.CredentialEmail, &row.CredentialUUID, &row.CredentialSecret); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (c *XrayConfigCompiler) buildServerVersionFallback(serverID int64, configHash string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	prev, ok := c.versions[serverID]
	if ok && prev.hash == configHash && prev.version > 0 {
		return prev.version
	}
	nextVer := prev.version + 1
	if nextVer < 1 {
		nextVer = 1
	}
	c.versions[serverID] = versionState{hash: configHash, version: nextVer}
	return nextVer
}

// BuildFullServerXrayConfig compiles the full runnable Xray JSON config for a server.
func (c *XrayConfigCompiler) BuildFullServerXrayConfig(ctx context.Context, serverID int64) (json.RawMessage, int64, error) {
	raw, ver, _, err := c.BuildFullServerXrayConfigWithHash(ctx, serverID)
	return raw, ver, err
}

// BuildFullServerXrayConfigWithHash compiles the full runnable Xray JSON config for a server
// and returns its persistent monotonic config version alongside its SHA-256 hex digest.
func (c *XrayConfigCompiler) BuildFullServerXrayConfigWithHash(ctx context.Context, serverID int64) (json.RawMessage, int64, string, error) {
	raw, ver, configHash, _, err := c.BuildFullServerXrayConfigWithSnapshot(ctx, serverID)
	return raw, ver, configHash, err
}

// BuildFullServerXrayConfigWithSnapshot captures billing sync snapshot_seq BEFORE reading
// any inbound/credential state, compiles the full Xray config, records snapshot metadata
// keyed by (serverID, ver), and returns (raw, ver, configHash, snapshotSeq, err).
func (c *XrayConfigCompiler) BuildFullServerXrayConfigWithSnapshot(ctx context.Context, serverID int64) (json.RawMessage, int64, string, int64, error) {
	svMu := c.getSnapshotVersionLock(serverID)
	svMu.Lock()
	defer svMu.Unlock()

	var snapshotSeq int64
	if c.billingStore != nil {
		var serr error
		snapshotSeq, serr = c.billingStore.CurrentSyncSeq(ctx)
		if serr != nil {
			return nil, 0, "", 0, serr
		}
	}

	allInbounds, err := c.inboundStore.ListInbounds(ctx, serverID)
	if err != nil {
		return nil, 0, "", 0, err
	}
	lbs, err := c.inboundStore.ListLoadBalancers(ctx)
	if err != nil {
		return nil, 0, "", 0, err
	}
	allExits, err := c.userExitStore.ListUserExits(ctx, "")
	if err != nil {
		return nil, 0, "", 0, err
	}
	exits := make([]xraywizard.UserExitRecord, 0, len(allExits))
	for _, ex := range allExits {
		if ex.ServerID == nil || *ex.ServerID == serverID {
			exits = append(exits, ex)
		}
	}

	userEmails := make(map[string][]string)
	userPackageEmails := make(map[int64][]string)
	compositeByBase := make(map[string][]string)
	inboundsJSON := make([]map[string]any, 0, len(allInbounds))
	enabledInbounds := make([]xraywizard.InboundRecord, 0, len(allInbounds))

	for _, inb := range allInbounds {
		if !inb.Enabled {
			continue
		}

		creds, cerr := c.listActiveCredsForInbound(ctx, inb.ID)
		if cerr != nil {
			return nil, 0, "", 0, cerr
		}
		c.mu.Lock()
		extraCreds := c.extraCreds
		c.mu.Unlock()
		if extraCreds != nil {
			fedCreds, ferr := extraCreds(ctx, serverID, inb.Tag)
			if ferr != nil {
				return nil, 0, "", 0, fmt.Errorf("load federated inbound creds: %w", ferr)
			}
			if len(fedCreds) > 0 {
				creds = append(creds, fedCreds...)
			}
		}

		if xraywizard.ShouldOmitDormantInbound(inb.Protocol, inb.SettingsJSON, len(creds)) {
			// Keep inb.Enabled=true in DB, but omit from both inboundsJSON and enabledInbounds
			// so routing rules never reference a non-existent dormant inboundTag.
			continue
		}
		enabledInbounds = append(enabledInbounds, inb)

		flow := resolveVLESSFlow(inb.Protocol, inb.SettingsJSON, inb.Transport, inb.Security)
		protoCreds := make([]xraywizard.ProtocolCredInput, 0, len(creds))
		for _, cred := range creds {
			composed := composeXrayEmail(inb.Tag, cred.CredentialEmail)
			userEmails[cred.Username] = appendUniqueString(userEmails[cred.Username], cred.CredentialEmail)
			userEmails[cred.Username] = appendUniqueString(userEmails[cred.Username], composed)
			if cred.UserPackageID > 0 {
				userPackageEmails[cred.UserPackageID] = appendUniqueString(userPackageEmails[cred.UserPackageID], composed)
			}
			compositeByBase[cred.CredentialEmail] = appendUniqueString(compositeByBase[cred.CredentialEmail], composed)
			protoCreds = append(protoCreds, xraywizard.ProtocolCredInput{
				UserPackageID:    cred.UserPackageID,
				Username:         cred.Username,
				CredentialEmail:  cred.CredentialEmail,
				RuntimeEmail:     composed,
				CredentialUUID:   cred.CredentialUUID,
				CredentialSecret: cred.CredentialSecret,
				Flow:             flow,
				Level:            0,
			})
		}

		var (
			settings map[string]any
			serr     error
		)
		if sqlInbStore, ok := c.inboundStore.(*xraywizard.SQLInboundStore); ok {
			settings, serr = xraywizard.CompileInboundSettingsForInbound(ctx, sqlInbStore, inb, protoCreds)
		} else {
			settings, serr = xraywizard.CompileInboundSettings(inb.Tag, inb.Protocol, inb.SettingsJSON, inb.Transport, inb.Security, protoCreds)
		}
		if serr != nil {
			return nil, 0, "", 0, fmt.Errorf("compile inbound %s (%s) settings: %w", inb.Tag, inb.Protocol, serr)
		}

		inbObj := map[string]any{
			"tag":      inb.Tag,
			"listen":   defaultListen(inb.Listen),
			"port":     inb.Port,
			"protocol": strings.ToLower(strings.TrimSpace(inb.Protocol)),
			"settings": settings,
		}
		if strings.TrimSpace(inb.StreamJSON) != "" && strings.TrimSpace(inb.StreamJSON) != "{}" {
			var stream map[string]any
			if json.Unmarshal([]byte(inb.StreamJSON), &stream) == nil && len(stream) > 0 {
				inbObj["streamSettings"] = stream
			}
		}
		if strings.TrimSpace(inb.SniffingJSON) != "" && strings.TrimSpace(inb.SniffingJSON) != "{}" {
			var sniff map[string]any
			if json.Unmarshal([]byte(inb.SniffingJSON), &sniff) == nil && len(sniff) > 0 {
				inbObj["sniffing"] = sniff
			}
		}
		inboundsJSON = append(inboundsJSON, inbObj)
	}

	compiled, err := xraywizard.CompileServerRouting(xraywizard.RoutingCompileInput{
		ServerID:             serverID,
		Inbounds:             enabledInbounds,
		LoadBalancers:        lbs,
		UserExits:            exits,
		UserEmails:           userEmails,
		UserPackageEmails:    userPackageEmails,
		CompositeByBaseEmail: compositeByBase,
		DecryptFunc:          c.enc.Decrypt,
	})
	if err != nil {
		return nil, 0, "", 0, err
	}

	outbounds := compiled.Outbounds
	if c.allowLoopback {
		for _, ob := range outbounds {
			if ob["tag"] == "direct" && ob["protocol"] == "freedom" {
				ob["settings"] = map[string]any{
					"finalRules": []map[string]any{
						{"action": "allow", "ip": []string{"127.0.0.1/32"}},
					},
				}
			}
		}
	}

	doc := map[string]any{
		"log": map[string]any{
			"loglevel": "warning",
		},
		"stats": map[string]any{},
		"policy": map[string]any{
			"levels": map[string]any{
				"0": map[string]any{
					"statsUserUplink":   true,
					"statsUserDownlink": true,
					"statsUserOnline":   true,
				},
			},
			"system": map[string]any{
				"statsInboundUplink":    true,
				"statsInboundDownlink":  true,
				"statsOutboundUplink":   true,
				"statsOutboundDownlink": true,
			},
		},
		"inbounds":  inboundsJSON,
		"outbounds": outbounds,
		"routing":   compiled.Routing,
	}
	if len(compiled.Observatory) > 0 {
		doc["observatory"] = compiled.Observatory
	}
	if len(compiled.BurstObservatory) > 0 {
		doc["burstObservatory"] = compiled.BurstObservatory
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, 0, "", 0, err
	}
	sum := sha256.Sum256(raw)
	configHash := hex.EncodeToString(sum[:])

	var ver int64
	if c.serverStore != nil {
		var verr error
		if cs, ok := c.serverStore.(compiledSnapshotStore); ok {
			ver, _, verr = cs.EnsureFullConfigVersionWithSnapshot(ctx, serverID, configHash, snapshotSeq)
		} else {
			ver, _, verr = c.serverStore.EnsureFullConfigVersion(ctx, serverID, configHash)
		}
		if verr != nil && !errors.Is(verr, agenthub.ErrServerNotFound) {
			return nil, 0, "", 0, verr
		}
	}
	if ver <= 0 {
		ver = c.buildServerVersionFallback(serverID, configHash)
	}
	return raw, ver, configHash, snapshotSeq, nil
}

type dirtyServerMarker interface {
	MarkServerDirty(ctx context.Context, serverID int64, kind, reason string) error
}

func (c *XrayConfigCompiler) markFullSyncDirty(ctx context.Context, serverID int64, reason string) {
	if c == nil || c.serverStore == nil || serverID <= 0 {
		return
	}
	if dm, ok := c.serverStore.(dirtyServerMarker); ok {
		baseCtx := storage.WithoutTx(ctx)
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		_ = dm.MarkServerDirty(baseCtx, serverID, "xray_full", reason)
	}
}

// SyncServerFullConfigConfirmedWithSnapshot compiles and pushes the latest full Xray config,
// strictly requiring matching Version and non-empty ConfigHash before confirming the snapshot.
func (c *XrayConfigCompiler) SyncServerFullConfigConfirmedWithSnapshot(ctx context.Context, serverID int64) (string, int64, string, int64, *agenthub.ConfigSyncResultPayload, error) {
	if c == nil || c.hub == nil || serverID <= 0 {
		return "", 0, "", 0, nil, nil
	}
	srv, err := c.serverStore.GetServerByID(ctx, serverID)
	if err != nil {
		return "", 0, "", 0, nil, err
	}
	if !serverSupportsXrayAndRateLimit(srv) {
		return "", 0, "", 0, nil, nil
	}
	raw, ver, configHash, snapshotSeq, err := c.BuildFullServerXrayConfigWithSnapshot(ctx, serverID)
	if err != nil {
		if !isTerminalDispatchErr(err) {
			c.markFullSyncDirty(ctx, serverID, err.Error())
		}
		return "", 0, "", 0, nil, err
	}
	opID, _, res, err := c.hub.SyncXrayConfigConfirmedWithMeta(ctx, serverID, agenthub.ConfigSyncPayload{
		Mode:       "full",
		Version:    ver,
		ConfigHash: configHash,
		FullConfig: raw,
	}, 8*time.Second)
	if errors.Is(err, agenthub.ErrSyncQueuedOffline) {
		c.markFullSyncDirty(ctx, serverID, "queued_offline")
		c.mu.Lock()
		c.lastSync[serverID] = time.Now()
		c.mu.Unlock()
		return opID, ver, configHash, snapshotSeq, res, err
	}
	if err != nil {
		if !isTerminalDispatchErr(err) {
			c.markFullSyncDirty(ctx, serverID, err.Error())
		}
		return opID, ver, configHash, snapshotSeq, res, err
	}
	if res == nil || !res.OK {
		reason := "full xray config sync rejected"
		if res != nil && strings.TrimSpace(res.Error) != "" {
			reason = strings.TrimSpace(res.Error)
		}
		c.markFullSyncDirty(ctx, serverID, reason)
		return opID, ver, configHash, snapshotSeq, res, fmt.Errorf("%w: %s", agenthub.ErrAgentSyncRejected, reason)
	}
	gotHash := strings.TrimSpace(res.ConfigHash)
	if res.Version != ver {
		verErr := fmt.Errorf("%w: version mismatch (got %d want %d)", agenthub.ErrAgentSyncRejected, res.Version, ver)
		c.markFullSyncDirty(ctx, serverID, verErr.Error())
		return opID, ver, configHash, snapshotSeq, res, verErr
	}
	if gotHash == "" || gotHash != configHash {
		hashErr := fmt.Errorf("%w: config_hash mismatch (got %q want %q)", agenthub.ErrAgentSyncRejected, gotHash, configHash)
		c.markFullSyncDirty(ctx, serverID, hashErr.Error())
		return opID, ver, configHash, snapshotSeq, res, hashErr
	}
	c.mu.Lock()
	c.lastSync[serverID] = time.Now()
	c.mu.Unlock()
	c.fireFullSyncApplied(ctx, serverID, res.Version, ver, gotHash, configHash, snapshotSeq)
	return opID, ver, configHash, snapshotSeq, res, nil
}

// SyncServerFullConfigConfirmed compiles and pushes the latest full Xray config, waiting for ACK on WS agents.
func (c *XrayConfigCompiler) SyncServerFullConfigConfirmed(ctx context.Context, serverID int64) (int64, *agenthub.ConfigSyncResultPayload, error) {
	_, ver, _, _, res, err := c.SyncServerFullConfigConfirmedWithSnapshot(ctx, serverID)
	return ver, res, err
}

// SyncServerFullConfig compiles and pushes the latest full Xray config to serverID.
// Queueing for an offline/HTTP/Pull server is treated as non-fatal so CRUD endpoints stay responsive.
func (c *XrayConfigCompiler) SyncServerFullConfig(ctx context.Context, serverID int64) error {
	_, _, err := c.SyncServerFullConfigConfirmed(ctx, serverID)
	if errors.Is(err, agenthub.ErrSyncQueuedOffline) {
		return nil
	}
	return err
}

func (c *XrayConfigCompiler) maybeAutoSyncOnHeartbeat(parentCtx context.Context, serverID int64, hb agenthub.HeartbeatPayload) {
	if parentCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
	defer cancel()
	if c.serverStore != nil {
		srv, serr := c.serverStore.GetServerByID(ctx, serverID)
		if serr != nil || !serverSupportsXrayAndRateLimit(srv) {
			return
		}
	}
	inbounds, err := c.inboundStore.ListInbounds(ctx, serverID)
	if err != nil {
		return
	}
	hasEnabled := false
	for _, inb := range inbounds {
		if inb.Enabled {
			hasEnabled = true
			break
		}
	}
	if !hasEnabled && len(inbounds) == 0 && hb.ConfigVersion == 0 && !hb.XrayRunning {
		return
	}
	raw, ver, configHash, snapshotSeq, err := c.BuildFullServerXrayConfigWithSnapshot(ctx, serverID)
	if err != nil {
		return
	}
	hbHash := strings.TrimSpace(hb.ConfigHash)
	if hb.XrayRunning && hb.ConfigVersion == ver && hbHash != "" && hbHash == configHash {
		c.fireFullSyncApplied(ctx, serverID, hb.ConfigVersion, ver, hbHash, configHash, snapshotSeq)
		return
	}
	c.mu.Lock()
	last := c.lastSync[serverID]
	if time.Since(last) < 10*time.Second {
		c.mu.Unlock()
		return
	}
	c.lastSync[serverID] = time.Now()
	c.mu.Unlock()
	res, err := c.hub.SyncXrayConfigConfirmed(ctx, serverID, agenthub.ConfigSyncPayload{
		Mode:       "full",
		Version:    ver,
		ConfigHash: configHash,
		FullConfig: raw,
	}, 8*time.Second)
	if err == nil && res != nil && res.OK {
		gotHash := strings.TrimSpace(res.ConfigHash)
		if res.Version == ver && gotHash != "" && gotHash == configHash {
			c.fireFullSyncApplied(ctx, serverID, res.Version, ver, gotHash, configHash, snapshotSeq)
		} else {
			logger.Warn("Subseek 自动下发 Xray 全量配置确认版本/哈希不匹配", "server_id", serverID, "want_ver", ver, "got_ver", res.Version, "want_hash", configHash, "got_hash", gotHash)
		}
		return
	}
	if err != nil && !errors.Is(err, agenthub.ErrSyncQueuedOffline) {
		logger.Warn("Subseek 自动下发 Xray 全量配置失败", "server_id", serverID, "error", err)
	}
}

func defaultListen(listen string) string {
	if strings.TrimSpace(listen) == "" {
		return "0.0.0.0"
	}
	return strings.TrimSpace(listen)
}

func appendUniqueString(list []string, val string) []string {
	for _, item := range list {
		if item == val {
			return list
		}
	}
	return append(list, val)
}

func toAgentRateLimitPush(snap *ratelimit.PushPayload) *agenthub.RateLimitPushPayload {
	if snap == nil {
		return &agenthub.RateLimitPushPayload{
			Version:    time.Now().UTC().UnixMilli(),
			ReplaceAll: true,
			Users:      []agenthub.UserRateLimit{},
		}
	}
	users := make([]agenthub.UserRateLimit, 0, len(snap.Users))
	for _, u := range snap.Users {
		users = append(users, agenthub.UserRateLimit{
			Email:             u.Email,
			SpeedLimitBps:     u.SpeedLimitBPS,
			TempSpeedLimitBps: u.TempSpeedLimitBPS,
			DeviceLimit:       u.DeviceLimit,
			OnlineIPLimit:     u.OnlineIPLimit,
			IPExceedAction:    u.IPExceedAction,
			TempUntilUnix:     u.TempUntilUnix,
		})
	}
	return &agenthub.RateLimitPushPayload{
		Version:    snap.Version,
		ReplaceAll: true,
		Users:      users,
	}
}

func resolveBillingMultiplier(_ *sql.DB, billingStore *billing.SQLStore) ledger.BillingResolver {
	return func(ctx context.Context, serverID int64, delta ledger.UserDelta) int64 {
		up := delta.UpBytes
		down := delta.DownBytes
		if up < 0 {
			up = 0
		}
		if down < 0 {
			down = 0
		}
		if strings.TrimSpace(delta.Email) == "" {
			return up + down
		}
		userPkg, err := billingStore.GetUserPackageByEmail(ctx, delta.Email)
		if err != nil {
			return up + down
		}
		pkg, err := billingStore.GetPackage(ctx, userPkg.PackageID)
		if err != nil {
			return up + down
		}
		mult := 1.0
		if delta.InboundTag != "" {
			if override, inboundDef, found, lerr := billingStore.LookupNodeMultiplier(ctx, userPkg.PackageID, serverID, delta.InboundTag); lerr == nil && found {
				mult = billing.ResolveMultiplier(override, inboundDef)
			}
		}
		return billing.CalculateBilledBytes(pkg.BillingDirection, up, down, mult)
	}
}

func unixTimeOrNow(unixSec int64) time.Time {
	if unixSec <= 0 {
		return time.Now().UTC()
	}
	return time.Unix(unixSec, 0).UTC()
}

// wireSubseekServices mounts all Subseek AgentHub, Xray wizard, ACME, billing,
// rate-limit, 8D ledger, and legacy migration services & routes onto mux.
func wireSubseekServices(
	parentCtx context.Context,
	mux *http.ServeMux,
	repo *storage.TrafficRepository,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	allowedOrigins []string,
) (*SubseekRuntime, error) {
	if repo == nil || repo.DB() == nil {
		return nil, errors.New("subseek wiring requires initialized TrafficRepository")
	}
	db := repo.DB()
	enc := repoEncryptorAdapter{repo: repo}
	ssrfOpts := subseekSSRFOptions()
	masterURL := subseekMasterURL()

	// 0. Ensure Phase 3 schemas idempotently before constructing stores/services.
	for _, step := range []struct {
		name string
		fn   func(context.Context, *sql.DB) error
	}{
		{"billing", billing.EnsureSchema},
		{"ledger", ledger.EnsureSchema},
		{"mcp", mcp.EnsureSchema},
		{"phase3_user_features", handler.EnsurePhase3UserFeatureSchema},
	} {
		if err := step.fn(parentCtx, db); err != nil {
			return nil, fmt.Errorf("ensure %s schema: %w", step.name, err)
		}
	}

	// 1. Stores backed by the shared WAL+FK SQLite database.
	serverStore := agenthub.NewSQLServerStore(db)
	inboundStore := xraywizard.NewSQLInboundStore(db)
	userExitStore := xraywizard.NewSQLUserExitStore(db, enc)
	nodeSyncer := nodesync.NewSyncer(repo, inboundStore, serverStore, userExitStore)
	realityDomainStore := xraywizard.NewSQLRealityDomainStore(db)
	acmeStore := acme.NewSQLACMEStore(db, enc)
	billingStore := billing.NewSQLStore(db)
	rlStore := ratelimit.NewSQLStore(db)
	ledgerStore := ledger.NewSQLStore(db)

	// 2. AgentHub (WebSocket + HTTP + Pull modes with HMAC-SHA256 auth).
	checkOrigin := func(r *http.Request) bool {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin == "" {
			return true
		}
		if len(allowedOrigins) == 0 || (len(allowedOrigins) == 1 && allowedOrigins[0] == "*") {
			return true
		}
		return originAllowed(origin, allowedOrigins)
	}
	hub, err := agenthub.NewHub(agenthub.HubOptions{
		Store:       serverStore,
		Encryptor:   enc,
		CheckOrigin: checkOrigin,
	})
	if err != nil {
		return nil, fmt.Errorf("init agenthub: %w", err)
	}

	// 3. Shared lifecycle context for background schedulers and hub callbacks.
	bgCtx, bgCancel := context.WithCancel(parentCtx)

	// 4. Full Xray config compiler (inbounds + active credentials + routing + stats/policy).
	compiler := NewXrayConfigCompiler(db, serverStore, inboundStore, userExitStore, enc, hub, ssrfOpts.AllowLoopback).
		WithBillingStore(billingStore)

	// 4. RateLimit service (SpeedMonitor + dynamic ratelimit.push bridge).
	rlPusher := &hubRateLimitPusher{hub: hub, serverStore: serverStore}
	rlSvc := ratelimit.NewService(rlStore, rlPusher)

	// 5. Billing service (multi-package carpooling + confirmed delta upsert/remove + RateLimitHook).
	pkgHook := &delegatingRateLimitHook{base: rlSvc}
	billingSvc := billing.NewService(
		billingStore,
		newHubBillingPusher(db, hub, compiler).withServerStore(serverStore).withBillingStore(billingStore),
		billing.WithRateLimitHook(pkgHook),
	)
	rt := &SubseekRuntime{
		Hub:            hub,
		ServerStore:    serverStore,
		InboundStore:   inboundStore,
		UserExitStore:  userExitStore,
		NodeSyncer:     nodeSyncer,
		BillingSvc:     billingSvc,
		RateLimitSvc:   rlSvc,
		BillingStore:   billingStore,
		Compiler:       compiler,
		pkgHook:        pkgHook,
		outboxWake:     make(chan int64, 64),
		rlPendingAcks:  make(map[int64][]pendingRateLimitAck),
		outboxInFlight: make(map[int64]bool),
		cancel:         bgCancel,
	}
	rlPusher.onPush = func(ctx context.Context, serverID, version int64, replaceAll, deliveredLive bool, rlBefore int64) {
		if !replaceAll {
			return
		}
		if deliveredLive {
			rt.recordPendingRLAck(serverID, version, rlBefore)
			return
		}
		if wm, ok := rt.lookupDirtyUpdatedAt(ctx, serverID, "ratelimit"); ok {
			rt.recordPendingRLAck(serverID, version, wm)
		}
	}
	markRLDirtyInTx := func(ctx context.Context, serverIDs []int64, reason string) error {
		for _, sid := range serverIDs {
			if sid <= 0 {
				continue
			}
			srv, gerr := serverStore.GetServerByID(ctx, sid)
			if errors.Is(gerr, agenthub.ErrServerNotFound) {
				continue
			}
			if gerr != nil {
				return gerr
			}
			if !serverSupportsXrayAndRateLimit(srv) {
				continue
			}
			if _, verr := rlStore.NextVersion(ctx, sid); verr != nil {
				return verr
			}
			if merr := serverStore.MarkServerDirty(ctx, sid, "ratelimit", reason); merr != nil {
				return merr
			}
		}
		return nil
	}
	rlSvc.SetDirtyMarker(markRLDirtyInTx)
	rlSvc.SetPostCommitDispatcher(func(fn func()) { rt.trySpawn(fn) })
	billingSvc.SetDirtyMarker(markRLDirtyInTx)
	billingSvc.SetPostCommitDispatcher(func(fn func()) { rt.trySpawn(fn) })

	clearXrayFullDirtyIfCurrent := func(ctx context.Context, serverID, appliedVer int64, gotHash string) {
		srv, err := serverStore.GetServerByID(ctx, serverID)
		if err != nil {
			return
		}
		if srv.ConfigVersion <= appliedVer && strings.TrimSpace(srv.LastConfigHash) == strings.TrimSpace(gotHash) {
			_ = rt.clearServerDirtyLogged(ctx, serverID, "xray_full", math.MaxInt64)
		}
	}
	hub.OnRateLimitAck(func(serverID int64, ack agenthub.RateLimitAckPayload) {
		if bgCtx.Err() != nil {
			return
		}
		cbCtx, cancel := context.WithTimeout(bgCtx, 5*time.Second)
		defer cancel()
		if !ack.OK {
			errMsg := strings.TrimSpace(ack.Error)
			if errMsg == "" {
				errMsg = "ratelimit_ack_rejected"
			}
			_ = rt.markServerDirtyLogged(cbCtx, serverID, "ratelimit", errMsg)
			return
		}
		if ack.Version <= 0 {
			return
		}
		if maxBefore, ok := rt.consumePendingRLAck(serverID, ack.Version); ok {
			_ = rt.clearServerDirtyLogged(cbCtx, serverID, "ratelimit", maxBefore)
		}
	})
	hub.OnXrayModeSwitchSuccess(func(serverID int64, _ string, _ bool) {
		if bgCtx.Err() != nil {
			return
		}
		rt.trySpawn(func() {
			if bgCtx.Err() != nil {
				return
			}
			syncCtx, cancel := context.WithTimeout(bgCtx, 20*time.Second)
			defer cancel()
			rt.NotifyServerConfigChanged(syncCtx, serverID)
		})
	})
	compiler.SetOnFullSyncApplied(func(ctx context.Context, serverID int64, appliedVer, expectedVer int64, gotHash, wantHash string, snapshotSeq int64) {
		if err := billingSvc.AcknowledgeFullConfigSnapshot(ctx, serverID, appliedVer, expectedVer, gotHash, wantHash, snapshotSeq); err != nil {
			logger.Warn("Subseek 全量同步确认回写计费状态失败", "server_id", serverID, "version", appliedVer, "error", err)
		}
		if gotHash != "" && gotHash == wantHash && appliedVer == expectedVer {
			clearXrayFullDirtyIfCurrent(ctx, serverID, appliedVer, gotHash)
		}
	})
	hub.OnConfigSyncResult(func(serverID int64, res agenthub.ConfigSyncResultPayload) {
		if bgCtx.Err() != nil {
			return
		}
		if res.NeedFullSync {
			rt.trySpawn(func() {
				if bgCtx.Err() != nil {
					return
				}
				fsCtx, cancel := context.WithTimeout(bgCtx, 15*time.Second)
				defer cancel()
				if ferr := compiler.SyncServerFullConfig(fsCtx, serverID); ferr != nil {
					logger.Warn("Subseek NeedFullSync 升级全量同步失败", "server_id", serverID, "error", ferr)
				}
			})
		}
		if !res.OK || res.Version <= 0 {
			return
		}
		cbCtx, cancel := context.WithTimeout(bgCtx, 5*time.Second)
		defer cancel()
		if opID := nonEmptyStr(res.OpID, res.ReplyTo); opID != "" {
			if err := billingSvc.AcknowledgeDeltaConfigOp(cbCtx, serverID, opID, res.Version); err != nil {
				logger.Warn("Subseek 增量配置确认回写计费状态失败", "server_id", serverID, "op_id", opID, "version", res.Version, "error", err)
			}
		}
		if wantHash, snapshotSeq, ok := compiler.lookupCompiledFullSnapshot(cbCtx, serverID, res.Version); ok {
			gotHash := strings.TrimSpace(res.ConfigHash)
			if gotHash != "" && gotHash == wantHash {
				if err := billingSvc.AcknowledgeFullConfigSnapshot(cbCtx, serverID, res.Version, res.Version, gotHash, wantHash, snapshotSeq); err != nil {
					logger.Warn("Subseek 全量配置确认回写计费状态失败", "server_id", serverID, "version", res.Version, "error", err)
				}
				clearXrayFullDirtyIfCurrent(cbCtx, serverID, res.Version, gotHash)
			}
		}
	})
	hub.OnAgentRegister(func(serverID int64, _ agenthub.RegisterPayload) {
		if bgCtx.Err() != nil || !hub.HasActiveWSSession(serverID) {
			return
		}
		rt.trySpawn(func() {
			if bgCtx.Err() != nil {
				return
			}
			bCtx, cancel := context.WithTimeout(bgCtx, 20*time.Second)
			defer cancel()
			rt.bootstrapAgentSession(bCtx, serverID)
		})
	})
	hasEnabledInbounds := func(ctx context.Context, sid int64) bool {
		inbs, ierr := inboundStore.ListInbounds(ctx, sid)
		if ierr != nil {
			return false
		}
		for _, inb := range inbs {
			if inb.Enabled {
				return true
			}
		}
		return false
	}
	hub.SetBeforeQueueDrain(func(ctx context.Context, srv *agenthub.ServerRecord, coldBoot bool, isPull bool) {
		if srv == nil || hub.HasActiveWSSession(srv.ID) {
			return
		}
		baseCtx := storage.WithoutTx(ctx)
		var hasDirtyFull, hasDirtyRL bool
		var dirtyRLAt int64
		if dirty, err := serverStore.ListDirtyServers(baseCtx, ""); err == nil {
			for _, d := range dirty {
				if d.ServerID != srv.ID {
					continue
				}
				switch d.Kind {
				case "xray_full":
					hasDirtyFull = true
				case "ratelimit":
					hasDirtyRL = true
					dirtyRLAt = d.UpdatedAt
				}
			}
		}
		if serverSupportsXrayAndRateLimit(srv) && !isPull {
			needXrayFull := hasDirtyFull
			hasXrayState := false
			if coldBoot {
				inboundCount := 0
				if inbs, ierr := inboundStore.ListInbounds(baseCtx, srv.ID); ierr == nil {
					inboundCount = len(inbs)
				}
				hasXrayState = srv.ConfigVersion > 0 || inboundCount > 0 || hasDirtyFull
				if hasXrayState {
					needXrayFull = true
				}
			}
			if !needXrayFull {
				if snap, ok := hub.GetLiveSnapshot(srv.ID); ok && snap.HasHeartbeat {
					hbHash := strings.TrimSpace(snap.Metrics.ConfigHash)
					if (!snap.Metrics.XrayRunning && (srv.ConfigVersion > 0 || hasEnabledInbounds(baseCtx, srv.ID))) ||
						(srv.ConfigVersion > 0 && snap.Metrics.ConfigVersion < srv.ConfigVersion) ||
						(srv.LastConfigHash != "" && hbHash != "" && hbHash != srv.LastConfigHash) {
						needXrayFull = true
					}
				}
			}
			if needXrayFull {
				_, _, _ = compiler.SyncServerFullConfigConfirmed(baseCtx, srv.ID)
			}
			if hasDirtyRL || coldBoot {
				rlBefore := dirtyRLAt
				if rlBefore <= 0 {
					rlBefore = time.Now().UTC().UnixNano()
				}
				_, _ = rlSvc.PushServerSnapshot(baseCtx, srv.ID, func(pCtx context.Context, snap *ratelimit.PushPayload) error {
					rlSnap := toAgentRateLimitPush(snap)
					if !(hasDirtyRL || hasXrayState || len(rlSnap.Users) > 0) {
						return nil
					}
					if _, _, perr := hub.PushRateLimitsConfirmedDelivery(pCtx, srv.ID, *rlSnap); perr != nil && !isTerminalDispatchErr(perr) {
						_ = rt.markServerDirtyLogged(pCtx, srv.ID, "ratelimit", perr.Error())
					} else if perr == nil && rlBefore > 0 {
						rt.recordPendingRLAck(srv.ID, rlSnap.Version, rlBefore)
					}
					return nil
				})
			}
			if coldBoot && !needXrayFull && billingSvc != nil {
				_ = billingSvc.ReplayPendingRevocations(baseCtx, srv.ID)
			}
		}
		if fwd := rt.forwardSvc.Load(); fwd != nil && agenthub.CheckRolePermission(srv.Role, agenthub.MsgForwardSync, "") == nil {
			_ = fwd.HydrateServerOutbox(baseCtx, srv.ID, coldBoot)
		}
	})
	hub.OnQueueDrained(func(_ context.Context, _ *agenthub.ServerRecord, _ []agenthub.Envelope) {
		// R4-03: Never clear "ratelimit" dirty merely upon draining commandQueue;
		// wait for real ratelimit.ack matching the dispatched ReplaceAll version.
	})

	// 6. 8-dimension Traffic Ledger service with offline IP2Region fallback and multiplier resolver.
	ipResolver, err := ledger.NewIPRegionResolver(strings.TrimSpace(os.Getenv("SUBSEEK_IP2REGION_PATH")))
	if err != nil {
		logger.Warn("IP2Region 数据库加载失败，降级为无地域标注解析器", "error", err)
		ipResolver, _ = ledger.NewIPRegionResolver("")
	}
	ledgerSvc := ledger.NewService(
		ledgerStore,
		ipResolver,
		ledger.WithBillingResolver(resolveBillingMultiplier(db, billingStore)),
	)

	// 7. Reality SNI Pool & ACME v2 service.
	realityPool := xraywizard.NewRealityPoolService(realityDomainStore, hub, ssrfOpts)
	acmeSvc, err := acme.NewService(acme.ServiceOptions{
		Store:        acmeStore,
		Encryptor:    enc,
		Deployer:     hub,
		ContactEmail: strings.TrimSpace(os.Getenv("SUBSEEK_ACME_EMAIL")),
		SSRFOpts:     ssrfOpts,
	})
	if err != nil {
		bgCancel()
		hub.Close()
		return nil, fmt.Errorf("init acme service: %w", err)
	}

	// 8. Pull-mode configuration & rate-limit snapshot provider.
	hub.SetPullConfigProvider(func(ctx context.Context, serverID int64, clientVersion int64) (*agenthub.PullConfigResponse, error) {
		srv, serr := serverStore.GetServerByID(ctx, serverID)
		if serr != nil {
			return nil, serr
		}
		if !serverSupportsXrayAndRateLimit(srv) {
			return &agenthub.PullConfigResponse{
				UpToDate:             true,
				Version:              0,
				Role:                 srv.Role,
				XrayMode:             srv.XrayMode,
				AgentDomain:          srv.AgentDomain,
				BackupMasterURLs:     srv.BackupMasterURLs,
				HeartbeatIntervalSec: 15,
				StatsIntervalSec:     10,
				PullIntervalSec:      30,
			}, nil
		}
		raw, ver, _, _, cerr := compiler.BuildFullServerXrayConfigWithSnapshot(ctx, serverID)
		if cerr != nil {
			return nil, cerr
		}
		baseCtx := storage.WithoutTx(ctx)
		clientRLVer, hasClientRLVer := agenthub.PullRateLimitVersionFromContext(ctx)
		if hasClientRLVer && clientRLVer > 0 {
			if maxBefore, ok := rt.consumePendingRLAck(serverID, clientRLVer); ok {
				_ = rt.clearServerDirtyLogged(baseCtx, serverID, "ratelimit", maxBefore)
			}
		}
		dirtyRLAt, hasDirtyRL := rt.lookupDirtyUpdatedAt(baseCtx, serverID, "ratelimit")
		var rlSnap *agenthub.RateLimitPushPayload
		if rlSvc != nil {
			curVer, curErr := rlSvc.CurrentVersion(baseCtx, serverID)
			if curErr != nil {
				return nil, curErr
			}
			var (
				snap  *ratelimit.PushPayload
				rlErr error
			)
			if hasDirtyRL && hasClientRLVer && clientRLVer >= curVer && !rt.hasPendingRLAckCovering(serverID, dirtyRLAt, clientRLVer) {
				snap, rlErr = rlSvc.BuildServerSnapshot(baseCtx, serverID)
			} else {
				snap, rlErr = rlSvc.BuildServerSnapshotReadOnly(baseCtx, serverID)
			}
			if rlErr != nil {
				return nil, rlErr
			}
			rlSnap = toAgentRateLimitPush(snap)
			if hasDirtyRL {
				rt.recordPendingRLAck(serverID, rlSnap.Version, dirtyRLAt)
			}
		}
		xrayStopped := false
		if snap, ok := hub.GetLiveSnapshot(serverID); ok && (snap.HasHeartbeat || snap.HasPullXrayStatus) && !snap.Metrics.XrayRunning && (srv.ConfigVersion > 0 || hasEnabledInbounds(ctx, serverID)) {
			xrayStopped = true
		}
		if clientVersion >= ver && !xrayStopped {
			return &agenthub.PullConfigResponse{
				UpToDate:             true,
				Version:              ver,
				Role:                 srv.Role,
				XrayMode:             srv.XrayMode,
				AgentDomain:          srv.AgentDomain,
				BackupMasterURLs:     srv.BackupMasterURLs,
				HeartbeatIntervalSec: 15,
				StatsIntervalSec:     10,
				PullIntervalSec:      30,
				RateLimits:           rlSnap,
			}, nil
		}
		return &agenthub.PullConfigResponse{
			UpToDate:             false,
			Version:              ver,
			Role:                 srv.Role,
			XrayMode:             srv.XrayMode,
			AgentDomain:          srv.AgentDomain,
			BackupMasterURLs:     srv.BackupMasterURLs,
			HeartbeatIntervalSec: 15,
			StatsIntervalSec:     10,
			PullIntervalSec:      30,
			Config:               raw,
			RateLimits:           rlSnap,
		}, nil
	})

	// 9. Auto-sync compiled full config and replay durable outbox entries when a WS-connected agent heartbeats.
	//    HTTP and Pull modes hydrate synchronously via SetBeforeQueueDrain / SetPullConfigProvider to avoid async queue races.
	hub.OnHeartbeat(func(serverID int64, hb agenthub.HeartbeatPayload) {
		if bgCtx.Err() != nil || !hub.HasActiveWSSession(serverID) {
			return
		}
		rt.trySpawn(func() {
			if bgCtx.Err() != nil {
				return
			}
			compiler.maybeAutoSyncOnHeartbeat(bgCtx, serverID, hb)
			if bgCtx.Err() != nil {
				return
			}
			rctx, cancel := context.WithTimeout(bgCtx, 10*time.Second)
			defer cancel()
			rt.flushOutbox(rctx, serverID)
		})
	})

	// 10. Three-way stats.report ingestion loop:
	//     (a) billingSvc.ApplyStatsReport -> accumulate billed bytes & instant delta.remove_users on exhaustion
	//     (b) rlSvc.EvaluateSpeedReport   -> SpeedMonitor sustained/burst throttling + ratelimit.push
	//     (c) ledgerSvc.IngestStatsReport -> 8-dim daily ledger + IP hops + NIC reconciliation
	//     Executed synchronously inside SQLServerStore.RunInStatsTx so stats.report_ack and
	//     ReportID claiming happen atomically strictly after billing, rate-limit, and ledger commit,
	//     while wsReadPump stays free to receive xray.config.sync_result replies without deadlock.
	hub.OnStatsReportE(func(ctx context.Context, serverID int64, report agenthub.StatsReportPayload) error {
		if bgCtx.Err() != nil {
			return bgCtx.Err()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		winStart := unixTimeOrNow(report.WindowStart)
		winEnd := unixTimeOrNow(report.WindowEnd)
		// Preserve outer RunInStatsTx context when present so post-commit hooks registered
		// via storage.OnTxCommit are not canceled when this callback returns before tx.Commit().
		cbCtx := ctx
		if storage.TxCommitHooksFromContext(ctx) == nil {
			var cancel context.CancelFunc
			cbCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
		}

		// Attribute inbound_tag when exactly one inbound carried traffic in this stats window,
		// enabling accurate per-inbound multiplier billing and 8D ledger inbound attribution.
		singleInboundTag := ""
		activeInboundCount := 0
		for _, inb := range report.InboundDeltas {
			if (inb.UpBytes > 0 || inb.DownBytes > 0) && strings.TrimSpace(inb.Tag) != "" {
				singleInboundTag = strings.TrimSpace(inb.Tag)
				activeInboundCount++
			}
		}
		if activeInboundCount != 1 {
			singleInboundTag = ""
		}

		billingDeltas := make([]billing.UserTrafficDelta, 0, len(report.UserDeltas))
		speedSamples := make([]ratelimit.UserSpeedSample, 0, len(report.UserDeltas))

		for _, u := range report.UserDeltas {
			tagFromEmail, baseEmail := splitXrayEmail(u.Email)
			inbTag := strings.TrimSpace(u.InboundTag)
			if inbTag == "" {
				inbTag = tagFromEmail
			}
			if inbTag == "" && activeInboundCount == 1 {
				inbTag = singleInboundTag
			}
			billingDeltas = append(billingDeltas, billing.UserTrafficDelta{
				Email:       baseEmail,
				InboundTag:  inbTag,
				UpBytes:     u.UpBytes,
				DownBytes:   u.DownBytes,
				PeakUpBPS:   u.PeakUpBps,
				PeakDownBPS: u.PeakDownBps,
				ActiveConns: u.ActiveConns,
				OnlineIPs:   append([]string(nil), u.OnlineIPs...),
			})
			speedSamples = append(speedSamples, ratelimit.UserSpeedSample{
				Email:       baseEmail,
				UpBytes:     u.UpBytes,
				DownBytes:   u.DownBytes,
				PeakUpBPS:   u.PeakUpBps,
				PeakDownBPS: u.PeakDownBps,
			})
		}

		ledgerInboundDeltas := make([]ledger.InboundDelta, 0, len(report.InboundDeltas))
		for _, inb := range report.InboundDeltas {
			ledgerInboundDeltas = append(ledgerInboundDeltas, ledger.InboundDelta{
				Tag:       inb.Tag,
				UpBytes:   inb.UpBytes,
				DownBytes: inb.DownBytes,
			})
		}

		srvRole := ""
		if srv, serr := serverStore.GetServerByID(cbCtx, serverID); serr == nil && srv != nil {
			srvRole = srv.Role
		}

		applyRes, berr := billingSvc.ApplyStatsReport(cbCtx, billing.StatsReport{
			ServerID:    serverID,
			ServerRole:  srvRole,
			WindowStart: winStart,
			WindowEnd:   winEnd,
			UserDeltas:  billingDeltas,
		})
		if berr != nil {
			logger.Warn("Subseek 计费统计摄入失败", "server_id", serverID, "error", berr)
			return berr
		}

		ledgerUserDeltas := make([]ledger.UserDelta, 0, len(report.UserDeltas))
		if applyRes != nil && len(applyRes.SettledDeltas) == len(report.UserDeltas) {
			for i, u := range report.UserDeltas {
				sd := applyRes.SettledDeltas[i]
				ledgerUserDeltas = append(ledgerUserDeltas, ledger.UserDelta{
					Email:          sd.Email,
					Username:       sd.Username,
					UserPackageID:  sd.UserPackageID,
					InboundTag:     sd.InboundTag,
					ForwardChainID: report.ForwardChainID,
					UpBytes:        sd.UpBytes,
					DownBytes:      sd.DownBytes,
					BilledBytes:    sd.BilledBytes,
					BilledKnown:    sd.BilledKnown,
					Unattributed:   sd.Unattributed,
					PeakUpBPS:      u.PeakUpBps,
					PeakDownBPS:    u.PeakDownBps,
					ActiveConns:    u.ActiveConns,
					OnlineIPs:      append([]string(nil), u.OnlineIPs...),
				})
			}
		} else {
			for i, u := range report.UserDeltas {
				bd := billingDeltas[i]
				ledgerUserDeltas = append(ledgerUserDeltas, ledger.UserDelta{
					Email:          bd.Email,
					InboundTag:     bd.InboundTag,
					ForwardChainID: report.ForwardChainID,
					UpBytes:        bd.UpBytes,
					DownBytes:      bd.DownBytes,
					PeakUpBPS:      u.PeakUpBps,
					PeakDownBPS:    u.PeakDownBps,
					ActiveConns:    u.ActiveConns,
					OnlineIPs:      append([]string(nil), u.OnlineIPs...),
				})
			}
		}

		if _, rerr := rlSvc.EvaluateSpeedReport(cbCtx, ratelimit.SpeedReport{
			ServerID:    serverID,
			WindowStart: winStart,
			WindowEnd:   winEnd,
			Samples:     speedSamples,
		}); rerr != nil {
			logger.Warn("Subseek 自动限速判定失败", "server_id", serverID, "error", rerr)
			return rerr
		}

		if lerr := ledgerSvc.IngestStatsReport(cbCtx, ledger.StatsReport{
			ServerID:      serverID,
			WindowStart:   winStart,
			WindowEnd:     winEnd,
			UserDeltas:    ledgerUserDeltas,
			InboundDeltas: ledgerInboundDeltas,
			NICDelta: ledger.NICDelta{
				RXBytes: report.NICDelta.Rx,
				TXBytes: report.NICDelta.Tx,
			},
		}); lerr != nil {
			logger.Warn("Subseek 8维流量账本摄入失败", "server_id", serverID, "error", lerr)
			return lerr
		}
		// R3-02: Schedule durable outbox compensation after tx commit releases statsMu.
		storage.OnTxCommit(cbCtx, func() {
			rt.triggerOutboxFlush(serverID)
		})
		return nil
	})

	// 11. Legacy baseline migrator bridge (Preview via SQLLegacyMigrator, Execute via repo.ImportLegacyBaselineDB).
	uploadDir := filepath.Join("data", "legacy-uploads")
	_ = os.MkdirAll(uploadDir, 0o700)
	migrator := &legacyMigratorBridge{
		previewer: handler.NewSQLLegacyMigrator(db, uploadDir),
		repo:      repo,
		uploadDir: uploadDir,
	}

	// 12. Wire Phase 3 handler defaults & single authoritative Clash proxy builder.
	handler.SetDefaultBillingService(billingSvc)
	handler.SetDefaultProxyBuilder(makeNodesyncProxyBridge(inboundStore))
	handler.SetDefaultTrafficDashboardHub(hub)
	handler.SetDefaultUserCreatePackageBinder(func(ctx context.Context, username string, packageID int64, durationDays *int) error {
		req := billing.BindUserPackageRequest{
			Username:  username,
			PackageID: packageID,
		}
		if durationDays != nil && *durationDays > 0 {
			req.DurationDays = durationDays
		}
		_, err := billingSvc.BindUserPackage(ctx, req)
		return err
	})

	// 13. Mount all Subseek HTTP / WebSocket / SSE route groups.
	onConfigChanged := rt.NotifyServerConfigChanged
	srvHandler := handler.NewServerHandler(hub, serverStore, enc, masterURL, ssrfOpts).
		WithNodeSyncer(nodeSyncer).
		WithInboundStore(inboundStore).
		WithConfigChanged(onConfigChanged)
	srvHandler.RegisterRoutes(mux, tokenStore, userRepo)
	srvHandler.RegisterInboundScanClaimRoutes(mux, tokenStore, userRepo)
	handler.NewXrayInboundHandler(inboundStore, userExitStore, hub, onConfigChanged).
		WithNodeSyncer(nodeSyncer).
		RegisterRoutes(mux, tokenStore, userRepo)
	handler.RegisterRealityDomainRoutes(mux, tokenStore, userRepo, realityPool)
	handler.NewUserExitHandler(
		userExitStore,
		handler.NewSQLUserExitQuotaChecker(db),
		handler.NewSQLKnownUsersLister(db),
		ssrfOpts,
	).
		WithNodeSyncer(nodeSyncer).
		WithConfigChanged(onConfigChanged).
		RegisterRoutes(mux, tokenStore, userRepo)
	handler.RegisterACMERoutes(mux, tokenStore, userRepo, acmeSvc)
	handler.RegisterPackageRoutes(mux, tokenStore, userRepo, billingSvc)
	handler.RegisterRedeemCodeRoutes(mux, tokenStore, userRepo, billingSvc)
	handler.RegisterRateLimitRoutes(mux, tokenStore, userRepo, rlSvc)
	handler.RegisterTrafficLedgerRoutes(mux, tokenStore, userRepo, ledgerSvc)
	handler.RegisterPhase3SettingsRoutes(mux, tokenStore, userRepo, repo, filepath.Join("data", "traffic.db"))
	handler.RegisterMigrateMMWRoutes(mux, tokenStore, userRepo, migrator, hub, inboundStore, uploadDir)

	// 14. Start background schedulers and durable outbox compensation worker.
	rt.RealityPool = realityPool
	rt.ACMESvc = acmeSvc
	rt.LedgerSvc = ledgerSvc
	rt.trySpawn(func() { rlSvc.RunScheduler(bgCtx) })
	rt.trySpawn(func() { billingSvc.RunScheduler(bgCtx) })
	rt.trySpawn(func() { acmeSvc.RunAutoRenewer(bgCtx, 6*time.Hour) })
	rt.flushOutbox(context.Background(), 0)
	rt.trySpawn(func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-bgCtx.Done():
				return
			case sid := <-rt.outboxWake:
				rt.dispatchOutboxAsync(bgCtx, sid)
			case <-ticker.C:
				rt.dispatchOutboxAsync(bgCtx, 0)
			}
		}
	})

	logger.Info("Subseek 总装服务已就绪", "allow_loopback_agent", ssrfOpts.AllowLoopback)

	return rt, nil
}
