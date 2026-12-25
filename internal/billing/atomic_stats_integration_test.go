package billing_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/ledger"
)

type atomicTestLedger struct {
	svc  *ledger.Service
	fail *atomic.Bool
}

func (l *atomicTestLedger) RecordForwardTraffic(ctx context.Context, entry forward.ForwardLedgerEntry) error {
	if l.fail.Load() {
		return errors.New("injected forward ledger error")
	}
	return l.svc.IngestStatsReport(ctx, ledger.StatsReport{
		ServerID:    entry.HopServerID,
		WindowStart: entry.RecordedAt,
		WindowEnd:   entry.RecordedAt,
		UserDeltas: []ledger.UserDelta{{
			Username:       entry.OwnerUsername,
			UserPackageID:  entry.UserPackageID,
			ForwardChainID: entry.ForwardChainID,
			UpBytes:        entry.UpBytes,
			DownBytes:      entry.DownBytes,
			BilledBytes:    entry.BilledBytes,
			BilledKnown:    entry.BilledKnown,
			Hops:           []ledger.HopEntry{{HopIndex: entry.HopIndex, HopServerID: entry.HopServerID}},
		}},
	})
}

type noopPostCommitPusher struct {
	removes atomic.Int32
}

func (p *noopPostCommitPusher) RemoveUserFromServers(context.Context, string, []billing.InboundTarget) error {
	p.removes.Add(1)
	return nil
}

func (p *noopPostCommitPusher) UpsertUserOnServers(context.Context, billing.UserCredential, []billing.InboundTarget) error {
	return nil
}

func setupAtomicDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "atomic_p001.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	ddl := `
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;
PRAGMA foreign_keys=ON;

