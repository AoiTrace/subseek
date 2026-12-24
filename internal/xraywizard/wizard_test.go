package xraywizard

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	_ "modernc.org/sqlite"
)

func TestAllProtocolCombinationsMatrix(t *testing.T) {
	matrix := ListProtocolMatrix()
	if matrix.TotalCombinations < 31 {
		t.Fatalf("expected at least 31 protocol combinations, got %d", matrix.TotalCombinations)
	}
	if matrix.TotalCombinations != len(matrix.Combinations) {
		t.Fatalf("total mismatch: %d vs %d", matrix.TotalCombinations, len(matrix.Combinations))
	}

	for _, combo := range matrix.Combinations {
		t.Run(combo.ID, func(t *testing.T) {
			opts := BuildOptions{
				ServerName: "example.com",
				CertPath:   "/etc/certs/fullchain.pem",
				KeyPath:    "/etc/certs/privkey.pem",
			}
			users := []UserInput{{
				Email:    "p1-alice",
				UUID:     GenerateUUID(),
				Password: "strong-password-123",
				PSK:      "psk-secret-123",
				Username: "alice",
			}}
			switch combo.Protocol {
			case "snell":
				opts.SnellVersion = 5
				if combo.Security == "shadowtls" {
					opts.ShadowTLSPassword = "stls-password"
					opts.ShadowTLSHandshake = "www.microsoft.com:443"
					opts.ShadowTLSStrict = true
				} else {
					opts.ObfsMode = "http"
					opts.ObfsHost = "bing.com"
				}
			case "naive":
				opts.ALPN = []string{"h2", "http/1.1"}
				opts.FallbackURL = "http://127.0.0.1:8080"
			case "hysteria":
				opts.UpMbps = 200
				opts.DownMbps = 500
				opts.SalamanderPassword = "obfs-pw"
			case "anytls":
				opts.PaddingScheme = []string{"stop=8", "0=30-30"}
			case "vless":
				if combo.SupportsFlow {
					opts.Flow = "xtls-rprx-vision"
				}
			}

			res, err := PreviewInboundJSON(BuildRequest{
				Tag:        "in-" + strings.ReplaceAll(combo.ID, "+", "-"),
				Remark:     combo.DisplayName,
				PublicHost: "node.example.com",
				Port:       443,
				Protocol:   combo.Protocol,
				Transport:  combo.Transport,
				Security:   combo.Security,
				Users:      users,
				Options:    opts,
			})
			if err != nil {
				t.Fatalf("PreviewInboundJSON failed for %s: %v", combo.ID, err)
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(res.InboundJSON), &decoded); err != nil {
				t.Fatalf("invalid JSON emitted for %s: %v", combo.ID, err)
			}
			if decoded["protocol"] != combo.Protocol {
				t.Fatalf("expected protocol %s, got %v", combo.Protocol, decoded["protocol"])
			}
		})
	}
}

func TestInvalidCombinationsAndProtocolRules(t *testing.T) {
	// Naive must reject reality, ws, grpc, missing valid ALPN.
	for _, bad := range []BuildRequest{
		{Port: 443, Protocol: "naive", Transport: "raw", Security: "reality"},
		{Port: 443, Protocol: "naive", Transport: "ws", Security: "tls"},
		{Port: 443, Protocol: "naive", Transport: "grpc", Security: "tls"},
		{Port: 443, Protocol: "naive", Transport: "raw", Security: "tls", Options: BuildOptions{ALPN: []string{"h3"}}},
	} {
		if _, err := PreviewInboundJSON(bad); err == nil {
			t.Errorf("expected naive rejection for %+v", bad)
		}
	}

	// Snell obfs + shadow_tls must be rejected as mutually exclusive.
	_, err := PreviewInboundJSON(BuildRequest{
		Port: 9443, Protocol: "snell", Transport: "raw", Security: "shadowtls",
		Options: BuildOptions{
			ObfsMode: "http", ShadowTLSPassword: "pw", ShadowTLSHandshake: "www.bing.com:443",
		},
	})
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected snell obfs/shadow_tls conflict error, got %v", err)
	}

	// Snell multi-user fillInboundFields: first user must retain obfs/v6_mode.
	snellRes, err := PreviewInboundJSON(BuildRequest{
		Port: 9444, Protocol: "snell", Transport: "raw", Security: "none",
		Users: []UserInput{
			{Email: "u1", PSK: "psk1"},
			{Email: "u2", PSK: "psk2"},
		},
		Options: BuildOptions{SnellVersion: 6, ObfsMode: "tls", ObfsHost: "example.com", V6Mode: "dual"},
	})
	if err != nil {
		t.Fatalf("snell build failed: %v", err)
	}
	settings := snellRes.Inbound["settings"].(map[string]any)
	users := settings["users"].([]map[string]any)
	if users[0]["obfs_mode"] != "tls" || users[0]["v6_mode"] != "dual" || users[0]["version"] != 6 {
		t.Fatalf("first snell user missing inbound fields: %+v", users[0])
	}

	// SSH requires password or authorized_keys.
	if _, err := PreviewInboundJSON(BuildRequest{
		Port: 2222, Protocol: "ssh", Transport: "raw", Security: "none",
		Users: []UserInput{{Email: "u1", Username: "alice"}},
	}); err == nil {
		t.Fatalf("expected ssh missing auth error")
	}

	// VLESS XHTTP uplink/downlink separation (downloadSettings).
	xhRes, err := PreviewInboundJSON(BuildRequest{
		Port: 443, Protocol: "vless", Transport: "xhttp", Security: "reality",
		Options: BuildOptions{
			Path:       "/up",
			XHTTPMode:  "stream-up",
			ServerName: "up.example.com",
			Download: &XHTTPDownloadSettings{
				Address: "cdn.example.com", Port: 443, Security: "tls",
				Path: "/down", Host: "cdn.example.com", SNI: "cdn.example.com",
			},
		},
	})
	if err != nil {
		t.Fatalf("xhttp split failed: %v", err)
	}
	if !strings.Contains(xhRes.StreamJSON, "downloadSettings") || !strings.Contains(xhRes.StreamJSON, "cdn.example.com") {
		t.Fatalf("missing downloadSettings in stream JSON: %s", xhRes.StreamJSON)
	}
}

