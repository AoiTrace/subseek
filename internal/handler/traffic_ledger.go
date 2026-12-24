package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/ledger"
)

var (
	defaultDashHubMu sync.RWMutex
	defaultDashHub   *agenthub.Hub
)

// SetDefaultTrafficDashboardHub attaches an agenthub.Hub so the 4 new Phase 3 dashboard views
// include real-time online counts, active connections, and live up/down BPS metrics.
func SetDefaultTrafficDashboardHub(hub *agenthub.Hub) {
	defaultDashHubMu.Lock()
	defaultDashHub = hub
	defaultDashHubMu.Unlock()
}

func getTrafficDashboardHub() *agenthub.Hub {
	defaultDashHubMu.RLock()
	defer defaultDashHubMu.RUnlock()
	return defaultDashHub
}

// RegisterTrafficLedgerRoutes mounts the 8 traffic dashboard views (4 original + 4 Phase 3),
// 8-dimension ledger query API, safe streaming CSV export, and IDOR-protected user ledger endpoints onto mux.
func RegisterTrafficLedgerRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository, svc *ledger.Service) {
	if mux == nil || tokenStore == nil || userRepo == nil || svc == nil {
		panic("RegisterTrafficLedgerRoutes requires mux, tokenStore, userRepo, and ledger service")
	}

	// Admin 8-dimension ledger & CSV export
	mux.Handle("/api/traffic-ledger", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		f := parseLedgerFilter(r, true)
		page, err := svc.QueryLedger(r.Context(), f)
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, page)
	})))
	mux.Handle("/api/traffic-ledger/export.csv", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		f := parseLedgerFilter(r, true)
		serveLedgerCSV(w, r, svc, f)
	})))

	// Admin dashboard views (original 4)
	mux.Handle("/api/traffic-dashboard/overview", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		view, err := svc.GetOverview(r.Context(), parseLedgerFilter(r, true))
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, view)
	})))
	mux.Handle("/api/traffic-dashboard/quota-forecast", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		lookback, _ := strconv.Atoi(r.URL.Query().Get("lookback_days"))
		view, err := svc.GetServerQuotaForecast(r.Context(), lookback)
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, view)
	})))
	mux.Handle("/api/traffic-dashboard/renewal-calendar", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		days, _ := strconv.Atoi(r.URL.Query().Get("days"))
		view, err := svc.GetRenewalCalendar(r.Context(), days)
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, view)
	})))
	mux.Handle("/api/traffic-dashboard/node-treemap", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		view, err := svc.GetNodeTreemap(r.Context(), parseLedgerFilter(r, true))
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, view)
	})))

	// Admin Phase 3 home 4-view endpoints
	mux.Handle("/api/traffic-dashboard/users", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		handleDashboardUsers(w, r, svc)
	})))
	mux.Handle("/api/traffic-dashboard/users/", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		handleDashboardUserNodes(w, r, svc)
	})))
	mux.Handle("/api/traffic-dashboard/nodes", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		handleDashboardNodes(w, r, svc)
	})))
	mux.Handle("/api/traffic-dashboard/servers", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		handleDashboardServers(w, r, svc)
	})))

	// User self-service ledger endpoints (strict IDOR protection!)
	mux.Handle("/api/user/traffic-ledger", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		f, ok := parseUserScopedLedgerFilter(w, r, svc)
		if !ok {
			return
		}
		page, err := svc.QueryLedger(r.Context(), f)
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, page)
	})))
	mux.Handle("/api/user/traffic-ledger/export.csv", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		f, ok := parseUserScopedLedgerFilter(w, r, svc)
		if !ok {
			return
		}
		serveLedgerCSV(w, r, svc, f)
	})))
}

func parseLedgerFilter(r *http.Request, allowUsernameParam bool) ledger.Filter {
	q := r.URL.Query()
	srvID, _ := strconv.ParseInt(q.Get("server_id"), 10, 64)
	upID, _ := strconv.ParseInt(q.Get("user_package_id"), 10, 64)
	inID, _ := strconv.ParseInt(q.Get("inbound_id"), 10, 64)
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("page_size"))

	var weighted *bool
	if raw := strings.ToLower(strings.TrimSpace(q.Get("weighted"))); raw != "" {
		wVal := raw != "false" && raw != "0"
		weighted = &wVal
	}
	granularity := strings.ToLower(strings.TrimSpace(q.Get("granularity")))
	if granularity != "hourly" && granularity != "daily" {
		granularity = ""
	}

	f := ledger.Filter{
		Dimension:     strings.ToLower(strings.TrimSpace(q.Get("dimension"))),
		StartDate:     strings.TrimSpace(q.Get("start_date")),
		EndDate:       strings.TrimSpace(q.Get("end_date")),
		ServerID:      srvID,
		UserPackageID: upID,
		InboundID:     inID,
		SortBy:        strings.TrimSpace(q.Get("sort_by")),
		SortDir:       strings.TrimSpace(q.Get("sort_dir")),
		Weighted:      weighted,
		Granularity:   granularity,
		Page:          page,
		PageSize:      pageSize,
	}
	if allowUsernameParam {
		f.Username = strings.TrimSpace(q.Get("username"))
	}
	return f
}

