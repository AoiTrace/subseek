package billing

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

// T-01 (C3-08): ResetUserPackageCycle must never resurrect a package that an admin
// concurrently transitioned to disabled between ListDueResetUserPackages and the update.
func TestRound3T01ResetCycleDoesNotResurrectDisabledPackage(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(24 * time.Hour)

	store := NewSQLStore(db)
	pusher := &confirmedFakePusher{}
	svc := NewService(store, pusher, WithClock(func() time.Time { return now }))

	pkg, err := svc.CreatePackage(ctx, Package{
		Name:              "ResetRace",
		TrafficLimitBytes: 1000,
		ResetMode:         ResetModeFixedDay,
		ResetDay:          1,
		BindAllNodes:      true,
		Enabled:           true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{
		Username:  "alice",
		PackageID: pkg.ID,
		ExpiresAt: &future,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mark exhausted with non-zero usage and a due cycle_reset_at snapshot.
	if _, err := db.ExecContext(ctx, `
		UPDATE user_packages
		SET status = ?, traffic_used_up = 400, traffic_used_down = 600, traffic_billed = 1000, cycle_reset_at = ?, credentials_synced = 1
		WHERE id = ?`, StatusExhausted, formatTime(past), up.ID); err != nil {
		t.Fatal(err)
	}

	// Patrol step 1: read dueResets snapshot while status is still 'exhausted'.
	due, err := store.ListDueResetUserPackages(ctx, now)
	if err != nil || len(due) != 1 || due[0].Status != StatusExhausted {
		t.Fatalf("expected 1 exhausted due reset, got %+v err=%v", due, err)
	}

	// Concurrent admin action: disable the package before ResetUserPackageCycle commits.
	disabled := StatusDisabled
	if _, err := svc.UpdateUserPackage(ctx, up.ID, UpdateUserPackageRequest{Status: &disabled}); err != nil {
		t.Fatal(err)
	}
	pusher.mu.Lock()
	pusher.upsertCalls = nil
	pusher.mu.Unlock()

	// Patrol step 2: stale snapshot triggers ResetUserPackageCycleCAS.
	nextReset := NextCycleResetAt(now, pkg.ResetMode, pkg.ResetDay)
	got, toActive, applied, err := store.ResetUserPackageCycleCAS(ctx, due[0].ID, nextReset, now)
	if err != nil {
		t.Fatalf("ResetUserPackageCycleCAS returned unexpected error: %v", err)
	}
	if applied || toActive {
		t.Fatalf("T-01/M4 BUG: expected applied=false toActive=false for disabled package, got applied=%v toActive=%v", applied, toActive)
	}
	if got.Status != StatusDisabled {
		t.Fatalf("T-01 BUG: ResetUserPackageCycleCAS resurrected disabled package to %q", got.Status)
	}
	after, err := store.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != StatusDisabled || after.TrafficBilled != 1000 || after.TrafficUsedUp != 400 || after.TrafficUsedDown != 600 || after.CycleResetAt == nil || !after.CycleResetAt.Equal(past) {
		t.Fatalf("T-01/M4 BUG: disabled package was mutated by ResetUserPackageCycleCAS: %+v (want billed=1000 up=400 down=600 cycle_reset_at=%v)", after, past)
	}

	// Also verify ScanAndEnforce skips disabled packages with due cycle_reset_at without wiping usage or advancing cycle_reset_at.
	report, err := svc.ScanAndEnforce(ctx)
	if err != nil {
		t.Fatalf("ScanAndEnforce: %v", err)
	}
	if report.ResetCount != 0 {
		t.Fatalf("T-01/M4 BUG: ScanAndEnforce reset disabled package, resetCount=%d", report.ResetCount)
	}
	afterScan, err := store.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterScan.Status != StatusDisabled || afterScan.TrafficBilled != 1000 || afterScan.TrafficUsedUp != 400 || afterScan.TrafficUsedDown != 600 || afterScan.CycleResetAt == nil || !afterScan.CycleResetAt.Equal(past) {
		t.Fatalf("T-01/M4 BUG: ScanAndEnforce mutated disabled package: %+v", afterScan)
	}
	pusher.mu.Lock()
	upserts := len(pusher.upsertCalls)
	pusher.mu.Unlock()
	if upserts != 0 {
		t.Fatalf("T-01 BUG: expected 0 credential upsert pushes for disabled package, got %d", upserts)
	}
}

// T-04 (C3-06): Pending (undispatched) revocation tombstones must NEVER be acked
// by an unrelated delta config ACK on the same server, and re-authorized users
// must have stale tombstones superseded rather than removed on replay.
func TestRound3T04PendingTombstoneNotAckedByUnrelatedDeltaAndSupersededOnRenew(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE servers ADD COLUMN config_version INTEGER NOT NULL DEFAULT 10`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	pusher := &confirmedFakePusher{}
	svc := NewService(store, pusher, WithClock(func() time.Time { return now }))

	pkg, err := svc.CreatePackage(ctx, Package{
		Name:              "RevokeTombstone",
		TrafficLimitBytes: 1000,
		BindAllNodes:      true,
		Enabled:           true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Enqueue an UNDISPATCHED pending revocation tombstone while server config_version is 10.
	tasks, err := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID:   up.ID,
		Username:        up.Username,
		ServerID:        1,
		InboundID:       1,
		InboundTag:      "inb-1x",
		Protocol:        "vless",
		CredentialEmail: up.CredentialEmail,
		Status:          RevocationPending,
	}}, now)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("EnqueueRevocationTasks failed: tasks=%+v err=%v", tasks, err)
	}
	if tasks[0].RequiredVersion != 0 {
		t.Fatalf("T-04 BUG: undispatched pending tombstone guessed required_version=%d instead of 0", tasks[0].RequiredVersion)
	}

	// An unrelated delta config sync v11 succeeds and is ACKed via AcknowledgeDeltaConfigOp.
	if err := svc.AcknowledgeDeltaConfigOp(ctx, 1, "op-unrelated-delta", 11); err != nil {
		t.Fatal(err)
	}
	pending, err := store.ListPendingRevocations(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("T-04 BUG: unrelated delta v11 ACK prematurely cleared pending tombstone! remaining=%+v", pending)
	}

	// Scenario B: User exhausts while server is offline (pending tombstone created),
	// then renews back to active before server reconnects -> ReplayPendingRevocations must NOT remove_users!
	if _, err := db.ExecContext(ctx, `UPDATE user_packages SET status = ?, traffic_billed = 1000 WHERE id = ?`, StatusExhausted, up.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RenewUserPackage(ctx, up.ID, RenewUserPackageRequest{AddDays: 30, AddTraffic: 5000, ResetUsage: true}); err != nil {
		t.Fatal(err)
	}
	pusher.mu.Lock()
	pusher.removeCalls = nil
	pusher.removeOutcomes = map[int64]SyncServerOutcome{1: {Version: 12, Applied: true}}
	pusher.mu.Unlock()
	if err := svc.ReplayPendingRevocations(ctx, 1); err != nil {
		t.Fatalf("ReplayPendingRevocations: %v", err)
	}
	pusher.mu.Lock()
	removed := len(pusher.removeCalls)
	pusher.mu.Unlock()
	if removed != 0 {
		t.Fatalf("T-04 BUG: ReplayPendingRevocations sent %d remove_users for renewed active user!", removed)
	}
}

// T-08 (C3-07): Concurrent RunInStatsTx (holding MaxOpenConns(1) SQLite conn) and
// ScanAndEnforce must NEVER deadlock due to enforceMu <-> SQLite lock-order inversion.
func TestRound3T08NoEnforceMuSQLiteDeadlock(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "t08_deadlock.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	ddl := `
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=2000;
CREATE TABLE users (username TEXT PRIMARY KEY, role TEXT NOT NULL DEFAULT 'user', is_active INTEGER NOT NULL DEFAULT 1);
CREATE TABLE servers (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE);
CREATE TABLE xray_inbounds (
    id INTEGER PRIMARY KEY AUTOINCREMENT, server_id INTEGER NOT NULL, tag TEXT NOT NULL, remark TEXT NOT NULL DEFAULT '',
    protocol TEXT NOT NULL, transport TEXT NOT NULL DEFAULT 'raw', security TEXT NOT NULL DEFAULT 'none',
    listen TEXT NOT NULL DEFAULT '0.0.0.0', port INTEGER NOT NULL, port_range TEXT NOT NULL DEFAULT '',
    settings_json TEXT NOT NULL DEFAULT '{}', stream_json TEXT NOT NULL DEFAULT '{}',
    traffic_multiplier REAL NOT NULL DEFAULT 1.0, enabled INTEGER NOT NULL DEFAULT 1, UNIQUE(server_id, tag)
);
CREATE TABLE packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, description TEXT NOT NULL DEFAULT '',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0, billing_direction TEXT NOT NULL DEFAULT 'both',
    duration_days INTEGER NOT NULL DEFAULT 30, reset_mode TEXT NOT NULL DEFAULT 'bind_day', reset_day INTEGER NOT NULL DEFAULT 1,
    speed_limit_mbps REAL NOT NULL DEFAULT 0, device_limit INTEGER NOT NULL DEFAULT 0, online_ip_limit INTEGER NOT NULL DEFAULT 0,
    ip_exceed_action TEXT NOT NULL DEFAULT 'reject', fallback_package_id INTEGER,
    allow_routed_exit INTEGER NOT NULL DEFAULT 0, max_routed_exits INTEGER NOT NULL DEFAULT 0,
    allow_self_forward INTEGER NOT NULL DEFAULT 0, max_forward_rules INTEGER NOT NULL DEFAULT 0,
    forward_multiplier REAL NOT NULL DEFAULT 1.0, enabled INTEGER NOT NULL DEFAULT 1, sort_order INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE user_packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT NOT NULL, package_id INTEGER NOT NULL,
    label TEXT NOT NULL DEFAULT '', credential_email TEXT NOT NULL UNIQUE, credential_uuid TEXT NOT NULL,
    credential_secret TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active', traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up INTEGER NOT NULL DEFAULT 0, traffic_used_down INTEGER NOT NULL DEFAULT 0, traffic_billed INTEGER NOT NULL DEFAULT 0,
    speed_override_mbps REAL NOT NULL DEFAULT -1, device_override INTEGER NOT NULL DEFAULT -1, online_ip_override INTEGER NOT NULL DEFAULT -1,
    sub_short_code TEXT NOT NULL DEFAULT '', started_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, expires_at DATETIME,
    cycle_reset_at DATETIME, degraded_to_id INTEGER, credentials_synced INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE package_node_settings (
    id INTEGER PRIMARY KEY AUTOINCREMENT, package_id INTEGER NOT NULL, inbound_id INTEGER NOT NULL,
    custom_name TEXT NOT NULL DEFAULT '', sort_order INTEGER NOT NULL DEFAULT 0,
    multiplier_override REAL NOT NULL DEFAULT -1, speed_override_mbps REAL NOT NULL DEFAULT -1,
    enabled INTEGER NOT NULL DEFAULT 1, UNIQUE(package_id, inbound_id)
);
INSERT INTO users VALUES ('alice', 'user', 1);
INSERT INTO servers VALUES (1, 'HK', 'hk.example', 'tok-t08');
INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, traffic_multiplier, enabled) VALUES (1, 1, 'inb-1x', 'HK', 'vless', 443, 1.0, 1);
`
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	svc := NewService(store, &confirmedFakePusher{}, WithClock(func() time.Time { return now }))
	pkg, err := svc.CreatePackage(ctx, Package{Name: "DeadlockPkg", TrafficLimitBytes: 1_000_000_000, BindAllNodes: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate RunInStatsTx outer SQLite transaction semantics directly (avoiding import cycle with agenthub).
	runInFakeStatsTx := func(runCtx context.Context, fn func(txCtx context.Context) error) error {
		tx, err := db.BeginTx(runCtx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(runCtx, `UPDATE servers SET name = name WHERE id = 1`); err != nil {
			_ = tx.Rollback()
			return err
		}
		hooks := storage.NewTxCommitHooks()
		txCtx := storage.WithTxCommitHooks(storage.WithTx(runCtx, tx), hooks)
		if err := fn(txCtx); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		hooks.Run()
		return nil
	}

	var errCount atomic.Int32
	var firstErr atomic.Value
	recordErr := func(e error) {
		if e != nil {
			errCount.Add(1)
			firstErr.CompareAndSwap(nil, e)
		}
	}

	const rounds = 50
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			rctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			err := runInFakeStatsTx(rctx, func(txCtx context.Context) error {
				if _, _, _, _, derr := svc.DeductForwardUsage(txCtx, up.ID, 10, 10, 20); derr != nil {
					return derr
				}
				_, aerr := svc.ApplyStatsReport(txCtx, StatsReport{
					ServerID:    1,
					ServerRole:  "full",
					WindowStart: now.Add(-10 * time.Second),
					WindowEnd:   now,
					UserDeltas:  []UserTrafficDelta{{Email: up.CredentialEmail, InboundTag: "inb-1x", UpBytes: 10, DownBytes: 10}},
				})
				return aerr
			})
			cancel()
			if err != nil && !errors.Is(err, context.Canceled) {
				recordErr(err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			rctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			_, err := svc.ScanAndEnforce(rctx)
			cancel()
			if err != nil && !errors.Is(err, context.Canceled) {
				recordErr(err)
			}
		}
	}()

	wg.Wait()
	if n := errCount.Load(); n > 0 {
		t.Fatalf("T-08 BUG: %d concurrent errors/timeouts between RunInStatsTx and ScanAndEnforce (first=%v)", n, firstErr.Load())
	}
}

func TestRound3C306DeltaOpAndFullSnapshotStrictAck(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO users VALUES ('bob', 'user', 1)`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	svc := NewService(store, nil, WithClock(func() time.Time { return now }))

	pkg, _ := svc.CreatePackage(ctx, Package{Name: "StrictAck", BindAllNodes: true, Enabled: true})
	up1, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	up2, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "bob", PackageID: pkg.ID})

	// Disable up1 so it is genuinely unauthorized on server 1.
	_, _ = db.ExecContext(ctx, `UPDATE user_packages SET status = ? WHERE id = ?`, StatusDisabled, up1.ID)

	// Task 1: dispatched with exact opID="op-delta-1", version=15.
	tasks1, err := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID:   up1.ID,
		Username:        up1.Username,
		ServerID:        1,
		InboundID:       1,
		InboundTag:      "inb-1x",
		Protocol:        "vless",
		CredentialEmail: up1.CredentialEmail,
		Status:          RevocationPending,
	}}, now)
	if err != nil || len(tasks1) != 1 || tasks1[0].CreatedSeq <= 0 {
		t.Fatalf("enqueue tasks1: %+v err=%v", tasks1, err)
	}
	if err := store.UpdateRevocationTaskDispatchOutcome(ctx, tasks1[0].ID, RevocationDispatched, 15, "op-delta-1", 15, "queued", now); err != nil {
		t.Fatal(err)
	}

	// Wrong opID or wrong version must NOT ack task 1.
	if n, err := store.AcknowledgeDeltaConfigOp(ctx, 1, "op-other", 15, now); err != nil || n != 0 {
		t.Fatalf("wrong opID must ack 0, got n=%d err=%v", n, err)
	}
	if n, err := store.AcknowledgeDeltaConfigOp(ctx, 1, "op-delta-1", 16, now); err != nil || n != 0 {
		t.Fatalf("wrong version must ack 0, got n=%d err=%v", n, err)
	}
	// Exact (serverID, opID, version) acks task 1.
	if err := svc.AcknowledgeDeltaConfigOp(ctx, 1, "op-delta-1", 15); err != nil {
		t.Fatal(err)
	}
	if rem, _ := store.ListPendingRevocations(ctx, 1); len(rem) != 0 {
		t.Fatalf("expected 0 pending after exact delta op ACK, got %+v", rem)
	}

	// Snapshot seq test: enqueue task for unauthorized up1 and authorized up2 BEFORE snapshotSeq,
	// then enqueue task 3 AFTER snapshotSeq.
	tOldUnauth, _ := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID: up1.ID, Username: up1.Username, ServerID: 1, InboundID: 1, InboundTag: "inb-1x",
		Protocol: "vless", CredentialEmail: up1.CredentialEmail, Status: RevocationPending,
	}}, now)
	tOldAuth, _ := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID: up2.ID, Username: up2.Username, ServerID: 1, InboundID: 1, InboundTag: "inb-1x",
		Protocol: "vless", CredentialEmail: up2.CredentialEmail, Status: RevocationPending,
	}}, now)
	snapSeq, err := svc.CurrentSyncSeq(ctx)
	if err != nil || snapSeq <= 0 {
		t.Fatalf("CurrentSyncSeq: seq=%d err=%v", snapSeq, err)
	}
	tAfterSnap, _ := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID: up1.ID, Username: up1.Username, ServerID: 1, InboundID: 2, InboundTag: "inb-2x",
		Protocol: "vless", CredentialEmail: up1.CredentialEmail, Status: RevocationPending,
	}}, now)

	// Full snapshot ACK rejects empty hash or version/hash mismatch.
	if err := svc.AcknowledgeFullConfigSnapshot(ctx, 1, 20, 20, "", "hash-20", snapSeq); err == nil {
		t.Fatal("expected error for empty configHash")
	}
	if err := svc.AcknowledgeFullConfigSnapshot(ctx, 1, 20, 20, "wrong", "hash-20", snapSeq); err == nil {
		t.Fatal("expected error for mismatched configHash")
	}
	if err := svc.AcknowledgeFullConfigSnapshot(ctx, 1, 19, 20, "hash-20", "hash-20", snapSeq); err == nil {
		t.Fatal("expected error for mismatched version")
	}
	// Valid full snapshot ACK settles tOldUnauth -> applied, tOldAuth -> superseded, leaves tAfterSnap pending!
	if err := svc.AcknowledgeFullConfigSnapshot(ctx, 1, 20, 20, "hash-20", "hash-20", snapSeq); err != nil {
		t.Fatalf("AcknowledgeFullConfigSnapshot: %v", err)
	}
	var st1, st2, st3 string
	_ = db.QueryRowContext(ctx, `SELECT status FROM credential_revocation_tasks WHERE id = ?`, tOldUnauth[0].ID).Scan(&st1)
	_ = db.QueryRowContext(ctx, `SELECT status FROM credential_revocation_tasks WHERE id = ?`, tOldAuth[0].ID).Scan(&st2)
	_ = db.QueryRowContext(ctx, `SELECT status FROM credential_revocation_tasks WHERE id = ?`, tAfterSnap[0].ID).Scan(&st3)
	if st1 != RevocationApplied || st2 != RevocationSuperseded || st3 != RevocationPending {
		t.Fatalf("unexpected statuses after snapshot ACK: unauth=%s (want applied) auth=%s (want superseded) after=%s (want pending)", st1, st2, st3)
	}
}

