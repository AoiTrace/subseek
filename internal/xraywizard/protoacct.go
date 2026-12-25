package xraywizard

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

var (
	ErrDormantInboundNoUsers   = errors.New("inbound requires active users and is dormant with zero credentials")
	ErrDynamicDeltaUnsupported = errors.New("dynamic account delta unsupported; full config sync required")
)

// ProtocolCredInput holds package/user credentials compiled into Xray inbound settings or dynamic deltas.
type ProtocolCredInput struct {
	UserPackageID       int64
	Username            string
	CredentialEmail     string
	RuntimeEmail        string
	CredentialUUID      string
	CredentialSecret    string
	Flow                string
	Level               int
	AllocatedAllowedIPs []string
	WireGuardPublicKey  string
	WireGuardPrivateKey string
}

func normalizeProtoKey(protocol string) string {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "hysteria2", "hy2":
		return "hysteria"
	case "socks5":
		return "socks"
	case "wg":
		return "wireguard"
	case "ss", "ss2022", "shadowsocks_2022", "shadowsocks-2022":
		return "shadowsocks"
	case "naiveproxy":
		return "naive"
	case "https":
		return "http"
	default:
		return strings.ToLower(strings.TrimSpace(protocol))
	}
}

// AccountContainerKey returns the canonical Xray-core-mmwx inbound settings key holding accounts for protocol.
func AccountContainerKey(protocol string) string {
	switch normalizeProtoKey(protocol) {
	case "vless", "vmess", "trojan", "shadowsocks":
		return "clients"
	case "anytls", "snell", "mieru", "naive", "ssh", "hysteria", "masque":
		return "users"
	case "wireguard":
		return "peers"
	case "socks", "http":
		return "accounts"
	default:
		return ""
	}
}

// IsSS2022Method reports whether method is a Shadowsocks 2022 cipher name.
func IsSS2022Method(method string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(method)), "2022-")
}

// ValidateShadowsocksMethod validates classic AEAD and Shadowsocks 2022 cipher names against Xray-core-mmwx rules.
// Multi-user Shadowsocks 2022 only supports blake3-aes-*-gcm.
func ValidateShadowsocksMethod(method string, multiUser bool) error {
	m := strings.ToLower(strings.TrimSpace(method))
	if m == "" {
		return fmt.Errorf("%w: shadowsocks method is required", ErrValidationFailed)
	}
	if IsSS2022Method(m) {
		switch m {
		case "2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm":
			return nil
		case "2022-blake3-chacha20-poly1305":
			if multiUser {
				return fmt.Errorf("%w: shadowsocks 2022 (multi-user): only blake3-aes-*-gcm methods are supported", ErrValidationFailed)
			}
			return nil
		default:
			return fmt.Errorf("%w: unsupported shadowsocks 2022 method %q", ErrValidationFailed, method)
		}
	}
	switch m {
	case "aes-128-gcm", "aead_aes_128_gcm",
		"aes-256-gcm", "aead_aes_256_gcm",
		"chacha20-poly1305", "aead_chacha20_poly1305", "chacha20-ietf-poly1305",
		"xchacha20-poly1305", "aead_xchacha20_poly1305", "xchacha20-ietf-poly1305":
		return nil
	default:
		return fmt.Errorf("%w: unsupported shadowsocks cipher method %q", ErrValidationFailed, method)
	}
}

// DeriveSS2022UserKey validates method for multi-user SS2022 and deterministically returns a valid
// base64.StdEncoding key of the exact required byte length (16 for AES-128-GCM, 32 for AES-256-GCM).
func DeriveSS2022UserKey(method, secret string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(method))
	var keyLen int
	switch m {
	case "2022-blake3-aes-128-gcm":
		keyLen = 16
	case "2022-blake3-aes-256-gcm":
		keyLen = 32
	case "2022-blake3-chacha20-poly1305":
		return "", fmt.Errorf("%w: shadowsocks 2022 (multi-user): only blake3-aes-*-gcm methods are supported", ErrValidationFailed)
	default:
		return "", fmt.Errorf("%w: unsupported shadowsocks 2022 method %q", ErrValidationFailed, method)
	}
	if raw, err := base64.StdEncoding.DecodeString(secret); err == nil && len(raw) == keyLen {
		return base64.StdEncoding.EncodeToString(raw), nil
	}
	sum := sha256.Sum256([]byte("subseek-ss2022:" + secret))
	return base64.StdEncoding.EncodeToString(sum[:keyLen]), nil
}

