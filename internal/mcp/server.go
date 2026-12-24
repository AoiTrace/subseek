package mcp

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

type sessionEntry struct {
	id        string
	tokenID   int64
	createdAt time.Time
	expiresAt time.Time
}

// Service implements scoped API token management and the Streamable HTTP MCP JSON-RPC 2.0 router.
// Starts zero background goroutines; session expiry sweeps happen lazily on demand.
type Service struct {
	deps     Deps
	db       *sql.DB
	provider DataProvider
	nowFn    func() time.Time

	sessMu   sync.Mutex
	sessions map[string]sessionEntry
}

// NewService constructs an MCP Service with zero background goroutines.
func NewService(deps Deps) (*Service, error) {
	if deps.DB == nil {
		return nil, errors.New("mcp.NewService: nil db")
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		deps:     deps,
		db:       deps.DB,
		provider: deps.Provider,
		nowFn:    nowFn,
		sessions: make(map[string]sessionEntry),
	}, nil
}

// GetConfig loads singleton MCP server settings.
func (s *Service) GetConfig(ctx context.Context) (Config, error) {
	var (
		cfg Config
		en  int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT enabled, server_name, session_ttl_sec, updated_at FROM mcp_settings WHERE id = 1`).
		Scan(&en, &cfg.ServerName, &cfg.SessionTTLSec, &cfg.UpdatedAt)
	if err != nil {
		return Config{}, err
	}
	cfg.Enabled = en != 0
	if cfg.ServerName == "" {
		cfg.ServerName = "subseek"
	}
	if cfg.SessionTTLSec < 60 {
		cfg.SessionTTLSec = 3600
	}
	return cfg, nil
}

// UpdateConfig persists MCP server settings. Disabling immediately clears active sessions.
func (s *Service) UpdateConfig(ctx context.Context, req UpdateConfigRequest) (Config, error) {
	cfg, err := s.GetConfig(ctx)
	if err != nil {
		return Config{}, err
	}
	if req.Enabled != nil {
		cfg.Enabled = *req.Enabled
	}
	if req.ServerName != nil && strings.TrimSpace(*req.ServerName) != "" {
		cfg.ServerName = strings.TrimSpace(*req.ServerName)
	}
	if req.SessionTTLSec != nil && *req.SessionTTLSec >= 60 {
		cfg.SessionTTLSec = *req.SessionTTLSec
	}
	en := 0
	if cfg.Enabled {
		en = 1
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE mcp_settings SET enabled = ?, server_name = ?, session_ttl_sec = ?, updated_at = ? WHERE id = 1`,
		en, cfg.ServerName, cfg.SessionTTLSec, s.nowFn().UTC()); err != nil {
		return Config{}, err
	}
	if !cfg.Enabled {
		s.ClearSessions()
	}
	return s.GetConfig(ctx)
}

// ActiveSessions returns the number of non-expired MCP sessions (lazy prune).
func (s *Service) ActiveSessions() int {
	now := s.nowFn().UTC()
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	for id, e := range s.sessions {
		if !now.Before(e.expiresAt) {
			delete(s.sessions, id)
		}
	}
	return len(s.sessions)
}

// ClearSessions drops all in-memory MCP sessions immediately.
func (s *Service) ClearSessions() {
	s.sessMu.Lock()
	s.sessions = make(map[string]sessionEntry)
	s.sessMu.Unlock()
}

func (s *Service) createSession(tokenID int64, ttlSec int) (string, error) {
	buf := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	id := "mcp_" + hex.EncodeToString(buf)
	now := s.nowFn().UTC()

	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	for k, e := range s.sessions {
		if !now.Before(e.expiresAt) {
			delete(s.sessions, k)
		}
	}
	if len(s.sessions) >= MaxSessions {
		for k := range s.sessions {
			delete(s.sessions, k)
			break
		}
	}
	s.sessions[id] = sessionEntry{
		id:        id,
		tokenID:   tokenID,
		createdAt: now,
		expiresAt: now.Add(time.Duration(ttlSec) * time.Second),
	}
	return id, nil
}

func (s *Service) validSession(sessionID string, tokenID int64) bool {
	if sessionID == "" {
		return false
	}
	now := s.nowFn().UTC()
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	e, ok := s.sessions[sessionID]
	if !ok || !now.Before(e.expiresAt) {
		delete(s.sessions, sessionID)
		return false
	}
	return e.tokenID == tokenID
}

func (s *Service) deleteSession(sessionID string, tokenID int64) bool {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	e, ok := s.sessions[sessionID]
	if !ok || e.tokenID != tokenID {
		return false
	}
	delete(s.sessions, sessionID)
	return true
}

// JSON-RPC 2.0 structures
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDef struct {
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	RequiredScope string         `json:"-"`
	InputSchema   map[string]any `json:"inputSchema"`
	Meta          map[string]any `json:"_meta,omitempty"`
	Run           func(ctx context.Context, args json.RawMessage) (any, error)
}

