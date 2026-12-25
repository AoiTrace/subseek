package ledger

import (
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

const (
	dateLayout       = "2006-01-02"
	hourBucketLayout = "2006-01-02T15:00Z"
	maxHourlyBuckets = 168 // 7 days of hourly trend buckets in memory
)

// BillingResolver optionally computes billed_bytes for user deltas when not pre-populated.
type BillingResolver func(ctx context.Context, serverID int64, delta UserDelta) int64

// Service provides real-time stats.report ingestion, 4 dashboard views,
// 8-dimension ledger queries, and formula-injection-safe streaming CSV export.
type Service struct {
	store           LedgerStore
	resolver        *IPRegionResolver
	billingResolver BillingResolver
	nowFn           func() time.Time

	hourlyMu      sync.RWMutex
	hourlyBuckets map[string]TrendPoint
}

// Option customizes a ledger Service.
type Option func(*Service)

// WithClock overrides the clock (for deterministic tests).
func WithClock(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.nowFn = fn
		}
	}
}

// WithBillingResolver supplies custom billed_bytes computation during ingestion.
func WithBillingResolver(fn BillingResolver) Option {
	return func(s *Service) {
		s.billingResolver = fn
	}
}

// NewService constructs a ledger Service with an offline IPRegionResolver.
func NewService(store LedgerStore, resolver *IPRegionResolver, opts ...Option) *Service {
	if resolver == nil {
		resolver, _ = NewIPRegionResolver("")
	}
	s := &Service{
		store:         store,
		resolver:      resolver,
		nowFn:         func() time.Time { return time.Now().UTC() },
		hourlyBuckets: make(map[string]TrendPoint),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *Service) now() time.Time {
	return s.nowFn().UTC()
}

// DB exposes the underlying *sql.DB when backed by SQLStore.
func (s *Service) DB() *sql.DB {
	if ds, ok := s.store.(interface{ DB() *sql.DB }); ok {
		return ds.DB()
	}
	return nil
}

// VerifyUserPackageOwner enforces ownership checks for non-admin ledger queries.
func (s *Service) VerifyUserPackageOwner(ctx context.Context, userPackageID int64, username string) (bool, error) {
	return s.store.VerifyUserPackageOwner(ctx, userPackageID, username)
}

// IngestStatsReport writes user deltas, IP/hop details, and NIC reconciliation unattributed deltas
// into traffic_ledger_daily and traffic_ledger_ip_hops, and updates the real-time hourly trend buffer.
func (s *Service) IngestStatsReport(ctx context.Context, report StatsReport) error {
	ts := report.WindowEnd.UTC()
	if ts.IsZero() {
		ts = s.now()
	}
	ledgerDate := ts.Format(dateLayout)
	hourKey := ts.Format(hourBucketLayout)

	var (
		userSumBytes    int64
		inboundSumBytes int64
		hourUp          int64
		hourDown        int64
		hourBilled      int64
	)

	for _, in := range report.InboundDeltas {
		up := maxInt64(0, in.UpBytes)
		down := maxInt64(0, in.DownBytes)
		inboundSumBytes += up + down
	}

	inboundCache := make(map[string]int64)
	for _, d := range report.UserDeltas {
		up := maxInt64(0, d.UpBytes)
		down := maxInt64(0, d.DownBytes)
		userSumBytes += up + down

		username := strings.TrimSpace(d.Username)
		upID := d.UserPackageID
		if (username == "" || upID == 0) && strings.TrimSpace(d.Email) != "" {
			ru, rid, found, err := s.store.ResolveUserPackageByEmail(ctx, d.Email)
			if err != nil {
				return err
			}
			if found {
				if username == "" {
					username = ru
				}
				if upID == 0 {
					upID = rid
				}
			}
		}

		inboundID := d.InboundID
		if inboundID == 0 {
			tag := strings.TrimSpace(d.InboundTag)
			if tag != "" {
				if cachedID, ok := inboundCache[tag]; ok {
					inboundID = cachedID
				} else {
					rid, err := s.store.ResolveInboundID(ctx, report.ServerID, tag)
					if err != nil {
						return err
					}
					inboundCache[tag] = rid
					inboundID = rid
				}
			}
		}

		var billed int64
		if d.BilledKnown {
			billed = maxInt64(0, d.BilledBytes)
		} else {
			billed = d.BilledBytes
			if billed <= 0 {
				if s.billingResolver != nil {
					billed = s.billingResolver(ctx, report.ServerID, d)
				} else {
					billed = up + down
				}
			}
		}

		chainID := strings.TrimSpace(d.ForwardChainID)
		if chainID == NICReconcileChainID {
			chainID = ""
		}

		if err := s.store.UpsertDailyLedger(ctx, DailyLedgerUpsert{
			LedgerDate:     ledgerDate,
			ServerID:       report.ServerID,
			Username:       username,
			UserPackageID:  upID,
			InboundID:      inboundID,
			ForwardChainID: chainID,
			UplinkBytes:    up,
			DownlinkBytes:  down,
			BilledBytes:    billed,
			PeakUpBPS:      maxInt64(0, d.PeakUpBPS),
			PeakDownBPS:    maxInt64(0, d.PeakDownBPS),
		}); err != nil {
			return err
		}
		if hs, ok := s.store.(interface {
			UpsertHourlyLedger(context.Context, HourlyLedgerUpsert) error
		}); ok {
			if herr := hs.UpsertHourlyLedger(ctx, HourlyLedgerUpsert{
				LedgerHour:    hourKey,
				ServerID:      report.ServerID,
				Username:      username,
				UserPackageID: upID,
				InboundID:     inboundID,
				UplinkBytes:   up,
				DownlinkBytes: down,
				BilledBytes:   billed,
				PeakUpBPS:     maxInt64(0, d.PeakUpBPS),
				PeakDownBPS:   maxInt64(0, d.PeakDownBPS),
			}); herr != nil {
				return herr
			}
		}
		hourUp += up
		hourDown += down
		hourBilled += billed

		peakBPS := maxInt64(maxInt64(0, d.PeakUpBPS), maxInt64(0, d.PeakDownBPS))
		uniqueIPs := make([]string, 0, len(d.OnlineIPs))
		seenIP := make(map[string]struct{}, len(d.OnlineIPs))
		for _, rawIP := range d.OnlineIPs {
			ip := strings.TrimSpace(rawIP)
			if ip == "" {
				continue
			}
			if _, dup := seenIP[ip]; dup {
				continue
			}
			seenIP[ip] = struct{}{}
			uniqueIPs = append(uniqueIPs, ip)
		}
		if len(uniqueIPs) == 0 {
			if len(d.Hops) > 0 && (up > 0 || down > 0 || billed > 0) {
				for _, hop := range d.Hops {
					if err := s.store.UpsertIPHop(ctx, IPHopUpsert{
						LedgerDate:    ledgerDate,
						ServerID:      report.ServerID,
						Username:      username,
						UserPackageID: upID,
						InboundID:     inboundID,
						ClientIP:      "",
						IPRegion:      "",
						HopIndex:      hop.HopIndex,
						HopServerID:   hop.HopServerID,
						UplinkBytes:   up,
						DownlinkBytes: down,
						BilledBytes:   billed,
						ConnCount:     d.ActiveConns,
						PeakBPS:       peakBPS,
						SeenAt:        ts,
					}); err != nil {
						return err
					}
				}
			}
		} else {
			hops := d.Hops
			if len(hops) == 0 {
				hops = []HopEntry{{HopIndex: 0, HopServerID: report.ServerID}}
			}
			ipCount := len(uniqueIPs)
			for idx, ip := range uniqueIPs {
				region := s.resolver.Resolve(ip)
				ipUp := splitShare(up, idx, ipCount)
				ipDown := splitShare(down, idx, ipCount)
				ipBilled := splitShare(billed, idx, ipCount)
				for _, hop := range hops {
					if err := s.store.UpsertIPHop(ctx, IPHopUpsert{
						LedgerDate:    ledgerDate,
						ServerID:      report.ServerID,
						Username:      username,
						UserPackageID: upID,
						InboundID:     inboundID,
						ClientIP:      ip,
						IPRegion:      region,
						HopIndex:      hop.HopIndex,
						HopServerID:   hop.HopServerID,
						UplinkBytes:   ipUp,
						DownlinkBytes: ipDown,
						BilledBytes:   ipBilled,
						ConnCount:     d.ActiveConns,
						PeakBPS:       peakBPS,
						SeenAt:        ts,
					}); err != nil {
						return err
					}
				}
			}
		}
	}

	// Reconcile server /proc/net/dev delta vs sum of Xray inbound deltas.
	nicTotal := maxInt64(0, report.NICDelta.RXBytes) + maxInt64(0, report.NICDelta.TXBytes)
	if nicTotal > 0 {
		xrayTotal := inboundSumBytes
		if len(report.InboundDeltas) == 0 {
			xrayTotal = userSumBytes
		}
		unattributed := nicTotal - xrayTotal
		if err := s.store.UpsertDailyLedger(ctx, DailyLedgerUpsert{
			LedgerDate:        ledgerDate,
			ServerID:          report.ServerID,
			Username:          "",
			UserPackageID:     0,
			InboundID:         0,
			ForwardChainID:    NICReconcileChainID,
			UnattributedBytes: unattributed,
		}); err != nil {
			return err
		}
	}

	if hourUp > 0 || hourDown > 0 || hourBilled > 0 {
		// P0-01: Update in-memory hourly trend cache strictly after any enclosing tx commits.
		if storage.TxFromContext(ctx) != nil {
			hk, hu, hd, hb := hourKey, hourUp, hourDown, hourBilled
			if !storage.OnTxCommit(ctx, func() { s.recordHourly(hk, hu, hd, hb) }) {
				s.recordHourly(hk, hu, hd, hb)
			}
		} else {
			s.recordHourly(hourKey, hourUp, hourDown, hourBilled)
		}
	}
	return nil
}

func (s *Service) recordHourly(bucket string, up, down, billed int64) {
	s.hourlyMu.Lock()
	defer s.hourlyMu.Unlock()
	pt := s.hourlyBuckets[bucket]
	pt.Bucket = bucket
	pt.UplinkBytes += up
	pt.DownlinkBytes += down
	pt.BilledBytes += billed
	s.hourlyBuckets[bucket] = pt

	if len(s.hourlyBuckets) > maxHourlyBuckets {
		keys := make([]string, 0, len(s.hourlyBuckets))
		for k := range s.hourlyBuckets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i := 0; i < len(keys)-maxHourlyBuckets; i++ {
			delete(s.hourlyBuckets, keys[i])
		}
	}
}

// GetOverview returns Dashboard View 1: global totals, active users, online IPs, daily & hourly trends.
func (s *Service) GetOverview(ctx context.Context, f Filter) (*OverviewView, error) {
	view, err := s.store.GetOverviewTotals(ctx, f)
	if err != nil {
		return nil, err
	}
	daily, err := s.store.ListDailyTrend(ctx, f)
	if err != nil {
		return nil, err
	}
	view.DailyTrend = daily

	s.hourlyMu.RLock()
	hourly := make([]TrendPoint, 0, len(s.hourlyBuckets))
	for _, pt := range s.hourlyBuckets {
		hourly = append(hourly, pt)
	}
	s.hourlyMu.RUnlock()
	sort.Slice(hourly, func(i, j int) bool { return hourly[i].Bucket < hourly[j].Bucket })
	view.HourlyTrend = hourly
	return &view, nil
}

// GetServerQuotaForecast returns Dashboard View 2: OLS linear regression exhaust prediction scatter plot.
func (s *Service) GetServerQuotaForecast(ctx context.Context, lookbackDays int) (*QuotaForecastView, error) {
	if lookbackDays <= 0 {
		lookbackDays = 7
	}
	if lookbackDays > 90 {
		lookbackDays = 90
	}
	now := s.now()
	endDate := now.Format(dateLayout)
	startDate := now.AddDate(0, 0, -(lookbackDays - 1)).Format(dateLayout)

	records, err := s.store.ListServerQuotaRecords(ctx)
	if err != nil {
		return nil, err
	}
	forecasts := make([]ServerQuotaForecast, 0, len(records))
	for _, rec := range records {
		used := directionalBytes(rec.TrafficDirection, rec.UsedUpBytes, rec.UsedDownBytes)
		usage, err := s.store.ListServerDailyUsage(ctx, rec.ServerID, startDate, endDate)
		if err != nil {
			return nil, err
		}
		slope, r2 := ComputeLinearBurnRate(usage, startDate, lookbackDays)
		forecasts = append(forecasts, buildQuotaForecast(rec, used, slope, r2, now))
	}
	return &QuotaForecastView{
		LookbackDays: lookbackDays,
		GeneratedAt:  now,
		Servers:      forecasts,
	}, nil
}

func directionalBytes(dir string, up, down int64) int64 {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "up":
		return up
	case "down":
		return down
	case "max":
		if up > down {
			return up
		}
		return down
	default:
		return up + down
	}
}

