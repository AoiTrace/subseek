package forward

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/auth"
	_ "modernc.org/sqlite"
)

type testEncryptor struct {
	key [32]byte
}

func newTestEncryptor() *testEncryptor {
	sum := sha256.Sum256([]byte("subseek-forward-test-key"))
	return &testEncryptor{key: sum}
}

func (e *testEncryptor) Encrypt(plaintext string) (string, error) {
	block, err := aes.NewCipher(e.key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return "enc:v1:" + base64.StdEncoding.EncodeToString(ct), nil
}

func (e *testEncryptor) Decrypt(ciphertext string) (string, error) {
	if !strings.HasPrefix(ciphertext, "enc:v1:") {
		return "", errors.New("missing enc prefix")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, "enc:v1:"))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(e.key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("ciphertext too short")
	}
	pt, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

type dispatchedCall struct {
	ServerID int64
	MsgType  string
	Payload  any
}

type mockDispatcher struct {
	mu      sync.Mutex
	calls   []dispatchedCall
	onReqFn func(ctx context.Context, serverID int64, msgType string, payload any) (json.RawMessage, error)
}

func (m *mockDispatcher) DispatchCommand(_ context.Context, serverID int64, msgType string, payload any) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, dispatchedCall{ServerID: serverID, MsgType: msgType, Payload: payload})
	return "msg-ok", nil
}

func (m *mockDispatcher) RequestCommand(ctx context.Context, serverID int64, msgType string, payload any, _ time.Duration) (json.RawMessage, error) {
	m.mu.Lock()
	m.calls = append(m.calls, dispatchedCall{ServerID: serverID, MsgType: msgType, Payload: payload})
	fn := m.onReqFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, serverID, msgType, payload)
	}
	if msgType == MsgForwardSync {
		return json.RawMessage(`{"ok":true}`), nil
	}
	return nil, errors.New("no mock handler")
}

func (m *mockDispatcher) snapshotCalls() []dispatchedCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]dispatchedCall, len(m.calls))
	copy(out, m.calls)
	return out
}

type mockLedger struct {
	mu      sync.Mutex
	entries []ForwardLedgerEntry
}

func (l *mockLedger) RecordForwardTraffic(_ context.Context, entry ForwardLedgerEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, entry)
	return nil
}

type mockResolver struct {
	records map[string][]string
}

func (r mockResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	if ips, ok := r.records[host]; ok {
		return ips, nil
	}
	return nil, errors.New("host not found")
}

type mockUserRepo struct {
	users map[string]auth.User
}

func (m mockUserRepo) GetUser(_ context.Context, username string) (auth.User, error) {
	if u, ok := m.users[username]; ok {
		return u, nil
	}
	return auth.User{}, errors.New("not found")
}

func setupTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "forward_test.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	ddl := `
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;
PRAGMA foreign_keys=ON;

CREATE TABLE users (username TEXT PRIMARY KEY, role TEXT NOT NULL DEFAULT 'user');
CREATE TABLE servers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    host TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'full',
    status TEXT NOT NULL DEFAULT 'online',
    region TEXT NOT NULL DEFAULT '',
    sort_order INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE xray_inbounds (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id INTEGER NOT NULL,
    tag TEXT NOT NULL,
    remark TEXT NOT NULL DEFAULT '',
    protocol TEXT NOT NULL,
    listen TEXT NOT NULL DEFAULT '0.0.0.0',
    port INTEGER NOT NULL,
    port_range TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    speed_limit_mbps REAL NOT NULL DEFAULT 0,
    allow_self_forward INTEGER NOT NULL DEFAULT 0,
    max_forward_rules INTEGER NOT NULL DEFAULT 0,
    forward_multiplier REAL NOT NULL DEFAULT 1.0
);
CREATE TABLE user_packages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL,
    package_id INTEGER NOT NULL,
    label TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,
    traffic_used_up INTEGER NOT NULL DEFAULT 0,
    traffic_used_down INTEGER NOT NULL DEFAULT 0,
    traffic_billed INTEGER NOT NULL DEFAULT 0,
    speed_override_mbps REAL NOT NULL DEFAULT -1,
    expires_at DATETIME,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO users (username, role) VALUES ('admin', 'admin'), ('alice', 'user'), ('bob', 'user');
INSERT INTO servers (id, name, host, role, status, region) VALUES
    (1, 'HK-Entry', '1.1.1.10', 'full', 'online', 'HK'),
    (2, 'JP-Relay', '1.1.1.20', 'full', 'online', 'JP'),
    (3, 'SG-Lite',  '1.1.1.30', 'lite_landing', 'online', 'SG');
INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, port_range, enabled) VALUES
    (10, 2, 'vless-jp', 'JP VLESS', 'vless', 443, '44400-44410', 1),
    (11, 3, 'bad-lite', 'Lite Invalid', 'vless', 8443, '', 1);
