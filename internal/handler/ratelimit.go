package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/ratelimit"
)

// RegisterRateLimitRoutes mounts admin-only SpeedMonitor rule, audit, manual release,
// and real-time ratelimit.push endpoints onto mux.
func RegisterRateLimitRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository, svc *ratelimit.Service) {
	if mux == nil || tokenStore == nil || userRepo == nil || svc == nil {
		panic("RegisterRateLimitRoutes requires mux, tokenStore, userRepo, and ratelimit service")
	}

	mux.Handle("/api/admin/ratelimit/rules", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleRateLimitRules(w, r, svc)
	})))
	mux.Handle("/api/admin/ratelimit/rules/", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleRateLimitRuleItem(w, r, svc)
	})))
	mux.Handle("/api/admin/ratelimit/audits", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleRateLimitAudits(w, r, svc)
	})))
	mux.Handle("/api/admin/ratelimit/active", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"active_limits": svc.ListActiveTempLimits()})
	})))
	mux.Handle("/api/admin/ratelimit/release", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		var req struct {
			UserPackageID int64 `json:"user_package_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.UserPackageID <= 0 {
			writeBadRequest(w, "valid user_package_id is required")
			return
		}
		audit, err := svc.ReleaseTempLimit(r.Context(), req.UserPackageID, auth.UsernameFromContext(r.Context()))
		if err != nil {
			writeRateLimitError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, audit)
	})))
	mux.Handle("/api/admin/ratelimit/push", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		var req struct {
			UserPackageID int64 `json:"user_package_id"`
			PackageID     int64 `json:"package_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		var err error
		switch {
		case req.UserPackageID > 0:
			err = svc.PushUserPackage(r.Context(), req.UserPackageID)
		case req.PackageID > 0:
			err = svc.PushPackage(r.Context(), req.PackageID)
		default:
			writeBadRequest(w, "user_package_id or package_id is required")
			return
		}
		if err != nil {
			writeRateLimitError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"pushed": true})
	})))
}

func handleRateLimitRules(w http.ResponseWriter, r *http.Request, svc *ratelimit.Service) {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		scope := strings.TrimSpace(q.Get("scope"))
		var scopeID *int64
		if raw := strings.TrimSpace(q.Get("scope_id")); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				writeBadRequest(w, "invalid scope_id")
				return
			}
			scopeID = &v
		}
		rules, err := svc.ListRules(r.Context(), scope, scopeID)
		if err != nil {
			writeRateLimitError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"rules": rules})
	case http.MethodPost:
		var req ratelimit.Rule
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		created, err := svc.CreateRule(r.Context(), req)
		if err != nil {
			writeRateLimitError(w, err)
			return
		}
		respondJSON(w, http.StatusCreated, created)
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func handleRateLimitRuleItem(w http.ResponseWriter, r *http.Request, svc *ratelimit.Service) {
	tail := strings.TrimPrefix(r.URL.Path, "/api/admin/ratelimit/rules/")
	id, err := strconv.ParseInt(strings.Trim(tail, "/"), 10, 64)
	if err != nil || id <= 0 {
		writeBadRequest(w, "invalid rule id")
		return
	}
	switch r.Method {
	case http.MethodPut:
		var req ratelimit.Rule
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON payload")
			return
		}
		req.ID = id
		updated, err := svc.UpdateRule(r.Context(), req)
		if err != nil {
			writeRateLimitError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, updated)
	case http.MethodDelete:
		if err := svc.DeleteRule(r.Context(), id); err != nil {
			writeRateLimitError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	default:
		methodNotAllowed(w, http.MethodPut, http.MethodDelete)
	}
}

func handleRateLimitAudits(w http.ResponseWriter, r *http.Request, svc *ratelimit.Service) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	q := r.URL.Query()
	upID, _ := strconv.ParseInt(q.Get("user_package_id"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	audits, total, err := svc.ListAudits(r.Context(), ratelimit.AuditFilter{
		Username:      strings.TrimSpace(q.Get("username")),
		UserPackageID: upID,
		Action:        strings.TrimSpace(q.Get("action")),
		Limit:         limit,
		Offset:        offset,
	})
	if err != nil {
		writeRateLimitError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"audits": audits, "total": total})
}

func writeRateLimitError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ratelimit.ErrNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, ratelimit.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err)
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}
