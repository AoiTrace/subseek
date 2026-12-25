package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/branding"
	"github.com/AoiTrace/subseek/internal/federation"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/handler"
	"github.com/AoiTrace/subseek/internal/ledger"
	"github.com/AoiTrace/subseek/internal/logger"
	"github.com/AoiTrace/subseek/internal/mcp"
	"github.com/AoiTrace/subseek/internal/mesh"
	"github.com/AoiTrace/subseek/internal/nodesync"
	"github.com/AoiTrace/subseek/internal/notify"
	"github.com/AoiTrace/subseek/internal/probe"
	"github.com/AoiTrace/subseek/internal/speedbench"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/tgbot"
	"github.com/AoiTrace/subseek/internal/web"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

// Phase2Runtime holds all Phase 2 services for coordinated graceful shutdown.
type Phase2Runtime struct {
	ForwardSvc    *forward.Service
	ProbeSvc      *probe.Service
	TGBotSvc      *tgbot.Service
	SpeedbenchSvc *speedbench.Service
	FederationSvc *federation.Service
	MeshSvc       *mesh.Service
	MCPSvc        *mcp.Service
	BrandingSvc   *branding.Service

	cancel context.CancelFunc
}

// Stop cleanly shuts down all Phase 2 background workers without leaking goroutines.
func (p *Phase2Runtime) Stop() {
	if p == nil {
		return
	}
	if p.cancel != nil {
		p.cancel()
	}
	if p.BrandingSvc != nil {
		p.BrandingSvc.Close()
	}
	if p.MeshSvc != nil {
		p.MeshSvc.Close()
	}
	if p.FederationSvc != nil {
		p.FederationSvc.Close()
	}
	if p.SpeedbenchSvc != nil {
		p.SpeedbenchSvc.Shutdown()
	}
	if p.TGBotSvc != nil {
		p.TGBotSvc.Stop()
	}
	if p.ProbeSvc != nil {
		p.ProbeSvc.Stop()
	}
}

