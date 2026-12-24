package mesh

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultBaseDomain   = "mesh.subseek.internal"
	DefaultIPPrefixV4   = "100.64.0.0/10"
	DefaultIPPrefixV6   = "fd7a:115c:a1e0::/48"
	DefaultListenAddr   = "127.0.0.1:8085"
	DefaultMetricsAddr  = "127.0.0.1:9090"
	DefaultGRPCAddr     = "127.0.0.1:50443"
	DefaultDERPRegionID = 900
	DefaultDERPCode     = "subseek"
	DefaultDERPName     = "Subseek Embedded DERP"
	DefaultDERPSTUNPort = 3478
	DefaultDERPPort     = 443
	DefaultACLPolicy    = `{
  "groups": {
    "group:admins": ["admin"]
  },
  "tagOwners": {
    "tag:agent": ["group:admins"],
    "tag:exit": ["group:admins"]
  },
  "acls": [
    {"action": "accept", "src": ["*"], "dst": ["*:*"]}
  ]
}`
)

var (
	safeBinaryNameRe = regexp.MustCompile(`^[a-zA-Z0-9._/\-]+$`)
	safeDomainRe     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.\-]{0,252}$`)

	ErrDisabled       = errors.New("mesh networking is disabled")
	ErrDERPDisabled   = errors.New("mesh DERP relay is disabled")
	ErrBinaryNotFound = errors.New("headscale binary not found on host")
	ErrInvalidConfig  = errors.New("invalid mesh configuration")
	ErrInvalidACL     = errors.New("invalid ACL policy JSON")
	ErrNotFound       = errors.New("mesh record not found")
	ErrConflict       = errors.New("mesh record already exists")
)

// Encryptor encrypts optional external Headscale API keys at rest.
type Encryptor interface {
	Encrypt(plaintext string) (string, error)
	Decrypt(ciphertext string) (string, error)
}

// Deps supplies narrow dependencies for mesh Service.
type Deps struct {
	DB       *sql.DB
	Encryptor Encryptor
	DataDir  string
	Now      func() time.Time
	// LookPath allows unit tests to stub headscale binary discovery.
	LookPath func(file string) (string, error)
}

// Config holds persisted Headscale + DERP settings.
type Config struct {
	Enabled             bool      `json:"enabled"`
	ManagedProcess      bool      `json:"managed_process"`
	HeadscaleBinaryPath string    `json:"headscale_binary_path"`
	ServerURL           string    `json:"server_url"`
	ListenAddr          string    `json:"listen_addr"`
	MetricsAddr         string    `json:"metrics_addr"`
	GRPCListenAddr      string    `json:"grpc_listen_addr"`
	BaseDomain          string    `json:"base_domain"`
	IPPrefixV4          string    `json:"ip_prefix_v4"`
	IPPrefixV6          string    `json:"ip_prefix_v6"`
	DERPEnabled         bool      `json:"derp_enabled"`
	DERPRegionID        int       `json:"derp_region_id"`
	DERPRegionCode      string    `json:"derp_region_code"`
	DERPRegionName      string    `json:"derp_region_name"`
	DERPHostname        string    `json:"derp_hostname"`
	DERPSTUNPort        int       `json:"derp_stun_port"`
	DERPPort            int       `json:"derp_port"`
	DERPIPv4            string    `json:"derp_ipv4"`
	DERPIPv6            string    `json:"derp_ipv6"`
	ExternalAPIURL      string    `json:"external_api_url"`
	HasExternalAPIKey   bool      `json:"has_external_api_key"`
	ACLPolicyJSON       string    `json:"acl_policy_json"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// UpdateConfigRequest updates mesh configuration (ExternalAPIKey optional; empty keeps existing).