// ComputeLinearBurnRate fits an ordinary least-squares line to cumulative daily usage across lookbackDays.
// Returns daily burn rate (bytes/day, clamped >= 0) and R^2 goodness-of-fit in [0, 1].
func ComputeLinearBurnRate(points []DailyUsagePoint, startDate string, lookbackDays int) (float64, float64) {
	if len(points) == 0 || lookbackDays <= 0 {
		return 0, 0
	}
	byDate := make(map[string]int64, len(points))
	for _, p := range points {
		byDate[p.Date] += maxInt64(0, p.Bytes)
	}
	start, err := time.Parse(dateLayout, startDate)
	if err != nil {
		return 0, 0
	}
	xs := make([]float64, lookbackDays)
	ys := make([]float64, lookbackDays)
	var cum float64
	for i := 0; i < lookbackDays; i++ {
		d := start.AddDate(0, 0, i).Format(dateLayout)
		cum += float64(byDate[d])
		xs[i] = float64(i + 1)
		ys[i] = cum
	}
	if cum <= 0 {
		return 0, 0
	}
	if lookbackDays == 1 {
		return cum, 1
	}

	var sumX, sumY float64
	n := float64(lookbackDays)
	for i := 0; i < lookbackDays; i++ {
		sumX += xs[i]
		sumY += ys[i]
	}
	meanX := sumX / n
	meanY := sumY / n
	var num, den float64
	for i := 0; i < lookbackDays; i++ {
		dx := xs[i] - meanX
		num += dx * (ys[i] - meanY)
		den += dx * dx
	}
	if den == 0 {
		return cum / n, 0
	}
	slope := num / den
	if slope < 0 {
		slope = 0
	}
	intercept := meanY - slope*meanX

	var ssRes, ssTot float64
	for i := 0; i < lookbackDays; i++ {
		pred := slope*xs[i] + intercept
		errY := ys[i] - pred
		ssRes += errY * errY
		dy := ys[i] - meanY
		ssTot += dy * dy
	}
	r2 := 1.0
	if ssTot > 0 {
		r2 = 1 - ssRes/ssTot
		if r2 < 0 {
			r2 = 0
		}
		if r2 > 1 {
			r2 = 1
		}
	}
	return math.Round(slope*100) / 100, math.Round(r2*10000) / 10000
}

