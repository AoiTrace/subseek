package federation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	// ProtocolVersion is the HKDF info string and protocol identifier for cross-master ECDH federation.
	ProtocolVersion = "subseek-fed-v1"

	// DefaultTimestampWindow is the allowed clock skew on /api/child/* requests (±300s).
	DefaultTimestampWindow = 300 * time.Second
	// DefaultNonceTTL is how long seen nonces are retained to prevent replay attacks.
	DefaultNonceTTL = 10 * time.Minute
	// MaxNonceCacheSize bounds memory growth under replay floods.
	MaxNonceCacheSize = 100000
	// DefaultSyncInterval is the consumer background sync interval when sync_enabled peers exist.
	DefaultSyncInterval = 60 * time.Second
	// MaxRequestBodyBytes caps decoded/raw payloads on federation endpoints.
	MaxRequestBodyBytes = 1 << 20 // 1 MiB

	HeaderFedToken     = "X-Subseek-Fed-Token"
	HeaderFedTimestamp = "X-Subseek-Fed-Timestamp"
	HeaderFedNonce     = "X-Subseek-Fed-Nonce"
	HeaderFedClientPub = "X-Subseek-Fed-Client-Pub"
	HeaderFedAuth      = "X-Subseek-Fed-Auth"

	ShareTypeServer  = "server"
	ShareTypePackage = "package"
)

var (
	prefixRegex     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,14}-$`)
	inboundTagRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{1,63}$`)

	ErrInvalidPrefix      = errors.New("fixed_inbound_prefix must match ^[a-z0-9][a-z0-9_-]{1,14}-$")
	ErrInvalidShareType   = errors.New("share_type must be server or package")
	ErrInvalidProtocol    = errors.New("inbound protocol not in allowed_protocols whitelist")
	ErrInvalidPortRange   = errors.New("invalid port range")
	ErrPortOutOfRange     = errors.New("inbound port outside allowed port_start..port_end range")
	ErrPrefixViolation    = errors.New("inbound tag does not start with authorized fixed_inbound_prefix")
	ErrMaxInboundsReached = errors.New("maximum inbound limit reached for this share")
	ErrQuotaExhausted     = errors.New("traffic quota exhausted for this share")
	ErrReshareForbidden   = errors.New("federated nodes cannot be re-shared")
	ErrTokenInvalid       = errors.New("invalid or revoked federation share token")
	ErrTokenRevoked       = errors.New("federation share token has been revoked")
	ErrForbiddenPath      = errors.New("path is not permitted on /api/child/* gateway")
	ErrMissingHeader      = errors.New("missing required federation header")
	ErrInvalidTimestamp   = errors.New("invalid or expired federation timestamp")
	ErrInvalidNonce       = errors.New("invalid federation nonce")
	ErrReplayNonce        = errors.New("replayed federation nonce detected")
	ErrInvalidPublicKey   = errors.New("invalid X25519 public key")
	ErrDecryptFailed      = errors.New("failed to decrypt federation payload")
	ErrNotFound           = errors.New("federation record not found")
	ErrConflict           = errors.New("federation record already exists")
	ErrInsecureTransport  = errors.New("federation requires https URL")
	ErrSSRFBlocked        = errors.New("federation target resolves to a blocked private or reserved IP")
)

// Encryptor encrypts and decrypts secrets at rest (satisfied by AES-256-GCM master key adapter).
type Encryptor interface {
	Encrypt(plaintext string) (string, error)
	Decrypt(ciphertext string) (string, error)
}

// InboundBackend is an optional narrow hook allowing the main control plane to mirror
// authorized federated inbounds into the live Xray/AgentHub pipeline.
type InboundBackend interface {
	UpsertInbound(ctx context.Context, share Share, inb Inbound) error
	DeleteInbound(ctx context.Context, share Share, tag string) error
	SyncUser(ctx context.Context, share Share, user UserCredential) error
	DeleteUser(ctx context.Context, share Share, inboundTag, email string) error
}