func isValidBase64KeyLen(encoded string, wantLen int) bool {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && len(raw) == wantLen
}

func ss2022KeyLen(method string) int {
	if strings.ToLower(strings.TrimSpace(method)) == "2022-blake3-aes-128-gcm" {
		return 16
	}
	return 32
}

// DeriveWireGuardClientIdentity deterministically derives a clamped Curve25519 private key,
// corresponding X25519 public key, and a /32 peer IPv4 inside serverAddresses avoiding the server IP.
func DeriveWireGuardClientIdentity(secret string, peerOrdinal int, serverAddresses []string) (privKey, pubKey string, allowedIPs []string, err error) {
	privKey, pubKey, err = DeriveWireGuardClientKeypair(secret)
	if err != nil {
		return "", "", nil, err
	}

	prefix, serverAddr := selectWireGuardIPv4Subnet(serverAddresses)
	peerIP, err := deriveWireGuardPeerIPv4(prefix, serverAddr, secret, peerOrdinal)
	if err != nil {
		return "", "", nil, err
	}
	return privKey, pubKey, []string{peerIP.String() + "/32"}, nil
}

func selectWireGuardIPv4Subnet(serverAddresses []string) (netip.Prefix, netip.Addr) {
	for _, raw := range serverAddresses {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if !strings.Contains(trimmed, "/") {
			if addr, err := netip.ParseAddr(trimmed); err == nil && addr.Is4() {
				trimmed += "/24"
			}
		}
		if p, err := netip.ParsePrefix(trimmed); err == nil && p.Addr().Is4() && p.Bits() <= 30 {
			return p.Masked(), p.Addr()
		}
	}
	def := netip.MustParsePrefix("10.0.0.1/24")
	return def.Masked(), def.Addr()
}

func deriveWireGuardPeerIPv4(prefix netip.Prefix, serverAddr netip.Addr, secret string, peerOrdinal int) (netip.Addr, error) {
	ones := prefix.Bits()
	if ones > 30 {
		return netip.Addr{}, fmt.Errorf("%w: %w: wireguard subnet %s has no assignable peer addresses", ErrValidationFailed, ErrWireGuardSubnetExhausted, prefix.String())
	}
	numAddrs := uint64(1) << (32 - ones)
	baseBytes := prefix.Masked().Addr().As4()
	base := binary.BigEndian.Uint32(baseBytes[:])
	srvBytes := serverAddr.As4()
	srv := binary.BigEndian.Uint32(srvBytes[:])

	srvOffset := uint64(srv - base)
	srvInside := serverAddr.Is4() && prefix.Contains(serverAddr) && srvOffset > 0 && srvOffset < numAddrs-1

	usableCount := numAddrs - 2
	if srvInside {
		usableCount--
	}
	if usableCount == 0 {
		return netip.Addr{}, fmt.Errorf("%w: %w: wireguard subnet %s exhausted", ErrValidationFailed, ErrWireGuardSubnetExhausted, prefix.String())
	}

	if peerOrdinal < 0 {
		peerOrdinal = 0
	}
	ipHash := sha256.Sum256([]byte("subseek-wg-ip:" + secret))
	start := uint64(binary.BigEndian.Uint32(ipHash[:4])) % usableCount
	slot := (start + uint64(peerOrdinal)) % usableCount

	// Map slot (0..usableCount-1) into host offset (1..numAddrs-2), skipping srvOffset when inside subnet.
	offset := slot + 1
	if srvInside && offset >= srvOffset {
		offset++
	}
	var out [4]byte
	binary.BigEndian.PutUint32(out[:], base+uint32(offset))
	return netip.AddrFrom4(out), nil
}

// ExtractSnellInboundFields extracts (version, obfsMode, obfsHost, v6Mode) from existing Snell settings,
// accepting both camelCase (Xray-core-mmwx canonical) and legacy snake_case keys.
func ExtractSnellInboundFields(settings map[string]any) (version int, obfsMode, obfsHost, v6Mode string) {
	version = 4
	first := firstMapEntry(settings, "users", "clients")
	if first != nil {
		if v := mapInt(first, "version"); v >= 4 && v <= 6 {
			version = v
		}
		obfsMode = firstNonEmptyMapString(first, "obfsMode", "obfs_mode")
		obfsHost = firstNonEmptyMapString(first, "obfsHost", "obfs_host")
		v6Mode = firstNonEmptyMapString(first, "v6Mode", "v6_mode")
	}
	if v := mapInt(settings, "version"); v >= 4 && v <= 6 {
		version = v
	}
	if obfsMode == "" {
		obfsMode = firstNonEmptyMapString(settings, "obfsMode", "obfs_mode")
	}
	if obfsHost == "" {
		obfsHost = firstNonEmptyMapString(settings, "obfsHost", "obfs_host")
	}
	if v6Mode == "" {
		v6Mode = firstNonEmptyMapString(settings, "v6Mode", "v6_mode")
	}
	return version, obfsMode, obfsHost, v6Mode
}

