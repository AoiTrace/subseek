package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/storage"
)

const (
	settingPhase3Extended    = "phase3_extended"
	settingPhase3DBRetention = "phase3_db_retention"
)

// ProtocolFilterSettings controls client protocol filtering during dynamic subscription generation.
type ProtocolFilterSettings struct {
	AllowSnellV6       bool `json:"allow_snell_v6"`
	AllowAnyTLSReality bool `json:"allow_anytls_reality"`
	AllowNaive         bool `json:"allow_naive"`
	AllowTailscale     bool `json:"allow_tailscale"`
	AllowEasyTier      bool `json:"allow_easytier"`
	AllowSurgeVLESS    bool `json:"allow_surge_vless"`
}

// FeatureSettings stores Phase 3 panel feature toggles.
type FeatureSettings struct {
	AppendMultiplierToNodeName bool   `json:"append_multiplier_to_node_name"`
	AppendTrafficToNodeName    bool   `json:"append_traffic_to_node_name"`
	EnableSubInfoNodes         bool   `json:"enable_sub_info_nodes"`
	EnableShortLink            bool   `json:"enable_short_link"`
	EnableMergeSubscription    bool   `json:"enable_merge_subscription"`
	EnableOverrideScripts      bool   `json:"enable_override_scripts"`
	AgentAutoUpgradeWindow     string `json:"agent_auto_upgrade_window"`
	SilentMode                 bool   `json:"silent_mode"`
	ProxyProviderEnabled       bool   `json:"proxy_provider_enabled"`
}

// UserDefaultSettings controls default menu visibility and quotas for non-admin users.
type UserDefaultSettings struct {
	VisibleMenus          []string `json:"visible_menus"`
	MaxTemplates          int      `json:"max_templates"`
	MaxCustomRules        int      `json:"max_custom_rules"`
	MaxSubscriptions      int      `json:"max_subscriptions"`
	MaxRoutedExits        int      `json:"max_routed_exits"`
	AllowCustomPackageSub bool     `json:"allow_custom_package_sub"`
}

// SecuritySettings stores Phase 3 security and IP whitelist toggles.
type SecuritySettings struct {
	LoginRateLimit             bool `json:"login_rate_limit"`
	SubBruteForceBan           bool `json:"sub_brute_force_ban"`
	BlockBrowserSub            bool `json:"block_browser_sub"`
	SubRateLimitPerMin         int  `json:"sub_rate_limit_per_min"`
	AllowPrivateForwardTargets bool `json:"allow_private_forward_targets"`
	IPWhitelistEnabled         bool `json:"ip_whitelist_enabled"`
	IPWhitelistTTLHours        int  `json:"ip_whitelist_ttl_hours"`
}

// SystemDomainSettings stores panel/subscription/agent domains and timezone metadata.
type SystemDomainSettings struct {
	MasterURL           string   `json:"master_url"`
	SubscriptionDomain  string   `json:"subscription_domain"`
	BackupMasterURLs    []string `json:"backup_master_urls"`
	AgentDomain         string   `json:"agent_domain"`
	DisablePublicAccess bool     `json:"disable_public_access"`
	Timezone            string   `json:"timezone"`
}

// ExtendedSystemSettings aggregates all Phase 3 extended system settings persisted in system_settings.
type ExtendedSystemSettings struct {
	ProtocolFilters     ProtocolFilterSettings `json:"protocol_filters"`
	Features            FeatureSettings        `json:"features"`
	UserDefaults        UserDefaultSettings    `json:"user_defaults"`
	Security            SecuritySettings       `json:"security"`
	DailyReportTemplate string                 `json:"daily_report_template"`
	SystemDomains       SystemDomainSettings   `json:"system_domains"`
}

// DatabaseRetentionSettings controls how many days of historical rows are kept during cleanup.
type DatabaseRetentionSettings struct {
	LedgerDailyDays    int `json:"ledger_daily_days"`
	TrafficRecordsDays int `json:"traffic_records_days"`
	IPHopsDays         int `json:"ip_hops_days"`
}

