package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const sqliteHeaderMagic = "SQLite format 3\x00"

var (
	ErrInvalidLegacyDBPath = errors.New("invalid legacy database path")
	ErrInvalidSQLiteFile   = errors.New("file is not a valid sqlite database")
	identPattern           = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)
)

// legacyImportTables defines the foreign-key topological order used when importing from a legacy v0.10.1 baseline SQLite database.
var legacyImportTables = []string{
	"users",
	"user_tokens",
	"subscription_links",
	"subscribe_files",
	"user_subscriptions",
	"user_settings",
	"nodes",
	"external_subscriptions",
	"custom_rules",
	"override_scripts",
	"templates",
	"rule_providers",
	"proxy_provider_configs",
}

// LegacyMigrationOptions configures lossless import from a legacy v0.10.1 baseline SQLite database.
type LegacyMigrationOptions struct {
	// AllowedDir optionally confines legacyDBPath (after EvalSymlinks) inside this directory.
	AllowedDir string
	// TargetPackageID optionally creates user_packages preserving original node UUID/secret credentials.
	TargetPackageID int64
}

// LegacyMigrationReport summarizes imported rows and preserved credentials.
type LegacyMigrationReport struct {
	TableCounts         map[string]int64 `json:"table_counts"`
	PreservedTokens     int64            `json:"preserved_tokens"`
	UserPackagesCreated int64            `json:"user_packages_created"`
	SkippedMissing      []string         `json:"skipped_missing_tables,omitempty"`
}

// ScannedInboundUser describes a user discovered during a remote Xray inbound scan.
type ScannedInboundUser struct {
	Email    string `json:"email"`
	UUID     string `json:"uuid,omitempty"`
	UUIDHash string `json:"uuid_hash,omitempty"`
	Secret   string `json:"secret,omitempty"`
	Level    int    `json:"level,omitempty"`
}

// ScannedInbound describes an existing Xray inbound returned by an agent scan for claiming.
type ScannedInbound struct {
	Tag          string               `json:"tag"`
	Remark       string               `json:"remark,omitempty"`
	Protocol     string               `json:"protocol"`
	Listen       string               `json:"listen,omitempty"`
	Port         int                  `json:"port"`
	PortRange    string               `json:"port_range,omitempty"`
	Transport    string               `json:"transport,omitempty"`
	Security     string               `json:"security,omitempty"`
	SettingsJSON string               `json:"settings_json,omitempty"`
	StreamJSON   string               `json:"stream_json,omitempty"`
	SniffingJSON string               `json:"sniffing_json,omitempty"`
	Users        []ScannedInboundUser `json:"users,omitempty"`
}

// ClaimInboundsReport summarizes remote inbound claiming results.
type ClaimInboundsReport struct {
	CreatedCount  int   `json:"created_count"`
	UpdatedCount  int   `json:"updated_count"`
	MatchedUsers  int   `json:"matched_users"`
	ConfigVersion int64 `json:"config_version"`
}

func (r *TrafficRepository) validateLegacyDBPath(legacyDBPath, allowedDir string) (string, error) {
	if strings.TrimSpace(legacyDBPath) == "" || strings.ContainsRune(legacyDBPath, '\x00') {
		return "", fmt.Errorf("%w: empty or null-containing path", ErrInvalidLegacyDBPath)
	}
	absPath, err := filepath.Abs(legacyDBPath)
	if err != nil {
		return "", fmt.Errorf("%w: resolve absolute path: %v", ErrInvalidLegacyDBPath, err)
	}
	resolved, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return "", fmt.Errorf("%w: evaluate symlinks: %v", ErrInvalidLegacyDBPath, err)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("%w: stat file: %v", ErrInvalidLegacyDBPath, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: path is not a regular file", ErrInvalidLegacyDBPath)
	}

	if strings.TrimSpace(allowedDir) != "" {
		absAllowed, err := filepath.Abs(allowedDir)
		if err != nil {
			return "", fmt.Errorf("%w: resolve allowed dir: %v", ErrInvalidLegacyDBPath, err)
		}
		resolvedAllowed, err := filepath.EvalSymlinks(absAllowed)
		if err != nil {
			return "", fmt.Errorf("%w: eval allowed dir symlinks: %v", ErrInvalidLegacyDBPath, err)
		}
		rel, err := filepath.Rel(resolvedAllowed, resolved)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("%w: path escapes allowed directory", ErrInvalidLegacyDBPath)
		}
	}

	// Refuse attaching the active database onto itself.
	if r.dbPath != "" && r.dbPath != ":memory:" && !strings.HasPrefix(r.dbPath, "file:") {
		if curAbs, err := filepath.Abs(r.dbPath); err == nil {
			if curResolved, err := filepath.EvalSymlinks(curAbs); err == nil {
				if curInfo, err := os.Stat(curResolved); err == nil && os.SameFile(curInfo, info) {
					return "", fmt.Errorf("%w: legacy path refers to the active database", ErrInvalidLegacyDBPath)
				}
			}
		}
	}

	f, err := os.Open(resolved)
	if err != nil {
		return "", fmt.Errorf("%w: open file: %v", ErrInvalidLegacyDBPath, err)
	}
	defer f.Close()

	var magic [16]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return "", fmt.Errorf("%w: read header: %v", ErrInvalidSQLiteFile, err)
	}
	if !bytes.Equal(magic[:], []byte(sqliteHeaderMagic)) {
		return "", ErrInvalidSQLiteFile
	}

	return resolved, nil
}