CREATE TABLE users (username TEXT PRIMARY KEY, role TEXT NOT NULL DEFAULT 'user', is_active INTEGER NOT NULL DEFAULT 1);
CREATE TABLE server_groups (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, description TEXT NOT NULL DEFAULT '', sort_order INTEGER NOT NULL DEFAULT 0, created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP);
CREATE TABLE servers (
    id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, host TEXT NOT NULL, agent_domain TEXT NOT NULL DEFAULT '',
    backup_master_urls TEXT NOT NULL DEFAULT '[]', group_id INTEGER, role TEXT NOT NULL DEFAULT 'full',
    comm_mode TEXT NOT NULL DEFAULT 'http', xray_mode TEXT NOT NULL DEFAULT 'embedded',
    token_hash TEXT NOT NULL UNIQUE, token_prefix TEXT NOT NULL DEFAULT '', hmac_secret_enc TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'online', agent_version TEXT NOT NULL DEFAULT '', xray_version TEXT NOT NULL DEFAULT '',
    region TEXT NOT NULL DEFAULT '', traffic_source TEXT NOT NULL DEFAULT 'xray', traffic_unit INTEGER NOT NULL DEFAULT 1024,
    traffic_direction TEXT NOT NULL DEFAULT 'both', traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up INTEGER NOT NULL DEFAULT 0, traffic_used_down INTEGER NOT NULL DEFAULT 0,
    reset_cycle TEXT NOT NULL DEFAULT 'monthly', reset_day INTEGER NOT NULL DEFAULT 1,
    last_reset_at DATETIME, last_seen_at DATETIME, config_version INTEGER NOT NULL DEFAULT 0,
    last_config_hash TEXT NOT NULL DEFAULT '', capabilities_json TEXT NOT NULL DEFAULT '{}', metrics_json TEXT NOT NULL DEFAULT '{}',
    sort_order INTEGER NOT NULL DEFAULT 0, remark TEXT NOT NULL DEFAULT '',
    ddns_enabled INTEGER NOT NULL DEFAULT 0, ipv6_enabled INTEGER NOT NULL DEFAULT 0,
    self_steal_enabled INTEGER NOT NULL DEFAULT 0, hide_ip INTEGER NOT NULL DEFAULT 0,
    expires_at DATETIME, renewal_price REAL NOT NULL DEFAULT 0, renewal_currency TEXT NOT NULL DEFAULT 'CNY',
    renewal_cycle TEXT NOT NULL DEFAULT 'monthly', traffic_calibrated_bytes INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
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
CREATE TABLE traffic_ledger_daily (
    id INTEGER PRIMARY KEY AUTOINCREMENT, ledger_date TEXT NOT NULL, server_id INTEGER NOT NULL DEFAULT 0,
    username TEXT NOT NULL DEFAULT '', user_package_id INTEGER NOT NULL DEFAULT 0, inbound_id INTEGER NOT NULL DEFAULT 0,
    forward_chain_id TEXT NOT NULL DEFAULT '', uplink_bytes INTEGER NOT NULL DEFAULT 0, downlink_bytes INTEGER NOT NULL DEFAULT 0,
    billed_bytes INTEGER NOT NULL DEFAULT 0, peak_up_bps INTEGER NOT NULL DEFAULT 0, peak_down_bps INTEGER NOT NULL DEFAULT 0,
    unattributed_bytes INTEGER NOT NULL DEFAULT 0, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id)
);
CREATE TABLE traffic_ledger_ip_hops (
    id INTEGER PRIMARY KEY AUTOINCREMENT, ledger_date TEXT NOT NULL, server_id INTEGER NOT NULL DEFAULT 0,
    username TEXT NOT NULL DEFAULT '', user_package_id INTEGER NOT NULL DEFAULT 0, inbound_id INTEGER NOT NULL DEFAULT 0,
    client_ip TEXT NOT NULL, ip_region TEXT NOT NULL DEFAULT '', hop_index INTEGER NOT NULL DEFAULT 0,
    hop_server_id INTEGER NOT NULL DEFAULT 0, uplink_bytes INTEGER NOT NULL DEFAULT 0, downlink_bytes INTEGER NOT NULL DEFAULT 0,
    conn_count INTEGER NOT NULL DEFAULT 0, peak_bps INTEGER NOT NULL DEFAULT 0,
    first_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, last_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, user_package_id, inbound_id, client_ip, hop_index, hop_server_id)
);
INSERT INTO users VALUES ('alice', 'user', 1);
INSERT INTO servers (id, name, host, token_hash) VALUES (1, 'HK-1', 'hk.example', 'tok-atomic-1');
INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, traffic_multiplier, enabled) VALUES (1, 1, 'vless-hk', 'HK', 'vless', 443, 1.0, 1);
`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, fn := range []func(context.Context, *sql.DB) error{
		agenthub.EnsureSchema,
		billing.EnsureSchema,
		forward.EnsureSchema,
		ledger.EnsureSchema,
	} {
		if err := fn(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestAtomicStatsTxRollbackAndReplay(t *testing.T) {
	runCase := func(t *testing.T, mode string) {
		ctx := context.Background()
		db := setupAtomicDB(t)
		now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

		srvStore := agenthub.NewSQLServerStore(db)
		billStore := billing.NewSQLStore(db)
		pusher := &noopPostCommitPusher{}
		billSvc := billing.NewService(billStore, pusher, billing.WithClock(func() time.Time { return now }))
		ledSvc := ledger.NewService(ledger.NewSQLStore(db), nil, ledger.WithClock(func() time.Time { return now }))

		var failFwdLedger atomic.Bool
		var failDirectLedger atomic.Bool

		fwdSvc, err := forward.NewService(forward.Deps{
			DB:                  db,
			Ledger:              &atomicTestLedger{svc: ledSvc, fail: &failFwdLedger},
			Billing:             forward.NewBillingServiceAdapter(billSvc),
			AllowPrivateTargets: true,
			Clock:               func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}

		pkg, err := billSvc.CreatePackage(ctx, billing.Package{
			Name: "AtomicPkg", TrafficLimitBytes: 1000, BillingDirection: billing.BillingDirectionBoth,
			AllowSelfForward: true, ForwardMultiplier: 2.0, BindAllNodes: true, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		up, err := billSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := fwdSvc.Store().CreateRule(ctx, forward.RuleRecord{
			ID: "r-at-1", HopIndex: 0, ServerID: 1, OwnerUsername: "alice", UserPackageID: up.ID,
			ListenPort: 35001, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}

		reportID := "rep-atomic-" + mode
		if mode == "ledger" {
			failDirectLedger.Store(true)
		} else {
			failFwdLedger.Store(true)
		}

		ingest := func() (bool, error) {
			return srvStore.RunInStatsTx(ctx, 1, reportID, now.Unix(), func(txCtx context.Context) error {
				// 1. Billing runs FIRST and exhausts package (1000 bytes -> post-commit remove RPC must NOT fire on rollback!).
				res, err := billSvc.ApplyStatsReport(txCtx, billing.StatsReport{
					ServerID: 1, ServerRole: "full", WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
					UserDeltas: []billing.UserTrafficDelta{{Email: up.CredentialEmail, InboundTag: "vless-hk", UpBytes: 500, DownBytes: 500}},
				})
				if err != nil {
					return err
				}
				// 2. Forward runs second (in "forward" mode, its ledger hook returns error).
				if _, err := fwdSvc.IngestForwardDeltas(txCtx, 1, []forward.ForwardDelta{
					{RuleID: "r-at-1", HopIndex: 0, UserPackageID: up.ID, UpBytes: 100, DownBytes: 100},
				}); err != nil {
					return err
				}
				// 3. Direct Ledger runs third (in "ledger" mode, returns error).
				if failDirectLedger.Load() {
					return errors.New("injected direct ledger error")
				}
				if err := ledSvc.IngestStatsReport(txCtx, ledger.StatsReport{
					ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
					UserDeltas: []ledger.UserDelta{{
						Email: up.CredentialEmail, Username: up.Username, UserPackageID: up.ID,
						InboundTag: "vless-hk", UpBytes: res.SettledDeltas[0].UpBytes,
						DownBytes: res.SettledDeltas[0].DownBytes, BilledBytes: res.SettledDeltas[0].BilledBytes,
						BilledKnown: true,
					}},
				}); err != nil {
					return err
				}
				// 4. Server traffic update inside SAME tx.
				return srvStore.AddServerTraffic(txCtx, 1, 500, 500)
			})
		}

		// Attempt 1: fault injected -> MUST roll back billing, forward, ledger, claim, server traffic, and post-commit RPC!
		dup, err := ingest()
		if err == nil || dup {
			t.Fatalf("expected rollback error, got dup=%v err=%v", dup, err)
		}
		gotUP, _ := billStore.GetUserPackage(ctx, up.ID)
		if gotUP.TrafficBilled != 0 || gotUP.Status != billing.StatusActive {
			t.Fatalf("PARTIAL COMMIT: expected billed=0 status=active after rollback, got billed=%d status=%s", gotUP.TrafficBilled, gotUP.Status)
		}
		if has, _ := srvStore.HasProcessedStatsReport(ctx, 1, reportID); has {
			t.Fatalf("failed report %s must NOT be claimed", reportID)
		}
		srv, _ := srvStore.GetServerByID(ctx, 1)
		if srv.TrafficUsedUp != 0 || srv.TrafficUsedDown != 0 {
			t.Fatalf("expected server traffic 0/0 after rollback, got %d/%d", srv.TrafficUsedUp, srv.TrafficUsedDown)
		}
		rule, _ := fwdSvc.Store().GetRule(ctx, "r-at-1")
		if rule.TrafficUp != 0 || rule.BilledBytes != 0 {
			t.Fatalf("expected forward rule traffic rolled back to 0, got %+v", rule)
		}
		if pusher.removes.Load() != 0 {
			t.Fatalf("post-commit revocation RPC must NOT fire on rolled-back tx, got %d", pusher.removes.Load())
		}

		// Attempt 2: clear fault & replay -> settled EXACT 1x, post-commit RPC fired!
		failDirectLedger.Store(false)
		failFwdLedger.Store(false)
		dup, err = ingest()
		if err != nil || dup {
			t.Fatalf("expected clean commit on retry, got dup=%v err=%v", dup, err)
		}
		gotUP, _ = billStore.GetUserPackage(ctx, up.ID)
		// 1000 (xray) + 400 (forward 200 * 2.0x) = 1400 billed, exhausted!
		if gotUP.TrafficBilled != 1400 || gotUP.Status != billing.StatusExhausted {
			t.Fatalf("expected billed=1400 status=exhausted after retry, got billed=%d status=%s", gotUP.TrafficBilled, gotUP.Status)
		}
		if pusher.removes.Load() != 1 {
			t.Fatalf("expected exactly 1 post-commit revocation push after commit, got %d", pusher.removes.Load())
		}

		// Attempt 3: replay same reportID -> idempotent alreadyProcessed=true, STILL exact 1x!
		dup, err = ingest()
		if err != nil || !dup {
			t.Fatalf("expected idempotent duplicate=true err=nil on 3rd replay, got dup=%v err=%v", dup, err)
		}
		gotUP, _ = billStore.GetUserPackage(ctx, up.ID)
		if gotUP.TrafficBilled != 1400 {
			t.Fatalf("double-billed on 3rd replay: got %d, want 1400", gotUP.TrafficBilled)
		}
		srv, _ = srvStore.GetServerByID(ctx, 1)
		if srv.TrafficUsedUp != 500 || srv.TrafficUsedDown != 500 {
			t.Fatalf("double-counted server traffic on replay: got %d/%d", srv.TrafficUsedUp, srv.TrafficUsedDown)
		}
		if pusher.removes.Load() != 1 {
			t.Fatalf("expected still 1 revocation push after idempotent replay, got %d", pusher.removes.Load())
		}
	}

	t.Run("RollbackOnLedgerError", func(t *testing.T) { runCase(t, "ledger") })
	t.Run("RollbackOnForwardError", func(t *testing.T) { runCase(t, "forward") })
}
