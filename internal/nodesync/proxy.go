package nodesync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/AoiTrace/subseek/internal/xraywizard"
)

// ErrWireGuardAllocationFailed is returned when a managed WireGuard peer cannot be resolved
// or allocated from the inbound's IP pool, preventing unsafe fallback to index-0 collisions.
var ErrWireGuardAllocationFailed = errors.New("wireguard peer allocation failed")

// UserCredential carries per-user or preview authentication fields injected into generated nodes.
type UserCredential struct {
	Email                string   `json:"email,omitempty"`
	UUID                 string   `json:"uuid,omitempty"`
	Password             string   `json:"password,omitempty"`
	PSK                  string   `json:"psk,omitempty"`
	Username             string   `json:"username,omitempty"`
	Flow                 string   `json:"flow,omitempty"`
	AllocatedIP          string   `json:"allocated_ip,omitempty"`
	AllocatedAllowedIPs  []string `json:"allocated_allowed_ips,omitempty"`
	ClientPrivateKey     string   `json:"client_private_key,omitempty"`
	RequireAllocatedPeer bool     `json:"require_allocated_peer,omitempty"`
}

// InboundProxySpec contains all metadata needed to project a managed Xray inbound into a client proxy.
type InboundProxySpec struct {
	InboundID       int64
	ServerID        int64
	Tag             string
	Remark          string
	Name            string
	Host            string
	Port            int
	PortRange       string
	Protocol        string
	Transport       string
	Security        string
	SettingsJSON    string
	StreamJSON      string
	SelfStealDomain string
	Credential      UserCredential
}

// EntryResolver optionally rewrites a node's public (host, port) to a forward-chain entry point.
type EntryResolver func(ctx context.Context, inboundID int64, host string, port int) (entryHost string, entryPort int, rewritten bool)

func normalizeProtocol(proto string) string {
	p := strings.ToLower(strings.TrimSpace(proto))
	switch p {
	case "hysteria", "hysteria2", "hy2":
		return "hysteria2"
	case "shadowsocks", "ss":
		return "ss"
	case "socks", "socks5":
		return "socks5"
	case "http", "https":
		return "http"
	case "naive", "naiveproxy":
		return "naive"
	case "wg", "wireguard":
		return "wireguard"
	default:
		return p
	}
}

func normalizeTransport(proto, transport string) string {
	t := strings.ToLower(strings.TrimSpace(transport))
	if t == "" {
		switch proto {
		case "mieru":
			return "tcp"
		case "hysteria2":
			return "hysteria"
		default:
			return "raw"
		}
	}
	return t
}

func normalizeSecurity(proto, security string) string {
	s := strings.ToLower(strings.TrimSpace(security))
	if s == "" {
		switch proto {
		case "naive", "hysteria2", "masque":
			return "tls"
		default:
			return "none"
		}
	}
	return s
}

func parseJSONObject(raw string) map[string]any {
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

func getMap(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	v, ok := m[key].(map[string]any)
	if !ok {
		return nil
	}
	return v
}

func getSlice(m map[string]any, key string) []any {
	if m == nil {
		return nil
	}
	v, ok := m[key].([]any)
	if !ok {
		return nil
	}
	return v
}

func getString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	switch v := m[key].(type) {
	case string:
		return strings.TrimSpace(v)
	default:
		return ""
	}
}