func (s *Service) tools() []toolDef {
	return []toolDef{
		{
			Name:          "list_servers",
			Description:   "List managed Subseek servers and online status.",
			RequiredScope: ScopeServersRead,
			InputSchema:   map[string]any{"type": "object", "properties": map[string]any{}},
			Meta:          map[string]any{"scope": ScopeServersRead},
			Run: func(ctx context.Context, _ json.RawMessage) (any, error) {
				if s.provider == nil {
					return map[string]any{"servers": []any{}, "note": "provider not wired"}, nil
				}
				return s.provider.ListServers(ctx)
			},
		},
		{
			Name:          "get_server_metrics",
			Description:   "Get CPU/memory/disk/network metrics for a specific server ID.",
			RequiredScope: ScopeServersRead,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"server_id": map[string]any{"type": "integer", "description": "Target server ID"},
				},
				"required": []string{"server_id"},
			},
			Meta: map[string]any{"scope": ScopeServersRead},
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				var p struct {
					ServerID int64 `json:"server_id"`
				}
				_ = json.Unmarshal(args, &p)
				if s.provider == nil {
					return map[string]any{"server_id": p.ServerID, "metrics": nil, "note": "provider not wired"}, nil
				}
				return s.provider.GetServerMetrics(ctx, p.ServerID)
			},
		},
		{
			Name:          "list_inbounds",
			Description:   "List configured Xray inbounds (optionally filtered by server_id).",
			RequiredScope: ScopeInboundsRead,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"server_id": map[string]any{"type": "integer"},
				},
			},
			Meta: map[string]any{"scope": ScopeInboundsRead},
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				var p struct {
					ServerID int64 `json:"server_id"`
				}
				_ = json.Unmarshal(args, &p)
				if s.provider == nil {
					return map[string]any{"inbounds": []any{}, "note": "provider not wired"}, nil
				}
				return s.provider.ListInbounds(ctx, p.ServerID)
			},
		},
		{
			Name:          "create_inbound",
			Description:   "Create a new Xray inbound on a server.",
			RequiredScope: ScopeInboundsWrite,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"server_id": map[string]any{"type": "integer"},
					"tag":       map[string]any{"type": "string"},
					"protocol":  map[string]any{"type": "string"},
					"port":      map[string]any{"type": "integer"},
				},
				"required": []string{"server_id", "tag", "protocol", "port"},
			},
			Meta: map[string]any{"scope": ScopeInboundsWrite},
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				if s.provider == nil {
					return nil, errors.New("inbound write provider not wired")
				}
				return s.provider.CreateInbound(ctx, args)
			},
		},
		{
			Name:          "list_packages",
			Description:   "List package templates and billing rules.",
			RequiredScope: ScopePackagesRead,
			InputSchema:   map[string]any{"type": "object", "properties": map[string]any{}},
			Meta:          map[string]any{"scope": ScopePackagesRead},
			Run: func(ctx context.Context, _ json.RawMessage) (any, error) {
				if s.provider == nil {
					return map[string]any{"packages": []any{}, "note": "provider not wired"}, nil
				}
				return s.provider.ListPackages(ctx)
			},
		},
		{
			Name:          "list_user_packages",
			Description:   "List user package instances and quota consumption.",
			RequiredScope: ScopeUsersRead,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"username": map[string]any{"type": "string"},
				},
			},
			Meta: map[string]any{"scope": ScopeUsersRead},
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				var p struct {
					Username string `json:"username"`
				}
				_ = json.Unmarshal(args, &p)
				if s.provider == nil {
					return map[string]any{"user_packages": []any{}, "note": "provider not wired"}, nil
				}
				return s.provider.ListUserPackages(ctx, p.Username)
			},
		},
		{
			Name:          "get_ledger_summary",
			Description:   "Summarize the 8-dimension traffic ledger for the last N days.",
			RequiredScope: ScopeLedgerRead,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"days": map[string]any{"type": "integer", "default": 7},
				},
			},
			Meta: map[string]any{"scope": ScopeLedgerRead},
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				p := struct {
					Days int `json:"days"`
				}{Days: 7}
				_ = json.Unmarshal(args, &p)
				if p.Days <= 0 {
					p.Days = 7
				}
				if s.provider == nil {
					return map[string]any{"days": p.Days, "summary": map[string]any{}, "note": "provider not wired"}, nil
				}
				return s.provider.GetLedgerSummary(ctx, p.Days)
			},
		},
		{
			Name:          "list_forward_chains",
			Description:   "List configured multi-hop port forward chains and health.",
			RequiredScope: ScopeForwardRead,
			InputSchema:   map[string]any{"type": "object", "properties": map[string]any{}},
			Meta:          map[string]any{"scope": ScopeForwardRead},
			Run: func(ctx context.Context, _ json.RawMessage) (any, error) {
				if s.provider == nil {
					return map[string]any{"chains": []any{}, "note": "provider not wired"}, nil
				}
				return s.provider.ListForwardChains(ctx)
			},
		},
		{
			Name:          "create_forward_rule",
			Description:   "Create a port forward rule on a chain or server.",
			RequiredScope: ScopeForwardWrite,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"protocol":    map[string]any{"type": "string"},
					"listen_port": map[string]any{"type": "integer"},
					"target_host": map[string]any{"type": "string"},
					"target_port": map[string]any{"type": "integer"},
				},
				"required": []string{"listen_port", "target_host", "target_port"},
			},
			Meta: map[string]any{"scope": ScopeForwardWrite},
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				if s.provider == nil {
					return nil, errors.New("forward write provider not wired")
				}
				return s.provider.CreateForwardRule(ctx, args)
			},
		},
		{
			Name:          "get_probe_insights",
			Description:   "Fetch probe availability, carrier ping, and unlock insights.",
			RequiredScope: ScopeProbeRead,
			InputSchema:   map[string]any{"type": "object", "properties": map[string]any{}},
			Meta:          map[string]any{"scope": ScopeProbeRead},
			Run: func(ctx context.Context, _ json.RawMessage) (any, error) {
				if s.provider == nil {
					return map[string]any{"insights": []any{}, "note": "provider not wired"}, nil
				}
				return s.provider.GetProbeInsights(ctx)
			},
		},
	}
}

