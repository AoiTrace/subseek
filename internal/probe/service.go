package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// Service coordinates the built-in probe portal, disguise mode API,
// on-demand/optional-schedule netcheck runner, alert evaluator, GFW consensus,
// and zero-idle WebSocket broadcaster.
type Service struct {
	store           *Store
	telemetry       ServerTelemetrySource
	dispatcher      AgentNetcheckDispatcher
	topology        TopologySource
	gfw             *GFWConsensus
	clock           func() time.Time
	alertCooldown   time.Duration
	sampleRetention time.Duration
	pingRetention   time.Duration
	eventRetention  time.Duration
	wsCheckOrigin   func(r *http.Request) bool

	// Optional background scheduler lifecycle (ZERO goroutines when schedule_enabled=false).
	schedMu      sync.Mutex
	baseCtx      context.Context
	schedCancel  context.CancelFunc
	schedWG      sync.WaitGroup
	schedRunning bool
	schedEvery   time.Duration

	// Lightweight WebSocket hub (ZERO background broadcast loop when clients==0).
	wsHub *wsHub
}

// NewService creates a probe Service. Call Start(ctx) to honor schedule_enabled at boot;
// when schedule_enabled is false (default), zero background goroutines are launched.
func NewService(deps Deps) *Service {
	store := deps.Store
	if store == nil && deps.DB != nil {
		store = NewStore(deps.DB)
	}
	clock := deps.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	gfwCooldown := deps.GFWCooldown
	if gfwCooldown <= 0 {
		gfwCooldown = DefaultGFWCooldown
	}
	alertCooldown := deps.AlertCooldown
	if alertCooldown <= 0 {
		alertCooldown = DefaultAlertCooldown
	}
	sampleRetention := deps.SampleRetention
	if sampleRetention <= 0 {
		sampleRetention = DefaultSampleRetention
	}
	pingRetention := deps.PingRetention
	if pingRetention <= 0 {
		pingRetention = DefaultPingRetention
	}
	eventRetention := deps.EventRetention
	if eventRetention <= 0 {
		eventRetention = DefaultEventRetention
	}
	wsInterval := deps.WSPushInterval
	if wsInterval <= 0 {
		wsInterval = DefaultWSPushInterval
	}
	maxWSClients := deps.MaxWSClients
	if maxWSClients <= 0 {
		maxWSClients = DefaultMaxWSClients
	}

	svc := &Service{
		store:           store,
		telemetry:       deps.Telemetry,
		dispatcher:      deps.Dispatcher,
		topology:        deps.Topology,
		gfw:             NewGFWConsensus(store, deps.Announcer, gfwCooldown),
		clock:           clock,
		alertCooldown:   alertCooldown,
		sampleRetention: sampleRetention,
		pingRetention:   pingRetention,
		eventRetention:  eventRetention,
		wsCheckOrigin:   deps.WSCheckOrigin,
		baseCtx:         context.Background(),
	}
	svc.wsHub = newWSHub(wsInterval, maxWSClients, svc.buildWSPayload)
	return svc
}

func (s *Service) now() time.Time {
	return s.clock().UTC()
}

// Start saves baseCtx and launches the optional scheduler loop ONLY if schedule_enabled=true.
func (s *Service) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.schedMu.Lock()
	s.baseCtx = ctx
	s.schedMu.Unlock()

	if s.store == nil {
		return nil
	}
	st, err := s.store.GetSettings(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	s.reconcileScheduler(st)
	return nil
}

// Stop cancels any active scheduler and WebSocket broadcast loop, waiting until all exit.
func (s *Service) Stop() {
	s.schedMu.Lock()
	cancel := s.schedCancel
	s.schedCancel = nil
	s.schedRunning = false
	s.schedMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.schedWG.Wait()
	if s.wsHub != nil {
		s.wsHub.closeAll()
	}
}

// SchedulerRunning reports whether the optional background schedule loop is active.
func (s *Service) SchedulerRunning() bool {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.schedRunning
}

// WSClientCount returns the number of active /api/public/probe-ws subscribers.
func (s *Service) WSClientCount() int {
	if s.wsHub == nil {
		return 0
	}
	return s.wsHub.clientCount()
}

