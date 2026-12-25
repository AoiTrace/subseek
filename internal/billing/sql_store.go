package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/google/uuid"
)

const sqliteTimeLayout = "2006-01-02 15:04:05"

// EnsureSchema idempotently adds Phase 3 extension columns to the packages table
// and creates the user_package_server_syncs & credential_revocation_tasks convergence tables.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("%w: db is nil", ErrInvalidInput)
	}
	return ensureSchemaDBTX(ctx, db)
}

func ensureSchemaDBTX(ctx context.Context, q storage.DBTX) error {
	if _, err := q.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS user_package_server_syncs (
			user_package_id  INTEGER NOT NULL,
			server_id        INTEGER NOT NULL,
			action           TEXT NOT NULL,
			required_version INTEGER NOT NULL DEFAULT 0,
			state            TEXT NOT NULL DEFAULT 'pending',
			last_error       TEXT NOT NULL DEFAULT '',
			updated_at       TEXT NOT NULL,
			PRIMARY KEY (user_package_id, server_id)
		);
		CREATE INDEX IF NOT EXISTS idx_up_srv_syncs_srv ON user_package_server_syncs(server_id, state);
		CREATE TABLE IF NOT EXISTS credential_revocation_tasks (
			id               INTEGER PRIMARY KEY AUTOINCREMENT,
			user_package_id  INTEGER NOT NULL DEFAULT 0,
			username         TEXT NOT NULL DEFAULT '',
			server_id        INTEGER NOT NULL,
			inbound_id       INTEGER NOT NULL DEFAULT 0,
			inbound_tag      TEXT NOT NULL DEFAULT '',
			protocol         TEXT NOT NULL DEFAULT '',
			credential_email TEXT NOT NULL,
			required_version INTEGER NOT NULL DEFAULT 0,
			status           TEXT NOT NULL DEFAULT 'pending',
			retry_count      INTEGER NOT NULL DEFAULT 0,
			last_error       TEXT NOT NULL DEFAULT '',
			created_at       TEXT NOT NULL,
			updated_at       TEXT NOT NULL,
			acked_at         TEXT
		);
		CREATE INDEX IF NOT EXISTS idx_cred_rev_srv_status ON credential_revocation_tasks(server_id, status);
		CREATE INDEX IF NOT EXISTS idx_cred_rev_up ON credential_revocation_tasks(user_package_id, status);
		CREATE INDEX IF NOT EXISTS idx_cred_rev_email ON credential_revocation_tasks(credential_email, server_id, status);
	`); err != nil {
		return fmt.Errorf("billing: ensure sync/revocation tables: %w", err)
	}
	rows, err := q.QueryContext(ctx, `PRAGMA table_info(packages)`)
	if err != nil {
		return err
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var (
			cid        int
			name, typ  string
			notNull    int
			dfltValue  sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dfltValue, &primaryKey); err != nil {
			_ = rows.Close()
			return err
		}
		existing[strings.ToLower(strings.TrimSpace(name))] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if len(existing) == 0 {
		return nil
	}

	migrations := []struct {
		col string
		ddl string
	}{
		{"client_templates_json", `ALTER TABLE packages ADD COLUMN client_templates_json TEXT NOT NULL DEFAULT '{}'`},
		{"bind_all_nodes", `ALTER TABLE packages ADD COLUMN bind_all_nodes INTEGER NOT NULL DEFAULT 0`},
		{"bill_landing_nodes", `ALTER TABLE packages ADD COLUMN bill_landing_nodes INTEGER NOT NULL DEFAULT 0`},
		{"natural_day_renew", `ALTER TABLE packages ADD COLUMN natural_day_renew INTEGER NOT NULL DEFAULT 0`},
		{"allowed_forward_chains_json", `ALTER TABLE packages ADD COLUMN allowed_forward_chains_json TEXT NOT NULL DEFAULT '[]'`},
	}
	for _, m := range migrations {
		if existing[m.col] {
			continue
		}
		if _, err := q.ExecContext(ctx, m.ddl); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				continue
			}
			return fmt.Errorf("billing: migrate packages.%s: %w", m.col, err)
		}
	}
	return nil
}

// SQLStore is a 100% parameterized *sql.DB adapter implementing PackageStore
// against the schema defined in docs/ARCHITECTURE.md section 2.2.
type SQLStore struct {
	db       *sql.DB
	schemaMu sync.Mutex
	schemaOK bool
}

// NewSQLStore wraps an existing SQLite *sql.DB connection.
func NewSQLStore(db *sql.DB) *SQLStore {
	return &SQLStore{db: db}
}

func (s *SQLStore) ensureSchema(ctx context.Context) error {
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaOK {
		return nil
	}
	if err := ensureSchemaDBTX(ctx, storage.DBTXFromContext(ctx, s.db)); err != nil {
		return err
	}
	s.schemaOK = true
	return nil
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

func parseSQLiteTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	layouts := []string{
		sqliteTimeLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("billing: unparseable timestamp %q", raw)
}

func parseNullTime(ns sql.NullString) *time.Time {
	if !ns.Valid || strings.TrimSpace(ns.String) == "" {
		return nil
	}
	t, err := parseSQLiteTime(ns.String)
	if err != nil || t.IsZero() {
		return nil
	}
	return &t
}

func isSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "database is locked") || strings.Contains(msg, "database table is locked")
}

func (s *SQLStore) withTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if ambient := storage.TxFromContext(ctx); ambient != nil {
		return fn(ambient)
	}
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			if isSQLiteBusy(err) {
				lastErr = err
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
					continue
				}
			}
			return err
		}
		err = fn(tx)
		if err != nil {
			_ = tx.Rollback()
			if isSQLiteBusy(err) {
				lastErr = err
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
					continue
				}
			}
			return err
		}
		if err := tx.Commit(); err != nil {
			if isSQLiteBusy(err) {
				lastErr = err
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
					continue
				}
			}
			return err
		}
		return nil
	}
	return lastErr
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func scanPackage(row interface{ Scan(dest ...any) error }) (Package, error) {
	var (
		p                  Package
		fbID               sql.NullInt64
		allowRouted        int
		allowForward       int
		clientTplJSON      string
		bindAll            int
		billLanding        int
		naturalDay         int
		allowedChainsJSON  string
		enabled            int
		createdRaw, updRaw string
	)
	err := row.Scan(
		&p.ID, &p.Name, &p.Description, &p.TrafficLimitBytes, &p.BillingDirection,
		&p.DurationDays, &p.ResetMode, &p.ResetDay, &p.SpeedLimitMbps, &p.DeviceLimit,
		&p.OnlineIPLimit, &p.IPExceedAction, &fbID, &allowRouted, &p.MaxRoutedExits,
		&allowForward, &p.MaxForwardRules, &p.ForwardMultiplier,
		&clientTplJSON, &bindAll, &billLanding, &naturalDay, &allowedChainsJSON,
		&enabled, &p.SortOrder,
		&createdRaw, &updRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Package{}, ErrNotFound
		}
		return Package{}, err
	}
	if fbID.Valid && fbID.Int64 > 0 {
		v := fbID.Int64
		p.FallbackPackageID = &v
	}
	p.AllowRoutedExit = allowRouted != 0
	p.AllowSelfForward = allowForward != 0
	p.BindAllNodes = bindAll != 0
	p.BillLandingNodes = billLanding != 0
	p.NaturalDayRenew = naturalDay != 0
	p.ClientTemplates = make(map[string]string)
	if strings.TrimSpace(clientTplJSON) != "" {
		_ = json.Unmarshal([]byte(clientTplJSON), &p.ClientTemplates)
		if p.ClientTemplates == nil {
			p.ClientTemplates = make(map[string]string)
		}
	}
	p.AllowedForwardChains = []string{}
	if strings.TrimSpace(allowedChainsJSON) != "" {
		_ = json.Unmarshal([]byte(allowedChainsJSON), &p.AllowedForwardChains)
		if p.AllowedForwardChains == nil {
			p.AllowedForwardChains = []string{}
		}
	}
	p.Enabled = enabled != 0
	p.CreatedAt, _ = parseSQLiteTime(createdRaw)
	p.UpdatedAt, _ = parseSQLiteTime(updRaw)
	return p, nil
}

const packageColumns = `id, name, description, traffic_limit_bytes, billing_direction,
	duration_days, reset_mode, reset_day, speed_limit_mbps, device_limit,
	online_ip_limit, ip_exceed_action, fallback_package_id, allow_routed_exit, max_routed_exits,
	allow_self_forward, max_forward_rules, forward_multiplier,
	client_templates_json, bind_all_nodes, bill_landing_nodes, natural_day_renew, allowed_forward_chains_json,
	enabled, sort_order,
	created_at, updated_at`

func marshalClientTemplates(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func marshalStringSlice(list []string) string {
	if len(list) == 0 {
		return "[]"
	}
	b, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func getPackageQ(ctx context.Context, q queryRower, id int64) (Package, error) {
	return scanPackage(q.QueryRowContext(ctx, `SELECT `+packageColumns+` FROM packages WHERE id = ?`, id))
}

func (s *SQLStore) CreatePackage(ctx context.Context, p Package) (Package, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return Package{}, err
	}
	now := formatTime(time.Now().UTC())
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO packages (
			name, description, traffic_limit_bytes, billing_direction,
			duration_days, reset_mode, reset_day, speed_limit_mbps, device_limit,
			online_ip_limit, ip_exceed_action, fallback_package_id, allow_routed_exit, max_routed_exits,
			allow_self_forward, max_forward_rules, forward_multiplier,
			client_templates_json, bind_all_nodes, bill_landing_nodes, natural_day_renew, allowed_forward_chains_json,
			enabled, sort_order,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.Name, p.Description, p.TrafficLimitBytes, p.BillingDirection,
		p.DurationDays, p.ResetMode, p.ResetDay, p.SpeedLimitMbps, p.DeviceLimit,
		p.OnlineIPLimit, p.IPExceedAction, formatNullInt64(p.FallbackPackageID),
		boolToInt(p.AllowRoutedExit), p.MaxRoutedExits,
		boolToInt(p.AllowSelfForward), p.MaxForwardRules, p.ForwardMultiplier,
		marshalClientTemplates(p.ClientTemplates), boolToInt(p.BindAllNodes), boolToInt(p.BillLandingNodes),
		boolToInt(p.NaturalDayRenew), marshalStringSlice(p.AllowedForwardChains),
		boolToInt(p.Enabled), p.SortOrder, now, now,
	)
	if err != nil {
		return Package{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Package{}, err
	}
	return s.GetPackage(ctx, id)
}

func (s *SQLStore) UpdatePackage(ctx context.Context, p Package) (Package, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return Package{}, err
	}
	now := formatTime(time.Now().UTC())
	res, err := s.db.ExecContext(ctx, `
		UPDATE packages SET
			name = ?, description = ?, traffic_limit_bytes = ?, billing_direction = ?,
			duration_days = ?, reset_mode = ?, reset_day = ?, speed_limit_mbps = ?, device_limit = ?,
			online_ip_limit = ?, ip_exceed_action = ?, fallback_package_id = ?, allow_routed_exit = ?, max_routed_exits = ?,
			allow_self_forward = ?, max_forward_rules = ?, forward_multiplier = ?,
			client_templates_json = ?, bind_all_nodes = ?, bill_landing_nodes = ?, natural_day_renew = ?, allowed_forward_chains_json = ?,
			enabled = ?, sort_order = ?,
			updated_at = ?
		WHERE id = ?`,
		p.Name, p.Description, p.TrafficLimitBytes, p.BillingDirection,
		p.DurationDays, p.ResetMode, p.ResetDay, p.SpeedLimitMbps, p.DeviceLimit,
		p.OnlineIPLimit, p.IPExceedAction, formatNullInt64(p.FallbackPackageID),
		boolToInt(p.AllowRoutedExit), p.MaxRoutedExits,
		boolToInt(p.AllowSelfForward), p.MaxForwardRules, p.ForwardMultiplier,
		marshalClientTemplates(p.ClientTemplates), boolToInt(p.BindAllNodes), boolToInt(p.BillLandingNodes),
		boolToInt(p.NaturalDayRenew), marshalStringSlice(p.AllowedForwardChains),
		boolToInt(p.Enabled), p.SortOrder, now, p.ID,
	)
	if err != nil {
		return Package{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return Package{}, ErrNotFound
	}
	return s.GetPackage(ctx, p.ID)
}

func (s *SQLStore) DeletePackage(ctx context.Context, id int64) error {
	if err := s.ensureSchema(ctx); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM packages WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLStore) GetPackage(ctx context.Context, id int64) (Package, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return Package{}, err
	}
	return getPackageQ(ctx, storage.DBTXFromContext(ctx, s.db), id)
}

func (s *SQLStore) ListPackages(ctx context.Context, includeDisabled bool) ([]Package, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	query := `SELECT ` + packageColumns + ` FROM packages`
	if !includeDisabled {
		query += ` WHERE enabled = 1`
	}
	query += ` ORDER BY sort_order ASC, id ASC`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Package, 0)
	for rows.Next() {
		p, err := scanPackage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *SQLStore) ReplacePackageNodes(ctx context.Context, packageID int64, nodes []PackageNodeSetting) error {
	if err := s.ensureSchema(ctx); err != nil {
		return err
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := getPackageQ(ctx, tx, packageID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM package_node_settings WHERE package_id = ?`, packageID); err != nil {
			return err
		}
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO package_node_settings (
				package_id, inbound_id, custom_name, sort_order,
				multiplier_override, speed_override_mbps, enabled
			) VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, n := range nodes {
			if _, err := stmt.ExecContext(ctx,
				packageID, n.InboundID, strings.TrimSpace(n.CustomName), n.SortOrder,
				n.MultiplierOverride, n.SpeedOverrideMbps, boolToInt(n.Enabled),
			); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *SQLStore) listPackageNodesQuery(ctx context.Context, packageID int64, includeDisabledOverrides bool) ([]InboundNodeInfo, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	q := storage.DBTXFromContext(ctx, s.db)
	var bindAll int
	if err := q.QueryRowContext(ctx, `SELECT bind_all_nodes FROM packages WHERE id = ?`, packageID).Scan(&bindAll); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return []InboundNodeInfo{}, nil
		}
		return nil, err
	}
	var (
		rows *sql.Rows
		err  error
	)
	if bindAll != 0 {
		whereClause := `WHERE xi.enabled = 1 AND (pns.id IS NULL OR pns.enabled = 1)`
		if includeDisabledOverrides {
			whereClause = ``
		}
		rows, err = q.QueryContext(ctx, `
			SELECT
				COALESCE(pns.id, 0), ?, xi.id,
				xi.server_id, COALESCE(srv.name, ''), COALESCE(srv.host, ''),
				xi.tag, xi.remark, xi.protocol, xi.transport, xi.security,
				xi.listen, xi.port, xi.port_range, xi.settings_json, xi.stream_json,
				xi.traffic_multiplier, xi.enabled,
				COALESCE(pns.custom_name, ''), COALESCE(pns.sort_order, 0),
				COALESCE(pns.multiplier_override, -1), COALESCE(pns.speed_override_mbps, -1),
				COALESCE(pns.enabled, 1)
			FROM xray_inbounds xi
			LEFT JOIN servers srv ON srv.id = xi.server_id
			LEFT JOIN package_node_settings pns ON pns.inbound_id = xi.id AND pns.package_id = ?
			`+whereClause+`
			ORDER BY CASE WHEN pns.id IS NULL THEN 1 ELSE 0 END ASC, COALESCE(pns.sort_order, 0) ASC, xi.id ASC`, packageID, packageID)
	} else {
		rows, err = q.QueryContext(ctx, `
			SELECT
				pns.id, pns.package_id, pns.inbound_id,
				xi.server_id, COALESCE(srv.name, ''), COALESCE(srv.host, ''),
				xi.tag, xi.remark, xi.protocol, xi.transport, xi.security,
				xi.listen, xi.port, xi.port_range, xi.settings_json, xi.stream_json,
				xi.traffic_multiplier, xi.enabled,
				pns.custom_name, pns.sort_order, pns.multiplier_override, pns.speed_override_mbps, pns.enabled
			FROM package_node_settings pns
			JOIN xray_inbounds xi ON xi.id = pns.inbound_id
			LEFT JOIN servers srv ON srv.id = xi.server_id
			WHERE pns.package_id = ?
			ORDER BY pns.sort_order ASC, pns.inbound_id ASC`, packageID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]InboundNodeInfo, 0)
	for rows.Next() {
		var (
			info          InboundNodeInfo
			inEnabled     int
			settingEnable int
		)
		if err := rows.Scan(
			&info.SettingID, &info.PackageID, &info.InboundID,
			&info.ServerID, &info.ServerName, &info.ServerHost,
			&info.InboundTag, &info.InboundRemark, &info.Protocol, &info.Transport, &info.Security,
			&info.Listen, &info.Port, &info.PortRange, &info.SettingsJSON, &info.StreamJSON,
			&info.TrafficMultiplier, &inEnabled,
			&info.CustomName, &info.SortOrder, &info.MultiplierOverride, &info.SpeedOverrideMbps, &settingEnable,
		); err != nil {
			return nil, err
		}
		info.InboundEnabled = inEnabled != 0
		info.SettingEnabled = settingEnable != 0
		out = append(out, info)
	}
	return out, rows.Err()
}

