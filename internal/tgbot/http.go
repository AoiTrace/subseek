package tgbot

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/AoiTrace/subseek/internal/auth"
)

// RegisterRoutes mounts public webhook, Mini App (/api/tg-app/*), authenticated user,
// and admin management endpoints for the Telegram Bot & Announcement Center.
func (s *Service) RegisterRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository) {
	if mux == nil || tokenStore == nil || userRepo == nil {
		panic("tgbot.RegisterRoutes requires mux, tokenStore, and userRepo")
	}

	// 1. Telegram Bot webhook (verified via SHA-256 + subtle.ConstantTimeCompare).
	mux.HandleFunc("/api/public/tg/webhook", s.handleWebhook)

	// 2. Telegram Mini App endpoints (auth via initData HMAC -> session token OR panel token).
	mux.HandleFunc("/api/tg-app/auth", s.handleMiniAppAuth)
	mux.HandleFunc("/api/tg-app/bind", s.handleMiniAppBind)
	mux.Handle("/api/tg-app/dashboard", s.requireMiniAppOrPanelUser(tokenStore, http.HandlerFunc(s.handleMiniAppDashboard)))
	mux.Handle("/api/tg-app/redeem", s.requireMiniAppOrPanelUser(tokenStore, http.HandlerFunc(s.handleMiniAppRedeem)))
	mux.Handle("/api/tg-app/renewals", s.requireMiniAppOrPanelUser(tokenStore, http.HandlerFunc(s.handleUserRenewals)))
	mux.Handle("/api/tg-app/announcements", s.requireMiniAppOrPanelUser(tokenStore, http.HandlerFunc(s.handleUserAnnouncements)))

	// 3. Authenticated panel user endpoints.
	mux.Handle("/api/user/announcements", auth.RequireToken(tokenStore, http.HandlerFunc(s.handleUserAnnouncements)))
	mux.Handle("/api/user/tg-binding", auth.RequireToken(tokenStore, http.HandlerFunc(s.handleUserTGBinding)))
	mux.Handle("/api/user/tg-binding/token", auth.RequireToken(tokenStore, http.HandlerFunc(s.handleUserCreateBindToken)))
	mux.Handle("/api/user/renewals", auth.RequireToken(tokenStore, http.HandlerFunc(s.handleUserRenewals)))

	// 4. Admin endpoints.
	mux.Handle("/api/admin/tgbot/config", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminConfig)))
	mux.Handle("/api/admin/tgbot/status", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminStatus)))
	mux.Handle("/api/admin/tgbot/test", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminTest)))
	mux.Handle("/api/admin/tgbot/reminders/run", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminRunReminders)))
	mux.Handle("/api/admin/tgbot/reminders", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminListReminders)))
	mux.Handle("/api/admin/tgbot/bindings", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminListBindings)))
	mux.Handle("/api/admin/tgbot/renewals", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminListRenewals)))
	mux.Handle("/api/admin/tgbot/renewals/", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminRenewalAction)))
	mux.Handle("/api/admin/announcements", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminAnnouncements)))
	mux.Handle("/api/admin/announcements/", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleAdminAnnouncementItem)))
}

