package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/nodesync"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

// ServerHandler manages remote servers, server groups, command dispatch, and SSE ops streams.
type ServerHandler struct {
	hub             *agenthub.Hub
	store           agenthub.ServerStore
	enc             agenthub.Encryptor
	masterURL       string
	ssrfOpts        agenthub.SSRFOptions
	nodeSyncer      *nodesync.Syncer
	inbounds        xraywizard.InboundStore
	onConfigChanged func(ctx context.Context, serverID int64)
}

// NewServerHandler constructs a configurable ServerHandler.
func NewServerHandler(
	hub *agenthub.Hub,
	store agenthub.ServerStore,
	enc agenthub.Encryptor,
	masterURL string,
	ssrfOpts ...agenthub.SSRFOptions,
) *ServerHandler {
	if hub == nil || store == nil || enc == nil {
		panic("NewServerHandler requires non-nil hub, store, and enc")
	}
	var opt agenthub.SSRFOptions
	if len(ssrfOpts) > 0 {
		opt = ssrfOpts[0]
	}
	return &ServerHandler{hub: hub, store: store, enc: enc, masterURL: masterURL, ssrfOpts: opt}
}

// WithNodeSyncer enables cascading node cleanup, claim sync, and node flag updates.
func (h *ServerHandler) WithNodeSyncer(syncer *nodesync.Syncer) *ServerHandler {
	h.nodeSyncer = syncer
	return h
}

// WithInboundStore enables inbound scan conflict annotation and inbound claiming.
func (h *ServerHandler) WithInboundStore(store xraywizard.InboundStore) *ServerHandler {
	h.inbounds = store
	return h
}

// WithConfigChanged sets the callback invoked after claiming inbounds onto a server.
func (h *ServerHandler) WithConfigChanged(fn func(ctx context.Context, serverID int64)) *ServerHandler {
	h.onConfigChanged = fn
	return h
}

// RegisterRoutes mounts all Admin server APIs and Agent communication endpoints onto mux.
func (h *ServerHandler) RegisterRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository) {
	if tokenStore == nil || userRepo == nil {
		panic("ServerHandler.RegisterRoutes requires non-nil tokenStore and userRepo")
	}
	admin := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, fn)
	}

	// Agent protocol endpoints (authenticated by X-Subseek-Agent-Token + HMAC-SHA256 + Nonce).
	agenthub.RegisterAgentRoutes(mux, h.hub)

	// Server group CRUD (Admin).
	mux.Handle("GET /api/server-groups", admin(h.listGroups))
	mux.Handle("POST /api/server-groups", admin(h.createGroup))
	mux.Handle("PUT /api/server-groups/{id}", admin(h.updateGroup))
	mux.Handle("DELETE /api/server-groups/{id}", admin(h.deleteGroup))

	// Batch server operations (Admin).
	mux.Handle("POST /api/servers/batch/upgrade", admin(h.batchUpgrade))
	mux.Handle("POST /api/servers/batch/geodata", admin(h.batchGeodata))
	mux.Handle("POST /api/servers/batch/add-flags", admin(h.batchAddFlags))

	// Server CRUD & orchestration (Admin).
	mux.Handle("GET /api/servers", admin(h.listServers))
	mux.Handle("POST /api/servers", admin(h.createServer))
	mux.Handle("GET /api/servers/{id}", admin(h.getServer))
	mux.Handle("PUT /api/servers/{id}", admin(h.updateServer))
	mux.Handle("DELETE /api/servers/{id}", admin(h.deleteServer))
	mux.Handle("GET /api/servers/{id}/live", admin(h.getLive))
	mux.Handle("GET /api/servers/{id}/logs", admin(h.getAgentLogs))
	mux.Handle("POST /api/servers/{id}/rotate-token", admin(h.rotateToken))
	mux.Handle("POST /api/servers/{id}/xray-mode", admin(h.switchXrayMode))
	mux.Handle("POST /api/servers/{id}/sync-config", admin(h.syncConfig))
	mux.Handle("POST /api/servers/{id}/ratelimit-push", admin(h.pushRateLimits))
	mux.Handle("POST /api/servers/{id}/nginx-deploy", admin(h.deployNginx))
	mux.Handle("POST /api/servers/{id}/forward-sync", admin(h.syncForwards))
	mux.Handle("POST /api/servers/{id}/ops", admin(h.startOps))
	mux.Handle("GET /api/servers/{id}/ops/{taskId}/stream", admin(h.streamOps))
}

