package storage

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWALAndForeignKeysEnabled(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "subseek.db")
	repo, err := NewTrafficRepository(dbPath)
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()

	var journalMode string
	if err := repo.DB().QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("expected WAL journal_mode, got %q", journalMode)
	}

	var fkEnabled int
	if err := repo.DB().QueryRow("PRAGMA foreign_keys").Scan(&fkEnabled); err != nil {
		t.Fatalf("query foreign_keys: %v", err)
	}
	if fkEnabled != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", fkEnabled)
	}

	// Master key file must be auto-created in data dir with restricted permissions.
	keyInfo, err := os.Stat(filepath.Join(dir, masterKeyFileName))
	if err != nil {
		t.Fatalf("stat master key file: %v", err)
	}
	if perm := keyInfo.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("expected restricted master key permissions, got %o", perm)
	}

	// Verify all 15 new tables exist and reality_domains seeds are idempotently populated.
	expectedTables := []string{
		"server_groups", "servers", "load_balancers", "xray_inbounds", "reality_domains",
		"acme_certificates", "packages", "user_packages", "package_node_settings",
		"ratelimit_rules", "speed_limit_audits", "user_exits", "redeem_codes",
		"traffic_ledger_daily", "traffic_ledger_ip_hops",
	}
	for _, tbl := range expectedTables {
		var name string
		err := repo.DB().QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name)
		if err != nil {
			t.Fatalf("expected table %s to exist: %v", tbl, err)
		}
	}

	var seedCount int
	if err := repo.DB().QueryRow(`SELECT COUNT(*) FROM reality_domains`).Scan(&seedCount); err != nil {
		t.Fatalf("count reality_domains: %v", err)
	}
	if seedCount < 15 {
		t.Fatalf("expected >= 15 reality domain seeds, got %d", seedCount)
	}

	// Re-running migration must stay idempotent.
	if err := repo.migrateSubseekSchema(); err != nil {
		t.Fatalf("second migrateSubseekSchema: %v", err)
	}
	var seedCountAfter int
	if err := repo.DB().QueryRow(`SELECT COUNT(*) FROM reality_domains`).Scan(&seedCountAfter); err != nil {
		t.Fatalf("recount reality_domains: %v", err)
	}
	if seedCountAfter != seedCount {
		t.Fatalf("seed count changed after re-run: %d -> %d", seedCount, seedCountAfter)
	}
}

