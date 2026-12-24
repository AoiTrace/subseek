package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	BillingDirectionDown = "down"
	BillingDirectionBoth = "both"

	PackageResetNone     = "none"
	PackageResetBindDay  = "bind_day"
	PackageResetFixedDay = "fixed_day"

	UserPackageActive    = "active"
	UserPackageExpired   = "expired"
	UserPackageExhausted = "exhausted"
	UserPackageDisabled  = "disabled"
	UserPackageDegraded  = "degraded"

	RedeemPurposeRegister    = "register"
	RedeemPurposeRenew       = "renew"
	RedeemPurposeBindPackage = "bind_package"
)

var (
	ErrPackageNotFound      = errors.New("package not found")
	ErrUserPackageNotFound  = errors.New("user package not found")
	ErrUserExitNotFound     = errors.New("user exit not found")
	ErrRedeemCodeNotFound   = errors.New("redeem code not found")
	ErrRedeemCodeDisabled   = errors.New("redeem code disabled")
	ErrRedeemCodeExpired    = errors.New("redeem code expired")
	ErrRedeemCodeExhausted  = errors.New("redeem code exhausted")
	ErrInvalidPackageConfig = errors.New("invalid package configuration")
	ErrInvalidRedeemCode    = errors.New("invalid redeem code request")
)

var (
	allowedBillingDirs = map[string]struct{}{
		BillingDirectionDown: {},
		BillingDirectionBoth: {},
	}
	allowedPackageResetModes = map[string]struct{}{
		PackageResetNone:     {},
		PackageResetBindDay:  {},
		PackageResetFixedDay: {},
	}
	allowedIPExceedActions = map[string]struct{}{
		"reject":      {},
		"kick_oldest": {},
	}
	allowedUserPackageStatuses = map[string]struct{}{
		UserPackageActive:    {},
		UserPackageExpired:   {},
		UserPackageExhausted: {},
		UserPackageDisabled:  {},
		UserPackageDegraded:  {},
	}
	allowedUserExitTypes = map[string]struct{}{
		"socks5":         {},
		"http":           {},
		"wireguard":      {},
		"ss":             {},
		"vless":          {},
		"server_landing": {},
		"balancer":       {},
	}
	allowedRedeemPurposes = map[string]struct{}{
		RedeemPurposeRegister:    {},
		RedeemPurposeRenew:       {},
		RedeemPurposeBindPackage: {},
	}
)

// Package defines a reusable subscription/traffic plan template.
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
	FallbackPackageID *int64    `json:"fallback_package_id"`
	AllowRoutedExit   bool      `json:"allow_routed_exit"`
	MaxRoutedExits    int       `json:"max_routed_exits"`
	AllowSelfForward  bool      `json:"allow_self_forward"`
	MaxForwardRules   int       `json:"max_forward_rules"`
	ForwardMultiplier float64   `json:"forward_multiplier"`
	Enabled           bool      `json:"enabled"`
	SortOrder         int       `json:"sort_order"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// PackageNodeSetting binds an XrayInbound to a Package with optional rename, ordering, multiplier, and speed overrides.
type PackageNodeSetting struct {
	ID                 int64   `json:"id"`
	PackageID          int64   `json:"package_id"`
	InboundID          int64   `json:"inbound_id"`
	CustomName         string  `json:"custom_name"`
	SortOrder          int     `json:"sort_order"`
	MultiplierOverride float64 `json:"multiplier_override"` // -1 inherits inbound.traffic_multiplier
	SpeedOverrideMbps  float64 `json:"speed_override_mbps"` // -1 inherits package.speed_limit_mbps
	Enabled            bool    `json:"enabled"`
}

// UserPackage represents one isolated package instance owned by a user (supports multi-package sharing).
type UserPackage struct {
	ID                int64      `json:"id"`
	Username          string     `json:"username"`
	PackageID         int64      `json:"package_id"`
	Label             string     `json:"label"`
	CredentialEmail   string     `json:"credential_email"`
	CredentialUUID    string     `json:"credential_uuid"`
	CredentialSecret  string     `json:"credential_secret"`
	Status            string     `json:"status"`
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"`
	TrafficUsedUp     int64      `json:"traffic_used_up"`
	TrafficUsedDown   int64      `json:"traffic_used_down"`
	TrafficBilled     int64      `json:"traffic_billed"`
	SpeedOverrideMbps float64    `json:"speed_override_mbps"` // -1 inherits, 0 explicit unlimited, >0 override
	DeviceOverride    int        `json:"device_override"`     // -1 inherits
	OnlineIPOverride  int        `json:"online_ip_override"`  // -1 inherits
	SubShortCode      string     `json:"sub_short_code"`
	StartedAt         time.Time  `json:"started_at"`
	ExpiresAt         *time.Time `json:"expires_at"`
	CycleResetAt      *time.Time `json:"cycle_reset_at"`
	DegradedToID      *int64     `json:"degraded_to_id"`
	CredentialsSynced bool       `json:"credentials_synced"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// UserPackageFilter specifies optional query filters for ListUserPackages.
type UserPackageFilter struct {
	Username  string
	PackageID *int64
	Status    string
}

// UserExit defines a dedicated exit or per-user routed outbound.
// TargetConfig is transparently encrypted with AES-256-GCM at rest.
type UserExit struct {
	ID               int64     `json:"id"`
	Username         string    `json:"username"`
	UserPackageID    *int64    `json:"user_package_id"`
	Name             string    `json:"name"`
	ServerID         *int64    `json:"server_id"`
	ExitType         string    `json:"exit_type"`
	TargetConfig     string    `json:"-"`
	TargetServerID   *int64    `json:"target_server_id"`
	TargetBalancerID *int64    `json:"target_balancer_id"`
	OutboundTag      string    `json:"outbound_tag"`
	SilentBind       bool      `json:"silent_bind"`
	Enabled          bool      `json:"enabled"`
	Remark           string    `json:"remark"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// RedeemCodeUse records a single redemption audit entry inside redeem_codes.used_by_json.
type RedeemCodeUse struct {
	Username      string `json:"username"`
	UsedAt        string `json:"used_at"`
	UserPackageID int64  `json:"user_package_id,omitempty"`
}

// RedeemCode represents a redeemable code for registration, renewal, or package binding.
type RedeemCode struct {
	ID           int64           `json:"id"`
	Code         string          `json:"code"`
	Purpose      string          `json:"purpose"`
	PackageID    *int64          `json:"package_id"`
	DurationDays int             `json:"duration_days"`
	TrafficBytes int64           `json:"traffic_bytes"`
	MaxUses      int             `json:"max_uses"`
	UsedCount    int             `json:"used_count"`
	BatchTag     string          `json:"batch_tag"`
	ExpiresAt    *time.Time      `json:"expires_at"`
	CreatedBy    string          `json:"created_by"`
	UsedBy       []RedeemCodeUse `json:"used_by"`
	Enabled      bool            `json:"enabled"`
	CreatedAt    time.Time       `json:"created_at"`
}

// GenerateRedeemCodesRequest controls batch generation of redeem codes.
type GenerateRedeemCodesRequest struct {
	Count        int
	Prefix       string
	Purpose      string
	PackageID    *int64
	DurationDays int
	TrafficBytes int64
	MaxUses      int
	BatchTag     string
	ExpiresAt    *time.Time
	CreatedBy    string
}

// RedeemCodeFilter filters redeem codes.
type RedeemCodeFilter struct {
	BatchTag string
	Purpose  string
	Enabled  *bool
	Limit    int
	Offset   int
}

// RedeemCodeResult summarizes the outcome of RedeemCodeTx.
type RedeemCodeResult struct {
	Code        RedeemCode   `json:"code"`
	UserPackage *UserPackage `json:"user_package,omitempty"`
}