func (s *Service) reconcileScheduler(st PortalSettings) {
	interval := time.Duration(st.ScheduleIntervalSec) * time.Second
	if interval < time.Duration(MinScheduleIntervalSec)*time.Second {
		interval = time.Duration(DefaultScheduleIntervalSec) * time.Second
	}

	s.schedMu.Lock()
	wantRun := st.Enabled && st.ScheduleEnabled
	sameInterval := s.schedEvery == interval

	if !wantRun {
		cancel := s.schedCancel
		s.schedCancel = nil
		s.schedRunning = false
		s.schedEvery = 0
		s.schedMu.Unlock()
		if cancel != nil {
			cancel()
			s.schedWG.Wait()
		}
		return
	}

	if s.schedRunning && sameInterval {
		s.schedMu.Unlock()
		return
	}

	// Stop previous loop if interval changed.
	oldCancel := s.schedCancel
	s.schedCancel = nil
	s.schedRunning = false
	s.schedMu.Unlock()
	if oldCancel != nil {
		oldCancel()
		s.schedWG.Wait()
	}

	s.schedMu.Lock()
	if s.schedRunning {
		s.schedMu.Unlock()
		return
	}
	loopCtx, cancel := context.WithCancel(s.baseCtx)
	s.schedCancel = cancel
	s.schedRunning = true
	s.schedEvery = interval
	s.schedWG.Add(1)
	s.schedMu.Unlock()

	go func() {
		defer s.schedWG.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				runCtx, runCancel := context.WithTimeout(loopCtx, interval)
				_ = s.SampleAllTelemetry(runCtx)
				_, _ = s.RunNetcheckNow(runCtx, NetcheckRunRequest{})
				_ = s.store.PruneOldData(runCtx, s.now(), s.sampleRetention, s.pingRetention, s.eventRetention)
				runCancel()
			}
		}
	}()
}

// GetSettings retrieves current portal settings.
func (s *Service) GetSettings(ctx context.Context) (PortalSettings, error) {
	return s.store.GetSettings(ctx)
}

// UpdateSettings applies a partial update to portal settings and reconciles the optional scheduler.
func (s *Service) UpdateSettings(ctx context.Context, patch PortalSettingsUpdate) (PortalSettings, error) {
	cur, err := s.store.GetSettings(ctx)
	if err != nil {
		return PortalSettings{}, err
	}
	if patch.Enabled != nil {
		cur.Enabled = *patch.Enabled
	}
	if patch.DisguiseMode != nil {
		cur.DisguiseMode = *patch.DisguiseMode
	}
	if patch.RequireTokenForAPI != nil {
		cur.RequireTokenForAPI = *patch.RequireTokenForAPI
	}
	if patch.SiteTitle != nil {
		cur.SiteTitle = *patch.SiteTitle
	}
	if patch.GlobeEnabled != nil {
		cur.GlobeEnabled = *patch.GlobeEnabled
	}
	if patch.PingAlertLossPct != nil {
		cur.PingAlertLossPct = *patch.PingAlertLossPct
	}
	if patch.PingAlertP95Ms != nil {
		cur.PingAlertP95Ms = *patch.PingAlertP95Ms
	}
	if patch.PingAlertJitterMs != nil {
		cur.PingAlertJitterMs = *patch.PingAlertJitterMs
	}
	if patch.GFWConsensusMinSources != nil {
		cur.GFWConsensusMinSources = *patch.GFWConsensusMinSources
	}
	if patch.GFWAutoAnnounce != nil {
		cur.GFWAutoAnnounce = *patch.GFWAutoAnnounce
	}
	if patch.ScheduleEnabled != nil {
		cur.ScheduleEnabled = *patch.ScheduleEnabled
	}
	if patch.ScheduleIntervalSec != nil {
		cur.ScheduleIntervalSec = *patch.ScheduleIntervalSec
	}

	updated, err := s.store.UpdateSettings(ctx, cur, s.now())
	if err != nil {
		return PortalSettings{}, err
	}
	s.reconcileScheduler(updated)
	return updated, nil
}

// RotateToken generates a new probe token, persists only its SHA-256 hash + prefix,
// and returns the plaintext token exactly once.
func (s *Service) RotateToken(ctx context.Context) (rawToken, prefix string, err error) {
	raw, hash, pref, err := GenerateProbeToken()
	if err != nil {
		return "", "", err
	}
	if err := s.store.SaveTokenHash(ctx, hash, pref, s.now()); err != nil {
		return "", "", err
	}
	return raw, pref, nil
}

