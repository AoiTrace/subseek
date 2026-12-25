package ratelimit

import (
	"context"
	"sync"
	"testing"
)

type spyRLPusher struct {
	mu    sync.Mutex
	calls map[int64][]PushPayload
}

func (p *spyRLPusher) PushRateLimits(_ context.Context, serverID int64, payload PushPayload) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls == nil {
		p.calls = make(map[int64][]PushPayload)
	}
	p.calls[serverID] = append(p.calls[serverID], payload)
	return nil
}

func TestRemediationP106OnPackageLimitsOrNodesChangedSendsReplaceAll(t *testing.T) {
	ctx := context.Background()
	db := setupWave1RLDB(t)
	pusher := &spyRLPusher{}
	svc := NewService(NewSQLStore(db), pusher)

	// Move package 1 from server 1 to server 2 -> notify both server 1 (removed) and server 2 (added).
	if err := svc.OnPackageLimitsOrNodesChanged(ctx, 1, []int64{1, 2}, []string{"p1-alice"}); err != nil {
		t.Fatalf("OnPackageLimitsOrNodesChanged: %v", err)
	}
	pusher.mu.Lock()
	defer pusher.mu.Unlock()
	for _, sid := range []int64{1, 2} {
		list := pusher.calls[sid]
		if len(list) != 1 {
			t.Fatalf("expected 1 push to server %d, got %d", sid, len(list))
		}
		if !list[0].ReplaceAll {
			t.Fatalf("expected ReplaceAll=true on server %d snapshot push, got %+v", sid, list[0])
		}
	}
}