func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func normalizePackage(p *Package) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidPackageConfig)
	}
	if p.BillingDirection == "" {
		p.BillingDirection = BillingDirectionBoth
	}
	if _, ok := allowedBillingDirs[p.BillingDirection]; !ok {
		return fmt.Errorf("%w: unsupported billing_direction %q", ErrInvalidPackageConfig, p.BillingDirection)
	}
	if p.ResetMode == "" {
		p.ResetMode = PackageResetBindDay
	}
	if _, ok := allowedPackageResetModes[p.ResetMode]; !ok {
		return fmt.Errorf("%w: unsupported reset_mode %q", ErrInvalidPackageConfig, p.ResetMode)
	}
	if p.ResetDay <= 0 {
		p.ResetDay = 1
	}
	if p.ResetDay > 31 {
		p.ResetDay = 31
	}
	if p.IPExceedAction == "" {
		p.IPExceedAction = "reject"
	}
	if _, ok := allowedIPExceedActions[p.IPExceedAction]; !ok {
		return fmt.Errorf("%w: unsupported ip_exceed_action %q", ErrInvalidPackageConfig, p.IPExceedAction)
	}
	if p.TrafficLimitBytes < 0 {
		p.TrafficLimitBytes = 0
	}
	if p.DurationDays < 0 {
		p.DurationDays = 0
	}
	if p.SpeedLimitMbps < 0 {
		p.SpeedLimitMbps = 0
	}
	if p.ForwardMultiplier <= 0 {
		p.ForwardMultiplier = 1.0
	}
	return nil
}

const packageSelectColumns = `
	id, name, description, traffic_limit_bytes, billing_direction, duration_days,
	reset_mode, reset_day, speed_limit_mbps, device_limit, online_ip_limit,
	ip_exceed_action, fallback_package_id, allow_routed_exit, max_routed_exits,
	allow_self_forward, max_forward_rules, forward_multiplier, enabled, sort_order,
	created_at, updated_at
`

func scanPackage(scanner rowScanner) (Package, error) {
	var (
		p            Package
		fallbackID   sql.NullInt64
		allowRouted  int
		allowForward int
		enabled      int
		createdRaw   string
		updatedRaw   string
	)
	err := scanner.Scan(
		&p.ID, &p.Name, &p.Description, &p.TrafficLimitBytes, &p.BillingDirection, &p.DurationDays,
		&p.ResetMode, &p.ResetDay, &p.SpeedLimitMbps, &p.DeviceLimit, &p.OnlineIPLimit,
		&p.IPExceedAction, &fallbackID, &allowRouted, &p.MaxRoutedExits,
		&allowForward, &p.MaxForwardRules, &p.ForwardMultiplier, &enabled, &p.SortOrder,
		&createdRaw, &updatedRaw,
	)
	if err != nil {
		return Package{}, err
	}
	if fallbackID.Valid {
		v := fallbackID.Int64
		p.FallbackPackageID = &v
	}
	p.AllowRoutedExit = allowRouted != 0
	p.AllowSelfForward = allowForward != 0
	p.Enabled = enabled != 0
	p.CreatedAt, _ = parseSQLiteTime(createdRaw)
	p.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
	return p, nil
}

