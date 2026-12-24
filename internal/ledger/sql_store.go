package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const sqliteTimeLayout = "2006-01-02 15:04:05"

// SQLStore is a 100% parameterized *sql.DB adapter implementing LedgerStore
// against traffic_ledger_daily and traffic_ledger_ip_hops in docs/ARCHITECTURE.md section 2.2.
type SQLStore struct {
	db *sql.DB
}

// NewSQLStore wraps an existing SQLite *sql.DB connection.
func NewSQLStore(db *sql.DB) *SQLStore {
	return &SQLStore{db: db}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(sqliteTimeLayout)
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

func (s *SQLStore) ResolveUserPackageByEmail(ctx context.Context, email string) (string, int64, bool, error) {
	var (
		username string
		id       int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT username, id FROM user_packages WHERE credential_email = ? LIMIT 1`,
		strings.TrimSpace(email)).Scan(&username, &id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", 0, false, nil
		}
		return "", 0, false, err
	}
	return username, id, true, nil
}

func (s *SQLStore) ResolveInboundID(ctx context.Context, serverID int64, tag string) (int64, error) {
	if strings.TrimSpace(tag) == "" {
		return 0, nil
	}
	var id int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM xray_inbounds WHERE server_id = ? AND tag = ? LIMIT 1`,
		serverID, strings.TrimSpace(tag)).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	return id, nil
}

func (s *SQLStore) VerifyUserPackageOwner(ctx context.Context, userPackageID int64, username string) (bool, error) {
	var owner string
	err := s.db.QueryRowContext(ctx, `SELECT username FROM user_packages WHERE id = ?`, userPackageID).Scan(&owner)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return owner == username, nil
}

func (s *SQLStore) UpsertDailyLedger(ctx context.Context, row DailyLedgerUpsert) error {
	now := formatTime(time.Now().UTC())
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO traffic_ledger_daily (
			ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id,
			uplink_bytes, downlink_bytes, billed_bytes, peak_up_bps, peak_down_bps, unattributed_bytes, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id)
		DO UPDATE SET
			uplink_bytes = uplink_bytes + excluded.uplink_bytes,
			downlink_bytes = downlink_bytes + excluded.downlink_bytes,
			billed_bytes = billed_bytes + excluded.billed_bytes,
			peak_up_bps = MAX(peak_up_bps, excluded.peak_up_bps),
			peak_down_bps = MAX(peak_down_bps, excluded.peak_down_bps),
			unattributed_bytes = unattributed_bytes + excluded.unattributed_bytes,
			updated_at = excluded.updated_at`,
		row.LedgerDate, row.ServerID, row.Username, row.UserPackageID, row.InboundID, row.ForwardChainID,
		row.UplinkBytes, row.DownlinkBytes, row.BilledBytes, row.PeakUpBPS, row.PeakDownBPS, row.UnattributedBytes, now,
	)
	return err
}

func (s *SQLStore) UpsertIPHop(ctx context.Context, row IPHopUpsert) error {
	seen := row.SeenAt
	if seen.IsZero() {
		seen = time.Now().UTC()
	}
	ts := formatTime(seen)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO traffic_ledger_ip_hops (
			ledger_date, server_id, username, user_package_id, inbound_id,
			client_ip, ip_region, hop_index, hop_server_id,
			uplink_bytes, downlink_bytes, conn_count, peak_bps, first_seen_at, last_seen_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(ledger_date, server_id, user_package_id, inbound_id, client_ip, hop_index, hop_server_id)
		DO UPDATE SET
			ip_region = CASE WHEN excluded.ip_region != '' THEN excluded.ip_region ELSE ip_region END,
			uplink_bytes = uplink_bytes + excluded.uplink_bytes,
			downlink_bytes = downlink_bytes + excluded.downlink_bytes,
			conn_count = MAX(conn_count, excluded.conn_count),
			peak_bps = MAX(peak_bps, excluded.peak_bps),
			last_seen_at = excluded.last_seen_at`,
		row.LedgerDate, row.ServerID, row.Username, row.UserPackageID, row.InboundID,
		row.ClientIP, row.IPRegion, row.HopIndex, row.HopServerID,
		row.UplinkBytes, row.DownlinkBytes, row.ConnCount, row.PeakBPS, ts, ts,
	)
	return err
}

