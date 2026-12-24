package storage

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// TrafficLedgerDailyEntry represents one upsert delta for traffic_ledger_daily.
type TrafficLedgerDailyEntry struct {
	LedgerDate        string
	ServerID          int64
	Username          string
	UserPackageID     int64
	InboundID         int64
	ForwardChainID    string
	UplinkBytes       int64
	DownlinkBytes     int64
	BilledBytes       int64
	PeakUpBps         int64
	PeakDownBps       int64
	UnattributedBytes int64
}

// TrafficLedgerIPHopEntry represents one upsert delta for traffic_ledger_ip_hops.
type TrafficLedgerIPHopEntry struct {
	LedgerDate    string
	ServerID      int64
	Username      string
	UserPackageID int64
	InboundID     int64
	ClientIP      string
	IPRegion      string
	HopIndex      int
	HopServerID   int64
	UplinkBytes   int64
	DownlinkBytes int64
	ConnCount     int64
	PeakBps       int64
	SeenAt        time.Time
}

// TrafficLedgerFilter covers all 8 ledger dimensions with whitelisted sorting and pagination.
type TrafficLedgerFilter struct {
	StartDate        string
	EndDate          string
	ServerID         *int64
	Username         string
	UserPackageID    *int64
	InboundID        *int64
	ForwardChainID   string
	ClientIP         string
	IPRegion         string
	OnlyUnattributed bool
	SortBy           string
	SortDir          string
	Limit            int
	Offset           int
}

