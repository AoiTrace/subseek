package ledger

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

type countingLedgerStore struct {
	*SQLStore
	resolveInboundCalls atomic.Int32
	hourlyErr           error
}

func (c *countingLedgerStore) ResolveInboundID(ctx context.Context, serverID int64, tag string) (int64, error) {
	c.resolveInboundCalls.Add(1)
	return c.SQLStore.ResolveInboundID(ctx, serverID, tag)
}

func (c *countingLedgerStore) UpsertHourlyLedger(ctx context.Context, row HourlyLedgerUpsert) error {
	if c.hourlyErr != nil {
		return c.hourlyErr
	}
	return c.SQLStore.UpsertHourlyLedger(ctx, row)
}

func TestRemediation71InboundIDCacheAndHourlyErrorPropagated(t *testing.T) {
	ctx := context.Background()
	db := setupLedgerDB(t)
	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)

	cs := &countingLedgerStore{SQLStore: NewSQLStore(db)}
	svc := NewService(cs, nil, WithClock(func() time.Time { return now }))

	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{Email: "p1-alice", InboundTag: "vless-hk", UpBytes: 10, DownBytes: 20, BilledBytes: 30, BilledKnown: true},
			{Email: "p2-bob", InboundTag: "vless-hk", UpBytes: 10, DownBytes: 20, BilledBytes: 30, BilledKnown: true},
			{Email: "p1-alice", InboundTag: "vless-hk", UpBytes: 5, DownBytes: 5, BilledBytes: 10, BilledKnown: true},
		},
	}); err != nil {
		t.Fatalf("IngestStatsReport: %v", err)
	}
	if got := cs.resolveInboundCalls.Load(); got != 1 {
		t.Fatalf("7.1 BUG: expected ResolveInboundID called 1 time with per-report cache, got %d", got)
	}

	cs.hourlyErr = errors.New("hourly insert failed")
	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{Email: "p1-alice", InboundTag: "vless-hk", UpBytes: 1, DownBytes: 1, BilledBytes: 2, BilledKnown: true},
		},
	}); err == nil {
		t.Fatalf("expected UpsertHourlyLedger error to be returned, got nil")
	}
}

func TestHopChainLedgerReportsBilledBytesAndZeroOnLanding(t *testing.T) {
	ctx := context.Background()
	db := setupLedgerDB(t)
	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)

	svc := NewService(NewSQLStore(db), nil, WithClock(func() time.Time { return now }))
	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{
				Username: "alice", UserPackageID: 1, InboundTag: "vless-hk",
				UpBytes: 100, DownBytes: 200, BilledBytes: 300, BilledKnown: true,
				OnlineIPs: []string{"203.0.113.1"},
				Hops:      []HopEntry{{HopIndex: 0, HopServerID: 1}},
			},
			{
				Username: "alice", UserPackageID: 1, InboundTag: "vless-hk",
				UpBytes: 100, DownBytes: 200, BilledBytes: 0, BilledKnown: true,
				OnlineIPs: []string{"203.0.113.1"},
				Hops:      []HopEntry{{HopIndex: 1, HopServerID: 2}},
			},
		},
	}); err != nil {
		t.Fatalf("IngestStatsReport: %v", err)
	}
	page, err := svc.QueryLedger(ctx, Filter{Dimension: DimHopChain})
	if err != nil {
		t.Fatalf("QueryLedger hop_chain: %v", err)
	}
	if len(page.Rows) != 2 {
		t.Fatalf("expected 2 hop_chain rows, got %d: %+v", len(page.Rows), page.Rows)
	}
	var hop0, hop1 *LedgerRow
	for i := range page.Rows {
		if page.Rows[i].HopIndex == 0 {
			hop0 = &page.Rows[i]
		} else if page.Rows[i].HopIndex == 1 {
			hop1 = &page.Rows[i]
		}
	}
	if hop0 == nil || hop0.BilledBytes != 300 {
		t.Fatalf("expected hop 0 billed_bytes=300, got %+v", hop0)
	}
	if hop1 == nil || hop1.BilledBytes != 0 {
		t.Fatalf("expected landing hop 1 billed_bytes=0, got %+v", hop1)
	}
}

