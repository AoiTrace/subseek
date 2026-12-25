package forward

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Chain topology modes.
const (
	ModeClassic = "classic"
	ModeCanvas  = "canvas"
)

// Forwarding engine preferences.
const (
	EngineAuto     = "auto"
	EngineNFTables = "nftables"
	EngineIPTables = "iptables"
	EngineRelay    = "relay"
)

// Real client IP passthrough modes.
const (
	RealIPNone    = "none"
	RealIPProxyV1 = "proxy_v1"
	RealIPProxyV2 = "proxy_v2"
	RealIPTOA     = "toa"
)

// Canvas node types.
const (
	NodeEntryServer    = "entry_server"
	NodeRelayServer    = "relay_server"
	NodeLiteLanding    = "lite_landing"
	NodeXrayInbound    = "xray_inbound"
	NodeExternalTarget = "external_target"
)

// Transport protocols.
const (
	ProtoTCP  = "tcp"
	ProtoUDP  = "udp"
	ProtoBoth = "both"
)

// Server roles (aligned with internal/agenthub).
const (
	RoleFull        = "full"
	RoleMonitorOnly = "monitor_only"
	RoleLiteLanding = "lite_landing"
)

// Chain statuses.
const (
	StatusDraft    = "draft"
	StatusActive   = "active"
	StatusSynced   = "synced"
	StatusDegraded = "degraded"
	StatusError    = "error"
	StatusDisabled = "disabled"
)

// DNS provider types.
const (
	DNSProviderManual     = "manual"
	DNSProviderCloudflare = "cloudflare"
	DNSProviderWebhook    = "webhook"
)

// Master <-> subseek-agent protocol message types (ARCHITECTURE_PHASE2.md section 3).
const (
	MsgForwardSync           = "forward.sync"
	MsgForwardStatus         = "forward.status"
	MsgTunnelSync            = "tunnel.sync"
	MsgTunnelSyncResult      = "tunnel.sync_result"
	MsgForwardHopProbe       = "forward.hop_probe"
	MsgForwardHopProbeResult = "forward.hop_probe_result"
	MsgForwardIperf3         = "forward.iperf3"
	MsgForwardIperf3Result   = "forward.iperf3_result"
)

// Forward multiplier bounds.
const (
	MinForwardMultiplier = 0.1
	MaxForwardMultiplier = 100.0
)

// Default user-allocated port pool on entry servers.
const (
	DefaultAllocPortStart = 30000
	DefaultAllocPortEnd   = 50000
)

// Sentinel errors returned by internal/forward.
var (
	ErrNotFound         = errors.New("forward: resource not found")
	ErrInvalidInput     = errors.New("forward: invalid input")
	ErrForbidden        = errors.New("forward: forbidden")
	ErrConflict         = errors.New("forward: conflict")
	ErrTopologyInvalid  = errors.New("forward: topology validation failed")
	ErrQuotaExceeded    = errors.New("forward: package forward quota exceeded")
	ErrPackageInactive  = errors.New("forward: user package is not active")
	ErrSSRFBlocked      = errors.New("forward: target address blocked by SSRF policy")
	ErrDispatcherUnset  = errors.New("forward: agent dispatcher not configured")
	ErrDNSFailed        = errors.New("forward: DNS operation failed")
	ErrUnsupported      = errors.New("forward: operation not supported")
)

// Encryptor provides AES-256-GCM secret encryption/decryption for DNS credentials and tunnel tokens.
type Encryptor interface {
	Encrypt(plaintext string) (string, error)
	Decrypt(ciphertext string) (string, error)
}

// AgentDispatcher sends control messages and synchronous RPC commands to subseek-agent instances.
type AgentDispatcher interface {
	DispatchCommand(ctx context.Context, serverID int64, msgType string, payload any) (string, error)
	RequestCommand(ctx context.Context, serverID int64, msgType string, payload any, timeout time.Duration) (json.RawMessage, error)
}

// LedgerRecorder writes hop-by-hop forwarding traffic into the 8-dimensional traffic ledger.
type LedgerRecorder interface {
	RecordForwardTraffic(ctx context.Context, entry ForwardLedgerEntry) error
}

// PackageQuotaReader returns active self-forward quotas for a user.
type PackageQuotaReader interface {
	GetUserForwardPackages(ctx context.Context, username string) ([]UserForwardPackageQuota, error)
}