func (s *Service) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	secretHash, err := s.loadWebhookSecretHash(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	provided := r.Header.Get("X-Telegram-Bot-Api-Secret-Token")
	if !VerifyWebhookSecret(provided, secretHash) {
		writeJSONError(w, http.StatusUnauthorized, errors.New("invalid webhook secret"))
		return
	}

	var upd Update
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&upd); err != nil {
		writeJSONError(w, http.StatusBadRequest, errors.New("invalid update payload"))
		return
	}
	if err := s.ProcessUpdate(r.Context(), upd); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleMiniAppAuth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	var req struct {
		InitData string `json:"init_data"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, errors.New("invalid JSON payload"))
		return
	}
	_, token, err := s.loadConfigWithToken(r.Context())
	if err != nil || token == "" {
		writeJSONError(w, http.StatusServiceUnavailable, ErrBotDisabled)
		return
	}
	verified, err := VerifyWebAppInitData(req.InitData, token, s.now(), s.initDataMaxAge)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, err)
		return
	}
	binding, bErr := s.GetBindingByTGUserID(r.Context(), verified.User.ID)
	if errors.Is(bErr, ErrNotBound) {
		writeJSON(w, http.StatusOK, map[string]any{
			"bound":              false,
			"init_data_verified": true,
			"tg_user":            verified.User,
			"start_param":        verified.Start,
		})
		return
	}
	if bErr != nil {
		writeJSONError(w, http.StatusInternalServerError, bErr)
		return
	}
	sessToken, exp, err := s.IssueMiniAppSession(r.Context(), binding.Username, verified.User.ID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bound":              true,
		"init_data_verified": true,
		"token":              sessToken,
		"expires_at":         exp,
		"username":           binding.Username,
		"tg_user":            verified.User,
		"start_param":        verified.Start,
	})
}

func (s *Service) handleMiniAppBind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	var req struct {
		InitData  string `json:"init_data"`
		BindToken string `json:"bind_token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, errors.New("invalid JSON payload"))
		return
	}
	_, token, err := s.loadConfigWithToken(r.Context())
	if err != nil || token == "" {
		writeJSONError(w, http.StatusServiceUnavailable, ErrBotDisabled)
		return
	}
	verified, err := VerifyWebAppInitData(req.InitData, token, s.now(), s.initDataMaxAge)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, err)
		return
	}
	binding, err := s.ConsumeBindToken(r.Context(), req.BindToken, verified.User.ID, verified.User.Username, verified.User.FirstName)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	sessToken, exp, err := s.IssueMiniAppSession(r.Context(), binding.Username, verified.User.ID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bound":      true,
		"token":      sessToken,
		"expires_at": exp,
		"username":   binding.Username,
		"binding":    binding,
	})
}

func (s *Service) requireMiniAppOrPanelUser(tokenStore *auth.TokenStore, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check Authorization: Bearer <token> first (Mini App session or panel token).
		if bearer := extractBearerToken(r.Header.Get("Authorization")); bearer != "" {
			if sess, err := s.LookupMiniAppSession(r.Context(), bearer); err == nil {
				ctx := auth.ContextWithUsername(r.Context(), sess.Username)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			if username, ok := tokenStore.Lookup(bearer); ok {
				ctx := auth.ContextWithUsername(r.Context(), username)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}
		// Fallback to panel MM-Authorization header (or query token).
		panelToken := strings.TrimSpace(r.Header.Get(auth.AuthHeader))
		if panelToken == "" {
			panelToken = strings.TrimSpace(r.URL.Query().Get("token"))
		}
		if panelToken != "" {
			if sess, err := s.LookupMiniAppSession(r.Context(), panelToken); err == nil {
				ctx := auth.ContextWithUsername(r.Context(), sess.Username)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			if username, ok := tokenStore.Lookup(panelToken); ok {
				ctx := auth.ContextWithUsername(r.Context(), username)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}
		auth.WriteUnauthorizedResponse(w)
	})
}

func extractBearerToken(authHeader string) string {
	authHeader = strings.TrimSpace(authHeader)
	if len(authHeader) > 7 && strings.EqualFold(authHeader[:7], "Bearer ") {
		return strings.TrimSpace(authHeader[7:])
	}
	return ""
}

func (s *Service) handleMiniAppDashboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	username := auth.UsernameFromContext(r.Context())
	pkgs, err := s.listUserPackages(r.Context(), username)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	links, err := s.listUserSubscriptionLinks(r.Context(), username)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	anns, _ := s.ListAnnouncementsForUser(r.Context(), username, 20)
	renewals, _ := s.ListRenewalRequests(r.Context(), username, "", 20)
	var binding *Binding
	if b, bErr := s.GetBindingByUsername(r.Context(), username); bErr == nil {
		binding = &b
	}
	var pendingCount int
	for _, rr := range renewals {
		if rr.Status == RenewalPending {
			pendingCount++
		}
	}
	cfg, _ := s.GetConfig(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"username":            username,
		"tg_binding":          binding,
		"bot_username":        cfg.BotUsername,
		"packages":            pkgs,
		"subscriptions":       links,
		"announcements_count": len(anns),
		"pending_renewals":    pendingCount,
		"renewals":            renewals,
	})
}