// wirePhase2Services ensures schemas, instantiates all 8 Phase 2 modules, mounts routes,
// wires narrow cross-module adapters, and preserves Zero-Idle-Overhead for disabled services.
func wirePhase2Services(
	parentCtx context.Context,
	mux *http.ServeMux,
	repo *storage.TrafficRepository,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	rt *SubseekRuntime,
	speedTesterWS *handler.SpeedTesterWSHandler,
	allowedOrigins []string,
) (*Phase2Runtime, error) {
	if repo == nil || repo.DB() == nil || rt == nil {
		return nil, errors.New("phase2 wiring requires initialized repo and SubseekRuntime")
	}
	db := repo.DB()
	enc := repoEncryptorAdapter{repo: repo}
	ssrfOpts := subseekSSRFOptions()
	masterURL := subseekMasterURL()
	bgCtx, bgCancel := context.WithCancel(parentCtx)

	requireAdmin := func(h http.Handler) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, h)
	}

	// 1. Ensure schemas for all 8 Phase 2 packages against the shared WAL+FK SQLite DB.
	schemaSteps := []struct {
		name string
		fn   func(context.Context, *sql.DB) error
	}{
		{"forward", forward.EnsureSchema},
		{"probe", probe.EnsureSchema},
		{"tgbot", tgbot.EnsureSchema},
		{"speedbench", speedbench.EnsureSchema},
		{"federation", federation.EnsureSchema},
		{"mesh", mesh.EnsureSchema},
		{"mcp", mcp.EnsureSchema},
		{"branding", branding.EnsureSchema},
		{"phase3_user_features", handler.EnsurePhase3UserFeatureSchema},
	}
	for _, step := range schemaSteps {
		if err := step.fn(parentCtx, db); err != nil {
			bgCancel()
			return nil, fmt.Errorf("ensure %s schema: %w", step.name, err)
		}
	}

	// 2. Forward Orchestration (M1): classic + canvas DAG, reverse tunnels, hop probes, iperf3, /my-forward.
	forwardSvc, err := forward.NewService(forward.Deps{
		DB:                  db,
		Encryptor:           enc,
		Dispatcher:          &agentHubForwardDispatcher{hub: rt.Hub},
		Ledger:              &forwardLedgerAdapter{ledgerSvc: rt.LedgerSvc},
		Billing:             forward.NewBillingServiceAdapter(rt.BillingSvc),
		AllowPrivateTargets: ssrfOpts.AllowLoopback,
	})
	if err != nil {
		bgCancel()
		return nil, fmt.Errorf("init forward service: %w", err)
	}
	if rt.BillingSvc != nil {
		rt.BillingSvc.SetPackageUpdateHook(func(ctx context.Context, pkg billing.Package) {
			if _, rerr := forwardSvc.ReconcilePackageAuthorization(ctx, pkg.ID, pkg.AllowSelfForward, pkg.AllowedForwardChains); rerr != nil {
				logger.Warn("Phase2 套餐变更后对账用户转发规则失败", "package_id", pkg.ID, "error", rerr)
			}
		})
	}
	forward.RegisterRoutes(mux, tokenStore, userRepo, forwardSvc)
	handler.SetDefaultInboundEntryResolver(forwardSvc)
	if rt.NodeSyncer != nil {
		rt.NodeSyncer.WithEntryResolver(forwardSvc.ResolveInboundEntry)
		_ = rt.NodeSyncer.ReconcileAll(parentCtx)
	}

	// Wire automatic disabling/unsyncing of user forward rules when a user package expires/exhausts/suspends/degrades.
	if rt.pkgHook != nil && rt.BillingStore != nil {
		rt.pkgHook.mu.Lock()
		rt.pkgHook.onChange = func(ctx context.Context, userPackageID int64) {
			up, err := rt.BillingStore.GetUserPackage(ctx, userPackageID)
			if err != nil {
				return
			}
			if up.Status == billing.StatusActive {
				return
			}
			if up.Status == billing.StatusDegraded {
				pkg, perr := rt.BillingStore.GetPackage(ctx, up.PackageID)
				if perr != nil {
					return
				}
				if !pkg.AllowSelfForward {
					srvs, count, derr := forwardSvc.Store().DisableRulesByUserPackage(ctx, userPackageID, "degraded_no_self_forward")
					if derr == nil && count > 0 {
						for _, sid := range srvs {
							_ = forwardSvc.SyncServer(ctx, sid)
						}
					}
					return
				}
				if len(pkg.AllowedForwardChains) > 0 {
					if _, rerr := forwardSvc.ReconcilePackageAuthorization(ctx, pkg.ID, pkg.AllowSelfForward, pkg.AllowedForwardChains); rerr != nil {
						logger.Warn("Phase2 降级套餐对账用户转发规则失败", "user_package_id", userPackageID, "package_id", pkg.ID, "error", rerr)
					}
				}
				return
			}
			srvs, count, derr := forwardSvc.Store().DisableRulesByUserPackage(ctx, userPackageID, up.Status)
			if derr == nil && count > 0 {
				for _, sid := range srvs {
					_ = forwardSvc.SyncServer(ctx, sid)
				}
			}
		}
		rt.pkgHook.onRemove = func(ctx context.Context, credentialEmail string, _ []int64) {
			up, err := rt.BillingStore.GetUserPackageByEmail(ctx, credentialEmail)
			if err != nil {
				return
			}
			srvs, count, derr := forwardSvc.Store().DisableRulesByUserPackage(ctx, up.ID, "removed")
			if derr == nil && count > 0 {
				for _, sid := range srvs {
					_ = forwardSvc.SyncServer(ctx, sid)
				}
			}
		}
		rt.pkgHook.mu.Unlock()
	}

	// 3. Telegram Bot & Announcement Center (M3) — constructed before probe so GFW events can announce.
	tgbotSvc, err := tgbot.NewService(parentCtx, tgbot.Deps{
		DB:            db,
		Encryptor:     enc,
		Users:         &tgbotUsersAdapter{repo: repo},
		Subscriptions: &tgbotSubsAdapter{repo: repo, masterURL: masterURL},
		Packages:      &tgbotPackagesAdapter{db: db, billingSvc: rt.BillingSvc},
		Redeem:        &tgbotRedeemAdapter{billingSvc: rt.BillingSvc},
		SMTP:          &tgbotSMTPAdapter{repo: repo},
		PublicBaseURL: masterURL,
	})
	if err != nil {
		bgCancel()
		return nil, fmt.Errorf("init tgbot service: %w", err)
	}
	tgbotSvc.RegisterRoutes(mux, tokenStore, userRepo)

	// 4. Built-in Probe Portal & Insights (M2).
	probeCheckOrigin := func(r *http.Request) bool {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin == "" {
			return true
		}
		if len(allowedOrigins) == 0 || (len(allowedOrigins) == 1 && allowedOrigins[0] == "*") {
			return true
		}
		return originAllowed(origin, allowedOrigins)
	}
	probeSvc := probe.NewService(probe.Deps{
		DB:            db,
		Telemetry:     &probeTelemetryAdapter{base: probe.NewSQLServerTelemetrySource(db), hub: rt.Hub},
		Dispatcher:    &probeDispatcherAdapter{hub: rt.Hub},
		Topology:      &probeTopologyAdapter{forwardSvc: forwardSvc, serverStore: rt.ServerStore},
		Announcer:     &probeAnnouncerAdapter{tgbotSvc: tgbotSvc},
		WSCheckOrigin: probeCheckOrigin,
	})
	probe.RegisterRoutes(mux, tokenStore, userRepo, probeSvc)

	// 5. Speedbench & Template Diff (M3).
	speedbenchSvc, err := speedbench.NewService(parentCtx, speedbench.Deps{
		DB:                  db,
		Nodes:               &speedbenchNodesAdapter{repo: repo},
		Testers:             &speedbenchTestersAdapter{repo: repo, ws: speedTesterWS},
		AllowPrivateTestURL: ssrfOpts.AllowLoopback,
	})
	if err != nil {
		bgCancel()
		probeSvc.Stop()
		return nil, fmt.Errorf("init speedbench service: %w", err)
	}
	speedbenchSvc.RegisterRoutes(mux, tokenStore, userRepo)

	// 6. ECDH Cross-Master Federation (M4).
	fedSvc, err := federation.NewService(federation.Deps{
		DB:            db,
		Encryptor:     enc,
		AllowLoopback: ssrfOpts.AllowLoopback,
		RequireHTTPS:  !ssrfOpts.AllowLoopback && envBool("SUBSEEK_FED_REQUIRE_HTTPS"),
		InboundBackend: &federationInboundBackend{
			inboundStore: rt.InboundStore,
			nodeSyncer:   rt.NodeSyncer,
			compiler:     rt.Compiler,
		},
	})
	if err != nil {
		bgCancel()
		speedbenchSvc.Shutdown()
		probeSvc.Stop()
		return nil, fmt.Errorf("init federation service: %w", err)
	}
	fedSvc.RegisterRoutes(mux, requireAdmin)

	// Compile federated user credentials alongside user_packages credentials in XrayConfigCompiler.
	if rt.Compiler != nil {
		rt.Compiler.mu.Lock()
		rt.Compiler.extraCreds = func(ctx context.Context, serverID int64, inboundTag string) ([]activeCredRow, error) {
			return listFederationCredsForInbound(ctx, db, enc, serverID, inboundTag)
		}
		rt.Compiler.mu.Unlock()
	}

	// 7. Headscale + DERP Mesh Orchestrator (M4).
	meshDir := filepath.Join("data", "mesh")
	meshSvc, err := mesh.NewService(mesh.Deps{
		DB:        db,
		Encryptor: enc,
		DataDir:   meshDir,
	})
	if err != nil {
		bgCancel()
		fedSvc.Close()
		speedbenchSvc.Shutdown()
		probeSvc.Stop()
		return nil, fmt.Errorf("init mesh service: %w", err)
	}
	meshSvc.RegisterRoutes(mux, requireAdmin)

	// 8. Scoped Token MCP Streamable HTTP Server (M4).
	mcpSvc, err := mcp.NewService(mcp.Deps{
		DB: db,
		Provider: &mcpDataProvider{
			serverStore:  rt.ServerStore,
			hub:          rt.Hub,
			inboundStore: rt.InboundStore,
			nodeSyncer:   rt.NodeSyncer,
			compiler:     rt.Compiler,
			billingSvc:   rt.BillingSvc,
			ledgerSvc:    rt.LedgerSvc,
			forwardSvc:   forwardSvc,
			probeSvc:     probeSvc,
		},
	})
	if err != nil {
		bgCancel()
		meshSvc.Close()
		fedSvc.Close()
		speedbenchSvc.Shutdown()
		probeSvc.Stop()
		return nil, fmt.Errorf("init mcp service: %w", err)
	}
	mcpSvc.RegisterRoutes(mux, requireAdmin)
	handler.RegisterPhase3UserFeatureRoutes(mux, tokenStore, userRepo, repo, rt.BillingSvc, mcpSvc, rt.Hub)

	// 9. Branding & Theme Center (M4) — wire first-paint index.html transform & live reload callback.
	brandingSvc, err := branding.NewService(branding.Deps{
		DB:            db,
		AllowLoopback: ssrfOpts.AllowLoopback,
	})
	if err != nil {
		bgCancel()
		mcpSvc.ClearSessions()
		meshSvc.Close()
		fedSvc.Close()
		speedbenchSvc.Shutdown()
		probeSvc.Stop()
		return nil, fmt.Errorf("init branding service: %w", err)
	}
	brandingSvc.RegisterRoutes(mux, requireAdmin)

	var brandMu sync.RWMutex
	var cachedBrand branding.BrandConfig
	if cfg, err := brandingSvc.GetConfig(parentCtx); err == nil {
		cachedBrand = cfg
	} else {
		cachedBrand = branding.BrandConfig{SiteTitle: "Subseek", DefaultTheme: branding.ThemeGlass}
	}
	applyBrand := func(cfg branding.BrandConfig) {
		brandMu.Lock()
		cachedBrand = cfg
		brandMu.Unlock()
		web.SetIndexTransform(func(htmlBytes []byte) []byte {
			brandMu.RLock()
			cur := cachedBrand
			brandMu.RUnlock()
			return branding.ApplyBrandingToHTML(htmlBytes, cur)
		})
	}
	applyBrand(cachedBrand)
	brandingSvc.SetOnChanged(applyBrand)

	// 10. Wire live AgentHub event callbacks into forward, federation, and probe services.
	rt.Hub.OnForwardStatus(func(serverID int64, fs agenthub.ForwardStatusPayload) {
		var rules []forward.ForwardRuleStatus
		if len(fs.Rules) > 0 {
			rules = make([]forward.ForwardRuleStatus, 0, len(fs.Rules))
			for _, r := range fs.Rules {
				rules = append(rules, forward.ForwardRuleStatus{
					ID:          r.ID,
					Active:      r.Active,
					State:       r.State,
					ActiveConns: r.ActiveConns,
					BytesUp:     r.BytesUp,
					BytesDown:   r.BytesDown,
					RealIPMode:  r.RealIPMode,
					Note:        r.Note,
					Error:       r.Error,
				})
			}
		}
		forwardSvc.HandleForwardStatus(serverID, forward.AgentForwardStatusPayload{
			OK:           fs.OK,
			Version:      fs.Version,
			ActiveEngine: fs.ActiveEngine,
			RuleBytes:    fs.RuleBytes,
			Rules:        rules,
			Error:        fs.Error,
		})
	})
	rt.Hub.OnTunnelSyncResult(func(serverID int64, raw json.RawMessage) {
		if bgCtx.Err() != nil {
			return
		}
		var res forward.AgentTunnelSyncResult
		if json.Unmarshal(raw, &res) == nil {
			cbCtx, cancel := context.WithTimeout(bgCtx, 5*time.Second)
			defer cancel()
			forwardSvc.HandleTunnelSyncResult(cbCtx, serverID, res)
		}
	})
	rt.Hub.OnHeartbeat(func(serverID int64, hb agenthub.HeartbeatPayload) {
		if bgCtx.Err() != nil {
			return
		}
		cbCtx, cancel := context.WithTimeout(bgCtx, 5*time.Second)
		defer cancel()
		var memPct, diskPct float64
		if hb.MemTotal > 0 {
			memPct = float64(hb.MemUsed) * 100 / float64(hb.MemTotal)
		}
		if hb.DiskTotal > 0 {
			diskPct = float64(hb.DiskUsed) * 100 / float64(hb.DiskTotal)
		}
		var usedBytes, limitBytes int64
		if srv, err := rt.ServerStore.GetServerByID(cbCtx, serverID); err == nil {
			usedBytes = srv.TrafficUsedUp + srv.TrafficUsedDown
			limitBytes = srv.TrafficLimitBytes
		}
		_ = probeSvc.RecordTelemetrySample(cbCtx, probe.ServerSampleRecord{
			ServerID:   serverID,
			SampledAt:  time.Now().UTC(),
			CPUPct:     hb.CPUPct,
			MemPct:     memPct,
			DiskPct:    diskPct,
			Load1:      hb.Load1,
			UsedBytes:  usedBytes,
			LimitBytes: limitBytes,
		})
	})
	rt.Hub.OnStatsReportE(func(ctx context.Context, serverID int64, report agenthub.StatsReportPayload) error {
		if bgCtx.Err() != nil {
			return bgCtx.Err()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Preserve outer RunInStatsTx context when present so post-commit hooks registered
		// via storage.OnTxCommit are not canceled when this callback returns before tx.Commit().
		cbCtx := ctx
		if storage.TxCommitHooksFromContext(ctx) == nil {
			var cancel context.CancelFunc
			cbCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
		}

		// ForwardDeltas -> rule/hop counters, 8D ledger, and forward_multiplier user package billing.
		if len(report.ForwardDeltas) > 0 {
			deltas := make([]forward.ForwardDelta, 0, len(report.ForwardDeltas))
			for _, fd := range report.ForwardDeltas {
				deltas = append(deltas, forward.ForwardDelta{
					RuleID:        fd.RuleID,
					ChainID:       fd.ChainID,
					HopIndex:      fd.HopIndex,
					UserPackageID: fd.UserPackageID,
					UpBytes:       fd.UpBytes,
					DownBytes:     fd.DownBytes,
					ActiveConns:   fd.ActiveConns,
					ClientIPs:     append([]string(nil), fd.ClientIPs...),
				})
			}
			if _, ferr := forwardSvc.IngestForwardDeltas(cbCtx, serverID, deltas); ferr != nil {
				logger.Warn("Phase2 forward_deltas 摄入失败", "server_id", serverID, "error", ferr)
				return ferr
			}
		}

		// Federation inbound traffic accounting (match inbound tag prefix on serverID).
		if len(report.InboundDeltas) > 0 {
			recordFederationInboundDeltas(cbCtx, fedSvc, serverID, report.InboundDeltas)
		}
		return nil
	})

	// 11. Zero-Idle-Overhead startup: only launch loops for explicitly enabled services.
	if err := probeSvc.Start(bgCtx); err != nil {
		logger.Warn("Phase2 probe 服务启动检查失败", "error", err)
	}
	if err := tgbotSvc.Start(bgCtx); err != nil {
		logger.Warn("Phase2 tgbot 服务启动检查失败", "error", err)
	}
	if err := fedSvc.StartSyncIfNeeded(bgCtx); err != nil {
		logger.Warn("Phase2 federation sync 检查失败", "error", err)
	}
	if err := brandingSvc.StartAutoSyncIfNeeded(bgCtx); err != nil {
		logger.Warn("Phase2 branding auto-sync 检查失败", "error", err)
	}
	if cfg, err := meshSvc.GetConfig(parentCtx); err == nil && cfg.Enabled && cfg.ManagedProcess {
		if _, merr := meshSvc.Start(bgCtx); merr != nil {
			logger.Warn("Phase2 mesh 托管进程启动失败", "error", merr)
		}
	}

	logger.Info("Subseek Phase 2 模块已装配完毕",
		"probe_scheduler", probeSvc.SchedulerRunning(),
		"tgbot_workers", tgbotSvc.ActiveWorkerCount(),
		"allow_loopback", ssrfOpts.AllowLoopback,
	)

	return &Phase2Runtime{
		ForwardSvc:    forwardSvc,
		ProbeSvc:      probeSvc,
		TGBotSvc:      tgbotSvc,
		SpeedbenchSvc: speedbenchSvc,
		FederationSvc: fedSvc,
		MeshSvc:       meshSvc,
		MCPSvc:        mcpSvc,
		BrandingSvc:   brandingSvc,
		cancel:        bgCancel,
	}, nil
}

