package ratelimit

import (
	"context"
	"sync"
	"testing"
	"time"
)

type t507HookedStore struct {
	*SQLStore
	once             sync.Once
	afterListContext func()
}

func (s *t507HookedStore) ListServerUserLimitContexts(ctx context.Context, serverID int64, now time.Time) ([]ServerUserLimitContext, error) {
	contexts, err := s.SQLStore.ListServerUserLimitContexts(ctx, serverID, now)
	if err == nil && s.afterListContext != nil {
		s.once.Do(s.afterListContext)
	}
	return contexts, err
}

func TestT507_ConcurrentFullSnapshotNeverOutranksNewerIncrementalUpdate(t *testing.T) {
	runCase := func(t *testing.T, usePushAPI bool) {
		ctx := context.Background()
		db := setupWave1RLDB(t)

		// Start with package 1 = 10 Mbps and no inbound override on server 1 so package updates apply directly.
		if _, err := db.ExecContext(ctx, `
			DELETE FROM package_node_settings;
			UPDATE packages SET speed_limit_mbps = 10 WHERE id = 1;
		`); err != nil {
			t.Fatal(err)
		}

		baseStore := NewSQLStore(db)
		hooked := &t507HookedStore{SQLStore: baseStore}
		pusher := &spyRLPusher{}
		now := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
		svc := NewService(hooked, pusher, WithClock(func() time.Time { return now }))

		incStarted := make(chan struct{})
		incDone := make(chan error, 1)
		hooked.afterListContext = func() {
			// DB updates to stricter 1 Mbps right after full snapshot read old 10 Mbps.
			if _, err := db.ExecContext(ctx, `UPDATE packages SET speed_limit_mbps = 1 WHERE id = 1`); err != nil {
				incDone <- err
				close(incStarted)
				return
			}
			go func() {
				close(incStarted)
				incDone <- svc.PushUserPackage(ctx, 1)
			}()
			<-incStarted
			// Give the concurrent incremental push a chance to cut ahead if snapshot is unlocked.
			select {
			case err := <-incDone:
				incDone <- err
			case <-time.After(150 * time.Millisecond):
			}
		}

		if usePushAPI {
			if _, err := svc.PushServerSnapshot(ctx, 1, func(pCtx context.Context, snap *PushPayload) error {
				return pusher.PushRateLimits(pCtx, 1, *snap)
			}); err != nil {
				t.Fatalf("PushServerSnapshot: %v", err)
			}
		} else {
			snap, err := svc.BuildServerSnapshot(ctx, 1)
			if err != nil {
				t.Fatalf("BuildServerSnapshot: %v", err)
			}
			// Simulate caller delivering the built snapshot (as wiring did previously).
			if err := pusher.PushRateLimits(ctx, 1, *snap); err != nil {
				t.Fatalf("PushRateLimits(snap): %v", err)
			}
		}

		if incErr := <-incDone; incErr != nil {
			t.Fatalf("PushUserPackage: %v", incErr)
		}

		pusher.mu.Lock()
		calls := append([]PushPayload(nil), pusher.calls[1]...)
		pusher.mu.Unlock()
		if len(calls) < 2 {
			t.Fatalf("expected at least 2 pushes on server 1, got %d: %+v", len(calls), calls)
		}

		var highest PushPayload
		var highestAliceBPS int64
		for _, c := range calls {
			if c.Version >= highest.Version {
				highest = c
				for _, u := range c.Users {
					if u.Email == "p1-alice" {
						highestAliceBPS = u.SpeedLimitBPS
					}
				}
			}
		}

		wantBPS := MbpsToBytesPerSec(1)
		if highestAliceBPS != wantBPS {
			t.Fatalf("T5-07 BUG: highest version payload (v=%d) regressed p1-alice to %d B/s instead of latest 1 Mbps (%d B/s); all calls=%+v",
				highest.Version, highestAliceBPS, wantBPS, calls)
		}
		if usePushAPI && calls[0].Version >= calls[1].Version {
			t.Fatalf("T5-07 BUG: PushServerSnapshot delivered out of order: %+v", calls)
		}
	}

	t.Run("build_server_snapshot", func(t *testing.T) { runCase(t, false) })
	t.Run("push_server_snapshot", func(t *testing.T) { runCase(t, true) })
}