// TrafficLedgerDailyRow represents a persisted daily 8-dimensional ledger row.
type TrafficLedgerDailyRow struct {
	ID                int64     `json:"id"`
	LedgerDate        string    `json:"ledger_date"`
	ServerID          int64     `json:"server_id"`
	Username          string    `json:"username"`
	UserPackageID     int64     `json:"user_package_id"`
	InboundID         int64     `json:"inbound_id"`
	ForwardChainID    string    `json:"forward_chain_id"`
	UplinkBytes       int64     `json:"uplink_bytes"`
	DownlinkBytes     int64     `json:"downlink_bytes"`
	BilledBytes       int64     `json:"billed_bytes"`
	PeakUpBps         int64     `json:"peak_up_bps"`
	PeakDownBps       int64     `json:"peak_down_bps"`
	UnattributedBytes int64     `json:"unattributed_bytes"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// TrafficLedgerIPHopRow represents a persisted client IP and hop-by-hop ledger row.
type TrafficLedgerIPHopRow struct {
	ID            int64     `json:"id"`
	LedgerDate    string    `json:"ledger_date"`
	ServerID      int64     `json:"server_id"`
	Username      string    `json:"username"`
	UserPackageID int64     `json:"user_package_id"`
	InboundID     int64     `json:"inbound_id"`
	ClientIP      string    `json:"client_ip"`
	IPRegion      string    `json:"ip_region"`
	HopIndex      int       `json:"hop_index"`
	HopServerID   int64     `json:"hop_server_id"`
	UplinkBytes   int64     `json:"uplink_bytes"`
	DownlinkBytes int64     `json:"downlink_bytes"`
	ConnCount     int64     `json:"conn_count"`
	PeakBps       int64     `json:"peak_bps"`
	FirstSeenAt   time.Time `json:"first_seen_at"`
	LastSeenAt    time.Time `json:"last_seen_at"`
}

// LedgerTimeseriesPoint is one bucket in dashboard view 1 (time-series traffic trend).
type LedgerTimeseriesPoint struct {
	Date              string `json:"date"`
	UplinkBytes       int64  `json:"uplink_bytes"`
	DownlinkBytes     int64  `json:"downlink_bytes"`
	BilledBytes       int64  `json:"billed_bytes"`
	PeakUpBps         int64  `json:"peak_up_bps"`
	PeakDownBps       int64  `json:"peak_down_bps"`
	UnattributedBytes int64  `json:"unattributed_bytes"`
}

// LedgerServerForecastPoint is one daily consumption entry in dashboard view 2 (quota exhaustion forecast).
type LedgerServerForecastPoint struct {
	Date              string `json:"date"`
	ServerID          int64  `json:"server_id"`
	UplinkBytes       int64  `json:"uplink_bytes"`
	DownlinkBytes     int64  `json:"downlink_bytes"`
	TotalBytes        int64  `json:"total_bytes"`
	UnattributedBytes int64  `json:"unattributed_bytes"`
}

// LedgerRenewalCalendarItem represents an upcoming package expiry or server reset in dashboard view 3.
type LedgerRenewalCalendarItem struct {
	Date     string `json:"date"`
	ItemType string `json:"item_type"` // "package_expiry" or "server_reset"
	TargetID int64  `json:"target_id"`
	Label    string `json:"label"`
	Username string `json:"username,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// LedgerTreemapNode represents a Server -> Inbound cell in dashboard view 4 (traffic treemap).
type LedgerTreemapNode struct {
	ServerID          int64  `json:"server_id"`
	ServerName        string `json:"server_name"`
	InboundID         int64  `json:"inbound_id"`
	InboundTag        string `json:"inbound_tag"`
	Protocol          string `json:"protocol"`
	UplinkBytes       int64  `json:"uplink_bytes"`
	DownlinkBytes     int64  `json:"downlink_bytes"`
	BilledBytes       int64  `json:"billed_bytes"`
	UnattributedBytes int64  `json:"unattributed_bytes"`
}

var (
	ledgerDailySortColumns = map[string]string{
		"ledger_date":        "d.ledger_date",
		"server_id":          "d.server_id",
		"username":           "d.username",
		"user_package_id":    "d.user_package_id",
		"inbound_id":         "d.inbound_id",
		"uplink_bytes":       "d.uplink_bytes",
		"downlink_bytes":     "d.downlink_bytes",
		"billed_bytes":       "d.billed_bytes",
		"peak_up_bps":        "d.peak_up_bps",
		"peak_down_bps":      "d.peak_down_bps",
		"unattributed_bytes": "d.unattributed_bytes",
		"updated_at":         "d.updated_at",
	}
	ledgerIPHopSortColumns = map[string]string{
		"ledger_date":    "ledger_date",
		"server_id":      "server_id",
		"username":       "username",
		"client_ip":      "client_ip",
		"ip_region":      "ip_region",
		"hop_index":      "hop_index",
		"uplink_bytes":   "uplink_bytes",
		"downlink_bytes": "downlink_bytes",
		"conn_count":     "conn_count",
		"peak_bps":       "peak_bps",
		"last_seen_at":   "last_seen_at",
	}
)

// SanitizeCSVCell defends against CSV formula injection by prefixing cells that start with
// '=', '+', '-', '@', '\t', or '\r' with a leading single quote.
func SanitizeCSVCell(value string) string {
	if value == "" {
		return ""
	}
	switch value[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + value
	}
	return value
}

func buildLedgerDailyWhere(filter TrafficLedgerFilter) (string, []any) {
	var (
		clauses []string
		args    []any
	)
	if d := strings.TrimSpace(filter.StartDate); d != "" {
		clauses = append(clauses, "d.ledger_date >= ?")
		args = append(args, d)
	}
	if d := strings.TrimSpace(filter.EndDate); d != "" {
		clauses = append(clauses, "d.ledger_date <= ?")
		args = append(args, d)
	}
	if filter.ServerID != nil {
		clauses = append(clauses, "d.server_id = ?")
		args = append(args, *filter.ServerID)
	}
	if u := strings.TrimSpace(filter.Username); u != "" {
		clauses = append(clauses, "d.username = ?")
		args = append(args, u)
	}
	if filter.UserPackageID != nil {
		clauses = append(clauses, "d.user_package_id = ?")
		args = append(args, *filter.UserPackageID)
	}
	if filter.InboundID != nil {
		clauses = append(clauses, "d.inbound_id = ?")
		args = append(args, *filter.InboundID)
	}
	if fc := strings.TrimSpace(filter.ForwardChainID); fc != "" {
		clauses = append(clauses, "d.forward_chain_id = ?")
		args = append(args, fc)
	}
	if filter.OnlyUnattributed {
		clauses = append(clauses, "d.unattributed_bytes != 0")
	}
	if ip := strings.TrimSpace(filter.ClientIP); ip != "" {
		clauses = append(clauses, `EXISTS (
			SELECT 1 FROM traffic_ledger_ip_hops h
			WHERE h.ledger_date = d.ledger_date
			  AND h.server_id = d.server_id
			  AND h.user_package_id = d.user_package_id
			  AND h.inbound_id = d.inbound_id
			  AND h.client_ip = ?
		)`)
		args = append(args, ip)
	}
	if reg := strings.TrimSpace(filter.IPRegion); reg != "" {
		clauses = append(clauses, `EXISTS (
			SELECT 1 FROM traffic_ledger_ip_hops h
			WHERE h.ledger_date = d.ledger_date
			  AND h.server_id = d.server_id
			  AND h.user_package_id = d.user_package_id
			  AND h.inbound_id = d.inbound_id
			  AND h.ip_region = ?
		)`)
		args = append(args, reg)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// RecordTrafficLedgerBatch atomically upserts daily and IP/hop ledger batches in a single transaction,
// preserving maximum peak bps and accumulating NIC reconciliation differences (unattributed_bytes).
func (r *TrafficRepository) RecordTrafficLedgerBatch(ctx context.Context, daily []TrafficLedgerDailyEntry, hops []TrafficLedgerIPHopEntry) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	if len(daily) == 0 && len(hops) == 0 {
		return nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ledger batch tx: %w", err)
	}
	defer tx.Rollback()

	if len(daily) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO traffic_ledger_daily (
				ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id,
				uplink_bytes, downlink_bytes, billed_bytes, peak_up_bps, peak_down_bps,
				unattributed_bytes, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id)
			DO UPDATE SET
				uplink_bytes = traffic_ledger_daily.uplink_bytes + excluded.uplink_bytes,
				downlink_bytes = traffic_ledger_daily.downlink_bytes + excluded.downlink_bytes,
				billed_bytes = traffic_ledger_daily.billed_bytes + excluded.billed_bytes,
				peak_up_bps = MAX(traffic_ledger_daily.peak_up_bps, excluded.peak_up_bps),
				peak_down_bps = MAX(traffic_ledger_daily.peak_down_bps, excluded.peak_down_bps),
				unattributed_bytes = traffic_ledger_daily.unattributed_bytes + excluded.unattributed_bytes,
				updated_at = CURRENT_TIMESTAMP
		`)
		if err != nil {
			return fmt.Errorf("prepare ledger daily upsert: %w", err)
		}
		defer stmt.Close()

		for _, d := range daily {
			dateStr := strings.TrimSpace(d.LedgerDate)
			if dateStr == "" {
				dateStr = time.Now().UTC().Format("2006-01-02")
			}
			if _, err := stmt.ExecContext(ctx,
				dateStr, d.ServerID, strings.TrimSpace(d.Username), d.UserPackageID, d.InboundID,
				strings.TrimSpace(d.ForwardChainID),
				d.UplinkBytes, d.DownlinkBytes, d.BilledBytes, d.PeakUpBps, d.PeakDownBps, d.UnattributedBytes,
			); err != nil {
				return fmt.Errorf("upsert ledger daily %s/%d: %w", dateStr, d.ServerID, err)
			}
		}
	}

	if len(hops) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO traffic_ledger_ip_hops (
				ledger_date, server_id, username, user_package_id, inbound_id,
				client_ip, ip_region, hop_index, hop_server_id,
				uplink_bytes, downlink_bytes, conn_count, peak_bps,
				first_seen_at, last_seen_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(ledger_date, server_id, user_package_id, inbound_id, client_ip, hop_index, hop_server_id)
			DO UPDATE SET
				username = CASE WHEN excluded.username != '' THEN excluded.username ELSE traffic_ledger_ip_hops.username END,
				ip_region = CASE WHEN excluded.ip_region != '' THEN excluded.ip_region ELSE traffic_ledger_ip_hops.ip_region END,
				uplink_bytes = traffic_ledger_ip_hops.uplink_bytes + excluded.uplink_bytes,
				downlink_bytes = traffic_ledger_ip_hops.downlink_bytes + excluded.downlink_bytes,
				conn_count = traffic_ledger_ip_hops.conn_count + excluded.conn_count,
				peak_bps = MAX(traffic_ledger_ip_hops.peak_bps, excluded.peak_bps),
				last_seen_at = excluded.last_seen_at
		`)
		if err != nil {
			return fmt.Errorf("prepare ledger ip hop upsert: %w", err)
		}
		defer stmt.Close()

		for _, h := range hops {
			dateStr := strings.TrimSpace(h.LedgerDate)
			if dateStr == "" {
				dateStr = time.Now().UTC().Format("2006-01-02")
			}
			seenAt := h.SeenAt
			if seenAt.IsZero() {
				seenAt = time.Now().UTC()
			}
			seenStr := formatSQLiteTime(seenAt)
			if _, err := stmt.ExecContext(ctx,
				dateStr, h.ServerID, strings.TrimSpace(h.Username), h.UserPackageID, h.InboundID,
				strings.TrimSpace(h.ClientIP), strings.TrimSpace(h.IPRegion), h.HopIndex, h.HopServerID,
				h.UplinkBytes, h.DownlinkBytes, h.ConnCount, h.PeakBps,
				seenStr, seenStr,
			); err != nil {
				return fmt.Errorf("upsert ledger ip hop %s/%s: %w", dateStr, h.ClientIP, err)
			}
		}
	}

	return tx.Commit()
}