func buildQuotaForecast(rec ServerQuotaRecord, used int64, dailyBurn, r2 float64, now time.Time) ServerQuotaForecast {
	f := ServerQuotaForecast{
		ServerID:         rec.ServerID,
		ServerName:       rec.ServerName,
		TrafficDirection: rec.TrafficDirection,
		LimitBytes:       rec.LimitBytes,
		UsedBytes:        used,
		DailyBurnBytes:   dailyBurn,
		RSquared:         r2,
	}
	if rec.LimitBytes <= 0 {
		f.Unlimited = true
		f.RiskLevel = "unlimited"
		return f
	}
	rem := rec.LimitBytes - used
	if rem < 0 {
		rem = 0
	}
	f.RemainingBytes = rem
	f.UsagePct = math.Round(float64(used)*10000/float64(rec.LimitBytes)) / 100

	if rem == 0 {
		zero := 0.0
		exp := now
		f.RemainingDays = &zero
		f.PredictedExhaustAt = &exp
		f.RiskLevel = "exhausted"
		return f
	}
	if dailyBurn <= 0 {
		f.RiskLevel = "safe"
		return f
	}
	remDays := float64(rem) / dailyBurn
	remDaysRounded := math.Round(remDays*100) / 100
	exp := now.Add(time.Duration(remDays * 24 * float64(time.Hour)))
	f.RemainingDays = &remDaysRounded
	f.PredictedExhaustAt = &exp
	switch {
	case remDays <= 3:
		f.RiskLevel = "critical"
	case remDays <= 7:
		f.RiskLevel = "warning"
	case remDays <= 30:
		f.RiskLevel = "watch"
	default:
		f.RiskLevel = "safe"
	}
	return f
}