// ListPackageNodes returns the runtime effective package nodes (filtering out enabled=0 overrides on bind_all packages).
func (s *SQLStore) ListPackageNodes(ctx context.Context, packageID int64) ([]InboundNodeInfo, error) {
	return s.listPackageNodesQuery(ctx, packageID, false)
}

// ListPackageNodesAdmin returns all candidate/configured inbounds including explicit enabled=0 overrides
// on bind_all packages so the admin UI can inspect and preserve disabled node overrides.
func (s *SQLStore) ListPackageNodesAdmin(ctx context.Context, packageID int64) ([]InboundNodeInfo, error) {
	return s.listPackageNodesQuery(ctx, packageID, true)
}

func getInboundTargetsQ(ctx context.Context, q storage.DBTX, packageID int64) ([]InboundTarget, error) {
	var bindAll int
	if err := q.QueryRowContext(ctx, `SELECT bind_all_nodes FROM packages WHERE id = ?`, packageID).Scan(&bindAll); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return []InboundTarget{}, nil
		}
		return nil, err
	}
	var (
		rows *sql.Rows
		err  error
	)
	if bindAll != 0 {
		rows, err = q.QueryContext(ctx, `
			SELECT xi.server_id, xi.id, xi.tag, xi.protocol
			FROM xray_inbounds xi
			LEFT JOIN package_node_settings pns ON pns.inbound_id = xi.id AND pns.package_id = ?
			WHERE xi.enabled = 1 AND (pns.id IS NULL OR pns.enabled = 1)
			ORDER BY xi.server_id ASC, xi.id ASC`, packageID)
	} else {
		rows, err = q.QueryContext(ctx, `
			SELECT xi.server_id, xi.id, xi.tag, xi.protocol
			FROM package_node_settings pns
			JOIN xray_inbounds xi ON xi.id = pns.inbound_id
			WHERE pns.package_id = ? AND pns.enabled = 1 AND xi.enabled = 1
			ORDER BY xi.server_id ASC, xi.id ASC`, packageID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]InboundTarget, 0)
	for rows.Next() {
		var t InboundTarget
		if err := rows.Scan(&t.ServerID, &t.InboundID, &t.InboundTag, &t.Protocol); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *SQLStore) GetInboundTargets(ctx context.Context, packageID int64) ([]InboundTarget, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	return getInboundTargetsQ(ctx, storage.DBTXFromContext(ctx, s.db), packageID)
}