INSERT INTO packages (id, name, traffic_limit_bytes, speed_limit_mbps, allow_self_forward, max_forward_rules, forward_multiplier) VALUES
    (1, 'Pro-Forward', 10000, 100, 1, 2, 2.5),
    (2, 'Basic-NoFwd', 5000,  50,  0, 0, 1.0);
INSERT INTO user_packages (id, username, package_id, label, status, traffic_limit_bytes, expires_at) VALUES
    (101, 'alice', 1, 'Alice Pro',   'active', 10000, '2099-01-01 00:00:00'),
    (102, 'bob',   1, 'Bob Pro',     'active', 10000, '2099-01-01 00:00:00'),
    (103, 'alice', 2, 'Alice Basic', 'active', 5000,  '2099-01-01 00:00:00');
`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatalf("seed ddl: %v", err)
	}
	if err := EnsureSchema(context.Background(), db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	// Idempotency check
	if err := EnsureSchema(context.Background(), db); err != nil {
		t.Fatalf("EnsureSchema idempotent: %v", err)
	}
	return db
}

func TestValidateCanvasTopology_CycleAndConstraints(t *testing.T) {
	servers := map[int64]ServerMeta{
		1: {ID: 1, Name: "HK-Entry", Host: "1.1.1.10", Role: RoleFull},
		2: {ID: 2, Name: "JP-Relay", Host: "1.1.1.20", Role: RoleFull},
		3: {ID: 3, Name: "SG-Lite", Host: "1.1.1.30", Role: RoleLiteLanding},
	}
	inbounds := map[int64]InboundMeta{
		10: {ID: 10, ServerID: 2, Tag: "vless-jp", Port: 443, PortRange: "44400-44410", Enabled: true},
		11: {ID: 11, ServerID: 3, Tag: "bad-lite", Port: 8443, Enabled: true},
	}
	tc := TopologyContext{
		ChainID: "test-c",
		Servers: servers,
		Inbounds: inbounds,
		ExistingPorts: map[int64][]OccupiedPortRange{
			2: {{Start: 44400, End: 44410, Protocol: ProtoBoth, Source: "inbound:vless-jp"}},
		},
	}

	// 1. Cycle detection: n2 -> n3 -> n2
	cycReport := ValidateCanvasTopology([]CanvasNode{
		{ID: "n1", Type: NodeEntryServer, ServerID: 1},
		{ID: "n2", Type: NodeRelayServer, ServerID: 2},
		{ID: "n3", Type: NodeRelayServer, ServerID: 2},
		{ID: "n4", Type: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443},
	}, []CanvasEdge{
		{ID: "e1", Source: "n1", Target: "n2", Protocol: ProtoTCP, ListenPort: 20000, TargetPort: 20001},
		{ID: "e2", Source: "n2", Target: "n3", Protocol: ProtoTCP, ListenPort: 20001, TargetPort: 20002},
		{ID: "e3", Source: "n3", Target: "n2", Protocol: ProtoTCP, ListenPort: 20002, TargetPort: 20001},
		{ID: "e4", Source: "n3", Target: "n4", Protocol: ProtoTCP, ListenPort: 20003, TargetPort: 443},
	}, tc)
	if cycReport.Valid || len(cycReport.CyclePath) < 3 {
		t.Fatalf("expected cycle error with cycle path, got valid=%v path=%v errs=%v", cycReport.Valid, cycReport.CyclePath, cycReport.Errors)
	}

	// 2. Port range length mismatch + xray_inbounds conflict + lite_landing reverse tunnel missing + isolated node
	badReport := ValidateCanvasTopology([]CanvasNode{
		{ID: "entry", Type: NodeEntryServer, ServerID: 1},
		{ID: "relay", Type: NodeRelayServer, ServerID: 2},
		{ID: "lite", Type: NodeLiteLanding, ServerID: 3},
		{ID: "bad-inb", Type: NodeXrayInbound, ServerID: 3, InboundID: 11},
		{ID: "orphan", Type: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 80},
	}, []CanvasEdge{
		{ID: "e1", Source: "entry", Target: "relay", Protocol: ProtoBoth, ListenPort: 20000, PortEnd: 20050, TargetPort: 30000, TargetPortEnd: 30040},
		{ID: "e2", Source: "relay", Target: "lite", Protocol: ProtoTCP, ListenPort: 44405, TargetPort: 1080, UseReverseTunnel: false},
	}, tc)
	if badReport.Valid {
		t.Fatalf("expected invalid topology")
	}
	codes := map[string]bool{}
	for _, e := range badReport.Errors {
		codes[e.Code] = true
	}
	for _, want := range []string{"PORT_RANGE_LENGTH_MISMATCH", "PORT_CONFLICT_EXISTING", "REVERSE_TUNNEL_REQUIRED", "LITE_LANDING_INBOUND_FORBIDDEN", "ISOLATED_NODE"} {
		if !codes[want] {
			t.Errorf("expected error code %s, got codes=%v", want, codes)
		}
	}

	// 3. Valid multi-hop with proxy_v2 + UDP -> auto-enables accept_proxy_protocol & uoa_enabled
	okReport := ValidateCanvasTopology([]CanvasNode{
		{ID: "entry", Type: NodeEntryServer, ServerID: 1},
		{ID: "relay", Type: NodeRelayServer, ServerID: 2},
		{ID: "lite", Type: NodeLiteLanding, ServerID: 3},
	}, []CanvasEdge{
		{ID: "e1", Source: "entry", Target: "relay", Protocol: ProtoBoth, ListenPort: 20000, PortEnd: 20050, TargetPort: 30000, TargetPortEnd: 30050, RealIPMode: RealIPProxyV2},
		{ID: "e2", Source: "relay", Target: "lite", Protocol: ProtoBoth, ListenPort: 30000, PortEnd: 30050, TargetPort: 1080, UseReverseTunnel: true},
	}, tc)
	if !okReport.Valid {
		t.Fatalf("expected valid topology, got errors: %+v", okReport.Errors)
	}
	if len(okReport.CompiledHops) != 2 {
		t.Fatalf("expected 2 compiled hops, got %d", len(okReport.CompiledHops))
	}
	if !okReport.CompiledHops[1].AcceptProxyProtocol {
		t.Errorf("expected hop 1 accept_proxy_protocol auto-enabled from upstream proxy_v2")
	}
	if !okReport.CompiledHops[0].UOAEnabled || !okReport.CompiledHops[1].UOAEnabled {
		t.Errorf("expected uoa_enabled auto-enabled on cross-hop UDP chain")
	}
}

func TestCompileSync_TunnelEncryptionAndClassicMode(t *testing.T) {
	db := setupTestDB(t)
	disp := &mockDispatcher{}
	enc := newTestEncryptor()
	svc, err := NewService(Deps{DB: db, Encryptor: enc, Dispatcher: disp})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	chain, report, err := svc.CreateChain(context.Background(), ChainUpsertRequest{
		Name:                 "HK-JP-SG-Classic",
		Mode:                 ModeClassic,
		EnginePreference:     EngineNFTables,
		RealIPMode:           RealIPProxyV2,
		StickyIP:             true,
		AllowUserSelfForward: true,
		AutoSync:             true,
		Classic: &ClassicForwardSpec{
			EntryServerID:    1,
			RelayServerIDs:   []int64{2},
			TargetType:       NodeLiteLanding,
			TargetServerID:   3,
			ListenPort:       21000,
			PortEnd:          21002,
			TargetPort:       1080,
			Protocol:         ProtoBoth,
			UseReverseTunnel: true,
		},
	})
	if err != nil {
		t.Fatalf("CreateChain: %v report=%+v", err, report)
	}
	if chain.Status != StatusSynced {
		t.Fatalf("expected synced status, got %s", chain.Status)
	}

	// Verify DB never stores raw tunnel token plaintext.
	var hash, encTok, prefix string
	if err := db.QueryRow(`SELECT token_hash, token_enc, token_prefix FROM forward_tunnels WHERE chain_id = ?`, chain.ID).Scan(&hash, &encTok, &prefix); err != nil {
		t.Fatalf("query tunnel: %v", err)
	}
	if len(hash) != 64 || len(prefix) != 8 || !strings.HasPrefix(encTok, "enc:v1:") {
		t.Fatalf("unexpected stored tunnel credentials hash=%q prefix=%q enc=%q", hash, prefix, encTok)
	}
	rawTok, err := enc.Decrypt(encTok)
	if err != nil || len(rawTok) != 64 {
		t.Fatalf("decrypt tunnel token failed: %v", err)
	}
	sum := sha256.Sum256([]byte(rawTok))
	if hex.EncodeToString(sum[:]) != hash {
		t.Fatalf("tunnel token hash mismatch")
	}

	// Verify dispatched forward.sync & tunnel.sync payloads.
	var sawEntryFwd, sawRelayTunnelSrv, sawLiteTunnelCli bool
	for _, c := range disp.snapshotCalls() {
		switch c.MsgType {
		case MsgForwardSync:
			if c.ServerID == 1 {
				p := c.Payload.(AgentForwardSyncPayload)
				if p.PreferredEngine == EngineNFTables && len(p.Rules) == 1 && p.Rules[0].RealIPMode == RealIPProxyV2 && p.Rules[0].StickyIP {
					sawEntryFwd = true
				}
			}
		case MsgTunnelSync:
			p := c.Payload.(AgentTunnelSyncPayload)
			if c.ServerID == 2 && len(p.Servers) == 1 && p.Servers[0].TokenHash == hash {
				sawRelayTunnelSrv = true
			}
			if c.ServerID == 3 && len(p.Clients) == 1 && p.Clients[0].Token == rawTok && p.Clients[0].EnableSocks5Exit {
				sawLiteTunnelCli = true
			}
		}
	}
	if !sawEntryFwd || !sawRelayTunnelSrv || !sawLiteTunnelCli {
		t.Fatalf("missing expected sync payloads: entryFwd=%v relayTunSrv=%v liteTunCli=%v", sawEntryFwd, sawRelayTunnelSrv, sawLiteTunnelCli)
	}
}

func TestProbeAndIperf3Orchestration(t *testing.T) {
	db := setupTestDB(t)
	var observedToken string
	disp := &mockDispatcher{
		onReqFn: func(_ context.Context, serverID int64, msgType string, payload any) (json.RawMessage, error) {
			switch msgType {
			case MsgForwardHopProbe:
				req := payload.(HopProbeRequest)
				res := HopProbeResponse{TaskID: req.TaskID}
				for _, tgt := range req.Targets {
					res.Results = append(res.Results, HopProbeResult{
						HopID: tgt.HopID, Host: tgt.Host, Port: tgt.Port, OK: true,
						MinMs: 11.2, AvgMs: 12.5, P50Ms: 12.1, P95Ms: 14.0, JitterMs: 0.8, LossPct: 0,
					})
				}
				return json.Marshal(res)
			case MsgForwardIperf3:
				req := payload.(Iperf3Request)
				if req.Action == "start_server" {
					if serverID != 2 {
						return nil, errors.New("expected start_server on downstream server 2")
					}
					observedToken = req.Token
					return json.Marshal(Iperf3Result{TaskID: req.TaskID, OK: true, ListenPort: 45123, Engine: "builtin-tcp"})
				}
				if req.Action == "run_client" {
					if serverID != 1 || req.TargetPort != 45123 || req.Token != observedToken {
						return nil, errors.New("iperf3 client mismatch")
					}
					return json.Marshal(Iperf3Result{
						TaskID: req.TaskID, OK: true, Engine: "builtin-tcp",
						MbpsUp: 912.4, MbpsDown: 0, Bytes: 570250000, Retransmits: 2, RTTMs: 12.3,
					})
				}
			}
			return nil, errors.New("unexpected msgType")
		},
	}

	svc, _ := NewService(Deps{DB: db, Encryptor: newTestEncryptor(), Dispatcher: disp})
	chain, _, err := svc.CreateChain(context.Background(), ChainUpsertRequest{
		Name: "HK-JP-Test",
		Mode: ModeClassic,
		Classic: &ClassicForwardSpec{
			EntryServerID: 1, TargetType: NodeXrayInbound, TargetServerID: 2, TargetInboundID: 10,
			ListenPort: 22000, TargetPort: 443, Protocol: ProtoTCP,
		},
	})
	if err != nil {
		t.Fatalf("CreateChain: %v", err)
	}

	probeRep, err := svc.ProbeChain(context.Background(), chain.ID, ChainProbeRequest{Samples: 4, TimeoutMs: 1500})
	if err != nil || len(probeRep.Results) != 1 || probeRep.Results[0].P95Ms != 14.0 {
		t.Fatalf("ProbeChain failed: err=%v rep=%+v", err, probeRep)
	}

	ipfRep, err := svc.RunChainIperf3(context.Background(), chain.ID, ChainIperf3Request{DurationSec: 5, Streams: 4})
	if err != nil || len(ipfRep.Results) != 1 || !ipfRep.Results[0].OK || ipfRep.Results[0].MbpsUp != 912.4 {
		t.Fatalf("RunChainIperf3 failed: err=%v rep=%+v", err, ipfRep)
	}

	history, err := svc.ListLinkTests(context.Background(), chain.ID, 10)
	if err != nil || len(history) != 2 {
		t.Fatalf("expected 2 persisted link tests, got err=%v len=%d", err, len(history))
	}
}

func TestDNSBindVerifyAndSync(t *testing.T) {
	db := setupTestDB(t)
	var cfAuth, cfPath string
	var whSig string
	var whBody []byte
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfAuth = r.Header.Get("Authorization")
		cfPath = r.URL.Path
		_, _ = w.Write([]byte(`{"success":true,"result":{"id":"cf-rec-123"}}`))
	}))
	defer cfSrv.Close()

	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		whSig = r.Header.Get("X-Subseek-Signature")
		whBody, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"record_id":"wh-rec-456"}`))
	}))
	defer whSrv.Close()

	enc := newTestEncryptor()
	resolver := mockResolver{records: map[string][]string{"hk.example.com": {"1.1.1.10"}}}
	svc, _ := NewService(Deps{
		DB: db, Encryptor: enc, Resolver: resolver,
		CloudflareAPIBase: cfSrv.URL, AllowPrivateTargets: true,
	})
	chain, _, err := svc.CreateChain(context.Background(), ChainUpsertRequest{
		Name: "DNS-Chain", Mode: ModeClassic,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 23000, Protocol: ProtoTCP},
	})
	if err != nil {
		t.Fatalf("CreateChain: %v", err)
	}

	// Cloudflare bind & sync
	bound, err := svc.BindChainDNS(context.Background(), chain.ID, DNSBindRequest{
		EntryDomain: "hk.example.com", DNSProvider: DNSProviderCloudflare,
		APIToken: "super-secret-cf-token", ZoneID: "zone-abc",
	})
	if err != nil || !bound.DNSConfigured {
		t.Fatalf("BindChainDNS cf failed: %v", err)
	}
	// Secret must NOT leak via JSON marshal.
	bJSON, _ := json.Marshal(bound)
	if strings.Contains(string(bJSON), "super-secret-cf-token") {
		t.Fatalf("secret leaked in JSON response: %s", string(bJSON))
	}
	synced, err := svc.SyncChainDNS(context.Background(), chain.ID)
	if err != nil || synced.DNSRecordID != "cf-rec-123" || cfAuth != "Bearer super-secret-cf-token" || !strings.Contains(cfPath, "/zones/zone-abc/dns_records") {
		t.Fatalf("SyncChainDNS cf failed: err=%v rec=%q auth=%q path=%q", err, synced.DNSRecordID, cfAuth, cfPath)
	}

	ver, err := svc.VerifyChainDNS(context.Background(), chain.ID)
	if err != nil || !ver.Matched {
		t.Fatalf("VerifyChainDNS failed: err=%v ver=%+v", err, ver)
	}

	// Webhook HMAC check
	if _, err := svc.BindChainDNS(context.Background(), chain.ID, DNSBindRequest{
		EntryDomain: "hk.example.com", DNSProvider: DNSProviderWebhook,
		WebhookURL: whSrv.URL, WebhookSecret: "wh-secret",
	}); err != nil {
		t.Fatalf("BindChainDNS webhook: %v", err)
	}
	if _, err := svc.SyncChainDNS(context.Background(), chain.ID); err != nil {
		t.Fatalf("SyncChainDNS webhook: %v", err)
	}
	mac := hmac.New(sha256.New, []byte("wh-secret"))
	mac.Write(whBody)
	if whSig != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("webhook signature mismatch")
	}
}

