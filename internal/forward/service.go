package forward

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/logger"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/google/uuid"
)

// Deps supplies external narrow-interface dependencies for the forward orchestration service.
type Deps struct {
	DB                  *sql.DB
	Encryptor           Encryptor
	Dispatcher          AgentDispatcher
	Ledger              LedgerRecorder
	QuotaReader         PackageQuotaReader
	Billing             BillingDeductor
	Resolver            DNSResolver
	HTTPClient          *http.Client
	CloudflareAPIBase   string
	AllowPrivateTargets bool
	BlockedLocalPorts   []int
	Clock               func() time.Time
}

// Service manages forward chains (classic & canvas DAG), reverse tunnels, DNS bindings,
// hop-by-hop probes & iperf3 tests, traffic attribution, and /my-forward user self-service.
type Service struct {
	store             *Store
	enc               Encryptor
	dispatcher        AgentDispatcher
	ledger            LedgerRecorder
	quotaReader       PackageQuotaReader
	billing           BillingDeductor
	resolver          DNSResolver
	httpClient        *http.Client
	cloudflareAPIBase string
	ssrfPolicy        SSRFPolicy
	nowFn             func() time.Time

	versionCounter atomic.Int64
	userRuleMu     sync.Mutex
	flushMu        sync.Mutex
	closeMu        sync.Mutex
	closed         bool
	bgCtx          context.Context
	bgCancel       context.CancelFunc
	bgWG           sync.WaitGroup

	statusMu          sync.RWMutex
	activeEngines     map[int64]string                    // serverID -> nftables|iptables|relay
	lastForwardStatus map[int64]AgentForwardStatusPayload // serverID -> latest forward.status payload
	dispatchedFwd     map[int64]map[int64]int64           // serverID -> fwdVersion -> target forward_dirty_seq
	dispatchedTun     map[int64]map[int64]int64           // serverID -> tunVersion -> target tunnel_dirty_seq
}

const maxInFlightVersionsPerServer = 64

// NewService constructs a forward orchestration Service with zero background goroutines.
func NewService(deps Deps) (*Service, error) {
	if deps.DB == nil {
		return nil, fmt.Errorf("%w: DB is required", ErrInvalidInput)
	}
	store := NewStore(deps.DB)
	nowFn := deps.Clock
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	store.nowFn = nowFn
	resolver := deps.Resolver
	if resolver == nil {
		resolver = stdDNSResolver{}
	}
	blockedPorts := make(map[int]struct{}, len(deps.BlockedLocalPorts))
	for _, p := range deps.BlockedLocalPorts {
		if p > 0 && p <= 65535 {
			blockedPorts[p] = struct{}{}
		}
	}
	quotaReader := deps.QuotaReader
	if quotaReader == nil {
		sr := NewSQLPackageQuotaReader(store)
		sr.nowFn = nowFn
		quotaReader = sr
	}
	billing := deps.Billing
	if billing == nil {
		sb := NewSQLBillingDeductor(store)
		sb.nowFn = nowFn
		billing = sb
	}
	httpClient := deps.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	s := &Service{
		store:             store,
		enc:               deps.Encryptor,
		dispatcher:        deps.Dispatcher,
		ledger:            deps.Ledger,
		quotaReader:       quotaReader,
		billing:           billing,
		resolver:          resolver,
		httpClient:        httpClient,
		cloudflareAPIBase: deps.CloudflareAPIBase,
		ssrfPolicy: SSRFPolicy{
			AllowPrivateTargets: deps.AllowPrivateTargets,
			BlockedLocalPorts:   blockedPorts,
			Resolver:            resolver,
		},
		nowFn:             nowFn,
		bgCtx:             bgCtx,
		bgCancel:          bgCancel,
		activeEngines:     make(map[int64]string),
		lastForwardStatus: make(map[int64]AgentForwardStatusPayload),
		dispatchedFwd:     make(map[int64]map[int64]int64),
		dispatchedTun:     make(map[int64]map[int64]int64),
	}
	seedVer := nowFn().UnixMilli()
	if maxDBVer, err := store.maxDispatchedVersion(context.Background()); err == nil && maxDBVer > seedVer {
		seedVer = maxDBVer
	}
	s.versionCounter.Store(seedVer)
	return s, nil
}

func (s *Service) now() time.Time {
	return s.nowFn().UTC()
}

func (s *Service) nextVersion() int64 {
	return s.versionCounter.Add(1)
}

// Store exposes the underlying SQLite store when direct inspection is needed.
func (s *Service) Store() *Store {
	return s.store
}

// ResolveInboundEntry resolves an inbound's public forwarding entry domain/host and mapped port
// if an enabled forward chain targets that inbound (or terminal serverHost:port).
func (s *Service) ResolveInboundEntry(ctx context.Context, inboundID int64, serverHost string, port int) (entryHost string, entryPort int, rewritten bool) {
	if s == nil || s.store == nil {
		return "", 0, false
	}
	return s.store.ResolveInboundEntry(ctx, inboundID, serverHost, port)
}

func (s *Service) recordForwardStatus(serverID int64, status AgentForwardStatusPayload) {
	if serverID <= 0 {
		return
	}
	copied := status
	if len(status.Rules) > 0 {
		copied.Rules = append([]ForwardRuleStatus(nil), status.Rules...)
	}
	if len(status.RuleBytes) > 0 {
		rb := make(map[string]int64, len(status.RuleBytes))
		for k, v := range status.RuleBytes {
			rb[k] = v
		}
		copied.RuleBytes = rb
	}
	s.statusMu.Lock()
	if strings.TrimSpace(status.ActiveEngine) != "" {
		s.activeEngines[serverID] = strings.TrimSpace(status.ActiveEngine)
	}
	s.lastForwardStatus[serverID] = copied
	s.statusMu.Unlock()
}

func putBoundedVersionMap(m map[int64]map[int64]int64, serverID, version, targetSeq int64) {
	inner := m[serverID]
	if inner == nil {
		inner = make(map[int64]int64)
		m[serverID] = inner
	}
	inner[version] = targetSeq
	for len(inner) > maxInFlightVersionsPerServer {
		var oldest int64
		first := true
		for v := range inner {
			if first || v < oldest {
				oldest = v
				first = false
			}
		}
		delete(inner, oldest)
	}
}

func pruneVersionMapLEOrSeqLE(m map[int64]map[int64]int64, serverID, version, targetSeq int64) {
	inner := m[serverID]
	if len(inner) == 0 {
		return
	}
	for v, seq := range inner {
		if (version > 0 && v <= version) || (targetSeq > 0 && seq <= targetSeq) {
			delete(inner, v)
		}
	}
	if len(inner) == 0 {
		delete(m, serverID)
	}
}

func (s *Service) recordForwardDispatch(ctx context.Context, serverID, version, targetSeq int64) error {
	s.statusMu.Lock()
	putBoundedVersionMap(s.dispatchedFwd, serverID, version, targetSeq)
	s.statusMu.Unlock()
	return s.store.recordDispatchedForward(ctx, serverID, version, targetSeq)
}

func (s *Service) recordTunnelDispatch(ctx context.Context, serverID, version, targetSeq int64) error {
	s.statusMu.Lock()
	putBoundedVersionMap(s.dispatchedTun, serverID, version, targetSeq)
	s.statusMu.Unlock()
	return s.store.recordDispatchedTunnel(ctx, serverID, version, targetSeq)
}

func (s *Service) lookupForwardDispatchSeq(ctx context.Context, serverID, version int64) (int64, bool) {
	s.statusMu.RLock()
	seq, ok := s.dispatchedFwd[serverID][version]
	s.statusMu.RUnlock()
	if ok {
		return seq, true
	}
	entry, found, err := s.store.getDirtyServerEntry(ctx, serverID)
	if err == nil && found && entry.DispatchedFwdVersion == version && entry.DispatchedFwdSeq > 0 {
		return entry.DispatchedFwdSeq, true
	}
	return 0, false
}

func (s *Service) lookupTunnelDispatchSeq(ctx context.Context, serverID, version int64) (int64, bool) {
	s.statusMu.RLock()
	seq, ok := s.dispatchedTun[serverID][version]
	s.statusMu.RUnlock()
	if ok {
		return seq, true
	}
	entry, found, err := s.store.getDirtyServerEntry(ctx, serverID)
	if err == nil && found && entry.DispatchedTunVersion == version {
		return entry.DispatchedTunSeq, true
	}
	return 0, false
}

func (s *Service) pruneForwardDispatch(serverID, version, targetSeq int64) {
	s.statusMu.Lock()
	pruneVersionMapLEOrSeqLE(s.dispatchedFwd, serverID, version, targetSeq)
	s.statusMu.Unlock()
}

func (s *Service) pruneTunnelDispatch(serverID, version, targetSeq int64) {
	s.statusMu.Lock()
	pruneVersionMapLEOrSeqLE(s.dispatchedTun, serverID, version, targetSeq)
	s.statusMu.Unlock()
}

func (s *Service) clearDispatchBindings(serverID int64) {
	s.statusMu.Lock()
	delete(s.dispatchedFwd, serverID)
	delete(s.dispatchedTun, serverID)
	s.statusMu.Unlock()
}

// HandleForwardStatus records the active forwarding engine and per-rule runtime status
// (including degraded rollback failures) reported by an agent via forward.status or forward.sync_result.
// When status.OK carries a Version matching a dispatched forward.sync, it clears only
// forward_dirty_seq <= targetFwdSeq via SQLite CAS and never clears tunnel dirty state.
func (s *Service) HandleForwardStatus(serverID int64, status AgentForwardStatusPayload) {
	s.recordForwardStatus(serverID, status)
	if serverID <= 0 || !status.OK || status.Version <= 0 || s.store == nil {
		return
	}
	ctx := context.Background()
	targetSeq, ok := s.lookupForwardDispatchSeq(ctx, serverID, status.Version)
	if !ok || targetSeq <= 0 {
		return
	}
	if err := s.store.clearDirtyForwardIfSeqLE(ctx, serverID, targetSeq); err != nil {
		logger.Warn("Forward dirty ACK CAS failed", "server_id", serverID, "version", status.Version, "error", err)
		return
	}
	s.pruneForwardDispatch(serverID, status.Version, targetSeq)
}

// GetServerForwardStatus returns the latest forward.status snapshot reported by serverID.
func (s *Service) GetServerForwardStatus(serverID int64) (AgentForwardStatusPayload, bool) {
	s.statusMu.RLock()
	st, ok := s.lastForwardStatus[serverID]
	s.statusMu.RUnlock()
	if !ok {
		return AgentForwardStatusPayload{}, false
	}
	if len(st.Rules) > 0 {
		st.Rules = append([]ForwardRuleStatus(nil), st.Rules...)
	}
	if len(st.RuleBytes) > 0 {
		rb := make(map[string]int64, len(st.RuleBytes))
		for k, v := range st.RuleBytes {
			rb[k] = v
		}
		st.RuleBytes = rb
	}
	return st, true
}

// HandleTunnelSyncResult updates persisted tunnel statuses from tunnel.sync_result frames,
// preserving degraded_servers/degraded_clients rollback failures.
func (s *Service) HandleTunnelSyncResult(ctx context.Context, serverID int64, res AgentTunnelSyncResult) {
	status := "connected"
	errMsg := strings.TrimSpace(res.Error)
	if !res.OK {
		status = "error"
	}
	for _, tid := range res.ActiveServers {
		_ = s.store.UpdateTunnelStatus(ctx, tid, "listening", "")
	}
	for _, tid := range res.ConnectedClients {
		_ = s.store.UpdateTunnelStatus(ctx, tid, "connected", "")
	}
	degradedMsg := errMsg
	if degradedMsg == "" {
		degradedMsg = "tunnel sync degraded"
	}
	for _, tid := range res.DegradedServers {
		_ = s.store.UpdateTunnelStatus(ctx, tid, StatusDegraded, degradedMsg)
	}
	for _, tid := range res.DegradedClients {
		_ = s.store.UpdateTunnelStatus(ctx, tid, StatusDegraded, degradedMsg)
	}
	if !res.OK && errMsg != "" && len(res.DegradedServers) == 0 && len(res.DegradedClients) == 0 {
		if tunnels, err := s.store.ListTunnelsByServer(ctx, serverID); err == nil {
			for _, t := range tunnels {
				_ = s.store.UpdateTunnelStatus(ctx, t.ID, status, errMsg)
			}
		}
	}
	if serverID <= 0 || !res.OK || len(res.DegradedServers) > 0 || len(res.DegradedClients) > 0 || s.store == nil {
		return
	}
	baseCtx := storage.WithoutTx(ctx)
	if res.Version > 0 {
		targetSeq, ok := s.lookupTunnelDispatchSeq(baseCtx, serverID, res.Version)
		if !ok {
			return
		}
		if err := s.store.clearDirtyTunnelIfSeqLE(baseCtx, serverID, targetSeq); err != nil {
			logger.Warn("Tunnel dirty ACK CAS failed", "server_id", serverID, "version", res.Version, "error", err)
			return
		}
		s.pruneTunnelDispatch(serverID, res.Version, targetSeq)
		return
	}
	// Legacy unversioned response: clear only when no newer tunnel mutation raced past dispatch.
	if clearedSeq, err := s.store.clearDirtyTunnelIfUnchangedSeq(baseCtx, serverID); err != nil {
		logger.Warn("Tunnel legacy dirty ACK CAS failed", "server_id", serverID, "error", err)
	} else if clearedSeq > 0 {
		s.pruneTunnelDispatch(serverID, 0, clearedSeq)
	}
}