func (s *SQLStore) LookupNodeMultiplier(ctx context.Context, packageID, serverID int64, inboundTag string) (float64, float64, bool, error) {
	var override, inboundDefault float64
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(pns.multiplier_override, -1), xi.traffic_multiplier
		FROM xray_inbounds xi
		LEFT JOIN package_node_settings pns ON pns.inbound_id = xi.id AND pns.package_id = ?
		WHERE xi.server_id = ? AND xi.tag = ?
		LIMIT 1`, packageID, serverID, inboundTag).Scan(&override, &inboundDefault)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return -1, 1.0, false, nil
		}
		return -1, 1.0, false, err
	}
	return override, inboundDefault, true, nil
}

const userPackageColumns = `up.id, up.username, up.package_id, COALESCE(p.name, ''), up.label,
	up.credential_email, up.credential_uuid, up.credential_secret, up.status,
	up.traffic_limit_bytes, COALESCE(p.traffic_limit_bytes, 0),
	up.traffic_used_up, up.traffic_used_down, up.traffic_billed,
	up.speed_override_mbps, up.device_override, up.online_ip_override, up.sub_short_code,
	up.started_at, up.expires_at, up.cycle_reset_at, up.degraded_to_id,
	up.credentials_synced, up.created_at, up.updated_at`

func scanUserPackage(row interface{ Scan(dest ...any) error }) (UserPackage, error) {
	var (
		up                        UserPackage
		pkgLimit                  int64
		startedRaw, updRaw, crRaw string
		expNS, resetNS            sql.NullString
		degradedID                sql.NullInt64
		synced                    int
	)
	err := row.Scan(
		&up.ID, &up.Username, &up.PackageID, &up.PackageName, &up.Label,
		&up.CredentialEmail, &up.CredentialUUID, &up.CredentialSecret, &up.Status,
		&up.TrafficLimitBytes, &pkgLimit,
		&up.TrafficUsedUp, &up.TrafficUsedDown, &up.TrafficBilled,
		&up.SpeedOverrideMbps, &up.DeviceOverride, &up.OnlineIPOverride, &up.SubShortCode,
		&startedRaw, &expNS, &resetNS, &degradedID,
		&synced, &crRaw, &updRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return UserPackage{}, ErrNotFound
		}
		return UserPackage{}, err
	}
	up.EffectiveLimit = EffectiveTrafficLimit(up.TrafficLimitBytes, pkgLimit)
	up.StartedAt, _ = parseSQLiteTime(startedRaw)
	up.ExpiresAt = parseNullTime(expNS)
	up.CycleResetAt = parseNullTime(resetNS)
	if degradedID.Valid && degradedID.Int64 > 0 {
		v := degradedID.Int64
		up.DegradedToID = &v
	}
	up.CredentialsSynced = synced != 0
	up.CreatedAt, _ = parseSQLiteTime(crRaw)
	up.UpdatedAt, _ = parseSQLiteTime(updRaw)
	return up, nil
}

func getUserPackageQ(ctx context.Context, q queryRower, id int64) (UserPackage, error) {
	return scanUserPackage(q.QueryRowContext(ctx,
		`SELECT `+userPackageColumns+` FROM user_packages up LEFT JOIN packages p ON p.id = up.package_id WHERE up.id = ?`, id))
}

func createUserPackageQ(ctx context.Context, q queryRower, up UserPackage) (UserPackage, error) {
	now := time.Now().UTC()
	started := up.StartedAt
	if started.IsZero() {
		started = now
	}
	tmpEmail := "pending-" + uuid.NewString()
	res, err := q.ExecContext(ctx, `
		INSERT INTO user_packages (
			username, package_id, label, credential_email, credential_uuid, credential_secret,
			status, traffic_limit_bytes, traffic_used_up, traffic_used_down, traffic_billed,
			speed_override_mbps, device_override, online_ip_override, sub_short_code,
			started_at, expires_at, cycle_reset_at, degraded_to_id, credentials_synced,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		up.Username, up.PackageID, up.Label, tmpEmail, up.CredentialUUID, up.CredentialSecret,
		up.Status, up.TrafficLimitBytes, up.TrafficUsedUp, up.TrafficUsedDown, up.TrafficBilled,
		up.SpeedOverrideMbps, up.DeviceOverride, up.OnlineIPOverride, up.SubShortCode,
		formatTime(started), formatNullTime(up.ExpiresAt), formatNullTime(up.CycleResetAt),
		formatNullInt64(up.DegradedToID), boolToInt(up.CredentialsSynced),
		formatTime(now), formatTime(now),
	)
	if err != nil {
		return UserPackage{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return UserPackage{}, err
	}
	email := fmt.Sprintf("p%d-%s", id, up.Username)
	if _, err := q.ExecContext(ctx, `UPDATE user_packages SET credential_email = ? WHERE id = ?`, email, id); err != nil {
		return UserPackage{}, err
	}
	return getUserPackageQ(ctx, q, id)
}

// DBStats exposes underlying *sql.DB connection pool wait telemetry.
func (s *SQLStore) DBStats() sql.DBStats {
	if s == nil || s.db == nil {
		return sql.DBStats{}
	}
	return s.db.Stats()
}

// ListActiveInboundCredentials is the single authoritative authorization query for enabled inbounds.
// It supports bind_all_nodes=1 packages, active & degraded user packages, and filters out
// disabled inbounds, disabled packages, explicit package_node_settings.enabled=0 exclusions, and expired instances.
func (s *SQLStore) ListActiveInboundCredentials(ctx context.Context, inboundID int64, now time.Time) ([]ActiveInboundCredential, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT up.id, up.package_id, up.username, up.credential_email, up.credential_uuid, up.credential_secret, up.status
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		JOIN xray_inbounds xi ON xi.id = ?
		LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = xi.id
		WHERE xi.enabled = 1
		  AND p.enabled = 1
		  AND up.status IN (?, ?)
		  AND (up.expires_at IS NULL OR up.expires_at = '' OR up.expires_at > ?)
		  AND (p.bind_all_nodes = 1 OR pns.id IS NOT NULL)
		  AND (pns.id IS NULL OR pns.enabled = 1)
		ORDER BY up.id ASC`,
		inboundID, StatusActive, StatusDegraded, formatTime(now.UTC()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ActiveInboundCredential, 0)
	for rows.Next() {
		var c ActiveInboundCredential
		if err := rows.Scan(&c.UserPackageID, &c.PackageID, &c.Username, &c.CredentialEmail, &c.CredentialUUID, &c.CredentialSecret, &c.Status); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *SQLStore) ListUserPackageServerSyncs(ctx context.Context, userPackageID int64) ([]UserPackageServerSync, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `
		SELECT user_package_id, server_id, action, required_version, state, last_error, updated_at
		FROM user_package_server_syncs
		WHERE user_package_id = ?
		ORDER BY server_id ASC`, userPackageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserPackageServerSync, 0)
	for rows.Next() {
		var (
			rec    UserPackageServerSync
			updRaw string
		)
		if err := rows.Scan(&rec.UserPackageID, &rec.ServerID, &rec.Action, &rec.RequiredVersion, &rec.State, &rec.LastError, &updRaw); err != nil {
			return nil, err
		}
		rec.UpdatedAt, _ = parseSQLiteTime(updRaw)
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *SQLStore) RecordUserPackageServerSyncs(ctx context.Context, userPackageID int64, validServerIDs []int64, updates []UserPackageServerSync) (bool, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return false, err
	}
	allApplied := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		nowStr := formatTime(time.Now().UTC())
		// Prune stale server rows that are no longer part of the package's target server set,
		// EXCEPT unapplied removal records so offline servers never lose pending revocations (P0-07).
		if len(validServerIDs) == 0 {
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM user_package_server_syncs WHERE user_package_id = ? AND NOT (action = 'remove' AND state != ?)`,
				userPackageID, SyncStateApplied); err != nil {
				return err
			}
		} else {
			ph := make([]string, len(validServerIDs))
			args := make([]any, 0, len(validServerIDs)+2)
			args = append(args, userPackageID)
			for i, sid := range validServerIDs {
				ph[i] = "?"
				args = append(args, sid)
			}
			args = append(args, SyncStateApplied)
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM user_package_server_syncs WHERE user_package_id = ? AND server_id NOT IN (`+strings.Join(ph, ",")+`) AND NOT (action = 'remove' AND state != ?)`,
				args...); err != nil {
				return err
			}
		}
		for _, rec := range updates {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO user_package_server_syncs (user_package_id, server_id, action, required_version, state, last_error, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(user_package_id, server_id) DO UPDATE SET
					action = excluded.action,
					required_version = excluded.required_version,
					state = excluded.state,
					last_error = excluded.last_error,
					updated_at = excluded.updated_at`,
				userPackageID, rec.ServerID, rec.Action, rec.RequiredVersion, rec.State, rec.LastError, nowStr); err != nil {
				return err
			}
		}
		var unapplied int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_package_server_syncs WHERE user_package_id = ? AND state != ?`, userPackageID, SyncStateApplied).Scan(&unapplied); err != nil {
			return err
		}
		allApplied = unapplied == 0
		return nil
	})
	return allApplied, err
}

func (s *SQLStore) AcknowledgeServerConfigVersion(ctx context.Context, serverID int64, appliedVersion int64, isFullSync bool, now time.Time) (int64, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return 0, err
	}
	var updatedUPs int64
	fullFlag := 0
	if isFullSync {
		fullFlag = 1
	}
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		nowStr := formatTime(now.UTC())
		// P0-06: NEVER bypass required_version on full sync!
		// Only mark rows applied when appliedVersion >= required_version (or legacy unversioned required_version=0 on full sync).
		rows, err := tx.QueryContext(ctx, `
			SELECT DISTINCT user_package_id
			FROM user_package_server_syncs
			WHERE server_id = ?
			  AND state IN (?, ?, ?)
			  AND ((required_version > 0 AND ? >= required_version) OR (? = 1 AND required_version = 0))`,
			serverID, SyncStatePending, SyncStateDispatched, SyncStateFailed, appliedVersion, fullFlag)
		if err != nil {
			return err
		}
		var affected []int64
		for rows.Next() {
			var upID int64
			if err := rows.Scan(&upID); err != nil {
				_ = rows.Close()
				return err
			}
			affected = append(affected, upID)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		if len(affected) > 0 {
			if _, err := tx.ExecContext(ctx, `
				UPDATE user_package_server_syncs
				SET state = ?, last_error = '', updated_at = ?
				WHERE server_id = ?
				  AND state IN (?, ?, ?)
				  AND ((required_version > 0 AND ? >= required_version) OR (? = 1 AND required_version = 0))`,
				SyncStateApplied, nowStr, serverID,
				SyncStatePending, SyncStateDispatched, SyncStateFailed, appliedVersion, fullFlag); err != nil {
				return err
			}
			for _, upID := range affected {
				var remaining int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_package_server_syncs WHERE user_package_id = ? AND state != ?`, upID, SyncStateApplied).Scan(&remaining); err != nil {
					return err
				}
				if remaining == 0 {
					res, err := tx.ExecContext(ctx, `UPDATE user_packages SET credentials_synced = 1, updated_at = ? WHERE id = ?`, nowStr, upID)
					if err != nil {
						return err
					}
					if aff, _ := res.RowsAffected(); aff > 0 {
						updatedUPs++
					}
				}
			}
		}
		// P0-07: Also acknowledge durable revocation tombstones strictly when appliedVersion >= required_version (> 0).
		if appliedVersion > 0 {
			if _, err := tx.ExecContext(ctx, `
				UPDATE credential_revocation_tasks
				SET status = ?, last_error = '', updated_at = ?, acked_at = ?
				WHERE server_id = ?
				  AND status IN (?, ?, ?)
				  AND required_version > 0
				  AND ? >= required_version`,
				RevocationApplied, nowStr, nowStr, serverID,
				RevocationPending, RevocationDispatched, RevocationFailed, appliedVersion); err != nil {
				return err
			}
		}
		return nil
	})
	return updatedUPs, err
}