func (s *Service) handleMiniAppRedeem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if s.redeem == nil {
		writeJSONError(w, http.StatusServiceUnavailable, errors.New("redeem service not configured"))
		return
	}
	var req struct {
		Code          string `json:"code"`
		UserPackageID int64  `json:"user_package_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, errors.New("invalid JSON payload"))
		return
	}
	username := auth.UsernameFromContext(r.Context())
	outcome, err := s.redeem.Redeem(r.Context(), strings.TrimSpace(req.Code), username, req.UserPackageID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

func (s *Service) handleUserAnnouncements(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	username := auth.UsernameFromContext(r.Context())
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.ListAnnouncementsForUser(r.Context(), username, limit)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"announcements": list})
}

func (s *Service) handleUserTGBinding(w http.ResponseWriter, r *http.Request) {
	username := auth.UsernameFromContext(r.Context())
	switch r.Method {
	case http.MethodGet:
		cfg, _ := s.GetConfig(r.Context())
		b, err := s.GetBindingByUsername(r.Context(), username)
		if errors.Is(err, ErrNotBound) {
			writeJSON(w, http.StatusOK, map[string]any{
				"bound":        false,
				"bot_username": cfg.BotUsername,
				"mini_app_url": s.effectiveMiniAppURL(r.Context()),
				"bot_enabled":  cfg.BotEnabled,
			})
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"bound":        true,
			"binding":      b,
			"bot_username": cfg.BotUsername,
			"mini_app_url": s.effectiveMiniAppURL(r.Context()),
			"bot_enabled":  cfg.BotEnabled,
		})
	case http.MethodDelete:
		if err := s.UnbindByUsername(r.Context(), username); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeMethodNotAllowed(w, http.MethodGet, http.MethodDelete)
	}
}

func (s *Service) handleUserCreateBindToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	username := auth.UsernameFromContext(r.Context())
	res, err := s.CreateBindToken(r.Context(), username)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Service) handleUserRenewals(w http.ResponseWriter, r *http.Request) {
	username := auth.UsernameFromContext(r.Context())
	switch r.Method {
	case http.MethodGet:
		list, err := s.ListRenewalRequests(r.Context(), username, r.URL.Query().Get("status"), 50)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"renewals": list})
	case http.MethodPost:
		var req struct {
			UserPackageID int64  `json:"user_package_id"`
			PackageName   string `json:"package_name"`
			RequestedDays int    `json:"requested_days"`
			Note          string `json:"note"`
			Source        string `json:"source"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, errors.New("invalid JSON payload"))
			return
		}
		source := strings.TrimSpace(req.Source)
		if source == "" {
			if strings.HasPrefix(r.URL.Path, "/api/tg-app/") {
				source = "mini_app"
			} else {
				source = "web"
			}
		}
		created, err := s.CreateRenewalRequest(r.Context(), username, req.UserPackageID, req.PackageName, req.RequestedDays, req.Note, source)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusCreated, created)
	default:
		writeMethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func (s *Service) handleAdminConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := s.GetConfig(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	case http.MethodPut, http.MethodPost:
		var req UpdateBotConfigRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, errors.New("invalid JSON payload"))
			return
		}
		cfg, err := s.UpdateConfig(r.Context(), req)
		if err != nil {
			writeJSONError(w, statusForError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	default:
		writeMethodNotAllowed(w, http.MethodGet, http.MethodPut, http.MethodPost)
	}
}

