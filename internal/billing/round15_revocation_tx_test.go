package billing_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/storage"
)

type failingRevocationStore struct {
	*billing.SQLStore
	mu      sync.Mutex
	failErr error
}

func (s *failingRevocationStore) setFailErr(err error) {
	s.mu.Lock()
	s.failErr = err
	s.mu.Unlock()
}

func (s *failingRevocationStore) EnqueueRevocationTasks(ctx context.Context, tasks []billing.CredentialRevocationTask, now time.Time) ([]billing.CredentialRevocationTask, error) {
	s.mu.Lock()
	err := s.failErr
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.SQLStore.EnqueueRevocationTasks(ctx, tasks, now)
}

func TestRound15R403EnqueueRevocationErrorAbortsStatsTx(t *testing.T) {
	ctx := context.Background()
	db := setupAtomicDB(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	srvStore := agenthub.NewSQLServerStore(db)
	baseStore := billing.NewSQLStore(db)
	wrapStore := &failingRevocationStore{SQLStore: baseStore}
	pusher := &noopPostCommitPusher{}
	billSvc := billing.NewService(wrapStore, pusher, billing.WithClock(func() time.Time { return now }))

	pkg, err := billSvc.CreatePackage(ctx, billing.Package{
		Name: "R15RevokePkg", TrafficLimitBytes: 1000, BillingDirection: billing.BillingDirectionBoth,
		BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := billSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}

	wrapStore.setFailErr(errors.New("disk full writing revocation tombstone"))

	_, err = srvStore.RunInStatsTx(ctx, 1, "r15-rep-1", now.Unix(), func(txCtx context.Context) error {
		_, aerr := billSvc.ApplyStatsReport(txCtx, billing.StatsReport{
			ServerID: 1, ServerRole: "full", WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
			UserDeltas: []billing.UserTrafficDelta{{Email: up.CredentialEmail, InboundTag: "vless-hk", UpBytes: 500, DownBytes: 500}},
		})
		return aerr
	})
	if err == nil {
		t.Fatal("R4-03 BUG: EnqueueRevocationTasks error was swallowed instead of aborting stats tx")
	}

	gotUP, err := baseStore.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotUP.Status != billing.StatusActive || gotUP.TrafficBilled != 0 {
		t.Fatalf("R4-03 BUG: expected stats tx rolled back (active, billed=0), got status=%s billed=%d", gotUP.Status, gotUP.TrafficBilled)
	}
	if has, _ := srvStore.HasProcessedStatsReport(ctx, 1, "r15-rep-1"); has {
		t.Fatal("R4-03 BUG: failed report must NOT be claimed")
	}
	if pusher.removes.Load() != 0 {
		t.Fatalf("expected 0 remove pushes after rollback, got %d", pusher.removes.Load())
	}

	// Clearing fault allows clean retry and revocation tombstone commit.
	wrapStore.setFailErr(nil)
	dup, err := srvStore.RunInStatsTx(ctx, 1, "r15-rep-1", now.Unix(), func(txCtx context.Context) error {
		_, aerr := billSvc.ApplyStatsReport(txCtx, billing.StatsReport{
			ServerID: 1, ServerRole: "full", WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
			UserDeltas: []billing.UserTrafficDelta{{Email: up.CredentialEmail, InboundTag: "vless-hk", UpBytes: 500, DownBytes: 500}},
		})
		return aerr
	})
	if err != nil || dup {
		t.Fatalf("expected clean retry after clearing fault, got dup=%v err=%v", dup, err)
	}
	gotUP, _ = baseStore.GetUserPackage(ctx, up.ID)
	if gotUP.Status != billing.StatusExhausted {
		t.Fatalf("expected exhausted after clean retry, got %s", gotUP.Status)
	}
}

func TestRound15R403PostCommitDispatcherAndDirtyMarkerInTx(t *testing.T) {
	ctx := context.Background()
	db := setupAtomicDB(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	srvStore := agenthub.NewSQLServerStore(db)
	baseStore := billing.NewSQLStore(db)
	pusher := &noopPostCommitPusher{}

	var (
		dirtyInTx atomic.Bool
		dispatched atomic.Int32
	)
	queued := make(chan func(), 4)
	billSvc := billing.NewService(
		baseStore,
		pusher,
		billing.WithClock(func() time.Time { return now }),
		billing.WithDirtyMarker(func(ctx context.Context, serverIDs []int64, reason string) error {
			dirtyInTx.Store(storage.TxFromContext(ctx) != nil && len(serverIDs) == 1 && serverIDs[0] == 1)
			return nil
		}),
		billing.WithPostCommitDispatcher(func(fn func()) {
			dispatched.Add(1)
			queued <- fn
		}),
	)

	pkg, err := billSvc.CreatePackage(ctx, billing.Package{
		Name: "R15AsyncPkg", TrafficLimitBytes: 1000, BillingDirection: billing.BillingDirectionBoth,
		BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := billSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	if err != nil {
		t.Fatal(err)
	}

	_, err = srvStore.RunInStatsTx(ctx, 1, "r15-async-1", now.Unix(), func(txCtx context.Context) error {
		_, aerr := billSvc.ApplyStatsReport(txCtx, billing.StatsReport{
			ServerID: 1, ServerRole: "full", WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
			UserDeltas: []billing.UserTrafficDelta{{Email: up.CredentialEmail, InboundTag: "vless-hk", UpBytes: 500, DownBytes: 500}},
		})
		return aerr
	})
	if err != nil {
		t.Fatalf("RunInStatsTx: %v", err)
	}
	if !dirtyInTx.Load() {
		t.Fatal("expected billing dirtyMarker called inside active tx")
	}
	if dispatched.Load() != 1 || pusher.removes.Load() != 0 {
		t.Fatalf("expected revocation RPC deferred to dispatcher (dispatched=%d removes=%d)", dispatched.Load(), pusher.removes.Load())
	}
	(<-queued)()
	if pusher.removes.Load() != 1 {
		t.Fatalf("expected 1 remove after running dispatched closure, got %d", pusher.removes.Load())
	}
}
