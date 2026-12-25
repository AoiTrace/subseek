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

	statusMu          sync.RWMutex
	activeEngines     map[int64]string                    // serverID -> nftables|iptables|relay
	lastForwardStatus map[int64]AgentForwardStatusPayload // serverID -> latest forward.status payload
	hadTunnels        map[int64]bool                      // serverID -> whether last tunnel.sync pushed >= 1 active tunnel
}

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
		activeEngines:     make(map[int64]string),
		lastForwardStatus: make(map[int64]AgentForwardStatusPayload),
		hadTunnels:        make(map[int64]bool),
	}
	s.versionCounter.Store(nowFn().UnixMilli())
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

// HandleForwardStatus records the active forwarding engine and per-rule runtime status
// (including degraded rollback failures) reported by an agent via forward.status.
func (s *Service) HandleForwardStatus(serverID int64, status AgentForwardStatusPayload) {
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
	if s.dispatcher != nil {
		for _, sid := range affected {
			_ = s.syncServer(ctx, sid, tunnelServerSet[sid])
		}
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

// SyncServer pushes forward.sync and tunnel.sync (including empty teardown snapshots when
// previously active tunnels on serverID were removed or disabled).
func (s *Service) SyncServer(ctx context.Context, serverID int64) error {
	return s.syncServer(ctx, serverID, false)
}

func (s *Service) getHadTunnels(serverID int64) bool {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return s.hadTunnels[serverID]
}

func (s *Service) setHadTunnels(serverID int64, active bool) {
	s.statusMu.Lock()
	if active {
		s.hadTunnels[serverID] = true
	} else {
		delete(s.hadTunnels, serverID)
	}
	s.statusMu.Unlock()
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
	fwdPayload, err := s.BuildServerForwardPayload(ctx, serverID)
	if err != nil {
		return nil, err
	}
	var fwdStatus *AgentForwardStatusPayload
	rawResp, reqErr := s.dispatcher.RequestCommand(ctx, serverID, MsgForwardSync, fwdPayload, 8*time.Second)
	if reqErr != nil {
		return nil, reqErr
	}
	if len(rawResp) > 0 {
		var st AgentForwardStatusPayload
		if json.Unmarshal(rawResp, &st) == nil {
			s.HandleForwardStatus(serverID, st)
			fwdStatus = &st
		}
	}
	tunPayload, err := s.BuildServerTunnelPayload(ctx, serverID)
	if err != nil {
		return fwdStatus, err
	}
	hasActive := len(tunPayload.Servers) > 0 || len(tunPayload.Clients) > 0
	shouldSyncTunnel := hasActive || forceTunnelSync || s.getHadTunnels(serverID)
	if !shouldSyncTunnel {
		if hasAny, herr := s.store.HasAnyTunnelOnServer(ctx, serverID); herr == nil && hasAny {
			shouldSyncTunnel = true
		}
	}
	if shouldSyncTunnel {
		if _, err := s.dispatcher.DispatchCommand(ctx, serverID, MsgTunnelSync, tunPayload); err != nil {
			return fwdStatus, err
		}
		s.setHadTunnels(serverID, hasActive)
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
	for _, sid := range serverIDs {
		st, err := s.syncServerWithResult(ctx, sid, tunnelServerSet[sid])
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
	exhausted, expired, _, reason, err := a.svc.DeductForwardUsage(ctx, req.UserPackageID, req.UpBytes, req.DownBytes, req.BilledBytes)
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
	if len(pkg.AllowedForwardChains) == 0 {
		return true
	}
	for _, id := range pkg.AllowedForwardChains {
		if strings.TrimSpace(id) == chain.ID {
			return true
		}
	}
	return false
}

// ReconcilePackageAuthorization disables enabled user forward rules belonging to packageID
// that are no longer authorized under allowSelfForward/allowedChains, and re-syncs affected servers.
func (s *Service) ReconcilePackageAuthorization(ctx context.Context, packageID int64, allowSelfForward bool, allowedChains []string) (int, error) {
	if packageID <= 0 {
		return 0, nil
	}
	allowedSet := make(map[string]struct{}, len(allowedChains))
	for _, cid := range allowedChains {
		if trimmed := strings.TrimSpace(cid); trimmed != "" {
			allowedSet[trimmed] = struct{}{}
		}
	}
	rows, err := s.store.db.QueryContext(ctx, `
		SELECT fr.id, COALESCE(fr.chain_id, ''), fr.server_id
		FROM forward_rules fr
		JOIN user_packages up ON up.id = fr.user_package_id
		WHERE up.package_id = ? AND fr.owner_username != '' AND fr.enabled = 1`, packageID)
	if err != nil {
		if isNoSuchTable(err) {
			return 0, nil
		}
		return 0, err
	}
	type ruleTarget struct {
		id       string
		chainID  string
		serverID int64
	}
	var toDisable []ruleTarget
	for rows.Next() {
		var rt ruleTarget
		if err := rows.Scan(&rt.id, &rt.chainID, &rt.serverID); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if !allowSelfForward {
			toDisable = append(toDisable, rt)
			continue
		}
		if len(allowedSet) > 0 {
			if _, ok := allowedSet[rt.chainID]; !ok {
				toDisable = append(toDisable, rt)
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	if len(toDisable) == 0 {
		return 0, nil
	}

	nowStr := formatSQLiteTime(s.now())
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	serverSet := make(map[int64]struct{})
	disabled := 0
	for _, rt := range toDisable {
		res, err := tx.ExecContext(ctx, `
			UPDATE forward_rules
			SET enabled = 0, status_reason = 'package_policy_revoked', updated_at = ?
			WHERE id = ? AND enabled = 1`, nowStr, rt.id)
		if err != nil {
			return 0, err
		}
		if aff, _ := res.RowsAffected(); aff > 0 {
			disabled++
			if rt.serverID > 0 {
				serverSet[rt.serverID] = struct{}{}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if s.dispatcher != nil && len(serverSet) > 0 {
		srvs := make([]int64, 0, len(serverSet))
		for sid := range serverSet {
			srvs = append(srvs, sid)
		}
		sort.Slice(srvs, func(i, j int) bool { return srvs[i] < srvs[j] })
		for _, sid := range srvs {
			_ = s.SyncServer(ctx, sid)
		}
	}
	return disabled, nil
}

// --- Traffic delta ingestion & multiplier-based quota deduction ---

// IngestForwardDeltas processes stats.report forward_deltas:
//  1. Updates forward_rules cumulative traffic counters.
//  2. Records 8-dimensional hop attribution via LedgerRecorder.
//  3. Multiplies user self-forward traffic by package forward_multiplier (0.1x-100x), deducts
//     quota via BillingDeductor, and disables + re-syncs all rules for exhausted/expired packages.
func (s *Service) IngestForwardDeltas(ctx context.Context, serverID int64, deltas []ForwardDelta) (DeltaIngestReport, error) {
	var rep DeltaIngestReport
	resyncSet := make(map[int64]struct{})
	disabledPkgs := make(map[int64]struct{})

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

		// Look up authoritative rule metadata first.
		existing, rerr := s.store.GetRule(ctx, d.RuleID)
		if rerr != nil && !errors.Is(rerr, ErrNotFound) {
			return rep, rerr
		}
		chainID := d.ChainID
		hopIdx := d.HopIndex
		userPkgID := d.UserPackageID
		owner := ""
		hopServerID := serverID
		if existing != nil {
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

		mult := 1.0
		if userPkgID > 0 && s.billing != nil {
			m, merr := s.billing.GetForwardMultiplier(ctx, userPkgID)
			if merr != nil {
				return rep, merr
			}
			mult = clampMultiplier(m)
		}
		shouldBill := true
		if userPkgID > 0 {
			shouldBill = hopIdx == 0
			if hopIdx > 0 && s.billing != nil {
				if lp, ok := s.billing.(LandingHopBillingPolicy); ok {
					billLanding, lerr := lp.ShouldBillLandingHop(ctx, userPkgID)
					if lerr != nil {
						return rep, lerr
					}
					shouldBill = billLanding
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

		if userPkgID > 0 && s.billing != nil && shouldBill {
			bres, err := s.billing.DeductForwardTraffic(ctx, ForwardBillingDeduction{
				UserPackageID: userPkgID,
				UpBytes:       d.UpBytes,
				DownBytes:     d.DownBytes,
				BilledBytes:   effectiveBilled,
			})
			if err != nil {
				return rep, err
			}
			if bres.Exhausted || bres.Expired {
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
	}

	if len(resyncSet) > 0 {
		srvs := make([]int64, 0, len(resyncSet))
		for sid := range resyncSet {
			srvs = append(srvs, sid)
		}
		sort.Slice(srvs, func(i, j int) bool { return srvs[i] < srvs[j] })
		if s.dispatcher != nil {
			// P0-01: Defer remote SyncServer RPCs until after any enclosing stats tx commits.
			if storage.TxFromContext(ctx) != nil {
				postCtx := storage.WithoutTx(ctx)
				srvsCopy := append([]int64(nil), srvs...)
				if !storage.OnTxCommit(ctx, func() {
					for _, sid := range srvsCopy {
						_ = s.SyncServer(postCtx, sid)
					}
				}) {
					for _, sid := range srvsCopy {
						_ = s.SyncServer(postCtx, sid)
					}
				}
			} else {
				for _, sid := range srvs {
					_ = s.SyncServer(ctx, sid)
				}
			}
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
			if cnt, cerr := s.store.CountUserRulesExcluding(ctx, username, userPkgID, excludeRuleID[0]); cerr == nil {
				used = cnt
			}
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
		_ = s.SyncServer(ctx, entryServerID)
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
		pkg, err := s.validateUserPackageQuota(txCtx, username, targetPkgID, migratingPkg, existing.ID)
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
		_ = s.SyncServer(ctx, entryServerID)
		if oldServerID > 0 && oldServerID != entryServerID {
			_ = s.SyncServer(ctx, oldServerID)
		}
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
		_ = s.SyncServer(ctx, existing.ServerID)
	}
	return nil
}
