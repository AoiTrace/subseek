package xraywizard

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestRuntimeEmailCodecAndMasqueRoutingParity(t *testing.T) {
	cases := []struct {
		name string
		tag  string
		base string
	}{
		{"plain", "vless-443", "p17-alice"},
		{"colon_in_base", "mq-1", "u:alice:1"},
		{"tilde_in_base", "mq-1", "u~alice~t~c"},
		{"colon_and_tilde_both", "in:1~a", "p17:alice~bob"},
		{"empty_tag_plain", "", "p17-alice"},
		{"empty_tag_colon", "", "a:b"},
		{"empty_tag_tilde", "", "a~b"},
		{"empty_tag_both", "", "a~c:b~t"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enc := EncodeRuntimeEmail(tc.tag, tc.base)
			if strings.Contains(enc, ":") {
				t.Fatalf("encoded runtime email must be colon-free: got %q", enc)
			}
			// Idempotency: re-encoding with same tag or empty tag yields identical output.
			if again := EncodeRuntimeEmail(tc.tag, enc); again != enc {
				t.Fatalf("not idempotent with tag %q: %q -> %q", tc.tag, enc, again)
			}
			if againEmpty := EncodeRuntimeEmail("", enc); againEmpty != enc {
				t.Fatalf("not idempotent with empty tag: %q -> %q", enc, againEmpty)
			}
			gotTag, gotBase := DecodeRuntimeEmail(enc)
			if gotTag != tc.tag || gotBase != tc.base {
				t.Fatalf("round-trip mismatch for (%q, %q): enc=%q decoded=(%q, %q)", tc.tag, tc.base, enc, gotTag, gotBase)
			}
			wantComp := tc.tag != "" || strings.ContainsAny(tc.base, ":~")
			if IsCompositeRuntimeEmail(enc) != wantComp {
				t.Fatalf("IsCompositeRuntimeEmail(%q) = %v, want %v", enc, IsCompositeRuntimeEmail(enc), wantComp)
			}
		})
	}

	// Legacy "::" decode & re-encode.
	if tag, base := DecodeRuntimeEmail("mq-1::u:alice"); tag != "mq-1" || base != "u:alice" {
		t.Fatalf("legacy decode failed: (%q, %q)", tag, base)
	}
	if got := EncodeRuntimeEmail("mq-1", "mq-1::u:alice"); got != "mq-1~~u~calice" {
		t.Fatalf("legacy re-encode failed: got %q want %q", got, "mq-1~~u~calice")
	}

	// MASQUE inbound compilation with colons and tildes must match routing.rules[].user[0] byte-for-byte.
	tag := "mq:eu~1"
	credEmail := "p17:alice~bob"
	srvID := int64(1)
	landSrv := int64(2)
	pkgID := int64(17)

	settings, err := CompileInboundSettings(tag, "masque", `{}`, "masque", "tls", []ProtocolCredInput{{
		UserPackageID:    pkgID,
		Username:         "alice",
		CredentialEmail:  credEmail,
		RuntimeEmail:     tag + "::" + credEmail, // legacy format input must normalize
		CredentialSecret: "masque-pass-123",
	}})
	if err != nil {
		t.Fatalf("CompileInboundSettings masque: %v", err)
	}
	users := settings["users"].([]map[string]any)
	inbEmail := users[0]["email"].(string)
	if strings.Contains(inbEmail, ":") {
		t.Fatalf("masque inbound email contains colon: %q", inbEmail)
	}
	if decTag, decBase := DecodeRuntimeEmail(inbEmail); decTag != tag || decBase != credEmail {
		t.Fatalf("masque decoded email mismatch: got (%q, %q) want (%q, %q)", decTag, decBase, tag, credEmail)
	}

	compiled, err := CompileServerRouting(RoutingCompileInput{
		ServerID: srvID,
		Inbounds: []InboundRecord{{ID: 1, ServerID: srvID, Tag: tag, Enabled: true}},
		UserExits: []UserExitRecord{{
			ID: 1, Username: "alice", UserPackageID: &pkgID, ServerID: &srvID,
			ExitType: "server_landing", TargetServerID: &landSrv, OutboundTag: "re-1", SilentBind: true, Enabled: true,
		}},
		LandingTags:       map[int64]string{landSrv: "landing-de"},
		UserPackageEmails: map[int64][]string{pkgID: {tag + "::" + credEmail}},
	})
	if err != nil {
		t.Fatalf("CompileServerRouting: %v", err)
	}
	rules := compiled.Routing["rules"].([]map[string]any)
	ruleEmail := rules[0]["user"].([]string)[0]
	if inbEmail != ruleEmail {
		t.Fatalf("MASQUE inbound email %q != routing rule user email %q", inbEmail, ruleEmail)
	}

	// Base credential email with colon resolves through CompositeByBaseEmail with legacy "::" normalized.
	compiled2, err := CompileServerRouting(RoutingCompileInput{
		ServerID: srvID,
		UserExits: []UserExitRecord{{
			ID: 2, Username: "alice", CredentialEmail: credEmail, ServerID: &srvID,
			ExitType: "server_landing", TargetServerID: &landSrv, OutboundTag: "re-2", Enabled: true,
		}},
		LandingTags:          map[int64]string{landSrv: "landing-de"},
		CompositeByBaseEmail: map[string][]string{credEmail: {tag + "::" + credEmail}},
	})
	if err != nil {
		t.Fatalf("CompileServerRouting base email: %v", err)
	}
	ruleEmail2 := compiled2.Routing["rules"].([]map[string]any)[0]["user"].([]string)[0]
	if ruleEmail2 != inbEmail {
		t.Fatalf("base email expanded rule %q != masque email %q", ruleEmail2, inbEmail)
	}
}