func parseSettingsObject(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func firstMapEntry(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		switch arr := m[k].(type) {
		case []any:
			if len(arr) > 0 {
				if item, ok := arr[0].(map[string]any); ok {
					return item
				}
			}
		case []map[string]any:
			if len(arr) > 0 {
				return arr[0]
			}
		}
	}
	return nil
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func firstNonEmptyMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v := mapString(m, k); v != "" {
			return v
		}
	}
	return ""
}

func mapInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		return n
	default:
		return 0
	}
}

func mapStringSlice(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	arr, ok := m[key].([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func resolveRuntimeEmail(inboundTag string, cred ProtocolCredInput) string {
	if strings.TrimSpace(cred.RuntimeEmail) != "" {
		return EncodeRuntimeEmail("", cred.RuntimeEmail)
	}
	return EncodeRuntimeEmail(inboundTag, resolveBaseEmail(cred))
}

func resolveBaseEmail(cred ProtocolCredInput) string {
	if strings.TrimSpace(cred.CredentialEmail) != "" {
		return strings.TrimSpace(cred.CredentialEmail)
	}
	if strings.TrimSpace(cred.Username) != "" {
		return strings.TrimSpace(cred.Username)
	}
	_, base := DecodeRuntimeEmail(cred.RuntimeEmail)
	return base
}

func sanitizeNoColon(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), ":", "-")
}

func supportsFlow(transport, security string) bool {
	t := strings.ToLower(strings.TrimSpace(transport))
	s := strings.ToLower(strings.TrimSpace(security))
	if t == "" {
		t = "raw"
	}
	return (t == "raw" || t == "tcp") && (s == "tls" || s == "reality")
}

func resolveShadowsocksMethod(settings map[string]any) string {
	if m := mapString(settings, "method"); m != "" {
		return strings.ToLower(m)
	}
	if first := firstMapEntry(settings, "clients", "users"); first != nil {
		if m := mapString(first, "method"); m != "" {
			return strings.ToLower(m)
		}
	}
	return "aes-128-gcm"
}

func normalizeSnellShadowTLS(settings map[string]any) map[string]any {
	raw, ok := settings["shadowTls"].(map[string]any)
	if !ok {
		raw, ok = settings["shadow_tls"].(map[string]any)
	}
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		out[k] = v
	}
	delete(out, "version")
	return out
}

func normalizeNaiveFallback(settings map[string]any) map[string]any {
	raw, ok := settings["fallback"].(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		switch k {
		case "rewrite_host":
			if _, exists := raw["rewriteHost"]; !exists {
				out["rewriteHost"] = v
			}
		case "x_forwarded":
			if _, exists := raw["xForwarded"]; !exists {
				out["xForwarded"] = v
			}
		default:
			out[k] = v
		}
	}
	return out
}

func stripOtherAccountKeys(settings map[string]any, keepKey string) {
	for _, k := range []string{"clients", "users", "peers", "accounts"} {
		if k != keepKey {
			delete(settings, k)
		}
	}
}

