package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

// RealityDomainHandler manages the shared Reality domain pool and 16-concurrency batch probing.
type RealityDomainHandler struct {
	pool *xraywizard.RealityPoolService
}

// RegisterRealityDomainRoutes mounts Reality domain pool CRUD and probe endpoints (Admin only).
func RegisterRealityDomainRoutes(
	mux *http.ServeMux,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	pool *xraywizard.RealityPoolService,
) {
	if pool == nil || tokenStore == nil || userRepo == nil {
		panic("RegisterRealityDomainRoutes requires non-nil pool, tokenStore, and userRepo")
	}
	h := &RealityDomainHandler{pool: pool}
	admin := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, fn)
	}

	mux.Handle("GET /api/reality/domains", admin(h.listDomains))
	mux.Handle("POST /api/reality/domains", admin(h.createDomain))
	mux.Handle("PUT /api/reality/domains/{id}", admin(h.updateDomain))
	mux.Handle("DELETE /api/reality/domains/{id}", admin(h.deleteDomain))
	mux.Handle("POST /api/reality/domains/probe", admin(h.probeDomains))
}

func (h *RealityDomainHandler) listDomains(w http.ResponseWriter, r *http.Request) {
	list, err := h.pool.Store().ListRealityDomains(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"domains": list})
}

func (h *RealityDomainHandler) createDomain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Domain     string `json:"domain"`
		RegionHint string `json:"region_hint"`
		Category   string `json:"category"`
		Enabled    *bool  `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	req.Domain = strings.TrimSpace(req.Domain)
	if err := h.pool.ValidateDomain(r.Context(), req.Domain); err != nil {
		writeBadRequest(w, "invalid or blocked domain: "+err.Error())
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	rec := &xraywizard.RealityDomainRecord{
		Domain:     req.Domain,
		RegionHint: req.RegionHint,
		Category:   req.Category,
		Enabled:    enabled,
	}
	if err := h.pool.Store().CreateRealityDomain(r.Context(), rec); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusCreated, rec)
}

func (h *RealityDomainHandler) updateDomain(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid domain id")
		return
	}
	var req struct {
		Domain     string `json:"domain"`
		RegionHint string `json:"region_hint"`
		Category   string `json:"category"`
		Enabled    bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	req.Domain = strings.TrimSpace(req.Domain)
	if err := h.pool.ValidateDomain(r.Context(), req.Domain); err != nil {
		writeBadRequest(w, "invalid or blocked domain: "+err.Error())
		return
	}
	rec := &xraywizard.RealityDomainRecord{
		ID:         id,
		Domain:     req.Domain,
		RegionHint: req.RegionHint,
		Category:   req.Category,
		Enabled:    req.Enabled,
	}
	if err := h.pool.Store().UpdateRealityDomain(r.Context(), rec); err != nil {
		if errors.Is(err, xraywizard.ErrRealityDomainNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, rec)
}

func (h *RealityDomainHandler) deleteDomain(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid domain id")
		return
	}
	if err := h.pool.Store().DeleteRealityDomain(r.Context(), id); err != nil {
		if errors.Is(err, xraywizard.ErrRealityDomainNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *RealityDomainHandler) probeDomains(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServerID    *int64  `json:"server_id"`
		DomainIDs   []int64 `json:"domain_ids"`
		Concurrency int     `json:"concurrency"`
		TimeoutMs   int     `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	results, err := h.pool.ProbeBatch(r.Context(), req.ServerID, req.DomainIDs, req.Concurrency, req.TimeoutMs)
	if err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"results": results})
}
