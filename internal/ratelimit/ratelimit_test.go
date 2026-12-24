package ratelimit

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type pushEvent struct {
	ServerID int64
	Payload  PushPayload
}

type fakePusher struct {
	mu     sync.Mutex
	events []pushEvent
}

func (f *fakePusher) PushRateLimits(_ context.Context, serverID int64, payload PushPayload) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, pushEvent{ServerID: serverID, Payload: payload})
	return nil
}

func (f *fakePusher) drain() []pushEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.events
	f.events = nil
	return out
}

func setupRateLimitDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "rl_test.db"))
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
CREATE TABLE servers (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE);
CREATE TABLE xray_inbounds (id INTEGER PRIMARY KEY AUTOINCREMENT, server_id INTEGER NOT NULL, tag TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1);
CREATE TABLE packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    speed_limit_mbps REAL NOT NULL DEFAULT 0,
    device_limit INTEGER NOT NULL DEFAULT 0,
    online_ip_limit INTEGER NOT NULL DEFAULT 0,
    ip_exceed_action TEXT NOT NULL DEFAULT 'reject'
);
CREATE TABLE user_packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL,
    package_id INTEGER NOT NULL,
    credential_email TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL DEFAULT 'active',
    speed_override_mbps REAL NOT NULL DEFAULT -1,
    device_override INTEGER NOT NULL DEFAULT -1,
    online_ip_override INTEGER NOT NULL DEFAULT -1
);
CREATE TABLE package_node_settings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    package_id INTEGER NOT NULL,
    inbound_id INTEGER NOT NULL,
    speed_override_mbps REAL NOT NULL DEFAULT -1,
    enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE ratelimit_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scope TEXT NOT NULL,
    scope_id INTEGER NOT NULL DEFAULT 0,
    mode TEXT NOT NULL,
    threshold_mbps REAL NOT NULL,
    sustain_seconds INTEGER NOT NULL DEFAULT 30,
    window_seconds INTEGER NOT NULL DEFAULT 60,
    burst_count INTEGER NOT NULL DEFAULT 3,
    limit_mbps REAL NOT NULL,
    duration_seconds INTEGER NOT NULL DEFAULT 300,
    cooldown_seconds INTEGER NOT NULL DEFAULT 60,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(scope, scope_id, mode)
);
CREATE TABLE speed_limit_audits (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id INTEGER,
    user_package_id INTEGER,
    username TEXT NOT NULL,
    credential_email TEXT NOT NULL DEFAULT '',
    rule_id INTEGER,
    trigger_mode TEXT NOT NULL,
    observed_mbps REAL NOT NULL DEFAULT 0,
    applied_limit_mbps REAL NOT NULL DEFAULT 0,
    duration_seconds INTEGER NOT NULL DEFAULT 0,
    action TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    triggered_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at DATETIME
);

INSERT INTO users VALUES ('alice'), ('bob');
INSERT INTO servers VALUES (1, 'HK', 'hk.example', 't1'), (2, 'JP', 'jp.example', 't2');
INSERT INTO xray_inbounds VALUES (1, 1, 'vless-1', 1), (2, 2, 'vless-2', 1);
INSERT INTO packages VALUES (1, 'Pro', 100, 10, 3, 'kick_oldest');
INSERT INTO package_node_settings VALUES (1, 1, 1, -1, 1), (2, 1, 2, 50, 1);
INSERT INTO user_packages VALUES (1, 'alice', 1, 'p1-alice', 'active', 80, 5, -1);
INSERT INTO user_packages VALUES (2, 'bob', 1, 'p2-bob', 'active', 0, -1, 1);
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	return db
}

