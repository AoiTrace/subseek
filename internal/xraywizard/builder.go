package xraywizard

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

var (
	ErrInvalidCombination = errors.New("unsupported protocol/transport/security combination")
	ErrValidationFailed   = errors.New("inbound configuration validation failed")
)

// UserInput represents a user credential placed into an inbound preview or synced inbound.
type UserInput struct {
	Email          string   `json:"email"`
	UUID           string   `json:"uuid,omitempty"`
	Password       string   `json:"password,omitempty"`
	PSK            string   `json:"psk,omitempty"`
	Username       string   `json:"username,omitempty"`
	Flow           string   `json:"flow,omitempty"`
	Level          int      `json:"level,omitempty"`
	AuthorizedKeys []string `json:"authorized_keys,omitempty"`
}

// XHTTPDownloadSettings models CDN / Reality downlink separation for VLESS XHTTP.
type XHTTPDownloadSettings struct {
	Address     string   `json:"address"`
	Port        int      `json:"port"`
	Network     string   `json:"network,omitempty"` // defaults to xhttp
	Security    string   `json:"security"`          // none, tls, reality
	Path        string   `json:"path,omitempty"`
	Host        string   `json:"host,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	SNI         string   `json:"sni,omitempty"`
	ALPN        []string `json:"alpn,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	PublicKey   string   `json:"public_key,omitempty"`
	ShortID     string   `json:"short_id,omitempty"`
	SpiderX     string   `json:"spider_x,omitempty"`
}

// WireGuardPeerInput defines a peer entry for a WireGuard inbound.
type WireGuardPeerInput struct {
	PublicKey    string   `json:"public_key"`
	PreSharedKey string   `json:"pre_shared_key,omitempty"`
	AllowedIPs   []string `json:"allowed_ips"`
	Endpoint     string   `json:"endpoint,omitempty"`
}

// BuildOptions carries protocol-, transport-, and security-specific wizard options.
type BuildOptions struct {
	// Common transport
	Path        string                 `json:"path,omitempty"`
	Host        string                 `json:"host,omitempty"`
	ServiceName string                 `json:"service_name,omitempty"`
	XHTTPMode   string                 `json:"xhttp_mode,omitempty"`
	Headers     map[string]string      `json:"headers,omitempty"`
	Download    *XHTTPDownloadSettings `json:"download_settings,omitempty"`

	// TLS / Reality
	ServerName       string   `json:"server_name,omitempty"`
	ServerNames      []string `json:"server_names,omitempty"`
	CertPath         string   `json:"cert_path,omitempty"`
	KeyPath          string   `json:"key_path,omitempty"`
	ALPN             []string `json:"alpn,omitempty"`
	Fingerprint      string   `json:"fingerprint,omitempty"`
	RealityDest      string   `json:"reality_dest,omitempty"`
	RealityPrivKey   string   `json:"reality_private_key,omitempty"`
	RealityPubKey    string   `json:"reality_public_key,omitempty"`
	RealityShortIDs  []string `json:"reality_short_ids,omitempty"`
	RealityXver      int      `json:"reality_xver,omitempty"`
	SelfStealDomain  string   `json:"self_steal_domain,omitempty"`
	SelfStealDirMode string   `json:"self_steal_dir_mode,omitempty"` // shm (default) or run
	FallbackRoot     string   `json:"fallback_root,omitempty"`

	// VLESS
	Flow string `json:"flow,omitempty"`

	// Shadowsocks
	Method  string `json:"method,omitempty"`
	Network string `json:"network,omitempty"` // tcp,udp / tcp / udp

	// AnyTLS
	PaddingScheme []string `json:"padding_scheme,omitempty"`

	// Snell v4/v5/v6 & ShadowTLS v3
	SnellVersion       int    `json:"snell_version,omitempty"` // 4, 5, 6
	ObfsMode           string `json:"obfs_mode,omitempty"`     // http, tls
	ObfsHost           string `json:"obfs_host,omitempty"`
	V6Mode             string `json:"v6_mode,omitempty"`
	ShadowTLSPassword  string `json:"shadow_tls_password,omitempty"`
	ShadowTLSHandshake string `json:"shadow_tls_handshake,omitempty"`
	ShadowTLSStrict    bool   `json:"shadow_tls_strict,omitempty"`

	// Naive
	FallbackURL         string `json:"fallback_url,omitempty"`
	FallbackRewriteHost bool   `json:"fallback_rewrite_host,omitempty"`
	FallbackXForwarded  bool   `json:"fallback_x_forwarded,omitempty"`
	FallbackInsecure    bool   `json:"fallback_insecure,omitempty"`

	// Hysteria2
	UpMbps             int    `json:"up_mbps,omitempty"`
	DownMbps           int    `json:"down_mbps,omitempty"`
	SalamanderPassword string `json:"salamander_password,omitempty"`

	// SSH
	HostKey       string `json:"host_key,omitempty"`
	ServerVersion string `json:"server_version,omitempty"`

	// WireGuard
	WGSecretKey string               `json:"wg_secret_key,omitempty"`
	WGPublicKey string               `json:"wg_public_key,omitempty"`
	WGAddresses []string             `json:"wg_addresses,omitempty"`
	WGMTU       int                  `json:"wg_mtu,omitempty"`
	WGReserved  []int                `json:"wg_reserved,omitempty"`
	WGPeers     []WireGuardPeerInput `json:"wg_peers,omitempty"`
	NoKernelTUN bool                 `json:"no_kernel_tun,omitempty"`

	// MASQUE
	MasqueAddresses []string `json:"masque_addresses,omitempty"`
	MasqueMTU       int      `json:"masque_mtu,omitempty"`

	// SOCKS5
	SocksAuth string `json:"socks_auth,omitempty"`
	SocksUDP  *bool  `json:"socks_udp,omitempty"`
}