// RegisterInboundScanClaimRoutes mounts the Phase 3 node-sync-aware scan/claim endpoints.
// Note: migrate_mmw.go currently registers legacy handlers on these two exact paths, so callers
// must remove those duplicate registrations in migrate_mmw.go during Wave 2 integration before
// calling this method on the same ServeMux.
func (h *ServerHandler) RegisterInboundScanClaimRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository) {
	if tokenStore == nil || userRepo == nil {
		panic("RegisterInboundScanClaimRoutes requires non-nil tokenStore and userRepo")
	}
	admin := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, fn)
	}
	mux.Handle("POST /api/servers/{id}/inbounds/scan", admin(h.scanInbounds))
	mux.Handle("POST /api/servers/{id}/inbounds/claim", admin(h.claimInbounds))
}

// RegisterServerRoutes mounts all Admin server APIs and Agent communication endpoints onto mux.
func RegisterServerRoutes(
	mux *http.ServeMux,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	hub *agenthub.Hub,
	store agenthub.ServerStore,
	enc agenthub.Encryptor,
	masterURL string,
	ssrfOpts ...agenthub.SSRFOptions,
) {
	if hub == nil || store == nil || enc == nil || tokenStore == nil || userRepo == nil {
		panic("RegisterServerRoutes requires non-nil hub, store, enc, tokenStore, and userRepo")
	}
	NewServerHandler(hub, store, enc, masterURL, ssrfOpts...).RegisterRoutes(mux, tokenStore, userRepo)
}

func parsePathID(r *http.Request, name string) (int64, bool) {
	v, err := strconv.ParseInt(strings.TrimSpace(r.PathValue(name)), 10, 64)
	return v, err == nil && v > 0
}

func (h *ServerHandler) listGroups(w http.ResponseWriter, r *http.Request) {
	groups, err := h.store.ListServerGroups(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

func (h *ServerHandler) createGroup(w http.ResponseWriter, r *http.Request) {
	var req agenthub.ServerGroupRecord
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeBadRequest(w, "group name is required")
		return
	}
	if err := h.store.CreateServerGroup(r.Context(), &req); err != nil {
		if errors.Is(err, agenthub.ErrServerGroupNameConflict) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusCreated, req)
}

func (h *ServerHandler) updateGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid group id")
		return
	}
	var req agenthub.ServerGroupRecord
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	req.ID = id
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeBadRequest(w, "group name is required")
		return
	}
	if err := h.store.UpdateServerGroup(r.Context(), &req); err != nil {
		if errors.Is(err, agenthub.ErrServerGroupNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		if errors.Is(err, agenthub.ErrServerGroupNameConflict) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, req)
}

func (h *ServerHandler) deleteGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid group id")
		return
	}
	if err := h.store.DeleteServerGroup(r.Context(), id); err != nil {
		if errors.Is(err, agenthub.ErrServerGroupNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *ServerHandler) listServers(w http.ResponseWriter, r *http.Request) {
	list, err := h.store.ListServers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"servers": list})
}

func (h *ServerHandler) getServer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	srv, err := h.store.GetServerByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, agenthub.ErrServerNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, srv)
}

type serverUpsertRequest struct {
	Name                   string          `json:"name"`
	Host                   string          `json:"host"`
	AgentDomain            string          `json:"agent_domain"`
	BackupMasterURLs       []string        `json:"backup_master_urls"`
	GroupID                *int64          `json:"group_id"`
	Role                   string          `json:"role"`
	CommMode               string          `json:"comm_mode"`
	XrayMode               string          `json:"xray_mode"`
	Region                 string          `json:"region"`
	TrafficSource          string          `json:"traffic_source"`
	TrafficUnit            int             `json:"traffic_unit"`
	TrafficDirection       string          `json:"traffic_direction"`
	TrafficLimitBytes      int64           `json:"traffic_limit_bytes"`
	ResetCycle             string          `json:"reset_cycle"`
	ResetDay               int             `json:"reset_day"`
	SortOrder              int             `json:"sort_order"`
	Remark                 string          `json:"remark"`
	DDNSEnabled            *bool           `json:"ddns_enabled"`
	IPv6Enabled            *bool           `json:"ipv6_enabled"`
	SelfStealEnabled       *bool           `json:"self_steal_enabled"`
	HideIP                 *bool           `json:"hide_ip"`
	ExpiresAt              json.RawMessage `json:"expires_at"`
	RenewalPrice           *float64        `json:"renewal_price"`
	RenewalCurrency        *string         `json:"renewal_currency"`
	RenewalCycle           *string         `json:"renewal_cycle"`
	TrafficCalibratedBytes *int64          `json:"traffic_calibrated_bytes"`
}