// GetPublicMode returns unauthenticated portal disguise settings.
func (s *Service) GetPublicMode(ctx context.Context) (PublicProbeMode, error) {
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return PublicProbeMode{}, err
	}
	return PublicProbeMode{
		Enabled:       st.Enabled,
		DisguiseMode:  st.DisguiseMode,
		SiteTitle:     st.SiteTitle,
		Title:         st.SiteTitle,
		GlobeEnabled:  st.GlobeEnabled,
		TokenRequired: st.RequireTokenForAPI || !st.DisguiseMode,
	}, nil
}

// ListPublicServers returns strictly sanitized server telemetry for public / external probe APIs.
func (s *Service) ListPublicServers(ctx context.Context) ([]PublicProbeServer, error) {
	servers, err := s.listTelemetry(ctx)
	if err != nil {
		return nil, err
	}
	routes, err := s.store.ListReturnRoutes(ctx, 0)
	if err != nil {
		return nil, err
	}
	unlocks, err := s.store.ListMediaUnlocks(ctx, 0)
	if err != nil {
		return nil, err
	}
	routesBySrv := make(map[int64][]ReturnRouteRecord)
	for _, r := range routes {
		routesBySrv[r.ServerID] = append(routesBySrv[r.ServerID], r)
	}
	unlocksBySrv := make(map[int64][]MediaUnlockRecord)
	for _, u := range unlocks {
		unlocksBySrv[u.ServerID] = append(unlocksBySrv[u.ServerID], u)
	}

	now := s.now()
	out := make([]PublicProbeServer, 0, len(servers))
	for _, srv := range servers {
		out = append(out, SanitizeServer(srv, routesBySrv[srv.ServerID], unlocksBySrv[srv.ServerID], now))
	}
	return out, nil
}

// GetSeries returns telemetry and CN ping percentile history for a server and window (1h/6h/24h/7d).
func (s *Service) GetSeries(ctx context.Context, serverID int64, window string) (ProbeSeriesResponse, error) {
	if serverID <= 0 {
		return ProbeSeriesResponse{}, fmt.Errorf("invalid server_id")
	}
	dur, norm := parseSeriesWindow(window)
	since := s.now().Add(-dur)

	samples, err := s.store.ListServerSamples(ctx, serverID, since, 3000)
	if err != nil {
		return ProbeSeriesResponse{}, err
	}
	pings, err := s.store.ListCNPings(ctx, serverID, since, 3000)
	if err != nil {
		return ProbeSeriesResponse{}, err
	}

	resp := ProbeSeriesResponse{
		ServerID:  serverID,
		Window:    norm,
		Telemetry: make([]ProbeSeriesPoint, 0, len(samples)),
		Pings:     make([]ProbePingSeriesPoint, 0, len(pings)),
	}
	for _, sm := range samples {
		resp.Telemetry = append(resp.Telemetry, ProbeSeriesPoint{
			Timestamp: sm.SampledAt.UTC().Format(time.RFC3339),
			CPUPct:    sm.CPUPct,
			MemPct:    sm.MemPct,
			DiskPct:   sm.DiskPct,
			Load1:     sm.Load1,
			NetRxBps:  sm.NetRxBps,
			NetTxBps:  sm.NetTxBps,
		})
	}
	for _, p := range pings {
		resp.Pings = append(resp.Pings, ProbePingSeriesPoint{
			Timestamp: p.CheckedAt.UTC().Format(time.RFC3339),
			TargetID:  p.TargetID,
			Province:  p.Province,
			Carrier:   p.Carrier,
			MinMs:     p.MinMs,
			AvgMs:     p.AvgMs,
			P50Ms:     p.P50Ms,
			P95Ms:     p.P95Ms,
			JitterMs:  p.JitterMs,
			LossPct:   p.LossPct,
		})
	}
	return resp, nil
}

// RecordTelemetrySample persists a single telemetry snapshot and notifies active WS listeners.
func (s *Service) RecordTelemetrySample(ctx context.Context, rec ServerSampleRecord) error {
	if rec.SampledAt.IsZero() {
		rec.SampledAt = s.now()
	}
	if err := s.store.InsertServerSample(ctx, rec); err != nil {
		return err
	}
	s.wsHub.notifyUpdate()
	return nil
}

