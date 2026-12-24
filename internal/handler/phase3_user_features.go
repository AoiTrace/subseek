package handler

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/mcp"
	"github.com/AoiTrace/subseek/internal/storage"
)

const phase3UserFeatureSchemaSQL = `
CREATE TABLE IF NOT EXISTS client_ip_whitelist (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    username   TEXT NOT NULL,
    ip         TEXT NOT NULL,
    note       TEXT NOT NULL DEFAULT '',
    expires_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(username, ip)
);
CREATE INDEX IF NOT EXISTS idx_ip_whitelist_user ON client_ip_whitelist(username);

CREATE TABLE IF NOT EXISTS client_ip_whitelist_tokens (
    username     TEXT PRIMARY KEY,
    token_hash   TEXT NOT NULL UNIQUE,
    token_prefix TEXT NOT NULL DEFAULT '',
    created_at   DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS qr_login_tokens (
    token_hash  TEXT PRIMARY KEY,
    username    TEXT NOT NULL,
    expires_at  DATETIME NOT NULL,
    consumed_at DATETIME,
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_qr_login_exp ON qr_login_tokens(expires_at);
`

// EnsurePhase3UserFeatureSchema creates IP whitelist and one-time QR login tables idempotently.
func EnsurePhase3UserFeatureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("phase3 user feature schema: nil db")
	}
	_, err := db.ExecContext(ctx, phase3UserFeatureSchemaSQL)
	return err
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// rejectByClientIPWhitelist checks the client's IP against client_ip_whitelist when
// security.ip_whitelist_enabled is true. Returns true if the request was rejected.
func rejectByClientIPWhitelist(w http.ResponseWriter, r *http.Request, repo *storage.TrafficRepository, username string) bool {
	if repo == nil || repo.DB() == nil || strings.TrimSpace(username) == "" {
		return false
	}
	ext := loadExtendedSystemSettings(r.Context(), repo)
	if !ext.Security.IPWhitelistEnabled {
		return false
	}
	ip := strings.TrimSpace(GetClientIP(r))
	if IsLocalOrPrivateIP(ip) {
		return false
	}
	db := repo.DB()
	if !sqliteTableExists(r.Context(), db, "client_ip_whitelist") {
		writeError(w, http.StatusForbidden, errors.New("client IP not in whitelist"))
		return true
	}
	nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	var id int64
	err := db.QueryRowContext(r.Context(), `
		SELECT id FROM client_ip_whitelist
		WHERE username = ? AND ip = ? AND (expires_at IS NULL OR expires_at > ?)
		LIMIT 1`, username, ip, nowStr).Scan(&id)
	if err != nil {
		writeError(w, http.StatusForbidden, errors.New("client IP not in whitelist"))
		return true
	}
	return false
}