func parseFlexibleTimeField(raw json.RawMessage) (val *time.Time, provided bool, err error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, true, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, true, errors.New("expires_at must be a string timestamp or null")
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, true, nil
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	} {
		if t, parseErr := time.Parse(layout, s); parseErr == nil {
			u := t.UTC()
			return &u, true, nil
		}
	}
	return nil, true, errors.New("invalid expires_at format")
}

func (h *ServerHandler) validateServerFields(r *http.Request, req *serverUpsertRequest) error {
	req.Name = strings.TrimSpace(req.Name)
	req.Host = strings.TrimSpace(req.Host)
	req.AgentDomain = strings.TrimSpace(req.AgentDomain)
	if req.Name == "" || req.Host == "" {
		return errors.New("name and host are required")
	}
	if req.Role == "" {
		req.Role = agenthub.RoleFull
	}
	if err := agenthub.ValidateRole(req.Role); err != nil {
		return err
	}
	if req.CommMode == "" {
		req.CommMode = agenthub.CommWS
	}
	if err := agenthub.ValidateCommMode(req.CommMode); err != nil {
		return err
	}
	if req.XrayMode == "" {
		req.XrayMode = agenthub.XrayEmbedded
	}
	if err := agenthub.ValidateXrayMode(req.XrayMode); err != nil {
		return err
	}
	if req.AgentDomain != "" {
		if err := agenthub.ValidateDomainHost(r.Context(), req.AgentDomain, h.ssrfOpts); err != nil {
			return err
		}
	}
	validatedURLs, err := agenthub.ValidateBackupMasterURLs(r.Context(), req.BackupMasterURLs, h.ssrfOpts)
	if err != nil {
		return err
	}
	req.BackupMasterURLs = validatedURLs
	return nil
}

func (h *ServerHandler) createServer(w http.ResponseWriter, r *http.Request) {
	var req serverUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	if err := h.validateServerFields(r, &req); err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	rawToken, tokenHash, prefix, err := agenthub.GenerateToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	hmacSecret, err := agenthub.GenerateSecret()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	hmacEnc, err := h.enc.Encrypt(hmacSecret)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	expiresAt, _, err := parseFlexibleTimeField(req.ExpiresAt)
	if err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	rec := &agenthub.ServerRecord{
		Name:              req.Name,
		Host:              req.Host,
		AgentDomain:       req.AgentDomain,
		BackupMasterURLs:  req.BackupMasterURLs,
		GroupID:           req.GroupID,
		Role:              req.Role,
		CommMode:          req.CommMode,
		XrayMode:          req.XrayMode,
		TokenHash:         tokenHash,
		TokenPrefix:       prefix,
		HMACSecretEnc:     hmacEnc,
		Status:            agenthub.StatusOffline,
		Region:            req.Region,
		TrafficSource:     req.TrafficSource,
		TrafficUnit:       req.TrafficUnit,
		TrafficDirection:  req.TrafficDirection,
		TrafficLimitBytes: req.TrafficLimitBytes,
		ResetCycle:        req.ResetCycle,
		ResetDay:          req.ResetDay,
		SortOrder:         req.SortOrder,
		Remark:            req.Remark,
		ExpiresAt:         expiresAt,
	}
	if req.DDNSEnabled != nil {
		rec.DDNSEnabled = *req.DDNSEnabled
	}
	if req.IPv6Enabled != nil {
		rec.IPv6Enabled = *req.IPv6Enabled
	}
	if req.SelfStealEnabled != nil {
		rec.SelfStealEnabled = *req.SelfStealEnabled
	}
	if req.HideIP != nil {
		rec.HideIP = *req.HideIP
	}
	if req.RenewalPrice != nil {
		rec.RenewalPrice = *req.RenewalPrice
	}
	if req.RenewalCurrency != nil {
		rec.RenewalCurrency = strings.TrimSpace(*req.RenewalCurrency)
	}
	if req.RenewalCycle != nil {
		rec.RenewalCycle = strings.TrimSpace(*req.RenewalCycle)
	}
	if req.TrafficCalibratedBytes != nil {
		rec.TrafficCalibratedBytes = *req.TrafficCalibratedBytes
	}
	if err := h.store.CreateServer(r.Context(), rec); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	script := ""
	if h.masterURL != "" {
		script, _ = agenthub.GenerateInstallScript(rec, h.masterURL, rawToken, hmacSecret)
	}
	respondJSON(w, http.StatusCreated, map[string]any{
		"server":         rec,
		"agent_token":    rawToken,
		"hmac_secret":    hmacSecret,
		"install_script": script,
	})
}

