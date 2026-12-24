package tgbot

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	ModeWebhook = "webhook"
	ModePolling = "polling"

	ScopeAll      = "all"
	ScopePackages = "packages"

	CategoryGeneral      = "general"
	CategoryMaintenance  = "maintenance"
	CategoryGFWBlocked   = "gfw_blocked"
	CategoryGFWRecovered = "gfw_recovered"
	CategoryPromo        = "promo"

	RenewalPending  = "pending"
	RenewalApproved = "approved"
	RenewalRejected = "rejected"

	DefaultBindTokenTTL      = 10 * time.Minute
	DefaultMiniAppSessionTTL = 24 * time.Hour
	DefaultInitDataMaxAge    = 24 * time.Hour
	DefaultReminderInterval  = 300 * time.Second
	DefaultPollTimeoutSec    = 25
)

var (
	ErrNotFound            = errors.New("tgbot: record not found")
	ErrInvalidInput        = errors.New("tgbot: invalid input")
	ErrInvalidInitData     = errors.New("tgbot: invalid telegram initData")
	ErrExpiredInitData     = errors.New("tgbot: expired telegram initData")
	ErrInvalidBindToken    = errors.New("tgbot: invalid or expired bind token")
	ErrAlreadyBound        = errors.New("tgbot: telegram account or user already bound")
	ErrNotBound            = errors.New("tgbot: telegram account not bound")
	ErrBotDisabled         = errors.New("tgbot: bot is disabled or token missing")
	ErrRenewalAlreadyDone  = errors.New("tgbot: renewal request already processed")
	ErrUnauthorizedSession = errors.New("tgbot: unauthorized mini app session")
)

// Encryptor provides symmetric authenticated encryption (AES-256-GCM) for bot tokens at rest.
type Encryptor interface {
	Encrypt(plaintext string) (string, error)
	Decrypt(ciphertext string) (string, error)
}

// UserProfile is a narrow view of a panel user.
type UserProfile struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	Nickname string `json:"nickname"`
	Role     string `json:"role"`
	IsActive bool   `json:"is_active"`
}

// UserProfileReader reads user contact/role details for notifications and admin checks.
type UserProfileReader interface {
	GetUserProfile(ctx context.Context, username string) (UserProfile, error)
}

// UserSubscriptionLink represents a client subscription URL returned via /sub and /tg-app.
type UserSubscriptionLink struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Client      string `json:"client"`
	URL         string `json:"url"`
	ShortCode   string `json:"short_code,omitempty"`
	Description string `json:"description,omitempty"`
}

// UserSubscriptionReader fetches subscription links for a user.
type UserSubscriptionReader interface {
	ListUserSubscriptionLinks(ctx context.Context, username string) ([]UserSubscriptionLink, error)
}

// UserPackageView summarizes one user_packages instance for Bot, Mini App, and reminders.
type UserPackageView struct {
	ID                int64      `json:"id"`
	Username          string     `json:"username"`
	PackageID         int64      `json:"package_id"`
	PackageName       string     `json:"package_name"`
	Label             string     `json:"label"`
	Status            string     `json:"status"`
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"`
	TrafficUsedUp     int64      `json:"traffic_used_up"`
	TrafficUsedDown   int64      `json:"traffic_used_down"`
	TrafficBilled     int64      `json:"traffic_billed"`
	Multiplier        float64    `json:"multiplier"`
	SpeedLimitMbps    float64    `json:"speed_limit_mbps"`
	SubShortCode      string     `json:"sub_short_code"`
	StartedAt         time.Time  `json:"started_at"`
	ExpiresAt         *time.Time `json:"expires_at"`
}

// PackageAccountReader abstracts package lookup and renewal extension so tgbot stays decoupled.
type PackageAccountReader interface {
	ListUserPackages(ctx context.Context, username string) ([]UserPackageView, error)
	ListActiveExpiringPackages(ctx context.Context, maxDaysAhead int, now time.Time) ([]UserPackageView, error)
	ExtendUserPackage(ctx context.Context, username string, userPackageID int64, durationDays int, trafficBytes int64) (*UserPackageView, error)
}

