package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

// InboundNodeSyncer synchronizes xray_inbounds lifecycle events into the nodes table.
type InboundNodeSyncer interface {
	SyncInbound(ctx context.Context, inboundID int64) error
	RemoveInboundNodes(ctx context.Context, inboundID int64) error
}

// XrayInboundHandler serves the 31+ protocol wizard, inbound CRUD, load balancers, and routing compiler preview.
type XrayInboundHandler struct {
	inbounds        xraywizard.InboundStore
	userExits       xraywizard.UserExitStore
	hub             *agenthub.Hub
	nodeSyncer      InboundNodeSyncer
	onConfigChanged func(ctx context.Context, serverID int64)
}

// NewXrayInboundHandler constructs a configurable XrayInboundHandler.
func NewXrayInboundHandler(
	inboundStore xraywizard.InboundStore,
	userExitStore xraywizard.UserExitStore,
	hub *agenthub.Hub,
	onConfigChanged ...func(ctx context.Context, serverID int64),
) *XrayInboundHandler {
	if inboundStore == nil {
		panic("NewXrayInboundHandler requires non-nil inboundStore")
	}
	var cb func(ctx context.Context, serverID int64)
	if len(onConfigChanged) > 0 {
		cb = onConfigChanged[0]
	}
	return &XrayInboundHandler{inbounds: inboundStore, userExits: userExitStore, hub: hub, onConfigChanged: cb}
}

// WithNodeSyncer enables automatic inbound -> nodes synchronization on create, update, and delete.
func (h *XrayInboundHandler) WithNodeSyncer(syncer InboundNodeSyncer) *XrayInboundHandler {
	h.nodeSyncer = syncer
	return h
}

// RegisterRoutes mounts all Xray wizard, inbound, load balancer, and routing preview APIs.
func (h *XrayInboundHandler) RegisterRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository) {
	if tokenStore == nil || userRepo == nil {
		panic("XrayInboundHandler.RegisterRoutes requires non-nil tokenStore and userRepo")
	}
	admin := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, fn)
	}

	mux.Handle("GET /api/xray/matrix", admin(h.getMatrix))
	mux.Handle("POST /api/xray/preview", admin(h.previewInbound))
	mux.Handle("POST /api/xray/keygen/reality", admin(h.keygenReality))
	mux.Handle("POST /api/xray/keygen/wireguard", admin(h.keygenWireGuard))
	mux.Handle("POST /api/xray/keygen/ss2022", admin(h.keygenSS2022))

	mux.Handle("GET /api/xray/inbounds", admin(h.listInbounds))
	mux.Handle("POST /api/xray/inbounds", admin(h.createInbound))
	mux.Handle("POST /api/xray/inbounds/reconcile-nodes", admin(h.reconcileNodes))
	mux.Handle("GET /api/xray/inbounds/{id}", admin(h.getInbound))
	mux.Handle("PUT /api/xray/inbounds/{id}", admin(h.updateInbound))
	mux.Handle("DELETE /api/xray/inbounds/{id}", admin(h.deleteInbound))

	mux.Handle("GET /api/xray/load-balancers", admin(h.listLoadBalancers))
	mux.Handle("POST /api/xray/load-balancers", admin(h.createLoadBalancer))
	mux.Handle("PUT /api/xray/load-balancers/{id}", admin(h.updateLoadBalancer))
	mux.Handle("DELETE /api/xray/load-balancers/{id}", admin(h.deleteLoadBalancer))

	mux.Handle("GET /api/servers/{id}/xray-routing-preview", admin(h.previewServerRouting))
}

// RegisterXrayInboundRoutes mounts all Xray wizard, inbound, load balancer, and routing preview APIs.
func RegisterXrayInboundRoutes(
	mux *http.ServeMux,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	inboundStore xraywizard.InboundStore,
	userExitStore xraywizard.UserExitStore,
	hub *agenthub.Hub,
	onConfigChanged ...func(ctx context.Context, serverID int64),
) {
	if inboundStore == nil || tokenStore == nil || userRepo == nil {
		panic("RegisterXrayInboundRoutes requires non-nil inboundStore, tokenStore, and userRepo")
	}
	NewXrayInboundHandler(inboundStore, userExitStore, hub, onConfigChanged...).RegisterRoutes(mux, tokenStore, userRepo)
}