// CreatePackage creates a package template.
func (r *TrafficRepository) CreatePackage(ctx context.Context, p Package) (Package, error) {
	if r == nil || r.db == nil {
		return Package{}, errors.New("traffic repository not initialized")
	}
	if err := normalizePackage(&p); err != nil {
		return Package{}, err
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO packages (
			name, description, traffic_limit_bytes, billing_direction, duration_days,
			reset_mode, reset_day, speed_limit_mbps, device_limit, online_ip_limit,
			ip_exceed_action, fallback_package_id, allow_routed_exit, max_routed_exits,
			allow_self_forward, max_forward_rules, forward_multiplier, enabled, sort_order
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		p.Name, p.Description, p.TrafficLimitBytes, p.BillingDirection, p.DurationDays,
		p.ResetMode, p.ResetDay, p.SpeedLimitMbps, p.DeviceLimit, p.OnlineIPLimit,
		p.IPExceedAction, nullableInt64(p.FallbackPackageID), boolToInt(p.AllowRoutedExit), p.MaxRoutedExits,
		boolToInt(p.AllowSelfForward), p.MaxForwardRules, p.ForwardMultiplier, boolToInt(p.Enabled), p.SortOrder,
	)
	if err != nil {
		return Package{}, fmt.Errorf("create package: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Package{}, fmt.Errorf("package last insert id: %w", err)
	}
	return r.GetPackage(ctx, id)
}

// GetPackage fetches a package template by ID.
func (r *TrafficRepository) GetPackage(ctx context.Context, id int64) (Package, error) {
	if r == nil || r.db == nil {
		return Package{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+packageSelectColumns+` FROM packages WHERE id = ?`, id)
	p, err := scanPackage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Package{}, ErrPackageNotFound
	}
	if err != nil {
		return Package{}, fmt.Errorf("get package: %w", err)
	}
	return p, nil
}

// GetPackageByName fetches a package template by unique name.
func (r *TrafficRepository) GetPackageByName(ctx context.Context, name string) (Package, error) {
	if r == nil || r.db == nil {
		return Package{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+packageSelectColumns+` FROM packages WHERE name = ?`, strings.TrimSpace(name))
	p, err := scanPackage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Package{}, ErrPackageNotFound
	}
	if err != nil {
		return Package{}, fmt.Errorf("get package by name: %w", err)
	}
	return p, nil
}

// ListPackages lists package templates ordered by sort_order then id.
func (r *TrafficRepository) ListPackages(ctx context.Context, onlyEnabled bool) ([]Package, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	query := `SELECT ` + packageSelectColumns + ` FROM packages`
	if onlyEnabled {
		query += ` WHERE enabled = 1`
	}
	query += ` ORDER BY sort_order ASC, id ASC`
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list packages: %w", err)
	}
	defer rows.Close()

	var out []Package
	for rows.Next() {
		p, err := scanPackage(rows)
		if err != nil {
			return nil, fmt.Errorf("scan package: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdatePackage updates an existing package template.
func (r *TrafficRepository) UpdatePackage(ctx context.Context, p Package) (Package, error) {
	if r == nil || r.db == nil {
		return Package{}, errors.New("traffic repository not initialized")
	}
	if err := normalizePackage(&p); err != nil {
		return Package{}, err
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE packages SET
			name = ?, description = ?, traffic_limit_bytes = ?, billing_direction = ?, duration_days = ?,
			reset_mode = ?, reset_day = ?, speed_limit_mbps = ?, device_limit = ?, online_ip_limit = ?,
			ip_exceed_action = ?, fallback_package_id = ?, allow_routed_exit = ?, max_routed_exits = ?,
			allow_self_forward = ?, max_forward_rules = ?, forward_multiplier = ?, enabled = ?, sort_order = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`,
		p.Name, p.Description, p.TrafficLimitBytes, p.BillingDirection, p.DurationDays,
		p.ResetMode, p.ResetDay, p.SpeedLimitMbps, p.DeviceLimit, p.OnlineIPLimit,
		p.IPExceedAction, nullableInt64(p.FallbackPackageID), boolToInt(p.AllowRoutedExit), p.MaxRoutedExits,
		boolToInt(p.AllowSelfForward), p.MaxForwardRules, p.ForwardMultiplier, boolToInt(p.Enabled), p.SortOrder, p.ID,
	)
	if err != nil {
		return Package{}, fmt.Errorf("update package: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return Package{}, ErrPackageNotFound
	}
	return r.GetPackage(ctx, p.ID)
}

// DeletePackage deletes a package template (restricted if user_packages still reference it).
func (r *TrafficRepository) DeletePackage(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM packages WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete package: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrPackageNotFound
	}
	return nil
}

// SetPackageNodeSettings atomically replaces all inbound bindings for packageID.
func (r *TrafficRepository) SetPackageNodeSettings(ctx context.Context, packageID int64, settings []PackageNodeSetting) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set package node settings tx: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM package_node_settings WHERE package_id = ?`, packageID); err != nil {
		return fmt.Errorf("clear package node settings: %w", err)
	}
	if len(settings) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO package_node_settings (
				package_id, inbound_id, custom_name, sort_order,
				multiplier_override, speed_override_mbps, enabled
			) VALUES (?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return fmt.Errorf("prepare package node setting insert: %w", err)
		}
		defer stmt.Close()

		for _, s := range settings {
			mult := s.MultiplierOverride
			if mult == 0 {
				mult = -1
			}
			spd := s.SpeedOverrideMbps
			if spd < -1 {
				spd = -1
			}
			if _, err := stmt.ExecContext(ctx, packageID, s.InboundID, s.CustomName, s.SortOrder, mult, spd, boolToInt(s.Enabled)); err != nil {
				return fmt.Errorf("insert package node setting for inbound %d: %w", s.InboundID, err)
			}
		}
	}
	return tx.Commit()
}

// UpsertPackageNodeSetting inserts or updates a single package-to-inbound binding.
func (r *TrafficRepository) UpsertPackageNodeSetting(ctx context.Context, s PackageNodeSetting) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	mult := s.MultiplierOverride
	if mult == 0 {
		mult = -1
	}
	spd := s.SpeedOverrideMbps
	if spd < -1 {
		spd = -1
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO package_node_settings (
			package_id, inbound_id, custom_name, sort_order,
			multiplier_override, speed_override_mbps, enabled
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(package_id, inbound_id) DO UPDATE SET
			custom_name = excluded.custom_name,
			sort_order = excluded.sort_order,
			multiplier_override = excluded.multiplier_override,
			speed_override_mbps = excluded.speed_override_mbps,
			enabled = excluded.enabled
	`, s.PackageID, s.InboundID, s.CustomName, s.SortOrder, mult, spd, boolToInt(s.Enabled))
	if err != nil {
		return fmt.Errorf("upsert package node setting: %w", err)
	}
	return nil
}

// ListPackageNodeSettings returns all inbound bindings for a package ordered by sort_order then id.
func (r *TrafficRepository) ListPackageNodeSettings(ctx context.Context, packageID int64) ([]PackageNodeSetting, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, package_id, inbound_id, custom_name, sort_order, multiplier_override, speed_override_mbps, enabled
		FROM package_node_settings
		WHERE package_id = ?
		ORDER BY sort_order ASC, id ASC
	`, packageID)
	if err != nil {
		return nil, fmt.Errorf("list package node settings: %w", err)
	}
	defer rows.Close()

	var out []PackageNodeSetting
	for rows.Next() {
		var (
			s       PackageNodeSetting
			enabled int
		)
		if err := rows.Scan(&s.ID, &s.PackageID, &s.InboundID, &s.CustomName, &s.SortOrder, &s.MultiplierOverride, &s.SpeedOverrideMbps, &enabled); err != nil {
			return nil, fmt.Errorf("scan package node setting: %w", err)
		}
		s.Enabled = enabled != 0
		out = append(out, s)
	}
	return out, rows.Err()
}

const userPackageSelectColumns = `
	id, username, package_id, label, credential_email, credential_uuid, credential_secret,
	status, traffic_limit_bytes, traffic_used_up, traffic_used_down, traffic_billed,
	speed_override_mbps, device_override, online_ip_override, sub_short_code,
	started_at, expires_at, cycle_reset_at, degraded_to_id, credentials_synced,
	created_at, updated_at
`

func scanUserPackage(scanner rowScanner) (UserPackage, error) {
	var (
		up         UserPackage
		startedRaw string
		expiresRaw sql.NullString
		cycleRaw   sql.NullString
		degradedTo sql.NullInt64
		credSynced int
		createdRaw string
		updatedRaw string
	)
	err := scanner.Scan(
		&up.ID, &up.Username, &up.PackageID, &up.Label,
		&up.CredentialEmail, &up.CredentialUUID, &up.CredentialSecret,
		&up.Status, &up.TrafficLimitBytes, &up.TrafficUsedUp, &up.TrafficUsedDown, &up.TrafficBilled,
		&up.SpeedOverrideMbps, &up.DeviceOverride, &up.OnlineIPOverride, &up.SubShortCode,
		&startedRaw, &expiresRaw, &cycleRaw, &degradedTo, &credSynced,
		&createdRaw, &updatedRaw,
	)
	if err != nil {
		return UserPackage{}, err
	}
	up.StartedAt, _ = parseSQLiteTime(startedRaw)
	if expiresRaw.Valid {
		up.ExpiresAt = parseSQLiteTimePtr(expiresRaw.String)
	}
	if cycleRaw.Valid {
		up.CycleResetAt = parseSQLiteTimePtr(cycleRaw.String)
	}
	if degradedTo.Valid {
		v := degradedTo.Int64
		up.DegradedToID = &v
	}
	up.CredentialsSynced = credSynced != 0
	up.CreatedAt, _ = parseSQLiteTime(createdRaw)
	up.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
	return up, nil
}

func (r *TrafficRepository) createUserPackageTx(ctx context.Context, tx *sql.Tx, up UserPackage) (UserPackage, error) {
	up.Username = strings.TrimSpace(up.Username)
	if up.Username == "" || up.PackageID <= 0 {
		return UserPackage{}, fmt.Errorf("%w: username and package_id are required", ErrInvalidPackageConfig)
	}
	var durationDays int
	if err := tx.QueryRowContext(ctx, `SELECT duration_days FROM packages WHERE id = ?`, up.PackageID).Scan(&durationDays); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return UserPackage{}, ErrPackageNotFound
		}
		return UserPackage{}, fmt.Errorf("lookup package for user package: %w", err)
	}
	if up.CredentialUUID == "" {
		up.CredentialUUID = uuid.NewString()
	}
	if up.CredentialSecret == "" {
		secret, err := generateRandomHex(16)
		if err != nil {
			return UserPackage{}, err
		}
		up.CredentialSecret = secret
	}
	if up.Status == "" {
		up.Status = UserPackageActive
	}
	if _, ok := allowedUserPackageStatuses[up.Status]; !ok {
		return UserPackage{}, fmt.Errorf("%w: unsupported user package status %q", ErrInvalidPackageConfig, up.Status)
	}
	if up.StartedAt.IsZero() {
		up.StartedAt = time.Now().UTC()
	}
	if up.ExpiresAt == nil && durationDays > 0 {
		exp := up.StartedAt.UTC().AddDate(0, 0, durationDays)
		up.ExpiresAt = &exp
	}

	tempEmail := strings.TrimSpace(up.CredentialEmail)
	needsGeneratedEmail := tempEmail == ""
	if needsGeneratedEmail {
		tempEmail = "pending-" + uuid.NewString()
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO user_packages (
			username, package_id, label, credential_email, credential_uuid, credential_secret,
			status, traffic_limit_bytes, traffic_used_up, traffic_used_down, traffic_billed,
			speed_override_mbps, device_override, online_ip_override, sub_short_code,
			started_at, expires_at, cycle_reset_at, degraded_to_id, credentials_synced
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		up.Username, up.PackageID, up.Label, tempEmail, up.CredentialUUID, up.CredentialSecret,
		up.Status, up.TrafficLimitBytes, up.TrafficUsedUp, up.TrafficUsedDown, up.TrafficBilled,
		up.SpeedOverrideMbps, up.DeviceOverride, up.OnlineIPOverride, up.SubShortCode,
		formatSQLiteTime(up.StartedAt), formatNullableSQLiteTime(up.ExpiresAt), formatNullableSQLiteTime(up.CycleResetAt),
		nullableInt64(up.DegradedToID), boolToInt(up.CredentialsSynced),
	)
	if err != nil {
		return UserPackage{}, fmt.Errorf("insert user package: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return UserPackage{}, fmt.Errorf("user package last insert id: %w", err)
	}
	if needsGeneratedEmail {
		finalEmail := fmt.Sprintf("p%d-%s", id, up.Username)
		if _, err := tx.ExecContext(ctx, `UPDATE user_packages SET credential_email = ? WHERE id = ?`, finalEmail, id); err != nil {
			return UserPackage{}, fmt.Errorf("set credential email: %w", err)
		}
	}

	row := tx.QueryRowContext(ctx, `SELECT `+userPackageSelectColumns+` FROM user_packages WHERE id = ?`, id)
	return scanUserPackage(row)
}

// CreateUserPackage creates a user package instance with unique credential_email (p<id>-<username>).
// Note: callers wishing to inherit speed/device/online_ip from the package should set those override fields to -1.
func (r *TrafficRepository) CreateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error) {
	if r == nil || r.db == nil {
		return UserPackage{}, errors.New("traffic repository not initialized")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return UserPackage{}, fmt.Errorf("begin create user package tx: %w", err)
	}
	defer tx.Rollback()

	created, err := r.createUserPackageTx(ctx, tx, up)
	if err != nil {
		return UserPackage{}, err
	}
	if err := tx.Commit(); err != nil {
		return UserPackage{}, fmt.Errorf("commit create user package: %w", err)
	}
	return created, nil
}

// GetUserPackage retrieves a user package instance by ID.
func (r *TrafficRepository) GetUserPackage(ctx context.Context, id int64) (UserPackage, error) {
	if r == nil || r.db == nil {
		return UserPackage{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+userPackageSelectColumns+` FROM user_packages WHERE id = ?`, id)
	up, err := scanUserPackage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return UserPackage{}, ErrUserPackageNotFound
	}
	if err != nil {
		return UserPackage{}, fmt.Errorf("get user package: %w", err)
	}
	return up, nil
}

// GetUserPackageByEmail retrieves a user package instance by its globally unique credential_email.
func (r *TrafficRepository) GetUserPackageByEmail(ctx context.Context, email string) (UserPackage, error) {
	if r == nil || r.db == nil {
		return UserPackage{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+userPackageSelectColumns+` FROM user_packages WHERE credential_email = ?`, strings.TrimSpace(email))
	up, err := scanUserPackage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return UserPackage{}, ErrUserPackageNotFound
	}
	if err != nil {
		return UserPackage{}, fmt.Errorf("get user package by email: %w", err)
	}
	return up, nil
}

// ListUserPackages lists user package instances matching filter.
func (r *TrafficRepository) ListUserPackages(ctx context.Context, filter UserPackageFilter) ([]UserPackage, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	var (
		clauses []string
		args    []any
	)
	if u := strings.TrimSpace(filter.Username); u != "" {
		clauses = append(clauses, "username = ?")
		args = append(args, u)
	}
	if filter.PackageID != nil {
		clauses = append(clauses, "package_id = ?")
		args = append(args, *filter.PackageID)
	}
	if st := strings.TrimSpace(filter.Status); st != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, st)
	}
	query := `SELECT ` + userPackageSelectColumns + ` FROM user_packages`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY id ASC`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list user packages: %w", err)
	}
	defer rows.Close()

	var out []UserPackage
	for rows.Next() {
		up, err := scanUserPackage(rows)
		if err != nil {
			return nil, fmt.Errorf("scan user package: %w", err)
		}
		out = append(out, up)
	}
	return out, rows.Err()
}

// UpdateUserPackage updates mutable metadata, quotas, overrides, and expiry of a user package instance.
func (r *TrafficRepository) UpdateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error) {
	if r == nil || r.db == nil {
		return UserPackage{}, errors.New("traffic repository not initialized")
	}
	if _, ok := allowedUserPackageStatuses[up.Status]; !ok {
		return UserPackage{}, fmt.Errorf("%w: unsupported status %q", ErrInvalidPackageConfig, up.Status)
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE user_packages SET
			label = ?, status = ?, traffic_limit_bytes = ?,
			speed_override_mbps = ?, device_override = ?, online_ip_override = ?,
			sub_short_code = ?, expires_at = ?, cycle_reset_at = ?,
			credentials_synced = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`,
		up.Label, up.Status, up.TrafficLimitBytes,
		up.SpeedOverrideMbps, up.DeviceOverride, up.OnlineIPOverride,
		up.SubShortCode, formatNullableSQLiteTime(up.ExpiresAt), formatNullableSQLiteTime(up.CycleResetAt),
		boolToInt(up.CredentialsSynced), up.ID,
	)
	if err != nil {
		return UserPackage{}, fmt.Errorf("update user package: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return UserPackage{}, ErrUserPackageNotFound
	}
	return r.GetUserPackage(ctx, up.ID)
}

// DeleteUserPackage deletes a user package instance.
func (r *TrafficRepository) DeleteUserPackage(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM user_packages WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete user package: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrUserPackageNotFound
	}
	return nil
}