func (s *Service) getActiveEngine(serverID int64) string {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return s.activeEngines[serverID]
}

// GetResources returns server and xray_inbound metadata for classic & canvas UI builders.
func (s *Service) GetResources(ctx context.Context) (*ChainResourcesResponse, error) {
	servers, err := s.store.ListServersMeta(ctx)
	if err != nil {
		return nil, err
	}
	inbounds, err := s.store.ListInboundsMeta(ctx, 0)
	if err != nil {
		return nil, err
	}
	return &ChainResourcesResponse{
		Servers:  servers,
		Inbounds: inbounds,
	}, nil
}

func (s *Service) buildTopologyContext(ctx context.Context, chainID string) (TopologyContext, error) {
	servers, err := s.store.ListServersMeta(ctx)
	if err != nil {
		return TopologyContext{}, err
	}
	inbounds, err := s.store.ListInboundsMeta(ctx, 0)
	if err != nil {
		return TopologyContext{}, err
	}
	srvMap := make(map[int64]ServerMeta, len(servers))
	existingPorts := make(map[int64][]OccupiedPortRange, len(servers))
	for _, srv := range servers {
		srvMap[srv.ID] = srv
		occ, oerr := s.store.ListOccupiedPorts(ctx, srv.ID, chainID, "")
		if oerr != nil {
			return TopologyContext{}, oerr
		}
		existingPorts[srv.ID] = occ
	}
	inbMap := make(map[int64]InboundMeta, len(inbounds))
	for _, inb := range inbounds {
		inbMap[inb.ID] = inb
	}
	existingTunnels := make(map[string]TunnelRecord)
	if chainID != "" {
		if ts, terr := s.store.ListTunnels(ctx, chainID); terr == nil {
			for _, t := range ts {
				existingTunnels[t.ID] = t
			}
		}
	}
	return TopologyContext{
		ChainID:         chainID,
		Servers:         srvMap,
		Inbounds:        inbMap,
		ExistingPorts:   existingPorts,
		ExistingTunnels: existingTunnels,
	}, nil
}

// ValidateChainRequest performs dry-run static topology validation without persisting changes.
func (s *Service) ValidateChainRequest(ctx context.Context, chainID string, req ChainUpsertRequest) (TopologyValidationReport, error) {
	tc, err := s.buildTopologyContext(ctx, chainID)
	if err != nil {
		return TopologyValidationReport{}, err
	}
	tc.ChainRealIPMode = req.RealIPMode
	tc.ChainUOAEnabled = req.UOAEnabled
	tc.ChainStickyIP = req.StickyIP
	tc.ChainStickyTTL = req.StickyTTLSec

	nodes, edges := req.Nodes, req.Edges
	if strings.EqualFold(req.Mode, ModeClassic) && req.Classic != nil {
		nodes, edges, err = BuildClassicTopology(*req.Classic, tc.Servers, tc.Inbounds)
		if err != nil {
			return TopologyValidationReport{
				Valid:  false,
				Errors: []TopologyIssue{{Severity: "error", Code: "CLASSIC_BUILD_FAILED", Message: err.Error()}},
			}, nil
		}
	}
	return ValidateCanvasTopology(nodes, edges, tc), nil
}

func (s *Service) prepareChainFromRequest(ctx context.Context, existing *ChainRecord, req ChainUpsertRequest) (
	ChainRecord, TopologyValidationReport, []RuleRecord, []TunnelRecord, error,
) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return ChainRecord{}, TopologyValidationReport{}, nil, nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	mode := strings.ToLower(strings.TrimSpace(defaultStr(req.Mode, ModeClassic)))
	if mode != ModeClassic && mode != ModeCanvas {
		return ChainRecord{}, TopologyValidationReport{}, nil, nil, fmt.Errorf("%w: invalid mode %q", ErrInvalidInput, mode)
	}
	enginePref := strings.ToLower(strings.TrimSpace(defaultStr(req.EnginePreference, EngineAuto)))
	switch enginePref {
	case EngineAuto, EngineNFTables, EngineIPTables, EngineRelay:
	default:
		return ChainRecord{}, TopologyValidationReport{}, nil, nil, fmt.Errorf("%w: invalid engine_preference %q", ErrInvalidInput, enginePref)
	}
	realIP := normalizeRealIPMode(req.RealIPMode)
	if req.RealIPMode != "" && realIP == "" {
		return ChainRecord{}, TopologyValidationReport{}, nil, nil, fmt.Errorf("%w: invalid real_ip_mode %q", ErrInvalidInput, req.RealIPMode)
	}
	if realIP == "" {
		realIP = RealIPNone
	}
	if err := ValidateDomainSyntax(req.EntryDomain); err != nil {
		return ChainRecord{}, TopologyValidationReport{}, nil, nil, err
	}

	chainID := "chain-" + uuid.NewString()[:8]
	if existing != nil {
		chainID = existing.ID
	}

	tc, err := s.buildTopologyContext(ctx, chainID)
	if err != nil {
		return ChainRecord{}, TopologyValidationReport{}, nil, nil, err
	}

	nodes, edges := req.Nodes, req.Edges
	if mode == ModeClassic && req.Classic != nil {
		nodes, edges, err = BuildClassicTopology(*req.Classic, tc.Servers, tc.Inbounds)
		if err != nil {
			return ChainRecord{}, TopologyValidationReport{}, nil, nil, err
		}
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	} else if existing != nil {
		enabled = existing.Enabled
	}

	chain := ChainRecord{
		ID:                   chainID,
		Name:                 name,
		Mode:                 mode,
		Description:          strings.TrimSpace(req.Description),
		Nodes:                nodes,
		Edges:                edges,
		EntryDomain:          strings.TrimSuffix(strings.TrimSpace(req.EntryDomain), "."),
		DNSProvider:          DNSProviderManual,
		EnginePreference:     enginePref,
		RealIPMode:           realIP,
		UOAEnabled:           req.UOAEnabled,
		StickyIP:             req.StickyIP,
		StickyTTLSec:         defaultInt(req.StickyTTLSec, 300),
		AllowUserSelfForward: req.AllowUserSelfForward,
		Enabled:              enabled,
		Status:               StatusActive,
		ConfigVersion:        s.nextVersion(),
	}
	if existing != nil {
		chain.DNSProvider = existing.DNSProvider
		chain.DNSConfigEnc = existing.DNSConfigEnc
		chain.DNSRecordID = existing.DNSRecordID
		chain.DNSLastVerifiedAt = existing.DNSLastVerifiedAt
		if req.EntryDomain == "" {
			chain.EntryDomain = existing.EntryDomain
		}
	}
	if !enabled {
		chain.Status = StatusDisabled
	}

	report, rules, tunnels, _, _, cerr := CompileChainTopology(chain, tc, s.enc)
	if cerr != nil {
		return ChainRecord{}, report, nil, nil, cerr
	}
	chain.CompiledHops = report.CompiledHops
	// Reflect auto-enabled UOA on chain record if compiler turned it on for cross-hop UDP.
	for _, h := range report.CompiledHops {
		if h.UOAEnabled {
			chain.UOAEnabled = true
			break
		}
	}
	return chain, report, rules, tunnels, nil
}

// CreateChain validates, compiles, persists, and optionally syncs a new classic or canvas chain.
func (s *Service) CreateChain(ctx context.Context, req ChainUpsertRequest) (*ChainRecord, TopologyValidationReport, error) {
	chain, report, rules, tunnels, err := s.prepareChainFromRequest(ctx, nil, req)
	if err != nil {
		return nil, report, err
	}
	if err := s.store.SaveChainArtifacts(ctx, chain, rules, tunnels); err != nil {
		return nil, report, err
	}
	if req.AutoSync && s.dispatcher != nil {
		if _, syncErr := s.SyncChain(ctx, chain.ID); syncErr != nil {
			_ = s.store.UpdateChainSyncStatus(ctx, chain.ID, StatusError, syncErr.Error(), chain.ConfigVersion, nil)
		}
	}
	out, err := s.GetChain(ctx, chain.ID)
	return out, report, err
}

// UpdateChain validates, recompiles, atomically updates, and optionally re-syncs an existing chain.
func (s *Service) UpdateChain(ctx context.Context, chainID string, req ChainUpsertRequest) (*ChainRecord, TopologyValidationReport, error) {
	existing, err := s.store.GetChain(ctx, chainID)
	if err != nil {
		return nil, TopologyValidationReport{}, err
	}
	oldServers := collectChainServerIDs(ctx, s.store, chainID)
	tunnelServerSet := collectChainTunnelServerIDs(ctx, s.store, chainID)

	chain, report, rules, tunnels, err := s.prepareChainFromRequest(ctx, existing, req)
	if err != nil {
		return nil, report, err
	}
	if err := s.store.SaveChainArtifacts(ctx, chain, rules, tunnels); err != nil {
		return nil, report, err
	}
	if req.AutoSync && s.dispatcher != nil {
		serverSet := make(map[int64]struct{})
		for _, sid := range oldServers {
			serverSet[sid] = struct{}{}
		}
		for _, r := range rules {
			serverSet[r.ServerID] = struct{}{}
		}
		for _, t := range tunnels {
			serverSet[t.EntryServerID] = struct{}{}
			tunnelServerSet[t.EntryServerID] = true
			if t.LandingServerID > 0 {
				serverSet[t.LandingServerID] = struct{}{}
				tunnelServerSet[t.LandingServerID] = true
			}
		}
		serverIDs := make([]int64, 0, len(serverSet))
		for sid := range serverSet {
			if sid > 0 {
				serverIDs = append(serverIDs, sid)
			}
		}
		sort.Slice(serverIDs, func(i, j int) bool { return serverIDs[i] < serverIDs[j] })
		_ = s.syncServersAndRecordStatus(ctx, &chain, serverIDs, tunnelServerSet, chain.ConfigVersion)
	} else if s.dispatcher != nil && (!chain.Enabled || !chain.AllowUserSelfForward) {
		// R3-07: Immediately tear down user self-forward listeners when chain self-forward is revoked.
		_ = s.FlushDirtyServers(ctx)
	}
	out, err := s.GetChain(ctx, chain.ID)
	return out, report, err
}

// DeleteChain removes a chain, its rules, tunnels, and link tests, then re-syncs affected servers
// (forcing an empty tunnel.sync teardown on servers that hosted tunnels for this chain).
func (s *Service) DeleteChain(ctx context.Context, chainID string) error {
	tunnelServerSet := collectChainTunnelServerIDs(ctx, s.store, chainID)
	affected, err := s.store.DeleteChain(ctx, chainID)
	if err != nil {
		return err
	}
	if s.dispatcher != nil && len(affected) > 0 {
		_ = s.flushDirtyServerIDs(ctx, affected, tunnelServerSet)
	}
	return nil
}

func (s *Service) attachActiveEngines(c *ChainRecord) {
	if c == nil {
		return
	}
	engines := make(map[int64]string)
	for _, n := range c.Nodes {
		if n.ServerID > 0 {
			if eng := s.getActiveEngine(n.ServerID); eng != "" {
				engines[n.ServerID] = eng
			}
		}
	}
	if len(engines) > 0 {
		c.ActiveEngines = engines
	}
}

func (s *Service) GetChain(ctx context.Context, chainID string) (*ChainRecord, error) {
	c, err := s.store.GetChain(ctx, chainID)
	if err != nil {
		return nil, err
	}
	s.attachActiveEngines(c)
	return c, nil
}

func (s *Service) ListChains(ctx context.Context) ([]ChainRecord, error) {
	chains, err := s.store.ListChains(ctx)
	if err != nil {
		return nil, err
	}
	for i := range chains {
		s.attachActiveEngines(&chains[i])
	}
	return chains, nil
}

func (s *Service) ListRules(ctx context.Context, chainID, ownerUsername string, serverID int64) ([]RuleRecord, error) {
	rules, err := s.store.ListRules(ctx, chainID, ownerUsername, serverID)
	if err != nil {
		return nil, err
	}
	servers, _ := s.store.ListServersMeta(ctx)
	srvMap := make(map[int64]ServerMeta, len(servers))
	for _, srv := range servers {
		srvMap[srv.ID] = srv
	}
	chains, _ := s.store.ListChains(ctx)
	chainMap := make(map[string]string, len(chains))
	for _, c := range chains {
		chainMap[c.ID] = c.Name
	}
	for i := range rules {
		if srv, ok := srvMap[rules[i].ServerID]; ok {
			rules[i].ServerName = srv.Name
			rules[i].ServerHost = srv.Host
		}
		if cname, ok := chainMap[rules[i].ChainID]; ok {
			rules[i].ChainName = cname
		}
	}
	return rules, nil
}