func TestTwoLevelPriorityMergeAndHotPushDiff(t *testing.T) {
	ctx := context.Background()
	db := setupRateLimitDB(t)
	pusher := &fakePusher{}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	// 1 Mbps == 125,000 B/s
	if got := MbpsToBytesPerSec(8); got != 1_000_000 {
		t.Fatalf("expected 1,000,000 B/s for 8 Mbps, got %d", got)
	}

	// Push alice: server 1 inherits user override (80 Mbps), server 2 has node override (50 Mbps).
	// Device override = 5 (user), OnlineIP inherits pkg = 3, Action = kick_oldest.
	if err := svc.PushUserPackage(ctx, 1); err != nil {
		t.Fatalf("push alice: %v", err)
	}
	evs := pusher.drain()
	if len(evs) != 2 {
		t.Fatalf("expected 2 server pushes, got %d", len(evs))
	}
	if evs[0].ServerID != 1 || evs[0].Payload.Users[0].SpeedLimitBPS != MbpsToBytesPerSec(80) ||
		evs[0].Payload.Users[0].DeviceLimit != 5 || evs[0].Payload.Users[0].OnlineIPLimit != 3 ||
		evs[0].Payload.Users[0].IPExceedAction != IPExceedKickOldest {
		t.Fatalf("unexpected server 1 push: %+v", evs[0])
	}
	if evs[1].ServerID != 2 || evs[1].Payload.Users[0].SpeedLimitBPS != MbpsToBytesPerSec(50) {
		t.Fatalf("unexpected server 2 push: %+v", evs[1])
	}

	// Explicit temp limit stricter than user override wins (min(80, 10) = 10).
	pkg := PackageLimitDefaults{SpeedLimitMbps: 100, DeviceLimit: 10, OnlineIPLimit: 3, IPExceedAction: IPExceedReject}
	user := UserLimitOverride{CredentialEmail: "p1-alice", SpeedOverrideMbps: 80, DeviceOverride: -1, OnlineIPOverride: -1}
	temp := &ActiveTempLimit{LimitMbps: 10, ExpiresAt: now.Add(time.Minute)}
	merged := MergeEffectiveLimit(pkg, user, -1, temp, now)
	if merged.SpeedLimitMbps != 10 || merged.TempUntilUnix != temp.ExpiresAt.Unix() {
		t.Fatalf("expected temp limit 10 Mbps to win, got %+v", merged)
	}

	// Bob has explicit speed_override=0 (unlimited) on server 1, while node override=50 on server 2 still applies.
	if err := svc.PushUserPackage(ctx, 2); err != nil {
		t.Fatalf("push bob: %v", err)
	}
	evs = pusher.drain()
	if evs[0].Payload.Users[0].SpeedLimitBPS != 0 || evs[0].Payload.Users[0].OnlineIPLimit != 1 {
		t.Fatalf("unexpected bob server 1 push: %+v", evs[0])
	}
	if evs[1].Payload.Users[0].SpeedLimitBPS != MbpsToBytesPerSec(50) {
		t.Fatalf("unexpected bob server 2 push: %+v", evs[1])
	}

	// Remove server 2 from package_node_settings -> next push sends remove_emails to server 2!
	_, _ = db.Exec(`DELETE FROM package_node_settings WHERE id = 2`)
	if err := svc.PushUserPackage(ctx, 1); err != nil {
		t.Fatalf("repush alice: %v", err)
	}
	evs = pusher.drain()
	if len(evs) != 2 || len(evs[0].Payload.RemoveEmails) != 1 || evs[0].ServerID != 2 || evs[0].Payload.RemoveEmails[0] != "p1-alice" {
		t.Fatalf("expected diff remove push to server 2, got %+v", evs)
	}
}

