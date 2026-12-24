package xraywizard

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestAccountContainerKeyAndShadowsocks2022(t *testing.T) {
	cases := map[string]string{
		"vless":       "clients",
		"vmess":       "clients",
		"trojan":      "clients",
		"shadowsocks": "clients",
		"anytls":      "users",
		"snell":       "users",
		"mieru":       "users",
		"naive":       "users",
		"ssh":         "users",
		"hysteria":    "users",
		"hysteria2":   "users",
		"masque":      "users",
		"wireguard":   "peers",
		"socks":       "accounts",
		"http":        "accounts",
		"unknown":     "",
	}
	for proto, want := range cases {
		if got := AccountContainerKey(proto); got != want {
			t.Errorf("AccountContainerKey(%q) = %q, want %q", proto, got, want)
		}
	}

	if !IsSS2022Method("2022-blake3-aes-128-gcm") || !IsSS2022Method("2022-blake3-aes-256-gcm") || IsSS2022Method("aes-256-gcm") {
		t.Fatalf("IsSS2022Method returned unexpected result")
	}

	// Multi-user SS2022 must reject 2022-blake3-chacha20-poly1305.
	if err := ValidateShadowsocksMethod("2022-blake3-chacha20-poly1305", true); err == nil {
		t.Fatalf("expected multi-user chacha20 SS2022 validation error")
	}
	if err := ValidateShadowsocksMethod("2022-blake3-chacha20-poly1305", false); err != nil {
		t.Fatalf("expected single-user chacha20 SS2022 valid, got %v", err)
	}
	if _, err := DeriveSS2022UserKey("2022-blake3-chacha20-poly1305", "my-secret"); err == nil {
		t.Fatalf("expected DeriveSS2022UserKey to reject chacha20-poly1305")
	}

	// Valid base64 key of exact length is preserved verbatim.
	raw16, err := GenerateSS2022Key("2022-blake3-aes-128-gcm")
	if err != nil {
		t.Fatalf("GenerateSS2022Key: %v", err)
	}
	got16, err := DeriveSS2022UserKey("2022-blake3-aes-128-gcm", raw16)
	if err != nil || got16 != raw16 {
		t.Fatalf("expected exact 16-byte key preserved, got %q err=%v want %q", got16, err, raw16)
	}

	// Non-key CredentialSecret deterministically derives exact length base64 key.
	d1, err := DeriveSS2022UserKey("2022-blake3-aes-128-gcm", "abcDEF123456789012345678")
	if err != nil {
		t.Fatalf("DeriveSS2022UserKey 128: %v", err)
	}
	d2, err := DeriveSS2022UserKey("2022-blake3-aes-128-gcm", "abcDEF123456789012345678")
	if err != nil || d1 != d2 {
		t.Fatalf("expected deterministic derivation, got %q vs %q err=%v", d1, d2, err)
	}
	b16, err := base64.StdEncoding.DecodeString(d1)
	if err != nil || len(b16) != 16 {
		t.Fatalf("expected 16-byte base64 key, got len=%d err=%v", len(b16), err)
	}

	d32, err := DeriveSS2022UserKey("2022-blake3-aes-256-gcm", "abcDEF123456789012345678")
	if err != nil {
		t.Fatalf("DeriveSS2022UserKey 256: %v", err)
	}
	b32, err := base64.StdEncoding.DecodeString(d32)
	if err != nil || len(b32) != 32 {
		t.Fatalf("expected 32-byte base64 key, got len=%d err=%v", len(b32), err)
	}

	// Matrix must NOT recommend 2022-blake3-chacha20-poly1305.
	matrix := ListProtocolMatrix()
	for _, p := range matrix.Protocols {
		if p.Protocol == "shadowsocks" {
			for _, f := range p.Fields {
				if f.Key == "method" {
					for _, opt := range f.Options {
						if opt == "2022-blake3-chacha20-poly1305" {
							t.Fatalf("matrix.go must not list 2022-blake3-chacha20-poly1305 in SS options")
						}
					}
				}
			}
		}
	}
}

