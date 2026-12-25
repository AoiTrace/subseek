package xraywizard

import "strings"

// CombinationSpec defines one valid (Protocol, Transport, Security) tuple in the 3-step wizard.
type CombinationSpec struct {
	ID            string   `json:"id"`
	Protocol      string   `json:"protocol"`
	Transport     string   `json:"transport"`
	Security      string   `json:"security"`
	DisplayName   string   `json:"display_name"`
	SupportsFlow  bool     `json:"supports_flow,omitempty"`
	SupportsSplit bool     `json:"supports_split,omitempty"` // VLESS XHTTP downloadSettings
	SelfStealOK   bool     `json:"self_steal_ok,omitempty"`
	RequiredALPN  []string `json:"required_alpn,omitempty"`
	Notes         string   `json:"notes,omitempty"`
}

// WizardField describes a form field rendered in Step 3 of the inbound wizard.
type WizardField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"` // string, number, bool, select, textarea, string_array
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Options     []string `json:"options,omitempty"`
	Description string   `json:"description,omitempty"`
}

// ProtocolSchema groups wizard metadata per protocol for frontend rendering.
type ProtocolSchema struct {
	Protocol   string        `json:"protocol"`
	Label      string        `json:"label"`
	Transports []string      `json:"transports"`
	Securities []string      `json:"securities"`
	Fields     []WizardField `json:"fields"`
}

// ProtocolMatrixResponse is returned by ListProtocolMatrix().
type ProtocolMatrixResponse struct {
	TotalCombinations int               `json:"total_combinations"`
	Combinations      []CombinationSpec `json:"combinations"`
	Protocols         []ProtocolSchema  `json:"protocols"`
}

