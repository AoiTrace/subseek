package agenthub

import (
	"encoding/json"
	"time"
)

// Server roles defined in docs/ARCHITECTURE.md section 3.4.
const (
	RoleFull        = "full"
	RoleMonitorOnly = "monitor_only"
	RoleLiteLanding = "lite_landing"
)

// Communication modes between Master and subseek-agent.
const (
	CommWS   = "ws"
	CommHTTP = "http"
	CommPull = "pull"
)

// Xray runtime modes on managed servers.
const (
	XrayEmbedded = "embedded"
	XrayExternal = "external"
	XrayDisabled = "disabled"
)

// Server online statuses.
const (
	StatusOnline    = "online"
	StatusOffline   = "offline"
	StatusUpgrading = "upgrading"
	StatusError     = "error"
)

// Control protocol message types (docs/ARCHITECTURE.md section 3.3).
const (
	MsgAgentRegister        = "agent.register"
	MsgAgentRegisterAck     = "agent.register_ack"
	MsgAgentHeartbeat       = "agent.heartbeat"
	MsgAgentLogs            = "agent.logs"
	MsgAgentLogsResp        = "agent.logs_result"
	MsgStatsReport          = "stats.report"
	MsgStatsReportAck       = "stats.report_ack"
	MsgXrayModeSwitch       = "xray.mode.switch"
	MsgXrayModeSwitchResult = "xray.mode.switch_result"
	MsgXrayConfigSync       = "xray.config.sync"
	MsgXrayConfigSyncResult = "xray.config.sync_result"
	MsgXrayInboundsScan     = "xray.inbounds.scan"
	MsgXrayInboundsScanResp = "xray.inbounds.scan_result"
	MsgRateLimitPush        = "ratelimit.push"
	MsgRateLimitAck         = "ratelimit.ack"
	MsgOpsExec              = "ops.exec"
	MsgOpsStream            = "ops.stream"
	MsgRealityProbe         = "reality.probe"
	MsgRealityProbeResp     = "reality.probe_result"
	MsgNginxDeploy          = "nginx.deploy"
	MsgNginxDeployResult    = "nginx.deploy_result"
	MsgForwardSync          = "forward.sync"
	MsgForwardSyncResult    = "forward.sync_result"
	MsgForwardStatus        = "forward.status"
	MsgTunnelSync           = "tunnel.sync"
	MsgTunnelSyncResult     = "tunnel.sync_result"
	MsgForwardHopProbe      = "forward.hop_probe"
	MsgForwardHopProbeResp  = "forward.hop_probe_result"
	MsgForwardIperf3        = "forward.iperf3"
	MsgForwardIperf3Resp    = "forward.iperf3_result"
	MsgProbeNetcheck        = "probe.netcheck"
	MsgProbeNetcheckResp    = "probe.netcheck_result"
)

// Whitelisted remote ops.exec operations.
const (
	OpXrayInstall   = "xray.install"
	OpXrayStart     = "xray.start"
	OpXrayStop      = "xray.stop"
	OpXrayRestart   = "xray.restart"
	OpXrayUninstall = "xray.uninstall"
	OpNginxInstall  = "nginx.install"
	OpNginxReload   = "nginx.reload"
	OpAgentUpgrade  = "agent.upgrade"
	OpGeodataUpdate = "geodata.update"
)

// HTTP authentication headers.
const (
	HeaderAgentToken = "X-Subseek-Agent-Token"
	HeaderTimestamp  = "X-Subseek-Timestamp"
	HeaderNonce      = "X-Subseek-Nonce"
	HeaderSignature  = "X-Subseek-Signature"
)

