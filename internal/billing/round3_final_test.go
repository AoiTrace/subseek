package billing

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

type round3FinalPusher struct {
	mu          sync.Mutex
	removeCalls []string
	removeFn    func(email string, targets []InboundTarget) (map[int64]SyncServerOutcome, error)
}

func (p *round3FinalPusher) UpsertUserOnServers(context.Context, UserCredential, []InboundTarget) error {
	return nil
}

func (p *round3FinalPusher) RemoveUserFromServers(_ context.Context, email string, targets []InboundTarget) error {
	_, err := p.RemoveUserFromServersConfirmed(context.Background(), email, targets)
	return err
}

func (p *round3FinalPusher) UpsertUserOnServersConfirmed(_ context.Context, _ UserCredential, targets []InboundTarget) (map[int64]SyncServerOutcome, error) {
	out := make(map[int64]SyncServerOutcome, len(targets))
	for _, t := range targets {
		out[t.ServerID] = SyncServerOutcome{Version: 1, Applied: true}
	}
	return out, nil
}

func (p *round3FinalPusher) RemoveUserFromServersConfirmed(_ context.Context, email string, targets []InboundTarget) (map[int64]SyncServerOutcome, error) {
	p.mu.Lock()
	p.removeCalls = append(p.removeCalls, email)
	fn := p.removeFn
	p.mu.Unlock()
	if fn != nil {
		return fn(email, targets)
	}
	out := make(map[int64]SyncServerOutcome, len(targets))
	for _, t := range targets {
		out[t.ServerID] = SyncServerOutcome{Version: 2, Applied: true}
	}
	return out, nil
}

func (p *round3FinalPusher) resetCalls() {
	p.mu.Lock()
	p.removeCalls = nil
	p.mu.Unlock()
}

func (p *round3FinalPusher) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.removeCalls)
}