// CompileInboundSettings parses settingsJSON, preserves protocol-level parameters using canonical
// Xray-core-mmwx camelCase names, clears stale container keys/preview users, and installs creds.
func CompileInboundSettings(inboundTag, protocol, settingsJSON, transport, security string, creds []ProtocolCredInput) (map[string]any, error) {
	proto := normalizeProtoKey(protocol)
	settings := parseSettingsObject(settingsJSON)
	containerKey := AccountContainerKey(proto)

	if ShouldOmitDormantInbound(protocol, settingsJSON, len(creds)) {
		return nil, fmt.Errorf("%w: %s inbound %q", ErrDormantInboundNoUsers, proto, inboundTag)
	}

	// Extract inbound-level parameters that live inside legacy account arrays before overwriting them.
	snellVersion, snellObfsMode, snellObfsHost, snellV6Mode := 4, "", "", ""
	ssMethod := ""
	if proto == "snell" {
		snellVersion, snellObfsMode, snellObfsHost, snellV6Mode = ExtractSnellInboundFields(settings)
	}
	if proto == "shadowsocks" {
		ssMethod = resolveShadowsocksMethod(settings)
	}

	stripOtherAccountKeys(settings, containerKey)

	switch proto {
	case "vless":
		if mapString(settings, "decryption") == "" {
			settings["decryption"] = "none"
		}
		allowFlow := supportsFlow(transport, security)
		clients := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			entry := map[string]any{
				"id":    c.CredentialUUID,
				"email": resolveRuntimeEmail(inboundTag, c),
				"level": c.Level,
			}
			if allowFlow && strings.TrimSpace(c.Flow) != "" {
				entry["flow"] = strings.TrimSpace(c.Flow)
			}
			clients = append(clients, entry)
		}
		settings["clients"] = clients

	case "vmess":
		clients := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			clients = append(clients, map[string]any{
				"id":    c.CredentialUUID,
				"email": resolveRuntimeEmail(inboundTag, c),
				"level": c.Level,
			})
		}
		settings["clients"] = clients

	case "trojan":
		clients := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			clients = append(clients, map[string]any{
				"password": c.CredentialSecret,
				"email":    resolveRuntimeEmail(inboundTag, c),
				"level":    c.Level,
			})
		}
		settings["clients"] = clients

	case "shadowsocks":
		settings["method"] = ssMethod
		if mapString(settings, "network") == "" {
			settings["network"] = "tcp,udp"
		}
		if IsSS2022Method(ssMethod) {
			if len(creds) == 0 {
				return nil, fmt.Errorf("%w: shadowsocks 2022 inbound %q", ErrDormantInboundNoUsers, inboundTag)
			}
			if err := ValidateShadowsocksMethod(ssMethod, true); err != nil {
				return nil, err
			}
			srvPass := mapString(settings, "password")
			if !isValidBase64KeyLen(srvPass, ss2022KeyLen(ssMethod)) {
				generated, err := GenerateSS2022Key(ssMethod)
				if err != nil {
					return nil, err
				}
				settings["password"] = generated
			}
			clients := make([]map[string]any, 0, len(creds))
			for _, c := range creds {
				derivedKey, err := DeriveSS2022UserKey(ssMethod, c.CredentialSecret)
				if err != nil {
					return nil, err
				}
				clients = append(clients, map[string]any{
					"password": derivedKey,
					"email":    resolveRuntimeEmail(inboundTag, c),
					"level":    c.Level,
				})
			}
			settings["clients"] = clients
		} else {
			if err := ValidateShadowsocksMethod(ssMethod, len(creds) > 1); err != nil {
				return nil, err
			}
			clients := make([]map[string]any, 0, len(creds))
			for _, c := range creds {
				clients = append(clients, map[string]any{
					"password": c.CredentialSecret,
					"method":   ssMethod,
					"email":    resolveRuntimeEmail(inboundTag, c),
					"level":    c.Level,
				})
			}
			settings["clients"] = clients
		}

	case "anytls":
		if _, hasCamel := settings["paddingScheme"]; !hasCamel {
			if legacy, hasLegacy := settings["padding_scheme"]; hasLegacy {
				settings["paddingScheme"] = legacy
			}
		}
		delete(settings, "padding_scheme")
		users := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			users = append(users, map[string]any{
				"password": c.CredentialSecret,
				"email":    resolveRuntimeEmail(inboundTag, c),
				"level":    c.Level,
			})
		}
		settings["users"] = users

	case "snell":
		shadowTLS := normalizeSnellShadowTLS(settings)
		delete(settings, "shadow_tls")
		if shadowTLS != nil {
			if snellVersion == 6 {
				return nil, fmt.Errorf("%w: snell shadowTls only supports snell v4/v5", ErrValidationFailed)
			}
			if snellObfsMode != "" && !strings.EqualFold(snellObfsMode, "none") {
				return nil, fmt.Errorf("%w: snell shadowTls cannot be combined with obfs %s", ErrValidationFailed, snellObfsMode)
			}
			settings["shadowTls"] = shadowTLS
		}
		users := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			entry := map[string]any{
				"psk":     c.CredentialSecret,
				"version": snellVersion,
				"email":   resolveRuntimeEmail(inboundTag, c),
				"level":   c.Level,
			}
			if snellObfsMode != "" {
				entry["obfsMode"] = snellObfsMode
			}
			if snellObfsHost != "" {
				entry["obfsHost"] = snellObfsHost
			}
			if snellV6Mode != "" {
				entry["v6Mode"] = snellV6Mode
			}
			users = append(users, entry)
		}
		settings["users"] = users

	case "mieru":
		l4 := strings.ToUpper(mapString(settings, "transport"))
		if l4 == "" {
			l4 = strings.ToUpper(strings.TrimSpace(transport))
		}
		if l4 != "UDP" {
			l4 = "TCP"
		}
		settings["transport"] = l4
		users := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			users = append(users, map[string]any{
				"username": resolveBaseEmail(c),
				"password": c.CredentialSecret,
				"email":    resolveRuntimeEmail(inboundTag, c),
				"level":    c.Level,
			})
		}
		settings["users"] = users

	case "naive":
		if fb := normalizeNaiveFallback(settings); fb != nil {
			settings["fallback"] = fb
		}
		users := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			users = append(users, map[string]any{
				"username": sanitizeNoColon(resolveBaseEmail(c)),
				"password": c.CredentialSecret,
				"email":    resolveRuntimeEmail(inboundTag, c),
				"level":    c.Level,
			})
		}
		settings["users"] = users

	case "ssh":
		if _, hasCamel := settings["hostKey"]; !hasCamel {
			if legacy, hasLegacy := settings["host_key"]; hasLegacy {
				settings["hostKey"] = legacy
			}
		}
		delete(settings, "host_key")
		if _, hasCamel := settings["serverVersion"]; !hasCamel {
			if legacy, hasLegacy := settings["server_version"]; hasLegacy {
				settings["serverVersion"] = legacy
			}
		}
		delete(settings, "server_version")
		users := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			if strings.TrimSpace(c.CredentialSecret) == "" {
				return nil, fmt.Errorf("%w: ssh user %q requires password", ErrValidationFailed, resolveBaseEmail(c))
			}
			users = append(users, map[string]any{
				"username": sanitizeNoColon(resolveBaseEmail(c)),
				"password": c.CredentialSecret,
				"email":    resolveRuntimeEmail(inboundTag, c),
				"level":    c.Level,
			})
		}
		settings["users"] = users

	case "hysteria":
		settings["version"] = 2
		users := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			users = append(users, map[string]any{
				"auth":  c.CredentialSecret,
				"email": resolveRuntimeEmail(inboundTag, c),
				"level": c.Level,
			})
		}
		settings["users"] = users

	case "masque":
		if len(mapStringSlice(settings, "address")) == 0 {
			settings["address"] = []string{"10.10.0.1/24"}
		}
		if mapInt(settings, "mtu") <= 0 {
			settings["mtu"] = 1280
		}
		users := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			users = append(users, map[string]any{
				"pass":  c.CredentialSecret,
				"email": resolveRuntimeEmail(inboundTag, c),
				"level": c.Level,
			})
		}
		settings["users"] = users

	case "wireguard":
		addrs := mapStringSlice(settings, "address")
		if len(addrs) == 0 {
			addrs = []string{"10.0.0.1/24"}
			settings["address"] = addrs
		}
		if mapInt(settings, "mtu") <= 0 {
			settings["mtu"] = 1420
		}
		usedIPs := make(map[string]bool, len(creds))
		for _, c := range creds {
			for _, ip := range c.AllocatedAllowedIPs {
				usedIPs[ip] = true
			}
		}
		peers := make([]map[string]any, 0, len(creds))
		for i, c := range creds {
			var pubKey string
			var allowedIPs []string
			var err error
			if c.WireGuardPublicKey != "" && len(c.AllocatedAllowedIPs) > 0 {
				pubKey = c.WireGuardPublicKey
				allowedIPs = append([]string(nil), c.AllocatedAllowedIPs...)
			} else {
				for offset := 0; ; offset++ {
					_, pubKey, allowedIPs, err = DeriveWireGuardClientIdentity(c.CredentialSecret, i+offset, addrs)
					if err != nil {
						return nil, err
					}
					if !usedIPs[allowedIPs[0]] {
						usedIPs[allowedIPs[0]] = true
						break
					}
					if offset > 65536 {
						return nil, fmt.Errorf("%w: %w: wireguard subnet exhausted", ErrValidationFailed, ErrWireGuardSubnetExhausted)
					}
				}
			}
			peers = append(peers, map[string]any{
				"publicKey":  pubKey,
				"allowedIPs": allowedIPs,
				"level":      c.Level,
				"email":      resolveRuntimeEmail(inboundTag, c),
			})
		}
		settings["peers"] = peers

	case "socks":
		authMode := mapString(settings, "auth")
		if authMode == "" {
			authMode = "password"
			settings["auth"] = authMode
		}
		if authMode == "noauth" {
			delete(settings, "accounts")
		} else {
			accts := make([]map[string]any, 0, len(creds))
			for _, c := range creds {
				accts = append(accts, map[string]any{
					"user": resolveBaseEmail(c),
					"pass": c.CredentialSecret,
				})
			}
			settings["accounts"] = accts
		}

	case "http":
		accts := make([]map[string]any, 0, len(creds))
		for _, c := range creds {
			accts = append(accts, map[string]any{
				"user": resolveBaseEmail(c),
				"pass": c.CredentialSecret,
			})
		}
		settings["accounts"] = accts

	default:
		return nil, fmt.Errorf("%w: unsupported protocol %q", ErrInvalidCombination, protocol)
	}

	return settings, nil
}

