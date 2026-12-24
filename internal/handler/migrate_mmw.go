package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	"github.com/google/uuid"
)

const (
	sqliteMagicHeader = "SQLite format 3\x00"
	maxLegacyDBBytes  = 100 << 20 // 100 MiB
)

var (
	ErrUnsafeDBPath  = errors.New("database path outside controlled directory")
	ErrNotSQLiteFile = errors.New("file is not a valid SQLite 3 database")
)

// MigrationPreview summarizes tables and rows discovered inside an uploaded legacy database.
type MigrationPreview struct {
	FileID      string         `json:"file_id,omitempty"`
	Tables      map[string]int `json:"tables"`
	TotalRows   int            `json:"total_rows"`
	ShortCodes  int            `json:"short_codes"`
	LegacyNodes int            `json:"legacy_nodes"`
	Warnings    []string       `json:"warnings,omitempty"`
}

// MigrationExecuteRequest configures a lossless legacy migration.
type MigrationExecuteRequest struct {
	FileID          string `json:"file_id"`
	DBPath          string `json:"db_path,omitempty"`
	TargetPackageID int64  `json:"target_package_id,omitempty"`
}

// MigrationResult summarizes rows imported from the legacy database.
type MigrationResult struct {
	Imported map[string]int `json:"imported"`
	Total    int            `json:"total"`
	Warnings []string       `json:"warnings,omitempty"`
}

// LegacyMigrator abstracts lossless migration from a legacy v0.10.1 baseline SQLite database.
type LegacyMigrator interface {
	Preview(ctx context.Context, dbPath string) (*MigrationPreview, error)
	Execute(ctx context.Context, dbPath string, req MigrationExecuteRequest) (*MigrationResult, error)
}

var legacyImportOrder = []string{
	"users",
	"user_tokens",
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
	"system_config",
}

// SQLLegacyMigrator performs safe read-only ATTACH DATABASE preview and transactional INSERT OR IGNORE import.
type SQLLegacyMigrator struct {
	targetDB  *sql.DB
	uploadDir string
}

func NewSQLLegacyMigrator(targetDB *sql.DB, uploadDir string) *SQLLegacyMigrator {
	return &SQLLegacyMigrator{targetDB: targetDB, uploadDir: uploadDir}
}

// ValidateLegacyDBPath ensures path stays strictly inside uploadDir and carries the SQLite 3 magic header.
func ValidateLegacyDBPath(uploadDir, rawPath string) (string, error) {
	if strings.TrimSpace(uploadDir) == "" || strings.TrimSpace(rawPath) == "" {
		return "", ErrUnsafeDBPath
	}
	if strings.ContainsRune(rawPath, '\x00') {
		return "", ErrUnsafeDBPath
	}
	absBase, err := filepath.Abs(uploadDir)
	if err != nil {
		return "", err
	}
	realBase, err := filepath.EvalSymlinks(absBase)
	if err != nil {
		return "", ErrUnsafeDBPath
	}
	target := rawPath
	if !filepath.IsAbs(target) {
		target = filepath.Join(absBase, target)
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.Contains(rel, string(filepath.Separator)+"..") {
		return "", ErrUnsafeDBPath
	}
	realTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return "", ErrUnsafeDBPath
	}
	realRel, err := filepath.Rel(realBase, realTarget)
	if err != nil || realRel == "." || strings.HasPrefix(realRel, "..") || strings.Contains(realRel, string(filepath.Separator)+"..") {
		return "", ErrUnsafeDBPath
	}
	if err := checkSQLiteMagic(realTarget); err != nil {
		return "", err
	}
	return realTarget, nil
}

func checkSQLiteMagic(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, len(sqliteMagicHeader))
	if _, err := io.ReadFull(f, buf); err != nil {
		return ErrNotSQLiteFile
	}
	if !bytes.Equal(buf, []byte(sqliteMagicHeader)) {
		return ErrNotSQLiteFile
	}
	return nil
}