func TestSpeedMonitorSustainedAndRecoveryAndCooldown(t *testing.T) {
	ctx := context.Background()
	db := setupRateLimitDB(t)
	pusher := &fakePusher{}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	// Global sustained rule: > 50 Mbps for 30s -> limit 10 Mbps for 120s, cooldown 60s.
	_, err := svc.CreateRule(ctx, Rule{
		Scope: ScopeGlobal, Mode: ModeSustained,
		ThresholdMbps: 50, SustainSeconds: 30,
		LimitMbps: 10, DurationSeconds: 120, CooldownSeconds: 60, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create rule: %v", err)
	}

	highBPS := MbpsToBytesPerSec(80)
	lowBPS := MbpsToBytesPerSec(20)

	// Window 1 [0, 10s]: high -> not yet 30s.
	audits, err := svc.EvaluateSpeedReport(ctx, SpeedReport{
		ServerID: 1, WindowStart: now, WindowEnd: now.Add(10 * time.Second),
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: highBPS}},
	})
	if err != nil || len(audits) != 0 {
		t.Fatalf("expected no trigger at 10s, got %v %v", audits, err)
	}

	// Window 2 [10s, 20s]: dips low -> resets accumulator!
	now = now.Add(10 * time.Second)
	audits, _ = svc.EvaluateSpeedReport(ctx, SpeedReport{
		ServerID: 1, WindowStart: now, WindowEnd: now.Add(10 * time.Second),
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: lowBPS}},
	})
	if len(audits) != 0 {
		t.Fatalf("expected no trigger on dip")
	}

	// Windows [20,30], [30,40], [40,50]: 30s continuous high -> MUST trigger on 3rd window!
	for i := 0; i < 3; i++ {
		now = now.Add(10 * time.Second)
		audits, err = svc.EvaluateSpeedReport(ctx, SpeedReport{
			ServerID: 1, WindowStart: now, WindowEnd: now.Add(10 * time.Second),
			Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: highBPS}},
		})
		if err != nil {
			t.Fatalf("eval step %d: %v", i, err)
		}
		if i < 2 && len(audits) != 0 {
			t.Fatalf("triggered too early at step %d", i)
		}
	}
	if len(audits) != 1 || audits[0].Action != AuditApplied || audits[0].AppliedLimitMbps != 10 {
		t.Fatalf("expected applied 10 Mbps audit, got %+v", audits)
	}
	evs := pusher.drain()
	if len(evs) != 2 || evs[0].Payload.Users[0].SpeedLimitBPS != MbpsToBytesPerSec(80) ||
		evs[0].Payload.Users[0].TempSpeedLimitBPS != MbpsToBytesPerSec(10) ||
		evs[0].Payload.Users[0].TempUntilUnix == 0 {
		t.Fatalf("expected base=80 Mbps and temp=10 Mbps push on both servers, got %+v", evs)
	}

	// Advance past duration (120s) -> auto-expires, restores normal 80/50 Mbps, writes expired audit, enters 60s cooldown.
	now = now.Add(121 * time.Second)
	expired, err := svc.SweepExpired(ctx)
	if err != nil || len(expired) != 1 || expired[0].Action != AuditExpired {
		t.Fatalf("expected expired audit, got %+v %v", expired, err)
	}
	evs = pusher.drain()
	if len(evs) != 2 || evs[0].Payload.Users[0].SpeedLimitBPS != MbpsToBytesPerSec(80) || evs[0].Payload.Users[0].TempUntilUnix != 0 {
		t.Fatalf("expected restored normal speed push, got %+v", evs)
	}

	// During 60s cooldown, even sustained spikes must NOT re-trigger.
	for i := 0; i < 4; i++ {
		audits, _ = svc.EvaluateSpeedReport(ctx, SpeedReport{
			ServerID: 1, WindowStart: now, WindowEnd: now.Add(10 * time.Second),
			Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: highBPS}},
		})
		if len(audits) != 0 {
			t.Fatalf("must not trigger during cooldown")
		}
		now = now.Add(10 * time.Second)
	}
}