func (s *Service) resources() []map[string]any {
	return []map[string]any{
		{"uri": "subseek://overview", "name": "Subseek Overview", "mimeType": "application/json", "description": "Control-plane overview metadata"},
		{"uri": "subseek://servers", "name": "Managed Servers", "mimeType": "application/json", "description": "Requires servers:read"},
		{"uri": "subseek://ledger/summary", "name": "Traffic Ledger Summary", "mimeType": "application/json", "description": "Requires ledger:read"},
	}
}

// HandleRPC executes a single JSON-RPC 2.0 MCP message enforcing token scopes.
// Returns (response, newSessionID, isNotification).
func (s *Service) HandleRPC(ctx context.Context, cfg Config, tok *APIToken, sessionID string, req rpcRequest) (*rpcResponse, string, bool) {
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32600, Message: "invalid jsonrpc version"}}, "", false
	}

	switch req.Method {
	case "notifications/initialized", "notifications/cancelled":
		return nil, "", true

	case "initialize":
		newID, err := s.createSession(tok.ID, cfg.SessionTTLSec)
		if err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32603, Message: err.Error()}}, "", false
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ProtocolVersion,
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    cfg.ServerName,
					"version": "2.0.0",
				},
			},
		}, newID, false

	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}, "", false

	case "tools/list":
		defs := s.tools()
		items := make([]map[string]any, 0, len(defs))
		for _, t := range defs {
			items = append(items, map[string]any{
				"name":        t.Name,
				"description": t.Description + fmt.Sprintf(" [scope: %s]", t.RequiredScope),
				"inputSchema": t.InputSchema,
				"_meta":       t.Meta,
			})
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": items}}, "", false

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid tools/call params"}}, "", false
		}
		var target *toolDef
		for _, t := range s.tools() {
			if t.Name == params.Name {
				cp := t
				target = &cp
				break
			}
		}
		if target == nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "unknown tool: " + params.Name}}, "", false
		}
		if !hasScope(tok.Scopes, target.RequiredScope) {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32003, Message: "forbidden: missing required scope " + target.RequiredScope},
			}, "", false
		}
		if tok.OwnerUsername != "" && !IsUserSafeScope(target.RequiredScope) {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32003, Message: "forbidden: user-scoped token cannot invoke admin tool " + target.Name},
			}, "", false
		}
		out, err := target.Run(ctx, params.Arguments)
		if err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				},
			}, "", false
		}
		text, _ := json.Marshal(out)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(text)}},
			},
		}, "", false

	case "resources/list":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"resources": s.resources()}}, "", false

	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.URI == "" {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid resources/read params"}}, "", false
		}
		var (
			body any
			err  error
		)
		switch params.URI {
		case "subseek://overview":
			body = map[string]any{
				"server":           cfg.ServerName,
				"protocol_version": ProtocolVersion,
				"scopes":           tok.Scopes,
			}
		case "subseek://servers":
			if !hasScope(tok.Scopes, ScopeServersRead) {
				return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32003, Message: "forbidden: missing required scope " + ScopeServersRead}}, "", false
			}
			if s.provider != nil {
				body, err = s.provider.ListServers(ctx)
			} else {
				body = map[string]any{"servers": []any{}}
			}
		case "subseek://ledger/summary":
			if !hasScope(tok.Scopes, ScopeLedgerRead) {
				return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32003, Message: "forbidden: missing required scope " + ScopeLedgerRead}}, "", false
			}
			if s.provider != nil {
				body, err = s.provider.GetLedgerSummary(ctx, 7)
			} else {
				body = map[string]any{"days": 7, "summary": map[string]any{}}
			}
		default:
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32002, Message: "resource not found"}}, "", false
		}
		if err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32603, Message: err.Error()}}, "", false
		}
		raw, _ := json.Marshal(body)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{{"uri": params.URI, "mimeType": "application/json", "text": string(raw)}},
			},
		}, "", false

	default:
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + req.Method}}, "", false
	}
}