// MarkUserPackageCredentialsSynced marks whether credentials have been pushed to all bound servers.
func (r *TrafficRepository) MarkUserPackageCredentialsSynced(ctx context.Context, id int64, synced bool) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE user_packages SET credentials_synced = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?
	`, boolToInt(synced), id)
	if err != nil {
		return fmt.Errorf("mark credentials synced: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrUserPackageNotFound
	}
	return nil
}

// RecordUserPackageTraffic atomically adds uplink/downlink bytes and computes billed traffic
// using the package billing_direction ('down' x1 or 'both' x1 sum) and nodeMultiplier.
func (r *TrafficRepository) RecordUserPackageTraffic(ctx context.Context, id int64, deltaUp, deltaDown int64, nodeMultiplier float64) (UserPackage, error) {
	if r == nil || r.db == nil {
		return UserPackage{}, errors.New("traffic repository not initialized")
	}
	if deltaUp < 0 {
		deltaUp = 0
	}
	if deltaDown < 0 {
		deltaDown = 0
	}
	if nodeMultiplier <= 0 {
		nodeMultiplier = 1.0
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return UserPackage{}, fmt.Errorf("begin record user package traffic tx: %w", err)
	}
	defer tx.Rollback()

	var billingDir string
	err = tx.QueryRowContext(ctx, `
		SELECT p.billing_direction
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.id = ?
	`, id).Scan(&billingDir)
	if errors.Is(err, sql.ErrNoRows) {
		return UserPackage{}, ErrUserPackageNotFound
	}
	if err != nil {
		return UserPackage{}, fmt.Errorf("lookup billing direction: %w", err)
	}

	var baseBytes int64
	if billingDir == BillingDirectionDown {
		baseBytes = deltaDown
	} else {
		baseBytes = deltaUp + deltaDown
	}
	billedDelta := int64(math.Round(float64(baseBytes) * nodeMultiplier))
	if billedDelta < 0 {
		billedDelta = 0
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE user_packages
		SET traffic_used_up = traffic_used_up + ?,
		    traffic_used_down = traffic_used_down + ?,
		    traffic_billed = traffic_billed + ?,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, deltaUp, deltaDown, billedDelta, id); err != nil {
		return UserPackage{}, fmt.Errorf("update user package traffic: %w", err)
	}

	row := tx.QueryRowContext(ctx, `SELECT `+userPackageSelectColumns+` FROM user_packages WHERE id = ?`, id)
	updated, err := scanUserPackage(row)
	if err != nil {
		return UserPackage{}, fmt.Errorf("read updated user package: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return UserPackage{}, fmt.Errorf("commit user package traffic: %w", err)
	}
	return updated, nil
}

// ListExpiredOrExhaustedUserPackages returns active user packages past expires_at or at/over effective traffic limit.
func (r *TrafficRepository) ListExpiredOrExhaustedUserPackages(ctx context.Context, now time.Time) ([]UserPackage, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT up.id, up.username, up.package_id, up.label, up.credential_email, up.credential_uuid, up.credential_secret,
		       up.status, up.traffic_limit_bytes, up.traffic_used_up, up.traffic_used_down, up.traffic_billed,
		       up.speed_override_mbps, up.device_override, up.online_ip_override, up.sub_short_code,
		       up.started_at, up.expires_at, up.cycle_reset_at, up.degraded_to_id, up.credentials_synced,
		       up.created_at, up.updated_at, p.traffic_limit_bytes
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.status = 'active'
		ORDER BY up.id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list active user packages for expiry check: %w", err)
	}
	defer rows.Close()

	nowUTC := now.UTC()
	var out []UserPackage
	for rows.Next() {
		var (
			up         UserPackage
			startedRaw string
			expiresRaw sql.NullString
			cycleRaw   sql.NullString
			degradedTo sql.NullInt64
			credSynced int
			createdRaw string
			updatedRaw string
			pkgLimit   int64
		)
		if err := rows.Scan(
			&up.ID, &up.Username, &up.PackageID, &up.Label,
			&up.CredentialEmail, &up.CredentialUUID, &up.CredentialSecret,
			&up.Status, &up.TrafficLimitBytes, &up.TrafficUsedUp, &up.TrafficUsedDown, &up.TrafficBilled,
			&up.SpeedOverrideMbps, &up.DeviceOverride, &up.OnlineIPOverride, &up.SubShortCode,
			&startedRaw, &expiresRaw, &cycleRaw, &degradedTo, &credSynced,
			&createdRaw, &updatedRaw, &pkgLimit,
		); err != nil {
			return nil, fmt.Errorf("scan user package for expiry check: %w", err)
		}
		up.StartedAt, _ = parseSQLiteTime(startedRaw)
		if expiresRaw.Valid {
			up.ExpiresAt = parseSQLiteTimePtr(expiresRaw.String)
		}
		if cycleRaw.Valid {
			up.CycleResetAt = parseSQLiteTimePtr(cycleRaw.String)
		}
		if degradedTo.Valid {
			v := degradedTo.Int64
			up.DegradedToID = &v
		}
		up.CredentialsSynced = credSynced != 0
		up.CreatedAt, _ = parseSQLiteTime(createdRaw)
		up.UpdatedAt, _ = parseSQLiteTime(updatedRaw)

		effectiveLimit := up.TrafficLimitBytes
		if effectiveLimit <= 0 {
			effectiveLimit = pkgLimit
		}
		expired := up.ExpiresAt != nil && !up.ExpiresAt.After(nowUTC)
		exhausted := effectiveLimit > 0 && up.TrafficBilled >= effectiveLimit
		if expired || exhausted {
			out = append(out, up)
		}
	}
	return out, rows.Err()
}

// ExpireOrDegradeUserPackage atomically disconnects an active user package (status='expired'|'exhausted')
// or degrades it to packages.fallback_package_id if configured.
func (r *TrafficRepository) ExpireOrDegradeUserPackage(ctx context.Context, id int64, reason string, now time.Time) (original UserPackage, degraded *UserPackage, err error) {
	if r == nil || r.db == nil {
		return UserPackage{}, nil, errors.New("traffic repository not initialized")
	}
	if reason != UserPackageExpired && reason != UserPackageExhausted {
		return UserPackage{}, nil, fmt.Errorf("%w: reason must be expired or exhausted", ErrInvalidPackageConfig)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return UserPackage{}, nil, fmt.Errorf("begin expire or degrade tx: %w", err)
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, `SELECT `+userPackageSelectColumns+` FROM user_packages WHERE id = ?`, id)
	original, err = scanUserPackage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return UserPackage{}, nil, ErrUserPackageNotFound
	}
	if err != nil {
		return UserPackage{}, nil, fmt.Errorf("load user package for transition: %w", err)
	}
	if original.Status != UserPackageActive {
		if original.DegradedToID != nil {
			dRow := tx.QueryRowContext(ctx, `SELECT `+userPackageSelectColumns+` FROM user_packages WHERE id = ?`, *original.DegradedToID)
			if d, dErr := scanUserPackage(dRow); dErr == nil {
				degraded = &d
			}
		}
		return original, degraded, nil
	}

	var fallbackID sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT fallback_package_id FROM packages WHERE id = ?`, original.PackageID).Scan(&fallbackID); err != nil {
		return UserPackage{}, nil, fmt.Errorf("query fallback package: %w", err)
	}

	nowStr := formatSQLiteTime(now)
	if fallbackID.Valid {
		fbPkgID := fallbackID.Int64
		created, cErr := r.createUserPackageTx(ctx, tx, UserPackage{
			Username:          original.Username,
			PackageID:         fbPkgID,
			Label:             "fallback",
			Status:            UserPackageActive,
			SpeedOverrideMbps: -1,
			DeviceOverride:    -1,
			OnlineIPOverride:  -1,
			StartedAt:         now.UTC(),
			CredentialsSynced: false,
		})
		if cErr != nil {
			return UserPackage{}, nil, fmt.Errorf("create fallback user package: %w", cErr)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE user_packages
			SET status = ?, degraded_to_id = ?, credentials_synced = 0, updated_at = ?
			WHERE id = ?
		`, UserPackageDegraded, created.ID, nowStr, id); err != nil {
			return UserPackage{}, nil, fmt.Errorf("mark user package degraded: %w", err)
		}
		degraded = &created
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE user_packages
			SET status = ?, credentials_synced = 0, updated_at = ?
			WHERE id = ?
		`, reason, nowStr, id); err != nil {
			return UserPackage{}, nil, fmt.Errorf("mark user package %s: %w", reason, err)
		}
	}

	updatedRow := tx.QueryRowContext(ctx, `SELECT `+userPackageSelectColumns+` FROM user_packages WHERE id = ?`, id)
	original, err = scanUserPackage(updatedRow)
	if err != nil {
		return UserPackage{}, nil, fmt.Errorf("reload transitioned user package: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return UserPackage{}, nil, fmt.Errorf("commit expire or degrade: %w", err)
	}
	return original, degraded, nil
}

