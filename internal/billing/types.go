package billing

import (
	"context"
	"errors"
	"time"
)

// Package billing directions.
const (
	BillingDirectionDown = "down"
	BillingDirectionBoth = "both"
)

// Package cycle reset modes.
const (
	ResetModeNone     = "none"
	ResetModeBindDay  = "bind_day"
	ResetModeFixedDay = "fixed_day"
)

// UserPackage lifecycle statuses.
const (
	StatusActive    = "active"
	StatusExpired   = "expired"
	StatusExhausted = "exhausted"
	StatusDisabled  = "disabled"
	StatusDegraded  = "degraded"
)

// IP exceed actions.
const (
	IPExceedReject     = "reject"
	IPExceedKickOldest = "kick_oldest"
)

// Redeem code purposes.
const (
	RedeemPurposeRegister    = "register"
	RedeemPurposeRenew       = "renew"
	RedeemPurposeBindPackage = "bind_package"
)

// Sentinel errors returned by billing operations.
var (
	ErrNotFound            = errors.New("billing: resource not found")
	ErrForbidden           = errors.New("billing: forbidden")
	ErrInvalidInput        = errors.New("billing: invalid input")
	ErrCodeNotFound        = errors.New("billing: redeem code not found")
	ErrCodeDisabled        = errors.New("billing: redeem code disabled")
	ErrCodeExpired         = errors.New("billing: redeem code expired")
	ErrCodeExhausted       = errors.New("billing: redeem code exhausted")
	ErrPackageDisabled     = errors.New("billing: package disabled")
	ErrFallbackUnavailable = errors.New("billing: fallback package unavailable")
)

