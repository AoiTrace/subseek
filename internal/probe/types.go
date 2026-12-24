package probe

import (
	"context"
	"database/sql"
	"net/http"
	"time"
)

// Portal & protocol constants.
const (
	// HeaderProbeToken carries the external/public probe API token.
	HeaderProbeToken = "X-Subseek-Probe-Token"
	// SubprotocolBase is the base WebSocket subprotocol negotiated with browser/CF Worker clients.
	SubprotocolBase = "subseek-probe"
	// SubprotocolTokenPrefix encodes a probe token inside Sec-WebSocket-Protocol for browsers.
	SubprotocolTokenPrefix = "subseek-probe-token."
	// TokenPrefixLiteral identifies generated probe API tokens.
	TokenPrefixLiteral = "ssk_prb_"

	// Control message types (ARCHITECTURE_PHASE2.md section 3.4).
	MsgProbeNetcheck       = "probe.netcheck"
	MsgProbeNetcheckResult = "probe.netcheck_result"

	// Media/AI unlock categories.
	CategoryStreaming      = "streaming"
	CategoryAI             = "ai"
	CategorySocialExchange = "social_exchange"

	// Media unlock statuses.
	UnlockYes     = "yes"
	UnlockNo      = "no"
	UnlockPartial = "partial"
	UnlockUnknown = "unknown"

	// GFW consensus states.
	GFWStateNormal  = "normal"
	GFWStateBlocked = "blocked"

	// Default portal settings.
	DefaultSiteTitle           = "Subseek Status"
	DefaultPingAlertLossPct    = 5.0
	DefaultPingAlertP95Ms      = 220.0
	DefaultPingAlertJitterMs   = 40.0
	DefaultGFWMinSources       = 2
	DefaultScheduleIntervalSec = 300
	MinScheduleIntervalSec     = 30
	MaxScheduleIntervalSec     = 86400
	DefaultGFWCooldown         = 15 * time.Minute
	DefaultAlertCooldown       = 10 * time.Minute
	DefaultSampleRetention     = 8 * 24 * time.Hour
	DefaultPingRetention       = 14 * 24 * time.Hour
	DefaultEventRetention      = 30 * 24 * time.Hour
	DefaultWSPushInterval      = 5 * time.Second
	DefaultMaxWSClients        = 256
)

// UnlockItemSpec defines one canonical entry in the 24-item media/AI/exchange unlock catalog.
type UnlockItemSpec struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"` // streaming | ai | social_exchange
}

// CanonicalUnlockItems lists all 24 required unlock detection items.
var CanonicalUnlockItems = []UnlockItemSpec{
	// Streaming (12)
	{ID: "netflix", Name: "Netflix", Category: CategoryStreaming},
	{ID: "youtube_premium", Name: "YouTube Premium", Category: CategoryStreaming},
	{ID: "disney_plus", Name: "Disney+", Category: CategoryStreaming},
	{ID: "tiktok", Name: "TikTok", Category: CategoryStreaming},
	{ID: "spotify", Name: "Spotify", Category: CategoryStreaming},
	{ID: "twitch", Name: "Twitch", Category: CategoryStreaming},
	{ID: "max_hbo", Name: "Max / HBO", Category: CategoryStreaming},
	{ID: "prime_video", Name: "Prime Video", Category: CategoryStreaming},
	{ID: "hulu", Name: "Hulu", Category: CategoryStreaming},
	{ID: "bbc_iplayer", Name: "BBC iPlayer", Category: CategoryStreaming},
	{ID: "bahamut", Name: "Bahamut", Category: CategoryStreaming},
	{ID: "abema_tv", Name: "AbemaTV", Category: CategoryStreaming},
	// AI Platforms (8)
	{ID: "chatgpt", Name: "ChatGPT", Category: CategoryAI},
	{ID: "claude", Name: "Claude", Category: CategoryAI},
	{ID: "google_gemini", Name: "Google Gemini", Category: CategoryAI},
	{ID: "github_copilot", Name: "GitHub Copilot", Category: CategoryAI},
	{ID: "perplexity", Name: "Perplexity", Category: CategoryAI},
	{ID: "midjourney", Name: "Midjourney", Category: CategoryAI},
	{ID: "sora", Name: "Sora", Category: CategoryAI},
	{ID: "grok", Name: "Grok", Category: CategoryAI},
	// Social & Exchanges (4)
	{ID: "reddit", Name: "Reddit", Category: CategorySocialExchange},
	{ID: "instagram", Name: "Instagram", Category: CategorySocialExchange},
	{ID: "binance", Name: "Binance", Category: CategorySocialExchange},
	{ID: "okx", Name: "OKX", Category: CategorySocialExchange},
}