func buildDailyWhere(f Filter, excludeReconcile bool, prefix string) (string, []any) {
	col := func(name string) string {
		if prefix != "" {
			return prefix + "." + name
		}
		return name
	}
	clauses := make([]string, 0, 7)
	args := make([]any, 0, 7)
	if excludeReconcile {
		clauses = append(clauses, col("forward_chain_id")+" != ?")
		args = append(args, NICReconcileChainID)
	}
	if strings.TrimSpace(f.StartDate) != "" {
		clauses = append(clauses, col("ledger_date")+" >= ?")
		args = append(args, strings.TrimSpace(f.StartDate))
	}
	if strings.TrimSpace(f.EndDate) != "" {
		clauses = append(clauses, col("ledger_date")+" <= ?")
		args = append(args, strings.TrimSpace(f.EndDate))
	}
	if f.ServerID > 0 {
		clauses = append(clauses, col("server_id")+" = ?")
		args = append(args, f.ServerID)
	}
	if strings.TrimSpace(f.Username) != "" {
		clauses = append(clauses, col("username")+" = ?")
		args = append(args, strings.TrimSpace(f.Username))
	}
	if f.UserPackageID > 0 {
		clauses = append(clauses, col("user_package_id")+" = ?")
		args = append(args, f.UserPackageID)
	}
	if f.InboundID > 0 {
		clauses = append(clauses, col("inbound_id")+" = ?")
		args = append(args, f.InboundID)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func buildIPWhere(f Filter, prefix string) (string, []any) {
	col := func(name string) string {
		if prefix != "" {
			return prefix + "." + name
		}
		return name
	}
	clauses := make([]string, 0, 6)
	args := make([]any, 0, 6)
	if strings.TrimSpace(f.StartDate) != "" {
		clauses = append(clauses, col("ledger_date")+" >= ?")
		args = append(args, strings.TrimSpace(f.StartDate))
	}
	if strings.TrimSpace(f.EndDate) != "" {
		clauses = append(clauses, col("ledger_date")+" <= ?")
		args = append(args, strings.TrimSpace(f.EndDate))
	}
	if f.ServerID > 0 {
		clauses = append(clauses, col("server_id")+" = ?")
		args = append(args, f.ServerID)
	}
	if strings.TrimSpace(f.Username) != "" {
		clauses = append(clauses, col("username")+" = ?")
		args = append(args, strings.TrimSpace(f.Username))
	}
	if f.UserPackageID > 0 {
		clauses = append(clauses, col("user_package_id")+" = ?")
		args = append(args, f.UserPackageID)
	}
	if f.InboundID > 0 {
		clauses = append(clauses, col("inbound_id")+" = ?")
		args = append(args, f.InboundID)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func safeSortDir(dir string) string {
	if strings.EqualFold(strings.TrimSpace(dir), "asc") {
		return "ASC"
	}
	return "DESC"
}

func pickOrderBy(sortBy, sortDir string, allowed map[string]string, fallback string) string {
	dir := safeSortDir(sortDir)
	if expr, ok := allowed[strings.ToLower(strings.TrimSpace(sortBy))]; ok {
		return expr + " " + dir
	}
	return fallback
}

func normalizePagination(f Filter) (page, size, offset int) {
	page = f.Page
	if page < 1 {
		page = 1
	}
	size = f.PageSize
	if size <= 0 {
		size = 50
	}
	if size > 500 {
		size = 500
	}
	return page, size, (page - 1) * size
}

func (s *SQLStore) QueryLedger(ctx context.Context, f Filter) (*LedgerPage, error) {
	page, size, offset := normalizePagination(f)
	dim := strings.ToLower(strings.TrimSpace(f.Dimension))
	if dim == "" {
		dim = DimServer
	}

	var (
		countSQL string
		dataSQL  string
		args     []any
		scanFn   func(*sql.Rows) (LedgerRow, error)
	)

	switch dim {
	case DimServer:
		where, wArgs := buildDailyWhere(f, true, "d")
		args = wArgs
		countSQL = `SELECT COUNT(*) FROM (SELECT d.server_id FROM traffic_ledger_daily d` + where + ` GROUP BY d.server_id)`
		order := pickOrderBy(f.SortBy, f.SortDir, map[string]string{
			"server_id": "d.server_id",
			"uplink":    "up_bytes",
			"downlink":  "down_bytes",
			"billed":    "billed_bytes",
			"peak_up":   "peak_up",
			"peak_down": "peak_down",
		}, "billed_bytes DESC, d.server_id ASC")
		dataSQL = `SELECT d.server_id, COALESCE(srv.name, ''), SUM(d.uplink_bytes) AS up_bytes,
			SUM(d.downlink_bytes) AS down_bytes, SUM(d.billed_bytes) AS billed_bytes,
			MAX(d.peak_up_bps) AS peak_up, MAX(d.peak_down_bps) AS peak_down
			FROM traffic_ledger_daily d
			LEFT JOIN servers srv ON srv.id = d.server_id` + where + `
			GROUP BY d.server_id, srv.name ORDER BY ` + order + ` LIMIT ? OFFSET ?`
		scanFn = func(rows *sql.Rows) (LedgerRow, error) {
			var r LedgerRow
			err := rows.Scan(&r.ServerID, &r.ServerName, &r.UplinkBytes, &r.DownlinkBytes, &r.BilledBytes, &r.PeakUpBPS, &r.PeakDownBPS)
			return r, err
		}

	case DimUser:
		where, wArgs := buildDailyWhere(f, true, "d")
		args = wArgs
		countSQL = `SELECT COUNT(*) FROM (SELECT d.username, d.user_package_id FROM traffic_ledger_daily d` + where + ` GROUP BY d.username, d.user_package_id)`
		order := pickOrderBy(f.SortBy, f.SortDir, map[string]string{
			"username": "d.username",
			"uplink":   "up_bytes",
			"downlink": "down_bytes",
			"billed":   "billed_bytes",
		}, "billed_bytes DESC, d.username ASC")
		dataSQL = `SELECT d.username, d.user_package_id, SUM(d.uplink_bytes) AS up_bytes,
			SUM(d.downlink_bytes) AS down_bytes, SUM(d.billed_bytes) AS billed_bytes,
			MAX(d.peak_up_bps) AS peak_up, MAX(d.peak_down_bps) AS peak_down
			FROM traffic_ledger_daily d` + where + `
			GROUP BY d.username, d.user_package_id ORDER BY ` + order + ` LIMIT ? OFFSET ?`
		scanFn = func(rows *sql.Rows) (LedgerRow, error) {
			var r LedgerRow
			err := rows.Scan(&r.Username, &r.UserPackageID, &r.UplinkBytes, &r.DownlinkBytes, &r.BilledBytes, &r.PeakUpBPS, &r.PeakDownBPS)
			return r, err
		}

	case DimNode:
		where, wArgs := buildDailyWhere(f, true, "d")
		args = wArgs
		countSQL = `SELECT COUNT(*) FROM (SELECT d.server_id, d.inbound_id FROM traffic_ledger_daily d` + where + ` GROUP BY d.server_id, d.inbound_id)`
		order := pickOrderBy(f.SortBy, f.SortDir, map[string]string{
			"inbound_id": "d.inbound_id",
			"uplink":     "up_bytes",
			"downlink":   "down_bytes",
			"billed":     "billed_bytes",
		}, "billed_bytes DESC, d.server_id ASC, d.inbound_id ASC")
		dataSQL = `SELECT d.server_id, COALESCE(srv.name, ''), d.inbound_id, COALESCE(xi.tag, ''),
			SUM(d.uplink_bytes) AS up_bytes, SUM(d.downlink_bytes) AS down_bytes,
			SUM(d.billed_bytes) AS billed_bytes, MAX(d.peak_up_bps) AS peak_up, MAX(d.peak_down_bps) AS peak_down
			FROM traffic_ledger_daily d
			LEFT JOIN servers srv ON srv.id = d.server_id
			LEFT JOIN xray_inbounds xi ON xi.id = d.inbound_id` + where + `
			GROUP BY d.server_id, srv.name, d.inbound_id, xi.tag ORDER BY ` + order + ` LIMIT ? OFFSET ?`
		scanFn = func(rows *sql.Rows) (LedgerRow, error) {
			var r LedgerRow
			err := rows.Scan(&r.ServerID, &r.ServerName, &r.InboundID, &r.InboundTag, &r.UplinkBytes, &r.DownlinkBytes, &r.BilledBytes, &r.PeakUpBPS, &r.PeakDownBPS)
			return r, err
		}

	case DimIP:
		where, wArgs := buildIPWhere(f, "h")
		args = wArgs
		countSQL = `SELECT COUNT(*) FROM (SELECT h.client_ip, h.username FROM traffic_ledger_ip_hops h` + where + ` GROUP BY h.client_ip, h.username)`
		order := pickOrderBy(f.SortBy, f.SortDir, map[string]string{
			"ip":        "h.client_ip",
			"conn":      "max_conns",
			"peak":      "max_peak",
			"downlink":  "down_bytes",
			"uplink":    "up_bytes",
		}, "max_conns DESC, down_bytes DESC, h.client_ip ASC")
		dataSQL = `SELECT h.client_ip, MAX(h.ip_region), h.username, h.user_package_id,
			SUM(h.uplink_bytes) AS up_bytes, SUM(h.downlink_bytes) AS down_bytes,
			MAX(h.conn_count) AS max_conns, MAX(h.peak_bps) AS max_peak
			FROM traffic_ledger_ip_hops h` + where + `
			GROUP BY h.client_ip, h.username, h.user_package_id ORDER BY ` + order + ` LIMIT ? OFFSET ?`
		scanFn = func(rows *sql.Rows) (LedgerRow, error) {
			var r LedgerRow
			err := rows.Scan(&r.ClientIP, &r.IPRegion, &r.Username, &r.UserPackageID, &r.UplinkBytes, &r.DownlinkBytes, &r.ConnCount, &r.PeakBPS)
			return r, err
		}

	case DimPeakSpeed:
		where, wArgs := buildDailyWhere(f, true, "d")
		args = wArgs
		countSQL = `SELECT COUNT(*) FROM (SELECT d.server_id, d.username, d.user_package_id, d.inbound_id FROM traffic_ledger_daily d` + where + ` GROUP BY d.server_id, d.username, d.user_package_id, d.inbound_id)`
		order := pickOrderBy(f.SortBy, f.SortDir, map[string]string{
			"peak_up":   "peak_up",
			"peak_down": "peak_down",
			"peak":      "peak_any",
		}, "peak_any DESC, peak_down DESC, peak_up DESC")
		dataSQL = `SELECT d.server_id, COALESCE(srv.name, ''), d.username, d.user_package_id, d.inbound_id, COALESCE(xi.tag, ''),
			MAX(d.peak_up_bps) AS peak_up, MAX(d.peak_down_bps) AS peak_down,
			MAX(CASE WHEN d.peak_up_bps >= d.peak_down_bps THEN d.peak_up_bps ELSE d.peak_down_bps END) AS peak_any,
			SUM(d.uplink_bytes), SUM(d.downlink_bytes), SUM(d.billed_bytes)
			FROM traffic_ledger_daily d
			LEFT JOIN servers srv ON srv.id = d.server_id
			LEFT JOIN xray_inbounds xi ON xi.id = d.inbound_id` + where + `
			GROUP BY d.server_id, srv.name, d.username, d.user_package_id, d.inbound_id, xi.tag ORDER BY ` + order + ` LIMIT ? OFFSET ?`
		scanFn = func(rows *sql.Rows) (LedgerRow, error) {
			var r LedgerRow
			err := rows.Scan(&r.ServerID, &r.ServerName, &r.Username, &r.UserPackageID, &r.InboundID, &r.InboundTag,
				&r.PeakUpBPS, &r.PeakDownBPS, &r.PeakBPS, &r.UplinkBytes, &r.DownlinkBytes, &r.BilledBytes)
			return r, err
		}

	case DimForward:
		where, wArgs := buildDailyWhere(f, true, "d")
		if where == "" {
			where = " WHERE d.forward_chain_id != ''"
		} else {
			where += " AND d.forward_chain_id != ''"
		}
		args = wArgs
		countSQL = `SELECT COUNT(*) FROM (SELECT d.forward_chain_id, d.server_id FROM traffic_ledger_daily d` + where + ` GROUP BY d.forward_chain_id, d.server_id)`
		order := pickOrderBy(f.SortBy, f.SortDir, map[string]string{
			"forward_chain_id": "d.forward_chain_id",
			"billed":           "billed_bytes",
			"uplink":           "up_bytes",
			"downlink":         "down_bytes",
		}, "billed_bytes DESC, d.forward_chain_id ASC")
		dataSQL = `SELECT d.forward_chain_id, d.server_id, COALESCE(srv.name, ''),
			SUM(d.uplink_bytes) AS up_bytes, SUM(d.downlink_bytes) AS down_bytes, SUM(d.billed_bytes) AS billed_bytes
			FROM traffic_ledger_daily d
			LEFT JOIN servers srv ON srv.id = d.server_id` + where + `
			GROUP BY d.forward_chain_id, d.server_id, srv.name ORDER BY ` + order + ` LIMIT ? OFFSET ?`
		scanFn = func(rows *sql.Rows) (LedgerRow, error) {
			var r LedgerRow
			err := rows.Scan(&r.ForwardChainID, &r.ServerID, &r.ServerName, &r.UplinkBytes, &r.DownlinkBytes, &r.BilledBytes)
			return r, err
		}

	case DimHopChain:
		where, wArgs := buildIPWhere(f, "h")
		args = wArgs
		countSQL = `SELECT COUNT(*) FROM (SELECT h.server_id, h.hop_index, h.hop_server_id, h.username FROM traffic_ledger_ip_hops h` + where + ` GROUP BY h.server_id, h.hop_index, h.hop_server_id, h.username)`
		order := pickOrderBy(f.SortBy, f.SortDir, map[string]string{
			"hop_index":     "h.hop_index",
			"hop_server_id": "h.hop_server_id",
			"downlink":      "down_bytes",
			"uplink":        "up_bytes",
		}, "h.server_id ASC, h.hop_index ASC, down_bytes DESC")
		dataSQL = `SELECT h.server_id, COALESCE(srv.name, ''), h.hop_index, h.hop_server_id, h.username,
			SUM(h.uplink_bytes) AS up_bytes, SUM(h.downlink_bytes) AS down_bytes,
			MAX(h.conn_count), MAX(h.peak_bps)
			FROM traffic_ledger_ip_hops h
			LEFT JOIN servers srv ON srv.id = h.server_id` + where + `
			GROUP BY h.server_id, srv.name, h.hop_index, h.hop_server_id, h.username ORDER BY ` + order + ` LIMIT ? OFFSET ?`
		scanFn = func(rows *sql.Rows) (LedgerRow, error) {
			var r LedgerRow
			err := rows.Scan(&r.ServerID, &r.ServerName, &r.HopIndex, &r.HopServerID, &r.Username,
				&r.UplinkBytes, &r.DownlinkBytes, &r.ConnCount, &r.PeakBPS)
			return r, err
		}

	case DimUnattributed:
		// Reconcile server /proc/net/dev delta vs sum of Xray inbound deltas.
		where, wArgs := buildDailyWhere(f, false, "d")
		args = wArgs
		countSQL = `SELECT COUNT(*) FROM (SELECT d.ledger_date, d.server_id FROM traffic_ledger_daily d` + where + ` GROUP BY d.ledger_date, d.server_id)`
		order := pickOrderBy(f.SortBy, f.SortDir, map[string]string{
			"date":         "d.ledger_date",
			"server_id":    "d.server_id",
			"unattributed": "unattr",
		}, "d.ledger_date DESC, ABS(unattr) DESC")
		dataSQL = `SELECT d.ledger_date, d.server_id, COALESCE(srv.name, ''),
			SUM(CASE WHEN d.forward_chain_id != ? THEN d.uplink_bytes ELSE 0 END) AS up_bytes,
			SUM(CASE WHEN d.forward_chain_id != ? THEN d.downlink_bytes ELSE 0 END) AS down_bytes,
			SUM(CASE WHEN d.forward_chain_id != ? THEN d.billed_bytes ELSE 0 END) AS billed_bytes,
			SUM(CASE WHEN d.forward_chain_id = ? THEN d.unattributed_bytes ELSE 0 END) AS unattr
			FROM traffic_ledger_daily d
			LEFT JOIN servers srv ON srv.id = d.server_id` + where + `
			GROUP BY d.ledger_date, d.server_id, srv.name ORDER BY ` + order + ` LIMIT ? OFFSET ?`
		// Prepend the 4 placeholder args for NICReconcileChainID in SELECT.
		prefixArgs := []any{NICReconcileChainID, NICReconcileChainID, NICReconcileChainID, NICReconcileChainID}
		fullArgs := append(prefixArgs, args...)
		fullArgs = append(fullArgs, size, offset)

		var total int
		if err := s.db.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
			return nil, err
		}
		rows, err := s.db.QueryContext(ctx, dataSQL, fullArgs...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]LedgerRow, 0)
		for rows.Next() {
			var r LedgerRow
			if err := rows.Scan(&r.LedgerDate, &r.ServerID, &r.ServerName, &r.UplinkBytes, &r.DownlinkBytes, &r.BilledBytes, &r.UnattributedBytes); err != nil {
				return nil, err
			}
			r.XrayTotalBytes = r.UplinkBytes + r.DownlinkBytes
			r.NICTotalBytes = r.XrayTotalBytes + r.UnattributedBytes
			if r.NICTotalBytes > 0 {
				r.UnattributedRatioPct = math.Round(float64(r.UnattributedBytes)*10000/float64(r.NICTotalBytes)) / 100
			}
			out = append(out, r)
		}
		return &LedgerPage{Dimension: dim, Page: page, PageSize: size, Total: total, Rows: out}, rows.Err()

	default:
		return nil, fmt.Errorf("%w: %q", ErrInvalidDimension, dim)
	}

	var total int
	if err := s.db.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
		return nil, err
	}
	queryArgs := append(append([]any(nil), args...), size, offset)
	rows, err := s.db.QueryContext(ctx, dataSQL, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LedgerRow, 0)
	for rows.Next() {
		r, err := scanFn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return &LedgerPage{
		Dimension: dim,
		Page:      page,
		PageSize:  size,
		Total:     total,
		Rows:      out,
	}, rows.Err()
}

func (s *SQLStore) GetOverviewTotals(ctx context.Context, f Filter) (OverviewView, error) {
	where, args := buildDailyWhere(f, false, "")
	var view OverviewView
	view.StartDate = f.StartDate
	view.EndDate = f.EndDate
	fullArgs := append([]any{NICReconcileChainID, NICReconcileChainID, NICReconcileChainID, NICReconcileChainID, NICReconcileChainID}, args...)
	if err := s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN forward_chain_id != ? THEN uplink_bytes ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN forward_chain_id != ? THEN downlink_bytes ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN forward_chain_id != ? THEN billed_bytes ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN forward_chain_id = ? THEN unattributed_bytes ELSE 0 END), 0),
			COUNT(DISTINCT CASE WHEN forward_chain_id != ? AND username != '' THEN username END)
		FROM traffic_ledger_daily`+where, fullArgs...).Scan(
		&view.TotalUplinkBytes, &view.TotalDownlinkBytes, &view.TotalBilledBytes,
		&view.UnattributedBytes, &view.ActiveUsers,
	); err != nil {
		return view, err
	}

	ipWhere, ipArgs := buildIPWhere(f, "")
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT client_ip) FROM traffic_ledger_ip_hops`+ipWhere, ipArgs...).Scan(&view.OnlineIPs)
	return view, nil
}

