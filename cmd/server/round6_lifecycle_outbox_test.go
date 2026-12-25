package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/ratelimit"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func TestRound6REQ02LiteLandingNeverPoisonsDirtySyncOutbox(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	landSrv, _, _ := createWave1Server(t, ts, adminTok, "r6-lite-land", agenthub.RoleLiteLanding)

	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name:              "R6-Lite-BindAll",
		TrafficLimitBytes: 100000,
		BindAllNodes:      true,
		Enabled:           true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username:  "alice",
		PackageID: pkg.ID,
	}); err != nil {
		t.Fatal(err)
	}

	rt.NotifyServerConfigChanged(ctx, landSrv.ID)
	if _, _, _, _, _, err := rt.Compiler.SyncServerFullConfigConfirmedWithSnapshot(ctx, landSrv.ID); err != nil {
		t.Fatalf("expected lite_landing full sync to be skipped cleanly, got %v", err)
	}
	pusher := &hubRateLimitPusher{hub: rt.Hub, serverStore: rt.ServerStore}
	if err := pusher.PushRateLimits(ctx, landSrv.ID, ratelimit.PushPayload{Version: 1, ReplaceAll: true}); err != nil {
		t.Fatalf("expected lite_landing ratelimit push to be skipped cleanly, got %v", err)
	}
	rt.Compiler.maybeAutoSyncOnHeartbeat(ctx, landSrv.ID, agenthub.HeartbeatPayload{XrayRunning: false, ConfigVersion: 0})

	dirty, err := rt.ServerStore.ListDirtyServers(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 0 {
		t.Fatalf("REQ-02 BUG: lite_landing left dirty_sync_servers rows after config change/push: %+v", dirty)
	}

	// Pre-existing poison-pill dirty rows for lite_landing must also be purged by flushOutbox.
	if err := rt.ServerStore.MarkServerDirty(ctx, landSrv.ID, "xray_full", "poison"); err != nil {
		t.Fatal(err)
	}
	if err := rt.ServerStore.MarkServerDirty(ctx, landSrv.ID, "ratelimit", "poison"); err != nil {
		t.Fatal(err)
	}
	rt.flushOutbox(ctx, landSrv.ID)

	dirtyAfter, err := rt.ServerStore.ListDirtyServers(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirtyAfter) != 0 {
		t.Fatalf("REQ-02 BUG: flushOutbox kept poison-pill rows for lite_landing: %+v", dirtyAfter)
	}

	// Subcase: RoleFull + XrayDisabled must also never create dirty markers and must clear pre-existing ones.
	st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers", map[string]any{
		"name":      "r6-full-xray-disabled",
		"host":      "127.0.0.1",
		"role":      agenthub.RoleFull,
		"comm_mode": agenthub.CommWS,
		"xray_mode": agenthub.XrayDisabled,
	})
	if st != http.StatusCreated {
		t.Fatalf("create xray_disabled server status=%d body=%s", st, string(raw))
	}
	var created struct {
		Server agenthub.ServerRecord `json:"server"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("unmarshal xray_disabled server: %v", err)
	}
	disabledSrv := created.Server

	rt.NotifyServerConfigChanged(ctx, disabledSrv.ID)
	if _, _, _, _, _, err := rt.Compiler.SyncServerFullConfigConfirmedWithSnapshot(ctx, disabledSrv.ID); err != nil {
		t.Fatalf("expected xray_disabled full sync to be skipped cleanly, got %v", err)
	}
	if err := pusher.PushRateLimits(ctx, disabledSrv.ID, ratelimit.PushPayload{Version: 1, ReplaceAll: true}); err != nil {
		t.Fatalf("expected xray_disabled ratelimit push to be skipped cleanly, got %v", err)
	}
	rt.Compiler.maybeAutoSyncOnHeartbeat(ctx, disabledSrv.ID, agenthub.HeartbeatPayload{XrayRunning: false, ConfigVersion: 0})

	dirtyDisabled, err := rt.ServerStore.ListDirtyServers(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirtyDisabled) != 0 {
		t.Fatalf("REQ-02 BUG: xray_disabled left dirty_sync_servers rows after config change/push: %+v", dirtyDisabled)
	}

	if err := rt.ServerStore.MarkServerDirty(ctx, disabledSrv.ID, "xray_full", "poison"); err != nil {
		t.Fatal(err)
	}
	if err := rt.ServerStore.MarkServerDirty(ctx, disabledSrv.ID, "ratelimit", "poison"); err != nil {
		t.Fatal(err)
	}
	rt.flushOutbox(ctx, disabledSrv.ID)

	dirtyDisabledAfter, err := rt.ServerStore.ListDirtyServers(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirtyDisabledAfter) != 0 {
		t.Fatalf("REQ-02 BUG: flushOutbox kept poison-pill rows for xray_disabled: %+v", dirtyDisabledAfter)
	}
}

func TestRound6REQ02DeleteServerAndMissingServerClearDirtyOutbox(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	srv, _, _ := createWave1Server(t, ts, adminTok, "r6-delete-dirty", agenthub.RoleFull)

	if err := rt.ServerStore.MarkServerDirty(ctx, srv.ID, "xray_full", "err"); err != nil {
		t.Fatal(err)
	}
	if err := rt.ServerStore.MarkServerDirty(ctx, srv.ID, "ratelimit", "err"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rt.ServerStore.EnsureFullConfigVersionWithSnapshot(ctx, srv.ID, "hash-r6", 1); err != nil {
		t.Fatal(err)
	}
	fwdStore := forward.NewStore(repo.DB())
	if err := fwdStore.MarkServersDirty(ctx, []int64{srv.ID}, "fwd err"); err != nil {
		t.Fatal(err)
	}

	if err := rt.ServerStore.DeleteServer(ctx, srv.ID); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}

	var syncCnt, snapCnt, fwdCnt int
	if err := repo.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ?`, srv.ID).Scan(&syncCnt); err != nil {
		t.Fatal(err)
	}
	if err := repo.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM server_compiled_snapshots WHERE server_id = ?`, srv.ID).Scan(&snapCnt); err != nil {
		t.Fatal(err)
	}
	if err := repo.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_forward_servers WHERE server_id = ?`, srv.ID).Scan(&fwdCnt); err != nil {
		t.Fatal(err)
	}
	if syncCnt != 0 || snapCnt != 0 || fwdCnt != 0 {
		t.Fatalf("REQ-02 BUG: DeleteServer left orphan rows sync=%d snap=%d fwd=%d", syncCnt, snapCnt, fwdCnt)
	}

	// Missing server ID rows inserted directly must be cleared by flushOutbox.
	const missingID int64 = 999999
	if err := rt.ServerStore.MarkServerDirty(ctx, missingID, "xray_full", "orphan"); err != nil {
		t.Fatal(err)
	}
	if err := rt.ServerStore.MarkServerDirty(ctx, missingID, "ratelimit", "orphan"); err != nil {
		t.Fatal(err)
	}
	if err := fwdStore.MarkServersDirty(ctx, []int64{missingID}, "orphan"); err != nil {
		t.Fatal(err)
	}

	rt.flushOutbox(ctx, 0)

	if err := repo.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_sync_servers`).Scan(&syncCnt); err != nil {
		t.Fatal(err)
	}
	if err := repo.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM dirty_forward_servers`).Scan(&fwdCnt); err != nil {
		t.Fatal(err)
	}
	if syncCnt != 0 || fwdCnt != 0 {
		t.Fatalf("REQ-02 BUG: flushOutbox kept missing server dirty rows sync=%d fwd=%d", syncCnt, fwdCnt)
	}
}