func (s *Service) ListTunnels(ctx context.Context, chainID string) ([]TunnelRecord, error) {
	return s.store.ListTunnels(ctx, chainID)
}

// BuildServerForwardPayload assembles the complete forward.sync snapshot for serverID.
func (s *Service) BuildServerForwardPayload(ctx context.Context, serverID int64) (AgentForwardSyncPayload, error) {
	rules, err := s.store.ListEnabledRulesByServer(ctx, serverID)
	if err != nil {
		return AgentForwardSyncPayload{}, err
	}
	pref := EngineAuto
	if len(rules) > 0 && rules[0].ChainID != "" {
		if c, err := s.store.GetChain(ctx, rules[0].ChainID); err == nil && c.EnginePreference != "" {
			pref = c.EnginePreference
		}
	}
	agentRules := make([]AgentForwardRule, 0, len(rules))
	for _, r := range rules {
		agentRules = append(agentRules, ruleToAgentRule(r))
	}
	return AgentForwardSyncPayload{
		Version:         s.nextVersion(),
		PreferredEngine: pref,
		Rules:           agentRules,
	}, nil
}

// BuildServerTunnelPayload assembles the complete tunnel.sync snapshot for serverID.
func (s *Service) BuildServerTunnelPayload(ctx context.Context, serverID int64) (AgentTunnelSyncPayload, error) {
	tunnels, err := s.store.ListTunnelsByServer(ctx, serverID)
	if err != nil {
		return AgentTunnelSyncPayload{}, err
	}
	payload := AgentTunnelSyncPayload{
		Version: s.nextVersion(),
		Servers: []AgentTunnelServer{},
		Clients: []AgentTunnelClient{},
	}
	for _, t := range tunnels {
		if t.EntryServerID == serverID {
			payload.Servers = append(payload.Servers, AgentTunnelServer{
				TunnelID:     t.ID,
				ListenAddr:   fmt.Sprintf("%s:%d", defaultStr(t.ListenAddr, "0.0.0.0"), t.ListenPort),
				TokenHash:    t.TokenHash,
				BindForwards: t.BindForwards,
				Enabled:      t.Enabled,
			})
		}
		if t.LandingServerID == serverID {
			rawToken := ""
			if s.enc != nil && t.TokenEnc != "" {
				dec, err := s.enc.Decrypt(t.TokenEnc)
				if err != nil {
					return AgentTunnelSyncPayload{}, fmt.Errorf("forward: decrypt tunnel token %s: %w", t.ID, err)
				}
				rawToken = dec
			}
			payload.Clients = append(payload.Clients, AgentTunnelClient{
				TunnelID:         t.ID,
				EntryAddr:        fmt.Sprintf("%s:%d", t.EntryHost, t.ListenPort),
				Token:            rawToken,
				EnableSocks5Exit: t.EnableSocks5Exit,
				LocalSocks5Addr:  defaultStr(t.LocalSocks5Addr, "127.0.0.1:1080"),
				AllowedTargets:   t.AllowedTargets,
				Enabled:          t.Enabled,
			})
		}
	}
	return payload, nil
}

// SyncServer pushes forward.sync and tunnel.sync for serverID.
func (s *Service) SyncServer(ctx context.Context, serverID int64) error {
	return s.syncServer(ctx, serverID, false)
}

func (s *Service) syncServer(ctx context.Context, serverID int64, forceTunnelSync bool) error {
	_, err := s.syncServerWithResult(ctx, serverID, forceTunnelSync)
	return err
}

func (s *Service) syncServerWithResult(ctx context.Context, serverID int64, forceTunnelSync bool) (*AgentForwardStatusPayload, error) {
	if s.dispatcher == nil {
		return nil, ErrDispatcherUnset
	}
	if serverID <= 0 {
		return nil, nil
	}
	hasAnyTunnel, _ := s.store.HasAnyTunnelOnServer(ctx, serverID)
	needTunnel := forceTunnelSync || hasAnyTunnel
	return s.dispatchServerSync(ctx, serverID, true, needTunnel, nil)
}

func (s *Service) dispatchServerSync(
	ctx context.Context,
	serverID int64,
	needForward bool,
	needTunnel bool,
	dirty *DirtyServerEntry,
) (*AgentForwardStatusPayload, error) {
	if s.dispatcher == nil {
		return nil, ErrDispatcherUnset
	}
	if serverID <= 0 {
		return nil, nil
	}
	var fwdStatus *AgentForwardStatusPayload
	if needForward {
		fwdPayload, err := s.BuildServerForwardPayload(ctx, serverID)
		if err != nil {
			return nil, err
		}
		trackFwd := dirty != nil && dirty.ForwardDirtySeq > 0
		if trackFwd {
			if err := s.recordForwardDispatch(ctx, serverID, fwdPayload.Version, dirty.ForwardDirtySeq); err != nil {
				return nil, err
			}
		}
		rawResp, reqErr := s.dispatcher.RequestCommand(ctx, serverID, MsgForwardSync, fwdPayload, 8*time.Second)
		if reqErr != nil {
			return nil, reqErr
		}
		if len(rawResp) > 0 {
			var st AgentForwardStatusPayload
			if json.Unmarshal(rawResp, &st) == nil {
				s.recordForwardStatus(serverID, st)
				fwdStatus = &st
				if st.OK && trackFwd && (st.Version == 0 || st.Version == fwdPayload.Version) {
					if err := s.store.clearDirtyForwardIfSeqLE(ctx, serverID, dirty.ForwardDirtySeq); err != nil {
						return fwdStatus, err
					}
					s.pruneForwardDispatch(serverID, fwdPayload.Version, dirty.ForwardDirtySeq)
				}
			}
		}
	}
	if needTunnel {
		tunPayload, err := s.BuildServerTunnelPayload(ctx, serverID)
		if err != nil {
			return fwdStatus, err
		}
		if dirty != nil && (dirty.TunnelDirtySeq > 0 || dirty.NeedsTunnelSync) {
			if err := s.recordTunnelDispatch(ctx, serverID, tunPayload.Version, dirty.TunnelDirtySeq); err != nil {
				return fwdStatus, err
			}
		}
		if _, err := s.dispatcher.DispatchCommand(ctx, serverID, MsgTunnelSync, tunPayload); err != nil {
			return fwdStatus, err
		}
	}
	return fwdStatus, nil
}

func (s *Service) syncServersAndRecordStatus(
	ctx context.Context,
	chain *ChainRecord,
	serverIDs []int64,
	tunnelServerSet map[int64]bool,
	ver int64,
) error {
	var firstErr error
	var statusErrMsg string
	anyDegraded := false
	anyFailed := false
	baseCtx := storage.WithoutTx(ctx)
	dirtyByID := make(map[int64]DirtyServerEntry)
	if entries, derr := s.store.listDirtyServerEntries(baseCtx); derr == nil {
		for _, e := range entries {
			dirtyByID[e.ServerID] = e
		}
	}
	for _, sid := range serverIDs {
		var dirtyPtr *DirtyServerEntry
		needTunnel := tunnelServerSet[sid]
		if e, ok := dirtyByID[sid]; ok {
			cp := e
			dirtyPtr = &cp
			if e.TunnelDirtySeq > 0 || e.NeedsTunnelSync {
				needTunnel = true
			}
		}
		if !needTunnel {
			if hasAny, herr := s.store.HasAnyTunnelOnServer(baseCtx, sid); herr == nil && hasAny {
				needTunnel = true
			}
		}
		st, err := s.dispatchServerSync(baseCtx, sid, true, needTunnel, dirtyPtr)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if st != nil {
			hasDegradedRule := false
			for _, rs := range st.Rules {
				if strings.EqualFold(strings.TrimSpace(rs.State), StatusDegraded) {
					hasDegradedRule = true
					if statusErrMsg == "" && strings.TrimSpace(rs.Error) != "" {
						statusErrMsg = strings.TrimSpace(rs.Error)
					}
				}
			}
			if hasDegradedRule {
				anyDegraded = true
			} else if !st.OK {
				anyFailed = true
				if statusErrMsg == "" && strings.TrimSpace(st.Error) != "" {
					statusErrMsg = strings.TrimSpace(st.Error)
				}
			}
		}
	}
	if firstErr != nil {
		_ = s.store.UpdateChainSyncStatus(ctx, chain.ID, StatusError, firstErr.Error(), ver, nil)
		return firstErr
	}
	now := s.now()
	status := StatusSynced
	if !chain.Enabled {
		status = StatusDisabled
	} else if anyDegraded {
		status = StatusDegraded
	} else if anyFailed {
		status = StatusError
	}
	_ = s.store.UpdateChainSyncStatus(ctx, chain.ID, status, statusErrMsg, ver, &now)
	return nil
}

// SyncChain dispatches compiled forward.sync and tunnel.sync payloads to all servers participating in chainID.
func (s *Service) SyncChain(ctx context.Context, chainID string) (*ChainRecord, error) {
	if s.dispatcher == nil {
		return nil, ErrDispatcherUnset
	}
	chain, err := s.store.GetChain(ctx, chainID)
	if err != nil {
		return nil, err
	}
	serverIDs := collectChainServerIDs(ctx, s.store, chainID)
	tunnelServerSet := collectChainTunnelServerIDs(ctx, s.store, chainID)
	ver := s.nextVersion()
	if err := s.syncServersAndRecordStatus(ctx, chain, serverIDs, tunnelServerSet, ver); err != nil {
		return nil, err
	}
	return s.GetChain(ctx, chain.ID)
}

func collectChainTunnelServerIDs(ctx context.Context, store *Store, chainID string) map[int64]bool {
	set := make(map[int64]bool)
	if tunnels, err := store.ListTunnels(ctx, chainID); err == nil {
		for _, t := range tunnels {
			if t.EntryServerID > 0 {
				set[t.EntryServerID] = true
			}
			if t.LandingServerID > 0 {
				set[t.LandingServerID] = true
			}
		}
	}
	return set
}