// RegisterPhase3UserFeatureRoutes mounts user overview, cycle repair, client dynamic IP whitelist,
// one-time QR login, and owner-isolated scoped API tokens with MCP onboarding prompt.
func RegisterPhase3UserFeatureRoutes(
	mux *http.ServeMux,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	repo *storage.TrafficRepository,
	billingSvc *billing.Service,
	mcpSvc *mcp.Service,
	hub *agenthub.Hub,
) {
	if mux == nil || tokenStore == nil || userRepo == nil || repo == nil {
		panic("RegisterPhase3UserFeatureRoutes requires mux, tokenStore, userRepo, and repo")
	}
	if repo.DB() != nil {
		_ = EnsurePhase3UserFeatureSchema(context.Background(), repo.DB())
	}

	// Admin user overview
	mux.Handle("/api/admin/users/overview", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		handleAdminUsersOverview(w, r, repo, billingSvc, hub)
	})))

	// Admin reset user's subscription token (Go 1.22 pattern beats /api/admin/users/ prefix).
	mux.Handle("POST /api/admin/users/{username}/reset-token", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username := strings.TrimSpace(r.PathValue("username"))
		if username == "" {
			writeBadRequest(w, "username is required")
			return
		}
		if _, err := repo.GetUser(r.Context(), username); err != nil {
			if errors.Is(err, storage.ErrUserNotFound) {
				writeError(w, http.StatusNotFound, errors.New("user not found"))
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		tok, err := repo.ResetUserToken(r.Context(), username)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		shortCode, _ := repo.GetEffectiveUserShortCode(r.Context(), username)
		if m := GetSilentModeManager(); m != nil {
			m.InvalidateShortLinkCache()
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"token":           tok,
			"user_short_code": shortCode,
		})
	})))

	// Admin fix missing/stale package cycles
	mux.Handle("/api/admin/users/fix-cycles", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		if billingSvc == nil {
			respondJSON(w, http.StatusOK, map[string]any{"fixed": 0})
			return
		}
		fixed, err := billingSvc.FixAllUserPackageCycles(r.Context())
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"fixed": fixed})
	})))

	// User dynamic IP whitelist management
	mux.Handle("/api/user/ip-whitelist", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleUserIPWhitelist(w, r, repo)
	})))
	// Public direct IP whitelist add endpoint (SHA-256 + constant-time compare)
	mux.HandleFunc("/api/public/ip-whitelist/", func(w http.ResponseWriter, r *http.Request) {
		handlePublicIPWhitelistAdd(w, r, repo)
	})

	// One-time QR login token generation & redemption
	mux.Handle("/api/user/qr-login", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleQRLoginIssue(w, r, repo)
	})))
	mux.HandleFunc("/api/login/qr", func(w http.ResponseWriter, r *http.Request) {
		handleQRLoginExchange(w, r, tokenStore, repo)
	})

	// User-scoped API tokens + MCP prompt
	userAPITokensHandler := auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleUserAPITokens(w, r, userRepo, mcpSvc)
	}))
	mux.Handle("/api/user/api-tokens", userAPITokensHandler)
	mux.Handle("/api/user/api-tokens/", userAPITokensHandler)
}