func nextRequiredVersionForServerQ(ctx context.Context, q storage.DBTX, serverID int64) int64 {
	var ver int64
	if err := q.QueryRowContext(ctx, `SELECT config_version FROM servers WHERE id = ?`, serverID).Scan(&ver); err != nil {
		return 0
	}
	return ver + 1
}

func enqueueRevocationTasksQ(ctx context.Context, q storage.DBTX, tasks []CredentialRevocationTask, now time.Time) ([]CredentialRevocationTask, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	nowStr := formatTime(now.UTC())
	out := make([]CredentialRevocationTask, 0, len(tasks))
	for _, task := range tasks {
		email := strings.TrimSpace(task.CredentialEmail)
		if task.ServerID <= 0 || email == "" {
			continue
		}
		tag := strings.TrimSpace(task.InboundTag)
		reqVer := task.RequiredVersion
		if reqVer <= 0 {
			reqVer = nextRequiredVersionForServerQ(ctx, q, task.ServerID)
		}
		status := strings.TrimSpace(task.Status)
		if status == "" {
			status = RevocationPending
		}

		// Deduplicate against an existing unapplied tombstone for (server_id, inbound_tag, credential_email).
		var existingID, existingVer int64
		err := q.QueryRowContext(ctx, `
			SELECT id, required_version
			FROM credential_revocation_tasks
			WHERE server_id = ? AND inbound_tag = ? AND credential_email = ? AND status != ?
			ORDER BY id DESC LIMIT 1`,
			task.ServerID, tag, email, RevocationApplied).Scan(&existingID, &existingVer)
		if err == nil && existingID > 0 {
			newVer := existingVer
			if reqVer > newVer {
				newVer = reqVer
			}
			if _, uerr := q.ExecContext(ctx, `
				UPDATE credential_revocation_tasks
				SET required_version = ?, updated_at = ?
				WHERE id = ?`, newVer, nowStr, existingID); uerr != nil {
				return nil, uerr
			}
			task.ID = existingID
			task.InboundTag = tag
			task.CredentialEmail = email
			task.RequiredVersion = newVer
			task.Status = status
			task.UpdatedAt = now.UTC()
			out = append(out, task)
			continue
		}

		res, ierr := q.ExecContext(ctx, `
			INSERT INTO credential_revocation_tasks (
				user_package_id, username, server_id, inbound_id, inbound_tag, protocol,
				credential_email, required_version, status, retry_count, last_error, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			task.UserPackageID, strings.TrimSpace(task.Username), task.ServerID, task.InboundID, tag, strings.TrimSpace(task.Protocol),
			email, reqVer, status, task.RetryCount, task.LastError, nowStr, nowStr)
		if ierr != nil {
			return nil, ierr
		}
		id, _ := res.LastInsertId()
		task.ID = id
		task.InboundTag = tag
		task.CredentialEmail = email
		task.RequiredVersion = reqVer
		task.Status = status
		task.CreatedAt = now.UTC()
		task.UpdatedAt = now.UTC()
		out = append(out, task)
	}
	return out, nil
}

// EnqueueRevocationTasks inserts durable pending revocation tombstones (reusing ambient tx if present).
func (s *SQLStore) EnqueueRevocationTasks(ctx context.Context, tasks []CredentialRevocationTask, now time.Time) ([]CredentialRevocationTask, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	var out []CredentialRevocationTask
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var txErr error
		out, txErr = enqueueRevocationTasksQ(ctx, tx, tasks, now)
		return txErr
	})
	return out, err
}

// ListPendingRevocations returns all unapplied (pending/dispatched/failed) revocation tombstones.
// If serverID > 0, results are scoped to that server.
func (s *SQLStore) ListPendingRevocations(ctx context.Context, serverID int64) ([]CredentialRevocationTask, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	query := `
		SELECT id, user_package_id, username, server_id, inbound_id, inbound_tag, protocol,
		       credential_email, required_version, status, retry_count, last_error, created_at, updated_at, acked_at
		FROM credential_revocation_tasks
		WHERE status IN (?, ?, ?)`
	args := []any{RevocationPending, RevocationDispatched, RevocationFailed}
	if serverID > 0 {
		query += ` AND server_id = ?`
		args = append(args, serverID)
	}
	query += ` ORDER BY server_id ASC, id ASC`
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CredentialRevocationTask, 0)
	for rows.Next() {
		var (
			t              CredentialRevocationTask
			crRaw, updRaw  string
			ackNS          sql.NullString
		)
		if err := rows.Scan(
			&t.ID, &t.UserPackageID, &t.Username, &t.ServerID, &t.InboundID, &t.InboundTag, &t.Protocol,
			&t.CredentialEmail, &t.RequiredVersion, &t.Status, &t.RetryCount, &t.LastError, &crRaw, &updRaw, &ackNS,
		); err != nil {
			return nil, err
		}
		t.CreatedAt, _ = parseSQLiteTime(crRaw)
		t.UpdatedAt, _ = parseSQLiteTime(updRaw)
		t.AckedAt = parseNullTime(ackNS)
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateRevocationTaskOutcome updates a revocation tombstone's delivery/ACK state monotonically.
func (s *SQLStore) UpdateRevocationTaskOutcome(ctx context.Context, id int64, status string, requiredVersion int64, lastError string, now time.Time) error {
	if err := s.ensureSchema(ctx); err != nil {
		return err
	}
	nowStr := formatTime(now.UTC())
	q := storage.DBTXFromContext(ctx, s.db)
	if status == RevocationApplied {
		_, err := q.ExecContext(ctx, `
			UPDATE credential_revocation_tasks
			SET status = ?, required_version = MAX(required_version, ?), last_error = '', updated_at = ?, acked_at = ?
			WHERE id = ?`, status, requiredVersion, nowStr, nowStr, id)
		return err
	}
	incRetry := 0
	if status == RevocationFailed || status == RevocationDispatched {
		incRetry = 1
	}
	_, err := q.ExecContext(ctx, `
		UPDATE credential_revocation_tasks
		SET status = ?, required_version = MAX(required_version, ?), retry_count = retry_count + ?, last_error = ?, updated_at = ?
		WHERE id = ?`, status, requiredVersion, incRetry, lastError, nowStr, id)
	return err
}

// SupersedeRevocationTasks marks unapplied tombstones for re-granted credentials on target servers as applied
// so a subsequent revocation replay will not remove a freshly re-authorized credential.
func (s *SQLStore) SupersedeRevocationTasks(ctx context.Context, credentialEmail string, targets []InboundTarget, now time.Time) error {
	if err := s.ensureSchema(ctx); err != nil || len(targets) == 0 {
		return err
	}
	nowStr := formatTime(now.UTC())
	return s.withTx(ctx, func(tx *sql.Tx) error {
		for _, t := range targets {
			if _, err := tx.ExecContext(ctx, `
				UPDATE credential_revocation_tasks
				SET status = ?, last_error = 'superseded_by_upsert', updated_at = ?, acked_at = ?
				WHERE server_id = ? AND inbound_tag = ? AND credential_email = ? AND status != ?`,
				RevocationApplied, nowStr, nowStr, t.ServerID, strings.TrimSpace(t.InboundTag), strings.TrimSpace(credentialEmail), RevocationApplied); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *SQLStore) LookupUserPackagesByEmails(ctx context.Context, emails []string) (map[string]UserPackage, error) {
	out := make(map[string]UserPackage, len(emails))
	if len(emails) == 0 {
		return out, nil
	}
	ph := make([]string, len(emails))
	args := make([]any, len(emails))
	for i, e := range emails {
		ph[i] = "?"
		args[i] = e
	}
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx,
		`SELECT `+userPackageColumns+` FROM user_packages up LEFT JOIN packages p ON p.id = up.package_id
		 WHERE up.credential_email IN (`+strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		up, err := scanUserPackage(rows)
		if err != nil {
			return nil, err
		}
		out[up.CredentialEmail] = up
	}
	return out, rows.Err()
}

func (s *SQLStore) LookupPackagesByIDs(ctx context.Context, ids []int64) (map[int64]Package, error) {
	out := make(map[int64]Package, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	ph := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		ph[i] = "?"
		args[i] = id
	}
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx,
		`SELECT `+packageColumns+` FROM packages WHERE id IN (`+strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanPackage(rows)
		if err != nil {
			return nil, err
		}
		out[p.ID] = p
	}
	return out, rows.Err()
}

func (s *SQLStore) LookupNodeMultipliersBatch(ctx context.Context, serverID int64, pairs []PkgInboundKey) (map[PkgInboundKey]MultiplierInfo, error) {
	out := make(map[PkgInboundKey]MultiplierInfo, len(pairs))
	if len(pairs) == 0 {
		return out, nil
	}
	tagSet := make(map[string]struct{}, len(pairs))
	pkgSet := make(map[int64]struct{}, len(pairs))
	for _, k := range pairs {
		if strings.TrimSpace(k.InboundTag) != "" {
			tagSet[k.InboundTag] = struct{}{}
			pkgSet[k.PackageID] = struct{}{}
		}
	}
	if len(tagSet) == 0 || len(pkgSet) == 0 {
		return out, nil
	}
	tagPH := make([]string, 0, len(tagSet))
	tagArgs := make([]any, 0, len(tagSet))
	for t := range tagSet {
		tagPH = append(tagPH, "?")
		tagArgs = append(tagArgs, t)
	}
	pkgPH := make([]string, 0, len(pkgSet))
	pkgArgs := make([]any, 0, len(pkgSet))
	for pid := range pkgSet {
		pkgPH = append(pkgPH, "?")
		pkgArgs = append(pkgArgs, pid)
	}

	// 1. Load inbound defaults for matching tags on serverID.
	q := storage.DBTXFromContext(ctx, s.db)
	inbArgs := append([]any{serverID}, tagArgs...)
	inbRows, err := q.QueryContext(ctx,
		`SELECT id, tag, traffic_multiplier FROM xray_inbounds WHERE server_id = ? AND tag IN (`+strings.Join(tagPH, ",")+`)`,
		inbArgs...)
	if err != nil {
		return nil, err
	}
	type inbDef struct {
		id   int64
		mult float64
	}
	byTag := make(map[string]inbDef, len(tagSet))
	inbIDs := make([]int64, 0, len(tagSet))
	for inbRows.Next() {
		var (
			id   int64
			tag  string
			mult float64
		)
		if err := inbRows.Scan(&id, &tag, &mult); err != nil {
			_ = inbRows.Close()
			return nil, err
		}
		byTag[tag] = inbDef{id: id, mult: mult}
		inbIDs = append(inbIDs, id)
	}
	if err := inbRows.Err(); err != nil {
		_ = inbRows.Close()
		return nil, err
	}
	_ = inbRows.Close()

	// 2. Load any package_node_settings overrides for those (package_id, inbound_id) pairs.
	overrides := make(map[PkgInboundKey]float64)
	if len(inbIDs) > 0 {
		idPH := make([]string, len(inbIDs))
		idArgs := make([]any, len(inbIDs))
		for i, id := range inbIDs {
			idPH[i] = "?"
			idArgs[i] = id
		}
		ovArgs := append(append([]any(nil), pkgArgs...), idArgs...)
		ovRows, err := q.QueryContext(ctx,
			`SELECT pns.package_id, xi.tag, pns.multiplier_override
			 FROM package_node_settings pns
			 JOIN xray_inbounds xi ON xi.id = pns.inbound_id
			 WHERE pns.package_id IN (`+strings.Join(pkgPH, ",")+`)
			   AND pns.inbound_id IN (`+strings.Join(idPH, ",")+`)`, ovArgs...)
		if err != nil {
			return nil, err
		}
		for ovRows.Next() {
			var (
				pid int64
				tag string
				ov  float64
			)
			if err := ovRows.Scan(&pid, &tag, &ov); err != nil {
				_ = ovRows.Close()
				return nil, err
			}
			overrides[PkgInboundKey{PackageID: pid, InboundTag: tag}] = ov
		}
		if err := ovRows.Err(); err != nil {
			_ = ovRows.Close()
			return nil, err
		}
		_ = ovRows.Close()
	}

	for _, k := range pairs {
		def, found := byTag[k.InboundTag]
		if !found {
			out[k] = MultiplierInfo{Override: -1, InboundDefault: 1.0, Found: false}
			continue
		}
		ov, hasOv := overrides[k]
		if !hasOv {
			ov = -1
		}
		out[k] = MultiplierInfo{Override: ov, InboundDefault: def.mult, Found: true}
	}
	return out, nil
}

// ApplyUsageBatch applies all traffic increments for a stats report inside ONE SQLite transaction
// and returns the updated UserPackage snapshots for enforcement.
func (s *SQLStore) ApplyUsageBatch(ctx context.Context, batch ReportUsageBatch) ([]UserPackage, error) {
	if len(batch.Items) == 0 {
		return nil, nil
	}
	var updated []UserPackage
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		nowStr := formatTime(batch.Now)
		stmt, err := tx.PrepareContext(ctx, `
			UPDATE user_packages SET
				traffic_used_up = traffic_used_up + ?,
				traffic_used_down = traffic_used_down + ?,
				traffic_billed = traffic_billed + ?,
				updated_at = ?
			WHERE id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		ids := make([]int64, 0, len(batch.Items))
		for _, item := range batch.Items {
			res, err := stmt.ExecContext(ctx, item.UpDelta, item.DownDelta, item.BilledDelta, nowStr, item.UserPackageID)
			if err != nil {
				return err
			}
			if aff, _ := res.RowsAffected(); aff > 0 {
				ids = append(ids, item.UserPackageID)
			}
		}
		if len(ids) == 0 {
			updated = []UserPackage{}
			return nil
		}
		// 7.1: Fetch all updated user_package snapshots in ONE query instead of N+1 selects.
		ph := make([]string, len(ids))
		args := make([]any, len(ids))
		for i, id := range ids {
			ph[i] = "?"
			args[i] = id
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT `+userPackageColumns+` FROM user_packages up LEFT JOIN packages p ON p.id = up.package_id WHERE up.id IN (`+strings.Join(ph, ",")+`)`,
			args...)
		if err != nil {
			return err
		}
		byID := make(map[int64]UserPackage, len(ids))
		for rows.Next() {
			up, err := scanUserPackage(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			byID[up.ID] = up
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		updated = make([]UserPackage, 0, len(byID))
		for _, id := range ids {
			if up, ok := byID[id]; ok {
				updated = append(updated, up)
			}
		}
		return nil
	})
	return updated, err
}

func (s *SQLStore) UpdateUserPackageCycleReset(ctx context.Context, id int64, cycleResetAt *time.Time, now time.Time) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE user_packages SET cycle_reset_at = ?, updated_at = ? WHERE id = ?`,
		formatNullTime(cycleResetAt), formatTime(now), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RenewUserPackageAtomic performs package renewal inside a single transaction using fresh DB usage counters.
// traffic_used_up, traffic_used_down, and traffic_billed are modified ONLY when resetUsage is true.
func (s *SQLStore) RenewUserPackageAtomic(ctx context.Context, id int64, addDays int, addTraffic int64, resetUsage bool, now time.Time) (UserPackage, string, error) {
	var (
		updated    UserPackage
		prevStatus string
	)
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		up, err := getUserPackageQ(ctx, tx, id)
		if err != nil {
			return err
		}
		pkg, err := getPackageQ(ctx, tx, up.PackageID)
		if err != nil {
			return err
		}
		prevStatus = up.Status
		applyRenewFields(&up, pkg, addDays, addTraffic, resetUsage, now)
		nowStr := formatTime(now)
		if resetUsage {
			_, err = tx.ExecContext(ctx, `
				UPDATE user_packages SET
					status = ?, traffic_limit_bytes = ?,
					traffic_used_up = 0, traffic_used_down = 0, traffic_billed = 0,
					expires_at = ?, cycle_reset_at = ?, credentials_synced = ?, updated_at = ?
				WHERE id = ?`,
				up.Status, up.TrafficLimitBytes,
				formatNullTime(up.ExpiresAt), formatNullTime(up.CycleResetAt),
				boolToInt(up.CredentialsSynced), nowStr, id)
		} else {
			_, err = tx.ExecContext(ctx, `
				UPDATE user_packages SET
					status = ?, traffic_limit_bytes = ?,
					expires_at = ?, cycle_reset_at = ?, credentials_synced = ?, updated_at = ?
				WHERE id = ?`,
				up.Status, up.TrafficLimitBytes,
				formatNullTime(up.ExpiresAt), formatNullTime(up.CycleResetAt),
				boolToInt(up.CredentialsSynced), nowStr, id)
		}
		if err != nil {
			return err
		}
		updated, err = getUserPackageQ(ctx, tx, id)
		return err
	})
	return updated, prevStatus, err
}

func updateUserPackageQ(ctx context.Context, q queryRower, up UserPackage) (UserPackage, error) {
	now := formatTime(time.Now().UTC())
	// Never overwrite traffic_used_up, traffic_used_down, or traffic_billed during ordinary edits
	// so concurrent StatsReport increments cannot be rolled back.
	res, err := q.ExecContext(ctx, `
		UPDATE user_packages SET
			package_id = ?, label = ?, status = ?,
			traffic_limit_bytes = ?,
			speed_override_mbps = ?, device_override = ?, online_ip_override = ?, sub_short_code = ?,
			expires_at = ?, cycle_reset_at = ?, degraded_to_id = ?, credentials_synced = ?,
			updated_at = ?
		WHERE id = ?`,
		up.PackageID, up.Label, up.Status,
		up.TrafficLimitBytes,
		up.SpeedOverrideMbps, up.DeviceOverride, up.OnlineIPOverride, up.SubShortCode,
		formatNullTime(up.ExpiresAt), formatNullTime(up.CycleResetAt),
		formatNullInt64(up.DegradedToID), boolToInt(up.CredentialsSynced),
		now, up.ID,
	)
	if err != nil {
		return UserPackage{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return UserPackage{}, ErrNotFound
	}
	return getUserPackageQ(ctx, q, up.ID)
}

func (s *SQLStore) CreateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error) {
	var created UserPackage
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var txErr error
		created, txErr = createUserPackageQ(ctx, tx, up)
		return txErr
	})
	return created, err
}

func (s *SQLStore) GetUserPackage(ctx context.Context, id int64) (UserPackage, error) {
	return getUserPackageQ(ctx, storage.DBTXFromContext(ctx, s.db), id)
}

func (s *SQLStore) GetUserPackageByEmail(ctx context.Context, email string) (UserPackage, error) {
	return scanUserPackage(storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx,
		`SELECT `+userPackageColumns+` FROM user_packages up LEFT JOIN packages p ON p.id = up.package_id WHERE up.credential_email = ?`, email))
}

func (s *SQLStore) GetUserPackageByShortCode(ctx context.Context, shortCode string) (UserPackage, error) {
	code := strings.TrimSpace(shortCode)
	if code == "" {
		return UserPackage{}, ErrNotFound
	}
	return scanUserPackage(s.db.QueryRowContext(ctx,
		`SELECT `+userPackageColumns+` FROM user_packages up LEFT JOIN packages p ON p.id = up.package_id WHERE up.sub_short_code = ? LIMIT 1`, code))
}

func (s *SQLStore) UpdateUserPackageCredentials(ctx context.Context, id int64, newUUID, newSecret string, newShortCode *string) (UserPackage, error) {
	var updated UserPackage
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		now := formatTime(time.Now().UTC())
		var (
			res sql.Result
			err error
		)
		if newShortCode != nil {
			res, err = tx.ExecContext(ctx, `
				UPDATE user_packages SET
					credential_uuid = ?, credential_secret = ?, sub_short_code = ?,
					credentials_synced = 0, updated_at = ?
				WHERE id = ?`, newUUID, newSecret, strings.TrimSpace(*newShortCode), now, id)
		} else {
			res, err = tx.ExecContext(ctx, `
				UPDATE user_packages SET
					credential_uuid = ?, credential_secret = ?,
					credentials_synced = 0, updated_at = ?
				WHERE id = ?`, newUUID, newSecret, now, id)
		}
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		updated, err = getUserPackageQ(ctx, tx, id)
		return err
	})
	return updated, err
}