var canonicalUnlockByID = func() map[string]UnlockItemSpec {
	m := make(map[string]UnlockItemSpec, len(CanonicalUnlockItems))
	for _, item := range CanonicalUnlockItems {
		m[item.ID] = item
	}
	return m
}()

// DefaultCNPingTargets provides built-in multi-province CT/CU/CM probe anchors.
var DefaultCNPingTargets = []CNPingTarget{
	{ID: "bj-ct", Province: "北京", Carrier: "CT", Host: "bj-ct.anchor", Port: 80},
	{ID: "bj-cu", Province: "北京", Carrier: "CU", Host: "bj-cu.anchor", Port: 80},
	{ID: "bj-cm", Province: "北京", Carrier: "CM", Host: "bj-cm.anchor", Port: 80},
	{ID: "sh-ct", Province: "上海", Carrier: "CT", Host: "sh-ct.anchor", Port: 80},
	{ID: "sh-cu", Province: "上海", Carrier: "CU", Host: "sh-cu.anchor", Port: 80},
	{ID: "sh-cm", Province: "上海", Carrier: "CM", Host: "sh-cm.anchor", Port: 80},
	{ID: "gd-ct", Province: "广东", Carrier: "CT", Host: "gd-ct.anchor", Port: 80},
	{ID: "gd-cu", Province: "广东", Carrier: "CU", Host: "gd-cu.anchor", Port: 80},
	{ID: "gd-cm", Province: "广东", Carrier: "CM", Host: "gd-cm.anchor", Port: 80},
	{ID: "sc-ct", Province: "四川", Carrier: "CT", Host: "sc-ct.anchor", Port: 80},
	{ID: "sc-cu", Province: "四川", Carrier: "CU", Host: "sc-cu.anchor", Port: 80},
	{ID: "sc-cm", Province: "四川", Carrier: "CM", Host: "sc-cm.anchor", Port: 80},
}

// --- Narrow integration interfaces ---

// ServerTelemetry carries internal telemetry for a managed server.
// Host and InboundPorts are strictly internal and NEVER exposed on /api/public/*.
type ServerTelemetry struct {
	ServerID          int64
	Name              string
	Region            string // ISO2 code, e.g. "HK", "JP", "SG", "US"
	Lat               float64
	Lng               float64
	Online            bool
	Status            string // online | offline | upgrading | error
	UptimeSec         int64
	CPUPct            float64
	MemUsed           uint64
	MemTotal          uint64
	DiskUsed          uint64
	DiskTotal         uint64
	Load1             float64
	NetRxBps          float64
	NetTxBps          float64
	TrafficLimitBytes int64
	TrafficUsedUp     int64
	TrafficUsedDown   int64
	NICTotalBytes     int64 // Optional cumulative/period NIC bytes for reconciliation
	XrayTotalBytes    int64 // Optional cumulative/period Xray bytes for reconciliation
	UnattributedBytes int64 // Optional direct ledger reconciliation delta
	ResetCycle        string
	LastSeenAt        time.Time
	// Internal only - never serialized to public probe payloads.
	Host         string
	InboundPorts []int
}

// ServerTelemetrySource supplies read-only telemetry snapshots for managed servers.
type ServerTelemetrySource interface {
	ListServers(ctx context.Context) ([]ServerTelemetry, error)
}

// AgentNetcheckDispatcher sends probe.netcheck commands to an agent and waits for probe.netcheck_result.
type AgentNetcheckDispatcher interface {
	DispatchNetcheck(ctx context.Context, serverID int64, req NetcheckRequest) (*NetcheckResult, error)
}

// TopologyNode describes a node in the multi-hop topology latency graph.
type TopologyNode struct {
	ID       string  `json:"id"`
	ServerID int64   `json:"server_id"`
	Label    string  `json:"label"`
	Region   string  `json:"region"`
	Lat      float64 `json:"lat"`
	Lng      float64 `json:"lng"`
	Online   bool    `json:"online"`
	CPUPct   float64 `json:"cpu_pct"`
	MemPct   float64 `json:"mem_pct"`
	Health   string  `json:"health"` // healthy | degraded | critical | offline
}