func handleAdminUsersOverview(w http.ResponseWriter, r *http.Request, repo *storage.TrafficRepository, billingSvc *billing.Service, hub *agenthub.Hub) {
	ctx := r.Context()
	db := repo.DB()
	users, err := repo.ListUsers(ctx, 2000)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	// Telegram bindings (optional table)
	tgByUser := make(map[string]string)
	if sqliteTableExists(ctx, db, "tgbot_bindings") {
		rows, err := db.QueryContext(ctx, `SELECT username, COALESCE(tg_username, '') FROM tgbot_bindings`)
		if err == nil {
			for rows.Next() {
				var un, tg string
				if err := rows.Scan(&un, &tg); err == nil {
					tgByUser[un] = tg
				}
			}
			_ = rows.Close()
		}
	}

	// Batch prefetch user short codes and subscription fetch states (avoid N+1).
	type userShortCodes struct {
		random string
		custom string
	}
	shortCodesByUser := make(map[string]userShortCodes, len(users))
	if sqliteTableExists(ctx, db, "user_tokens") {
		rows, err := db.QueryContext(ctx, `SELECT username, COALESCE(user_short_code, ''), COALESCE(custom_user_short_code, '') FROM user_tokens`)
		if err == nil {
			for rows.Next() {
				var un, rc, cc string
				if err := rows.Scan(&un, &rc, &cc); err == nil {
					shortCodesByUser[un] = userShortCodes{random: rc, custom: cc}
				}
			}
			_ = rows.Close()
		}
	}
	subFetchMap, _ := repo.ListUserSubscriptionFetch(ctx)
	subFetchNow := subscriptionFetchNow()

	// User packages + package definitions
	pkgMap := make(map[int64]billing.Package)
	upsByUser := make(map[string][]billing.UserPackage)
	if billingSvc != nil {
		if pkgs, err := billingSvc.ListPackages(ctx, true); err == nil {
			for _, p := range pkgs {
				pkgMap[p.ID] = p
			}
		}
		if ups, err := billingSvc.ListUserPackages(ctx, ""); err == nil {
			for _, up := range ups {
				upsByUser[up.Username] = append(upsByUser[up.Username], up)
			}
		}
	}

	// Live speed & online IPs from agenthub.Hub
	type liveUserStats struct {
		upBPS   int64
		downBPS int64
		ipSet   map[string]struct{}
	}
	liveByEmail := make(map[string]*liveUserStats)
	if hub != nil && sqliteTableExists(ctx, db, "servers") {
		rows, err := db.QueryContext(ctx, `SELECT id FROM servers`)
		if err == nil {
			for rows.Next() {
				var srvID int64
				if err := rows.Scan(&srvID); err != nil {
					continue
				}
				snap, ok := hub.GetLiveSnapshot(srvID)
				if !ok {
					continue
				}
				for email, u := range snap.OnlineUsers {
					st, exists := liveByEmail[email]
					if !exists {
						st = &liveUserStats{ipSet: make(map[string]struct{})}
						liveByEmail[email] = st
					}
					st.upBPS += u.PeakUpBps
					st.downBPS += u.PeakDownBps
					for _, ip := range u.OnlineIPs {
						if strings.TrimSpace(ip) != "" {
							st.ipSet[ip] = struct{}{}
						}
					}
				}
			}
			_ = rows.Close()
		}
	}

	items := make([]map[string]any, 0, len(users))
	for _, u := range users {
		tgUsername, tgBound := tgByUser[u.Username]
		ups := upsByUser[u.Username]
		var (
			totalBilled       int64
			totalQuota        int64
			hasUnlimited      bool
			nearestExpire     *time.Time
			liveUpBPS         int64
			liveDownBPS       int64
			activePkgCount    int
			primaryPkgName    string
			fallbackPkgName   string
			onlineIPSet       = make(map[string]struct{})
		)
		pkgSummaries := make([]map[string]any, 0, len(ups))
		for _, up := range ups {
			pkg := pkgMap[up.PackageID]
			effLimit := billing.EffectiveTrafficLimit(up.TrafficLimitBytes, pkg.TrafficLimitBytes)
			totalBilled += up.TrafficBilled
			if effLimit <= 0 {
				hasUnlimited = true
			} else {
				totalQuota += effLimit
			}
			pkgLabel := strings.TrimSpace(up.PackageName)
			if pkgLabel == "" {
				pkgLabel = strings.TrimSpace(pkg.Name)
			}
			if pkgLabel == "" {
				pkgLabel = strings.TrimSpace(up.Label)
			}
			if fallbackPkgName == "" && pkgLabel != "" {
				fallbackPkgName = pkgLabel
			}
			if up.Status == billing.StatusActive {
				activePkgCount++
				if primaryPkgName == "" && pkgLabel != "" {
					primaryPkgName = pkgLabel
				}
			}
			if up.ExpiresAt != nil && (nearestExpire == nil || up.ExpiresAt.Before(*nearestExpire)) {
				t := *up.ExpiresAt
				nearestExpire = &t
			}
			if st, ok := liveByEmail[up.CredentialEmail]; ok {
				liveUpBPS += st.upBPS
				liveDownBPS += st.downBPS
				for ip := range st.ipSet {
					onlineIPSet[ip] = struct{}{}
				}
			}
			pkgSummaries = append(pkgSummaries, map[string]any{
				"id":                    up.ID,
				"package_id":            up.PackageID,
				"package_name":          pkgLabel,
				"label":                 up.Label,
				"status":                up.Status,
				"traffic_billed":        up.TrafficBilled,
				"effective_limit_bytes": effLimit,
				"expires_at":            up.ExpiresAt,
				"cycle_reset_at":        up.CycleResetAt,
				"sub_short_code":        up.SubShortCode,
				"speed_override_mbps":   up.SpeedOverrideMbps,
				"device_override":       up.DeviceOverride,
				"online_ip_override":    up.OnlineIPOverride,
			})
		}
		if primaryPkgName == "" {
			primaryPkgName = fallbackPkgName
		}
		if hasUnlimited {
			totalQuota = 0
		}
		usageRatio := 0.0
		if totalQuota > 0 {
			usageRatio = float64(totalBilled) / float64(totalQuota)
		}
		var nearestExpStr any
		if nearestExpire != nil {
			nearestExpStr = nearestExpire.UTC().Format(time.RFC3339)
		}
		sc := shortCodesByUser[u.Username]
		effectiveShortCode := sc.custom
		if effectiveShortCode == "" {
			effectiveShortCode = sc.random
		}
		subFetchState := storage.SubscriptionFetchOn
		var subFetchUntil int64
		if st, ok := subFetchMap[u.Username]; ok {
			st = st.Effective(subFetchNow)
			subFetchState = st.State
			subFetchUntil = st.Until
		}
		items = append(items, map[string]any{
			"username":                 u.Username,
			"email":                    u.Email,
			"nickname":                 u.Nickname,
			"role":                     u.Role,
			"is_active":                u.IsActive,
			"remark":                   u.Remark,
			"telegram_bound":           tgBound,
			"telegram_username":        tgUsername,
			"user_short_code":          effectiveShortCode,
			"custom_user_short_code":   sc.custom,
			"subscription_fetch":       subFetchState,
			"subscription_fetch_until": subFetchUntil,
			"packages":                 pkgSummaries,
			"package_count":            len(ups),
			"active_package_count":     activePkgCount,
			"primary_package_name":     primaryPkgName,
			"total_billed_bytes":       totalBilled,
			"traffic_used_bytes":       totalBilled,
			"total_quota_bytes":        totalQuota,
			"traffic_limit_bytes":      totalQuota,
			"usage_ratio":              usageRatio,
			"traffic_ratio":            usageRatio,
			"nearest_expires_at":       nearestExpStr,
			"realtime_up_bps":          liveUpBPS,
			"live_up_bps":              liveUpBPS,
			"realtime_down_bps":        liveDownBPS,
			"live_down_bps":            liveDownBPS,
			"online_ip_count":          len(onlineIPSet),
		})
	}
	respondJSON(w, http.StatusOK, map[string]any{"users": items, "total": len(items)})
}