// ResetDueUserPackageCycles resets monthly traffic counters for active user packages using bind_day or fixed_day rules.
func (r *TrafficRepository) ResetDueUserPackageCycles(ctx context.Context, now time.Time) (int64, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("traffic repository not initialized")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowUTC := now.UTC()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin user package cycle reset tx: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT up.id, up.started_at, up.cycle_reset_at, p.reset_mode, p.reset_day
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.status = 'active' AND p.reset_mode IN ('bind_day','fixed_day')
	`)
	if err != nil {
		return 0, fmt.Errorf("query user packages for cycle reset: %w", err)
	}

	var dueIDs []int64
	for rows.Next() {
		var (
			id         int64
			startedRaw string
			cycleRaw   sql.NullString
			resetMode  string
			resetDay   int
		)
		if err := rows.Scan(&id, &startedRaw, &cycleRaw, &resetMode, &resetDay); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan user package for cycle reset: %w", err)
		}
		startedAt, ok := parseSQLiteTime(startedRaw)
		if !ok {
			continue
		}
		anchor := startedAt
		if cycleRaw.Valid {
			if parsed := parseSQLiteTimePtr(cycleRaw.String); parsed != nil {
				anchor = *parsed
			}
		}
		day := resetDay
		if resetMode == PackageResetBindDay {
			day = startedAt.Day()
		}
		next, hasNext := nextResetTime(ServerResetMonthly, day, anchor)
		if hasNext && !nowUTC.Before(next) {
			dueIDs = append(dueIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	nowStr := formatSQLiteTime(nowUTC)
	for _, id := range dueIDs {
		if _, err := tx.ExecContext(ctx, `
			UPDATE user_packages
			SET traffic_used_up = 0, traffic_used_down = 0, traffic_billed = 0,
			    cycle_reset_at = ?, updated_at = ?
			WHERE id = ?
		`, nowStr, nowStr, id); err != nil {
			return 0, fmt.Errorf("reset user package %d cycle: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit user package cycle resets: %w", err)
	}
	return int64(len(dueIDs)), nil
}

func normalizeUserExit(e *UserExit) error {
	e.Username = strings.TrimSpace(e.Username)
	e.OutboundTag = strings.TrimSpace(e.OutboundTag)
	if e.Username == "" || e.OutboundTag == "" {
		return errors.New("user exit username and outbound_tag are required")
	}
	if _, ok := allowedUserExitTypes[e.ExitType]; !ok {
		return fmt.Errorf("unsupported user exit type %q", e.ExitType)
	}
	return nil
}

const userExitSelectColumns = `
	id, username, user_package_id, name, server_id, exit_type,
	target_config_enc, target_server_id, target_balancer_id,
	outbound_tag, silent_bind, enabled, remark, created_at, updated_at
`

func (r *TrafficRepository) scanUserExit(scanner rowScanner) (UserExit, error) {
	var (
		e          UserExit
		upID       sql.NullInt64
		srvID      sql.NullInt64
		targetEnc  string
		targetSrv  sql.NullInt64
		targetLB   sql.NullInt64
		silentBind int
		enabled    int
		createdRaw string
		updatedRaw string
	)
	err := scanner.Scan(
		&e.ID, &e.Username, &upID, &e.Name, &srvID, &e.ExitType,
		&targetEnc, &targetSrv, &targetLB,
		&e.OutboundTag, &silentBind, &enabled, &e.Remark, &createdRaw, &updatedRaw,
	)
	if err != nil {
		return UserExit{}, err
	}
	if upID.Valid {
		v := upID.Int64
		e.UserPackageID = &v
	}
	if srvID.Valid {
		v := srvID.Int64
		e.ServerID = &v
	}
	if targetSrv.Valid {
		v := targetSrv.Int64
		e.TargetServerID = &v
	}
	if targetLB.Valid {
		v := targetLB.Int64
		e.TargetBalancerID = &v
	}
	if targetEnc != "" {
		plain, err := r.DecryptSecret(targetEnc)
		if err != nil {
			return UserExit{}, fmt.Errorf("decrypt user exit target config: %w", err)
		}
		e.TargetConfig = plain
	}
	e.SilentBind = silentBind != 0
	e.Enabled = enabled != 0
	e.CreatedAt, _ = parseSQLiteTime(createdRaw)
	e.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
	return e, nil
}

// CreateUserExit inserts a user exit record with target_config encrypted via AES-256-GCM.
func (r *TrafficRepository) CreateUserExit(ctx context.Context, e UserExit) (UserExit, error) {
	if r == nil || r.db == nil {
		return UserExit{}, errors.New("traffic repository not initialized")
	}
	if err := normalizeUserExit(&e); err != nil {
		return UserExit{}, err
	}
	enc, err := r.EncryptSecret(e.TargetConfig)
	if err != nil {
		return UserExit{}, fmt.Errorf("encrypt user exit target config: %w", err)
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO user_exits (
			username, user_package_id, name, server_id, exit_type,
			target_config_enc, target_server_id, target_balancer_id,
			outbound_tag, silent_bind, enabled, remark
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		e.Username, nullableInt64(e.UserPackageID), e.Name, nullableInt64(e.ServerID), e.ExitType,
		enc, nullableInt64(e.TargetServerID), nullableInt64(e.TargetBalancerID),
		e.OutboundTag, boolToInt(e.SilentBind), boolToInt(e.Enabled), e.Remark,
	)
	if err != nil {
		return UserExit{}, fmt.Errorf("create user exit: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return UserExit{}, fmt.Errorf("user exit last insert id: %w", err)
	}
	return r.GetUserExit(ctx, id)
}

// GetUserExit fetches a user exit by ID with target_config decrypted.
func (r *TrafficRepository) GetUserExit(ctx context.Context, id int64) (UserExit, error) {
	if r == nil || r.db == nil {
		return UserExit{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+userExitSelectColumns+` FROM user_exits WHERE id = ?`, id)
	e, err := r.scanUserExit(row)
	if errors.Is(err, sql.ErrNoRows) {
		return UserExit{}, ErrUserExitNotFound
	}
	if err != nil {
		return UserExit{}, fmt.Errorf("get user exit: %w", err)
	}
	return e, nil
}

// ListUserExits returns user exits filtered by optional username and userPackageID.
func (r *TrafficRepository) ListUserExits(ctx context.Context, username string, userPackageID *int64) ([]UserExit, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	var (
		clauses []string
		args    []any
	)
	if u := strings.TrimSpace(username); u != "" {
		clauses = append(clauses, "username = ?")
		args = append(args, u)
	}
	if userPackageID != nil {
		clauses = append(clauses, "user_package_id = ?")
		args = append(args, *userPackageID)
	}
	query := `SELECT ` + userExitSelectColumns + ` FROM user_exits`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY id ASC`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list user exits: %w", err)
	}
	defer rows.Close()

	var out []UserExit
	for rows.Next() {
		e, err := r.scanUserExit(rows)
		if err != nil {
			return nil, fmt.Errorf("scan user exit: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// UpdateUserExit updates an existing user exit record.
func (r *TrafficRepository) UpdateUserExit(ctx context.Context, e UserExit) (UserExit, error) {
	if r == nil || r.db == nil {
		return UserExit{}, errors.New("traffic repository not initialized")
	}
	if err := normalizeUserExit(&e); err != nil {
		return UserExit{}, err
	}
	enc, err := r.EncryptSecret(e.TargetConfig)
	if err != nil {
		return UserExit{}, fmt.Errorf("encrypt user exit target config: %w", err)
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE user_exits SET
			user_package_id = ?, name = ?, server_id = ?, exit_type = ?,
			target_config_enc = ?, target_server_id = ?, target_balancer_id = ?,
			outbound_tag = ?, silent_bind = ?, enabled = ?, remark = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`,
		nullableInt64(e.UserPackageID), e.Name, nullableInt64(e.ServerID), e.ExitType,
		enc, nullableInt64(e.TargetServerID), nullableInt64(e.TargetBalancerID),
		e.OutboundTag, boolToInt(e.SilentBind), boolToInt(e.Enabled), e.Remark, e.ID,
	)
	if err != nil {
		return UserExit{}, fmt.Errorf("update user exit: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return UserExit{}, ErrUserExitNotFound
	}
	return r.GetUserExit(ctx, e.ID)
}

// DeleteUserExit deletes a user exit record.
func (r *TrafficRepository) DeleteUserExit(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM user_exits WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete user exit: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrUserExitNotFound
	}
	return nil
}

// BatchUpsertUserExits atomically imports or updates user exits keyed by outbound_tag.
func (r *TrafficRepository) BatchUpsertUserExits(ctx context.Context, exits []UserExit) (int, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("traffic repository not initialized")
	}
	if len(exits) == 0 {
		return 0, nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin batch upsert user exits tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO user_exits (
			username, user_package_id, name, server_id, exit_type,
			target_config_enc, target_server_id, target_balancer_id,
			outbound_tag, silent_bind, enabled, remark
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(outbound_tag) DO UPDATE SET
			username = excluded.username,
			user_package_id = excluded.user_package_id,
			name = excluded.name,
			server_id = excluded.server_id,
			exit_type = excluded.exit_type,
			target_config_enc = excluded.target_config_enc,
			target_server_id = excluded.target_server_id,
			target_balancer_id = excluded.target_balancer_id,
			silent_bind = excluded.silent_bind,
			enabled = excluded.enabled,
			remark = excluded.remark,
			updated_at = CURRENT_TIMESTAMP
	`)
	if err != nil {
		return 0, fmt.Errorf("prepare user exit upsert: %w", err)
	}
	defer stmt.Close()

	count := 0
	for i := range exits {
		e := exits[i]
		if err := normalizeUserExit(&e); err != nil {
			return 0, fmt.Errorf("exit[%d]: %w", i, err)
		}
		enc, err := r.EncryptSecret(e.TargetConfig)
		if err != nil {
			return 0, fmt.Errorf("encrypt exit[%d] target config: %w", i, err)
		}
		if _, err := stmt.ExecContext(ctx,
			e.Username, nullableInt64(e.UserPackageID), e.Name, nullableInt64(e.ServerID), e.ExitType,
			enc, nullableInt64(e.TargetServerID), nullableInt64(e.TargetBalancerID),
			e.OutboundTag, boolToInt(e.SilentBind), boolToInt(e.Enabled), e.Remark,
		); err != nil {
			return 0, fmt.Errorf("upsert user exit %s: %w", e.OutboundTag, err)
		}
		count++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit batch upsert user exits: %w", err)
	}
	return count, nil
}

const redeemCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func generateSingleRedeemCode(prefix string) (string, error) {
	parts := make([]string, 3)
	for p := 0; p < 3; p++ {
		buf := make([]byte, 4)
		for i := range buf {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(redeemCodeAlphabet))))
			if err != nil {
				return "", fmt.Errorf("generate redeem code entropy: %w", err)
			}
			buf[i] = redeemCodeAlphabet[n.Int64()]
		}
		parts[p] = string(buf)
	}
	cleanPrefix := strings.ToUpper(strings.TrimSpace(prefix))
	if cleanPrefix == "" {
		cleanPrefix = "SUB"
	}
	return cleanPrefix + "-" + strings.Join(parts, "-"), nil
}