// BillingDeductor accounts for multiplier-adjusted forward bytes on a user_package.
type BillingDeductor interface {
	GetForwardMultiplier(ctx context.Context, userPackageID int64) (float64, error)
	DeductForwardTraffic(ctx context.Context, req ForwardBillingDeduction) (ForwardBillingResult, error)
}

// LandingHopBillingPolicy is optionally implemented by BillingDeductor to control
// whether downstream hops (hop_index > 0) deduct user package quota.
type LandingHopBillingPolicy interface {
	ShouldBillLandingHop(ctx context.Context, userPackageID int64) (bool, error)
}

// ForwardBillingService matches billing.Service's unified forward billing methods
// without introducing an import cycle between internal/forward and internal/billing.
type ForwardBillingService interface {
	GetUserPackageForwardPolicy(ctx context.Context, userPackageID int64) (multiplier float64, billLandingNodes bool, err error)
	DeductForwardUsage(ctx context.Context, userPackageID, upBytes, downBytes, billedBytes int64) (exhausted bool, expired bool, degraded bool, reason string, err error)
}

// PackageCASForwardBillingService is optionally implemented by ForwardBillingService to skip
// stale tail deltas belonging to a previous package template after downgrade/migration.
type PackageCASForwardBillingService interface {
	DeductForwardUsageForPackage(ctx context.Context, userPackageID, expectedPackageID, upBytes, downBytes, billedBytes int64) (exhausted bool, expired bool, degraded bool, reason string, err error)
}

// DNSResolver resolves hostnames to IP strings.
type DNSResolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// ForwardLedgerEntry is passed to LedgerRecorder during stats.report forward_deltas ingestion.
type ForwardLedgerEntry struct {
	RuleID         string    `json:"rule_id"`
	ForwardChainID string    `json:"forward_chain_id"`
	HopIndex       int       `json:"hop_index"`
	HopServerID    int64     `json:"hop_server_id"`
	OwnerUsername  string    `json:"owner_username"`
	UserPackageID  int64     `json:"user_package_id"`
	UpBytes        int64     `json:"up_bytes"`
	DownBytes      int64     `json:"down_bytes"`
	BilledBytes    int64     `json:"billed_bytes"`
	BilledKnown    bool      `json:"billed_known,omitempty"`
	ClientIPs      []string  `json:"client_ips"`
	RecordedAt     time.Time `json:"recorded_at"`
}

// ForwardBillingDeduction requests multiplier-adjusted deduction on a user package.
type ForwardBillingDeduction struct {
	UserPackageID     int64
	ExpectedPackageID int64
	UpBytes           int64
	DownBytes         int64
	BilledBytes       int64
}

// ForwardBillingResult reports whether the package hit exhaustion or expiration after deduction.
type ForwardBillingResult struct {
	Exhausted bool
	Expired   bool
	Reason    string
}

// UserForwardPackageQuota describes one active user_package eligible (or queried) for /my-forward.
type UserForwardPackageQuota struct {
	UserPackageID        int64      `json:"user_package_id"`
	PackageID            int64      `json:"package_id"`
	PackageName          string     `json:"package_name"`
	Label                string     `json:"label"`
	Status               string     `json:"status"`
	AllowSelfForward     bool       `json:"allow_self_forward"`
	AllowedForwardChains []string   `json:"allowed_forward_chains"`
	BillLandingNodes     bool       `json:"bill_landing_nodes"`
	MaxForwardRules      int        `json:"max_forward_rules"`
	UsedForwardRules     int        `json:"used_forward_rules"`
	ForwardMultiplier    float64    `json:"forward_multiplier"`
	SpeedLimitMbps       float64    `json:"speed_limit_mbps"`
	TrafficLimitBytes    int64      `json:"traffic_limit_bytes"`
	TrafficBilled        int64      `json:"traffic_billed"`
	ExpiresAt            *time.Time `json:"expires_at,omitempty"`
}

// ServerMeta holds lightweight server metadata read from the servers table.
type ServerMeta struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Host   string `json:"host"`
	Role   string `json:"role"`
	Status string `json:"status"`
	Region string `json:"region"`
}

// InboundMeta holds lightweight inbound metadata read from xray_inbounds.
type InboundMeta struct {
	ID        int64  `json:"id"`
	ServerID  int64  `json:"server_id"`
	Tag       string `json:"tag"`
	Remark    string `json:"remark"`
	Protocol  string `json:"protocol"`
	Listen    string `json:"listen"`
	Port      int    `json:"port"`
	PortRange string `json:"port_range"`
	Enabled   bool   `json:"enabled"`
}