// --- M1 Forward Adapters ---

type agentHubForwardDispatcher struct {
	hub *agenthub.Hub
}

func (d *agentHubForwardDispatcher) DispatchCommand(ctx context.Context, serverID int64, msgType string, payload any) (string, error) {
	return d.hub.DispatchCommand(ctx, serverID, msgType, payload)
}

func (d *agentHubForwardDispatcher) RequestCommand(ctx context.Context, serverID int64, msgType string, payload any, timeout time.Duration) (json.RawMessage, error) {
	if msgType == forward.MsgForwardSync && !d.hub.IsServerConnected(serverID) {
		if _, err := d.hub.DispatchCommand(ctx, serverID, msgType, payload); err != nil {
			return nil, err
		}
		return nil, nil
	}
	env, err := d.hub.RequestCommand(ctx, serverID, msgType, payload, timeout)
	if err != nil {
		return nil, err
	}
	return env.Payload, nil
}

type forwardLedgerAdapter struct {
	ledgerSvc *ledger.Service
}

func (a *forwardLedgerAdapter) RecordForwardTraffic(ctx context.Context, entry forward.ForwardLedgerEntry) error {
	if a.ledgerSvc == nil {
		return nil
	}
	ts := entry.RecordedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return a.ledgerSvc.IngestStatsReport(ctx, ledger.StatsReport{
		ServerID:    entry.HopServerID,
		WindowStart: ts,
		WindowEnd:   ts,
		UserDeltas: []ledger.UserDelta{
			{
				Username:       entry.OwnerUsername,
				UserPackageID:  entry.UserPackageID,
				ForwardChainID: entry.ForwardChainID,
				UpBytes:        entry.UpBytes,
				DownBytes:      entry.DownBytes,
				BilledBytes:    entry.BilledBytes,
				BilledKnown:    entry.BilledKnown,
				OnlineIPs:      append([]string(nil), entry.ClientIPs...),
				Hops: []ledger.HopEntry{
					{HopIndex: entry.HopIndex, HopServerID: entry.HopServerID},
				},
			},
		},
	})
}