func TestRound3P2BRevocationConvergenceSetsCredentialsSynced(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Add a second server/inbound so we can verify partial vs full convergence.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO servers (id, name, host, token_hash) VALUES (2, 'srv-2', '198.51.100.2', 'tok-2');
		INSERT INTO xray_inbounds (id, server_id, tag, protocol, port, traffic_multiplier, enabled)
		VALUES (10, 2, 'inb-s2', 'vless', 443, 1.0, 1);
	`); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	store := NewSQLStore(db)
	failAll := true
	pusher := &round3FinalPusher{
		removeFn: func(_ string, targets []InboundTarget) (map[int64]SyncServerOutcome, error) {
			out := make(map[int64]SyncServerOutcome, len(targets))
			if failAll {
				for _, tgt := range targets {
					out[tgt.ServerID] = SyncServerOutcome{Version: 5, Err: errors.New("timeout")}
				}
				return out, errors.New("timeout")
			}
			for _, tgt := range targets {
				out[tgt.ServerID] = SyncServerOutcome{Version: 6, OpID: "op-rm-6", Applied: true}
			}
			return out, nil
		},
	}
	svc := NewService(store, pusher, WithClock(func() time.Time { return now }))

	pkg, err := svc.CreatePackage(ctx, Package{
		Name: "R3-P2B", TrafficLimitBytes: 10000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	past := now.Add(-time.Minute)
	up, err := svc.BindUserPackage(ctx, BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID, ExpiresAt: &past,
	})
	if err != nil {
		t.Fatal(err)
	}
	// First ScanAndEnforce transitions alice -> expired, fails removal, persists tombstones.
	if _, err := svc.ScanAndEnforce(ctx); err != nil {
		t.Fatal(err)
	}
	afterFail, err := store.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterFail.Status != StatusExpired || afterFail.CredentialsSynced {
		t.Fatalf("expected expired & unsynced after initial failure, got %+v", afterFail)
	}
	pending, err := store.ListPendingRevocations(ctx, 0)
	if err != nil || len(pending) != 3 {
		t.Fatalf("expected 3 pending tombstones across servers 1 (2 inbounds) & 2 (1 inbound), got %+v err=%v", pending, err)
	}

	// Recover servers and replay ONLY server 1 first -> credentials_synced MUST stay false.
	failAll = false
	if err := svc.ReplayPendingRevocations(ctx, 1); err != nil {
		t.Fatalf("replay server 1: %v", err)
	}
	mid, err := store.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if mid.CredentialsSynced {
		t.Fatalf("expected credentials_synced=false while server 2 tombstone still pending, got %+v", mid)
	}

	// Now replay server 2 -> all tombstones applied, credentials_synced MUST converge to true!
	if err := svc.ReplayPendingRevocations(ctx, 2); err != nil {
		t.Fatalf("replay server 2: %v", err)
	}
	settled, err := store.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !settled.CredentialsSynced {
		t.Fatalf("CRIT-02 BUG: expected credentials_synced=true after all tombstones applied, got %+v", settled)
	}

	// Subsequent ScanAndEnforce MUST send ZERO duplicate RemoveUser RPCs.
	pusher.resetCalls()
	if _, err := svc.ScanAndEnforce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pusher.callCount(); got != 0 {
		t.Fatalf("CRIT-02 BUG: expected 0 duplicate RemoveUser RPCs on next ScanAndEnforce, got %d", got)
	}

	// Also verify AcknowledgeDeltaConfigOp converges an inactive package created without user_package_server_syncs.
	up2, err := svc.BindUserPackage(ctx, BindUserPackageRequest{
		Username: "bob", PackageID: pkg.ID, ExpiresAt: &past,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE user_packages SET status = ?, credentials_synced = 0 WHERE id = ?`, StatusExpired, up2.ID); err != nil {
		t.Fatal(err)
	}
	t2, err := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID: up2.ID, Username: up2.Username, ServerID: 1, InboundID: 1, InboundTag: "inb-1x",
		Protocol: "vless", CredentialEmail: up2.CredentialEmail, Status: RevocationDispatched,
		DispatchedOpID: "op-delta-2", DispatchedVersion: 20, RequiredVersion: 20,
	}}, now)
	if err != nil || len(t2) != 1 {
		t.Fatalf("enqueue t2: %+v err=%v", t2, err)
	}
	if _, err := store.AcknowledgeDeltaConfigOp(ctx, 1, "op-delta-2", 20, now); err != nil {
		t.Fatal(err)
	}
	up2After, err := store.GetUserPackage(ctx, up2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !up2After.CredentialsSynced {
		t.Fatalf("CRIT-02 BUG: AcknowledgeDeltaConfigOp did not set credentials_synced=true for inactive package %d", up2.ID)
	}

	// Also verify AcknowledgeFullConfigSnapshot converges an inactive package.
	up3, err := svc.BindUserPackage(ctx, BindUserPackageRequest{
		Username: "carol", PackageID: pkg.ID, ExpiresAt: &past,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE user_packages SET status = ?, credentials_synced = 0 WHERE id = ?`, StatusDisabled, up3.ID); err != nil {
		t.Fatal(err)
	}
	t3, err := store.EnqueueRevocationTasks(ctx, []CredentialRevocationTask{{
		UserPackageID: up3.ID, Username: up3.Username, ServerID: 1, InboundID: 1, InboundTag: "inb-1x",
		Protocol: "vless", CredentialEmail: up3.CredentialEmail, Status: RevocationPending,
	}}, now)
	if err != nil || len(t3) != 1 {
		t.Fatalf("enqueue t3: %+v err=%v", t3, err)
	}
	if _, err := store.AcknowledgeFullConfigSnapshot(ctx, 1, 30, 30, "hash-30", "hash-30", t3[0].CreatedSeq, now); err != nil {
		t.Fatal(err)
	}
	up3After, err := store.GetUserPackage(ctx, up3.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !up3After.CredentialsSynced {
		t.Fatalf("CRIT-02 BUG: AcknowledgeFullConfigSnapshot did not set credentials_synced=true for inactive package %d", up3.ID)
	}
}

func TestRound3P4B1SQLStoreNoDeadlockInsideSingleConnTx(t *testing.T) {
	ctx := context.Background()
	db := newPhase3BillingDB(t)
	db.SetMaxOpenConns(1)
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := NewSQLStore(db)
	pkg, err := store.CreatePackage(ctx, Package{
		Name: "P4B1-Pkg", TrafficLimitBytes: 1000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := store.CreateUserPackage(ctx, UserPackage{
		Username: "alice", PackageID: pkg.ID, CredentialUUID: "uuid-p4b1",
		CredentialSecret: "sec-p4b1", Status: StatusActive, SubShortCode: "sc-p4b1",
	})
	if err != nil {
		t.Fatal(err)
	}

	txCtxTimeout, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := db.BeginTx(txCtxTimeout, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	txCtx := storage.WithTx(txCtxTimeout, tx)

	if _, _, _, err := store.LookupNodeMultiplier(txCtx, pkg.ID, 1, "inb-1x"); err != nil {
		t.Fatalf("REQ-02 BUG: LookupNodeMultiplier deadlocked/failed inside MaxOpenConns(1) tx: %v", err)
	}
	if _, err := store.ListActiveInboundCredentials(txCtx, 1, time.Now().UTC()); err != nil {
		t.Fatalf("REQ-02 BUG: ListActiveInboundCredentials failed inside MaxOpenConns(1) tx: %v", err)
	}
	if _, err := store.ListEnforceableUserPackages(txCtx); err != nil {
		t.Fatalf("REQ-02 BUG: ListEnforceableUserPackages failed inside MaxOpenConns(1) tx: %v", err)
	}
	if _, err := store.ListDueResetUserPackages(txCtx, time.Now().UTC()); err != nil {
		t.Fatalf("REQ-02 BUG: ListDueResetUserPackages failed inside MaxOpenConns(1) tx: %v", err)
	}
	if _, err := store.GetUserPackageByShortCode(txCtx, up.SubShortCode); err != nil {
		t.Fatalf("REQ-02 BUG: GetUserPackageByShortCode failed inside MaxOpenConns(1) tx: %v", err)
	}
	if _, err := store.ListPackages(txCtx, true); err != nil {
		t.Fatalf("REQ-02 BUG: ListPackages failed inside MaxOpenConns(1) tx: %v", err)
	}
	if _, _, err := store.ListRedeemCodes(txCtx, "", 10, 0); err != nil {
		t.Fatalf("REQ-02 BUG: ListRedeemCodes failed inside MaxOpenConns(1) tx: %v", err)
	}
}
