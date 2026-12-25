package ledger

import (
	"context"
	"errors"
	"time"
)

// Special internal forward_chain_id marking NIC reconciliation rows so they never double-count
// with per-user or per-inbound Xray traffic aggregations.
const NICReconcileChainID = "__nic_reconcile__"

// The 8 supported traffic ledger dimensions.
const (
	DimServer       = "server"
	DimUser         = "user"
	DimNode         = "node"
	DimIP           = "ip"
	DimPeakSpeed    = "peak_speed"
	DimForward      = "forward"
	DimHopChain     = "hop_chain"
	DimUnattributed = "unattributed"
)

var (
	ErrInvalidDimension = errors.New("ledger: invalid dimension")
	ErrInvalidInput     = errors.New("ledger: invalid input")
	ErrForbidden        = errors.New("ledger: forbidden")
)

// NICDelta reports raw host network interface deltas from /proc/net/dev.
type NICDelta struct {
	RXBytes int64 `json:"rx"`
	TXBytes int64 `json:"tx"`
}

// InboundDelta reports per-inbound Xray byte increments.
type InboundDelta struct {
	Tag       string `json:"tag"`
	InboundID int64  `json:"inbound_id,omitempty"`
	UpBytes   int64  `json:"up_bytes"`
	DownBytes int64  `json:"down_bytes"`
}

// HopEntry represents one hop in a multi-hop forwarding chain.
type HopEntry struct {
	HopIndex    int   `json:"hop_index"`
	HopServerID int64 `json:"hop_server_id"`
}

// UserDelta carries per-user traffic/peak/online-IP deltas for ledger ingestion.
type UserDelta struct {
	Email          string     `json:"email"`
	Username       string     `json:"username,omitempty"`
	UserPackageID  int64      `json:"user_package_id,omitempty"`
	InboundTag     string     `json:"inbound_tag,omitempty"`
	InboundID      int64      `json:"inbound_id,omitempty"`
	ForwardChainID string     `json:"forward_chain_id,omitempty"`
	UpBytes        int64      `json:"up_bytes"`
	DownBytes      int64      `json:"down_bytes"`
	BilledBytes    int64      `json:"billed_bytes,omitempty"`
	BilledKnown    bool       `json:"billed_known,omitempty"`
	Unattributed   bool       `json:"unattributed,omitempty"`
	PeakUpBPS      int64      `json:"peak_up_bps,omitempty"`
	PeakDownBPS    int64      `json:"peak_down_bps,omitempty"`
	ActiveConns    int        `json:"active_conns,omitempty"`
	OnlineIPs      []string   `json:"online_ips,omitempty"`
	Hops           []HopEntry `json:"hops,omitempty"`
}

// StatsReport represents the ledger ingestion input derived from Agent stats.report.
type StatsReport struct {
	ServerID      int64          `json:"server_id"`
	WindowStart   time.Time      `json:"window_start"`
	WindowEnd     time.Time      `json:"window_end"`
	UserDeltas    []UserDelta    `json:"user_deltas"`
	InboundDeltas []InboundDelta `json:"inbound_deltas"`
	NICDelta      NICDelta       `json:"nic_delta"`
}

// Filter configures date/entity filters and pagination for ledger & dashboard queries.
type Filter struct {
	Dimension     string `json:"dimension"`
	StartDate     string `json:"start_date"` // YYYY-MM-DD (UTC)
	EndDate       string `json:"end_date"`   // YYYY-MM-DD (UTC)
	ServerID      int64  `json:"server_id,omitempty"`
	Username      string `json:"username,omitempty"`
	UserPackageID int64  `json:"user_package_id,omitempty"`
	InboundID     int64  `json:"inbound_id,omitempty"`
	SortBy        string `json:"sort_by,omitempty"`
	SortDir       string `json:"sort_dir,omitempty"` // asc | desc
	Weighted      *bool  `json:"weighted,omitempty"`
	Granularity   string `json:"granularity,omitempty"` // daily | hourly
	Page          int    `json:"page"`
	PageSize      int    `json:"page_size"`
}

