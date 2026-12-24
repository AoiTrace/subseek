package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	"github.com/google/uuid"
)

// UserExitQuotaChecker verifies whether a non-admin user may configure self-service routed exits.
type UserExitQuotaChecker interface {
	GetUserExitQuota(ctx context.Context, username string, userPackageID *int64) (allowed bool, maxExits int, err error)
}

// KnownUsersLister lists usernames for batch paste auto-pairing.
type KnownUsersLister interface {
	ListKnownUsernames(ctx context.Context) ([]string, error)
}

// SQLUserExitQuotaChecker reads allow_routed_exit and max_routed_exits from user_packages JOIN packages.
type SQLUserExitQuotaChecker struct {
	db *sql.DB
}

func NewSQLUserExitQuotaChecker(db *sql.DB) *SQLUserExitQuotaChecker {
	return &SQLUserExitQuotaChecker{db: db}
}

func (c *SQLUserExitQuotaChecker) GetUserExitQuota(ctx context.Context, username string, userPackageID *int64) (bool, int, error) {
	if userPackageID != nil && *userPackageID > 0 {
		var allow, maxExits int
		err := c.db.QueryRowContext(ctx, `
			SELECT p.allow_routed_exit, p.max_routed_exits
			FROM user_packages up
			JOIN packages p ON p.id = up.package_id
			WHERE up.id = ? AND up.username = ? AND up.status = 'active'`,
			*userPackageID, username,
		).Scan(&allow, &maxExits)
		if errors.Is(err, sql.ErrNoRows) {
			return false, 0, nil
		}
		if err != nil {
			return false, 0, err
		}
		return allow == 1, maxExits, nil
	}
	var allow, maxExits int
	err := c.db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(p.allow_routed_exit), 0), COALESCE(MAX(p.max_routed_exits), 0)
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.username = ? AND up.status = 'active'`,
		username,
	).Scan(&allow, &maxExits)
	if err != nil {
		return false, 0, err
	}
	return allow == 1, maxExits, nil
}

// SQLKnownUsersLister queries users.username for batch paste auto-pairing.
type SQLKnownUsersLister struct {
	db *sql.DB
}

func NewSQLKnownUsersLister(db *sql.DB) *SQLKnownUsersLister {
	return &SQLKnownUsersLister{db: db}
}

func (l *SQLKnownUsersLister) ListKnownUsernames(ctx context.Context) ([]string, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT username FROM users ORDER BY username ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// RoutedExitNodeSyncer maintains virtual child nodes for non-silent routed user exits.
type RoutedExitNodeSyncer interface {
	SyncRoutedExitNode(ctx context.Context, exitID int64) error
	RemoveRoutedExitNode(ctx context.Context, exitID int64) error
}

// UserExitHandler serves admin /user-exits CRUD + batch parser and user self-service routed exits.
type UserExitHandler struct {
	store           xraywizard.UserExitStore
	quota           UserExitQuotaChecker
	knownUsers      KnownUsersLister
	ssrfOpts        agenthub.SSRFOptions
	nodeSyncer      RoutedExitNodeSyncer
	onConfigChanged func(ctx context.Context, serverID int64)
}

// NewUserExitHandler constructs a configurable UserExitHandler.
func NewUserExitHandler(
	store xraywizard.UserExitStore,
	quota UserExitQuotaChecker,
	knownUsers KnownUsersLister,
	ssrfOpts ...agenthub.SSRFOptions,
) *UserExitHandler {
	if store == nil {
		panic("NewUserExitHandler requires non-nil store")
	}
	var opt agenthub.SSRFOptions
	if len(ssrfOpts) > 0 {
		opt = ssrfOpts[0]
	}
	return &UserExitHandler{store: store, quota: quota, knownUsers: knownUsers, ssrfOpts: opt}
}

// WithNodeSyncer enables automatic virtual routed-exit child node sync.
func (h *UserExitHandler) WithNodeSyncer(syncer RoutedExitNodeSyncer) *UserExitHandler {
	h.nodeSyncer = syncer
	return h
}

// WithConfigChanged sets the callback invoked to recompile server Xray routing on exit mutations.
func (h *UserExitHandler) WithConfigChanged(fn func(ctx context.Context, serverID int64)) *UserExitHandler {
	h.onConfigChanged = fn
	return h
}

func (h *UserExitHandler) notifyExitServer(ctx context.Context, serverID *int64) {
	if h.onConfigChanged != nil && serverID != nil && *serverID > 0 {
		h.onConfigChanged(ctx, *serverID)
	}
}

type userExitResponse struct {
	*xraywizard.UserExitRecord
	NodeSyncError string `json:"node_sync_error,omitempty"`
}

func wrapUserExitResp(rec *xraywizard.UserExitRecord, syncErr error) any {
	if syncErr == nil {
		return rec
	}
	return userExitResponse{
		UserExitRecord: rec,
		NodeSyncError:  syncErr.Error(),
	}
}

func (h *UserExitHandler) syncExitNode(ctx context.Context, exitID int64) error {
	if h.nodeSyncer == nil {
		return nil
	}
	if err := h.nodeSyncer.SyncRoutedExitNode(ctx, exitID); err != nil {
		log.Printf("WARN: nodesync failed for routed exit %d: %v", exitID, err)
		return err
	}
	return nil
}

func (h *UserExitHandler) removeExitNode(ctx context.Context, exitID int64) error {
	if h.nodeSyncer == nil {
		return nil
	}
	if err := h.nodeSyncer.RemoveRoutedExitNode(ctx, exitID); err != nil {
		log.Printf("WARN: nodesync failed removing routed exit %d: %v", exitID, err)
		return err
	}
	return nil
}

// RegisterRoutes mounts admin /api/admin/user-exits/* and user /api/user/routed-exits/* endpoints.
func (h *UserExitHandler) RegisterRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository) {
	if tokenStore == nil || userRepo == nil {
		panic("UserExitHandler.RegisterRoutes requires non-nil tokenStore and userRepo")
	}
	admin := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, fn)
	}
	user := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireToken(tokenStore, fn)
	}

	// Admin exclusive exits (/user-exits, silent_bind=1 supported).
	mux.Handle("GET /api/admin/user-exits", admin(h.adminList))
	mux.Handle("POST /api/admin/user-exits", admin(h.adminCreate))
	mux.Handle("GET /api/admin/user-exits/{id}", admin(h.adminGet))
	mux.Handle("PUT /api/admin/user-exits/{id}", admin(h.adminUpdate))
	mux.Handle("DELETE /api/admin/user-exits/{id}", admin(h.adminDelete))
	mux.Handle("POST /api/admin/user-exits/batch-parse", admin(h.adminBatchParse))
	mux.Handle("POST /api/admin/user-exits/batch-import", admin(h.adminBatchImport))

	// User self-service routed exits (strict IDOR & package quota checks).
	mux.Handle("GET /api/user/routed-exits", user(h.userList))
	mux.Handle("POST /api/user/routed-exits", user(h.userCreate))
	mux.Handle("PUT /api/user/routed-exits/{id}", user(h.userUpdate))
	mux.Handle("DELETE /api/user/routed-exits/{id}", user(h.userDelete))
}

// RegisterUserExitRoutes mounts admin /api/admin/user-exits/* and user /api/user/routed-exits/* endpoints.
func RegisterUserExitRoutes(
	mux *http.ServeMux,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	store xraywizard.UserExitStore,
	quota UserExitQuotaChecker,
	knownUsers KnownUsersLister,
	ssrfOpts ...agenthub.SSRFOptions,
) {
	if store == nil || tokenStore == nil || userRepo == nil {
		panic("RegisterUserExitRoutes requires non-nil store, tokenStore, and userRepo")
	}
	NewUserExitHandler(store, quota, knownUsers, ssrfOpts...).RegisterRoutes(mux, tokenStore, userRepo)
}

type userExitUpsertRequest struct {
	Username         string         `json:"username"`
	UserPackageID    *int64         `json:"user_package_id"`
	Name             string         `json:"name"`
	ServerID         *int64         `json:"server_id"`
	ExitType         string         `json:"exit_type"`
	TargetConfig     map[string]any `json:"target_config,omitempty"`
	TargetServerID   *int64         `json:"target_server_id"`
	TargetBalancerID *int64         `json:"target_balancer_id"`
	OutboundTag      string         `json:"outbound_tag"`
	SilentBind       *bool          `json:"silent_bind"`
	Enabled          *bool          `json:"enabled"`
	Remark           string         `json:"remark"`
}

func validateExitType(t string) bool {
	switch t {
	case "socks5", "http", "wireguard", "ss", "vless", "server_landing", "balancer":
		return true
	default:
		return false
	}
}

func (h *UserExitHandler) validateTargetHostSSRF(r *http.Request, cfg map[string]any) error {
	if host, ok := cfg["host"].(string); ok && strings.TrimSpace(host) != "" {
		if err := agenthub.ValidateDomainHost(r.Context(), host, h.ssrfOpts); err != nil {
			return err
		}
	}
	return nil
}

func (h *UserExitHandler) adminList(w http.ResponseWriter, r *http.Request) {
	list, err := h.store.ListUserExits(r.Context(), strings.TrimSpace(r.URL.Query().Get("username")))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"user_exits": list})
}

func (h *UserExitHandler) adminGet(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid id")
		return
	}
	rec, err := h.store.GetUserExit(r.Context(), id)
	if err != nil {
		if errors.Is(err, xraywizard.ErrUserExitNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, rec)
}

func (h *UserExitHandler) adminCreate(w http.ResponseWriter, r *http.Request) {
	var req userExitUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" || !validateExitType(req.ExitType) {
		writeBadRequest(w, "username and valid exit_type are required")
		return
	}
	if err := h.validateTargetHostSSRF(r, req.TargetConfig); err != nil {
		writeBadRequest(w, "invalid target host: "+err.Error())
		return
	}
	silent := true
	if req.SilentBind != nil {
		silent = *req.SilentBind
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	tag := strings.TrimSpace(req.OutboundTag)
	if tag == "" {
		tag = fmt.Sprintf("ue-%s-%s", req.Username, uuid.NewString()[:8])
	}
	cfgJSON := ""
	if len(req.TargetConfig) > 0 {
		b, _ := json.Marshal(req.TargetConfig)
		cfgJSON = string(b)
	}
	rec := &xraywizard.UserExitRecord{
		Username:         req.Username,
		UserPackageID:    req.UserPackageID,
		Name:             req.Name,
		ServerID:         req.ServerID,
		ExitType:         req.ExitType,
		TargetServerID:   req.TargetServerID,
		TargetBalancerID: req.TargetBalancerID,
		OutboundTag:      tag,
		SilentBind:       silent,
		Enabled:          enabled,
		Remark:           req.Remark,
	}
	if err := h.store.CreateUserExit(r.Context(), rec, cfgJSON); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	syncErr := h.syncExitNode(r.Context(), rec.ID)
	h.notifyExitServer(r.Context(), rec.ServerID)
	respondJSON(w, http.StatusCreated, wrapUserExitResp(rec, syncErr))
}

func (h *UserExitHandler) adminUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid id")
		return
	}
	existing, err := h.store.GetUserExit(r.Context(), id)
	if err != nil {
		if errors.Is(err, xraywizard.ErrUserExitNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	oldServerID := existing.ServerID
	var req userExitUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	if !validateExitType(req.ExitType) {
		writeBadRequest(w, "valid exit_type is required")
		return
	}
	if err := h.validateTargetHostSSRF(r, req.TargetConfig); err != nil {
		writeBadRequest(w, "invalid target host: "+err.Error())
		return
	}
	existing.UserPackageID = req.UserPackageID
	existing.Name = req.Name
	existing.ServerID = req.ServerID
	existing.ExitType = req.ExitType
	existing.TargetServerID = req.TargetServerID
	existing.TargetBalancerID = req.TargetBalancerID
	if req.OutboundTag != "" {
		existing.OutboundTag = strings.TrimSpace(req.OutboundTag)
	}
	if req.SilentBind != nil {
		existing.SilentBind = *req.SilentBind
	}
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}
	existing.Remark = req.Remark
	var cfgPtr *string
	if req.TargetConfig != nil {
		b, _ := json.Marshal(req.TargetConfig)
		s := string(b)
		cfgPtr = &s
	}
	if err := h.store.UpdateUserExit(r.Context(), existing, cfgPtr); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	syncErr := h.syncExitNode(r.Context(), existing.ID)
	h.notifyExitServer(r.Context(), existing.ServerID)
	if oldServerID != nil && (existing.ServerID == nil || *oldServerID != *existing.ServerID) {
		h.notifyExitServer(r.Context(), oldServerID)
	}
	respondJSON(w, http.StatusOK, wrapUserExitResp(existing, syncErr))
}

func (h *UserExitHandler) adminDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid id")
		return
	}
	existing, _ := h.store.GetUserExit(r.Context(), id)
	if err := h.store.DeleteUserExit(r.Context(), id); err != nil {
		if errors.Is(err, xraywizard.ErrUserExitNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	syncErr := h.removeExitNode(r.Context(), id)
	if existing != nil {
		h.notifyExitServer(r.Context(), existing.ServerID)
	}
	resp := map[string]any{"deleted": true}
	if syncErr != nil {
		resp["node_sync_error"] = syncErr.Error()
	}
	respondJSON(w, http.StatusOK, resp)
}

func (h *UserExitHandler) adminBatchParse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text       string   `json:"text"`
		KnownUsers []string `json:"known_users"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	users := req.KnownUsers
	if len(users) == 0 && h.knownUsers != nil {
		if list, err := h.knownUsers.ListKnownUsernames(r.Context()); err == nil {
			users = list
		}
	}
	parsed := xraywizard.ParseUserExitBatch(req.Text, users)
	respondJSON(w, http.StatusOK, map[string]any{"items": parsed})
}