// SampleAllTelemetry pulls snapshots from Telemetry source and writes historical rows.
func (s *Service) SampleAllTelemetry(ctx context.Context) error {
	servers, err := s.listTelemetry(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	for _, srv := range servers {
		memPct := 0.0
		if srv.MemTotal > 0 {
			memPct = clampPct(float64(srv.MemUsed) * 100 / float64(srv.MemTotal))
		}
		diskPct := 0.0
		if srv.DiskTotal > 0 {
			diskPct = clampPct(float64(srv.DiskUsed) * 100 / float64(srv.DiskTotal))
		}
		_ = s.store.InsertServerSample(ctx, ServerSampleRecord{
			ServerID:   srv.ServerID,
			SampledAt:  now,
			CPUPct:     srv.CPUPct,
			MemPct:     memPct,
			DiskPct:    diskPct,
			Load1:      srv.Load1,
			NetRxBps:   srv.NetRxBps,
			NetTxBps:   srv.NetTxBps,
			UsedBytes:  maxInt64(0, srv.TrafficUsedUp+srv.TrafficUsedDown),
			LimitBytes: maxInt64(0, srv.TrafficLimitBytes),
		})
	}
	s.wsHub.notifyUpdate()
	return nil
}

// IngestNetcheckResult persists CN pings (with alert threshold evaluation), return routes,
// 24-item media unlocks, and multi-source GFW reachability checks.
func (s *Service) IngestNetcheckResult(
	ctx context.Context,
	serverID int64,
	serverName string,
	sourceID string,
	res NetcheckResult,
) (newAlerts int, gfwEvents int, err error) {
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return 0, 0, err
	}
	checkedAt := s.now()
	if res.CheckedAt > 0 {
		checkedAt = time.Unix(res.CheckedAt, 0).UTC()
	}

	if len(res.CNPing) > 0 {
		if err := s.store.InsertCNPings(ctx, serverID, res.CNPing, checkedAt); err != nil {
			return 0, 0, err
		}
		n, err := s.evaluatePingAlerts(ctx, serverID, serverName, res.CNPing, st, checkedAt)
		if err != nil {
			return 0, 0, err
		}
		newAlerts += n
	}
	if len(res.ReturnRoutes) > 0 {
		if err := s.store.UpsertReturnRoutes(ctx, serverID, res.ReturnRoutes, checkedAt); err != nil {
			return newAlerts, 0, err
		}
	}
	if len(res.MediaUnlock) > 0 {
		if err := s.store.UpsertMediaUnlocks(ctx, serverID, res.MediaUnlock, checkedAt); err != nil {
			return newAlerts, 0, err
		}
	}
	if len(res.GFWChecks) > 0 {
		if strings.TrimSpace(sourceID) == "" {
			if serverID > 0 {
				sourceID = fmt.Sprintf("agent:%d", serverID)
			} else {
				sourceID = "master"
			}
		}
		evts, err := s.gfw.Evaluate(ctx, sourceID, serverID, serverName, res.GFWChecks, st, checkedAt)
		if err != nil {
			return newAlerts, 0, err
		}
		gfwEvents += len(evts)
	}

	s.wsHub.notifyUpdate()
	return newAlerts, gfwEvents, nil
}