func (h *ServerHandler) updateServer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	existing, err := h.store.GetServerByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, agenthub.ErrServerNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var req serverUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	if err := h.validateServerFields(r, &req); err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	wasXrayCapable := storage.ServerSupportsXray(existing.Role, existing.XrayMode)
	prevXrayMode := existing.XrayMode
	existing.Name = req.Name
	existing.Host = req.Host
	existing.AgentDomain = req.AgentDomain
	existing.BackupMasterURLs = req.BackupMasterURLs
	existing.GroupID = req.GroupID
	existing.Role = req.Role
	existing.CommMode = req.CommMode
	existing.XrayMode = req.XrayMode
	existing.Region = req.Region
	existing.TrafficSource = req.TrafficSource
	existing.TrafficUnit = req.TrafficUnit
	existing.TrafficDirection = req.TrafficDirection
	existing.TrafficLimitBytes = req.TrafficLimitBytes
	existing.ResetCycle = req.ResetCycle
	existing.ResetDay = req.ResetDay
	existing.SortOrder = req.SortOrder
	existing.Remark = req.Remark
	if req.DDNSEnabled != nil {
		existing.DDNSEnabled = *req.DDNSEnabled
	}
	if req.IPv6Enabled != nil {
		existing.IPv6Enabled = *req.IPv6Enabled
	}
	if req.SelfStealEnabled != nil {
		existing.SelfStealEnabled = *req.SelfStealEnabled
	}
	if req.HideIP != nil {
		existing.HideIP = *req.HideIP
	}
	if expiresAt, provided, err := parseFlexibleTimeField(req.ExpiresAt); err != nil {
		writeBadRequest(w, err.Error())
		return
	} else if provided {
		existing.ExpiresAt = expiresAt
	}
	if req.RenewalPrice != nil {
		existing.RenewalPrice = *req.RenewalPrice
	}
	if req.RenewalCurrency != nil {
		existing.RenewalCurrency = strings.TrimSpace(*req.RenewalCurrency)
	}
	if req.RenewalCycle != nil {
		existing.RenewalCycle = strings.TrimSpace(*req.RenewalCycle)
	}
	if req.TrafficCalibratedBytes != nil {
		existing.TrafficCalibratedBytes = *req.TrafficCalibratedBytes
	}
	if err := h.store.UpdateServer(r.Context(), existing); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if h.hub != nil {
		if syncErr := h.hub.SyncServerSessionPolicy(r.Context(), existing.ID); syncErr != nil {
			log.Printf("WARN: failed syncing session policy for server %d: %v", existing.ID, syncErr)
		}
	}
	nowXrayCapable := storage.ServerSupportsXray(existing.Role, existing.XrayMode)
	if wasXrayCapable && !nowXrayCapable {
		if h.nodeSyncer != nil {
			if syncErr := h.nodeSyncer.RemoveServerNodes(r.Context(), existing.ID); syncErr != nil {
				log.Printf("WARN: nodesync failed removing nodes for demoted server %d: %v", existing.ID, syncErr)
			}
		}
	} else if !wasXrayCapable && nowXrayCapable {
		if h.nodeSyncer != nil {
			if syncErr := h.nodeSyncer.ReconcileAll(r.Context()); syncErr != nil {
				log.Printf("WARN: nodesync failed reconciling nodes for promoted server %d: %v", existing.ID, syncErr)
			}
		}
		if h.onConfigChanged != nil {
			h.onConfigChanged(r.Context(), existing.ID)
		}
	} else if wasXrayCapable && nowXrayCapable && prevXrayMode != existing.XrayMode {
		if h.onConfigChanged != nil {
			h.onConfigChanged(r.Context(), existing.ID)
		}
	}
	respondJSON(w, http.StatusOK, existing)
}

