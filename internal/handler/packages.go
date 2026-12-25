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

// RegisterPackageRoutes mounts package template, user package carpooling,
// and user self-service package endpoints onto mux.
func RegisterPackageRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository, svc *billing.Service) {
	if mux == nil || tokenStore == nil || userRepo == nil || svc == nil {
		panic("RegisterPackageRoutes requires mux, tokenStore, userRepo, and billing service")
	}

	// Admin endpoints
	mux.Handle("/api/admin/packages", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleAdminPackages(w, r, svc)
	})))
	mux.Handle("/api/admin/packages/enforce", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		report, err := svc.ScanAndEnforce(r.Context())
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, report)
	})))
	mux.Handle("/api/admin/packages/", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleAdminPackageItem(w, r, svc)
	})))
	mux.Handle("/api/admin/user-packages", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleAdminUserPackages(w, r, svc)
	})))
	mux.Handle("/api/admin/user-packages/", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleAdminUserPackageItem(w, r, svc)
	})))

	// User endpoints (strict IDOR protection: username always sourced from auth context)
	mux.Handle("/api/user/packages", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleUserPackages(w, r, svc)
	})))
	mux.Handle("/api/user/packages/", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleUserPackageItem(w, r, svc)
	})))
}

func handleAdminPackages(w http.ResponseWriter, r *http.Request, svc *billing.Service) {
	switch r.Method {
	case http.MethodGet:
		includeDisabled := r.URL.Query().Get("include_disabled") != "false" && r.URL.Query().Get("include_disabled") != "0"
		pkgs, err := svc.ListPackages(r.Context(), includeDisabled)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"packages": pkgs})
	case http.MethodPost:
		var req billing.Package
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		created, err := svc.CreatePackage(r.Context(), req)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusCreated, created)
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func handleAdminPackageItem(w http.ResponseWriter, r *http.Request, svc *billing.Service) {
	tail := strings.TrimPrefix(r.URL.Path, "/api/admin/packages/")
	parts := strings.Split(strings.Trim(tail, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeBadRequest(w, "missing package id")
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeBadRequest(w, "invalid package id")
		return
	}

	if len(parts) == 2 && parts[1] == "nodes" {
		switch r.Method {
		case http.MethodGet:
			nodes, err := svc.ListPackageNodesAdmin(r.Context(), id)
			if err != nil {
				writeBillingError(w, err)
				return
			}
			respondJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
		case http.MethodPut:
			var req struct {
				Nodes []billing.PackageNodeSetting `json:"nodes"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeBadRequest(w, "invalid JSON payload")
				return
			}
			if err := svc.SetPackageNodes(r.Context(), id, req.Nodes); err != nil {
				writeBillingError(w, err)
				return
			}
			nodes, err := svc.ListPackageNodesAdmin(r.Context(), id)
			if err != nil {
				writeBillingError(w, err)
				return
			}
			respondJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
		default:
			methodNotAllowed(w, http.MethodGet, http.MethodPut)
		}
		return
	}
	if len(parts) != 1 {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}

	switch r.Method {
	case http.MethodGet:
		pkg, err := svc.GetPackage(r.Context(), id)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, pkg)
	case http.MethodPut:
		var req billing.Package
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		req.ID = id
		updated, err := svc.UpdatePackage(r.Context(), req)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, updated)
	case http.MethodDelete:
		if err := svc.DeletePackage(r.Context(), id); err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPut, http.MethodDelete)
	}
}

func handleAdminUserPackages(w http.ResponseWriter, r *http.Request, svc *billing.Service) {
	switch r.Method {
	case http.MethodGet:
		username := strings.TrimSpace(r.URL.Query().Get("username"))
		list, err := svc.ListUserPackages(r.Context(), username)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"user_packages": list})
	case http.MethodPost:
		var req billing.BindUserPackageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		created, err := svc.BindUserPackage(r.Context(), req)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusCreated, created)
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func handleAdminUserPackageItem(w http.ResponseWriter, r *http.Request, svc *billing.Service) {
	tail := strings.TrimPrefix(r.URL.Path, "/api/admin/user-packages/")
	parts := strings.Split(strings.Trim(tail, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeBadRequest(w, "missing user_package id")
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeBadRequest(w, "invalid user_package id")
		return
	}

	if len(parts) == 2 && parts[1] == "renew" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		var req billing.RenewUserPackageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		updated, err := svc.RenewUserPackage(r.Context(), id, req)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, updated)
		return
	}
	if len(parts) == 2 && parts[1] == "reset-credentials" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		var req struct {
			RotateShortCode bool `json:"rotate_short_code"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		updated, err := svc.ResetUserPackageCredentials(r.Context(), id, req.RotateShortCode)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, updated)
		return
	}
	if len(parts) != 1 {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}

	switch r.Method {
	case http.MethodGet:
		up, err := svc.GetUserPackage(r.Context(), id)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, up)
	case http.MethodPut:
		var req billing.UpdateUserPackageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		updated, err := svc.UpdateUserPackage(r.Context(), id, req)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, updated)
	case http.MethodDelete:
		if err := svc.DeleteUserPackage(r.Context(), id); err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPut, http.MethodDelete)
	}
}

func handleUserPackages(w http.ResponseWriter, r *http.Request, svc *billing.Service) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	// Never trust query parameter username — always use authenticated caller.
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	list, err := svc.ListUserPackages(r.Context(), username)
	if err != nil {
		writeBillingError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"packages": list})
}

func handleUserPackageItem(w http.ResponseWriter, r *http.Request, svc *billing.Service) {
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return
	}
	tail := strings.TrimPrefix(r.URL.Path, "/api/user/packages/")
	parts := strings.Split(strings.Trim(tail, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeBadRequest(w, "missing package instance id")
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeBadRequest(w, "invalid package instance id")
		return
	}

	up, err := svc.GetUserPackage(r.Context(), id)
	if err != nil {
		writeBillingError(w, err)
		return
	}
	// Strict IDOR protection.
	if up.Username != username {
		writeError(w, http.StatusForbidden, errors.New("forbidden"))
		return
	}

	if len(parts) == 2 && parts[1] == "reset-credentials" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		var req struct {
			RotateShortCode bool `json:"rotate_short_code"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		updated, err := svc.ResetUserPackageCredentials(r.Context(), id, req.RotateShortCode)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, updated)
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}

	if len(parts) == 2 && parts[1] == "nodes" {
		bundle, err := svc.BuildUserPackageSubscriptionBundle(r.Context(), id)
		if err != nil {
			writeBillingError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, bundle)
		return
	}
	if len(parts) != 1 {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	respondJSON(w, http.StatusOK, up)
}

func writeBillingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, billing.ErrNotFound), errors.Is(err, billing.ErrCodeNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, billing.ErrForbidden):
		writeError(w, http.StatusForbidden, err)
	case errors.Is(err, billing.ErrInvalidInput),
		errors.Is(err, billing.ErrCodeDisabled),
		errors.Is(err, billing.ErrCodeExpired),
		errors.Is(err, billing.ErrCodeExhausted),
		errors.Is(err, billing.ErrPackageDisabled):
		writeError(w, http.StatusBadRequest, err)
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}