// BuildRequest represents the 3-step inbound wizard payload.
type BuildRequest struct {
	Tag         string       `json:"tag"`
	Remark      string       `json:"remark,omitempty"`
	PublicHost  string       `json:"public_host,omitempty"`
	Listen      string       `json:"listen,omitempty"`
	Port        int          `json:"port"`
	PortRange   string       `json:"port_range,omitempty"`
	Protocol    string       `json:"protocol"`
	Transport   string       `json:"transport"`
	Security    string       `json:"security"`
	Users       []UserInput  `json:"users,omitempty"`
	Options     BuildOptions `json:"options,omitempty"`
	EnableSniff *bool        `json:"enable_sniff,omitempty"`
}

// BuildResult returns validated Xray inbound JSON, client metadata, and optional self-steal Nginx config.
type BuildResult struct {
	Combination          CombinationSpec `json:"combination"`
	Inbound              map[string]any  `json:"inbound"`
	InboundJSON          string          `json:"inbound_json"`
	SettingsJSON         string          `json:"settings_json"`
	StreamJSON           string          `json:"stream_json"`
	SniffingJSON         string          `json:"sniffing_json"`
	SelfStealDomain      string          `json:"self_steal_domain,omitempty"`
	SelfStealSockPath    string          `json:"self_steal_sock_path,omitempty"`
	SelfStealNginxConfig string          `json:"self_steal_nginx_config,omitempty"`
	GeneratedRealityPub  string          `json:"generated_reality_public_key,omitempty"`
	GeneratedWGPub       string          `json:"generated_wg_public_key,omitempty"`
	ShareURI             string          `json:"share_uri,omitempty"`
	ClashMeta            map[string]any  `json:"clash_meta,omitempty"`
	SingBoxOutbound      map[string]any  `json:"singbox_outbound,omitempty"`
	Warnings             []string        `json:"warnings,omitempty"`
}

// ValidateCombination normalizes and validates the (protocol, transport, security) tuple.
func ValidateCombination(protocol, transport, security string) (CombinationSpec, error) {
	p := strings.ToLower(strings.TrimSpace(protocol))
	t := strings.ToLower(strings.TrimSpace(transport))
	s := strings.ToLower(strings.TrimSpace(security))
	p, t, s = normalizeTuple(p, t, s)
	key := p + "+" + t + "+" + s
	spec, ok := comboIndex[key]
	if !ok {
		return CombinationSpec{}, fmt.Errorf("%w: %s", ErrInvalidCombination, key)
	}
	return spec, nil
}