func (h *ServerHandler) deleteServer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var nodeSyncErr string
	if h.nodeSyncer != nil {
		// Clean up managed nodes and routed exit child nodes before server cascade deletes xray_inbounds.
		if syncErr := h.nodeSyncer.RemoveServerNodes(r.Context(), id); syncErr != nil {
			log.Printf("WARN: nodesync failed removing nodes for server %d: %v", id, syncErr)
			nodeSyncErr = syncErr.Error()
		}
	}
	if err := h.store.DeleteServer(r.Context(), id); err != nil {
		if errors.Is(err, agenthub.ErrServerNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	resp := map[string]any{"deleted": true}
	if nodeSyncErr != "" {
		resp["node_sync_error"] = nodeSyncErr
	}
	respondJSON(w, http.StatusOK, resp)
}

func (h *ServerHandler) getLive(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	snap, found := h.hub.GetLiveSnapshot(id)
	if !found {
		respondJSON(w, http.StatusOK, map[string]any{"server_id": id, "connected": false, "online_users": map[string]any{}})
		return
	}
	respondJSON(w, http.StatusOK, snap)
}

func (h *ServerHandler) rotateToken(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	srv, err := h.store.GetServerByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	rawToken, tokenHash, prefix, err := agenthub.GenerateToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	hmacSecret, err := agenthub.GenerateSecret()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	hmacEnc, err := h.enc.Encrypt(hmacSecret)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err := h.store.RotateServerCredentials(r.Context(), id, tokenHash, prefix, hmacEnc); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	script := ""
	if h.masterURL != "" {
		script, _ = agenthub.GenerateInstallScript(srv, h.masterURL, rawToken, hmacSecret)
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"agent_token":    rawToken,
		"token_prefix":   prefix,
		"hmac_secret":    hmacSecret,
		"install_script": script,
	})
}

func (h *ServerHandler) dispatchErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, agenthub.ErrServerNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, agenthub.ErrRoleForbidden), errors.Is(err, agenthub.ErrOpNotAllowed):
		writeError(w, http.StatusForbidden, err)
	default:
		writeBadRequest(w, err.Error())
	}
}

func (h *ServerHandler) switchXrayMode(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var req agenthub.ModeSwitchPayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	for _, u := range req.GeodataURLs {
		if u != "" {
			if _, err := agenthub.ValidateExternalURL(r.Context(), u, h.ssrfOpts); err != nil {
				writeBadRequest(w, "invalid geodata URL: "+err.Error())
				return
			}
		}
	}
	msgID, err := h.hub.SwitchXrayMode(r.Context(), id, req)
	if err != nil {
		switch {
		case errors.Is(err, agenthub.ErrModeSwitchRejected):
			writeError(w, http.StatusConflict, err)
		case errors.Is(err, context.DeadlineExceeded):
			writeError(w, http.StatusGatewayTimeout, err)
		default:
			h.dispatchErr(w, err)
		}
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{"msg_id": msgID})
}