func (s *SQLStore) ListDailyTrend(ctx context.Context, f Filter) ([]TrendPoint, error) {
	where, args := buildDailyWhere(f, true, "")
	rows, err := s.db.QueryContext(ctx, `
		SELECT ledger_date, SUM(uplink_bytes), SUM(downlink_bytes), SUM(billed_bytes)
		FROM traffic_ledger_daily`+where+`
		GROUP BY ledger_date ORDER BY ledger_date ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TrendPoint, 0)
	for rows.Next() {
		var p TrendPoint
		if err := rows.Scan(&p.Bucket, &p.UplinkBytes, &p.DownlinkBytes, &p.BilledBytes); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *SQLStore) ListServerQuotaRecords(ctx context.Context) ([]ServerQuotaRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, traffic_direction, traffic_limit_bytes, traffic_used_up, traffic_used_down, reset_cycle, reset_day
		FROM servers ORDER BY sort_order ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ServerQuotaRecord, 0)
	for rows.Next() {
		var r ServerQuotaRecord
		if err := rows.Scan(&r.ServerID, &r.ServerName, &r.TrafficDirection, &r.LimitBytes,
			&r.UsedUpBytes, &r.UsedDownBytes, &r.ResetCycle, &r.ResetDay); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLStore) ListServerDailyUsage(ctx context.Context, serverID int64, startDate, endDate string) ([]DailyUsagePoint, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ledger_date, SUM(uplink_bytes + downlink_bytes)
		FROM traffic_ledger_daily
		WHERE server_id = ? AND forward_chain_id != ? AND ledger_date >= ? AND ledger_date <= ?
		GROUP BY ledger_date ORDER BY ledger_date ASC`,
		serverID, NICReconcileChainID, startDate, endDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DailyUsagePoint, 0)
	for rows.Next() {
		var p DailyUsagePoint
		if err := rows.Scan(&p.Date, &p.Bytes); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *SQLStore) ListExpiringUserPackages(ctx context.Context, start, end time.Time) ([]ExpiringUserPackageRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT up.id, up.username, up.label, COALESCE(p.name, ''), up.expires_at
		FROM user_packages up
		LEFT JOIN packages p ON p.id = up.package_id
		WHERE up.status IN ('active', 'degraded')
		  AND up.expires_at IS NOT NULL
		  AND up.expires_at >= ? AND up.expires_at <= ?
		ORDER BY up.expires_at ASC, up.id ASC`, formatTime(start), formatTime(end))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ExpiringUserPackageRecord, 0)
	for rows.Next() {
		var (
			r      ExpiringUserPackageRecord
			expRaw string
		)
		if err := rows.Scan(&r.UserPackageID, &r.Username, &r.Label, &r.PackageName, &expRaw); err != nil {
			return nil, err
		}
		r.ExpiresAt = parseSQLiteTime(expRaw)
		if !r.ExpiresAt.IsZero() {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func (s *SQLStore) ListNodeTreemapRows(ctx context.Context, f Filter) ([]TreemapServer, int64, int64, error) {
	where, args := buildDailyWhere(f, true, "d")
	rows, err := s.db.QueryContext(ctx, `
		SELECT d.server_id, COALESCE(srv.name, ''), d.inbound_id,
			COALESCE(xi.tag, ''), COALESCE(xi.remark, ''), COALESCE(xi.protocol, ''), COALESCE(xi.traffic_multiplier, 1.0),
			SUM(d.uplink_bytes), SUM(d.downlink_bytes), SUM(d.billed_bytes)
		FROM traffic_ledger_daily d
		LEFT JOIN servers srv ON srv.id = d.server_id
		LEFT JOIN xray_inbounds xi ON xi.id = d.inbound_id`+where+`
		GROUP BY d.server_id, srv.name, d.inbound_id, xi.tag, xi.remark, xi.protocol, xi.traffic_multiplier
		ORDER BY d.server_id ASC, SUM(d.billed_bytes) DESC`, args...)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()

	serverMap := make(map[int64]*TreemapServer)
	order := make([]int64, 0)
	var globalRaw, globalBilled int64
	for rows.Next() {
		var (
			sid        int64
			sname      string
			node       TreemapNode
		)
		if err := rows.Scan(&sid, &sname, &node.InboundID, &node.InboundTag, &node.Remark,
			&node.Protocol, &node.Multiplier, &node.UplinkBytes, &node.DownlinkBytes, &node.BilledBytes); err != nil {
			return nil, 0, 0, err
		}
		node.RawTotalBytes = node.UplinkBytes + node.DownlinkBytes
		globalRaw += node.RawTotalBytes
		globalBilled += node.BilledBytes

		srv, ok := serverMap[sid]
		if !ok {
			srv = &TreemapServer{ServerID: sid, ServerName: sname, Nodes: make([]TreemapNode, 0)}
			serverMap[sid] = srv
			order = append(order, sid)
		}
		srv.UplinkBytes += node.UplinkBytes
		srv.DownlinkBytes += node.DownlinkBytes
		srv.RawTotalBytes += node.RawTotalBytes
		srv.BilledBytes += node.BilledBytes
		srv.Nodes = append(srv.Nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, err
	}

	out := make([]TreemapServer, 0, len(order))
	for _, sid := range order {
		srv := serverMap[sid]
		if globalBilled > 0 {
			srv.GlobalSharePct = roundPct(srv.BilledBytes, globalBilled)
		}
		for i := range srv.Nodes {
			if srv.BilledBytes > 0 {
				srv.Nodes[i].ServerSharePct = roundPct(srv.Nodes[i].BilledBytes, srv.BilledBytes)
			}
			if globalBilled > 0 {
				srv.Nodes[i].GlobalSharePct = roundPct(srv.Nodes[i].BilledBytes, globalBilled)
			}
		}
		out = append(out, *srv)
	}
	return out, globalRaw, globalBilled, nil
}

func roundPct(part, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return math.Round(float64(part)*10000/float64(total)) / 100
}