func (s *Service) evaluatePingAlerts(
	ctx context.Context,
	serverID int64,
	serverName string,
	pings []CNPingResult,
	st PortalSettings,
	now time.Time,
) (int, error) {
	since := now.Add(-s.alertCooldown)
	emitted := 0
	for _, p := range pings {
		targetID := strings.TrimSpace(p.ID)
		if targetID == "" {
			continue
		}
		checks := []struct {
			alertType string
			val       float64
			threshold float64
			unit      string
			label     string
		}{
			{"ping_loss", p.LossPct, st.PingAlertLossPct, "%", "丢包率"},
			{"ping_p95", p.P95Ms, st.PingAlertP95Ms, "ms", "P95 延迟"},
			{"ping_jitter", p.JitterMs, st.PingAlertJitterMs, "ms", "抖动"},
		}
		for _, c := range checks {
			if c.threshold <= 0 || c.val < c.threshold {
				continue
			}
			dup, err := s.store.HasRecentAlert(ctx, serverID, c.alertType, targetID, since)
			if err != nil {
				return emitted, err
			}
			if dup {
				continue
			}
			severity := "warning"
			if c.val >= c.threshold*1.5 {
				severity = "critical"
			}
			displayName := serverName
			if displayName == "" {
				displayName = fmt.Sprintf("Server #%d", serverID)
			}
			msg := fmt.Sprintf("[%s] %s %s %s %.1f%s 超过阈值 %.1f%s",
				displayName, p.Province, p.Carrier, c.label, c.val, c.unit, c.threshold, c.unit)
			if _, err := s.store.InsertAlert(ctx, AlertRecord{
				ServerID:    serverID,
				ServerName:  displayName,
				AlertType:   c.alertType,
				TargetID:    targetID,
				Province:    p.Province,
				Carrier:     strings.ToUpper(p.Carrier),
				MetricValue: round2(c.val),
				Threshold:   round2(c.threshold),
				Severity:    severity,
				Message:     msg,
				CreatedAt:   now,
			}); err != nil {
				return emitted, err
			}
			emitted++
		}
	}
	return emitted, nil
}

// RunNetcheckNow dispatches probe.netcheck on demand to one or all online servers.
func (s *Service) RunNetcheckNow(ctx context.Context, req NetcheckRunRequest) (NetcheckRunSummary, error) {
	if s.dispatcher == nil {
		return NetcheckRunSummary{}, errors.New("netcheck dispatcher is not configured")
	}
	servers, err := s.listTelemetry(ctx)
	if err != nil {
		return NetcheckRunSummary{}, err
	}

	var targets []ServerTelemetry
	for _, srv := range servers {
		if req.ServerID > 0 {
			if srv.ServerID == req.ServerID {
				targets = append(targets, srv)
			}
			continue
		}
		if srv.Online {
			targets = append(targets, srv)
		}
	}
	if len(targets) == 0 {
		return NetcheckRunSummary{}, nil
	}

	runPing := true
	if req.RunCNPing != nil {
		runPing = *req.RunCNPing
	}
	runRoute := true
	if req.RunReturnRoute != nil {
		runRoute = *req.RunReturnRoute
	}
	runMedia := true
	if req.RunMediaUnlock != nil {
		runMedia = *req.RunMediaUnlock
	}
	pingSamples := req.PingSamples
	if pingSamples <= 0 || pingSamples > 30 {
		pingSamples = 5
	}
	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 || timeoutMs > 30000 {
		timeoutMs = 5000
	}
	unlockIDs := make([]string, 0, len(CanonicalUnlockItems))
	for _, it := range CanonicalUnlockItems {
		unlockIDs = append(unlockIDs, it.ID)
	}

	var summary NetcheckRunSummary
	for _, srv := range targets {
		ncReq := NetcheckRequest{
			TaskID:         "nc-" + uuid.NewString()[:8],
			RunCNPing:      runPing,
			CNTargets:      DefaultCNPingTargets,
			PingSamples:    pingSamples,
			RunReturnRoute: runRoute,
			RunMediaUnlock: runMedia,
			UnlockItems:    unlockIDs,
			GFWTargets:     req.GFWTargets,
			TimeoutMs:      timeoutMs,
		}
		res, err := s.dispatcher.DispatchNetcheck(ctx, srv.ServerID, ncReq)
		if err != nil || res == nil {
			summary.FailedServers++
			if err != nil {
				summary.Errors = append(summary.Errors, fmt.Sprintf("server %d: %v", srv.ServerID, err))
			}
			continue
		}
		if res.Error != "" {
			summary.Errors = append(summary.Errors, fmt.Sprintf("server %d: %s", srv.ServerID, res.Error))
		}
		alerts, gfwEvts, ingestErr := s.IngestNetcheckResult(ctx, srv.ServerID, srv.Name, fmt.Sprintf("agent:%d", srv.ServerID), *res)
		if ingestErr != nil {
			summary.FailedServers++
			summary.Errors = append(summary.Errors, fmt.Sprintf("server %d ingest: %v", srv.ServerID, ingestErr))
			continue
		}
		summary.CheckedServers++
		summary.NewAlerts += alerts
		summary.GFWEvents += gfwEvts
	}
	return summary, nil
}

