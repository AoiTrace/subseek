package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// RegisterRoutes registers MCP admin APIs, scoped token CRUD, and the /mcp Streamable HTTP endpoint.
func (s *Service) RegisterRoutes(mux *http.ServeMux, requireAdmin func(http.Handler) http.Handler) {
	if mux == nil {
		panic("mcp.RegisterRoutes requires mux")
	}
	if requireAdmin == nil {
		requireAdmin = func(h http.Handler) http.Handler { return h }
	}

	mux.Handle("/api/admin/mcp/config", requireAdmin(http.HandlerFunc(s.handleConfig)))
	mux.Handle("/api/admin/mcp/scopes", requireAdmin(http.HandlerFunc(s.handleScopes)))
	mux.Handle("/api/admin/mcp/snippets", requireAdmin(http.HandlerFunc(s.handleSnippets)))
	mux.Handle("/api/admin/api-tokens", requireAdmin(http.HandlerFunc(s.handleTokens)))
	mux.Handle("/api/admin/api-tokens/", requireAdmin(http.HandlerFunc(s.handleTokenItem)))

	mux.HandleFunc("/mcp", s.handleMCP)
}

func (s *Service) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := s.GetConfig(r.Context())
		if err != nil {
			writeMCPError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":         cfg.Enabled,
			"server_name":     cfg.ServerName,
			"session_ttl_sec": cfg.SessionTTLSec,
			"active_sessions": s.ActiveSessions(),
			"updated_at":      cfg.UpdatedAt,
		})
	case http.MethodPut:
		var req UpdateConfigRequest
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		cfg, err := s.UpdateConfig(r.Context(), req)
		if err != nil {
			writeMCPError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":         cfg.Enabled,
			"server_name":     cfg.ServerName,
			"session_ttl_sec": cfg.SessionTTLSec,
			"active_sessions": s.ActiveSessions(),
			"updated_at":      cfg.UpdatedAt,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleScopes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scopes": AllScopes})
}

func (s *Service) handleSnippets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	scheme := "https"
	if r.TLS == nil && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "http"
	}
	endpoint := fmt.Sprintf("%s://%s/mcp", scheme, r.Host)
	writeJSON(w, http.StatusOK, map[string]any{
		"endpoint": endpoint,
		"claude_code": map[string]any{
			"mcpServers": map[string]any{
				"subseek": map[string]any{
					"type": "http",
					"url":  endpoint,
					"headers": map[string]string{
						"Authorization": "Bearer ssk_<YOUR_TOKEN>",
					},
				},
			},
		},
		"cursor": map[string]any{
			"mcpServers": map[string]any{
				"subseek": map[string]any{
					"url": endpoint,
					"headers": map[string]string{
						"Authorization": "Bearer ssk_<YOUR_TOKEN>",
					},
				},
			},
		},
		"codex_toml": fmt.Sprintf("[mcp_servers.subseek]\nurl = %q\nbearer_token_env_var = \"SUBSEEK_MCP_TOKEN\"\n", endpoint),
	})
}

func (s *Service) handleTokens(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list, err := s.ListTokens(r.Context())
		if err != nil {
			writeMCPError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tokens": list})
	case http.MethodPost:
		var req CreateTokenRequest
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := s.CreateToken(r.Context(), req)
		if err != nil {
			writeMCPError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, res)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleTokenItem(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/admin/api-tokens/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid token id"})
		return
	}
	if len(parts) == 2 && parts[1] == "revoke" {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if err := s.RevokeToken(r.Context(), id); err != nil {
			writeMCPError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": true})
		return
	}
	switch r.Method {
	case http.MethodGet:
		tok, err := s.GetToken(r.Context(), id)
		if err != nil {
			writeMCPError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, tok)
	case http.MethodDelete:
		if err := s.DeleteToken(r.Context(), id); err != nil {
			writeMCPError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleMCP(w http.ResponseWriter, r *http.Request) {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	accept := strings.ToLower(r.Header.Get("Accept"))

	// Friendly browser redirect to the MCP management console.
	if r.Method == http.MethodGet && authHeader == "" && strings.Contains(accept, "text/html") {
		http.Redirect(w, r, "/mcp-center", http.StatusFound)
		return
	}

	cfg, err := s.GetConfig(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32603, Message: err.Error()}})
		return
	}
	if !cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32000, Message: ErrDisabled.Error()}})
		return
	}

	rawToken := extractBearerToken(authHeader)
	tok, err := s.AuthenticateToken(r.Context(), rawToken, extractClientIP(r.RemoteAddr))
	if err != nil {
		status := http.StatusUnauthorized
		if errors.Is(err, ErrForbidden) {
			status = http.StatusForbidden
		}
		writeJSON(w, status, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32001, Message: err.Error()}})
		return
	}
	if !hasScope(tok.Scopes, ScopeMCPConnect) {
		writeJSON(w, http.StatusForbidden, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32003, Message: "forbidden: missing required scope mcp:connect"}})
		return
	}

	sessionID := strings.TrimSpace(r.Header.Get(HeaderSessionID))

	switch r.Method {
	case http.MethodDelete:
		if !s.deleteSession(sessionID, tok.ID) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": ErrSessionGone.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)

	case http.MethodGet:
		if sessionID != "" && !s.validSession(sessionID, tok.ID) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": ErrSessionGone.Error()})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		flusher, ok := w.(http.Flusher)
		fmt.Fprintf(w, "event: ready\ndata: {\"server\":%q,\"protocol\":%q}\n\n", cfg.ServerName, ProtocolVersion)
		if ok {
			flusher.Flush()
		}

	case http.MethodPost:
		var req rpcRequest
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
			return
		}
		if req.Method != "initialize" && sessionID != "" && !s.validSession(sessionID, tok.ID) {
			writeJSON(w, http.StatusNotFound, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32000, Message: ErrSessionGone.Error()}})
			return
		}
		resp, newSessionID, isNotif := s.HandleRPC(r.Context(), cfg, tok, sessionID, req)
		if newSessionID != "" {
			w.Header().Set(HeaderSessionID, newSessionID)
		}
		if isNotif {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if strings.Contains(accept, "text/event-stream") {
			data, _ := json.Marshal(resp)
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
			return
		}
		writeJSON(w, http.StatusOK, resp)

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func extractBearerToken(header string) string {
	parts := strings.SplitN(strings.TrimSpace(header), " ", 2)
	if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
		return strings.TrimSpace(parts[1])
	}
	return ""
}

func writeMCPError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrInvalidScope), errors.Is(err, ErrInvalidIP):
		code = http.StatusBadRequest
	case errors.Is(err, ErrUnauthorized):
		code = http.StatusUnauthorized
	case errors.Is(err, ErrForbidden):
		code = http.StatusForbidden
	case errors.Is(err, ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, ErrDisabled):
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func decodeJSON(r *http.Request, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxBodySize))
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