var supportedCombinations = []CombinationSpec{
	// VLESS (13 combinations)
	{ID: "vless+raw+none", Protocol: "vless", Transport: "raw", Security: "none", DisplayName: "VLESS TCP (None)"},
	{ID: "vless+raw+tls", Protocol: "vless", Transport: "raw", Security: "tls", DisplayName: "VLESS TCP TLS", SupportsFlow: true},
	{ID: "vless+raw+reality", Protocol: "vless", Transport: "raw", Security: "reality", DisplayName: "VLESS TCP REALITY (Vision)", SupportsFlow: true, SelfStealOK: true},
	{ID: "vless+ws+none", Protocol: "vless", Transport: "ws", Security: "none", DisplayName: "VLESS WebSocket (CDN/Origin)"},
	{ID: "vless+ws+tls", Protocol: "vless", Transport: "ws", Security: "tls", DisplayName: "VLESS WebSocket TLS"},
	{ID: "vless+grpc+none", Protocol: "vless", Transport: "grpc", Security: "none", DisplayName: "VLESS gRPC (None)"},
	{ID: "vless+grpc+tls", Protocol: "vless", Transport: "grpc", Security: "tls", DisplayName: "VLESS gRPC TLS"},
	{ID: "vless+grpc+reality", Protocol: "vless", Transport: "grpc", Security: "reality", DisplayName: "VLESS gRPC REALITY", SelfStealOK: true},
	{ID: "vless+httpupgrade+none", Protocol: "vless", Transport: "httpupgrade", Security: "none", DisplayName: "VLESS HTTPUpgrade (None)"},
	{ID: "vless+httpupgrade+tls", Protocol: "vless", Transport: "httpupgrade", Security: "tls", DisplayName: "VLESS HTTPUpgrade TLS"},
	{ID: "vless+xhttp+none", Protocol: "vless", Transport: "xhttp", Security: "none", DisplayName: "VLESS XHTTP (SplitHTTP None)", SupportsSplit: true},
	{ID: "vless+xhttp+tls", Protocol: "vless", Transport: "xhttp", Security: "tls", DisplayName: "VLESS XHTTP TLS (CDN Split)", SupportsSplit: true},
	{ID: "vless+xhttp+reality", Protocol: "vless", Transport: "xhttp", Security: "reality", DisplayName: "VLESS XHTTP REALITY (Split)", SupportsSplit: true, SelfStealOK: true},

	// VMess (6 combinations)
	{ID: "vmess+raw+none", Protocol: "vmess", Transport: "raw", Security: "none", DisplayName: "VMess TCP (None)"},
	{ID: "vmess+raw+tls", Protocol: "vmess", Transport: "raw", Security: "tls", DisplayName: "VMess TCP TLS"},
	{ID: "vmess+ws+none", Protocol: "vmess", Transport: "ws", Security: "none", DisplayName: "VMess WebSocket (None)"},
	{ID: "vmess+ws+tls", Protocol: "vmess", Transport: "ws", Security: "tls", DisplayName: "VMess WebSocket TLS"},
	{ID: "vmess+grpc+tls", Protocol: "vmess", Transport: "grpc", Security: "tls", DisplayName: "VMess gRPC TLS"},
	{ID: "vmess+httpupgrade+tls", Protocol: "vmess", Transport: "httpupgrade", Security: "tls", DisplayName: "VMess HTTPUpgrade TLS"},

	// Trojan (6 combinations)
	{ID: "trojan+raw+tls", Protocol: "trojan", Transport: "raw", Security: "tls", DisplayName: "Trojan TCP TLS"},
	{ID: "trojan+raw+reality", Protocol: "trojan", Transport: "raw", Security: "reality", DisplayName: "Trojan TCP REALITY", SelfStealOK: true},
	{ID: "trojan+ws+tls", Protocol: "trojan", Transport: "ws", Security: "tls", DisplayName: "Trojan WebSocket TLS"},
	{ID: "trojan+grpc+tls", Protocol: "trojan", Transport: "grpc", Security: "tls", DisplayName: "Trojan gRPC TLS"},
	{ID: "trojan+grpc+reality", Protocol: "trojan", Transport: "grpc", Security: "reality", DisplayName: "Trojan gRPC REALITY", SelfStealOK: true},
	{ID: "trojan+httpupgrade+tls", Protocol: "trojan", Transport: "httpupgrade", Security: "tls", DisplayName: "Trojan HTTPUpgrade TLS"},

	// Shadowsocks 2022 & classic AEAD (3 combinations)
	{ID: "shadowsocks+raw+none", Protocol: "shadowsocks", Transport: "raw", Security: "none", DisplayName: "Shadowsocks 2022/AEAD (TCP+UDP)"},
	{ID: "shadowsocks+ws+tls", Protocol: "shadowsocks", Transport: "ws", Security: "tls", DisplayName: "Shadowsocks WebSocket TLS"},
	{ID: "shadowsocks+grpc+tls", Protocol: "shadowsocks", Transport: "grpc", Security: "tls", DisplayName: "Shadowsocks gRPC TLS"},

	// AnyTLS (2 combinations)
	{ID: "anytls+raw+tls", Protocol: "anytls", Transport: "raw", Security: "tls", DisplayName: "AnyTLS TLS"},
	{ID: "anytls+raw+reality", Protocol: "anytls", Transport: "raw", Security: "reality", DisplayName: "AnyTLS REALITY", SelfStealOK: true, Notes: "Client support: sing-box / embedded Xray core"},

	// Snell v4/v5/v6 (2 combinations)
	{ID: "snell+raw+none", Protocol: "snell", Transport: "raw", Security: "none", DisplayName: "Snell v4/v5/v6 (Optional obfs)"},
	{ID: "snell+raw+shadowtls", Protocol: "snell", Transport: "raw", Security: "shadowtls", DisplayName: "Snell + ShadowTLS v3", Notes: "Mutually exclusive with obfs"},

	// Mieru (2 combinations)
	{ID: "mieru+tcp+none", Protocol: "mieru", Transport: "tcp", Security: "none", DisplayName: "Mieru over TCP"},
	{ID: "mieru+udp+none", Protocol: "mieru", Transport: "udp", Security: "none", DisplayName: "Mieru over UDP"},

	// Naive (1 combination)
	{ID: "naive+raw+tls", Protocol: "naive", Transport: "raw", Security: "tls", DisplayName: "NaiveProxy HTTPS/TLS", RequiredALPN: []string{"h2", "http/1.1"}, Notes: "Requires TLS + h2/http1.1 ALPN; forbids Reality/WS/gRPC"},

	// Hysteria2 (1 combination)
	{ID: "hysteria+hysteria+tls", Protocol: "hysteria", Transport: "hysteria", Security: "tls", DisplayName: "Hysteria2 QUIC TLS"},

	// SSH (1 combination)
	{ID: "ssh+raw+none", Protocol: "ssh", Transport: "raw", Security: "none", DisplayName: "SSH Tunnel Inbound"},

	// WireGuard (1 combination)
	{ID: "wireguard+raw+none", Protocol: "wireguard", Transport: "raw", Security: "none", DisplayName: "WireGuard VPN Inbound"},

	// MASQUE (1 combination)
	{ID: "masque+masque+tls", Protocol: "masque", Transport: "masque", Security: "tls", DisplayName: "MASQUE HTTP/3 CONNECT-UDP"},

	// SOCKS5 & HTTP (2 combinations)
	{ID: "socks+raw+none", Protocol: "socks", Transport: "raw", Security: "none", DisplayName: "SOCKS5 Inbound"},
	{ID: "http+raw+none", Protocol: "http", Transport: "raw", Security: "none", DisplayName: "HTTP Proxy Inbound"},
}