func TestDeriveWireGuardClientIdentity(t *testing.T) {
	priv1, pub1, ips1, err := DeriveWireGuardClientIdentity("secret-alice", 0, []string{"10.20.0.1/24"})
	if err != nil {
		t.Fatalf("DeriveWireGuardClientIdentity: %v", err)
	}
	priv2, pub2, ips2, err := DeriveWireGuardClientIdentity("secret-alice", 0, []string{"10.20.0.1/24"})
	if err != nil || priv1 != priv2 || pub1 != pub2 || len(ips1) != 1 || ips1[0] != ips2[0] {
		t.Fatalf("expected deterministic WG identity, got (%s,%s,%v) vs (%s,%s,%v) err=%v", priv1, pub1, ips1, priv2, pub2, ips2, err)
	}
	derivedPub, err := DeriveWireGuardPublicKey(priv1)
	if err != nil || derivedPub != pub1 {
		t.Fatalf("pubkey mismatch: derived=%s got=%s err=%v", derivedPub, pub1, err)
	}
	if !strings.HasPrefix(ips1[0], "10.20.0.") || !strings.HasSuffix(ips1[0], "/32") || ips1[0] == "10.20.0.1/32" || ips1[0] == "10.20.0.0/32" || ips1[0] == "10.20.0.255/32" {
		t.Fatalf("unexpected WG peer IP: %v", ips1)
	}
	_, _, ipsOrd1, err := DeriveWireGuardClientIdentity("secret-alice", 1, []string{"10.20.0.1/24"})
	if err != nil || ipsOrd1[0] == ips1[0] {
		t.Fatalf("expected distinct peer IP for ordinal 1, got %v vs %v err=%v", ipsOrd1, ips1, err)
	}
}