// LedgerRow is a unified row returned across all 8 dimensions.
type LedgerRow struct {
	LedgerDate           string  `json:"ledger_date,omitempty"`
	LedgerHour           string  `json:"ledger_hour,omitempty"`
	ServerID             int64   `json:"server_id,omitempty"`
	ServerName           string  `json:"server_name,omitempty"`
	Username             string  `json:"username,omitempty"`
	UserPackageID        int64   `json:"user_package_id,omitempty"`
	InboundID            int64   `json:"inbound_id,omitempty"`
	InboundTag           string  `json:"inbound_tag,omitempty"`
	ForwardChainID       string  `json:"forward_chain_id,omitempty"`
	ClientIP             string  `json:"client_ip,omitempty"`
	IPRegion             string  `json:"ip_region,omitempty"`
	HopIndex             int     `json:"hop_index,omitempty"`
	HopServerID          int64   `json:"hop_server_id,omitempty"`
	UplinkBytes          int64   `json:"uplink_bytes"`
	DownlinkBytes        int64   `json:"downlink_bytes"`
	RawTotalBytes        int64   `json:"raw_total_bytes,omitempty"`
	BilledBytes          int64   `json:"billed_bytes"`
	PeakUpBPS           int64   `json:"peak_up_bps,omitempty"`
	PeakDownBPS         int64   `json:"peak_down_bps,omitempty"`
	PeakBPS             int64   `json:"peak_bps,omitempty"`
	ConnCount           int     `json:"conn_count,omitempty"`
	XrayTotalBytes      int64   `json:"xray_total_bytes,omitempty"`
	NICTotalBytes       int64   `json:"nic_total_bytes,omitempty"`
	UnattributedBytes   int64   `json:"unattributed_bytes,omitempty"`
	UnattributedRatioPct float64 `json:"unattributed_ratio_pct,omitempty"`
}

// LedgerPage is the paginated response of QueryLedger.
type LedgerPage struct {
	Dimension string      `json:"dimension"`
	Page      int         `json:"page"`
	PageSize  int         `json:"page_size"`
	Total     int         `json:"total"`
	Rows      []LedgerRow `json:"rows"`
}

// TrendPoint represents one hourly or daily bucket in Overview dashboard view.
type TrendPoint struct {
	Bucket        string `json:"bucket"` // YYYY-MM-DD or YYYY-MM-DDTHH:00Z
	UplinkBytes   int64  `json:"uplink_bytes"`
	DownlinkBytes int64  `json:"downlink_bytes"`
	BilledBytes   int64  `json:"billed_bytes"`
}

// OverviewView is Dashboard View 1: global totals, active users, online IPs, and trend curves.
type OverviewView struct {
	StartDate         string       `json:"start_date"`
	EndDate           string       `json:"end_date"`
	TotalUplinkBytes  int64        `json:"total_uplink_bytes"`
	TotalDownlinkBytes int64       `json:"total_downlink_bytes"`
	TotalBilledBytes  int64        `json:"total_billed_bytes"`
	UnattributedBytes int64        `json:"unattributed_bytes"`
	ActiveUsers       int          `json:"active_users"`
	OnlineIPs         int          `json:"online_ips"`
	DailyTrend        []TrendPoint `json:"daily_trend"`
	HourlyTrend       []TrendPoint `json:"hourly_trend"`
}

