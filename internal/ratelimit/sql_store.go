package ratelimit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const sqliteTimeLayout = "2006-01-02 15:04:05"

// SQLStore is a 100% parameterized *sql.DB adapter implementing RateLimitStore.
type SQLStore struct {
	db *sql.DB
}

// NewSQLStore wraps an existing SQLite *sql.DB connection.
func NewSQLStore(db *sql.DB) *SQLStore {
	return &SQLStore{db: db}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func formatTime(t time.Time) string {
	return t.UTC().Format(sqliteTimeLayout)
}

func formatNullTime(t *time.Time) sql.NullString {
	if t == nil || t.IsZero() {
		return sql.NullString{}
	}
	return sql.NullString{String: formatTime(*t), Valid: true}
}

func formatNullInt64(v *int64) sql.NullInt64 {
	if v == nil || *v <= 0 {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

func parseSQLiteTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	layouts := []string{
		sqliteTimeLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func parseNullTime(ns sql.NullString) *time.Time {
	if !ns.Valid || strings.TrimSpace(ns.String) == "" {
		return nil
	}
	t := parseSQLiteTime(ns.String)
	if t.IsZero() {
		return nil
	}
	return &t
}

const ruleColumns = `id, scope, scope_id, mode, threshold_mbps, sustain_seconds,
	window_seconds, burst_count, limit_mbps, duration_seconds, cooldown_seconds,
	enabled, created_at, updated_at`

func scanRule(row interface{ Scan(dest ...any) error }) (Rule, error) {
	var (
		r                  Rule
		enabled            int
		createdRaw, updRaw string
	)
	if err := row.Scan(
		&r.ID, &r.Scope, &r.ScopeID, &r.Mode, &r.ThresholdMbps, &r.SustainSeconds,
		&r.WindowSeconds, &r.BurstCount, &r.LimitMbps, &r.DurationSeconds, &r.CooldownSeconds,
		&enabled, &createdRaw, &updRaw,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Rule{}, ErrNotFound
		}
		return Rule{}, err
	}
	r.Enabled = enabled != 0
	r.CreatedAt = parseSQLiteTime(createdRaw)
	r.UpdatedAt = parseSQLiteTime(updRaw)
	return r, nil
}

func (s *SQLStore) CreateRule(ctx context.Context, r Rule) (Rule, error) {
	now := formatTime(time.Now().UTC())
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO ratelimit_rules (
			scope, scope_id, mode, threshold_mbps, sustain_seconds,
			window_seconds, burst_count, limit_mbps, duration_seconds, cooldown_seconds,
			enabled, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Scope, r.ScopeID, r.Mode, r.ThresholdMbps, r.SustainSeconds,
		r.WindowSeconds, r.BurstCount, r.LimitMbps, r.DurationSeconds, r.CooldownSeconds,
		boolToInt(r.Enabled), now, now,
	)
	if err != nil {
		return Rule{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Rule{}, err
	}
	return s.GetRule(ctx, id)
}

func (s *SQLStore) UpdateRule(ctx context.Context, r Rule) (Rule, error) {
	now := formatTime(time.Now().UTC())
	res, err := s.db.ExecContext(ctx, `
		UPDATE ratelimit_rules SET
			scope = ?, scope_id = ?, mode = ?, threshold_mbps = ?, sustain_seconds = ?,
			window_seconds = ?, burst_count = ?, limit_mbps = ?, duration_seconds = ?,
			cooldown_seconds = ?, enabled = ?, updated_at = ?
		WHERE id = ?`,
		r.Scope, r.ScopeID, r.Mode, r.ThresholdMbps, r.SustainSeconds,
		r.WindowSeconds, r.BurstCount, r.LimitMbps, r.DurationSeconds,
		r.CooldownSeconds, boolToInt(r.Enabled), now, r.ID,
	)
	if err != nil {
		return Rule{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return Rule{}, ErrNotFound
	}
	return s.GetRule(ctx, r.ID)
}

func (s *SQLStore) DeleteRule(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM ratelimit_rules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLStore) GetRule(ctx context.Context, id int64) (Rule, error) {
	return scanRule(s.db.QueryRowContext(ctx, `SELECT `+ruleColumns+` FROM ratelimit_rules WHERE id = ?`, id))
}

func (s *SQLStore) ListRules(ctx context.Context, scope string, scopeID *int64) ([]Rule, error) {
	clauses := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if strings.TrimSpace(scope) != "" {
		clauses = append(clauses, "scope = ?")
		args = append(args, strings.TrimSpace(scope))
	}
	if scopeID != nil {
		clauses = append(clauses, "scope_id = ?")
		args = append(args, *scopeID)
	}
	query := `SELECT ` + ruleColumns + ` FROM ratelimit_rules`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY scope ASC, scope_id ASC, mode ASC, id ASC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Rule, 0)
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLStore) InsertAudit(ctx context.Context, a Audit) (Audit, error) {
	triggeredAt := a.TriggeredAt
	if triggeredAt.IsZero() {
		triggeredAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO speed_limit_audits (
			server_id, user_package_id, username, credential_email, rule_id,
			trigger_mode, observed_mbps, applied_limit_mbps, duration_seconds,
			action, detail, triggered_at, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		formatNullInt64(a.ServerID), formatNullInt64(a.UserPackageID),
		a.Username, a.CredentialEmail, formatNullInt64(a.RuleID),
		a.TriggerMode, a.ObservedMbps, a.AppliedLimitMbps, a.DurationSeconds,
		a.Action, a.Detail, formatTime(triggeredAt), formatNullTime(a.ExpiresAt),
	)
	if err != nil {
		return Audit{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Audit{}, err
	}
	a.ID = id
	a.TriggeredAt = triggeredAt.UTC()
	return a, nil
}

func (s *SQLStore) ListAudits(ctx context.Context, filter AuditFilter) ([]Audit, int, error) {
	clauses := make([]string, 0, 3)
	args := make([]any, 0, 5)
	if strings.TrimSpace(filter.Username) != "" {
		clauses = append(clauses, "username = ?")
		args = append(args, strings.TrimSpace(filter.Username))
	}
	if filter.UserPackageID > 0 {
		clauses = append(clauses, "user_package_id = ?")
		args = append(args, filter.UserPackageID)
	}
	if strings.TrimSpace(filter.Action) != "" {
		clauses = append(clauses, "action = ?")
		args = append(args, strings.TrimSpace(filter.Action))
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM speed_limit_audits`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	query := `SELECT id, server_id, user_package_id, username, credential_email, rule_id,
		trigger_mode, observed_mbps, applied_limit_mbps, duration_seconds,
		action, detail, triggered_at, expires_at
		FROM speed_limit_audits` + where + ` ORDER BY id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]Audit, 0)
	for rows.Next() {
		var (
			a             Audit
			srvID         sql.NullInt64
			upID          sql.NullInt64
			ruleID        sql.NullInt64
			triggeredRaw  string
			expiresNS     sql.NullString
		)
		if err := rows.Scan(
			&a.ID, &srvID, &upID, &a.Username, &a.CredentialEmail, &ruleID,
			&a.TriggerMode, &a.ObservedMbps, &a.AppliedLimitMbps, &a.DurationSeconds,
			&a.Action, &a.Detail, &triggeredRaw, &expiresNS,
		); err != nil {
			return nil, 0, err
		}
		if srvID.Valid && srvID.Int64 > 0 {
			v := srvID.Int64
			a.ServerID = &v
		}
		if upID.Valid && upID.Int64 > 0 {
			v := upID.Int64
			a.UserPackageID = &v
		}
		if ruleID.Valid && ruleID.Int64 > 0 {
			v := ruleID.Int64
			a.RuleID = &v
		}
		a.TriggeredAt = parseSQLiteTime(triggeredRaw)
		a.ExpiresAt = parseNullTime(expiresNS)
		out = append(out, a)
	}
	return out, total, rows.Err()
}

func (s *SQLStore) queryServerNodeLimits(ctx context.Context, packageID int64) ([]ServerNodeLimit, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT xi.server_id, pns.speed_override_mbps
		FROM package_node_settings pns
		JOIN xray_inbounds xi ON xi.id = pns.inbound_id
		WHERE pns.package_id = ? AND pns.enabled = 1 AND xi.enabled = 1
		ORDER BY xi.server_id ASC, xi.id ASC`, packageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ServerNodeLimit, 0)
	for rows.Next() {
		var l ServerNodeLimit
		if err := rows.Scan(&l.ServerID, &l.SpeedOverrideMbps); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *SQLStore) scanUserLimitContext(ctx context.Context, where string, arg any) (UserLimitOverride, PackageLimitDefaults, []ServerNodeLimit, error) {
	var (
		u UserLimitOverride
		p PackageLimitDefaults
	)
	err := s.db.QueryRowContext(ctx, fmt.Sprintf(`
		SELECT
			up.id, up.package_id, up.username, up.credential_email, up.status,
			up.speed_override_mbps, up.device_override, up.online_ip_override,
			p.id, p.speed_limit_mbps, p.device_limit, p.online_ip_limit, p.ip_exceed_action
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE %s`, where), arg).Scan(
		&u.UserPackageID, &u.PackageID, &u.Username, &u.CredentialEmail, &u.Status,
		&u.SpeedOverrideMbps, &u.DeviceOverride, &u.OnlineIPOverride,
		&p.PackageID, &p.SpeedLimitMbps, &p.DeviceLimit, &p.OnlineIPLimit, &p.IPExceedAction,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return UserLimitOverride{}, PackageLimitDefaults{}, nil, ErrNotFound
		}
		return UserLimitOverride{}, PackageLimitDefaults{}, nil, err
	}
	nodes, err := s.queryServerNodeLimits(ctx, p.PackageID)
	if err != nil {
		return UserLimitOverride{}, PackageLimitDefaults{}, nil, err
	}
	return u, p, nodes, nil
}

func (s *SQLStore) GetUserLimitContext(ctx context.Context, userPackageID int64) (UserLimitOverride, PackageLimitDefaults, []ServerNodeLimit, error) {
	return s.scanUserLimitContext(ctx, "up.id = ?", userPackageID)
}

func (s *SQLStore) GetUserLimitContextByEmail(ctx context.Context, email string) (UserLimitOverride, PackageLimitDefaults, []ServerNodeLimit, error) {
	return s.scanUserLimitContext(ctx, "up.credential_email = ?", strings.TrimSpace(email))
}

func (s *SQLStore) ListActiveUserPackagesByPackage(ctx context.Context, packageID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM user_packages
		WHERE package_id = ? AND status IN ('active', 'degraded')
		ORDER BY id ASC`, packageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
