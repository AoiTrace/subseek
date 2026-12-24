package ledger

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestWave1R08HonorsBilledKnownZeroAndImmutableSettlement(t *testing.T) {
	ctx := context.Background()
	db := setupLedgerDB(t)
	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)

	var resolverCalls atomic.Int32
	svc := NewService(NewSQLStore(db), nil,
		WithClock(func() time.Time { return now }),
		WithBillingResolver(func(_ context.Context, _ int64, _ UserDelta) int64 {
			resolverCalls.Add(1)
			return 9999
		}),
	)

	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			// Known zero (e.g. down-only uplink or lite_landing with bill_landing_nodes=false): MUST NOT call resolver!
			{Email: "p1-alice", InboundTag: "vless-hk", UpBytes: 100, DownBytes: 0, BilledBytes: 0, BilledKnown: true},
			// Known pre-settled amount after downgrade (3x): MUST NOT call resolver!
			{Email: "p2-bob", InboundTag: "trojan-jp", UpBytes: 50, DownBytes: 50, BilledBytes: 300, BilledKnown: true, Unattributed: true},
		},
	}); err != nil {
		t.Fatalf("IngestStatsReport: %v", err)
	}

	if got := resolverCalls.Load(); got != 0 {
		t.Fatalf("expected 0 billingResolver calls when BilledKnown=true, got %d", got)
	}

	page, err := svc.QueryLedger(ctx, Filter{Dimension: DimUser})
	if err != nil {
		t.Fatal(err)
	}
	byUser := make(map[string]int64)
	for _, row := range page.Rows {
		byUser[row.Username] = row.BilledBytes
	}
	if byUser["alice"] != 0 {
		t.Fatalf("expected alice billed_bytes=0 honored, got %d", byUser["alice"])
	}
	if byUser["bob"] != 300 {
		t.Fatalf("expected bob billed_bytes=300 honored, got %d", byUser["bob"])
	}

	// Legacy BilledKnown=false still invokes resolver when BilledBytes <= 0.
	if err := svc.IngestStatsReport(ctx, StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []UserDelta{
			{Email: "p1-alice", InboundTag: "vless-hk", UpBytes: 10, DownBytes: 10, BilledBytes: 0, BilledKnown: false},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if got := resolverCalls.Load(); got != 1 {
		t.Fatalf("expected 1 resolver call for legacy BilledKnown=false delta, got %d", got)
	}
}