func TestRound3C308ResetUserPackageCycleCASAndLifecycleHook(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(24 * time.Hour)

	store := NewSQLStore(db)
	svc := NewService(store, nil, WithClock(func() time.Time { return now }))

	var events []string
	var commitHookRan atomic.Int32
	svc.SetLifecycleTxHook(func(txCtx context.Context, ev LifecycleTxEvent) error {
		if storage.TxFromContext(txCtx) == nil {
			return errors.New("expected active tx in LifecycleTxHook")
		}
		events = append(events, ev.Event+":"+ev.PrevStatus+"->"+ev.NewStatus)
		storage.OnTxCommit(txCtx, func() { commitHookRan.Add(1) })
		return nil
	})

	pkg, _ := svc.CreatePackage(ctx, Package{
		Name: "ResetCAS", TrafficLimitBytes: 1000, ResetMode: ResetModeFixedDay, ResetDay: 1, BindAllNodes: true, Enabled: true,
	})
	up, _ := svc.BindUserPackage(ctx, BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, ExpiresAt: &future})
	nextReset := NextCycleResetAt(now, pkg.ResetMode, pkg.ResetDay)

	// Case 1: exhausted + unexpired -> transitions to active, bumps auth_generation, supersedes tombstone.
	_, _ = db.ExecContext(ctx, `UPDATE user_packages SET status = ?, traffic_billed = 1000, cycle_reset_at = ?, credentials_synced = 1 WHERE id = ?`,
		StatusExhausted, formatTime(past), up.ID)
	tomb, _ := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID: up.ID, Username: up.Username, ServerID: 1, InboundID: 1, InboundTag: "inb-1x",
		Protocol: "vless", CredentialEmail: up.CredentialEmail, Status: RevocationPending,
	}}, now)
	prevGen := up.AuthGeneration
	updated, toActive, applied, err := store.ResetUserPackageCycleCAS(ctx, up.ID, nextReset, now)
	if err != nil || !applied || !toActive || updated.Status != StatusActive || updated.AuthGeneration <= prevGen {
		t.Fatalf("expected exhausted->active reset with bumped auth_generation, got up=%+v toActive=%v applied=%v err=%v",
			updated, toActive, applied, err)
	}
	var tombStatus string
	_ = db.QueryRowContext(ctx, `SELECT status FROM credential_revocation_tasks WHERE id = ?`, tomb[0].ID).Scan(&tombStatus)
	if tombStatus != RevocationSuperseded {
		t.Fatalf("expected old tombstone superseded on cycle reset recovery, got %q", tombStatus)
	}

	// Case 2: idempotent second call with already-advanced cycle_reset_at -> applied=false.
	if _, toActive2, applied2, err2 := store.ResetUserPackageCycleCAS(ctx, up.ID, nextReset, now); err2 != nil || applied2 || toActive2 {
		t.Fatalf("expected second reset skipped, got toActive=%v applied=%v err=%v", toActive2, applied2, err2)
	}

	// Case 3: exhausted + expired expires_at -> resets usage, does NOT restore active.
	_, _ = db.ExecContext(ctx, `UPDATE user_packages SET status = ?, traffic_billed = 1000, cycle_reset_at = ?, expires_at = ? WHERE id = ?`,
		StatusExhausted, formatTime(past), formatTime(past), up.ID)
	gotExp, toActExp, appExp, err := store.ResetUserPackageCycleCAS(ctx, up.ID, nextReset, now)
	if err != nil || !appExp || toActExp || gotExp.Status != StatusExhausted || gotExp.TrafficBilled != 0 {
		t.Fatalf("expected expired exhausted reset without revival, got up=%+v toAct=%v app=%v err=%v", gotExp, toActExp, appExp, err)
	}

	// Case 4: DeleteUserPackage fires LifecycleTxHook("deleted") and rolls back deletion if hook fails!
	svc.SetLifecycleTxHook(func(txCtx context.Context, ev LifecycleTxEvent) error {
		if ev.Event == "deleted" {
			return errors.New("abort delete")
		}
		return nil
	})
	if err := svc.DeleteUserPackage(ctx, up.ID); err == nil {
		t.Fatal("expected DeleteUserPackage to fail and roll back when LifecycleTxHook returns error")
	}
	if _, err := store.GetUserPackage(ctx, up.ID); err != nil {
		t.Fatalf("expected user_package to remain after rolled-back delete hook: %v", err)
	}
	if commitHookRan.Load() != 2 || len(events) != 2 {
		t.Fatalf("expected 2 committed lifecycle events and post-commit hooks, got hooks=%d events=%v", commitHookRan.Load(), events)
	}
}
