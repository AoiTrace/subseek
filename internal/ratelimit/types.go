package ratelimit

import (
	"context"
	"errors"
	"math"
	"time"
)

// Rule scopes ordered from broadest to finest precedence.
const (
	ScopeGlobal      = "global"
	ScopePackage     = "package"
	ScopeUserPackage = "user_package"
)

// Automatic speed limit trigger modes.
const (
	ModeSustained = "sustained"
	ModeBurst     = "burst"
	ModeManual    = "manual"
)

// Audit actions written to speed_limit_audits.
const (
	AuditApplied  = "applied"
	AuditExpired  = "expired"
	AuditReleased = "released"
	AuditOverride = "override"
)

// IP exceed actions.
const (
	IPExceedReject     = "reject"
	IPExceedKickOldest = "kick_oldest"
)

var (
	ErrNotFound     = errors.New("ratelimit: resource not found")
	ErrInvalidInput = errors.New("ratelimit: invalid input")
)

// MbpsToBytesPerSec converts megabits per second (SI decimal Mbps, 1 Mbps = 1,000,000 bps)
// into bytes per second (1 Mbps = 125,000 B/s) for token-bucket RateWriter enforcement.
// Values <= 0 mean unlimited (returns 0).
func MbpsToBytesPerSec(mbps float64) int64 {
	if mbps <= 0 || math.IsNaN(mbps) || math.IsInf(mbps, 0) {
		return 0
	}
	return int64(math.Round(mbps * 1_000_000 / 8))
}

// BytesPerSecToMbps converts bytes per second to SI decimal Mbps (125,000 B/s = 1 Mbps).
func BytesPerSecToMbps(bps int64) float64 {
	if bps <= 0 {
		return 0
	}
	return float64(bps) * 8 / 1_000_000
}

// Rule represents a row in ratelimit_rules.
type Rule struct {
	ID              int64     `json:"id"`
	Scope           string    `json:"scope"`    // global | package | user_package
	ScopeID         int64     `json:"scope_id"` // 0 for global, package_id, or user_package_id
	Mode            string    `json:"mode"`     // sustained | burst
	ThresholdMbps   float64   `json:"threshold_mbps"`
	SustainSeconds  int       `json:"sustain_seconds"`
	WindowSeconds   int       `json:"window_seconds"`
	BurstCount      int       `json:"burst_count"`
	LimitMbps       float64   `json:"limit_mbps"`
	DurationSeconds int       `json:"duration_seconds"`
	CooldownSeconds int       `json:"cooldown_seconds"`
	Enabled         bool      `json:"enabled"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// Audit represents a row in speed_limit_audits.
type Audit struct {
	ID               int64      `json:"id"`
	ServerID         *int64     `json:"server_id,omitempty"`
	UserPackageID    *int64     `json:"user_package_id,omitempty"`
	Username         string     `json:"username"`
	CredentialEmail  string     `json:"credential_email"`
	RuleID           *int64     `json:"rule_id,omitempty"`
	TriggerMode      string     `json:"trigger_mode"` // sustained | burst | manual
	ObservedMbps     float64    `json:"observed_mbps"`
	AppliedLimitMbps float64    `json:"applied_limit_mbps"`
	DurationSeconds  int        `json:"duration_seconds"`
	Action           string     `json:"action"` // applied | expired | released | override
	Detail           string     `json:"detail"`
	TriggeredAt      time.Time  `json:"triggered_at"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
}

// PackageLimitDefaults carries the base package limit configuration.
type PackageLimitDefaults struct {
	PackageID      int64
	SpeedLimitMbps float64
	DeviceLimit    int
	OnlineIPLimit  int
	IPExceedAction string
}

// UserLimitOverride carries per-UserPackage overrides (-1 = inherit package, 0 = explicit unlimited, >0 = override).
type UserLimitOverride struct {
	UserPackageID     int64
	PackageID         int64
	Username          string
	CredentialEmail   string
	Status            string
	SpeedOverrideMbps float64
	DeviceOverride    int
	OnlineIPOverride  int
}

// ServerNodeLimit binds a package's speed override on a specific server (-1 = inherit).
type ServerNodeLimit struct {
	ServerID          int64
	SpeedOverrideMbps float64
}

// ActiveTempLimit records an active dynamic limit imposed by SpeedMonitor.
type ActiveTempLimit struct {
	UserPackageID   int64     `json:"user_package_id"`
	PackageID       int64     `json:"package_id"`
	Username        string    `json:"username"`
	CredentialEmail string    `json:"credential_email"`
	RuleID          int64     `json:"rule_id"`
	TriggerMode     string    `json:"trigger_mode"`
	ObservedMbps    float64   `json:"observed_mbps"`
	LimitMbps       float64   `json:"limit_mbps"`
	DurationSeconds int       `json:"duration_seconds"`
	CooldownSeconds int       `json:"cooldown_seconds"`
	StartedAt       time.Time `json:"started_at"`
	ExpiresAt       time.Time `json:"expires_at"`
	ServerIDs       []int64   `json:"server_ids"`
}

