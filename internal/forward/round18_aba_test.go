package forward

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestT503_ForwardOutboxRetryAckNeverClearsSubsequentNewTask(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	disp := &mockDispatcher{}
	svc, err := NewService(Deps{DB: db, Dispatcher: disp, AllowPrivateTargets: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()

	// Task A on server 1 -> seq = 1.
	if err := svc.Store().CreateRule(ctx, RuleRecord{
		ID: "t503-task-a", ServerID: 1, ListenPort: 39401, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	var fSeqA int64
	if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq FROM dirty_forward_servers WHERE server_id = 1`).Scan(&fSeqA); err != nil {
		t.Fatalf("read task A seq: %v", err)
	}
	if fSeqA != 1 {
		t.Fatalf("expected task A forward_dirty_seq=1, got %d", fSeqA)
	}

	// Dispatch task A twice (v1 -> seq=1, retry v2 -> seq=1).
	if err := svc.HydrateServerOutbox(ctx, 1, false); err != nil {
		t.Fatalf("hydrate v1: %v", err)
	}
	if err := svc.HydrateServerOutbox(ctx, 1, false); err != nil {
		t.Fatalf("hydrate v2: %v", err)
	}
	var fwdVers []int64
	for _, c := range disp.snapshotCalls() {
		if c.ServerID == 1 && c.MsgType == MsgForwardSync {
			fwdVers = append(fwdVers, c.Payload.(AgentForwardSyncPayload).Version)
		}
	}
	if len(fwdVers) != 2 || fwdVers[1] <= fwdVers[0] {
		t.Fatalf("expected two ascending forward.sync versions, got %v", fwdVers)
	}
	v1, v2 := fwdVers[0], fwdVers[1]

	// ACK v1 clears task A and empties dirty_forward_servers.
	svc.HandleForwardStatus(1, AgentForwardStatusPayload{OK: true, Version: v1, ActiveEngine: "relay"})
	svc.statusMu.RLock()
	_, v2StillInMem := svc.dispatchedFwd[1][v2]
	svc.statusMu.RUnlock()
	if v2StillInMem {
		t.Fatalf("M24 BUG: same-seq retry v2 (%d) remained in dispatchedFwd[1] after v1 (%d) ACK", v2, v1)
	}
	if seq, ok := svc.lookupForwardDispatchSeq(ctx, 1, v2); ok {
		t.Fatalf("M24 BUG: lookupForwardDispatchSeq(1, v2=%d) still returned (seq=%d, ok=true) after v1 ACK", v2, seq)
	}
	dirty, err := svc.Store().ListDirtyServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 0 {
		t.Fatalf("expected dirty_forward_servers empty after v1 ACK, got %v", dirty)
	}

	// Create brand new Task B (never dispatched) -> seq MUST be 2 (never reused 1).
	if err := svc.Store().CreateRule(ctx, RuleRecord{
		ID: "t503-task-b", ServerID: 1, ListenPort: 39402, TargetHost: "93.184.216.34", TargetPort: 8443, Protocol: ProtoTCP, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	dirty, err = svc.Store().ListDirtyServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 1 || dirty[0] != 1 {
		t.Fatalf("expected dirty_forward_servers=[1] after creating task B, got %v", dirty)
	}

	// Late retry ACK v2 for task A MUST NOT clear task B.
	svc.HandleForwardStatus(1, AgentForwardStatusPayload{OK: true, Version: v2, ActiveEngine: "relay"})
	var fSeqB int64
	if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq FROM dirty_forward_servers WHERE server_id = 1`).Scan(&fSeqB); err != nil {
		t.Fatalf("T5-03 BUG: late retry ACK v2 cleared brand new task B! err=%v", err)
	}
	if fSeqB != 2 {
		t.Fatalf("T5-03 BUG: expected monotonic forward_dirty_seq=2 for task B, got %d", fSeqB)
	}

	// Belt-and-suspenders: even direct seq<=1 clear MUST NOT touch task B.
	if err := svc.Store().clearDirtyForwardIfSeqLE(ctx, 1, 1); err != nil {
		t.Fatalf("clearDirtyForwardIfSeqLE(1, 1): %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq FROM dirty_forward_servers WHERE server_id = 1`).Scan(&fSeqB); err != nil || fSeqB != 2 {
		t.Fatalf("T5-03 BUG: direct clearDirtyForwardIfSeqLE(1, 1) touched task B (seq=%d err=%v)", fSeqB, err)
	}

	// Dispatch task B as v3 and confirm v3 -> now dirty clears cleanly.
	disp.mu.Lock()
	disp.calls = nil
	disp.mu.Unlock()
	if err := svc.HydrateServerOutbox(ctx, 1, false); err != nil {
		t.Fatalf("hydrate v3: %v", err)
	}
	var v3 int64
	for _, c := range disp.snapshotCalls() {
		if c.ServerID == 1 && c.MsgType == MsgForwardSync {
			v3 = c.Payload.(AgentForwardSyncPayload).Version
		}
	}
	if v3 <= v2 {
		t.Fatalf("expected v3 (%d) > v2 (%d)", v3, v2)
	}
	svc.HandleForwardStatus(1, AgentForwardStatusPayload{OK: true, Version: v3, ActiveEngine: "relay"})
	dirty, err = svc.Store().ListDirtyServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 0 {
		t.Fatalf("expected dirty_forward_servers empty after v3 ACK, got %v", dirty)
	}
}

func TestT504_TunnelOutboxRetryAckNeverClearsSubsequentTeardownTask(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	enc := newTestEncryptor()
	disp1 := &mockDispatcher{}
	clockNow := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)

	svc1, err := NewService(Deps{
		DB:                  db,
		Encryptor:           enc,
		Dispatcher:          disp1,
		AllowPrivateTargets: true,
		Clock:               func() time.Time { return clockNow },
	})
	if err != nil {
		t.Fatal(err)
	}

	chain, _, err := svc1.CreateChain(ctx, ChainUpsertRequest{
		Name: "T504-Chain", Mode: ModeClassic, AutoSync: false,
		Classic: &ClassicForwardSpec{
			EntryServerID: 1, TargetType: NodeLiteLanding, TargetServerID: 3,
			ListenPort: 39450, TargetPort: 1080, Protocol: ProtoTCP, UseReverseTunnel: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Hydrate server 3 twice -> (fwd1, tun1) and retry (fwd2, tun2), both bound to seq=1.
	if err := svc1.HydrateServerOutbox(ctx, 3, false); err != nil {
		t.Fatalf("hydrate 1: %v", err)
	}
	if err := svc1.HydrateServerOutbox(ctx, 3, false); err != nil {
		t.Fatalf("hydrate 2: %v", err)
	}
	var fwdVers, tunVers []int64
	for _, c := range disp1.snapshotCalls() {
		if c.ServerID != 3 {
			continue
		}
		switch c.MsgType {
		case MsgForwardSync:
			fwdVers = append(fwdVers, c.Payload.(AgentForwardSyncPayload).Version)
		case MsgTunnelSync:
			tunVers = append(tunVers, c.Payload.(AgentTunnelSyncPayload).Version)
		}
	}
	if len(fwdVers) != 2 || len(tunVers) != 2 || fwdVers[1] <= fwdVers[0] || tunVers[1] <= tunVers[0] {
		t.Fatalf("expected two ascending fwd/tun versions, got fwd=%v tun=%v", fwdVers, tunVers)
	}

	// ACK fwd1 and tun1 -> deletes server 3 row completely from dirty_forward_servers.
	svc1.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: fwdVers[0], ActiveEngine: "relay"})
	svc1.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tunVers[0]})
	svc1.statusMu.RLock()
	_, tun2StillInMem := svc1.dispatchedTun[3][tunVers[1]]
	svc1.statusMu.RUnlock()
	if tun2StillInMem {
		t.Fatalf("M24 BUG: same-seq retry tv2 (%d) remained in dispatchedTun[3] after tv1 (%d) ACK", tunVers[1], tunVers[0])
	}
	if seq, ok := svc1.lookupTunnelDispatchSeq(ctx, 3, tunVers[1]); ok {
		t.Fatalf("M24 BUG: lookupTunnelDispatchSeq(3, tv2=%d) still returned (seq=%d, ok=true) after tv1 ACK", tunVers[1], seq)
	}
	var cnt int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = 3`).Scan(&cnt); err != nil || cnt != 0 {
		t.Fatalf("expected server 3 dirty row cleared after fwd1+tun1 ACK, got cnt=%d err=%v", cnt, err)
	}

	// Simulate server 3 going offline before DeleteChain so teardown stays unACKed across restart.
	disp1.mu.Lock()
	disp1.onReqFn = func(_ context.Context, _ int64, _ string, _ any) (json.RawMessage, error) {
		return nil, errors.New("agent offline")
	}
	disp1.mu.Unlock()

	// Physically delete the chain and its sole tunnel -> creates new teardown task on server 3.
	if err := svc1.DeleteChain(ctx, chain.ID); err != nil {
		t.Fatal(err)
	}
	var tunRows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM forward_tunnels`).Scan(&tunRows); err != nil || tunRows != 0 {
		t.Fatalf("expected 0 forward_tunnels rows after DeleteChain, got %d err=%v", tunRows, err)
	}

	// Late retry ACK tun2 (same Service instance) MUST NOT clear teardown task!
	svc1.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tunVers[1]})
	var fSeq, tSeq, needTun int64
	if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = 3`).Scan(&fSeq, &tSeq, &needTun); err != nil {
		t.Fatalf("T5-04 BUG: late retry tunnel ACK tun2 cleared teardown task! err=%v", err)
	}
	if tSeq != 2 || needTun != 1 {
		t.Fatalf("T5-04 BUG: expected tunnel_dirty_seq=2 needs_tunnel_sync=1 after DeleteChain+stale tun2 ACK, got fSeq=%d tSeq=%d needTun=%d", fSeq, tSeq, needTun)
	}
	_ = svc1.Close()

	// Simulate Master restart within the same millisecond and fresh Service instance.
	disp2 := &mockDispatcher{}
	svc2, err := NewService(Deps{
		DB:                  db,
		Encryptor:           enc,
		Dispatcher:          disp2,
		AllowPrivateTargets: true,
		Clock:               func() time.Time { return clockNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc2.Close() }()

	// Late retry ACK tun2 and direct seq<=1 clear after restart MUST still preserve teardown task.
	svc2.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tunVers[1]})
	if err := svc2.Store().clearDirtyTunnelIfSeqLE(ctx, 3, 1); err != nil {
		t.Fatalf("clearDirtyTunnelIfSeqLE(3, 1): %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = 3`).Scan(&fSeq, &tSeq, &needTun); err != nil {
		t.Fatalf("T5-04 BUG: post-restart stale clear wiped teardown task! err=%v", err)
	}
	if tSeq != 2 || needTun != 1 {
		t.Fatalf("T5-04 BUG: expected post-restart tunnel_dirty_seq=2 needs_tunnel_sync=1, got fSeq=%d tSeq=%d needTun=%d", fSeq, tSeq, needTun)
	}

	// Hydrate after restart MUST emit empty tunnel.sync teardown and forward.sync.
	if err := svc2.HydrateServerOutbox(ctx, 3, false); err != nil {
		t.Fatalf("svc2.HydrateServerOutbox: %v", err)
	}
	var fwd3, tun3 int64
	var gotEmpty bool
	for _, c := range disp2.snapshotCalls() {
		if c.ServerID != 3 {
			continue
		}
		switch c.MsgType {
		case MsgForwardSync:
			fwd3 = c.Payload.(AgentForwardSyncPayload).Version
		case MsgTunnelSync:
			p := c.Payload.(AgentTunnelSyncPayload)
			tun3 = p.Version
			if len(p.Servers) == 0 && len(p.Clients) == 0 {
				gotEmpty = true
			}
		}
	}
	if !gotEmpty || fwd3 <= 0 || tun3 <= tunVers[1] {
		t.Fatalf("expected empty tunnel.sync (tun3>%d) and fwd3>0 after restart, got empty=%v fwd3=%d tun3=%d", tunVers[1], gotEmpty, fwd3, tun3)
	}

	// Forward ACK alone preserves teardown task; matching tun3 ACK clears it completely.
	svc2.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: fwd3, ActiveEngine: "relay"})
	if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = 3`).Scan(&fSeq, &tSeq, &needTun); err != nil || fSeq != 0 || tSeq != 2 || needTun != 1 {
		t.Fatalf("expected fSeq=0 tSeq=2 needTun=1 after fwd3 ACK, got fSeq=%d tSeq=%d needTun=%d err=%v", fSeq, tSeq, needTun, err)
	}
	svc2.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tun3})
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = 3`).Scan(&cnt); err != nil || cnt != 0 {
		t.Fatalf("expected server 3 dirty row removed after tun3 ACK, got cnt=%d err=%v", cnt, err)
	}
}

