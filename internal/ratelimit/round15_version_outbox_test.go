package ratelimit

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/AoiTrace/subseek/internal/storage"
)

func openRLConcurrentDB(t *testing.T, maxOpen int) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "rl_r15.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if maxOpen > 0 {
		db.SetMaxOpenConns(maxOpen)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestRound15R401NextVersionAtomicConcurrency(t *testing.T) {
	cases := []struct {
		name    string
		maxOpen int
	}{
		{name: "max_open_1", maxOpen: 1},
		{name: "default_pool", maxOpen: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := openRLConcurrentDB(t, tc.maxOpen)
			store := NewSQLStore(db)

			// Ensure schema is initialized before launching concurrent racers.
			if err := store.ensureVersionSchema(ctx); err != nil {
				t.Fatalf("ensureVersionSchema: %v", err)
			}

			const workers = 100
			start := make(chan struct{})
			var wg sync.WaitGroup
			vers := make(chan int64, workers)
			errs := make(chan error, workers)

			for i := 0; i < workers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					v, err := store.NextVersion(ctx, 1)
					if err != nil {
						errs <- err
						return
					}
					vers <- v
				}()
			}
			close(start)
			wg.Wait()
			close(vers)
			close(errs)

			for err := range errs {
				t.Fatalf("NextVersion error: %v", err)
			}
			seen := make(map[int64]bool, workers)
			for v := range vers {
				if v < 1 || v > workers {
					t.Fatalf("unexpected version %d outside 1..%d", v, workers)
				}
				if seen[v] {
					t.Fatalf("R4-01 BUG: duplicate version %d allocated under concurrency", v)
				}
				seen[v] = true
			}
			if len(seen) != workers {
				t.Fatalf("R4-01 BUG: expected %d distinct versions, got %d", workers, len(seen))
			}

			// CurrentVersion must read current persisted version without bumping it.
			cur1, err := store.CurrentVersion(ctx, 1)
			if err != nil {
				t.Fatalf("CurrentVersion 1: %v", err)
			}
			cur2, err := store.CurrentVersion(ctx, 1)
			if err != nil {
				t.Fatalf("CurrentVersion 2: %v", err)
			}
			if cur1 != workers || cur2 != workers {
				t.Fatalf("expected CurrentVersion stable at %d, got cur1=%d cur2=%d", workers, cur1, cur2)
			}

			// Lazy init on unseen serverID must initialize to 1 without further bumping.
			unseen1, err := store.CurrentVersion(ctx, 99)
			if err != nil {
				t.Fatalf("CurrentVersion unseen 1: %v", err)
			}
			unseen2, err := store.CurrentVersion(ctx, 99)
			if err != nil {
				t.Fatalf("CurrentVersion unseen 2: %v", err)
			}
			if unseen1 != 1 || unseen2 != 1 {
				t.Fatalf("expected unseen CurrentVersion stable at 1, got %d then %d", unseen1, unseen2)
			}
		})
	}
}