func TestUserSelfForward_QuotaIDORSSRFAndBillingCutoff(t *testing.T) {
	db := setupTestDB(t)
	disp := &mockDispatcher{}
	led := &mockLedger{}
	resolver := mockResolver{records: map[string][]string{
		"good.example.com": {"93.184.216.34"},
		"evil.example.com": {"10.0.0.5"},
	}}
	svc, err := NewService(Deps{
		DB: db, Encryptor: newTestEncryptor(), Dispatcher: disp, Ledger: led,
		Resolver: resolver, BlockedLocalPorts: []int{8080},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	authChain, _, err := svc.CreateChain(context.Background(), ChainUpsertRequest{
		Name: "Public-Entry", Mode: ModeClassic, AllowUserSelfForward: true,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 24000, Protocol: ProtoBoth},
	})
	if err != nil {
		t.Fatalf("CreateChain auth: %v", err)
	}
	privateChain, _, err := svc.CreateChain(context.Background(), ChainUpsertRequest{
		Name: "Admin-Only", Mode: ModeClassic, AllowUserSelfForward: false,
		Classic: &ClassicForwardSpec{EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 24001, Protocol: ProtoBoth},
	})
	if err != nil {
		t.Fatalf("CreateChain private: %v", err)
	}

	// SSRF checks: must block loopback, RFC1918, metadata, multicast, IPv6 loopback, mapped IPv4, DNS rebinding to private, and blocked local port.
	ssrfTargets := []struct {
		host string
		port int
	}{
		{"127.0.0.1", 443},
		{"10.0.0.1", 443},
		{"172.16.5.4", 443},
		{"192.168.1.10", 443},
		{"169.254.169.254", 80},
		{"224.0.0.1", 443},
		{"::1", 443},
		{"::ffff:127.0.0.1", 443},
		{"localhost", 443},
		{"metadata.google.internal", 80},
		{"evil.example.com", 443},
		{"93.184.216.34", 8080},
	}
	for _, tc := range ssrfTargets {
		if _, err := svc.CreateUserRule(context.Background(), "alice", UserRuleUpsertRequest{
			ChainID: authChain.ID, UserPackageID: 101, TargetHost: tc.host, TargetPort: tc.port, Protocol: ProtoTCP,
		}); !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("expected ErrSSRFBlocked for %s:%d, got %v", tc.host, tc.port, err)
		}
	}

	// Unauthorized chain & disallowed package must be rejected.
	if _, err := svc.CreateUserRule(context.Background(), "alice", UserRuleUpsertRequest{
		ChainID: privateChain.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for unauthorized chain, got %v", err)
	}
	if _, err := svc.CreateUserRule(context.Background(), "alice", UserRuleUpsertRequest{
		ChainID: authChain.ID, UserPackageID: 103, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: ProtoTCP,
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for package with allow_self_forward=0, got %v", err)
	}

	// Create 2 valid rules (max_forward_rules=2); 3rd must fail with ErrQuotaExceeded.
	r1, err := svc.CreateUserRule(context.Background(), "alice", UserRuleUpsertRequest{
		ChainID: authChain.ID, UserPackageID: 101, TargetHost: "good.example.com", TargetPort: 443, Protocol: ProtoBoth, Remark: "rule1",
	})
	if err != nil {
		t.Fatalf("CreateUserRule 1: %v", err)
	}
	if r1.SpeedLimitBps != 12500000 { // 100 Mbps
		t.Fatalf("expected speed_limit_bps=12500000, got %d", r1.SpeedLimitBps)
	}
	if _, err := svc.CreateUserRule(context.Background(), "alice", UserRuleUpsertRequest{
		ChainID: authChain.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 8443, Protocol: ProtoTCP,
	}); err != nil {
		t.Fatalf("CreateUserRule 2: %v", err)
	}
	if _, err := svc.CreateUserRule(context.Background(), "alice", UserRuleUpsertRequest{
		ChainID: authChain.ID, UserPackageID: 101, TargetHost: "93.184.216.34", TargetPort: 9443, Protocol: ProtoTCP,
	}); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded on 3rd rule, got %v", err)
	}

	// IDOR check via HTTP RegisterRoutes.
	tokens := auth.NewTokenStore(time.Hour)
	aliceTok, _, _ := tokens.Issue("alice")
	bobTok, _, _ := tokens.Issue("bob")
	adminTok, _, _ := tokens.Issue("admin")
	mux := http.NewServeMux()
	RegisterRoutes(mux, tokens, mockUserRepo{users: map[string]auth.User{
		"admin": {Username: "admin", Role: "admin", IsActive: true},
		"alice": {Username: "alice", Role: "user", IsActive: true},
		"bob":   {Username: "bob", Role: "user", IsActive: true},
	}}, svc)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	doReq := func(method, path, tok string, body any) *http.Response {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		req.Header.Set(auth.AuthHeader, tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("http %s %s: %v", method, path, err)
		}
		return resp
	}

	// Non-admin blocked from admin endpoints.
	if resp := doReq(http.MethodGet, "/api/admin/forward/chains", aliceTok, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for alice on admin endpoint, got %d", resp.StatusCode)
	}
	if resp := doReq(http.MethodGet, "/api/admin/forward/chains", adminTok, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for admin, got %d", resp.StatusCode)
	}
	// Bob blocked from modifying or deleting Alice's rule (IDOR).
	if resp := doReq(http.MethodPut, "/api/user/forward/rules/"+r1.ID, bobTok, map[string]any{"target_host": "93.184.216.34", "target_port": 443}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 IDOR PUT, got %d", resp.StatusCode)
	}
	if resp := doReq(http.MethodDelete, "/api/user/forward/rules/"+r1.ID, bobTok, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 IDOR DELETE, got %d", resp.StatusCode)
	}
	// Alice can read her quota.
	qResp := doReq(http.MethodGet, "/api/user/forward/quota", aliceTok, nil)
	if qResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 quota, got %d", qResp.StatusCode)
	}
	var quotaBody UserQuotaResponse
	_ = json.NewDecoder(qResp.Body).Decode(&quotaBody)
	if len(quotaBody.AuthorizedChains) != 1 || quotaBody.AuthorizedChains[0].ID != authChain.ID {
		t.Fatalf("unexpected authorized chains: %+v", quotaBody.AuthorizedChains)
	}

	// Traffic attribution with 2.5x forward_multiplier and exhaustion auto-disable + async re-sync!
	// Package 101 limit = 10000 bytes. Sending 2000 up + 2500 down = 4500 * 2.5 = 11250 billed >= 10000 -> exhausted!
	beforeResync := len(disp.snapshotCalls())
	rep, err := svc.IngestForwardDeltas(context.Background(), 1, []ForwardDelta{
		{
			RuleID:        r1.ID,
			ChainID:       authChain.ID,
			HopIndex:      0,
			UserPackageID: 101,
			UpBytes:       2000,
			DownBytes:     2500,
			ActiveConns:   3,
			ClientIPs:     []string{"93.184.216.100"},
		},
	})
	if err != nil {
		t.Fatalf("IngestForwardDeltas: %v", err)
	}
	if rep.DisabledRules != 2 || len(rep.ResyncedSrvs) != 1 || rep.ResyncedSrvs[0] != 1 {
		t.Fatalf("expected 2 disabled rules & server 1 resynced, got %+v", rep)
	}

	// Verify ledger recorded billed=11250 with hop attribution.
	led.mu.Lock()
	if len(led.entries) != 1 || led.entries[0].BilledBytes != 11250 || led.entries[0].OwnerUsername != "alice" || led.entries[0].ForwardChainID != authChain.ID {
		t.Fatalf("unexpected ledger entry: %+v", led.entries)
	}
	led.mu.Unlock()

	// Verify user_packages transitioned to exhausted and billed=11250.
	var status string
	var billed int64
	if err := db.QueryRow(`SELECT status, traffic_billed FROM user_packages WHERE id = 101`).Scan(&status, &billed); err != nil {
		t.Fatalf("query user_package: %v", err)
	}
	if status != "exhausted" || billed != 11250 {
		t.Fatalf("expected exhausted & 11250, got status=%s billed=%d", status, billed)
	}

	// Wait for async resync forward.sync to server 1 and verify Alice's disabled rules are excluded.
	waitUntil(t, 2*time.Second, func() bool {
		calls := disp.snapshotCalls()
		for i := len(calls) - 1; i >= beforeResync; i-- {
			if calls[i].ServerID == 1 && calls[i].MsgType == MsgForwardSync {
				return true
			}
		}
		return false
	}, "expected async resync forward.sync for server 1")
	calls := disp.snapshotCalls()
	var lastFwd AgentForwardSyncPayload
	found := false
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].ServerID == 1 && calls[i].MsgType == MsgForwardSync {
			lastFwd = calls[i].Payload.(AgentForwardSyncPayload)
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected resync forward.sync for server 1")
	}
	for _, rr := range lastFwd.Rules {
		if rr.UserPackageID == 101 {
			t.Fatalf("disabled rule %s should not be present in resync payload", rr.ID)
		}
	}
}