var comboIndex = func() map[string]CombinationSpec {
	m := make(map[string]CombinationSpec, len(supportedCombinations))
	for _, c := range supportedCombinations {
		m[c.ID] = c
	}
	return m
}()

// ListProtocolMatrix returns all 41 supported protocol combinations and 3-step form schemas.
func ListProtocolMatrix() ProtocolMatrixResponse {
	combos := make([]CombinationSpec, len(supportedCombinations))
	copy(combos, supportedCombinations)

	schemas := []ProtocolSchema{
		{
			Protocol:   "vless",
			Label:      "VLESS",
			Transports: []string{"raw", "ws", "grpc", "httpupgrade", "xhttp"},
			Securities: []string{"none", "tls", "reality"},
			Fields: []WizardField{
				{Key: "flow", Label: "Flow", Type: "select", Options: []string{"", "xtls-rprx-vision"}},
				{Key: "path", Label: "Path", Type: "string", Default: "/"},
				{Key: "host", Label: "Host / Authority", Type: "string"},
				{Key: "service_name", Label: "gRPC ServiceName", Type: "string"},
				{Key: "xhttp_mode", Label: "XHTTP Mode", Type: "select", Options: []string{"auto", "packet-up", "stream-up", "stream-one"}},
				{Key: "download_settings", Label: "XHTTP Downlink Split", Type: "string", Description: "Separate CDN or Reality downlink settings"},
			},
		},
		{
			Protocol:   "vmess",
			Label:      "VMess",
			Transports: []string{"raw", "ws", "grpc", "httpupgrade"},
			Securities: []string{"none", "tls"},
			Fields: []WizardField{
				{Key: "path", Label: "Path", Type: "string", Default: "/"},
				{Key: "host", Label: "Host", Type: "string"},
				{Key: "service_name", Label: "gRPC ServiceName", Type: "string"},
			},
		},
		{
			Protocol:   "trojan",
			Label:      "Trojan",
			Transports: []string{"raw", "ws", "grpc", "httpupgrade"},
			Securities: []string{"tls", "reality"},
			Fields: []WizardField{
				{Key: "path", Label: "Path", Type: "string"},
				{Key: "service_name", Label: "gRPC ServiceName", Type: "string"},
			},
		},
		{
			Protocol:   "shadowsocks",
			Label:      "Shadowsocks (2022 / AEAD)",
			Transports: []string{"raw", "ws", "grpc"},
			Securities: []string{"none", "tls"},
			Fields: []WizardField{
				{Key: "method", Label: "Cipher Method", Type: "select", Required: true, Default: "2022-blake3-aes-128-gcm", Options: []string{
					"2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm",
					"aes-256-gcm", "aes-128-gcm", "chacha20-ietf-poly1305",
				}},
				{Key: "network", Label: "L4 Network", Type: "select", Default: "tcp,udp", Options: []string{"tcp,udp", "tcp", "udp"}},
			},
		},
		{
			Protocol:   "anytls",
			Label:      "AnyTLS",
			Transports: []string{"raw"},
			Securities: []string{"tls", "reality"},
			Fields: []WizardField{
				{Key: "padding_scheme", Label: "Padding Scheme", Type: "string_array"},
			},
		},
		{
			Protocol:   "snell",
			Label:      "Snell (v4 / v5 / v6)",
			Transports: []string{"raw"},
			Securities: []string{"none", "shadowtls"},
			Fields: []WizardField{
				{Key: "snell_version", Label: "Snell Version", Type: "select", Default: 4, Options: []string{"4", "5", "6"}},
				{Key: "obfs_mode", Label: "Obfs Mode", Type: "select", Options: []string{"", "http", "tls"}},
				{Key: "obfs_host", Label: "Obfs Host", Type: "string"},
				{Key: "v6_mode", Label: "v6 Mode", Type: "string"},
				{Key: "shadow_tls_password", Label: "ShadowTLS v3 Password", Type: "string"},
				{Key: "shadow_tls_handshake", Label: "ShadowTLS Handshake Dest", Type: "string"},
				{Key: "shadow_tls_strict", Label: "ShadowTLS Strict", Type: "bool", Default: true},
			},
		},
		{
			Protocol:   "mieru",
			Label:      "Mieru",
			Transports: []string{"tcp", "udp"},
			Securities: []string{"none"},
			Fields:     []WizardField{},
		},
		{
			Protocol:   "naive",
			Label:      "NaiveProxy",
			Transports: []string{"raw"},
			Securities: []string{"tls"},
			Fields: []WizardField{
				{Key: "alpn", Label: "ALPN", Type: "string_array", Required: true, Default: []string{"h2", "http/1.1"}},
				{Key: "fallback_url", Label: "Fallback URL", Type: "string"},
				{Key: "fallback_rewrite_host", Label: "Rewrite Host", Type: "bool"},
				{Key: "fallback_x_forwarded", Label: "Send X-Forwarded-*", Type: "bool"},
			},
		},
		{
			Protocol:   "hysteria",
			Label:      "Hysteria2",
			Transports: []string{"hysteria"},
			Securities: []string{"tls"},
			Fields: []WizardField{
				{Key: "up_mbps", Label: "Up Mbps", Type: "number", Default: 100},
				{Key: "down_mbps", Label: "Down Mbps", Type: "number", Default: 100},
				{Key: "salamander_password", Label: "Salamander Obfs Password", Type: "string"},
			},
		},
		{
			Protocol:   "ssh",
			Label:      "SSH",
			Transports: []string{"raw"},
			Securities: []string{"none"},
			Fields: []WizardField{
				{Key: "host_key", Label: "Server Host Key (PEM)", Type: "textarea"},
				{Key: "server_version", Label: "Server Version Banner", Type: "string", Default: "SSH-2.0-OpenSSH_9.6"},
				{Key: "authorized_keys", Label: "Authorized Keys", Type: "string_array"},
			},
		},
		{
			Protocol:   "wireguard",
			Label:      "WireGuard",
			Transports: []string{"raw"},
			Securities: []string{"none"},
			Fields: []WizardField{
				{Key: "secret_key", Label: "Server Secret Key", Type: "string"},
				{Key: "addresses", Label: "Tunnel Addresses", Type: "string_array", Default: []string{"10.0.0.1/24"}},
				{Key: "mtu", Label: "MTU", Type: "number", Default: 1420},
				{Key: "reserved", Label: "Reserved Bytes", Type: "string_array"},
				{Key: "no_kernel_tun", Label: "No Kernel TUN", Type: "bool", Default: true},
			},
		},
		{
			Protocol:   "masque",
			Label:      "MASQUE (HTTP/3 CONNECT-UDP)",
			Transports: []string{"masque"},
			Securities: []string{"tls"},
			Fields: []WizardField{
				{Key: "addresses", Label: "Assigned Tunnel Addresses", Type: "string_array", Default: []string{"10.10.0.1/24"}},
				{Key: "mtu", Label: "MTU", Type: "number", Default: 1280},
			},
		},
		{
			Protocol:   "socks",
			Label:      "SOCKS5",
			Transports: []string{"raw"},
			Securities: []string{"none"},
			Fields: []WizardField{
				{Key: "udp", Label: "Enable UDP", Type: "bool", Default: true},
				{Key: "auth", Label: "Auth Mode", Type: "select", Default: "password", Options: []string{"password", "noauth"}},
			},
		},
		{
			Protocol:   "http",
			Label:      "HTTP Proxy",
			Transports: []string{"raw"},
			Securities: []string{"none"},
			Fields:     []WizardField{},
		},
	}

	return ProtocolMatrixResponse{
		TotalCombinations: len(combos),
		Combinations:      combos,
		Protocols:         schemas,
	}
}

