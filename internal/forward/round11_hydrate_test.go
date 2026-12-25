package forward

import (
	"context"
	"testing"
)

func TestRound11_CA10_C01_HydrateDirtyServerSendsEmptyTunnelCleanupAfterMasterRestart(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	enc := newTestEncryptor()

	svc1, err := NewService(Deps{DB: db, Encryptor: enc})
	if err != nil {
		t.Fatalf("NewService 1: %v", err)
	}
	enabled := true
	chain, _, err := svc1.CreateChain(ctx, ChainUpsertRequest{
		Name:     "r11-hydrate-tun-cleanup",
		Mode:     ModeClassic,
		Enabled:  &enabled,
		AutoSync: false,
		Classic: &ClassicForwardSpec{
			EntryServerID:    1,
			TargetType:       NodeLiteLanding,
			TargetServerID:   3,
			ListenPort:       32100,
			TargetPort:       1080,
			Protocol:         ProtoTCP,
			UseReverseTunnel: true,
		},
	})
	if err != nil {
		t.Fatalf("CreateChain: %v", err)
	}

	// Disable the chain so enabled tunnel payload is empty while forward_tunnels rows still exist.
	disabled := false
	if _, _, err := svc1.UpdateChain(ctx, chain.ID, ChainUpsertRequest{
		Name:     "r11-hydrate-tun-cleanup",
		Mode:     ModeClassic,
		Enabled:  &disabled,
		AutoSync: false,
		Classic: &ClassicForwardSpec{
			EntryServerID:    1,
			TargetType:       NodeLiteLanding,
			TargetServerID:   3,
			ListenPort:       32100,
			TargetPort:       1080,
			Protocol:         ProtoTCP,
			UseReverseTunnel: true,
		},
	}); err != nil {
		t.Fatalf("UpdateChain(disable): %v", err)
	}

	// Simulate Master restart: fresh Service instance has empty in-memory hadTunnels map.
	disp2 := &mockDispatcher{}
	svc2, err := NewService(Deps{DB: db, Encryptor: enc, Dispatcher: disp2})
	if err != nil {
		t.Fatalf("NewService 2: %v", err)
	}
	if err := svc2.HydrateDirtyServer(ctx, 3); err != nil {
		t.Fatalf("HydrateDirtyServer(3): %v", err)
	}

	var fwdCalls, tunCalls int
	var gotEmptyTunnel bool
	for _, c := range disp2.snapshotCalls() {
		if c.ServerID != 3 {
			continue
		}
		switch c.MsgType {
		case MsgForwardSync:
			fwdCalls++
		case MsgTunnelSync:
			tunCalls++
			if p, ok := c.Payload.(AgentTunnelSyncPayload); ok && len(p.Servers) == 0 && len(p.Clients) == 0 {
				gotEmptyTunnel = true
			}
		}
	}
	if fwdCalls != 1 || tunCalls != 1 || !gotEmptyTunnel {
		t.Fatalf("expected HydrateDirtyServer(3) to emit fwd=1 and empty tun=1 after master restart, got fwd=%d tun=%d empty=%v calls=%+v", fwdCalls, tunCalls, gotEmptyTunnel, disp2.snapshotCalls())
	}
}
