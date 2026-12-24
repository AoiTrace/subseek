package mesh

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const maxBodyBytes = 1 << 20

// RegisterRoutes mounts admin mesh management routes and the public DERP map endpoint.
func (s *Service) RegisterRoutes(mux *http.ServeMux, requireAdmin func(http.Handler) http.Handler) {
	if mux == nil {
		panic("mesh.RegisterRoutes requires mux")
	}
	if requireAdmin == nil {
		requireAdmin = func(h http.Handler) http.Handler { return h }
	}

	mux.Handle("/api/admin/mesh/config", requireAdmin(http.HandlerFunc(s.handleConfig)))
	mux.Handle("/api/admin/mesh/status", requireAdmin(http.HandlerFunc(s.handleStatus)))
	mux.Handle("/api/admin/mesh/start", requireAdmin(http.HandlerFunc(s.handleStart)))
	mux.Handle("/api/admin/mesh/stop", requireAdmin(http.HandlerFunc(s.handleStop)))
	mux.Handle("/api/admin/mesh/preauth-keys", requireAdmin(http.HandlerFunc(s.handlePreAuthKeys)))
	mux.Handle("/api/admin/mesh/preauth-keys/", requireAdmin(http.HandlerFunc(s.handlePreAuthKeyItem)))
	mux.Handle("/api/admin/mesh/nodes", requireAdmin(http.HandlerFunc(s.handleNodes)))
	mux.Handle("/api/admin/mesh/nodes/", requireAdmin(http.HandlerFunc(s.handleNodeItem)))
	mux.Handle("/api/admin/mesh/acl", requireAdmin(http.HandlerFunc(s.handleACL)))
	mux.Handle("/api/admin/mesh/acl/validate", requireAdmin(http.HandlerFunc(s.handleACLValidate)))
	mux.Handle("/api/admin/mesh/join-command", requireAdmin(http.HandlerFunc(s.handleJoinCommand)))

	// Public DERP map endpoint (returns 404 when disabled or derp_enabled=false).
	mux.HandleFunc("/api/public/mesh/derp.json", s.handlePublicDERPMap)
}

func (s *Service) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := s.GetConfig(r.Context())
		if err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	case http.MethodPut:
		var req UpdateConfigRequest
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		cfg, err := s.UpdateConfig(r.Context(), req)
		if err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, s.Status(r.Context()))
}

func (s *Service) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	st, err := s.Start(r.Context())
	if err != nil {
		writeMeshError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Service) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	s.Stop()
	writeJSON(w, http.StatusOK, s.Status(r.Context()))
}

func (s *Service) handlePreAuthKeys(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		keys, err := s.ListPreAuthKeys(r.Context())
		if err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
	case http.MethodPost:
		var req CreatePreAuthKeyRequest
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := s.CreatePreAuthKey(r.Context(), req)
		if err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, res)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handlePreAuthKeyItem(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/admin/mesh/preauth-keys/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid key id"})
		return
	}
	if len(parts) == 2 && parts[1] == "revoke" {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if err := s.RevokePreAuthKey(r.Context(), id); err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if r.Method != http.MethodDelete {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if err := s.DeletePreAuthKey(r.Context(), id); err != nil {
		writeMeshError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleNodes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		nodes, err := s.ListNodes(r.Context())
		if err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
	case http.MethodPost:
		var req UpsertNodeRequest
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		n, err := s.CreateNode(r.Context(), req)
		if err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, n)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleNodeItem(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/admin/mesh/nodes/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid node id"})
		return
	}
	sub := ""
	if len(parts) > 1 {
		sub = parts[1]
	}
	switch sub {
	case "":
		switch r.Method {
		case http.MethodGet:
			n, err := s.GetNode(r.Context(), id)
			if err != nil {
				writeMeshError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, n)
		case http.MethodPut:
			var req UpsertNodeRequest
			if err := decodeJSON(r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			n, err := s.UpdateNode(r.Context(), id, req)
			if err != nil {
				writeMeshError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, n)
		case http.MethodDelete:
			if err := s.DeleteNode(r.Context(), id); err != nil {
				writeMeshError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
	case "approve":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req struct {
			ApprovedRoutes []string `json:"approved_routes"`
		}
		_ = decodeJSON(r, &req)
		n, err := s.ApproveNode(r.Context(), id, req.ApprovedRoutes)
		if err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, n)
	case "expire":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		n, err := s.ExpireNode(r.Context(), id)
		if err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, n)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (s *Service) handleACL(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := s.GetConfig(r.Context())
		if err != nil {
			writeMeshError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"acl_policy_json": cfg.ACLPolicyJSON})
	case http.MethodPut:
		var req struct {
			ACLPolicyJSON string `json:"acl_policy_json"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := s.UpdateACL(r.Context(), req.ACLPolicyJSON)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "validation": res})
			return
		}
		writeJSON(w, http.StatusOK, res)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleACLValidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		ACLPolicyJSON string `json:"acl_policy_json"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, ValidateACLPolicy(req.ACLPolicyJSON))
}

func (s *Service) handleJoinCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req JoinCommandRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	cfg, _ := s.GetConfig(r.Context())
	cmd := BuildJoinCommand(cfg.ServerURL, req)
	writeJSON(w, http.StatusOK, map[string]any{"command": cmd, "server_url": cfg.ServerURL})
}

func (s *Service) handlePublicDERPMap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	dm, err := s.GetDERPMap(r.Context())
	if err != nil {
		if errors.Is(err, ErrDERPDisabled) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeMeshError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, dm)
}

func writeMeshError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrDisabled), errors.Is(err, ErrDERPDisabled), errors.Is(err, ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, ErrBinaryNotFound):
		code = http.StatusFailedDependency
	case errors.Is(err, ErrInvalidConfig), errors.Is(err, ErrInvalidACL):
		code = http.StatusBadRequest
	case errors.Is(err, ErrConflict):
		code = http.StatusConflict
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func decodeJSON(r *http.Request, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
