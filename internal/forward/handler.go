package forward

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/AoiTrace/subseek/internal/auth"
)

const maxRequestBodyBytes = 2 << 20 // 2 MiB

// RegisterRoutes mounts all Admin forward-orchestration and User /my-forward routes onto mux.
func RegisterRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository, svc *Service) {
	if mux == nil || tokenStore == nil || userRepo == nil || svc == nil {
		panic("forward.RegisterRoutes requires non-nil mux, tokenStore, userRepo, and svc")
	}
	admin := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, fn)
	}
	user := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireToken(tokenStore, fn)
	}

	// Admin endpoints
	mux.Handle("GET /api/admin/forward/resources", admin(func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.GetResources(r.Context())
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))
	mux.Handle("GET /api/admin/forward/chains", admin(func(w http.ResponseWriter, r *http.Request) {
		chains, err := svc.ListChains(r.Context())
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"chains": chains})
	}))
	mux.Handle("POST /api/admin/forward/chains/validate", admin(func(w http.ResponseWriter, r *http.Request) {
		var req ChainUpsertRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
			return
		}
		chainID := strings.TrimSpace(r.URL.Query().Get("chain_id"))
		report, err := svc.ValidateChainRequest(r.Context(), chainID, req)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	}))
	mux.Handle("POST /api/admin/forward/chains", admin(func(w http.ResponseWriter, r *http.Request) {
		var req ChainUpsertRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
			return
		}
		chain, report, err := svc.CreateChain(r.Context(), req)
		if err != nil {
			if errors.Is(err, ErrTopologyInvalid) {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "validation": report})
				return
			}
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"chain": chain, "validation": report})
	}))
	mux.Handle("GET /api/admin/forward/chains/{id}", admin(func(w http.ResponseWriter, r *http.Request) {
		chain, err := svc.GetChain(r.Context(), r.PathValue("id"))
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, chain)
	}))
	mux.Handle("PUT /api/admin/forward/chains/{id}", admin(func(w http.ResponseWriter, r *http.Request) {
		var req ChainUpsertRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
			return
		}
		chain, report, err := svc.UpdateChain(r.Context(), r.PathValue("id"), req)
		if err != nil {
			if errors.Is(err, ErrTopologyInvalid) {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "validation": report})
				return
			}
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"chain": chain, "validation": report})
	}))
	mux.Handle("DELETE /api/admin/forward/chains/{id}", admin(func(w http.ResponseWriter, r *http.Request) {
		if err := svc.DeleteChain(r.Context(), r.PathValue("id")); err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	mux.Handle("POST /api/admin/forward/chains/{id}/sync", admin(func(w http.ResponseWriter, r *http.Request) {
		chain, err := svc.SyncChain(r.Context(), r.PathValue("id"))
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, chain)
	}))
	mux.Handle("POST /api/admin/forward/chains/{id}/dns", admin(func(w http.ResponseWriter, r *http.Request) {
		var req DNSBindRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
			return
		}
		chain, err := svc.BindChainDNS(r.Context(), r.PathValue("id"), req)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, chain)
	}))
	mux.Handle("POST /api/admin/forward/chains/{id}/dns/verify", admin(func(w http.ResponseWriter, r *http.Request) {
		res, err := svc.VerifyChainDNS(r.Context(), r.PathValue("id"))
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))
	mux.Handle("POST /api/admin/forward/chains/{id}/dns/sync", admin(func(w http.ResponseWriter, r *http.Request) {
		chain, err := svc.SyncChainDNS(r.Context(), r.PathValue("id"))
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, chain)
	}))
	mux.Handle("POST /api/admin/forward/chains/{id}/probe", admin(func(w http.ResponseWriter, r *http.Request) {
		var req ChainProbeRequest
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeJSON(w, r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
				return
			}
		}
		rep, err := svc.ProbeChain(r.Context(), r.PathValue("id"), req)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rep)
	}))
	mux.Handle("POST /api/admin/forward/chains/{id}/iperf3", admin(func(w http.ResponseWriter, r *http.Request) {
		var req ChainIperf3Request
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeJSON(w, r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
				return
			}
		}
		rep, err := svc.RunChainIperf3(r.Context(), r.PathValue("id"), req)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rep)
	}))
	mux.Handle("GET /api/admin/forward/chains/{id}/tests", admin(func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		tests, err := svc.ListLinkTests(r.Context(), r.PathValue("id"), limit)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tests": tests})
	}))
	mux.Handle("GET /api/admin/forward/rules", admin(func(w http.ResponseWriter, r *http.Request) {
		serverID, _ := strconv.ParseInt(r.URL.Query().Get("server_id"), 10, 64)
		rules, err := svc.ListRules(r.Context(), r.URL.Query().Get("chain_id"), r.URL.Query().Get("owner"), serverID)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
	}))
	mux.Handle("GET /api/admin/forward/tunnels", admin(func(w http.ResponseWriter, r *http.Request) {
		tunnels, err := svc.ListTunnels(r.Context(), r.URL.Query().Get("chain_id"))
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tunnels": tunnels})
	}))

	// User self-forward endpoints (strictly scoped to authenticated username)
	mux.Handle("GET /api/user/forward/quota", user(func(w http.ResponseWriter, r *http.Request) {
		username := auth.UsernameFromContext(r.Context())
		resp, err := svc.GetUserQuota(r.Context(), username)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}))
	mux.Handle("GET /api/user/forward/rules", user(func(w http.ResponseWriter, r *http.Request) {
		username := auth.UsernameFromContext(r.Context())
		rules, err := svc.ListUserRules(r.Context(), username)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
	}))
	mux.Handle("POST /api/user/forward/rules", user(func(w http.ResponseWriter, r *http.Request) {
		username := auth.UsernameFromContext(r.Context())
		var req UserRuleUpsertRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
			return
		}
		rule, err := svc.CreateUserRule(r.Context(), username, req)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, rule)
	}))
	mux.Handle("PUT /api/user/forward/rules/{id}", user(func(w http.ResponseWriter, r *http.Request) {
		username := auth.UsernameFromContext(r.Context())
		var req UserRuleUpsertRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
			return
		}
		rule, err := svc.UpdateUserRule(r.Context(), username, r.PathValue("id"), req)
		if err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rule)
	}))
	mux.Handle("DELETE /api/user/forward/rules/{id}", user(func(w http.ResponseWriter, r *http.Request) {
		username := auth.UsernameFromContext(r.Context())
		if err := svc.DeleteUserRule(r.Context(), username, r.PathValue("id")); err != nil {
			writeForwardError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeForwardError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrForbidden), errors.Is(err, ErrQuotaExceeded), errors.Is(err, ErrPackageInactive):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrTopologyInvalid):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrSSRFBlocked), errors.Is(err, ErrInvalidInput), errors.Is(err, ErrUnsupported):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrDispatcherUnset):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrDNSFailed):
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}
