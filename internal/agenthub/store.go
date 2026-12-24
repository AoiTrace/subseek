package agenthub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var (
	ErrServerNotFound      = errors.New("server not found")
	ErrServerGroupNotFound = errors.New("server group not found")
)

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
	UpdateServerHeartbeat(ctx context.Context, id int64, status, xrayMode, metricsJSON string, configVersion int64, lastSeen time.Time) error
	UpdateServerRegister(ctx context.Context, id int64, agentVersion, xrayVersion, xrayMode, capsJSON string, configVersion int64, lastSeen time.Time) error
	AddServerTraffic(ctx context.Context, id int64, upDelta, downDelta int64) error
	IncrementConfigVersion(ctx context.Context, id int64) (int64, error)
}

// SQLServerStore implements ServerStore against the exact schema in docs/ARCHITECTURE.md section 2.2.
type SQLServerStore struct {
	db *sql.DB
}

// NewSQLServerStore creates a parameterized SQLite adapter using an existing *sql.DB handle.
func NewSQLServerStore(db *sql.DB) *SQLServerStore {
	return &SQLServerStore{db: db}
}

const serverSelectCols = `id, name, host, agent_domain, backup_master_urls, group_id, role, comm_mode, xray_mode,
	token_hash, token_prefix, hmac_secret_enc, status, agent_version, xray_version, region,
	traffic_source, traffic_unit, traffic_direction, traffic_limit_bytes, traffic_used_up, traffic_used_down,
	reset_cycle, reset_day, last_reset_at, last_seen_at, config_version, capabilities_json, metrics_json,
	sort_order, remark, created_at, updated_at`

func (s *SQLServerStore) ListServerGroups(ctx context.Context) ([]ServerGroupRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, description, sort_order, created_at, updated_at FROM server_groups ORDER BY sort_order ASC, id ASC`)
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
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO server_groups (name, description, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		g.Name, g.Description, g.SortOrder, now, now,
	)
	if err != nil {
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
	res, err := s.db.ExecContext(ctx,
		`UPDATE server_groups SET name = ?, description = ?, sort_order = ?, updated_at = ? WHERE id = ?`,
		g.Name, g.Description, g.SortOrder, now, g.ID,
	)
	if err != nil {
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
	res, err := s.db.ExecContext(ctx, `DELETE FROM server_groups WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrServerGroupNotFound
	}
	return nil
}

func scanServer(row interface{ Scan(...any) error }) (*ServerRecord, error) {
	var rec ServerRecord
	var backupRaw string
	var groupID sql.NullInt64
	var lastReset, lastSeen sql.NullTime
	err := row.Scan(
		&rec.ID, &rec.Name, &rec.Host, &rec.AgentDomain, &backupRaw, &groupID,
		&rec.Role, &rec.CommMode, &rec.XrayMode,
		&rec.TokenHash, &rec.TokenPrefix, &rec.HMACSecretEnc,
		&rec.Status, &rec.AgentVersion, &rec.XrayVersion, &rec.Region,
		&rec.TrafficSource, &rec.TrafficUnit, &rec.TrafficDirection,
		&rec.TrafficLimitBytes, &rec.TrafficUsedUp, &rec.TrafficUsedDown,
		&rec.ResetCycle, &rec.ResetDay, &lastReset, &lastSeen,
		&rec.ConfigVersion, &rec.CapabilitiesJSON, &rec.MetricsJSON,
		&rec.SortOrder, &rec.Remark, &rec.CreatedAt, &rec.UpdatedAt,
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
	if lastReset.Valid {
		t := lastReset.Time
		rec.LastResetAt = &t
	}
	if lastSeen.Valid {
		t := lastSeen.Time
		rec.LastSeenAt = &t
	}
	return &rec, nil
}

func (s *SQLServerStore) ListServers(ctx context.Context) ([]ServerRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+serverSelectCols+` FROM servers ORDER BY sort_order ASC, id ASC`)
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
	row := s.db.QueryRowContext(ctx, `SELECT `+serverSelectCols+` FROM servers WHERE id = ?`, id)
	rec, err := scanServer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrServerNotFound
	}
	return rec, err
}