// --- M2 Probe Adapters ---

type probeTelemetryAdapter struct {
	base *probe.SQLServerTelemetrySource
	hub  *agenthub.Hub
}

func (a *probeTelemetryAdapter) ListServers(ctx context.Context) ([]probe.ServerTelemetry, error) {
	list, err := a.base.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	if a.hub == nil {
		return list, nil
	}
	for i := range list {
		if snap, ok := a.hub.GetLiveSnapshot(list[i].ServerID); ok {
			list[i].Online = snap.Connected || snap.Status == agenthub.StatusOnline
			if snap.Status != "" {
				list[i].Status = snap.Status
			}
			if !snap.LastSeenAt.IsZero() {
				list[i].LastSeenAt = snap.LastSeenAt
			}
			list[i].UptimeSec = snap.Metrics.UptimeSec
			list[i].CPUPct = snap.Metrics.CPUPct
			list[i].MemUsed = snap.Metrics.MemUsed
			list[i].MemTotal = snap.Metrics.MemTotal
			list[i].DiskUsed = snap.Metrics.DiskUsed
			list[i].DiskTotal = snap.Metrics.DiskTotal
			list[i].Load1 = snap.Metrics.Load1
			list[i].NICTotalBytes = int64(snap.Metrics.NICRxBytes + snap.Metrics.NICTxBytes)
		}
	}
	return list, nil
}

type probeDispatcherAdapter struct {
	hub *agenthub.Hub
}

func (a *probeDispatcherAdapter) DispatchNetcheck(ctx context.Context, serverID int64, req probe.NetcheckRequest) (*probe.NetcheckResult, error) {
	timeout := 30 * time.Second
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs)*time.Millisecond + 10*time.Second
	}
	env, err := a.hub.RequestCommand(ctx, serverID, agenthub.MsgProbeNetcheck, req, timeout)
	if err != nil {
		return nil, err
	}
	var res probe.NetcheckResult
	if err := json.Unmarshal(env.Payload, &res); err != nil {
		return nil, fmt.Errorf("decode probe.netcheck_result: %w", err)
	}
	return &res, nil
}

type probeTopologyAdapter struct {
	forwardSvc  *forward.Service
	serverStore *agenthub.SQLServerStore
}

