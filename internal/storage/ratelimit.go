package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	RateLimitScopeGlobal      = "global"
	RateLimitScopePackage     = "package"
	RateLimitScopeUserPackage = "user_package"

	RateLimitModeSustained = "sustained"
	RateLimitModeBurst     = "burst"
)

var (
	ErrRateLimitRuleNotFound = errors.New("rate limit rule not found")
	ErrInvalidRateLimitRule  = errors.New("invalid rate limit rule")
)

var (
	allowedRateLimitScopes = map[string]struct{}{
		RateLimitScopeGlobal:      {},
		RateLimitScopePackage:     {},
		RateLimitScopeUserPackage: {},
	}
	allowedRateLimitModes = map[string]struct{}{
		RateLimitModeSustained: {},
		RateLimitModeBurst:     {},
	}
	allowedAuditTriggerModes = map[string]struct{}{
		"sustained": {},
		"burst":     {},
		"manual":    {},
	}
	allowedAuditActions = map[string]struct{}{
		"applied":  {},
		"expired":  {},
		"released": {},
		"override": {},
	}
)

// RateLimitRule defines an automatic sustained or burst speed-limit policy.
type RateLimitRule struct {
	ID              int64     `json:"id"`
	Scope           string    `json:"scope"`
	ScopeID         int64     `json:"scope_id"`
	Mode            string    `json:"mode"`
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

// EffectiveUserLimit holds the merged two-level runtime rate limit pushed to an agent via ratelimit.push.
// Precedence: user_package override >= 0 > package_node_settings override >= 0 > package default.
// SpeedLimitBps is expressed in bytes per second (Mbps * 125_000).
type EffectiveUserLimit struct {
	UserPackageID   int64   `json:"user_package_id"`
	Username        string  `json:"username"`
	CredentialEmail string  `json:"credential_email"`
	PackageID       int64   `json:"package_id"`
	SpeedLimitMbps  float64 `json:"speed_limit_mbps"`
	SpeedLimitBps   int64   `json:"speed_limit_bps"`
	DeviceLimit     int     `json:"device_limit"`
	OnlineIPLimit   int     `json:"online_ip_limit"`
	IPExceedAction  string  `json:"ip_exceed_action"`
}

// SpeedLimitAudit records a speed-limit enforcement or release event.
type SpeedLimitAudit struct {
	ID               int64      `json:"id"`
	ServerID         *int64     `json:"server_id"`
	UserPackageID    *int64     `json:"user_package_id"`
	Username         string     `json:"username"`
	CredentialEmail  string     `json:"credential_email"`
	RuleID           *int64     `json:"rule_id"`
	TriggerMode      string     `json:"trigger_mode"`
	ObservedMbps     float64    `json:"observed_mbps"`
	AppliedLimitMbps float64    `json:"applied_limit_mbps"`
	DurationSeconds  int        `json:"duration_seconds"`
	Action           string     `json:"action"`
	Detail           string     `json:"detail"`
	TriggeredAt      time.Time  `json:"triggered_at"`
	ExpiresAt        *time.Time `json:"expires_at"`
}

// SpeedLimitAuditFilter filters speed_limit_audits queries.
type SpeedLimitAuditFilter struct {
	ServerID      *int64
	UserPackageID *int64
	Username      string
	TriggerMode   string
	Action        string
	From          *time.Time
	To            *time.Time
	Limit         int
	Offset        int
}

func normalizeRateLimitRule(rule *RateLimitRule) error {
	if _, ok := allowedRateLimitScopes[rule.Scope]; !ok {
		return fmt.Errorf("%w: unsupported scope %q", ErrInvalidRateLimitRule, rule.Scope)
	}
	if rule.Scope == RateLimitScopeGlobal {
		rule.ScopeID = 0
	} else if rule.ScopeID <= 0 {
		return fmt.Errorf("%w: scope_id must be positive for %s", ErrInvalidRateLimitRule, rule.Scope)
	}
	if _, ok := allowedRateLimitModes[rule.Mode]; !ok {
		return fmt.Errorf("%w: unsupported mode %q", ErrInvalidRateLimitRule, rule.Mode)
	}
	if rule.ThresholdMbps <= 0 {
		return fmt.Errorf("%w: threshold_mbps must be positive", ErrInvalidRateLimitRule)
	}
	if rule.LimitMbps < 0 {
		return fmt.Errorf("%w: limit_mbps must not be negative", ErrInvalidRateLimitRule)
	}
	if rule.SustainSeconds <= 0 {
		rule.SustainSeconds = 30
	}
	if rule.WindowSeconds <= 0 {
		rule.WindowSeconds = 60
	}
	if rule.BurstCount <= 0 {
		rule.BurstCount = 3
	}
	if rule.DurationSeconds <= 0 {
		rule.DurationSeconds = 300
	}
	if rule.CooldownSeconds < 0 {
		rule.CooldownSeconds = 0
	}
	return nil
}

const rateLimitRuleSelectColumns = `
	id, scope, scope_id, mode, threshold_mbps, sustain_seconds, window_seconds,
	burst_count, limit_mbps, duration_seconds, cooldown_seconds, enabled, created_at, updated_at
`

func scanRateLimitRule(scanner rowScanner) (RateLimitRule, error) {
	var (
		rule       RateLimitRule
		enabled    int
		createdRaw string
		updatedRaw string
	)
	err := scanner.Scan(
		&rule.ID, &rule.Scope, &rule.ScopeID, &rule.Mode, &rule.ThresholdMbps,
		&rule.SustainSeconds, &rule.WindowSeconds, &rule.BurstCount, &rule.LimitMbps,
		&rule.DurationSeconds, &rule.CooldownSeconds, &enabled, &createdRaw, &updatedRaw,
	)
	if err != nil {
		return RateLimitRule{}, err
	}
	rule.Enabled = enabled != 0
	rule.CreatedAt, _ = parseSQLiteTime(createdRaw)
	rule.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
	return rule, nil
}

// UpsertRateLimitRule creates or updates a rate limit rule keyed by (scope, scope_id, mode).
func (r *TrafficRepository) UpsertRateLimitRule(ctx context.Context, rule RateLimitRule) (RateLimitRule, error) {
	if r == nil || r.db == nil {
		return RateLimitRule{}, errors.New("traffic repository not initialized")
	}
	if err := normalizeRateLimitRule(&rule); err != nil {
		return RateLimitRule{}, err
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO ratelimit_rules (
			scope, scope_id, mode, threshold_mbps, sustain_seconds, window_seconds,
			burst_count, limit_mbps, duration_seconds, cooldown_seconds, enabled
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, scope_id, mode) DO UPDATE SET
			threshold_mbps = excluded.threshold_mbps,
			sustain_seconds = excluded.sustain_seconds,
			window_seconds = excluded.window_seconds,
			burst_count = excluded.burst_count,
			limit_mbps = excluded.limit_mbps,
			duration_seconds = excluded.duration_seconds,
			cooldown_seconds = excluded.cooldown_seconds,
			enabled = excluded.enabled,
			updated_at = CURRENT_TIMESTAMP
	`,
		rule.Scope, rule.ScopeID, rule.Mode, rule.ThresholdMbps, rule.SustainSeconds,
		rule.WindowSeconds, rule.BurstCount, rule.LimitMbps, rule.DurationSeconds,
		rule.CooldownSeconds, boolToInt(rule.Enabled),
	)
	if err != nil {
		return RateLimitRule{}, fmt.Errorf("upsert rate limit rule: %w", err)
	}
	row := r.db.QueryRowContext(ctx, `
		SELECT `+rateLimitRuleSelectColumns+`
		FROM ratelimit_rules
		WHERE scope = ? AND scope_id = ? AND mode = ?
	`, rule.Scope, rule.ScopeID, rule.Mode)
	return scanRateLimitRule(row)
}

// GetRateLimitRule fetches a rate limit rule by ID.
func (r *TrafficRepository) GetRateLimitRule(ctx context.Context, id int64) (RateLimitRule, error) {
	if r == nil || r.db == nil {
		return RateLimitRule{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+rateLimitRuleSelectColumns+` FROM ratelimit_rules WHERE id = ?`, id)
	rule, err := scanRateLimitRule(row)
	if errors.Is(err, sql.ErrNoRows) {
		return RateLimitRule{}, ErrRateLimitRuleNotFound
	}
	if err != nil {
		return RateLimitRule{}, fmt.Errorf("get rate limit rule: %w", err)
	}
	return rule, nil
}

// ListRateLimitRules lists rate limit rules optionally filtered by scope and scopeID.
func (r *TrafficRepository) ListRateLimitRules(ctx context.Context, scope string, scopeID *int64) ([]RateLimitRule, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	var (
		clauses []string
		args    []any
	)
	if s := strings.TrimSpace(scope); s != "" {
		clauses = append(clauses, "scope = ?")
		args = append(args, s)
	}
	if scopeID != nil {
		clauses = append(clauses, "scope_id = ?")
		args = append(args, *scopeID)
	}
	query := `SELECT ` + rateLimitRuleSelectColumns + ` FROM ratelimit_rules`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY scope ASC, scope_id ASC, mode ASC`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list rate limit rules: %w", err)
	}
	defer rows.Close()

	var out []RateLimitRule
	for rows.Next() {
		rule, err := scanRateLimitRule(rows)
		if err != nil {
			return nil, fmt.Errorf("scan rate limit rule: %w", err)
		}
		out = append(out, rule)
	}
	return out, rows.Err()
}

// DeleteRateLimitRule deletes a rate limit rule by ID.
func (r *TrafficRepository) DeleteRateLimitRule(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM ratelimit_rules WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete rate limit rule: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrRateLimitRuleNotFound
	}
	return nil
}