func readTableColumns(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, schemaName, tableName string) ([]string, error) {
	if !identPattern.MatchString(schemaName) || !identPattern.MatchString(tableName) {
		return nil, fmt.Errorf("unsafe identifier %s.%s", schemaName, tableName)
	}
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`PRAGMA "%s".table_info("%s")`, schemaName, tableName))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cols []string
	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &defaultVal, &pk); err != nil {
			return nil, err
		}
		if identPattern.MatchString(name) {
			cols = append(cols, name)
		}
	}
	return cols, rows.Err()
}

func intersectColumns(legacyCols, mainCols []string) []string {
	mainSet := make(map[string]struct{}, len(mainCols))
	for _, c := range mainCols {
		mainSet[c] = struct{}{}
	}
	var shared []string
	for _, c := range legacyCols {
		if _, ok := mainSet[c]; ok {
			shared = append(shared, c)
		}
	}
	return shared
}

func quoteIdentList(cols []string) string {
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = `"` + c + `"`
	}
	return strings.Join(quoted, ", ")
}

type extractedNodeCred struct {
	uuidVal string
	secret  string
}

func extractNodeCredentials(parsedJSON, clashJSON string) extractedNodeCred {
	var cred extractedNodeCred
	for _, raw := range []string{parsedJSON, clashJSON} {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(trimmed), &doc); err != nil {
			continue
		}
		if cred.uuidVal == "" {
			if v, ok := doc["uuid"].(string); ok && strings.TrimSpace(v) != "" {
				cred.uuidVal = strings.TrimSpace(v)
			} else if v, ok := doc["id"].(string); ok && strings.TrimSpace(v) != "" && strings.Count(v, "-") >= 4 {
				cred.uuidVal = strings.TrimSpace(v)
			}
		}
		if cred.secret == "" {
			for _, key := range []string{"password", "psk", "auth_str", "auth"} {
				if v, ok := doc[key].(string); ok && strings.TrimSpace(v) != "" {
					cred.secret = strings.TrimSpace(v)
					break
				}
			}
		}
	}
	return cred
}