func TestSecretEncryptionAndRawStorageCiphertext(t *testing.T) {
	ctx := context.Background()
	t.Setenv(envMasterKey, "unit-test-master-secret-seed-32")

	repo, err := NewTrafficRepository(filepath.Join(t.TempDir(), "enc.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()

	// Double-encryption guard and tamper detection.
	enc1, err := repo.EncryptSecret("super-secret")
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	if !strings.HasPrefix(enc1, secretPrefixV1) {
		t.Fatalf("expected prefix %q, got %q", secretPrefixV1, enc1)
	}
	enc2, err := repo.EncryptSecret(enc1)
	if err != nil {
		t.Fatalf("double EncryptSecret: %v", err)
	}
	if enc2 != enc1 {
		t.Fatalf("expected double EncryptSecret to be idempotent")
	}
	if _, err := repo.DecryptSecret(enc1 + "tamper"); err == nil {
		t.Fatalf("expected tampered ciphertext to fail decryption")
	}
	if _, err := repo.DecryptSecret("plaintext-without-prefix"); err == nil {
		t.Fatalf("expected unprefixed value to fail decryption")
	}

	// Server token hashing + HMAC secret encryption at rest.
	rawToken := "agt_live_secret_token_9876543210"
	rawHMAC := "hmac-signing-key-value-xyz"
	srv, err := repo.CreateServer(ctx, Server{
		Name:             "Edge-HK-01",
		Host:             "hk1.example.com",
		AgentDomain:      "agent-hk1.example.com",
		BackupMasterURLs: []string{"https://b1.example.com", "https://b2.example.com"},
		Role:             ServerRoleFull,
		CommMode:         ServerCommModeWS,
		XrayMode:         ServerXrayModeEmbedded,
		HMACSecret:       rawHMAC,
		TrafficSource:    ServerTrafficSourceXray,
		TrafficUnit:      1024,
		TrafficDirection: ServerTrafficDirMax,
		ResetCycle:       ServerResetMonthly,
		ResetDay:         1,
	}, rawToken)
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if srv.HMACSecret != rawHMAC {
		t.Fatalf("decrypted HMAC mismatch: got %q", srv.HMACSecret)
	}
	if srv.TokenPrefix != rawToken[:8] {
		t.Fatalf("unexpected token prefix: %q", srv.TokenPrefix)
	}

	var storedHash, storedHMACEnc string
	if err := repo.DB().QueryRow(`SELECT token_hash, hmac_secret_enc FROM servers WHERE id = ?`, srv.ID).Scan(&storedHash, &storedHMACEnc); err != nil {
		t.Fatalf("raw query server: %v", err)
	}
	if storedHash == rawToken || !VerifyAgentTokenHash(rawToken, storedHash) {
		t.Fatalf("token hash validation failed")
	}
	if storedHMACEnc == rawHMAC || !strings.HasPrefix(storedHMACEnc, secretPrefixV1) {
		t.Fatalf("expected encrypted hmac secret in DB, got %q", storedHMACEnc)
	}

	// More than 5 backup master URLs must be rejected.
	_, err = repo.CreateServer(ctx, Server{
		Name: "TooMany",
		Host: "x.example.com",
		BackupMasterURLs: []string{
			"https://1.example.com", "https://2.example.com", "https://3.example.com",
			"https://4.example.com", "https://5.example.com", "https://6.example.com",
		},
	}, "agt_toomany")
	if !errors.Is(err, ErrInvalidServerConfig) {
		t.Fatalf("expected ErrInvalidServerConfig for >5 backup URLs, got %v", err)
	}

	// ACME cert credentials & PEM encrypted at rest.
	soon := time.Now().UTC().AddDate(0, 0, 10)
	cert, err := repo.CreateACMECertificate(ctx, ACMECertificate{
		Domain:          "edge.example.com",
		SANDomains:      []string{"*.edge.example.com"},
		Provider:        "letsencrypt",
		KeyType:         "ec256",
		ChallengeType:   "dns01",
		DNSProvider:     "cloudflare",
		DNSCredentials:  `{"api_token":"cf-secret-token"}`,
		CertPEM:         "-----BEGIN CERTIFICATE-----\nFAKECERT\n-----END CERTIFICATE-----",
		KeyPEM:          "-----BEGIN PRIVATE KEY-----\nFAKEKEY\n-----END PRIVATE KEY-----",
		NotAfter:        &soon,
		AutoRenew:       true,
		RenewBeforeDays: 30,
		Status:          "issued",
	})
	if err != nil {
		t.Fatalf("CreateACMECertificate: %v", err)
	}
	if cert.DNSCredentials != `{"api_token":"cf-secret-token"}` || !strings.Contains(cert.KeyPEM, "FAKEKEY") {
		t.Fatalf("decrypted ACME fields mismatch")
	}

	var rawDNSCred, rawCert, rawKey string
	if err := repo.DB().QueryRow(`SELECT dns_credentials_enc, cert_pem_enc, key_pem_enc FROM acme_certificates WHERE id = ?`, cert.ID).Scan(&rawDNSCred, &rawCert, &rawKey); err != nil {
		t.Fatalf("raw query acme: %v", err)
	}
	for _, val := range []string{rawDNSCred, rawCert, rawKey} {
		if !strings.HasPrefix(val, secretPrefixV1) {
			t.Fatalf("expected encrypted ACME field, got %q", val)
		}
	}
	if strings.Contains(rawDNSCred, "cf-secret-token") || strings.Contains(rawKey, "FAKEKEY") {
		t.Fatalf("plaintext secret leaked into DB column")
	}

	due, err := repo.ListCertificatesDueForRenewal(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("ListCertificatesDueForRenewal: %v", err)
	}
	if len(due) != 1 || due[0].ID != cert.ID {
		t.Fatalf("expected 1 certificate due for renewal, got %d", len(due))
	}

	// UserExit target_config encrypted at rest.
	if err := repo.CreateUser(ctx, "alice", "alice@example.com", "Alice", "hash", RoleUser, ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	exit, err := repo.CreateUserExit(ctx, UserExit{
		Username:     "alice",
		Name:         "Home SOCKS5",
		ExitType:     "socks5",
		TargetConfig: `{"addr":"1.2.3.4:1080","pass":"socks-secret"}`,
		OutboundTag:  "exit-alice-home",
		SilentBind:   true,
		Enabled:      true,
	})
	if err != nil {
		t.Fatalf("CreateUserExit: %v", err)
	}
	var rawExitCfg string
	if err := repo.DB().QueryRow(`SELECT target_config_enc FROM user_exits WHERE id = ?`, exit.ID).Scan(&rawExitCfg); err != nil {
		t.Fatalf("raw query user_exits: %v", err)
	}
	if !strings.HasPrefix(rawExitCfg, secretPrefixV1) || strings.Contains(rawExitCfg, "socks-secret") {
		t.Fatalf("expected encrypted user exit target_config_enc, got %q", rawExitCfg)
	}
	if exit.TargetConfig != `{"addr":"1.2.3.4:1080","pass":"socks-secret"}` {
		t.Fatalf("unexpected decrypted exit config: %q", exit.TargetConfig)
	}
}

func TestRedeemCodeConcurrentAntiDoubleSpend(t *testing.T) {
	ctx := context.Background()
	repo, err := NewTrafficRepository(filepath.Join(t.TempDir(), "redeem.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()

	pkg, err := repo.CreatePackage(ctx, Package{
		Name:              "Standard",
		TrafficLimitBytes: 100 << 30,
		BillingDirection:  BillingDirectionBoth,
		DurationDays:      30,
		Enabled:           true,
	})
	if err != nil {
		t.Fatalf("CreatePackage: %v", err)
	}

	const workers = 10
	for i := 0; i < workers; i++ {
		if err := repo.CreateUser(ctx, fmt.Sprintf("user%d", i), fmt.Sprintf("user%d@example.com", i), "", "hash", RoleUser, ""); err != nil {
			t.Fatalf("CreateUser user%d: %v", i, err)
		}
	}

	codes, err := repo.GenerateRedeemCodes(ctx, GenerateRedeemCodesRequest{
		Count:        1,
		Prefix:       "VIP",
		Purpose:      RedeemPurposeBindPackage,
		PackageID:    &pkg.ID,
		DurationDays: 30,
		TrafficBytes: 50 << 30,
		MaxUses:      1,
		BatchTag:     "batch-test",
		CreatedBy:    "admin",
	})
	if err != nil || len(codes) != 1 {
		t.Fatalf("GenerateRedeemCodes: %v (len=%d)", err, len(codes))
	}
	codeStr := codes[0].Code

	var (
		wg        sync.WaitGroup
		successes int32
		exhausted int32
		otherErr  int32
	)
	now := time.Now().UTC()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := repo.RedeemCodeTx(ctx, codeStr, fmt.Sprintf("user%d", idx), 0, now)
			switch {
			case err == nil:
				atomic.AddInt32(&successes, 1)
			case errors.Is(err, ErrRedeemCodeExhausted):
				atomic.AddInt32(&exhausted, 1)
			default:
				atomic.AddInt32(&otherErr, 1)
			}
		}(i)
	}
	wg.Wait()

	if successes != 1 || exhausted != workers-1 || otherErr != 0 {
		t.Fatalf("expected 1 success / %d exhausted / 0 other, got %d / %d / %d", workers-1, successes, exhausted, otherErr)
	}

	stored, err := repo.GetRedeemCodeByCode(ctx, codeStr)
	if err != nil {
		t.Fatalf("GetRedeemCodeByCode: %v", err)
	}
	if stored.UsedCount != 1 || len(stored.UsedBy) != 1 {
		t.Fatalf("unexpected persisted redeem code state: used_count=%d used_by=%d", stored.UsedCount, len(stored.UsedBy))
	}
}

func TestPackageBillingExpiryFallbackAndRateLimits(t *testing.T) {
	ctx := context.Background()
	repo, err := NewTrafficRepository(filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()

	if err := repo.CreateUser(ctx, "bob", "bob@example.com", "Bob", "hash", RoleUser, ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	srv, err := repo.CreateServer(ctx, Server{
		Name:       "Node-1",
		Host:       "n1.example.com",
		ResetCycle: ServerResetMonthly,
		ResetDay:   1,
	}, "agt_billing_token_1234")
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	inb, err := repo.CreateXrayInbound(ctx, XrayInbound{
		ServerID:          srv.ID,
		Tag:               "vless-443",
		Protocol:          "vless",
		Transport:         "raw",
		Security:          "reality",
		Port:              443,
		TrafficMultiplier: 1.5,
		Enabled:           true,
	})
	if err != nil {
		t.Fatalf("CreateXrayInbound: %v", err)
	}

	fallbackPkg, err := repo.CreatePackage(ctx, Package{
		Name:              "FreeFallback",
		TrafficLimitBytes: 1000,
		BillingDirection:  BillingDirectionDown,
		DurationDays:      0,
		SpeedLimitMbps:    5,
		DeviceLimit:       1,
		OnlineIPLimit:     1,
		Enabled:           true,
	})
	if err != nil {
		t.Fatalf("CreatePackage fallback: %v", err)
	}
	proBothPkg, err := repo.CreatePackage(ctx, Package{
		Name:              "ProBoth",
		TrafficLimitBytes: 1000,
		BillingDirection:  BillingDirectionBoth,
		DurationDays:      30,
		SpeedLimitMbps:    100,
		DeviceLimit:       5,
		OnlineIPLimit:     3,
		FallbackPackageID: &fallbackPkg.ID,
		Enabled:           true,
	})
	if err != nil {
		t.Fatalf("CreatePackage proBoth: %v", err)
	}
	downOnlyPkg, err := repo.CreatePackage(ctx, Package{
		Name:              "DownOnly",
		TrafficLimitBytes: 500,
		BillingDirection:  BillingDirectionDown,
		DurationDays:      30,
		SpeedLimitMbps:    50,
		Enabled:           true,
	})
	if err != nil {
		t.Fatalf("CreatePackage downOnly: %v", err)
	}

	if err := repo.SetPackageNodeSettings(ctx, proBothPkg.ID, []PackageNodeSetting{
		{InboundID: inb.ID, CustomName: "HK-Pro", MultiplierOverride: 2.0, SpeedOverrideMbps: 60, Enabled: true},
	}); err != nil {
		t.Fatalf("SetPackageNodeSettings: %v", err)
	}

	upBoth, err := repo.CreateUserPackage(ctx, UserPackage{
		Username:          "bob",
		PackageID:         proBothPkg.ID,
		SpeedOverrideMbps: -1, // inherit node override (60)
		DeviceOverride:    -1,
		OnlineIPOverride:  -1,
	})
	if err != nil {
		t.Fatalf("CreateUserPackage both: %v", err)
	}
	if upBoth.CredentialEmail != fmt.Sprintf("p%d-bob", upBoth.ID) {
		t.Fatalf("unexpected credential_email: %q", upBoth.CredentialEmail)
	}

	// Verify two-level limit resolution picks package_node_settings override (60 Mbps) over package (100 Mbps).
	limits, err := repo.ResolveEffectiveUserLimits(ctx, srv.ID)
	if err != nil {
		t.Fatalf("ResolveEffectiveUserLimits: %v", err)
	}
	if len(limits) != 1 || limits[0].SpeedLimitMbps != 60 || limits[0].DeviceLimit != 5 || limits[0].OnlineIPLimit != 3 {
		t.Fatalf("unexpected effective limits: %+v", limits)
	}

	// User-level override (25 Mbps) beats node override (60 Mbps).
	upBoth.SpeedOverrideMbps = 25
	if _, err := repo.UpdateUserPackage(ctx, upBoth); err != nil {
		t.Fatalf("UpdateUserPackage override: %v", err)
	}
	limits, err = repo.ResolveEffectiveUserLimits(ctx, srv.ID)
	if err != nil || len(limits) != 1 || limits[0].SpeedLimitMbps != 25 {
		t.Fatalf("expected user override 25 Mbps, got %+v (err=%v)", limits, err)
	}

	// BillingDirectionBoth: (300 + 200) * 2.0 = 1000 -> reaches limit!
	upBoth, err = repo.RecordUserPackageTraffic(ctx, upBoth.ID, 300, 200, 2.0)
	if err != nil {
		t.Fatalf("RecordUserPackageTraffic both: %v", err)
	}
	if upBoth.TrafficBilled != 1000 {
		t.Fatalf("expected billed=1000, got %d", upBoth.TrafficBilled)
	}

	// BillingDirectionDown: down(200) * 1.5 = 300 (ignores up=400).
	upDown, err := repo.CreateUserPackage(ctx, UserPackage{
		Username:          "bob",
		PackageID:         downOnlyPkg.ID,
		SpeedOverrideMbps: -1,
		DeviceOverride:    -1,
		OnlineIPOverride:  -1,
	})
	if err != nil {
		t.Fatalf("CreateUserPackage down: %v", err)
	}
	upDown, err = repo.RecordUserPackageTraffic(ctx, upDown.ID, 400, 200, 1.5)
	if err != nil {
		t.Fatalf("RecordUserPackageTraffic down: %v", err)
	}
	if upDown.TrafficBilled != 300 {
		t.Fatalf("expected billed=300 for down-only x1.5, got %d", upDown.TrafficBilled)
	}

	// Force upDown expired by setting expires_at in the past.
	past := time.Now().UTC().Add(-2 * time.Hour)
	upDown.ExpiresAt = &past
	if _, err := repo.UpdateUserPackage(ctx, upDown); err != nil {
		t.Fatalf("UpdateUserPackage expire: %v", err)
	}

	due, err := repo.ListExpiredOrExhaustedUserPackages(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("ListExpiredOrExhaustedUserPackages: %v", err)
	}
	if len(due) != 2 {
		t.Fatalf("expected 2 expired/exhausted packages, got %d", len(due))
	}

	// upBoth degrades to fallback package.
	orig, fb, err := repo.ExpireOrDegradeUserPackage(ctx, upBoth.ID, UserPackageExhausted, time.Now().UTC())
	if err != nil {
		t.Fatalf("ExpireOrDegradeUserPackage degrade: %v", err)
	}
	if orig.Status != UserPackageDegraded || fb == nil || orig.DegradedToID == nil || *orig.DegradedToID != fb.ID || fb.PackageID != fallbackPkg.ID {
		t.Fatalf("unexpected degrade state: orig=%+v fb=%+v", orig, fb)
	}

	// upDown has no fallback package -> transitions directly to expired.
	origDown, fbDown, err := repo.ExpireOrDegradeUserPackage(ctx, upDown.ID, UserPackageExpired, time.Now().UTC())
	if err != nil {
		t.Fatalf("ExpireOrDegradeUserPackage expire: %v", err)
	}
	if origDown.Status != UserPackageExpired || fbDown != nil {
		t.Fatalf("expected expired with nil fallback, got %+v fb=%+v", origDown, fbDown)
	}
}

func TestTrafficLedgerBatchViewsAndCSVFormulaEscape(t *testing.T) {
	ctx := context.Background()
	repo, err := NewTrafficRepository(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()

	if err := repo.CreateUser(ctx, "carol", "carol@example.com", "Carol", "hash", RoleUser, ""); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	srv, err := repo.CreateServer(ctx, Server{
		Name:       "SG-Main",
		Host:       "sg.example.com",
		ResetCycle: ServerResetMonthly,
		ResetDay:   15,
	}, "agt_ledger_token_9999")
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	inb, err := repo.CreateXrayInbound(ctx, XrayInbound{
		ServerID: srv.ID,
		Tag:      "vless-ws-443",
		Protocol: "vless",
		Port:     443,
		Enabled:  true,
	})
	if err != nil {
		t.Fatalf("CreateXrayInbound: %v", err)
	}
	pkg, err := repo.CreatePackage(ctx, Package{Name: "Monthly", DurationDays: 30, Enabled: true})
	if err != nil {
		t.Fatalf("CreatePackage: %v", err)
	}
	exp := time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC)
	up, err := repo.CreateUserPackage(ctx, UserPackage{
		Username:          "carol",
		PackageID:         pkg.ID,
		ExpiresAt:         &exp,
		SpeedOverrideMbps: -1,
		DeviceOverride:    -1,
		OnlineIPOverride:  -1,
	})
	if err != nil {
		t.Fatalf("CreateUserPackage: %v", err)
	}

	day := "2026-12-24"
	// Two batches with overlapping keys verify atomic sum + MAX peak + unattributed reconciliation + formula-like chain ID.
	err = repo.RecordTrafficLedgerBatch(ctx,
		[]TrafficLedgerDailyEntry{
			{
				LedgerDate: day, ServerID: srv.ID, Username: "=cmd|' /C calc'!A0", UserPackageID: up.ID,
				InboundID: inb.ID, ForwardChainID: "+chain-1",
				UplinkBytes: 100, DownlinkBytes: 400, BilledBytes: 500,
				PeakUpBps: 1000, PeakDownBps: 5000, UnattributedBytes: 42,
			},
			{
				LedgerDate: day, ServerID: srv.ID, Username: "=cmd|' /C calc'!A0", UserPackageID: up.ID,
				InboundID: inb.ID, ForwardChainID: "+chain-1",
				UplinkBytes: 50, DownlinkBytes: 100, BilledBytes: 150,
				PeakUpBps: 800, PeakDownBps: 9000, UnattributedBytes: 8,
			},
		},
		[]TrafficLedgerIPHopEntry{
			{
				LedgerDate: day, ServerID: srv.ID, Username: "carol", UserPackageID: up.ID,
				InboundID: inb.ID, ClientIP: "203.0.113.10", IPRegion: "SG",
				HopIndex: 0, HopServerID: srv.ID,
				UplinkBytes: 100, DownlinkBytes: 400, ConnCount: 3, PeakBps: 5000,
			},
		},
	)
	if err != nil {
		t.Fatalf("RecordTrafficLedgerBatch: %v", err)
	}

	// Verify daily aggregation, peaks, and unattributed reconciliation.
	rows, total, err := repo.QueryTrafficLedgerDaily(ctx, TrafficLedgerFilter{
		ServerID: &srv.ID, ClientIP: "203.0.113.10", IPRegion: "SG", OnlyUnattributed: true,
		SortBy: "billed_bytes", SortDir: "DESC",
	})
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("QueryTrafficLedgerDaily: total=%d len=%d err=%v", total, len(rows), err)
	}
	r0 := rows[0]
	if r0.UplinkBytes != 150 || r0.DownlinkBytes != 500 || r0.BilledBytes != 650 ||
		r0.PeakUpBps != 1000 || r0.PeakDownBps != 9000 || r0.UnattributedBytes != 50 {
		t.Fatalf("unexpected ledger rollup: %+v", r0)
	}

	// Dashboard view 1: timeseries.
	ts, err := repo.QueryLedgerTimeseries(ctx, TrafficLedgerFilter{StartDate: day, EndDate: day})
	if err != nil || len(ts) != 1 || ts[0].BilledBytes != 650 {
		t.Fatalf("QueryLedgerTimeseries: %+v err=%v", ts, err)
	}

	// Dashboard view 2: server forecast daily consumption.
	fc, err := repo.QueryLedgerServerDailyConsumption(ctx, srv.ID, day, day)
	if err != nil || len(fc) != 1 || fc[0].TotalBytes != 650 || fc[0].UnattributedBytes != 50 {
		t.Fatalf("QueryLedgerServerDailyConsumption: %+v err=%v", fc, err)
	}

	// Dashboard view 3: 60-day renewal calendar.
	cal, err := repo.QueryLedgerRenewalCalendar(ctx, time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), 60)
	if err != nil || len(cal) < 2 {
		t.Fatalf("QueryLedgerRenewalCalendar: %+v err=%v", cal, err)
	}

	// Dashboard view 4: treemap.
	tm, err := repo.QueryLedgerTreemap(ctx, day, day)
	if err != nil || len(tm) != 1 || tm[0].ServerName != "SG-Main" || tm[0].InboundTag != "vless-ws-443" {
		t.Fatalf("QueryLedgerTreemap: %+v err=%v", tm, err)
	}

	// Verify CSV formula injection sanitization.
	var buf bytes.Buffer
	if err := repo.ExportTrafficLedgerCSV(ctx, TrafficLedgerFilter{}, &buf); err != nil {
		t.Fatalf("ExportTrafficLedgerCSV: %v", err)
	}
	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil || len(records) != 2 {
		t.Fatalf("parse exported CSV: len=%d err=%v", len(records), err)
	}
	if records[1][2] != "'=cmd|' /C calc'!A0" {
		t.Fatalf("expected escaped username cell, got %q", records[1][2])
	}
	if records[1][5] != "'+chain-1" {
		t.Fatalf("expected escaped forward_chain_id cell, got %q", records[1][5])
	}
	for _, input := range []string{"=SUM(A1)", "+1", "-2", "@cmd", "\tfoo", "\rbar"} {
		if got := SanitizeCSVCell(input); !strings.HasPrefix(got, "'") {
			t.Fatalf("SanitizeCSVCell(%q) = %q, missing leading quote", input, got)
		}
	}
}