// DefaultExtendedSystemSettings returns sane defaults matching Phase 3 specifications.
func DefaultExtendedSystemSettings() ExtendedSystemSettings {
	return ExtendedSystemSettings{
		ProtocolFilters: ProtocolFilterSettings{
			AllowSnellV6:       true,
			AllowAnyTLSReality: true,
			AllowNaive:         false,
			AllowTailscale:     true,
			AllowEasyTier:      false,
			AllowSurgeVLESS:    true,
		},
		Features: FeatureSettings{
			AppendMultiplierToNodeName: true,
			AppendTrafficToNodeName:    false,
			EnableSubInfoNodes:         true,
			EnableShortLink:            true,
			EnableMergeSubscription:    true,
			EnableOverrideScripts:      true,
			AgentAutoUpgradeWindow:     "03:00-05:00",
			SilentMode:                 false,
			ProxyProviderEnabled:       true,
		},
		UserDefaults: UserDefaultSettings{
			VisibleMenus:          []string{"/", "/subscription", "/packages", "/my-forward", "/templates-v3", "/custom-rules", "/announcements"},
			MaxTemplates:          5,
			MaxCustomRules:        10,
			MaxSubscriptions:      10,
			MaxRoutedExits:        3,
			AllowCustomPackageSub: true,
		},
		Security: SecuritySettings{
			LoginRateLimit:             true,
			SubBruteForceBan:           true,
			BlockBrowserSub:            false,
			SubRateLimitPerMin:         60,
			AllowPrivateForwardTargets: false,
			IPWhitelistEnabled:         false,
			IPWhitelistTTLHours:        72,
		},
		DailyReportTemplate: "📊 **Subseek 每日流量日报**\n\n- 日期: `{{date}}`\n- 总流量: `{{total_bytes}}`\n- 活跃用户: `{{active_users}}`\n",
		SystemDomains: SystemDomainSettings{
			BackupMasterURLs: []string{},
			Timezone:         "Asia/Shanghai",
		},
	}
}

// DefaultDatabaseRetentionSettings returns default retention periods in days.
func DefaultDatabaseRetentionSettings() DatabaseRetentionSettings {
	return DatabaseRetentionSettings{
		LedgerDailyDays:    180,
		TrafficRecordsDays: 90,
		IPHopsDays:         30,
	}
}

func loadExtendedSystemSettings(ctx context.Context, repo *storage.TrafficRepository) ExtendedSystemSettings {
	cfg := DefaultExtendedSystemSettings()
	if repo == nil {
		return cfg
	}
	raw, err := repo.GetSystemSetting(ctx, settingPhase3Extended)
	if err != nil || strings.TrimSpace(raw) == "" {
		return cfg
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultExtendedSystemSettings()
	}
	if cfg.UserDefaults.VisibleMenus == nil {
		cfg.UserDefaults.VisibleMenus = []string{}
	}
	if cfg.SystemDomains.BackupMasterURLs == nil {
		cfg.SystemDomains.BackupMasterURLs = []string{}
	}
	if cfg.Security.IPWhitelistTTLHours <= 0 {
		cfg.Security.IPWhitelistTTLHours = 72
	}
	return cfg
}

func loadDBRetentionSettings(ctx context.Context, repo *storage.TrafficRepository) DatabaseRetentionSettings {
	cfg := DefaultDatabaseRetentionSettings()
	if repo == nil {
		return cfg
	}
	raw, err := repo.GetSystemSetting(ctx, settingPhase3DBRetention)
	if err != nil || strings.TrimSpace(raw) == "" {
		return cfg
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultDatabaseRetentionSettings()
	}
	if cfg.LedgerDailyDays < 1 {
		cfg.LedgerDailyDays = 180
	}
	if cfg.TrafficRecordsDays < 1 {
		cfg.TrafficRecordsDays = 90
	}
	if cfg.IPHopsDays < 1 {
		cfg.IPHopsDays = 30
	}
	return cfg
}