func getInt(m map[string]any, key string) int {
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

func getStringSlice(m map[string]any, key string) []string {
	arr := getSlice(m, key)
	if len(arr) == 0 {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, it := range arr {
		if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func getIntSlice(m map[string]any, key string) []int {
	arr := getSlice(m, key)
	if len(arr) == 0 {
		return nil
	}
	out := make([]int, 0, len(arr))
	for _, it := range arr {
		switch v := it.(type) {
		case float64:
			out = append(out, int(v))
		case int:
			out = append(out, v)
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}

func getStringMap(m map[string]any, key string) map[string]any {
	sub := getMap(m, key)
	if len(sub) == 0 {
		return nil
	}
	out := make(map[string]any, len(sub))
	for k, v := range sub {
		if s, ok := v.(string); ok {
			out[k] = s
		} else {
			out[k] = v
		}
	}
	return out
}

func firstSettingsEntry(settings map[string]any) map[string]any {
	for _, key := range []string{"clients", "users", "accounts"} {
		if arr := getSlice(settings, key); len(arr) > 0 {
			if m, ok := arr[0].(map[string]any); ok {
				return m
			}
		}
	}
	return nil
}

func resolveEffectiveCredential(spec InboundProxySpec, settings map[string]any) UserCredential {
	cred := spec.Credential
	first := firstSettingsEntry(settings)
	if first != nil {
		if cred.Email == "" {
			cred.Email = getString(first, "email")
		}
		if cred.UUID == "" {
			cred.UUID = getString(first, "id")
			if cred.UUID == "" {
				cred.UUID = getString(first, "uuid")
			}
		}
		if cred.Password == "" {
			for _, k := range []string{"password", "auth", "pass", "psk"} {
				if v := getString(first, k); v != "" {
					cred.Password = v
					break
				}
			}
		}
		if cred.PSK == "" {
			cred.PSK = getString(first, "psk")
		}
		if cred.Username == "" {
			for _, k := range []string{"username", "user"} {
				if v := getString(first, k); v != "" {
					cred.Username = v
					break
				}
			}
		}
		if cred.Flow == "" {
			cred.Flow = getString(first, "flow")
		}
	}
	if cred.PSK == "" && cred.Password != "" {
		cred.PSK = cred.Password
	}
	if cred.Password == "" && cred.PSK != "" {
		cred.Password = cred.PSK
	}
	if cred.Username == "" && cred.Email != "" {
		cred.Username = cred.Email
	}
	return cred
}

func resolveMasqueUsername(tag string, cred UserCredential) string {
	base := strings.TrimSpace(cred.Email)
	if base == "" {
		base = strings.TrimSpace(cred.Username)
	}
	if base == "" {
		return ""
	}
	return xraywizard.EncodeRuntimeEmail(tag, base)
}

type tlsRealityMeta struct {
	isTLS       bool
	isReality   bool
	sni         string
	alpn        []string
	fingerprint string
	publicKey   string
	shortID     string
	spiderX     string
}

func extractTLSReality(spec InboundProxySpec, stream map[string]any, security string) tlsRealityMeta {
	var meta tlsRealityMeta
	tlsSettings := getMap(stream, "tlsSettings")
	realitySettings := getMap(stream, "realitySettings")
	if security == "reality" || (security == "none" && len(realitySettings) > 0) {
		meta.isReality = true
		meta.isTLS = true
	} else if security == "tls" || (security == "none" && len(tlsSettings) > 0) {
		meta.isTLS = true
	}

	if tlsSettings != nil {
		meta.sni = getString(tlsSettings, "serverName")
		meta.alpn = getStringSlice(tlsSettings, "alpn")
		meta.fingerprint = getString(tlsSettings, "fingerprint")
	}
	if realitySettings != nil {
		if meta.sni == "" {
			meta.sni = getString(realitySettings, "serverName")
		}
		if meta.sni == "" {
			if names := getStringSlice(realitySettings, "serverNames"); len(names) > 0 {
				meta.sni = names[0]
			}
		}
		if meta.fingerprint == "" {
			meta.fingerprint = getString(realitySettings, "fingerprint")
		}
		if meta.fingerprint == "" {
			meta.fingerprint = "chrome"
		}
		meta.publicKey = getString(realitySettings, "publicKey")
		if meta.publicKey == "" {
			if priv := getString(realitySettings, "privateKey"); priv != "" {
				if derived, err := xraywizard.DeriveRealityPublicKey(priv); err == nil {
					meta.publicKey = derived
				}
			}
		}
		meta.shortID = getString(realitySettings, "shortId")
		if meta.shortID == "" {
			if sids := getStringSlice(realitySettings, "shortIds"); len(sids) > 0 {
				meta.shortID = sids[0]
			}
		}
		meta.spiderX = getString(realitySettings, "spiderX")
	}
	if meta.sni == "" && strings.TrimSpace(spec.SelfStealDomain) != "" {
		meta.sni = strings.TrimSpace(spec.SelfStealDomain)
	}
	return meta
}

func resolveSSPassword(settings map[string]any, cred UserCredential) (cipher, password string) {
	cipher = getString(settings, "method")
	if cipher == "" {
		if first := firstSettingsEntry(settings); first != nil {
			cipher = getString(first, "method")
		}
	}
	if cipher == "" {
		cipher = "2022-blake3-aes-128-gcm"
	}
	userPass := cred.Password
	serverPass := getString(settings, "password")
	if xraywizard.IsSS2022Method(cipher) && serverPass != "" && userPass != "" && !strings.Contains(userPass, ":") && userPass != serverPass {
		if derived, err := xraywizard.DeriveSS2022UserKey(cipher, userPass); err == nil {
			return cipher, serverPass + ":" + derived
		}
		return cipher, serverPass + ":" + userPass
	}
	if userPass != "" {
		return cipher, userPass
	}
	return cipher, serverPass
}

func extractHysteriaObfs(stream map[string]any) (obfsType, obfsPassword string) {
	if fm := getMap(stream, "finalmask"); fm != nil {
		for _, item := range getSlice(fm, "udp") {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			t := strings.ToLower(getString(entry, "type"))
			if t == "salamander" {
				pw := getString(getMap(entry, "settings"), "password")
				if pw == "" {
					pw = getString(entry, "password")
				}
				return "salamander", pw
			}
		}
	}
	if hy := getMap(stream, "hysteriaSettings"); hy != nil {
		if obfs := getMap(hy, "obfs"); obfs != nil {
			t := strings.ToLower(getString(obfs, "type"))
			if t == "" {
				t = "salamander"
			}
			return t, getString(obfs, "password")
		}
	}
	return "", ""
}

func extractSnellParams(settings map[string]any) (version int, obfsMode, obfsHost string, shadowTLS map[string]any) {
	version, obfsMode, obfsHost, _ = xraywizard.ExtractSnellInboundFields(settings)
	shadowTLS = getMap(settings, "shadowTls")
	if len(shadowTLS) == 0 {
		shadowTLS = getMap(settings, "shadow_tls")
	}
	return version, obfsMode, obfsHost, shadowTLS
}

func stripCIDRMask(addr string) string {
	trimmed := strings.TrimSpace(addr)
	if idx := strings.Index(trimmed, "/"); idx > 0 {
		return trimmed[:idx]
	}
	return trimmed
}

func extractWireGuardDetails(settings map[string]any, cred UserCredential) (ipv4, ipv6 string, allowedIPs []string, pubKey, privKey string, mtu int, reserved []int, err error) {
	addrs := getStringSlice(settings, "address")
	if len(addrs) > 0 {
		first := stripCIDRMask(addrs[0])
		if strings.Contains(first, ":") {
			ipv6 = first
		} else {
			ipv4 = first
		}
	}
	pubKey = getString(settings, "publicKey")
	if pubKey == "" {
		if secret := getString(settings, "secretKey"); secret != "" {
			if derived, derr := xraywizard.DeriveWireGuardPublicKey(secret); derr == nil {
				pubKey = derived
			}
		}
	}

	hasPersistedIP := false
	if len(cred.AllocatedAllowedIPs) > 0 {
		hasPersistedIP = true
		ipv4, ipv6 = "", ""
		allowedIPs = make([]string, 0, len(cred.AllocatedAllowedIPs))
		for _, entry := range cred.AllocatedAllowedIPs {
			trimmed := strings.TrimSpace(entry)
			if trimmed == "" {
				continue
			}
			hostIP := stripCIDRMask(trimmed)
			if strings.Contains(hostIP, ":") {
				if ipv6 == "" {
					ipv6 = hostIP
				}
				if !strings.Contains(trimmed, "/") {
					trimmed += "/128"
				}
			} else {
				if ipv4 == "" {
					ipv4 = hostIP
				}
				if !strings.Contains(trimmed, "/") {
					trimmed += "/32"
				}
			}
			allowedIPs = append(allowedIPs, trimmed)
		}
	} else if strings.TrimSpace(cred.AllocatedIP) != "" {
		hasPersistedIP = true
		ipv4, ipv6 = "", ""
		hostIP := stripCIDRMask(cred.AllocatedIP)
		if strings.Contains(hostIP, ":") {
			ipv6 = hostIP
			allowedIPs = []string{hostIP + "/128"}
		} else {
			ipv4 = hostIP
			allowedIPs = []string{hostIP + "/32"}
		}
	}

	if cred.RequireAllocatedPeer {
		if !hasPersistedIP || strings.TrimSpace(cred.ClientPrivateKey) == "" {
			return "", "", nil, "", "", 0, nil, fmt.Errorf("%w: missing persisted WireGuard peer allocation", ErrWireGuardAllocationFailed)
		}
		privKey = strings.TrimSpace(cred.ClientPrivateKey)
	} else if strings.TrimSpace(cred.ClientPrivateKey) != "" {
		privKey = strings.TrimSpace(cred.ClientPrivateKey)
	} else {
		privKey = cred.Password
		if privKey == "" {
			privKey = getString(settings, "clientPrivateKey")
		}
		if cred.Password != "" {
			if _, kerr := xraywizard.DeriveWireGuardPublicKey(cred.Password); kerr != nil {
				if derivedPriv, _, derivedAllowed, derr := xraywizard.DeriveWireGuardClientIdentity(cred.Password, 0, addrs); derr == nil {
					privKey = derivedPriv
					if !hasPersistedIP && len(derivedAllowed) > 0 {
						ipv4 = stripCIDRMask(derivedAllowed[0])
						allowedIPs = derivedAllowed
					}
				}
			}
		}
	}

	if len(allowedIPs) == 0 {
		if ipv4 != "" {
			allowedIPs = append(allowedIPs, ipv4+"/32")
		}
		if ipv6 != "" {
			allowedIPs = append(allowedIPs, ipv6+"/128")
		}
	}

	mtu = getInt(settings, "mtu")
	if mtu <= 0 {
		mtu = 1420
	}
	if r := getIntSlice(settings, "reserved"); len(r) == 3 {
		reserved = r
	}
	return ipv4, ipv6, allowedIPs, pubKey, privKey, mtu, reserved, nil
}

func extractWireGuardParams(settings map[string]any, cred UserCredential) (ip, pubKey, privKey string, mtu int, reserved []int) {
	ipv4, ipv6, _, pub, priv, m, res, err := extractWireGuardDetails(settings, cred)
	if err != nil {
		return "", "", "", 0, nil
	}
	ip = ipv4
	if ip == "" {
		ip = ipv6
	}
	return ip, pub, priv, m, res
}

func applyClashTransport(proxy map[string]any, transport string, stream map[string]any) {
	switch transport {
	case "ws":
		proxy["network"] = "ws"
		wsOpts := map[string]any{}
		if ws := getMap(stream, "wsSettings"); ws != nil {
			if path := getString(ws, "path"); path != "" {
				wsOpts["path"] = path
			} else {
				wsOpts["path"] = "/"
			}
			headers := getStringMap(ws, "headers")
			if host := getString(ws, "host"); host != "" {
				if headers == nil {
					headers = map[string]any{}
				}
				if _, exists := headers["Host"]; !exists {
					headers["Host"] = host
				}
			}
			if len(headers) > 0 {
				wsOpts["headers"] = headers
			}
		} else {
			wsOpts["path"] = "/"
		}
		proxy["ws-opts"] = wsOpts

	case "grpc":
		proxy["network"] = "grpc"
		svc := "grpc"
		if gs := getMap(stream, "grpcSettings"); gs != nil {
			if s := getString(gs, "serviceName"); s != "" {
				svc = s
			}
		}
		proxy["grpc-opts"] = map[string]any{
			"grpc-service-name": svc,
		}

	case "httpupgrade":
		proxy["network"] = "ws"
		wsOpts := map[string]any{
			"v2ray-http-upgrade": true,
		}
		if hu := getMap(stream, "httpupgradeSettings"); hu != nil {
			if path := getString(hu, "path"); path != "" {
				wsOpts["path"] = path
			} else {
				wsOpts["path"] = "/"
			}
			headers := getStringMap(hu, "headers")
			if host := getString(hu, "host"); host != "" {
				if headers == nil {
					headers = map[string]any{}
				}
				if _, exists := headers["Host"]; !exists {
					headers["Host"] = host
				}
			}
			if len(headers) > 0 {
				wsOpts["headers"] = headers
			}
		} else {
			wsOpts["path"] = "/"
		}
		proxy["ws-opts"] = wsOpts

	case "xhttp":
		proxy["network"] = "xhttp"
		xhOpts := map[string]any{}
		if xh := getMap(stream, "xhttpSettings"); xh != nil {
			if path := getString(xh, "path"); path != "" {
				xhOpts["path"] = path
			} else {
				xhOpts["path"] = "/"
			}
			if host := getString(xh, "host"); host != "" {
				xhOpts["host"] = host
			}
			if mode := getString(xh, "mode"); mode != "" {
				xhOpts["mode"] = mode
			} else {
				xhOpts["mode"] = "auto"
			}
			if extra := getMap(xh, "extra"); len(extra) > 0 {
				xhOpts["extra"] = extra
				if dl := getMap(extra, "downloadSettings"); len(dl) > 0 {
					xhOpts["download-settings"] = dl
				}
			}
		} else {
			xhOpts["path"] = "/"
			xhOpts["mode"] = "auto"
		}
		proxy["xhttp-opts"] = xhOpts

	case "raw", "tcp":
		proxy["network"] = "tcp"
	}
}

func applyClashRealityTLS(proxy map[string]any, meta tlsRealityMeta, useSNI bool) {
	if !meta.isTLS {
		return
	}
	proxy["tls"] = true
	if meta.sni != "" {
		if useSNI {
			proxy["sni"] = meta.sni
		} else {
			proxy["servername"] = meta.sni
		}
	}
	if len(meta.alpn) > 0 {
		proxy["alpn"] = meta.alpn
	}
	if meta.fingerprint != "" {
		proxy["client-fingerprint"] = meta.fingerprint
	}
	if meta.isReality {
		ro := map[string]any{}
		if meta.publicKey != "" {
			ro["public-key"] = meta.publicKey
		}
		ro["short-id"] = meta.shortID
		proxy["reality-opts"] = ro
	}
}

// BuildClashProxy converts a managed Xray inbound specification into a lossless Mihomo/Clash Meta proxy map.
func BuildClashProxy(spec InboundProxySpec) (map[string]any, error) {
	proto := normalizeProtocol(spec.Protocol)
	if proto == "" {
		return nil, errors.New("protocol is required")
	}
	host := strings.TrimSpace(spec.Host)
	if host == "" {
		return nil, errors.New("host is required")
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = strings.TrimSpace(spec.Remark)
	}
	if name == "" {
		name = strings.TrimSpace(spec.Tag)
	}
	if name == "" {
		name = fmt.Sprintf("%s-%d", proto, spec.Port)
	}

	transport := normalizeTransport(proto, spec.Transport)
	security := normalizeSecurity(proto, spec.Security)
	settings := parseJSONObject(spec.SettingsJSON)
	stream := parseJSONObject(spec.StreamJSON)
	if stNet := strings.ToLower(getString(stream, "network")); stNet != "" && spec.Transport == "" {
		transport = stNet
	}
	if stSec := strings.ToLower(getString(stream, "security")); stSec != "" && spec.Security == "" {
		security = stSec
	}

	cred := resolveEffectiveCredential(spec, settings)
	tlsMeta := extractTLSReality(spec, stream, security)

	proxy := map[string]any{
		"name":   name,
		"server": host,
	}
	if spec.Port > 0 {
		proxy["port"] = spec.Port
	}

	switch proto {
	case "vless":
		proxy["type"] = "vless"
		proxy["uuid"] = cred.UUID
		proxy["udp"] = true
		if cred.Flow != "" && (transport == "raw" || transport == "tcp") && tlsMeta.isTLS {
			proxy["flow"] = cred.Flow
		}
		applyClashTransport(proxy, transport, stream)
		applyClashRealityTLS(proxy, tlsMeta, false)

	case "vmess":
		proxy["type"] = "vmess"
		proxy["uuid"] = cred.UUID
		proxy["alterId"] = 0
		proxy["cipher"] = "auto"
		proxy["udp"] = true
		applyClashTransport(proxy, transport, stream)
		applyClashRealityTLS(proxy, tlsMeta, false)

	case "trojan":
		proxy["type"] = "trojan"
		proxy["password"] = cred.Password
		proxy["udp"] = true
		applyClashTransport(proxy, transport, stream)
		applyClashRealityTLS(proxy, tlsMeta, true)

	case "hysteria2":
		proxy["type"] = "hysteria2"
		proxy["password"] = cred.Password
		proxy["udp"] = true
		if strings.TrimSpace(spec.PortRange) != "" {
			proxy["ports"] = strings.TrimSpace(spec.PortRange)
		}
		if hy := getMap(stream, "hysteriaSettings"); hy != nil {
			if bw := getMap(hy, "bandwidth"); bw != nil {
				if up := getString(bw, "up"); up != "" {
					proxy["up"] = up
				}
				if down := getString(bw, "down"); down != "" {
					proxy["down"] = down
				}
			}
		}
		if obfsType, obfsPass := extractHysteriaObfs(stream); obfsType != "" {
			proxy["obfs"] = obfsType
			if obfsPass != "" {
				proxy["obfs-password"] = obfsPass
			}
		}
		if tlsMeta.sni != "" {
			proxy["sni"] = tlsMeta.sni
		}
		if len(tlsMeta.alpn) > 0 {
			proxy["alpn"] = tlsMeta.alpn
		}

	case "anytls":
		proxy["type"] = "anytls"
		proxy["password"] = cred.Password
		proxy["udp"] = true
		proxy["tls"] = true
		if tlsMeta.sni != "" {
			proxy["sni"] = tlsMeta.sni
		}
		if len(tlsMeta.alpn) > 0 {
			proxy["alpn"] = tlsMeta.alpn
		}
		if tlsMeta.fingerprint != "" {
			proxy["client-fingerprint"] = tlsMeta.fingerprint
		}
		if tlsMeta.isReality {
			// Match proxyparser/substore issue #116: retain network=tcp so Clash/Stash/Loon
			// filter out AnyTLS+REALITY while sing-box keeps it.
			proxy["network"] = "tcp"
			ro := map[string]any{}
			if tlsMeta.publicKey != "" {
				ro["public-key"] = tlsMeta.publicKey
			}
			ro["short-id"] = tlsMeta.shortID
			proxy["reality-opts"] = ro
		}

	case "snell":
		version, obfsMode, obfsHost, shadowTLS := extractSnellParams(settings)
		proxy["type"] = "snell"
		proxy["version"] = version
		proxy["psk"] = cred.PSK
		proxy["udp"] = true
		if obfsMode != "" {
			opts := map[string]any{"mode": obfsMode}
			if obfsHost != "" {
				opts["host"] = obfsHost
			}
			proxy["obfs-opts"] = opts
		}
		if len(shadowTLS) > 0 {
			pluginOpts := map[string]any{
				"version": 3,
			}
			if pw := getString(shadowTLS, "password"); pw != "" {
				pluginOpts["password"] = pw
			}
			if hs := getString(shadowTLS, "handshake"); hs != "" {
				if idx := strings.LastIndex(hs, ":"); idx > 0 {
					pluginOpts["host"] = hs[:idx]
				} else {
					pluginOpts["host"] = hs
				}
			}
			proxy["plugin"] = "shadow-tls"
			proxy["plugin-opts"] = pluginOpts
		}

	case "mieru":
		proxy["type"] = "mieru"
		l4 := strings.ToUpper(getString(settings, "transport"))
		if l4 == "" {
			l4 = strings.ToUpper(transport)
		}
		if l4 != "UDP" {
			l4 = "TCP"
		}
		proxy["transport"] = l4
		proxy["username"] = cred.Username
		proxy["password"] = cred.Password
		proxy["udp"] = true
		if strings.TrimSpace(spec.PortRange) != "" {
			proxy["port-range"] = strings.TrimSpace(spec.PortRange)
		}

	case "naive":
		proxy["type"] = "http"
		proxy["tls"] = true
		proxy["username"] = cred.Username
		proxy["password"] = cred.Password
		if tlsMeta.sni != "" {
			proxy["sni"] = tlsMeta.sni
		}
		if len(tlsMeta.alpn) > 0 {
			proxy["alpn"] = tlsMeta.alpn
		} else {
			proxy["alpn"] = []string{"h2", "http/1.1"}
		}

	case "ss":
		cipher, pass := resolveSSPassword(settings, cred)
		proxy["type"] = "ss"
		proxy["cipher"] = cipher
		proxy["password"] = pass
		proxy["udp"] = true
		if transport == "ws" || transport == "grpc" {
			applyClashTransport(proxy, transport, stream)
			applyClashRealityTLS(proxy, tlsMeta, false)
		}

	case "wireguard":
		ipv4, ipv6, _, pubKey, privKey, mtu, reserved, werr := extractWireGuardDetails(settings, cred)
		if werr != nil {
			return nil, werr
		}
		proxy["type"] = "wireguard"
		proxy["udp"] = true
		proxy["remote-dns-resolve"] = true
		if ipv4 != "" {
			proxy["ip"] = ipv4
		}
		if ipv6 != "" {
			proxy["ipv6"] = ipv6
		}
		if pubKey != "" {
			proxy["public-key"] = pubKey
		}
		if privKey != "" {
			proxy["private-key"] = privKey
		}
		if mtu > 0 {
			proxy["mtu"] = mtu
		}
		if len(reserved) == 3 {
			proxy["reserved"] = reserved
		}

	case "socks5":
		proxy["type"] = "socks5"
		udp := true
		if v, ok := settings["udp"].(bool); ok {
			udp = v
		}
		proxy["udp"] = udp
		if getString(settings, "auth") != "noauth" {
			if cred.Username != "" {
				proxy["username"] = cred.Username
			}
			if cred.Password != "" {
				proxy["password"] = cred.Password
			}
		}

	case "http":
		proxy["type"] = "http"
		if cred.Username != "" {
			proxy["username"] = cred.Username
		}
		if cred.Password != "" {
			proxy["password"] = cred.Password
		}
		if tlsMeta.isTLS {
			proxy["tls"] = true
			if tlsMeta.sni != "" {
				proxy["sni"] = tlsMeta.sni
			}
		}

	case "ssh":
		proxy["type"] = "ssh"
		proxy["username"] = cred.Username
		if cred.Password != "" {
			proxy["password"] = cred.Password
		}

	case "masque":
		proxy["type"] = "masque"
		proxy["udp"] = true
		masqueUser := resolveMasqueUsername(spec.Tag, cred)
		if masqueUser != "" {
			proxy["username"] = masqueUser
		}
		if cred.Password != "" {
			proxy["password"] = cred.Password
		}
		if tlsMeta.sni != "" {
			proxy["sni"] = tlsMeta.sni
		}
		if addrs := getStringSlice(settings, "address"); len(addrs) > 0 {
			addr := addrs[0]
			if idx := strings.Index(addr, "/"); idx > 0 {
				addr = addr[:idx]
			}
			proxy["ip"] = addr
		}
		if mtu := getInt(settings, "mtu"); mtu > 0 {
			proxy["mtu"] = mtu
		}

	default:
		proxy["type"] = proto
	}

	return proxy, nil
}

// BuildShareURI converts a managed Xray inbound specification into a standard share URI string.
func BuildShareURI(spec InboundProxySpec) string {
	uri, err := BuildShareURIWithError(spec)
	if err != nil {
		return ""
	}
	return uri
}

// BuildShareURIWithError converts a managed Xray inbound specification into a standard share URI string,
// returning an explicit error when a managed WireGuard peer allocation is missing.
func BuildShareURIWithError(spec InboundProxySpec) (string, error) {
	proto := normalizeProtocol(spec.Protocol)
	host := strings.TrimSpace(spec.Host)
	if proto == "" || host == "" {
		return "", nil
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = strings.TrimSpace(spec.Remark)
	}
	if name == "" {
		name = strings.TrimSpace(spec.Tag)
	}
	transport := normalizeTransport(proto, spec.Transport)
	security := normalizeSecurity(proto, spec.Security)
	settings := parseJSONObject(spec.SettingsJSON)
	stream := parseJSONObject(spec.StreamJSON)
	if stNet := strings.ToLower(getString(stream, "network")); stNet != "" && spec.Transport == "" {
		transport = stNet
	}
	if stSec := strings.ToLower(getString(stream, "security")); stSec != "" && spec.Security == "" {
		security = stSec
	}
	cred := resolveEffectiveCredential(spec, settings)
	tlsMeta := extractTLSReality(spec, stream, security)
	frag := url.QueryEscape(name)
	hostPort := formatHostPort(host, spec.Port)

	q := url.Values{}
	if tlsMeta.isReality {
		q.Set("security", "reality")
		if tlsMeta.publicKey != "" {
			q.Set("pbk", tlsMeta.publicKey)
		}
		if tlsMeta.shortID != "" {
			q.Set("sid", tlsMeta.shortID)
		}
		if tlsMeta.fingerprint != "" {
			q.Set("fp", tlsMeta.fingerprint)
		}
	} else if tlsMeta.isTLS {
		q.Set("security", "tls")
		if tlsMeta.fingerprint != "" {
			q.Set("fp", tlsMeta.fingerprint)
		}
	}
	if tlsMeta.sni != "" {
		q.Set("sni", tlsMeta.sni)
	}
	if len(tlsMeta.alpn) > 0 {
		q.Set("alpn", strings.Join(tlsMeta.alpn, ","))
	}

	applyStreamQuery := func() {
		netType := transport
		if netType == "raw" {
			netType = "tcp"
		}
		q.Set("type", netType)
		switch transport {
		case "ws":
			if ws := getMap(stream, "wsSettings"); ws != nil {
				q.Set("path", fallbackStr(getString(ws, "path"), "/"))
				if h := getString(ws, "host"); h != "" {
					q.Set("host", h)
				} else if hdr := getStringMap(ws, "headers"); hdr != nil {
					if hh, ok := hdr["Host"].(string); ok && hh != "" {
						q.Set("host", hh)
					}
				}
			}
		case "grpc":
			if gs := getMap(stream, "grpcSettings"); gs != nil {
				q.Set("serviceName", fallbackStr(getString(gs, "serviceName"), "grpc"))
			}
		case "httpupgrade":
			if hu := getMap(stream, "httpupgradeSettings"); hu != nil {
				q.Set("path", fallbackStr(getString(hu, "path"), "/"))
				if h := getString(hu, "host"); h != "" {
					q.Set("host", h)
				}
			}
		case "xhttp":
			if xh := getMap(stream, "xhttpSettings"); xh != nil {
				q.Set("path", fallbackStr(getString(xh, "path"), "/"))
				if h := getString(xh, "host"); h != "" {
					q.Set("host", h)
				}
				q.Set("mode", fallbackStr(getString(xh, "mode"), "auto"))
				if extra := getMap(xh, "extra"); len(extra) > 0 {
					if b, err := json.Marshal(extra); err == nil {
						q.Set("extra", string(b))
					}
				}
			}
		}
	}

	switch proto {
	case "vless":
		applyStreamQuery()
		if cred.Flow != "" && (transport == "raw" || transport == "tcp") && tlsMeta.isTLS {
			q.Set("flow", cred.Flow)
		}
		return fmt.Sprintf("vless://%s@%s?%s#%s", cred.UUID, hostPort, q.Encode(), frag), nil

	case "vmess":
		netType := transport
		if netType == "raw" {
			netType = "tcp"
		}
		path, vHost := "", ""
		switch transport {
		case "ws":
			if ws := getMap(stream, "wsSettings"); ws != nil {
				path = getString(ws, "path")
				vHost = getString(ws, "host")
			}
		case "grpc":
			if gs := getMap(stream, "grpcSettings"); gs != nil {
				path = getString(gs, "serviceName")
			}
		case "httpupgrade":
			if hu := getMap(stream, "httpupgradeSettings"); hu != nil {
				path = getString(hu, "path")
				vHost = getString(hu, "host")
			}
		}
		tlsVal := ""
		if tlsMeta.isTLS {
			tlsVal = "tls"
		}
		obj := map[string]any{
			"v":    "2",
			"ps":   name,
			"add":  host,
			"port": strconv.Itoa(spec.Port),
			"id":   cred.UUID,
			"aid":  "0",
			"net":  netType,
			"type": "none",
			"host": vHost,
			"path": path,
			"tls":  tlsVal,
			"sni":  tlsMeta.sni,
		}
		raw, _ := json.Marshal(obj)
		return "vmess://" + base64.StdEncoding.EncodeToString(raw), nil

	case "trojan":
		applyStreamQuery()
		return fmt.Sprintf("trojan://%s@%s?%s#%s", url.QueryEscape(cred.Password), hostPort, q.Encode(), frag), nil

	case "hysteria2":
		hyQ := url.Values{}
		if tlsMeta.sni != "" {
			hyQ.Set("sni", tlsMeta.sni)
		}
		if obfsType, obfsPass := extractHysteriaObfs(stream); obfsType != "" {
			hyQ.Set("obfs", obfsType)
			if obfsPass != "" {
				hyQ.Set("obfs-password", obfsPass)
			}
		}
		if strings.TrimSpace(spec.PortRange) != "" {
			hyQ.Set("mport", strings.TrimSpace(spec.PortRange))
		}
		if encoded := hyQ.Encode(); encoded != "" {
			return fmt.Sprintf("hysteria2://%s@%s?%s#%s", url.QueryEscape(cred.Password), hostPort, encoded, frag), nil
		}
		return fmt.Sprintf("hysteria2://%s@%s#%s", url.QueryEscape(cred.Password), hostPort, frag), nil

	case "anytls":
		return fmt.Sprintf("anytls://%s@%s?%s#%s", url.QueryEscape(cred.Password), hostPort, q.Encode(), frag), nil

	case "snell":
		version, obfsMode, obfsHost, _ := extractSnellParams(settings)
		sq := url.Values{}
		sq.Set("version", strconv.Itoa(version))
		if obfsMode != "" {
			sq.Set("obfs", obfsMode)
		}
		if obfsHost != "" {
			sq.Set("obfs-host", obfsHost)
		}
		return fmt.Sprintf("snell://%s@%s?%s#%s", url.QueryEscape(cred.PSK), hostPort, sq.Encode(), frag), nil

	case "mieru":
		mq := url.Values{}
		l4 := strings.ToUpper(getString(settings, "transport"))
		if l4 == "" {
			l4 = strings.ToUpper(transport)
		}
		if l4 != "UDP" {
			l4 = "TCP"
		}
		mq.Set("protocol", l4)
		if spec.Port > 0 {
			mq.Set("port", strconv.Itoa(spec.Port))
		}
		if strings.TrimSpace(spec.PortRange) != "" {
			mq.Set("port-range", strings.TrimSpace(spec.PortRange))
		}
		if name != "" {
			mq.Set("profile", name)
		}
		return fmt.Sprintf("mierus://%s:%s@%s?%s", url.QueryEscape(cred.Username), url.QueryEscape(cred.Password), formatHost(host), mq.Encode()), nil

	case "naive":
		nq := url.Values{}
		if tlsMeta.sni != "" {
			nq.Set("sni", tlsMeta.sni)
		}
		if encoded := nq.Encode(); encoded != "" {
			return fmt.Sprintf("naive+https://%s:%s@%s?%s#%s", url.QueryEscape(cred.Username), url.QueryEscape(cred.Password), hostPort, encoded, frag), nil
		}
		return fmt.Sprintf("naive+https://%s:%s@%s#%s", url.QueryEscape(cred.Username), url.QueryEscape(cred.Password), hostPort, frag), nil

	case "ss":
		cipher, pass := resolveSSPassword(settings, cred)
		creds := base64.RawURLEncoding.EncodeToString([]byte(cipher + ":" + pass))
		return fmt.Sprintf("ss://%s@%s#%s", creds, hostPort, frag), nil

	case "wireguard":
		_, _, allowedIPs, pubKey, privKey, mtu, reserved, werr := extractWireGuardDetails(settings, cred)
		if werr != nil {
			return "", werr
		}
		wq := url.Values{}
		if pubKey != "" {
			wq.Set("publickey", pubKey)
		}
		if len(allowedIPs) > 0 {
			wq.Set("address", strings.Join(allowedIPs, ","))
		}
		if mtu > 0 {
			wq.Set("mtu", strconv.Itoa(mtu))
		}
		if len(reserved) == 3 {
			wq.Set("reserved", fmt.Sprintf("%d,%d,%d", reserved[0], reserved[1], reserved[2]))
		}
		return fmt.Sprintf("wireguard://%s@%s?%s#%s", url.QueryEscape(privKey), hostPort, wq.Encode(), frag), nil

	case "socks5":
		if cred.Username != "" || cred.Password != "" {
			return fmt.Sprintf("socks5://%s:%s@%s#%s", url.QueryEscape(cred.Username), url.QueryEscape(cred.Password), hostPort, frag), nil
		}
		return fmt.Sprintf("socks5://%s#%s", hostPort, frag), nil

	case "http":
		scheme := "http"
		if tlsMeta.isTLS {
			scheme = "https"
		}
		if cred.Username != "" || cred.Password != "" {
			return fmt.Sprintf("%s://%s:%s@%s#%s", scheme, url.QueryEscape(cred.Username), url.QueryEscape(cred.Password), hostPort, frag), nil
		}
		return fmt.Sprintf("%s://%s#%s", scheme, hostPort, frag), nil

	case "ssh":
		if cred.Username != "" || cred.Password != "" {
			return fmt.Sprintf("ssh://%s:%s@%s#%s", url.QueryEscape(cred.Username), url.QueryEscape(cred.Password), hostPort, frag), nil
		}
		return fmt.Sprintf("ssh://%s#%s", hostPort, frag), nil

	case "masque":
		mq := url.Values{}
		if tlsMeta.sni != "" {
			mq.Set("sni", tlsMeta.sni)
		}
		masqueUser := resolveMasqueUsername(spec.Tag, cred)
		authInfo := url.QueryEscape(cred.Password)
		if masqueUser != "" {
			authInfo = url.QueryEscape(masqueUser) + ":" + url.QueryEscape(cred.Password)
		}
		if encoded := mq.Encode(); encoded != "" {
			return fmt.Sprintf("masque://%s@%s?%s#%s", authInfo, hostPort, encoded, frag), nil
		}
		return fmt.Sprintf("masque://%s@%s#%s", authInfo, hostPort, frag), nil

	default:
		return "", nil
	}
}

func formatHost(host string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]"
	}
	return host
}

func formatHostPort(host string, port int) string {
	if port <= 0 {
		return formatHost(host)
	}
	return fmt.Sprintf("%s:%d", formatHost(host), port)
}

func fallbackStr(val, def string) string {
	if strings.TrimSpace(val) == "" {
		return def
	}
	return val
}

// BuildSingBoxOutbound converts a managed Xray inbound specification into a sing-box outbound map,
// using identical SS2022 key derivation and persisted WireGuard allocations as BuildClashProxy.
func BuildSingBoxOutbound(spec InboundProxySpec) (map[string]any, error) {
	proto := normalizeProtocol(spec.Protocol)
	if proto == "" {
		return nil, errors.New("protocol is required")
	}
	host := strings.TrimSpace(spec.Host)
	if host == "" {
		return nil, errors.New("host is required")
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = strings.TrimSpace(spec.Remark)
	}
	if name == "" {
		name = strings.TrimSpace(spec.Tag)
	}
	if name == "" {
		name = fmt.Sprintf("%s-%d", proto, spec.Port)
	}

	transport := normalizeTransport(proto, spec.Transport)
	security := normalizeSecurity(proto, spec.Security)
	settings := parseJSONObject(spec.SettingsJSON)
	stream := parseJSONObject(spec.StreamJSON)
	if stNet := strings.ToLower(getString(stream, "network")); stNet != "" && spec.Transport == "" {
		transport = stNet
	}
	if stSec := strings.ToLower(getString(stream, "security")); stSec != "" && spec.Security == "" {
		security = stSec
	}

	cred := resolveEffectiveCredential(spec, settings)
	tlsMeta := extractTLSReality(spec, stream, security)

	out := map[string]any{
		"tag":         name,
		"server":      host,
		"server_port": spec.Port,
	}

	if tlsMeta.isTLS && proto != "wireguard" && proto != "ss" {
		tlsObj := map[string]any{"enabled": true}
		if tlsMeta.sni != "" {
			tlsObj["server_name"] = tlsMeta.sni
		}
		if len(tlsMeta.alpn) > 0 {
			tlsObj["alpn"] = tlsMeta.alpn
		}
		if tlsMeta.isReality {
			tlsObj["reality"] = map[string]any{
				"enabled":    true,
				"public_key": tlsMeta.publicKey,
				"short_id":   tlsMeta.shortID,
			}
			tlsObj["utls"] = map[string]any{
				"enabled":     true,
				"fingerprint": fallbackStr(tlsMeta.fingerprint, "chrome"),
			}
		}
		out["tls"] = tlsObj
	}

	switch proto {
	case "vless":
		out["type"] = "vless"
		out["uuid"] = cred.UUID
		if cred.Flow != "" && (transport == "raw" || transport == "tcp") && tlsMeta.isTLS {
			out["flow"] = cred.Flow
		}
	case "vmess":
		out["type"] = "vmess"
		out["uuid"] = cred.UUID
	case "trojan":
		out["type"] = "trojan"
		out["password"] = cred.Password
	case "anytls":
		out["type"] = "anytls"
		out["password"] = cred.Password
	case "hysteria2":
		out["type"] = "hysteria2"
		out["password"] = cred.Password
	case "ss":
		cipher, pass := resolveSSPassword(settings, cred)
		out["type"] = "shadowsocks"
		out["method"] = cipher
		out["password"] = pass
	case "naive":
		out["type"] = "naive"
		out["username"] = cred.Username
		out["password"] = cred.Password
	case "masque":
		out["type"] = "masque"
		if masqueUser := resolveMasqueUsername(spec.Tag, cred); masqueUser != "" {
			out["username"] = masqueUser
		}
		if cred.Password != "" {
			out["password"] = cred.Password
		}
	case "snell":
		version, _, _, _ := extractSnellParams(settings)
		out["type"] = "snell"
		out["psk"] = cred.PSK
		out["version"] = version
	case "wireguard":
		_, _, allowedIPs, pubKey, privKey, mtu, reserved, werr := extractWireGuardDetails(settings, cred)
		if werr != nil {
			return nil, werr
		}
		out["type"] = "wireguard"
		if len(allowedIPs) > 0 {
			out["local_address"] = allowedIPs
		}
		if privKey != "" {
			out["private_key"] = privKey
		}
		if pubKey != "" {
			out["peer_public_key"] = pubKey
		}
		if mtu > 0 {
			out["mtu"] = mtu
		}
		if len(reserved) == 3 {
			out["reserved"] = reserved
		}
	default:
		out["type"] = proto
	}
	return out, nil
}

// BuildWireGuardConfig renders a standard WireGuard INI client profile using the persisted
// peer allocation (when attached to spec.Credential) so client and server never drift.
func BuildWireGuardConfig(spec InboundProxySpec) (string, error) {
	if normalizeProtocol(spec.Protocol) != "wireguard" {
		return "", fmt.Errorf("expected wireguard protocol, got %q", spec.Protocol)
	}
	host := strings.TrimSpace(spec.Host)
	if host == "" {
		return "", errors.New("host is required")
	}
	settings := parseJSONObject(spec.SettingsJSON)
	cred := resolveEffectiveCredential(spec, settings)
	_, _, allowedIPs, pubKey, privKey, mtu, _, werr := extractWireGuardDetails(settings, cred)
	if werr != nil {
		return "", werr
	}

	var b strings.Builder
	b.WriteString("[Interface]\n")
	if privKey != "" {
		fmt.Fprintf(&b, "PrivateKey = %s\n", privKey)
	}
	if len(allowedIPs) > 0 {
		fmt.Fprintf(&b, "Address = %s\n", strings.Join(allowedIPs, ", "))
	}
	if mtu > 0 {
		fmt.Fprintf(&b, "MTU = %d\n", mtu)
	}
	b.WriteString("\n[Peer]\n")
	if pubKey != "" {
		fmt.Fprintf(&b, "PublicKey = %s\n", pubKey)
	}
	fmt.Fprintf(&b, "Endpoint = %s\n", formatHostPort(host, spec.Port))
	b.WriteString("AllowedIPs = 0.0.0.0/0, ::/0\n")
	return b.String(), nil
}