func TestC1802_RestartAfterCleanDeleteWithClockRollbackNeverReusesDispatchedVersion(t *testing.T) {
	ctx := context.Background()
	t.Run("exact_collision_aba_wiped_teardown", func(t *testing.T) {
		db := setupTestDB(t)
		enc := newTestEncryptor()
		disp1 := &mockDispatcher{}
		clockNow := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)

		svc1, err := NewService(Deps{
			DB:                  db,
			Encryptor:           enc,
			Dispatcher:          disp1,
			AllowPrivateTargets: true,
			Clock:               func() time.Time { return clockNow },
		})
		if err != nil {
			t.Fatal(err)
		}

		chain, _, err := svc1.CreateChain(ctx, ChainUpsertRequest{
			Name: "C1802-Chain", Mode: ModeClassic, AutoSync: false,
			Classic: &ClassicForwardSpec{
				EntryServerID: 1, TargetType: NodeLiteLanding, TargetServerID: 3,
				ListenPort: 39550, TargetPort: 1080, Protocol: ProtoTCP, UseReverseTunnel: true,
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		// Task A on server 3 (seq=1): hydrate twice -> (fwd1, tun1) and retry (fwd2, tun2).
		if err := svc1.HydrateServerOutbox(ctx, 3, false); err != nil {
			t.Fatalf("hydrate 1: %v", err)
		}
		if err := svc1.HydrateServerOutbox(ctx, 3, false); err != nil {
			t.Fatalf("hydrate 2: %v", err)
		}
		var fwdVers, tunVers []int64
		for _, c := range disp1.snapshotCalls() {
			if c.ServerID != 3 {
				continue
			}
			switch c.MsgType {
			case MsgForwardSync:
				fwdVers = append(fwdVers, c.Payload.(AgentForwardSyncPayload).Version)
			case MsgTunnelSync:
				tunVers = append(tunVers, c.Payload.(AgentTunnelSyncPayload).Version)
			}
		}
		if len(fwdVers) != 2 || len(tunVers) != 2 || fwdVers[1] <= fwdVers[0] || tunVers[1] <= tunVers[0] {
			t.Fatalf("expected two ascending fwd/tun versions, got fwd=%v tun=%v", fwdVers, tunVers)
		}
		tun2 := tunVers[1]

		// First pair ACK deletes server 3 row completely from dirty_forward_servers.
		svc1.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: fwdVers[0], ActiveEngine: "relay"})
		svc1.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tunVers[0]})
		var cnt int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = 3`).Scan(&cnt); err != nil || cnt != 0 {
			t.Fatalf("expected server 3 dirty row cleared after first ACK pair, got cnt=%d err=%v", cnt, err)
		}

		// Clear server 1's unrelated dirty row so dirty_forward_servers is literally 0 rows (matches Probe E2c).
		if err := svc1.Store().ClearDirtyServer(ctx, 1); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_forward_servers`).Scan(&cnt); err != nil || cnt != 0 {
			t.Fatalf("expected dirty_forward_servers completely empty (0 rows), got cnt=%d err=%v", cnt, err)
		}

		// Persist teardown task B (seq=2) and simulate crash/restart before flushDirtyServerIDs runs.
		if _, err := svc1.Store().DeleteChain(ctx, chain.ID); err != nil {
			t.Fatal(err)
		}
		_ = svc1.Close()

		// Roll clock back so a fresh Service without persistent version high-water mark
		// re-allocates fwd3 = tun2-1 and tun3 = tun2 (exact ABA collision with in-flight retry tun2).
		clockNow = time.UnixMilli(tun2 - 2).UTC()
		disp2 := &mockDispatcher{}
		svc2, err := NewService(Deps{
			DB:                  db,
			Encryptor:           enc,
			Dispatcher:          disp2,
			AllowPrivateTargets: true,
			Clock:               func() time.Time { return clockNow },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = svc2.Close() }()

		if err := svc2.HydrateServerOutbox(ctx, 3, false); err != nil {
			t.Fatalf("svc2.HydrateServerOutbox: %v", err)
		}
		var fwd3, tun3 int64
		for _, c := range disp2.snapshotCalls() {
			if c.ServerID != 3 {
				continue
			}
			switch c.MsgType {
			case MsgForwardSync:
				fwd3 = c.Payload.(AgentForwardSyncPayload).Version
			case MsgTunnelSync:
				tun3 = c.Payload.(AgentTunnelSyncPayload).Version
			}
		}
		if fwd3 <= tun2 || tun3 <= tun2 {
			t.Errorf("C18-02 BUG: restarted Service reused/regressed version after dirty delete! tun2=%d fwd3=%d tun3=%d", tun2, fwd3, tun3)
		}

		// Late retry ACK tun2 from old task A MUST be ignored and keep teardown task B intact.
		svc2.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tun2})
		var fSeq, tSeq, needTun int64
		if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = 3`).Scan(&fSeq, &tSeq, &needTun); err != nil {
			t.Fatalf("C18-02 BUG: late retry ACK tun2 (%d) wiped teardown task B! err=%v", tun2, err)
		}
		if tSeq != 2 || needTun != 1 {
			t.Fatalf("C18-02 BUG: expected tunnel_dirty_seq=2 needs_tunnel_sync=1, got fSeq=%d tSeq=%d needTun=%d", fSeq, tSeq, needTun)
		}

		// Matching new ACK pair (fwd3, tun3) clears teardown task B cleanly.
		svc2.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: fwd3, ActiveEngine: "relay"})
		svc2.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tun3})
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = 3`).Scan(&cnt); err != nil || cnt != 0 {
			t.Fatalf("expected server 3 dirty row cleared after matching (fwd3, tun3) ACKs, got cnt=%d err=%v", cnt, err)
		}
	})

	t.Run("ntp_rollback_1000ms_and_chain_config_version_floor", func(t *testing.T) {
		db := setupTestDB(t)
		enc := newTestEncryptor()
		disp1 := &mockDispatcher{}
		clockNow := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)

		svc1, err := NewService(Deps{
			DB:                  db,
			Encryptor:           enc,
			Dispatcher:          disp1,
			AllowPrivateTargets: true,
			Clock:               func() time.Time { return clockNow },
		})
		if err != nil {
			t.Fatal(err)
		}
		chain, _, err := svc1.CreateChain(ctx, ChainUpsertRequest{
			Name: "C1802-NTP-Chain", Mode: ModeClassic, AutoSync: false,
			Classic: &ClassicForwardSpec{
				EntryServerID: 1, TargetType: NodeLiteLanding, TargetServerID: 3,
				ListenPort: 39551, TargetPort: 1080, Protocol: ProtoTCP, UseReverseTunnel: true,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc1.HydrateServerOutbox(ctx, 3, false); err != nil {
			t.Fatal(err)
		}
		var maxTaskAVer int64
		for _, c := range disp1.snapshotCalls() {
			if c.ServerID != 3 {
				continue
			}
			switch c.MsgType {
			case MsgForwardSync:
				if v := c.Payload.(AgentForwardSyncPayload).Version; v > maxTaskAVer {
					maxTaskAVer = v
				}
				svc1.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: c.Payload.(AgentForwardSyncPayload).Version, ActiveEngine: "relay"})
			case MsgTunnelSync:
				if v := c.Payload.(AgentTunnelSyncPayload).Version; v > maxTaskAVer {
					maxTaskAVer = v
				}
				svc1.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: c.Payload.(AgentTunnelSyncPayload).Version})
			}
		}
		if _, err := svc1.Store().DeleteChain(ctx, chain.ID); err != nil {
			t.Fatal(err)
		}
		_ = svc1.Close()

		// NTP rollback by 1000ms.
		clockNow = clockNow.Add(-1000 * time.Millisecond)
		disp2 := &mockDispatcher{}
		svc2, err := NewService(Deps{
			DB:                  db,
			Encryptor:           enc,
			Dispatcher:          disp2,
			AllowPrivateTargets: true,
			Clock:               func() time.Time { return clockNow },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = svc2.Close() }()

		if err := svc2.HydrateServerOutbox(ctx, 3, false); err != nil {
			t.Fatal(err)
		}
		for _, c := range disp2.snapshotCalls() {
			if c.ServerID != 3 {
				continue
			}
			switch c.MsgType {
			case MsgForwardSync:
				if v := c.Payload.(AgentForwardSyncPayload).Version; v <= maxTaskAVer {
					t.Fatalf("C18-02 BUG: fwd version %d <= prior max %d after -1000ms clock rollback", v, maxTaskAVer)
				}
			case MsgTunnelSync:
				if v := c.Payload.(AgentTunnelSyncPayload).Version; v <= maxTaskAVer {
					t.Fatalf("C18-02 BUG: tun version %d <= prior max %d after -1000ms clock rollback", v, maxTaskAVer)
				}
			}
		}

		// Also verify forward_chains.config_version raises the floor when sequences are lower.
		futureChainVer := maxTaskAVer + 50000
		if _, err := db.ExecContext(ctx, `
			INSERT INTO forward_chains (id, name, mode, config_version)
			VALUES ('c1802-floor-chain', 'Floor', 'classic', ?)`, futureChainVer); err != nil {
			t.Fatal(err)
		}
		svc3, err := NewService(Deps{
			DB:                  db,
			Encryptor:           enc,
			Dispatcher:          &mockDispatcher{},
			AllowPrivateTargets: true,
			Clock:               func() time.Time { return clockNow },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = svc3.Close() }()
		if v := svc3.nextVersion(); v <= futureChainVer {
			t.Fatalf("expected nextVersion (%d) > forward_chains.config_version (%d)", v, futureChainVer)
		}
	})
}