func TestDeleteAndDisableChain_SendsEmptyTunnelSync(t *testing.T) {
	db := setupTestDB(t)
	disp := &mockDispatcher{}
	enc := newTestEncryptor()
	svc, err := NewService(Deps{DB: db, Encryptor: enc, Dispatcher: disp})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	disabled := false
	req := ChainUpsertRequest{
		Name:     "Tunnel-Teardown-Chain",
		Mode:     ModeClassic,
		AutoSync: true,
		Classic: &ClassicForwardSpec{
			EntryServerID:    1,
			TargetType:       NodeLiteLanding,
			TargetServerID:   3,
			ListenPort:       26000,
			TargetPort:       1080,
			Protocol:         ProtoBoth,
			UseReverseTunnel: true,
		},
	}
	chain, _, err := svc.CreateChain(context.Background(), req)
	if err != nil {
		t.Fatalf("CreateChain: %v", err)
	}

	// Verify initial active tunnel.sync was sent to entry (1) and lite_landing (3).
	var initEntry, initLite bool
	for _, c := range disp.snapshotCalls() {
		if c.MsgType != MsgTunnelSync {
			continue
		}
		p := c.Payload.(AgentTunnelSyncPayload)
		if c.ServerID == 1 && len(p.Servers) == 1 {
			initEntry = true
		}
		if c.ServerID == 3 && len(p.Clients) == 1 {
			initLite = true
		}
	}
	if !initEntry || !initLite {
		t.Fatalf("expected active tunnel.sync on create: entry=%v lite=%v", initEntry, initLite)
	}

	// 1. Disabling the chain must push empty tunnel.sync to both servers.
	disp.mu.Lock()
	disp.calls = nil
	disp.mu.Unlock()

	disableReq := req
	disableReq.Enabled = &disabled
	if _, _, err := svc.UpdateChain(context.Background(), chain.ID, disableReq); err != nil {
		t.Fatalf("UpdateChain disable: %v", err)
	}
	var disEntryEmpty, disLiteEmpty bool
	for _, c := range disp.snapshotCalls() {
		if c.MsgType != MsgTunnelSync {
			continue
		}
		p := c.Payload.(AgentTunnelSyncPayload)
		if c.ServerID == 1 && len(p.Servers) == 0 && len(p.Clients) == 0 {
			disEntryEmpty = true
		}
		if c.ServerID == 3 && len(p.Servers) == 0 && len(p.Clients) == 0 {
			disLiteEmpty = true
		}
	}
	if !disEntryEmpty || !disLiteEmpty {
		t.Fatalf("expected empty tunnel.sync on disable: entry=%v lite=%v", disEntryEmpty, disLiteEmpty)
	}

	// 2. Re-enable, then delete the chain: both servers must receive empty tunnel.sync.
	enabled := true
	enableReq := req
	enableReq.Enabled = &enabled
	if _, _, err := svc.UpdateChain(context.Background(), chain.ID, enableReq); err != nil {
		t.Fatalf("UpdateChain re-enable: %v", err)
	}

	disp.mu.Lock()
	disp.calls = nil
	disp.mu.Unlock()

	if err := svc.DeleteChain(context.Background(), chain.ID); err != nil {
		t.Fatalf("DeleteChain: %v", err)
	}
	var delEntryEmpty, delLiteEmpty bool
	for _, c := range disp.snapshotCalls() {
		if c.MsgType != MsgTunnelSync {
			continue
		}
		p := c.Payload.(AgentTunnelSyncPayload)
		if c.ServerID == 1 && len(p.Servers) == 0 && len(p.Clients) == 0 {
			delEntryEmpty = true
		}
		if c.ServerID == 3 && len(p.Servers) == 0 && len(p.Clients) == 0 {
			delLiteEmpty = true
		}
	}
	if !delEntryEmpty || !delLiteEmpty {
		t.Fatalf("expected empty tunnel.sync on delete: entry=%v lite=%v", delEntryEmpty, delLiteEmpty)
	}

	// 3. Subsequent unrelated SyncServer after teardown must NOT spam empty tunnel.sync.
	disp.mu.Lock()
	disp.calls = nil
	disp.mu.Unlock()

	if err := svc.SyncServer(context.Background(), 3); err != nil {
		t.Fatalf("SyncServer after delete: %v", err)
	}
	for _, c := range disp.snapshotCalls() {
		if c.MsgType == MsgTunnelSync {
			t.Fatalf("unexpected spurious tunnel.sync after teardown on server %d", c.ServerID)
		}
	}
}