// ServerQuotaForecast is a single point in Dashboard View 2 scatter plot.
type ServerQuotaForecast struct {
	ServerID           int64      `json:"server_id"`
	ServerName         string     `json:"server_name"`
	TrafficDirection   string     `json:"traffic_direction"`
	LimitBytes         int64      `json:"limit_bytes"`
	UsedBytes          int64      `json:"used_bytes"`
	RemainingBytes     int64      `json:"remaining_bytes"`
	UsagePct           float64    `json:"usage_pct"`
	DailyBurnBytes     float64    `json:"daily_burn_bytes"`
	RemainingDays      *float64   `json:"remaining_days,omitempty"`
	PredictedExhaustAt *time.Time `json:"predicted_exhaust_at,omitempty"`
	RSquared           float64    `json:"r_squared"`
	Unlimited          bool       `json:"unlimited"`
	RiskLevel          string     `json:"risk_level"` // unlimited | exhausted | critical | warning | watch | safe
}

// QuotaForecastView is Dashboard View 2 response.
type QuotaForecastView struct {
	LookbackDays int                   `json:"lookback_days"`
	GeneratedAt  time.Time             `json:"generated_at"`
	Servers      []ServerQuotaForecast `json:"servers"`
}

// CalendarExpiringUser identifies a user package expiring on a calendar date.
type CalendarExpiringUser struct {
	UserPackageID int64  `json:"user_package_id"`
	Username      string `json:"username"`
	Label         string `json:"label"`
	PackageName   string `json:"package_name"`
	ExpiresAt     string `json:"expires_at"`
}

// CalendarRenewingServer identifies a server whose hosting renewal expires on a calendar date.
type CalendarRenewingServer struct {
	ServerID        int64   `json:"server_id"`
	ServerName      string  `json:"server_name"`
	ExpiresAt       string  `json:"expires_at"`
	RenewalPrice    float64 `json:"renewal_price"`
	RenewalCurrency string  `json:"renewal_currency"`
	RenewalCycle    string  `json:"renewal_cycle"`
}

// CalendarDay represents one day in Dashboard View 3 (60-day renewal calendar).
type CalendarDay struct {
	Date             string                   `json:"date"`
	ExpiringCount    int                      `json:"expiring_count"`
	ExpiringUsers    []CalendarExpiringUser   `json:"expiring_users,omitempty"`
	ResetServerCount int                      `json:"reset_server_count"`
	ResetServerNames []string                 `json:"reset_server_names,omitempty"`
	RenewServerCount int                      `json:"renew_server_count"`
	RenewingServers  []CalendarRenewingServer `json:"renewing_servers,omitempty"`
}

// RenewalCalendarView is Dashboard View 3 response.
type RenewalCalendarView struct {
	StartDate string        `json:"start_date"`
	Days      int           `json:"days"`
	Calendar  []CalendarDay `json:"calendar"`
}

// TreemapNode represents a child Xray inbound node inside a server node.
type TreemapNode struct {
	InboundID      int64   `json:"inbound_id"`
	InboundTag     string  `json:"inbound_tag"`
	Remark         string  `json:"remark"`
	Protocol       string  `json:"protocol"`
	Multiplier     float64 `json:"multiplier"`
	UplinkBytes    int64   `json:"uplink_bytes"`
	DownlinkBytes  int64   `json:"downlink_bytes"`
	RawTotalBytes  int64   `json:"raw_total_bytes"`
	BilledBytes    int64   `json:"billed_bytes"`
	ServerSharePct float64 `json:"server_share_pct"`
	GlobalSharePct float64 `json:"global_share_pct"`
}

// TreemapServer represents a server parent node in Dashboard View 4.
type TreemapServer struct {
	ServerID       int64         `json:"server_id"`
	ServerName     string        `json:"server_name"`
	UplinkBytes    int64         `json:"uplink_bytes"`
	DownlinkBytes  int64         `json:"downlink_bytes"`
	RawTotalBytes  int64         `json:"raw_total_bytes"`
	BilledBytes    int64         `json:"billed_bytes"`
	GlobalSharePct float64       `json:"global_share_pct"`
	Nodes          []TreemapNode `json:"nodes"`
}