func TestCompileInboundSettingsAllProtocolsAndCleanup(t *testing.T) {
	alice := ProtocolCredInput{
		UserPackageID:    17,
		Username:         "alice",
		CredentialEmail:  "p17-alice",
		RuntimeEmail:     "in-1::p17-alice",
		CredentialUUID:   "11111111-1111-4111-8111-111111111111",
		CredentialSecret: "raw-secret-alice-24chars",
		Flow:             "xtls-rprx-vision",
		Level:            1,
	}
	bob := ProtocolCredInput{
		UserPackageID:    18,
		Username:         "bob",
		CredentialEmail:  "p18-bob",
		RuntimeEmail:     "in-1::p18-bob",
		CredentialUUID:   "22222222-2222-4222-8222-222222222222",
		CredentialSecret: "raw-secret-bob-24chars!!",
		Level:            0,
	}

	// VLESS clears preview user & sets decryption:none.
	vless, err := CompileInboundSettings("in-1", "vless", `{"clients":[{"id":"bad","email":"preview@subseek.local"}],"users":[{"password":"stale"}]}`, "raw", "reality", []ProtocolCredInput{alice})
	if err != nil {
		t.Fatalf("vless compile: %v", err)
	}
	if _, hasUsers := vless["users"]; hasUsers {
		t.Fatalf("stale users key not removed from vless")
	}
	if vless["decryption"] != "none" {
		t.Fatalf("missing decryption=none: %+v", vless)
	}
	vc := vless["clients"].([]map[string]any)
	if len(vc) != 1 || vc[0]["email"] != "in-1::p17-alice" || vc[0]["flow"] != "xtls-rprx-vision" {
		t.Fatalf("unexpected vless clients: %+v", vc)
	}

	// SS2022 multi-user omits user method and derives valid 16-byte key.
	srvKey, _ := GenerateSS2022Key("2022-blake3-aes-128-gcm")
	ss, err := CompileInboundSettings("ss-1", "shadowsocks", `{"method":"2022-blake3-aes-128-gcm","password":"`+srvKey+`","clients":[{"password":"preview","method":"2022-blake3-aes-128-gcm","email":"preview@subseek.local"}],"users":[{"password":"old"}]}`, "raw", "none", []ProtocolCredInput{alice})
	if err != nil {
		t.Fatalf("ss2022 compile: %v", err)
	}
	if _, hasUsers := ss["users"]; hasUsers {
		t.Fatalf("stale users key not removed from ss2022")
	}
	sc := ss["clients"].([]map[string]any)
	wantSSKey, _ := DeriveSS2022UserKey("2022-blake3-aes-128-gcm", alice.CredentialSecret)
	if len(sc) != 1 || sc[0]["password"] != wantSSKey {
		t.Fatalf("unexpected ss2022 client: %+v wantKey=%s", sc, wantSSKey)
	}
	if _, hasMethod := sc[0]["method"]; hasMethod {
		t.Fatalf("ss2022 multi-user client MUST NOT contain method: %+v", sc[0])
	}

	// SS2022 with 0 users omits clients and ensures valid server password.
	ss0, err := CompileInboundSettings("ss-0", "shadowsocks", `{"method":"2022-blake3-aes-256-gcm","clients":[{"password":"preview"}]}`, "raw", "none", nil)
	if err != nil {
		t.Fatalf("ss2022 0-user compile: %v", err)
	}
	if _, hasClients := ss0["clients"]; hasClients {
		t.Fatalf("ss2022 0-user should omit clients: %+v", ss0)
	}
	spw, _ := ss0["password"].(string)
	if raw, derr := base64.StdEncoding.DecodeString(spw); derr != nil || len(raw) != 32 {
		t.Fatalf("ss2022 0-user should have valid 32-byte server key, got %q err=%v", spw, derr)
	}

	// SS2022 multi-user rejects chacha20-poly1305.
	if _, err := CompileInboundSettings("ss-c", "shadowsocks", `{"method":"2022-blake3-chacha20-poly1305"}`, "raw", "none", []ProtocolCredInput{alice}); err == nil {
		t.Fatalf("expected ss2022 chacha20 multi-user rejection")
	}

	// AnyTLS uses "users", migrates padding_scheme -> paddingScheme, deletes stale "clients".
	anyRes, err := CompileInboundSettings("any-1", "anytls", `{"padding_scheme":["stop=8"],"clients":[{"email":"preview@subseek.local"}]}`, "raw", "tls", []ProtocolCredInput{alice})
	if err != nil {
		t.Fatalf("anytls compile: %v", err)
	}
	if _, hasClients := anyRes["clients"]; hasClients {
		t.Fatalf("stale clients key not removed from anytls")
	}
	if anyRes["paddingScheme"] == nil {
		t.Fatalf("expected paddingScheme preserved: %+v", anyRes)
	}
	au := anyRes["users"].([]map[string]any)
	if len(au) != 1 || au[0]["password"] != alice.CredentialSecret || au[0]["email"] != "in-1::p17-alice" {
		t.Fatalf("unexpected anytls users: %+v", au)
	}

	// Snell preserves version/obfsMode/obfsHost/v6Mode from legacy snake_case users[0] and migrates shadow_tls.
	snellRes, err := CompileInboundSettings("sn-1", "snell", `{"users":[{"psk":"preview","version":5,"obfs_mode":"tls","obfs_host":"bing.com","v6_mode":"dual"}]}`, "raw", "none", []ProtocolCredInput{alice})
	if err != nil {
		t.Fatalf("snell compile: %v", err)
	}
	su := snellRes["users"].([]map[string]any)
	if len(su) != 1 || su[0]["psk"] != alice.CredentialSecret || su[0]["version"] != 5 || su[0]["obfsMode"] != "tls" || su[0]["obfsHost"] != "bing.com" || su[0]["v6Mode"] != "dual" {
		t.Fatalf("snell lost inbound fields: %+v", su)
	}

	// Snell v6 + shadowTls must fail.
	if _, err := CompileInboundSettings("sn-v6", "snell", `{"users":[{"psk":"p","version":6}],"shadow_tls":{"password":"s","handshake":"www.microsoft.com:443"}}`, "raw", "shadowtls", []ProtocolCredInput{alice}); err == nil {
		t.Fatalf("expected snell v6 + shadowTls error")
	}

	// Naive strips ':' from username while keeping composite email.
	naiveRes, err := CompileInboundSettings("nv-1", "naive", `{"fallback":{"url":"http://127.0.0.1:8080","rewrite_host":true,"x_forwarded":true}}`, "raw", "tls", []ProtocolCredInput{{
		Username: "alice", CredentialEmail: "u:alice", RuntimeEmail: "nv-1::u:alice", CredentialSecret: "pw1",
	}})
	if err != nil {
		t.Fatalf("naive compile: %v", err)
	}
	nu := naiveRes["users"].([]map[string]any)
	if strings.Contains(nu[0]["username"].(string), ":") || nu[0]["email"] != "nv-1::u:alice" {
		t.Fatalf("unexpected naive user: %+v", nu[0])
	}
	fb := naiveRes["fallback"].(map[string]any)
	if fb["rewriteHost"] != true || fb["xForwarded"] != true {
		t.Fatalf("expected camelCase fallback keys, got %+v", fb)
	}

	// Hysteria sets version=2 and uses "auth" in "users".
	hyRes, err := CompileInboundSettings("hy-1", "hysteria", `{"clients":[{"auth":"old"}]}`, "hysteria", "tls", []ProtocolCredInput{alice})
	if err != nil {
		t.Fatalf("hysteria compile: %v", err)
	}
	if hyRes["version"] != 2 {
		t.Fatalf("expected hysteria version=2, got %+v", hyRes)
	}
	hu := hyRes["users"].([]map[string]any)
	if hu[0]["auth"] != alice.CredentialSecret {
		t.Fatalf("unexpected hysteria users: %+v", hu)
	}

	// Masque uses "pass" and strips ':' from email.
	mqRes, err := CompileInboundSettings("mq-1", "masque", `{}`, "masque", "tls", []ProtocolCredInput{alice})
	if err != nil {
		t.Fatalf("masque compile: %v", err)
	}
	mu := mqRes["users"].([]map[string]any)
	if mu[0]["pass"] != alice.CredentialSecret || strings.Contains(mu[0]["email"].(string), ":") {
		t.Fatalf("unexpected masque users: %+v", mu)
	}

	// WireGuard uses "peers" with collision-free allowedIPs.
	wgPriv, _, _ := GenerateWireGuardKeyPair()
	wgRes, err := CompileInboundSettings("wg-1", "wireguard", `{"secretKey":"`+wgPriv+`","address":["10.30.0.1/24"]}`, "raw", "none", []ProtocolCredInput{alice, bob})
	if err != nil {
		t.Fatalf("wireguard compile: %v", err)
	}
	peers := wgRes["peers"].([]map[string]any)
	if len(peers) != 2 {
		t.Fatalf("expected 2 wg peers, got %d", len(peers))
	}
	ipA := peers[0]["allowedIPs"].([]string)[0]
	ipB := peers[1]["allowedIPs"].([]string)[0]
	if ipA == ipB || ipA == "10.30.0.1/32" || ipB == "10.30.0.1/32" {
		t.Fatalf("wg peer IPs collide or match server: %s vs %s", ipA, ipB)
	}

	// Mieru and SSH use "users".
	miRes, err := CompileInboundSettings("mi-1", "mieru", `{"transport":"UDP"}`, "udp", "none", []ProtocolCredInput{alice})
	if err != nil {
		t.Fatalf("mieru compile: %v", err)
	}
	if miRes["transport"] != "UDP" || miRes["users"].([]map[string]any)[0]["username"] != "p17-alice" {
		t.Fatalf("unexpected mieru settings: %+v", miRes)
	}
	sshRes, err := CompileInboundSettings("ssh-1", "ssh", `{"host_key":"PEM","server_version":"SSH-2.0-test"}`, "raw", "none", []ProtocolCredInput{alice})
	if err != nil {
		t.Fatalf("ssh compile: %v", err)
	}
	if sshRes["hostKey"] != "PEM" || sshRes["serverVersion"] != "SSH-2.0-test" || sshRes["users"].([]map[string]any)[0]["password"] != alice.CredentialSecret {
		t.Fatalf("unexpected ssh settings: %+v", sshRes)
	}
}