func (a *probeTopologyAdapter) GetTopology(ctx context.Context) (probe.TopologyGraph, error) {
	chains, err := a.forwardSvc.ListChains(ctx)
	if err != nil || len(chains) == 0 {
		return probe.TopologyGraph{}, err
	}
	servers, _ := a.serverStore.ListServers(ctx)
	srvMap := make(map[int64]agenthub.ServerRecord, len(servers))
	for _, s := range servers {
		srvMap[s.ID] = s
	}
	nodeSeen := make(map[string]probe.TopologyNode)
	edges := make([]probe.TopologyEdge, 0)
	for _, ch := range chains {
		tests, _ := a.forwardSvc.ListLinkTests(ctx, ch.ID, 50)
		latestByHop := make(map[string]forward.LinkTestRecord)
		for _, lt := range tests {
			if _, exists := latestByHop[lt.HopID]; !exists && lt.TestType == "probe" {
				latestByHop[lt.HopID] = lt
			}
		}
		for _, hop := range ch.CompiledHops {
			if hop.SourceServerID > 0 {
				nid := fmt.Sprintf("srv-%d", hop.SourceServerID)
				if _, ok := nodeSeen[nid]; !ok {
					srv := srvMap[hop.SourceServerID]
					nodeSeen[nid] = probe.TopologyNode{
						ID:       nid,
						ServerID: hop.SourceServerID,
						Label:    nonEmptyStr(srv.Name, nid),
						Region:   srv.Region,
						Online:   srv.Status == agenthub.StatusOnline,
					}
				}
			}
			if hop.TargetServerID > 0 {
				nid := fmt.Sprintf("srv-%d", hop.TargetServerID)
				if _, ok := nodeSeen[nid]; !ok {
					srv := srvMap[hop.TargetServerID]
					nodeSeen[nid] = probe.TopologyNode{
						ID:       nid,
						ServerID: hop.TargetServerID,
						Label:    nonEmptyStr(srv.Name, nid),
						Region:   srv.Region,
						Online:   srv.Status == agenthub.StatusOnline,
					}
				}
			}
			if hop.SourceServerID > 0 && hop.TargetServerID > 0 {
				lt := latestByHop[hop.HopID]
				edges = append(edges, probe.TopologyEdge{
					ID:       hop.HopID,
					ChainID:  ch.ID,
					SourceID: fmt.Sprintf("srv-%d", hop.SourceServerID),
					TargetID: fmt.Sprintf("srv-%d", hop.TargetServerID),
					RTTMs:    lt.AvgMs,
					LossPct:  lt.LossPct,
				})
			}
		}
	}
	nodes := make([]probe.TopologyNode, 0, len(nodeSeen))
	for _, n := range nodeSeen {
		nodes = append(nodes, n)
	}
	return probe.TopologyGraph{Nodes: nodes, Edges: edges}, nil
}

type probeAnnouncerAdapter struct {
	tgbotSvc *tgbot.Service
}

func (a *probeAnnouncerAdapter) PublishGFWEvent(ctx context.Context, evt probe.GFWAnnouncementEvent) error {
	if a.tgbotSvc == nil {
		return nil
	}
	status := "blocked"
	if evt.Action == "recovered" || evt.NewState == probe.GFWStateNormal {
		status = "recovered"
	}
	var servers []string
	if evt.ServerName != "" {
		servers = []string{evt.ServerName}
	}
	var sources []string
	if evt.SourcesSummary != "" {
		sources = []string{evt.SourcesSummary}
	}
	_, err := a.tgbotSvc.PublishGFWAnnouncement(ctx, tgbot.GFWEvent{
		NodeKey:         evt.NodeKey,
		NodeName:        evt.ServerName,
		Status:          status,
		AffectedServers: servers,
		Sources:         sources,
		Detail:          evt.Detail,
		OccurredAt:      evt.OccurredAt,
	})
	return err
}

// --- M3 Telegram Bot & Announcement Adapters ---

type tgbotUsersAdapter struct {
	repo *storage.TrafficRepository
}

func (a *tgbotUsersAdapter) GetUserProfile(ctx context.Context, username string) (tgbot.UserProfile, error) {
	u, err := a.repo.GetUser(ctx, username)
	if err != nil {
		return tgbot.UserProfile{}, err
	}
	return tgbot.UserProfile{
		Username: u.Username,
		Email:    u.Email,
		Nickname: u.Nickname,
		Role:     u.Role,
		IsActive: u.IsActive,
	}, nil
}

type tgbotSubsAdapter struct {
	repo      *storage.TrafficRepository
	masterURL string
}

func (a *tgbotSubsAdapter) ListUserSubscriptionLinks(ctx context.Context, username string) ([]tgbot.UserSubscriptionLink, error) {
	subs, err := a.repo.GetUserSubscriptions(ctx, username)
	if err != nil {
		return nil, err
	}
	userCode, _ := a.repo.GetUserShortCode(ctx, username)
	out := make([]tgbot.UserSubscriptionLink, 0, len(subs))
	for _, s := range subs {
		fc := nonEmptyStr(s.CustomShortCode, s.FileShortCode)
		shortCode := fc + userCode
		subURL := ""
		if a.masterURL != "" && shortCode != "" {
			subURL = strings.TrimRight(a.masterURL, "/") + "/" + shortCode
		}
		out = append(out, tgbot.UserSubscriptionLink{
			Name:        s.Name,
			Type:        s.Type,
			Client:      "clash",
			URL:         subURL,
			ShortCode:   shortCode,
			Description: s.Description,
		})
	}
	return out, nil
}

type tgbotPackagesAdapter struct {
	db         *sql.DB
	billingSvc *billing.Service
}

func (a *tgbotPackagesAdapter) ListUserPackages(ctx context.Context, username string) ([]tgbot.UserPackageView, error) {
	ups, err := a.billingSvc.ListUserPackages(ctx, username)
	if err != nil {
		return nil, err
	}
	return a.toViews(ctx, ups), nil
}

func (a *tgbotPackagesAdapter) ListActiveExpiringPackages(ctx context.Context, maxDaysAhead int, now time.Time) ([]tgbot.UserPackageView, error) {
	ups, err := a.billingSvc.ListUserPackages(ctx, "")
	if err != nil {
		return nil, err
	}
	cutoff := now.Add(time.Duration(maxDaysAhead+1) * 24 * time.Hour)
	filtered := make([]billing.UserPackage, 0)
	for _, up := range ups {
		if (up.Status == billing.StatusActive || up.Status == billing.StatusDegraded) &&
			up.ExpiresAt != nil && up.ExpiresAt.After(now) && !up.ExpiresAt.After(cutoff) {
			filtered = append(filtered, up)
		}
	}
	return a.toViews(ctx, filtered), nil
}