func listTableNames(ctx context.Context, db *sql.DB, schema string) (map[string]bool, error) {
	q := fmt.Sprintf(`SELECT name FROM %s.sqlite_master WHERE type='table'`, schema)
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			out[name] = true
		}
	}
	return out, rows.Err()
}

func tableColumns(ctx context.Context, db *sql.DB, schema, table string) ([]string, error) {
	q := fmt.Sprintf(`PRAGMA %s.table_info("%s")`, schema, table)
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := []string{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			cols = append(cols, name)
		}
	}
	return cols, rows.Err()
}

func (m *SQLLegacyMigrator) Preview(ctx context.Context, dbPath string) (*MigrationPreview, error) {
	safePath, err := ValidateLegacyDBPath(m.uploadDir, dbPath)
	if err != nil {
		return nil, err
	}
	uri := "file:" + filepath.ToSlash(safePath) + "?mode=ro&immutable=1"
	srcDB, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, err
	}
	defer srcDB.Close()

	tables, err := listTableNames(ctx, srcDB, "main")
	if err != nil {
		return nil, err
	}
	preview := &MigrationPreview{Tables: map[string]int{}}
	for _, tbl := range legacyImportOrder {
		if !tables[tbl] {
			continue
		}
		var count int
		if err := srcDB.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM "%s"`, tbl)).Scan(&count); err == nil {
			preview.Tables[tbl] = count
			preview.TotalRows += count
		}
	}
	if n, ok := preview.Tables["user_tokens"]; ok {
		preview.ShortCodes = n
	}
	if n, ok := preview.Tables["nodes"]; ok {
		preview.LegacyNodes = n
	}
	return preview, nil
}

func (m *SQLLegacyMigrator) Execute(ctx context.Context, dbPath string, _ MigrationExecuteRequest) (*MigrationResult, error) {
	safePath, err := ValidateLegacyDBPath(m.uploadDir, dbPath)
	if err != nil {
		return nil, err
	}
	// ATTACH DATABASE must run outside a transaction on the dedicated connection.
	conn, err := m.targetDB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	uri := "file:" + filepath.ToSlash(safePath) + "?mode=ro&immutable=1"
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS legacy`, uri); err != nil {
		return nil, fmt.Errorf("attach legacy db: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `DETACH DATABASE legacy`)
	}()

	legacyTables, err := listTableNamesConn(ctx, conn, "legacy")
	if err != nil {
		return nil, err
	}
	targetTables, err := listTableNamesConn(ctx, conn, "main")
	if err != nil {
		return nil, err
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	res := &MigrationResult{Imported: map[string]int{}}
	for _, tbl := range legacyImportOrder {
		if !legacyTables[tbl] || !targetTables[tbl] {
			continue
		}
		lCols, err := tableColumnsConn(ctx, tx, "legacy", tbl)
		if err != nil {
			return nil, err
		}
		tCols, err := tableColumnsConn(ctx, tx, "main", tbl)
		if err != nil {
			return nil, err
		}
		tSet := make(map[string]bool, len(tCols))
		for _, c := range tCols {
			tSet[c] = true
		}
		common := make([]string, 0, len(lCols))
		for _, c := range lCols {
			if tSet[c] {
				common = append(common, `"`+c+`"`)
			}
		}
		if len(common) == 0 {
			continue
		}
		colList := strings.Join(common, ", ")
		stmt := fmt.Sprintf(`INSERT OR IGNORE INTO main."%s" (%s) SELECT %s FROM legacy."%s"`, tbl, colList, colList, tbl)
		execRes, err := tx.ExecContext(ctx, stmt)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %v", tbl, err))
			continue
		}
		affected, _ := execRes.RowsAffected()
		res.Imported[tbl] = int(affected)
		res.Total += int(affected)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return res, nil
}

func listTableNamesConn(ctx context.Context, conn *sql.Conn, schema string) (map[string]bool, error) {
	rows, err := conn.QueryContext(ctx, fmt.Sprintf(`SELECT name FROM %s.sqlite_master WHERE type='table'`, schema))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			out[name] = true
		}
	}
	return out, rows.Err()
}