type UpdateConfigRequest struct {
	Enabled             *bool   `json:"enabled,omitempty"`
	ManagedProcess      *bool   `json:"managed_process,omitempty"`
	HeadscaleBinaryPath *string `json:"headscale_binary_path,omitempty"`
	ServerURL           *string `json:"server_url,omitempty"`
	ListenAddr          *string `json:"listen_addr,omitempty"`
	MetricsAddr         *string `json:"metrics_addr,omitempty"`
	GRPCListenAddr      *string `json:"grpc_listen_addr,omitempty"`
	BaseDomain          *string `json:"base_domain,omitempty"`
	IPPrefixV4          *string `json:"ip_prefix_v4,omitempty"`
	IPPrefixV6          *string `json:"ip_prefix_v6,omitempty"`
	DERPEnabled         *bool   `json:"derp_enabled,omitempty"`
	DERPRegionID        *int    `json:"derp_region_id,omitempty"`
	DERPRegionCode      *string `json:"derp_region_code,omitempty"`
	DERPRegionName      *string `json:"derp_region_name,omitempty"`
	DERPHostname        *string `json:"derp_hostname,omitempty"`
	DERPSTUNPort        *int    `json:"derp_stun_port,omitempty"`
	DERPPort            *int    `json:"derp_port,omitempty"`
	DERPIPv4            *string `json:"derp_ipv4,omitempty"`
	DERPIPv6            *string `json:"derp_ipv6,omitempty"`
	ExternalAPIURL      *string `json:"external_api_url,omitempty"`
	ExternalAPIKey      *string `json:"external_api_key,omitempty"`
	ACLPolicyJSON       *string `json:"acl_policy_json,omitempty"`
}

// RuntimeStatus reports binary readiness, subprocess state, and lifecycle mode.
type RuntimeStatus struct {
	Enabled        bool   `json:"enabled"`
	ManagedProcess bool   `json:"managed_process"`
	Mode           string `json:"mode"` // "disabled" | "managed" | "external_only" | "derp_only"
	BinaryFound    bool   `json:"binary_found"`
	BinaryPath     string `json:"binary_path,omitempty"`
	Running        bool   `json:"running"`
	PID            int    `json:"pid,omitempty"`
	SupervisorOn   bool   `json:"supervisor_on"`
	LastError      string `json:"last_error,omitempty"`
	NodeCount      int    `json:"node_count"`
	KeyCount       int    `json:"key_count"`
	DERPMapURL     string `json:"derp_map_url"`
}