func (a *tgbotPackagesAdapter) ExtendUserPackage(ctx context.Context, username string, userPackageID int64, durationDays int, trafficBytes int64) (*tgbot.UserPackageView, error) {
	up, err := a.billingSvc.GetUserPackage(ctx, userPackageID)
	if err != nil {
		return nil, err
	}
	if username != "" && up.Username != username {
		return nil, tgbot.ErrNotFound
	}
	updated, err := a.billingSvc.RenewUserPackage(ctx, userPackageID, billing.RenewUserPackageRequest{
		AddDays:    durationDays,
		AddTraffic: trafficBytes,
	})
	if err != nil {
		return nil, err
	}
	views := a.toViews(ctx, []billing.UserPackage{updated})
	return &views[0], nil
}

func (a *tgbotPackagesAdapter) toViews(ctx context.Context, ups []billing.UserPackage) []tgbot.UserPackageView {
	pkgMap := make(map[int64]billing.Package)
	if pkgs, err := a.billingSvc.ListPackages(ctx, true); err == nil {
		for _, p := range pkgs {
			pkgMap[p.ID] = p
		}
	}
	out := make([]tgbot.UserPackageView, 0, len(ups))
	for _, up := range ups {
		pkg := pkgMap[up.PackageID]
		speed := pkg.SpeedLimitMbps
		if up.SpeedOverrideMbps >= 0 {
			speed = up.SpeedOverrideMbps
		}
		limit := up.EffectiveLimit
		if limit <= 0 {
			limit = billing.EffectiveTrafficLimit(up.TrafficLimitBytes, pkg.TrafficLimitBytes)
		}
		out = append(out, tgbot.UserPackageView{
			ID:                up.ID,
			Username:          up.Username,
			PackageID:         up.PackageID,
			PackageName:       nonEmptyStr(up.PackageName, pkg.Name),
			Label:             up.Label,
			Status:            up.Status,
			TrafficLimitBytes: limit,
			TrafficUsedUp:     up.TrafficUsedUp,
			TrafficUsedDown:   up.TrafficUsedDown,
			TrafficBilled:     up.TrafficBilled,
			Multiplier:        1.0,
			SpeedLimitMbps:    speed,
			SubShortCode:      up.SubShortCode,
			StartedAt:         up.StartedAt,
			ExpiresAt:         up.ExpiresAt,
		})
	}
	return out
}

type tgbotRedeemAdapter struct {
	billingSvc *billing.Service
}

func (a *tgbotRedeemAdapter) Redeem(ctx context.Context, code, username string, targetUserPackageID int64) (tgbot.RedeemOutcome, error) {
	res, err := a.billingSvc.RedeemCode(ctx, billing.RedeemRequest{
		Code:          code,
		Username:      username,
		UserPackageID: targetUserPackageID,
	})
	if err != nil {
		return tgbot.RedeemOutcome{}, err
	}
	out := tgbot.RedeemOutcome{
		Purpose: res.Purpose,
		Message: "兑换成功",
	}
	if res.UserPackage != nil {
		out.UserPackageID = res.UserPackage.ID
		out.PackageName = res.UserPackage.PackageName
	}
	return out, nil
}

type tgbotSMTPAdapter struct {
	repo *storage.TrafficRepository
}

func (a *tgbotSMTPAdapter) SendEmail(ctx context.Context, to, subject, bodyText, _ string) error {
	to = strings.TrimSpace(to)
	if to == "" {
		return errors.New("empty recipient email")
	}
	channels, err := a.repo.ListNotifyChannels(ctx)
	if err != nil {
		return err
	}
	for _, ch := range channels {
		if !ch.Enabled || notify.ChannelType(ch.Type) != notify.ChannelSMTP {
			continue
		}
		params := make(map[string]string, len(ch.Params))
		for k, v := range ch.Params {
			params[k] = v
		}
		params["to"] = to
		sender, err := notify.NewChannel(notify.ChannelConfig{
			ID:      ch.ID,
			Type:    notify.ChannelSMTP,
			Name:    ch.Name,
			Enabled: true,
			Params:  params,
		})
		if err != nil {
			continue
		}
		return sender.Send(ctx, notify.Msg{
			Title: subject,
			Body:  bodyText,
			Event: notify.EventExpiry,
		})
	}
	return errors.New("no enabled SMTP notify channel configured")
}

// --- M3 Speedbench Adapters ---

type speedbenchNodesAdapter struct {
	repo *storage.TrafficRepository
}

func (a *speedbenchNodesAdapter) GetNode(ctx context.Context, nodeID int64) (speedbench.NodeInfo, error) {
	n, err := a.repo.GetNodeByID(ctx, nodeID)
	if err != nil {
		return speedbench.NodeInfo{}, err
	}
	return speedbench.NodeInfo{
		ID:          n.ID,
		Name:        n.NodeName,
		Protocol:    n.Protocol,
		ClashConfig: n.ClashConfig,
		RawURL:      n.RawURL,
		Enabled:     n.Enabled,
	}, nil
}