func (h *XrayInboundHandler) getMatrix(w http.ResponseWriter, _ *http.Request) {
	respondJSON(w, http.StatusOK, xraywizard.ListProtocolMatrix())
}

func (h *XrayInboundHandler) previewInbound(w http.ResponseWriter, r *http.Request) {
	var req xraywizard.BuildRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	res, err := xraywizard.PreviewInboundJSON(req)
	if err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, res)
}

func (h *XrayInboundHandler) keygenReality(w http.ResponseWriter, _ *http.Request) {
	priv, pub, err := xraywizard.GenerateRealityKeyPair()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	sid, err := xraywizard.GenerateShortID(8)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{
		"private_key": priv,
		"public_key":  pub,
		"short_id":    sid,
	})
}

func (h *XrayInboundHandler) keygenWireGuard(w http.ResponseWriter, _ *http.Request) {
	priv, pub, err := xraywizard.GenerateWireGuardKeyPair()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"private_key": priv, "public_key": pub})
}

func (h *XrayInboundHandler) keygenSS2022(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Method string `json:"method"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	key, err := xraywizard.GenerateSS2022Key(req.Method)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"key": key})
}

func (h *XrayInboundHandler) listInbounds(w http.ResponseWriter, r *http.Request) {
	var serverID int64
	if raw := r.URL.Query().Get("server_id"); raw != "" {
		serverID, _ = strconv.ParseInt(raw, 10, 64)
	}
	list, err := h.inbounds.ListInbounds(r.Context(), serverID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"inbounds": list})
}

func (h *XrayInboundHandler) getInbound(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid inbound id")
		return
	}
	rec, err := h.inbounds.GetInbound(r.Context(), id)
	if err != nil {
		if errors.Is(err, xraywizard.ErrInboundNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, rec)
}

type inboundCreateRequest struct {
	ServerID          int64                   `json:"server_id"`
	BuildRequest      xraywizard.BuildRequest `json:"build"`
	LandingServerID   *int64                  `json:"landing_server_id"`
	LandingBalancerID *int64                  `json:"landing_balancer_id"`
	TrafficMultiplier float64                 `json:"traffic_multiplier"`
	RateLimitMbps     float64                 `json:"rate_limit_mbps"`
	Enabled           *bool                   `json:"enabled"`
	DeployNginx       bool                    `json:"deploy_nginx"`
}

func (h *XrayInboundHandler) createInbound(w http.ResponseWriter, r *http.Request) {
	var req inboundCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	if req.ServerID <= 0 {
		writeBadRequest(w, "server_id is required")
		return
	}
	built, err := xraywizard.PreviewInboundJSON(req.BuildRequest)
	if err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	listen := req.BuildRequest.Listen
	if listen == "" {
		listen = "0.0.0.0"
	}
	tag := strings.TrimSpace(req.BuildRequest.Tag)
	if tag == "" {
		tag, _ = built.Inbound["tag"].(string)
	}
	rec := &xraywizard.InboundRecord{
		ServerID:          req.ServerID,
		Tag:               tag,
		Remark:            req.BuildRequest.Remark,
		Protocol:          built.Combination.Protocol,
		Transport:         built.Combination.Transport,
		Security:          built.Combination.Security,
		Listen:            listen,
		Port:              req.BuildRequest.Port,
		PortRange:         req.BuildRequest.PortRange,
		SettingsJSON:      built.SettingsJSON,
		StreamJSON:        built.StreamJSON,
		SniffingJSON:      built.SniffingJSON,
		SelfStealDomain:   built.SelfStealDomain,
		SelfStealSock:     built.SelfStealSockPath,
		LandingServerID:   req.LandingServerID,
		LandingBalancerID: req.LandingBalancerID,
		TrafficMultiplier: req.TrafficMultiplier,
		RateLimitMbps:     req.RateLimitMbps,
		Enabled:           enabled,
	}
	if err := h.inbounds.CreateInbound(r.Context(), rec); err != nil {
		if errors.Is(err, xraywizard.ErrInboundTagConflict) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	nginxMsgID := ""
	if req.DeployNginx && built.SelfStealNginxConfig != "" && h.hub != nil {
		if id, derr := h.hub.DeployNginx(r.Context(), req.ServerID, agenthub.NginxDeployPayload{
			SiteID:        "selfsteal-" + rec.Tag,
			Domain:        built.SelfStealDomain,
			ConfigContent: built.SelfStealNginxConfig,
			UnixSockPath:  built.SelfStealSockPath,
			Reload:        true,
		}); derr == nil {
			nginxMsgID = id
		}
	}
	var nodeSyncErr string
	if h.nodeSyncer != nil {
		if syncErr := h.nodeSyncer.SyncInbound(r.Context(), rec.ID); syncErr != nil {
			log.Printf("WARN: nodesync failed after creating inbound %d: %v", rec.ID, syncErr)
			nodeSyncErr = syncErr.Error()
		}
	}
	if h.onConfigChanged != nil {
		h.onConfigChanged(r.Context(), rec.ServerID)
	}
	resp := map[string]any{
		"inbound":          rec,
		"preview":          built,
		"nginx_deploy_msg": nginxMsgID,
	}
	if nodeSyncErr != "" {
		resp["node_sync_error"] = nodeSyncErr
	}
	respondJSON(w, http.StatusCreated, resp)
}

func (h *XrayInboundHandler) updateInbound(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid inbound id")
		return
	}
	existing, err := h.inbounds.GetInbound(r.Context(), id)
	if err != nil {
		if errors.Is(err, xraywizard.ErrInboundNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var req inboundCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	built, err := xraywizard.PreviewInboundJSON(req.BuildRequest)
	if err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	existing.Tag, _ = built.Inbound["tag"].(string)
	existing.Remark = req.BuildRequest.Remark
	existing.Protocol = built.Combination.Protocol
	existing.Transport = built.Combination.Transport
	existing.Security = built.Combination.Security
	existing.Port = req.BuildRequest.Port
	existing.PortRange = req.BuildRequest.PortRange
	existing.SettingsJSON = built.SettingsJSON
	existing.StreamJSON = built.StreamJSON
	existing.SniffingJSON = built.SniffingJSON
	existing.SelfStealDomain = built.SelfStealDomain
	existing.SelfStealSock = built.SelfStealSockPath
	existing.LandingServerID = req.LandingServerID
	existing.LandingBalancerID = req.LandingBalancerID
	if req.TrafficMultiplier > 0 {
		existing.TrafficMultiplier = req.TrafficMultiplier
	}
	existing.RateLimitMbps = req.RateLimitMbps
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}
	if err := h.inbounds.UpdateInbound(r.Context(), existing); err != nil {
		if errors.Is(err, xraywizard.ErrInboundTagConflict) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var nodeSyncErr string
	if h.nodeSyncer != nil {
		if syncErr := h.nodeSyncer.SyncInbound(r.Context(), existing.ID); syncErr != nil {
			log.Printf("WARN: nodesync failed after updating inbound %d: %v", existing.ID, syncErr)
			nodeSyncErr = syncErr.Error()
		}
	}
	if h.onConfigChanged != nil {
		h.onConfigChanged(r.Context(), existing.ServerID)
	}
	resp := map[string]any{"inbound": existing, "preview": built}
	if nodeSyncErr != "" {
		resp["node_sync_error"] = nodeSyncErr
	}
	respondJSON(w, http.StatusOK, resp)
}

func (h *XrayInboundHandler) deleteInbound(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid inbound id")
		return
	}
	existing, _ := h.inbounds.GetInbound(r.Context(), id)
	if err := h.inbounds.DeleteInbound(r.Context(), id); err != nil {
		if errors.Is(err, xraywizard.ErrInboundNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var nodeSyncErr string
	if h.nodeSyncer != nil {
		if syncErr := h.nodeSyncer.RemoveInboundNodes(r.Context(), id); syncErr != nil {
			log.Printf("WARN: nodesync failed removing nodes for inbound %d: %v", id, syncErr)
			nodeSyncErr = syncErr.Error()
		}
	}
	if h.onConfigChanged != nil && existing != nil {
		h.onConfigChanged(r.Context(), existing.ServerID)
	}
	resp := map[string]any{"deleted": true}
	if nodeSyncErr != "" {
		resp["node_sync_error"] = nodeSyncErr
	}
	respondJSON(w, http.StatusOK, resp)
}

func (h *XrayInboundHandler) reconcileNodes(w http.ResponseWriter, r *http.Request) {
	reconciler, ok := h.nodeSyncer.(interface{ ReconcileAll(context.Context) error })
	if !ok || reconciler == nil {
		writeError(w, http.StatusNotImplemented, errors.New("node sync reconciliation not configured"))
		return
	}
	if err := reconciler.ReconcileAll(r.Context()); err != nil {
		log.Printf("WARN: nodesync reconcile-nodes failed: %v", err)
		respondJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":              false,
			"reconciled":      false,
			"node_sync_error": err.Error(),
		})
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "reconciled": true})
}

func (h *XrayInboundHandler) listLoadBalancers(w http.ResponseWriter, r *http.Request) {
	list, err := h.inbounds.ListLoadBalancers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"load_balancers": list})
}

func validateLB(lb *xraywizard.LoadBalancerRecord) error {
	lb.Tag = strings.TrimSpace(lb.Tag)
	lb.Name = strings.TrimSpace(lb.Name)
	if lb.Tag == "" || lb.Name == "" {
		return errors.New("tag and name are required")
	}
	switch lb.Strategy {
	case "", "random", "roundRobin", "leastPing", "leastLoad":
	default:
		return errors.New("invalid load balancer strategy")
	}
	return nil
}

func (h *XrayInboundHandler) createLoadBalancer(w http.ResponseWriter, r *http.Request) {
	var lb xraywizard.LoadBalancerRecord
	if err := json.NewDecoder(r.Body).Decode(&lb); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	if err := validateLB(&lb); err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	if err := h.inbounds.CreateLoadBalancer(r.Context(), &lb); err != nil {
		if errors.Is(err, xraywizard.ErrLoadBalancerTagConflict) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusCreated, lb)
}

func (h *XrayInboundHandler) updateLoadBalancer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid load balancer id")
		return
	}
	var lb xraywizard.LoadBalancerRecord
	if err := json.NewDecoder(r.Body).Decode(&lb); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	lb.ID = id
	if err := validateLB(&lb); err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	if err := h.inbounds.UpdateLoadBalancer(r.Context(), &lb); err != nil {
		if errors.Is(err, xraywizard.ErrLoadBalancerNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		if errors.Is(err, xraywizard.ErrLoadBalancerTagConflict) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, lb)
}

func (h *XrayInboundHandler) deleteLoadBalancer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid load balancer id")
		return
	}
	if err := h.inbounds.DeleteLoadBalancer(r.Context(), id); err != nil {
		if errors.Is(err, xraywizard.ErrLoadBalancerNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *XrayInboundHandler) previewServerRouting(w http.ResponseWriter, r *http.Request) {
	serverID, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid server id")
		return
	}
	inbs, err := h.inbounds.ListInbounds(r.Context(), serverID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	lbs, err := h.inbounds.ListLoadBalancers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var exits []xraywizard.UserExitRecord
	var decryptFn func(string) (string, error)
	if h.userExits != nil {
		exits, err = h.userExits.ListUserExits(r.Context(), "")
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		decryptFn = h.userExits.DecryptTargetConfig
	}
	compiled, err := xraywizard.CompileServerRouting(xraywizard.RoutingCompileInput{
		ServerID:      serverID,
		Inbounds:      inbs,
		LoadBalancers: lbs,
		UserExits:     exits,
		LandingTags:   map[int64]string{},
		DecryptFunc:   decryptFn,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, compiled)
}