// CanvasNode represents one node on the visual forward-chain DAG canvas.
type CanvasNode struct {
	ID         string  `json:"id"`
	Type       string  `json:"type"` // entry_server | relay_server | lite_landing | xray_inbound | external_target
	Label      string  `json:"label,omitempty"`
	ServerID   int64   `json:"server_id,omitempty"`
	InboundID  int64   `json:"inbound_id,omitempty"`
	TargetHost string  `json:"target_host,omitempty"`
	TargetPort int     `json:"target_port,omitempty"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
}

// CanvasEdge represents one directed forwarding hop on the DAG canvas.
type CanvasEdge struct {
	ID                  string `json:"id"`
	Source              string `json:"source"`
	Target              string `json:"target"`
	Protocol            string `json:"protocol"` // tcp | udp | both
	ListenAddr          string `json:"listen_addr,omitempty"`
	ListenPort          int    `json:"listen_port"`
	PortEnd             int    `json:"port_end,omitempty"`
	TargetPort          int    `json:"target_port,omitempty"`
	TargetPortEnd       int    `json:"target_port_end,omitempty"`
	UseReverseTunnel    bool   `json:"use_reverse_tunnel,omitempty"`
	TunnelID            string `json:"tunnel_id,omitempty"`
	TunnelListenPort    int    `json:"tunnel_listen_port,omitempty"`
	TunnelLocalBindPort int    `json:"tunnel_local_bind_port,omitempty"`
	RealIPMode          string `json:"real_ip_mode,omitempty"` // "" | none | proxy_v1 | proxy_v2 | toa
	ProxyProtocol       string `json:"proxy_protocol,omitempty"`
	AcceptProxyProtocol bool   `json:"accept_proxy_protocol,omitempty"`
	UOAEnabled          bool   `json:"uoa_enabled,omitempty"`
	StickyIP            bool   `json:"sticky_ip,omitempty"`
	StickyTTLSec        int    `json:"sticky_ttl_sec,omitempty"`
	SpeedLimitBps       int64  `json:"speed_limit_bps,omitempty"`
	MaxConns            int    `json:"max_conns,omitempty"`
	Enabled             *bool  `json:"enabled,omitempty"`
}

// CompiledHop represents one hop in the compiled linear/DAG plan for latency probes and iperf3.
type CompiledHop struct {
	HopID               string `json:"hop_id"`
	EdgeID              string `json:"edge_id"`
	RuleID              string `json:"rule_id"`
	HopIndex            int    `json:"hop_index"`
	SourceNodeID        string `json:"source_node_id"`
	TargetNodeID        string `json:"target_node_id"`
	SourceServerID      int64  `json:"source_server_id"`
	TargetServerID      int64  `json:"target_server_id,omitempty"`
	TargetHost          string `json:"target_host"`
	TargetPort          int    `json:"target_port"`
	ListenPort          int    `json:"listen_port"`
	PortEnd             int    `json:"port_end,omitempty"`
	TargetPortEnd       int    `json:"target_port_end,omitempty"`
	Protocol            string `json:"protocol"`
	RealIPMode          string `json:"real_ip_mode"`
	ProxyProtocol       string `json:"proxy_protocol,omitempty"`
	AcceptProxyProtocol bool   `json:"accept_proxy_protocol"`
	UOAEnabled          bool   `json:"uoa_enabled"`
	StickyIP            bool   `json:"sticky_ip"`
	StickyTTLSec        int    `json:"sticky_ttl_sec"`
	TunnelID            string `json:"tunnel_id,omitempty"`
	UseReverseTunnel    bool   `json:"use_reverse_tunnel,omitempty"`
}

// TopologyIssue describes one validation error, warning, or auto-adjustment notice.
type TopologyIssue struct {
	Severity string   `json:"severity"` // error | warning | info
	Code     string   `json:"code"`
	Message  string   `json:"message"`
	NodeIDs  []string `json:"node_ids,omitempty"`
	EdgeIDs  []string `json:"edge_ids,omitempty"`
	ServerID int64    `json:"server_id,omitempty"`
}

// TopologyValidationReport summarizes static DAG checks and computed hop metadata.
type TopologyValidationReport struct {
	Valid        bool            `json:"valid"`
	Errors       []TopologyIssue `json:"errors"`
	Warnings     []TopologyIssue `json:"warnings"`
	Infos        []TopologyIssue `json:"infos"`
	CyclePath    []string        `json:"cycle_path,omitempty"`
	CompiledHops []CompiledHop   `json:"compiled_hops,omitempty"`
}

// ChainRecord maps to the forward_chains table.
type ChainRecord struct {
	ID                   string        `json:"id"`
	Name                 string        `json:"name"`
	Mode                 string        `json:"mode"` // classic | canvas
	Description          string        `json:"description"`
	Nodes                []CanvasNode  `json:"nodes"`
	Edges                []CanvasEdge  `json:"edges"`
	CompiledHops         []CompiledHop `json:"compiled_hops"`
	EntryDomain          string        `json:"entry_domain"`
	DNSProvider          string        `json:"dns_provider"`
	DNSConfigEnc         string        `json:"-"`
	DNSConfigured        bool          `json:"dns_configured"`
	DNSRecordID          string        `json:"dns_record_id,omitempty"`
	DNSLastVerifiedAt    *time.Time    `json:"dns_last_verified_at,omitempty"`
	EnginePreference     string        `json:"engine_preference"`
	RealIPMode           string        `json:"real_ip_mode"`
	UOAEnabled           bool          `json:"uoa_enabled"`
	StickyIP             bool          `json:"sticky_ip"`
	StickyTTLSec         int           `json:"sticky_ttl_sec"`
	AllowUserSelfForward bool          `json:"allow_user_self_forward"`
	Enabled              bool          `json:"enabled"`
	Status               string        `json:"status"`
	ActiveEngines        map[int64]string `json:"active_engines,omitempty"`
	LastSyncError        string        `json:"last_sync_error,omitempty"`
	LastSyncedAt         *time.Time    `json:"last_synced_at,omitempty"`
	ConfigVersion        int64         `json:"config_version"`
	CreatedAt            time.Time     `json:"created_at"`
	UpdatedAt            time.Time     `json:"updated_at"`
}

// RuleRecord maps to the forward_rules table.
type RuleRecord struct {
	ID                  string    `json:"id"`
	ChainID             string    `json:"chain_id"`
	ChainName           string    `json:"chain_name,omitempty"`
	HopIndex            int       `json:"hop_index"`
	ServerID            int64     `json:"server_id"`
	ServerName          string    `json:"server_name,omitempty"`
	ServerHost          string    `json:"server_host,omitempty"`
	OwnerUsername       string    `json:"owner_username"`
	UserPackageID       int64     `json:"user_package_id"`
	ListenAddr          string    `json:"listen_addr"`
	ListenPort          int       `json:"listen_port"`
	PortEnd             int       `json:"port_end"`
	TargetHost          string    `json:"target_host"`
	Targets             []string  `json:"targets"`
	TargetPort          int       `json:"target_port"`
	TargetPortEnd       int       `json:"target_port_end"`
	Protocol            string    `json:"protocol"`
	SpeedLimitBps       int64     `json:"speed_limit_bps"`
	MaxConns            int       `json:"max_conns"`
	ProxyProtocol       string    `json:"proxy_protocol"`
	AcceptProxyProtocol bool      `json:"accept_proxy_protocol"`
	RealIPMode          string    `json:"real_ip_mode"`
	UOAEnabled          bool      `json:"uoa_enabled"`
	StickyIP            bool      `json:"sticky_ip"`
	StickyTTLSec        int       `json:"sticky_ttl_sec"`
	TunnelID            string    `json:"tunnel_id"`
	TrafficUp           int64     `json:"traffic_up"`
	TrafficDown         int64     `json:"traffic_down"`
	BilledBytes         int64     `json:"billed_bytes"`
	ActiveConns         int       `json:"active_conns"`
	Enabled             bool      `json:"enabled"`
	StatusReason        string    `json:"status_reason,omitempty"`
	Remark              string    `json:"remark"`
	Revision            int64     `json:"revision,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// RuleRevisionRecord maps to the immutable forward_rule_revisions table.
type RuleRevisionRecord struct {
	RuleID            string    `json:"rule_id"`
	Revision          int64     `json:"revision"`
	OwnerUsername     string    `json:"owner_username"`
	UserPackageID     int64     `json:"user_package_id"`
	PackageID         int64     `json:"package_id"`
	ChainID           string    `json:"chain_id"`
	HopIndex          int       `json:"hop_index"`
	ServerID          int64     `json:"server_id"`
	TrafficMultiplier float64   `json:"traffic_multiplier"`
	BillLandingNodes  bool      `json:"bill_landing_nodes"`
	CreatedAt         time.Time `json:"created_at"`
}

// TunnelRecord maps to the forward_tunnels table.
type TunnelRecord struct {
	ID               string                  `json:"id"`
	ChainID          string                  `json:"chain_id"`
	Name             string                  `json:"name"`
	EntryServerID    int64                   `json:"entry_server_id"`
	LandingServerID  int64                   `json:"landing_server_id"`
	EntryHost        string                  `json:"entry_host"`
	ListenAddr       string                  `json:"listen_addr"`
	ListenPort       int                     `json:"listen_port"`
	TokenHash        string                  `json:"-"`
	TokenPrefix      string                  `json:"token_prefix"`
	TokenEnc         string                  `json:"-"`
	EnableSocks5Exit bool                    `json:"enable_socks5_exit"`
	LocalSocks5Addr  string                  `json:"local_socks5_addr"`
	AllowedTargets   []string                `json:"allowed_targets"`
	BindForwards     []AgentTunnelBindRule   `json:"bind_forwards"`
	Status           string                  `json:"status"`
	Enabled          bool                    `json:"enabled"`
	LastSyncError    string                  `json:"last_sync_error,omitempty"`
	CreatedAt        time.Time               `json:"created_at"`
	UpdatedAt        time.Time               `json:"updated_at"`
}

// LinkTestRecord maps to the forward_link_tests table.
type LinkTestRecord struct {
	ID               int64     `json:"id"`
	ChainID          string    `json:"chain_id"`
	TestType         string    `json:"test_type"` // probe | iperf3
	HopID            string    `json:"hop_id"`
	SourceServerID   int64     `json:"source_server_id"`
	TargetServerID   int64     `json:"target_server_id"`
	TargetHost       string    `json:"target_host"`
	TargetPort       int       `json:"target_port"`
	Protocol         string    `json:"protocol"`
	OK               bool      `json:"ok"`
	MinMs            float64   `json:"min_ms"`
	AvgMs            float64   `json:"avg_ms"`
	P50Ms            float64   `json:"p50_ms"`
	P95Ms            float64   `json:"p95_ms"`
	JitterMs         float64   `json:"jitter_ms"`
	LossPct          float64   `json:"loss_pct"`
	MbpsUp           float64   `json:"mbps_up"`
	MbpsDown         float64   `json:"mbps_down"`
	BytesTransferred int64     `json:"bytes_transferred"`
	Retransmits      int       `json:"retransmits"`
	RTTMs            float64   `json:"rtt_ms"`
	Engine           string    `json:"engine"`
	ErrorMsg         string    `json:"error_msg,omitempty"`
	SummaryJSON      string    `json:"summary_json,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// --- Agent protocol payloads (ARCHITECTURE_PHASE2.md section 3.1 - 3.3) ---

// AgentForwardRule matches section 3.1 forward.sync rule schema.
type AgentForwardRule struct {
	ID                  string   `json:"id"`
	ChainID             string   `json:"chain_id,omitempty"`
	HopIndex            int      `json:"hop_index"`
	UserPackageID       int64    `json:"user_package_id,omitempty"`
	Protocol            string   `json:"protocol"`
	ListenAddr          string   `json:"listen_addr"`
	ListenPort          int      `json:"listen_port"`
	PortEnd             int      `json:"port_end,omitempty"`
	TargetHost          string   `json:"target_host"`
	Targets             []string `json:"targets,omitempty"`
	TargetPort          int      `json:"target_port"`
	TargetPortEnd       int      `json:"target_port_end,omitempty"`
	SpeedLimitBps       int64    `json:"speed_limit_bps"`
	MaxConns            int      `json:"max_conns"`
	ProxyProtocol       string   `json:"proxy_protocol,omitempty"`
	AcceptProxyProtocol bool     `json:"accept_proxy_protocol"`
	RealIPMode          string   `json:"real_ip_mode"`
	UOAEnabled          bool     `json:"uoa_enabled"`
	StickyIP            bool     `json:"sticky_ip"`
	StickyTTLSec        int      `json:"sticky_ttl_sec,omitempty"`
	TunnelID            string   `json:"tunnel_id,omitempty"`
	Enabled             bool     `json:"enabled"`
	Revision            int64    `json:"revision,omitempty"`
}

// AgentForwardSyncPayload is dispatched on type "forward.sync".
type AgentForwardSyncPayload struct {
	Version         int64              `json:"version"`
	PreferredEngine string             `json:"preferred_engine"`
	Rules           []AgentForwardRule `json:"rules"`
}

// ForwardRuleStatus reports per-rule runtime status reported by subseek-agent.
type ForwardRuleStatus struct {
	ID          string `json:"id"`
	Active      bool   `json:"active"`
	State       string `json:"state,omitempty"`
	ActiveConns int64  `json:"active_conns"`
	BytesUp     int64  `json:"bytes_up"`
	BytesDown   int64  `json:"bytes_down"`
	RealIPMode  string `json:"real_ip_mode,omitempty"`
	Note        string `json:"note,omitempty"`
	Error       string `json:"error,omitempty"`
}

// AgentForwardStatusPayload is reported on type "forward.status".
type AgentForwardStatusPayload struct {
	OK           bool                `json:"ok,omitempty"`
	Version      int64               `json:"version"`
	ActiveEngine string              `json:"active_engine"`
	RuleBytes    map[string]int64    `json:"rule_bytes,omitempty"`
	Rules        []ForwardRuleStatus `json:"rules,omitempty"`
	Error        string              `json:"error,omitempty"`
}

// ForwardDelta matches stats.report forward_deltas item schema in section 3.1.
type ForwardDelta struct {
	RuleID        string   `json:"rule_id"`
	Revision      int64    `json:"revision,omitempty"`
	ChainID       string   `json:"chain_id"`
	HopIndex      int      `json:"hop_index"`
	UserPackageID int64    `json:"user_package_id"`
	UpBytes       int64    `json:"up_bytes"`
	DownBytes     int64    `json:"down_bytes"`
	ActiveConns   int      `json:"active_conns"`
	ClientIPs     []string `json:"client_ips"`
}

// AgentTunnelBindRule matches tunnel.sync servers[].bind_forwards[] schema in section 3.2.
type AgentTunnelBindRule struct {
	ID           string `json:"id"`
	Protocol     string `json:"protocol"`
	ListenAddr   string `json:"listen_addr"`
	ListenPort   int    `json:"listen_port"`
	RemoteTarget string `json:"remote_target"`
	UOAEnabled   bool   `json:"uoa_enabled"`
}

// AgentTunnelServer matches tunnel.sync servers[] schema.
type AgentTunnelServer struct {
	TunnelID     string                `json:"tunnel_id"`
	ListenAddr   string                `json:"listen_addr"`
	TokenHash    string                `json:"token_hash"`
	BindForwards []AgentTunnelBindRule `json:"bind_forwards"`
	Enabled      bool                  `json:"enabled"`
}

// AgentTunnelClient matches tunnel.sync clients[] schema.
type AgentTunnelClient struct {
	TunnelID         string   `json:"tunnel_id"`
	EntryAddr        string   `json:"entry_addr"`
	Token            string   `json:"token"`
	EnableSocks5Exit bool     `json:"enable_socks5_exit"`
	LocalSocks5Addr  string   `json:"local_socks5_addr"`
	AllowedTargets   []string `json:"allowed_targets"`
	Enabled          bool     `json:"enabled"`
}

// AgentTunnelSyncPayload is dispatched on type "tunnel.sync".
type AgentTunnelSyncPayload struct {
	Version int64               `json:"version"`
	Servers []AgentTunnelServer `json:"servers"`
	Clients []AgentTunnelClient `json:"clients"`
}

// AgentTunnelSyncResult is returned on type "tunnel.sync_result".
type AgentTunnelSyncResult struct {
	OK               bool     `json:"ok"`
	Version          int64    `json:"version"`
	ActiveServers    []string `json:"active_servers"`
	ConnectedClients []string `json:"connected_clients"`
	DegradedServers  []string `json:"degraded_servers,omitempty"`
	DegradedClients  []string `json:"degraded_clients,omitempty"`
	Error            string   `json:"error,omitempty"`
}

// HopProbeTarget describes one target inside forward.hop_probe.
type HopProbeTarget struct {
	HopID    string `json:"hop_id"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
}

// HopProbeRequest matches section 3.3 forward.hop_probe.
type HopProbeRequest struct {
	TaskID    string           `json:"task_id"`
	Targets   []HopProbeTarget `json:"targets"`
	Samples   int              `json:"samples"`
	TimeoutMs int              `json:"timeout_ms"`
}

// HopProbeResult holds latency metrics for a single hop.
type HopProbeResult struct {
	HopID    string  `json:"hop_id"`
	Host     string  `json:"host"`
	Port     int     `json:"port"`
	OK       bool    `json:"ok"`
	MinMs    float64 `json:"min_ms"`
	AvgMs    float64 `json:"avg_ms"`
	P50Ms    float64 `json:"p50_ms"`
	P95Ms    float64 `json:"p95_ms"`
	JitterMs float64 `json:"jitter_ms"`
	LossPct  float64 `json:"loss_pct"`
	Error    string  `json:"error,omitempty"`
}

// HopProbeResponse matches section 3.3 forward.hop_probe_result.
type HopProbeResponse struct {
	TaskID  string           `json:"task_id"`
	Results []HopProbeResult `json:"results"`
	Error   string           `json:"error,omitempty"`
}

// Iperf3Request matches section 3.3 forward.iperf3.
type Iperf3Request struct {
	TaskID      string `json:"task_id"`
	Action      string `json:"action"` // start_server | run_client
	ListenPort  int    `json:"listen_port,omitempty"`
	TTLSec      int    `json:"ttl_sec,omitempty"`
	TargetHost  string `json:"target_host,omitempty"`
	TargetPort  int    `json:"target_port,omitempty"`
	DurationSec int    `json:"duration_sec,omitempty"`
	Streams     int    `json:"streams,omitempty"`
	Reverse     bool   `json:"reverse,omitempty"`
	Token       string `json:"token"`
}

// Iperf3Result matches section 3.3 forward.iperf3_result.
type Iperf3Result struct {
	TaskID      string  `json:"task_id"`
	OK          bool    `json:"ok"`
	ListenPort  int     `json:"listen_port,omitempty"`
	Engine      string  `json:"engine"` // iperf3 | builtin-tcp
	MbpsUp      float64 `json:"mbps_up"`
	MbpsDown    float64 `json:"mbps_down"`
	Bytes       int64   `json:"bytes"`
	Retransmits int     `json:"retransmits"`
	RTTMs       float64 `json:"rtt_ms"`
	Error       string  `json:"error,omitempty"`
}

// --- API Request/Response DTOs ---

// ClassicForwardSpec allows creating/updating a classic 3-segment forward chain.
type ClassicForwardSpec struct {
	EntryServerID    int64   `json:"entry_server_id"`
	RelayServerIDs   []int64 `json:"relay_server_ids,omitempty"`
	TargetType       string  `json:"target_type"` // lite_landing | xray_inbound | external_target
	TargetServerID   int64   `json:"target_server_id,omitempty"`
	TargetInboundID  int64   `json:"target_inbound_id,omitempty"`
	TargetHost       string  `json:"target_host,omitempty"`
	TargetPort       int     `json:"target_port,omitempty"`
	TargetPortEnd    int     `json:"target_port_end,omitempty"`
	ListenPort       int     `json:"listen_port"`
	PortEnd          int     `json:"port_end,omitempty"`
	Protocol         string  `json:"protocol"`
	UseReverseTunnel bool    `json:"use_reverse_tunnel,omitempty"`
	SpeedLimitBps    int64   `json:"speed_limit_bps,omitempty"`
	MaxConns         int     `json:"max_conns,omitempty"`
}

// ChainUpsertRequest creates or updates a forward chain (classic or canvas).
type ChainUpsertRequest struct {
	Name                 string              `json:"name"`
	Mode                 string              `json:"mode"` // classic | canvas
	Description          string              `json:"description"`
	Classic              *ClassicForwardSpec `json:"classic,omitempty"`
	Nodes                []CanvasNode        `json:"nodes,omitempty"`
	Edges                []CanvasEdge        `json:"edges,omitempty"`
	EntryDomain          string              `json:"entry_domain,omitempty"`
	EnginePreference     string              `json:"engine_preference,omitempty"`
	RealIPMode           string              `json:"real_ip_mode,omitempty"`
	UOAEnabled           bool                `json:"uoa_enabled"`
	StickyIP             bool                `json:"sticky_ip"`
	StickyTTLSec         int                 `json:"sticky_ttl_sec,omitempty"`
	AllowUserSelfForward bool                `json:"allow_user_self_forward"`
	Enabled              *bool               `json:"enabled,omitempty"`
	AutoSync             bool                `json:"auto_sync"`
}

// DNSBindRequest binds an entry domain and optional provider credentials.
type DNSBindRequest struct {
	EntryDomain   string `json:"entry_domain"`
	DNSProvider   string `json:"dns_provider"` // manual | cloudflare | webhook
	APIToken      string `json:"api_token,omitempty"`
	ZoneID        string `json:"zone_id,omitempty"`
	RecordType    string `json:"record_type,omitempty"` // A | AAAA
	RecordValue   string `json:"record_value,omitempty"`
	Proxied       bool   `json:"proxied,omitempty"`
	WebhookURL    string `json:"webhook_url,omitempty"`
	WebhookSecret string `json:"webhook_secret,omitempty"`
}

// DNSVerifyResult describes the outcome of verifying an entry domain's resolution.
type DNSVerifyResult struct {
	Domain       string    `json:"domain"`
	Matched      bool      `json:"matched"`
	ExpectedHost string    `json:"expected_host,omitempty"`
	ResolvedIPs  []string  `json:"resolved_ips"`
	CNAME        string    `json:"cname,omitempty"`
	Error        string    `json:"error,omitempty"`
	VerifiedAt   time.Time `json:"verified_at"`
}

// ChainProbeRequest configures a hop-by-hop latency probe.
type ChainProbeRequest struct {
	Samples   int `json:"samples,omitempty"`
	TimeoutMs int `json:"timeout_ms,omitempty"`
}

// ChainProbeReport summarizes hop-by-hop probe results.
type ChainProbeReport struct {
	ChainID  string           `json:"chain_id"`
	Results  []HopProbeResult `json:"results"`
	TestedAt time.Time        `json:"tested_at"`
}

// ChainIperf3Request configures a hop-by-hop or specific-hop throughput test.
type ChainIperf3Request struct {
	HopID       string `json:"hop_id,omitempty"`
	DurationSec int    `json:"duration_sec,omitempty"`
	Streams     int    `json:"streams,omitempty"`
	Reverse     bool   `json:"reverse,omitempty"`
}

// ChainIperf3HopResult pairs a hop identifier with its iperf3 outcome.
type ChainIperf3HopResult struct {
	HopID          string  `json:"hop_id"`
	SourceServerID int64   `json:"source_server_id"`
	TargetServerID int64   `json:"target_server_id"`
	TargetHost     string  `json:"target_host"`
	OK             bool    `json:"ok"`
	Engine         string  `json:"engine"`
	MbpsUp         float64 `json:"mbps_up"`
	MbpsDown       float64 `json:"mbps_down"`
	Bytes          int64   `json:"bytes"`
	Retransmits    int     `json:"retransmits"`
	RTTMs          float64 `json:"rtt_ms"`
	Error          string  `json:"error,omitempty"`
}

// ChainIperf3Report summarizes a chain throughput benchmark.
type ChainIperf3Report struct {
	ChainID  string                 `json:"chain_id"`
	Results  []ChainIperf3HopResult `json:"results"`
	TestedAt time.Time              `json:"tested_at"`
}

// AuthorizedEntryChain is exposed to users on /my-forward.
type AuthorizedEntryChain struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	EntryDomain   string `json:"entry_domain,omitempty"`
	EntryHost     string `json:"entry_host"`
	EntryServerID int64  `json:"entry_server_id"`
	RealIPMode    string `json:"real_ip_mode"`
	UOAEnabled    bool   `json:"uoa_enabled"`
	StickyIP      bool   `json:"sticky_ip"`
}