// TopologyEdge describes a directed hop between two nodes in the topology graph.
type TopologyEdge struct {
	ID        string  `json:"id"`
	ChainID   string  `json:"chain_id,omitempty"`
	SourceID  string  `json:"source_id"`
	TargetID  string  `json:"target_id"`
	RTTMs     float64 `json:"rtt_ms"`
	LossPct   float64 `json:"loss_pct"`
	LoadPct   float64 `json:"load_pct"`
	Bandwidth float64 `json:"bandwidth_mbps,omitempty"`
	Health    string  `json:"health"` // healthy | degraded | critical | offline
}

// TopologyGraph aggregates nodes and edges for visualization.
type TopologyGraph struct {
	Nodes []TopologyNode `json:"nodes"`
	Edges []TopologyEdge `json:"edges"`
}

// TopologySource optionally supplies multi-hop forwarding topology edges (e.g. from internal/forward).
type TopologySource interface {
	GetTopology(ctx context.Context) (TopologyGraph, error)
}

// GFWAnnouncementEvent is passed to AnnouncementPublisher on consensus state transitions.
type GFWAnnouncementEvent struct {
	NodeKey        string    `json:"node_key"`
	ServerID       int64     `json:"server_id"`
	ServerName     string    `json:"server_name"`
	PreviousState  string    `json:"previous_state"`
	NewState       string    `json:"new_state"` // blocked | normal
	Action         string    `json:"action"`    // blocked | recovered
	BlockedSources int       `json:"blocked_sources"`
	ReachSources   int       `json:"reachable_sources"`
	MinSources     int       `json:"min_sources"`
	SourcesSummary string    `json:"sources_summary"`
	Detail         string    `json:"detail"`
	OccurredAt     time.Time `json:"occurred_at"`
}

// AnnouncementPublisher emits panel/TG announcements for GFW block/recovery transitions.
type AnnouncementPublisher interface {
	PublishGFWEvent(ctx context.Context, evt GFWAnnouncementEvent) error
}

// Deps groups narrow, pluggable dependencies for the probe Service.
type Deps struct {
	DB              *sql.DB
	Store           *Store
	Telemetry       ServerTelemetrySource
	Dispatcher      AgentNetcheckDispatcher
	Topology        TopologySource
	Announcer       AnnouncementPublisher
	Clock           func() time.Time
	GFWCooldown     time.Duration
	AlertCooldown   time.Duration
	SampleRetention time.Duration
	PingRetention   time.Duration
	EventRetention  time.Duration
	WSPushInterval  time.Duration
	MaxWSClients    int
	WSCheckOrigin   func(r *http.Request) bool
}

// --- probe.netcheck protocol types (ARCHITECTURE_PHASE2.md section 3.4) ---

// CNPingTarget specifies one province/carrier probe target.
type CNPingTarget struct {
	ID       string `json:"id"`
	Province string `json:"province"`
	Carrier  string `json:"carrier"` // CT | CU | CM
	Host     string `json:"host"`
	Port     int    `json:"port"`
}

// GFWTarget specifies one host:port reachability check target.
type GFWTarget struct {
	NodeKey  string `json:"node_key"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"` // tcp
}

// NetcheckRequest is dispatched via probe.netcheck to an agent.
type NetcheckRequest struct {
	TaskID         string         `json:"task_id"`
	RunCNPing      bool           `json:"run_cn_ping"`
	CNTargets      []CNPingTarget `json:"cn_targets,omitempty"`
	PingSamples    int            `json:"ping_samples,omitempty"`
	RunReturnRoute bool           `json:"run_return_route"`
	RunMediaUnlock bool           `json:"run_media_unlock"`
	UnlockItems    []string       `json:"unlock_items,omitempty"`
	GFWTargets     []GFWTarget    `json:"gfw_targets,omitempty"`
	TimeoutMs      int            `json:"timeout_ms,omitempty"`
}

// CNPingResult contains percentile latency, jitter, and packet loss for one target.
type CNPingResult struct {
	ID       string  `json:"id"`
	Province string  `json:"province"`
	Carrier  string  `json:"carrier"`
	MinMs    float64 `json:"min_ms"`
	AvgMs    float64 `json:"avg_ms"`
	P50Ms    float64 `json:"p50_ms"`
	P95Ms    float64 `json:"p95_ms"`
	JitterMs float64 `json:"jitter_ms"`
	LossPct  float64 `json:"loss_pct"`
}

