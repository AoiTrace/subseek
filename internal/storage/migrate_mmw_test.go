package storage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func createLegacyBaselineDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	defer db.Close()

	ddl := `
CREATE TABLE users (
    username TEXT PRIMARY KEY,
    password_hash TEXT NOT NULL,
    email TEXT,
    nickname TEXT,
    role TEXT NOT NULL DEFAULT 'user',
    is_active INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE user_tokens (
    username TEXT PRIMARY KEY,
    token TEXT NOT NULL,
    user_short_code TEXT NOT NULL DEFAULT '',
    custom_user_short_code TEXT NOT NULL DEFAULT ''
);
CREATE TABLE subscription_links (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    type TEXT NOT NULL DEFAULT '',
    description TEXT,
    rule_filename TEXT NOT NULL,
    buttons TEXT NOT NULL DEFAULT '[]',
    short_url TEXT NOT NULL DEFAULT ''
);
CREATE TABLE subscribe_files (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    description TEXT,
    url TEXT NOT NULL,
    type TEXT NOT NULL CHECK (type IN ('create','import','upload')),
    filename TEXT NOT NULL
);
CREATE TABLE user_subscriptions (
    username TEXT NOT NULL,
    subscription_id INTEGER NOT NULL,
    PRIMARY KEY (username, subscription_id)
);
CREATE TABLE user_settings (
    username TEXT PRIMARY KEY,
    force_sync_external INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE nodes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL,
    raw_url TEXT NOT NULL,
    node_name TEXT NOT NULL,
    protocol TEXT NOT NULL,
    parsed_config TEXT NOT NULL,
    clash_config TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE external_subscriptions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL,
    name TEXT NOT NULL,
    url TEXT NOT NULL
);
CREATE TABLE custom_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    type TEXT NOT NULL CHECK (type IN ('dns','rules','rule-providers')),
    mode TEXT NOT NULL CHECK (mode IN ('replace','prepend','append')),
    content TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE override_scripts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL,
    name TEXT NOT NULL,
    hook TEXT NOT NULL,
    content TEXT NOT NULL
);
CREATE TABLE templates (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    category TEXT NOT NULL DEFAULT 'clash'
);
CREATE TABLE rule_providers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    content TEXT NOT NULL DEFAULT ''
);
CREATE TABLE proxy_provider_configs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL,
    external_subscription_id INTEGER NOT NULL,
    name TEXT NOT NULL
);
`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	seed := `
INSERT INTO users (username, password_hash, email, nickname, role, is_active) VALUES
  ('admin', '$2a$10$legacyhash', 'admin@example.com', 'Admin', 'admin', 1),
  ('legacyuser', '$2a$10$userhash', 'u@example.com', 'Legacy', 'user', 1);
INSERT INTO user_tokens (username, token, user_short_code, custom_user_short_code) VALUES
  ('legacyuser', 'tok_keep_exact_12345', 'Ab1', 'mycode');
INSERT INTO subscription_links (id, name, type, description, rule_filename, buttons, short_url) VALUES
  (1, 'MainSub', 'clash', 'Legacy sub', 'main.yaml', '["copy"]', 'S9x');
INSERT INTO subscribe_files (id, name, description, url, type, filename) VALUES
  (1, 'MainFile', 'desc', 'https://example.com/sub', 'create', 'main.yaml');
INSERT INTO user_subscriptions (username, subscription_id) VALUES ('legacyuser', 1);
INSERT INTO user_settings (username, force_sync_external) VALUES ('legacyuser', 1);
INSERT INTO nodes (id, username, raw_url, node_name, protocol, parsed_config, clash_config, enabled) VALUES
  (1, 'legacyuser', 'vless://11111111-2222-3333-4444-555555555555@1.2.3.4:443', 'HK-VLESS', 'vless',
   '{"uuid":"11111111-2222-3333-4444-555555555555"}', '{"name":"HK-VLESS","type":"vless","uuid":"11111111-2222-3333-4444-555555555555"}', 1),
  (2, 'legacyuser', 'trojan://trojan-pass-xyz@5.6.7.8:443', 'JP-Trojan', 'trojan',
   '{"password":"trojan-pass-xyz"}', '{"name":"JP-Trojan","type":"trojan","password":"trojan-pass-xyz"}', 1);
INSERT INTO external_subscriptions (id, username, name, url) VALUES (1, 'legacyuser', 'Ext1', 'https://ext.example.com/s');
INSERT INTO custom_rules (id, name, type, mode, content, enabled) VALUES (1, 'Rule1', 'rules', 'prepend', 'DOMAIN,example.com,DIRECT', 1);
INSERT INTO override_scripts (id, username, name, hook, content) VALUES (1, 'legacyuser', 'Scr1', 'after', 'return config');
INSERT INTO templates (id, name, category) VALUES (1, 'BaseTpl', 'clash');
INSERT INTO rule_providers (id, name, content) VALUES (1, 'RP1', 'payload: []');
INSERT INTO proxy_provider_configs (id, username, external_subscription_id, name) VALUES (1, 'legacyuser', 1, 'PP1');
`
	if _, err := db.Exec(seed); err != nil {
		t.Fatalf("seed legacy db: %v", err)
	}
}