func normalizeTuple(protocol, transport, security string) (string, string, string) {
	switch protocol {
	case "hysteria2":
		protocol = "hysteria"
	case "socks5":
		protocol = "socks"
	}
	if transport == "" {
		switch protocol {
		case "hysteria":
			transport = "hysteria"
		case "masque":
			transport = "masque"
		case "mieru":
			transport = "tcp"
		default:
			transport = "raw"
		}
	}
	if security == "" {
		switch protocol {
		case "naive", "hysteria", "masque":
			security = "tls"
		default:
			security = "none"
		}
	}
	return protocol, transport, security
}

// RequiresActiveUsersForListen reports whether an inbound protocol/settings requires >= 1 active
// user credential to instantiate cleanly in Xray-core-mmwx (or to avoid degrading SS2022 into
// single-user static server-key mode).
func RequiresActiveUsersForListen(protocol, settingsJSON string) bool {
	proto := normalizeProtoKey(protocol)
	switch proto {
	case "naive", "snell", "mieru":
		return true
	case "shadowsocks":
		if strings.Contains(strings.ToLower(strings.TrimSpace(protocol)), "2022") {
			return true
		}
		return IsSS2022Method(resolveShadowsocksMethod(parseSettingsObject(settingsJSON)))
	default:
		return false
	}
}

