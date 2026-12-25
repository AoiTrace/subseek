package forward

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
)

func TestRound3REQ04ScheduleDirtyFlushTrackedAndCanceledOnClose(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)

	entered := make(chan struct{})
	var ctxCanceled atomic.Bool
	disp := &mockDispatcher{
		onReqFn: func(rctx context.Context, _ int64, _ string, _ any) (json.RawMessage, error) {
			close(entered)
			select {
			case <-rctx.Done():
				ctxCanceled.Store(true)
				return nil, rctx.Err()
			case <-time.After(3 * time.Second):
				return nil, nil
			}
		},
	}
	svc, err := NewService(Deps{DB: db, Encryptor: newTestEncryptor(), Dispatcher: disp})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.store.MarkServersDirty(ctx, []int64{1}, "req04-test"); err != nil {
		t.Fatal(err)
	}
	svc.scheduleDirtyFlush(ctx, []int64{1})

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("dirty flush goroutine did not start")
	}

	// Close() must cancel the background flush context and wait for completion before returning.
	start := time.Now()
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !ctxCanceled.Load() {
		t.Fatalf("REQ-04 BUG: Close() did not cancel in-flight dirty flush context")
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("REQ-04 BUG: Close() waited too long (%v)", elapsed)
	}
	// Idempotent second Close() and post-Close scheduleDirtyFlush must not spawn or panic.
	if err := svc.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	_ = db.Close()
	svc.scheduleDirtyFlush(ctx, []int64{1})
}