const redeemCodeSelectColumns = `
	id, code, purpose, package_id, duration_days, traffic_bytes,
	max_uses, used_count, batch_tag, expires_at, created_by, used_by_json,
	enabled, created_at
`

func scanRedeemCode(scanner rowScanner) (RedeemCode, error) {
	var (
		c          RedeemCode
		pkgID      sql.NullInt64
		expiresRaw sql.NullString
		usedByJSON string
		enabled    int
		createdRaw string
	)
	err := scanner.Scan(
		&c.ID, &c.Code, &c.Purpose, &pkgID, &c.DurationDays, &c.TrafficBytes,
		&c.MaxUses, &c.UsedCount, &c.BatchTag, &expiresRaw, &c.CreatedBy, &usedByJSON,
		&enabled, &createdRaw,
	)
	if err != nil {
		return RedeemCode{}, err
	}
	if pkgID.Valid {
		v := pkgID.Int64
		c.PackageID = &v
	}
	if expiresRaw.Valid {
		c.ExpiresAt = parseSQLiteTimePtr(expiresRaw.String)
	}
	if strings.TrimSpace(usedByJSON) != "" {
		_ = json.Unmarshal([]byte(usedByJSON), &c.UsedBy)
	}
	if c.UsedBy == nil {
		c.UsedBy = []RedeemCodeUse{}
	}
	c.Enabled = enabled != 0
	c.CreatedAt, _ = parseSQLiteTime(createdRaw)
	return c, nil
}