func (s *SQLServerStore) GetServerByTokenHash(ctx context.Context, tokenHash string) (*ServerRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+serverSelectCols+` FROM servers WHERE token_hash = ?`, tokenHash)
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
	res, err := s.db.ExecContext(ctx, `INSERT INTO servers (
		name, host, agent_domain, backup_master_urls, group_id, role, comm_mode, xray_mode,
		token_hash, token_prefix, hmac_secret_enc, status, agent_version, xray_version, region,
		traffic_source, traffic_unit, traffic_direction, traffic_limit_bytes, traffic_used_up, traffic_used_down,
		reset_cycle, reset_day, config_version, capabilities_json, metrics_json, sort_order, remark, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Name, rec.Host, rec.AgentDomain, string(backupJSON), groupID, rec.Role, rec.CommMode, rec.XrayMode,
		rec.TokenHash, rec.TokenPrefix, rec.HMACSecretEnc, rec.Status, rec.AgentVersion, rec.XrayVersion, rec.Region,
		rec.TrafficSource, rec.TrafficUnit, rec.TrafficDirection, rec.TrafficLimitBytes, rec.TrafficUsedUp, rec.TrafficUsedDown,
		rec.ResetCycle, rec.ResetDay, rec.ConfigVersion, rec.CapabilitiesJSON, rec.MetricsJSON, rec.SortOrder, rec.Remark, now, now,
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
	res, err := s.db.ExecContext(ctx, `UPDATE servers SET
		name = ?, host = ?, agent_domain = ?, backup_master_urls = ?, group_id = ?, role = ?, comm_mode = ?, xray_mode = ?,
		region = ?, traffic_source = ?, traffic_unit = ?, traffic_direction = ?, traffic_limit_bytes = ?,
		reset_cycle = ?, reset_day = ?, sort_order = ?, remark = ?, updated_at = ?
		WHERE id = ?`,
		rec.Name, rec.Host, rec.AgentDomain, string(backupJSON), groupID, rec.Role, rec.CommMode, rec.XrayMode,
		rec.Region, rec.TrafficSource, rec.TrafficUnit, rec.TrafficDirection, rec.TrafficLimitBytes,
		rec.ResetCycle, rec.ResetDay, rec.SortOrder, rec.Remark, now, rec.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrServerNotFound
	}
	rec.UpdatedAt = now
	return nil
}

func (s *SQLServerStore) DeleteServer(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrServerNotFound
	}
	return nil
}

func (s *SQLServerStore) RotateServerCredentials(ctx context.Context, id int64, tokenHash, tokenPrefix, hmacSecretEnc string) error {
	res, err := s.db.ExecContext(ctx,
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
	_, err := s.db.ExecContext(ctx,
		`UPDATE servers SET status = ?, last_seen_at = ?, updated_at = ? WHERE id = ?`,
		status, lastSeen.UTC(), time.Now().UTC(), id,
	)
	return err
}

func (s *SQLServerStore) UpdateServerHeartbeat(ctx context.Context, id int64, status, xrayMode, metricsJSON string, configVersion int64, lastSeen time.Time) error {
	now := time.Now().UTC()
	if xrayMode != "" {
		_, err := s.db.ExecContext(ctx,
			`UPDATE servers SET status = ?, xray_mode = ?, metrics_json = ?, last_seen_at = ?, updated_at = ? WHERE id = ?`,
			status, xrayMode, metricsJSON, lastSeen.UTC(), now, id,
		)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE servers SET status = ?, metrics_json = ?, last_seen_at = ?, updated_at = ? WHERE id = ?`,
		status, metricsJSON, lastSeen.UTC(), now, id,
	)
	_ = configVersion
	return err
}

func (s *SQLServerStore) UpdateServerRegister(ctx context.Context, id int64, agentVersion, xrayVersion, xrayMode, capsJSON string, configVersion int64, lastSeen time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE servers SET status = ?, agent_version = ?, xray_version = ?, xray_mode = ?, capabilities_json = ?, last_seen_at = ?, updated_at = ? WHERE id = ?`,
		StatusOnline, agentVersion, xrayVersion, xrayMode, capsJSON, lastSeen.UTC(), time.Now().UTC(), id,
	)
	_ = configVersion
	return err
}

func (s *SQLServerStore) AddServerTraffic(ctx context.Context, id int64, upDelta, downDelta int64) error {
	if upDelta < 0 {
		upDelta = 0
	}
	if downDelta < 0 {
		downDelta = 0
	}
	_, err := s.db.ExecContext(ctx,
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