func TestZeroUserDormantPolicyLifecycle(t *testing.T) {
	// Capability checks.
	mustRequire := []struct {
		proto    string
		settings string
	}{
		{"naive", `{}`},
		{"snell", `{}`},
		{"mieru", `{"transport":"TCP"}`},
		{"shadowsocks", `{"method":"2022-blake3-aes-128-gcm"}`},
		{"shadowsocks", `{"method":"2022-blake3-aes-256-gcm"}`},
		{"ss2022", `{}`},
		{"shadowsocks_2022", `{}`},
	}
	for _, tc := range mustRequire {
		if !RequiresActiveUsersForListen(tc.proto, tc.settings) {
			t.Errorf("RequiresActiveUsersForListen(%q, %s) = false, want true", tc.proto, tc.settings)
		}
		if !ShouldOmitDormantInbound(tc.proto, tc.settings, 0) {
			t.Errorf("ShouldOmitDormantInbound(%q, %s, 0) = false, want true", tc.proto, tc.settings)
		}
		if ShouldOmitDormantInbound(tc.proto, tc.settings, 1) {
			t.Errorf("ShouldOmitDormantInbound(%q, %s, 1) = true, want false", tc.proto, tc.settings)
		}
	}

	mustNotRequire := []struct {
		proto    string
		settings string
	}{
		{"vless", `{}`},
		{"vmess", `{}`},
		{"trojan", `{}`},
		{"shadowsocks", `{"method":"aes-128-gcm"}`},
		{"hysteria", `{}`},
		{"wireguard", `{}`},
	}
	for _, tc := range mustNotRequire {
		if RequiresActiveUsersForListen(tc.proto, tc.settings) {
			t.Errorf("RequiresActiveUsersForListen(%q, %s) = true, want false", tc.proto, tc.settings)
		}
		if ShouldOmitDormantInbound(tc.proto, tc.settings, 0) {
			t.Errorf("ShouldOmitDormantInbound(%q, %s, 0) = true, want false", tc.proto, tc.settings)
		}
	}

	// 0 -> 1 -> 2 -> 1 -> 0 compile lifecycle.
	u1 := ProtocolCredInput{UserPackageID: 1, Username: "u1", CredentialEmail: "p1-u1", CredentialSecret: "secret-user-1-24bytes!!"}
	u2 := ProtocolCredInput{UserPackageID: 2, Username: "u2", CredentialEmail: "p2-u2", CredentialSecret: "secret-user-2-24bytes!!"}

	lifecycle := []struct {
		name      string
		proto     string
		settings  string
		transport string
		security  string
		key       string
	}{
		{"naive", "naive", `{}`, "raw", "tls", "users"},
		{"snell", "snell", `{"users":[{"psk":"p","version":5}]}`, "raw", "none", "users"},
		{"mieru", "mieru", `{"transport":"TCP"}`, "tcp", "none", "users"},
		{"ss2022-128", "shadowsocks", `{"method":"2022-blake3-aes-128-gcm"}`, "raw", "none", "clients"},
		{"ss2022-256", "shadowsocks", `{"method":"2022-blake3-aes-256-gcm"}`, "raw", "none", "clients"},
	}
	stages := [][]ProtocolCredInput{
		nil,
		{u1},
		{u1, u2},
		{u2},
		{},
	}
	for _, tc := range lifecycle {
		t.Run(tc.name, func(t *testing.T) {
			for idx, creds := range stages {
				got, err := CompileInboundSettings("tag-1", tc.proto, tc.settings, tc.transport, tc.security, creds)
				if len(creds) == 0 {
					if !errors.Is(err, ErrDormantInboundNoUsers) {
						t.Fatalf("stage %d (0 users): expected ErrDormantInboundNoUsers, got got=%+v err=%v", idx, got, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("stage %d (%d users): unexpected err=%v", idx, len(creds), err)
				}
				list, ok := got[tc.key].([]map[string]any)
				if !ok || len(list) != len(creds) {
					t.Fatalf("stage %d: expected %d entries under %q, got %+v", idx, len(creds), tc.key, got[tc.key])
				}
			}
		})
	}
}

func TestWireGuardPersistentPeerAllocationsZeroDrift(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	store := NewSQLInboundStore(db)
	wgPriv, _, _ := GenerateWireGuardKeyPair()
	inb := InboundRecord{
		ID:           42,
		Tag:          "wg-42",
		Protocol:     "wireguard",
		Transport:    "raw",
		Security:     "none",
		SettingsJSON: `{"secretKey":"` + wgPriv + `","address":["10.0.0.1/24"],"mtu":1420}`,
	}
	u1 := ProtocolCredInput{UserPackageID: 1, Username: "u1", CredentialEmail: "p1-u1", CredentialSecret: "secret-u1"}
	u2 := ProtocolCredInput{UserPackageID: 2, Username: "u2", CredentialEmail: "p2-u2", CredentialSecret: "secret-u2"}
	u3 := ProtocolCredInput{UserPackageID: 3, Username: "u3", CredentialEmail: "p3-u3", CredentialSecret: "secret-u3"}
	u4 := ProtocolCredInput{UserPackageID: 4, Username: "u4", CredentialEmail: "p4-u4", CredentialSecret: "secret-u4"}

	peerIPsByEmail := func(settings map[string]any) map[string]string {
		out := map[string]string{}
		for _, p := range settings["peers"].([]map[string]any) {
			_, base := DecodeRuntimeEmail(p["email"].(string))
			out[base] = p["allowedIPs"].([]string)[0]
		}
		return out
	}

	// Bind u1, u2, u3.
	s1, err := CompileInboundSettingsForInbound(ctx, store, inb, []ProtocolCredInput{u1, u2, u3})
	if err != nil {
		t.Fatalf("compile 3 users: %v", err)
	}
	ips1 := peerIPsByEmail(s1)
	if ips1["p1-u1"] != "10.0.0.2/32" || ips1["p2-u2"] != "10.0.0.3/32" || ips1["p3-u3"] != "10.0.0.4/32" {
		t.Fatalf("unexpected initial allocations: %+v", ips1)
	}

	// Delete u1 and recompile u2, u3 -> u2 and u3 must keep exact original IPs!
	s2, err := CompileInboundSettingsForInbound(ctx, store, inb, []ProtocolCredInput{u2, u3})
	if err != nil {
		t.Fatalf("compile after deleting u1: %v", err)
	}
	ips2 := peerIPsByEmail(s2)
	if ips2["p2-u2"] != ips1["p2-u2"] || ips2["p3-u3"] != ips1["p3-u3"] {
		t.Fatalf("IP drift detected after deleting u1: before=%+v after=%+v", ips1, ips2)
	}

	// Bind u4 -> must reclaim freed 10.0.0.2/32 slot without colliding with u2/u3.
	s3, err := CompileInboundSettingsForInbound(ctx, store, inb, []ProtocolCredInput{u2, u3, u4})
	if err != nil {
		t.Fatalf("compile after adding u4: %v", err)
	}
	ips3 := peerIPsByEmail(s3)
	if ips3["p4-u4"] != "10.0.0.2/32" || ips3["p2-u2"] != "10.0.0.3/32" || ips3["p3-u3"] != "10.0.0.4/32" {
		t.Fatalf("expected u4 to reclaim 10.0.0.2/32 with u2/u3 unchanged, got %+v", ips3)
	}

	// Explicit ReleaseWireGuardPeer frees a slot immediately.
	if err := store.ReleaseWireGuardPeer(ctx, inb.ID, "p3-u3"); err != nil {
		t.Fatalf("ReleaseWireGuardPeer: %v", err)
	}
	if _, err := store.GetWireGuardPeerAllocation(ctx, inb.ID, "p3-u3"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected released peer gone, got err=%v", err)
	}

	// Dual-stack IPv4 + IPv6 allocation & subnet-change reallocation.
	aDual, err := store.AllocateOrGetWireGuardPeer(ctx, 99, []string{"10.9.0.1/30", "fd00:9::1/64"}, "alice", 10, "sec-a")
	if err != nil {
		t.Fatalf("dual-stack alloc: %v", err)
	}
	if aDual.AllocatedIPv4 != "10.9.0.2" || aDual.AllocatedIPv6 != "fd00:9::2" || len(aDual.AllowedIPs) != 2 {
		t.Fatalf("unexpected dual-stack alloc: %+v", aDual)
	}
	// Subnet exhausted on /30 (only .2 usable since .0 net, .1 server, .3 bcast).
	if _, err := store.AllocateOrGetWireGuardPeer(ctx, 99, []string{"10.9.0.1/30"}, "bob", 11, "sec-b"); !errors.Is(err, ErrValidationFailed) {
		t.Fatalf("expected subnet exhausted ErrValidationFailed, got %v", err)
	}
	// Changing subnet reallocates cleanly into the new subnet.
	aMoved, err := store.AllocateOrGetWireGuardPeer(ctx, 99, []string{"10.99.0.1/24", "fd00:99::1/64"}, "alice", 10, "sec-a")
	if err != nil {
		t.Fatalf("subnet change realloc: %v", err)
	}
	if aMoved.AllocatedIPv4 != "10.99.0.2" || aMoved.AllocatedIPv6 != "fd00:99::2" {
		t.Fatalf("expected reallocation into new subnet, got %+v", aMoved)
	}
}

func TestSS2022PreviewClientKeyParity(t *testing.T) {
	for _, tc := range []struct {
		method string
		keyLen int
	}{
		{"2022-blake3-aes-128-gcm", 16},
		{"2022-blake3-aes-256-gcm", 32},
	} {
		t.Run(tc.method, func(t *testing.T) {
			res, err := PreviewInboundJSON(BuildRequest{
				Tag:        "ss-test",
				Remark:     "SS2022 Preview",
				PublicHost: "ss.example.com",
				Port:       8388,
				Protocol:   "shadowsocks",
				Transport:  "raw",
				Security:   "none",
				Users:      []UserInput{{Email: "u1", Password: "raw-user-secret-value"}},
				Options:    BuildOptions{Method: tc.method},
			})
			if err != nil {
				t.Fatalf("PreviewInboundJSON: %v", err)
			}
			settings := res.Inbound["settings"].(map[string]any)
			srvKey := settings["password"].(string)
			cliKey := settings["clients"].([]map[string]any)[0]["password"].(string)
			wantCombined := srvKey + ":" + cliKey

			for label, key := range map[string]string{"server": srvKey, "client": cliKey} {
				raw, derr := base64.StdEncoding.DecodeString(key)
				if derr != nil || len(raw) != tc.keyLen {
					t.Fatalf("%s key invalid for %s: %q len=%d err=%v", label, tc.method, key, len(raw), derr)
				}
			}
			if got := res.ClashMeta["password"]; got != wantCombined {
				t.Fatalf("ClashMeta password = %v, want %q", got, wantCombined)
			}
			if got := res.SingBoxOutbound["password"]; got != wantCombined {
				t.Fatalf("SingBoxOutbound password = %v, want %q", got, wantCombined)
			}
			wantURIUser := base64.RawURLEncoding.EncodeToString([]byte(tc.method + ":" + wantCombined))
			if !strings.Contains(res.ShareURI, "ss://"+wantURIUser+"@ss.example.com:8388") {
				t.Fatalf("ShareURI = %q, want encoded userinfo %q", res.ShareURI, wantURIUser)
			}
		})
	}

	// Multi-user chacha20-poly1305 SS2022 remains rejected (Xray-core-mmwx limitation).
	if _, err := PreviewInboundJSON(BuildRequest{
		Port: 8388, Protocol: "shadowsocks", Transport: "raw", Security: "none",
		Users:   []UserInput{{Email: "u1", Password: "secret"}},
		Options: BuildOptions{Method: "2022-blake3-chacha20-poly1305"},
	}); !errors.Is(err, ErrValidationFailed) {
		t.Fatalf("expected ErrValidationFailed for multi-user chacha20-poly1305, got %v", err)
	}
}

func TestDynamicAccountCapabilityMatrixAndDeltaErrors(t *testing.T) {
	supported := []struct {
		proto    string
		settings string
	}{
		{"vless", `{}`},
		{"vmess", `{}`},
		{"trojan", `{}`},
		{"hysteria", `{}`},
		{"hysteria2", `{}`},
		{"anytls", `{}`},
		{"shadowsocks", `{"method":"aes-128-gcm"}`},
		{"shadowsocks", `{"method":"2022-blake3-aes-128-gcm"}`},
		{"snell", `{}`},
		{"mieru", `{}`},
		{"naive", `{}`},
		{"ssh", `{}`},
	}
	for _, tc := range supported {
		if !SupportsDynamicAccountDelta(tc.proto, tc.settings) {
			t.Errorf("SupportsDynamicAccountDelta(%q, %s) = false, want true", tc.proto, tc.settings)
		}
	}

	unsupported := []string{"masque", "wireguard", "socks", "socks5", "http", "https"}
	cred := ProtocolCredInput{Username: "u1", CredentialEmail: "p1-u1", CredentialSecret: "secret-pw"}
	for _, proto := range unsupported {
		if SupportsDynamicAccountDelta(proto, `{}`) {
			t.Errorf("SupportsDynamicAccountDelta(%q) = true, want false", proto)
		}
		if !RequiresFullSyncForCredentialChange(proto, `{}`, 1, 2) {
			t.Errorf("RequiresFullSyncForCredentialChange(%q, 1, 2) = false, want true", proto)
		}
		raw, err := BuildDeltaAccountJSON(proto, `{}`, "raw", "none", cred)
		if !errors.Is(err, ErrDynamicDeltaUnsupported) {
			t.Errorf("BuildDeltaAccountJSON(%q) err = %v (raw=%s), want ErrDynamicDeltaUnsupported", proto, err, string(raw))
		}
	}

	// Dormant transition forces full sync for naive/snell/mieru/SS2022, not for vless/classic SS.
	for _, tc := range []struct {
		proto    string
		settings string
	}{
		{"naive", `{}`},
		{"snell", `{}`},
		{"mieru", `{}`},
		{"shadowsocks", `{"method":"2022-blake3-aes-128-gcm"}`},
	} {
		if !RequiresFullSyncForCredentialChange(tc.proto, tc.settings, 0, 1) {
			t.Errorf("%s 0->1 must require full sync", tc.proto)
		}
		if !RequiresFullSyncForCredentialChange(tc.proto, tc.settings, 1, 0) {
			t.Errorf("%s 1->0 must require full sync", tc.proto)
		}
		if RequiresFullSyncForCredentialChange(tc.proto, tc.settings, 1, 2) {
			t.Errorf("%s 1->2 should allow delta", tc.proto)
		}
		if RequiresFullSyncForCredentialChange(tc.proto, tc.settings, 2, 1) {
			t.Errorf("%s 2->1 should allow delta", tc.proto)
		}
	}

	if RequiresFullSyncForCredentialChange("vless", `{}`, 0, 1) || RequiresFullSyncForCredentialChange("vless", `{}`, 1, 0) {
		t.Errorf("vless 0<->1 should allow delta")
	}
	if RequiresFullSyncForCredentialChange("shadowsocks", `{"method":"aes-256-gcm"}`, 0, 1) {
		t.Errorf("classic shadowsocks 0->1 should allow delta")
	}

	// Ensure BuildDeltaAccountJSON output for supported protocols uses colon-free runtime email.
	raw, err := BuildDeltaAccountJSON("vless", `{}`, "raw", "tls", ProtocolCredInput{
		CredentialUUID: "11111111-1111-4111-8111-111111111111",
		RuntimeEmail:   "in:1::u:1",
	})
	if err != nil {
		t.Fatalf("BuildDeltaAccountJSON vless: %v", err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if strings.Contains(m["email"].(string), ":") {
		t.Fatalf("delta email must be colon-free, got %q", m["email"])
	}
}

func TestSocksHTTPUserExitBareEmailScopedRule(t *testing.T) {
	srvID := int64(2)
	pkgID := int64(42)
	compiled, err := CompileServerRouting(RoutingCompileInput{
		ServerID: srvID,
		Inbounds: []InboundRecord{
			{ID: 1, ServerID: srvID, Tag: "vless-in", Protocol: "vless", Enabled: true},
			{ID: 2, ServerID: srvID, Tag: "socks-in", Protocol: "socks", Enabled: true},
			{ID: 3, ServerID: srvID, Tag: "http-in", Protocol: "http", Enabled: true},
		},
		UserExits: []UserExitRecord{{
			ID: 10, Username: "alice", UserPackageID: &pkgID, ServerID: &srvID,
			ExitType: "socks5", OutboundTag: "ue-alice", SilentBind: false, Enabled: true,
		}},
		UserPackageEmails: map[int64][]string{
			pkgID: {"vless-in~~p42-alice", "socks-in~~p42-alice", "http-in~~p42-alice"},
		},
		DecryptFunc: func(string) (string, error) { return `{"host":"example.com","port":1080}`, nil },
	})
	if err != nil {
		t.Fatalf("CompileServerRouting: %v", err)
	}
	rules := compiled.Routing["rules"].([]map[string]any)
	foundScoped := false
	for _, r := range rules {
		tags, ok := r["inboundTag"].([]string)
		if !ok {
			continue
		}
		users, _ := r["user"].([]string)
		if len(tags) == 2 && tags[0] == "socks-in" && tags[1] == "http-in" &&
			len(users) == 1 && users[0] == "p42-alice" && r["outboundTag"] == "ue-alice" {
			foundScoped = true
		}
	}
	if !foundScoped {
		t.Fatalf("expected inboundTag-scoped bare email rule for socks/http, got rules=%+v", rules)
	}
}