func TestHopChainLedgerProjectsAndIsolatesUserPackageID(t *testing.T) {
	ctx := context.Background()
	db := setupLedgerDB(t)
	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)

	svc := NewService(NewSQLStore(db), nil, WithClock(func() time.Time { return now }))
	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{
				Username: "alice", UserPackageID: 1, InboundTag: "vless-hk",
				UpBytes: 100, DownBytes: 200, BilledBytes: 300, BilledKnown: true,
				OnlineIPs: []string{"203.0.113.1"},
				Hops:      []HopEntry{{HopIndex: 0, HopServerID: 1}},
			},
			{
				Username: "alice", UserPackageID: 1, InboundTag: "vless-hk",
				UpBytes: 100, DownBytes: 200, BilledBytes: 0, BilledKnown: true,
				OnlineIPs: []string{"203.0.113.1"},
				Hops:      []HopEntry{{HopIndex: 1, HopServerID: 2}},
			},
			{
				Username: "alice", UserPackageID: 2, InboundTag: "vless-hk",
				UpBytes: 100, DownBytes: 200, BilledBytes: 300, BilledKnown: true,
				OnlineIPs: []string{"203.0.113.1"},
				Hops:      []HopEntry{{HopIndex: 1, HopServerID: 2}},
			},
		},
	}); err != nil {
		t.Fatalf("IngestStatsReport: %v", err)
	}

	page, err := svc.QueryLedger(ctx, Filter{Dimension: DimHopChain})
	if err != nil {
		t.Fatalf("QueryLedger hop_chain: %v", err)
	}
	if page.Total != 3 || len(page.Rows) != 3 {
		t.Fatalf("expected 3 isolated hop_chain rows (not merged across user_package_id), got total=%d rows=%+v", page.Total, page.Rows)
	}
	var pkg1Hop0, pkg1Hop1, pkg2Hop1 *LedgerRow
	for i := range page.Rows {
		r := &page.Rows[i]
		switch {
		case r.UserPackageID == 1 && r.HopIndex == 0:
			pkg1Hop0 = r
		case r.UserPackageID == 1 && r.HopIndex == 1:
			pkg1Hop1 = r
		case r.UserPackageID == 2 && r.HopIndex == 1:
			pkg2Hop1 = r
		}
	}
	if pkg1Hop0 == nil || pkg1Hop0.BilledBytes != 300 {
		t.Fatalf("expected pkg 1 hop 0 billed_bytes=300, got %+v (all=%+v)", pkg1Hop0, page.Rows)
	}
	if pkg1Hop1 == nil || pkg1Hop1.UplinkBytes != 100 || pkg1Hop1.DownlinkBytes != 200 || pkg1Hop1.BilledBytes != 0 {
		t.Fatalf("expected pkg 1 hop 1 unbilled (100/200, billed=0), got %+v (all=%+v)", pkg1Hop1, page.Rows)
	}
	if pkg2Hop1 == nil || pkg2Hop1.UplinkBytes != 100 || pkg2Hop1.DownlinkBytes != 200 || pkg2Hop1.BilledBytes != 300 {
		t.Fatalf("expected pkg 2 hop 1 billed (100/200, billed=300), got %+v (all=%+v)", pkg2Hop1, page.Rows)
	}
}