func TestBuildDeltaAccountJSON(t *testing.T) {
	cred := ProtocolCredInput{
		UserPackageID:    17,
		Username:         "alice",
		CredentialEmail:  "p17-alice",
		RuntimeEmail:     "tag::p17-alice",
		CredentialUUID:   "11111111-1111-4111-8111-111111111111",
		CredentialSecret: "my-plain-secret-24-bytes",
		Flow:             "xtls-rprx-vision",
		Level:            2,
	}

	// SS2022 delta omits method and matches DeriveSS2022UserKey.
	rawSS, err := BuildDeltaAccountJSON("shadowsocks", `{"method":"2022-blake3-aes-128-gcm"}`, "raw", "none", cred)
	if err != nil {
		t.Fatalf("BuildDeltaAccountJSON ss2022: %v", err)
	}
	var ssMap map[string]any
	_ = json.Unmarshal(rawSS, &ssMap)
	wantSS, _ := DeriveSS2022UserKey("2022-blake3-aes-128-gcm", cred.CredentialSecret)
	if ssMap["password"] != wantSS || ssMap["email"] != "tag::p17-alice" {
		t.Fatalf("unexpected ss2022 delta: %+v", ssMap)
	}
	if _, hasMethod := ssMap["method"]; hasMethod {
		t.Fatalf("ss2022 delta must omit method: %+v", ssMap)
	}

	// Snell delta preserves version/obfsMode/obfsHost/v6Mode.
	rawSn, err := BuildDeltaAccountJSON("snell", `{"users":[{"psk":"p","version":5,"obfsMode":"http","obfsHost":"example.com","v6Mode":"v6only"}]}`, "raw", "none", cred)
	if err != nil {
		t.Fatalf("BuildDeltaAccountJSON snell: %v", err)
	}
	var snMap map[string]any
	_ = json.Unmarshal(rawSn, &snMap)
	if snMap["psk"] != cred.CredentialSecret || int(snMap["version"].(float64)) != 5 || snMap["obfsMode"] != "http" || snMap["obfsHost"] != "example.com" || snMap["v6Mode"] != "v6only" {
		t.Fatalf("unexpected snell delta: %+v", snMap)
	}

	// Hysteria delta uses auth.
	rawHy, err := BuildDeltaAccountJSON("hysteria", `{"version":2}`, "hysteria", "tls", cred)
	if err != nil {
		t.Fatalf("BuildDeltaAccountJSON hysteria: %v", err)
	}
	var hyMap map[string]any
	_ = json.Unmarshal(rawHy, &hyMap)
	if hyMap["auth"] != cred.CredentialSecret {
		t.Fatalf("unexpected hysteria delta: %+v", hyMap)
	}

	// Naive delta forbids ':' in username.
	rawNv, err := BuildDeltaAccountJSON("naive", `{}`, "raw", "tls", ProtocolCredInput{
		Username: "alice", CredentialEmail: "a:b", RuntimeEmail: "nv::a:b", CredentialSecret: "pw",
	})
	if err != nil {
		t.Fatalf("BuildDeltaAccountJSON naive: %v", err)
	}
	var nvMap map[string]any
	_ = json.Unmarshal(rawNv, &nvMap)
	if strings.Contains(nvMap["username"].(string), ":") {
		t.Fatalf("naive delta username must not contain ':' : %+v", nvMap)
	}
}