func TestC1802_LegacySequenceMigrationBackfillsVersionHighWaterMarks(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)

	// Simulate a pre-C18-02 database where forward_server_sequences lacked last_fwd_version / last_tun_version.
	if _, err := db.ExecContext(ctx, `DROP TABLE forward_server_sequences`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE forward_server_sequences (
			server_id     INTEGER PRIMARY KEY,
			last_fwd_seq  INTEGER NOT NULL DEFAULT 0,
			acked_fwd_seq INTEGER NOT NULL DEFAULT 0,
			last_tun_seq  INTEGER NOT NULL DEFAULT 0,
			acked_tun_seq INTEGER NOT NULL DEFAULT 0
		)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO forward_server_sequences (server_id, last_fwd_seq, acked_fwd_seq, last_tun_seq, acked_tun_seq)
		VALUES (7, 3, 2, 4, 3)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO dirty_forward_servers (
			server_id, reason, forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync,
			dispatched_fwd_version, dispatched_fwd_seq, dispatched_tun_version, dispatched_tun_seq
		) VALUES
			(7, 'upgrade', 3, 4, 1, 9001, 3, 9002, 4),
			(8, 'ver-only', 0, 0, 0, 9101, 0, 9102, 0)`); err != nil {
		t.Fatal(err)
	}

	// EnsureSchema must be idempotent.
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatalf("first EnsureSchema: %v", err)
	}
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}

	var fVer, tVer int64
	if err := db.QueryRowContext(ctx, `SELECT last_fwd_version, last_tun_version FROM forward_server_sequences WHERE server_id = 7`).Scan(&fVer, &tVer); err != nil {
		t.Fatalf("query server 7: %v", err)
	}
	if fVer != 9001 || tVer != 9002 {
		t.Fatalf("expected server 7 versions (9001, 9002), got (%d, %d)", fVer, tVer)
	}
	if err := db.QueryRowContext(ctx, `SELECT last_fwd_version, last_tun_version FROM forward_server_sequences WHERE server_id = 8`).Scan(&fVer, &tVer); err != nil {
		t.Fatalf("query server 8: %v", err)
	}
	if fVer != 9101 || tVer != 9102 {
		t.Fatalf("expected server 8 versions (9101, 9102), got (%d, %d)", fVer, tVer)
	}

	// Ensure baseline never lowers an already higher high-water mark.
	if _, err := db.ExecContext(ctx, `UPDATE forward_server_sequences SET last_fwd_version = 9500, last_tun_version = 9600 WHERE server_id = 7`); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatalf("third EnsureSchema: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT last_fwd_version, last_tun_version FROM forward_server_sequences WHERE server_id = 7`).Scan(&fVer, &tVer); err != nil {
		t.Fatalf("re-query server 7: %v", err)
	}
	if fVer != 9500 || tVer != 9600 {
		t.Fatalf("expected server 7 high-water marks preserved at (9500, 9600), got (%d, %d)", fVer, tVer)
	}
}