// PreviewInboundJSON validates a 3-step inbound request and renders full embedded Xray core JSON plus client previews.
func PreviewInboundJSON(req BuildRequest) (*BuildResult, error) {
	spec, err := ValidateCombination(req.Protocol, req.Transport, req.Security)
	if err != nil {
		return nil, err
	}
	if req.Port <= 0 || req.Port > 65535 {
		return nil, fmt.Errorf("%w: port must be between 1 and 65535", ErrValidationFailed)
	}
	tag := strings.TrimSpace(req.Tag)
	if tag == "" {
		tag = fmt.Sprintf("%s-%s-%d", spec.Protocol, spec.Transport, req.Port)
	}
	listen := strings.TrimSpace(req.Listen)
	if listen == "" {
		listen = "0.0.0.0"
	}
	opts := req.Options
	users := make([]UserInput, len(req.Users))
	copy(users, req.Users)
	if len(users) == 0 && spec.Protocol != "wireguard" && !(spec.Protocol == "socks" && opts.SocksAuth == "noauth") {
		pw, _ := GeneratePassword(16)
		users = []UserInput{{
			Email:    "preview@subseek.local",
			UUID:     GenerateUUID(),
			Password: pw,
			PSK:      pw,
			Username: "preview",
			Flow:     opts.Flow,
		}}
	}

	res := &BuildResult{Combination: spec}
	var warnings []string

	// Validate Naive strict constraints.
	if spec.Protocol == "naive" {
		if spec.Security != "tls" || spec.Transport != "raw" {
			return nil, fmt.Errorf("%w: naive requires raw+tls", ErrValidationFailed)
		}
		alpn := opts.ALPN
		if len(alpn) == 0 {
			alpn = []string{"h2", "http/1.1"}
			opts.ALPN = alpn
		}
		hasValidALPN := false
		for _, a := range alpn {
			if a == "h2" || a == "http/1.1" {
				hasValidALPN = true
				break
			}
		}
		if !hasValidALPN {
			return nil, fmt.Errorf("%w: naive ALPN must include h2 or http/1.1", ErrValidationFailed)
		}
	}

	// Validate Snell mutual exclusion between obfs and shadow_tls.
	if spec.Protocol == "snell" {
		hasObfs := strings.TrimSpace(opts.ObfsMode) != ""
		hasShadowTLS := spec.Security == "shadowtls" || strings.TrimSpace(opts.ShadowTLSPassword) != ""
		if hasObfs && hasShadowTLS {
			return nil, fmt.Errorf("%w: snell obfs and shadow_tls are mutually exclusive", ErrValidationFailed)
		}
		if opts.SnellVersion == 0 {
			opts.SnellVersion = 4
		}
		if opts.SnellVersion < 4 || opts.SnellVersion > 6 {
			return nil, fmt.Errorf("%w: snell version must be 4, 5, or 6", ErrValidationFailed)
		}
		if hasShadowTLS && opts.SnellVersion == 6 {
			return nil, fmt.Errorf("%w: snell shadowTls only supports snell v4/v5", ErrValidationFailed)
		}
		if hasShadowTLS && strings.TrimSpace(opts.ShadowTLSPassword) == "" {
			return nil, fmt.Errorf("%w: shadow_tls password is required for snell+shadowtls", ErrValidationFailed)
		}
		if hasShadowTLS && strings.TrimSpace(opts.ShadowTLSHandshake) == "" {
			return nil, fmt.Errorf("%w: shadow_tls handshake destination is required for snell+shadowtls", ErrValidationFailed)
		}
	}

	// Reality self-steal orchestration.
	if spec.Security == "reality" {
		if opts.RealityPrivKey == "" || opts.RealityPubKey == "" {
			priv, pub, gerr := GenerateRealityKeyPair()
			if gerr != nil {
				return nil, gerr
			}
			opts.RealityPrivKey = priv
			opts.RealityPubKey = pub
			res.GeneratedRealityPub = pub
		}
		if len(opts.RealityShortIDs) == 0 {
			sid, serr := GenerateShortID(8)
			if serr != nil {
				return nil, serr
			}
			opts.RealityShortIDs = []string{sid}
		}
		if opts.Fingerprint == "" {
			opts.Fingerprint = "chrome"
		}
		if strings.TrimSpace(opts.SelfStealDomain) != "" {
			if !spec.SelfStealOK {
				return nil, fmt.Errorf("%w: self-steal not supported for %s", ErrValidationFailed, spec.ID)
			}
			if err := ValidateSelfStealDomain(opts.SelfStealDomain); err != nil {
				return nil, err
			}
			sockPath, err := BuildSelfStealSocketPath(tag, opts.SelfStealDirMode)
			if err != nil {
				return nil, err
			}
			nginxCfg, err := GenerateSelfStealNginxConfig(opts.SelfStealDomain, sockPath, opts.CertPath, opts.KeyPath, opts.FallbackRoot)
			if err != nil {
				return nil, err
			}
			res.SelfStealDomain = opts.SelfStealDomain
			res.SelfStealSockPath = sockPath
			res.SelfStealNginxConfig = nginxCfg
			opts.RealityDest = sockPath
			opts.RealityXver = 1
			opts.ServerNames = []string{opts.SelfStealDomain}
			opts.ServerName = opts.SelfStealDomain
		} else {
			if strings.TrimSpace(opts.RealityDest) == "" {
				if opts.ServerName != "" {
					opts.RealityDest = opts.ServerName + ":443"
				} else if len(opts.ServerNames) > 0 {
					opts.RealityDest = opts.ServerNames[0] + ":443"
				} else {
					opts.RealityDest = "www.cloudflare.com:443"
				}
			}
			if len(opts.ServerNames) == 0 {
				if opts.ServerName != "" {
					opts.ServerNames = []string{opts.ServerName}
				} else {
					host, _, err := splitHostPortDefault(opts.RealityDest)
					if err == nil && host != "" {
						opts.ServerNames = []string{host}
					}
				}
			}
		}
	}

	// Build protocol settings.
	settings, wgPub, wWarnings, err := buildProtocolSettings(spec, users, &opts)
	if err != nil {
		return nil, err
	}
	res.GeneratedWGPub = wgPub
	warnings = append(warnings, wWarnings...)

	// Build streamSettings.
	stream, err := buildStreamSettings(spec, opts)
	if err != nil {
		return nil, err
	}

	enableSniff := true
	if req.EnableSniff != nil {
		enableSniff = *req.EnableSniff
	}
	sniffing := map[string]any{
		"enabled":      enableSniff,
		"destOverride": []string{"http", "tls", "quic"},
	}

	inbound := map[string]any{
		"tag":            tag,
		"listen":         listen,
		"port":           req.Port,
		"protocol":       spec.Protocol,
		"settings":       settings,
		"streamSettings": stream,
		"sniffing":       sniffing,
	}
	if req.PortRange != "" {
		inbound["port"] = req.PortRange
	}

	res.Inbound = inbound
	res.Warnings = warnings
	if b, err := json.MarshalIndent(inbound, "", "  "); err == nil {
		res.InboundJSON = string(b)
	}
	if b, err := json.Marshal(settings); err == nil {
		res.SettingsJSON = string(b)
	}
	if b, err := json.Marshal(stream); err == nil {
		res.StreamJSON = string(b)
	}
	if b, err := json.Marshal(sniffing); err == nil {
		res.SniffingJSON = string(b)
	}

	// Build share URI, Clash meta, and Sing-box outbound previews.
	host := strings.TrimSpace(req.PublicHost)
	if host == "" {
		host = "server.example.com"
	}
	remark := req.Remark
	if remark == "" {
		remark = tag
	}
	firstUser := UserInput{}
	if len(users) > 0 {
		firstUser = users[0]
	}
	previewOpts := opts
	if spec.Protocol == "shadowsocks" && strings.TrimSpace(previewOpts.Method) == "" {
		previewOpts.Method = resolveShadowsocksMethod(settings)
	}
	previewUser := previewClientUser(spec, firstUser, settings)
	res.ShareURI = buildShareURI(spec, host, req.Port, remark, previewUser, previewOpts)
	res.ClashMeta = buildClashMeta(spec, host, req.Port, remark, previewUser, previewOpts)
	res.SingBoxOutbound = buildSingBoxOutbound(spec, host, req.Port, remark, previewUser, previewOpts)
	return res, nil
}