func collectChainServerIDs(ctx context.Context, store *Store, chainID string) []int64 {
	set := make(map[int64]struct{})
	if rules, err := store.ListRules(ctx, chainID, "", 0); err == nil {
		for _, r := range rules {
			if r.ServerID > 0 {
				set[r.ServerID] = struct{}{}
			}
		}
	}
	if tunnels, err := store.ListTunnels(ctx, chainID); err == nil {
		for _, t := range tunnels {
			if t.EntryServerID > 0 {
				set[t.EntryServerID] = struct{}{}
			}
			if t.LandingServerID > 0 {
				set[t.LandingServerID] = struct{}{}
			}
		}
	}
	out := make([]int64, 0, len(set))
	for sid := range set {
		out = append(out, sid)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// --- Hop-by-hop latency probe & iperf3 throughput orchestration ---

// ProbeChain dispatches forward.hop_probe per source server and stores metrics in forward_link_tests.
func (s *Service) ProbeChain(ctx context.Context, chainID string, req ChainProbeRequest) (*ChainProbeReport, error) {
	if s.dispatcher == nil {
		return nil, ErrDispatcherUnset
	}
	chain, err := s.store.GetChain(ctx, chainID)
	if err != nil {
		return nil, err
	}
	samples := req.Samples
	if samples <= 0 {
		samples = 4
	}
	if samples > 20 {
		samples = 20
	}
	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 2000
	}
	if timeoutMs < 500 {
		timeoutMs = 500
	}
	if timeoutMs > 15000 {
		timeoutMs = 15000
	}

	bySource := make(map[int64][]CompiledHop)
	hopMeta := make(map[string]CompiledHop, len(chain.CompiledHops))
	for _, h := range chain.CompiledHops {
		if h.SourceServerID <= 0 || h.TargetHost == "" || h.TargetPort <= 0 {
			continue
		}
		bySource[h.SourceServerID] = append(bySource[h.SourceServerID], h)
		hopMeta[h.HopID] = h
	}

	report := &ChainProbeReport{
		ChainID:  chainID,
		Results:  []HopProbeResult{},
		TestedAt: s.now(),
	}
	serverIDs := make([]int64, 0, len(bySource))
	for sid := range bySource {
		serverIDs = append(serverIDs, sid)
	}
	sort.Slice(serverIDs, func(i, j int) bool { return serverIDs[i] < serverIDs[j] })

	for _, srcID := range serverIDs {
		hops := bySource[srcID]
		targets := make([]HopProbeTarget, 0, len(hops))
		for _, h := range hops {
			proto := h.Protocol
			if proto == ProtoBoth {
				proto = ProtoTCP
			}
			targets = append(targets, HopProbeTarget{
				HopID:    h.HopID,
				Host:     h.TargetHost,
				Port:     h.TargetPort,
				Protocol: proto,
			})
		}
		probeReq := HopProbeRequest{
			TaskID:    "hp-" + uuid.NewString()[:8],
			Targets:   targets,
			Samples:   samples,
			TimeoutMs: timeoutMs,
		}
		rpcTimeout := time.Duration(timeoutMs*samples+5000) * time.Millisecond
		rawResp, err := s.dispatcher.RequestCommand(ctx, srcID, MsgForwardHopProbe, probeReq, rpcTimeout)
		if err != nil {
			for _, h := range hops {
				r := HopProbeResult{HopID: h.HopID, Host: h.TargetHost, Port: h.TargetPort, OK: false, LossPct: 100, Error: err.Error()}
				report.Results = append(report.Results, r)
				_ = s.store.InsertLinkTest(ctx, LinkTestRecord{
					ChainID: chainID, TestType: "probe", HopID: h.HopID,
					SourceServerID: srcID, TargetServerID: h.TargetServerID,
					TargetHost: h.TargetHost, TargetPort: h.TargetPort,
					Protocol: h.Protocol, OK: false, LossPct: 100, ErrorMsg: err.Error(),
				})
			}
			continue
		}
		var parsed HopProbeResponse
		if err := json.Unmarshal(rawResp, &parsed); err != nil {
			return nil, fmt.Errorf("forward: decode hop_probe_result: %w", err)
		}
		for _, res := range parsed.Results {
			report.Results = append(report.Results, res)
			hm := hopMeta[res.HopID]
			summary, _ := json.Marshal(res)
			_ = s.store.InsertLinkTest(ctx, LinkTestRecord{
				ChainID: chainID, TestType: "probe", HopID: res.HopID,
				SourceServerID: srcID, TargetServerID: hm.TargetServerID,
				TargetHost: res.Host, TargetPort: res.Port,
				Protocol: defaultStr(hm.Protocol, ProtoTCP), OK: res.OK,
				MinMs: res.MinMs, AvgMs: res.AvgMs, P50Ms: res.P50Ms, P95Ms: res.P95Ms,
				JitterMs: res.JitterMs, LossPct: res.LossPct,
				ErrorMsg: res.Error, SummaryJSON: string(summary),
			})
		}
	}
	return report, nil
}

// RunChainIperf3 orchestrates downstream start_server -> upstream run_client using ephemeral one-time tokens.
func (s *Service) RunChainIperf3(ctx context.Context, chainID string, req ChainIperf3Request) (*ChainIperf3Report, error) {
	if s.dispatcher == nil {
		return nil, ErrDispatcherUnset
	}
	chain, err := s.store.GetChain(ctx, chainID)
	if err != nil {
		return nil, err
	}
	duration := req.DurationSec
	if duration <= 0 {
		duration = 5
	}
	if duration > 30 {
		duration = 30
	}
	streams := req.Streams
	if streams <= 0 {
		streams = 4
	}
	if streams > 16 {
		streams = 16
	}

	hops := make([]CompiledHop, 0, len(chain.CompiledHops))
	for _, h := range chain.CompiledHops {
		if req.HopID != "" && h.HopID != req.HopID {
			continue
		}
		hops = append(hops, h)
	}
	if len(hops) == 0 {
		return nil, fmt.Errorf("%w: no matching hop found for iperf3", ErrNotFound)
	}

	report := &ChainIperf3Report{
		ChainID:  chainID,
		Results:  make([]ChainIperf3HopResult, 0, len(hops)),
		TestedAt: s.now(),
	}

	for _, hop := range hops {
		if hop.SourceServerID <= 0 || hop.TargetServerID <= 0 {
			res := ChainIperf3HopResult{
				HopID: hop.HopID, SourceServerID: hop.SourceServerID, TargetServerID: hop.TargetServerID,
				TargetHost: hop.TargetHost, OK: false, Error: "iperf3 requires managed source and target servers",
			}
			report.Results = append(report.Results, res)
			continue
		}
		tokBytes := make([]byte, 16)
		if _, err := rand.Read(tokBytes); err != nil {
			return nil, err
		}
		ephemeralToken := hex.EncodeToString(tokBytes)
		taskID := "ipf-" + uuid.NewString()[:8]

		// Step 1: start ephemeral iperf3 / builtin-tcp server on downstream hop.
		srvReq := Iperf3Request{
			TaskID:     taskID,
			Action:     "start_server",
			ListenPort: 0,
			TTLSec:     duration + 25,
			Token:      ephemeralToken,
		}
		rawSrv, err := s.dispatcher.RequestCommand(ctx, hop.TargetServerID, MsgForwardIperf3, srvReq, 15*time.Second)
		if err != nil {
			res := ChainIperf3HopResult{
				HopID: hop.HopID, SourceServerID: hop.SourceServerID, TargetServerID: hop.TargetServerID,
				TargetHost: hop.TargetHost, OK: false, Error: "start_server failed: " + err.Error(),
			}
			report.Results = append(report.Results, res)
			_ = s.saveIperf3Test(ctx, chainID, res)
			continue
		}
		var srvRes Iperf3Result
		if err := json.Unmarshal(rawSrv, &srvRes); err != nil || !srvRes.OK || srvRes.ListenPort <= 0 {
			msg := srvRes.Error
			if err != nil {
				msg = "decode start_server result: " + err.Error()
			} else if msg == "" {
				msg = "downstream server returned invalid listen_port"
			}
			res := ChainIperf3HopResult{
				HopID: hop.HopID, SourceServerID: hop.SourceServerID, TargetServerID: hop.TargetServerID,
				TargetHost: hop.TargetHost, OK: false, Engine: srvRes.Engine, Error: msg,
			}
			report.Results = append(report.Results, res)
			_ = s.saveIperf3Test(ctx, chainID, res)
			continue
		}

		// Step 2: run client on upstream hop targeting ephemeral listen_port & token.
		cliReq := Iperf3Request{
			TaskID:      taskID,
			Action:      "run_client",
			TargetHost:  hop.TargetHost,
			TargetPort:  srvRes.ListenPort,
			DurationSec: duration,
			Streams:     streams,
			Reverse:     req.Reverse,
			Token:       ephemeralToken,
		}
		rawCli, err := s.dispatcher.RequestCommand(ctx, hop.SourceServerID, MsgForwardIperf3, cliReq, time.Duration(duration+15)*time.Second)
		if err != nil {
			res := ChainIperf3HopResult{
				HopID: hop.HopID, SourceServerID: hop.SourceServerID, TargetServerID: hop.TargetServerID,
				TargetHost: hop.TargetHost, OK: false, Engine: srvRes.Engine, Error: "run_client failed: " + err.Error(),
			}
			report.Results = append(report.Results, res)
			_ = s.saveIperf3Test(ctx, chainID, res)
			continue
		}
		var cliRes Iperf3Result
		if err := json.Unmarshal(rawCli, &cliRes); err != nil {
			res := ChainIperf3HopResult{
				HopID: hop.HopID, SourceServerID: hop.SourceServerID, TargetServerID: hop.TargetServerID,
				TargetHost: hop.TargetHost, OK: false, Engine: srvRes.Engine, Error: "decode run_client result: " + err.Error(),
			}
			report.Results = append(report.Results, res)
			_ = s.saveIperf3Test(ctx, chainID, res)
			continue
		}
		engine := defaultStr(cliRes.Engine, srvRes.Engine)
		res := ChainIperf3HopResult{
			HopID:          hop.HopID,
			SourceServerID: hop.SourceServerID,
			TargetServerID: hop.TargetServerID,
			TargetHost:     hop.TargetHost,
			OK:             cliRes.OK,
			Engine:         engine,
			MbpsUp:         cliRes.MbpsUp,
			MbpsDown:       cliRes.MbpsDown,
			Bytes:          cliRes.Bytes,
			Retransmits:    cliRes.Retransmits,
			RTTMs:          cliRes.RTTMs,
			Error:          cliRes.Error,
		}
		report.Results = append(report.Results, res)
		_ = s.saveIperf3Test(ctx, chainID, res)
	}
	return report, nil
}

func (s *Service) saveIperf3Test(ctx context.Context, chainID string, res ChainIperf3HopResult) error {
	summary, _ := json.Marshal(res)
	return s.store.InsertLinkTest(ctx, LinkTestRecord{
		ChainID: chainID, TestType: "iperf3", HopID: res.HopID,
		SourceServerID: res.SourceServerID, TargetServerID: res.TargetServerID,
		TargetHost: res.TargetHost, Protocol: ProtoTCP, OK: res.OK,
		MbpsUp: res.MbpsUp, MbpsDown: res.MbpsDown, BytesTransferred: res.Bytes,
		Retransmits: res.Retransmits, RTTMs: res.RTTMs, Engine: res.Engine,
		ErrorMsg: res.Error, SummaryJSON: string(summary),
	})
}

func (s *Service) ListLinkTests(ctx context.Context, chainID string, limit int) ([]LinkTestRecord, error) {
	return s.store.ListLinkTests(ctx, chainID, limit)
}

type billingServiceAdapter struct {
	svc ForwardBillingService
}

// NewBillingServiceAdapter adapts billing.Service (via ForwardBillingService) into forward.BillingDeductor
// and LandingHopBillingPolicy so quota exhaustion goes through the unified billing state machine.
func NewBillingServiceAdapter(svc ForwardBillingService) BillingDeductor {
	if svc == nil {
		return nil
	}
	return &billingServiceAdapter{svc: svc}
}

func (a *billingServiceAdapter) GetForwardMultiplier(ctx context.Context, userPackageID int64) (float64, error) {
	mult, _, err := a.svc.GetUserPackageForwardPolicy(ctx, userPackageID)
	if err != nil {
		return 1.0, err
	}
	return clampMultiplier(mult), nil
}

func (a *billingServiceAdapter) ShouldBillLandingHop(ctx context.Context, userPackageID int64) (bool, error) {
	_, billLanding, err := a.svc.GetUserPackageForwardPolicy(ctx, userPackageID)
	if err != nil {
		return false, err
	}
	return billLanding, nil
}

func (a *billingServiceAdapter) DeductForwardTraffic(ctx context.Context, req ForwardBillingDeduction) (ForwardBillingResult, error) {
	var (
		exhausted, expired bool
		reason             string
		err                error
	)
	if req.ExpectedPackageID > 0 {
		if cas, ok := a.svc.(PackageCASForwardBillingService); ok {
			exhausted, expired, _, reason, err = cas.DeductForwardUsageForPackage(ctx, req.UserPackageID, req.ExpectedPackageID, req.UpBytes, req.DownBytes, req.BilledBytes)
		} else {
			exhausted, expired, _, reason, err = a.svc.DeductForwardUsage(ctx, req.UserPackageID, req.UpBytes, req.DownBytes, req.BilledBytes)
		}
	} else {
		exhausted, expired, _, reason, err = a.svc.DeductForwardUsage(ctx, req.UserPackageID, req.UpBytes, req.DownBytes, req.BilledBytes)
	}
	if err != nil {
		return ForwardBillingResult{}, err
	}
	return ForwardBillingResult{
		Exhausted: exhausted,
		Expired:   expired,
		Reason:    reason,
	}, nil
}

// IsChainAuthorizedForPackage is the canonical check determining whether a user package may use chain.
// When pkg.AllowedForwardChains is empty, all enabled globally self-forwardable chains are allowed.
// When non-empty, chain.ID must appear in pkg.AllowedForwardChains.
func IsChainAuthorizedForPackage(pkg *UserForwardPackageQuota, chain *ChainRecord) bool {
	if pkg == nil || !pkg.AllowSelfForward || chain == nil || !chain.Enabled || !chain.AllowUserSelfForward {
		return false
	}
	return isChainIDAllowed(chain.ID, pkg.AllowedForwardChains)
}

func isNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "resource not found") || strings.Contains(lower, "not found")
}

func isTerminalDirtySyncErr(err error) bool {
	return errors.Is(err, agenthub.ErrServerNotFound) ||
		errors.Is(err, agenthub.ErrRoleForbidden) ||
		errors.Is(err, ErrNotFound)
}

// ListDirtyServerIDs returns sorted server IDs that have pending entries in dirty_forward_servers.
func (s *Service) ListDirtyServerIDs(ctx context.Context) ([]int64, error) {
	if s == nil {
		return nil, nil
	}
	entries, err := s.store.listDirtyServerEntries(storage.WithoutTx(ctx))
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(entries))
	for _, e := range entries {
		if e.ServerID > 0 {
			ids = append(ids, e.ServerID)
		}
	}
	return ids, nil
}

