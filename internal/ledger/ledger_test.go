package ledger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func setupLedgerDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "ledger_test.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	schema := `
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;
PRAGMA foreign_keys=ON;

CREATE TABLE users (username TEXT PRIMARY KEY);
CREATE TABLE servers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    host TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    traffic_direction TEXT NOT NULL DEFAULT 'both',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up INTEGER NOT NULL DEFAULT 0,
    traffic_used_down INTEGER NOT NULL DEFAULT 0,
    reset_cycle TEXT NOT NULL DEFAULT 'monthly',
    reset_day INTEGER NOT NULL DEFAULT 1,
    sort_order INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE xray_inbounds (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id INTEGER NOT NULL,
    tag TEXT NOT NULL,
    remark TEXT NOT NULL DEFAULT '',
    protocol TEXT NOT NULL,
    traffic_multiplier REAL NOT NULL DEFAULT 1.0,
    UNIQUE(server_id, tag)
);
CREATE TABLE packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE
);
CREATE TABLE user_packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL,
    package_id INTEGER NOT NULL,
    label TEXT NOT NULL DEFAULT '',
    credential_email TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL DEFAULT 'active',
    expires_at DATETIME
);
CREATE TABLE traffic_ledger_daily (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ledger_date TEXT NOT NULL,
    server_id INTEGER NOT NULL DEFAULT 0,
    username TEXT NOT NULL DEFAULT '',
    user_package_id INTEGER NOT NULL DEFAULT 0,
    inbound_id INTEGER NOT NULL DEFAULT 0,
    forward_chain_id TEXT NOT NULL DEFAULT '',
    uplink_bytes INTEGER NOT NULL DEFAULT 0,
    downlink_bytes INTEGER NOT NULL DEFAULT 0,
    billed_bytes INTEGER NOT NULL DEFAULT 0,
    peak_up_bps INTEGER NOT NULL DEFAULT 0,
    peak_down_bps INTEGER NOT NULL DEFAULT 0,
    unattributed_bytes INTEGER NOT NULL DEFAULT 0,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id)
);
CREATE TABLE traffic_ledger_ip_hops (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ledger_date TEXT NOT NULL,
    server_id INTEGER NOT NULL DEFAULT 0,
    username TEXT NOT NULL DEFAULT '',
    user_package_id INTEGER NOT NULL DEFAULT 0,
    inbound_id INTEGER NOT NULL DEFAULT 0,
    client_ip TEXT NOT NULL,
    ip_region TEXT NOT NULL DEFAULT '',
    hop_index INTEGER NOT NULL DEFAULT 0,
    hop_server_id INTEGER NOT NULL DEFAULT 0,
    uplink_bytes INTEGER NOT NULL DEFAULT 0,
    downlink_bytes INTEGER NOT NULL DEFAULT 0,
    conn_count INTEGER NOT NULL DEFAULT 0,
    peak_bps INTEGER NOT NULL DEFAULT 0,
    first_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, user_package_id, inbound_id, client_ip, hop_index, hop_server_id)
);

INSERT INTO users VALUES ('alice'), ('bob');
INSERT INTO packages VALUES (1, 'Pro');
INSERT INTO servers (id, name, host, token_hash, traffic_direction, traffic_limit_bytes, traffic_used_up, traffic_used_down, reset_cycle, reset_day) VALUES
    (1, 'HK-Critical', 'hk.example', 't1', 'both', 10000, 4000, 4000, 'monthly', 15),
    (2, 'JP-Unlimited', 'jp.example', 't2', 'both', 0, 500, 500, 'none', 1),
    (3, 'SG-ZeroBurn', 'sg.example', 't3', 'down', 5000, 0, 1000, 'monthly', 31),
    (4, 'US-Exhausted', 'us.example', 't4', 'both', 2000, 1200, 900, 'monthly', 1);
INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, traffic_multiplier) VALUES
    (1, 1, 'vless-hk', 'HK VLESS', 'vless', 1.5),
    (2, 2, 'trojan-jp', 'JP Trojan', 'trojan', 2.0);
INSERT INTO user_packages (id, username, package_id, label, credential_email, status, expires_at) VALUES
    (1, 'alice', 1, 'Alice Main', 'p1-alice', 'active', '2026-06-10 12:00:00'),
    (2, 'bob', 1, 'Bob Sub', 'p2-bob', 'active', '2026-07-01 00:00:00');
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	return db
}