// previewClientUser extracts compiled client credentials from server inbound settings so preview
// URI/Clash/sing-box outputs match compiled server keys and nodesync subscriptions byte-for-byte.
func previewClientUser(spec CombinationSpec, fallback UserInput, settings map[string]any) UserInput {
	u := fallback
	if spec.Protocol == "shadowsocks" {
		method := resolveShadowsocksMethod(settings)
		if IsSS2022Method(method) {
			srvKey := mapString(settings, "password")
			cliKey := ""
			if first := firstMapEntry(settings, "clients"); first != nil {
				cliKey = mapString(first, "password")
			}
			switch {
			case srvKey != "" && cliKey != "":
				u.Password = srvKey + ":" + cliKey
			case srvKey != "":
				u.Password = srvKey
			case cliKey != "":
				u.Password = cliKey
			}
		} else if first := firstMapEntry(settings, "clients"); first != nil {
			if pw := mapString(first, "password"); pw != "" {
				u.Password = pw
			}
		}
	}
	return u
}

func splitHostPortDefault(s string) (string, string, error) {
	if strings.Contains(s, ":") {
		h, p, err := splitHostPortSafe(s)
		return h, p, err
	}
	return s, "443", nil
}

func splitHostPortSafe(addr string) (string, string, error) {
	idx := strings.LastIndex(addr, ":")
	if idx <= 0 {
		return addr, "", errors.New("missing port")
	}
	return strings.Trim(addr[:idx], "[]"), addr[idx+1:], nil
}