// UserQuotaResponse is returned by GET /api/user/forward/quota.
type UserQuotaResponse struct {
	Packages         []UserForwardPackageQuota `json:"packages"`
	AuthorizedChains []AuthorizedEntryChain    `json:"authorized_chains"`
}

// UserRuleUpsertRequest creates or updates a user self-forward rule.
type UserRuleUpsertRequest struct {
	ChainID       string `json:"chain_id"`
	UserPackageID int64  `json:"user_package_id"`
	ListenPort    int    `json:"listen_port,omitempty"`
	PortEnd       int    `json:"port_end,omitempty"`
	TargetHost    string `json:"target_host"`
	TargetPort    int    `json:"target_port"`
	TargetPortEnd int    `json:"target_port_end,omitempty"`
	Protocol      string `json:"protocol"`
	Enabled       *bool  `json:"enabled,omitempty"`
	Remark        string `json:"remark,omitempty"`
}

// DeltaIngestReport summarizes the side effects of IngestForwardDeltas.
type DeltaIngestReport struct {
	Processed     int     `json:"processed"`
	DisabledRules int     `json:"disabled_rules"`
	ResyncedSrvs  []int64 `json:"resynced_servers,omitempty"`
}

// ChainResourcesResponse supplies selector data for classic & canvas UI builders.
type ChainResourcesResponse struct {
	Servers  []ServerMeta  `json:"servers"`
	Inbounds []InboundMeta `json:"inbounds"`
}