func buildSyntheticXDB(startIP, endIP [4]byte, region string) []byte {
	segBase := xdbHeaderLength + xdbVectorIndexLength
	dataPtr := segBase + xdbSegmentIndexSize
	buf := make([]byte, dataPtr+len(region))

	// Vector index entry for first two octets.
	vIdx := xdbHeaderLength + (int(startIP[0])*256+int(startIP[1]))*8
	binary.LittleEndian.PutUint32(buf[vIdx:vIdx+4], uint32(segBase))
	binary.LittleEndian.PutUint32(buf[vIdx+4:vIdx+8], uint32(segBase))

	// Segment index entry.
	binary.LittleEndian.PutUint32(buf[segBase:segBase+4], binary.BigEndian.Uint32(startIP[:]))
	binary.LittleEndian.PutUint32(buf[segBase+4:segBase+8], binary.BigEndian.Uint32(endIP[:]))
	binary.LittleEndian.PutUint16(buf[segBase+8:segBase+10], uint16(len(region)))
	binary.LittleEndian.PutUint32(buf[segBase+10:segBase+14], uint32(dataPtr))

	copy(buf[dataPtr:], region)
	return buf
}

func TestIPRegionResolverOfflineAndXDB(t *testing.T) {
	r, err := NewIPRegionResolver("")
	if err != nil {
		t.Fatalf("init resolver: %v", err)
	}
	cases := []struct {
		ip   string
		want string
	}{
		{"127.0.0.1", "本地回环"},
		{"::1", "本地回环"},
		{"10.0.0.5", "局域网"},
		{"192.168.1.10", "局域网"},
		{"fc00::1", "局域网"},
		{"100.64.0.1", "CGNAT"},
		{"1.1.1.1", "Cloudflare"},
		{"114.80.1.2", "中国电信"},
		{"123.112.1.2", "中国联通"},
		{"120.192.1.2", "中国移动"},
	}
	for _, tc := range cases {
		if got := r.Resolve(tc.ip); !strings.Contains(got, tc.want) {
			t.Fatalf("Resolve(%s) = %q, want substring %q", tc.ip, got, tc.want)
		}
	}

	// Synthetic in-memory ip2region v2 .xdb test!
	xdb := buildSyntheticXDB([4]byte{198, 18, 0, 1}, [4]byte{198, 18, 0, 254}, "测试|自定义区域|ISP")
	if err := r.LoadXDBBytes(xdb); err != nil {
		t.Fatalf("load xdb: %v", err)
	}
	if got := r.Resolve("198.18.0.42"); got != "测试|自定义区域|ISP" {
		t.Fatalf("xdb Resolve = %q, want custom region", got)
	}
}