func TestSelfStealAndTraversalProtection(t *testing.T) {
	// Reject traversal tags.
	for _, badTag := range []string{"../evil", "a/b", "a\\b", ".hidden", "foo;bar"} {
		if _, err := BuildSelfStealSocketPath(badTag, "shm"); err == nil {
			t.Errorf("expected socket path rejection for tag %q", badTag)
		}
	}
	res, err := PreviewInboundJSON(BuildRequest{
		Tag: "vless-self", Port: 443, Protocol: "vless", Transport: "raw", Security: "reality",
		Options: BuildOptions{
			Flow:            "xtls-rprx-vision",
			SelfStealDomain: "steal.example.com",
		},
	})
	if err != nil {
		t.Fatalf("self-steal preview failed: %v", err)
	}
	if res.SelfStealSockPath != "/dev/shm/subseek-reality-vless-self.sock" {
		t.Fatalf("unexpected socket path: %s", res.SelfStealSockPath)
	}
	if !strings.Contains(res.SelfStealNginxConfig, "listen unix:/dev/shm/subseek-reality-vless-self.sock ssl proxy_protocol;") {
		t.Fatalf("unexpected nginx config: %s", res.SelfStealNginxConfig)
	}
	if !strings.Contains(res.StreamJSON, res.SelfStealSockPath) || !strings.Contains(res.StreamJSON, "steal.example.com") {
		t.Fatalf("stream JSON missing self-steal dest/sni: %s", res.StreamJSON)
	}
	// Run mode socket path.
	runSock, err := BuildSelfStealSocketPath("edge-01", "run")
	if err != nil || runSock != "/run/subseek/edge-01.sock" {
		t.Fatalf("unexpected run sock: %s err=%v", runSock, err)
	}
	// Reject arbitrary outside socket path in nginx config generator.
	if _, err := GenerateSelfStealNginxConfig("steal.example.com", "/tmp/evil.sock", "", "", ""); err == nil {
		t.Fatalf("expected nginx config rejection for unsafe sock path")
	}
}