func (s *SQLStore) ListUserPackages(ctx context.Context, username string) ([]UserPackage, error) {
	query := `SELECT ` + userPackageColumns + ` FROM user_packages up LEFT JOIN packages p ON p.id = up.package_id`
	args := make([]any, 0, 1)
	if strings.TrimSpace(username) != "" {
		query += ` WHERE up.username = ?`
		args = append(args, strings.TrimSpace(username))
	}
	query += ` ORDER BY up.id ASC`
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserPackage, 0)
	for rows.Next() {
		up, err := scanUserPackage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, up)
	}
	return out, rows.Err()
}

func (s *SQLStore) ListEnforceableUserPackages(ctx context.Context) ([]UserPackage, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userPackageColumns+` FROM user_packages up LEFT JOIN packages p ON p.id = up.package_id
		 WHERE up.status IN (?, ?) OR (up.status IN (?, ?, ?) AND up.credentials_synced = 0)
		 ORDER BY up.id ASC`,
		StatusActive, StatusDegraded, StatusExpired, StatusExhausted, StatusDisabled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserPackage, 0)
	for rows.Next() {
		up, err := scanUserPackage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, up)
	}
	return out, rows.Err()
}

func (s *SQLStore) ListDueResetUserPackages(ctx context.Context, now time.Time) ([]UserPackage, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userPackageColumns+` FROM user_packages up
		 JOIN packages p ON p.id = up.package_id
		 WHERE p.reset_mode != ?
		   AND up.status IN (?, ?)
		   AND up.cycle_reset_at IS NOT NULL
		   AND up.cycle_reset_at <= ?
		 ORDER BY up.id ASC`,
		ResetModeNone, StatusActive, StatusExhausted, formatTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserPackage, 0)
	for rows.Next() {
		up, err := scanUserPackage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, up)
	}
	return out, rows.Err()
}

