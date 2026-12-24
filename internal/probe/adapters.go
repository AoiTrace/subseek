package probe

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// SQLServerTelemetrySource reads read-only telemetry from the core servers and
// traffic_ledger_daily tables without creating package coupling to agenthub or ledger.
type SQLServerTelemetrySource struct {
	db *sql.DB
}

// NewSQLServerTelemetrySource creates a default SQL-backed ServerTelemetrySource.
func NewSQLServerTelemetrySource(db *sql.DB) *SQLServerTelemetrySource {
	return &SQLServerTelemetrySource{db: db}
}

type rawServerMetrics struct {
	UptimeSec  int64   `json:"uptime_sec"`
	CPUPct     float64 `json:"cpu_pct"`
	MemUsed    uint64  `json:"mem_used"`
	MemTotal   uint64  `json:"mem_total"`
	DiskUsed   uint64  `json:"disk_used"`
	DiskTotal  uint64  `json:"disk_total"`
	Load1      float64 `json:"load1"`
	NICRxBytes uint64  `json:"nic_rx_bytes"`
	NICTxBytes uint64  `json:"nic_tx_bytes"`
	NetRxBps   float64 `json:"net_rx_bps"`
	NetTxBps   float64 `json:"net_tx_bps"`
}

// ListServers queries servers and optionally enriches unattributed_bytes from traffic_ledger_daily.
func (s *SQLServerTelemetrySource) ListServers(ctx context.Context) ([]ServerTelemetry, error) {
	if s.db == nil {
		return []ServerTelemetry{}, nil
	}
	unattributed := make(map[int64]int64)
	if lrows, err := s.db.QueryContext(ctx, `
		SELECT server_id, COALESCE(SUM(unattributed_bytes), 0)
		FROM traffic_ledger_daily
		WHERE ledger_date >= date('now', '-30 days')
		GROUP BY server_id
	`); err == nil {
		for lrows.Next() {
			var sid, diff int64
			if scanErr := lrows.Scan(&sid, &diff); scanErr == nil {
				unattributed[sid] = diff
			}
		}
		_ = lrows.Close()
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, host, region, status, last_seen_at, metrics_json,
		       traffic_limit_bytes, traffic_used_up, traffic_used_down, reset_cycle
		FROM servers
		ORDER BY sort_order ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ServerTelemetry
	for rows.Next() {
		var (
			srv        ServerTelemetry
			lastSeen   sql.NullString
			metricsRaw string
		)
		if err := rows.Scan(
			&srv.ServerID, &srv.Name, &srv.Host, &srv.Region, &srv.Status,
			&lastSeen, &metricsRaw,
			&srv.TrafficLimitBytes, &srv.TrafficUsedUp, &srv.TrafficUsedDown, &srv.ResetCycle,
		); err != nil {
			return nil, err
		}
		srv.Online = srv.Status == "online"
		if lastSeen.Valid {
			srv.LastSeenAt = parseSQLiteTime(lastSeen.String)
		}
		var m rawServerMetrics
		if metricsRaw != "" && json.Unmarshal([]byte(metricsRaw), &m) == nil {
			srv.UptimeSec = m.UptimeSec
			srv.CPUPct = m.CPUPct
			srv.MemUsed = m.MemUsed
			srv.MemTotal = m.MemTotal
			srv.DiskUsed = m.DiskUsed
			srv.DiskTotal = m.DiskTotal
			srv.Load1 = m.Load1
			srv.NetRxBps = m.NetRxBps
			srv.NetTxBps = m.NetTxBps
			srv.NICTotalBytes = int64(m.NICRxBytes + m.NICTxBytes)
		}
		srv.XrayTotalBytes = srv.TrafficUsedUp + srv.TrafficUsedDown
		srv.UnattributedBytes = unattributed[srv.ServerID]
		if srv.LastSeenAt.IsZero() {
			srv.LastSeenAt = time.Now().UTC()
		}
		out = append(out, srv)
	}
	return out, rows.Err()
}
