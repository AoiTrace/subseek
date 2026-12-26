package ratelimit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

const sqliteTimeLayout = "2006-01-02 15:04:05"

// SQLStore is a 100% parameterized *sql.DB adapter implementing RateLimitStore.
type SQLStore struct {
	db       *sql.DB
	schemaMu sync.Mutex
	writeMu  sync.Mutex
	schemaOK bool
}

// NewSQLStore wraps an existing SQLite *sql.DB connection.
func NewSQLStore(db *sql.DB) *SQLStore {
	return &SQLStore{db: db}
}

func isSQLiteBusyErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}

func execWithBusyRetry(ctx context.Context, fn func() error) error {
	delay := 5 * time.Millisecond
	const maxDelay = 50 * time.Millisecond
	const maxAttempts = 20
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := fn()
		if !isSQLiteBusyErr(err) {
			return err
		}
		lastErr = err
		if attempt == maxAttempts-1 {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		delay *= 2
		if delay > maxDelay {
			delay = maxDelay
		}
	}
	return lastErr
}

// execWrite serializes non-transactional writes in Go before touching SQLite and applies
// bounded exponential backoff on transient SQLITE_BUSY contention across pools/connections.
func (s *SQLStore) execWrite(ctx context.Context, fn func(q storage.DBTX) error) error {
	if storage.TxFromContext(ctx) != nil {
		return fn(storage.DBTXFromContext(ctx, s.db))
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return execWithBusyRetry(ctx, func() error {
		return fn(s.db)
	})
}

func (s *SQLStore) ensureVersionSchema(ctx context.Context) error {
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaOK {
		return nil
	}
	inTx := storage.TxFromContext(ctx) != nil
	if err := s.execWrite(ctx, func(q storage.DBTX) error {
		_, err := q.ExecContext(ctx, `
			CREATE TABLE IF NOT EXISTS ratelimit_version_seq (
				server_id INTEGER PRIMARY KEY,
				version   INTEGER NOT NULL DEFAULT 0
			)`)
		return err
	}); err != nil {
		return fmt.Errorf("ratelimit: ensure ratelimit_version_seq: %w", err)
	}
	if !inTx {
		s.schemaOK = true
	}
	return nil
}

// NextVersion atomically allocates a strictly monotonically increasing rate limit version
// persisted in SQLite for serverID (or 0 for global scope) in a single UPSERT ... RETURNING statement.
func (s *SQLStore) NextVersion(ctx context.Context, serverID int64) (int64, error) {
	if err := s.ensureVersionSchema(ctx); err != nil {
		return 0, err
	}
	var ver int64
	if err := s.execWrite(ctx, func(q storage.DBTX) error {
		return q.QueryRowContext(ctx, `
			INSERT INTO ratelimit_version_seq (server_id, version)
			VALUES (?, 1)
			ON CONFLICT(server_id) DO UPDATE SET version = ratelimit_version_seq.version + 1
			RETURNING version`, serverID).Scan(&ver)
	}); err != nil {
		return 0, err
	}
	return ver, nil
}

// CurrentVersion returns the persisted rate limit version for serverID without incrementing
// an existing row, lazily initializing unseen servers to version 1.
func (s *SQLStore) CurrentVersion(ctx context.Context, serverID int64) (int64, error) {
	if err := s.ensureVersionSchema(ctx); err != nil {
		return 0, err
	}
	var ver int64
	if err := s.execWrite(ctx, func(q storage.DBTX) error {
		if _, err := q.ExecContext(ctx, `
			INSERT INTO ratelimit_version_seq (server_id, version)
			VALUES (?, 1)
			ON CONFLICT(server_id) DO NOTHING`, serverID); err != nil {
			return err
		}
		return q.QueryRowContext(ctx, `SELECT version FROM ratelimit_version_seq WHERE server_id = ?`, serverID).Scan(&ver)
	}); err != nil {
		return 0, err
	}
	return ver, nil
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
	var id int64
	if err := s.execWrite(ctx, func(q storage.DBTX) error {
		res, err := q.ExecContext(ctx, `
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
			return err
		}
		id, err = res.LastInsertId()
		return err
	}); err != nil {
		return Rule{}, err
	}
	return s.GetRule(ctx, id)
}

func (s *SQLStore) UpdateRule(ctx context.Context, r Rule) (Rule, error) {
	now := formatTime(time.Now().UTC())
	if err := s.execWrite(ctx, func(q storage.DBTX) error {
		res, err := q.ExecContext(ctx, `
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
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		return nil
	}); err != nil {
		return Rule{}, err
	}
	return s.GetRule(ctx, r.ID)
}

func (s *SQLStore) DeleteRule(ctx context.Context, id int64) error {
	return s.execWrite(ctx, func(q storage.DBTX) error {
		res, err := q.ExecContext(ctx, `DELETE FROM ratelimit_rules WHERE id = ?`, id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *SQLStore) GetRule(ctx context.Context, id int64) (Rule, error) {
	return scanRule(storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, `SELECT `+ruleColumns+` FROM ratelimit_rules WHERE id = ?`, id))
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
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, query, args...)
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
	var id int64
	if err := s.execWrite(ctx, func(q storage.DBTX) error {
		res, err := q.ExecContext(ctx, `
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
			return err
		}
		id, err = res.LastInsertId()
		return err
	}); err != nil {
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
	q := storage.DBTXFromContext(ctx, s.db)
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM speed_limit_audits`+where, args...).Scan(&total); err != nil {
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
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, query, args...)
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

func (s *SQLStore) tableColumns(ctx context.Context, table string) map[string]bool {
	cols := make(map[string]bool)
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return cols
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name, typ  string
			notNull    int
			dfltValue  sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dfltValue, &primaryKey); err != nil {
			break
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return cols
}

func (s *SQLStore) queryServerNodeLimits(ctx context.Context, packageID int64) ([]ServerNodeLimit, error) {
	pkgCols := s.tableColumns(ctx, "packages")
	q := storage.DBTXFromContext(ctx, s.db)
	var (
		rows *sql.Rows
		err  error
	)
	if pkgCols["bind_all_nodes"] && pkgCols["enabled"] {
		rows, err = q.QueryContext(ctx, `
			SELECT xi.server_id, COALESCE(pns.speed_override_mbps, -1)
			FROM packages p
			JOIN xray_inbounds xi ON xi.enabled = 1
			LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = xi.id
			WHERE p.id = ? AND p.enabled = 1
			  AND (p.bind_all_nodes = 1 OR pns.id IS NOT NULL)
			  AND (pns.id IS NULL OR pns.enabled = 1)
			ORDER BY xi.server_id ASC, xi.id ASC`, packageID)
	} else if pkgCols["bind_all_nodes"] {
		rows, err = q.QueryContext(ctx, `
			SELECT xi.server_id, COALESCE(pns.speed_override_mbps, -1)
			FROM packages p
			JOIN xray_inbounds xi ON xi.enabled = 1
			LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = xi.id
			WHERE p.id = ?
			  AND (p.bind_all_nodes = 1 OR pns.id IS NOT NULL)
			  AND (pns.id IS NULL OR pns.enabled = 1)
			ORDER BY xi.server_id ASC, xi.id ASC`, packageID)
	} else {
		rows, err = q.QueryContext(ctx, `
			SELECT xi.server_id, pns.speed_override_mbps
			FROM package_node_settings pns
			JOIN xray_inbounds xi ON xi.id = pns.inbound_id
			WHERE pns.package_id = ? AND pns.enabled = 1 AND xi.enabled = 1
			ORDER BY xi.server_id ASC, xi.id ASC`, packageID)
	}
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

// ListServerUserLimitContexts returns all active/degraded (and non-expired) user package limit contexts
// bound to serverID, including all inbound speed overrides on serverID so Pull snapshots match Push.
func (s *SQLStore) ListServerUserLimitContexts(ctx context.Context, serverID int64, now time.Time) ([]ServerUserLimitContext, error) {
	pkgCols := s.tableColumns(ctx, "packages")
	upCols := s.tableColumns(ctx, "user_packages")

	args := []any{serverID}
	wherePkgEnabled := ""
	if pkgCols["enabled"] {
		wherePkgEnabled = " AND p.enabled = 1"
	}
	whereBind := " AND pns.id IS NOT NULL"
	if pkgCols["bind_all_nodes"] {
		whereBind = " AND (p.bind_all_nodes = 1 OR pns.id IS NOT NULL)"
	}
	whereExp := ""
	if upCols["expires_at"] {
		whereExp = " AND (up.expires_at IS NULL OR up.expires_at = '' OR up.expires_at > ?)"
		args = append(args, formatTime(now))
	}

	query := fmt.Sprintf(`
		SELECT
			up.id, up.package_id, up.username, up.credential_email, up.status,
			up.speed_override_mbps, up.device_override, up.online_ip_override,
			p.id, p.speed_limit_mbps, p.device_limit, p.online_ip_limit, p.ip_exceed_action,
			xi.server_id, COALESCE(pns.speed_override_mbps, -1)
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		JOIN xray_inbounds xi ON xi.server_id = ? AND xi.enabled = 1
		LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = xi.id
		WHERE up.status IN ('active', 'degraded')%s%s
		  AND (pns.id IS NULL OR pns.enabled = 1)%s
		ORDER BY up.id ASC, xi.id ASC`, wherePkgEnabled, whereBind, whereExp)

	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	order := make([]int64, 0)
	byID := make(map[int64]*ServerUserLimitContext)
	for rows.Next() {
		var (
			u UserLimitOverride
			p PackageLimitDefaults
			n ServerNodeLimit
		)
		if err := rows.Scan(
			&u.UserPackageID, &u.PackageID, &u.Username, &u.CredentialEmail, &u.Status,
			&u.SpeedOverrideMbps, &u.DeviceOverride, &u.OnlineIPOverride,
			&p.PackageID, &p.SpeedLimitMbps, &p.DeviceLimit, &p.OnlineIPLimit, &p.IPExceedAction,
			&n.ServerID, &n.SpeedOverrideMbps,
		); err != nil {
			return nil, err
		}
		entry, ok := byID[u.UserPackageID]
		if !ok {
			entry = &ServerUserLimitContext{User: u, Pkg: p}
			byID[u.UserPackageID] = entry
			order = append(order, u.UserPackageID)
		}
		entry.Nodes = append(entry.Nodes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]ServerUserLimitContext, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out, nil
}

func (s *SQLStore) scanUserLimitContext(ctx context.Context, where string, arg any) (UserLimitOverride, PackageLimitDefaults, []ServerNodeLimit, error) {
	var (
		u UserLimitOverride
		p PackageLimitDefaults
	)
	err := storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, fmt.Sprintf(`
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

func (s *SQLStore) queryServerNodeLimitsBatch(ctx context.Context, packageIDs []int64) (map[int64][]ServerNodeLimit, error) {
	out := make(map[int64][]ServerNodeLimit, len(packageIDs))
	if len(packageIDs) == 0 {
		return out, nil
	}
	ph := make([]string, len(packageIDs))
	args := make([]any, len(packageIDs))
	for i, pid := range packageIDs {
		ph[i] = "?"
		args[i] = pid
	}
	inClause := strings.Join(ph, ",")
	pkgCols := s.tableColumns(ctx, "packages")
	q := storage.DBTXFromContext(ctx, s.db)
	var (
		rows *sql.Rows
		err  error
	)
	if pkgCols["bind_all_nodes"] && pkgCols["enabled"] {
		rows, err = q.QueryContext(ctx, `
			SELECT p.id, xi.server_id, COALESCE(pns.speed_override_mbps, -1)
			FROM packages p
			JOIN xray_inbounds xi ON xi.enabled = 1
			LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = xi.id
			WHERE p.id IN (`+inClause+`) AND p.enabled = 1
			  AND (p.bind_all_nodes = 1 OR pns.id IS NOT NULL)
			  AND (pns.id IS NULL OR pns.enabled = 1)
			ORDER BY p.id ASC, xi.server_id ASC, xi.id ASC`, args...)
	} else if pkgCols["bind_all_nodes"] {
		rows, err = q.QueryContext(ctx, `
			SELECT p.id, xi.server_id, COALESCE(pns.speed_override_mbps, -1)
			FROM packages p
			JOIN xray_inbounds xi ON xi.enabled = 1
			LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = xi.id
			WHERE p.id IN (`+inClause+`)
			  AND (p.bind_all_nodes = 1 OR pns.id IS NOT NULL)
			  AND (pns.id IS NULL OR pns.enabled = 1)
			ORDER BY p.id ASC, xi.server_id ASC, xi.id ASC`, args...)
	} else {
		rows, err = q.QueryContext(ctx, `
			SELECT pns.package_id, xi.server_id, pns.speed_override_mbps
			FROM package_node_settings pns
			JOIN xray_inbounds xi ON xi.id = pns.inbound_id
			WHERE pns.package_id IN (`+inClause+`) AND pns.enabled = 1 AND xi.enabled = 1
			ORDER BY pns.package_id ASC, xi.server_id ASC, xi.id ASC`, args...)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			pkgID int64
			l     ServerNodeLimit
		)
		if err := rows.Scan(&pkgID, &l.ServerID, &l.SpeedOverrideMbps); err != nil {
			return nil, err
		}
		out[pkgID] = append(out[pkgID], l)
	}
	return out, rows.Err()
}

// GetUserLimitContextsByEmails batch-loads user package limit contexts and bound server node limits
// for all requested credential emails in 2 queries to eliminate N+1 reads in EvaluateSpeedReport (O3-01).
func (s *SQLStore) GetUserLimitContextsByEmails(ctx context.Context, emails []string) (map[string]ServerUserLimitContext, error) {
	out := make(map[string]ServerUserLimitContext, len(emails))
	seen := make(map[string]struct{}, len(emails))
	clean := make([]string, 0, len(emails))
	for _, e := range emails {
		trimmed := strings.TrimSpace(e)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; !dup {
			seen[trimmed] = struct{}{}
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return out, nil
	}
	ph := make([]string, len(clean))
	args := make([]any, len(clean))
	for i, e := range clean {
		ph[i] = "?"
		args[i] = e
	}
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `
		SELECT
			up.id, up.package_id, up.username, up.credential_email, up.status,
			up.speed_override_mbps, up.device_override, up.online_ip_override,
			p.id, p.speed_limit_mbps, p.device_limit, p.online_ip_limit, p.ip_exceed_action
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.credential_email IN (`+strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	pkgSeen := make(map[int64]struct{})
	pkgIDs := make([]int64, 0)
	type entry struct {
		u UserLimitOverride
		p PackageLimitDefaults
	}
	entries := make([]entry, 0, len(clean))
	for rows.Next() {
		var e entry
		if err := rows.Scan(
			&e.u.UserPackageID, &e.u.PackageID, &e.u.Username, &e.u.CredentialEmail, &e.u.Status,
			&e.u.SpeedOverrideMbps, &e.u.DeviceOverride, &e.u.OnlineIPOverride,
			&e.p.PackageID, &e.p.SpeedLimitMbps, &e.p.DeviceLimit, &e.p.OnlineIPLimit, &e.p.IPExceedAction,
		); err != nil {
			_ = rows.Close()
			return nil, err
		}
		entries = append(entries, e)
		if _, ok := pkgSeen[e.p.PackageID]; !ok {
			pkgSeen[e.p.PackageID] = struct{}{}
			pkgIDs = append(pkgIDs, e.p.PackageID)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	nodesByPkg, err := s.queryServerNodeLimitsBatch(ctx, pkgIDs)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		nodes := append([]ServerNodeLimit(nil), nodesByPkg[e.p.PackageID]...)
		out[e.u.CredentialEmail] = ServerUserLimitContext{
			User:  e.u,
			Pkg:   e.p,
			Nodes: nodes,
		}
	}
	return out, nil
}

func (s *SQLStore) ListActiveUserPackagesByPackage(ctx context.Context, packageID int64) ([]int64, error) {
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `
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