// GenerateRedeemCodes creates a batch of cryptographically random uppercase redeem codes atomically.
func (r *TrafficRepository) GenerateRedeemCodes(ctx context.Context, req GenerateRedeemCodesRequest) ([]RedeemCode, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	if req.Count <= 0 || req.Count > 1000 {
		return nil, fmt.Errorf("%w: count must be between 1 and 1000", ErrInvalidRedeemCode)
	}
	if _, ok := allowedRedeemPurposes[req.Purpose]; !ok {
		return nil, fmt.Errorf("%w: unsupported purpose %q", ErrInvalidRedeemCode, req.Purpose)
	}
	if req.Purpose == RedeemPurposeBindPackage && (req.PackageID == nil || *req.PackageID <= 0) {
		return nil, fmt.Errorf("%w: package_id is required for bind_package", ErrInvalidRedeemCode)
	}
	maxUses := req.MaxUses
	if maxUses <= 0 {
		maxUses = 1
	}
	durationDays := req.DurationDays
	if durationDays < 0 {
		durationDays = 0
	}
	trafficBytes := req.TrafficBytes
	if trafficBytes < 0 {
		trafficBytes = 0
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin generate redeem codes tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO redeem_codes (
			code, purpose, package_id, duration_days, traffic_bytes,
			max_uses, used_count, batch_tag, expires_at, created_by, used_by_json, enabled
		) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, '[]', 1)
	`)
	if err != nil {
		return nil, fmt.Errorf("prepare redeem code insert: %w", err)
	}
	defer stmt.Close()

	created := make([]RedeemCode, 0, req.Count)
	seen := make(map[string]struct{}, req.Count)
	for len(created) < req.Count {
		code, err := generateSingleRedeemCode(req.Prefix)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[code]; dup {
			continue
		}
		seen[code] = struct{}{}
		res, err := stmt.ExecContext(ctx,
			code, req.Purpose, nullableInt64(req.PackageID), durationDays, trafficBytes,
			maxUses, strings.TrimSpace(req.BatchTag), formatNullableSQLiteTime(req.ExpiresAt), strings.TrimSpace(req.CreatedBy),
		)
		if err != nil {
			return nil, fmt.Errorf("insert redeem code: %w", err)
		}
		id, _ := res.LastInsertId()
		row := tx.QueryRowContext(ctx, `SELECT `+redeemCodeSelectColumns+` FROM redeem_codes WHERE id = ?`, id)
		rc, err := scanRedeemCode(row)
		if err != nil {
			return nil, fmt.Errorf("read generated redeem code: %w", err)
		}
		created = append(created, rc)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit generated redeem codes: %w", err)
	}
	return created, nil
}

// GetRedeemCodeByCode looks up a redeem code by normalized uppercase code.
func (r *TrafficRepository) GetRedeemCodeByCode(ctx context.Context, code string) (RedeemCode, error) {
	if r == nil || r.db == nil {
		return RedeemCode{}, errors.New("traffic repository not initialized")
	}
	normalized := strings.ToUpper(strings.TrimSpace(code))
	row := r.db.QueryRowContext(ctx, `SELECT `+redeemCodeSelectColumns+` FROM redeem_codes WHERE code = ?`, normalized)
	rc, err := scanRedeemCode(row)
	if errors.Is(err, sql.ErrNoRows) {
		return RedeemCode{}, ErrRedeemCodeNotFound
	}
	if err != nil {
		return RedeemCode{}, fmt.Errorf("get redeem code: %w", err)
	}
	return rc, nil
}

// ListRedeemCodes lists redeem codes matching filter.
func (r *TrafficRepository) ListRedeemCodes(ctx context.Context, filter RedeemCodeFilter) ([]RedeemCode, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	var (
		clauses []string
		args    []any
	)
	if tag := strings.TrimSpace(filter.BatchTag); tag != "" {
		clauses = append(clauses, "batch_tag = ?")
		args = append(args, tag)
	}
	if purpose := strings.TrimSpace(filter.Purpose); purpose != "" {
		clauses = append(clauses, "purpose = ?")
		args = append(args, purpose)
	}
	if filter.Enabled != nil {
		clauses = append(clauses, "enabled = ?")
		args = append(args, boolToInt(*filter.Enabled))
	}
	query := `SELECT ` + redeemCodeSelectColumns + ` FROM redeem_codes`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY id DESC`
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	}
	query += ` LIMIT ? OFFSET ?`
	args = append(args, limit, max(filter.Offset, 0))

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list redeem codes: %w", err)
	}
	defer rows.Close()

	var out []RedeemCode
	for rows.Next() {
		rc, err := scanRedeemCode(rows)
		if err != nil {
			return nil, fmt.Errorf("scan redeem code: %w", err)
		}
		out = append(out, rc)
	}
	return out, rows.Err()
}