// FlushDirtyServer retries forward.sync / tunnel.sync for a single server persisted in dirty_forward_servers,
// allowing callers to flush distinct servers concurrently without cross-server head-of-line blocking.
func (s *Service) FlushDirtyServer(ctx context.Context, serverID int64) error {
	if s == nil || serverID <= 0 {
		return nil
	}
	if s.dispatcher == nil {
		return ErrDispatcherUnset
	}
	baseCtx := storage.WithoutTx(ctx)
	entry, ok, err := s.store.getDirtyServerEntry(baseCtx, serverID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return s.flushOneDirtyEntry(baseCtx, entry, nil)
}

func (s *Service) flushOneDirtyEntry(baseCtx context.Context, e DirtyServerEntry, forceTunnel map[int64]bool) error {
	if e.ServerID <= 0 {
		_ = s.store.clearDirtyServerIfUnchanged(baseCtx, e.ServerID, e.UpdatedAt)
		return nil
	}
	needFwd := e.ForwardDirtySeq > 0
	needTun := e.TunnelDirtySeq > 0 || e.NeedsTunnelSync || forceTunnel[e.ServerID]
	cp := e
	if _, serr := s.dispatchServerSync(baseCtx, e.ServerID, needFwd, needTun, &cp); serr != nil {
		if isTerminalDirtySyncErr(serr) {
			s.clearDispatchBindings(e.ServerID)
			_ = s.store.clearDirtyServerIfUnchanged(baseCtx, e.ServerID, e.UpdatedAt)
			return nil
		}
		return fmt.Errorf("server %d: %w", e.ServerID, serr)
	}
	return nil
}

// FlushDirtyServers retries forward.sync / tunnel.sync for all servers persisted in dirty_forward_servers.
// Each capability is cleared independently only after a matching {ok:true} ACK (or terminal server/role error).
func (s *Service) FlushDirtyServers(ctx context.Context) error {
	return s.flushDirtyEntries(ctx, nil, nil)
}

// flushDirtyServerIDs flushes dirty markers only for targetIDs, clearing each capability independently
// only after a matching {ok:true} ACK (or terminal error) so offline/queued pushes remain persisted.
func (s *Service) flushDirtyServerIDs(ctx context.Context, targetIDs []int64, forceTunnel map[int64]bool) error {
	if s == nil || len(targetIDs) == 0 {
		return nil
	}
	want := make(map[int64]struct{}, len(targetIDs))
	for _, sid := range targetIDs {
		if sid > 0 {
			want[sid] = struct{}{}
		}
	}
	return s.flushDirtyEntries(ctx, want, forceTunnel)
}

func (s *Service) flushDirtyEntries(ctx context.Context, want map[int64]struct{}, forceTunnel map[int64]bool) error {
	if s == nil {
		return nil
	}
	if s.dispatcher == nil {
		return ErrDispatcherUnset
	}
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	baseCtx := storage.WithoutTx(ctx)
	entries, err := s.store.listDirtyServerEntries(baseCtx)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if want != nil {
			if _, ok := want[e.ServerID]; !ok {
				continue
			}
		}
		if ferr := s.flushOneDirtyEntry(baseCtx, e, forceTunnel); ferr != nil {
			errs = append(errs, ferr)
		}
	}
	return errors.Join(errs...)
}

// BootstrapServerSession re-pushes forward.sync / tunnel.sync on agent reconnect/cold-boot
// whenever serverID has enabled rules, any tunnels, or a pending dirty_forward_servers marker.
func (s *Service) BootstrapServerSession(ctx context.Context, serverID int64) error {
	if s == nil || s.dispatcher == nil || serverID <= 0 {
		return nil
	}
	baseCtx := storage.WithoutTx(ctx)
	hasRules := false
	if rules, err := s.store.ListEnabledRulesByServer(baseCtx, serverID); err == nil && len(rules) > 0 {
		hasRules = true
	}
	hasAnyTunnel, _ := s.store.HasAnyTunnelOnServer(baseCtx, serverID)
	entry, hasDirty, err := s.store.getDirtyServerEntry(baseCtx, serverID)
	if err != nil {
		return err
	}
	needFwd := hasRules || hasAnyTunnel || (hasDirty && entry.ForwardDirtySeq > 0)
	needTun := hasAnyTunnel || (hasDirty && (entry.TunnelDirtySeq > 0 || entry.NeedsTunnelSync))
	if !needFwd && !needTun {
		return nil
	}
	var dirtyPtr *DirtyServerEntry
	if hasDirty {
		cp := entry
		dirtyPtr = &cp
	}
	_, derr := s.dispatchServerSync(baseCtx, serverID, needFwd, needTun, dirtyPtr)
	if derr != nil && hasDirty && isTerminalDirtySyncErr(derr) {
		s.clearDispatchBindings(serverID)
		_ = s.store.clearDirtyServerIfUnchanged(baseCtx, serverID, entry.UpdatedAt)
	}
	return derr
}

// HydrateDirtyServer enqueues forward.sync / tunnel.sync into the dispatcher for an HTTP/Pull
// agent when serverID has a pending dirty_forward_servers marker, without clearing SQLite dirty.
func (s *Service) HydrateDirtyServer(ctx context.Context, serverID int64) error {
	return s.HydrateServerOutbox(ctx, serverID, false)
}

// HydrateServerOutbox enqueues forward.sync / tunnel.sync into the dispatcher for an HTTP/Pull
// agent when serverID has a pending dirty_forward_servers marker or is undergoing a cold boot,
// without clearing SQLite dirty until confirmed by version-matched forward/tunnel ACKs.
func (s *Service) HydrateServerOutbox(ctx context.Context, serverID int64, coldBoot bool) error {
	if s == nil || s.dispatcher == nil || serverID <= 0 {
		return nil
	}
	baseCtx := storage.WithoutTx(ctx)
	entry, hasDirty, err := s.store.getDirtyServerEntry(baseCtx, serverID)
	if err != nil {
		return err
	}
	if !hasDirty && !coldBoot {
		return nil
	}
	var (
		fwdPayload   AgentForwardSyncPayload
		tunPayload   AgentTunnelSyncPayload
		hasAnyTunnel bool
	)
	if coldBoot {
		fwdPayload, err = s.BuildServerForwardPayload(baseCtx, serverID)
		if err != nil {
			return err
		}
		tunPayload, err = s.BuildServerTunnelPayload(baseCtx, serverID)
		if err != nil {
			return err
		}
		hasAnyTunnel, _ = s.store.HasAnyTunnelOnServer(baseCtx, serverID)
	}
	hasRules := len(fwdPayload.Rules) > 0
	hasActiveTunnels := len(tunPayload.Servers) > 0 || len(tunPayload.Clients) > 0
	needForward := (hasDirty && entry.ForwardDirtySeq > 0) || (coldBoot && (hasRules || hasActiveTunnels || hasAnyTunnel))
	needTunnel := (hasDirty && (entry.TunnelDirtySeq > 0 || entry.NeedsTunnelSync)) || (coldBoot && (hasActiveTunnels || hasAnyTunnel))
	if needForward {
		if !coldBoot {
			fwdPayload, err = s.BuildServerForwardPayload(baseCtx, serverID)
			if err != nil {
				return err
			}
		}
		if hasDirty && entry.ForwardDirtySeq > 0 {
			if err := s.recordForwardDispatch(baseCtx, serverID, fwdPayload.Version, entry.ForwardDirtySeq); err != nil {
				return err
			}
		}
		if _, err := s.dispatcher.DispatchCommand(baseCtx, serverID, MsgForwardSync, fwdPayload); err != nil {
			if hasDirty && isTerminalDirtySyncErr(err) {
				s.clearDispatchBindings(serverID)
				_ = s.store.clearDirtyServerIfUnchanged(baseCtx, serverID, entry.UpdatedAt)
			}
			return err
		}
	}
	if needTunnel {
		if !coldBoot {
			tunPayload, err = s.BuildServerTunnelPayload(baseCtx, serverID)
			if err != nil {
				return err
			}
		}
		if hasDirty && (entry.TunnelDirtySeq > 0 || entry.NeedsTunnelSync) {
			if err := s.recordTunnelDispatch(baseCtx, serverID, tunPayload.Version, entry.TunnelDirtySeq); err != nil {
				return err
			}
		}
		if _, err := s.dispatcher.DispatchCommand(baseCtx, serverID, MsgTunnelSync, tunPayload); err != nil {
			if hasDirty && isTerminalDirtySyncErr(err) {
				s.clearDispatchBindings(serverID)
				_ = s.store.clearDirtyServerIfUnchanged(baseCtx, serverID, entry.UpdatedAt)
			}
			return err
		}
	}
	return nil
}

func (s *Service) trySpawnBG(fn func(ctx context.Context)) bool {
	if s == nil || fn == nil {
		return false
	}
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return false
	}
	s.bgWG.Add(1)
	ctx := s.bgCtx
	s.closeMu.Unlock()
	go func() {
		defer s.bgWG.Done()
		fn(ctx)
	}()
	return true
}

// Close cancels and waits for all background dirty-flush goroutines to exit cleanly.
func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return nil
	}
	s.closed = true
	if s.bgCancel != nil {
		s.bgCancel()
	}
	s.closeMu.Unlock()
	s.bgWG.Wait()
	return nil
}

func (s *Service) scheduleDirtyFlush(ctx context.Context, servers []int64) {
	if len(servers) == 0 || s.dispatcher == nil {
		return
	}
	runAsync := func() {
		s.trySpawnBG(func(bgCtx context.Context) {
			if bgCtx.Err() != nil {
				return
			}
			flushCtx, cancel := context.WithTimeout(bgCtx, 30*time.Second)
			defer cancel()
			_ = s.FlushDirtyServers(flushCtx)
		})
	}
	if storage.OnTxCommit(ctx, runAsync) {
		return
	}
	if storage.TxFromContext(ctx) != nil {
		// Ambient transaction without a commit hook collector: leave persisted in dirty_forward_servers.
		return
	}
	runAsync()
}

// HandleUserPackageDeletedTx disables all enabled forward rules belonging to userPackageID inside
// the caller's transaction, persists dirty server markers, and schedules an async FlushDirtyServers after commit.
func (s *Service) HandleUserPackageDeletedTx(txCtx context.Context, userPackageID int64) ([]int64, int, error) {
	if userPackageID <= 0 {
		return nil, 0, nil
	}
	srvs, count, err := s.store.DisableRulesByUserPackage(txCtx, userPackageID, "package_deleted")
	if err != nil {
		return nil, 0, err
	}
	if len(srvs) > 0 {
		s.scheduleDirtyFlush(txCtx, srvs)
	}
	return srvs, count, nil
}

type packagePolicy struct {
	enabled           bool
	allowSelfForward  bool
	allowedChains     []string
	forwardMultiplier float64
	billLandingNodes  bool
	speedLimitMbps    float64
}

func (s *Service) readPackagePolicyTx(ctx context.Context, packageID int64) (packagePolicy, bool, error) {
	if packageID <= 0 || !s.store.tableExists(ctx, "packages") {
		return packagePolicy{}, false, nil
	}
	pkgCols := s.store.tableColumns(ctx, "packages")
	enabledExpr := "1"
	if pkgCols["enabled"] {
		enabledExpr = "COALESCE(enabled, 1)"
	}
	allowExpr := "0"
	if pkgCols["allow_self_forward"] {
		allowExpr = "COALESCE(allow_self_forward, 0)"
	}
	allowedExpr := "'[]'"
	if pkgCols["allowed_forward_chains_json"] {
		allowedExpr = "COALESCE(allowed_forward_chains_json, '[]')"
	}
	multExpr := "1.0"
	if pkgCols["forward_multiplier"] {
		multExpr = "COALESCE(forward_multiplier, 1.0)"
	}
	billExpr := "0"
	if pkgCols["bill_landing_nodes"] {
		billExpr = "COALESCE(bill_landing_nodes, 0)"
	}
	speedExpr := "0.0"
	if pkgCols["speed_limit_mbps"] {
		speedExpr = "COALESCE(speed_limit_mbps, 0.0)"
	}
	var (
		enInt, allowInt, billInt int
		allowedJSON              string
		pol                      packagePolicy
	)
	qerr := storage.DBTXFromContext(ctx, s.store.db).QueryRowContext(
		ctx,
		`SELECT `+enabledExpr+`, `+allowExpr+`, `+allowedExpr+`, `+multExpr+`, `+billExpr+`, `+speedExpr+` FROM packages WHERE id = ?`,
		packageID,
	).Scan(&enInt, &allowInt, &allowedJSON, &pol.forwardMultiplier, &billInt, &pol.speedLimitMbps)
	if errors.Is(qerr, sql.ErrNoRows) {
		return packagePolicy{}, false, nil
	}
	if qerr != nil {
		if isNoSuchTable(qerr) {
			return packagePolicy{}, false, nil
		}
		return packagePolicy{}, false, qerr
	}
	pol.enabled = enInt != 0
	pol.allowSelfForward = allowInt != 0
	pol.allowedChains = parseAllowedChainsJSON(allowedJSON)
	pol.forwardMultiplier = clampMultiplier(pol.forwardMultiplier)
	pol.billLandingNodes = billInt != 0
	return pol, true, nil
}