func buildProtocolSettings(spec CombinationSpec, users []UserInput, opts *BuildOptions) (map[string]any, string, []string, error) {
	var warnings []string
	switch spec.Protocol {
	case "vless":
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			id := u.UUID
			if id == "" {
				id = GenerateUUID()
			}
			flow := u.Flow
			if flow == "" && spec.SupportsFlow {
				flow = opts.Flow
			}
			if flow != "" && !spec.SupportsFlow {
				return nil, "", nil, fmt.Errorf("%w: flow %q is only valid for vless raw+tls/reality", ErrValidationFailed, flow)
			}
			c := map[string]any{
				"id":    id,
				"email": u.Email,
				"level": u.Level,
			}
			if flow != "" {
				c["flow"] = flow
			}
			clients = append(clients, c)
		}
		return map[string]any{
			"clients":    clients,
			"decryption": "none",
		}, "", warnings, nil

	case "vmess":
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			id := u.UUID
			if id == "" {
				id = GenerateUUID()
			}
			clients = append(clients, map[string]any{
				"id":    id,
				"email": u.Email,
				"level": u.Level,
			})
		}
		return map[string]any{"clients": clients}, "", warnings, nil

	case "trojan":
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			pw := u.Password
			if pw == "" {
				pw, _ = GeneratePassword(16)
			}
			clients = append(clients, map[string]any{
				"password": pw,
				"email":    u.Email,
				"level":    u.Level,
			})
		}
		return map[string]any{"clients": clients}, "", warnings, nil

	case "shadowsocks":
		method := opts.Method
		if method == "" {
			method = "2022-blake3-aes-128-gcm"
		}
		netMode := opts.Network
		if netMode == "" {
			netMode = "tcp,udp"
		}
		is2022 := IsSS2022Method(method)
		if is2022 {
			if err := ValidateShadowsocksMethod(method, len(users) > 0); err != nil {
				return nil, "", nil, err
			}
		} else {
			if err := ValidateShadowsocksMethod(method, len(users) > 1); err != nil {
				return nil, "", nil, err
			}
		}
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			pw := u.Password
			if is2022 {
				if pw == "" {
					pw, _ = GenerateSS2022Key(method)
				} else {
					var err error
					pw, err = DeriveSS2022UserKey(method, pw)
					if err != nil {
						return nil, "", nil, err
					}
				}
				clients = append(clients, map[string]any{
					"password": pw,
					"email":    u.Email,
					"level":    u.Level,
				})
				continue
			}
			if pw == "" {
				pw, _ = GeneratePassword(16)
			}
			clients = append(clients, map[string]any{
				"password": pw,
				"method":   method,
				"email":    u.Email,
				"level":    u.Level,
			})
		}
		s := map[string]any{
			"method":  method,
			"network": netMode,
		}
		if len(clients) > 0 {
			s["clients"] = clients
		}
		if is2022 {
			srvKey, _ := GenerateSS2022Key(method)
			s["password"] = srvKey
		}
		return s, "", warnings, nil

	case "anytls":
		us := make([]map[string]any, 0, len(users))
		for _, u := range users {
			pw := u.Password
			if pw == "" {
				pw, _ = GeneratePassword(16)
			}
			us = append(us, map[string]any{
				"password": pw,
				"email":    u.Email,
				"level":    u.Level,
			})
		}
		s := map[string]any{"users": us}
		if len(opts.PaddingScheme) > 0 {
			s["paddingScheme"] = opts.PaddingScheme
		}
		return s, "", warnings, nil

	case "snell":
		us := make([]map[string]any, 0, len(users))
		for i, u := range users {
			psk := u.PSK
			if psk == "" {
				psk = u.Password
			}
			if psk == "" {
				psk, _ = GeneratePassword(16)
			}
			entry := map[string]any{
				"psk":     psk,
				"email":   u.Email,
				"level":   u.Level,
				"version": opts.SnellVersion,
			}
			// Match embedded Xray core SnellServerConfig.fillInboundFields():
			// the FIRST user must carry all inbound-level fields so subsequent users inherit accurately.
			if i == 0 || opts.ObfsMode != "" {
				if opts.ObfsMode != "" {
					entry["obfsMode"] = opts.ObfsMode
					if opts.ObfsHost != "" {
						entry["obfsHost"] = opts.ObfsHost
					}
				}
				if opts.V6Mode != "" {
					entry["v6Mode"] = opts.V6Mode
				}
			}
			us = append(us, entry)
		}
		s := map[string]any{"users": us}
		if spec.Security == "shadowtls" || opts.ShadowTLSPassword != "" {
			s["shadowTls"] = map[string]any{
				"password":  opts.ShadowTLSPassword,
				"handshake": opts.ShadowTLSHandshake,
				"strict":    opts.ShadowTLSStrict,
			}
		}
		return s, "", warnings, nil

	case "mieru":
		us := make([]map[string]any, 0, len(users))
		for _, u := range users {
			un := u.Username
			if un == "" {
				un = u.Email
			}
			pw := u.Password
			if pw == "" {
				pw, _ = GeneratePassword(16)
			}
			us = append(us, map[string]any{
				"username": un,
				"password": pw,
				"email":    u.Email,
				"level":    u.Level,
			})
		}
		return map[string]any{
			"users":     us,
			"transport": strings.ToUpper(spec.Transport),
		}, "", warnings, nil

	case "naive":
		us := make([]map[string]any, 0, len(users))
		for _, u := range users {
			un := u.Username
			if un == "" {
				un = u.Email
			}
			pw := u.Password
			if pw == "" {
				pw, _ = GeneratePassword(16)
			}
			us = append(us, map[string]any{
				"username": un,
				"password": pw,
				"email":    u.Email,
				"level":    u.Level,
			})
		}
		s := map[string]any{"users": us}
		if strings.TrimSpace(opts.FallbackURL) != "" {
			s["fallback"] = map[string]any{
				"url":         opts.FallbackURL,
				"rewriteHost": opts.FallbackRewriteHost,
				"xForwarded":  opts.FallbackXForwarded,
				"insecure":    opts.FallbackInsecure,
			}
		}
		return s, "", warnings, nil

	case "hysteria":
		us := make([]map[string]any, 0, len(users))
		for _, u := range users {
			pw := u.Password
			if pw == "" {
				pw, _ = GeneratePassword(16)
			}
			us = append(us, map[string]any{
				"auth":  pw,
				"email": u.Email,
				"level": u.Level,
			})
		}
		return map[string]any{
			"version": 2,
			"users":   us,
		}, "", warnings, nil

	case "ssh":
		us := make([]map[string]any, 0, len(users))
		for _, u := range users {
			un := u.Username
			if un == "" {
				un = u.Email
			}
			if u.Password == "" && len(u.AuthorizedKeys) == 0 {
				return nil, "", nil, fmt.Errorf("%w: ssh user %q requires password or authorized_keys", ErrValidationFailed, un)
			}
			entry := map[string]any{
				"username": un,
				"email":    u.Email,
				"level":    u.Level,
			}
			if u.Password != "" {
				entry["password"] = u.Password
			}
			if len(u.AuthorizedKeys) > 0 {
				entry["authorizedKeys"] = u.AuthorizedKeys
			}
			us = append(us, entry)
		}
		s := map[string]any{"users": us}
		if opts.HostKey != "" {
			s["hostKey"] = opts.HostKey
		} else {
			warnings = append(warnings, "ssh hostKey omitted; Xray will generate an ephemeral Ed25519 key on each restart")
		}
		if opts.ServerVersion != "" {
			s["serverVersion"] = opts.ServerVersion
		}
		return s, "", warnings, nil

	case "wireguard":
		priv := opts.WGSecretKey
		pub := opts.WGPublicKey
		if priv == "" {
			var err error
			priv, pub, err = GenerateWireGuardKeyPair()
			if err != nil {
				return nil, "", nil, err
			}
		}
		addrs := opts.WGAddresses
		if len(addrs) == 0 {
			addrs = []string{"10.0.0.1/24"}
		}
		mtu := opts.WGMTU
		if mtu <= 0 {
			mtu = 1420
		}
		peers := make([]map[string]any, 0, len(opts.WGPeers))
		for _, p := range opts.WGPeers {
			entry := map[string]any{
				"publicKey":  p.PublicKey,
				"allowedIPs": p.AllowedIPs,
			}
			if p.PreSharedKey != "" {
				entry["preSharedKey"] = p.PreSharedKey
			}
			if p.Endpoint != "" {
				entry["endpoint"] = p.Endpoint
			}
			peers = append(peers, entry)
		}
		s := map[string]any{
			"secretKey":   priv,
			"address":     addrs,
			"mtu":         mtu,
			"noKernelTun": opts.NoKernelTUN,
			"peers":       peers,
		}
		if len(opts.WGReserved) == 3 {
			s["reserved"] = opts.WGReserved
		}
		return s, pub, warnings, nil

	case "masque":
		us := make([]map[string]any, 0, len(users))
		for _, u := range users {
			pw := u.Password
			if pw == "" {
				pw, _ = GeneratePassword(16)
			}
			us = append(us, map[string]any{
				"pass":  pw,
				"email": EncodeRuntimeEmail("", u.Email),
				"level": u.Level,
			})
		}
		addrs := opts.MasqueAddresses
		if len(addrs) == 0 {
			addrs = []string{"10.10.0.1/24"}
		}
		mtu := opts.MasqueMTU
		if mtu <= 0 {
			mtu = 1280
		}
		return map[string]any{
			"users":   us,
			"address": addrs,
			"mtu":     mtu,
		}, "", warnings, nil

	case "socks":
		auth := opts.SocksAuth
		if auth == "" {
			auth = "password"
		}
		udp := true
		if opts.SocksUDP != nil {
			udp = *opts.SocksUDP
		}
		s := map[string]any{
			"auth": auth,
			"udp":  udp,
		}
		if auth == "password" {
			accts := make([]map[string]any, 0, len(users))
			for _, u := range users {
				un := u.Username
				if un == "" {
					un = u.Email
				}
				accts = append(accts, map[string]any{
					"user": un,
					"pass": u.Password,
				})
			}
			s["accounts"] = accts
		}
		return s, "", warnings, nil

	case "http":
		accts := make([]map[string]any, 0, len(users))
		for _, u := range users {
			un := u.Username
			if un == "" {
				un = u.Email
			}
			accts = append(accts, map[string]any{
				"user": un,
				"pass": u.Password,
			})
		}
		return map[string]any{"accounts": accts}, "", warnings, nil
	}
	return nil, "", nil, fmt.Errorf("%w: unhandled protocol %s", ErrInvalidCombination, spec.Protocol)
}