func (h *ServerHandler) syncConfig(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var req agenthub.ConfigSyncPayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	msgID, err := h.hub.SyncXrayConfig(r.Context(), id, req)
	if err != nil {
		h.dispatchErr(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{"msg_id": msgID})
}

func (h *ServerHandler) pushRateLimits(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var req agenthub.RateLimitPushPayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	msgID, err := h.hub.PushRateLimits(r.Context(), id, req)
	if err != nil {
		h.dispatchErr(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{"msg_id": msgID})
}

func (h *ServerHandler) deployNginx(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var req agenthub.NginxDeployPayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	msgID, err := h.hub.DeployNginx(r.Context(), id, req)
	if err != nil {
		h.dispatchErr(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{"msg_id": msgID})
}

func (h *ServerHandler) syncForwards(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var req agenthub.ForwardSyncPayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	msgID, err := h.hub.SyncForwards(r.Context(), id, req)
	if err != nil {
		h.dispatchErr(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{"msg_id": msgID})
}

func (h *ServerHandler) startOps(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var req struct {
		Op     string            `json:"op"`
		Params map[string]string `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	taskID, err := h.hub.StartOpsTask(r.Context(), id, strings.TrimSpace(req.Op), req.Params)
	if err != nil {
		h.dispatchErr(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{
		"task_id":    taskID,
		"stream_url": "/api/servers/" + strconv.FormatInt(id, 10) + "/ops/" + taskID + "/stream",
	})
}

func (h *ServerHandler) streamOps(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	taskID := strings.TrimSpace(r.PathValue("taskId"))
	if taskID == "" {
		writeBadRequest(w, "taskId is required")
		return
	}
	h.hub.HandleOpsStreamSSE(w, r, id, taskID)
}

type scannedInboundDTO struct {
	agenthub.ScannedInbound
	AlreadyManaged bool  `json:"already_managed"`
	PortConflict   bool  `json:"port_conflict"`
	ManagedID      int64 `json:"managed_id,omitempty"`
}

func (h *ServerHandler) scanInbounds(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	var req struct {
		IncludeUsers *bool `json:"include_users"`
		TimeoutSec   int   `json:"timeout_sec"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeBadRequest(w, "invalid request body")
			return
		}
	}
	includeUsers := true
	if req.IncludeUsers != nil {
		includeUsers = *req.IncludeUsers
	}
	timeout := 15 * time.Second
	if req.TimeoutSec > 0 && req.TimeoutSec <= 60 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	res, err := h.hub.ScanXrayInbounds(r.Context(), id, includeUsers, timeout)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			writeError(w, http.StatusGatewayTimeout, err)
			return
		}
		h.dispatchErr(w, err)
		return
	}

	byTag := make(map[string]xraywizard.InboundRecord)
	byPort := make(map[int]xraywizard.InboundRecord)
	if h.inbounds != nil {
		if list, lerr := h.inbounds.ListInbounds(r.Context(), id); lerr == nil {
			for _, inb := range list {
				byTag[inb.Tag] = inb
				if inb.Port > 0 {
					byPort[inb.Port] = inb
				}
			}
		}
	}

	items := make([]scannedInboundDTO, 0, len(res.Inbounds))
	for _, sc := range res.Inbounds {
		dto := scannedInboundDTO{ScannedInbound: sc}
		if existing, found := byTag[sc.Tag]; found {
			dto.AlreadyManaged = true
			dto.ManagedID = existing.ID
		}
		if portInb, found := byPort[sc.Port]; found && portInb.Tag != sc.Tag {
			dto.PortConflict = true
		}
		items = append(items, dto)
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"server_id": id,
		"inbounds":  items,
		"error":     res.Error,
	})
}

type claimInboundItem struct {
	Tag               string  `json:"tag"`
	Remark            string  `json:"remark"`
	Protocol          string  `json:"protocol"`
	Transport         string  `json:"transport"`
	Security          string  `json:"security"`
	Listen            string  `json:"listen"`
	Port              int     `json:"port"`
	PortRange         string  `json:"port_range"`
	SettingsJSON      string  `json:"settings_json"`
	StreamJSON        string  `json:"stream_json"`
	SniffingJSON      string  `json:"sniffing_json"`
	TrafficMultiplier float64 `json:"traffic_multiplier"`
	RateLimitMbps     float64 `json:"rate_limit_mbps"`
	Enabled           *bool   `json:"enabled"`
}

