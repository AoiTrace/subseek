package ratelimit

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

// R3-01: When the enclosing SQLite stats transaction rolls back, SpeedMonitor must NOT
// retain mutated in-memory state (burst hits / sustained accumulator / active temp limit),
// and replaying the exact same stats report must still trigger auto-limit and push cleanly.
func TestRound3R01SpeedMonitorRollbackZeroPollution(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	pusher := &spyRLPusher{}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	svc := NewService(store, pusher, WithClock(func() time.Time { return now }))

	if _, err := svc.CreateRule(ctx, Rule{
		Scope:           ScopeGlobal,
		Mode:            ModeBurst,
		ThresholdMbps:   20,
		WindowSeconds:   60,
		BurstCount:      1,
		LimitMbps:       5,
		DurationSeconds: 120,
		CooldownSeconds: 60,
		Enabled:         true,
	}); err != nil {
		t.Fatal(err)
	}

	report := SpeedReport{
		ServerID:    1,
		WindowStart: now.Add(-10 * time.Second),
		WindowEnd:   now,
		Samples: []UserSpeedSample{{
			Email:       "p1-alice",
			PeakDownBPS: MbpsToBytesPerSec(50),
		}},
	}

	// Attempt 1: outer transaction rolls back AFTER EvaluateSpeedReport returns.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	hooks := storage.NewTxCommitHooks()
	txCtx := storage.WithTxCommitHooks(storage.WithTx(ctx, tx), hooks)
	audits1, err := svc.EvaluateSpeedReport(txCtx, report)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("EvaluateSpeedReport attempt 1: %v", err)
	}
	if len(audits1) != 1 {
		_ = tx.Rollback()
		t.Fatalf("expected 1 audit triggered inside tx1, got %d", len(audits1))
	}
	// Simulate downstream ledger failure -> rollback, do NOT call hooks.Run().
	_ = tx.Rollback()

	if active := svc.ListActiveTempLimits(); len(active) != 0 {
		t.Fatalf("R3-01 BUG: rolled-back tx polluted SpeedMonitor active limits: %+v", active)
	}
	pusher.mu.Lock()
	pushedBefore := len(pusher.calls[1])
	pusher.mu.Unlock()
	if pushedBefore != 0 {
		t.Fatalf("R3-01 BUG: pushed %d rate limits on rolled-back tx", pushedBefore)
	}

	// Attempt 2: replay exact same report in a committing tx -> MUST trigger and push!
	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	hooks2 := storage.NewTxCommitHooks()
	txCtx2 := storage.WithTxCommitHooks(storage.WithTx(ctx, tx2), hooks2)
	audits2, err := svc.EvaluateSpeedReport(txCtx2, report)
	if err != nil {
		_ = tx2.Rollback()
		t.Fatalf("EvaluateSpeedReport attempt 2: %v", err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	hooks2.Run()

	if len(audits2) != 1 {
		t.Fatalf("R3-01 BUG: replay after rollback failed to trigger auto-limit! got %d audits", len(audits2))
	}
	if active := svc.ListActiveTempLimits(); len(active) != 1 {
		t.Fatalf("expected 1 active temp limit after commit, got %+v", active)
	}
	pusher.mu.Lock()
	pushedAfter := len(pusher.calls[1])
	pusher.mu.Unlock()
	if pushedAfter != 1 {
		t.Fatalf("expected 1 ratelimit push after commit, got %d", pushedAfter)
	}
}

// R3-06: Rate limit versions must remain strictly monotonic across Service restarts on the same SQLite store.
func TestRound3R06PersistentMonotonicVersionAcrossRestart(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	pusher := &spyRLPusher{}

	svc1 := NewService(NewSQLStore(db), pusher)
	snap1, err := svc1.BuildServerSnapshot(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	snap2, err := svc1.BuildServerSnapshot(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if snap2.Version <= snap1.Version {
		t.Fatalf("expected monotonic versions within instance: v1=%d v2=%d", snap1.Version, snap2.Version)
	}

	// Simulate master restart constructing a fresh Service over the same DB.
	svc2 := NewService(NewSQLStore(db), pusher)
	snap3, err := svc2.BuildServerSnapshot(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if snap3.Version <= snap2.Version {
		t.Fatalf("R3-06 BUG: rate limit version regressed after restart: before=%d after=%d", snap2.Version, snap3.Version)
	}
	_ = sync.Mutex{}
}

func TestRound3R01SustainedAccumulatorAndSweepRollback(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	pusher := &spyRLPusher{}
	base := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	curNow := base
	store := NewSQLStore(db)
	svc := NewService(store, pusher, WithClock(func() time.Time { return curNow }))

	if _, err := svc.CreateRule(ctx, Rule{
		Scope:           ScopeGlobal,
		Mode:            ModeSustained,
		ThresholdMbps:   20,
		SustainSeconds:  20,
		LimitMbps:       5,
		DurationSeconds: 60,
		CooldownSeconds: 0,
		Enabled:         true,
	}); err != nil {
		t.Fatal(err)
	}

	// Rolled-back sample 1 (window [0s, 10s]) must NOT seed aboveSince in memory.
	tx1, _ := db.BeginTx(ctx, nil)
	h1 := storage.NewTxCommitHooks()
	audits, err := svc.EvaluateSpeedReport(storage.WithTxCommitHooks(storage.WithTx(ctx, tx1), h1), SpeedReport{
		ServerID: 1, WindowStart: base, WindowEnd: base.Add(10 * time.Second),
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(50)}},
	})
	if err != nil || len(audits) != 0 {
		_ = tx1.Rollback()
		t.Fatalf("unexpected audits=%d err=%v", len(audits), err)
	}
	_ = tx1.Rollback()

	// Next committed sample covers [10s, 20s] (only 10s duration) -> must NOT trigger 20s sustained rule!
	curNow = base.Add(20 * time.Second)
	audits2, err := svc.EvaluateSpeedReport(ctx, SpeedReport{
		ServerID: 1, WindowStart: base.Add(10 * time.Second), WindowEnd: base.Add(20 * time.Second),
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(50)}},
	})
	if err != nil || len(audits2) != 0 {
		t.Fatalf("R3-01 BUG: rolled-back sustained accumulator poisoned next window! audits=%d err=%v", len(audits2), err)
	}

	// Commit sample [20s, 30s] -> 20s continuous sustained -> triggers!
	curNow = base.Add(30 * time.Second)
	audits3, err := svc.EvaluateSpeedReport(ctx, SpeedReport{
		ServerID: 1, WindowStart: base.Add(20 * time.Second), WindowEnd: base.Add(30 * time.Second),
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(50)}},
	})
	if err != nil || len(audits3) != 1 {
		t.Fatalf("expected sustained trigger on committed 20s span, got audits=%d err=%v", len(audits3), err)
	}

	// Advance past expiry; SweepExpired inside rolled-back tx must NOT drop active limit from memory.
	curNow = base.Add(120 * time.Second)
	tx2, _ := db.BeginTx(ctx, nil)
	h2 := storage.NewTxCommitHooks()
	expAudits, err := svc.SweepExpired(storage.WithTxCommitHooks(storage.WithTx(ctx, tx2), h2))
	if err != nil || len(expAudits) != 1 {
		_ = tx2.Rollback()
		t.Fatalf("expected 1 expiry audit in tx2, got %d err=%v", len(expAudits), err)
	}
	_ = tx2.Rollback()
	if cur := svc.monitor.getActive(1, base.Add(40*time.Second)); cur == nil {
		t.Fatal("R3-01 BUG: rolled-back SweepExpired dropped active limit from memory")
	}
}

func TestRound3O01BatchGetUserLimitContextsByEmails(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	store := NewSQLStore(db)

	ctxs, err := store.GetUserLimitContextsByEmails(ctx, []string{"p1-alice", "p2-bob", "p1-alice", "missing"})
	if err != nil {
		t.Fatalf("GetUserLimitContextsByEmails: %v", err)
	}
	if len(ctxs) != 2 {
		t.Fatalf("expected 2 contexts, got %+v", ctxs)
	}
	if len(ctxs["p1-alice"].Nodes) != 3 || len(ctxs["p2-bob"].Nodes) != 3 {
		t.Fatalf("expected 3 bound inbound nodes (bind_all_nodes=1) per user, got alice=%+v bob=%+v",
			ctxs["p1-alice"].Nodes, ctxs["p2-bob"].Nodes)
	}
	if ctxs["p1-alice"].User.Status != "active" || ctxs["p2-bob"].User.Status != "degraded" {
		t.Fatalf("unexpected statuses: %+v", ctxs)
	}
}