func TestHopChainExportCSVIncludesUserPackageIDAndBilledBytes(t *testing.T) {
	ctx := context.Background()
	db := setupLedgerDB(t)
	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)

	svc := NewService(NewSQLStore(db), nil, WithClock(func() time.Time { return now }))
	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{
				Username: "alice", UserPackageID: 1, InboundTag: "vless-hk",
				UpBytes: 100, DownBytes: 200, BilledBytes: 300, BilledKnown: true,
				OnlineIPs: []string{"203.0.113.1"},
				Hops:      []HopEntry{{HopIndex: 0, HopServerID: 1}},
			},
			{
				Username: "alice", UserPackageID: 1, InboundTag: "vless-hk",
				UpBytes: 100, DownBytes: 200, BilledBytes: 0, BilledKnown: true,
				OnlineIPs: []string{"203.0.113.1"},
				Hops:      []HopEntry{{HopIndex: 1, HopServerID: 2}},
			},
			{
				Username: "alice", UserPackageID: 2, InboundTag: "vless-hk",
				UpBytes: 100, DownBytes: 200, BilledBytes: 300, BilledKnown: true,
				OnlineIPs: []string{"203.0.113.1"},
				Hops:      []HopEntry{{HopIndex: 1, HopServerID: 2}},
			},
		},
	}); err != nil {
		t.Fatalf("IngestStatsReport: %v", err)
	}

	var buf bytes.Buffer
	if err := svc.WriteLedgerCSV(ctx, &buf, Filter{Dimension: DimHopChain}, false); err != nil {
		t.Fatalf("WriteLedgerCSV hop_chain: %v", err)
	}
	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	wantHeader := []string{
		"server_id", "server_name", "hop_index", "hop_server_id", "username",
		"user_package_id", "uplink_bytes", "downlink_bytes", "billed_bytes",
		"conn_count", "peak_bps",
	}
	if len(records) != 4 {
		t.Fatalf("expected header + 3 rows, got %d records: %v", len(records), records)
	}
	if !slices.Equal(records[0], wantHeader) {
		t.Fatalf("CSV header mismatch:\ngot:  %v\nwant: %v", records[0], wantHeader)
	}

	type rowKey struct {
		hopIndex      string
		userPackageID string
	}
	byKey := make(map[rowKey][]string, 3)
	for _, rec := range records[1:] {
		if len(rec) != len(wantHeader) {
			t.Fatalf("row length mismatch: got %d (%v), want %d", len(rec), rec, len(wantHeader))
		}
		byKey[rowKey{hopIndex: rec[2], userPackageID: rec[5]}] = rec
	}

	for _, want := range []struct {
		hopIndex      string
		userPackageID string
		uplink        string
		downlink      string
		billed        string
	}{
		{hopIndex: "0", userPackageID: "1", uplink: "100", downlink: "200", billed: "300"},
		{hopIndex: "1", userPackageID: "1", uplink: "100", downlink: "200", billed: "0"},
		{hopIndex: "1", userPackageID: "2", uplink: "100", downlink: "200", billed: "300"},
	} {
		rec, ok := byKey[rowKey{hopIndex: want.hopIndex, userPackageID: want.userPackageID}]
		if !ok {
			t.Fatalf("missing CSV row for hop_index=%s user_package_id=%s in %v", want.hopIndex, want.userPackageID, records[1:])
		}
		if rec[4] != "alice" || rec[6] != want.uplink || rec[7] != want.downlink || rec[8] != want.billed {
			t.Fatalf("unexpected row for hop_index=%s user_package_id=%s: got %v", want.hopIndex, want.userPackageID, rec)
		}
	}
}