// Deps holds narrow injected dependencies for the federation Service.
type Deps struct {
	DB               *sql.DB
	Encryptor        Encryptor
	InboundBackend   InboundBackend
	IsServerFederated func(ctx context.Context, serverID int64) (bool, error)
	Now              func() time.Time
	SyncInterval     time.Duration
	RequireHTTPS     bool // Enforce HTTPS on /api/child/* requests when true.
	AllowLoopback    bool // Permit loopback HTTP targets (primarily for isolated tests).
	Resolver         func(ctx context.Context, host string) ([]net.IPAddr, error)
	HTTPClient       *http.Client
}

// IdentityInfo exposes only the owner's public X25519 key.
type IdentityInfo struct {
	PublicKey string    `json:"public_key"`
	Protocol  string    `json:"protocol"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Share represents an owner-issued server or shared-package federation grant.
type Share struct {
	ID                 int64      `json:"id"`
	Name               string     `json:"name"`
	ShareType          string     `json:"share_type"`
	ServerID           int64      `json:"server_id"`
	PackageID          *int64     `json:"package_id,omitempty"`
	FixedInboundPrefix string     `json:"fixed_inbound_prefix"`
	TokenPrefix        string     `json:"token_prefix"`
	TrafficLimitBytes  int64      `json:"traffic_limit_bytes"`
	TrafficUsedUp      int64      `json:"traffic_used_up"`
	TrafficUsedDown    int64      `json:"traffic_used_down"`
	ResetCycle         string     `json:"reset_cycle"`
	ResetDay           int        `json:"reset_day"`
	LastResetAt        *time.Time `json:"last_reset_at,omitempty"`
	ServerMultiplier   float64    `json:"server_multiplier"`
	MaxUpMbps          float64    `json:"max_up_mbps"`
	MaxDownMbps        float64    `json:"max_down_mbps"`
	MaxInbounds        int        `json:"max_inbounds"`
	PortStart          int        `json:"port_start"`
	PortEnd            int        `json:"port_end"`
	AllowedProtocols   []string   `json:"allowed_protocols"`
	ConsumerPubKey     string     `json:"consumer_pub_key,omitempty"`
	Enabled            bool       `json:"enabled"`
	RevokedAt          *time.Time `json:"revoked_at,omitempty"`
	LastSeenAt         *time.Time `json:"last_seen_at,omitempty"`
	Remark             string     `json:"remark"`
	InboundCount       int        `json:"inbound_count"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// CreateShareRequest defines fields to create an outbound share grant.
type CreateShareRequest struct {
	Name               string   `json:"name"`
	ShareType          string   `json:"share_type"`
	ServerID           int64    `json:"server_id"`
	PackageID          *int64   `json:"package_id,omitempty"`
	FixedInboundPrefix string   `json:"fixed_inbound_prefix"`
	TrafficLimitBytes  int64    `json:"traffic_limit_bytes"`
	ResetCycle         string   `json:"reset_cycle"`
	ResetDay           int      `json:"reset_day"`
	ServerMultiplier   float64  `json:"server_multiplier"`
	MaxUpMbps          float64  `json:"max_up_mbps"`
	MaxDownMbps        float64  `json:"max_down_mbps"`
	MaxInbounds        int      `json:"max_inbounds"`
	PortStart          int      `json:"port_start"`
	PortEnd            int      `json:"port_end"`
	AllowedProtocols   []string `json:"allowed_protocols"`
	Remark             string   `json:"remark"`
	IsFederated        bool     `json:"is_federated,omitempty"`
}

// CreateShareResponse returns the created share plus the raw token exactly once.
type CreateShareResponse struct {
	Share Share  `json:"share"`
	Token string `json:"token"`
}

// UpdateShareRequest updates mutable quota/limit settings on a share.
type UpdateShareRequest struct {
	Name              *string  `json:"name,omitempty"`
	TrafficLimitBytes *int64   `json:"traffic_limit_bytes,omitempty"`
	ResetCycle        *string  `json:"reset_cycle,omitempty"`
	ResetDay          *int     `json:"reset_day,omitempty"`
	ServerMultiplier  *float64 `json:"server_multiplier,omitempty"`
	MaxUpMbps         *float64 `json:"max_up_mbps,omitempty"`
	MaxDownMbps       *float64 `json:"max_down_mbps,omitempty"`
	MaxInbounds       *int     `json:"max_inbounds,omitempty"`
	PortStart         *int     `json:"port_start,omitempty"`
	PortEnd           *int     `json:"port_end,omitempty"`
	AllowedProtocols  []string `json:"allowed_protocols,omitempty"`
	Enabled           *bool    `json:"enabled,omitempty"`
	Remark            *string  `json:"remark,omitempty"`
}

// Inbound represents a prefix-scoped federated inbound managed over /api/child/inbounds.
type Inbound struct {
	ID           int64     `json:"id"`
	ShareID      int64     `json:"share_id"`
	Tag          string    `json:"tag"`
	Protocol     string    `json:"protocol"`
	Transport    string    `json:"transport"`
	Security     string    `json:"security"`
	Listen       string    `json:"listen"`
	Port         int       `json:"port"`
	SettingsJSON string    `json:"settings_json"`
	StreamJSON   string    `json:"stream_json"`
	Enabled      bool      `json:"enabled"`
	Remark       string    `json:"remark"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// UserCredential represents an incrementally synced user credential under a share prefix.
type UserCredential struct {
	ID         int64     `json:"id"`
	ShareID    int64     `json:"share_id"`
	InboundTag string    `json:"inbound_tag"`
	Email      string    `json:"email"`
	UUID       string    `json:"uuid"`
	Secret     string    `json:"secret,omitempty"`
	Protocol   string    `json:"protocol"`
	Enabled    bool      `json:"enabled"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// TrafficSummary represents quota and billing info returned by /api/child/traffic and /status.
type TrafficSummary struct {
	ShareName          string     `json:"share_name"`
	ShareType          string     `json:"share_type"`
	FixedInboundPrefix string     `json:"fixed_inbound_prefix"`
	TrafficLimitBytes  int64      `json:"traffic_limit_bytes"`
	TrafficUsedUp      int64      `json:"traffic_used_up"`
	TrafficUsedDown    int64      `json:"traffic_used_down"`
	TrafficBilledBytes int64      `json:"traffic_billed_bytes"`
	RemainingBytes     int64      `json:"remaining_bytes"` // -1 means unlimited
	ServerMultiplier   float64    `json:"server_multiplier"`
	ResetCycle         string     `json:"reset_cycle"`
	ResetDay           int        `json:"reset_day"`
	LastResetAt        *time.Time `json:"last_reset_at,omitempty"`
	MaxUpMbps          float64    `json:"max_up_mbps"`
	MaxDownMbps        float64    `json:"max_down_mbps"`
	MaxInbounds        int        `json:"max_inbounds"`
	CurrentInbounds    int        `json:"current_inbounds"`
	PortStart          int        `json:"port_start"`
	PortEnd            int        `json:"port_end"`
	AllowedProtocols   []string   `json:"allowed_protocols"`
	Enabled            bool       `json:"enabled"`
	Revoked            bool       `json:"revoked"`
	IsFederated        bool       `json:"is_federated"`
}

// HandshakeRequest is sent by the consumer to POST /api/child/handshake.
type HandshakeRequest struct {
	ConsumerPub string `json:"consumer_pub"`
	Prefix      string `json:"prefix,omitempty"`
}

// HandshakeResponse returns the owner's X25519 public key and granted limits.
type HandshakeResponse struct {
	Protocol           string         `json:"protocol"`
	OwnerPub           string         `json:"owner_pub"`
	FixedInboundPrefix string         `json:"fixed_inbound_prefix"`
	Limits             TrafficSummary `json:"limits"`
}

// Peer represents a consumer-side connection to a remote owner master.
type Peer struct {
	ID                 int64      `json:"id"`
	Name               string     `json:"name"`
	OwnerURL           string     `json:"owner_url"`
	TokenPrefix        string     `json:"token_prefix"`
	FixedInboundPrefix string     `json:"fixed_inbound_prefix"`
	OwnerPubKey        string     `json:"owner_pub_key,omitempty"`
	IsFederated        bool       `json:"is_federated"`
	SyncEnabled        bool       `json:"sync_enabled"`
	Status             string     `json:"status"`
	LastError          string     `json:"last_error,omitempty"`
	LastSyncAt         *time.Time `json:"last_sync_at,omitempty"`
	LastStatusJSON     string     `json:"last_status_json,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// CreatePeerRequest defines inputs to add a remote owner connection.
type CreatePeerRequest struct {
	Name               string `json:"name"`
	OwnerURL           string `json:"owner_url"`
	Token              string `json:"token"`
	FixedInboundPrefix string `json:"fixed_inbound_prefix"`
	SyncEnabled        bool   `json:"sync_enabled"`
}

// UpdatePeerRequest updates mutable peer settings.
type UpdatePeerRequest struct {
	Name        *string `json:"name,omitempty"`
	OwnerURL    *string `json:"owner_url,omitempty"`
	Token       *string `json:"token,omitempty"`
	SyncEnabled *bool   `json:"sync_enabled,omitempty"`
}

// EncryptedEnvelope carries X25519 ECDH + HKDF-SHA256 + AES-256-GCM ciphertext.
type EncryptedEnvelope struct {
	Version    int    `json:"v"`
	ClientPub  string `json:"client_pub,omitempty"`
	Nonce      string `json:"nonce"`
	GCMNonce   string `json:"gcm_nonce"`
	Ciphertext string `json:"ciphertext"`
}

func validatePrefix(prefix string) error {
	p := strings.TrimSpace(prefix)
	if !prefixRegex.MatchString(p) {
		return ErrInvalidPrefix
	}
	return nil
}

func normalizeProtocols(list []string) []string {
	if len(list) == 0 {
		return []string{"vless", "vmess", "trojan", "shadowsocks"}
	}
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, raw := range list {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{"vless", "vmess", "trojan", "shadowsocks"}
	}
	return out
}

func protocolAllowed(allowed []string, proto string) bool {
	want := strings.ToLower(strings.TrimSpace(proto))
	if want == "" {
		return false
	}
	for _, a := range allowed {
		if strings.EqualFold(a, want) {
			return true
		}
	}
	return false
}

func normalizeResetCycle(cycle string) string {
	switch strings.ToLower(strings.TrimSpace(cycle)) {
	case "none", "daily", "weekly", "monthly":
		return strings.ToLower(strings.TrimSpace(cycle))
	default:
		return "monthly"
	}
}

func parseProtocolsJSON(raw string) []string {
	var list []string
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &list)
	}
	return normalizeProtocols(list)
}

func normalizeJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "{}"
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func validateInboundTagForShare(tag, prefix string) error {
	t := strings.TrimSpace(tag)
	if t == "" || !inboundTagRegex.MatchString(t) {
		return ErrPrefixViolation
	}
	if !strings.HasPrefix(t, prefix) {
		return ErrPrefixViolation
	}
	return nil
}

func computeBilledBytes(up, down int64, multiplier float64) int64 {
	if multiplier <= 0 {
		multiplier = 1.0
	}
	total := up + down
	if total <= 0 {
		return 0
	}
	return int64(float64(total) * multiplier)
}

func validateOwnerURL(raw string, allowLoopback bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid owner_url: %w", ErrInsecureTransport)
	}
	scheme := strings.ToLower(u.Scheme)
	host := u.Hostname()
	isLoopbackHost := strings.EqualFold(host, "localhost")
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		isLoopbackHost = true
	}
	if scheme != "https" && !(scheme == "http" && allowLoopback && isLoopbackHost) {
		return "", ErrInsecureTransport
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}