func TestRound15R401NextVersionErrorNeverFallsBackToMemory(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	pusher := &spyRLPusher{}
	store := NewSQLStore(db)
	svc := NewService(store, pusher)

	// Warm schema, then close DB to force NextVersion failure.
	if _, err := svc.BuildServerSnapshot(ctx, 1); err != nil {
		t.Fatalf("warm BuildServerSnapshot: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	if snap, err := svc.BuildServerSnapshot(ctx, 1); err == nil {
		t.Fatalf("R4-01 BUG: BuildServerSnapshot silently fell back to memory version=%d on closed DB", snap.Version)
	}
	if err := svc.pushUserStateOnServer(ctx, 1, UserLimitOverride{
		UserPackageID:   1,
		CredentialEmail: "p1-alice",
		Status:          "active",
	}, PackageLimitDefaults{SpeedLimitMbps: 10}, []ServerNodeLimit{{ServerID: 1, SpeedOverrideMbps: -1}}, false, time.Now().UTC()); err == nil {
		t.Fatal("R4-01 BUG: pushUserStateOnServer silently fell back to memory counter on closed DB")
	}
	if err := svc.OnUserPackageRemoved(ctx, "p1-alice", []int64{1}); err == nil {
		t.Fatal("R4-01 BUG: OnUserPackageRemoved silently fell back to memory counter on closed DB")
	}
	pusher.mu.Lock()
	pushed := len(pusher.calls[1])
	pusher.mu.Unlock()
	if pushed != 0 {
		t.Fatalf("R4-01 BUG: pusher received %d calls with fake memory version after DB failure", pushed)
	}
}

func TestRound15R403TxDirtyMarkerAndAsyncPostCommit(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	pusher := &spyRLPusher{}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	svc := NewService(store, pusher, WithClock(func() time.Time { return now }))

	if _, err := svc.CreateRule(ctx, Rule{
		Scope:           ScopeGlobal,
		Mode:            ModeBurst,
		ThresholdMbps:   20,
		WindowSeconds:   60,
		BurstCount:      1,
		LimitMbps:       5,
		DurationSeconds: 60,
		CooldownSeconds: 0,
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

	// 1. DirtyMarker error inside tx must abort EvaluateSpeedReport and leave memory clean.
	svc.SetDirtyMarker(func(ctx context.Context, serverIDs []int64, reason string) error {
		if storage.TxFromContext(ctx) == nil {
			t.Error("expected dirtyMarker called with active tx in ctx")
		}
		return errors.New("dirty marker failed")
	})
	tx1, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	h1 := storage.NewTxCommitHooks()
	if _, err := svc.EvaluateSpeedReport(storage.WithTxCommitHooks(storage.WithTx(ctx, tx1), h1), report); err == nil {
		_ = tx1.Rollback()
		t.Fatal("expected EvaluateSpeedReport to propagate dirtyMarker error")
	}
	_ = tx1.Rollback()
	if len(svc.ListActiveTempLimits()) != 0 {
		t.Fatal("expected SpeedMonitor untouched after dirtyMarker failure")
	}

	// 2. On commit, dirtyMarker ran inside txCtx and postCommitDispatcher receives async push.
	var (
		markerCalledInTx atomic.Bool
		markedServers    []int64
		dispatched       atomic.Int32
		mu               sync.Mutex
	)
	svc.SetDirtyMarker(func(ctx context.Context, serverIDs []int64, reason string) error {
		markerCalledInTx.Store(storage.TxFromContext(ctx) != nil)
		mu.Lock()
		markedServers = append([]int64(nil), serverIDs...)
		mu.Unlock()
		return nil
	})
	queued := make(chan func(), 4)
	svc.SetPostCommitDispatcher(func(fn func()) {
		dispatched.Add(1)
		queued <- fn
	})

	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	h2 := storage.NewTxCommitHooks()
	if _, err := svc.EvaluateSpeedReport(storage.WithTxCommitHooks(storage.WithTx(ctx, tx2), h2), report); err != nil {
		_ = tx2.Rollback()
		t.Fatalf("EvaluateSpeedReport tx2: %v", err)
	}
	if !markerCalledInTx.Load() {
		_ = tx2.Rollback()
		t.Fatal("expected dirtyMarker called synchronously inside tx before Commit")
	}
	mu.Lock()
	gotServers := append([]int64(nil), markedServers...)
	mu.Unlock()
	if len(gotServers) != 2 || gotServers[0] != 1 || gotServers[1] != 2 {
		_ = tx2.Rollback()
		t.Fatalf("expected dirtyMarker called with servers [1 2], got %v", gotServers)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	h2.Run()

	// hooks.Run() must have returned WITHOUT executing remote push synchronously.
	pusher.mu.Lock()
	syncPushes := len(pusher.calls[1])
	pusher.mu.Unlock()
	if syncPushes != 0 || dispatched.Load() != 1 {
		t.Fatalf("expected push deferred to postCommitDispatcher (syncPushes=%d dispatched=%d)", syncPushes, dispatched.Load())
	}
	(<-queued)()
	pusher.mu.Lock()
	afterPushes := len(pusher.calls[1])
	pusher.mu.Unlock()
	if afterPushes != 1 {
		t.Fatalf("expected 1 push after draining dispatcher, got %d", afterPushes)
	}

	// 3. SweepExpired inside tx must also invoke dirtyMarker inside tx and defer restore push.
	now = now.Add(120 * time.Second)
	markerCalledInTx.Store(false)
	mu.Lock()
	markedServers = nil
	mu.Unlock()
	tx3, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	h3 := storage.NewTxCommitHooks()
	expAudits, err := svc.SweepExpired(storage.WithTxCommitHooks(storage.WithTx(ctx, tx3), h3))
	if err != nil || len(expAudits) != 1 {
		_ = tx3.Rollback()
		t.Fatalf("SweepExpired tx3 audits=%d err=%v", len(expAudits), err)
	}
	if !markerCalledInTx.Load() {
		_ = tx3.Rollback()
		t.Fatal("expected SweepExpired to call dirtyMarker inside tx")
	}
	if err := tx3.Commit(); err != nil {
		t.Fatal(err)
	}
	h3.Run()
	if dispatched.Load() != 2 {
		t.Fatalf("expected SweepExpired restore push dispatched asynchronously, got %d", dispatched.Load())
	}
	(<-queued)()
	pusher.mu.Lock()
	finalPushes := len(pusher.calls[1])
	pusher.mu.Unlock()
	if finalPushes != 2 {
		t.Fatalf("expected 2 total pushes after SweepExpired restore, got %d", finalPushes)
	}
}

func TestR1902_ExecWithBusyRetryRecoversTransientSQLiteBusy(t *testing.T) {
	t.Run("whitebox_injection", func(t *testing.T) {
		ctx := context.Background()

		var busyCalls int
		err := execWithBusyRetry(ctx, func() error {
			busyCalls++
			if busyCalls <= 3 {
				return errors.New("database is locked (5) (SQLITE_BUSY)")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("M20 BUG: execWithBusyRetry failed on transient SQLITE_BUSY: %v", err)
		}
		if busyCalls != 4 {
			t.Fatalf("expected exactly 4 calls (3 busy + 1 success), got %d", busyCalls)
		}

		nonBusyErr := errors.New("syntax error")
		var nonBusyCalls int
		err = execWithBusyRetry(ctx, func() error {
			nonBusyCalls++
			return nonBusyErr
		})
		if !errors.Is(err, nonBusyErr) {
			t.Fatalf("expected non-busy error %v, got %v", nonBusyErr, err)
		}
		if nonBusyCalls != 1 {
			t.Fatalf("M20 BUG: expected non-busy error to return immediately after 1 call, got %d", nonBusyCalls)
		}
	})

	t.Run("dual_pool_cross_connection_contention", func(t *testing.T) {
		ctx := context.Background()
		dsn := filepath.Join(t.TempDir(), "rl_r1902_busy.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(0)&_pragma=foreign_keys(ON)"

		db1, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatalf("open db1: %v", err)
		}
		db1.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = db1.Close() })

		db2, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatalf("open db2: %v", err)
		}
		db2.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = db2.Close() })

		store1 := NewSQLStore(db1)
		store2 := NewSQLStore(db2)
		if err := store1.ensureVersionSchema(ctx); err != nil {
			t.Fatalf("store1 ensureVersionSchema: %v", err)
		}
		if err := store2.ensureVersionSchema(ctx); err != nil {
			t.Fatalf("store2 ensureVersionSchema: %v", err)
		}

		conn1, err := db1.Conn(ctx)
		if err != nil {
			t.Fatalf("db1.Conn: %v", err)
		}
		committed := false
		defer func() {
			if !committed {
				_, _ = conn1.ExecContext(context.Background(), "ROLLBACK")
			}
			_ = conn1.Close()
		}()

		if _, err := conn1.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatalf("BEGIN IMMEDIATE on db1: %v", err)
		}

		type nextVerResult struct {
			ver int64
			err error
		}
		started := make(chan struct{})
		resCh := make(chan nextVerResult, 1)
		go func() {
			close(started)
			ver, err := store2.NextVersion(ctx, 1)
			resCh <- nextVerResult{ver: ver, err: err}
		}()

		<-started
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case res := <-resCh:
			timer.Stop()
			t.Fatalf("M20 BUG: store2.NextVersion finished while db1 held BEGIN IMMEDIATE: ver=%d err=%v", res.ver, res.err)
		case <-timer.C:
		}

		if _, err := conn1.ExecContext(ctx, "COMMIT"); err != nil {
			t.Fatalf("COMMIT on db1: %v", err)
		}
		committed = true

		res := <-resCh
		if res.err != nil {
			t.Fatalf("M20 BUG: store2.NextVersion failed under transient SQLITE_BUSY contention: %v", res.err)
		}
		if res.ver != 1 {
			t.Fatalf("expected version 1 from store2.NextVersion, got %d", res.ver)
		}
	})
}