// ReturnRouteResult identifies ISP return path grade and ASN for one carrier.
type ReturnRouteResult struct {
	Carrier     string   `json:"carrier"` // CT | CU | CM
	RouteCode   string   `json:"route_code"`
	RouteLabel  string   `json:"route_label"`
	ASN         string   `json:"asn"`
	HopsSummary []string `json:"hops_summary,omitempty"`
}

// MediaUnlockResult reports unlock availability and detected region for one item.
type MediaUnlockResult struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Category  string `json:"category"` // streaming | ai | social_exchange
	Status    string `json:"status"`   // yes | no | partial | unknown
	Region    string `json:"region"`
	LatencyMs int64  `json:"latency_ms"`
	Detail    string `json:"detail"`
}

// GFWCheckResult reports reachability from one observation source for one node_key.
type GFWCheckResult struct {
	NodeKey   string `json:"node_key"`
	Host      string `json:"host,omitempty"`
	Port      int    `json:"port,omitempty"`
	Reachable bool   `json:"reachable"`
	LatencyMs int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// NetcheckResult is returned by an agent as probe.netcheck_result.
type NetcheckResult struct {
	TaskID       string              `json:"task_id"`
	CheckedAt    int64               `json:"checked_at"`
	CNPing       []CNPingResult      `json:"cn_ping,omitempty"`
	ReturnRoutes []ReturnRouteResult `json:"return_routes,omitempty"`
	MediaUnlock  []MediaUnlockResult `json:"media_unlock,omitempty"`
	GFWChecks    []GFWCheckResult    `json:"gfw_checks,omitempty"`
	Error        string              `json:"error,omitempty"`
}

// --- Settings & persisted records ---

// PortalSettings maps to probe_portal_settings (singleton id=1).
// ProbeTokenHash is never serialized to JSON.
type PortalSettings struct {
	Enabled                bool      `json:"enabled"`
	DisguiseMode           bool      `json:"disguise_mode"`
	RequireTokenForAPI     bool      `json:"require_token_for_api"`
	ProbeTokenHash         string    `json:"-"`
	ProbeTokenPrefix       string    `json:"probe_token_prefix"`
	HasToken               bool      `json:"has_token"`
	SiteTitle              string    `json:"site_title"`
	GlobeEnabled           bool      `json:"globe_enabled"`
	PingAlertLossPct       float64   `json:"ping_alert_loss_pct"`
	PingAlertP95Ms         float64   `json:"ping_alert_p95_ms"`
	PingAlertJitterMs      float64   `json:"ping_alert_jitter_ms"`
	GFWConsensusMinSources int       `json:"gfw_consensus_min_sources"`
	GFWAutoAnnounce        bool      `json:"gfw_auto_announce"`
	ScheduleEnabled        bool      `json:"schedule_enabled"`
	ScheduleIntervalSec    int       `json:"schedule_interval_sec"`
	UpdatedAt              time.Time `json:"updated_at"`
}

// PortalSettingsUpdate allows partial/full updates from admin API.
type PortalSettingsUpdate struct {
	Enabled                *bool    `json:"enabled"`
	DisguiseMode           *bool    `json:"disguise_mode"`
	RequireTokenForAPI     *bool    `json:"require_token_for_api"`
	SiteTitle              *string  `json:"site_title"`
	GlobeEnabled           *bool    `json:"globe_enabled"`
	PingAlertLossPct       *float64 `json:"ping_alert_loss_pct"`
	PingAlertP95Ms         *float64 `json:"ping_alert_p95_ms"`
	PingAlertJitterMs      *float64 `json:"ping_alert_jitter_ms"`
	GFWConsensusMinSources *int     `json:"gfw_consensus_min_sources"`
	GFWAutoAnnounce        *bool    `json:"gfw_auto_announce"`
	ScheduleEnabled        *bool    `json:"schedule_enabled"`
	ScheduleIntervalSec    *int     `json:"schedule_interval_sec"`
}

// ServerSampleRecord stores one time-series telemetry snapshot.
type ServerSampleRecord struct {
	ServerID   int64     `json:"server_id"`
	SampledAt  time.Time `json:"sampled_at"`
	CPUPct     float64   `json:"cpu_pct"`
	MemPct     float64   `json:"mem_pct"`
	DiskPct    float64   `json:"disk_pct"`
	Load1      float64   `json:"load1"`
	NetRxBps   float64   `json:"net_rx_bps"`
	NetTxBps   float64   `json:"net_tx_bps"`
	UsedBytes  int64     `json:"used_bytes"`
	LimitBytes int64     `json:"limit_bytes"`
}

// CNPingRecord is a stored row from probe_cn_pings.
type CNPingRecord struct {
	ID        int64     `json:"id"`
	ServerID  int64     `json:"server_id"`
	TargetID  string    `json:"target_id"`
	Province  string    `json:"province"`
	Carrier   string    `json:"carrier"`
	MinMs     float64   `json:"min_ms"`
	AvgMs     float64   `json:"avg_ms"`
	P50Ms     float64   `json:"p50_ms"`
	P95Ms     float64   `json:"p95_ms"`
	JitterMs  float64   `json:"jitter_ms"`
	LossPct   float64   `json:"loss_pct"`
	CheckedAt time.Time `json:"checked_at"`
}

// ReturnRouteRecord is a stored row from probe_return_routes.
type ReturnRouteRecord struct {
	ServerID    int64     `json:"server_id"`
	Carrier     string    `json:"carrier"`
	RouteCode   string    `json:"route_code"`
	RouteLabel  string    `json:"route_label"`
	ASN         string    `json:"asn"`
	HopsSummary []string  `json:"hops_summary"`
	CheckedAt   time.Time `json:"checked_at"`
}

// MediaUnlockRecord is a stored row from probe_media_unlocks.
type MediaUnlockRecord struct {
	ServerID   int64     `json:"server_id"`
	ItemID     string    `json:"item_id"`
	Name       string    `json:"name"`
	Category   string    `json:"category"`
	Status     string    `json:"status"`
	Region     string    `json:"region"`
	PrevStatus string    `json:"prev_status"`
	PrevRegion string    `json:"prev_region"`
	LatencyMs  int64     `json:"latency_ms"`
	Detail     string    `json:"detail"`
	CheckedAt  time.Time `json:"checked_at"`
}

// AlertRecord is a stored threshold alert row from probe_alerts.
type AlertRecord struct {
	ID           int64     `json:"id"`
	ServerID     int64     `json:"server_id"`
	ServerName   string    `json:"server_name"`
	AlertType    string    `json:"alert_type"` // ping_loss | ping_p95 | ping_jitter
	TargetID     string    `json:"target_id"`
	Province     string    `json:"province"`
	Carrier      string    `json:"carrier"`
	MetricValue  float64   `json:"metric_value"`
	Threshold    float64   `json:"threshold"`
	Severity     string    `json:"severity"` // warning | critical
	Message      string    `json:"message"`
	Acknowledged bool      `json:"acknowledged"`
	CreatedAt    time.Time `json:"created_at"`
}

// GFWSourceObservation records the latest reachability verdict from one monitoring source.
type GFWSourceObservation struct {
	Reachable bool      `json:"reachable"`
	LatencyMs int64     `json:"latency_ms"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// GFWStateRecord tracks consensus state per node_key.
type GFWStateRecord struct {
	NodeKey           string                          `json:"node_key"`
	ServerID          int64                           `json:"server_id"`
	ServerName        string                          `json:"server_name"`
	State             string                          `json:"state"` // normal | blocked
	BlockedSources    int                             `json:"blocked_sources"`
	ReachableSources  int                             `json:"reachable_sources"`
	TotalSources      int                             `json:"total_sources"`
	ConsecutiveBlocks int                             `json:"consecutive_blocks"`
	ConsecutiveOK     int                             `json:"consecutive_ok"`
	Sources           map[string]GFWSourceObservation `json:"sources"`
	LastTransitionAt  *time.Time                      `json:"last_transition_at,omitempty"`
	LastAnnouncedAt   *time.Time                      `json:"last_announced_at,omitempty"`
	UpdatedAt         time.Time                       `json:"updated_at"`
}

// GFWEventRecord is an immutable audit record of a GFW state transition.
type GFWEventRecord struct {
	ID             int64     `json:"id"`
	NodeKey        string    `json:"node_key"`
	ServerID       int64     `json:"server_id"`
	ServerName     string    `json:"server_name"`
	PreviousState  string    `json:"previous_state"`
	NewState       string    `json:"new_state"`
	Action         string    `json:"action"` // blocked | recovered
	BlockedSources int       `json:"blocked_sources"`
	ReachSources   int       `json:"reachable_sources"`
	SourcesSummary string    `json:"sources_summary"`
	Detail         string    `json:"detail"`
	Announced      bool      `json:"announced"`
	OccurredAt     time.Time `json:"occurred_at"`
}

// --- Public API DTOs (strictly sanitized) ---

// PublicProbeMode is returned unauthenticated by GET /api/public/probe-mode.
type PublicProbeMode struct {
	Enabled       bool   `json:"enabled"`
	DisguiseMode  bool   `json:"disguise_mode"`
	SiteTitle     string `json:"site_title"`
	Title         string `json:"title"`
	GlobeEnabled  bool   `json:"globe_enabled"`
	TokenRequired bool   `json:"token_required"`
}

// UnlockSummary aggregates the 24-item unlock status for public display.
type UnlockSummary struct {
	Total       int      `json:"total"`
	Unlocked    int      `json:"unlocked"`
	Partial     int      `json:"partial"`
	StreamingOK int      `json:"streaming_ok"`
	AIOK        int      `json:"ai_ok"`
	Regions     []string `json:"regions,omitempty"`
}

// PublicProbeServer is strictly sanitized: NEVER contains IP, Host, AgentDomain,
// TokenHash, TokenPrefix, HMACSecret, or Xray inbound ports.
type PublicProbeServer struct {
	ID            int64             `json:"id"`
	Name          string            `json:"name"`
	Region        string            `json:"region"`
	Lat           float64           `json:"lat"`
	Lng           float64           `json:"lng"`
	Online        bool              `json:"online"`
	Status        string            `json:"status"`
	UptimeSec     int64             `json:"uptime_sec"`
	CPUPct        float64           `json:"cpu_pct"`
	MemPct        float64           `json:"mem_pct"`
	MemUsedBytes  uint64            `json:"mem_used_bytes"`
	MemTotalBytes uint64            `json:"mem_total_bytes"`
	DiskPct       float64           `json:"disk_pct"`
	Load1         float64           `json:"load1"`
	NetRxBps      float64           `json:"net_rx_bps"`
	NetTxBps      float64           `json:"net_tx_bps"`
	TrafficPct    float64           `json:"traffic_pct"`
	TrafficUsed   int64             `json:"traffic_used_bytes"`
	TrafficLimit  int64             `json:"traffic_limit_bytes"`
	ReturnBadges  map[string]string `json:"return_badges"` // carrier -> short badge label
	UnlockSummary UnlockSummary     `json:"unlock_summary"`
	UpdatedAt     time.Time         `json:"updated_at"`
}

// ProbeSeriesPoint represents one telemetry curve sample.
type ProbeSeriesPoint struct {
	Timestamp string  `json:"timestamp"`
	CPUPct    float64 `json:"cpu_pct"`
	MemPct    float64 `json:"mem_pct"`
	DiskPct   float64 `json:"disk_pct"`
	Load1     float64 `json:"load1"`
	NetRxBps  float64 `json:"net_rx_bps"`
	NetTxBps  float64 `json:"net_tx_bps"`
}

// ProbePingSeriesPoint represents one CN ping percentile curve sample.
type ProbePingSeriesPoint struct {
	Timestamp string  `json:"timestamp"`
	TargetID  string  `json:"target_id"`
	Province  string  `json:"province"`
	Carrier   string  `json:"carrier"`
	MinMs     float64 `json:"min_ms"`
	AvgMs     float64 `json:"avg_ms"`
	P50Ms     float64 `json:"p50_ms"`
	P95Ms     float64 `json:"p95_ms"`
	JitterMs  float64 `json:"jitter_ms"`
	LossPct   float64 `json:"loss_pct"`
}

// ProbeSeriesResponse is returned by GET /api/public/probe-series.
type ProbeSeriesResponse struct {
	ServerID  int64                  `json:"server_id"`
	Window    string                 `json:"window"`
	Telemetry []ProbeSeriesPoint     `json:"telemetry"`
	Pings     []ProbePingSeriesPoint `json:"pings"`
}

// --- PRO 7 Insights DTOs ---

// QuotaBurnInsight predicts exhaustion days from recent traffic slope.
type QuotaBurnInsight struct {
	ServerID        int64   `json:"server_id"`
	ServerName      string  `json:"server_name"`
	Region          string  `json:"region"`
	UsedBytes       int64   `json:"used_bytes"`
	LimitBytes      int64   `json:"limit_bytes"`
	UsagePct        float64 `json:"usage_pct"`
	BurnBytesPerDay float64 `json:"burn_bytes_per_day"`
	DaysRemaining   float64 `json:"days_remaining"` // -1 when unlimited or zero burn
	EstimatedExhaust string `json:"estimated_exhaust,omitempty"`
	RiskLevel       string  `json:"risk_level"` // exhausted | critical | warning | watch | safe | unlimited
	SampleWindowHrs float64 `json:"sample_window_hours"`
}

// CarrierQualityScore summarizes CT/CU/CM quality (0-100) for a server.
type CarrierQualityScore struct {
	ServerID           int64              `json:"server_id"`
	ServerName         string             `json:"server_name"`
	Region             string             `json:"region"`
	OverallScore       float64            `json:"overall_score"`
	CarrierScores      map[string]float64 `json:"carrier_scores"` // CT/CU/CM -> 0..100
	WeakestCarrier     string             `json:"weakest_carrier"`
	BottleneckProvince string             `json:"bottleneck_province"`
	AvgP95Ms           float64            `json:"avg_p95_ms"`
	AvgLossPct         float64            `json:"avg_loss_pct"`
	AvgJitterMs        float64            `json:"avg_jitter_ms"`
}

// CarrierQualityOverview bundles fleet and per-server CT/CU/CM scoring.
type CarrierQualityOverview struct {
	FleetScores    map[string]float64    `json:"fleet_scores"`
	WeakestCarrier string                `json:"weakest_carrier"`
	Servers        []CarrierQualityScore `json:"servers"`
}

// PeakCongestionInsight compares evening peak (20:00-23:59 CST) vs off-peak.
type PeakCongestionInsight struct {
	ServerID         int64   `json:"server_id"`
	ServerName       string  `json:"server_name"`
	PeakP95Ms        float64 `json:"peak_p95_ms"`
	OffPeakP95Ms     float64 `json:"off_peak_p95_ms"`
	PeakLossPct      float64 `json:"peak_loss_pct"`
	OffPeakLossPct   float64 `json:"off_peak_loss_pct"`
	LatencyRatio     float64 `json:"latency_ratio"`
	LossDeltaPct     float64 `json:"loss_delta_pct"`
	CongestionIndex  float64 `json:"congestion_index"`
	Severity         string  `json:"severity"` // normal | moderate | severe | insufficient_data
	InsufficientData bool    `json:"insufficient_data"`
}

// ReturnRouteMatrixRow maps one server's CT/CU/CM return grades.
type ReturnRouteMatrixRow struct {
	ServerID   int64                        `json:"server_id"`
	ServerName string                       `json:"server_name"`
	Region     string                       `json:"region"`
	Carriers   map[string]ReturnRouteDetail `json:"carriers"`
}

// ReturnRouteDetail describes one carrier return route grade.
type ReturnRouteDetail struct {
	RouteCode  string `json:"route_code"`
	RouteLabel string `json:"route_label"`
	ASN        string `json:"asn"`
	Tier       string `json:"tier"` // premium | optimized | standard | unknown
}

// ReturnRouteMatrix summarizes route grade distribution across fleet.
type ReturnRouteMatrix struct {
	TierCounts map[string]int         `json:"tier_counts"`
	CodeCounts map[string]int         `json:"code_counts"`
	Rows       []ReturnRouteMatrixRow `json:"rows"`
}

// UnlockDriftItem identifies region mismatch or unlock drop on one server/item.
type UnlockDriftItem struct {
	ServerID       int64  `json:"server_id"`
	ServerName     string `json:"server_name"`
	DeclaredRegion string `json:"declared_region"`
	ItemID         string `json:"item_id"`
	ItemName       string `json:"item_name"`
	Category       string `json:"category"`
	Status         string `json:"status"`
	PrevStatus     string `json:"prev_status"`
	Region         string `json:"region"`
	PrevRegion     string `json:"prev_region"`
	Kind           string `json:"kind"` // region_drift | unlock_drop
}

// ServerUnlockCoverage reports per-server coverage out of 24 canonical items.
type ServerUnlockCoverage struct {
	ServerID    int64   `json:"server_id"`
	ServerName  string  `json:"server_name"`
	Region      string  `json:"region"`
	Unlocked    int     `json:"unlocked"`
	Partial     int     `json:"partial"`
	Total       int     `json:"total"`
	CoveragePct float64 `json:"coverage_pct"`
	StreamingOK int     `json:"streaming_ok"`
	AIOK        int     `json:"ai_ok"`
	SocialOK    int     `json:"social_ok"`
}

// UnlockInsightBundle aggregates 24-item coverage, drift, and drop detection.
type UnlockInsightBundle struct {
	TotalItems       int                    `json:"total_items"`
	FleetCoveragePct float64                `json:"fleet_coverage_pct"`
	CategoryCoverage map[string]float64     `json:"category_coverage_pct"`
	Servers          []ServerUnlockCoverage `json:"servers"`
	Drifts           []UnlockDriftItem      `json:"drifts"`
}

// ReconciliationInsight flags servers with excessive NIC vs Xray traffic discrepancy.
type ReconciliationInsight struct {
	ServerID          int64   `json:"server_id"`
	ServerName        string  `json:"server_name"`
	NICBytes          int64   `json:"nic_bytes"`
	XrayBytes         int64   `json:"xray_bytes"`
	UnattributedBytes int64   `json:"unattributed_bytes"`
	DiffRatioPct      float64 `json:"diff_ratio_pct"`
	Anomaly           bool    `json:"anomaly"`
	Severity          string  `json:"severity"` // ok | warning | critical | unavailable
}

// InsightsResponse bundles all 7 PRO insights plus the multi-hop topology graph.
type InsightsResponse struct {
	GeneratedAt            time.Time               `json:"generated_at"`
	QuotaBurn              []QuotaBurnInsight      `json:"quota_burn"`
	CarrierQuality         CarrierQualityOverview  `json:"carrier_quality"`
	PeakCongestion         []PeakCongestionInsight `json:"peak_congestion"`
	ReturnRouteMatrix      ReturnRouteMatrix       `json:"return_route_matrix"`
	UnlockInsights         UnlockInsightBundle     `json:"unlock_insights"`
	TrafficReconciliation  []ReconciliationInsight `json:"traffic_reconciliation"`
	Topology               TopologyGraph           `json:"topology"`
}

// NetcheckRunRequest triggers an on-demand probe.netcheck execution.
type NetcheckRunRequest struct {
	ServerID       int64    `json:"server_id"` // 0 = all online servers
	RunCNPing      *bool    `json:"run_cn_ping,omitempty"`
	RunReturnRoute *bool    `json:"run_return_route,omitempty"`
	RunMediaUnlock *bool    `json:"run_media_unlock,omitempty"`
	GFWTargets     []GFWTarget `json:"gfw_targets,omitempty"`
	PingSamples    int      `json:"ping_samples,omitempty"`
	TimeoutMs      int      `json:"timeout_ms,omitempty"`
}

// NetcheckRunSummary summarizes a dispatched netcheck batch.
type NetcheckRunSummary struct {
	CheckedServers int      `json:"checked_servers"`
	FailedServers  int      `json:"failed_servers"`
	NewAlerts      int      `json:"new_alerts"`
	GFWEvents      int      `json:"gfw_events"`
	Errors         []string `json:"errors,omitempty"`
}

// OverviewResponse bundles admin probe dashboard data in one round trip.
type OverviewResponse struct {
	Settings         PortalSettings      `json:"settings"`
	SchedulerRunning bool                `json:"scheduler_running"`
	WSClients        int                 `json:"ws_clients"`
	Servers          []PublicProbeServer `json:"servers"`
	LatestPings      []CNPingRecord      `json:"latest_pings"`
	ReturnRoutes     []ReturnRouteRecord `json:"return_routes"`
	MediaUnlocks     []MediaUnlockRecord `json:"media_unlocks"`
	Alerts           []AlertRecord       `json:"alerts"`
	GFWStates        []GFWStateRecord    `json:"gfw_states"`
	GFWEvents        []GFWEventRecord    `json:"gfw_events"`
	UnlockCatalog    []UnlockItemSpec    `json:"unlock_catalog"`
}