func TestRound6STR01StopDrainsInFlightOnConfigSyncResult(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r6-str01-stop", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "str01-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 28601, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R6-STR01", TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	const opID = "op-r6-str01"
	const ver int64 = 42
	if _, err := repo.DB().ExecContext(ctx, `
		INSERT INTO credential_revocation_tasks (
			user_package_id, username, server_id, inbound_id, inbound_tag, protocol,
			credential_email, auth_generation, required_version, created_seq,
			dispatched_op_id, dispatched_version, status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, 1, ?, ?, ?, '2026-06-10 00:00:00', '2026-06-10 00:00:00')`,
		up.ID, up.Username, srv.ID, inb.ID, inb.Tag, inb.Protocol,
		up.CredentialEmail, ver, opID, ver, billing.RevocationDispatched,
	); err != nil {
		t.Fatal(err)
	}

	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	// Hold the single SQLite connection so OnConfigSyncResult enters and blocks inside AcknowledgeDeltaConfigOp.
	tx, err := repo.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE servers SET updated_at = updated_at WHERE id = ?`, srv.ID); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}

	rawRes, err := json.Marshal(agenthub.ConfigSyncResultPayload{
		OK:      true,
		OpID:    opID,
		Version: ver,
	})
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := agent.writeJSON(agenthub.Envelope{
		Type:    agenthub.MsgXrayConfigSyncResult,
		Payload: rawRes,
	}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}

	// Give the Hub callback worker time to start OnConfigSyncResult and wait on SQLite.
	time.Sleep(80 * time.Millisecond)

	stopDone := make(chan struct{})
	go func() {
		rt.Stop()
		close(stopDone)
	}()

	// While Stop() runs, old code cancels bgCtx immediately and aborts AcknowledgeDeltaConfigOp.
	time.Sleep(60 * time.Millisecond)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("rt.Stop() timed out waiting for in-flight OnConfigSyncResult")
	}

	var status string
	if err := repo.DB().QueryRowContext(ctx, `SELECT status FROM credential_revocation_tasks WHERE dispatched_op_id = ?`, opID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != billing.RevocationApplied {
		t.Fatalf("STR-01 BUG: in-flight OnConfigSyncResult was aborted by rt.Stop(); tombstone status=%q want %q", status, billing.RevocationApplied)
	}
}

func TestRound6STR01StopDrainsMultipleQueuedOnConfigSyncResults(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r6-str01-stop-queue", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "str01q-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 28602, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R6-STR01-Q", TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	const (
		op1      = "op-r6-str01-q1"
		ver1 int64 = 42
		op2      = "op-r6-str01-q2"
		ver2 int64 = 43
	)
	for i, item := range []struct {
		opID string
		ver  int64
	}{
		{opID: op1, ver: ver1},
		{opID: op2, ver: ver2},
	} {
		if _, err := repo.DB().ExecContext(ctx, `
			INSERT INTO credential_revocation_tasks (
				user_package_id, username, server_id, inbound_id, inbound_tag, protocol,
				credential_email, auth_generation, required_version, created_seq,
				dispatched_op_id, dispatched_version, status, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, '2026-06-10 00:00:00', '2026-06-10 00:00:00')`,
			up.ID, up.Username, srv.ID, inb.ID, inb.Tag, inb.Protocol,
			up.CredentialEmail, item.ver, int64(i+1), item.opID, item.ver, billing.RevocationDispatched,
		); err != nil {
			t.Fatal(err)
		}
	}

	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	// Hold the single SQLite write tx so op1 blocks in AcknowledgeDeltaConfigOp while op2 queues behind it.
	tx, err := repo.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE servers SET updated_at = updated_at WHERE id = ?`, srv.ID); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}

	for _, item := range []struct {
		opID string
		ver  int64
	}{
		{opID: op1, ver: ver1},
		{opID: op2, ver: ver2},
	} {
		rawRes, err := json.Marshal(agenthub.ConfigSyncResultPayload{
			OK:      true,
			OpID:    item.opID,
			Version: item.ver,
		})
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := agent.writeJSON(agenthub.Envelope{
			Type:    agenthub.MsgXrayConfigSyncResult,
			Payload: rawRes,
		}); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}

	// Give the WS reader and callback worker time to start op1 (blocking on SQLite) and enqueue op2.
	time.Sleep(120 * time.Millisecond)

	stopDone := make(chan struct{})
	go func() {
		rt.Stop()
		close(stopDone)
	}()

	// Give rt.Stop() time to close WS and enter Hub.Close() draining before releasing SQLite.
	time.Sleep(80 * time.Millisecond)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("rt.Stop() timed out waiting for queued OnConfigSyncResult callbacks")
	}

	for _, opID := range []string{op1, op2} {
		var status string
		if err := repo.DB().QueryRowContext(ctx, `SELECT status FROM credential_revocation_tasks WHERE dispatched_op_id = ?`, opID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != billing.RevocationApplied {
			t.Fatalf("R6-REQ-02 BUG: queued OnConfigSyncResult %s was dropped by rt.Stop(); tombstone status=%q want %q", opID, status, billing.RevocationApplied)
		}
	}
}