func TestHopChainConservesBytesWhenOnlineIPsEmptyAndExcludesEmptyIPFromDimIP(t *testing.T) {
	ctx := context.Background()
	db := setupLedgerDB(t)
	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)

	svc := NewService(NewSQLStore(db), nil, WithClock(func() time.Time { return now }))
	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{
				Username: "alice", UserPackageID: 1, InboundTag: "vless-hk",
				UpBytes: 1000, DownBytes: 2000, BilledBytes: 3000, BilledKnown: true,
				OnlineIPs: nil,
				Hops:      []HopEntry{{HopIndex: 0, HopServerID: 1}},
			},
			{
				Username: "alice", UserPackageID: 1, InboundTag: "vless-hk",
				UpBytes: 1000, DownBytes: 2000, BilledBytes: 0, BilledKnown: true,
				OnlineIPs: nil,
				Hops:      []HopEntry{{HopIndex: 1, HopServerID: 2}},
			},
			// Non-forward Xray delta with empty OnlineIPs and no explicit Hops should not leak into DimIP either.
			{
				Username: "bob", UserPackageID: 2, InboundTag: "vless-hk",
				UpBytes: 50, DownBytes: 50, BilledBytes: 100, BilledKnown: true,
				OnlineIPs: nil,
			},
		},
	}); err != nil {
		t.Fatalf("IngestStatsReport: %v", err)
	}

	hopPage, err := svc.QueryLedger(ctx, Filter{Dimension: DimHopChain})
	if err != nil {
		t.Fatalf("QueryLedger hop_chain: %v", err)
	}
	if hopPage.Total != 2 || len(hopPage.Rows) != 2 {
		t.Fatalf("expected 2 hop_chain rows, got total=%d rows=%+v", hopPage.Total, hopPage.Rows)
	}
	var hop0, hop1 *LedgerRow
	for i := range hopPage.Rows {
		r := &hopPage.Rows[i]
		if r.HopIndex == 0 && r.HopServerID == 1 {
			hop0 = r
		} else if r.HopIndex == 1 && r.HopServerID == 2 {
			hop1 = r
		}
	}
	if hop0 == nil || hop0.UplinkBytes != 1000 || hop0.DownlinkBytes != 2000 || hop0.BilledBytes != 3000 {
		t.Fatalf("expected hop 0 exact 1000/2000/3000, got %+v", hop0)
	}
	if hop1 == nil || hop1.UplinkBytes != 1000 || hop1.DownlinkBytes != 2000 || hop1.BilledBytes != 0 {
		t.Fatalf("expected hop 1 exact 1000/2000/0, got %+v", hop1)
	}

	ipPage, err := svc.QueryLedger(ctx, Filter{Dimension: DimIP})
	if err != nil {
		t.Fatalf("QueryLedger ip: %v", err)
	}
	if ipPage.Total != 0 || len(ipPage.Rows) != 0 {
		t.Fatalf("expected empty client_ip excluded from DimIP, got total=%d rows=%+v", ipPage.Total, ipPage.Rows)
	}
	ov, err := svc.GetOverview(ctx, Filter{})
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if ov.OnlineIPs != 0 {
		t.Fatalf("expected overview online_ips=0 when only empty client_ip rows exist, got %d", ov.OnlineIPs)
	}
}

func TestHopChainAndDimIPDoNotMultiplyBytesAcrossMultipleOnlineIPs(t *testing.T) {
	ctx := context.Background()
	db := setupLedgerDB(t)
	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)

	svc := NewService(NewSQLStore(db), nil, WithClock(func() time.Time { return now }))
	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{
				Username: "alice", UserPackageID: 1, InboundTag: "vless-hk",
				UpBytes: 1000, DownBytes: 2000, BilledBytes: 3000, BilledKnown: true,
				OnlineIPs: []string{"1.1.1.1", " 1.1.1.1 ", "", "8.8.8.8", "9.9.9.9"},
				Hops:      []HopEntry{{HopIndex: 0, HopServerID: 1}},
			},
		},
	}); err != nil {
		t.Fatalf("IngestStatsReport: %v", err)
	}

	hopPage, err := svc.QueryLedger(ctx, Filter{Dimension: DimHopChain})
	if err != nil {
		t.Fatalf("QueryLedger hop_chain: %v", err)
	}
	if hopPage.Total != 1 || len(hopPage.Rows) != 1 {
		t.Fatalf("expected 1 hop_chain row, got total=%d rows=%+v", hopPage.Total, hopPage.Rows)
	}
	gotHop := hopPage.Rows[0]
	if gotHop.UplinkBytes != 1000 || gotHop.DownlinkBytes != 2000 || gotHop.BilledBytes != 3000 {
		t.Fatalf("expected hop_chain exact 1000/2000/3000 without Kx inflation, got %+v", gotHop)
	}

	ipPage, err := svc.QueryLedger(ctx, Filter{Dimension: DimIP})
	if err != nil {
		t.Fatalf("QueryLedger ip: %v", err)
	}
	if ipPage.Total != 3 || len(ipPage.Rows) != 3 {
		t.Fatalf("expected 3 distinct DimIP rows, got total=%d rows=%+v", ipPage.Total, ipPage.Rows)
	}
	var sumUp, sumDown int64
	for _, r := range ipPage.Rows {
		sumUp += r.UplinkBytes
		sumDown += r.DownlinkBytes
	}
	if sumUp != 1000 || sumDown != 2000 {
		t.Fatalf("expected DimIP rows to sum to exact 1000/2000, got up=%d down=%d rows=%+v", sumUp, sumDown, ipPage.Rows)
	}
}