// PreAuthKey represents a stored pre-auth key (only SHA-256 hash + prefix stored).
type PreAuthKey struct {
	ID        int64      `json:"id"`
	Label     string     `json:"label"`
	UserName  string     `json:"user_name"`
	KeyPrefix string     `json:"key_prefix"`
	Reusable  bool       `json:"reusable"`
	Ephemeral bool       `json:"ephemeral"`
	Tags      []string   `json:"tags"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	UsedCount int        `json:"used_count"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// CreatePreAuthKeyRequest configures a new pre-auth key.
type CreatePreAuthKeyRequest struct {
	Label      string   `json:"label"`
	UserName   string   `json:"user_name"`
	Reusable   bool     `json:"reusable"`
	Ephemeral  bool     `json:"ephemeral"`
	Tags       []string `json:"tags"`
	ExpiryHours int     `json:"expiry_hours"`
}

// CreatePreAuthKeyResponse returns the key metadata and plaintext secret once.
type CreatePreAuthKeyResponse struct {
	Key    PreAuthKey `json:"key"`
	RawKey string     `json:"raw_key"`
}

// Node represents a managed mesh machine/agent node.
type Node struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	GivenName      string     `json:"given_name"`
	UserName       string     `json:"user_name"`
	IPv4           string     `json:"ipv4"`
	IPv6           string     `json:"ipv6"`
	PublicKey      string     `json:"public_key"`
	Approved       bool       `json:"approved"`
	Routes         []string   `json:"routes"`
	ApprovedRoutes []string   `json:"approved_routes"`
	Tags           []string   `json:"tags"`
	Online         bool       `json:"online"`
	LastSeenAt     *time.Time `json:"last_seen_at,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	Expired        bool       `json:"expired"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// UpsertNodeRequest registers or edits a mesh node.
type UpsertNodeRequest struct {
	Name           string   `json:"name"`
	GivenName      string   `json:"given_name"`
	UserName       string   `json:"user_name"`
	IPv4           string   `json:"ipv4"`
	IPv6           string   `json:"ipv6"`
	PublicKey      string   `json:"public_key"`
	Approved       bool     `json:"approved"`
	Routes         []string `json:"routes"`
	ApprovedRoutes []string `json:"approved_routes"`
	Tags           []string `json:"tags"`
	Online         bool     `json:"online"`
}

// DERPMap matches Tailscale/Headscale JSON DERP map schema.
type DERPMap struct {
	Regions map[string]DERPRegion `json:"Regions"`
}

// DERPRegion describes one DERP relay region.
type DERPRegion struct {
	RegionID   int        `json:"RegionID"`
	RegionCode string     `json:"RegionCode"`
	RegionName string     `json:"RegionName"`
	Nodes      []DERPNode `json:"Nodes"`
}

// DERPNode describes a DERP relay node inside a region.
type DERPNode struct {
	Name     string `json:"Name"`
	RegionID int    `json:"RegionID"`
	HostName string `json:"HostName"`
	IPv4     string `json:"IPv4,omitempty"`
	IPv6     string `json:"IPv6,omitempty"`
	STUNPort int    `json:"STUNPort,omitempty"`
	DERPPort int    `json:"DERPPort,omitempty"`
}

// ACLValidationResult reports whether an ACL policy JSON document is valid.
type ACLValidationResult struct {
	Valid    bool     `json:"valid"`
	RuleCount int     `json:"rule_count"`
	Errors   []string `json:"errors,omitempty"`
}

// JoinCommandRequest defines options for generating a safe tailscale join snippet.
type JoinCommandRequest struct {
	AuthKey        string   `json:"auth_key"`
	Hostname       string   `json:"hostname"`
	AdvertiseTags  []string `json:"advertise_tags"`
	AcceptRoutes   bool     `json:"accept_routes"`
	AdvertiseExit  bool     `json:"advertise_exit"`
	AdvertiseCIDRs []string `json:"advertise_cidrs"`
}

// ValidateACLPolicy validates Headscale/HuJSON-free JSON ACL structure strictly.
func ValidateACLPolicy(raw string) ACLValidationResult {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ACLValidationResult{Valid: false, Errors: []string{"ACL policy must not be empty"}}
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(s), &doc); err != nil {
		return ACLValidationResult{Valid: false, Errors: []string{"invalid JSON: " + err.Error()}}
	}
	var errs []string
	// Validate optional groups and tagOwners shape.
	for _, field := range []string{"groups", "tagOwners"} {
		if v, ok := doc[field]; ok && v != nil {
			m, ok := v.(map[string]any)
			if !ok {
				errs = append(errs, field+" must be an object mapping names to string arrays")
				continue
			}
			for k, arr := range m {
				list, ok := toStringSlice(arr)
				if !ok || len(list) == 0 {
					errs = append(errs, fmt.Sprintf("%s.%s must be a non-empty array of strings", field, k))
				}
			}
		}
	}
	// Validate hosts map if present.
	if v, ok := doc["hosts"]; ok && v != nil {
		if m, ok := v.(map[string]any); !ok {
			errs = append(errs, "hosts must be an object mapping alias to IP/CIDR")
		} else {
			for k, val := range m {
				str, ok := val.(string)
				if !ok || (net.ParseIP(str) == nil && func() bool { _, _, e := net.ParseCIDR(str); return e != nil }()) {
					errs = append(errs, fmt.Sprintf("hosts.%s must be a valid IP or CIDR", k))
				}
			}
		}
	}
	// Validate acls entries.
	aclsRaw, hasACLs := doc["acls"]
	if !hasACLs {
		errs = append(errs, "acls array is required")
		return ACLValidationResult{Valid: false, Errors: errs}
	}
	aclsSlice, ok := aclsRaw.([]any)
	if !ok {
		errs = append(errs, "acls must be an array")
		return ACLValidationResult{Valid: false, Errors: errs}
	}
	for i, item := range aclsSlice {
		entry, ok := item.(map[string]any)
		if !ok {
			errs = append(errs, fmt.Sprintf("acls[%d] must be an object", i))
			continue
		}
		action, _ := entry["action"].(string)
		if action != "accept" {
			errs = append(errs, fmt.Sprintf("acls[%d].action must be \"accept\"", i))
		}
		src, okSrc := toStringSlice(entry["src"])
		if !okSrc || len(src) == 0 {
			errs = append(errs, fmt.Sprintf("acls[%d].src must be a non-empty string array", i))
		}
		dst, okDst := toStringSlice(entry["dst"])
		if !okDst || len(dst) == 0 {
			errs = append(errs, fmt.Sprintf("acls[%d].dst must be a non-empty string array", i))
		}
	}
	return ACLValidationResult{
		Valid:     len(errs) == 0,
		RuleCount: len(aclsSlice),
		Errors:    errs,
	}
}