// NodeTreemapView is Dashboard View 4 response.
type NodeTreemapView struct {
	StartDate          string          `json:"start_date"`
	EndDate            string          `json:"end_date"`
	TotalRawBytes      int64           `json:"total_raw_bytes"`
	TotalBilledBytes   int64           `json:"total_billed_bytes"`
	Servers            []TreemapServer `json:"servers"`
}

// DailyLedgerUpsert is the persistence payload for traffic_ledger_daily.
type DailyLedgerUpsert struct {
	LedgerDate        string
	ServerID          int64
	Username          string
	UserPackageID     int64
	InboundID         int64
	ForwardChainID    string
	UplinkBytes       int64
	DownlinkBytes     int64
	BilledBytes       int64
	PeakUpBPS         int64
	PeakDownBPS       int64
	UnattributedBytes int64
}

// IPHopUpsert is the persistence payload for traffic_ledger_ip_hops.
type IPHopUpsert struct {
	LedgerDate    string
	ServerID      int64
	Username      string
	UserPackageID int64
	InboundID     int64
	ClientIP      string
	IPRegion      string
	HopIndex      int
	HopServerID   int64
	UplinkBytes   int64
	DownlinkBytes int64
	BilledBytes   int64
	ConnCount     int
	PeakBPS       int64
	SeenAt        time.Time
}

// HourlyLedgerUpsert is the persistence payload for traffic_ledger_hourly.
type HourlyLedgerUpsert struct {
	LedgerHour    string
	ServerID      int64
	Username      string
	UserPackageID int64
	InboundID     int64
	UplinkBytes   int64
	DownlinkBytes int64
	BilledBytes   int64
	PeakUpBPS     int64
	PeakDownBPS   int64
}

// ServerQuotaRecord carries server quota and hosting renewal metadata used in forecast & calendar calculation.
type ServerQuotaRecord struct {
	ServerID         int64
	ServerName       string
	TrafficDirection string
	LimitBytes       int64
	UsedUpBytes      int64
	UsedDownBytes    int64
	ResetCycle       string
	ResetDay         int
	ExpiresAt        *time.Time
	RenewalPrice     float64
	RenewalCurrency  string
	RenewalCycle     string
}

// DailyUsagePoint holds one day's total byte consumption for a server.
type DailyUsagePoint struct {
	Date  string
	Bytes int64
}

// ExpiringUserPackageRecord carries user package expiry details for calendar aggregation.
type ExpiringUserPackageRecord struct {
	UserPackageID int64
	Username      string
	Label         string
	PackageName   string
	ExpiresAt     time.Time
}

// LedgerStore abstracts persistence for traffic_ledger_daily, traffic_ledger_ip_hops, and dashboard metadata.
type LedgerStore interface {
	ResolveUserPackageByEmail(ctx context.Context, email string) (username string, userPackageID int64, found bool, err error)
	ResolveInboundID(ctx context.Context, serverID int64, tag string) (int64, error)
	VerifyUserPackageOwner(ctx context.Context, userPackageID int64, username string) (bool, error)

	UpsertDailyLedger(ctx context.Context, row DailyLedgerUpsert) error
	UpsertIPHop(ctx context.Context, row IPHopUpsert) error

	QueryLedger(ctx context.Context, filter Filter) (*LedgerPage, error)
	GetOverviewTotals(ctx context.Context, filter Filter) (OverviewView, error)
	ListDailyTrend(ctx context.Context, filter Filter) ([]TrendPoint, error)
	ListServerQuotaRecords(ctx context.Context) ([]ServerQuotaRecord, error)
	ListServerDailyUsage(ctx context.Context, serverID int64, startDate, endDate string) ([]DailyUsagePoint, error)
	ListExpiringUserPackages(ctx context.Context, start, end time.Time) ([]ExpiringUserPackageRecord, error)
	ListNodeTreemapRows(ctx context.Context, filter Filter) ([]TreemapServer, int64, int64, error)
}
