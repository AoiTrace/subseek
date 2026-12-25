package ratelimit

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

func TestRound2CA1R04VirtualCooldownAndConcurrentMergeAndSerialPush(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	base := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	curNow := base
	pusher := &spyRLPusher{}
	store := NewSQLStore(db)
	svc := NewService(store, pusher, WithClock(func() time.Time { return curNow }))

	if _, err := svc.CreateRule(ctx, Rule{
		Scope:           ScopeGlobal,
		Mode:            ModeBurst,
		ThresholdMbps:   20,
		WindowSeconds:   60,
		BurstCount:      1,
		LimitMbps:       5,
		DurationSeconds: 60,
		CooldownSeconds: 300,
		Enabled:         true,
	}); err != nil {
		t.Fatal(err)
	}

	report := SpeedReport{
		ServerID:    1,
		WindowStart: base.Add(-10 * time.Second),
		WindowEnd:   base,
		Samples:     []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(50)}},
	}
	audits1, err := svc.EvaluateSpeedReport(ctx, report)
	if err != nil || len(audits1) != 1 {
		t.Fatalf("expected initial trigger, audits=%d err=%v", len(audits1), err)
	}

	// Advance to exact expiry boundary (60s) inside a SQLite tx:
	// SweepExpired defers applyExpired to OnTxCommit, so evaluateDryRun MUST enforce virtual cooldown!
	curNow = base.Add(60 * time.Second)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	hooks := storage.NewTxCommitHooks()
	txCtx := storage.WithTxCommitHooks(storage.WithTx(ctx, tx), hooks)
	audits2, err := svc.EvaluateSpeedReport(txCtx, SpeedReport{
		ServerID:    1,
		WindowStart: curNow.Add(-10 * time.Second),
		WindowEnd:   curNow,
		Samples:     []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: MbpsToBytesPerSec(50)}},
	})
	_ = tx.Rollback()
	if err != nil {
		t.Fatalf("EvaluateSpeedReport at expiry: %v", err)
	}
	for _, a := range audits2 {
		if a.Action == AuditApplied {
			t.Fatalf("CA1-R04 BUG: virtual cooldown bypassed inside tx at expiry boundary! audits=%+v", audits2)
		}
	}
}

func TestRound2CA1R04BurstIncrementalMergeAndStalePatchRejected(t *testing.T) {
	m := newSpeedMonitor()
	base := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	user := UserLimitOverride{UserPackageID: 1, PackageID: 1, Username: "alice", CredentialEmail: "a@x"}
	nodes := []ServerNodeLimit{{ServerID: 1, SpeedOverrideMbps: -1}, {ServerID: 2, SpeedOverrideMbps: -1}}
	rules := []Rule{{
		ID: 1, Mode: ModeBurst, ThresholdMbps: 20, WindowSeconds: 60, BurstCount: 3, LimitMbps: 5, DurationSeconds: 60, CooldownSeconds: 120,
	}}

	// Compute two concurrent dry-run patches from the same initial state (0 hits).
	_, p1 := m.evaluateDryRun(user, nodes, rules, 50, base.Add(-5*time.Second), base, base)
	_, p2 := m.evaluateDryRun(user, nodes, rules, 50, base.Add(-4*time.Second), base.Add(1*time.Second), base.Add(1*time.Second))
	m.applyPatch(p1)
	m.applyPatch(p2)

	// Next hit MUST trigger BurstCount=3 (would fail if p2 overwrote p1's burst hit!).
	triggered, p3 := m.evaluateDryRun(user, nodes, rules, 50, base.Add(1*time.Second), base.Add(2*time.Second), base.Add(2*time.Second))
	if triggered == nil {
		t.Fatalf("CA1-R04 BUG: concurrent burst patches lost a hit (expected trigger on 3rd hit)")
	}
	m.applyPatch(p3)

	// Compute a stale triggered patch at t=base+2s, then release at t=base+5s, then try applying stale patch!
	m2 := newSpeedMonitor()
	rules1 := []Rule{{
		ID: 2, Mode: ModeBurst, ThresholdMbps: 20, WindowSeconds: 60, BurstCount: 1, LimitMbps: 5, DurationSeconds: 60, CooldownSeconds: 0,
	}}
	_, stalePatch := m2.evaluateDryRun(user, nodes, rules1, 50, base, base.Add(2*time.Second), base.Add(2*time.Second))
	m2.active[1] = &ActiveTempLimit{UserPackageID: 1, ExpiresAt: base.Add(62 * time.Second), CooldownSeconds: 0}
	m2.release(1, base.Add(5*time.Second))
	m2.applyPatch(stalePatch)
	if got := m2.getActive(1, base.Add(6*time.Second)); got != nil {
		t.Fatalf("CA1-R04 BUG: stale triggered patch resurrected temp limit after release: %+v", got)
	}
}