func TestImportLegacyBaselineDBAndClaimInbounds(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "imports")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("mkdir allowedDir: %v", err)
	}
	legacyPath := filepath.Join(allowedDir, "legacy.db")
	createLegacyBaselineDB(t, legacyPath)

	targetPath := filepath.Join(tmpDir, "subseek.db")
	repo, err := NewTrafficRepository(targetPath)
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()

	// Reject non-SQLite file.
	badFile := filepath.Join(allowedDir, "bad.db")
	if err := os.WriteFile(badFile, []byte("not a sqlite file"), 0o600); err != nil {
		t.Fatalf("write bad file: %v", err)
	}
	if _, err := repo.ImportLegacyMiaomiaowuDB(ctx, badFile, LegacyMigrationOptions{AllowedDir: allowedDir}); !errors.Is(err, ErrInvalidSQLiteFile) {
		t.Fatalf("expected ErrInvalidSQLiteFile, got %v", err)
	}

	// Reject symlink escaping allowedDir.
	outsideDB := filepath.Join(tmpDir, "outside.db")
	createLegacyBaselineDB(t, outsideDB)
	escapeLink := filepath.Join(allowedDir, "escape.db")
	if err := os.Symlink(outsideDB, escapeLink); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := repo.ImportLegacyMiaomiaowuDB(ctx, escapeLink, LegacyMigrationOptions{AllowedDir: allowedDir}); !errors.Is(err, ErrInvalidLegacyDBPath) {
		t.Fatalf("expected ErrInvalidLegacyDBPath for symlink escape, got %v", err)
	}

	// Reject attaching the active DB itself.
	if _, err := repo.ImportLegacyMiaomiaowuDB(ctx, targetPath, LegacyMigrationOptions{}); !errors.Is(err, ErrInvalidLegacyDBPath) {
		t.Fatalf("expected ErrInvalidLegacyDBPath for self-attach, got %v", err)
	}

	// Create target package so original UUIDs/passwords become user_packages.
	pkg, err := repo.CreatePackage(ctx, Package{
		Name:              "MigratedDefault",
		TrafficLimitBytes: 500 << 30,
		DurationDays:      30,
		Enabled:           true,
	})
	if err != nil {
		t.Fatalf("CreatePackage: %v", err)
	}

	report, err := repo.ImportLegacyMiaomiaowuDB(ctx, legacyPath, LegacyMigrationOptions{
		AllowedDir:      allowedDir,
		TargetPackageID: pkg.ID,
	})
	if err != nil {
		t.Fatalf("ImportLegacyMiaomiaowuDB: %v", err)
	}
	if report.TableCounts["users"] != 2 || report.TableCounts["user_tokens"] != 1 || report.TableCounts["nodes"] != 2 {
		t.Fatalf("unexpected migration table counts: %+v", report)
	}
	if report.PreservedTokens != 1 || report.UserPackagesCreated != 2 {
		t.Fatalf("unexpected preserved counts: %+v", report)
	}

	// Verify exact token and short code preservation.
	var tok, shortCode, customCode string
	if err := repo.DB().QueryRow(`SELECT token, user_short_code, custom_user_short_code FROM user_tokens WHERE username = 'legacyuser'`).Scan(&tok, &shortCode, &customCode); err != nil {
		t.Fatalf("query user_tokens: %v", err)
	}
	if tok != "tok_keep_exact_12345" || shortCode != "Ab1" || customCode != "mycode" {
		t.Fatalf("token/short codes altered: tok=%q short=%q custom=%q", tok, shortCode, customCode)
	}

	// Verify original UUID and Trojan password preserved in user_packages.
	ups, err := repo.ListUserPackages(ctx, UserPackageFilter{Username: "legacyuser"})
	if err != nil || len(ups) != 2 {
		t.Fatalf("ListUserPackages: len=%d err=%v", len(ups), err)
	}
	foundUUID, foundTrojan := false, false
	for _, up := range ups {
		if up.CredentialUUID == "11111111-2222-3333-4444-555555555555" {
			foundUUID = true
		}
		if up.CredentialSecret == "trojan-pass-xyz" {
			foundTrojan = true
		}
	}
	if !foundUUID || !foundTrojan {
		t.Fatalf("expected original UUID and Trojan secret preserved, got %+v", ups)
	}

	// Re-running import must be idempotent.
	report2, err := repo.ImportLegacyMiaomiaowuDB(ctx, legacyPath, LegacyMigrationOptions{
		AllowedDir:      allowedDir,
		TargetPackageID: pkg.ID,
	})
	if err != nil {
		t.Fatalf("second ImportLegacyMiaomiaowuDB: %v", err)
	}
	if report2.UserPackagesCreated != 0 {
		t.Fatalf("expected 0 duplicate user packages on re-import, got %d", report2.UserPackagesCreated)
	}

	// Claim scanned remote Xray inbounds and verify user matching + idempotency.
	srv, err := repo.CreateServer(ctx, Server{Name: "Legacy-Edge", Host: "edge.local"}, "agt_claim_token_001")
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	claimRep, err := repo.ClaimScannedInbounds(ctx, srv.ID, []ScannedInbound{
		{
			Tag:       "in-vless-443",
			Remark:    "Legacy Reality",
			Protocol:  "vless",
			Port:      443,
			Transport: "raw",
			Security:  "reality",
			Users: []ScannedInboundUser{
				{Email: "legacy-a@example", UUID: "11111111-2222-3333-4444-555555555555"},
			},
		},
	}, pkg.ID)
	if err != nil {
		t.Fatalf("ClaimScannedInbounds: %v", err)
	}
	if claimRep.CreatedCount != 1 || claimRep.MatchedUsers != 1 || claimRep.ConfigVersion != 1 {
		t.Fatalf("unexpected claim report: %+v", claimRep)
	}
	inb, err := repo.GetXrayInboundByServerTag(ctx, srv.ID, "in-vless-443")
	if err != nil || !inb.IsClaimed {
		t.Fatalf("expected claimed inbound, got %+v err=%v", inb, err)
	}
	settings, err := repo.ListPackageNodeSettings(ctx, pkg.ID)
	if err != nil || len(settings) != 1 || settings[0].InboundID != inb.ID {
		t.Fatalf("expected package binding for claimed inbound, got %+v err=%v", settings, err)
	}

	// Second claim updates instead of duplicating.
	claimRep2, err := repo.ClaimScannedInbounds(ctx, srv.ID, []ScannedInbound{
		{
			Tag:      "in-vless-443",
			Protocol: "vless",
			Port:     443,
		},
	}, pkg.ID)
	if err != nil || claimRep2.UpdatedCount != 1 || claimRep2.CreatedCount != 0 {
		t.Fatalf("expected idempotent update on second claim, got %+v err=%v", claimRep2, err)
	}
}