// BuildDeltaAccountJSON builds the exact JSON payload for InboundUserDelta.Account matching Xray-core-mmwx.
func BuildDeltaAccountJSON(protocol, settingsJSON, transport, security string, cred ProtocolCredInput) (json.RawMessage, error) {
	proto := normalizeProtoKey(protocol)
	settings := parseSettingsObject(settingsJSON)
	email := resolveRuntimeEmail("", cred)

	var obj map[string]any
	switch proto {
	case "vless":
		obj = map[string]any{
			"id":    cred.CredentialUUID,
			"email": email,
			"level": cred.Level,
		}
		if supportsFlow(transport, security) && strings.TrimSpace(cred.Flow) != "" {
			obj["flow"] = strings.TrimSpace(cred.Flow)
		}

	case "vmess":
		obj = map[string]any{
			"id":    cred.CredentialUUID,
			"email": email,
			"level": cred.Level,
		}

	case "trojan", "anytls":
		obj = map[string]any{
			"password": cred.CredentialSecret,
			"email":    email,
			"level":    cred.Level,
		}

	case "shadowsocks":
		method := resolveShadowsocksMethod(settings)
		if IsSS2022Method(method) {
			if err := ValidateShadowsocksMethod(method, true); err != nil {
				return nil, err
			}
			derivedKey, err := DeriveSS2022UserKey(method, cred.CredentialSecret)
			if err != nil {
				return nil, err
			}
			obj = map[string]any{
				"password": derivedKey,
				"email":    email,
				"level":    cred.Level,
			}
		} else {
			if err := ValidateShadowsocksMethod(method, true); err != nil {
				return nil, err
			}
			obj = map[string]any{
				"password": cred.CredentialSecret,
				"method":   method,
				"email":    email,
				"level":    cred.Level,
			}
		}

	case "snell":
		version, obfsMode, obfsHost, v6Mode := ExtractSnellInboundFields(settings)
		obj = map[string]any{
			"psk":     cred.CredentialSecret,
			"version": version,
			"email":   email,
			"level":   cred.Level,
		}
		if obfsMode != "" {
			obj["obfsMode"] = obfsMode
		}
		if obfsHost != "" {
			obj["obfsHost"] = obfsHost
		}
		if v6Mode != "" {
			obj["v6Mode"] = v6Mode
		}

	case "mieru":
		obj = map[string]any{
			"username": resolveBaseEmail(cred),
			"password": cred.CredentialSecret,
			"email":    email,
			"level":    cred.Level,
		}

	case "naive", "ssh":
		if proto == "ssh" && strings.TrimSpace(cred.CredentialSecret) == "" {
			return nil, fmt.Errorf("%w: ssh user %q requires password", ErrValidationFailed, resolveBaseEmail(cred))
		}
		obj = map[string]any{
			"username": sanitizeNoColon(resolveBaseEmail(cred)),
			"password": cred.CredentialSecret,
			"email":    email,
			"level":    cred.Level,
		}

	case "hysteria":
		obj = map[string]any{
			"auth":  cred.CredentialSecret,
			"email": email,
			"level": cred.Level,
		}

	case "masque", "wireguard", "socks", "http":
		return nil, fmt.Errorf("%w: %s", ErrDynamicDeltaUnsupported, proto)

	default:
		return nil, fmt.Errorf("%w: unsupported delta protocol %q", ErrInvalidCombination, protocol)
	}

	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, errors.New("marshal delta account: " + err.Error())
	}
	return json.RawMessage(raw), nil
}