// DisableRedeemCode disables a redeem code so further redemptions are rejected.
func (r *TrafficRepository) DisableRedeemCode(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `UPDATE redeem_codes SET enabled = 0 WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("disable redeem code: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrRedeemCodeNotFound
	}
	return nil
}

// RedeemCodeTx atomically redeems a code inside a single SQLite write transaction with guarded
// used_count < max_uses enforcement to prevent double-spending under concurrent callers.
func (r *TrafficRepository) RedeemCodeTx(ctx context.Context, code, username string, targetUserPackageID int64, now time.Time) (RedeemCodeResult, error) {
	if r == nil || r.db == nil {
		return RedeemCodeResult{}, errors.New("traffic repository not initialized")
	}
	normalized := strings.ToUpper(strings.TrimSpace(code))
	username = strings.TrimSpace(username)
	if normalized == "" || username == "" {
		return RedeemCodeResult{}, fmt.Errorf("%w: code and username are required", ErrInvalidRedeemCode)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowUTC := now.UTC()
	nowStr := formatSQLiteTime(nowUTC)

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return RedeemCodeResult{}, fmt.Errorf("begin redeem code tx: %w", err)
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, `SELECT `+redeemCodeSelectColumns+` FROM redeem_codes WHERE code = ?`, normalized)
	rc, err := scanRedeemCode(row)
	if errors.Is(err, sql.ErrNoRows) {
		return RedeemCodeResult{}, ErrRedeemCodeNotFound
	}
	if err != nil {
		return RedeemCodeResult{}, fmt.Errorf("query redeem code: %w", err)
	}
	if !rc.Enabled {
		return RedeemCodeResult{}, ErrRedeemCodeDisabled
	}
	if rc.ExpiresAt != nil && !rc.ExpiresAt.After(nowUTC) {
		return RedeemCodeResult{}, ErrRedeemCodeExpired
	}
	if rc.UsedCount >= rc.MaxUses {
		return RedeemCodeResult{}, ErrRedeemCodeExhausted
	}

	var resultPkg *UserPackage
	switch rc.Purpose {
	case RedeemPurposeBindPackage:
		if rc.PackageID == nil || *rc.PackageID <= 0 {
			return RedeemCodeResult{}, fmt.Errorf("%w: bind_package code lacks package_id", ErrInvalidRedeemCode)
		}
		var expiresAt *time.Time
		if rc.DurationDays > 0 {
			exp := nowUTC.AddDate(0, 0, rc.DurationDays)
			expiresAt = &exp
		}
		created, cErr := r.createUserPackageTx(ctx, tx, UserPackage{
			Username:          username,
			PackageID:         *rc.PackageID,
			Label:             rc.BatchTag,
			Status:            UserPackageActive,
			TrafficLimitBytes: rc.TrafficBytes,
			SpeedOverrideMbps: -1,
			DeviceOverride:    -1,
			OnlineIPOverride:  -1,
			StartedAt:         nowUTC,
			ExpiresAt:         expiresAt,
		})
		if cErr != nil {
			return RedeemCodeResult{}, cErr
		}
		resultPkg = &created

	case RedeemPurposeRenew:
		if targetUserPackageID > 0 {
			upRow := tx.QueryRowContext(ctx, `SELECT `+userPackageSelectColumns+` FROM user_packages WHERE id = ? AND username = ?`, targetUserPackageID, username)
			up, uErr := scanUserPackage(upRow)
			if errors.Is(uErr, sql.ErrNoRows) {
				return RedeemCodeResult{}, ErrUserPackageNotFound
			}
			if uErr != nil {
				return RedeemCodeResult{}, fmt.Errorf("load target user package for renew: %w", uErr)
			}
			newExpires := up.ExpiresAt
			if rc.DurationDays > 0 {
				base := nowUTC
				if up.ExpiresAt != nil && up.ExpiresAt.After(nowUTC) {
					base = *up.ExpiresAt
				}
				exp := base.AddDate(0, 0, rc.DurationDays)
				newExpires = &exp
			}
			newLimit := up.TrafficLimitBytes
			if rc.TrafficBytes > 0 {
				newLimit += rc.TrafficBytes
			}
			newStatus := up.Status
			if newStatus == UserPackageExpired || newStatus == UserPackageExhausted {
				newStatus = UserPackageActive
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE user_packages
				SET status = ?, expires_at = ?, traffic_limit_bytes = ?, credentials_synced = 0, updated_at = ?
				WHERE id = ?
			`, newStatus, formatNullableSQLiteTime(newExpires), newLimit, nowStr, up.ID); err != nil {
				return RedeemCodeResult{}, fmt.Errorf("renew user package: %w", err)
			}
			reloaded, rErr := scanUserPackage(tx.QueryRowContext(ctx, `SELECT `+userPackageSelectColumns+` FROM user_packages WHERE id = ?`, up.ID))
			if rErr != nil {
				return RedeemCodeResult{}, rErr
			}
			resultPkg = &reloaded
		} else if rc.PackageID != nil && *rc.PackageID > 0 {
			var expiresAt *time.Time
			if rc.DurationDays > 0 {
				exp := nowUTC.AddDate(0, 0, rc.DurationDays)
				expiresAt = &exp
			}
			created, cErr := r.createUserPackageTx(ctx, tx, UserPackage{
				Username:          username,
				PackageID:         *rc.PackageID,
				Label:             "renew",
				Status:            UserPackageActive,
				TrafficLimitBytes: rc.TrafficBytes,
				SpeedOverrideMbps: -1,
				DeviceOverride:    -1,
				OnlineIPOverride:  -1,
				StartedAt:         nowUTC,
				ExpiresAt:         expiresAt,
			})
			if cErr != nil {
				return RedeemCodeResult{}, cErr
			}
			resultPkg = &created
		}

	case RedeemPurposeRegister:
		if rc.PackageID != nil && *rc.PackageID > 0 {
			var expiresAt *time.Time
			if rc.DurationDays > 0 {
				exp := nowUTC.AddDate(0, 0, rc.DurationDays)
				expiresAt = &exp
			}
			created, cErr := r.createUserPackageTx(ctx, tx, UserPackage{
				Username:          username,
				PackageID:         *rc.PackageID,
				Label:             "register",
				Status:            UserPackageActive,
				TrafficLimitBytes: rc.TrafficBytes,
				SpeedOverrideMbps: -1,
				DeviceOverride:    -1,
				OnlineIPOverride:  -1,
				StartedAt:         nowUTC,
				ExpiresAt:         expiresAt,
			})
			if cErr != nil {
				return RedeemCodeResult{}, cErr
			}
			resultPkg = &created
		}
	}

	useEntry := RedeemCodeUse{
		Username: username,
		UsedAt:   nowStr,
	}
	if resultPkg != nil {
		useEntry.UserPackageID = resultPkg.ID
	}
	usedBy := append(rc.UsedBy, useEntry)
	usedByJSON, err := json.Marshal(usedBy)
	if err != nil {
		return RedeemCodeResult{}, fmt.Errorf("encode used_by_json: %w", err)
	}

	updateRes, err := tx.ExecContext(ctx, `
		UPDATE redeem_codes
		SET used_count = used_count + 1, used_by_json = ?
		WHERE id = ? AND enabled = 1 AND used_count < max_uses AND (expires_at IS NULL OR expires_at > ?)
	`, string(usedByJSON), rc.ID, nowStr)
	if err != nil {
		return RedeemCodeResult{}, fmt.Errorf("consume redeem code: %w", err)
	}
	affected, _ := updateRes.RowsAffected()
	if affected != 1 {
		return RedeemCodeResult{}, ErrRedeemCodeExhausted
	}

	updatedCode, err := scanRedeemCode(tx.QueryRowContext(ctx, `SELECT `+redeemCodeSelectColumns+` FROM redeem_codes WHERE id = ?`, rc.ID))
	if err != nil {
		return RedeemCodeResult{}, fmt.Errorf("reload redeem code: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return RedeemCodeResult{}, fmt.Errorf("commit redeem code: %w", err)
	}
	return RedeemCodeResult{
		Code:        updatedCode,
		UserPackage: resultPkg,
	}, nil
}