// GetRenewalCalendar returns Dashboard View 3: next 60 days of expiring user_packages and resetting servers.
func (s *Service) GetRenewalCalendar(ctx context.Context, days int) (*RenewalCalendarView, error) {
	if days <= 0 {
		days = 60
	}
	if days > 365 {
		days = 365
	}
	now := s.now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, days).Add(-time.Nanosecond)

	expiring, err := s.store.ListExpiringUserPackages(ctx, start, end)
	if err != nil {
		return nil, err
	}
	servers, err := s.store.ListServerQuotaRecords(ctx)
	if err != nil {
		return nil, err
	}

	dayMap := make(map[string]*CalendarDay, days)
	calendar := make([]CalendarDay, 0, days)
	for i := 0; i < days; i++ {
		d := start.AddDate(0, 0, i)
		key := d.Format(dateLayout)
		calendar = append(calendar, CalendarDay{Date: key})
	}
	for i := range calendar {
		dayMap[calendar[i].Date] = &calendar[i]
	}

	for _, rec := range expiring {
		key := rec.ExpiresAt.UTC().Format(dateLayout)
		if day, ok := dayMap[key]; ok {
			day.ExpiringCount++
			day.ExpiringUsers = append(day.ExpiringUsers, CalendarExpiringUser{
				UserPackageID: rec.UserPackageID,
				Username:      rec.Username,
				Label:         rec.Label,
				PackageName:   rec.PackageName,
				ExpiresAt:     rec.ExpiresAt.UTC().Format(time.RFC3339),
			})
		}
	}

	for i := range calendar {
		d := start.AddDate(0, 0, i)
		dateKey := calendar[i].Date
		for _, srv := range servers {
			if serverResetsOnDate(srv.ResetCycle, srv.ResetDay, d) {
				calendar[i].ResetServerCount++
				calendar[i].ResetServerNames = append(calendar[i].ResetServerNames, srv.ServerName)
			}
			if srv.ExpiresAt != nil && srv.ExpiresAt.UTC().Format(dateLayout) == dateKey {
				calendar[i].RenewServerCount++
				calendar[i].RenewingServers = append(calendar[i].RenewingServers, CalendarRenewingServer{
					ServerID:        srv.ServerID,
					ServerName:      srv.ServerName,
					ExpiresAt:       srv.ExpiresAt.UTC().Format(time.RFC3339),
					RenewalPrice:    srv.RenewalPrice,
					RenewalCurrency: srv.RenewalCurrency,
					RenewalCycle:    srv.RenewalCycle,
				})
			}
		}
	}

	return &RenewalCalendarView{
		StartDate: start.Format(dateLayout),
		Days:      days,
		Calendar:  calendar,
	}, nil
}