func toStringSlice(v any) ([]string, bool) {
	arr, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, el := range arr {
		s, ok := el.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// BuildDERPMap constructs a Tailscale/Headscale-compatible DERP map from Config.
func BuildDERPMap(cfg Config) DERPMap {
	regionID := cfg.DERPRegionID
	if regionID <= 0 {
		regionID = DefaultDERPRegionID
	}
	code := strings.TrimSpace(cfg.DERPRegionCode)
	if code == "" {
		code = DefaultDERPCode
	}
	name := strings.TrimSpace(cfg.DERPRegionName)
	if name == "" {
		name = DefaultDERPName
	}
	host := strings.TrimSpace(cfg.DERPHostname)
	if host == "" && cfg.ServerURL != "" {
		if u, err := url.Parse(cfg.ServerURL); err == nil {
			host = u.Hostname()
		}
	}
	if host == "" {
		host = "derp.local"
	}
	stunPort := cfg.DERPSTUNPort
	if stunPort <= 0 || stunPort > 65535 {
		stunPort = DefaultDERPSTUNPort
	}
	derpPort := cfg.DERPPort
	if derpPort <= 0 || derpPort > 65535 {
		derpPort = DefaultDERPPort
	}
	return DERPMap{
		Regions: map[string]DERPRegion{
			strconv.Itoa(regionID): {
				RegionID:   regionID,
				RegionCode: code,
				RegionName: name,
				Nodes: []DERPNode{
					{
						Name:     code + "-1",
						RegionID: regionID,
						HostName: host,
						IPv4:     strings.TrimSpace(cfg.DERPIPv4),
						IPv6:     strings.TrimSpace(cfg.DERPIPv6),
						STUNPort: stunPort,
						DERPPort: derpPort,
					},
				},
			},
		},
	}
}

// BuildJoinCommand returns a strictly single-quoted tailscale up command for an Agent host.
func BuildJoinCommand(serverURL string, req JoinCommandRequest) string {
	args := []string{"tailscale up"}
	if strings.TrimSpace(serverURL) != "" {
		args = append(args, "--login-server="+shellQuote(strings.TrimSpace(serverURL)))
	}
	key := strings.TrimSpace(req.AuthKey)
	if key == "" {
		key = "<PREAUTH_KEY>"
	}
	args = append(args, "--authkey="+shellQuote(key))
	if h := strings.TrimSpace(req.Hostname); h != "" {
		args = append(args, "--hostname="+shellQuote(h))
	}
	if len(req.AdvertiseTags) > 0 {
		clean := make([]string, 0, len(req.AdvertiseTags))
		for _, t := range req.AdvertiseTags {
			t = strings.TrimSpace(t)
			if t != "" {
				if !strings.HasPrefix(t, "tag:") {
					t = "tag:" + t
				}
				clean = append(clean, t)
			}
		}
		if len(clean) > 0 {
			args = append(args, "--advertise-tags="+shellQuote(strings.Join(clean, ",")))
		}
	}
	if req.AcceptRoutes {
		args = append(args, "--accept-routes")
	}
	if req.AdvertiseExit {
		args = append(args, "--advertise-exit-node")
	}
	if len(req.AdvertiseCIDRs) > 0 {
		args = append(args, "--advertise-routes="+shellQuote(strings.Join(req.AdvertiseCIDRs, ",")))
	}
	return strings.Join(args, " ")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func validateConfigFields(cfg Config) error {
	if cfg.IPPrefixV4 != "" {
		if _, _, err := net.ParseCIDR(cfg.IPPrefixV4); err != nil {
			return fmt.Errorf("%w: invalid ip_prefix_v4", ErrInvalidConfig)
		}
	}
	if cfg.IPPrefixV6 != "" {
		if _, _, err := net.ParseCIDR(cfg.IPPrefixV6); err != nil {
			return fmt.Errorf("%w: invalid ip_prefix_v6", ErrInvalidConfig)
		}
	}
	if cfg.BaseDomain != "" && !safeDomainRe.MatchString(cfg.BaseDomain) {
		return fmt.Errorf("%w: invalid base_domain", ErrInvalidConfig)
	}
	if cfg.ServerURL != "" {
		u, err := url.Parse(cfg.ServerURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%w: invalid server_url", ErrInvalidConfig)
		}
	}
	if cfg.HeadscaleBinaryPath != "" && !safeBinaryNameRe.MatchString(cfg.HeadscaleBinaryPath) {
		return fmt.Errorf("%w: invalid headscale_binary_path", ErrInvalidConfig)
	}
	if cfg.DERPPort < 0 || cfg.DERPPort > 65535 || cfg.DERPSTUNPort < 0 || cfg.DERPSTUNPort > 65535 {
		return fmt.Errorf("%w: invalid DERP port", ErrInvalidConfig)
	}
	if cfg.ACLPolicyJSON != "" {
		res := ValidateACLPolicy(cfg.ACLPolicyJSON)
		if !res.Valid {
			return fmt.Errorf("%w: %s", ErrInvalidACL, strings.Join(res.Errors, "; "))
		}
	}
	return nil
}