// latestRuleRevisionTx reads the highest revision snapshot for ruleID.
func (s *Service) latestRuleRevisionTx(ctx context.Context, db storage.DBTX, ruleID string) (packageID int64, mult float64, billLanding bool, found bool, err error) {
	var billInt int
	qerr := db.QueryRowContext(ctx, `
		SELECT package_id, traffic_multiplier, bill_landing_nodes
		FROM forward_rule_revisions
		WHERE rule_id = ?
		ORDER BY revision DESC
		LIMIT 1`, ruleID).Scan(&packageID, &mult, &billInt)
	if errors.Is(qerr, sql.ErrNoRows) {
		return 0, 1.0, false, false, nil
	}
	if qerr != nil {
		return 0, 1.0, false, false, qerr
	}
	return packageID, clampMultiplier(mult), billInt != 0, true, nil
}

// bumpEnabledUserRuleRevisionsTx advances revision, recomputes speed_limit_bps (honoring user speed_override_mbps),
// and inserts a new immutable forward_rule_revisions snapshot for every enabled rule whose policy drifted.
func (s *Service) bumpEnabledUserRuleRevisionsTx(txCtx context.Context, tx *sql.Tx, rules []RuleRecord, packageID int64, policy packagePolicy, nowStr string) ([]int64, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	hasSpeedOverride := s.store.tableColumns(txCtx, "user_packages")["speed_override_mbps"]
	srvSet := make(map[int64]struct{})
	for _, r := range rules {
		desiredMbps := policy.speedLimitMbps
		if hasSpeedOverride && r.UserPackageID > 0 {
			var override float64
			if err := tx.QueryRowContext(txCtx, `SELECT COALESCE(speed_override_mbps, -1) FROM user_packages WHERE id = ?`, r.UserPackageID).Scan(&override); err == nil && override >= 0 {
				desiredMbps = override
			}
		}
		var desiredSpeedBps int64
		if desiredMbps > 0 {
			desiredSpeedBps = int64(math.Round(desiredMbps * 125000))
		}
		revPkgID, revMult, revBill, revFound, err := s.latestRuleRevisionTx(txCtx, tx, r.ID)
		if err != nil {
			return nil, err
		}
		if revFound &&
			revPkgID == packageID &&
			math.Abs(revMult-policy.forwardMultiplier) <= 1e-9 &&
			revBill == policy.billLandingNodes &&
			r.SpeedLimitBps == desiredSpeedBps {
			continue
		}
		nextRev, err := s.store.nextRuleRevisionTx(txCtx, tx, r.ID, r.Revision)
		if err != nil {
			return nil, err
		}
		r.Revision = nextRev
		r.SpeedLimitBps = desiredSpeedBps
		if _, err := tx.ExecContext(txCtx, `
			UPDATE forward_rules
			SET revision = ?, speed_limit_bps = ?, updated_at = ?
			WHERE id = ?`, nextRev, desiredSpeedBps, nowStr, r.ID); err != nil {
			return nil, err
		}
		if err := s.store.recordRuleRevisionTx(txCtx, tx, r, nowStr); err != nil {
			return nil, err
		}
		if r.ServerID > 0 {
			srvSet[r.ServerID] = struct{}{}
		}
	}
	out := make([]int64, 0, len(srvSet))
	for sid := range srvSet {
		out = append(out, sid)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// HandleUserPackageStateTx reconciles or disables forward rules for userPackageID inside the caller's
// transaction upon lifecycle state changes, persists dirty markers, and schedules FlushDirtyServers after commit.
func (s *Service) HandleUserPackageStateTx(txCtx context.Context, userPackageID, packageID int64, status string) ([]int64, int, error) {
	if userPackageID <= 0 {
		return nil, 0, nil
	}
	norm := strings.ToLower(strings.TrimSpace(status))
	if norm == "active" {
		return nil, 0, nil
	}
	if norm == "degraded" {
		policy, found, err := s.readPackagePolicyTx(txCtx, packageID)
		if err != nil {
			return nil, 0, err
		}
		if !found || !policy.enabled || !policy.allowSelfForward {
			srvs, count, derr := s.store.DisableRulesByUserPackage(txCtx, userPackageID, "degraded_no_self_forward")
			if derr != nil {
				return nil, 0, derr
			}
			if len(srvs) > 0 {
				s.scheduleDirtyFlush(txCtx, srvs)
			}
			return srvs, count, nil
		}
		var (
			srvs  []int64
			count int
		)
		err = s.store.withTx(txCtx, func(tx *sql.Tx) error {
			innerCtx := storage.WithTx(txCtx, tx)
			rows, err := tx.QueryContext(innerCtx, `
				SELECT `+ruleSelectCols+`
				FROM forward_rules
				WHERE user_package_id = ? AND (owner_username != '' OR user_package_id > 0) AND enabled = 1`, userPackageID)
			if err != nil {
				return err
			}
			var (
				toDisable []RuleRecord
				toKeep    []RuleRecord
			)
			for rows.Next() {
				r, serr := scanRule(rows)
				if serr != nil {
					_ = rows.Close()
					return serr
				}
				if len(policy.allowedChains) > 0 && !isChainIDAllowed(r.ChainID, policy.allowedChains) {
					toDisable = append(toDisable, r)
				} else {
					toKeep = append(toKeep, r)
				}
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return err
			}
			_ = rows.Close()
			nowStr := formatSQLiteTime(s.now())
			srvSet := make(map[int64]struct{})
			for _, r := range toDisable {
				res, err := tx.ExecContext(innerCtx, `
					UPDATE forward_rules
					SET enabled = 0, status_reason = 'package_policy_revoked', updated_at = ?
					WHERE id = ? AND enabled = 1`, nowStr, r.ID)
				if err != nil {
					return err
				}
				if aff, _ := res.RowsAffected(); aff > 0 {
					count++
					if r.ServerID > 0 {
						srvSet[r.ServerID] = struct{}{}
					}
				}
			}
			bumpedSrvs, berr := s.bumpEnabledUserRuleRevisionsTx(innerCtx, tx, toKeep, packageID, policy, nowStr)
			if berr != nil {
				return berr
			}
			for _, sid := range bumpedSrvs {
				srvSet[sid] = struct{}{}
			}
			for sid := range srvSet {
				srvs = append(srvs, sid)
			}
			sort.Slice(srvs, func(i, j int) bool { return srvs[i] < srvs[j] })
			if len(srvs) > 0 {
				return markServersDirtyTx(innerCtx, tx, srvs, "package_degraded")
			}
			return nil
		})
		if err != nil {
			return nil, 0, err
		}
		if len(srvs) > 0 {
			s.scheduleDirtyFlush(txCtx, srvs)
		}
		return srvs, count, nil
	}
	reason := defaultStr(norm, "package_inactive")
	srvs, count, err := s.store.DisableRulesByUserPackage(txCtx, userPackageID, reason)
	if err != nil {
		return nil, 0, err
	}
	if len(srvs) > 0 {
		s.scheduleDirtyFlush(txCtx, srvs)
	}
	return srvs, count, nil
}

// ReconcileUserPackageLimitsTx reconciles speed_limit_bps and rule revisions for enabled user
// self-forward rules belonging to userPackageID inside the caller's transaction, persists dirty
// server markers, and schedules an async flush after commit.
func (s *Service) ReconcileUserPackageLimitsTx(txCtx context.Context, userPackageID, packageID int64) ([]int64, error) {
	if userPackageID <= 0 {
		return nil, nil
	}
	var srvs []int64
	err := s.store.withTx(txCtx, func(tx *sql.Tx) error {
		innerCtx := storage.WithTx(txCtx, tx)
		rows, err := tx.QueryContext(innerCtx, `
			SELECT `+ruleSelectCols+`
			FROM forward_rules
			WHERE user_package_id = ? AND (owner_username != '' OR user_package_id > 0) AND enabled = 1`, userPackageID)
		if err != nil {
			return err
		}
		var rules []RuleRecord
		for rows.Next() {
			r, serr := scanRule(rows)
			if serr != nil {
				_ = rows.Close()
				return serr
			}
			rules = append(rules, r)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		if len(rules) == 0 {
			return nil
		}
		policy, found, err := s.readPackagePolicyTx(innerCtx, packageID)
		if err != nil {
			return err
		}
		if !found {
			policy = packagePolicy{enabled: true, forwardMultiplier: 1.0}
		}
		nowStr := formatSQLiteTime(s.now())
		bumpedSrvs, berr := s.bumpEnabledUserRuleRevisionsTx(innerCtx, tx, rules, packageID, policy, nowStr)
		if berr != nil {
			return berr
		}
		srvs = bumpedSrvs
		if len(srvs) > 0 {
			return markServersDirtyTx(innerCtx, tx, srvs, "user_package_limits_changed")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(srvs) > 0 {
		s.scheduleDirtyFlush(txCtx, srvs)
	}
	return srvs, nil
}

// ReconcilePackageByID loads current package policy (enabled, allow_self_forward, allowed_forward_chains_json,
// forward_multiplier, bill_landing_nodes, speed_limit_mbps) from SQLite and reconciles all existing user rules.
func (s *Service) ReconcilePackageByID(ctx context.Context, packageID int64) (int, error) {
	if packageID <= 0 {
		return 0, nil
	}
	policy, found, err := s.readPackagePolicyTx(ctx, packageID)
	if err != nil || !found {
		return 0, err
	}
	return s.reconcilePackageWithPolicy(ctx, packageID, policy)
}

// ReconcilePackageAuthorization disables enabled user forward rules belonging to packageID
// that are no longer authorized under packages.enabled / allowSelfForward / allowedChains,
// advances revisions for remaining enabled rules whose policy changed, persists dirty markers
// in the same transaction, and schedules an async flush after commit.
func (s *Service) ReconcilePackageAuthorization(ctx context.Context, packageID int64, allowSelfForward bool, allowedChains []string) (int, error) {
	if packageID <= 0 {
		return 0, nil
	}
	policy, found, err := s.readPackagePolicyTx(ctx, packageID)
	if err != nil {
		return 0, err
	}
	if !found {
		policy = packagePolicy{enabled: true, forwardMultiplier: 1.0}
	}
	policy.allowSelfForward = policy.enabled && allowSelfForward
	policy.allowedChains = allowedChains
	return s.reconcilePackageWithPolicy(ctx, packageID, policy)
}

func (s *Service) reconcilePackageWithPolicy(ctx context.Context, packageID int64, policy packagePolicy) (int, error) {
	allowSelfForward := policy.enabled && policy.allowSelfForward
	var (
		disabled  int
		serverIDs []int64
	)
	err := s.store.withTx(ctx, func(tx *sql.Tx) error {
		txCtx := storage.WithTx(ctx, tx)
		rows, err := tx.QueryContext(txCtx, `
			SELECT `+ruleSelectColsAliased+`
			FROM forward_rules fr
			JOIN user_packages up ON up.id = fr.user_package_id
			WHERE up.package_id = ? AND (fr.owner_username != '' OR fr.user_package_id > 0) AND fr.enabled = 1`, packageID)
		if err != nil {
			if isNoSuchTable(err) {
				return nil
			}
			return err
		}
		var (
			toDisable []RuleRecord
			toKeep    []RuleRecord
		)
		for rows.Next() {
			r, serr := scanRule(rows)
			if serr != nil {
				_ = rows.Close()
				return serr
			}
			if !allowSelfForward || !isChainIDAllowed(r.ChainID, policy.allowedChains) {
				toDisable = append(toDisable, r)
			} else {
				toKeep = append(toKeep, r)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()

		nowStr := formatSQLiteTime(s.now())
		serverSet := make(map[int64]struct{})
		for _, r := range toDisable {
			res, err := tx.ExecContext(txCtx, `
				UPDATE forward_rules
				SET enabled = 0, status_reason = 'package_policy_revoked', updated_at = ?
				WHERE id = ? AND enabled = 1`, nowStr, r.ID)
			if err != nil {
				return err
			}
			if aff, _ := res.RowsAffected(); aff > 0 {
				disabled++
				if r.ServerID > 0 {
					serverSet[r.ServerID] = struct{}{}
				}
			}
		}
		bumpedSrvs, berr := s.bumpEnabledUserRuleRevisionsTx(txCtx, tx, toKeep, packageID, policy, nowStr)
		if berr != nil {
			return berr
		}
		for _, sid := range bumpedSrvs {
			serverSet[sid] = struct{}{}
		}
		for sid := range serverSet {
			serverIDs = append(serverIDs, sid)
		}
		sort.Slice(serverIDs, func(i, j int) bool { return serverIDs[i] < serverIDs[j] })
		if len(serverIDs) > 0 {
			reason := "package_policy_updated"
			if disabled > 0 {
				reason = "package_policy_revoked"
			}
			return markServersDirtyTx(txCtx, tx, serverIDs, reason)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if len(serverIDs) > 0 {
		if storage.TxFromContext(ctx) != nil {
			s.scheduleDirtyFlush(ctx, serverIDs)
		} else {
			_ = s.flushDirtyServerIDs(ctx, serverIDs, nil)
		}
	}
	return disabled, nil
}

// --- Traffic delta ingestion & multiplier-based quota deduction ---

// IngestForwardDeltas processes stats.report forward_deltas:
//  1. Resolves authoritative historical attribution from forward_rule_revisions when d.Revision > 0 (C3-04 / T-06).
//  2. Updates forward_rules cumulative traffic counters and records 8-dimensional hop attribution.
//  3. Multiplies user self-forward traffic by the authoritative multiplier, deducts quota, and gracefully
//     handles physically deleted user packages without aborting the stats batch (C3-05 / T-07).
func (s *Service) IngestForwardDeltas(ctx context.Context, serverID int64, deltas []ForwardDelta) (DeltaIngestReport, error) {
	var rep DeltaIngestReport
	resyncSet := make(map[int64]struct{})
	disabledPkgs := make(map[int64]struct{})
	deletedPkgs := make(map[int64]struct{})

	for _, d := range deltas {
		if strings.TrimSpace(d.RuleID) == "" {
			continue
		}
		if d.UpBytes < 0 {
			d.UpBytes = 0
		}
		if d.DownBytes < 0 {
			d.DownBytes = 0
		}

		// Look up current rule row and immutable historical revision snapshot (if provided).
		existing, rerr := s.store.GetRule(ctx, d.RuleID)
		if rerr != nil && !errors.Is(rerr, ErrNotFound) {
			return rep, rerr
		}
		var revRec *RuleRevisionRecord
		if d.Revision > 0 {
			rr, rverr := s.store.GetRuleRevision(ctx, d.RuleID, d.Revision)
			if rverr != nil && !errors.Is(rverr, ErrNotFound) {
				return rep, rverr
			}
			revRec = rr
		}

		chainID := d.ChainID
		hopIdx := d.HopIndex
		userPkgID := d.UserPackageID
		owner := ""
		hopServerID := serverID
		hasRevSnapshot := false
		quarantined := false
		mult := 1.0
		billLanding := false

		if d.Revision > 0 {
			if revRec != nil {
				// Authoritative historical attribution: never overwrite with latest existing.UserPackageID or client-supplied d.UserPackageID.
				hasRevSnapshot = true
				chainID = revRec.ChainID
				hopIdx = revRec.HopIndex
				userPkgID = revRec.UserPackageID
				owner = revRec.OwnerUsername
				if revRec.ServerID > 0 {
					hopServerID = revRec.ServerID
				}
				mult = clampMultiplier(revRec.TrafficMultiplier)
				billLanding = revRec.BillLandingNodes
			} else {
				// C4-03: Unknown positive revision quarantine. Never fall back to current rule's package
				// or client-supplied d.UserPackageID; record raw physical bytes only with zero billed delta.
				quarantined = true
				userPkgID = 0
				owner = ""
				if existing != nil {
					if chainID == "" {
						chainID = existing.ChainID
					}
					hopIdx = existing.HopIndex
					if existing.ServerID > 0 {
						hopServerID = existing.ServerID
					}
				}
				logger.Warn("Forward delta with unknown positive revision quarantined",
					"rule_id", d.RuleID,
					"revision", d.Revision,
					"server_id", serverID,
					"reported_user_package_id", d.UserPackageID,
					"up_bytes", d.UpBytes,
					"down_bytes", d.DownBytes,
				)
			}
		} else if existing != nil {
			// Legacy compatibility path (d.Revision == 0): settle under current rule attribution.
			if chainID == "" {
				chainID = existing.ChainID
			}
			hopIdx = existing.HopIndex
			if existing.UserPackageID > 0 {
				userPkgID = existing.UserPackageID
			}
			owner = existing.OwnerUsername
			if existing.ServerID > 0 {
				hopServerID = existing.ServerID
			}
		}

		pkgDeleted := false
		shouldBill := !quarantined
		if !quarantined && userPkgID > 0 {
			if hasRevSnapshot {
				shouldBill = hopIdx == 0 || billLanding
			} else {
				if s.billing != nil {
					m, merr := s.billing.GetForwardMultiplier(ctx, userPkgID)
					if merr != nil {
						if isNotFoundErr(merr) {
							pkgDeleted = true
						} else {
							return rep, merr
						}
					} else {
						mult = clampMultiplier(m)
					}
				}
				shouldBill = hopIdx == 0
				if !pkgDeleted && hopIdx > 0 && s.billing != nil {
					if lp, ok := s.billing.(LandingHopBillingPolicy); ok {
						bl, lerr := lp.ShouldBillLandingHop(ctx, userPkgID)
						if lerr != nil {
							if isNotFoundErr(lerr) {
								pkgDeleted = true
							} else {
								return rep, lerr
							}
						} else {
							shouldBill = bl
						}
					}
				}
			}
		}

		// P1-04: Compute effectiveBilled consistently according to BillLandingNodes BEFORE
		// updating rule counters, 8D ledger (with BilledKnown: true), and billing deduction.
		effectiveBilled := int64(0)
		if shouldBill {
			effectiveBilled = int64(math.Round(float64(d.UpBytes+d.DownBytes) * mult))
		}

		if _, err := s.store.ApplyForwardDelta(ctx, d, effectiveBilled); err != nil {
			return rep, err
		}
		rep.Processed++

		if s.ledger != nil {
			if lerr := s.ledger.RecordForwardTraffic(ctx, ForwardLedgerEntry{
				RuleID:         d.RuleID,
				ForwardChainID: chainID,
				HopIndex:       hopIdx,
				HopServerID:    hopServerID,
				OwnerUsername:  owner,
				UserPackageID:  userPkgID,
				UpBytes:        d.UpBytes,
				DownBytes:      d.DownBytes,
				BilledBytes:    effectiveBilled,
				BilledKnown:    true,
				ClientIPs:      d.ClientIPs,
				RecordedAt:     s.now(),
			}); lerr != nil {
				return rep, lerr
			}
		}

		if userPkgID > 0 && s.billing != nil && shouldBill && !pkgDeleted {
			var expectedPkgID int64
			if revRec != nil && revRec.PackageID > 0 {
				expectedPkgID = revRec.PackageID
			}
			bres, err := s.billing.DeductForwardTraffic(ctx, ForwardBillingDeduction{
				UserPackageID:     userPkgID,
				ExpectedPackageID: expectedPkgID,
				UpBytes:           d.UpBytes,
				DownBytes:         d.DownBytes,
				BilledBytes:       effectiveBilled,
			})
			if err != nil {
				if isNotFoundErr(err) {
					pkgDeleted = true
				} else {
					return rep, err
				}
			} else if bres.Exhausted || bres.Expired {
				if _, already := disabledPkgs[userPkgID]; !already {
					disabledPkgs[userPkgID] = struct{}{}
					reason := defaultStr(bres.Reason, "quota_exhausted")
					srvs, count, derr := s.store.DisableRulesByUserPackage(ctx, userPkgID, reason)
					if derr != nil {
						return rep, derr
					}
					rep.DisabledRules += count
					for _, sid := range srvs {
						resyncSet[sid] = struct{}{}
					}
				}
			}
		}

		// C3-05 / T-07: If historical user_package_id was physically deleted, disable any lingering enabled rules
		// and mark affected servers dirty for cleanup re-sync instead of returning HTTP 500.
		if pkgDeleted && userPkgID > 0 {
			if _, already := deletedPkgs[userPkgID]; !already {
				deletedPkgs[userPkgID] = struct{}{}
				srvs, count, derr := s.store.DisableRulesByUserPackage(ctx, userPkgID, "package_deleted")
				if derr != nil {
					return rep, derr
				}
				rep.DisabledRules += count
				for _, sid := range srvs {
					resyncSet[sid] = struct{}{}
				}
				if count == 0 && existing != nil && existing.UserPackageID == userPkgID && serverID > 0 {
					if merr := s.store.MarkServersDirty(ctx, []int64{serverID}, "package_deleted"); merr != nil {
						return rep, merr
					}
					resyncSet[serverID] = struct{}{}
				}
			}
		}
	}

	if len(resyncSet) > 0 {
		srvs := make([]int64, 0, len(resyncSet))
		for sid := range resyncSet {
			srvs = append(srvs, sid)
		}
		sort.Slice(srvs, func(i, j int) bool { return srvs[i] < srvs[j] })
		if s.dispatcher != nil {
			// CA1-R05: Never block stats.report_ack synchronously on slow/offline servers.
			s.scheduleDirtyFlush(ctx, srvs)
		}
		rep.ResyncedSrvs = srvs
	}
	return rep, nil
}

// --- User self-forward (/my-forward) ---

func (s *Service) resolveChainEntryHost(ctx context.Context, chain *ChainRecord) string {
	if chain == nil {
		return ""
	}
	servers, _ := s.store.ListServersMeta(ctx)
	srvMap := make(map[int64]ServerMeta, len(servers))
	for _, srv := range servers {
		srvMap[srv.ID] = srv
	}
	for _, n := range chain.Nodes {
		if n.Type == NodeEntryServer && n.ServerID > 0 {
			if srv, ok := srvMap[n.ServerID]; ok {
				return srv.Host
			}
		}
	}
	return ""
}

func (s *Service) resolveChainEntryServerID(chain *ChainRecord) int64 {
	if chain == nil {
		return 0
	}
	for _, n := range chain.Nodes {
		if n.Type == NodeEntryServer && n.ServerID > 0 {
			return n.ServerID
		}
	}
	return 0
}

// GetUserQuota returns eligible packages, usage counts, multiplier badges, and authorized entry chains.
func (s *Service) GetUserQuota(ctx context.Context, username string) (*UserQuotaResponse, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, ErrForbidden
	}
	pkgs, err := s.quotaReader.GetUserForwardPackages(ctx, username)
	if err != nil {
		return nil, err
	}
	chains, err := s.store.ListAuthorizedSelfForwardChains(ctx)
	if err != nil {
		return nil, err
	}
	servers, _ := s.store.ListServersMeta(ctx)
	srvMap := make(map[int64]ServerMeta, len(servers))
	for _, srv := range servers {
		srvMap[srv.ID] = srv
	}
	activeSelfPkgs := make([]*UserForwardPackageQuota, 0, len(pkgs))
	for i := range pkgs {
		p := &pkgs[i]
		if (p.Status == "active" || p.Status == "degraded") && p.AllowSelfForward {
			activeSelfPkgs = append(activeSelfPkgs, p)
		}
	}
	authChains := make([]AuthorizedEntryChain, 0, len(chains))
	for _, c := range chains {
		entryID := s.resolveChainEntryServerID(&c)
		if entryID <= 0 {
			continue
		}
		allowed := false
		for _, pkg := range activeSelfPkgs {
			if IsChainAuthorizedForPackage(pkg, &c) {
				allowed = true
				break
			}
		}
		if !allowed {
			continue
		}
		entryHost := srvMap[entryID].Host
		authChains = append(authChains, AuthorizedEntryChain{
			ID:            c.ID,
			Name:          c.Name,
			EntryDomain:   c.EntryDomain,
			EntryHost:     defaultStr(c.EntryDomain, entryHost),
			EntryServerID: entryID,
			RealIPMode:    defaultStr(c.RealIPMode, RealIPNone),
			UOAEnabled:    c.UOAEnabled,
			StickyIP:      c.StickyIP,
		})
	}
	return &UserQuotaResponse{
		Packages:         pkgs,
		AuthorizedChains: authChains,
	}, nil
}

// ListUserRules lists only rules owned by username.
func (s *Service) ListUserRules(ctx context.Context, username string) ([]RuleRecord, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, ErrForbidden
	}
	return s.ListRules(ctx, "", username, 0)
}

func (s *Service) validateUserPackageQuota(ctx context.Context, username string, userPkgID int64, checkLimit bool, excludeRuleID ...string) (*UserForwardPackageQuota, error) {
	pkgs, err := s.quotaReader.GetUserForwardPackages(ctx, username)
	if err != nil {
		return nil, err
	}
	var chosen *UserForwardPackageQuota
	for i := range pkgs {
		if pkgs[i].UserPackageID == userPkgID {
			chosen = &pkgs[i]
			break
		}
	}
	if chosen == nil {
		return nil, fmt.Errorf("%w: package instance not found for user", ErrForbidden)
	}
	if chosen.Status != "active" && chosen.Status != "degraded" {
		return nil, fmt.Errorf("%w: package status is %s", ErrPackageInactive, chosen.Status)
	}
	if !chosen.AllowSelfForward {
		return nil, fmt.Errorf("%w: package does not allow self-service forwarding", ErrForbidden)
	}
	if checkLimit && chosen.MaxForwardRules > 0 {
		used := chosen.UsedForwardRules
		if len(excludeRuleID) > 0 && excludeRuleID[0] != "" {
			cnt, cerr := s.store.CountUserRulesExcluding(ctx, username, userPkgID, excludeRuleID[0])
			if cerr != nil {
				return nil, cerr
			}
			used = cnt
		}
		if used >= chosen.MaxForwardRules {
			return nil, fmt.Errorf("%w: reached max_forward_rules limit (%d/%d)", ErrQuotaExceeded, used, chosen.MaxForwardRules)
		}
	}
	return chosen, nil
}

func (s *Service) validateUserRulePorts(ctx context.Context, serverID int64, proto string, listenPort, portEnd, targetPort, targetPortEnd int, excludeRuleID string) (int, int, int, int, error) {
	if targetPort < 1 || targetPort > 65535 {
		return 0, 0, 0, 0, fmt.Errorf("%w: target_port must be 1..65535", ErrInvalidInput)
	}
	if targetPortEnd != 0 && (targetPortEnd < targetPort || targetPortEnd > 65535) {
		return 0, 0, 0, 0, fmt.Errorf("%w: invalid target_port_end", ErrInvalidInput)
	}
	span := 1
	if targetPortEnd > targetPort {
		span = targetPortEnd - targetPort + 1
	}

	if listenPort == 0 {
		allocated, err := s.store.AllocateFreePort(ctx, serverID, span, proto, DefaultAllocPortStart, DefaultAllocPortEnd, nil)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		listenPort = allocated
		if span > 1 {
			portEnd = allocated + span - 1
		} else {
			portEnd = 0
		}
		return listenPort, portEnd, targetPort, targetPortEnd, nil
	}
	if listenPort < 1 || listenPort > 65535 {
		return 0, 0, 0, 0, fmt.Errorf("%w: listen_port must be 1..65535", ErrInvalidInput)
	}
	if portEnd != 0 && (portEnd < listenPort || portEnd > 65535) {
		return 0, 0, 0, 0, fmt.Errorf("%w: invalid port_end", ErrInvalidInput)
	}
	lSpan := 1
	if portEnd > listenPort {
		lSpan = portEnd - listenPort + 1
	}
	if lSpan != span {
		return 0, 0, 0, 0, fmt.Errorf("%w: listen port range length (%d) must match target port range length (%d)", ErrInvalidInput, lSpan, span)
	}
	occ, err := s.store.ListOccupiedPorts(ctx, serverID, "", excludeRuleID)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	lEnd := maxInt(listenPort, portEnd)
	for _, o := range occ {
		if protocolsOverlap(proto, o.Protocol) && rangesOverlap(listenPort, lEnd, o.Start, o.End) {
			return 0, 0, 0, 0, fmt.Errorf("%w: port range %d-%d conflicts with %s", ErrConflict, listenPort, lEnd, o.Source)
		}
	}
	return listenPort, portEnd, targetPort, targetPortEnd, nil
}

// CreateUserRule creates a self-service forward rule under strict quota, SSRF, and entry-chain authorization checks.
func (s *Service) CreateUserRule(ctx context.Context, username string, req UserRuleUpsertRequest) (*RuleRecord, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, ErrForbidden
	}
	proto := strings.ToLower(strings.TrimSpace(defaultStr(req.Protocol, ProtoBoth)))
	if !isValidProtocol(proto) {
		return nil, fmt.Errorf("%w: invalid protocol %q", ErrInvalidInput, proto)
	}
	if err := ValidateUserTargetHost(ctx, req.TargetHost, req.TargetPort, req.TargetPortEnd, s.ssrfPolicy); err != nil {
		return nil, err
	}

	s.userRuleMu.Lock()
	defer s.userRuleMu.Unlock()

	var (
		created       *RuleRecord
		entryServerID int64
	)
	err := s.store.withTx(ctx, func(tx *sql.Tx) error {
		txCtx := storage.WithTx(ctx, tx)
		pkg, err := s.validateUserPackageQuota(txCtx, username, req.UserPackageID, true)
		if err != nil {
			return err
		}
		chain, err := s.store.GetChain(txCtx, strings.TrimSpace(req.ChainID))
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return fmt.Errorf("%w: entry chain not found", ErrInvalidInput)
			}
			return err
		}
		if !IsChainAuthorizedForPackage(pkg, chain) {
			return fmt.Errorf("%w: selected entry chain is not authorized for user package self-forwarding", ErrForbidden)
		}
		entryServerID = s.resolveChainEntryServerID(chain)
		if entryServerID <= 0 {
			return fmt.Errorf("%w: entry chain has no entry server", ErrInvalidInput)
		}
		lPort, lEnd, tPort, tEnd, err := s.validateUserRulePorts(txCtx, entryServerID, proto, req.ListenPort, req.PortEnd, req.TargetPort, req.TargetPortEnd, "")
		if err != nil {
			return err
		}

		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		var speedBps int64
		if pkg.SpeedLimitMbps > 0 {
			speedBps = int64(math.Round(pkg.SpeedLimitMbps * 125000))
		}
		proxyProto := ""
		switch chain.RealIPMode {
		case RealIPProxyV1:
			proxyProto = "v1"
		case RealIPProxyV2:
			proxyProto = "v2"
		}

		rule := RuleRecord{
			ID:            "urule-" + uuid.NewString()[:10],
			ChainID:       chain.ID,
			HopIndex:      0,
			ServerID:      entryServerID,
			OwnerUsername: username,
			UserPackageID: pkg.UserPackageID,
			ListenAddr:    "0.0.0.0",
			ListenPort:    lPort,
			PortEnd:       lEnd,
			TargetHost:    strings.TrimSpace(req.TargetHost),
			Targets:       []string{strings.TrimSpace(req.TargetHost)},
			TargetPort:    tPort,
			TargetPortEnd: tEnd,
			Protocol:      proto,
			SpeedLimitBps: speedBps,
			ProxyProtocol: proxyProto,
			RealIPMode:    defaultStr(chain.RealIPMode, RealIPNone),
			UOAEnabled:    chain.UOAEnabled,
			StickyIP:      chain.StickyIP,
			StickyTTLSec:  defaultInt(chain.StickyTTLSec, 300),
			Enabled:       enabled,
			Remark:        strings.TrimSpace(req.Remark),
		}
		if err := s.store.CreateRule(txCtx, rule); err != nil {
			return err
		}
		created, err = s.store.GetRule(txCtx, rule.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if s.dispatcher != nil {
		_ = s.flushDirtyServerIDs(ctx, []int64{entryServerID}, nil)
	}
	return created, nil
}

// UpdateUserRule enforces strict IDOR ownership validation, persists cross-package migrations,
// and re-validates target package ownership, chain authorization, and max_forward_rules quota
// atomically under userRuleMu + SQLite transaction (P0-02).
func (s *Service) UpdateUserRule(ctx context.Context, username, ruleID string, req UserRuleUpsertRequest) (*RuleRecord, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, ErrForbidden
	}

	s.userRuleMu.Lock()
	defer s.userRuleMu.Unlock()

	var (
		updated       *RuleRecord
		entryServerID int64
		oldServerID   int64
	)
	err := s.store.withTx(ctx, func(tx *sql.Tx) error {
		txCtx := storage.WithTx(ctx, tx)
		existing, err := s.store.GetRule(txCtx, ruleID)
		if err != nil {
			return err
		}
		if existing.OwnerUsername == "" || existing.OwnerUsername != username {
			return fmt.Errorf("%w: cannot modify rule owned by another user", ErrForbidden)
		}
		targetPkgID := existing.UserPackageID
		if req.UserPackageID > 0 {
			targetPkgID = req.UserPackageID
		}
		migratingPkg := targetPkgID != existing.UserPackageID
		wasCounted, err := s.store.IsActiveUserRule(txCtx, existing.ID)
		if err != nil {
			return err
		}
		willBeEnabled := existing.Enabled
		if req.Enabled != nil {
			willBeEnabled = *req.Enabled
		}
		// R4-05: Guard against bypass via re-enabling a disabled rule or migrating an
		// inactive-chain rule back onto an authorized chain while already at quota.
		needQuotaCheck := migratingPkg || (willBeEnabled && !wasCounted)
		pkg, err := s.validateUserPackageQuota(txCtx, username, targetPkgID, needQuotaCheck, existing.ID)
		if err != nil {
			return err
		}
		targetChainID := existing.ChainID
		if strings.TrimSpace(req.ChainID) != "" {
			targetChainID = strings.TrimSpace(req.ChainID)
		}
		chain, err := s.store.GetChain(txCtx, targetChainID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return fmt.Errorf("%w: entry chain not found", ErrInvalidInput)
			}
			return err
		}
		if !IsChainAuthorizedForPackage(pkg, chain) {
			return fmt.Errorf("%w: selected entry chain is not authorized for user package self-forwarding", ErrForbidden)
		}
		entryServerID = s.resolveChainEntryServerID(chain)
		if entryServerID <= 0 {
			return fmt.Errorf("%w: entry chain has no entry server", ErrInvalidInput)
		}
		oldServerID = existing.ServerID

		proto := strings.ToLower(strings.TrimSpace(defaultStr(req.Protocol, existing.Protocol)))
		if !isValidProtocol(proto) {
			return fmt.Errorf("%w: invalid protocol %q", ErrInvalidInput, proto)
		}
		targetHost := defaultStr(req.TargetHost, existing.TargetHost)
		targetPort := req.TargetPort
		if targetPort == 0 {
			targetPort = existing.TargetPort
		}
		targetPortEnd := req.TargetPortEnd
		if err := ValidateUserTargetHost(txCtx, targetHost, targetPort, targetPortEnd, s.ssrfPolicy); err != nil {
			return err
		}
		listenPort := req.ListenPort
		if listenPort == 0 {
			listenPort = existing.ListenPort
		}
		portEnd := req.PortEnd
		if portEnd == 0 && req.ListenPort == 0 {
			portEnd = existing.PortEnd
		}
		lPort, lEnd, tPort, tEnd, err := s.validateUserRulePorts(txCtx, entryServerID, proto, listenPort, portEnd, targetPort, targetPortEnd, existing.ID)
		if err != nil {
			return err
		}

		existing.ChainID = chain.ID
		existing.UserPackageID = pkg.UserPackageID
		existing.ServerID = entryServerID
		existing.Protocol = proto
		existing.ListenPort = lPort
		existing.PortEnd = lEnd
		existing.TargetHost = targetHost
		existing.Targets = []string{targetHost}
		existing.TargetPort = tPort
		existing.TargetPortEnd = tEnd
		existing.RealIPMode = defaultStr(chain.RealIPMode, RealIPNone)
		existing.UOAEnabled = chain.UOAEnabled
		existing.StickyIP = chain.StickyIP
		existing.StickyTTLSec = defaultInt(chain.StickyTTLSec, 300)
		switch chain.RealIPMode {
		case RealIPProxyV1:
			existing.ProxyProtocol = "v1"
		case RealIPProxyV2:
			existing.ProxyProtocol = "v2"
		default:
			existing.ProxyProtocol = ""
		}
		if pkg.SpeedLimitMbps > 0 {
			existing.SpeedLimitBps = int64(math.Round(pkg.SpeedLimitMbps * 125000))
		} else {
			existing.SpeedLimitBps = 0
		}
		if req.Enabled != nil {
			existing.Enabled = *req.Enabled
			if existing.Enabled {
				existing.StatusReason = ""
			}
		}
		if req.Remark != "" {
			existing.Remark = strings.TrimSpace(req.Remark)
		}
		if err := s.store.UpdateRule(txCtx, *existing); err != nil {
			return err
		}
		updated, err = s.store.GetRule(txCtx, existing.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if s.dispatcher != nil {
		srvs := []int64{entryServerID}
		if oldServerID > 0 && oldServerID != entryServerID {
			srvs = append(srvs, oldServerID)
		}
		_ = s.flushDirtyServerIDs(ctx, srvs, nil)
	}
	return updated, nil
}

// DeleteUserRule enforces strict IDOR ownership validation before removing a user rule.
func (s *Service) DeleteUserRule(ctx context.Context, username, ruleID string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return ErrForbidden
	}
	existing, err := s.store.GetRule(ctx, ruleID)
	if err != nil {
		return err
	}
	if existing.OwnerUsername == "" || existing.OwnerUsername != username {
		return fmt.Errorf("%w: cannot delete rule owned by another user", ErrForbidden)
	}
	if err := s.store.DeleteRule(ctx, ruleID); err != nil {
		return err
	}
	if s.dispatcher != nil {
		_ = s.flushDirtyServerIDs(ctx, []int64{existing.ServerID}, nil)
	}
	return nil
}