func buildStreamSettings(spec CombinationSpec, opts BuildOptions) (map[string]any, error) {
	network := spec.Transport
	if spec.Protocol == "mieru" {
		network = "raw"
	}
	sec := spec.Security
	if sec == "shadowtls" {
		sec = "none"
	}
	stream := map[string]any{
		"network":  network,
		"security": sec,
	}
	switch spec.Transport {
	case "ws":
		ws := map[string]any{"path": defaultStr(opts.Path, "/")}
		if opts.Host != "" {
			ws["host"] = opts.Host
		}
		if len(opts.Headers) > 0 {
			ws["headers"] = opts.Headers
		}
		stream["wsSettings"] = ws
	case "grpc":
		stream["grpcSettings"] = map[string]any{
			"serviceName": defaultStr(opts.ServiceName, "grpc"),
			"multiMode":   false,
		}
	case "httpupgrade":
		hu := map[string]any{"path": defaultStr(opts.Path, "/")}
		if opts.Host != "" {
			hu["host"] = opts.Host
		}
		stream["httpupgradeSettings"] = hu
	case "xhttp":
		xh := map[string]any{
			"path": defaultStr(opts.Path, "/"),
			"mode": defaultStr(opts.XHTTPMode, "auto"),
		}
		if opts.Host != "" {
			xh["host"] = opts.Host
		}
		if opts.Download != nil {
			dl, err := buildXHTTPDownloadSettings(opts.Download)
			if err != nil {
				return nil, err
			}
			xh["extra"] = map[string]any{"downloadSettings": dl}
		}
		stream["xhttpSettings"] = xh
	case "hysteria":
		hy := map[string]any{
			"version": 2,
		}
		if opts.UpMbps > 0 || opts.DownMbps > 0 {
			hy["bandwidth"] = map[string]any{
				"up":   fmt.Sprintf("%d mbps", max(opts.UpMbps, 1)),
				"down": fmt.Sprintf("%d mbps", max(opts.DownMbps, 1)),
			}
		}
		if opts.SalamanderPassword != "" {
			stream["finalmask"] = map[string]any{
				"udp": []map[string]any{{
					"type": "salamander",
					"settings": map[string]any{
						"password": opts.SalamanderPassword,
					},
				}},
			}
		}
		stream["hysteriaSettings"] = hy
	case "masque":
		stream["masqueSettings"] = map[string]any{
			"path": defaultStr(opts.Path, "/.well-known/masque/ip/*/*"),
		}
	}

	switch spec.Security {
	case "tls":
		tlsCfg := map[string]any{}
		if opts.ServerName != "" {
			tlsCfg["serverName"] = opts.ServerName
		}
		if len(opts.ALPN) > 0 {
			tlsCfg["alpn"] = opts.ALPN
		}
		if opts.CertPath != "" || opts.KeyPath != "" {
			tlsCfg["certificates"] = []map[string]any{{
				"certificateFile": opts.CertPath,
				"keyFile":         opts.KeyPath,
			}}
		}
		stream["tlsSettings"] = tlsCfg
	case "reality":
		rs := map[string]any{
			"show":        false,
			"dest":        opts.RealityDest,
			"xver":        opts.RealityXver,
			"serverNames": opts.ServerNames,
			"privateKey":  opts.RealityPrivKey,
			"shortIds":    opts.RealityShortIDs,
		}
		stream["realitySettings"] = rs
	}
	return stream, nil
}