func (a *speedbenchNodesAdapter) ListNodes(ctx context.Context) ([]speedbench.NodeInfo, error) {
	rows, err := a.repo.DB().QueryContext(ctx, `
		SELECT id, COALESCE(node_name, ''), COALESCE(protocol, ''), COALESCE(clash_config, ''), COALESCE(raw_url, ''), COALESCE(enabled, 1)
		FROM nodes ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]speedbench.NodeInfo, 0)
	for rows.Next() {
		var (
			n  speedbench.NodeInfo
			en int
		)
		if err := rows.Scan(&n.ID, &n.Name, &n.Protocol, &n.ClashConfig, &n.RawURL, &en); err != nil {
			return nil, err
		}
		n.Enabled = en != 0
		out = append(out, n)
	}
	return out, rows.Err()
}

type speedbenchTestersAdapter struct {
	repo *storage.TrafficRepository
	ws   *handler.SpeedTesterWSHandler
}

func (a *speedbenchTestersAdapter) ListTesters(ctx context.Context) ([]speedbench.HomeTesterInfo, error) {
	list, err := a.repo.ListSpeedTesters(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]speedbench.HomeTesterInfo, 0, len(list))
	for _, t := range list {
		out = append(out, speedbench.HomeTesterInfo{
			ID:       t.ID,
			Name:     t.Name,
			Online:   a.ws != nil && a.ws.Online(t.ID),
			LastSeen: t.LastSeen,
		})
	}
	return out, nil
}

func (a *speedbenchTestersAdapter) IsOnline(testerID int64) bool {
	return a.ws != nil && a.ws.Online(testerID)
}

func (a *speedbenchTestersAdapter) Dispatch(ctx context.Context, testerID int64, req speedbench.ProbeRequest) (speedbench.ProbeResult, error) {
	if a.ws == nil {
		return speedbench.ProbeResult{}, speedbench.ErrTesterOffline
	}
	bytes := int64(req.PacketSizeMB) * 1024 * 1024
	if bytes <= 0 {
		bytes = speedbench.DefaultPacketSizeMB * 1024 * 1024
	}
	res, err := a.ws.Dispatch(ctx, testerID, req.Node.ClashConfig, bytes, req.TestURL, req.Threads, req.LatencyOnly)
	if err != nil {
		return speedbench.ProbeResult{LatencyMs: res.LatencyMs, EgressIP: res.EgressIP}, err
	}
	return speedbench.ProbeResult{
		DownMbps:   res.DownMbps,
		LatencyMs:  res.LatencyMs,
		Bytes:      res.Bytes,
		DurationMs: res.Duration.Milliseconds(),
		EgressIP:   res.EgressIP,
	}, nil
}

// --- M4 Federation Backend & Accounting Helpers ---

type federationInboundBackend struct {
	inboundStore *xraywizard.SQLInboundStore
	nodeSyncer   *nodesync.Syncer
	compiler     *XrayConfigCompiler
}

func (b *federationInboundBackend) findByTag(ctx context.Context, serverID int64, tag string) (*xraywizard.InboundRecord, error) {
	list, err := b.inboundStore.ListInbounds(ctx, serverID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Tag == tag {
			return &list[i], nil
		}
	}
	return nil, nil
}

func (b *federationInboundBackend) UpsertInbound(ctx context.Context, share federation.Share, inb federation.Inbound) error {
	if b.inboundStore == nil || share.ServerID <= 0 {
		return nil
	}
	existing, err := b.findByTag(ctx, share.ServerID, inb.Tag)
	if err != nil {
		return err
	}
	remark := strings.TrimSpace("[fed:" + share.FixedInboundPrefix + "] " + inb.Remark)
	mult := share.ServerMultiplier
	if mult <= 0 {
		mult = 1.0
	}
	var syncedID int64
	if existing == nil {
		rec := &xraywizard.InboundRecord{
			ServerID:          share.ServerID,
			Tag:               inb.Tag,
			Remark:            remark,
			Protocol:          inb.Protocol,
			Transport:         nonEmptyStr(inb.Transport, "raw"),
			Security:          nonEmptyStr(inb.Security, "none"),
			Listen:            nonEmptyStr(inb.Listen, "0.0.0.0"),
			Port:              inb.Port,
			SettingsJSON:      nonEmptyStr(inb.SettingsJSON, "{}"),
			StreamJSON:        nonEmptyStr(inb.StreamJSON, "{}"),
			SniffingJSON:      "{}",
			TrafficMultiplier: mult,
			Enabled:           inb.Enabled,
		}
		if err := b.inboundStore.CreateInbound(ctx, rec); err != nil {
			return err
		}
		syncedID = rec.ID
	} else {
		existing.Remark = remark
		existing.Protocol = inb.Protocol
		existing.Transport = nonEmptyStr(inb.Transport, "raw")
		existing.Security = nonEmptyStr(inb.Security, "none")
		existing.Listen = nonEmptyStr(inb.Listen, "0.0.0.0")
		existing.Port = inb.Port
		existing.SettingsJSON = nonEmptyStr(inb.SettingsJSON, "{}")
		existing.StreamJSON = nonEmptyStr(inb.StreamJSON, "{}")
		existing.TrafficMultiplier = mult
		existing.Enabled = inb.Enabled
		if err := b.inboundStore.UpdateInbound(ctx, existing); err != nil {
			return err
		}
		syncedID = existing.ID
	}
	if b.nodeSyncer != nil && syncedID > 0 {
		_ = b.nodeSyncer.SyncInbound(ctx, syncedID)
	}
	if b.compiler != nil {
		_ = b.compiler.SyncServerFullConfig(ctx, share.ServerID)
	}
	return nil
}

func (b *federationInboundBackend) DeleteInbound(ctx context.Context, share federation.Share, tag string) error {
	if b.inboundStore == nil || share.ServerID <= 0 {
		return nil
	}
	existing, err := b.findByTag(ctx, share.ServerID, tag)
	if err != nil || existing == nil {
		return err
	}
	if err := b.inboundStore.DeleteInbound(ctx, existing.ID); err != nil {
		return err
	}
	if b.nodeSyncer != nil {
		_ = b.nodeSyncer.RemoveInboundNodes(ctx, existing.ID)
	}
	if b.compiler != nil {
		_ = b.compiler.SyncServerFullConfig(ctx, share.ServerID)
	}
	return nil
}

func (b *federationInboundBackend) SyncUser(ctx context.Context, share federation.Share, _ federation.UserCredential) error {
	if b.compiler != nil && share.ServerID > 0 {
		_ = b.compiler.SyncServerFullConfig(ctx, share.ServerID)
	}
	return nil
}

func (b *federationInboundBackend) DeleteUser(ctx context.Context, share federation.Share, _, _ string) error {
	if b.compiler != nil && share.ServerID > 0 {
		_ = b.compiler.SyncServerFullConfig(ctx, share.ServerID)
	}
	return nil
}

func listFederationCredsForInbound(ctx context.Context, db *sql.DB, enc agenthub.Encryptor, serverID int64, inboundTag string) ([]activeCredRow, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT fu.email, fu.email, fu.uuid, fu.secret_enc
		FROM federation_users fu
		JOIN federation_shares fs ON fs.id = fu.share_id
		WHERE fs.server_id = ? AND fs.enabled = 1 AND fs.revoked_at IS NULL
		  AND fu.inbound_tag = ? AND fu.enabled = 1`,
		serverID, inboundTag)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activeCredRow
	for rows.Next() {
		var (
			r         activeCredRow
			secretEnc string
		)
		if err := rows.Scan(&r.Username, &r.CredentialEmail, &r.CredentialUUID, &secretEnc); err != nil {
			return nil, err
		}
		if strings.TrimSpace(secretEnc) != "" {
			plain, err := enc.Decrypt(secretEnc)
			if err != nil {
				return nil, fmt.Errorf("decrypt federated user %q secret: %w", r.CredentialEmail, err)
			}
			r.CredentialSecret = plain
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func recordFederationInboundDeltas(ctx context.Context, fedSvc *federation.Service, serverID int64, deltas []agenthub.InboundTrafficDelta) {
	shares, err := fedSvc.ListShares(ctx)
	if err != nil || len(shares) == 0 {
		return
	}
	for _, inb := range deltas {
		if inb.UpBytes <= 0 && inb.DownBytes <= 0 {
			continue
		}
		tag := strings.TrimSpace(inb.Tag)
		for _, sh := range shares {
			if sh.ServerID == serverID && sh.Enabled && sh.RevokedAt == nil &&
				sh.FixedInboundPrefix != "" && strings.HasPrefix(tag, sh.FixedInboundPrefix) {
				_ = fedSvc.RecordShareTraffic(ctx, sh.ID, inb.UpBytes, inb.DownBytes)
				break
			}
		}
	}
}

// --- M4 MCP DataProvider Adapter ---

type mcpDataProvider struct {
	serverStore  *agenthub.SQLServerStore
	hub          *agenthub.Hub
	inboundStore *xraywizard.SQLInboundStore
	nodeSyncer   *nodesync.Syncer
	compiler     *XrayConfigCompiler
	billingSvc   *billing.Service
	ledgerSvc    *ledger.Service
	forwardSvc   *forward.Service
	probeSvc     *probe.Service
}

func (p *mcpDataProvider) ListServers(ctx context.Context) (any, error) {
	servers, err := p.serverStore.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"servers": servers}, nil
}

func (p *mcpDataProvider) GetServerMetrics(ctx context.Context, serverID int64) (any, error) {
	if snap, ok := p.hub.GetLiveSnapshot(serverID); ok {
		return snap, nil
	}
	srv, err := p.serverStore.GetServerByID(ctx, serverID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"server_id": srv.ID, "status": srv.Status, "metrics_json": srv.MetricsJSON}, nil
}

func (p *mcpDataProvider) ListInbounds(ctx context.Context, serverID int64) (any, error) {
	list, err := p.inboundStore.ListInbounds(ctx, serverID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"inbounds": list}, nil
}

func (p *mcpDataProvider) CreateInbound(ctx context.Context, args json.RawMessage) (any, error) {
	var req xraywizard.InboundRecord
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, err
	}
	req.Tag = strings.TrimSpace(req.Tag)
	req.Protocol = strings.ToLower(strings.TrimSpace(req.Protocol))
	if req.ServerID <= 0 || req.Tag == "" || req.Protocol == "" || req.Port <= 0 || req.Port > 65535 {
		return nil, errors.New("server_id, tag, protocol, and valid port (1-65535) are required")
	}
	req.Transport = nonEmptyStr(req.Transport, "raw")
	req.Security = nonEmptyStr(req.Security, "none")
	req.Listen = nonEmptyStr(req.Listen, "0.0.0.0")
	req.SettingsJSON = nonEmptyStr(req.SettingsJSON, "{}")
	req.StreamJSON = nonEmptyStr(req.StreamJSON, "{}")
	req.SniffingJSON = nonEmptyStr(req.SniffingJSON, "{}")
	if req.TrafficMultiplier <= 0 {
		req.TrafficMultiplier = 1.0
	}
	req.Enabled = true
	if err := p.inboundStore.CreateInbound(ctx, &req); err != nil {
		return nil, err
	}
	if p.nodeSyncer != nil {
		_ = p.nodeSyncer.SyncInbound(ctx, req.ID)
	}
	if p.compiler != nil {
		_ = p.compiler.SyncServerFullConfig(ctx, req.ServerID)
	}
	return req, nil
}

func (p *mcpDataProvider) ListPackages(ctx context.Context) (any, error) {
	list, err := p.billingSvc.ListPackages(ctx, false)
	if err != nil {
		return nil, err
	}
	return map[string]any{"packages": list}, nil
}

func (p *mcpDataProvider) ListUserPackages(ctx context.Context, username string) (any, error) {
	list, err := p.billingSvc.ListUserPackages(ctx, username)
	if err != nil {
		return nil, err
	}
	return map[string]any{"user_packages": list}, nil
}

func (p *mcpDataProvider) GetLedgerSummary(ctx context.Context, days int) (any, error) {
	if days <= 0 {
		days = 7
	}
	now := time.Now().UTC()
	start := now.AddDate(0, 0, -days).Format("2006-01-02")
	end := now.Format("2006-01-02")
	return p.ledgerSvc.GetOverview(ctx, ledger.Filter{StartDate: start, EndDate: end})
}

func (p *mcpDataProvider) ListForwardChains(ctx context.Context) (any, error) {
	chains, err := p.forwardSvc.ListChains(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"chains": chains}, nil
}

func (p *mcpDataProvider) CreateForwardRule(ctx context.Context, args json.RawMessage) (any, error) {
	var req forward.ChainUpsertRequest
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, err
	}
	if req.Name == "" {
		var flat struct {
			ServerID   int64  `json:"server_id"`
			Protocol   string `json:"protocol"`
			ListenPort int    `json:"listen_port"`
			TargetHost string `json:"target_host"`
			TargetPort int    `json:"target_port"`
		}
		if err := json.Unmarshal(args, &flat); err != nil {
			return nil, err
		}
		if flat.ServerID <= 0 {
			return nil, errors.New("server_id or full chain definition is required")
		}
		enabled := true
		req = forward.ChainUpsertRequest{
			Name:    fmt.Sprintf("mcp-fwd-%d", flat.ListenPort),
			Mode:    forward.ModeClassic,
			Enabled: &enabled,
			Nodes: []forward.CanvasNode{
				{ID: "entry", Type: forward.NodeEntryServer, ServerID: flat.ServerID},
				{ID: "target", Type: forward.NodeExternalTarget, TargetHost: flat.TargetHost, TargetPort: flat.TargetPort},
			},
			Edges: []forward.CanvasEdge{
				{ID: "e1", Source: "entry", Target: "target", Protocol: nonEmptyStr(flat.Protocol, forward.ProtoTCP), ListenPort: flat.ListenPort, TargetPort: flat.TargetPort},
			},
		}
	}
	chain, report, err := p.forwardSvc.CreateChain(ctx, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"chain": chain, "validation": report}, nil
}

func (p *mcpDataProvider) GetProbeInsights(ctx context.Context) (any, error) {
	return p.probeSvc.ComputeInsights(ctx)
}

func nonEmptyStr(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

// Keep unused imports guard satisfied cleanly.
var _ = os.Getenv