func (h *ServerHandler) claimInbounds(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	if h.inbounds == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("inbound store not configured"))
		return
	}
	if _, err := h.store.GetServerByID(r.Context(), id); err != nil {
		if errors.Is(err, agenthub.ErrServerNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var req struct {
		Inbounds []claimInboundItem `json:"inbounds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	if len(req.Inbounds) == 0 {
		writeBadRequest(w, "inbounds list is required")
		return
	}

	existingByTag := make(map[string]xraywizard.InboundRecord)
	if list, err := h.inbounds.ListInbounds(r.Context(), id); err == nil {
		for _, inb := range list {
			existingByTag[inb.Tag] = inb
		}
	}

	claimed := make([]xraywizard.InboundRecord, 0, len(req.Inbounds))
	skipped := make([]map[string]string, 0)
	syncErrors := make([]map[string]string, 0)
	syncErrTexts := make([]string, 0)
	for _, item := range req.Inbounds {
		tag := strings.TrimSpace(item.Tag)
		proto := strings.ToLower(strings.TrimSpace(item.Protocol))
		if tag == "" || proto == "" || item.Port <= 0 || item.Port > 65535 {
			skipped = append(skipped, map[string]string{"tag": tag, "reason": "invalid tag, protocol, or port"})
			continue
		}
		if _, exists := existingByTag[tag]; exists {
			skipped = append(skipped, map[string]string{"tag": tag, "reason": "already_managed"})
			continue
		}
		enabled := true
		if item.Enabled != nil {
			enabled = *item.Enabled
		}
		transport := strings.TrimSpace(item.Transport)
		if transport == "" {
			transport = "raw"
		}
		security := strings.TrimSpace(item.Security)
		if security == "" {
			security = "none"
		}
		listen := strings.TrimSpace(item.Listen)
		if listen == "" {
			listen = "0.0.0.0"
		}
		settingsJSON := strings.TrimSpace(item.SettingsJSON)
		if settingsJSON == "" {
			settingsJSON = "{}"
		}
		streamJSON := strings.TrimSpace(item.StreamJSON)
		if streamJSON == "" {
			streamJSON = "{}"
		}
		sniffingJSON := strings.TrimSpace(item.SniffingJSON)
		if sniffingJSON == "" {
			sniffingJSON = "{}"
		}
		mult := item.TrafficMultiplier
		if mult <= 0 {
			mult = 1.0
		}
		rec := &xraywizard.InboundRecord{
			ServerID:          id,
			Tag:               tag,
			Remark:            strings.TrimSpace(item.Remark),
			Protocol:          proto,
			Transport:         transport,
			Security:          security,
			Listen:            listen,
			Port:              item.Port,
			PortRange:         strings.TrimSpace(item.PortRange),
			SettingsJSON:      settingsJSON,
			StreamJSON:        streamJSON,
			SniffingJSON:      sniffingJSON,
			TrafficMultiplier: mult,
			RateLimitMbps:     item.RateLimitMbps,
			IsClaimed:         true,
			Enabled:           enabled,
		}
		if err := h.inbounds.CreateInbound(r.Context(), rec); err != nil {
			skipped = append(skipped, map[string]string{"tag": tag, "reason": err.Error()})
			continue
		}
		if h.nodeSyncer != nil {
			if syncErr := h.nodeSyncer.SyncInbound(r.Context(), rec.ID); syncErr != nil {
				log.Printf("WARN: nodesync failed after claiming inbound %d (%s): %v", rec.ID, tag, syncErr)
				syncErrors = append(syncErrors, map[string]string{"tag": tag, "error": syncErr.Error()})
				syncErrTexts = append(syncErrTexts, tag+": "+syncErr.Error())
			}
		}
		existingByTag[tag] = *rec
		claimed = append(claimed, *rec)
	}
	if h.onConfigChanged != nil && len(claimed) > 0 {
		h.onConfigChanged(r.Context(), id)
	}
	resp := map[string]any{
		"claimed": claimed,
		"skipped": skipped,
	}
	if len(syncErrors) > 0 {
		resp["node_sync_errors"] = syncErrors
		resp["node_sync_error"] = strings.Join(syncErrTexts, "; ")
	}
	respondJSON(w, http.StatusOK, resp)
}

func (h *ServerHandler) getAgentLogs(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	lines := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("lines")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			lines = n
		}
	}
	level := strings.TrimSpace(r.URL.Query().Get("level"))
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		query = strings.TrimSpace(r.URL.Query().Get("query"))
	}
	timeout := 10 * time.Second
	if raw := strings.TrimSpace(r.URL.Query().Get("timeout_sec")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 60 {
			timeout = time.Duration(n) * time.Second
		}
	}
	resp, err := h.hub.FetchAgentLogs(r.Context(), id, agenthub.AgentLogsRequest{
		Lines: lines,
		Level: level,
		Query: query,
	}, timeout)
	if err != nil {
		if errors.Is(err, agenthub.ErrServerNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			writeError(w, http.StatusGatewayTimeout, err)
			return
		}
		writeError(w, http.StatusBadGateway, err)
		return
	}
	respondJSON(w, http.StatusOK, resp)
}

type batchOpsResult struct {
	ServerID  int64  `json:"server_id"`
	Name      string `json:"name"`
	TaskID    string `json:"task_id,omitempty"`
	StreamURL string `json:"stream_url,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (h *ServerHandler) resolveBatchTargets(r *http.Request, serverIDs []int64, onlyOnline bool) ([]agenthub.ServerRecord, error) {
	all, err := h.store.ListServers(r.Context())
	if err != nil {
		return nil, err
	}
	filter := make(map[int64]bool, len(serverIDs))
	for _, id := range serverIDs {
		if id > 0 {
			filter[id] = true
		}
	}
	targets := make([]agenthub.ServerRecord, 0, len(all))
	for _, srv := range all {
		if len(filter) > 0 && !filter[srv.ID] {
			continue
		}
		if len(filter) == 0 && onlyOnline && !h.hub.IsServerConnected(srv.ID) && srv.Status != agenthub.StatusOnline {
			continue
		}
		targets = append(targets, srv)
	}
	return targets, nil
}

func (h *ServerHandler) runBatchOp(w http.ResponseWriter, r *http.Request, op string) {
	var req struct {
		ServerIDs []int64           `json:"server_ids"`
		Params    map[string]string `json:"params"`
		Version   string            `json:"version"`
		Source    string            `json:"source"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeBadRequest(w, "invalid request body")
			return
		}
	}
	params := make(map[string]string, len(req.Params)+2)
	for k, v := range req.Params {
		params[k] = v
	}
	if req.Version != "" {
		params["version"] = req.Version
	}
	if req.Source != "" {
		params["source"] = req.Source
	}
	targets, err := h.resolveBatchTargets(r, req.ServerIDs, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	results := make([]batchOpsResult, 0, len(targets))
	triggered, failed := 0, 0
	for _, srv := range targets {
		taskID, derr := h.hub.StartOpsTask(r.Context(), srv.ID, op, params)
		if derr != nil {
			results = append(results, batchOpsResult{ServerID: srv.ID, Name: srv.Name, Error: derr.Error()})
			failed++
			continue
		}
		results = append(results, batchOpsResult{
			ServerID:  srv.ID,
			Name:      srv.Name,
			TaskID:    taskID,
			StreamURL: "/api/servers/" + strconv.FormatInt(srv.ID, 10) + "/ops/" + taskID + "/stream",
		})
		triggered++
	}
	respondJSON(w, http.StatusAccepted, map[string]any{
		"op":        op,
		"triggered": triggered,
		"failed":    failed,
		"results":   results,
	})
}

func (h *ServerHandler) batchUpgrade(w http.ResponseWriter, r *http.Request) {
	h.runBatchOp(w, r, agenthub.OpAgentUpgrade)
}

func (h *ServerHandler) batchGeodata(w http.ResponseWriter, r *http.Request) {
	h.runBatchOp(w, r, agenthub.OpGeodataUpdate)
}

func (h *ServerHandler) batchAddFlags(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServerIDs []int64 `json:"server_ids"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeBadRequest(w, "invalid request body")
			return
		}
	}
	if h.nodeSyncer != nil {
		updatedServers, updatedNodes, err := h.nodeSyncer.AddFlagsToAll(r.Context(), req.ServerIDs)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"updated_servers": updatedServers,
			"updated_nodes":   updatedNodes,
		})
		return
	}
	targets, err := h.resolveBatchTargets(r, req.ServerIDs, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	updatedServers := 0
	for _, srv := range targets {
		newName := nodesync.EnsureFlagPrefix(srv.Name, srv.Region, srv.Host)
		if newName == srv.Name {
			continue
		}
		srv.Name = newName
		if err := h.store.UpdateServer(r.Context(), &srv); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		updatedServers++
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"updated_servers": updatedServers,
		"updated_nodes":   0,
	})
}