func TestIngestAll8DimensionsAnd4Views(t *testing.T) {
	ctx := context.Background()
	db := setupLedgerDB(t)
	now := time.Date(2026, 6, 5, 10, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), nil, WithClock(func() time.Time { return now }))

	// Seed 4 consecutive days of usage on server 1 (HK-Critical: limit 10000, used 8000, remaining 2000).
	// Daily burn = 1000/day => remaining_days = 2.0 => risk_level = "critical"!
	for dayOffset := -3; dayOffset <= 0; dayOffset++ {
		ts := now.AddDate(0, 0, dayOffset)
		if err := svc.IngestStatsReport(ctx, StatsReport{
			ServerID: 1, WindowStart: ts.Add(-10 * time.Second), WindowEnd: ts,
			UserDeltas: []UserDelta{
				{
					Email: "p1-alice", InboundTag: "vless-hk", ForwardChainID: "chain-hk-jp",
					UpBytes: 400, DownBytes: 600, BilledBytes: 1500,
					PeakUpBPS: 500_000, PeakDownBPS: 2_000_000,
					ActiveConns: 3, OnlineIPs: []string{"1.1.1.1"},
					Hops: []HopEntry{{HopIndex: 0, HopServerID: 1}, {HopIndex: 1, HopServerID: 2}},
				},
			},
			InboundDeltas: []InboundDelta{{Tag: "vless-hk", UpBytes: 400, DownBytes: 600}},
			NICDelta:      NICDelta{RXBytes: 750, TXBytes: 550}, // 1300 total vs 1000 xray => +300 unattributed per day
		}); err != nil {
			t.Fatalf("ingest day %d: %v", dayOffset, err)
		}
	}

	// Add a malicious formula-injection username to verify CSV escaping end-to-end.
	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 2, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{
				Email: "unknown", Username: "=CMD|' /C calc'!A0", UserPackageID: 99,
				InboundTag: "trojan-jp", UpBytes: 100, DownBytes: 200, BilledBytes: 600,
				PeakUpBPS: 100_000, PeakDownBPS: 300_000, ActiveConns: 1, OnlineIPs: []string{"120.192.1.2"},
			},
		},
		InboundDeltas: []InboundDelta{{Tag: "trojan-jp", UpBytes: 100, DownBytes: 200}},
	}); err != nil {
		t.Fatalf("ingest formula row: %v", err)
	}

	// View 1: Overview
	ov, err := svc.GetOverview(ctx, Filter{})
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if ov.TotalUplinkBytes != 1700 || ov.TotalDownlinkBytes != 2600 || ov.TotalBilledBytes != 6600 || ov.UnattributedBytes != 1200 {
		t.Fatalf("unexpected overview totals: %+v", ov)
	}
	if len(ov.DailyTrend) != 4 || len(ov.HourlyTrend) == 0 {
		t.Fatalf("expected trend data, got daily=%d hourly=%d", len(ov.DailyTrend), len(ov.HourlyTrend))
	}

	// View 2: Quota Forecast
	fc, err := svc.GetServerQuotaForecast(ctx, 4)
	if err != nil {
		t.Fatalf("forecast: %v", err)
	}
	byID := make(map[int64]ServerQuotaForecast)
	for _, s := range fc.Servers {
		byID[s.ServerID] = s
	}
	if byID[1].RiskLevel != "critical" || byID[1].RemainingDays == nil || *byID[1].RemainingDays != 2 {
		t.Fatalf("expected HK-Critical remaining 2d critical, got %+v", byID[1])
	}
	if !byID[2].Unlimited || byID[2].RiskLevel != "unlimited" {
		t.Fatalf("expected JP-Unlimited unlimited, got %+v", byID[2])
	}
	if byID[3].RiskLevel != "safe" || byID[3].RemainingDays != nil {
		t.Fatalf("expected SG-ZeroBurn safe with nil remaining_days, got %+v", byID[3])
	}
	if byID[4].RiskLevel != "exhausted" || byID[4].RemainingDays == nil || *byID[4].RemainingDays != 0 {
		t.Fatalf("expected US-Exhausted exhausted, got %+v", byID[4])
	}

	// View 3: 60-day Renewal Calendar
	cal, err := svc.GetRenewalCalendar(ctx, 60)
	if err != nil {
		t.Fatalf("calendar: %v", err)
	}
	if len(cal.Calendar) != 60 {
		t.Fatalf("expected 60 days, got %d", len(cal.Calendar))
	}
	foundAlice := false
	foundReset31 := false
	for _, d := range cal.Calendar {
		if d.Date == "2026-06-10" && d.ExpiringCount == 1 && d.ExpiringUsers[0].Username == "alice" {
			foundAlice = true
		}
		if d.Date == "2026-06-30" && d.ResetServerCount >= 1 {
			foundReset31 = true
		}
	}
	if !foundAlice || !foundReset31 {
		t.Fatalf("calendar missing expected entries: alice=%v reset31=%v", foundAlice, foundReset31)
	}

	// View 4: Node Treemap
	tm, err := svc.GetNodeTreemap(ctx, Filter{})
	if err != nil {
		t.Fatalf("treemap: %v", err)
	}
	if tm.TotalBilledBytes != 6600 || len(tm.Servers) != 2 {
		t.Fatalf("unexpected treemap: %+v", tm)
	}

	// Check all 8 dimensions!
	dims := []string{DimServer, DimUser, DimNode, DimIP, DimPeakSpeed, DimForward, DimHopChain, DimUnattributed}
	for _, dim := range dims {
		page, err := svc.QueryLedger(ctx, Filter{Dimension: dim})
		if err != nil {
			t.Fatalf("dimension %s failed: %v", dim, err)
		}
		if page.Total == 0 || len(page.Rows) == 0 {
			t.Fatalf("dimension %s returned empty", dim)
		}
		if dim == DimUnattributed {
			row := page.Rows[0]
			if row.UnattributedBytes != 300 || row.XrayTotalBytes != 1000 || row.NICTotalBytes != 1300 {
				t.Fatalf("unexpected unattributed reconciliation row: %+v", row)
			}
		}
	}

	// CSV formula injection defense + UTF-8 BOM
	var buf bytes.Buffer
	if err := svc.WriteLedgerCSV(ctx, &buf, Filter{Dimension: DimUser}, true); err != nil {
		t.Fatalf("export csv: %v", err)
	}
	out := buf.String()
	if !strings.HasPrefix(out, "\xEF\xBB\xBF") {
		t.Fatalf("expected UTF-8 BOM")
	}
	if !strings.Contains(out, "'=CMD|' /C calc'!A0") {
		t.Fatalf("formula injection not neutralized in CSV: %s", out)
	}
	for _, evil := range []string{"=1+1", "+cmd", "-2+3", "@SUM(A1)", "\t=1", "\r=1", "  =evil"} {
		if got := SanitizeCSVCell(evil); !strings.HasPrefix(got, "'") {
			t.Fatalf("SanitizeCSVCell(%q) = %q, missing quote prefix", evil, got)
		}
	}
}
