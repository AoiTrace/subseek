package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
)

// RegisterRedeemCodeRoutes mounts admin redeem code management and user redemption endpoints onto mux.
func RegisterRedeemCodeRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository, svc *billing.Service) {
	if mux == nil || tokenStore == nil || userRepo == nil || svc == nil {
		panic("RegisterRedeemCodeRoutes requires mux, tokenStore, userRepo, and billing service")
	}

	mux.Handle("/api/admin/redeem-codes", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleAdminRedeemCodes(w, r, svc)
	})))
	mux.Handle("/api/admin/redeem-codes/", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleAdminRedeemCodeItem(w, r, svc)
	})))

	// User self-redemption (strict IDOR: always uses authenticated username from context)
	mux.Handle("/api/user/redeem", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleUserRedeem(w, r, svc)
	})))
}

func handleAdminRedeemCodes(w http.ResponseWriter, r *http.Request, svc *billing.Service) {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		batchTag := strings.TrimSpace(q.Get("batch_tag"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		codes, total, err := svc.ListRedeemCodes(r.Context(), batchTag, limit, offset)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"codes": codes, "total": total})
	case http.MethodPost:
		var req billing.GenerateRedeemCodesRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		req.CreatedBy = auth.UsernameFromContext(r.Context())
		codes, err := svc.GenerateRedeemCodes(r.Context(), req)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusCreated, map[string]any{"codes": codes, "count": len(codes)})
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func handleAdminRedeemCodeItem(w http.ResponseWriter, r *http.Request, svc *billing.Service) {
	tail := strings.TrimPrefix(r.URL.Path, "/api/admin/redeem-codes/")
	id, err := strconv.ParseInt(strings.Trim(tail, "/"), 10, 64)
	if err != nil || id <= 0 {
		writeBadRequest(w, "invalid redeem code id")
		return
	}
	switch r.Method {
	case http.MethodPut:
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
			writeBadRequest(w, "enabled boolean is required")
			return
		}
		if err := svc.SetRedeemCodeEnabled(r.Context(), id, *req.Enabled); err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"id": id, "enabled": *req.Enabled})
	case http.MethodDelete:
		if err := svc.DeleteRedeemCode(r.Context(), id); err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	default:
		methodNotAllowed(w, http.MethodPut, http.MethodDelete)
	}
}

func handleUserRedeem(w http.ResponseWriter, r *http.Request, svc *billing.Service) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	var req billing.RedeemRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid JSON payload")
		return
	}
	// Never trust caller-supplied username in body.
	req.Username = username
	result, err := svc.RedeemCode(r.Context(), req)
	if err != nil {
		if errors.Is(err, billing.ErrCodeExhausted) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeBillingError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}