// Package represents a row in the packages table.
type Package struct {
	ID                int64     `json:"id"`
	Name              string    `json:"name"`
	Description       string    `json:"description"`
	TrafficLimitBytes int64     `json:"traffic_limit_bytes"`
	BillingDirection  string    `json:"billing_direction"`
	DurationDays      int       `json:"duration_days"`
	ResetMode         string    `json:"reset_mode"`
	ResetDay          int       `json:"reset_day"`
	SpeedLimitMbps    float64   `json:"speed_limit_mbps"`
	DeviceLimit       int       `json:"device_limit"`
	OnlineIPLimit     int       `json:"online_ip_limit"`
	IPExceedAction    string    `json:"ip_exceed_action"`
	FallbackPackageID *int64    `json:"fallback_package_id,omitempty"`
	AllowRoutedExit   bool      `json:"allow_routed_exit"`
	MaxRoutedExits    int       `json:"max_routed_exits"`
	AllowSelfForward  bool      `json:"allow_self_forward"`
	MaxForwardRules   int       `json:"max_forward_rules"`
	ForwardMultiplier    float64           `json:"forward_multiplier"`
	ClientTemplates      map[string]string `json:"client_templates,omitempty"`
	BindAllNodes         bool              `json:"bind_all_nodes"`
	BillLandingNodes     bool              `json:"bill_landing_nodes"`
	NaturalDayRenew      bool              `json:"natural_day_renew"`
	AllowedForwardChains []string          `json:"allowed_forward_chains,omitempty"`
	Enabled              bool              `json:"enabled"`
	SortOrder         int       `json:"sort_order"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// PackageNodeSetting represents a row in package_node_settings.
type PackageNodeSetting struct {
	ID                 int64   `json:"id"`
	PackageID          int64   `json:"package_id"`
	InboundID          int64   `json:"inbound_id"`
	CustomName         string  `json:"custom_name"`
	SortOrder          int     `json:"sort_order"`
	MultiplierOverride float64 `json:"multiplier_override"` // -1 = inherit inbound.traffic_multiplier
	SpeedOverrideMbps  float64 `json:"speed_override_mbps"` // -1 = inherit package
	Enabled            bool    `json:"enabled"`
}

// InboundNodeInfo holds joined xray_inbounds + servers + package_node_settings metadata.
type InboundNodeInfo struct {
	SettingID          int64   `json:"setting_id"`
	PackageID          int64   `json:"package_id"`
	InboundID          int64   `json:"inbound_id"`
	ServerID           int64   `json:"server_id"`
	ServerName         string  `json:"server_name"`
	ServerHost         string  `json:"server_host"`
	InboundTag         string  `json:"inbound_tag"`
	InboundRemark      string  `json:"inbound_remark"`
	Protocol           string  `json:"protocol"`
	Transport          string  `json:"transport"`
	Security           string  `json:"security"`
	Listen             string  `json:"listen"`
	Port               int     `json:"port"`
	PortRange          string  `json:"port_range"`
	SettingsJSON       string  `json:"settings_json"`
	StreamJSON         string  `json:"stream_json"`
	TrafficMultiplier  float64 `json:"traffic_multiplier"`
	InboundEnabled     bool    `json:"inbound_enabled"`
	CustomName         string  `json:"custom_name"`
	SortOrder          int     `json:"sort_order"`
	MultiplierOverride float64 `json:"multiplier_override"`
	SpeedOverrideMbps  float64 `json:"speed_override_mbps"`
	SettingEnabled     bool    `json:"setting_enabled"`
}

// UserPackage represents a row in user_packages (multi-package carpooling instance).
type UserPackage struct {
	ID                int64      `json:"id"`
	Username          string     `json:"username"`
	PackageID         int64      `json:"package_id"`
	PackageName       string     `json:"package_name,omitempty"`
	Label             string     `json:"label"`
	CredentialEmail   string     `json:"credential_email"` // globally unique p<id>-<username>
	CredentialUUID    string     `json:"credential_uuid"`
	CredentialSecret  string     `json:"credential_secret"`
	Status            string     `json:"status"`
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"` // 0 = inherit package default
	EffectiveLimit    int64      `json:"effective_limit_bytes"`
	TrafficUsedUp     int64      `json:"traffic_used_up"`
	TrafficUsedDown   int64      `json:"traffic_used_down"`
	TrafficBilled     int64      `json:"traffic_billed"`
	SpeedOverrideMbps float64    `json:"speed_override_mbps"` // -1 = inherit, 0 = unlimited, >0 = override
	DeviceOverride    int        `json:"device_override"`     // -1 = inherit, 0 = unlimited, >0 = override
	OnlineIPOverride  int        `json:"online_ip_override"`  // -1 = inherit, 0 = unlimited, >0 = override
	SubShortCode      string     `json:"sub_short_code"`
	StartedAt         time.Time  `json:"started_at"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	CycleResetAt      *time.Time `json:"cycle_reset_at,omitempty"`
	DegradedToID      *int64     `json:"degraded_to_id,omitempty"`
	CredentialsSynced bool       `json:"credentials_synced"`
	AuthGeneration    int64      `json:"auth_generation,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// EffectiveTrafficLimit resolves the active traffic quota (0 = unlimited).
func EffectiveTrafficLimit(userLimit, packageLimit int64) int64 {
	if userLimit > 0 {
		return userLimit
	}
	if packageLimit > 0 {
		return packageLimit
	}
	return 0
}

// RedeemUseRecord records a single redemption event inside redeem_codes.used_by_json.
type RedeemUseRecord struct {
	Username      string    `json:"username"`
	UsedAt        time.Time `json:"used_at"`
	UserPackageID int64     `json:"user_package_id,omitempty"`
}

// RedeemCode represents a row in redeem_codes.
type RedeemCode struct {
	ID           int64             `json:"id"`
	Code         string            `json:"code"`
	Purpose      string            `json:"purpose"`
	PackageID    *int64            `json:"package_id,omitempty"`
	DurationDays int               `json:"duration_days"`
	TrafficBytes int64             `json:"traffic_bytes"`
	MaxUses      int               `json:"max_uses"`
	UsedCount    int               `json:"used_count"`
	BatchTag     string            `json:"batch_tag"`
	ExpiresAt    *time.Time        `json:"expires_at,omitempty"`
	CreatedBy    string            `json:"created_by"`
	UsedBy       []RedeemUseRecord `json:"used_by"`
	Enabled      bool              `json:"enabled"`
	CreatedAt    time.Time         `json:"created_at"`
}

// InboundTarget identifies a server Xray inbound where user credentials must be synced or removed.
type InboundTarget struct {
	ServerID   int64  `json:"server_id"`
	InboundID  int64  `json:"inbound_id"`
	InboundTag string `json:"inbound_tag"`
	Protocol   string `json:"protocol"`
}

// UserCredential carries the per-UserPackage credential synced to Xray agents via delta.upsert_users.
type UserCredential struct {
	UserPackageID    int64  `json:"user_package_id"`
	Username         string `json:"username"`
	CredentialEmail  string `json:"credential_email"`
	CredentialUUID   string `json:"credential_uuid"`
	CredentialSecret string `json:"credential_secret"`
}

// SubscriptionNode is the per-UserPackage subscription node entry built with instance credentials.
type SubscriptionNode struct {
	UserPackageID    int64          `json:"user_package_id"`
	PackageID        int64          `json:"package_id"`
	ServerID         int64          `json:"server_id"`
	ServerName       string         `json:"server_name"`
	ServerHost       string         `json:"server_host"`
	InboundID        int64          `json:"inbound_id"`
	InboundTag       string         `json:"inbound_tag"`
	Name             string         `json:"name"`
	SortOrder        int            `json:"sort_order"`
	Protocol         string         `json:"protocol"`
	Transport        string         `json:"transport"`
	Security         string         `json:"security"`
	Port             int            `json:"port"`
	PortRange        string         `json:"port_range,omitempty"`
	Multiplier       float64        `json:"multiplier"`
	CredentialEmail  string         `json:"credential_email"`
	CredentialUUID   string         `json:"credential_uuid"`
	CredentialSecret string         `json:"credential_secret"`
	ClientConfig     map[string]any `json:"client_config"`
}

// SubscriptionBundle contains nodes plus status note when empty (expired/exhausted/disabled).
type SubscriptionBundle struct {
	UserPackageID int64              `json:"user_package_id"`
	Status        string             `json:"status"`
	Notice        string             `json:"notice,omitempty"`
	Nodes         []SubscriptionNode `json:"nodes"`
}

// Sync states tracked in user_package_server_syncs.
const (
	SyncStatePending    = "pending"
	SyncStateDispatched = "dispatched"
	SyncStateApplied    = "applied"
	SyncStateFailed     = "failed"
)

// Durable revocation tombstone statuses tracked in credential_revocation_tasks.
const (
	RevocationPending    = "pending"
	RevocationDispatched = "dispatched"
	RevocationApplied    = "applied"
	RevocationFailed     = "failed"
	RevocationSuperseded = "superseded"
)

// LifecycleTxEvent describes a committed-within-transaction user_package lifecycle change.
type LifecycleTxEvent struct {
	Event         string // "deleted" | "status_changed" | "degraded" | "renewed" | "reset"
	UserPackage   UserPackage
	PrevPackageID int64
	PrevStatus    string
	NewStatus     string
	Now           time.Time
}

// LifecycleTxHook executes atomically inside the enclosing SQLite write transaction before commit.
// Callers may register post-commit side effects using storage.OnTxCommit(txCtx, fn).
type LifecycleTxHook func(txCtx context.Context, ev LifecycleTxEvent) error

// CredentialRevocationTask persists a durable revocation tombstone independent of user_packages
// cascade deletion so offline servers always revoke downgraded/deleted credentials on reconnect.
type CredentialRevocationTask struct {
	ID                int64      `json:"id"`
	UserPackageID     int64      `json:"user_package_id"`
	Username          string     `json:"username"`
	ServerID          int64      `json:"server_id"`
	InboundID         int64      `json:"inbound_id"`
	InboundTag        string     `json:"inbound_tag"`
	Protocol          string     `json:"protocol"`
	CredentialEmail   string     `json:"credential_email"`
	AuthGeneration    int64      `json:"auth_generation,omitempty"`
	RequiredVersion   int64      `json:"required_version"`
	CreatedSeq        int64      `json:"created_seq"`
	DispatchedOpID    string     `json:"dispatched_op_id,omitempty"`
	DispatchedVersion int64      `json:"dispatched_version,omitempty"`
	Status            string     `json:"status"`
	RetryCount        int        `json:"retry_count"`
	LastError         string     `json:"last_error"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	AckedAt           *time.Time `json:"acked_at,omitempty"`
}

// ActiveInboundCredential is the canonical authorization record for an enabled inbound.
type ActiveInboundCredential struct {
	UserPackageID    int64  `json:"user_package_id"`
	PackageID        int64  `json:"package_id"`
	Username         string `json:"username"`
	CredentialEmail  string `json:"credential_email"`
	CredentialUUID   string `json:"credential_uuid"`
	CredentialSecret string `json:"credential_secret"`
	Status           string `json:"status"`
}

// SyncServerOutcome reports per-server credential sync delivery/ACK state.
type SyncServerOutcome struct {
	Version     int64
	OpID        string
	ConfigHash  string
	IsFullSync  bool
	SnapshotSeq int64
	Applied     bool
	Queued      bool
	Err         error
}

// UserPackageServerSync maps to user_package_server_syncs.
type UserPackageServerSync struct {
	UserPackageID     int64
	ServerID          int64
	Action            string // upsert | remove
	RequiredVersion   int64
	CreatedSeq        int64
	DispatchedOpID    string
	DispatchedVersion int64
	State             string // pending | dispatched | applied | failed
	LastError         string
	UpdatedAt         time.Time
}

// PkgInboundKey identifies a (package_id, inbound_tag) lookup pair on a server.
type PkgInboundKey struct {
	PackageID  int64
	InboundTag string
}

// MultiplierInfo returns the raw override and inbound default multipliers.
type MultiplierInfo struct {
	Override       float64
	InboundDefault float64
	Found          bool
}

// UsageBatchItem aggregates usage deltas for one user_package inside a single stats report.
type UsageBatchItem struct {
	UserPackageID int64
	UpDelta       int64
	DownDelta     int64
	BilledDelta   int64
}

// ReportUsageBatch commits all usage increments for a stats report inside one SQLite transaction.
type ReportUsageBatch struct {
	Items []UsageBatchItem
	Now   time.Time
}

// BatchMetrics exposes telemetry for batched stats.report billing commits.
type BatchMetrics struct {
	ReportsProcessed uint64 `json:"reports_processed"`
	BatchesCommitted uint64 `json:"batches_committed"`
	BatchErrors      uint64 `json:"batch_errors"`
	TotalDurationNs  int64  `json:"total_duration_ns"`
	DBWaitCount      int64  `json:"db_wait_count"`
	DBWaitDurationNs int64  `json:"db_wait_duration_ns"`
}

// StatsReport represents the relevant portion of an Agent stats.report message for billing.
type StatsReport struct {
	ServerID    int64              `json:"server_id"`
	ServerRole  string             `json:"server_role,omitempty"`
	WindowStart time.Time          `json:"window_start"`
	WindowEnd   time.Time          `json:"window_end"`
	UserDeltas  []UserTrafficDelta `json:"user_deltas"`
}

// SettledUserDelta preserves the immutable single-pass settlement computed by billing for each input delta.
type SettledUserDelta struct {
	Username         string  `json:"username"`
	UserPackageID    int64   `json:"user_package_id"`
	PackageID        int64   `json:"package_id"`
	Email            string  `json:"email"`
	InboundTag       string  `json:"inbound_tag,omitempty"`
	UpBytes          int64   `json:"up_bytes"`
	DownBytes        int64   `json:"down_bytes"`
	Multiplier       float64 `json:"multiplier"`
	BillingDirection string  `json:"billing_direction"`
	BilledBytes      int64   `json:"billed_bytes"`
	BilledKnown      bool    `json:"billed_known"`
	Unattributed     bool    `json:"unattributed,omitempty"`
}

// UserTrafficDelta carries per-user traffic increments from stats.report.
type UserTrafficDelta struct {
	Email       string   `json:"email"`
	InboundTag  string   `json:"inbound_tag,omitempty"`
	UpBytes     int64    `json:"up_bytes"`
	DownBytes   int64    `json:"down_bytes"`
	PeakUpBPS   int64    `json:"peak_up_bps,omitempty"`
	PeakDownBPS int64    `json:"peak_down_bps,omitempty"`
	ActiveConns int      `json:"active_conns,omitempty"`
	OnlineIPs   []string `json:"online_ips,omitempty"`
}

// ApplyResult summarizes changes made when applying a stats.report.
type ApplyResult struct {
	ProcessedUsers      int                `json:"processed_users"`
	SkippedLandingUsers int                `json:"skipped_landing_users,omitempty"`
	SkippedEmails       []string           `json:"skipped_emails,omitempty"`
	TotalBilled         int64              `json:"total_billed"`
	SettledDeltas       []SettledUserDelta `json:"settled_deltas,omitempty"`
	EnforceReport       *EnforceReport     `json:"enforce_report,omitempty"`
}

// EnforceAction describes an automatic enforcement event (expired, exhausted, degraded, reset).
type EnforceAction struct {
	UserPackageID   int64  `json:"user_package_id"`
	Username        string `json:"username"`
	CredentialEmail string `json:"credential_email"`
	Action          string `json:"action"` // expired | exhausted | degraded | reset
	FromPackageID   int64  `json:"from_package_id,omitempty"`
	ToPackageID     int64  `json:"to_package_id,omitempty"`
	RemovedCount    int    `json:"removed_count"`
	UpsertedCount   int    `json:"upserted_count"`
	Transitioned    bool   `json:"transitioned,omitempty"`
	PushError       string `json:"push_error,omitempty"`
	Error           string `json:"error,omitempty"`
}

// EnforceReport aggregates all enforcement actions performed during a scan.
type EnforceReport struct {
	CheckedCount int             `json:"checked_count"`
	ResetCount   int             `json:"reset_count"`
	ExpiredCount int             `json:"expired_count"`
	ExhaustCount int             `json:"exhausted_count"`
	DegradeCount int             `json:"degraded_count"`
	Actions      []EnforceAction `json:"actions,omitempty"`
}

// BindUserPackageRequest defines parameters to bind a package instance to a user.
type BindUserPackageRequest struct {
	Username          string     `json:"username"`
	PackageID         int64      `json:"package_id"`
	Label             string     `json:"label"`
	CredentialUUID    string     `json:"credential_uuid,omitempty"`
	CredentialSecret  string     `json:"credential_secret,omitempty"`
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"`
	DurationDays      *int       `json:"duration_days,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	SpeedOverrideMbps *float64   `json:"speed_override_mbps,omitempty"`
	DeviceOverride    *int       `json:"device_override,omitempty"`
	OnlineIPOverride  *int       `json:"online_ip_override,omitempty"`
	SubShortCode      string     `json:"sub_short_code,omitempty"`
}

// UpdateUserPackageRequest defines mutable fields on an existing UserPackage.
type UpdateUserPackageRequest struct {
	Label             *string    `json:"label,omitempty"`
	Status            *string    `json:"status,omitempty"`
	TrafficLimitBytes *int64     `json:"traffic_limit_bytes,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	ClearExpiresAt    bool       `json:"clear_expires_at,omitempty"`
	SpeedOverrideMbps *float64   `json:"speed_override_mbps,omitempty"`
	DeviceOverride    *int       `json:"device_override,omitempty"`
	OnlineIPOverride  *int       `json:"online_ip_override,omitempty"`
	SubShortCode      *string    `json:"sub_short_code,omitempty"`
}

// RenewUserPackageRequest defines parameters for renewing/recharging a UserPackage.
type RenewUserPackageRequest struct {
	AddDays    int   `json:"add_days"`
	AddTraffic int64 `json:"add_traffic_bytes"`
	ResetUsage bool  `json:"reset_usage"`
}

// GenerateRedeemCodesRequest defines single or batch redeem code creation parameters.
type GenerateRedeemCodesRequest struct {
	Code         string     `json:"code,omitempty"`   // Optional explicit code when Count <= 1
	Prefix       string     `json:"prefix,omitempty"` // Optional prefix for generated codes
	Count        int        `json:"count"`            // Default 1, max 500
	Purpose      string     `json:"purpose"`          // register | renew | bind_package
	PackageID    *int64     `json:"package_id,omitempty"`
	DurationDays int        `json:"duration_days"`
	TrafficBytes int64      `json:"traffic_bytes"`
	MaxUses      int        `json:"max_uses"`
	BatchTag     string     `json:"batch_tag,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	CreatedBy    string     `json:"created_by,omitempty"`
}

// RedeemRequest defines user redemption input.
type RedeemRequest struct {
	Code          string `json:"code"`
	Username      string `json:"username"`
	UserPackageID int64  `json:"user_package_id,omitempty"`
	Label         string `json:"label,omitempty"`
}

// RedeemResult summarizes a successful code redemption.
type RedeemResult struct {
	Code        string       `json:"code"`
	Purpose     string       `json:"purpose"`
	PackageID   *int64       `json:"package_id,omitempty"`
	UserPackage *UserPackage `json:"user_package,omitempty"`
}

// AgentPusher is the consumer interface used by billing to push delta.remove_users / delta.upsert_users.
type AgentPusher interface {
	RemoveUserFromServers(ctx context.Context, credentialEmail string, targets []InboundTarget) error
	UpsertUserOnServers(ctx context.Context, cred UserCredential, targets []InboundTarget) error
}

// ConfirmedAgentPusher extends AgentPusher with per-server ACK/queued outcomes.
type ConfirmedAgentPusher interface {
	AgentPusher
	RemoveUserFromServersConfirmed(ctx context.Context, credentialEmail string, targets []InboundTarget) (map[int64]SyncServerOutcome, error)
	UpsertUserOnServersConfirmed(ctx context.Context, cred UserCredential, targets []InboundTarget) (map[int64]SyncServerOutcome, error)
}

// RateLimitHook is an optional callback notified when a user package limit/status/package changes.
type RateLimitHook interface {
	OnUserPackageChanged(ctx context.Context, userPackageID int64) error
	OnUserPackageRemoved(ctx context.Context, credentialEmail string, serverIDs []int64) error
}

// ServerRateLimitHook is an optional extension of RateLimitHook invoked when a package
// template's limits or node bindings change across affected servers (including removed servers).
type ServerRateLimitHook interface {
	OnPackageLimitsOrNodesChanged(ctx context.Context, packageID int64, affectedServerIDs []int64, userPackageEmails []string) error
}

// RedeemTx exposes transactional operations executed atomically inside RedeemCodeAtomic.
type RedeemTx interface {
	GetPackage(ctx context.Context, id int64) (Package, error)
	GetUserPackage(ctx context.Context, id int64) (UserPackage, error)
	CreateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error)
	UpdateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error)
}

// PackageStore abstracts persistence for packages, user_packages, package_node_settings, and redeem_codes.
type PackageStore interface {
	CreatePackage(ctx context.Context, p Package) (Package, error)
	UpdatePackage(ctx context.Context, p Package) (Package, error)
	DeletePackage(ctx context.Context, id int64) error
	GetPackage(ctx context.Context, id int64) (Package, error)
	ListPackages(ctx context.Context, includeDisabled bool) ([]Package, error)

	ReplacePackageNodes(ctx context.Context, packageID int64, nodes []PackageNodeSetting) error
	ListPackageNodes(ctx context.Context, packageID int64) ([]InboundNodeInfo, error)
	GetInboundTargets(ctx context.Context, packageID int64) ([]InboundTarget, error)
	LookupNodeMultiplier(ctx context.Context, packageID, serverID int64, inboundTag string) (override float64, inboundDefault float64, found bool, err error)

	CreateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error)
	GetUserPackage(ctx context.Context, id int64) (UserPackage, error)
	GetUserPackageByEmail(ctx context.Context, email string) (UserPackage, error)
	ListUserPackages(ctx context.Context, username string) ([]UserPackage, error)
	ListEnforceableUserPackages(ctx context.Context) ([]UserPackage, error)
	ListDueResetUserPackages(ctx context.Context, now time.Time) ([]UserPackage, error)
	UpdateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error)
	DeleteUserPackage(ctx context.Context, id int64) error
	AddUserPackageUsage(ctx context.Context, id, upDelta, downDelta, billedDelta int64, now time.Time) (UserPackage, error)
	SetUserPackageCredentialsSynced(ctx context.Context, id int64, synced bool) error
	TransitionStatus(ctx context.Context, id int64, expectedStatuses []string, newStatus string, synced bool, now time.Time) (bool, error)
	DegradeUserPackage(ctx context.Context, id int64, expectedStatuses []string, fallbackPkg Package, now time.Time) (UserPackage, bool, error)
	ResetUserPackageCycle(ctx context.Context, id int64, nextResetAt *time.Time, restoreActive bool, now time.Time) (UserPackage, error)

	CreateRedeemCodes(ctx context.Context, codes []RedeemCode) ([]RedeemCode, error)
	ListRedeemCodes(ctx context.Context, batchTag string, limit, offset int) ([]RedeemCode, int, error)
	SetRedeemCodeEnabled(ctx context.Context, id int64, enabled bool) error
	DeleteRedeemCode(ctx context.Context, id int64) error
	// RedeemCodeAtomic validates and consumes a code atomically inside a single transaction.
	// Returning a non-nil error from applyFn rolls back used_count and used_by_json.
	RedeemCodeAtomic(ctx context.Context, normalizedCode, username string, now time.Time, applyFn func(tx RedeemTx, code RedeemCode, useRec *RedeemUseRecord) (*UserPackage, error)) (RedeemCode, *UserPackage, error)
}