// PatchUserPackageMetadata updates ONLY the metadata columns explicitly present in req,
// never writing back stale status, package_id, degraded_to_id, cycle_reset_at, or credentials_synced (P0-08).
func (s *SQLStore) PatchUserPackageMetadata(ctx context.Context, id int64, req UpdateUserPackageRequest, now time.Time) (UserPackage, error) {
	sets := make([]string, 0, 8)
	args := make([]any, 0, 9)
	if req.Label != nil {
		sets = append(sets, "label = ?")
		args = append(args, strings.TrimSpace(*req.Label))
	}
	if req.TrafficLimitBytes != nil {
		sets = append(sets, "traffic_limit_bytes = ?")
		args = append(args, *req.TrafficLimitBytes)
	}
	if req.ClearExpiresAt {
		sets = append(sets, "expires_at = NULL")
	} else if req.ExpiresAt != nil {
		t := req.ExpiresAt.UTC()
		sets = append(sets, "expires_at = ?")
		args = append(args, formatTime(t))
	}
	if req.SpeedOverrideMbps != nil {
		sets = append(sets, "speed_override_mbps = ?")
		args = append(args, *req.SpeedOverrideMbps)
	}
	if req.DeviceOverride != nil {
		sets = append(sets, "device_override = ?")
		args = append(args, *req.DeviceOverride)
	}
	if req.OnlineIPOverride != nil {
		sets = append(sets, "online_ip_override = ?")
		args = append(args, *req.OnlineIPOverride)
	}
	if req.SubShortCode != nil {
		sets = append(sets, "sub_short_code = ?")
		args = append(args, strings.TrimSpace(*req.SubShortCode))
	}
	if len(sets) == 0 {
		return s.GetUserPackage(ctx, id)
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, formatTime(now.UTC()), id)
	var updated UserPackage
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE user_packages SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		updated, err = getUserPackageQ(ctx, tx, id)
		return err
	})
	return updated, err
}