type blockingRLPusher struct {
	mu      sync.Mutex
	calls   []PushPayload
	onFirst func()
	first   bool
}

func (p *blockingRLPusher) PushRateLimits(_ context.Context, _ int64, payload PushPayload) error {
	p.mu.Lock()
	isFirst := !p.first
	p.first = true
	p.mu.Unlock()
	if isFirst && p.onFirst != nil {
		p.onFirst()
	}
	p.mu.Lock()
	p.calls = append(p.calls, payload)
	p.mu.Unlock()
	return nil
}

func TestRound2CA1R04SerializedPerServerPushVersionMatchesReleaseState(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	pusher := &blockingRLPusher{
		onFirst: func() {
			close(firstEntered)
			<-releaseFirst
		},
	}
	store := NewSQLStore(db)
	svc := NewService(store, pusher, WithClock(func() time.Time { return now }))

	// Seed an active temp limit for user_package 1.
	temp := &ActiveTempLimit{
		UserPackageID: 1, PackageID: 1, Username: "alice", CredentialEmail: "p1-alice",
		RuleID: 1, TriggerMode: ModeBurst, LimitMbps: 5, DurationSeconds: 60, CooldownSeconds: 60,
		StartedAt: now, ExpiresAt: now.Add(60 * time.Second), ServerIDs: []int64{1},
	}
	svc.monitor.mu.Lock()
	svc.monitor.active[1] = temp
	svc.monitor.mu.Unlock()

	user, pkg, nodes, err := store.GetUserLimitContext(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	// Goroutine A: pushes temp limit on server 1 (parks inside pusher.onFirst).
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = svc.pushUserLimitDiff(ctx, user, pkg, nodes, temp, now)
	}()
	select {
	case <-firstEntered:
	case <-time.After(time.Second):
		t.Fatal("goroutine A never entered pusher")
	}

	// Goroutine B: releases temp limit while A is mid-push!
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = svc.ReleaseTempLimit(ctx, 1, "admin")
	}()
	time.Sleep(30 * time.Millisecond)
	close(releaseFirst)
	wg.Wait()

	pusher.mu.Lock()
	if len(pusher.calls) < 2 {
		pusher.mu.Unlock()
		t.Fatalf("expected >= 2 push calls, got %d", len(pusher.calls))
	}
	var highest PushPayload
	for _, c := range pusher.calls {
		if c.Version > highest.Version {
			highest = c
		}
	}
	beforeStale := len(pusher.calls)
	pusher.mu.Unlock()
	if len(highest.Users) != 1 || highest.Users[0].TempSpeedLimitBPS != 0 {
		t.Fatalf("CA1-R04 BUG: highest-version push (%d) still carries temp limit instead of released state: %+v", highest.Version, highest)
	}
	// Even a delayed push arriving later with the stale temp pointer MUST re-read live monitor state (nil) and emit TempSpeedLimitBPS == 0!
	if err := svc.pushUserLimitDiff(ctx, user, pkg, nodes, temp, now); err != nil {
		t.Fatal(err)
	}
	pusher.mu.Lock()
	lastCalls := append([]PushPayload(nil), pusher.calls...)
	pusher.mu.Unlock()
	if len(lastCalls) <= beforeStale || len(lastCalls[len(lastCalls)-1].Users) != 1 || lastCalls[len(lastCalls)-1].Users[0].TempSpeedLimitBPS != 0 {
		t.Fatalf("CA1-R04 BUG: delayed stale temp push re-applied temp limit after release: %+v", lastCalls[len(lastCalls)-1])
	}
}