// RedeemOutcome summarizes the result of redeeming a code via RedeemExecutor.
type RedeemOutcome struct {
	Purpose       string `json:"purpose"`
	PackageName   string `json:"package_name,omitempty"`
	UserPackageID int64  `json:"user_package_id,omitempty"`
	DurationDays  int    `json:"duration_days,omitempty"`
	TrafficBytes  int64  `json:"traffic_bytes,omitempty"`
	Message       string `json:"message,omitempty"`
}

// RedeemExecutor redeems register/renew/bind_package codes idempotently.
type RedeemExecutor interface {
	Redeem(ctx context.Context, code, username string, targetUserPackageID int64) (RedeemOutcome, error)
}

// SMTPSender sends formatted expiry and renewal notification emails.
type SMTPSender interface {
	SendEmail(ctx context.Context, to, subject, bodyText, bodyHTML string) error
}

// Deps supplies narrow collaborators to Service.
// DB and Encryptor are required; other interfaces gracefully fall back to direct SQLite reads or no-ops.
type Deps struct {
	DB                 *sql.DB
	Encryptor          Encryptor
	Users              UserProfileReader
	Subscriptions      UserSubscriptionReader
	Packages           PackageAccountReader
	Redeem             RedeemExecutor
	SMTP               SMTPSender
	TelegramAPIBase    string
	Clock              func() time.Time
	BindTokenTTL       time.Duration
	MiniAppSessionTTL  time.Duration
	InitDataMaxAge     time.Duration
	ReminderInterval   time.Duration
	PublicBaseURL      string
	PollErrorBackoff   time.Duration
}