func TestDNS_CloudflarePathInjectionRejected(t *testing.T) {
	db := setupTestDB(t)
	hits := 0
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"success":true,"result":{"id":"ok-id"}}`))
	}))
	defer cfSrv.Close()

	svc, err := NewService(Deps{
		DB: db, Encryptor: newTestEncryptor(),
		CloudflareAPIBase: cfSrv.URL, AllowPrivateTargets: true,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	chain, _, err := svc.CreateChain(context.Background(), ChainUpsertRequest{
		Name: "CF-Safe-Chain", Mode: ModeClassic,
		Classic: &ClassicForwardSpec{
			EntryServerID: 1, TargetType: NodeExternalTarget, TargetHost: "93.184.216.34",
			TargetPort: 443, ListenPort: 27000, Protocol: ProtoTCP,
		},
	})
	if err != nil {
		t.Fatalf("CreateChain: %v", err)
	}

	badIDs := []string{
		"../accounts",
		"zone/extra",
		"zone?x=1",
		"zone#frag",
		"zone%2f123",
		"bad space",
		strings.Repeat("a", 65),
	}
	for _, bad := range badIDs {
		if _, err := svc.BindChainDNS(context.Background(), chain.ID, DNSBindRequest{
			EntryDomain: "hk.example.com", DNSProvider: DNSProviderCloudflare,
			APIToken: "tok", ZoneID: bad,
		}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("BindChainDNS expected ErrInvalidInput for zone_id %q, got %v", bad, err)
		}
	}

	// Bind valid zone_id, then poison dns_record_id directly in SQLite and verify SyncChainDNS rejects it.
	if _, err := svc.BindChainDNS(context.Background(), chain.ID, DNSBindRequest{
		EntryDomain: "hk.example.com", DNSProvider: DNSProviderCloudflare,
		APIToken: "tok", ZoneID: "valid_zone-01",
	}); err != nil {
		t.Fatalf("BindChainDNS valid: %v", err)
	}
	for _, badRec := range badIDs {
		if _, err := db.Exec(`UPDATE forward_chains SET dns_record_id = ? WHERE id = ?`, badRec, chain.ID); err != nil {
			t.Fatalf("poison dns_record_id: %v", err)
		}
		if _, err := svc.SyncChainDNS(context.Background(), chain.ID); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("SyncChainDNS expected ErrInvalidInput for dns_record_id %q, got %v", badRec, err)
		}
	}
	if hits != 0 {
		t.Fatalf("expected 0 outbound HTTP calls for injected IDs, got %d", hits)
	}
}