func serverResetsOnDate(cycle string, resetDay int, d time.Time) bool {
	if resetDay < 1 {
		resetDay = 1
	}
	lastDay := time.Date(d.Year(), d.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	clamped := resetDay
	if clamped > lastDay {
		clamped = lastDay
	}
	switch strings.ToLower(strings.TrimSpace(cycle)) {
	case "daily":
		return true
	case "weekly":
		wd := (resetDay - 1) % 7
		return int(d.Weekday()) == wd
	case "monthly":
		return d.Day() == clamped
	case "quarterly":
		return d.Month()%3 == 1 && d.Day() == clamped
	case "yearly":
		return d.Month() == time.January && d.Day() == clamped
	default:
		return false
	}
}

// GetNodeTreemap returns Dashboard View 4: Server -> Xray Inbound hierarchy with raw and billed share percentages.
func (s *Service) GetNodeTreemap(ctx context.Context, f Filter) (*NodeTreemapView, error) {
	servers, rawTotal, billedTotal, err := s.store.ListNodeTreemapRows(ctx, f)
	if err != nil {
		return nil, err
	}
	return &NodeTreemapView{
		StartDate:        f.StartDate,
		EndDate:          f.EndDate,
		TotalRawBytes:    rawTotal,
		TotalBilledBytes: billedTotal,
		Servers:          servers,
	}, nil
}

// QueryLedger queries any of the 8 dimensions with filters and pagination.
func (s *Service) QueryLedger(ctx context.Context, f Filter) (*LedgerPage, error) {
	return s.store.QueryLedger(ctx, f)
}

// SanitizeCSVCell neutralizes spreadsheet formula injection (Excel/WPS/LibreOffice)
// by prepending a single quote "'" when a cell starts with '=', '+', '-', '@', '\t', or '\r'
// (including after leading ASCII spaces).
func SanitizeCSVCell(s string) string {
	if s == "" {
		return ""
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	trimmed := strings.TrimLeft(s, " ")
	if trimmed != "" {
		switch trimmed[0] {
		case '=', '+', '-', '@', '\t', '\r':
			return "'" + s
		}
	}
	return s
}

func sanitizeCSVRow(row []string) []string {
	out := make([]string, len(row))
	for i, cell := range row {
		out[i] = SanitizeCSVCell(cell)
	}
	return out
}

// WriteLedgerCSV streams ledger rows for the selected dimension to w as RFC 4180 CSV
// with optional UTF-8 BOM and strict formula-injection neutralization on every cell.
func (s *Service) WriteLedgerCSV(ctx context.Context, w io.Writer, f Filter, includeBOM bool) error {
	if includeBOM {
		if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
			return err
		}
	}
	cw := csv.NewWriter(w)
	dim := strings.ToLower(strings.TrimSpace(f.Dimension))
	if dim == "" {
		dim = DimServer
	}

	hourly := dim == DimPeakSpeed && strings.EqualFold(strings.TrimSpace(f.Granularity), "hourly")
	header := csvHeaderForDimension(dim)
	if hourly {
		header = []string{"ledger_hour", "server_id", "server_name", "username", "user_package_id", "inbound_id", "inbound_tag", "peak_up_bps", "peak_down_bps", "peak_bps", "uplink_bytes", "downlink_bytes", "billed_bytes"}
	}
	if header == nil {
		return fmt.Errorf("%w: %q", ErrInvalidDimension, dim)
	}
	if err := cw.Write(sanitizeCSVRow(header)); err != nil {
		return err
	}

	// Stream across pages of 500 rows to avoid unbounded memory usage.
	f.Dimension = dim
	f.PageSize = 500
	for page := 1; ; page++ {
		f.Page = page
		res, err := s.store.QueryLedger(ctx, f)
		if err != nil {
			return err
		}
		for _, row := range res.Rows {
			vals := csvValuesForRow(dim, row)
			if hourly {
				vals = []string{row.LedgerHour, i64(row.ServerID), row.ServerName, row.Username, i64(row.UserPackageID), i64(row.InboundID), row.InboundTag, i64(row.PeakUpBPS), i64(row.PeakDownBPS), i64(row.PeakBPS), i64(row.UplinkBytes), i64(row.DownlinkBytes), i64(row.BilledBytes)}
			}
			if err := cw.Write(sanitizeCSVRow(vals)); err != nil {
				return err
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return err
		}
		if len(res.Rows) == 0 || page*f.PageSize >= res.Total {
			break
		}
	}
	return nil
}

func csvHeaderForDimension(dim string) []string {
	switch dim {
	case DimServer:
		return []string{"server_id", "server_name", "uplink_bytes", "downlink_bytes", "billed_bytes", "peak_up_bps", "peak_down_bps"}
	case DimUser:
		return []string{"username", "user_package_id", "uplink_bytes", "downlink_bytes", "billed_bytes", "peak_up_bps", "peak_down_bps"}
	case DimNode:
		return []string{"server_id", "server_name", "inbound_id", "inbound_tag", "uplink_bytes", "downlink_bytes", "billed_bytes", "peak_up_bps", "peak_down_bps"}
	case DimIP:
		return []string{"client_ip", "ip_region", "username", "user_package_id", "uplink_bytes", "downlink_bytes", "conn_count", "peak_bps"}
	case DimPeakSpeed:
		return []string{"server_id", "server_name", "username", "user_package_id", "inbound_id", "inbound_tag", "peak_up_bps", "peak_down_bps", "peak_bps", "uplink_bytes", "downlink_bytes", "billed_bytes"}
	case DimForward:
		return []string{"forward_chain_id", "server_id", "server_name", "uplink_bytes", "downlink_bytes", "billed_bytes"}
	case DimHopChain:
		return []string{"server_id", "server_name", "hop_index", "hop_server_id", "username", "user_package_id", "uplink_bytes", "downlink_bytes", "billed_bytes", "conn_count", "peak_bps"}
	case DimUnattributed:
		return []string{"ledger_date", "server_id", "server_name", "xray_total_bytes", "nic_total_bytes", "unattributed_bytes", "unattributed_ratio_pct"}
	default:
		return nil
	}
}

func csvValuesForRow(dim string, r LedgerRow) []string {
	switch dim {
	case DimServer:
		return []string{i64(r.ServerID), r.ServerName, i64(r.UplinkBytes), i64(r.DownlinkBytes), i64(r.BilledBytes), i64(r.PeakUpBPS), i64(r.PeakDownBPS)}
	case DimUser:
		return []string{r.Username, i64(r.UserPackageID), i64(r.UplinkBytes), i64(r.DownlinkBytes), i64(r.BilledBytes), i64(r.PeakUpBPS), i64(r.PeakDownBPS)}
	case DimNode:
		return []string{i64(r.ServerID), r.ServerName, i64(r.InboundID), r.InboundTag, i64(r.UplinkBytes), i64(r.DownlinkBytes), i64(r.BilledBytes), i64(r.PeakUpBPS), i64(r.PeakDownBPS)}
	case DimIP:
		return []string{r.ClientIP, r.IPRegion, r.Username, i64(r.UserPackageID), i64(r.UplinkBytes), i64(r.DownlinkBytes), strconv.Itoa(r.ConnCount), i64(r.PeakBPS)}
	case DimPeakSpeed:
		return []string{i64(r.ServerID), r.ServerName, r.Username, i64(r.UserPackageID), i64(r.InboundID), r.InboundTag, i64(r.PeakUpBPS), i64(r.PeakDownBPS), i64(r.PeakBPS), i64(r.UplinkBytes), i64(r.DownlinkBytes), i64(r.BilledBytes)}
	case DimForward:
		return []string{r.ForwardChainID, i64(r.ServerID), r.ServerName, i64(r.UplinkBytes), i64(r.DownlinkBytes), i64(r.BilledBytes)}
	case DimHopChain:
		return []string{i64(r.ServerID), r.ServerName, strconv.Itoa(r.HopIndex), i64(r.HopServerID), r.Username, i64(r.UserPackageID), i64(r.UplinkBytes), i64(r.DownlinkBytes), i64(r.BilledBytes), strconv.Itoa(r.ConnCount), i64(r.PeakBPS)}
	case DimUnattributed:
		return []string{r.LedgerDate, i64(r.ServerID), r.ServerName, i64(r.XrayTotalBytes), i64(r.NICTotalBytes), i64(r.UnattributedBytes), fmt.Sprintf("%.2f", r.UnattributedRatioPct)}
	default:
		return nil
	}
}

func i64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func splitShare(total int64, idx, count int) int64 {
	if total <= 0 || count <= 0 {
		return 0
	}
	base := total / int64(count)
	if int64(idx) < total%int64(count) {
		return base + 1
	}
	return base
}