// Envelope is the unified JSON control frame shared across WS, HTTP, and Pull modes.
type Envelope struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Seq       uint64          `json:"seq"`
	Timestamp int64           `json:"timestamp"`
	ServerID  int64           `json:"server_id"`
	ReplyTo   string          `json:"reply_to,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// Headers holds the extracted HMAC authentication headers.
type Headers struct {
	Token     string
	Timestamp string
	Nonce     string
	Signature string
}

// ServerGroupRecord maps to the server_groups table.
type ServerGroupRecord struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	SortOrder   int       `json:"sort_order"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ServerRecord maps to the servers table defined in docs/ARCHITECTURE.md section 2.2.
type ServerRecord struct {
	ID                int64      `json:"id"`
	Name              string     `json:"name"`
	Host              string     `json:"host"`
	AgentDomain       string     `json:"agent_domain"`
	BackupMasterURLs  []string   `json:"backup_master_urls"`
	GroupID           *int64     `json:"group_id"`
	Role              string     `json:"role"`
	CommMode          string     `json:"comm_mode"`
	XrayMode          string     `json:"xray_mode"`
	TokenHash         string     `json:"-"`
	TokenPrefix       string     `json:"token_prefix"`
	HMACSecretEnc     string     `json:"-"`
	Status            string     `json:"status"`
	AgentVersion      string     `json:"agent_version"`
	XrayVersion       string     `json:"xray_version"`
	Region            string     `json:"region"`
	TrafficSource     string     `json:"traffic_source"`
	TrafficUnit       int        `json:"traffic_unit"`
	TrafficDirection  string     `json:"traffic_direction"`
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"`
	TrafficUsedUp     int64      `json:"traffic_used_up"`
	TrafficUsedDown   int64      `json:"traffic_used_down"`
	ResetCycle        string     `json:"reset_cycle"`
	ResetDay          int        `json:"reset_day"`
	LastResetAt       *time.Time `json:"last_reset_at"`
	LastSeenAt        *time.Time `json:"last_seen_at"`
	ConfigVersion     int64      `json:"config_version"`
	LastConfigHash    string     `json:"last_config_hash,omitempty"`
	CapabilitiesJSON       string     `json:"capabilities_json"`
	MetricsJSON            string     `json:"metrics_json"`
	SortOrder              int        `json:"sort_order"`
	Remark                 string     `json:"remark"`
	DDNSEnabled            bool       `json:"ddns_enabled"`
	IPv6Enabled            bool       `json:"ipv6_enabled"`
	SelfStealEnabled       bool       `json:"self_steal_enabled"`
	HideIP                 bool       `json:"hide_ip"`
	ExpiresAt              *time.Time `json:"expires_at"`
	RenewalPrice           float64    `json:"renewal_price"`
	RenewalCurrency        string     `json:"renewal_currency"`
	RenewalCycle           string     `json:"renewal_cycle"`
	TrafficCalibratedBytes int64      `json:"traffic_calibrated_bytes"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
}

// RegisterPayload is sent by an agent during handshake.
type RegisterPayload struct {
	BootID        string   `json:"boot_id,omitempty"`
	AgentVersion  string   `json:"agent_version"`
	Role          string   `json:"role"`
	XrayMode      string   `json:"xray_mode"`
	XrayVersion   string   `json:"xray_version"`
	OS            string   `json:"os"`
	Arch          string   `json:"arch"`
	Hostname      string   `json:"hostname"`
	Capabilities  []string `json:"capabilities"`
	ConfigVersion int64    `json:"config_version"`
	ConfigHash    string   `json:"config_hash,omitempty"`
}

// RegisterAckPayload is returned by Master upon valid registration.
type RegisterAckPayload struct {
	ServerID             int64    `json:"server_id"`
	Role                 string   `json:"role"`
	CommMode             string   `json:"comm_mode"`
	XrayMode             string   `json:"xray_mode"`
	AgentDomain          string   `json:"agent_domain,omitempty"`
	BackupMasterURLs     []string `json:"backup_master_urls,omitempty"`
	ConfigVersion        int64    `json:"config_version"`
	HeartbeatIntervalSec int      `json:"heartbeat_interval_sec"`
	StatsIntervalSec     int      `json:"stats_interval_sec"`
	PullIntervalSec      int      `json:"pull_interval_sec"`
	TrafficLimitBytes    int64    `json:"traffic_limit_bytes"`
	NeedConfigSync       bool     `json:"need_config_sync"`
}

// HeartbeatPayload carries periodic system metrics from an agent.
type HeartbeatPayload struct {
	BootID        string  `json:"boot_id,omitempty"`
	AgentVersion  string  `json:"agent_version,omitempty"`
	XrayVersion   string  `json:"xray_version,omitempty"`
	UptimeSec     int64   `json:"uptime_sec"`
	CPUPct        float64 `json:"cpu_pct"`
	MemUsed       uint64  `json:"mem_used"`
	MemTotal      uint64  `json:"mem_total"`
	DiskUsed      uint64  `json:"disk_used"`
	DiskTotal     uint64  `json:"disk_total"`
	Load1         float64 `json:"load1"`
	NICRxBytes    uint64  `json:"nic_rx_bytes"`
	NICTxBytes    uint64  `json:"nic_tx_bytes"`
	XrayRunning   bool    `json:"xray_running"`
	XrayMode      string  `json:"xray_mode"`
	ConfigVersion int64   `json:"config_version"`
	ConfigHash    string  `json:"config_hash,omitempty"`
	ActiveConns   int     `json:"active_conns"`
	OnlineUsers   int     `json:"online_users"`
}

// UserTrafficDelta holds per-user incremental traffic and live connection telemetry.
type UserTrafficDelta struct {
	Email       string   `json:"email"`
	InboundTag  string   `json:"inbound_tag,omitempty"`
	UpBytes     int64    `json:"up_bytes"`
	DownBytes   int64    `json:"down_bytes"`
	PeakUpBps   int64    `json:"peak_up_bps"`
	PeakDownBps int64    `json:"peak_down_bps"`
	ActiveConns int      `json:"active_conns"`
	OnlineIPs   []string `json:"online_ips"`
}

// AgentLogsRequest asks an online agent to return recent ring-buffer log lines.
type AgentLogsRequest struct {
	Lines int    `json:"lines"`
	Level string `json:"level,omitempty"`
	Query string `json:"query,omitempty"`
}

// AgentLogEntry is one structured log entry returned by agent.logs_result.
type AgentLogEntry struct {
	Time   string `json:"time"`
	Level  string `json:"level"`
	Source string `json:"source"`
	Msg    string `json:"msg"`
}

// AgentLogsResponse is the agent response to agent.logs.
type AgentLogsResponse struct {
	OK       bool            `json:"ok"`
	Lines    []AgentLogEntry `json:"lines"`
	RawLines []string        `json:"raw_lines"`
	Error    string          `json:"error,omitempty"`
}

// InboundTrafficDelta holds per-inbound traffic deltas.
type InboundTrafficDelta struct {
	Tag       string `json:"tag"`
	UpBytes   int64  `json:"up_bytes"`
	DownBytes int64  `json:"down_bytes"`
}

// NICDelta holds host NIC traffic deltas.
type NICDelta struct {
	Rx int64 `json:"rx"`
	Tx int64 `json:"tx"`
}

// ForwardTrafficDelta holds per-rule incremental forwarding metrics matching subseek-agent.
type ForwardTrafficDelta struct {
	RuleID        string   `json:"rule_id"`
	Revision      int64    `json:"revision,omitempty"`
	ChainID       string   `json:"chain_id,omitempty"`
	HopIndex      int      `json:"hop_index,omitempty"`
	UserPackageID int64    `json:"user_package_id,omitempty"`
	UpBytes       int64    `json:"up_bytes"`
	DownBytes     int64    `json:"down_bytes"`
	ActiveConns   int      `json:"active_conns"`
	ClientIPs     []string `json:"client_ips,omitempty"`
}

// StatsReportPayload is sent periodically by agents for billing, ledgers, and rate limiting.
type StatsReportPayload struct {
	ReportID       string                `json:"report_id,omitempty"`
	WindowStart    int64                 `json:"window_start"`
	WindowEnd      int64                 `json:"window_end"`
	UserDeltas     []UserTrafficDelta    `json:"user_deltas"`
	InboundDeltas  []InboundTrafficDelta `json:"inbound_deltas"`
	ForwardDeltas  []ForwardTrafficDelta `json:"forward_deltas,omitempty"`
	NICDelta       NICDelta              `json:"nic_delta"`
	ForwardChainID string                `json:"forward_chain_id,omitempty"`
}

// StatsReportAckPayload acknowledges idempotent processing of a stats.report frame.
type StatsReportAckPayload struct {
	ReportID string `json:"report_id"`
	OK       bool   `json:"ok"`
}

// ModeSwitchPayload commands an agent to hot-switch between embedded and external Xray.
type ModeSwitchPayload struct {
	TargetMode    string            `json:"target_mode"`
	MergeConfdir  bool              `json:"merge_confdir"`
	EnsureGeodata bool              `json:"ensure_geodata"`
	GeodataURLs   map[string]string `json:"geodata_urls,omitempty"`
}

// ModeSwitchResultPayload reports the outcome of xray.mode.switch from an agent.
// Field tags match subseek-agent/internal/protocol.XrayModeSwitchResultPayload,
// with RolledBack included for explicit rollback signaling.
type ModeSwitchResultPayload struct {
	OK           bool   `json:"ok"`
	ActiveMode   string `json:"active_mode"`
	MergedFiles  int    `json:"merged_files,omitempty"`
	GeoDataReady bool   `json:"geodata_ready"`
	NeedFullSync bool   `json:"need_full_sync,omitempty"`
	RolledBack   bool   `json:"rolled_back,omitempty"`
	Error        string `json:"error,omitempty"`
}

// InboundUserDelta represents a single user entry in delta config sync.
type InboundUserDelta struct {
	InboundTag string          `json:"inbound_tag"`
	Email      string          `json:"email"`
	Protocol   string          `json:"protocol,omitempty"`
	Account    json.RawMessage `json:"account,omitempty"`
}

// RemoveUserDelta removes a single user credential from an inbound.
type RemoveUserDelta struct {
	InboundTag string `json:"inbound_tag"`
	Email      string `json:"email"`
}

// ConfigDelta holds incremental Xray changes.
type ConfigDelta struct {
	UpsertInbounds     []json.RawMessage  `json:"upsert_inbounds,omitempty"`
	RemoveInboundTags  []string           `json:"remove_inbound_tags,omitempty"`
	UpsertOutbounds    []json.RawMessage  `json:"upsert_outbounds,omitempty"`
	RemoveOutboundTags []string           `json:"remove_outbound_tags,omitempty"`
	UpsertUsers        []InboundUserDelta `json:"upsert_users,omitempty"`
	RemoveUsers        []RemoveUserDelta  `json:"remove_users,omitempty"`
	RoutingRules       []json.RawMessage  `json:"routing_rules,omitempty"`
}

// ConfigSyncPayload pushes full or incremental Xray config.
type ConfigSyncPayload struct {
	Mode        string          `json:"mode"` // "full" or "delta"
	OpID        string          `json:"op_id,omitempty"`
	Version     int64           `json:"version"`
	BaseVersion int64           `json:"base_version,omitempty"`
	ConfigHash  string          `json:"config_hash,omitempty"`
	FullConfig  json.RawMessage `json:"full_config,omitempty"`
	Delta       *ConfigDelta    `json:"delta,omitempty"`
}

// ConfigSyncResultPayload reports the agent's business ACK for xray.config.sync.
type ConfigSyncResultPayload struct {
	OK           bool   `json:"ok"`
	OpID         string `json:"op_id,omitempty"`
	ReplyTo      string `json:"reply_to,omitempty"`
	Version      int64  `json:"version"`
	Applied      int    `json:"applied"`
	NeedFullSync bool   `json:"need_full_sync,omitempty"`
	ConfigHash   string `json:"config_hash,omitempty"`
	Error        string `json:"error,omitempty"`
}

// ScanInboundsPayload triggers remote inbound discovery.
type ScanInboundsPayload struct {
	IncludeUsers bool `json:"include_users"`
}

// ScannedUser describes an existing user discovered on a remote Xray instance.
type ScannedUser struct {
	Email    string `json:"email"`
	UUIDHash string `json:"uuid_hash,omitempty"`
	Level    int    `json:"level"`
}

// ScannedInbound describes an existing inbound discovered on a remote Xray instance.
type ScannedInbound struct {
	Tag       string        `json:"tag"`
	Protocol  string        `json:"protocol"`
	Port      int           `json:"port"`
	Listen    string        `json:"listen"`
	Transport string        `json:"transport"`
	Security  string        `json:"security"`
	Users     []ScannedUser `json:"users,omitempty"`
}

// ScanResultPayload is the agent response to xray.inbounds.scan.
type ScanResultPayload struct {
	Inbounds []ScannedInbound `json:"inbounds"`
	Error    string           `json:"error,omitempty"`
}

// UserRateLimit describes merged two-tier rate limit settings for one credential email.
type UserRateLimit struct {
	Email             string `json:"email"`
	SpeedLimitBps     int64  `json:"speed_limit_bps"`
	TempSpeedLimitBps int64  `json:"temp_speed_limit_bps,omitempty"`
	DeviceLimit       int    `json:"device_limit"`
	OnlineIPLimit     int    `json:"online_ip_limit"`
	IPExceedAction    string `json:"ip_exceed_action"`
	TempUntilUnix     int64  `json:"temp_until_unix,omitempty"`
}

// RateLimitPushPayload pushes real-time rate limit updates to an agent.
type RateLimitPushPayload struct {
	Version      int64           `json:"version"`
	ReplaceAll   bool            `json:"replace_all,omitempty"`
	Users        []UserRateLimit `json:"users"`
	RemoveEmails []string        `json:"remove_emails,omitempty"`
}

// RateLimitAckPayload confirms rate limit policy application by an agent.
type RateLimitAckPayload struct {
	OK      bool   `json:"ok"`
	Version int64  `json:"version,omitempty"`
	Applied int    `json:"applied"`
	Error   string `json:"error,omitempty"`
}

// OpsExecPayload commands a whitelisted operational task.
type OpsExecPayload struct {
	TaskID string            `json:"task_id"`
	Op     string            `json:"op"`
	Params map[string]string `json:"params,omitempty"`
}

// OpsStreamPayload streams stdout/stderr/status lines back for SSE broadcasting.
type OpsStreamPayload struct {
	TaskID   string `json:"task_id"`
	Seq      uint64 `json:"seq"`
	Stream   string `json:"stream"` // stdout, stderr, status
	Line     string `json:"line"`
	Progress int    `json:"progress"`
	Done     bool   `json:"done"`
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

// RealityProbePayload asks an agent to probe candidate Reality SNI domains.
type RealityProbePayload struct {
	TaskID      string   `json:"task_id"`
	Domains     []string `json:"domains"`
	Concurrency int      `json:"concurrency"`
	TimeoutMs   int      `json:"timeout_ms"`
}

// RealityProbeResult contains one probed domain outcome.
type RealityProbeResult struct {
	Domain    string `json:"domain"`
	LatencyMs int64  `json:"latency_ms"`
	TLS13     bool   `json:"tls13"`
	H2        bool   `json:"h2"`
	ALPN      string `json:"alpn"`
	Error     string `json:"error,omitempty"`
}

// RealityProbeResponse aggregates domain probe results from an agent.
type RealityProbeResponse struct {
	TaskID  string               `json:"task_id"`
	Results []RealityProbeResult `json:"results"`
	Error   string               `json:"error,omitempty"`
}

// NginxDeployPayload pushes Nginx site config, Unix socket path, and TLS cert/key atomically.
type NginxDeployPayload struct {
	SiteID        string `json:"site_id"`
	Domain        string `json:"domain"`
	ConfigContent string `json:"config_content"`
	CertPEM       string `json:"cert_pem,omitempty"`
	KeyPEM        string `json:"key_pem,omitempty"`
	UnixSockPath  string `json:"unix_sock_path,omitempty"`
	PathCert      string `json:"path_cert,omitempty"`
	PathKey       string `json:"path_key,omitempty"`
	Reload        bool   `json:"reload"`
}

// NginxDeployResultPayload reports the outcome of nginx.deploy from an agent.
type NginxDeployResultPayload struct {
	OK         bool   `json:"ok"`
	SiteID     string `json:"site_id,omitempty"`
	RolledBack bool   `json:"rolled_back,omitempty"`
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ForwardRule represents a single port-forwarding rule synced to an agent.
type ForwardRule struct {
	ID            string `json:"id"`
	ListenAddr    string `json:"listen_addr"`
	ListenPort    int    `json:"listen_port"`
	PortEnd       int    `json:"port_end,omitempty"`
	Protocol      string `json:"protocol"` // tcp, udp, both
	TargetHost    string `json:"target_host"`
	TargetPort    int    `json:"target_port"`
	ProxyProtocol bool   `json:"proxy_protocol"`
	StickyIP      bool   `json:"sticky_ip"`
	SpeedLimitBps int64  `json:"speed_limit_bps"`
	Enabled       bool   `json:"enabled"`
}

// ForwardSyncPayload pushes port forwarding rules with auto-fallback engine choice.
type ForwardSyncPayload struct {
	Version         int64         `json:"version"`
	PreferredEngine string        `json:"preferred_engine"` // auto, nftables, iptables, relay
	Rules           []ForwardRule `json:"rules"`
}

// ForwardRuleStatus reports per-rule runtime status from an agent forward.status frame.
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

// ForwardStatusPayload reports active forwarding engine, per-rule status, and byte counters.
type ForwardStatusPayload struct {
	OK           bool                `json:"ok,omitempty"`
	Version      int64               `json:"version"`
	ActiveEngine string              `json:"active_engine"`
	RuleBytes    map[string]int64    `json:"rule_bytes,omitempty"`
	Rules        []ForwardRuleStatus `json:"rules,omitempty"`
	Error        string              `json:"error,omitempty"`
}

// PullConfigResponse is returned to Pull-mode agents on GET /api/agent/config.
type PullConfigResponse struct {
	UpToDate             bool                  `json:"up_to_date"`
	Version              int64                 `json:"version"`
	Role                 string                `json:"role"`
	XrayMode             string                `json:"xray_mode"`
	AgentDomain          string                `json:"agent_domain,omitempty"`
	BackupMasterURLs     []string              `json:"backup_master_urls,omitempty"`
	HeartbeatIntervalSec int                   `json:"heartbeat_interval_sec"`
	StatsIntervalSec     int                   `json:"stats_interval_sec"`
	PullIntervalSec      int                   `json:"pull_interval_sec"`
	Config               json.RawMessage       `json:"config,omitempty"`
	RateLimits           *RateLimitPushPayload `json:"rate_limits,omitempty"`
	PendingCommands      []Envelope            `json:"pending_commands,omitempty"`
}

// OnlineUserSnapshot tracks real-time online state for one credential email.
type OnlineUserSnapshot struct {
	Email       string   `json:"email"`
	ActiveConns int      `json:"active_conns"`
	OnlineIPs   []string `json:"online_ips"`
	PeakUpBps   int64    `json:"peak_up_bps"`
	PeakDownBps int64    `json:"peak_down_bps"`
	UpdatedAt   int64    `json:"updated_at"`
}

// ServerSnapshot holds live in-memory telemetry for a server.
type ServerSnapshot struct {
	ServerID             int64                         `json:"server_id"`
	Status               string                        `json:"status"`
	CommMode             string                        `json:"comm_mode"`
	Role                 string                        `json:"role"`
	XrayMode             string                        `json:"xray_mode"`
	Connected            bool                          `json:"connected"`
	LastSeenAt           time.Time                     `json:"last_seen_at"`
	Metrics              HeartbeatPayload              `json:"metrics"`
	OnlineUsers          map[string]OnlineUserSnapshot `json:"online_users"`
	ForwardStatus        *ForwardStatusPayload         `json:"forward_status,omitempty"`
	LastObservedBootID   string                        `json:"-"`
	RegCallbackBootID    string                        `json:"-"`
	RegCallbackFired     bool                          `json:"-"`
	DrainedBootID        string                        `json:"-"`
	DrainBootstrapped    bool                          `json:"-"`
	PendingColdBootDrain bool                          `json:"-"`
	LastPullClientVer    int64                         `json:"-"`
	HasHeartbeat         bool                          `json:"-"`
	HasPullXrayStatus    bool                          `json:"-"`
}