// ResolveEffectiveUserLimits computes merged two-level effective rate limits for all active user packages
// bound to enabled inbounds on serverID.
func (r *TrafficRepository) ResolveEffectiveUserLimits(ctx context.Context, serverID int64) ([]EffectiveUserLimit, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			up.id, up.username, up.credential_email, up.package_id,
			up.speed_override_mbps, up.device_override, up.online_ip_override,
			p.speed_limit_mbps, p.device_limit, p.online_ip_limit, p.ip_exceed_action,
			pns.speed_override_mbps
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		JOIN package_node_settings pns ON pns.package_id = p.id AND pns.enabled = 1
		JOIN xray_inbounds xi ON xi.id = pns.inbound_id AND xi.enabled = 1
		WHERE xi.server_id = ? AND up.status = 'active'
		ORDER BY up.id ASC
	`, serverID)
	if err != nil {
		return nil, fmt.Errorf("resolve effective user limits: %w", err)
	}
	defer rows.Close()

	type accumulator struct {
		limit          EffectiveUserLimit
		userSpeedOvr   float64
		pkgSpeed       float64
		hasNodeOvr     bool
		minPositiveOvr float64
		hasZeroNodeOvr bool
	}
	byID := make(map[int64]*accumulator)
	var order []int64

	for rows.Next() {
		var (
			upID         int64
			username     string
			credEmail    string
			pkgID        int64
			userSpeedOvr float64
			userDevOvr   int
			userIPOvr    int
			pkgSpeed     float64
			pkgDev       int
			pkgIP        int
			ipAction     string
			nodeSpeedOvr float64
		)
		if err := rows.Scan(
			&upID, &username, &credEmail, &pkgID,
			&userSpeedOvr, &userDevOvr, &userIPOvr,
			&pkgSpeed, &pkgDev, &pkgIP, &ipAction,
			&nodeSpeedOvr,
		); err != nil {
			return nil, fmt.Errorf("scan effective user limit row: %w", err)
		}
		acc, exists := byID[upID]
		if !exists {
			devLimit := pkgDev
			if userDevOvr >= 0 {
				devLimit = userDevOvr
			}
			ipLimit := pkgIP
			if userIPOvr >= 0 {
				ipLimit = userIPOvr
			}
			acc = &accumulator{
				limit: EffectiveUserLimit{
					UserPackageID:   upID,
					Username:        username,
					CredentialEmail: credEmail,
					PackageID:       pkgID,
					DeviceLimit:     devLimit,
					OnlineIPLimit:   ipLimit,
					IPExceedAction:  ipAction,
				},
				userSpeedOvr: userSpeedOvr,
				pkgSpeed:     pkgSpeed,
			}
			byID[upID] = acc
			order = append(order, upID)
		}
		if nodeSpeedOvr >= 0 {
			acc.hasNodeOvr = true
			if nodeSpeedOvr == 0 {
				acc.hasZeroNodeOvr = true
			} else if acc.minPositiveOvr == 0 || nodeSpeedOvr < acc.minPositiveOvr {
				acc.minPositiveOvr = nodeSpeedOvr
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]EffectiveUserLimit, 0, len(order))
	for _, id := range order {
		acc := byID[id]
		speed := acc.pkgSpeed
		switch {
		case acc.userSpeedOvr >= 0:
			speed = acc.userSpeedOvr
		case acc.hasNodeOvr && acc.minPositiveOvr > 0:
			speed = acc.minPositiveOvr
		case acc.hasNodeOvr && acc.hasZeroNodeOvr:
			speed = 0
		}
		if speed < 0 {
			speed = 0
		}
		acc.limit.SpeedLimitMbps = speed
		acc.limit.SpeedLimitBps = int64(math.Round(speed * 125000))
		out = append(out, acc.limit)
	}
	return out, nil
}

// CreateSpeedLimitAudit appends a rate-limit audit entry.
func (r *TrafficRepository) CreateSpeedLimitAudit(ctx context.Context, a SpeedLimitAudit) (SpeedLimitAudit, error) {
	if r == nil || r.db == nil {
		return SpeedLimitAudit{}, errors.New("traffic repository not initialized")
	}
	a.Username = strings.TrimSpace(a.Username)
	if a.Username == "" {
		return SpeedLimitAudit{}, errors.New("speed limit audit username is required")
	}
	if _, ok := allowedAuditTriggerModes[a.TriggerMode]; !ok {
		return SpeedLimitAudit{}, fmt.Errorf("unsupported trigger_mode %q", a.TriggerMode)
	}
	if _, ok := allowedAuditActions[a.Action]; !ok {
		return SpeedLimitAudit{}, fmt.Errorf("unsupported audit action %q", a.Action)
	}
	triggeredAt := a.TriggeredAt
	if triggeredAt.IsZero() {
		triggeredAt = time.Now().UTC()
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO speed_limit_audits (
			server_id, user_package_id, username, credential_email, rule_id,
			trigger_mode, observed_mbps, applied_limit_mbps, duration_seconds,
			action, detail, triggered_at, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		nullableInt64(a.ServerID), nullableInt64(a.UserPackageID), a.Username, a.CredentialEmail, nullableInt64(a.RuleID),
		a.TriggerMode, a.ObservedMbps, a.AppliedLimitMbps, a.DurationSeconds,
		a.Action, a.Detail, formatSQLiteTime(triggeredAt), formatNullableSQLiteTime(a.ExpiresAt),
	)
	if err != nil {
		return SpeedLimitAudit{}, fmt.Errorf("create speed limit audit: %w", err)
	}
	id, _ := res.LastInsertId()
	row := r.db.QueryRowContext(ctx, `
		SELECT id, server_id, user_package_id, username, credential_email, rule_id,
		       trigger_mode, observed_mbps, applied_limit_mbps, duration_seconds,
		       action, detail, triggered_at, expires_at
		FROM speed_limit_audits WHERE id = ?
	`, id)
	return scanSpeedLimitAudit(row)
}

func scanSpeedLimitAudit(scanner rowScanner) (SpeedLimitAudit, error) {
	var (
		a          SpeedLimitAudit
		srvID      sql.NullInt64
		upID       sql.NullInt64
		ruleID     sql.NullInt64
		trigRaw    string
		expiresRaw sql.NullString
	)
	err := scanner.Scan(
		&a.ID, &srvID, &upID, &a.Username, &a.CredentialEmail, &ruleID,
		&a.TriggerMode, &a.ObservedMbps, &a.AppliedLimitMbps, &a.DurationSeconds,
		&a.Action, &a.Detail, &trigRaw, &expiresRaw,
	)
	if err != nil {
		return SpeedLimitAudit{}, err
	}
	if srvID.Valid {
		v := srvID.Int64
		a.ServerID = &v
	}
	if upID.Valid {
		v := upID.Int64
		a.UserPackageID = &v
	}
	if ruleID.Valid {
		v := ruleID.Int64
		a.RuleID = &v
	}
	a.TriggeredAt, _ = parseSQLiteTime(trigRaw)
	if expiresRaw.Valid {
		a.ExpiresAt = parseSQLiteTimePtr(expiresRaw.String)
	}
	return a, nil
}

// ListSpeedLimitAudits returns paginated speed-limit audit rows matching filter and the total count.
func (r *TrafficRepository) ListSpeedLimitAudits(ctx context.Context, filter SpeedLimitAuditFilter) ([]SpeedLimitAudit, int64, error) {
	if r == nil || r.db == nil {
		return nil, 0, errors.New("traffic repository not initialized")
	}
	var (
		clauses []string
		args    []any
	)
	if filter.ServerID != nil {
		clauses = append(clauses, "server_id = ?")
		args = append(args, *filter.ServerID)
	}
	if filter.UserPackageID != nil {
		clauses = append(clauses, "user_package_id = ?")
		args = append(args, *filter.UserPackageID)
	}
	if u := strings.TrimSpace(filter.Username); u != "" {
		clauses = append(clauses, "username = ?")
		args = append(args, u)
	}
	if m := strings.TrimSpace(filter.TriggerMode); m != "" {
		clauses = append(clauses, "trigger_mode = ?")
		args = append(args, m)
	}
	if act := strings.TrimSpace(filter.Action); act != "" {
		clauses = append(clauses, "action = ?")
		args = append(args, act)
	}
	if filter.From != nil && !filter.From.IsZero() {
		clauses = append(clauses, "triggered_at >= ?")
		args = append(args, formatSQLiteTime(*filter.From))
	}
	if filter.To != nil && !filter.To.IsZero() {
		clauses = append(clauses, "triggered_at <= ?")
		args = append(args, formatSQLiteTime(*filter.To))
	}

	whereSQL := ""
	if len(clauses) > 0 {
		whereSQL = " WHERE " + strings.Join(clauses, " AND ")
	}

	var total int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM speed_limit_audits`+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count speed limit audits: %w", err)
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, server_id, user_package_id, username, credential_email, rule_id,
		       trigger_mode, observed_mbps, applied_limit_mbps, duration_seconds,
		       action, detail, triggered_at, expires_at
		FROM speed_limit_audits`+whereSQL+`
		ORDER BY triggered_at DESC, id DESC
		LIMIT ? OFFSET ?
	`, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list speed limit audits: %w", err)
	}
	defer rows.Close()

	var out []SpeedLimitAudit
	for rows.Next() {
		a, err := scanSpeedLimitAudit(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan speed limit audit: %w", err)
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}