func TestBuilderCamelCaseAndSS2022MultiUser(t *testing.T) {
	// Builder rejects SS2022 chacha20 when users are present.
	if _, err := PreviewInboundJSON(BuildRequest{
		Port: 8388, Protocol: "shadowsocks", Transport: "raw", Security: "none",
		Users:   []UserInput{{Email: "u1", Password: "secret"}},
		Options: BuildOptions{Method: "2022-blake3-chacha20-poly1305"},
	}); err == nil {
		t.Fatalf("expected builder rejection for multi-user SS2022 chacha20")
	}

	// Builder omits client method and derives SS2022 key.
	ssRes, err := PreviewInboundJSON(BuildRequest{
		Port: 8388, Protocol: "shadowsocks", Transport: "raw", Security: "none",
		Users:   []UserInput{{Email: "u1", Password: "plain-secret-password"}},
		Options: BuildOptions{Method: "2022-blake3-aes-128-gcm"},
	})
	if err != nil {
		t.Fatalf("ss2022 preview failed: %v", err)
	}
	ssClients := ssRes.Inbound["settings"].(map[string]any)["clients"].([]map[string]any)
	wantKey, _ := DeriveSS2022UserKey("2022-blake3-aes-128-gcm", "plain-secret-password")
	if ssClients[0]["password"] != wantKey {
		t.Fatalf("expected derived SS2022 key %s, got %v", wantKey, ssClients[0]["password"])
	}
	if _, hasMethod := ssClients[0]["method"]; hasMethod {
		t.Fatalf("builder SS2022 client must omit method: %+v", ssClients[0])
	}

	// Builder emits camelCase keys for anytls, naive, ssh, snell shadowTls, and masque pass.
	anyRes, _ := PreviewInboundJSON(BuildRequest{
		Port: 443, Protocol: "anytls", Transport: "raw", Security: "tls",
		Options: BuildOptions{PaddingScheme: []string{"stop=8"}},
	})
	if anyRes.Inbound["settings"].(map[string]any)["paddingScheme"] == nil {
		t.Fatalf("expected paddingScheme in anytls settings")
	}

	nvRes, _ := PreviewInboundJSON(BuildRequest{
		Port: 443, Protocol: "naive", Transport: "raw", Security: "tls",
		Options: BuildOptions{FallbackURL: "http://127.0.0.1:8080", FallbackRewriteHost: true, FallbackXForwarded: true},
	})
	nvFB := nvRes.Inbound["settings"].(map[string]any)["fallback"].(map[string]any)
	if nvFB["rewriteHost"] != true || nvFB["xForwarded"] != true {
		t.Fatalf("expected camelCase naive fallback keys: %+v", nvFB)
	}

	sshRes, _ := PreviewInboundJSON(BuildRequest{
		Port: 2222, Protocol: "ssh", Transport: "raw", Security: "none",
		Users:   []UserInput{{Email: "u1", Username: "alice", AuthorizedKeys: []string{"ssh-ed25519 AAAA"}}},
		Options: BuildOptions{HostKey: "PEM", ServerVersion: "SSH-2.0-subseek"},
	})
	sshS := sshRes.Inbound["settings"].(map[string]any)
	if sshS["hostKey"] != "PEM" || sshS["serverVersion"] != "SSH-2.0-subseek" || sshS["users"].([]map[string]any)[0]["authorizedKeys"] == nil {
		t.Fatalf("expected camelCase ssh keys: %+v", sshS)
	}

	snSTLS, err := PreviewInboundJSON(BuildRequest{
		Port: 9443, Protocol: "snell", Transport: "raw", Security: "shadowtls",
		Options: BuildOptions{SnellVersion: 5, ShadowTLSPassword: "pw", ShadowTLSHandshake: "www.bing.com:443", ShadowTLSStrict: true},
	})
	if err != nil || snSTLS.Inbound["settings"].(map[string]any)["shadowTls"] == nil {
		t.Fatalf("expected camelCase shadowTls: err=%v settings=%+v", err, snSTLS.Inbound["settings"])
	}

	mqRes, _ := PreviewInboundJSON(BuildRequest{
		Port: 443, Protocol: "masque", Transport: "masque", Security: "tls",
		Users: []UserInput{{Email: "u1", Password: "mpw"}},
	})
	if mqRes.Inbound["settings"].(map[string]any)["users"].([]map[string]any)[0]["pass"] != "mpw" {
		t.Fatalf("expected masque user pass field: %+v", mqRes.Inbound["settings"])
	}
}

