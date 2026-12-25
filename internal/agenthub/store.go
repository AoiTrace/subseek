package agenthub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

const statsReportRetentionSec = 30 * 24 * 3600

var (
	ErrServerNotFound          = errors.New("server not found")
	ErrServerGroupNotFound     = errors.New("server group not found")
	ErrServerGroupNameConflict = errors.New("server group name already exists")
)

func isUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") || strings.Contains(msg, "constraint failed: unique")
}

func normalizeReportedXrayMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case XrayEmbedded:
		return XrayEmbedded
	case XrayExternal:
		return XrayExternal
	default:
		return ""
	}
}

// ServerStore is the consumer storage interface decoupled from internal/storage.
type ServerStore interface {
	ListServerGroups(ctx context.Context) ([]ServerGroupRecord, error)
	CreateServerGroup(ctx context.Context, g *ServerGroupRecord) error
	UpdateServerGroup(ctx context.Context, g *ServerGroupRecord) error
	DeleteServerGroup(ctx context.Context, id int64) error

	ListServers(ctx context.Context) ([]ServerRecord, error)
	GetServerByID(ctx context.Context, id int64) (*ServerRecord, error)
	GetServerByTokenHash(ctx context.Context, tokenHash string) (*ServerRecord, error)
	CreateServer(ctx context.Context, s *ServerRecord) error
	UpdateServer(ctx context.Context, s *ServerRecord) error
	DeleteServer(ctx context.Context, id int64) error
	RotateServerCredentials(ctx context.Context, id int64, tokenHash, tokenPrefix, hmacSecretEnc string) error
	UpdateServerStatus(ctx context.Context, id int64, status string, lastSeen time.Time) error
	TouchServerPresence(ctx context.Context, id int64, agentVersion, xrayVersion, xrayMode string, lastSeen time.Time) error
	UpdateServerHeartbeat(ctx context.Context, id int64, status, agentVersion, xrayVersion, xrayMode, metricsJSON string, configVersion int64, lastSeen time.Time) error
	UpdateServerRegister(ctx context.Context, id int64, agentVersion, xrayVersion, xrayMode, capsJSON string, configVersion int64, lastSeen time.Time) error
	AddServerTraffic(ctx context.Context, id int64, upDelta, downDelta int64) error
	IncrementConfigVersion(ctx context.Context, id int64) (int64, error)
	EnsureFullConfigVersion(ctx context.Context, serverID int64, configHash string) (version int64, changed bool, err error)
	NextDeltaConfigVersion(ctx context.Context, serverID int64) (baseVersion int64, nextVersion int64, err error)
}

// StatsReportDeduper persists processed (server_id, report_id) pairs for idempotent stats.report ingestion.
type StatsReportDeduper interface {
	ClaimStatsReport(ctx context.Context, serverID int64, reportID string, nowUnix int64) (duplicate bool, err error)
}

// StatsReportChecker performs a read-only check for an already-committed (server_id, report_id).
type StatsReportChecker interface {
	HasProcessedStatsReport(ctx context.Context, serverID int64, reportID string) (bool, error)
}

// StatsTxRunner executes claim, downstream callbacks, and server traffic updates inside
// ONE atomic SQLite write transaction (BEGIN IMMEDIATE write-first semantics).
type StatsTxRunner interface {
	RunInStatsTx(ctx context.Context, serverID int64, reportID string, nowUnix int64, fn func(txCtx context.Context) error) (alreadyProcessed bool, err error)
}

// EnsureSchema idempotently adds servers.last_config_hash and creates processed_stats_reports & dirty_sync_servers.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("agenthub: db is nil")
	}
	return ensureSchemaDBTX(ctx, db)
}

