package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"time"
)

const (
	// ProtocolVersion is the MCP Streamable HTTP protocol version advertised on initialize.
	ProtocolVersion = "2025-03-26"
	// HeaderSessionID carries the MCP session identifier.
	HeaderSessionID = "Mcp-Session-Id"

	MaxSessions = 512
	MaxBodySize = 1 << 20

	ScopeMCPConnect    = "mcp:connect"
	ScopeServersRead   = "servers:read"
	ScopeServersWrite  = "servers:write"
	ScopeInboundsRead  = "inbounds:read"
	ScopeInboundsWrite = "inbounds:write"
	ScopePackagesRead  = "packages:read"
	ScopePackagesWrite = "packages:write"
	ScopeUsersRead     = "users:read"
	ScopeLedgerRead    = "ledger:read"
	ScopeForwardRead   = "forward:read"
	ScopeForwardWrite  = "forward:write"
	ScopeProbeRead     = "probe:read"
)

// ScopeMeta describes a single selectable permission scope.
type ScopeMeta struct {
	Scope       string `json:"scope"`
	Description string `json:"description"`
	Category    string `json:"category"`
}

// AllScopes lists every supported API token scope in canonical display order.
var AllScopes = []ScopeMeta{
	{Scope: ScopeMCPConnect, Description: "允许连接 /mcp Streamable HTTP 端点", Category: "mcp"},
	{Scope: ScopeServersRead, Description: "读取服务器列表、状态与实时指标", Category: "servers"},
	{Scope: ScopeServersWrite, Description: "创建/更新服务器配置", Category: "servers"},
	{Scope: ScopeInboundsRead, Description: "读取入站配置列表", Category: "inbounds"},
	{Scope: ScopeInboundsWrite, Description: "创建或更新入站配置", Category: "inbounds"},
	{Scope: ScopePackagesRead, Description: "读取套餐模板与绑定配额", Category: "packages"},
	{Scope: ScopePackagesWrite, Description: "创建或修改套餐模板", Category: "packages"},
	{Scope: ScopeUsersRead, Description: "读取用户与套餐实例配额", Category: "users"},
	{Scope: ScopeLedgerRead, Description: "读取 8 维流量账本摘要", Category: "ledger"},
	{Scope: ScopeForwardRead, Description: "读取转发链与规则状态", Category: "forward"},
	{Scope: ScopeForwardWrite, Description: "创建或修改转发规则", Category: "forward"},
	{Scope: ScopeProbeRead, Description: "读取探针健康与解锁洞察", Category: "probe"},
}

var validScopeSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(AllScopes))
	for _, s := range AllScopes {
		m[s.Scope] = struct{}{}
	}
	return m
}()

var (
	ErrDisabled     = errors.New("MCP server is disabled")
	ErrUnauthorized = errors.New("invalid, expired, or revoked API token")
	ErrForbidden    = errors.New("insufficient scope or IP not allowed")
	ErrInvalidScope = errors.New("invalid permission scope")
	ErrInvalidIP    = errors.New("invalid IP or CIDR in allowed_ips")
	ErrNotFound     = errors.New("record not found")
	ErrSessionGone  = errors.New("MCP session not found")
)

// DataProvider is a narrow optional interface wiring real Subseek control-plane queries/mutations
// into MCP tools. Any nil provider gracefully returns empty structured results.
type DataProvider interface {
	ListServers(ctx context.Context) (any, error)
	GetServerMetrics(ctx context.Context, serverID int64) (any, error)
	ListInbounds(ctx context.Context, serverID int64) (any, error)
	CreateInbound(ctx context.Context, args json.RawMessage) (any, error)
	ListPackages(ctx context.Context) (any, error)
	ListUserPackages(ctx context.Context, username string) (any, error)
	GetLedgerSummary(ctx context.Context, days int) (any, error)
	ListForwardChains(ctx context.Context) (any, error)
	CreateForwardRule(ctx context.Context, args json.RawMessage) (any, error)
	GetProbeInsights(ctx context.Context) (any, error)
}