// GetOverview returns the complete admin dashboard payload.
func (s *Service) GetOverview(ctx context.Context) (OverviewResponse, error) {
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return OverviewResponse{}, err
	}
	servers, err := s.ListPublicServers(ctx)
	if err != nil {
		return OverviewResponse{}, err
	}
	pings, err := s.store.ListLatestCNPings(ctx)
	if err != nil {
		return OverviewResponse{}, err
	}
	routes, err := s.store.ListReturnRoutes(ctx, 0)
	if err != nil {
		return OverviewResponse{}, err
	}
	unlocks, err := s.store.ListMediaUnlocks(ctx, 0)
	if err != nil {
		return OverviewResponse{}, err
	}
	alerts, err := s.store.ListAlerts(ctx, false, 100)
	if err != nil {
		return OverviewResponse{}, err
	}
	gfwStates, err := s.store.ListGFWStates(ctx)
	if err != nil {
		return OverviewResponse{}, err
	}
	gfwEvents, err := s.store.ListGFWEvents(ctx, 50)
	if err != nil {
		return OverviewResponse{}, err
	}
	return OverviewResponse{
		Settings:         st,
		SchedulerRunning: s.SchedulerRunning(),
		WSClients:        s.WSClientCount(),
		Servers:          servers,
		LatestPings:      pings,
		ReturnRoutes:     routes,
		MediaUnlocks:     unlocks,
		Alerts:           alerts,
		GFWStates:        gfwStates,
		GFWEvents:        gfwEvents,
		UnlockCatalog:    CanonicalUnlockItems,
	}, nil
}

// ListAlerts returns recent alert records.
func (s *Service) ListAlerts(ctx context.Context, onlyUnacked bool, limit int) ([]AlertRecord, error) {
	return s.store.ListAlerts(ctx, onlyUnacked, limit)
}

// AcknowledgeAlert marks an alert as acknowledged.
func (s *Service) AcknowledgeAlert(ctx context.Context, id int64) (bool, error) {
	return s.store.AcknowledgeAlert(ctx, id)
}

// ListGFW returns current consensus states and recent events.
func (s *Service) ListGFW(ctx context.Context) ([]GFWStateRecord, []GFWEventRecord, error) {
	states, err := s.store.ListGFWStates(ctx)
	if err != nil {
		return nil, nil, err
	}
	events, err := s.store.ListGFWEvents(ctx, 100)
	if err != nil {
		return nil, nil, err
	}
	return states, events, nil
}

// EvaluateGFWChecks lets external/master probes directly feed GFW reachability verdicts.
func (s *Service) EvaluateGFWChecks(
	ctx context.Context,
	sourceID string,
	serverID int64,
	serverName string,
	checks []GFWCheckResult,
) ([]GFWEventRecord, error) {
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	return s.gfw.Evaluate(ctx, sourceID, serverID, serverName, checks, st, s.now())
}

func (s *Service) listTelemetry(ctx context.Context) ([]ServerTelemetry, error) {
	if s.telemetry == nil {
		return []ServerTelemetry{}, nil
	}
	list, err := s.telemetry.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return []ServerTelemetry{}, nil
	}
	return list, nil
}

func (s *Service) buildWSPayload(ctx context.Context) ([]byte, error) {
	servers, err := s.ListPublicServers(ctx)
	if err != nil {
		return nil, err
	}
	frame := struct {
		Type      string              `json:"type"`
		Timestamp string              `json:"timestamp"`
		Servers   []PublicProbeServer `json:"servers"`
	}{
		Type:      "probe.snapshot",
		Timestamp: s.now().Format(time.RFC3339),
		Servers:   servers,
	}
	return json.Marshal(frame)
}

func parseSeriesWindow(window string) (time.Duration, string) {
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "1h":
		return time.Hour, "1h"
	case "6h":
		return 6 * time.Hour, "6h"
	case "7d":
		return 7 * 24 * time.Hour, "7d"
	default:
		return 24 * time.Hour, "24h"
	}
}

// --- Zero-idle WebSocket hub ---

type wsClient struct {
	conn *websocket.Conn
	send chan []byte
	done chan struct{}
	once sync.Once
}

