package ledger

import (
	"context"
	"errors"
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