func buildXHTTPDownloadSettings(dl *XHTTPDownloadSettings) (map[string]any, error) {
	if strings.TrimSpace(dl.Address) == "" || dl.Port <= 0 || dl.Port > 65535 {
		return nil, fmt.Errorf("%w: xhttp downloadSettings requires valid address and port", ErrValidationFailed)
	}
	sec := strings.ToLower(strings.TrimSpace(dl.Security))
	if sec == "" {
		sec = "tls"
	}
	if sec != "none" && sec != "tls" && sec != "reality" {
		return nil, fmt.Errorf("%w: unsupported downloadSettings security %q", ErrValidationFailed, dl.Security)
	}
	out := map[string]any{
		"address":  strings.TrimSpace(dl.Address),
		"port":     dl.Port,
		"network":  defaultStr(dl.Network, "xhttp"),
		"security": sec,
		"xhttpSettings": map[string]any{
			"path": defaultStr(dl.Path, "/"),
			"host": dl.Host,
			"mode": defaultStr(dl.Mode, "auto"),
		},
	}
	if sec == "tls" {
		t := map[string]any{
			"serverName":  dl.SNI,
			"fingerprint": defaultStr(dl.Fingerprint, "chrome"),
		}
		if len(dl.ALPN) > 0 {
			t["alpn"] = dl.ALPN
		}
		out["tlsSettings"] = t
	} else if sec == "reality" {
		if dl.PublicKey == "" || dl.SNI == "" {
			return nil, fmt.Errorf("%w: reality downloadSettings requires public_key and sni", ErrValidationFailed)
		}
		out["realitySettings"] = map[string]any{
			"serverName":  dl.SNI,
			"fingerprint": defaultStr(dl.Fingerprint, "chrome"),
			"publicKey":   dl.PublicKey,
			"shortId":     dl.ShortID,
			"spiderX":     defaultStr(dl.SpiderX, "/"),
		}
	}
	return out, nil
}