func (s *Service) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	st, err := s.GetStatus(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Service) handleAdminTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	var req struct {
		SendMessage bool `json:"send_message"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req)
	me, err := s.TestBot(r.Context(), req.SendMessage)
	if err != nil {
		writeJSONError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bot": me})
}

func (s *Service) handleAdminRunReminders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	report, err := s.RunExpiryReminderScan(r.Context(), s.now())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Service) handleAdminListReminders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.ListExpiryReminders(r.Context(), limit)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reminders": list})
}

func (s *Service) handleAdminListBindings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	list, err := s.ListBindings(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bindings": list})
}

func (s *Service) handleAdminListRenewals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.ListRenewalRequests(r.Context(), r.URL.Query().Get("username"), r.URL.Query().Get("status"), limit)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"renewals": list})
}

func (s *Service) handleAdminRenewalAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/admin/tgbot/renewals/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 {
		writeJSONError(w, http.StatusNotFound, ErrNotFound)
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, errors.New("invalid renewal id"))
		return
	}
	action := parts[1]
	adminUser := auth.UsernameFromContext(r.Context())
	var body struct {
		DurationDays int    `json:"duration_days"`
		RedeemCode   string `json:"redeem_code"`
		AdminNote    string `json:"admin_note"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body)

	var updated RenewalRequest
	switch action {
	case "approve":
		updated, err = s.ApproveRenewalRequest(r.Context(), id, adminUser, body.DurationDays, body.RedeemCode, body.AdminNote)
	case "reject":
		updated, err = s.RejectRenewalRequest(r.Context(), id, adminUser, body.AdminNote)
	default:
		writeJSONError(w, http.StatusNotFound, ErrNotFound)
		return
	}
	if err != nil {
		writeJSONError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Service) handleAdminAnnouncements(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		list, err := s.ListAnnouncementsAdmin(r.Context(), r.URL.Query().Get("category"), limit)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"announcements": list})
	case http.MethodPost:
		var req AnnouncementRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, errors.New("invalid JSON payload"))
			return
		}
		created, err := s.CreateAnnouncement(r.Context(), req, auth.UsernameFromContext(r.Context()))
		if err != nil {
			writeJSONError(w, statusForError(err), err)
			return
		}
		writeJSON(w, http.StatusCreated, created)
	default:
		writeMethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func (s *Service) handleAdminAnnouncementItem(w http.ResponseWriter, r *http.Request) {
	idStr := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/announcements/"), "/")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, errors.New("invalid announcement id"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		ann, err := s.GetAnnouncement(r.Context(), id)
		if err != nil {
			writeJSONError(w, statusForError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, ann)
	case http.MethodPut:
		var req AnnouncementRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, errors.New("invalid JSON payload"))
			return
		}
		updated, err := s.UpdateAnnouncement(r.Context(), id, req)
		if err != nil {
			writeJSONError(w, statusForError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, updated)
	case http.MethodDelete:
		if err := s.DeleteAnnouncement(r.Context(), id); err != nil {
			writeJSONError(w, statusForError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeMethodNotAllowed(w, http.MethodGet, http.MethodPut, http.MethodDelete)
	}
}

func statusForError(err error) int {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrInvalidInput), errors.Is(err, ErrInvalidBindToken):
		return http.StatusBadRequest
	case errors.Is(err, ErrRenewalAlreadyDone):
		return http.StatusConflict
	case errors.Is(err, ErrBotDisabled):
		return http.StatusServiceUnavailable
	case errors.Is(err, ErrInvalidInitData), errors.Is(err, ErrExpiredInitData), errors.Is(err, ErrUnauthorizedSession):
		return http.StatusUnauthorized
	default:
		return http.StatusInternalServerError
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": err.Error()})
}

func writeMethodNotAllowed(w http.ResponseWriter, allowed ...string) {
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	writeJSONError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
}