func TestRoutingCompileAndUserExitBatchParser(t *testing.T) {
	enc, _ := agenthub.NewAESGCMEncryptor([]byte("test-key-for-routing"))
	encCfg, _ := enc.Encrypt(`{"host":"198.51.100.5","port":1080,"username":"u","password":"p"}`)
	srv1 := int64(1)
	landSrv := int64(2)
	lbID := int64(10)

	compiled, err := CompileServerRouting(RoutingCompileInput{
		ServerID: srv1,
		Inbounds: []InboundRecord{
			{ID: 1, ServerID: srv1, Tag: "in-vless", LandingServerID: &landSrv, Enabled: true},
			{ID: 2, ServerID: srv1, Tag: "in-lb", LandingBalancerID: &lbID, Enabled: true},
		},
		LoadBalancers: []LoadBalancerRecord{
			{ID: lbID, Tag: "lb-hk", Name: "HK Pool", Strategy: "leastPing", Selector: []string{"hk-"}, FallbackTag: "direct", Enabled: true},
		},
		UserExits: []UserExitRecord{
			{ID: 100, Username: "alice", CredentialEmail: "p1-alice", ServerID: nil, ExitType: "socks5", TargetConfigEnc: encCfg, OutboundTag: "ue-alice-100", SilentBind: true, Enabled: true},
			{ID: 101, Username: "bob", CredentialEmail: "p2-bob", ServerID: &srv1, ExitType: "balancer", TargetBalancerID: &lbID, OutboundTag: "ue-bob-101", SilentBind: false, Enabled: true},
		},
		LandingTags: map[int64]string{landSrv: "landing-jp"},
		DecryptFunc: enc.Decrypt,
	})
	if err != nil {
		t.Fatalf("compile routing failed: %v", err)
	}
	rules := compiled.Routing["rules"].([]map[string]any)
	if len(rules) != 4 {
		t.Fatalf("expected 4 rules, got %d: %+v", len(rules), rules)
	}
	// Rule 0 must be silent user exit (highest priority).
	if rules[0]["outboundTag"] != "ue-alice-100" {
		t.Fatalf("expected silent exit first, got %+v", rules[0])
	}
	// Rule 1 must be per-user routed balancer exit.
	if rules[1]["balancerTag"] != "lb-hk" {
		t.Fatalf("expected per-user balancer exit second, got %+v", rules[1])
	}
	// Rule 2 & 3 are inbound-level landing.
	if rules[2]["outboundTag"] != "landing-jp" || rules[3]["balancerTag"] != "lb-hk" {
		t.Fatalf("unexpected inbound landing rules: %+v %+v", rules[2], rules[3])
	}
	if compiled.BurstObservatory == nil {
		t.Fatalf("expected burstObservatory for leastPing balancer")
	}

	// Test batch paste parser & smart auto-pairing.
	batch := strings.Join([]string{
		"alice|socks5://usr1:pw1@198.51.100.10:1080#home-us",
		"http://usr2:pw2@198.51.100.11:3128#bob-residential",
		"198.51.100.12:1080:usr3:pw3#charlie",
		"dave 198.51.100.13:1080:usr4:pw4 jp-isp",
		"badline",
	}, "\n")
	parsed := ParseUserExitBatch(batch, []string{"alice", "bob", "charlie", "dave"})
	if len(parsed) != 5 {
		t.Fatalf("expected 5 parsed lines, got %d", len(parsed))
	}
	if parsed[0].MatchedUser != "alice" || parsed[0].Confidence != "explicit" || parsed[0].ExitType != "socks5" {
		t.Fatalf("line 0 mismatch: %+v", parsed[0])
	}
	if parsed[1].MatchedUser != "bob" || parsed[1].Confidence != "prefix_remark" || parsed[1].ExitType != "http" {
		t.Fatalf("line 1 mismatch: %+v", parsed[1])
	}
	if parsed[2].MatchedUser != "charlie" || parsed[2].Confidence != "exact_remark" || parsed[2].Target.Password != "pw3" {
		t.Fatalf("line 2 mismatch: %+v", parsed[2])
	}
	if parsed[3].MatchedUser != "dave" || parsed[3].Target.Port != 1080 {
		t.Fatalf("line 3 mismatch: %+v", parsed[3])
	}
	if parsed[4].Error == "" {
		t.Fatalf("expected parse error for badline")
	}
}

func TestRealityPoolLocalProbeAndSSRF(t *testing.T) {
	// Start a local TLS 1.3 h2 test server to verify probing logic with AllowLoopback=true.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{"h2"},
	})
	if err != nil {
		t.Fatalf("tls listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.(*tls.Conn).Handshake()
			_ = c.Close()
		}
	}()

	// Default SSRF blocks loopback.
	blocked := ProbeDomainsLocal(context.Background(), []string{ln.Addr().String(), "169.254.169.254:443"}, 4, time.Second)
	for _, r := range blocked {
		if !strings.Contains(r.Error, agenthub.ErrSSRFBlocked.Error()) && !errors.Is(agenthub.ErrSSRFBlocked, errors.New(r.Error)) {
			t.Fatalf("expected SSRF block for %s, got %+v", r.Domain, r)
		}
	}

	// With AllowLoopback test option, local TLS 1.3 + h2 succeeds.
	okRes := ProbeDomainsLocal(context.Background(), []string{ln.Addr().String()}, 4, 2*time.Second, agenthub.SSRFOptions{AllowLoopback: true})
	if okRes[0].Error != "" || !okRes[0].TLS13 || !okRes[0].H2 {
		t.Fatalf("expected TLS1.3+h2 probe success, got %+v", okRes[0])
	}

	// Verify SQLRealityDomainStore schema compatibility.
	db, _ := sql.Open("sqlite", ":memory:")
	db.SetMaxOpenConns(1)
	defer db.Close()
	_, _ = db.Exec(`CREATE TABLE reality_domains (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		domain TEXT NOT NULL UNIQUE,
		region_hint TEXT NOT NULL DEFAULT '',
		category TEXT NOT NULL DEFAULT 'general',
		last_latency_ms INTEGER NOT NULL DEFAULT -1,
		last_tls_ok INTEGER NOT NULL DEFAULT 0,
		last_checked_at DATETIME,
		checked_by_srv INTEGER,
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);`)
	store := NewSQLRealityDomainStore(db)
	rec := &RealityDomainRecord{Domain: "www.cloudflare.com", RegionHint: "global", Enabled: true}
	if err := store.CreateRealityDomain(context.Background(), rec); err != nil {
		t.Fatalf("create reality domain: %v", err)
	}
	if err := store.UpdateProbeResult(context.Background(), "www.cloudflare.com", 18, true, nil, time.Now()); err != nil {
		t.Fatalf("update probe: %v", err)
	}
	list, err := store.ListRealityDomains(context.Background())
	if err != nil || len(list) != 1 || list[0].LastLatencyMs != 18 || !list[0].LastTLSOK {
		t.Fatalf("unexpected reality list: %+v err=%v", list, err)
	}
}