// ImportLegacyMiaomiaowuDB performs a lossless read-only ATTACH DATABASE import from a legacy v0.10.1 baseline SQLite database.
// Original subscription tokens, short codes, and (when TargetPackageID > 0) node UUID/secret credentials are preserved verbatim.
func (r *TrafficRepository) ImportLegacyMiaomiaowuDB(ctx context.Context, legacyDBPath string, opts LegacyMigrationOptions) (LegacyMigrationReport, error) {
	if r == nil || r.db == nil {
		return LegacyMigrationReport{}, errors.New("traffic repository not initialized")
	}
	resolved, err := r.validateLegacyDBPath(legacyDBPath, opts.AllowedDir)
	if err != nil {
		return LegacyMigrationReport{}, err
	}

	roURI := (&url.URL{
		Scheme:   "file",
		Path:     resolved,
		RawQuery: "mode=ro&immutable=1",
	}).String()

	conn, err := r.db.Conn(ctx)
	if err != nil {
		return LegacyMigrationReport{}, fmt.Errorf("acquire sqlite conn for legacy import: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS legacy`, roURI); err != nil {
		return LegacyMigrationReport{}, fmt.Errorf("attach legacy database: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `DETACH DATABASE legacy`)
	}()

	report := LegacyMigrationReport{
		TableCounts: make(map[string]int64, len(legacyImportTables)),
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return LegacyMigrationReport{}, fmt.Errorf("begin legacy import tx: %w", err)
	}
	defer tx.Rollback()

	for _, table := range legacyImportTables {
		legacyCols, err := readTableColumns(ctx, tx, "legacy", table)
		if err != nil {
			return LegacyMigrationReport{}, fmt.Errorf("inspect legacy table %s: %w", table, err)
		}
		if len(legacyCols) == 0 {
			report.SkippedMissing = append(report.SkippedMissing, table)
			continue
		}
		mainCols, err := readTableColumns(ctx, tx, "main", table)
		if err != nil {
			return LegacyMigrationReport{}, fmt.Errorf("inspect target table %s: %w", table, err)
		}
		shared := intersectColumns(legacyCols, mainCols)
		if len(shared) == 0 {
			report.SkippedMissing = append(report.SkippedMissing, table)
			continue
		}

		colList := quoteIdentList(shared)
		insertSQL := fmt.Sprintf(`INSERT OR IGNORE INTO main."%s" (%s) SELECT %s FROM legacy."%s"`, table, colList, colList, table)
		res, err := tx.ExecContext(ctx, insertSQL)
		if err != nil {
			return LegacyMigrationReport{}, fmt.Errorf("import table %s: %w", table, err)
		}
		affected, _ := res.RowsAffected()
		report.TableCounts[table] = affected
	}

	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.user_tokens`).Scan(&report.PreservedTokens); err != nil {
		return LegacyMigrationReport{}, fmt.Errorf("count preserved user tokens: %w", err)
	}

	if opts.TargetPackageID > 0 {
		var pkgExists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.packages WHERE id = ?`, opts.TargetPackageID).Scan(&pkgExists); err != nil {
			return LegacyMigrationReport{}, fmt.Errorf("verify target package: %w", err)
		}
		if pkgExists == 0 {
			return LegacyMigrationReport{}, ErrPackageNotFound
		}

		rows, err := tx.QueryContext(ctx, `
			SELECT n.username, COALESCE(n.parsed_config, ''), COALESCE(n.clash_config, '')
			FROM legacy.nodes n
			INNER JOIN main.users u ON u.username = n.username
			ORDER BY n.id ASC
		`)
		if err != nil {
			return LegacyMigrationReport{}, fmt.Errorf("read legacy nodes for credentials: %w", err)
		}

		type credKey struct {
			username string
			uuidVal  string
			secret   string
		}
		var pending []credKey
		seen := make(map[credKey]struct{})
		for rows.Next() {
			var username, parsedCfg, clashCfg string
			if err := rows.Scan(&username, &parsedCfg, &clashCfg); err != nil {
				_ = rows.Close()
				return LegacyMigrationReport{}, fmt.Errorf("scan legacy node credential: %w", err)
			}
			cred := extractNodeCredentials(parsedCfg, clashCfg)
			if cred.uuidVal == "" && cred.secret == "" {
				continue
			}
			k := credKey{username: username, uuidVal: cred.uuidVal, secret: cred.secret}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			pending = append(pending, k)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return LegacyMigrationReport{}, err
		}
		_ = rows.Close()

		now := time.Now().UTC()
		for _, k := range pending {
			var exists int
			var checkErr error
			switch {
			case k.uuidVal != "" && k.secret != "":
				checkErr = tx.QueryRowContext(ctx, `
					SELECT COUNT(*) FROM main.user_packages
					WHERE username = ? AND package_id = ? AND credential_uuid = ? AND credential_secret = ?
				`, k.username, opts.TargetPackageID, k.uuidVal, k.secret).Scan(&exists)
			case k.uuidVal != "":
				checkErr = tx.QueryRowContext(ctx, `
					SELECT COUNT(*) FROM main.user_packages
					WHERE username = ? AND package_id = ? AND credential_uuid = ?
				`, k.username, opts.TargetPackageID, k.uuidVal).Scan(&exists)
			default:
				checkErr = tx.QueryRowContext(ctx, `
					SELECT COUNT(*) FROM main.user_packages
					WHERE username = ? AND package_id = ? AND credential_secret = ?
				`, k.username, opts.TargetPackageID, k.secret).Scan(&exists)
			}
			if checkErr != nil {
				return LegacyMigrationReport{}, fmt.Errorf("check existing migrated user package: %w", checkErr)
			}
			if exists > 0 {
				continue
			}
			_, err := r.createUserPackageTx(ctx, tx, UserPackage{
				Username:          k.username,
				PackageID:         opts.TargetPackageID,
				Label:             "migrated",
				CredentialUUID:    k.uuidVal,
				CredentialSecret:  k.secret,
				Status:            UserPackageActive,
				SpeedOverrideMbps: -1,
				DeviceOverride:    -1,
				OnlineIPOverride:  -1,
				StartedAt:         now,
			})
			if err != nil {
				return LegacyMigrationReport{}, fmt.Errorf("create migrated user package for %s: %w", k.username, err)
			}
			report.UserPackagesCreated++
		}
	}

	if err := tx.Commit(); err != nil {
		return LegacyMigrationReport{}, fmt.Errorf("commit legacy import: %w", err)
	}
	return report, nil
}