// Deps holds narrow dependencies for the MCP service.
type Deps struct {
	DB       *sql.DB
	Provider DataProvider
	Now      func() time.Time
}

// Config holds singleton MCP server settings.
type Config struct {
	Enabled       bool      `json:"enabled"`
	ServerName    string    `json:"server_name"`
	SessionTTLSec int       `json:"session_ttl_sec"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// UpdateConfigRequest updates MCP settings.
type UpdateConfigRequest struct {
	Enabled       *bool   `json:"enabled,omitempty"`
	ServerName    *string `json:"server_name,omitempty"`
	SessionTTLSec *int    `json:"session_ttl_sec,omitempty"`
}

// APIToken represents a scoped API token record (never exposes raw token or hash).
type APIToken struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	Scopes      []string   `json:"scopes"`
	AllowedIPs  []string   `json:"allowed_ips"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	LastUsedIP  string     `json:"last_used_ip,omitempty"`
	CreatedBy     string     `json:"created_by"`
	OwnerUsername string     `json:"owner_username,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// CreateTokenRequest defines inputs to mint a new ssk_* scoped token.
type CreateTokenRequest struct {
	Name          string   `json:"name"`
	Scopes        []string `json:"scopes"`
	AllowedIPs    []string `json:"allowed_ips"`
	ExpiryDays    int      `json:"expiry_days"`
	CreatedBy     string   `json:"created_by"`
	OwnerUsername string   `json:"owner_username,omitempty"`
}

// UserSafeReadOnlyScopes lists the only scopes a non-admin user may request for personal API tokens.
var UserSafeReadOnlyScopes = []string{
	ScopeMCPConnect,
	ScopePackagesRead,
	ScopeLedgerRead,
	ScopeForwardRead,
}

// IsUserSafeScope returns true only for personal read-only scopes (never *:write or global admin scopes).
func IsUserSafeScope(scope string) bool {
	switch strings.TrimSpace(scope) {
	case ScopeMCPConnect, ScopePackagesRead, ScopeLedgerRead, ScopeForwardRead:
		return true
	default:
		return false
	}
}

// CreateTokenResponse returns token metadata plus the raw ssk_* token exactly once.
type CreateTokenResponse struct {
	Token    APIToken `json:"token"`
	RawToken string   `json:"raw_token"`
}

func validateScopes(scopes []string) ([]string, error) {
	seen := make(map[string]struct{}, len(scopes))
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := validScopeSet[s]; !ok {
			return nil, ErrInvalidScope
		}
		if _, dup := seen[s]; !dup {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, ErrInvalidScope
	}
	return out, nil
}

func validateAllowedIPs(list []string) ([]string, error) {
	out := make([]string, 0, len(list))
	for _, raw := range list {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if strings.Contains(s, "/") {
			if _, _, err := net.ParseCIDR(s); err != nil {
				return nil, ErrInvalidIP
			}
		} else {
			if net.ParseIP(s) == nil {
				return nil, ErrInvalidIP
			}
		}
		out = append(out, s)
	}
	return out, nil
}

func ipAllowed(allowed []string, clientIP string) bool {
	if len(allowed) == 0 {
		return true
	}
	ip := net.ParseIP(strings.TrimSpace(clientIP))
	if ip == nil {
		return false
	}
	for _, entry := range allowed {
		entry = strings.TrimSpace(entry)
		if strings.Contains(entry, "/") {
			if _, network, err := net.ParseCIDR(entry); err == nil && network.Contains(ip) {
				return true
			}
		} else if target := net.ParseIP(entry); target != nil && target.Equal(ip) {
			return true
		}
	}
	return false
}

func hasScope(scopes []string, required string) bool {
	for _, s := range scopes {
		if s == required {
			return true
		}
	}
	return false
}

func extractClientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(remoteAddr)
}