// ShouldOmitDormantInbound reports whether an inbound should be omitted from runtime Xray config
// when activeCredCount is zero.
func ShouldOmitDormantInbound(protocol, settingsJSON string, activeCredCount int) bool {
	return activeCredCount <= 0 && RequiresActiveUsersForListen(protocol, settingsJSON)
}

// SupportsDynamicAccountDelta reports whether protocol supports incremental hot account deltas.
// MASQUE, WireGuard, SOCKS5, and HTTP always require a full config sync.
func SupportsDynamicAccountDelta(protocol, settingsJSON string) bool {
	_ = settingsJSON
	switch normalizeProtoKey(protocol) {
	case "masque", "wireguard", "socks", "http":
		return false
	case "vless", "vmess", "trojan", "hysteria", "anytls", "shadowsocks", "snell", "mieru", "naive", "ssh":
		return true
	default:
		return false
	}
}

// RequiresFullSyncForCredentialChange reports whether transitioning active users between
// prevActiveUsers and nextActiveUsers requires a full Xray config sync instead of a hot delta.
func RequiresFullSyncForCredentialChange(protocol, settingsJSON string, prevActiveUsers, nextActiveUsers int) bool {
	if !SupportsDynamicAccountDelta(protocol, settingsJSON) {
		return true
	}
	return ShouldOmitDormantInbound(protocol, settingsJSON, 0) && (prevActiveUsers <= 0 || nextActiveUsers <= 0)
}