// SetUserPackageStatusCAS executes an explicit admin status change with CAS guarding.
func (s *SQLStore) SetUserPackageStatusCAS(ctx context.Context, id int64, prevStatus, newStatus string, now time.Time) (UserPackage, bool, error) {
	var (
		updated      UserPackage
		transitioned bool
	)
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		nowStr := formatTime(now.UTC())
		res, err := tx.ExecContext(ctx,
			`UPDATE user_packages SET status = ?, credentials_synced = 0, updated_at = ? WHERE id = ? AND status = ? AND status != ?`,
			newStatus, nowStr, id, prevStatus, newStatus)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		transitioned = n > 0
		updated, err = getUserPackageQ(ctx, tx, id)
		return err
	})
	return updated, transitioned, err
}

func (s *SQLStore) UpdateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error) {
	var updated UserPackage
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var txErr error
		updated, txErr = updateUserPackageQ(ctx, tx, up)
		return txErr
	})
	return updated, err
}

// DeleteUserPackageWithRevocations atomically persists durable revocation tombstones for all
// servers/inbounds carrying this UserPackage's credentials before deleting the user_packages row (P0-07).
func (s *SQLStore) DeleteUserPackageWithRevocations(ctx context.Context, id int64, now time.Time) (UserPackage, []InboundTarget, []CredentialRevocationTask, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return UserPackage{}, nil, nil, err
	}
	var (
		deletedUP UserPackage
		targets   []InboundTarget
		tasks     []CredentialRevocationTask
	)
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		deletedUP, err = getUserPackageQ(ctx, tx, id)
		if err != nil {
			return err
		}
		targets, err = getInboundTargetsQ(ctx, tx, deletedUP.PackageID)
		if err != nil {
			return err
		}
		coveredServers := make(map[int64]bool, len(targets))
		toEnqueue := make([]CredentialRevocationTask, 0, len(targets))
		for _, t := range targets {
			coveredServers[t.ServerID] = true
			toEnqueue = append(toEnqueue, CredentialRevocationTask{
				UserPackageID:   deletedUP.ID,
				Username:        deletedUP.Username,
				ServerID:        t.ServerID,
				InboundID:       t.InboundID,
				InboundTag:      t.InboundTag,
				Protocol:        t.Protocol,
				CredentialEmail: deletedUP.CredentialEmail,
				Status:          RevocationPending,
			})
		}
		// Include any extra servers still tracked in user_package_server_syncs (e.g. from prior package switches).
		sRows, serr := tx.QueryContext(ctx, `SELECT DISTINCT server_id FROM user_package_server_syncs WHERE user_package_id = ?`, deletedUP.ID)
		if serr == nil {
			for sRows.Next() {
				var sid int64
				if sRows.Scan(&sid) == nil && sid > 0 && !coveredServers[sid] {
					coveredServers[sid] = true
					toEnqueue = append(toEnqueue, CredentialRevocationTask{
						UserPackageID:   deletedUP.ID,
						Username:        deletedUP.Username,
						ServerID:        sid,
						CredentialEmail: deletedUP.CredentialEmail,
						Status:          RevocationPending,
					})
				}
			}
			_ = sRows.Close()
		}
		tasks, err = enqueueRevocationTasksQ(ctx, tx, toEnqueue, now)
		if err != nil {
			return err
		}
		_, _ = tx.ExecContext(ctx, `DELETE FROM user_package_server_syncs WHERE user_package_id = ?`, deletedUP.ID)
		res, err := tx.ExecContext(ctx, `DELETE FROM user_packages WHERE id = ?`, id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
	return deletedUP, targets, tasks, err
}

func (s *SQLStore) DeleteUserPackage(ctx context.Context, id int64) error {
	_, _, _, err := s.DeleteUserPackageWithRevocations(ctx, id, time.Now().UTC())
	return err
}