func TestRoutingCompileUserPackageCompositeEmails(t *testing.T) {
	pkg17 := int64(17)
	pkg99 := int64(99)
	srv1 := int64(1)
	landSrv := int64(2)

	compiled, err := CompileServerRouting(RoutingCompileInput{
		ServerID: srv1,
		Inbounds: []InboundRecord{
			{ID: 1, ServerID: srv1, Tag: "vless-443", Enabled: true},
		},
		UserExits: []UserExitRecord{
			// Package 17 resolves to composite runtime emails on this server.
			{ID: 1, Username: "alice", UserPackageID: &pkg17, ServerID: &srv1, ExitType: "server_landing", TargetServerID: &landSrv, OutboundTag: "re-1", SilentBind: true, Enabled: true},
			// Package 99 is NOT authorized on this server -> must emit NO dead rule!
			{ID: 2, Username: "bob", UserPackageID: &pkg99, ServerID: &srv1, ExitType: "server_landing", TargetServerID: &landSrv, OutboundTag: "re-2", SilentBind: true, Enabled: true},
			// Base CredentialEmail resolves via CompositeByBaseEmail.
			{ID: 3, Username: "carol", CredentialEmail: "p20-carol", ServerID: &srv1, ExitType: "server_landing", TargetServerID: &landSrv, OutboundTag: "re-3", SilentBind: false, Enabled: true},
		},
		LandingTags: map[int64]string{landSrv: "landing-jp"},
		UserPackageEmails: map[int64][]string{
			17: {"vless-443::p17-alice", "hy2-8443::p17-alice"},
		},
		CompositeByBaseEmail: map[string][]string{
			"p20-carol": {"vless-443::p20-carol"},
		},
	})
	if err != nil {
		t.Fatalf("CompileServerRouting: %v", err)
	}
	rules := compiled.Routing["rules"].([]map[string]any)
	if len(rules) != 2 {
		t.Fatalf("expected 2 rules (pkg99 omitted), got %d: %+v", len(rules), rules)
	}
	u0 := rules[0]["user"].([]string)
	if len(u0) != 2 || u0[0] != "vless-443::p17-alice" || u0[1] != "hy2-8443::p17-alice" {
		t.Fatalf("expected composite package 17 emails, got %v", u0)
	}
	u1 := rules[1]["user"].([]string)
	if len(u1) != 1 || u1[0] != "vless-443::p20-carol" {
		t.Fatalf("expected expanded base credential email, got %v", u1)
	}

	// Legacy fallback when UserPackageEmails is nil still emits p17-alice (or composite if mapped).
	legacy, err := CompileServerRouting(RoutingCompileInput{
		ServerID:    srv1,
		UserExits:   []UserExitRecord{{ID: 1, Username: "alice", UserPackageID: &pkg17, ServerID: &srv1, ExitType: "server_landing", TargetServerID: &landSrv, Enabled: true}},
		LandingTags: map[int64]string{landSrv: "landing-jp"},
	})
	if err != nil {
		t.Fatalf("legacy CompileServerRouting: %v", err)
	}
	lr := legacy.Routing["rules"].([]map[string]any)
	if len(lr) != 1 || lr[0]["user"].([]string)[0] != "p17-alice" {
		t.Fatalf("unexpected legacy rule: %+v", lr)
	}
}