func TestR1902_AckedSequenceWatermarkBlocksStaleTargetSeqEvenOnLowDirtyRow(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	store := NewStore(db)
	const sid int64 = 1

	// Advance both forward and tunnel sequence watermarks to acked=3, last=3 via real Store operations.
	if err := store.clearDirtyForwardIfSeqLE(ctx, sid, 3); err != nil {
		t.Fatalf("seed forward watermark to 3: %v", err)
	}
	if err := store.clearDirtyTunnelIfSeqLE(ctx, sid, 3); err != nil {
		t.Fatalf("seed tunnel watermark to 3: %v", err)
	}
	var lastFwd, ackedFwd, lastTun, ackedTun int64
	if err := db.QueryRowContext(ctx, `
		SELECT last_fwd_seq, acked_fwd_seq, last_tun_seq, acked_tun_seq
		FROM forward_server_sequences
		WHERE server_id = ?`, sid).Scan(&lastFwd, &ackedFwd, &lastTun, &ackedTun); err != nil {
		t.Fatalf("read seeded sequences: %v", err)
	}
	if lastFwd != 3 || ackedFwd != 3 || lastTun != 3 || ackedTun != 3 {
		t.Fatalf("expected seeded sequences (3,3,3,3), got (%d,%d,%d,%d)", lastFwd, ackedFwd, lastTun, ackedTun)
	}

	// Simulate an inconsistent/legacy dirty row whose dirty_seq (1) is below acked (3).
	if _, err := db.ExecContext(ctx, `
		INSERT INTO dirty_forward_servers (
			server_id, reason, forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync,
			dispatched_fwd_version, dispatched_fwd_seq, dispatched_tun_version, dispatched_tun_seq
		) VALUES (?, 'legacy_inconsistent', 1, 1, 1, 0, 0, 0, 0)`, sid); err != nil {
		t.Fatalf("insert inconsistent dirty row: %v", err)
	}

	// targetSeq=2 <= acked=3 (even though targetSeq=2 >= dirty_seq=1) MUST be rejected by watermark guard.
	if err := store.clearDirtyForwardIfSeqLE(ctx, sid, 2); err != nil {
		t.Fatalf("clearDirtyForwardIfSeqLE(sid, 2): %v", err)
	}
	var fSeq, tSeq, needTun int64
	if err := db.QueryRowContext(ctx, `
		SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync
		FROM dirty_forward_servers
		WHERE server_id = ?`, sid).Scan(&fSeq, &tSeq, &needTun); err != nil {
		t.Fatalf("M15 BUG: clearDirtyForwardIfSeqLE(2) deleted dirty row despite acked=3: %v", err)
	}
	if fSeq != 1 || tSeq != 1 || needTun != 1 {
		t.Fatalf("M15 BUG: clearDirtyForwardIfSeqLE(2) mutated dirty row despite acked=3: got fSeq=%d tSeq=%d needTun=%d", fSeq, tSeq, needTun)
	}

	if err := store.clearDirtyTunnelIfSeqLE(ctx, sid, 2); err != nil {
		t.Fatalf("clearDirtyTunnelIfSeqLE(sid, 2): %v", err)
	}
	if err := db.QueryRowContext(ctx, `
		SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync
		FROM dirty_forward_servers
		WHERE server_id = ?`, sid).Scan(&fSeq, &tSeq, &needTun); err != nil {
		t.Fatalf("M15 BUG: clearDirtyTunnelIfSeqLE(2) deleted dirty row despite acked=3: %v", err)
	}
	if fSeq != 1 || tSeq != 1 || needTun != 1 {
		t.Fatalf("M15 BUG: clearDirtyTunnelIfSeqLE(2) mutated dirty row despite acked=3: got fSeq=%d tSeq=%d needTun=%d", fSeq, tSeq, needTun)
	}

	if err := db.QueryRowContext(ctx, `
		SELECT last_fwd_seq, acked_fwd_seq, last_tun_seq, acked_tun_seq
		FROM forward_server_sequences
		WHERE server_id = ?`, sid).Scan(&lastFwd, &ackedFwd, &lastTun, &ackedTun); err != nil {
		t.Fatalf("re-read sequences after blocked clears: %v", err)
	}
	if lastFwd != 3 || ackedFwd != 3 || lastTun != 3 || ackedTun != 3 {
		t.Fatalf("expected sequences unchanged at (3,3,3,3), got (%d,%d,%d,%d)", lastFwd, ackedFwd, lastTun, ackedTun)
	}

	// Only targetSeq=4 > acked=3 may advance watermarks and clear the dirty fields/row.
	if err := store.clearDirtyForwardIfSeqLE(ctx, sid, 4); err != nil {
		t.Fatalf("clearDirtyForwardIfSeqLE(sid, 4): %v", err)
	}
	if err := db.QueryRowContext(ctx, `
		SELECT forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync
		FROM dirty_forward_servers
		WHERE server_id = ?`, sid).Scan(&fSeq, &tSeq, &needTun); err != nil {
		t.Fatalf("expected dirty row retained while tunnel remains dirty: %v", err)
	}
	if fSeq != 0 || tSeq != 1 || needTun != 1 {
		t.Fatalf("expected fSeq=0 tSeq=1 needTun=1 after forward seq=4 clear, got fSeq=%d tSeq=%d needTun=%d", fSeq, tSeq, needTun)
	}
	if err := store.clearDirtyTunnelIfSeqLE(ctx, sid, 4); err != nil {
		t.Fatalf("clearDirtyTunnelIfSeqLE(sid, 4): %v", err)
	}
	err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq FROM dirty_forward_servers WHERE server_id = ?`, sid).Scan(&fSeq)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected dirty row deleted after tunnel seq=4 clear, got fSeq=%d err=%v", fSeq, err)
	}
	if err := db.QueryRowContext(ctx, `
		SELECT last_fwd_seq, acked_fwd_seq, last_tun_seq, acked_tun_seq
		FROM forward_server_sequences
		WHERE server_id = ?`, sid).Scan(&lastFwd, &ackedFwd, &lastTun, &ackedTun); err != nil {
		t.Fatalf("read final sequences: %v", err)
	}
	if lastFwd != 4 || ackedFwd != 4 || lastTun != 4 || ackedTun != 4 {
		t.Fatalf("expected final sequences (4,4,4,4), got (%d,%d,%d,%d)", lastFwd, ackedFwd, lastTun, ackedTun)
	}
}

func TestR22_PruneDispatchedVersionsOnSameSeqRetryAndLegacyZeroVersionAck(t *testing.T) {
	ctx := context.Background()

	t.Run("same_seq_three_retries_pruned_on_lowest_version_ack", func(t *testing.T) {
		db := setupTestDB(t)
		enc := newTestEncryptor()
		disp := &mockDispatcher{}
		svc, err := NewService(Deps{DB: db, Encryptor: enc, Dispatcher: disp, AllowPrivateTargets: true})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = svc.Close() }()

		if _, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
			Name: "R22-SameSeq", Mode: ModeClassic, AutoSync: false,
			Classic: &ClassicForwardSpec{
				EntryServerID: 1, TargetType: NodeLiteLanding, TargetServerID: 3,
				ListenPort: 39601, TargetPort: 1080, Protocol: ProtoTCP, UseReverseTunnel: true,
			},
		}); err != nil {
			t.Fatal(err)
		}

		// Three retries for the same targetSeq=1 produce v1 < v2 < v3 for both forward and tunnel.
		for i := 0; i < 3; i++ {
			if err := svc.HydrateServerOutbox(ctx, 3, false); err != nil {
				t.Fatalf("hydrate %d: %v", i+1, err)
			}
		}
		var fwdVers, tunVers []int64
		for _, c := range disp.snapshotCalls() {
			if c.ServerID != 3 {
				continue
			}
			switch c.MsgType {
			case MsgForwardSync:
				fwdVers = append(fwdVers, c.Payload.(AgentForwardSyncPayload).Version)
			case MsgTunnelSync:
				tunVers = append(tunVers, c.Payload.(AgentTunnelSyncPayload).Version)
			}
		}
		if len(fwdVers) != 3 || !(fwdVers[0] < fwdVers[1] && fwdVers[1] < fwdVers[2]) {
			t.Fatalf("expected 3 ascending forward versions, got %v", fwdVers)
		}
		if len(tunVers) != 3 || !(tunVers[0] < tunVers[1] && tunVers[1] < tunVers[2]) {
			t.Fatalf("expected 3 ascending tunnel versions, got %v", tunVers)
		}

		svc.statusMu.RLock()
		fwdBefore := len(svc.dispatchedFwd[3])
		tunBefore := len(svc.dispatchedTun[3])
		svc.statusMu.RUnlock()
		if fwdBefore != 3 || tunBefore != 3 {
			t.Fatalf("expected 3 dispatched entries each before ACK, got fwd=%d tun=%d", fwdBefore, tunBefore)
		}

		// ACK only the lowest version (v1) -> v2 and v3 share targetSeq=1 and must be pruned immediately.
		svc.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: fwdVers[0], ActiveEngine: "relay"})
		svc.statusMu.RLock()
		_, fwdKeyExists := svc.dispatchedFwd[3]
		fwdAfter := len(svc.dispatchedFwd[3])
		svc.statusMu.RUnlock()
		if fwdKeyExists || fwdAfter != 0 {
			t.Fatalf("M24 BUG: expected dispatchedFwd[3] pruned empty after fwd v1 (%d) ACK, got exists=%v len=%d", fwdVers[0], fwdKeyExists, fwdAfter)
		}
		for _, v := range fwdVers[1:] {
			if seq, ok := svc.lookupForwardDispatchSeq(ctx, 3, v); ok {
				t.Fatalf("M24 BUG: lookupForwardDispatchSeq(3, %d) still returned (seq=%d, ok=true) after v1 ACK", v, seq)
			}
		}

		svc.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: tunVers[0]})
		svc.statusMu.RLock()
		_, tunKeyExists := svc.dispatchedTun[3]
		tunAfter := len(svc.dispatchedTun[3])
		svc.statusMu.RUnlock()
		if tunKeyExists || tunAfter != 0 {
			t.Fatalf("M24 BUG: expected dispatchedTun[3] pruned empty after tun v1 (%d) ACK, got exists=%v len=%d", tunVers[0], tunKeyExists, tunAfter)
		}
		for _, v := range tunVers[1:] {
			if seq, ok := svc.lookupTunnelDispatchSeq(ctx, 3, v); ok {
				t.Fatalf("M24 BUG: lookupTunnelDispatchSeq(3, %d) still returned (seq=%d, ok=true) after tv1 ACK", v, seq)
			}
		}
	})

	t.Run("legacy_zero_version_ack_prunes_seq_le", func(t *testing.T) {
		db := setupTestDB(t)
		enc := newTestEncryptor()
		disp := &mockDispatcher{}
		svc, err := NewService(Deps{DB: db, Encryptor: enc, Dispatcher: disp, AllowPrivateTargets: true})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = svc.Close() }()

		if _, _, err := svc.CreateChain(ctx, ChainUpsertRequest{
			Name: "R22-LegacyZero", Mode: ModeClassic, AutoSync: false,
			Classic: &ClassicForwardSpec{
				EntryServerID: 1, TargetType: NodeLiteLanding, TargetServerID: 3,
				ListenPort: 39602, TargetPort: 1080, Protocol: ProtoTCP, UseReverseTunnel: true,
			},
		}); err != nil {
			t.Fatal(err)
		}

		// Hydrate server 3 twice -> two versions each for forward and tunnel at seq=1.
		for i := 0; i < 2; i++ {
			if err := svc.HydrateServerOutbox(ctx, 3, false); err != nil {
				t.Fatalf("hydrate %d: %v", i+1, err)
			}
		}
		var fwdVers, tunVers []int64
		for _, c := range disp.snapshotCalls() {
			if c.ServerID != 3 {
				continue
			}
			switch c.MsgType {
			case MsgForwardSync:
				fwdVers = append(fwdVers, c.Payload.(AgentForwardSyncPayload).Version)
			case MsgTunnelSync:
				tunVers = append(tunVers, c.Payload.(AgentTunnelSyncPayload).Version)
			}
		}
		if len(fwdVers) != 2 || len(tunVers) != 2 {
			t.Fatalf("expected 2 fwd and 2 tun versions, got fwd=%v tun=%v", fwdVers, tunVers)
		}

		// Tunnel legacy Version: 0 ACK clears SQLite when seq is unchanged and calls pruneTunnelDispatch(3, 0, clearedSeq).
		svc.HandleTunnelSyncResult(ctx, 3, AgentTunnelSyncResult{OK: true, Version: 0})
		svc.statusMu.RLock()
		_, tunKeyExists := svc.dispatchedTun[3]
		tunAfter := len(svc.dispatchedTun[3])
		svc.statusMu.RUnlock()
		if tunKeyExists || tunAfter != 0 {
			t.Fatalf("M24 BUG: legacy Version:0 HandleTunnelSyncResult left dispatchedTun[3] entries: exists=%v len=%d", tunKeyExists, tunAfter)
		}
		var tSeq, needTun int64
		if err := db.QueryRowContext(ctx, `SELECT tunnel_dirty_seq, needs_tunnel_sync FROM dirty_forward_servers WHERE server_id = 3`).Scan(&tSeq, &needTun); err != nil {
			t.Fatalf("expected dirty row retained while forward remains dirty: %v", err)
		}
		if tSeq != 0 || needTun != 0 {
			t.Fatalf("expected tunnel dirty cleared by legacy Version:0 ACK, got tSeq=%d needTun=%d", tSeq, needTun)
		}

		// Forward HandleForwardStatus intentionally ignores Version: 0 (asynchronous status pushes);
		// verify it leaves both dirty state and dispatchedFwd intact.
		svc.HandleForwardStatus(3, AgentForwardStatusPayload{OK: true, Version: 0, ActiveEngine: "relay"})
		var fSeq int64
		if err := db.QueryRowContext(ctx, `SELECT forward_dirty_seq FROM dirty_forward_servers WHERE server_id = 3`).Scan(&fSeq); err != nil || fSeq != 1 {
			t.Fatalf("expected HandleForwardStatus(Version:0) to leave forward_dirty_seq=1, got fSeq=%d err=%v", fSeq, err)
		}
		svc.statusMu.RLock()
		fwdStillBeforePrune := len(svc.dispatchedFwd[3])
		svc.statusMu.RUnlock()
		if fwdStillBeforePrune != 2 {
			t.Fatalf("expected HandleForwardStatus(Version:0) to leave 2 entries in dispatchedFwd[3], got %d", fwdStillBeforePrune)
		}

		// Unversioned (version=0) forward prune must remove all entries with seq <= targetSeq
		// while preserving newer seq entries.
		fvFuture := fwdVers[1] + 1
		svc.statusMu.Lock()
		putBoundedVersionMap(svc.dispatchedFwd, 3, fvFuture, 2)
		svc.statusMu.Unlock()

		svc.pruneForwardDispatch(3, 0, 1)
		svc.statusMu.RLock()
		_, v1Left := svc.dispatchedFwd[3][fwdVers[0]]
		_, v2Left := svc.dispatchedFwd[3][fwdVers[1]]
		futureSeq, futureLeft := svc.dispatchedFwd[3][fvFuture]
		svc.statusMu.RUnlock()
		if v1Left || v2Left {
			t.Fatalf("M24 BUG: pruneForwardDispatch(3, 0, 1) left seq=1 entries (v1Left=%v v2Left=%v)", v1Left, v2Left)
		}
		if !futureLeft || futureSeq != 2 {
			t.Fatalf("expected seq=2 entry (%d) preserved after pruneForwardDispatch(3, 0, 1), got seq=%d ok=%v", fvFuture, futureSeq, futureLeft)
		}

		svc.pruneForwardDispatch(3, 0, 2)
		svc.statusMu.RLock()
		_, fwdKeyExists := svc.dispatchedFwd[3]
		fwdAfter := len(svc.dispatchedFwd[3])
		svc.statusMu.RUnlock()
		if fwdKeyExists || fwdAfter != 0 {
			t.Fatalf("M24 BUG: expected dispatchedFwd[3] empty after pruneForwardDispatch(3, 0, 2), got exists=%v len=%d", fwdKeyExists, fwdAfter)
		}
	})
}