func defaultStr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func buildShareURI(spec CombinationSpec, host string, port int, remark string, u UserInput, opts BuildOptions) string {
	frag := url.QueryEscape(remark)
	sni := opts.ServerName
	if sni == "" && len(opts.ServerNames) > 0 {
		sni = opts.ServerNames[0]
	}
	q := url.Values{}
	if spec.Security != "none" && spec.Security != "shadowtls" {
		q.Set("security", spec.Security)
	}
	if sni != "" {
		q.Set("sni", sni)
	}
	if opts.Fingerprint != "" && spec.Security == "reality" {
		q.Set("fp", opts.Fingerprint)
	}
	if spec.Security == "reality" {
		q.Set("pbk", opts.RealityPubKey)
		if len(opts.RealityShortIDs) > 0 {
			q.Set("sid", opts.RealityShortIDs[0])
		}
	}
	switch spec.Protocol {
	case "vless":
		q.Set("type", spec.Transport)
		if opts.Flow != "" && spec.SupportsFlow {
			q.Set("flow", opts.Flow)
		}
		if opts.Path != "" {
			q.Set("path", opts.Path)
		}
		if opts.Host != "" {
			q.Set("host", opts.Host)
		}
		if opts.ServiceName != "" {
			q.Set("serviceName", opts.ServiceName)
		}
		return fmt.Sprintf("vless://%s@%s:%d?%s#%s", u.UUID, host, port, q.Encode(), frag)
	case "vmess":
		obj := map[string]any{
			"v": "2", "ps": remark, "add": host, "port": strconv.Itoa(port),
			"id": u.UUID, "aid": "0", "net": spec.Transport, "type": "none",
			"host": opts.Host, "path": opts.Path, "tls": spec.Security, "sni": sni,
		}
		raw, _ := json.Marshal(obj)
		return "vmess://" + base64.StdEncoding.EncodeToString(raw)
	case "trojan":
		q.Set("type", spec.Transport)
		if opts.Path != "" {
			q.Set("path", opts.Path)
		}
		if opts.ServiceName != "" {
			q.Set("serviceName", opts.ServiceName)
		}
		return fmt.Sprintf("trojan://%s@%s:%d?%s#%s", url.QueryEscape(u.Password), host, port, q.Encode(), frag)
	case "shadowsocks":
		method := defaultStr(opts.Method, "2022-blake3-aes-128-gcm")
		creds := base64.RawURLEncoding.EncodeToString([]byte(method + ":" + u.Password))
		return fmt.Sprintf("ss://%s@%s:%d#%s", creds, host, port, frag)
	case "anytls":
		return fmt.Sprintf("anytls://%s@%s:%d?%s#%s", url.QueryEscape(u.Password), host, port, q.Encode(), frag)
	case "snell":
		psk := u.PSK
		if psk == "" {
			psk = u.Password
		}
		return fmt.Sprintf("snell://%s@%s:%d?version=%d#%s", url.QueryEscape(psk), host, port, opts.SnellVersion, frag)
	case "hysteria":
		if opts.SalamanderPassword != "" {
			q.Set("obfs", "salamander")
			q.Set("obfs-password", opts.SalamanderPassword)
		}
		return fmt.Sprintf("hysteria2://%s@%s:%d?%s#%s", url.QueryEscape(u.Password), host, port, q.Encode(), frag)
	case "naive":
		return fmt.Sprintf("naive+https://%s:%s@%s:%d#%s", url.QueryEscape(u.Username), url.QueryEscape(u.Password), host, port, frag)
	default:
		return ""
	}
}

func buildClashMeta(spec CombinationSpec, host string, port int, remark string, u UserInput, opts BuildOptions) map[string]any {
	sni := opts.ServerName
	if sni == "" && len(opts.ServerNames) > 0 {
		sni = opts.ServerNames[0]
	}
	meta := map[string]any{
		"name":    remark,
		"type":    spec.Protocol,
		"server":  host,
		"port":    port,
		"network": spec.Transport,
	}
	if spec.Security == "tls" || spec.Security == "reality" {
		meta["tls"] = true
		if sni != "" {
			meta["servername"] = sni
		}
	}
	if spec.Security == "reality" {
		sid := ""
		if len(opts.RealityShortIDs) > 0 {
			sid = opts.RealityShortIDs[0]
		}
		meta["reality-opts"] = map[string]any{
			"public-key": opts.RealityPubKey,
			"short-id":   sid,
		}
	}
	switch spec.Protocol {
	case "vless", "vmess":
		meta["uuid"] = u.UUID
	case "trojan", "anytls", "hysteria":
		meta["password"] = u.Password
	case "shadowsocks":
		meta["type"] = "ss"
		meta["cipher"] = defaultStr(opts.Method, "2022-blake3-aes-128-gcm")
		meta["password"] = u.Password
	case "snell":
		psk := u.PSK
		if psk == "" {
			psk = u.Password
		}
		meta["psk"] = psk
		meta["version"] = opts.SnellVersion
	}
	return meta
}

func buildSingBoxOutbound(spec CombinationSpec, host string, port int, remark string, u UserInput, opts BuildOptions) map[string]any {
	sni := opts.ServerName
	if sni == "" && len(opts.ServerNames) > 0 {
		sni = opts.ServerNames[0]
	}
	out := map[string]any{
		"tag":         remark,
		"type":        spec.Protocol,
		"server":      host,
		"server_port": port,
	}
	if spec.Security == "tls" || spec.Security == "reality" {
		tlsObj := map[string]any{"enabled": true}
		if sni != "" {
			tlsObj["server_name"] = sni
		}
		if len(opts.ALPN) > 0 {
			tlsObj["alpn"] = opts.ALPN
		}
		if spec.Security == "reality" {
			sid := ""
			if len(opts.RealityShortIDs) > 0 {
				sid = opts.RealityShortIDs[0]
			}
			tlsObj["reality"] = map[string]any{
				"enabled":    true,
				"public_key": opts.RealityPubKey,
				"short_id":   sid,
			}
			tlsObj["utls"] = map[string]any{
				"enabled":     true,
				"fingerprint": defaultStr(opts.Fingerprint, "chrome"),
			}
		}
		out["tls"] = tlsObj
	}
	switch spec.Protocol {
	case "vless", "vmess":
		out["uuid"] = u.UUID
	case "trojan", "anytls", "hysteria":
		out["password"] = u.Password
	case "shadowsocks":
		out["method"] = defaultStr(opts.Method, "2022-blake3-aes-128-gcm")
		out["password"] = u.Password
	case "naive":
		out["username"] = u.Username
		out["password"] = u.Password
	case "snell":
		psk := u.PSK
		if psk == "" {
			psk = u.Password
		}
		out["psk"] = psk
		out["version"] = opts.SnellVersion
	}
	return out
}