// EffectiveLimit is the merged result after applying node > user > package and min(base, temp).
// SpeedLimitBPS / BaseSpeedLimitBPS always holds the base speed limit (bytes/sec), while
// TempSpeedLimitBPS holds the active temporary speed cap (bytes/sec) when TempUntilUnix is set.
type EffectiveLimit struct {
	CredentialEmail    string  `json:"credential_email"`
	SpeedLimitMbps     float64 `json:"speed_limit_mbps"`
	SpeedLimitBPS      int64   `json:"speed_limit_bps"`
	BaseSpeedLimitMbps float64 `json:"base_speed_limit_mbps,omitempty"`
	BaseSpeedLimitBPS  int64   `json:"base_speed_limit_bps,omitempty"`
	TempSpeedLimitMbps float64 `json:"temp_speed_limit_mbps,omitempty"`
	TempSpeedLimitBPS  int64   `json:"temp_speed_limit_bps,omitempty"`
	DeviceLimit        int     `json:"device_limit"`
	OnlineIPLimit      int     `json:"online_ip_limit"`
	IPExceedAction     string  `json:"ip_exceed_action"`
	TempUntilUnix      int64   `json:"temp_until_unix"`
}

// EffectiveSpeedBPS returns the active speed cap (bytes/sec) at instant now.
func (e EffectiveLimit) EffectiveSpeedBPS(now time.Time) int64 {
	if e.TempUntilUnix > 0 && now.Unix() < e.TempUntilUnix && e.TempSpeedLimitBPS > 0 {
		return e.TempSpeedLimitBPS
	}
	return e.SpeedLimitBPS
}

// ServerUserLimitContext groups a user package's overrides, package defaults, and all inbound speed overrides on a server.
type ServerUserLimitContext struct {
	User  UserLimitOverride
	Pkg   PackageLimitDefaults
	Nodes []ServerNodeLimit
}

// PushUserLimit matches the ARCHITECTURE.md section 3.3 ratelimit.push user entry.
type PushUserLimit struct {
	Email             string `json:"email"`
	SpeedLimitBPS     int64  `json:"speed_limit_bps"`
	TempSpeedLimitBPS int64  `json:"temp_speed_limit_bps,omitempty"`
	DeviceLimit       int    `json:"device_limit"`
	OnlineIPLimit     int    `json:"online_ip_limit"`
	IPExceedAction    string `json:"ip_exceed_action"`
	TempUntilUnix     int64  `json:"temp_until_unix"`
}

// PushPayload matches the ARCHITECTURE.md section 3.3 ratelimit.push payload.
type PushPayload struct {
	Version      int64           `json:"version"`
	ReplaceAll   bool            `json:"replace_all,omitempty"`
	Users        []PushUserLimit `json:"users"`
	RemoveEmails []string        `json:"remove_emails,omitempty"`
}

// UserSpeedSample represents a single user observation from Agent stats.report.
type UserSpeedSample struct {
	Email       string
	UpBytes     int64
	DownBytes   int64
	PeakUpBPS   int64
	PeakDownBPS int64
}

// SpeedReport carries a stats.report window into SpeedMonitor.
type SpeedReport struct {
	ServerID    int64
	WindowStart time.Time
	WindowEnd   time.Time
	Samples     []UserSpeedSample
}

// AuditFilter filters speed_limit_audits queries.
type AuditFilter struct {
	Username      string
	UserPackageID int64
	Action        string
	Limit         int
	Offset        int
}

// AgentPusher pushes real-time ratelimit.push payloads to a specific server agent.
type AgentPusher interface {
	PushRateLimits(ctx context.Context, serverID int64, payload PushPayload) error
}

// RateLimitStore abstracts persistence for rules, audits, and reading package/user limit metadata.
type RateLimitStore interface {
	CreateRule(ctx context.Context, r Rule) (Rule, error)
	UpdateRule(ctx context.Context, r Rule) (Rule, error)
	DeleteRule(ctx context.Context, id int64) error
	GetRule(ctx context.Context, id int64) (Rule, error)
	ListRules(ctx context.Context, scope string, scopeID *int64) ([]Rule, error)

	InsertAudit(ctx context.Context, a Audit) (Audit, error)
	ListAudits(ctx context.Context, filter AuditFilter) ([]Audit, int, error)

	GetUserLimitContext(ctx context.Context, userPackageID int64) (UserLimitOverride, PackageLimitDefaults, []ServerNodeLimit, error)
	GetUserLimitContextByEmail(ctx context.Context, email string) (UserLimitOverride, PackageLimitDefaults, []ServerNodeLimit, error)
	ListActiveUserPackagesByPackage(ctx context.Context, packageID int64) ([]int64, error)
}