func (s *SQLStore) AddUserPackageUsage(ctx context.Context, id, upDelta, downDelta, billedDelta int64, now time.Time) (UserPackage, error) {
	var updated UserPackage
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE user_packages SET
				traffic_used_up = traffic_used_up + ?,
				traffic_used_down = traffic_used_down + ?,
				traffic_billed = traffic_billed + ?,
				updated_at = ?
			WHERE id = ?`, upDelta, downDelta, billedDelta, formatTime(now), id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		updated, err = getUserPackageQ(ctx, tx, id)
		return err
	})
	return updated, err
}

func (s *SQLStore) SetUserPackageCredentialsSynced(ctx context.Context, id int64, synced bool) error {
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx,
		`UPDATE user_packages SET credentials_synced = ?, updated_at = ? WHERE id = ?`,
		boolToInt(synced), formatTime(time.Now().UTC()), id)
	return err
}

func (s *SQLStore) TransitionStatus(ctx context.Context, id int64, expectedStatuses []string, newStatus string, synced bool, now time.Time) (bool, error) {
	if len(expectedStatuses) == 0 {
		return false, nil
	}
	placeholders := make([]string, len(expectedStatuses))
	args := make([]any, 0, len(expectedStatuses)+6)
	nowStr := formatTime(now.UTC())
	args = append(args, newStatus, boolToInt(synced), nowStr, id)
	for i, st := range expectedStatuses {
		placeholders[i] = "?"
		args = append(args, st)
	}
	// P0-08: Atomically verify business trigger preconditions in SQL WHERE so concurrent
	// renewals / quota top-ups / cycle resets cannot be overwritten by a stale enforcement check.
	extraWhere := ""
	switch newStatus {
	case StatusExhausted:
		extraWhere = `
		  AND (CASE WHEN traffic_limit_bytes > 0 THEN traffic_limit_bytes
		            ELSE COALESCE((SELECT traffic_limit_bytes FROM packages WHERE id = user_packages.package_id), 0) END) > 0
		  AND traffic_billed >= (CASE WHEN traffic_limit_bytes > 0 THEN traffic_limit_bytes
		                              ELSE COALESCE((SELECT traffic_limit_bytes FROM packages WHERE id = user_packages.package_id), 0) END)`
	case StatusExpired:
		extraWhere = ` AND expires_at IS NOT NULL AND expires_at != '' AND expires_at <= ?`
		args = append(args, nowStr)
	}
	query := `UPDATE user_packages SET status = ?, credentials_synced = ?, updated_at = ? WHERE id = ? AND status IN (` + strings.Join(placeholders, ",") + `)` + extraWhere
	res, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *SQLStore) DegradeUserPackage(ctx context.Context, id int64, expectedStatuses []string, fallbackPkg Package, now time.Time) (UserPackage, bool, error) {
	if len(expectedStatuses) == 0 {
		return UserPackage{}, false, nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return UserPackage{}, false, err
	}
	var (
		updated      UserPackage
		transitioned bool
	)
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// P0-08: Re-read latest row inside tx and verify expiry/exhaustion trigger still holds.
		current, err := getUserPackageQ(ctx, tx, id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			return err
		}
		allowedStatus := false
		for _, st := range expectedStatuses {
			if current.Status == st {
				allowedStatus = true
				break
			}
		}
		if !allowedStatus {
			return nil
		}
		isExpired := current.ExpiresAt != nil && !current.ExpiresAt.After(now.UTC())
		isExhausted := current.EffectiveLimit > 0 && current.TrafficBilled >= current.EffectiveLimit
		if !isExpired && !isExhausted {
			return nil
		}

		oldTargets, _ := getInboundTargetsQ(ctx, tx, current.PackageID)
		newTargets, _ := getInboundTargetsQ(ctx, tx, fallbackPkg.ID)

		var expPtr *time.Time
		if fallbackPkg.DurationDays > 0 {
			e := now.UTC().Add(time.Duration(fallbackPkg.DurationDays) * 24 * time.Hour)
			expPtr = &e
		}
		nextReset := NextCycleResetAt(now.UTC(), fallbackPkg.ResetMode, fallbackPkg.ResetDay)
		placeholders := make([]string, len(expectedStatuses))
		args := make([]any, 0, len(expectedStatuses)+8)
		args = append(args,
			fallbackPkg.ID, StatusDegraded, fallbackPkg.TrafficLimitBytes,
			formatNullTime(expPtr), formatNullTime(nextReset),
			id, formatTime(now), id,
		)
		for i, st := range expectedStatuses {
			placeholders[i] = "?"
			args = append(args, st)
		}
		query := `
			UPDATE user_packages SET
				package_id = ?,
				status = ?,
				traffic_limit_bytes = ?,
				traffic_used_up = 0,
				traffic_used_down = 0,
				traffic_billed = 0,
				speed_override_mbps = -1,
				device_override = -1,
				online_ip_override = -1,
				expires_at = ?,
				cycle_reset_at = ?,
				degraded_to_id = ?,
				credentials_synced = 0,
				updated_at = ?
			WHERE id = ? AND status IN (` + strings.Join(placeholders, ",") + `)`
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return nil
		}

		// P0-07: Persist durable pending revocation tombstones for every old (server_id, inbound_tag)
		// no longer present on the fallback package inside the SAME transaction!
		removeDiff := diffTargets(oldTargets, newTargets)
		if len(removeDiff) > 0 {
			toEnqueue := make([]CredentialRevocationTask, 0, len(removeDiff))
			for _, t := range removeDiff {
				toEnqueue = append(toEnqueue, CredentialRevocationTask{
					UserPackageID:   current.ID,
					Username:        current.Username,
					ServerID:        t.ServerID,
					InboundID:       t.InboundID,
					InboundTag:      t.InboundTag,
					Protocol:        t.Protocol,
					CredentialEmail: current.CredentialEmail,
					Status:          RevocationPending,
				})
			}
			if _, err := enqueueRevocationTasksQ(ctx, tx, toEnqueue, now); err != nil {
				return err
			}
		}

		transitioned = true
		updated, err = getUserPackageQ(ctx, tx, id)
		return err
	})
	return updated, transitioned, err
}

func (s *SQLStore) ResetUserPackageCycle(ctx context.Context, id int64, nextResetAt *time.Time, restoreActive bool, now time.Time) (UserPackage, error) {
	var updated UserPackage
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		statusClause := ""
		args := []any{formatNullTime(nextResetAt), formatTime(now)}
		if restoreActive {
			statusClause = ", status = ?, credentials_synced = 0"
			args = append(args, StatusActive)
		}
		args = append(args, id)
		res, err := tx.ExecContext(ctx, `
			UPDATE user_packages SET
				traffic_used_up = 0,
				traffic_used_down = 0,
				traffic_billed = 0,
				cycle_reset_at = ?,
				updated_at = ?`+statusClause+`
			WHERE id = ?`, args...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		updated, err = getUserPackageQ(ctx, tx, id)
		return err
	})
	return updated, err
}

const redeemCodeColumns = `id, code, purpose, package_id, duration_days, traffic_bytes,
	max_uses, used_count, batch_tag, expires_at, created_by, used_by_json, enabled, created_at`

func scanRedeemCode(row interface{ Scan(dest ...any) error }) (RedeemCode, error) {
	var (
		c          RedeemCode
		pkgID      sql.NullInt64
		expNS      sql.NullString
		usedByJSON string
		enabled    int
		createdRaw string
	)
	if err := row.Scan(
		&c.ID, &c.Code, &c.Purpose, &pkgID, &c.DurationDays, &c.TrafficBytes,
		&c.MaxUses, &c.UsedCount, &c.BatchTag, &expNS, &c.CreatedBy, &usedByJSON,
		&enabled, &createdRaw,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RedeemCode{}, ErrCodeNotFound
		}
		return RedeemCode{}, err
	}
	if pkgID.Valid && pkgID.Int64 > 0 {
		v := pkgID.Int64
		c.PackageID = &v
	}
	c.ExpiresAt = parseNullTime(expNS)
	c.Enabled = enabled != 0
	c.CreatedAt, _ = parseSQLiteTime(createdRaw)
	if strings.TrimSpace(usedByJSON) != "" {
		_ = json.Unmarshal([]byte(usedByJSON), &c.UsedBy)
	}
	if c.UsedBy == nil {
		c.UsedBy = []RedeemUseRecord{}
	}
	return c, nil
}

func (s *SQLStore) CreateRedeemCodes(ctx context.Context, codes []RedeemCode) ([]RedeemCode, error) {
	out := make([]RedeemCode, 0, len(codes))
	now := formatTime(time.Now().UTC())
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO redeem_codes (
				code, purpose, package_id, duration_days, traffic_bytes,
				max_uses, used_count, batch_tag, expires_at, created_by, used_by_json, enabled, created_at
			) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, '[]', ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, c := range codes {
			res, err := stmt.ExecContext(ctx,
				c.Code, c.Purpose, formatNullInt64(c.PackageID), c.DurationDays, c.TrafficBytes,
				c.MaxUses, c.BatchTag, formatNullTime(c.ExpiresAt), c.CreatedBy, boolToInt(c.Enabled), now,
			)
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			c.ID = id
			c.UsedCount = 0
			c.UsedBy = []RedeemUseRecord{}
			c.CreatedAt, _ = parseSQLiteTime(now)
			out = append(out, c)
		}
		return nil
	})
	return out, err
}

func (s *SQLStore) ListRedeemCodes(ctx context.Context, batchTag string, limit, offset int) ([]RedeemCode, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	where := ""
	args := make([]any, 0, 3)
	if strings.TrimSpace(batchTag) != "" {
		where = " WHERE batch_tag = ?"
		args = append(args, strings.TrimSpace(batchTag))
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM redeem_codes`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	query := `SELECT ` + redeemCodeColumns + ` FROM redeem_codes` + where + ` ORDER BY id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]RedeemCode, 0)
	for rows.Next() {
		c, err := scanRedeemCode(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}

func (s *SQLStore) SetRedeemCodeEnabled(ctx context.Context, id int64, enabled bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE redeem_codes SET enabled = ? WHERE id = ?`, boolToInt(enabled), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrCodeNotFound
	}
	return nil
}

func (s *SQLStore) DeleteRedeemCode(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM redeem_codes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrCodeNotFound
	}
	return nil
}

type sqlRedeemTx struct {
	tx *sql.Tx
}

func (r sqlRedeemTx) GetPackage(ctx context.Context, id int64) (Package, error) {
	return getPackageQ(ctx, r.tx, id)
}

func (r sqlRedeemTx) GetUserPackage(ctx context.Context, id int64) (UserPackage, error) {
	return getUserPackageQ(ctx, r.tx, id)
}

func (r sqlRedeemTx) CreateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error) {
	return createUserPackageQ(ctx, r.tx, up)
}

func (r sqlRedeemTx) UpdateUserPackage(ctx context.Context, up UserPackage) (UserPackage, error) {
	return updateUserPackageQ(ctx, r.tx, up)
}

func (s *SQLStore) RedeemCodeAtomic(ctx context.Context, normalizedCode, username string, now time.Time, applyFn func(tx RedeemTx, code RedeemCode, useRec *RedeemUseRecord) (*UserPackage, error)) (RedeemCode, *UserPackage, error) {
	var (
		finalCode RedeemCode
		finalUP   *UserPackage
	)
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		code, err := scanRedeemCode(tx.QueryRowContext(ctx,
			`SELECT `+redeemCodeColumns+` FROM redeem_codes WHERE code = ?`, normalizedCode))
		if err != nil {
			return err
		}
		if !code.Enabled {
			return ErrCodeDisabled
		}
		if code.ExpiresAt != nil && !code.ExpiresAt.After(now) {
			return ErrCodeExpired
		}
		if code.UsedCount >= code.MaxUses {
			return ErrCodeExhausted
		}

		// Optimistic atomic claim guards against concurrent overselling.
		res, err := tx.ExecContext(ctx,
			`UPDATE redeem_codes SET used_count = used_count + 1
			 WHERE id = ? AND enabled = 1 AND used_count < max_uses`,
			code.ID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return ErrCodeExhausted
		}

		useRec := RedeemUseRecord{
			Username: username,
			UsedAt:   now.UTC(),
		}
		if applyFn != nil {
			up, err := applyFn(sqlRedeemTx{tx: tx}, code, &useRec)
			if err != nil {
				return err
			}
			finalUP = up
			if up != nil {
				useRec.UserPackageID = up.ID
			}
		}

		code.UsedCount++
		code.UsedBy = append(code.UsedBy, useRec)
		rawUsedBy, err := json.Marshal(code.UsedBy)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE redeem_codes SET used_by_json = ? WHERE id = ?`, string(rawUsedBy), code.ID); err != nil {
			return err
		}
		finalCode = code
		return nil
	})
	return finalCode, finalUP, err
}