func TestSpeedMonitorBurstScopePrecedenceAndManualRelease(t *testing.T) {
	ctx := context.Background()
	db := setupRateLimitDB(t)
	pusher := &fakePusher{}
	now := time.Date(2026, 6, 1, 15, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	// Global burst rule: > 100 Mbps, 5 times in 60s -> 20 Mbps.
	_, _ = svc.CreateRule(ctx, Rule{
		Scope: ScopeGlobal, Mode: ModeBurst,
		ThresholdMbps: 100, WindowSeconds: 60, BurstCount: 5,
		LimitMbps: 20, DurationSeconds: 300, CooldownSeconds: 30, Enabled: true,
	})
	// Finer user_package override for alice: > 40 Mbps, 3 times in 60s -> 5 Mbps.
	_, _ = svc.CreateRule(ctx, Rule{
		Scope: ScopeUserPackage, ScopeID: 1, Mode: ModeBurst,
		ThresholdMbps: 40, WindowSeconds: 60, BurstCount: 3,
		LimitMbps: 5, DurationSeconds: 300, CooldownSeconds: 30, Enabled: true,
	})

	spikeBPS := MbpsToBytesPerSec(60)
	// Hit 1 at t=0s
	audits, _ := svc.EvaluateSpeedReport(ctx, SpeedReport{
		ServerID: 1, WindowStart: now, WindowEnd: now,
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: spikeBPS}},
	})
	if len(audits) != 0 {
		t.Fatalf("unexpected trigger at hit 1")
	}
	// Advance 65s so hit 1 falls out of 60s window!
	now = now.Add(65 * time.Second)
	// Hit 2 (now 1st in window)
	audits, _ = svc.EvaluateSpeedReport(ctx, SpeedReport{
		ServerID: 1, WindowStart: now, WindowEnd: now,
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: spikeBPS}},
	})
	if len(audits) != 0 {
		t.Fatalf("unexpected trigger after prune")
	}
	// Hit 3 (2nd in window)
	now = now.Add(10 * time.Second)
	_, _ = svc.EvaluateSpeedReport(ctx, SpeedReport{
		ServerID: 1, WindowStart: now, WindowEnd: now,
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: spikeBPS}},
	})
	// Hit 4 (3rd in window -> triggers user_package 5 Mbps override, NOT global 20 Mbps!)
	now = now.Add(10 * time.Second)
	audits, _ = svc.EvaluateSpeedReport(ctx, SpeedReport{
		ServerID: 1, WindowStart: now, WindowEnd: now,
		Samples: []UserSpeedSample{{Email: "p1-alice", PeakDownBPS: spikeBPS}},
	})
	if len(audits) != 1 || audits[0].AppliedLimitMbps != 5 || audits[0].TriggerMode != ModeBurst {
		t.Fatalf("expected user_package burst override 5 Mbps, got %+v", audits)
	}

	// Admin manual release -> writes released audit & removes active temp limit.
	rel, err := svc.ReleaseTempLimit(ctx, 1, "admin")
	if err != nil || rel.Action != AuditReleased {
		t.Fatalf("expected manual release audit, got %+v %v", rel, err)
	}
	if active := svc.ListActiveTempLimits(); len(active) != 0 {
		t.Fatalf("expected no active temp limits after release, got %+v", active)
	}
	list, total, err := svc.ListAudits(ctx, AuditFilter{Username: "alice"})
	if err != nil || total != 2 || len(list) != 2 {
		t.Fatalf("expected 2 audits for alice, got total=%d len=%d err=%v", total, len(list), err)
	}
}

func TestSpeedMonitorConcurrentRaceFree(t *testing.T) {
	ctx := context.Background()
	db := setupRateLimitDB(t)
	pusher := &fakePusher{}
	now := time.Date(2026, 6, 1, 18, 0, 0, 0, time.UTC)
	svc := NewService(NewSQLStore(db), pusher, WithClock(func() time.Time { return now }))

	_, _ = svc.CreateRule(ctx, Rule{
		Scope: ScopeGlobal, Mode: ModeBurst,
		ThresholdMbps: 20, WindowSeconds: 60, BurstCount: 2,
		LimitMbps: 5, DurationSeconds: 60, CooldownSeconds: 10, Enabled: true,
	})

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			email := "p1-alice"
			if i%2 == 0 {
				email = "p2-bob"
			}
			_, _ = svc.EvaluateSpeedReport(ctx, SpeedReport{
				ServerID: 1, WindowStart: now, WindowEnd: now.Add(time.Second),
				Samples: []UserSpeedSample{{Email: email, PeakDownBPS: MbpsToBytesPerSec(50)}},
			})
			_ = svc.ListActiveTempLimits()
			_, _ = svc.SweepExpired(ctx)
		}(i)
	}
	wg.Wait()
}