func (c *wsClient) close() {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

type wsHub struct {
	interval   time.Duration
	maxClients int
	snapshot   func(ctx context.Context) ([]byte, error)

	mu          sync.Mutex
	clients     map[*wsClient]struct{}
	reserved    int
	closed      bool
	loopRunning bool
	loopCancel  context.CancelFunc
	loopWG      sync.WaitGroup
	dirtyCh     chan struct{}
}

func newWSHub(interval time.Duration, maxClients int, snapshot func(ctx context.Context) ([]byte, error)) *wsHub {
	if maxClients <= 0 {
		maxClients = DefaultMaxWSClients
	}
	return &wsHub{
		interval:   interval,
		maxClients: maxClients,
		snapshot:   snapshot,
		clients:    make(map[*wsClient]struct{}),
		dirtyCh:    make(chan struct{}, 1),
	}
}

func (h *wsHub) clientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// reserve claims a connection slot before HTTP->WebSocket upgrade so excess clients receive 503.
func (h *wsHub) reserve() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || len(h.clients)+h.reserved >= h.maxClients {
		return false
	}
	h.reserved++
	return true
}

func (h *wsHub) releaseReservation() {
	h.mu.Lock()
	if h.reserved > 0 {
		h.reserved--
	}
	h.mu.Unlock()
}

// attachReserved promotes a reserved slot into an active WebSocket client.
// Returns nil if the hub was closed concurrently during upgrade (caller must close conn).
func (h *wsHub) attachReserved(conn *websocket.Conn) *wsClient {
	c := &wsClient{
		conn: conn,
		send: make(chan []byte, 8),
		done: make(chan struct{}),
	}

	h.mu.Lock()
	if h.reserved > 0 {
		h.reserved--
	}
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.clients[c] = struct{}{}
	shouldStart := !h.loopRunning
	if shouldStart {
		ctx, cancel := context.WithCancel(context.Background())
		h.loopCancel = cancel
		h.loopRunning = true
		h.loopWG.Add(1)
		go h.runLoop(ctx)
	}
	h.mu.Unlock()

	// Send initial snapshot immediately.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if data, err := h.snapshot(ctx); err == nil {
			select {
			case c.send <- data:
			case <-c.done:
			default:
			}
		}
	}()

	go h.writePump(c)
	return c
}

func (h *wsHub) add(conn *websocket.Conn) *wsClient {
	if !h.reserve() {
		return nil
	}
	return h.attachReserved(conn)
}

func (h *wsHub) remove(c *wsClient) {
	c.close()
	h.mu.Lock()
	delete(h.clients, c)
	var cancel context.CancelFunc
	if len(h.clients) == 0 && h.loopRunning {
		cancel = h.loopCancel
		h.loopCancel = nil
		h.loopRunning = false
	}
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (h *wsHub) closeAll() {
	h.mu.Lock()
	h.closed = true
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.clients = make(map[*wsClient]struct{})
	h.reserved = 0
	cancel := h.loopCancel
	h.loopCancel = nil
	h.loopRunning = false
	h.mu.Unlock()

	for _, c := range clients {
		c.close()
	}
	if cancel != nil {
		cancel()
	}
	h.loopWG.Wait()
}

func (h *wsHub) notifyUpdate() {
	if h.clientCount() == 0 {
		return
	}
	select {
	case h.dirtyCh <- struct{}{}:
	default:
	}
}

func (h *wsHub) runLoop(ctx context.Context) {
	defer h.loopWG.Done()
	ticker := time.NewTicker(h.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.dirtyCh:
			h.broadcastOnce(ctx)
		case <-ticker.C:
			h.broadcastOnce(ctx)
		}
	}
}

func (h *wsHub) broadcastOnce(ctx context.Context) {
	if h.clientCount() == 0 {
		return
	}
	snapCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	data, err := h.snapshot(snapCtx)
	cancel()
	if err != nil {
		return
	}
	h.mu.Lock()
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()

	for _, c := range clients {
		select {
		case c.send <- data:
		case <-c.done:
		default:
			// Drop slow frame rather than blocking hub.
		}
	}
}

func (h *wsHub) writePump(c *wsClient) {
	pingTicker := time.NewTicker(25 * time.Second)
	defer pingTicker.Stop()
	defer h.remove(c)

	for {
		select {
		case <-c.done:
			return
		case msg := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-pingTicker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