func ensureSchemaDBTX(ctx context.Context, q storage.DBTX) error {
	if _, err := q.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS processed_stats_reports (
			server_id    INTEGER NOT NULL,
			report_id    TEXT NOT NULL,
			processed_at INTEGER NOT NULL,
			PRIMARY KEY (server_id, report_id)
		);
		CREATE TABLE IF NOT EXISTS dirty_sync_servers (
			server_id  INTEGER NOT NULL,
			kind       TEXT NOT NULL,
			reason     TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (server_id, kind)
		);
		CREATE TABLE IF NOT EXISTS server_compiled_snapshots (
			server_id    INTEGER NOT NULL,
			version      INTEGER NOT NULL,
			config_hash  TEXT NOT NULL,
			snapshot_seq INTEGER NOT NULL DEFAULT 0,
			created_at   INTEGER NOT NULL,
			PRIMARY KEY (server_id, version)
		)`); err != nil {
		return fmt.Errorf("agenthub: create sync/dedup tables: %w", err)
	}
	rows, err := q.QueryContext(ctx, `PRAGMA table_info(servers)`)
	if err != nil {
		return err
	}
	hasTable := false
	hasLastHash := false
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
		hasTable = true
		if strings.EqualFold(strings.TrimSpace(name), "last_config_hash") {
			hasLastHash = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if hasTable && !hasLastHash {
		if _, err := q.ExecContext(ctx, `ALTER TABLE servers ADD COLUMN last_config_hash TEXT NOT NULL DEFAULT ''`); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("agenthub: migrate servers.last_config_hash: %w", err)
			}
		}
	}
	return nil
}

// SQLServerStore implements ServerStore against the exact schema in docs/ARCHITECTURE.md section 2.2.
type SQLServerStore struct {
	db         *sql.DB
	schemaMu   sync.Mutex
	schemaOK   bool
	statsMu    sync.Mutex
	claimCount atomic.Uint64
}

// NewSQLServerStore creates a parameterized SQLite adapter using an existing *sql.DB handle.
func NewSQLServerStore(db *sql.DB) *SQLServerStore {
	return &SQLServerStore{db: db}
}

func (s *SQLServerStore) ensureSchema(ctx context.Context) error {
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaOK {
		return nil
	}
	if storage.TxFromContext(ctx) != nil {
		return ensureSchemaDBTX(ctx, storage.DBTXFromContext(ctx, s.db))
	}
	if err := ensureSchemaDBTX(ctx, s.db); err != nil {
		return err
	}
	s.schemaOK = true
	return nil
}

func isSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "database is locked") || strings.Contains(msg, "database table is locked")
}

const serverSelectCols = `id, name, host, agent_domain, backup_master_urls, group_id, role, comm_mode, xray_mode,
	token_hash, token_prefix, hmac_secret_enc, status, agent_version, xray_version, region,
	traffic_source, traffic_unit, traffic_direction, traffic_limit_bytes, traffic_used_up, traffic_used_down,
	reset_cycle, reset_day, last_reset_at, last_seen_at, config_version, last_config_hash, capabilities_json, metrics_json,
	sort_order, remark,
	ddns_enabled, ipv6_enabled, self_steal_enabled, hide_ip,
	expires_at, renewal_price, renewal_currency, renewal_cycle, traffic_calibrated_bytes,
	created_at, updated_at`

func (s *SQLServerStore) ListServerGroups(ctx context.Context) ([]ServerGroupRecord, error) {
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `SELECT id, name, description, sort_order, created_at, updated_at FROM server_groups ORDER BY sort_order ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ServerGroupRecord, 0)
	for rows.Next() {
		var g ServerGroupRecord
		if err := rows.Scan(&g.ID, &g.Name, &g.Description, &g.SortOrder, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *SQLServerStore) CreateServerGroup(ctx context.Context, g *ServerGroupRecord) error {
	now := time.Now().UTC()
	res, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx,
		`INSERT INTO server_groups (name, description, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		g.Name, g.Description, g.SortOrder, now, now,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return fmt.Errorf("%w: %s", ErrServerGroupNameConflict, g.Name)
		}
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	g.ID = id
	g.CreatedAt = now
	g.UpdatedAt = now
	return nil
}

func (s *SQLServerStore) UpdateServerGroup(ctx context.Context, g *ServerGroupRecord) error {
	now := time.Now().UTC()
	res, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx,
		`UPDATE server_groups SET name = ?, description = ?, sort_order = ?, updated_at = ? WHERE id = ?`,
		g.Name, g.Description, g.SortOrder, now, g.ID,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return fmt.Errorf("%w: %s", ErrServerGroupNameConflict, g.Name)
		}
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrServerGroupNotFound
	}
	g.UpdatedAt = now
	return nil
}

func (s *SQLServerStore) DeleteServerGroup(ctx context.Context, id int64) error {
	res, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `DELETE FROM server_groups WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrServerGroupNotFound
	}
	return nil
}

func parseNullableSQLiteTime(raw sql.NullString) *time.Time {
	if !raw.Valid || raw.String == "" {
		return nil
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, raw.String); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}

func formatNullableTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format("2006-01-02 15:04:05")
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func scanServer(row interface{ Scan(...any) error }) (*ServerRecord, error) {
	var rec ServerRecord
	var backupRaw string
	var groupID sql.NullInt64
	var lastReset, lastSeen sql.NullString
	var ddnsEnabled, ipv6Enabled, selfStealEnabled, hideIP int
	var expiresAt sql.NullString
	err := row.Scan(
		&rec.ID, &rec.Name, &rec.Host, &rec.AgentDomain, &backupRaw, &groupID,
		&rec.Role, &rec.CommMode, &rec.XrayMode,
		&rec.TokenHash, &rec.TokenPrefix, &rec.HMACSecretEnc,
		&rec.Status, &rec.AgentVersion, &rec.XrayVersion, &rec.Region,
		&rec.TrafficSource, &rec.TrafficUnit, &rec.TrafficDirection,
		&rec.TrafficLimitBytes, &rec.TrafficUsedUp, &rec.TrafficUsedDown,
		&rec.ResetCycle, &rec.ResetDay, &lastReset, &lastSeen,
		&rec.ConfigVersion, &rec.LastConfigHash, &rec.CapabilitiesJSON, &rec.MetricsJSON,
		&rec.SortOrder, &rec.Remark,
		&ddnsEnabled, &ipv6Enabled, &selfStealEnabled, &hideIP,
		&expiresAt, &rec.RenewalPrice, &rec.RenewalCurrency, &rec.RenewalCycle, &rec.TrafficCalibratedBytes,
		&rec.CreatedAt, &rec.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if backupRaw == "" {
		rec.BackupMasterURLs = []string{}
	} else if err := json.Unmarshal([]byte(backupRaw), &rec.BackupMasterURLs); err != nil {
		rec.BackupMasterURLs = []string{}
	}
	if groupID.Valid {
		v := groupID.Int64
		rec.GroupID = &v
	}
	rec.LastResetAt = parseNullableSQLiteTime(lastReset)
	rec.LastSeenAt = parseNullableSQLiteTime(lastSeen)
	rec.DDNSEnabled = ddnsEnabled != 0
	rec.IPv6Enabled = ipv6Enabled != 0
	rec.SelfStealEnabled = selfStealEnabled != 0
	rec.HideIP = hideIP != 0
	rec.ExpiresAt = parseNullableSQLiteTime(expiresAt)
	return &rec, nil
}

func (s *SQLServerStore) ListServers(ctx context.Context) ([]ServerRecord, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `SELECT `+serverSelectCols+` FROM servers ORDER BY sort_order ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ServerRecord, 0)
	for rows.Next() {
		rec, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

func (s *SQLServerStore) GetServerByID(ctx context.Context, id int64) (*ServerRecord, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	row := storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, `SELECT `+serverSelectCols+` FROM servers WHERE id = ?`, id)
	rec, err := scanServer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrServerNotFound
	}
	return rec, err
}

func (s *SQLServerStore) GetServerByTokenHash(ctx context.Context, tokenHash string) (*ServerRecord, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	row := storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, `SELECT `+serverSelectCols+` FROM servers WHERE token_hash = ?`, tokenHash)
	rec, err := scanServer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrServerNotFound
	}
	return rec, err
}

func normalizeServerDefaults(rec *ServerRecord) {
	if rec.Role == "" {
		rec.Role = RoleFull
	}
	if rec.CommMode == "" {
		rec.CommMode = CommWS
	}
	if rec.XrayMode == "" {
		rec.XrayMode = XrayEmbedded
	}
	if rec.Status == "" {
		rec.Status = StatusOffline
	}
	if rec.TrafficSource == "" {
		rec.TrafficSource = "xray"
	}
	if rec.TrafficUnit != 1000 && rec.TrafficUnit != 1024 {
		rec.TrafficUnit = 1024
	}
	if rec.TrafficDirection == "" {
		rec.TrafficDirection = "both"
	}
	if rec.ResetCycle == "" {
		rec.ResetCycle = "monthly"
	}
	if rec.ResetDay <= 0 {
		rec.ResetDay = 1
	}
	if rec.CapabilitiesJSON == "" {
		rec.CapabilitiesJSON = "{}"
	}
	if rec.MetricsJSON == "" {
		rec.MetricsJSON = "{}"
	}
	if rec.RenewalCurrency == "" {
		rec.RenewalCurrency = "CNY"
	}
	if rec.RenewalCycle == "" {
		rec.RenewalCycle = "monthly"
	}
	if rec.RenewalPrice < 0 {
		rec.RenewalPrice = 0
	}
	if rec.TrafficCalibratedBytes < 0 {
		rec.TrafficCalibratedBytes = 0
	}
	if rec.BackupMasterURLs == nil {
		rec.BackupMasterURLs = []string{}
	}
}

func (s *SQLServerStore) CreateServer(ctx context.Context, rec *ServerRecord) error {
	normalizeServerDefaults(rec)
	backupJSON, err := json.Marshal(rec.BackupMasterURLs)
	if err != nil {
		return fmt.Errorf("marshal backup_master_urls: %w", err)
	}
	now := time.Now().UTC()
	var groupID sql.NullInt64
	if rec.GroupID != nil {
		groupID = sql.NullInt64{Int64: *rec.GroupID, Valid: true}
	}
	res, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `INSERT INTO servers (
		name, host, agent_domain, backup_master_urls, group_id, role, comm_mode, xray_mode,
		token_hash, token_prefix, hmac_secret_enc, status, agent_version, xray_version, region,
		traffic_source, traffic_unit, traffic_direction, traffic_limit_bytes, traffic_used_up, traffic_used_down,
		reset_cycle, reset_day, config_version, capabilities_json, metrics_json, sort_order, remark,
		ddns_enabled, ipv6_enabled, self_steal_enabled, hide_ip,
		expires_at, renewal_price, renewal_currency, renewal_cycle, traffic_calibrated_bytes,
		created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Name, rec.Host, rec.AgentDomain, string(backupJSON), groupID, rec.Role, rec.CommMode, rec.XrayMode,
		rec.TokenHash, rec.TokenPrefix, rec.HMACSecretEnc, rec.Status, rec.AgentVersion, rec.XrayVersion, rec.Region,
		rec.TrafficSource, rec.TrafficUnit, rec.TrafficDirection, rec.TrafficLimitBytes, rec.TrafficUsedUp, rec.TrafficUsedDown,
		rec.ResetCycle, rec.ResetDay, rec.ConfigVersion, rec.CapabilitiesJSON, rec.MetricsJSON, rec.SortOrder, rec.Remark,
		boolToInt(rec.DDNSEnabled), boolToInt(rec.IPv6Enabled), boolToInt(rec.SelfStealEnabled), boolToInt(rec.HideIP),
		formatNullableTime(rec.ExpiresAt), rec.RenewalPrice, rec.RenewalCurrency, rec.RenewalCycle, rec.TrafficCalibratedBytes,
		now, now,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	rec.ID = id
	rec.CreatedAt = now
	rec.UpdatedAt = now
	return nil
}

func (s *SQLServerStore) UpdateServer(ctx context.Context, rec *ServerRecord) error {
	normalizeServerDefaults(rec)
	backupJSON, err := json.Marshal(rec.BackupMasterURLs)
	if err != nil {
		return fmt.Errorf("marshal backup_master_urls: %w", err)
	}
	now := time.Now().UTC()
	var groupID sql.NullInt64
	if rec.GroupID != nil {
		groupID = sql.NullInt64{Int64: *rec.GroupID, Valid: true}
	}
	var (
		q     storage.DBTX = storage.DBTXFromContext(ctx, s.db)
		txCtx              = ctx
		tx    *sql.Tx
		ownTx bool
	)
	if storage.TxFromContext(ctx) == nil {
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		q = tx
		txCtx = storage.WithTx(ctx, tx)
		ownTx = true
	}
	var prevRole, prevXrayMode string
	if err := q.QueryRowContext(txCtx, `SELECT role, xray_mode FROM servers WHERE id = ?`, rec.ID).Scan(&prevRole, &prevXrayMode); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrServerNotFound
		}
		return err
	}
	res, err := q.ExecContext(txCtx, `UPDATE servers SET
		name = ?, host = ?, agent_domain = ?, backup_master_urls = ?, group_id = ?, role = ?, comm_mode = ?, xray_mode = ?,
		region = ?, traffic_source = ?, traffic_unit = ?, traffic_direction = ?, traffic_limit_bytes = ?,
		reset_cycle = ?, reset_day = ?, sort_order = ?, remark = ?,
		ddns_enabled = ?, ipv6_enabled = ?, self_steal_enabled = ?, hide_ip = ?,
		expires_at = ?, renewal_price = ?, renewal_currency = ?, renewal_cycle = ?, traffic_calibrated_bytes = ?,
		updated_at = ?
		WHERE id = ?`,
		rec.Name, rec.Host, rec.AgentDomain, string(backupJSON), groupID, rec.Role, rec.CommMode, rec.XrayMode,
		rec.Region, rec.TrafficSource, rec.TrafficUnit, rec.TrafficDirection, rec.TrafficLimitBytes,
		rec.ResetCycle, rec.ResetDay, rec.SortOrder, rec.Remark,
		boolToInt(rec.DDNSEnabled), boolToInt(rec.IPv6Enabled), boolToInt(rec.SelfStealEnabled), boolToInt(rec.HideIP),
		formatNullableTime(rec.ExpiresAt), rec.RenewalPrice, rec.RenewalCurrency, rec.RenewalCycle, rec.TrafficCalibratedBytes,
		now, rec.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrServerNotFound
	}
	wasCapable := storage.ServerSupportsXray(prevRole, prevXrayMode)
	nowCapable := storage.ServerSupportsXray(rec.Role, rec.XrayMode)
	reason := storage.ServerXrayTransitionReason(rec.Role, rec.XrayMode, nowCapable)
	if err := storage.TransitionServerXrayStateTx(txCtx, q, rec.ID, false, wasCapable, nowCapable, reason); err != nil {
		return err
	}
	if ownTx {
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	rec.UpdatedAt = now
	return nil
}

func (s *SQLServerStore) DeleteServer(ctx context.Context, id int64) error {
	if err := s.ensureSchema(ctx); err != nil {
		return err
	}
	var (
		q     storage.DBTX = storage.DBTXFromContext(ctx, s.db)
		txCtx              = ctx
		tx    *sql.Tx
		ownTx bool
		err   error
	)
	if storage.TxFromContext(ctx) == nil {
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		q = tx
		txCtx = storage.WithTx(ctx, tx)
		ownTx = true
	}
	res, err := q.ExecContext(txCtx, `DELETE FROM servers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrServerNotFound
	}
	if err := storage.TransitionServerXrayStateTx(txCtx, q, id, true, true, false, "server_deleted"); err != nil {
		return err
	}
	if ownTx {
		return tx.Commit()
	}
	return nil
}

func (s *SQLServerStore) RotateServerCredentials(ctx context.Context, id int64, tokenHash, tokenPrefix, hmacSecretEnc string) error {
	res, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx,
		`UPDATE servers SET token_hash = ?, token_prefix = ?, hmac_secret_enc = ?, updated_at = ? WHERE id = ?`,
		tokenHash, tokenPrefix, hmacSecretEnc, time.Now().UTC(), id,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrServerNotFound
	}
	return nil
}

func (s *SQLServerStore) UpdateServerStatus(ctx context.Context, id int64, status string, lastSeen time.Time) error {
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx,
		`UPDATE servers SET status = ?, last_seen_at = ?, updated_at = ? WHERE id = ?`,
		status, lastSeen.UTC(), time.Now().UTC(), id,
	)
	return err
}

func (s *SQLServerStore) TouchServerPresence(ctx context.Context, id int64, agentVersion, xrayVersion, xrayMode string, lastSeen time.Time) error {
	now := time.Now().UTC()
	agentVersion = strings.TrimSpace(agentVersion)
	xrayVersion = strings.TrimSpace(xrayVersion)
	xrayMode = normalizeReportedXrayMode(xrayMode)
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx,
		`UPDATE servers SET
			status = ?,
			agent_version = CASE WHEN ? != '' THEN ? ELSE agent_version END,
			xray_version = CASE WHEN ? != '' THEN ? ELSE xray_version END,
			xray_mode = CASE WHEN xray_mode = 'disabled' OR role IN ('monitor_only', 'lite_landing') THEN xray_mode WHEN ? IN ('embedded', 'external') THEN ? ELSE xray_mode END,
			last_seen_at = ?,
			updated_at = ?
		WHERE id = ?`,
		StatusOnline,
		agentVersion, agentVersion,
		xrayVersion, xrayVersion,
		xrayMode, xrayMode,
		lastSeen.UTC(), now, id,
	)
	return err
}

func (s *SQLServerStore) UpdateServerHeartbeat(ctx context.Context, id int64, status, agentVersion, xrayVersion, xrayMode, metricsJSON string, configVersion int64, lastSeen time.Time) error {
	now := time.Now().UTC()
	agentVersion = strings.TrimSpace(agentVersion)
	xrayVersion = strings.TrimSpace(xrayVersion)
	xrayMode = normalizeReportedXrayMode(xrayMode)
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx,
		`UPDATE servers SET
			status = ?,
			agent_version = CASE WHEN ? != '' THEN ? ELSE agent_version END,
			xray_version = CASE WHEN ? != '' THEN ? ELSE xray_version END,
			xray_mode = CASE WHEN xray_mode = 'disabled' OR role IN ('monitor_only', 'lite_landing') THEN xray_mode WHEN ? IN ('embedded', 'external') THEN ? ELSE xray_mode END,
			metrics_json = ?,
			last_seen_at = ?,
			updated_at = ?
		WHERE id = ?`,
		status,
		agentVersion, agentVersion,
		xrayVersion, xrayVersion,
		xrayMode, xrayMode,
		metricsJSON, lastSeen.UTC(), now, id,
	)
	_ = configVersion
	return err
}

func (s *SQLServerStore) UpdateServerRegister(ctx context.Context, id int64, agentVersion, xrayVersion, xrayMode, capsJSON string, configVersion int64, lastSeen time.Time) error {
	now := time.Now().UTC()
	agentVersion = strings.TrimSpace(agentVersion)
	xrayVersion = strings.TrimSpace(xrayVersion)
	xrayMode = normalizeReportedXrayMode(xrayMode)
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx,
		`UPDATE servers SET
			status = ?,
			agent_version = CASE WHEN ? != '' THEN ? ELSE agent_version END,
			xray_version = CASE WHEN ? != '' THEN ? ELSE xray_version END,
			xray_mode = CASE WHEN xray_mode = 'disabled' OR role IN ('monitor_only', 'lite_landing') THEN xray_mode WHEN ? IN ('embedded', 'external') THEN ? ELSE xray_mode END,
			capabilities_json = ?,
			last_seen_at = ?,
			updated_at = ?
		WHERE id = ?`,
		StatusOnline,
		agentVersion, agentVersion,
		xrayVersion, xrayVersion,
		xrayMode, xrayMode,
		capsJSON, lastSeen.UTC(), now, id,
	)
	_ = configVersion
	return err
}

func (s *SQLServerStore) AddServerTraffic(ctx context.Context, id int64, upDelta, downDelta int64) error {
	if tx := storage.TxFromContext(ctx); tx != nil {
		return s.AddServerTrafficTx(ctx, tx, id, upDelta, downDelta)
	}
	return s.addServerTrafficExec(ctx, s.db, id, upDelta, downDelta)
}

// AddServerTrafficTx increments server traffic counters inside the provided transaction.
func (s *SQLServerStore) AddServerTrafficTx(ctx context.Context, tx *sql.Tx, id int64, upDelta, downDelta int64) error {
	if tx == nil {
		return s.addServerTrafficExec(ctx, s.db, id, upDelta, downDelta)
	}
	return s.addServerTrafficExec(ctx, tx, id, upDelta, downDelta)
}

func (s *SQLServerStore) addServerTrafficExec(ctx context.Context, q storage.DBTX, id int64, upDelta, downDelta int64) error {
	if upDelta < 0 {
		upDelta = 0
	}
	if downDelta < 0 {
		downDelta = 0
	}
	_, err := q.ExecContext(ctx,
		`UPDATE servers SET traffic_used_up = traffic_used_up + ?, traffic_used_down = traffic_used_down + ?, updated_at = ? WHERE id = ?`,
		upDelta, downDelta, time.Now().UTC(), id,
	)
	return err
}

func (s *SQLServerStore) IncrementConfigVersion(ctx context.Context, id int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE servers SET config_version = config_version + 1, updated_at = ? WHERE id = ?`, time.Now().UTC(), id); err != nil {
		return 0, err
	}
	var ver int64
	if err := tx.QueryRowContext(ctx, `SELECT config_version FROM servers WHERE id = ?`, id).Scan(&ver); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrServerNotFound
		}
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return ver, nil
}