// BotConfig represents the persisted configuration returned to admins (secrets masked).
type BotConfig struct {
	BotEnabled          bool      `json:"bot_enabled"`
	BotMode             string    `json:"bot_mode"`
	TokenConfigured     bool      `json:"token_configured"`
	BotTokenMasked      string    `json:"bot_token_masked"`
	WebhookConfigured   bool      `json:"webhook_configured"`
	WebhookSecretPrefix string    `json:"webhook_secret_prefix"`
	WebhookURL          string    `json:"webhook_url"`
	MiniAppURL          string    `json:"mini_app_url"`
	BotUsername         string    `json:"bot_username"`
	BroadcastChatID     string    `json:"broadcast_chat_id"`
	ReminderEnabled     bool      `json:"reminder_enabled"`
	ReminderDays        []int     `json:"reminder_days"`
	ReminderIntervalSec int       `json:"reminder_interval_sec"`
	PollTimeoutSec      int       `json:"poll_timeout_sec"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// UpdateBotConfigRequest updates bot settings; empty BotToken or WebhookSecret preserves existing secrets.
type UpdateBotConfigRequest struct {
	BotEnabled          *bool   `json:"bot_enabled"`
	BotMode             *string `json:"bot_mode"`
	BotToken            *string `json:"bot_token"`
	ClearBotToken       bool    `json:"clear_bot_token"`
	WebhookSecret       *string `json:"webhook_secret"`
	WebhookURL          *string `json:"webhook_url"`
	MiniAppURL          *string `json:"mini_app_url"`
	BotUsername         *string `json:"bot_username"`
	BroadcastChatID     *string `json:"broadcast_chat_id"`
	ReminderEnabled     *bool   `json:"reminder_enabled"`
	ReminderDays        []int   `json:"reminder_days"`
	ReminderIntervalSec *int    `json:"reminder_interval_sec"`
	PollTimeoutSec      *int    `json:"poll_timeout_sec"`
}

// Binding links a Telegram numeric user ID to a panel username.
type Binding struct {
	TGUserID    int64     `json:"tg_user_id"`
	Username    string    `json:"username"`
	TGUsername  string    `json:"tg_username"`
	TGFirstName string    `json:"tg_first_name"`
	BoundAt     time.Time `json:"bound_at"`
}

// BindTokenResult is returned once when a user creates a short-lived bind code.
type BindTokenResult struct {
	Token       string    `json:"token"`
	TokenPrefix string    `json:"token_prefix"`
	Command     string    `json:"command"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// ExpiryReminderRecord audits a single 7/3/1 day reminder delivery attempt.
type ExpiryReminderRecord struct {
	ID                int64      `json:"id"`
	UserPackageID     int64      `json:"user_package_id"`
	DaysBefore        int        `json:"days_before"`
	ExpiresAtSnapshot string     `json:"expires_at_snapshot"`
	Username          string     `json:"username"`
	TGSent            bool       `json:"tg_sent"`
	TGError           string     `json:"tg_error,omitempty"`
	SMTPSent          bool       `json:"smtp_sent"`
	SMTPError         string     `json:"smtp_error,omitempty"`
	SentAt            *time.Time `json:"sent_at,omitempty"`
}

// ReminderScanReport summarizes a single expiry scan run.
type ReminderScanReport struct {
	Scanned   int `json:"scanned"`
	Triggered int `json:"triggered"`
	Skipped   int `json:"skipped"`
	TGSent    int `json:"tg_sent"`
	SMTPSent  int `json:"smtp_sent"`
	Errors    int `json:"errors"`
}

// RenewalRequest represents a user's renewal request awaiting admin action.
type RenewalRequest struct {
	ID            int64      `json:"id"`
	Username      string     `json:"username"`
	UserPackageID int64      `json:"user_package_id"`
	PackageName   string     `json:"package_name"`
	RequestedDays int        `json:"requested_days"`
	Note          string     `json:"note"`
	Source        string     `json:"source"`
	Status        string     `json:"status"`
	RedeemCode    string     `json:"redeem_code,omitempty"`
	AdminNote     string     `json:"admin_note,omitempty"`
	ProcessedBy   string     `json:"processed_by,omitempty"`
	ProcessedAt   *time.Time `json:"processed_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// Announcement is a global or package-targeted announcement.
type Announcement struct {
	ID               int64     `json:"id"`
	Title            string    `json:"title"`
	Content          string    `json:"content"`
	Scope            string    `json:"scope"`
	TargetPackageIDs []int64   `json:"target_package_ids"`
	Category         string    `json:"category"`
	Pinned           bool      `json:"pinned"`
	PushTGBoundUsers bool      `json:"push_tg_bound_users"`
	PushTGChannelID  string    `json:"push_tg_channel_id"`
	TGPushedCount    int       `json:"tg_pushed_count"`
	CreatedBy        string    `json:"created_by"`
	PublishedAt      time.Time `json:"published_at"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// AnnouncementRequest creates or updates an announcement.
type AnnouncementRequest struct {
	Title            string  `json:"title"`
	Content          string  `json:"content"`
	Scope            string  `json:"scope"`
	TargetPackageIDs []int64 `json:"target_package_ids"`
	Category         string  `json:"category"`
	Pinned           bool    `json:"pinned"`
	PushTGBoundUsers bool    `json:"push_tg_bound_users"`
	PushTGChannelID  string  `json:"push_tg_channel_id"`
}

// GFWEvent carries a multi-source GFW block or recovery consensus event for PublishGFWAnnouncement.
type GFWEvent struct {
	NodeKey            string    `json:"node_key"`
	NodeName           string    `json:"node_name"`
	Host               string    `json:"host"`
	Port               int       `json:"port"`
	Status             string    `json:"status"` // "blocked" | "recovered"
	AffectedPackageIDs []int64   `json:"affected_package_ids"`
	AffectedServers    []string  `json:"affected_servers"`
	Sources            []string  `json:"sources"`
	Detail             string    `json:"detail"`
	OccurredAt         time.Time `json:"occurred_at"`
}

// BotStatus reports lightweight runtime status including active worker goroutine count.
type BotStatus struct {
	BotEnabled        bool   `json:"bot_enabled"`
	BotMode           string `json:"bot_mode"`
	ReminderEnabled   bool   `json:"reminder_enabled"`
	ActiveWorkers     int32  `json:"active_workers"`
	PollingActive     bool   `json:"polling_active"`
	ReminderActive    bool   `json:"reminder_active"`
	BotUsername       string `json:"bot_username"`
	TokenConfigured   bool   `json:"token_configured"`
	WebhookConfigured bool   `json:"webhook_configured"`
}