func tableColumnsConn(ctx context.Context, tx *sql.Tx, schema, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`PRAGMA %s.table_info("%s")`, schema, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := []string{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			cols = append(cols, name)
		}
	}
	return cols, rows.Err()
}

// MigrateMMWHandler exposes legacy database upload/preview/execute and remote Xray inbound scan/claim APIs.
type MigrateMMWHandler struct {
	migrator     LegacyMigrator
	hub          *agenthub.Hub
	inboundStore xraywizard.InboundStore
	uploadDir    string
}

// RegisterMigrateMMWRoutes mounts legacy migration and remote inbound claim routes (Admin only).
func RegisterMigrateMMWRoutes(
	mux *http.ServeMux,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	migrator LegacyMigrator,
	hub *agenthub.Hub,
	inboundStore xraywizard.InboundStore,
	uploadDir string,
) {
	if tokenStore == nil || userRepo == nil {
		panic("RegisterMigrateMMWRoutes requires non-nil tokenStore and userRepo")
	}
	h := &MigrateMMWHandler{
		migrator:     migrator,
		hub:          hub,
		inboundStore: inboundStore,
		uploadDir:    uploadDir,
	}
	admin := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, fn)
	}

	mux.Handle("POST /api/admin/migrate/mmw/upload", admin(h.uploadDB))
	mux.Handle("POST /api/admin/migrate/mmw/preview", admin(h.previewDB))
	mux.Handle("POST /api/admin/migrate/mmw/execute", admin(h.executeMigration))
	mux.Handle("POST /api/servers/{id}/inbounds/scan", admin(h.scanRemoteInbounds))
	mux.Handle("POST /api/servers/{id}/inbounds/claim", admin(h.claimRemoteInbounds))
}

func (h *MigrateMMWHandler) resolveDBPath(fileID, rawPath string) (string, error) {
	if fileID != "" {
		if strings.ContainsAny(fileID, "/\\") || strings.Contains(fileID, "..") || !strings.HasSuffix(fileID, ".db") {
			return "", ErrUnsafeDBPath
		}
		return ValidateLegacyDBPath(h.uploadDir, fileID)
	}
	return ValidateLegacyDBPath(h.uploadDir, rawPath)
}

func (h *MigrateMMWHandler) uploadDB(w http.ResponseWriter, r *http.Request) {
	if h.uploadDir == "" || h.migrator == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("migration service not configured"))
		return
	}
	if err := os.MkdirAll(h.uploadDir, 0o700); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLegacyDBBytes+1024*1024)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeBadRequest(w, "invalid multipart upload: "+err.Error())
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeBadRequest(w, "missing form file field 'file'")
		return
	}
	defer file.Close()

	magic := make([]byte, len(sqliteMagicHeader))
	if _, err := io.ReadFull(file, magic); err != nil || !bytes.Equal(magic, []byte(sqliteMagicHeader)) {
		writeBadRequest(w, ErrNotSQLiteFile.Error())
		return
	}
	fileID := "mmw-" + uuid.NewString() + ".db"
	dest := filepath.Join(h.uploadDir, fileID)
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if _, err := out.Write(magic); err != nil {
		_ = out.Close()
		_ = os.Remove(dest)
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if _, err := io.Copy(out, io.LimitReader(file, maxLegacyDBBytes)); err != nil {
		_ = out.Close()
		_ = os.Remove(dest)
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dest)
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	preview, err := h.migrator.Preview(r.Context(), dest)
	if err != nil {
		_ = os.Remove(dest)
		writeBadRequest(w, err.Error())
		return
	}
	preview.FileID = fileID
	respondJSON(w, http.StatusOK, preview)
}

func (h *MigrateMMWHandler) previewDB(w http.ResponseWriter, r *http.Request) {
	if h.migrator == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("migration service not configured"))
		return
	}
	var req MigrationExecuteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	safePath, err := h.resolveDBPath(req.FileID, req.DBPath)
	if err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	preview, err := h.migrator.Preview(r.Context(), safePath)
	if err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	preview.FileID = req.FileID
	respondJSON(w, http.StatusOK, preview)
}