func handleUserIPWhitelist(w http.ResponseWriter, r *http.Request, repo *storage.TrafficRepository) {
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	db := repo.DB()
	if err := EnsurePhase3UserFeatureSchema(r.Context(), db); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rows, err := db.QueryContext(r.Context(), `
			SELECT id, ip, note, expires_at, created_at
			FROM client_ip_whitelist
			WHERE username = ?
			ORDER BY id DESC`, username)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		defer rows.Close()
		entries := make([]map[string]any, 0)
		for rows.Next() {
			var (
				id         int64
				ip, note   string
				expRaw     sql.NullString
				createdRaw string
			)
			if err := rows.Scan(&id, &ip, &note, &expRaw, &createdRaw); err != nil {
				continue
			}
			var exp any
			if expRaw.Valid && expRaw.String != "" {
				exp = expRaw.String
			}
			entries = append(entries, map[string]any{
				"id":         id,
				"ip":         ip,
				"note":       note,
				"expires_at": exp,
				"created_at": createdRaw,
			})
		}
		var prefix string
		hasToken := db.QueryRowContext(r.Context(), `SELECT token_prefix FROM client_ip_whitelist_tokens WHERE username = ?`, username).Scan(&prefix) == nil
		ext := loadExtendedSystemSettings(r.Context(), repo)
		respondJSON(w, http.StatusOK, map[string]any{
			"enabled":       ext.Security.IPWhitelistEnabled,
			"ttl_hours":     ext.Security.IPWhitelistTTLHours,
			"entries":       entries,
			"has_add_token": hasToken,
			"token_prefix":  prefix,
		})

	case http.MethodPost:
		var req struct {
			Action   string `json:"action"`
			IP       string `json:"ip"`
			Note     string `json:"note"`
			TTLHours int    `json:"ttl_hours"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		if strings.EqualFold(req.Action, "rotate_token") || strings.EqualFold(req.Action, "issue_token") {
			raw, err := randomHexToken(24)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			hash := sha256Hex(raw)
			prefix := raw[:8]
			if _, err := db.ExecContext(r.Context(), `
				INSERT INTO client_ip_whitelist_tokens (username, token_hash, token_prefix, created_at)
				VALUES (?, ?, ?, ?)
				ON CONFLICT(username) DO UPDATE SET
					token_hash = excluded.token_hash,
					token_prefix = excluded.token_prefix,
					created_at = excluded.created_at`,
				username, hash, prefix, time.Now().UTC().Format("2006-01-02 15:04:05")); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			scheme := requestScheme(r)
			addURL := fmt.Sprintf("%s://%s/api/public/ip-whitelist/%s", scheme, r.Host, raw)
			respondJSON(w, http.StatusOK, map[string]any{
				"token":        raw,
				"token_prefix": prefix,
				"add_url":      addURL,
			})
			return
		}

		ipStr := strings.TrimSpace(req.IP)
		if ipStr == "" {
			ipStr = strings.TrimSpace(GetClientIP(r))
		}
		if net.ParseIP(ipStr) == nil {
			writeBadRequest(w, "invalid IP address")
			return
		}
		ttlHours := req.TTLHours
		if ttlHours <= 0 {
			ext := loadExtendedSystemSettings(r.Context(), repo)
			ttlHours = ext.Security.IPWhitelistTTLHours
			if ttlHours <= 0 {
				ttlHours = 72
			}
		}
		exp := time.Now().UTC().Add(time.Duration(ttlHours) * time.Hour)
		if _, err := db.ExecContext(r.Context(), `
			INSERT INTO client_ip_whitelist (username, ip, note, expires_at, created_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(username, ip) DO UPDATE SET
				note = excluded.note,
				expires_at = excluded.expires_at`,
			username, ipStr, strings.TrimSpace(req.Note),
			exp.Format("2006-01-02 15:04:05"),
			time.Now().UTC().Format("2006-01-02 15:04:05")); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"ip":         ipStr,
			"expires_at": exp.Format(time.RFC3339),
		})

	case http.MethodDelete:
		idStr := strings.TrimSpace(r.URL.Query().Get("id"))
		ipStr := strings.TrimSpace(r.URL.Query().Get("ip"))
		if idStr == "" && ipStr == "" {
			var body struct {
				ID int64  `json:"id"`
				IP string `json:"ip"`
			}
			_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body)
			if body.ID > 0 {
				idStr = strconv.FormatInt(body.ID, 10)
			}
			ipStr = strings.TrimSpace(body.IP)
		}
		var (
			res sql.Result
			err error
		)
		if idStr != "" {
			id, perr := strconv.ParseInt(idStr, 10, 64)
			if perr != nil || id <= 0 {
				writeBadRequest(w, "invalid id")
				return
			}
			res, err = db.ExecContext(r.Context(), `DELETE FROM client_ip_whitelist WHERE id = ? AND username = ?`, id, username)
		} else if ipStr != "" {
			res, err = db.ExecContext(r.Context(), `DELETE FROM client_ip_whitelist WHERE ip = ? AND username = ?`, ipStr, username)
		} else {
			writeBadRequest(w, "id or ip is required")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		deleted, _ := res.RowsAffected()
		respondJSON(w, http.StatusOK, map[string]any{"deleted": deleted > 0})

	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost, http.MethodDelete)
	}
}

func handlePublicIPWhitelistAdd(w http.ResponseWriter, r *http.Request, repo *storage.TrafficRepository) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	rawToken := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/public/ip-whitelist/"))
	rawToken = strings.Trim(rawToken, "/")
	if rawToken == "" || strings.Contains(rawToken, "/") {
		writeError(w, http.StatusNotFound, errors.New("invalid whitelist token"))
		return
	}
	db := repo.DB()
	if err := EnsurePhase3UserFeatureSchema(r.Context(), db); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	wantHash := sha256Hex(rawToken)
	var (
		username   string
		storedHash string
	)
	err := db.QueryRowContext(r.Context(), `
		SELECT username, token_hash FROM client_ip_whitelist_tokens WHERE token_hash = ? LIMIT 1`, wantHash).
		Scan(&username, &storedHash)
	if err != nil || len(storedHash) != len(wantHash) || subtle.ConstantTimeCompare([]byte(wantHash), []byte(storedHash)) != 1 {
		writeError(w, http.StatusForbidden, errors.New("invalid whitelist token"))
		return
	}

	clientIP := strings.TrimSpace(GetClientIP(r))
	if net.ParseIP(clientIP) == nil {
		writeBadRequest(w, "unable to determine client IP")
		return
	}
	ext := loadExtendedSystemSettings(r.Context(), repo)
	ttlHours := ext.Security.IPWhitelistTTLHours
	if ttlHours <= 0 {
		ttlHours = 72
	}
	now := time.Now().UTC()
	exp := now.Add(time.Duration(ttlHours) * time.Hour)
	if _, err := db.ExecContext(r.Context(), `
		INSERT INTO client_ip_whitelist (username, ip, note, expires_at, created_at)
		VALUES (?, ?, 'direct-link', ?, ?)
		ON CONFLICT(username, ip) DO UPDATE SET
			note = 'direct-link',
			expires_at = excluded.expires_at`,
		username, clientIP, exp.Format("2006-01-02 15:04:05"), now.Format("2006-01-02 15:04:05")); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"username":   username,
		"ip":         clientIP,
		"expires_at": exp.Format(time.RFC3339),
	})
}

func handleQRLoginIssue(w http.ResponseWriter, r *http.Request, repo *storage.TrafficRepository) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	db := repo.DB()
	if err := EnsurePhase3UserFeatureSchema(r.Context(), db); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	raw, err := randomHexToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	hash := sha256Hex(raw)
	now := time.Now().UTC()
	exp := now.Add(5 * time.Minute)
	if _, err := db.ExecContext(r.Context(), `
		INSERT INTO qr_login_tokens (token_hash, username, expires_at, created_at)
		VALUES (?, ?, ?, ?)`,
		hash, username, exp.Format("2006-01-02 15:04:05"), now.Format("2006-01-02 15:04:05")); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	serverURL := requestScheme(r) + "://" + r.Host
	loginURL := fmt.Sprintf("%s/login?qr_token=%s", serverURL, url.QueryEscape(raw))
	deepLink := fmt.Sprintf("subseek://login?server=%s&token=%s", url.QueryEscape(serverURL), url.QueryEscape(raw))
	respondJSON(w, http.StatusOK, map[string]any{
		"token":      raw,
		"qr_token":   raw,
		"login_url":  loginURL,
		"expires_at": exp.Format(time.RFC3339),
		"deep_link":  deepLink,
	})
}

func handleQRLoginExchange(w http.ResponseWriter, r *http.Request, tokenStore *auth.TokenStore, repo *storage.TrafficRepository) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	var req struct {
		Token      string `json:"token"`
		QRToken    string `json:"qr_token"`
		RememberMe bool   `json:"remember_me"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeBadRequest(w, "invalid JSON payload")
		return
	}
	rawToken := strings.TrimSpace(req.Token)
	if rawToken == "" {
		rawToken = strings.TrimSpace(req.QRToken)
	}
	if rawToken == "" {
		writeBadRequest(w, "token is required")
		return
	}
	db := repo.DB()
	if err := EnsurePhase3UserFeatureSchema(r.Context(), db); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	wantHash := sha256Hex(rawToken)
	now := time.Now().UTC()
	nowStr := now.Format("2006-01-02 15:04:05")

	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var (
		storedHash string
		username   string
		expRaw     string
		consumed   sql.NullString
	)
	err = tx.QueryRowContext(r.Context(), `
		SELECT token_hash, username, expires_at, consumed_at
		FROM qr_login_tokens WHERE token_hash = ?`, wantHash).
		Scan(&storedHash, &username, &expRaw, &consumed)
	if err != nil || len(storedHash) != len(wantHash) || subtle.ConstantTimeCompare([]byte(wantHash), []byte(storedHash)) != 1 {
		writeError(w, http.StatusUnauthorized, errors.New("invalid or expired QR login token"))
		return
	}
	if consumed.Valid && consumed.String != "" {
		writeError(w, http.StatusUnauthorized, errors.New("QR login token already used"))
		return
	}
	expTime, perr := time.Parse("2006-01-02 15:04:05", expRaw)
	if perr != nil {
		expTime, perr = time.Parse(time.RFC3339, expRaw)
	}
	if perr != nil || !expTime.UTC().After(now) {
		writeError(w, http.StatusUnauthorized, errors.New("QR login token expired"))
		return
	}
	res, err := tx.ExecContext(r.Context(), `
		UPDATE qr_login_tokens SET consumed_at = ?
		WHERE token_hash = ? AND consumed_at IS NULL`, nowStr, storedHash)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		writeError(w, http.StatusUnauthorized, errors.New("QR login token already used"))
		return
	}
	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	user, err := repo.GetUser(r.Context(), username)
	if err != nil {
		writeError(w, http.StatusUnauthorized, errors.New("user not found"))
		return
	}
	if !user.IsActive {
		writeError(w, http.StatusForbidden, errors.New("user account is disabled"))
		return
	}
	issueLoginSession(w, r, tokenStore, repo, user, req.RememberMe)
}