// ClaimScannedInbounds idempotently registers discovered remote Xray inbounds with is_claimed=1,
// optionally binds them to bindPackageID, and matches existing user_packages by email/UUID/UUID hash.
func (r *TrafficRepository) ClaimScannedInbounds(ctx context.Context, serverID int64, scanned []ScannedInbound, bindPackageID int64) (ClaimInboundsReport, error) {
	if r == nil || r.db == nil {
		return ClaimInboundsReport{}, errors.New("traffic repository not initialized")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ClaimInboundsReport{}, fmt.Errorf("begin claim scanned inbounds tx: %w", err)
	}
	defer tx.Rollback()

	var srvExists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM servers WHERE id = ?`, serverID).Scan(&srvExists); err != nil {
		return ClaimInboundsReport{}, fmt.Errorf("verify server: %w", err)
	}
	if srvExists == 0 {
		return ClaimInboundsReport{}, ErrServerNotFound
	}
	if bindPackageID > 0 {
		var pkgExists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM packages WHERE id = ?`, bindPackageID).Scan(&pkgExists); err != nil {
			return ClaimInboundsReport{}, fmt.Errorf("verify bind package: %w", err)
		}
		if pkgExists == 0 {
			return ClaimInboundsReport{}, ErrPackageNotFound
		}
	}

	// Build fast lookup tables for existing user_packages.
	emailToID := make(map[string]int64)
	uuidToID := make(map[string]int64)
	uuidHashToID := make(map[string]int64)
	upRows, err := tx.QueryContext(ctx, `SELECT id, credential_email, credential_uuid FROM user_packages`)
	if err != nil {
		return ClaimInboundsReport{}, fmt.Errorf("load user packages for claim matching: %w", err)
	}
	for upRows.Next() {
		var id int64
		var email, u string
		if err := upRows.Scan(&id, &email, &u); err != nil {
			_ = upRows.Close()
			return ClaimInboundsReport{}, err
		}
		if email != "" {
			emailToID[email] = id
		}
		if u != "" {
			uuidToID[strings.ToLower(u)] = id
			sum := sha256.Sum256([]byte(u))
			uuidHashToID[hex.EncodeToString(sum[:])] = id
		}
	}
	if err := upRows.Err(); err != nil {
		_ = upRows.Close()
		return ClaimInboundsReport{}, err
	}
	_ = upRows.Close()

	var report ClaimInboundsReport
	matchedUserIDs := make(map[int64]struct{})

	for _, s := range scanned {
		inb := XrayInbound{
			ServerID:     serverID,
			Tag:          s.Tag,
			Remark:       s.Remark,
			Protocol:     s.Protocol,
			Listen:       s.Listen,
			Port:         s.Port,
			PortRange:    s.PortRange,
			Transport:    s.Transport,
			Security:     s.Security,
			SettingsJSON: s.SettingsJSON,
			StreamJSON:   s.StreamJSON,
			SniffingJSON: s.SniffingJSON,
			IsClaimed:    true,
			Enabled:      true,
		}
		if err := normalizeInboundDefaults(&inb); err != nil {
			return ClaimInboundsReport{}, fmt.Errorf("invalid scanned inbound %q: %w", s.Tag, err)
		}

		var existingID int64
		findErr := tx.QueryRowContext(ctx, `SELECT id FROM xray_inbounds WHERE server_id = ? AND tag = ?`, serverID, inb.Tag).Scan(&existingID)
		if errors.Is(findErr, sql.ErrNoRows) && inb.Port > 0 {
			findErr = tx.QueryRowContext(ctx, `SELECT id FROM xray_inbounds WHERE server_id = ? AND port = ? ORDER BY id ASC LIMIT 1`, serverID, inb.Port).Scan(&existingID)
		}

		var inboundID int64
		if errors.Is(findErr, sql.ErrNoRows) {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO xray_inbounds (
					server_id, tag, remark, protocol, transport, security, listen, port, port_range,
					settings_json, stream_json, sniffing_json, is_claimed, enabled, version
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 1, 1)
			`,
				inb.ServerID, inb.Tag, inb.Remark, inb.Protocol, inb.Transport, inb.Security,
				inb.Listen, inb.Port, inb.PortRange, inb.SettingsJSON, inb.StreamJSON, inb.SniffingJSON,
			)
			if err != nil {
				return ClaimInboundsReport{}, fmt.Errorf("insert claimed inbound %s: %w", inb.Tag, err)
			}
			inboundID, _ = res.LastInsertId()
			report.CreatedCount++
		} else if findErr != nil {
			return ClaimInboundsReport{}, fmt.Errorf("lookup inbound %s: %w", inb.Tag, findErr)
		} else {
			if _, err := tx.ExecContext(ctx, `
				UPDATE xray_inbounds SET
					tag = ?, remark = CASE WHEN ? != '' THEN ? ELSE remark END,
					protocol = ?, transport = ?, security = ?, listen = ?, port = ?, port_range = ?,
					settings_json = ?, stream_json = ?, sniffing_json = ?,
					is_claimed = 1, enabled = 1, version = version + 1, updated_at = CURRENT_TIMESTAMP
				WHERE id = ?
			`,
				inb.Tag, inb.Remark, inb.Remark,
				inb.Protocol, inb.Transport, inb.Security, inb.Listen, inb.Port, inb.PortRange,
				inb.SettingsJSON, inb.StreamJSON, inb.SniffingJSON, existingID,
			); err != nil {
				return ClaimInboundsReport{}, fmt.Errorf("update claimed inbound %s: %w", inb.Tag, err)
			}
			inboundID = existingID
			report.UpdatedCount++
		}

		if bindPackageID > 0 {
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO package_node_settings (
					package_id, inbound_id, custom_name, sort_order,
					multiplier_override, speed_override_mbps, enabled
				) VALUES (?, ?, ?, 0, -1, -1, 1)
			`, bindPackageID, inboundID, inb.Remark); err != nil {
				return ClaimInboundsReport{}, fmt.Errorf("bind claimed inbound %s to package %d: %w", inb.Tag, bindPackageID, err)
			}
		}

		for _, u := range s.Users {
			if id, ok := emailToID[strings.TrimSpace(u.Email)]; ok {
				matchedUserIDs[id] = struct{}{}
				continue
			}
			if u.UUID != "" {
				if id, ok := uuidToID[strings.ToLower(strings.TrimSpace(u.UUID))]; ok {
					matchedUserIDs[id] = struct{}{}
					continue
				}
			}
			if u.UUIDHash != "" {
				if id, ok := uuidHashToID[strings.ToLower(strings.TrimSpace(u.UUIDHash))]; ok {
					matchedUserIDs[id] = struct{}{}
				}
			}
		}
	}

	report.MatchedUsers = len(matchedUserIDs)
	if _, err := tx.ExecContext(ctx, `
		UPDATE servers SET config_version = config_version + 1, updated_at = CURRENT_TIMESTAMP WHERE id = ?
	`, serverID); err != nil {
		return ClaimInboundsReport{}, fmt.Errorf("bump config version after claim: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT config_version FROM servers WHERE id = ?`, serverID).Scan(&report.ConfigVersion); err != nil {
		return ClaimInboundsReport{}, fmt.Errorf("read config version after claim: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return ClaimInboundsReport{}, fmt.Errorf("commit claim scanned inbounds: %w", err)
	}
	return report, nil
}
