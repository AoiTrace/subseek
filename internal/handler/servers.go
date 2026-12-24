package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
)

// ServerHandler manages remote servers, server groups, command dispatch, and SSE ops streams.
type ServerHandler struct {
	hub       *agenthub.Hub
	store     agenthub.ServerStore
	enc       agenthub.Encryptor
	masterURL string
	ssrfOpts  agenthub.SSRFOptions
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
	var opt agenthub.SSRFOptions
	if len(ssrfOpts) > 0 {
		opt = ssrfOpts[0]
	}
	h := &ServerHandler{hub: hub, store: store, enc: enc, masterURL: masterURL, ssrfOpts: opt}
	admin := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, fn)
	}

	// Agent protocol endpoints (authenticated by X-Subseek-Agent-Token + HMAC-SHA256 + Nonce).
	agenthub.RegisterAgentRoutes(mux, hub)

	// Server group CRUD (Admin).
	mux.Handle("GET /api/server-groups", admin(h.listGroups))
	mux.Handle("POST /api/server-groups", admin(h.createGroup))
	mux.Handle("PUT /api/server-groups/{id}", admin(h.updateGroup))
	mux.Handle("DELETE /api/server-groups/{id}", admin(h.deleteGroup))

	// Server CRUD & orchestration (Admin).
	mux.Handle("GET /api/servers", admin(h.listServers))
	mux.Handle("POST /api/servers", admin(h.createServer))
	mux.Handle("GET /api/servers/{id}", admin(h.getServer))
	mux.Handle("PUT /api/servers/{id}", admin(h.updateServer))
	mux.Handle("DELETE /api/servers/{id}", admin(h.deleteServer))
	mux.Handle("GET /api/servers/{id}/live", admin(h.getLive))
	mux.Handle("POST /api/servers/{id}/rotate-token", admin(h.rotateToken))
	mux.Handle("POST /api/servers/{id}/xray-mode", admin(h.switchXrayMode))
	mux.Handle("POST /api/servers/{id}/sync-config", admin(h.syncConfig))
	mux.Handle("POST /api/servers/{id}/ratelimit-push", admin(h.pushRateLimits))
	mux.Handle("POST /api/servers/{id}/nginx-deploy", admin(h.deployNginx))
	mux.Handle("POST /api/servers/{id}/forward-sync", admin(h.syncForwards))
	mux.Handle("POST /api/servers/{id}/ops", admin(h.startOps))
	mux.Handle("GET /api/servers/{id}/ops/{taskId}/stream", admin(h.streamOps))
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
	Name              string   `json:"name"`
	Host              string   `json:"host"`
	AgentDomain       string   `json:"agent_domain"`
	BackupMasterURLs  []string `json:"backup_master_urls"`
	GroupID           *int64   `json:"group_id"`
	Role              string   `json:"role"`
	CommMode          string   `json:"comm_mode"`
	XrayMode          string   `json:"xray_mode"`
	Region            string   `json:"region"`
	TrafficSource     string   `json:"traffic_source"`
	TrafficUnit       int      `json:"traffic_unit"`
	TrafficDirection  string   `json:"traffic_direction"`
	TrafficLimitBytes int64    `json:"traffic_limit_bytes"`
	ResetCycle        string   `json:"reset_cycle"`
	ResetDay          int      `json:"reset_day"`
	SortOrder         int      `json:"sort_order"`
	Remark            string   `json:"remark"`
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
	if err := h.store.UpdateServer(r.Context(), existing); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, existing)
}

func (h *ServerHandler) deleteServer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	if err := h.store.DeleteServer(r.Context(), id); err != nil {
		if errors.Is(err, agenthub.ErrServerNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"deleted": true})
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
		h.dispatchErr(w, err)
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