// QueryLedgerTimeseries returns daily aggregated traffic trend metrics (dashboard view 1).
func (r *TrafficRepository) QueryLedgerTimeseries(ctx context.Context, filter TrafficLedgerFilter) ([]LedgerTimeseriesPoint, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	whereSQL, args := buildLedgerDailyWhere(filter)
	rows, err := r.db.QueryContext(ctx, `
		SELECT d.ledger_date,
		       COALESCE(SUM(d.uplink_bytes), 0),
		       COALESCE(SUM(d.downlink_bytes), 0),
		       COALESCE(SUM(d.billed_bytes), 0),
		       COALESCE(MAX(d.peak_up_bps), 0),
		       COALESCE(MAX(d.peak_down_bps), 0),
		       COALESCE(SUM(d.unattributed_bytes), 0)
		FROM traffic_ledger_daily d`+whereSQL+`
		GROUP BY d.ledger_date
		ORDER BY d.ledger_date ASC
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("query ledger timeseries: %w", err)
	}
	defer rows.Close()

	var out []LedgerTimeseriesPoint
	for rows.Next() {
		var pt LedgerTimeseriesPoint
		if err := rows.Scan(&pt.Date, &pt.UplinkBytes, &pt.DownlinkBytes, &pt.BilledBytes, &pt.PeakUpBps, &pt.PeakDownBps, &pt.UnattributedBytes); err != nil {
			return nil, fmt.Errorf("scan ledger timeseries point: %w", err)
		}
		out = append(out, pt)
	}
	return out, rows.Err()
}

// QueryLedgerServerDailyConsumption returns daily per-server consumption for quota exhaustion forecasting (dashboard view 2).
func (r *TrafficRepository) QueryLedgerServerDailyConsumption(ctx context.Context, serverID int64, startDate, endDate string) ([]LedgerServerForecastPoint, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	var (
		clauses []string
		args    []any
	)
	if serverID > 0 {
		clauses = append(clauses, "server_id = ?")
		args = append(args, serverID)
	}
	if s := strings.TrimSpace(startDate); s != "" {
		clauses = append(clauses, "ledger_date >= ?")
		args = append(args, s)
	}
	if e := strings.TrimSpace(endDate); e != "" {
		clauses = append(clauses, "ledger_date <= ?")
		args = append(args, e)
	}
	whereSQL := ""
	if len(clauses) > 0 {
		whereSQL = " WHERE " + strings.Join(clauses, " AND ")
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT ledger_date, server_id,
		       COALESCE(SUM(uplink_bytes), 0),
		       COALESCE(SUM(downlink_bytes), 0),
		       COALESCE(SUM(uplink_bytes + downlink_bytes), 0),
		       COALESCE(SUM(unattributed_bytes), 0)
		FROM traffic_ledger_daily`+whereSQL+`
		GROUP BY ledger_date, server_id
		ORDER BY ledger_date ASC, server_id ASC
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("query server daily consumption: %w", err)
	}
	defer rows.Close()

	var out []LedgerServerForecastPoint
	for rows.Next() {
		var pt LedgerServerForecastPoint
		if err := rows.Scan(&pt.Date, &pt.ServerID, &pt.UplinkBytes, &pt.DownlinkBytes, &pt.TotalBytes, &pt.UnattributedBytes); err != nil {
			return nil, fmt.Errorf("scan server forecast point: %w", err)
		}
		out = append(out, pt)
	}
	return out, rows.Err()
}

// QueryLedgerRenewalCalendar returns upcoming package expirations and server quota resets over daysAhead (default 60, dashboard view 3).
func (r *TrafficRepository) QueryLedgerRenewalCalendar(ctx context.Context, now time.Time, daysAhead int) ([]LedgerRenewalCalendarItem, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if daysAhead <= 0 {
		daysAhead = 60
	}
	start := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	horizon := start.AddDate(0, 0, daysAhead)

	var items []LedgerRenewalCalendarItem

	pkgRows, err := r.db.QueryContext(ctx, `
		SELECT up.id, up.username, up.expires_at, p.name
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.status = 'active' AND up.expires_at IS NOT NULL
		ORDER BY up.expires_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query renewal calendar packages: %w", err)
	}
	for pkgRows.Next() {
		var (
			id      int64
			user    string
			expRaw  string
			pkgName string
		)
		if err := pkgRows.Scan(&id, &user, &expRaw, &pkgName); err != nil {
			_ = pkgRows.Close()
			return nil, fmt.Errorf("scan renewal calendar package: %w", err)
		}
		exp, ok := parseSQLiteTime(expRaw)
		if !ok || exp.Before(start) || exp.After(horizon) {
			continue
		}
		items = append(items, LedgerRenewalCalendarItem{
			Date:     exp.Format("2006-01-02"),
			ItemType: "package_expiry",
			TargetID: id,
			Label:    pkgName,
			Username: user,
			Detail:   "package expires",
		})
	}
	if err := pkgRows.Err(); err != nil {
		_ = pkgRows.Close()
		return nil, err
	}
	_ = pkgRows.Close()

	srvRows, err := r.db.QueryContext(ctx, `
		SELECT id, name, reset_cycle, reset_day, last_reset_at, created_at
		FROM servers
		WHERE reset_cycle != 'none'
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query renewal calendar servers: %w", err)
	}
	for srvRows.Next() {
		var (
			id            int64
			name          string
			resetCycle    string
			resetDay      int
			lastResetNull sql.NullString
			createdRaw    string
		)
		if err := srvRows.Scan(&id, &name, &resetCycle, &resetDay, &lastResetNull, &createdRaw); err != nil {
			_ = srvRows.Close()
			return nil, fmt.Errorf("scan renewal calendar server: %w", err)
		}
		anchor, _ := parseSQLiteTime(createdRaw)
		if lastResetNull.Valid && lastResetNull.String != "" {
			if parsed, ok := parseSQLiteTime(lastResetNull.String); ok {
				anchor = parsed
			}
		}
		if anchor.Before(start.AddDate(0, 0, -1)) && resetCycle == ServerResetDaily {
			anchor = start.AddDate(0, 0, -1)
		}
		for cursor := anchor; ; {
			next, ok := nextResetTime(resetCycle, resetDay, cursor)
			if !ok || next.After(horizon) {
				break
			}
			if !next.Before(start) {
				items = append(items, LedgerRenewalCalendarItem{
					Date:     next.Format("2006-01-02"),
					ItemType: "server_reset",
					TargetID: id,
					Label:    name,
					Detail:   resetCycle,
				})
			}
			cursor = next
		}
	}
	if err := srvRows.Err(); err != nil {
		_ = srvRows.Close()
		return nil, err
	}
	_ = srvRows.Close()

	// Sort deterministically by date, item_type, target_id.
	sortRenewalCalendarItems(items)
	return items, nil
}

func sortRenewalCalendarItems(items []LedgerRenewalCalendarItem) {
	// Insertion sort keeps imports minimal and is fast for calendar-sized slices.
	for i := 1; i < len(items); i++ {
		cur := items[i]
		j := i - 1
		for j >= 0 && renewalItemLess(cur, items[j]) {
			items[j+1] = items[j]
			j--
		}
		items[j+1] = cur
	}
}

func renewalItemLess(a, b LedgerRenewalCalendarItem) bool {
	if a.Date != b.Date {
		return a.Date < b.Date
	}
	if a.ItemType != b.ItemType {
		return a.ItemType < b.ItemType
	}
	return a.TargetID < b.TargetID
}

// QueryLedgerTreemap aggregates traffic by Server -> Inbound for dashboard view 4.
func (r *TrafficRepository) QueryLedgerTreemap(ctx context.Context, startDate, endDate string) ([]LedgerTreemapNode, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	var (
		clauses []string
		args    []any
	)
	if s := strings.TrimSpace(startDate); s != "" {
		clauses = append(clauses, "d.ledger_date >= ?")
		args = append(args, s)
	}
	if e := strings.TrimSpace(endDate); e != "" {
		clauses = append(clauses, "d.ledger_date <= ?")
		args = append(args, e)
	}
	whereSQL := ""
	if len(clauses) > 0 {
		whereSQL = " WHERE " + strings.Join(clauses, " AND ")
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT d.server_id,
		       COALESCE(s.name, ''),
		       d.inbound_id,
		       COALESCE(xi.tag, ''),
		       COALESCE(xi.protocol, ''),
		       COALESCE(SUM(d.uplink_bytes), 0),
		       COALESCE(SUM(d.downlink_bytes), 0),
		       COALESCE(SUM(d.billed_bytes), 0),
		       COALESCE(SUM(d.unattributed_bytes), 0)
		FROM traffic_ledger_daily d
		LEFT JOIN servers s ON s.id = d.server_id
		LEFT JOIN xray_inbounds xi ON xi.id = d.inbound_id`+whereSQL+`
		GROUP BY d.server_id, d.inbound_id
		ORDER BY SUM(d.billed_bytes) DESC, d.server_id ASC, d.inbound_id ASC
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("query ledger treemap: %w", err)
	}
	defer rows.Close()

	var out []LedgerTreemapNode
	for rows.Next() {
		var node LedgerTreemapNode
		if err := rows.Scan(
			&node.ServerID, &node.ServerName, &node.InboundID, &node.InboundTag, &node.Protocol,
			&node.UplinkBytes, &node.DownlinkBytes, &node.BilledBytes, &node.UnattributedBytes,
		); err != nil {
			return nil, fmt.Errorf("scan ledger treemap node: %w", err)
		}
		out = append(out, node)
	}
	return out, rows.Err()
}

// QueryTrafficLedgerDaily returns paginated 8-dimensional daily ledger rows and the total matching count.
func (r *TrafficRepository) QueryTrafficLedgerDaily(ctx context.Context, filter TrafficLedgerFilter) ([]TrafficLedgerDailyRow, int64, error) {
	if r == nil || r.db == nil {
		return nil, 0, errors.New("traffic repository not initialized")
	}
	whereSQL, args := buildLedgerDailyWhere(filter)
	var total int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM traffic_ledger_daily d`+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count traffic ledger daily: %w", err)
	}

	sortCol := "d.ledger_date"
	if mapped, ok := ledgerDailySortColumns[strings.ToLower(strings.TrimSpace(filter.SortBy))]; ok {
		sortCol = mapped
	}
	sortDir := "DESC"
	if strings.EqualFold(strings.TrimSpace(filter.SortDir), "asc") {
		sortDir = "ASC"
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
		SELECT d.id, d.ledger_date, d.server_id, d.username, d.user_package_id,
		       d.inbound_id, d.forward_chain_id, d.uplink_bytes, d.downlink_bytes,
		       d.billed_bytes, d.peak_up_bps, d.peak_down_bps, d.unattributed_bytes, d.updated_at
		FROM traffic_ledger_daily d`+whereSQL+`
		ORDER BY `+sortCol+` `+sortDir+`, d.id DESC
		LIMIT ? OFFSET ?
	`, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("query traffic ledger daily: %w", err)
	}
	defer rows.Close()

	var out []TrafficLedgerDailyRow
	for rows.Next() {
		var (
			row        TrafficLedgerDailyRow
			updatedRaw string
		)
		if err := rows.Scan(
			&row.ID, &row.LedgerDate, &row.ServerID, &row.Username, &row.UserPackageID,
			&row.InboundID, &row.ForwardChainID, &row.UplinkBytes, &row.DownlinkBytes,
			&row.BilledBytes, &row.PeakUpBps, &row.PeakDownBps, &row.UnattributedBytes, &updatedRaw,
		); err != nil {
			return nil, 0, fmt.Errorf("scan traffic ledger daily row: %w", err)
		}
		row.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
		out = append(out, row)
	}
	return out, total, rows.Err()
}

func buildLedgerIPHopWhere(filter TrafficLedgerFilter) (string, []any) {
	var (
		clauses []string
		args    []any
	)
	if d := strings.TrimSpace(filter.StartDate); d != "" {
		clauses = append(clauses, "ledger_date >= ?")
		args = append(args, d)
	}
	if d := strings.TrimSpace(filter.EndDate); d != "" {
		clauses = append(clauses, "ledger_date <= ?")
		args = append(args, d)
	}
	if filter.ServerID != nil {
		clauses = append(clauses, "server_id = ?")
		args = append(args, *filter.ServerID)
	}
	if u := strings.TrimSpace(filter.Username); u != "" {
		clauses = append(clauses, "username = ?")
		args = append(args, u)
	}
	if filter.UserPackageID != nil {
		clauses = append(clauses, "user_package_id = ?")
		args = append(args, *filter.UserPackageID)
	}
	if filter.InboundID != nil {
		clauses = append(clauses, "inbound_id = ?")
		args = append(args, *filter.InboundID)
	}
	if ip := strings.TrimSpace(filter.ClientIP); ip != "" {
		clauses = append(clauses, "client_ip = ?")
		args = append(args, ip)
	}
	if reg := strings.TrimSpace(filter.IPRegion); reg != "" {
		clauses = append(clauses, "ip_region = ?")
		args = append(args, reg)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// QueryTrafficLedgerIPHops returns paginated IP and hop-by-hop ledger rows and total count.
func (r *TrafficRepository) QueryTrafficLedgerIPHops(ctx context.Context, filter TrafficLedgerFilter) ([]TrafficLedgerIPHopRow, int64, error) {
	if r == nil || r.db == nil {
		return nil, 0, errors.New("traffic repository not initialized")
	}
	whereSQL, args := buildLedgerIPHopWhere(filter)
	var total int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM traffic_ledger_ip_hops`+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count traffic ledger ip hops: %w", err)
	}

	sortCol := "ledger_date"
	if mapped, ok := ledgerIPHopSortColumns[strings.ToLower(strings.TrimSpace(filter.SortBy))]; ok {
		sortCol = mapped
	}
	sortDir := "DESC"
	if strings.EqualFold(strings.TrimSpace(filter.SortDir), "asc") {
		sortDir = "ASC"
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
		SELECT id, ledger_date, server_id, username, user_package_id, inbound_id,
		       client_ip, ip_region, hop_index, hop_server_id,
		       uplink_bytes, downlink_bytes, conn_count, peak_bps, first_seen_at, last_seen_at
		FROM traffic_ledger_ip_hops`+whereSQL+`
		ORDER BY `+sortCol+` `+sortDir+`, id DESC
		LIMIT ? OFFSET ?
	`, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("query traffic ledger ip hops: %w", err)
	}
	defer rows.Close()

	var out []TrafficLedgerIPHopRow
	for rows.Next() {
		var (
			row         TrafficLedgerIPHopRow
			firstRaw    string
			lastSeenRaw string
		)
		if err := rows.Scan(
			&row.ID, &row.LedgerDate, &row.ServerID, &row.Username, &row.UserPackageID, &row.InboundID,
			&row.ClientIP, &row.IPRegion, &row.HopIndex, &row.HopServerID,
			&row.UplinkBytes, &row.DownlinkBytes, &row.ConnCount, &row.PeakBps, &firstRaw, &lastSeenRaw,
		); err != nil {
			return nil, 0, fmt.Errorf("scan traffic ledger ip hop row: %w", err)
		}
		row.FirstSeenAt, _ = parseSQLiteTime(firstRaw)
		row.LastSeenAt, _ = parseSQLiteTime(lastSeenRaw)
		out = append(out, row)
	}
	return out, total, rows.Err()
}

// ExportTrafficLedgerCSV streams matching daily ledger rows as RFC 4180 CSV with formula-injection escaping.
func (r *TrafficRepository) ExportTrafficLedgerCSV(ctx context.Context, filter TrafficLedgerFilter, w io.Writer) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	if w == nil {
		return errors.New("csv writer target is nil")
	}
	whereSQL, args := buildLedgerDailyWhere(filter)
	sortCol := "d.ledger_date"
	if mapped, ok := ledgerDailySortColumns[strings.ToLower(strings.TrimSpace(filter.SortBy))]; ok {
		sortCol = mapped
	}
	sortDir := "DESC"
	if strings.EqualFold(strings.TrimSpace(filter.SortDir), "asc") {
		sortDir = "ASC"
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT d.ledger_date, d.server_id, d.username, d.user_package_id,
		       d.inbound_id, d.forward_chain_id, d.uplink_bytes, d.downlink_bytes,
		       d.billed_bytes, d.peak_up_bps, d.peak_down_bps, d.unattributed_bytes, d.updated_at
		FROM traffic_ledger_daily d`+whereSQL+`
		ORDER BY `+sortCol+` `+sortDir+`, d.id DESC
	`, args...)
	if err != nil {
		return fmt.Errorf("export traffic ledger csv query: %w", err)
	}
	defer rows.Close()

	cw := csv.NewWriter(w)
	header := []string{
		"ledger_date", "server_id", "username", "user_package_id", "inbound_id",
		"forward_chain_id", "uplink_bytes", "downlink_bytes", "billed_bytes",
		"peak_up_bps", "peak_down_bps", "unattributed_bytes", "updated_at",
	}
	if err := cw.Write(header); err != nil {
		return fmt.Errorf("write csv header: %w", err)
	}

	for rows.Next() {
		var (
			ledgerDate        string
			serverID          int64
			username          string
			userPackageID     int64
			inboundID         int64
			forwardChainID    string
			uplinkBytes       int64
			downlinkBytes     int64
			billedBytes       int64
			peakUpBps         int64
			peakDownBps       int64
			unattributedBytes int64
			updatedRaw        string
		)
		if err := rows.Scan(
			&ledgerDate, &serverID, &username, &userPackageID,
			&inboundID, &forwardChainID, &uplinkBytes, &downlinkBytes,
			&billedBytes, &peakUpBps, &peakDownBps, &unattributedBytes, &updatedRaw,
		); err != nil {
			return fmt.Errorf("scan csv ledger row: %w", err)
		}
		record := []string{
			SanitizeCSVCell(ledgerDate),
			strconv.FormatInt(serverID, 10),
			SanitizeCSVCell(username),
			strconv.FormatInt(userPackageID, 10),
			strconv.FormatInt(inboundID, 10),
			SanitizeCSVCell(forwardChainID),
			strconv.FormatInt(uplinkBytes, 10),
			strconv.FormatInt(downlinkBytes, 10),
			strconv.FormatInt(billedBytes, 10),
			strconv.FormatInt(peakUpBps, 10),
			strconv.FormatInt(peakDownBps, 10),
			strconv.FormatInt(unattributedBytes, 10),
			SanitizeCSVCell(updatedRaw),
		}
		if err := cw.Write(record); err != nil {
			return fmt.Errorf("write csv row: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}

// ExportTrafficLedgerIPHopsCSV streams matching IP/hop detail rows as CSV with formula-injection escaping.
func (r *TrafficRepository) ExportTrafficLedgerIPHopsCSV(ctx context.Context, filter TrafficLedgerFilter, w io.Writer) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	if w == nil {
		return errors.New("csv writer target is nil")
	}
	whereSQL, args := buildLedgerIPHopWhere(filter)
	rows, err := r.db.QueryContext(ctx, `
		SELECT ledger_date, server_id, username, user_package_id, inbound_id,
		       client_ip, ip_region, hop_index, hop_server_id,
		       uplink_bytes, downlink_bytes, conn_count, peak_bps, first_seen_at, last_seen_at
		FROM traffic_ledger_ip_hops`+whereSQL+`
		ORDER BY ledger_date DESC, id DESC
	`, args...)
	if err != nil {
		return fmt.Errorf("export ip hops csv query: %w", err)
	}
	defer rows.Close()

	cw := csv.NewWriter(w)
	if err := cw.Write([]string{
		"ledger_date", "server_id", "username", "user_package_id", "inbound_id",
		"client_ip", "ip_region", "hop_index", "hop_server_id",
		"uplink_bytes", "downlink_bytes", "conn_count", "peak_bps", "first_seen_at", "last_seen_at",
	}); err != nil {
		return fmt.Errorf("write ip hops csv header: %w", err)
	}

	for rows.Next() {
		var (
			ledgerDate    string
			serverID      int64
			username      string
			userPackageID int64
			inboundID     int64
			clientIP      string
			ipRegion      string
			hopIndex      int
			hopServerID   int64
			uplinkBytes   int64
			downlinkBytes int64
			connCount     int64
			peakBps       int64
			firstRaw      string
			lastRaw       string
		)
		if err := rows.Scan(
			&ledgerDate, &serverID, &username, &userPackageID, &inboundID,
			&clientIP, &ipRegion, &hopIndex, &hopServerID,
			&uplinkBytes, &downlinkBytes, &connCount, &peakBps, &firstRaw, &lastRaw,
		); err != nil {
			return fmt.Errorf("scan ip hop csv row: %w", err)
		}
		if err := cw.Write([]string{
			SanitizeCSVCell(ledgerDate),
			strconv.FormatInt(serverID, 10),
			SanitizeCSVCell(username),
			strconv.FormatInt(userPackageID, 10),
			strconv.FormatInt(inboundID, 10),
			SanitizeCSVCell(clientIP),
			SanitizeCSVCell(ipRegion),
			strconv.Itoa(hopIndex),
			strconv.FormatInt(hopServerID, 10),
			strconv.FormatInt(uplinkBytes, 10),
			strconv.FormatInt(downlinkBytes, 10),
			strconv.FormatInt(connCount, 10),
			strconv.FormatInt(peakBps, 10),
			SanitizeCSVCell(firstRaw),
			SanitizeCSVCell(lastRaw),
		}); err != nil {
			return fmt.Errorf("write ip hop csv row: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}