func (h *MigrateMMWHandler) executeMigration(w http.ResponseWriter, r *http.Request) {
	if h.migrator == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("migration service not configured"))
		return
	}
	var req MigrationExecuteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	safePath, err := h.resolveDBPath(req.FileID, req.DBPath)
	if err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	res, err := h.migrator.Execute(r.Context(), safePath, req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, res)
}

type scanCandidate struct {
	agenthub.ScannedInbound
	AlreadyManaged bool   `json:"already_managed"`
	ConflictReason string `json:"conflict_reason,omitempty"`
}

func (h *MigrateMMWHandler) scanRemoteInbounds(w http.ResponseWriter, r *http.Request) {
	if h.hub == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("agent hub not configured"))
		return
	}
	serverID, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var req struct {
		IncludeUsers bool `json:"include_users"`
		TimeoutSec   int  `json:"timeout_sec"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	timeout := 15 * time.Second
	if req.TimeoutSec > 0 && req.TimeoutSec <= 60 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	scanRes, err := h.hub.ScanXrayInbounds(r.Context(), serverID, req.IncludeUsers, timeout)
	if err != nil {
		if errors.Is(err, agenthub.ErrRoleForbidden) {
			writeError(w, http.StatusForbidden, err)
			return
		}
		writeError(w, http.StatusBadGateway, err)
		return
	}

	existingByTag := map[string]bool{}
	existingByPort := map[int]bool{}
	if h.inboundStore != nil {
		if list, err := h.inboundStore.ListInbounds(r.Context(), serverID); err == nil {
			for _, inb := range list {
				existingByTag[inb.Tag] = true
				existingByPort[inb.Port] = true
			}
		}
	}
	candidates := make([]scanCandidate, 0, len(scanRes.Inbounds))
	for _, s := range scanRes.Inbounds {
		c := scanCandidate{ScannedInbound: s}
		if existingByTag[s.Tag] {
			c.AlreadyManaged = true
			c.ConflictReason = "tag_exists"
		} else if existingByPort[s.Port] {
			c.ConflictReason = "port_in_use"
		}
		candidates = append(candidates, c)
	}
	respondJSON(w, http.StatusOK, map[string]any{"candidates": candidates})
}

func (h *MigrateMMWHandler) claimRemoteInbounds(w http.ResponseWriter, r *http.Request) {
	if h.inboundStore == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("inbound store not configured"))
		return
	}
	serverID, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var req struct {
		Inbounds []agenthub.ScannedInbound `json:"inbounds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	claimed := make([]xraywizard.InboundRecord, 0, len(req.Inbounds))
	for _, s := range req.Inbounds {
		if strings.TrimSpace(s.Tag) == "" || s.Port <= 0 || s.Port > 65535 {
			continue
		}
		transport := s.Transport
		if transport == "" {
			transport = "raw"
		}
		sec := s.Security
		if sec == "" {
			sec = "none"
		}
		listen := s.Listen
		if listen == "" {
			listen = "0.0.0.0"
		}
		rec := &xraywizard.InboundRecord{
			ServerID:          serverID,
			Tag:               strings.TrimSpace(s.Tag),
			Remark:            "Claimed: " + s.Tag,
			Protocol:          strings.ToLower(strings.TrimSpace(s.Protocol)),
			Transport:         strings.ToLower(strings.TrimSpace(transport)),
			Security:          strings.ToLower(strings.TrimSpace(sec)),
			Listen:            listen,
			Port:              s.Port,
			SettingsJSON:      "{}",
			StreamJSON:        "{}",
			SniffingJSON:      "{}",
			TrafficMultiplier: 1.0,
			IsClaimed:         true,
			Enabled:           true,
			Version:           1,
		}
		if err := h.inboundStore.CreateInbound(r.Context(), rec); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		claimed = append(claimed, *rec)
	}
	respondJSON(w, http.StatusOK, map[string]any{"claimed": claimed})
}
