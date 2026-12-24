package probe

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const sqliteTimeLayout = "2006-01-02 15:04:05"

var sqliteTimeParseLayouts = []string{
	sqliteTimeLayout,
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05",
	"2006-01-02",
}

func formatSQLiteTime(t time.Time) string {
	return t.UTC().Format(sqliteTimeLayout)
}

func formatNullableSQLiteTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return formatSQLiteTime(*t)
}

func parseSQLiteTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range sqliteTimeParseLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func parseSQLiteTimePtr(raw sql.NullString) *time.Time {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	t := parseSQLiteTime(raw.String)
	if t.IsZero() {
		return nil
	}
	return &t
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// Store provides 100% parameterized SQLite persistence for internal/probe.
type Store struct {
	db *sql.DB
}

// NewStore wraps an existing *sql.DB.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// GetSettings loads singleton probe portal settings.
func (s *Store) GetSettings(ctx context.Context) (PortalSettings, error) {
	var (
		st            PortalSettings
		enabled       int
		disguise      int
		reqToken      int
		globeEnabled  int
		gfwAuto       int
		schedEnabled  int
		updatedAtRaw  string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT enabled, disguise_mode, require_token_for_api,
		       probe_token_hash, probe_token_prefix, site_title, globe_enabled,
		       ping_alert_loss_pct, ping_alert_p95_ms, ping_alert_jitter_ms,
		       gfw_consensus_min_sources, gfw_auto_announce,
		       schedule_enabled, schedule_interval_sec, updated_at
		FROM probe_portal_settings WHERE id = 1
	`).Scan(
		&enabled, &disguise, &reqToken,
		&st.ProbeTokenHash, &st.ProbeTokenPrefix, &st.SiteTitle, &globeEnabled,
		&st.PingAlertLossPct, &st.PingAlertP95Ms, &st.PingAlertJitterMs,
		&st.GFWConsensusMinSources, &gfwAuto,
		&schedEnabled, &st.ScheduleIntervalSec, &updatedAtRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PortalSettings{
				Enabled:                true,
				RequireTokenForAPI:     true,
				SiteTitle:              DefaultSiteTitle,
				GlobeEnabled:           true,
				PingAlertLossPct:       DefaultPingAlertLossPct,
				PingAlertP95Ms:         DefaultPingAlertP95Ms,
				PingAlertJitterMs:      DefaultPingAlertJitterMs,
				GFWConsensusMinSources: DefaultGFWMinSources,
				GFWAutoAnnounce:        true,
				ScheduleEnabled:        false,
				ScheduleIntervalSec:    DefaultScheduleIntervalSec,
			}, nil
		}
		return PortalSettings{}, fmt.Errorf("get probe settings: %w", err)
	}
	st.Enabled = enabled != 0
	st.DisguiseMode = disguise != 0
	st.RequireTokenForAPI = reqToken != 0
	st.HasToken = st.ProbeTokenHash != ""
	st.GlobeEnabled = globeEnabled != 0
	st.GFWAutoAnnounce = gfwAuto != 0
	st.ScheduleEnabled = schedEnabled != 0
	st.UpdatedAt = parseSQLiteTime(updatedAtRaw)
	if st.SiteTitle == "" {
		st.SiteTitle = DefaultSiteTitle
	}
	if st.GFWConsensusMinSources < 1 {
		st.GFWConsensusMinSources = DefaultGFWMinSources
	}
	if st.ScheduleIntervalSec < MinScheduleIntervalSec {
		st.ScheduleIntervalSec = DefaultScheduleIntervalSec
	}
	return st, nil
}

// UpdateSettings saves validated portal settings (preserving token hash/prefix).
func (s *Store) UpdateSettings(ctx context.Context, st PortalSettings, now time.Time) (PortalSettings, error) {
	if st.SiteTitle = strings.TrimSpace(st.SiteTitle); st.SiteTitle == "" {
		st.SiteTitle = DefaultSiteTitle
	}
	if st.GFWConsensusMinSources < 1 {
		st.GFWConsensusMinSources = 1
	}
	if st.GFWConsensusMinSources > 20 {
		st.GFWConsensusMinSources = 20
	}
	if st.ScheduleIntervalSec < MinScheduleIntervalSec {
		st.ScheduleIntervalSec = MinScheduleIntervalSec
	}
	if st.ScheduleIntervalSec > MaxScheduleIntervalSec {
		st.ScheduleIntervalSec = MaxScheduleIntervalSec
	}
	if st.PingAlertLossPct < 0 {
		st.PingAlertLossPct = 0
	}
	if st.PingAlertLossPct > 100 {
		st.PingAlertLossPct = 100
	}
	if st.PingAlertP95Ms < 0 {
		st.PingAlertP95Ms = 0
	}
	if st.PingAlertJitterMs < 0 {
		st.PingAlertJitterMs = 0
	}
	ts := formatSQLiteTime(now)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO probe_portal_settings (
			id, enabled, disguise_mode, require_token_for_api,
			site_title, globe_enabled,
			ping_alert_loss_pct, ping_alert_p95_ms, ping_alert_jitter_ms,
			gfw_consensus_min_sources, gfw_auto_announce,
			schedule_enabled, schedule_interval_sec, updated_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			disguise_mode = excluded.disguise_mode,
			require_token_for_api = excluded.require_token_for_api,
			site_title = excluded.site_title,
			globe_enabled = excluded.globe_enabled,
			ping_alert_loss_pct = excluded.ping_alert_loss_pct,
			ping_alert_p95_ms = excluded.ping_alert_p95_ms,
			ping_alert_jitter_ms = excluded.ping_alert_jitter_ms,
			gfw_consensus_min_sources = excluded.gfw_consensus_min_sources,
			gfw_auto_announce = excluded.gfw_auto_announce,
			schedule_enabled = excluded.schedule_enabled,
			schedule_interval_sec = excluded.schedule_interval_sec,
			updated_at = excluded.updated_at
	`,
		boolToInt(st.Enabled),
		boolToInt(st.DisguiseMode),
		boolToInt(st.RequireTokenForAPI),
		st.SiteTitle,
		boolToInt(st.GlobeEnabled),
		st.PingAlertLossPct,
		st.PingAlertP95Ms,
		st.PingAlertJitterMs,
		st.GFWConsensusMinSources,
		boolToInt(st.GFWAutoAnnounce),
		boolToInt(st.ScheduleEnabled),
		st.ScheduleIntervalSec,
		ts,
	)
	if err != nil {
		return PortalSettings{}, fmt.Errorf("update probe settings: %w", err)
	}
	return s.GetSettings(ctx)
}

// SaveTokenHash updates the stored SHA-256 token hash and display prefix.
func (s *Store) SaveTokenHash(ctx context.Context, hash, prefix string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE probe_portal_settings
		SET probe_token_hash = ?, probe_token_prefix = ?, updated_at = ?
		WHERE id = 1
	`, hash, prefix, formatSQLiteTime(now))
	if err != nil {
		return fmt.Errorf("save probe token hash: %w", err)
	}
	return nil
}

// InsertServerSample appends one telemetry time-series sample.
func (s *Store) InsertServerSample(ctx context.Context, rec ServerSampleRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO probe_server_samples (
			server_id, sampled_at, cpu_pct, mem_pct, disk_pct, load1,
			net_rx_bps, net_tx_bps, used_bytes, limit_bytes
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		rec.ServerID, formatSQLiteTime(rec.SampledAt),
		clampPct(rec.CPUPct), clampPct(rec.MemPct), clampPct(rec.DiskPct),
		rec.Load1, rec.NetRxBps, rec.NetTxBps, rec.UsedBytes, rec.LimitBytes,
	)
	return err
}

// ListServerSamples returns samples for one server (or all servers when serverID==0) since cutoff.
func (s *Store) ListServerSamples(ctx context.Context, serverID int64, since time.Time, limit int) ([]ServerSampleRecord, error) {
	if limit <= 0 || limit > 5000 {
		limit = 2000
	}
	var (
		rows *sql.Rows
		err  error
	)
	if serverID > 0 {
		rows, err = s.db.QueryContext(ctx, `
			SELECT server_id, sampled_at, cpu_pct, mem_pct, disk_pct, load1,
			       net_rx_bps, net_tx_bps, used_bytes, limit_bytes
			FROM probe_server_samples
			WHERE server_id = ? AND sampled_at >= ?
			ORDER BY sampled_at ASC
			LIMIT ?
		`, serverID, formatSQLiteTime(since), limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT server_id, sampled_at, cpu_pct, mem_pct, disk_pct, load1,
			       net_rx_bps, net_tx_bps, used_bytes, limit_bytes
			FROM probe_server_samples
			WHERE sampled_at >= ?
			ORDER BY server_id ASC, sampled_at ASC
			LIMIT ?
		`, formatSQLiteTime(since), limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ServerSampleRecord
	for rows.Next() {
		var (
			r  ServerSampleRecord
			ts string
		)
		if err := rows.Scan(
			&r.ServerID, &ts, &r.CPUPct, &r.MemPct, &r.DiskPct, &r.Load1,
			&r.NetRxBps, &r.NetTxBps, &r.UsedBytes, &r.LimitBytes,
		); err != nil {
			return nil, err
		}
		r.SampledAt = parseSQLiteTime(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// InsertCNPings inserts a batch of CN ping records inside a transaction.
func (s *Store) InsertCNPings(ctx context.Context, serverID int64, items []CNPingResult, checkedAt time.Time) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO probe_cn_pings (
			server_id, target_id, province, carrier,
			min_ms, avg_ms, p50_ms, p95_ms, jitter_ms, loss_pct, checked_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	ts := formatSQLiteTime(checkedAt)
	for _, it := range items {
		targetID := strings.TrimSpace(it.ID)
		if targetID == "" {
			continue
		}
		carrier := strings.ToUpper(strings.TrimSpace(it.Carrier))
		if _, err := stmt.ExecContext(
			ctx, serverID, targetID, strings.TrimSpace(it.Province), carrier,
			it.MinMs, it.AvgMs, it.P50Ms, it.P95Ms, it.JitterMs, it.LossPct, ts,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListCNPings returns ping history since cutoff (serverID==0 means all servers).
func (s *Store) ListCNPings(ctx context.Context, serverID int64, since time.Time, limit int) ([]CNPingRecord, error) {
	if limit <= 0 || limit > 10000 {
		limit = 5000
	}
	var (
		rows *sql.Rows
		err  error
	)
	if serverID > 0 {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, server_id, target_id, province, carrier,
			       min_ms, avg_ms, p50_ms, p95_ms, jitter_ms, loss_pct, checked_at
			FROM probe_cn_pings
			WHERE server_id = ? AND checked_at >= ?
			ORDER BY checked_at ASC
			LIMIT ?
		`, serverID, formatSQLiteTime(since), limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, server_id, target_id, province, carrier,
			       min_ms, avg_ms, p50_ms, p95_ms, jitter_ms, loss_pct, checked_at
			FROM probe_cn_pings
			WHERE checked_at >= ?
			ORDER BY checked_at DESC
			LIMIT ?
		`, formatSQLiteTime(since), limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CNPingRecord
	for rows.Next() {
		var (
			r  CNPingRecord
			ts string
		)
		if err := rows.Scan(
			&r.ID, &r.ServerID, &r.TargetID, &r.Province, &r.Carrier,
			&r.MinMs, &r.AvgMs, &r.P50Ms, &r.P95Ms, &r.JitterMs, &r.LossPct, &ts,
		); err != nil {
			return nil, err
		}
		r.CheckedAt = parseSQLiteTime(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListLatestCNPings returns the latest ping measurement for each (server_id, target_id).
func (s *Store) ListLatestCNPings(ctx context.Context) ([]CNPingRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.id, p.server_id, p.target_id, p.province, p.carrier,
		       p.min_ms, p.avg_ms, p.p50_ms, p.p95_ms, p.jitter_ms, p.loss_pct, p.checked_at
		FROM probe_cn_pings p
		INNER JOIN (
			SELECT server_id, target_id, MAX(id) AS max_id
			FROM probe_cn_pings
			GROUP BY server_id, target_id
		) latest ON p.id = latest.max_id
		ORDER BY p.server_id ASC, p.province ASC, p.carrier ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CNPingRecord
	for rows.Next() {
		var (
			r  CNPingRecord
			ts string
		)
		if err := rows.Scan(
			&r.ID, &r.ServerID, &r.TargetID, &r.Province, &r.Carrier,
			&r.MinMs, &r.AvgMs, &r.P50Ms, &r.P95Ms, &r.JitterMs, &r.LossPct, &ts,
		); err != nil {
			return nil, err
		}
		r.CheckedAt = parseSQLiteTime(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertReturnRoutes stores the latest ISP return route grades for a server.
func (s *Store) UpsertReturnRoutes(ctx context.Context, serverID int64, routes []ReturnRouteResult, checkedAt time.Time) error {
	if len(routes) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO probe_return_routes (
			server_id, carrier, route_code, route_label, asn, hops_json, checked_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(server_id, carrier) DO UPDATE SET
			route_code = excluded.route_code,
			route_label = excluded.route_label,
			asn = excluded.asn,
			hops_json = excluded.hops_json,
			checked_at = excluded.checked_at
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	ts := formatSQLiteTime(checkedAt)
	for _, r := range routes {
		carrier := strings.ToUpper(strings.TrimSpace(r.Carrier))
		if carrier == "" {
			continue
		}
		hopsBytes, _ := json.Marshal(r.HopsSummary)
		if len(r.HopsSummary) == 0 {
			hopsBytes = []byte("[]")
		}
		if _, err := stmt.ExecContext(
			ctx, serverID, carrier,
			strings.TrimSpace(r.RouteCode),
			strings.TrimSpace(r.RouteLabel),
			strings.TrimSpace(r.ASN),
			string(hopsBytes),
			ts,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListReturnRoutes returns all latest return route records (optionally filtered by serverID).
func (s *Store) ListReturnRoutes(ctx context.Context, serverID int64) ([]ReturnRouteRecord, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if serverID > 0 {
		rows, err = s.db.QueryContext(ctx, `
			SELECT server_id, carrier, route_code, route_label, asn, hops_json, checked_at
			FROM probe_return_routes WHERE server_id = ?
			ORDER BY carrier ASC
		`, serverID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT server_id, carrier, route_code, route_label, asn, hops_json, checked_at
			FROM probe_return_routes
			ORDER BY server_id ASC, carrier ASC
		`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ReturnRouteRecord
	for rows.Next() {
		var (
			r        ReturnRouteRecord
			hopsJSON string
			ts       string
		)
		if err := rows.Scan(&r.ServerID, &r.Carrier, &r.RouteCode, &r.RouteLabel, &r.ASN, &hopsJSON, &ts); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(hopsJSON), &r.HopsSummary)
		if r.HopsSummary == nil {
			r.HopsSummary = []string{}
		}
		r.CheckedAt = parseSQLiteTime(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertMediaUnlocks persists media/AI/exchange unlock results while preserving prev_status/prev_region
// so insights can detect unlock drops and region drifts across checks.
func (s *Store) UpsertMediaUnlocks(ctx context.Context, serverID int64, items []MediaUnlockResult, checkedAt time.Time) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO probe_media_unlocks (
			server_id, item_id, name, category, status, region,
			prev_status, prev_region, latency_ms, detail, checked_at
		) VALUES (?, ?, ?, ?, ?, ?, '', '', ?, ?, ?)
		ON CONFLICT(server_id, item_id) DO UPDATE SET
			prev_status = probe_media_unlocks.status,
			prev_region = probe_media_unlocks.region,
			name = excluded.name,
			category = excluded.category,
			status = excluded.status,
			region = excluded.region,
			latency_ms = excluded.latency_ms,
			detail = excluded.detail,
			checked_at = excluded.checked_at
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	ts := formatSQLiteTime(checkedAt)
	for _, it := range items {
		id := strings.ToLower(strings.TrimSpace(it.ID))
		if id == "" {
			continue
		}
		name := strings.TrimSpace(it.Name)
		cat := strings.ToLower(strings.TrimSpace(it.Category))
		if spec, ok := canonicalUnlockByID[id]; ok {
			if name == "" {
				name = spec.Name
			}
			if cat == "" {
				cat = spec.Category
			}
		}
		if cat == "" {
			cat = CategoryStreaming
		}
		status := strings.ToLower(strings.TrimSpace(it.Status))
		detail := strings.TrimSpace(it.Detail)
		switch status {
		case UnlockYes, UnlockNo, UnlockPartial, UnlockUnknown:
		case "org_only":
			status = UnlockPartial
			if detail == "" {
				detail = "Originals Only"
			}
		case "idc":
			status = UnlockNo
			if detail == "" {
				detail = "IDC IP Restricted"
			}
		case "error":
			status = UnlockUnknown
		default:
			status = UnlockUnknown
		}
		region := normalizeRegionCode(it.Region)
		if _, err := stmt.ExecContext(
			ctx, serverID, id, name, cat, status, region,
			it.LatencyMs, detail, ts,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListMediaUnlocks returns persisted unlock records (optionally filtered by serverID).
func (s *Store) ListMediaUnlocks(ctx context.Context, serverID int64) ([]MediaUnlockRecord, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if serverID > 0 {
		rows, err = s.db.QueryContext(ctx, `
			SELECT server_id, item_id, name, category, status, region,
			       prev_status, prev_region, latency_ms, detail, checked_at
			FROM probe_media_unlocks WHERE server_id = ?
			ORDER BY category ASC, item_id ASC
		`, serverID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT server_id, item_id, name, category, status, region,
			       prev_status, prev_region, latency_ms, detail, checked_at
			FROM probe_media_unlocks
			ORDER BY server_id ASC, category ASC, item_id ASC
		`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MediaUnlockRecord
	for rows.Next() {
		var (
			r  MediaUnlockRecord
			ts string
		)
		if err := rows.Scan(
			&r.ServerID, &r.ItemID, &r.Name, &r.Category, &r.Status, &r.Region,
			&r.PrevStatus, &r.PrevRegion, &r.LatencyMs, &r.Detail, &ts,
		); err != nil {
			return nil, err
		}
		r.CheckedAt = parseSQLiteTime(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// HasRecentAlert reports whether a matching alert was emitted after cutoff (dedup cooldown).
func (s *Store) HasRecentAlert(ctx context.Context, serverID int64, alertType, targetID string, since time.Time) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM probe_alerts
		WHERE server_id = ? AND alert_type = ? AND target_id = ? AND created_at >= ?
	`, serverID, alertType, targetID, formatSQLiteTime(since)).Scan(&count)
	return count > 0, err
}

// InsertAlert persists a threshold alert event and returns its ID.
func (s *Store) InsertAlert(ctx context.Context, rec AlertRecord) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO probe_alerts (
			server_id, server_name, alert_type, target_id, province, carrier,
			metric_value, threshold, severity, message, acknowledged, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		rec.ServerID, rec.ServerName, rec.AlertType, rec.TargetID, rec.Province, rec.Carrier,
		rec.MetricValue, rec.Threshold, rec.Severity, rec.Message, boolToInt(rec.Acknowledged),
		formatSQLiteTime(rec.CreatedAt),
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListAlerts returns recent alert records (newest first).
func (s *Store) ListAlerts(ctx context.Context, onlyUnacked bool, limit int) ([]AlertRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var (
		rows *sql.Rows
		err  error
	)
	if onlyUnacked {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, server_id, server_name, alert_type, target_id, province, carrier,
			       metric_value, threshold, severity, message, acknowledged, created_at
			FROM probe_alerts WHERE acknowledged = 0
			ORDER BY id DESC LIMIT ?
		`, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, server_id, server_name, alert_type, target_id, province, carrier,
			       metric_value, threshold, severity, message, acknowledged, created_at
			FROM probe_alerts
			ORDER BY id DESC LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AlertRecord
	for rows.Next() {
		var (
			r     AlertRecord
			acked int
			ts    string
		)
		if err := rows.Scan(
			&r.ID, &r.ServerID, &r.ServerName, &r.AlertType, &r.TargetID, &r.Province, &r.Carrier,
			&r.MetricValue, &r.Threshold, &r.Severity, &r.Message, &acked, &ts,
		); err != nil {
			return nil, err
		}
		r.Acknowledged = acked != 0
		r.CreatedAt = parseSQLiteTime(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// AcknowledgeAlert marks one alert as acknowledged.
func (s *Store) AcknowledgeAlert(ctx context.Context, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE probe_alerts SET acknowledged = 1 WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// GetGFWState loads consensus state for nodeKey (returns false when absent).
func (s *Store) GetGFWState(ctx context.Context, nodeKey string) (GFWStateRecord, bool, error) {
	var (
		st           GFWStateRecord
		sourcesJSON  string
		lastTransRaw sql.NullString
		lastAnnRaw   sql.NullString
		updatedRaw   string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT node_key, server_id, server_name, state,
		       blocked_sources, reachable_sources, total_sources,
		       consecutive_blocks, consecutive_ok, sources_json,
		       last_transition_at, last_announced_at, updated_at
		FROM probe_gfw_states WHERE node_key = ?
	`, nodeKey).Scan(
		&st.NodeKey, &st.ServerID, &st.ServerName, &st.State,
		&st.BlockedSources, &st.ReachableSources, &st.TotalSources,
		&st.ConsecutiveBlocks, &st.ConsecutiveOK, &sourcesJSON,
		&lastTransRaw, &lastAnnRaw, &updatedRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return GFWStateRecord{}, false, nil
		}
		return GFWStateRecord{}, false, err
	}
	st.Sources = make(map[string]GFWSourceObservation)
	_ = json.Unmarshal([]byte(sourcesJSON), &st.Sources)
	st.LastTransitionAt = parseSQLiteTimePtr(lastTransRaw)
	st.LastAnnouncedAt = parseSQLiteTimePtr(lastAnnRaw)
	st.UpdatedAt = parseSQLiteTime(updatedRaw)
	return st, true, nil
}

// UpsertGFWState persists updated GFW consensus state.
func (s *Store) UpsertGFWState(ctx context.Context, st GFWStateRecord) error {
	if st.Sources == nil {
		st.Sources = make(map[string]GFWSourceObservation)
	}
	sourcesBytes, _ := json.Marshal(st.Sources)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO probe_gfw_states (
			node_key, server_id, server_name, state,
			blocked_sources, reachable_sources, total_sources,
			consecutive_blocks, consecutive_ok, sources_json,
			last_transition_at, last_announced_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(node_key) DO UPDATE SET
			server_id = excluded.server_id,
			server_name = excluded.server_name,
			state = excluded.state,
			blocked_sources = excluded.blocked_sources,
			reachable_sources = excluded.reachable_sources,
			total_sources = excluded.total_sources,
			consecutive_blocks = excluded.consecutive_blocks,
			consecutive_ok = excluded.consecutive_ok,
			sources_json = excluded.sources_json,
			last_transition_at = excluded.last_transition_at,
			last_announced_at = excluded.last_announced_at,
			updated_at = excluded.updated_at
	`,
		st.NodeKey, st.ServerID, st.ServerName, st.State,
		st.BlockedSources, st.ReachableSources, st.TotalSources,
		st.ConsecutiveBlocks, st.ConsecutiveOK, string(sourcesBytes),
		formatNullableSQLiteTime(st.LastTransitionAt),
		formatNullableSQLiteTime(st.LastAnnouncedAt),
		formatSQLiteTime(st.UpdatedAt),
	)
	return err
}

// ListGFWStates lists all tracked GFW consensus states.
func (s *Store) ListGFWStates(ctx context.Context) ([]GFWStateRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT node_key, server_id, server_name, state,
		       blocked_sources, reachable_sources, total_sources,
		       consecutive_blocks, consecutive_ok, sources_json,
		       last_transition_at, last_announced_at, updated_at
		FROM probe_gfw_states
		ORDER BY state DESC, node_key ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []GFWStateRecord
	for rows.Next() {
		var (
			st           GFWStateRecord
			sourcesJSON  string
			lastTransRaw sql.NullString
			lastAnnRaw   sql.NullString
			updatedRaw   string
		)
		if err := rows.Scan(
			&st.NodeKey, &st.ServerID, &st.ServerName, &st.State,
			&st.BlockedSources, &st.ReachableSources, &st.TotalSources,
			&st.ConsecutiveBlocks, &st.ConsecutiveOK, &sourcesJSON,
			&lastTransRaw, &lastAnnRaw, &updatedRaw,
		); err != nil {
			return nil, err
		}
		st.Sources = make(map[string]GFWSourceObservation)
		_ = json.Unmarshal([]byte(sourcesJSON), &st.Sources)
		st.LastTransitionAt = parseSQLiteTimePtr(lastTransRaw)
		st.LastAnnouncedAt = parseSQLiteTimePtr(lastAnnRaw)
		st.UpdatedAt = parseSQLiteTime(updatedRaw)
		out = append(out, st)
	}
	return out, rows.Err()
}

// InsertGFWEvent records a block/recovery consensus transition event.
func (s *Store) InsertGFWEvent(ctx context.Context, evt GFWEventRecord) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO probe_gfw_events (
			node_key, server_id, server_name, previous_state, new_state, action,
			blocked_sources, reach_sources, sources_summary, detail, announced, occurred_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		evt.NodeKey, evt.ServerID, evt.ServerName, evt.PreviousState, evt.NewState, evt.Action,
		evt.BlockedSources, evt.ReachSources, evt.SourcesSummary, evt.Detail, boolToInt(evt.Announced),
		formatSQLiteTime(evt.OccurredAt),
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListGFWEvents returns recent GFW transition events (newest first).
func (s *Store) ListGFWEvents(ctx context.Context, limit int) ([]GFWEventRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, node_key, server_id, server_name, previous_state, new_state, action,
		       blocked_sources, reach_sources, sources_summary, detail, announced, occurred_at
		FROM probe_gfw_events
		ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []GFWEventRecord
	for rows.Next() {
		var (
			evt       GFWEventRecord
			announced int
			ts        string
		)
		if err := rows.Scan(
			&evt.ID, &evt.NodeKey, &evt.ServerID, &evt.ServerName, &evt.PreviousState, &evt.NewState, &evt.Action,
			&evt.BlockedSources, &evt.ReachSources, &evt.SourcesSummary, &evt.Detail, &announced, &ts,
		); err != nil {
			return nil, err
		}
		evt.Announced = announced != 0
		evt.OccurredAt = parseSQLiteTime(ts)
		out = append(out, evt)
	}
	return out, rows.Err()
}

// PruneOldData trims expired rows across time-series tables to bound SQLite growth.
func (s *Store) PruneOldData(ctx context.Context, now time.Time, sampleRetention, pingRetention, eventRetention time.Duration) error {
	if sampleRetention > 0 {
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM probe_server_samples WHERE sampled_at < ?`,
			formatSQLiteTime(now.Add(-sampleRetention)),
		); err != nil {
			return err
		}
	}
	if pingRetention > 0 {
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM probe_cn_pings WHERE checked_at < ?`,
			formatSQLiteTime(now.Add(-pingRetention)),
		); err != nil {
			return err
		}
	}
	if eventRetention > 0 {
		cutoff := formatSQLiteTime(now.Add(-eventRetention))
		if _, err := s.db.ExecContext(ctx, `DELETE FROM probe_alerts WHERE created_at < ? AND acknowledged = 1`, cutoff); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM probe_gfw_events WHERE occurred_at < ?`, cutoff); err != nil {
			return err
		}
	}
	return nil
}