// EnsureFullConfigVersion returns the persistent per-server revision for a full config hash.
// If configHash matches servers.last_config_hash and config_version > 0, it returns (current, false, nil).
// Otherwise it atomically increments config_version and persists last_config_hash.
func (s *SQLServerStore) EnsureFullConfigVersion(ctx context.Context, serverID int64, configHash string) (int64, bool, error) {
	return s.EnsureFullConfigVersionWithSnapshot(ctx, serverID, configHash, 0)
}

const maxCompiledSnapshotsPerServer = 64

// EnsureFullConfigVersionWithSnapshot atomically maintains servers.config_version / last_config_hash
// and persists (server_id, version, config_hash, snapshot_seq) into server_compiled_snapshots so
// Pull/HTTP/WS full config ACKs survive master restarts. When configHash matches last_config_hash,
// it refreshes snapshot_seq = MAX(snapshot_seq, ?) without bumping config_version.
func (s *SQLServerStore) EnsureFullConfigVersionWithSnapshot(ctx context.Context, serverID int64, configHash string, snapshotSeq int64) (int64, bool, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return 0, false, err
	}
	hash := strings.TrimSpace(configHash)
	now := time.Now().UTC()
	nowNano := now.UnixNano()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	var (
		ver      int64
		lastHash string
	)
	if err := tx.QueryRowContext(ctx, `SELECT config_version, last_config_hash FROM servers WHERE id = ?`, serverID).Scan(&ver, &lastHash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, ErrServerNotFound
		}
		return 0, false, err
	}
	changed := true
	targetVer := ver + 1
	if hash != "" && hash == lastHash && ver > 0 {
		changed = false
		targetVer = ver
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET config_version = ?, last_config_hash = ?, updated_at = ? WHERE id = ?`,
			targetVer, hash, now, serverID); err != nil {
			return 0, false, err
		}
	}
	if hash != "" && targetVer > 0 {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO server_compiled_snapshots (server_id, version, config_hash, snapshot_seq, created_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(server_id, version) DO UPDATE SET
				config_hash = excluded.config_hash,
				snapshot_seq = CASE
					WHEN excluded.snapshot_seq > server_compiled_snapshots.snapshot_seq THEN excluded.snapshot_seq
					ELSE server_compiled_snapshots.snapshot_seq
				END,
				created_at = excluded.created_at`,
			serverID, targetVer, hash, snapshotSeq, nowNano); err != nil {
			return 0, false, err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM server_compiled_snapshots
			WHERE server_id = ? AND version NOT IN (
				SELECT version FROM server_compiled_snapshots
				WHERE server_id = ?
				ORDER BY version DESC
				LIMIT ?
			)`, serverID, serverID, maxCompiledSnapshotsPerServer); err != nil {
			return 0, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return targetVer, changed, nil
}

// LookupCompiledSnapshot reads persisted compiled full config metadata for (serverID, version).
func (s *SQLServerStore) LookupCompiledSnapshot(ctx context.Context, serverID, version int64) (configHash string, snapshotSeq int64, found bool, err error) {
	if serverID <= 0 || version <= 0 {
		return "", 0, false, nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return "", 0, false, err
	}
	err = storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, `
		SELECT config_hash, snapshot_seq
		FROM server_compiled_snapshots
		WHERE server_id = ? AND version = ?`, serverID, version).Scan(&configHash, &snapshotSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return strings.TrimSpace(configHash), snapshotSeq, true, nil
}

// NextDeltaConfigVersion atomically allocates the next delta revision in the same persistent
// per-server monotonic sequence as EnsureFullConfigVersion, clearing last_config_hash so a
// subsequent full compile cannot be suppressed by a stale pre-delta hash.
func (s *SQLServerStore) NextDeltaConfigVersion(ctx context.Context, serverID int64) (int64, int64, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return 0, 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	var base int64
	if err := tx.QueryRowContext(ctx, `SELECT config_version FROM servers WHERE id = ?`, serverID).Scan(&base); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, 0, ErrServerNotFound
		}
		return 0, 0, err
	}
	next := base + 1
	if _, err := tx.ExecContext(ctx, `UPDATE servers SET config_version = ?, last_config_hash = '', updated_at = ? WHERE id = ?`,
		next, time.Now().UTC(), serverID); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return base, next, nil
}

// HasProcessedStatsReport checks read-only whether (server_id, report_id) was already committed.
func (s *SQLServerStore) HasProcessedStatsReport(ctx context.Context, serverID int64, reportID string) (bool, error) {
	id := strings.TrimSpace(reportID)
	if id == "" {
		return false, nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return false, err
	}
	var one int
	err := storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx,
		`SELECT 1 FROM processed_stats_reports WHERE server_id = ? AND report_id = ? LIMIT 1`,
		serverID, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ClaimStatsReportTx atomically claims (server_id, report_id) inside tx.
// Returns newlyClaimed=true if this call inserted the claim row, or false if it was already claimed (or reportID is empty).
func (s *SQLServerStore) ClaimStatsReportTx(ctx context.Context, tx *sql.Tx, serverID int64, reportID string, nowUnix int64) (newlyClaimed bool, err error) {
	id := strings.TrimSpace(reportID)
	if id == "" {
		return false, nil
	}
	if tx == nil {
		return s.claimStatsReportExec(ctx, s.db, serverID, id, nowUnix)
	}
	return s.claimStatsReportExec(ctx, tx, serverID, id, nowUnix)
}

func (s *SQLServerStore) claimStatsReportExec(ctx context.Context, q storage.DBTX, serverID int64, id string, nowUnix int64) (bool, error) {
	if nowUnix <= 0 {
		nowUnix = time.Now().UTC().Unix()
	}
	res, err := q.ExecContext(ctx,
		`INSERT OR IGNORE INTO processed_stats_reports (server_id, report_id, processed_at) VALUES (?, ?, ?)`,
		serverID, id, nowUnix)
	if err != nil {
		return false, err
	}
	aff, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if aff == 0 {
		return false, nil
	}
	if s.claimCount.Add(1)%100 == 0 {
		_, _ = q.ExecContext(ctx,
			`DELETE FROM processed_stats_reports WHERE processed_at < ?`,
			nowUnix-statsReportRetentionSec)
	}
	return true, nil
}

// ClaimStatsReport atomically claims (server_id, report_id) for idempotent ingestion.
// Returns duplicate=true if the report_id was already processed for serverID.
func (s *SQLServerStore) ClaimStatsReport(ctx context.Context, serverID int64, reportID string, nowUnix int64) (bool, error) {
	id := strings.TrimSpace(reportID)
	if id == "" {
		return false, nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return false, err
	}
	if tx := storage.TxFromContext(ctx); tx != nil {
		newlyClaimed, err := s.ClaimStatsReportTx(ctx, tx, serverID, id, nowUnix)
		if err != nil {
			return false, err
		}
		return !newlyClaimed, nil
	}
	newlyClaimed, err := s.claimStatsReportExec(ctx, s.db, serverID, id, nowUnix)
	if err != nil {
		return false, err
	}
	return !newlyClaimed, nil
}

// DirtySyncServer represents a row in the durable dirty_sync_servers outbox table.
type DirtySyncServer struct {
	ServerID  int64  `json:"server_id"`
	Kind      string `json:"kind"`
	Reason    string `json:"reason"`
	UpdatedAt int64  `json:"updated_at"`
}

// MarkServerDirty records or bumps a durable dirty marker for (serverID, kind),
// reusing any ambient SQLite transaction stored in ctx.
func (s *SQLServerStore) MarkServerDirty(ctx context.Context, serverID int64, kind, reason string) error {
	trimmedKind := strings.TrimSpace(kind)
	if serverID <= 0 || trimmedKind == "" {
		return nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return err
	}
	nowNano := time.Now().UTC().UnixNano()
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `
		INSERT INTO dirty_sync_servers (server_id, kind, reason, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(server_id, kind) DO UPDATE SET
			reason = excluded.reason,
			updated_at = CASE
				WHEN excluded.updated_at > dirty_sync_servers.updated_at THEN excluded.updated_at
				ELSE dirty_sync_servers.updated_at + 1
			END`,
		serverID, trimmedKind, strings.TrimSpace(reason), nowNano)
	return err
}

// ListDirtyServers returns all pending dirty server outbox entries for kind (or all kinds if empty).
func (s *SQLServerStore) ListDirtyServers(ctx context.Context, kind string) ([]DirtySyncServer, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return nil, err
	}
	trimmedKind := strings.TrimSpace(kind)
	query := `SELECT server_id, kind, reason, updated_at FROM dirty_sync_servers`
	args := make([]any, 0, 1)
	if trimmedKind != "" {
		query += ` WHERE kind = ?`
		args = append(args, trimmedKind)
	}
	query += ` ORDER BY updated_at ASC, server_id ASC`
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DirtySyncServer, 0)
	for rows.Next() {
		var d DirtySyncServer
		if err := rows.Scan(&d.ServerID, &d.Kind, &d.Reason, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ClearServerDirty removes a dirty outbox row only if its updated_at has not advanced past maxUpdatedAt.
func (s *SQLServerStore) ClearServerDirty(ctx context.Context, serverID int64, kind string, maxUpdatedAt int64) error {
	trimmedKind := strings.TrimSpace(kind)
	if serverID <= 0 || trimmedKind == "" || maxUpdatedAt <= 0 {
		return nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return err
	}
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `
		DELETE FROM dirty_sync_servers
		WHERE server_id = ? AND kind = ? AND updated_at <= ?`,
		serverID, trimmedKind, maxUpdatedAt)
	return err
}

// RunInStatsTx serializes stats ingestion for this SQLite store, begins a write transaction
// with BEGIN IMMEDIATE semantics (write statement first via ClaimStatsReportTx or lock update),
// executes fn(txCtx) with the shared *sql.Tx and post-commit hook collector attached,
// rolls back atomically on any error, releases statsMu immediately after tx.Commit(),
// and runs post-commit hooks strictly outside statsMu.
func (s *SQLServerStore) RunInStatsTx(ctx context.Context, serverID int64, reportID string, nowUnix int64, fn func(txCtx context.Context) error) (bool, error) {
	if err := s.ensureSchema(ctx); err != nil {
		return false, err
	}
	s.statsMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.statsMu.Unlock()
		}
	}()

	runCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}

	var (
		tx  *sql.Tx
		err error
	)
	for attempt := 0; attempt < 8; attempt++ {
		tx, err = s.db.BeginTx(runCtx, nil)
		if err == nil {
			break
		}
		if !isSQLiteBusy(err) {
			return false, err
		}
		select {
		case <-runCtx.Done():
			return false, runCtx.Err()
		case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
		}
	}
	if err != nil {
		return false, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	trimmedID := strings.TrimSpace(reportID)
	if trimmedID != "" {
		newlyClaimed, cerr := s.ClaimStatsReportTx(runCtx, tx, serverID, trimmedID, nowUnix)
		if cerr != nil {
			return false, cerr
		}
		if !newlyClaimed {
			return true, nil
		}
	} else {
		// Acquire SQLite RESERVED write lock before any downstream SELECT reads.
		if _, lerr := tx.ExecContext(runCtx, `UPDATE servers SET updated_at = updated_at WHERE id = ?`, serverID); lerr != nil {
			return false, lerr
		}
	}

	hooks := storage.NewTxCommitHooks()
	txCtx := storage.WithTxCommitHooks(storage.WithTx(runCtx, tx), hooks)
	if fn != nil {
		if ferr := fn(txCtx); ferr != nil {
			return false, ferr
		}
	}
	if cerr := tx.Commit(); cerr != nil {
		return false, cerr
	}
	committed = true
	// R3-02: Release statsMu immediately after commit so post-commit hooks never hold statsMu.
	locked = false
	s.statsMu.Unlock()
	hooks.Run()
	return false, nil
}