// RegisterPhase3SettingsRoutes mounts extended system settings, user menu policy,
// database stats, retention config, and cleanup endpoints onto mux.
func RegisterPhase3SettingsRoutes(
	mux *http.ServeMux,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	repo *storage.TrafficRepository,
	dbPath string,
) {
	if mux == nil || tokenStore == nil || userRepo == nil || repo == nil {
		panic("RegisterPhase3SettingsRoutes requires mux, tokenStore, userRepo, and repo")
	}

	mux.Handle("/api/admin/system-settings/extended", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			respondJSON(w, http.StatusOK, loadExtendedSystemSettings(r.Context(), repo))
		case http.MethodPut:
			var req ExtendedSystemSettings
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
				writeBadRequest(w, "invalid JSON payload")
				return
			}
			if req.UserDefaults.VisibleMenus == nil {
				req.UserDefaults.VisibleMenus = []string{}
			}
			if req.SystemDomains.BackupMasterURLs == nil {
				req.SystemDomains.BackupMasterURLs = []string{}
			}
			if req.Security.IPWhitelistTTLHours <= 0 {
				req.Security.IPWhitelistTTLHours = 72
			}
			raw, err := json.Marshal(req)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			if err := repo.SetSystemSetting(r.Context(), settingPhase3Extended, string(raw)); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			respondJSON(w, http.StatusOK, req)
		default:
			methodNotAllowed(w, http.MethodGet, http.MethodPut)
		}
	})))

	mux.Handle("/api/user/menu-policy", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		username := auth.UsernameFromContext(r.Context())
		if username == "" {
			auth.WriteUnauthorizedResponse(w)
			return
		}
		ext := loadExtendedSystemSettings(r.Context(), repo)
		role := storage.RoleUser
		if u, err := userRepo.GetUser(r.Context(), username); err == nil && u.Role != "" {
			role = u.Role
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"role":                     role,
			"visible_menus":            ext.UserDefaults.VisibleMenus,
			"max_templates":            ext.UserDefaults.MaxTemplates,
			"max_custom_rules":         ext.UserDefaults.MaxCustomRules,
			"max_subscriptions":        ext.UserDefaults.MaxSubscriptions,
			"max_routed_exits":         ext.UserDefaults.MaxRoutedExits,
			"allow_custom_package_sub": ext.UserDefaults.AllowCustomPackageSub,
			"quotas": map[string]any{
				"max_templates":     ext.UserDefaults.MaxTemplates,
				"max_custom_rules":  ext.UserDefaults.MaxCustomRules,
				"max_subscriptions": ext.UserDefaults.MaxSubscriptions,
				"max_routed_exits":  ext.UserDefaults.MaxRoutedExits,
			},
		})
	})))

	mux.Handle("/api/admin/system-settings/database-stats", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		stats, err := collectDatabaseStats(r.Context(), repo, dbPath)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		respondJSON(w, http.StatusOK, stats)
	})))

	mux.Handle("/api/admin/system-settings/database-retention", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			methodNotAllowed(w, http.MethodPut)
			return
		}
		var req DatabaseRetentionSettings
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		if req.LedgerDailyDays < 1 || req.TrafficRecordsDays < 1 || req.IPHopsDays < 1 {
			writeBadRequest(w, "retention days must be >= 1")
			return
		}
		raw, _ := json.Marshal(req)
		if err := repo.SetSystemSetting(r.Context(), settingPhase3DBRetention, string(raw)); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		respondJSON(w, http.StatusOK, req)
	})))

	mux.Handle("/api/admin/system-settings/database-cleanup", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		var req struct {
			LedgerDailyDays    int  `json:"ledger_daily_days"`
			TrafficRecordsDays int  `json:"traffic_records_days"`
			IPHopsDays         int  `json:"ip_hops_days"`
			CleanOrphans       *bool `json:"clean_orphans"`
			Checkpoint         *bool `json:"checkpoint"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req)
		ret := loadDBRetentionSettings(r.Context(), repo)
		if req.LedgerDailyDays > 0 {
			ret.LedgerDailyDays = req.LedgerDailyDays
		}
		if req.TrafficRecordsDays > 0 {
			ret.TrafficRecordsDays = req.TrafficRecordsDays
		}
		if req.IPHopsDays > 0 {
			ret.IPHopsDays = req.IPHopsDays
		}
		cleanOrphans := req.CleanOrphans == nil || *req.CleanOrphans
		doCheckpoint := req.Checkpoint == nil || *req.Checkpoint

		res := runDatabaseCleanup(r.Context(), repo.DB(), ret, cleanOrphans, doCheckpoint)
		respondJSON(w, http.StatusOK, res)
	})))
}

var coreStatTables = []string{
	"users", "servers", "xray_inbounds", "nodes", "packages", "user_packages",
	"package_node_settings", "redeem_codes", "subscribe_files",
	"traffic_records", "traffic_ledger_daily", "traffic_ledger_hourly", "traffic_ledger_ip_hops",
	"forward_chains", "forward_rules", "speed_limit_audits", "task_runs",
	"api_tokens", "system_settings",
}

func fileSizeBytes(path string) int64 {
	if strings.TrimSpace(path) == "" {
		return 0
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

func sqliteTableExists(ctx context.Context, db *sql.DB, table string) bool {
	if db == nil {
		return false
	}
	var name string
	err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name)
	return err == nil && name != ""
}

func sqliteColumnExists(ctx context.Context, db *sql.DB, table, col string) bool {
	if db == nil {
		return false
	}
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name, typ  string
			notNull    int
			dflt       sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &primaryKey); err == nil && strings.EqualFold(name, col) {
			return true
		}
	}
	return false
}

func collectDatabaseStats(ctx context.Context, repo *storage.TrafficRepository, dbPath string) (map[string]any, error) {
	db := repo.DB()
	resolvedPath := strings.TrimSpace(dbPath)
	if resolvedPath == "" && db != nil {
		rows, err := db.QueryContext(ctx, `PRAGMA database_list`)
		if err == nil {
			for rows.Next() {
				var seq int
				var name, file string
				if err := rows.Scan(&seq, &name, &file); err == nil && name == "main" && file != "" {
					resolvedPath = file
					break
				}
			}
			_ = rows.Close()
		}
	}

	var journalMode string
	var foreignKeys int
	if db != nil {
		_ = db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode)
		_ = db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys)
	}

	tableCounts := make(map[string]int64, len(coreStatTables))
	for _, tbl := range coreStatTables {
		if !sqliteTableExists(ctx, db, tbl) {
			continue
		}
		var cnt int64
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+tbl).Scan(&cnt); err == nil {
			tableCounts[tbl] = cnt
		}
	}

	mainBytes := fileSizeBytes(resolvedPath)
	walBytes := fileSizeBytes(resolvedPath + "-wal")
	shmBytes := fileSizeBytes(resolvedPath + "-shm")

	return map[string]any{
		"db_path":           resolvedPath,
		"db_size_bytes":     mainBytes,
		"wal_size_bytes":    walBytes,
		"shm_size_bytes":    shmBytes,
		"total_size_bytes":  mainBytes + walBytes + shmBytes,
		"journal_mode":      journalMode,
		"foreign_keys":      foreignKeys != 0,
		"table_counts":      tableCounts,
		"retention":         loadDBRetentionSettings(ctx, repo),
		"collected_at_unix": time.Now().UTC().Unix(),
	}, nil
}

func runDatabaseCleanup(ctx context.Context, db *sql.DB, ret DatabaseRetentionSettings, cleanOrphans, doCheckpoint bool) map[string]any {
	now := time.Now().UTC()
	var (
		deletedLedgerDaily int64
		deletedTrafficRec  int64
		deletedIPHops      int64
		deletedOrphans     int64
		checkpointStatus   string
	)
	if db == nil {
		return map[string]any{
			"deleted_ledger_daily":   0,
			"deleted_traffic_records": 0,
			"deleted_ip_hops":        0,
			"deleted_orphans":        0,
			"wal_checkpoint":         "skipped",
		}
	}

	dailyCutoff := now.AddDate(0, 0, -ret.LedgerDailyDays).Format("2006-01-02")
	ipCutoff := now.AddDate(0, 0, -ret.IPHopsDays).Format("2006-01-02")
	recCutoff := now.AddDate(0, 0, -ret.TrafficRecordsDays).Format("2006-01-02 15:04:05")

	if sqliteTableExists(ctx, db, "traffic_ledger_daily") {
		if res, err := db.ExecContext(ctx, `DELETE FROM traffic_ledger_daily WHERE ledger_date < ?`, dailyCutoff); err == nil {
			deletedLedgerDaily, _ = res.RowsAffected()
		}
	}
	if sqliteTableExists(ctx, db, "traffic_ledger_ip_hops") {
		if res, err := db.ExecContext(ctx, `DELETE FROM traffic_ledger_ip_hops WHERE ledger_date < ?`, ipCutoff); err == nil {
			deletedIPHops, _ = res.RowsAffected()
		}
	}
	if sqliteTableExists(ctx, db, "traffic_records") {
		col := ""
		switch {
		case sqliteColumnExists(ctx, db, "traffic_records", "recorded_at"):
			col = "recorded_at"
		case sqliteColumnExists(ctx, db, "traffic_records", "created_at"):
			col = "created_at"
		case sqliteColumnExists(ctx, db, "traffic_records", "timestamp"):
			col = "timestamp"
		}
		if col != "" {
			if res, err := db.ExecContext(ctx, `DELETE FROM traffic_records WHERE `+col+` < ?`, recCutoff); err == nil {
				deletedTrafficRec, _ = res.RowsAffected()
			}
		}
	}

	if cleanOrphans {
		hasInbounds := sqliteTableExists(ctx, db, "xray_inbounds")
		hasServers := sqliteTableExists(ctx, db, "servers")
		hasNodes := sqliteTableExists(ctx, db, "nodes")

		if sqliteTableExists(ctx, db, "traffic_ledger_daily") {
			if hasInbounds {
				if res, err := db.ExecContext(ctx, `
					DELETE FROM traffic_ledger_daily
					WHERE inbound_id > 0 AND inbound_id NOT IN (SELECT id FROM xray_inbounds)`); err == nil {
					n, _ := res.RowsAffected()
					deletedOrphans += n
				}
			}
			if hasServers {
				if res, err := db.ExecContext(ctx, `
					DELETE FROM traffic_ledger_daily
					WHERE server_id > 0 AND server_id NOT IN (SELECT id FROM servers)`); err == nil {
					n, _ := res.RowsAffected()
					deletedOrphans += n
				}
			}
		}
		if sqliteTableExists(ctx, db, "traffic_ledger_ip_hops") {
			if hasInbounds {
				if res, err := db.ExecContext(ctx, `
					DELETE FROM traffic_ledger_ip_hops
					WHERE inbound_id > 0 AND inbound_id NOT IN (SELECT id FROM xray_inbounds)`); err == nil {
					n, _ := res.RowsAffected()
					deletedOrphans += n
				}
			}
			if hasServers {
				if res, err := db.ExecContext(ctx, `
					DELETE FROM traffic_ledger_ip_hops
					WHERE server_id > 0 AND server_id NOT IN (SELECT id FROM servers)`); err == nil {
					n, _ := res.RowsAffected()
					deletedOrphans += n
				}
			}
		}
		if sqliteTableExists(ctx, db, "traffic_records") && hasNodes && sqliteColumnExists(ctx, db, "traffic_records", "node_id") {
			if res, err := db.ExecContext(ctx, `
				DELETE FROM traffic_records
				WHERE node_id > 0 AND node_id NOT IN (SELECT id FROM nodes)`); err == nil {
				n, _ := res.RowsAffected()
				deletedOrphans += n
			}
		}
	}

	if doCheckpoint {
		var busy, logFrames, checkpointed int
		if err := db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
			checkpointStatus = "error: " + err.Error()
		} else if busy != 0 {
			checkpointStatus = "busy"
		} else {
			checkpointStatus = "ok"
		}
	} else {
		checkpointStatus = "skipped"
	}

	return map[string]any{
		"deleted_ledger_daily":    deletedLedgerDaily,
		"deleted_traffic_records": deletedTrafficRec,
		"deleted_ip_hops":         deletedIPHops,
		"deleted_orphans":         deletedOrphans,
		"total_deleted":           deletedLedgerDaily + deletedTrafficRec + deletedIPHops + deletedOrphans,
		"wal_checkpoint":          checkpointStatus,
		"cleaned_at":              now.Format(time.RFC3339),
	}
}