func buildMCPPrompt(endpoint, rawToken string, scopes []string) string {
	tokenPlaceholder := rawToken
	if tokenPlaceholder == "" {
		tokenPlaceholder = "ssk_<YOUR_TOKEN>"
	}
	return fmt.Sprintf(
		"请连接到 Subseek MCP 服务器：%s\n认证方式：HTTP Header `Authorization: Bearer %s`\n已授权 Scope：%s\n连接成功后请先调用 tools/list 确认可用工具，再协助查询我的套餐流量与节点状态。",
		endpoint, tokenPlaceholder, strings.Join(scopes, ", "),
	)
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return "https"
	}
	return "http"
}

func handleUserAPITokens(w http.ResponseWriter, r *http.Request, userRepo auth.UserRepository, mcpSvc *mcp.Service) {
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	if mcpSvc == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("MCP service is not configured"))
		return
	}

	isAdmin := false
	if u, err := userRepo.GetUser(r.Context(), username); err == nil && u.Role == storage.RoleAdmin {
		isAdmin = true
	}
	endpoint := fmt.Sprintf("%s://%s/mcp", requestScheme(r), r.Host)

	switch r.Method {
	case http.MethodGet:
		tokens, err := mcpSvc.ListTokensByOwner(r.Context(), username)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		allowedScopes := mcp.UserSafeReadOnlyScopes
		if isAdmin {
			allowedScopes = make([]string, 0, len(mcp.AllScopes))
			for _, s := range mcp.AllScopes {
				allowedScopes = append(allowedScopes, s.Scope)
			}
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"tokens":         tokens,
			"allowed_scopes": allowedScopes,
			"mcp_endpoint":   endpoint,
			"mcp_prompt":     buildMCPPrompt(endpoint, "", allowedScopes),
		})

	case http.MethodPost:
		var req mcp.CreateTokenRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		if len(req.Scopes) == 0 {
			writeBadRequest(w, "at least one scope is required")
			return
		}
		if !isAdmin {
			for _, sc := range req.Scopes {
				sc = strings.TrimSpace(sc)
				if !mcp.IsUserSafeScope(sc) {
					writeError(w, http.StatusForbidden, fmt.Errorf("forbidden scope for regular user: %s", sc))
					return
				}
			}
		}
		req.OwnerUsername = username
		req.CreatedBy = username
		res, err := mcpSvc.CreateToken(r.Context(), req)
		if err != nil {
			if errors.Is(err, mcp.ErrInvalidScope) || errors.Is(err, mcp.ErrInvalidIP) {
				writeBadRequest(w, err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		respondJSON(w, http.StatusCreated, map[string]any{
			"token":        res.Token,
			"raw_token":    res.RawToken,
			"mcp_endpoint": endpoint,
			"mcp_prompt":   buildMCPPrompt(endpoint, res.RawToken, res.Token.Scopes),
		})

	case http.MethodDelete:
		tail := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/user/api-tokens/"), "/")
		if tail == "" {
			tail = strings.TrimSpace(r.URL.Query().Get("id"))
		}
		id, err := strconv.ParseInt(tail, 10, 64)
		if err != nil || id <= 0 {
			writeBadRequest(w, "invalid token id")
			return
		}
		tok, err := mcpSvc.GetToken(r.Context(), id)
		if err != nil {
			if errors.Is(err, mcp.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if tok.OwnerUsername != username {
			writeError(w, http.StatusForbidden, errors.New("forbidden"))
			return
		}
		if err := mcpSvc.DeleteToken(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})

	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost, http.MethodDelete)
	}
}