func handleDashboardUsers(w http.ResponseWriter, r *http.Request, svc *ledger.Service) {
	ctx := r.Context()
	db := svc.DB()
	if db == nil {
		respondJSON(w, http.StatusOK, map[string]any{
			"total_users": 0, "active_today": 0, "online_now": 0,
			"exceeded_count": 0, "near_quota_80_count": 0, "expiring_7d_count": 0,
			"quota_distribution": []any{}, "package_distribution": []any{},
			"dau_series": []any{}, "users": []any{},
		})
		return
	}

	q := r.URL.Query()
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	endDate := strings.TrimSpace(q.Get("end_date"))
	if endDate == "" {
		endDate = today
	}
	startDate := strings.TrimSpace(q.Get("start_date"))
	if startDate == "" {
		startDate = now.AddDate(0, 0, -29).Format("2006-01-02")
	}
	statusFilter := strings.ToLower(strings.TrimSpace(q.Get("status")))

	// Collect online emails from hub
	hub := getTrafficDashboardHub()
	onlineEmails := make(map[string]bool)
	liveSpeedByEmail := make(map[string][2]int64)
	if hub != nil && sqliteTableExists(ctx, db, "servers") {
		if rows, err := db.QueryContext(ctx, `SELECT id FROM servers`); err == nil {
			for rows.Next() {
				var sid int64
				if rows.Scan(&sid) == nil {
					if snap, ok := hub.GetLiveSnapshot(sid); ok {
						for email, u := range snap.OnlineUsers {
							if u.ActiveConns > 0 || u.PeakUpBps > 0 || u.PeakDownBps > 0 || len(u.OnlineIPs) > 0 {
								onlineEmails[email] = true
							}
							cur := liveSpeedByEmail[email]
							cur[0] += u.PeakUpBps
							cur[1] += u.PeakDownBps
							liveSpeedByEmail[email] = cur
						}
					}
				}
			}
			_ = rows.Close()
		}
	}

	// Users base list
	allUsers := make([]string, 0)
	if sqliteTableExists(ctx, db, "users") {
		if rows, err := db.QueryContext(ctx, `SELECT username FROM users ORDER BY username ASC`); err == nil {
			for rows.Next() {
				var un string
				if rows.Scan(&un) == nil && un != "" {
					allUsers = append(allUsers, un)
				}
			}
			_ = rows.Close()
		}
	}

	// Package instances per user
	type upRow struct {
		pkgName string
		status  string
		email   string
		billed  int64
		limit   int64
		exp     sql.NullString
	}
	upsByUser := make(map[string][]upRow)
	pkgDist := make(map[string]int)
	if sqliteTableExists(ctx, db, "user_packages") {
		rows, err := db.QueryContext(ctx, `
			SELECT up.username, COALESCE(p.name, ''), up.status, up.credential_email,
			       up.traffic_billed,
			       CASE WHEN up.traffic_limit_bytes > 0 THEN up.traffic_limit_bytes ELSE COALESCE(p.traffic_limit_bytes, 0) END,
			       up.expires_at
			FROM user_packages up
			LEFT JOIN packages p ON p.id = up.package_id`)
		if err == nil {
			for rows.Next() {
				var un string
				var row upRow
				if rows.Scan(&un, &row.pkgName, &row.status, &row.email, &row.billed, &row.limit, &row.exp) == nil {
					upsByUser[un] = append(upsByUser[un], row)
					if row.pkgName != "" {
						pkgDist[row.pkgName]++
					}
				}
			}
			_ = rows.Close()
		}
	}

	// Range traffic per user
	type rangeTraffic struct{ up, down, billed int64 }
	trafficByUser := make(map[string]rangeTraffic)
	activeTodaySet := make(map[string]bool)
	dauByDate := make(map[string]int)
	if sqliteTableExists(ctx, db, "traffic_ledger_daily") {
		if rows, err := db.QueryContext(ctx, `
			SELECT username, SUM(uplink_bytes), SUM(downlink_bytes), SUM(billed_bytes)
			FROM traffic_ledger_daily
			WHERE forward_chain_id != ? AND username != '' AND ledger_date >= ? AND ledger_date <= ?
			GROUP BY username`, ledger.NICReconcileChainID, startDate, endDate); err == nil {
			for rows.Next() {
				var un string
				var rt rangeTraffic
				if rows.Scan(&un, &rt.up, &rt.down, &rt.billed) == nil {
					trafficByUser[un] = rt
				}
			}
			_ = rows.Close()
		}
		if rows, err := db.QueryContext(ctx, `
			SELECT DISTINCT username FROM traffic_ledger_daily
			WHERE forward_chain_id != ? AND username != '' AND ledger_date = ?`,
			ledger.NICReconcileChainID, today); err == nil {
			for rows.Next() {
				var un string
				if rows.Scan(&un) == nil {
					activeTodaySet[un] = true
				}
			}
			_ = rows.Close()
		}
		if rows, err := db.QueryContext(ctx, `
			SELECT ledger_date, COUNT(DISTINCT username)
			FROM traffic_ledger_daily
			WHERE forward_chain_id != ? AND username != '' AND ledger_date >= ? AND ledger_date <= ?
			GROUP BY ledger_date ORDER BY ledger_date ASC`,
			ledger.NICReconcileChainID, startDate, endDate); err == nil {
			for rows.Next() {
				var dt string
				var cnt int
				if rows.Scan(&dt, &cnt) == nil {
					dauByDate[dt] = cnt
				}
			}
			_ = rows.Close()
		}
	}

	quotaBuckets := map[string]int{"0-25%": 0, "25-50%": 0, "50-80%": 0, "80-100%": 0, ">=100%": 0, "unlimited": 0}
	var (
		onlineNowCount  int
		exceededCount   int
		nearQuota80     int
		expiring7dCount int
	)
	sevenDaysOut := now.AddDate(0, 0, 7)

	userRows := make([]map[string]any, 0, len(allUsers))
	for _, un := range allUsers {
		ups := upsByUser[un]
		var (
			totalBilled int64
			totalLimit  int64
			hasUnlim    bool
			online      bool
			exceeded    bool
			expiring7d  bool
			nearestExp  *time.Time
			liveUp      int64
			liveDown    int64
		)
		for _, up := range ups {
			totalBilled += up.billed
			if up.limit <= 0 {
				hasUnlim = true
			} else {
				totalLimit += up.limit
			}
			if up.status == "exhausted" {
				exceeded = true
			}
			if onlineEmails[up.email] {
				online = true
			}
			if sp, ok := liveSpeedByEmail[up.email]; ok {
				liveUp += sp[0]
				liveDown += sp[1]
			}
			if up.exp.Valid && up.exp.String != "" {
				if t, ok := parseDashTime(up.exp.String); ok {
					if nearestExp == nil || t.Before(*nearestExp) {
						tc := t
						nearestExp = &tc
					}
					if t.After(now) && !t.After(sevenDaysOut) && (up.status == "active" || up.status == "degraded") {
						expiring7d = true
					}
				}
			}
		}
		if hasUnlim {
			totalLimit = 0
		}
		ratio := 0.0
		if totalLimit > 0 {
			ratio = float64(totalBilled) / float64(totalLimit)
			if totalBilled >= totalLimit {
				exceeded = true
			}
		}
		switch {
		case totalLimit <= 0:
			quotaBuckets["unlimited"]++
		case ratio >= 1.0:
			quotaBuckets[">=100%"]++
		case ratio >= 0.8:
			quotaBuckets["80-100%"]++
			nearQuota80++
		case ratio >= 0.5:
			quotaBuckets["50-80%"]++
		case ratio >= 0.25:
			quotaBuckets["25-50%"]++
		default:
			quotaBuckets["0-25%"]++
		}
		if online {
			onlineNowCount++
		}
		if exceeded {
			exceededCount++
		}
		if expiring7d {
			expiring7dCount++
		}

		// Apply optional status filter
		switch statusFilter {
		case "online":
			if !online {
				continue
			}
		case "exceeded":
			if !exceeded {
				continue
			}
		case "near_quota", "near_80":
			if !(totalLimit > 0 && ratio >= 0.8 && ratio < 1.0) {
				continue
			}
		case "expiring", "expiring_7d":
			if !expiring7d {
				continue
			}
		case "active_today":
			if !activeTodaySet[un] {
				continue
			}
		}

		rt := trafficByUser[un]
		var nearestExpStr any
		if nearestExp != nil {
			nearestExpStr = nearestExp.UTC().Format(time.RFC3339)
		}
		userRows = append(userRows, map[string]any{
			"username":             un,
			"package_count":        len(ups),
			"online":               online,
			"exceeded":             exceeded,
			"expiring_7d":          expiring7d,
			"uplink_bytes":         rt.up,
			"downlink_bytes":       rt.down,
			"billed_bytes":         rt.billed,
			"total_billed_bytes":   totalBilled,
			"total_quota_bytes":    totalLimit,
			"usage_ratio":          ratio,
			"nearest_expires_at":   nearestExpStr,
			"realtime_up_bps":      liveUp,
			"realtime_down_bps":    liveDown,
		})
	}

	sort.Slice(userRows, func(i, j int) bool {
		return userRows[i]["billed_bytes"].(int64) > userRows[j]["billed_bytes"].(int64)
	})

	dauSeries := make([]map[string]any, 0, len(dauByDate))
	dates := make([]string, 0, len(dauByDate))
	for d := range dauByDate {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	for _, d := range dates {
		dauSeries = append(dauSeries, map[string]any{"date": d, "active_users": dauByDate[d]})
	}

	pkgDistList := make([]map[string]any, 0, len(pkgDist))
	for name, cnt := range pkgDist {
		pkgDistList = append(pkgDistList, map[string]any{"package_name": name, "count": cnt})
	}
	sort.Slice(pkgDistList, func(i, j int) bool {
		return pkgDistList[i]["count"].(int) > pkgDistList[j]["count"].(int)
	})

	quotaDistList := []map[string]any{
		{"bucket": "0-25%", "count": quotaBuckets["0-25%"]},
		{"bucket": "25-50%", "count": quotaBuckets["25-50%"]},
		{"bucket": "50-80%", "count": quotaBuckets["50-80%"]},
		{"bucket": "80-100%", "count": quotaBuckets["80-100%"]},
		{"bucket": ">=100%", "count": quotaBuckets[">=100%"]},
		{"bucket": "unlimited", "count": quotaBuckets["unlimited"]},
	}

	respondJSON(w, http.StatusOK, map[string]any{
		"total_users":          len(allUsers),
		"active_today":         len(activeTodaySet),
		"online_now":           onlineNowCount,
		"exceeded_count":       exceededCount,
		"near_quota_80_count":  nearQuota80,
		"expiring_7d_count":    expiring7dCount,
		"quota_distribution":   quotaDistList,
		"package_distribution": pkgDistList,
		"dau_series":           dauSeries,
		"users":                userRows,
	})
}

func handleDashboardUserNodes(w http.ResponseWriter, r *http.Request, svc *ledger.Service) {
	tail := strings.TrimPrefix(r.URL.Path, "/api/traffic-dashboard/users/")
	parts := strings.Split(strings.Trim(tail, "/"), "/")
	if len(parts) != 2 || parts[1] != "nodes" || parts[0] == "" {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	username, err := url.PathUnescape(parts[0])
	if err != nil || strings.TrimSpace(username) == "" {
		writeBadRequest(w, "invalid username")
		return
	}
	q := r.URL.Query()
	f := ledger.Filter{
		Dimension: ledger.DimNode,
		Username:  strings.TrimSpace(username),
		StartDate: strings.TrimSpace(q.Get("start_date")),
		EndDate:   strings.TrimSpace(q.Get("end_date")),
		Page:      1,
		PageSize:  200,
	}
	page, err := svc.QueryLedger(r.Context(), f)
	if err != nil {
		writeLedgerError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"username": username,
		"nodes":    page.Rows,
	})
}

func handleDashboardNodes(w http.ResponseWriter, r *http.Request, svc *ledger.Service) {
	ctx := r.Context()
	db := svc.DB()
	q := r.URL.Query()
	f := ledger.Filter{
		Dimension: ledger.DimNode,
		StartDate: strings.TrimSpace(q.Get("start_date")),
		EndDate:   strings.TrimSpace(q.Get("end_date")),
		Page:      1,
		PageSize:  200,
	}
	page, err := svc.QueryLedger(ctx, f)
	if err != nil {
		writeLedgerError(w, err)
		return
	}

	// Protocol breakdown across traffic_ledger_daily + xray_inbounds
	protoTotals := make(map[string]int64)
	if db != nil && sqliteTableExists(ctx, db, "traffic_ledger_daily") && sqliteTableExists(ctx, db, "xray_inbounds") {
		clauses := []string{"d.forward_chain_id != ?"}
		args := []any{ledger.NICReconcileChainID}
		if f.StartDate != "" {
			clauses = append(clauses, "d.ledger_date >= ?")
			args = append(args, f.StartDate)
		}
		if f.EndDate != "" {
			clauses = append(clauses, "d.ledger_date <= ?")
			args = append(args, f.EndDate)
		}
		rows, err := db.QueryContext(ctx, `
			SELECT LOWER(COALESCE(xi.protocol, 'unknown')), SUM(d.billed_bytes)
			FROM traffic_ledger_daily d
			LEFT JOIN xray_inbounds xi ON xi.id = d.inbound_id
			WHERE `+strings.Join(clauses, " AND ")+`
			GROUP BY LOWER(COALESCE(xi.protocol, 'unknown'))`, args...)
		if err == nil {
			for rows.Next() {
				var proto string
				var billed int64
				if rows.Scan(&proto, &billed) == nil {
					protoTotals[proto] += billed
				}
			}
			_ = rows.Close()
		}
	}
	protoList := make([]map[string]any, 0, len(protoTotals))
	for proto, total := range protoTotals {
		protoList = append(protoList, map[string]any{"protocol": proto, "billed_bytes": total})
	}
	sort.Slice(protoList, func(i, j int) bool {
		return protoList[i]["billed_bytes"].(int64) > protoList[j]["billed_bytes"].(int64)
	})

	var liveConns, onlineUsers int
	if hub := getTrafficDashboardHub(); hub != nil && db != nil && sqliteTableExists(ctx, db, "servers") {
		if rows, err := db.QueryContext(ctx, `SELECT id FROM servers`); err == nil {
			seenUsers := make(map[string]bool)
			for rows.Next() {
				var sid int64
				if rows.Scan(&sid) == nil {
					if snap, ok := hub.GetLiveSnapshot(sid); ok {
						liveConns += snap.Metrics.ActiveConns
						for email := range snap.OnlineUsers {
							seenUsers[email] = true
						}
					}
				}
			}
			onlineUsers = len(seenUsers)
			_ = rows.Close()
		}
	}

	busiest := page.Rows
	if len(busiest) > 10 {
		busiest = busiest[:10]
	}

	respondJSON(w, http.StatusOK, map[string]any{
		"busiest_nodes":      busiest,
		"protocol_breakdown": protoList,
		"live_connections":   liveConns,
		"online_users":       onlineUsers,
		"nodes":              page.Rows,
	})
}

func handleDashboardServers(w http.ResponseWriter, r *http.Request, svc *ledger.Service) {
	ctx := r.Context()
	db := svc.DB()
	if db == nil || !sqliteTableExists(ctx, db, "servers") {
		respondJSON(w, http.StatusOK, map[string]any{
			"online_count": 0, "offline_count": 0,
			"total_up_bps": 0, "total_down_bps": 0,
			"servers": []any{},
		})
		return
	}

	hasStatus := sqliteColumnExists(ctx, db, "servers", "status")
	hasRegion := sqliteColumnExists(ctx, db, "servers", "region")
	hasExpires := sqliteColumnExists(ctx, db, "servers", "expires_at")
	hasPrice := sqliteColumnExists(ctx, db, "servers", "renewal_price")
	hasCurrency := sqliteColumnExists(ctx, db, "servers", "renewal_currency")
	statusExpr := "'offline'"
	if hasStatus {
		statusExpr = "COALESCE(status, 'offline')"
	}
	regionExpr := "''"
	if hasRegion {
		regionExpr = "COALESCE(region, '')"
	}
	expiresExpr := "NULL"
	if hasExpires {
		expiresExpr = "expires_at"
	}
	priceExpr := "0"
	if hasPrice {
		priceExpr = "COALESCE(renewal_price, 0)"
	}
	currExpr := "'CNY'"
	if hasCurrency {
		currExpr = "COALESCE(renewal_currency, 'CNY')"
	}

	rows, err := db.QueryContext(ctx, `
		SELECT id, name, host, `+statusExpr+`, `+regionExpr+`,
		       traffic_limit_bytes, traffic_used_up, traffic_used_down,
		       `+expiresExpr+`, `+priceExpr+`, `+currExpr+`
		FROM servers ORDER BY sort_order ASC, id ASC`)
	if err != nil {
		writeLedgerError(w, err)
		return
	}
	defer rows.Close()

	hub := getTrafficDashboardHub()
	var (
		onlineCount  int
		offlineCount int
		totalUpBPS   int64
		totalDownBPS int64
	)
	out := make([]map[string]any, 0)
	for rows.Next() {
		var (
			id, limit, up, down int64
			name, host, status  string
			region, currency    string
			expRaw              sql.NullString
			price               float64
		)
		if err := rows.Scan(&id, &name, &host, &status, &region, &limit, &up, &down, &expRaw, &price, &currency); err != nil {
			continue
		}
		var (
			liveUp, liveDown int64
			activeConns      int
			onlineUsers      int
			cpuPct           float64
		)
		if hub != nil {
			if snap, ok := hub.GetLiveSnapshot(id); ok {
				if snap.Connected || snap.Status == agenthub.StatusOnline {
					status = agenthub.StatusOnline
				}
				cpuPct = snap.Metrics.CPUPct
				activeConns = snap.Metrics.ActiveConns
				onlineUsers = len(snap.OnlineUsers)
				for _, u := range snap.OnlineUsers {
					liveUp += u.PeakUpBps
					liveDown += u.PeakDownBps
				}
			}
		}
		if status == agenthub.StatusOnline {
			onlineCount++
		} else {
			offlineCount++
		}
		totalUpBPS += liveUp
		totalDownBPS += liveDown
		var exp any
		if expRaw.Valid && expRaw.String != "" {
			exp = expRaw.String
		}
		out = append(out, map[string]any{
			"id":                  id,
			"name":                name,
			"host":                host,
			"status":              status,
			"region":              region,
			"traffic_limit_bytes": limit,
			"traffic_used_up":     up,
			"traffic_used_down":   down,
			"expires_at":          exp,
			"renewal_price":       price,
			"renewal_currency":    currency,
			"cpu_pct":             cpuPct,
			"active_conns":        activeConns,
			"online_users":        onlineUsers,
			"realtime_up_bps":     liveUp,
			"realtime_down_bps":   liveDown,
		})
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"online_count":   onlineCount,
		"offline_count":  offlineCount,
		"total_up_bps":   totalUpBPS,
		"total_down_bps": totalDownBPS,
		"servers":        out,
	})
}

func parseDashTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func parseUserScopedLedgerFilter(w http.ResponseWriter, r *http.Request, svc *ledger.Service) (ledger.Filter, bool) {
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return ledger.Filter{}, false
	}
	f := parseLedgerFilter(r, false)
	// Always force authenticated username; ignore any query param username.
	f.Username = username

	if f.Dimension == "" {
		f.Dimension = ledger.DimUser
	}
	// Host-level NIC reconciliation is admin-only.
	if f.Dimension == ledger.DimUnattributed {
		writeError(w, http.StatusForbidden, errors.New("forbidden dimension"))
		return ledger.Filter{}, false
	}
	if f.UserPackageID > 0 {
		owns, err := svc.VerifyUserPackageOwner(r.Context(), f.UserPackageID, username)
		if err != nil {
			writeLedgerError(w, err)
			return ledger.Filter{}, false
		}
		if !owns {
			writeError(w, http.StatusForbidden, errors.New("forbidden"))
			return ledger.Filter{}, false
		}
	}
	return f, true
}

func serveLedgerCSV(w http.ResponseWriter, r *http.Request, svc *ledger.Service, f ledger.Filter) {
	dim := f.Dimension
	if dim == "" {
		dim = ledger.DimServer
	}
	// Validate dimension before sending 200 CSV headers.
	if _, err := svc.QueryLedger(r.Context(), ledger.Filter{Dimension: dim, Page: 1, PageSize: 1}); err != nil {
		writeLedgerError(w, err)
		return
	}
	includeBOM := true
	if raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("bom"))); raw == "0" || raw == "false" {
		includeBOM = false
	}
	safeDim := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, dim)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="traffic-ledger-%s.csv"`, safeDim))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = svc.WriteLedgerCSV(r.Context(), w, f, includeBOM)
}

func writeLedgerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ledger.ErrInvalidDimension), errors.Is(err, ledger.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err)
	case errors.Is(err, ledger.ErrForbidden):
		writeError(w, http.StatusForbidden, err)
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}