func TestDimIPCountMatchesMultiPackageUserRowsAndCSV(t *testing.T) {
	ctx := context.Background()
	db := setupLedgerDB(t)
	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)

	if _, err := db.ExecContext(ctx, `
		INSERT INTO user_packages (id, username, package_id, label, credential_email, status, expires_at) VALUES
			(101, 'alice', 1, 'Alice-101', 'p101-alice', 'active', '2099-01-01 00:00:00'),
			(202, 'alice', 1, 'Alice-202', 'p202-alice', 'active', '2099-01-01 00:00:00');
	`); err != nil {
		t.Fatal(err)
	}

	svc := NewService(NewSQLStore(db), nil, WithClock(func() time.Time { return now }))
	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{
				Username: "alice", UserPackageID: 101, InboundTag: "vless-hk",
				UpBytes: 100, DownBytes: 200, BilledBytes: 300, BilledKnown: true,
				OnlineIPs: []string{"1.1.1.1"},
			},
			{
				Username: "alice", UserPackageID: 202, InboundTag: "vless-hk",
				UpBytes: 400, DownBytes: 500, BilledBytes: 900, BilledKnown: true,
				OnlineIPs: []string{"1.1.1.1"},
			},
		},
	}); err != nil {
		t.Fatalf("IngestStatsReport: %v", err)
	}

	page, err := svc.QueryLedger(ctx, Filter{Dimension: DimIP})
	if err != nil {
		t.Fatalf("QueryLedger ip: %v", err)
	}
	if page.Total != 2 || len(page.Rows) != 2 {
		t.Fatalf("expected Total=2 and len(Rows)=2 for multi-package user on same IP, got total=%d rows=%+v", page.Total, page.Rows)
	}

	p1, err := svc.QueryLedger(ctx, Filter{Dimension: DimIP, Page: 1, PageSize: 1})
	if err != nil {
		t.Fatalf("QueryLedger page 1: %v", err)
	}
	p2, err := svc.QueryLedger(ctx, Filter{Dimension: DimIP, Page: 2, PageSize: 1})
	if err != nil {
		t.Fatalf("QueryLedger page 2: %v", err)
	}
	if p1.Total != 2 || len(p1.Rows) != 1 || p2.Total != 2 || len(p2.Rows) != 1 {
		t.Fatalf("expected paginated Total=2 across pages, got p1=(%d,%d) p2=(%d,%d)", p1.Total, len(p1.Rows), p2.Total, len(p2.Rows))
	}

	var buf bytes.Buffer
	if err := svc.WriteLedgerCSV(ctx, &buf, Filter{Dimension: DimIP, PageSize: 1}, false); err != nil {
		t.Fatalf("WriteLedgerCSV ip: %v", err)
	}
	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 CSV lines (header + 2 rows), got %d: %v", len(records), records)
	}
}