func (h *UserExitHandler) adminBatchImport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items      []xraywizard.ParsedUserExitLine `json:"items"`
		ServerID   *int64                          `json:"server_id"`
		SilentBind *bool                           `json:"silent_bind"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	silent := true
	if req.SilentBind != nil {
		silent = *req.SilentBind
	}
	imported := make([]xraywizard.UserExitRecord, 0, len(req.Items))
	skipped := make([]string, 0)
	syncErrors := make([]map[string]any, 0)
	syncErrTexts := make([]string, 0)
	for _, it := range req.Items {
		if it.Error != "" || it.MatchedUser == "" || !validateExitType(it.ExitType) {
			skipped = append(skipped, fmt.Sprintf("line %d: incomplete or invalid entry", it.LineNo))
			continue
		}
		if err := agenthub.ValidateDomainHost(r.Context(), it.Target.Host, h.ssrfOpts); err != nil {
			skipped = append(skipped, fmt.Sprintf("line %d: blocked host %s (%v)", it.LineNo, it.Target.Host, err))
			continue
		}
		cfgBytes, _ := json.Marshal(it.Target)
		rec := &xraywizard.UserExitRecord{
			Username:    it.MatchedUser,
			Name:        it.Remark,
			ServerID:    req.ServerID,
			ExitType:    it.ExitType,
			OutboundTag: fmt.Sprintf("ue-%s-%s", it.MatchedUser, uuid.NewString()[:8]),
			SilentBind:  silent,
			Enabled:     true,
			Remark:      it.Remark,
		}
		if err := h.store.CreateUserExit(r.Context(), rec, string(cfgBytes)); err != nil {
			skipped = append(skipped, fmt.Sprintf("line %d: %v", it.LineNo, err))
			continue
		}
		if syncErr := h.syncExitNode(r.Context(), rec.ID); syncErr != nil {
			syncErrors = append(syncErrors, map[string]any{"exit_id": rec.ID, "username": rec.Username, "error": syncErr.Error()})
			syncErrTexts = append(syncErrTexts, fmt.Sprintf("exit %d: %v", rec.ID, syncErr))
		}
		imported = append(imported, *rec)
	}
	if len(imported) > 0 {
		h.notifyExitServer(r.Context(), req.ServerID)
	}
	resp := map[string]any{"imported": imported, "skipped": skipped}
	if len(syncErrors) > 0 {
		resp["node_sync_errors"] = syncErrors
		resp["node_sync_error"] = strings.Join(syncErrTexts, "; ")
	}
	respondJSON(w, http.StatusOK, resp)
}

// --- User self-service routed exits (strict IDOR & package quota checks) ---

func (h *UserExitHandler) userList(w http.ResponseWriter, r *http.Request) {
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	list, err := h.store.ListUserExits(r.Context(), username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"routed_exits": list})
}

func (h *UserExitHandler) userCreate(w http.ResponseWriter, r *http.Request) {
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	var req userExitUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	// Never trust client-supplied username; always bind to authenticated caller.
	if req.ExitType != "server_landing" && req.ExitType != "balancer" {
		writeError(w, http.StatusForbidden, errors.New("users may only configure server_landing or balancer routed exits"))
		return
	}
	if h.quota == nil {
		writeError(w, http.StatusForbidden, errors.New("routed exit quota service unavailable"))
		return
	}
	allowed, maxExits, err := h.quota.GetUserExitQuota(r.Context(), username, req.UserPackageID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !allowed {
		writeError(w, http.StatusForbidden, errors.New("current package does not allow routed exits"))
		return
	}
	existing, err := h.store.ListUserExits(r.Context(), username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	userManagedCount := 0
	for _, e := range existing {
		if !e.SilentBind {
			userManagedCount++
		}
	}
	if maxExits > 0 && userManagedCount >= maxExits {
		writeError(w, http.StatusForbidden, fmt.Errorf("routed exit quota exceeded (%d/%d)", userManagedCount, maxExits))
		return
	}
	rec := &xraywizard.UserExitRecord{
		Username:         username,
		UserPackageID:    req.UserPackageID,
		Name:             req.Name,
		ServerID:         req.ServerID,
		ExitType:         req.ExitType,
		TargetServerID:   req.TargetServerID,
		TargetBalancerID: req.TargetBalancerID,
		OutboundTag:      fmt.Sprintf("re-%s-%s", username, uuid.NewString()[:8]),
		SilentBind:       false,
		Enabled:          true,
		Remark:           req.Remark,
	}
	if err := h.store.CreateUserExit(r.Context(), rec, ""); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	syncErr := h.syncExitNode(r.Context(), rec.ID)
	h.notifyExitServer(r.Context(), rec.ServerID)
	respondJSON(w, http.StatusCreated, wrapUserExitResp(rec, syncErr))
}

func (h *UserExitHandler) userUpdate(w http.ResponseWriter, r *http.Request) {
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid id")
		return
	}
	existing, err := h.store.GetUserExit(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	// Strict IDOR guard: forbid modifying another user's exit or admin-assigned silent exit.
	if existing.Username != username || existing.SilentBind {
		writeError(w, http.StatusForbidden, errors.New("forbidden"))
		return
	}
	oldServerID := existing.ServerID
	var req userExitUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	if req.ExitType != "server_landing" && req.ExitType != "balancer" {
		writeError(w, http.StatusForbidden, errors.New("users may only configure server_landing or balancer routed exits"))
		return
	}
	existing.Name = req.Name
	existing.ServerID = req.ServerID
	existing.ExitType = req.ExitType
	existing.TargetServerID = req.TargetServerID
	existing.TargetBalancerID = req.TargetBalancerID
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}
	existing.Remark = req.Remark
	if err := h.store.UpdateUserExit(r.Context(), existing, nil); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	syncErr := h.syncExitNode(r.Context(), existing.ID)
	h.notifyExitServer(r.Context(), existing.ServerID)
	if oldServerID != nil && (existing.ServerID == nil || *oldServerID != *existing.ServerID) {
		h.notifyExitServer(r.Context(), oldServerID)
	}
	respondJSON(w, http.StatusOK, wrapUserExitResp(existing, syncErr))
}

func (h *UserExitHandler) userDelete(w http.ResponseWriter, r *http.Request) {
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid id")
		return
	}
	existing, err := h.store.GetUserExit(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	// Strict IDOR guard.
	if existing.Username != username || existing.SilentBind {
		writeError(w, http.StatusForbidden, errors.New("forbidden"))
		return
	}
	if err := h.store.DeleteUserExit(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	syncErr := h.removeExitNode(r.Context(), id)
	h.notifyExitServer(r.Context(), existing.ServerID)
	resp := map[string]any{"deleted": true}
	if syncErr != nil {
		resp["node_sync_error"] = syncErr.Error()
	}
	respondJSON(w, http.StatusOK, resp)
}
