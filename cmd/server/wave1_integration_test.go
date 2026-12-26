package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/forward"
	"github.com/AoiTrace/subseek/internal/handler"
	"github.com/AoiTrace/subseek/internal/ledger"
	"github.com/AoiTrace/subseek/internal/ratelimit"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
	"github.com/gorilla/websocket"
)

func setupWave1TestMaster(t *testing.T, withPhase2 bool) (
	repo *storage.TrafficRepository,
	tokenStore *auth.TokenStore,
	adminTok string,
	rt *SubseekRuntime,
	p2 *Phase2Runtime,
	ts *httptest.Server,
) {
	t.Helper()
	t.Setenv("SUBSEEK_ALLOW_LOOPBACK_AGENT", "1")
	t.Setenv("SUBSEEK_MASTER_URL", "http://127.0.0.1:0")

	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "wave1.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	if err := repo.CreateUser(ctx, "admin", "admin@example.com", "Admin", "hash", "admin", ""); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := repo.CreateUser(ctx, "alice", "alice@example.com", "Alice", "hash", "user", ""); err != nil {
		t.Fatalf("create alice: %v", err)
	}
	if err := repo.CreateUser(ctx, "bob", "bob@example.com", "Bob", "hash", "user", ""); err != nil {
		t.Fatalf("create bob: %v", err)
	}
	tokenStore = auth.NewTokenStore(time.Hour)
	adminTok, _, err = tokenStore.Issue("admin")
	if err != nil {
		t.Fatalf("issue admin token: %v", err)
	}
	userRepo := auth.NewRepositoryAdapter(repo)
	mux := http.NewServeMux()
	allowed := []string{"*"}

	rt, err = wireSubseekServices(ctx, mux, repo, tokenStore, userRepo, allowed)
	if err != nil {
		_ = repo.Close()
		t.Fatalf("wireSubseekServices: %v", err)
	}
	if withPhase2 {
		speedTesterWS := handler.NewSpeedTesterWSHandler(repo)
		p2, err = wirePhase2Services(ctx, mux, repo, tokenStore, userRepo, rt, speedTesterWS, allowed)
		if err != nil {
			rt.Stop()
			_ = repo.Close()
			t.Fatalf("wirePhase2Services: %v", err)
		}
		rt.Phase2 = p2
	}
	ts = httptest.NewServer(withCORS(mux, allowed))
	t.Cleanup(func() {
		ts.Close()
		rt.Stop()
		_ = repo.Close()
	})
	return repo, tokenStore, adminTok, rt, p2, ts
}

func createWave1Server(t *testing.T, ts *httptest.Server, adminTok, name, role string) (agenthub.ServerRecord, string, string) {
	t.Helper()
	st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers", map[string]any{
		"name":      name,
		"host":      "127.0.0.1",
		"role":      role,
		"comm_mode": agenthub.CommWS,
		"xray_mode": agenthub.XrayEmbedded,
	})
	if st != http.StatusCreated {
		t.Fatalf("create server %s status=%d body=%s", name, st, string(raw))
	}
	var resp struct {
		Server     agenthub.ServerRecord `json:"server"`
		AgentToken string                `json:"agent_token"`
		HMACSecret string                `json:"hmac_secret"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal server: %v", err)
	}
	return resp.Server, resp.AgentToken, resp.HMACSecret
}

type mockWSAgent struct {
	conn     *websocket.Conn
	serverID int64
	received chan agenthub.Envelope
	mu       sync.Mutex
	onSync   func(env agenthub.Envelope, payload agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload
	closed   chan struct{}
}

func dialMockWSAgent(t *testing.T, wsBaseURL string, srvID int64, token, secret string) *mockWSAgent {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(wsBaseURL, "http") + "/api/agent/ws"
	hdr := signAgentHTTP(token, secret, http.MethodGet, "/api/agent/ws", nil)
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("WS dial failed (http=%d): %v", code, err)
	}
	m := &mockWSAgent{
		conn:     conn,
		serverID: srvID,
		received: make(chan agenthub.Envelope, 64),
		closed:   make(chan struct{}),
	}
	go func() {
		defer close(m.closed)
		for {
			_, data, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var env agenthub.Envelope
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			if env.Type == agenthub.MsgXrayConfigSync {
				m.mu.Lock()
				fn := m.onSync
				m.mu.Unlock()
				if fn != nil {
					var p agenthub.ConfigSyncPayload
					_ = json.Unmarshal(env.Payload, &p)
					if res := fn(env, p); res != nil {
						raw, _ := json.Marshal(res)
						_ = m.writeJSON(agenthub.Envelope{
							ID:        fmt.Sprintf("reply-%d", time.Now().UnixNano()),
							Type:      agenthub.MsgXrayConfigSyncResult,
							Timestamp: time.Now().UTC().Unix(),
							ServerID:  m.serverID,
							ReplyTo:   env.ID,
							Payload:   raw,
						})
					}
				}
			}
			m.received <- env
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		<-m.closed
	})
	return m
}

func (m *mockWSAgent) writeJSON(v any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conn.WriteJSON(v)
}

func (m *mockWSAgent) setSyncHandler(fn func(env agenthub.Envelope, payload agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload) {
	m.mu.Lock()
	m.onSync = fn
	m.mu.Unlock()
}

func (m *mockWSAgent) waitFor(t *testing.T, wantType string, timeout time.Duration) agenthub.Envelope {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case env := <-m.received:
			if env.Type == wantType {
				return env
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q", wantType)
		}
	}
}

func TestWave1_UnifiedEffectiveInboundCredsAndProtocolContainers(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, _, _ := createWave1Server(t, ts, adminTok, "proto-node", agenthub.RoleFull)

	ssSrvKey, err := xraywizard.GenerateSS2022Key("2022-blake3-aes-128-gcm")
	if err != nil {
		t.Fatal(err)
	}
	wgPrivKey, _, err := xraywizard.GenerateWireGuardKeyPair()
	if err != nil {
		t.Fatal(err)
	}

	mustInbound := func(rec xraywizard.InboundRecord) xraywizard.InboundRecord {
		t.Helper()
		rec.ServerID = srv.ID
		rec.Enabled = true
		if err := rt.InboundStore.CreateInbound(ctx, &rec); err != nil {
			t.Fatalf("create inbound %s: %v", rec.Tag, err)
		}
		return rec
	}

	inbVLESS := mustInbound(xraywizard.InboundRecord{
		Tag: "vless-vis", Protocol: "vless", Transport: "raw", Security: "tls", Listen: "127.0.0.1", Port: 20001,
		SettingsJSON: `{"decryption":"none","clients":[{"id":"preview-id","email":"preview@subseek.local"}]}`,
	})
	inbSS := mustInbound(xraywizard.InboundRecord{
		Tag: "ss2022-in", Protocol: "shadowsocks", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 20002,
		SettingsJSON: `{"method":"2022-blake3-aes-128-gcm","password":"` + ssSrvKey + `","clients":[{"password":"preview","email":"preview@subseek.local"}]}`,
	})
	inbSnell := mustInbound(xraywizard.InboundRecord{
		Tag: "snell-in", Protocol: "snell", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 20003,
		SettingsJSON: `{"users":[{"psk":"preview","version":5,"obfsMode":"tls","obfsHost":"bing.com","v6Mode":"dual"}]}`,
	})
	inbAnyTLS := mustInbound(xraywizard.InboundRecord{
		Tag: "anytls-in", Protocol: "anytls", Transport: "raw", Security: "tls", Listen: "127.0.0.1", Port: 20004,
		SettingsJSON: `{"clients":[{"password":"old"}]}`,
	})
	inbHy2 := mustInbound(xraywizard.InboundRecord{
		Tag: "hy2-in", Protocol: "hysteria", Transport: "hysteria", Security: "tls", Listen: "127.0.0.1", Port: 20005,
		SettingsJSON: `{"clients":[{"auth":"old"}]}`,
	})
	inbWG := mustInbound(xraywizard.InboundRecord{
		Tag: "wg-in", Protocol: "wireguard", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 20006,
		SettingsJSON: `{"secretKey":"` + wgPrivKey + `","address":["10.40.0.1/24"]}`,
	})

	// bind_all_nodes=1 package with explicit exclusion on inbWG (pns.enabled=0).
	pkgAll, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "AllNodes", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.BillingSvc.SetPackageNodes(ctx, pkgAll.ID, []billing.PackageNodeSetting{
		{InboundID: inbWG.ID, Enabled: false, MultiplierOverride: -1, SpeedOverrideMbps: -1},
	}); err != nil {
		t.Fatal(err)
	}

	// Disabled package must NOT be compiled.
	pkgDisabled, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "DisabledPkg", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	upActive, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkgAll.ID, Label: "active"})
	if err != nil {
		t.Fatal(err)
	}
	upDegraded, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "bob", PackageID: pkgAll.ID, Label: "degraded"})
	if err != nil {
		t.Fatal(err)
	}
	degradedSt := billing.StatusDegraded
	if _, err := rt.BillingSvc.UpdateUserPackage(ctx, upDegraded.ID, billing.UpdateUserPackageRequest{Status: &degradedSt}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Hour)
	upExpired, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkgAll.ID, Label: "expired", ExpiresAt: &past})
	if err != nil {
		t.Fatal(err)
	}
	upDisabledPkg, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "bob", PackageID: pkgDisabled.ID, Label: "dis-pkg"})
	if err != nil {
		t.Fatal(err)
	}
	pkgDisabled.Enabled = false
	if _, err := rt.BillingSvc.UpdatePackage(ctx, pkgDisabled); err != nil {
		t.Fatal(err)
	}

	raw, _, err := rt.Compiler.BuildFullServerXrayConfig(ctx, srv.ID)
	if err != nil {
		t.Fatalf("BuildFullServerXrayConfig: %v", err)
	}
	if strings.Contains(string(raw), "preview@subseek.local") {
		t.Fatalf("compiled config leaked preview user: %s", string(raw))
	}
	var doc struct {
		Inbounds []struct {
			Tag      string         `json:"tag"`
			Settings map[string]any `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	byTag := map[string]map[string]any{}
	for _, inb := range doc.Inbounds {
		byTag[inb.Tag] = inb.Settings
	}

	checkEmails := func(tag, key string, wantContains []string, wantAbsent []string) {
		t.Helper()
		s := byTag[tag]
		arr, ok := s[key].([]any)
		if !ok {
			t.Fatalf("inbound %s missing container key %q (settings=%+v)", tag, key, s)
		}
		got := make(map[string]bool)
		for _, item := range arr {
			m := item.(map[string]any)
			if e, ok := m["email"].(string); ok {
				got[e] = true
			}
		}
		for _, w := range wantContains {
			encoded := xraywizard.EncodeRuntimeEmail(tag, w)
			if !got[encoded] {
				t.Fatalf("inbound %s container %s missing %s (got=%v)", tag, key, encoded, got)
			}
		}
		for _, bad := range wantAbsent {
			encoded := xraywizard.EncodeRuntimeEmail(tag, bad)
			if got[encoded] {
				t.Fatalf("inbound %s container %s must NOT contain %s (got=%v)", tag, key, encoded, got)
			}
		}
	}

	allowed := []string{upActive.CredentialEmail, upDegraded.CredentialEmail}
	absent := []string{upExpired.CredentialEmail, upDisabledPkg.CredentialEmail}
	checkEmails(inbVLESS.Tag, "clients", allowed, absent)
	checkEmails(inbSS.Tag, "clients", allowed, absent)
	checkEmails(inbSnell.Tag, "users", allowed, absent)
	checkEmails(inbAnyTLS.Tag, "users", allowed, absent)
	checkEmails(inbHy2.Tag, "users", allowed, absent)
	// inbWG was explicitly excluded via pns.enabled=0!
	checkEmails(inbWG.Tag, "peers", nil, append(allowed, absent...))

	// Check SS2022 client omits method and uses derived 16-byte base64 key.
	ssClients := byTag[inbSS.Tag]["clients"].([]any)
	c0 := ssClients[0].(map[string]any)
	if _, hasMethod := c0["method"]; hasMethod {
		t.Fatalf("SS2022 client must not include method field: %+v", c0)
	}
	if decoded, derr := base64.StdEncoding.DecodeString(c0["password"].(string)); derr != nil || len(decoded) != 16 {
		t.Fatalf("SS2022 client password must be 16-byte base64 key, got %q (err=%v)", c0["password"], derr)
	}

	// Check Snell preserves version=5, obfsMode=tls, obfsHost=bing.com, v6Mode=dual.
	snellUsers := byTag[inbSnell.Tag]["users"].([]any)
	su0 := snellUsers[0].(map[string]any)
	if int(su0["version"].(float64)) != 5 || su0["obfsMode"] != "tls" || su0["obfsHost"] != "bing.com" || su0["v6Mode"] != "dual" {
		t.Fatalf("Snell settings not preserved: %+v", su0)
	}

	// Check Hysteria2 version=2.
	if int(byTag[inbHy2.Tag]["version"].(float64)) != 2 {
		t.Fatalf("Hysteria2 missing version=2: %+v", byTag[inbHy2.Tag])
	}

	// Verify hubBillingPusher uses BuildDeltaAccountJSON for SS2022 & Snell deltas.
	pusher := newHubBillingPusher(repo.DB(), rt.Hub, rt.Compiler).withServerStore(rt.ServerStore)
	var gotSS, gotSnell agenthub.ConfigSyncPayload
	srv2, tok2, sec2 := createWave1Server(t, ts, adminTok, "delta-ws", agenthub.RoleFull)
	inbSS2 := xraywizard.InboundRecord{
		ServerID: srv2.ID, Tag: "ss2022-d", Protocol: "shadowsocks", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 20012,
		SettingsJSON: `{"method":"2022-blake3-aes-128-gcm","password":"` + ssSrvKey + `"}`, Enabled: true,
	}
	inbSnell2 := xraywizard.InboundRecord{
		ServerID: srv2.ID, Tag: "snell-d", Protocol: "snell", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 20013,
		SettingsJSON: `{"users":[{"psk":"p","version":5,"obfsMode":"http","obfsHost":"example.com","v6Mode":"v6only"}]}`, Enabled: true,
	}
	_ = rt.InboundStore.CreateInbound(ctx, &inbSS2)
	_ = rt.InboundStore.CreateInbound(ctx, &inbSnell2)

	agent := dialMockWSAgent(t, ts.URL, srv2.ID, tok2, sec2)
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		if p.Delta != nil && len(p.Delta.UpsertUsers) > 0 {
			switch p.Delta.UpsertUsers[0].Protocol {
			case "shadowsocks":
				gotSS = p
			case "snell":
				gotSnell = p
			}
		}
		return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version}
	})
	deadline := time.Now().Add(3 * time.Second)
	for !rt.Hub.IsServerConnected(srv2.ID) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	cred := billing.UserCredential{
		UserPackageID: upActive.ID, Username: "alice",
		CredentialEmail: upActive.CredentialEmail, CredentialUUID: upActive.CredentialUUID, CredentialSecret: upActive.CredentialSecret,
	}
	_ = pusher.UpsertUserOnServers(ctx, cred, []billing.InboundTarget{{ServerID: srv2.ID, InboundID: inbSS2.ID, InboundTag: inbSS2.Tag, Protocol: "shadowsocks"}})
	_ = pusher.UpsertUserOnServers(ctx, cred, []billing.InboundTarget{{ServerID: srv2.ID, InboundID: inbSnell2.ID, InboundTag: inbSnell2.Tag, Protocol: "snell"}})

	var ssAcct, snellAcct map[string]any
	if gotSS.Delta == nil || len(gotSS.Delta.UpsertUsers) == 0 {
		t.Fatalf("did not receive shadowsocks delta")
	}
	_ = json.Unmarshal(gotSS.Delta.UpsertUsers[0].Account, &ssAcct)
	if _, hasMethod := ssAcct["method"]; hasMethod {
		t.Fatalf("delta SS2022 account must omit method: %+v", ssAcct)
	}
	if dec, derr := base64.StdEncoding.DecodeString(ssAcct["password"].(string)); derr != nil || len(dec) != 16 {
		t.Fatalf("delta SS2022 account must have derived 16-byte key: %+v (err=%v)", ssAcct, derr)
	}
	if gotSnell.Delta == nil || len(gotSnell.Delta.UpsertUsers) == 0 {
		t.Fatalf("did not receive snell delta")
	}
	_ = json.Unmarshal(gotSnell.Delta.UpsertUsers[0].Account, &snellAcct)
	if int(snellAcct["version"].(float64)) != 5 || snellAcct["obfsMode"] != "http" || snellAcct["obfsHost"] != "example.com" || snellAcct["v6Mode"] != "v6only" {
		t.Fatalf("delta Snell account did not preserve fields: %+v", snellAcct)
	}
}

func TestWave1_UserPackageExclusiveExitCompositeEmail(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, _, _ := createWave1Server(t, ts, adminTok, "exit-node", agenthub.RoleFull)

	inb1 := xraywizard.InboundRecord{ServerID: srv.ID, Tag: "inb-a", Protocol: "vless", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 21001, Enabled: true}
	inb2 := xraywizard.InboundRecord{ServerID: srv.ID, Tag: "inb-b", Protocol: "vless", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 21002, Enabled: true}
	_ = rt.InboundStore.CreateInbound(ctx, &inb1)
	_ = rt.InboundStore.CreateInbound(ctx, &inb2)

	pkg, _ := rt.BillingSvc.CreatePackage(ctx, billing.Package{Name: "ExitPkg", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, Enabled: true})
	upA, _ := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, Label: "A"})
	upB, _ := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, Label: "B"})

	upAID := upA.ID
	srvID := srv.ID
	if err := rt.UserExitStore.CreateUserExit(ctx, &xraywizard.UserExitRecord{
		Username: "alice", UserPackageID: &upAID, Name: "OnlyA", ServerID: &srvID,
		ExitType: "socks5", OutboundTag: "exit-only-a", SilentBind: true, Enabled: true,
	}, `{"host":"198.51.100.10","port":1080}`); err != nil {
		t.Fatal(err)
	}

	raw, _, err := rt.Compiler.BuildFullServerXrayConfig(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Routing struct {
			Rules []map[string]any `json:"rules"`
		} `json:"routing"`
	}
	_ = json.Unmarshal(raw, &doc)
	if len(doc.Routing.Rules) != 1 {
		t.Fatalf("expected 1 exit rule, got %+v", doc.Routing.Rules)
	}
	usersRaw, _ := doc.Routing.Rules[0]["user"].([]any)
	got := make(map[string]bool)
	for _, u := range usersRaw {
		got[u.(string)] = true
	}
	want1 := xraywizard.EncodeRuntimeEmail("inb-a", upA.CredentialEmail)
	want2 := xraywizard.EncodeRuntimeEmail("inb-b", upA.CredentialEmail)
	if len(got) != 2 || !got[want1] || !got[want2] {
		t.Fatalf("expected composite emails ONLY for upA (%s, %s), got %+v", want1, want2, got)
	}
	if got[xraywizard.EncodeRuntimeEmail("inb-a", upB.CredentialEmail)] || got[upA.CredentialEmail] {
		t.Fatalf("exit rule leaked upB or bare email: %+v", got)
	}
}

func TestWave1_MonotonicVersionConfirmedACKAndNeedFullSync(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "ack-node", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{ServerID: srv.ID, Tag: "ack-vless", Protocol: "vless", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 22001, Enabled: true}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		syncs    []agenthub.ConfigSyncPayload
		needFull bool
	)
	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		mu.Lock()
		syncs = append(syncs, p)
		nf := needFull && p.Mode == "delta"
		if nf {
			needFull = false
		}
		mu.Unlock()
		if nf {
			return &agenthub.ConfigSyncResultPayload{OK: false, Version: p.Version - 1, NeedFullSync: true, Error: "baseline mismatch"}
		}
		return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	deadline := time.Now().Add(3 * time.Second)
	for !rt.Hub.IsServerConnected(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}

	// 1. Full sync assigns persistent version=1 and SHA-256 config_hash.
	if err := rt.Compiler.SyncServerFullConfig(ctx, srv.ID); err != nil {
		t.Fatalf("SyncServerFullConfig: %v", err)
	}
	srvDB, _ := rt.ServerStore.GetServerByID(ctx, srv.ID)
	mu.Lock()
	syncsCopy := append([]agenthub.ConfigSyncPayload(nil), syncs...)
	mu.Unlock()
	if len(syncsCopy) != 1 || syncsCopy[0].Mode != "full" || syncsCopy[0].Version != 1 || syncsCopy[0].ConfigHash == "" {
		t.Fatalf("unexpected initial full sync: %+v", syncsCopy)
	}
	sum := sha256.Sum256(syncsCopy[0].FullConfig)
	wantHash := hex.EncodeToString(sum[:])
	if syncsCopy[0].ConfigHash != wantHash || srvDB.ConfigVersion != 1 || srvDB.LastConfigHash != wantHash {
		t.Fatalf("hash/version mismatch: payload=%s/%d db=%s/%d want=%s",
			syncsCopy[0].ConfigHash, syncsCopy[0].Version, srvDB.LastConfigHash, srvDB.ConfigVersion, wantHash)
	}

	// Recompiling identical config keeps version=1.
	_, verSame, err := rt.Compiler.BuildFullServerXrayConfig(ctx, srv.ID)
	if err != nil || verSame != 1 {
		t.Fatalf("expected idempotent version=1, got %d err=%v", verSame, err)
	}

	// 2. Delta receives NeedFullSync -> triggers immediate full sync -> credentials_synced=true!
	pkg, _ := rt.BillingSvc.CreatePackage(ctx, billing.Package{Name: "AckPkg", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, Enabled: true})
	mu.Lock()
	needFull = true
	mu.Unlock()
	up1, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, Label: "up1"})
	if err != nil {
		t.Fatal(err)
	}
	up1DB, _ := rt.BillingSvc.GetUserPackage(ctx, up1.ID)
	if !up1DB.CredentialsSynced {
		t.Fatalf("expected credentials_synced=true after NeedFullSync recovery, got false")
	}
	mu.Lock()
	syncs2 := append([]agenthub.ConfigSyncPayload(nil), syncs...)
	mu.Unlock()
	if len(syncs2) < 3 || syncs2[1].Mode != "delta" || syncs2[1].BaseVersion != 1 || syncs2[1].Version != 2 || syncs2[2].Mode != "full" || syncs2[2].Version != 3 {
		t.Fatalf("expected full(1)->delta(1->2)->full(3), got %+v", syncs2)
	}
	latestFullHash := syncs2[2].ConfigHash
	latestFullVer := syncs2[2].Version

	// 3. Offline bind queues command and keeps credentials_synced=false until heartbeat confirms!
	_ = agent.conn.Close()
	<-agent.closed
	offDeadline := time.Now().Add(3 * time.Second)
	for rt.Hub.IsServerConnected(srv.ID) && time.Now().Before(offDeadline) {
		time.Sleep(15 * time.Millisecond)
	}

	up2, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "bob", PackageID: pkg.ID, Label: "up2"})
	if err != nil {
		t.Fatal(err)
	}
	up2DB, _ := rt.BillingSvc.GetUserPackage(ctx, up2.ID)
	if up2DB.CredentialsSynced {
		t.Fatalf("expected offline bind to leave credentials_synced=false")
	}

	// Reconnect and send heartbeat with matching full version/hash -> converges credentials_synced=true!
	agent2 := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	agent2.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	connDeadline := time.Now().Add(3 * time.Second)
	for !rt.Hub.IsServerConnected(srv.ID) && time.Now().Before(connDeadline) {
		time.Sleep(15 * time.Millisecond)
	}
	srvAfterOff, _ := rt.ServerStore.GetServerByID(ctx, srv.ID)
	hbRaw, _ := json.Marshal(agenthub.HeartbeatPayload{
		XrayRunning:   true,
		XrayMode:      agenthub.XrayEmbedded,
		ConfigVersion: srvAfterOff.ConfigVersion,
		ConfigHash:    latestFullHash,
	})
	// Note: hash differs from post-delta empty hash, so first force a full compile to know the exact current hash.
	_, curVer, _ := rt.Compiler.BuildFullServerXrayConfig(ctx, srv.ID)
	srvCur, _ := rt.ServerStore.GetServerByID(ctx, srv.ID)
	_ = latestFullVer
	_ = hbRaw
	hbRaw2, _ := json.Marshal(agenthub.HeartbeatPayload{
		XrayRunning:   true,
		XrayMode:      agenthub.XrayEmbedded,
		ConfigVersion: curVer,
		ConfigHash:    srvCur.LastConfigHash,
	})
	_ = agent2.writeJSON(agenthub.Envelope{
		ID: "hb-conv", Type: agenthub.MsgAgentHeartbeat, Timestamp: time.Now().UTC().Unix(), ServerID: srv.ID, Payload: hbRaw2,
	})
	convDeadline := time.Now().Add(3 * time.Second)
	for {
		u, _ := rt.BillingSvc.GetUserPackage(ctx, up2.ID)
		if u.CredentialsSynced {
			break
		}
		if time.Now().After(convDeadline) {
			t.Fatalf("expected heartbeat confirmation to flip up2.credentials_synced=true")
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Mismatched hash heartbeat triggers self-healing full sync (simulate debounce elapsed).
	rt.Compiler.mu.Lock()
	delete(rt.Compiler.lastSync, srv.ID)
	rt.Compiler.mu.Unlock()
	mu.Lock()
	syncs = nil
	mu.Unlock()
	agent2.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		mu.Lock()
		syncs = append(syncs, p)
		mu.Unlock()
		return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	hbBad, _ := json.Marshal(agenthub.HeartbeatPayload{
		XrayRunning:   true,
		XrayMode:      agenthub.XrayEmbedded,
		ConfigVersion: curVer,
		ConfigHash:    "deadbeef-wrong-hash",
	})
	_ = agent2.writeJSON(agenthub.Envelope{
		ID: "hb-drift", Type: agenthub.MsgAgentHeartbeat, Timestamp: time.Now().UTC().Unix(), ServerID: srv.ID, Payload: hbBad,
	})
	driftDeadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(syncs)
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(driftDeadline) {
			t.Fatalf("expected mismatched ConfigHash heartbeat to trigger full resync")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestWave1_RateLimitPushAndPullTempSpeedLimitBps(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "rl-node", agenthub.RoleFull)

	inb1 := xraywizard.InboundRecord{ServerID: srv.ID, Tag: "rl-in-1", Protocol: "vless", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 23001, Enabled: true}
	inb2 := xraywizard.InboundRecord{ServerID: srv.ID, Tag: "rl-in-2", Protocol: "vless", Transport: "raw", Security: "none", Listen: "127.0.0.1", Port: 23002, Enabled: true}
	_ = rt.InboundStore.CreateInbound(ctx, &inb1)
	_ = rt.InboundStore.CreateInbound(ctx, &inb2)

	pkg, _ := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "RLPkg", BillingDirection: billing.BillingDirectionBoth, SpeedLimitMbps: 20, BindAllNodes: true, Enabled: true,
	})
	// Explicit stricter speed override (10 Mbps) on inb2.
	_ = rt.BillingSvc.SetPackageNodes(ctx, pkg.ID, []billing.PackageNodeSetting{
		{InboundID: inb2.ID, Enabled: true, MultiplierOverride: -1, SpeedOverrideMbps: 10},
	})

	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	deadline := time.Now().Add(3 * time.Second)
	for !rt.Hub.IsServerConnected(srv.ID) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}

	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID, Label: "rl-alice"})
	if err != nil {
		t.Fatal(err)
	}
	// Drain initial SetPackageNodes (ReplaceAll) and BindUserPackage ratelimit.push frames.
	drainDeadline := time.Now().Add(3 * time.Second)
	for {
		rem := time.Until(drainDeadline)
		if rem <= 0 {
			t.Fatalf("timed out draining BindUserPackage ratelimit.push for %s", up.CredentialEmail)
		}
		initEnv := agent.waitFor(t, agenthub.MsgRateLimitPush, rem)
		var initPush agenthub.RateLimitPushPayload
		_ = json.Unmarshal(initEnv.Payload, &initPush)
		if len(initPush.Users) == 1 && initPush.Users[0].Email == up.CredentialEmail {
			break
		}
	}

	// Create instant sustained SpeedMonitor rule limiting to 2 Mbps (250,000 B/s).
	if _, err := rt.RateLimitSvc.CreateRule(ctx, ratelimit.Rule{
		Scope: ratelimit.ScopeGlobal, Mode: ratelimit.ModeSustained,
		ThresholdMbps: 1, SustainSeconds: 1, LimitMbps: 2, DurationSeconds: 60, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	repRaw, _ := json.Marshal(agenthub.StatsReportPayload{
		WindowStart: now.Add(-10 * time.Second).Unix(),
		WindowEnd:   now.Unix(),
		UserDeltas: []agenthub.UserTrafficDelta{
			{Email: xraywizard.EncodeRuntimeEmail("rl-in-2", up.CredentialEmail), UpBytes: 500, DownBytes: 500, PeakUpBps: 5_000_000, PeakDownBps: 5_000_000},
		},
	})
	_ = agent.writeJSON(agenthub.Envelope{
		ID: "rl-rep-1", Type: agenthub.MsgStatsReport, Timestamp: now.Unix(), ServerID: srv.ID, Payload: repRaw,
	})

	rlEnv := agent.waitFor(t, agenthub.MsgRateLimitPush, 3*time.Second)
	var rlPush agenthub.RateLimitPushPayload
	_ = json.Unmarshal(rlEnv.Payload, &rlPush)
	if len(rlPush.Users) != 1 || rlPush.Users[0].SpeedLimitBps != 1_250_000 || rlPush.Users[0].TempSpeedLimitBps != 250_000 || rlPush.Users[0].TempUntilUnix <= 0 {
		t.Fatalf("expected push base=1250000 temp=250000, got %+v", rlPush.Users)
	}

	// Verify Pull config endpoint returns identical merged base + temp_speed_limit_bps!
	pullHdr := signAgentHTTP(tok, sec, http.MethodGet, "/api/agent/config", nil)
	pullReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=0", nil)
	pullReq.Header = pullHdr
	resp, err := ts.Client().Do(pullReq)
	if err != nil {
		t.Fatal(err)
	}
	var pullData agenthub.PullConfigResponse
	_ = json.NewDecoder(resp.Body).Decode(&pullData)
	_ = resp.Body.Close()
	if pullData.RateLimits == nil || len(pullData.RateLimits.Users) != 1 {
		t.Fatalf("expected 1 user in pull rate_limits, got %+v", pullData.RateLimits)
	}
	pu := pullData.RateLimits.Users[0]
	if pu.SpeedLimitBps != 1_250_000 || pu.TempSpeedLimitBps != 250_000 || pu.TempUntilUnix <= 0 {
		t.Fatalf("expected pull base=1250000 temp=250000, got %+v", pu)
	}
}

func TestWave1_LiteLandingBillingAndSinglePassLedgerAndNoGuessFallback(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	landSrv, tok, sec := createWave1Server(t, ts, adminTok, "lite-land-1", agenthub.RoleLiteLanding)

	inb := xraywizard.InboundRecord{
		ServerID: landSrv.ID, Tag: "land-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 24001, TrafficMultiplier: 2.0, Enabled: true,
	}
	_ = rt.InboundStore.CreateInbound(ctx, &inb)

	pkgNoBill, _ := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "NoBillLanding", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, BillLandingNodes: false, Enabled: true,
	})
	pkgBill, _ := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "BillLanding", BillingDirection: billing.BillingDirectionBoth, BindAllNodes: true, BillLandingNodes: true, Enabled: true,
	})
	upNoBill, _ := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkgNoBill.ID, Label: "nobill"})
	upBill, _ := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "bob", PackageID: pkgBill.ID, Label: "bill"})

	agent := dialMockWSAgent(t, ts.URL, landSrv.ID, tok, sec)
	deadline := time.Now().Add(3 * time.Second)
	for !rt.Hub.IsServerConnected(landSrv.ID) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}

	now := time.Now().UTC()
	repRaw, _ := json.Marshal(agenthub.StatsReportPayload{
		WindowStart: now.Add(-10 * time.Second).Unix(),
		WindowEnd:   now.Unix(),
		UserDeltas: []agenthub.UserTrafficDelta{
			{Email: xraywizard.EncodeRuntimeEmail("land-vless", upNoBill.CredentialEmail), UpBytes: 1000, DownBytes: 2000},
			{Email: xraywizard.EncodeRuntimeEmail("land-vless", upBill.CredentialEmail), UpBytes: 1000, DownBytes: 2000},
		},
		InboundDeltas: []agenthub.InboundTrafficDelta{
			{Tag: "land-vless", UpBytes: 2000, DownBytes: 4000},
		},
	})
	_ = agent.writeJSON(agenthub.Envelope{
		ID: "land-rep-1", Type: agenthub.MsgStatsReport, Timestamp: now.Unix(), ServerID: landSrv.ID, Payload: repRaw,
	})

	// Wait until bob's package commits 6000 billed bytes ((1000+2000)*2.0).
	waitDeadline := time.Now().Add(4 * time.Second)
	for {
		bUP, _ := rt.BillingSvc.GetUserPackage(ctx, upBill.ID)
		if bUP.TrafficBilled == 6000 {
			break
		}
		if time.Now().After(waitDeadline) {
			t.Fatalf("expected bob billed=6000, got %d", bUP.TrafficBilled)
		}
		time.Sleep(25 * time.Millisecond)
	}
	aUP, _ := rt.BillingSvc.GetUserPackage(ctx, upNoBill.ID)
	if aUP.TrafficBilled != 0 {
		t.Fatalf("expected alice BillLandingNodes=false -> billed=0, got %d", aUP.TrafficBilled)
	}

	// Verify 8D ledger user rows match single-pass settlement exactly (alice billed=0, bob billed=6000).
	var aliceRow, bobRow *ledger.LedgerRow
	lDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(lDeadline) {
		page, err := rt.LedgerSvc.QueryLedger(ctx, ledger.Filter{Dimension: ledger.DimUser, Page: 1, PageSize: 50})
		if err == nil {
			aliceRow, bobRow = nil, nil
			for i := range page.Rows {
				if page.Rows[i].UserPackageID == upNoBill.ID {
					aliceRow = &page.Rows[i]
				}
				if page.Rows[i].UserPackageID == upBill.ID {
					bobRow = &page.Rows[i]
				}
			}
			if aliceRow != nil && bobRow != nil {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if aliceRow == nil || bobRow == nil {
		t.Fatalf("expected both alice and bob in user ledger (alice=%v bob=%v)", aliceRow, bobRow)
	}
	if aliceRow.BilledBytes != 0 {
		t.Fatalf("expected alice ledger billed_bytes=0 (BilledKnown=true), got %d", aliceRow.BilledBytes)
	}
	if bobRow.BilledBytes != 6000 {
		t.Fatalf("expected bob ledger billed_bytes=6000, got %d", bobRow.BilledBytes)
	}

	// Verify resolveBillingMultiplier never guesses an arbitrary inbound multiplier when InboundTag == "".
	inb5x := xraywizard.InboundRecord{
		ServerID: landSrv.ID, Tag: "land-5x", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 24002, TrafficMultiplier: 5.0, Enabled: true,
	}
	_ = rt.InboundStore.CreateInbound(ctx, &inb5x)
	_ = rt.BillingSvc.SetPackageNodes(ctx, pkgBill.ID, []billing.PackageNodeSetting{
		{InboundID: inb5x.ID, Enabled: true, SortOrder: 1, MultiplierOverride: -1, SpeedOverrideMbps: -1},
	})
	resolver := resolveBillingMultiplier(repo.DB(), rt.BillingStore)
	if got := resolver(ctx, landSrv.ID, ledger.UserDelta{Email: upBill.CredentialEmail, InboundTag: "", UpBytes: 100, DownBytes: 200}); got != 300 {
		t.Fatalf("expected fallback multiplier 1.0 (300) when InboundTag empty, got %d (guessed inbound!)", got)
	}
}

func TestWave1_Phase2ForwardBillingAdapterAndPolicyReconcile(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, p2, ts := setupWave1TestMaster(t, true)
	srv, _, _ := createWave1Server(t, ts, adminTok, "fwd-srv", agenthub.RoleFull)

	chainA, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "ChainA", Mode: forward.ModeClassic, AllowUserSelfForward: true,
		Classic: &forward.ClassicForwardSpec{EntryServerID: srv.ID, TargetType: forward.NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 33001, Protocol: forward.ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}
	chainB, _, err := p2.ForwardSvc.CreateChain(ctx, forward.ChainUpsertRequest{
		Name: "ChainB", Mode: forward.ModeClassic, AllowUserSelfForward: true,
		Classic: &forward.ClassicForwardSpec{EntryServerID: srv.ID, TargetType: forward.NodeExternalTarget, TargetHost: "93.184.216.34", TargetPort: 443, ListenPort: 33002, Protocol: forward.ProtoTCP},
	})
	if err != nil {
		t.Fatal(err)
	}

	fbNoFwd, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "FallbackNoFwd", BillingDirection: billing.BillingDirectionBoth, TrafficLimitBytes: 1_000_000,
		AllowSelfForward: false, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	fbID := fbNoFwd.ID
	mainPkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "MainFwd", BillingDirection: billing.BillingDirectionBoth, TrafficLimitBytes: 1000,
		AllowSelfForward: true, AllowedForwardChains: []string{chainA.ID, chainB.ID},
		MaxForwardRules: 5, ForwardMultiplier: 2.0, FallbackPackageID: &fbID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: mainPkg.ID, Label: "fwd-up"})
	if err != nil {
		t.Fatal(err)
	}

	ruleA, err := p2.ForwardSvc.CreateUserRule(ctx, "alice", forward.UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: up.ID, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	ruleB, err := p2.ForwardSvc.CreateUserRule(ctx, "alice", forward.UserRuleUpsertRequest{
		ChainID: chainB.ID, UserPackageID: up.ID, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Narrowing AllowedForwardChains to [chainA] via BillingSvc.UpdatePackage automatically disables ruleB!
	mainPkg.AllowedForwardChains = []string{chainA.ID}
	if _, err := rt.BillingSvc.UpdatePackage(ctx, mainPkg); err != nil {
		t.Fatal(err)
	}
	rbAfter, _ := p2.ForwardSvc.Store().GetRule(ctx, ruleB.ID)
	raAfter, _ := p2.ForwardSvc.Store().GetRule(ctx, ruleA.ID)
	if rbAfter.Enabled || !raAfter.Enabled {
		t.Fatalf("expected ruleB disabled and ruleA enabled after UpdatePackage, got A=%v B=%v", raAfter.Enabled, rbAfter.Enabled)
	}

	// 2. Exhausting via IngestForwardDeltas goes through billingServiceAdapter -> degrades to fbNoFwd -> disables ruleA!
	if _, err := p2.ForwardSvc.IngestForwardDeltas(ctx, srv.ID, []forward.ForwardDelta{
		{RuleID: ruleA.ID, HopIndex: 0, UserPackageID: up.ID, UpBytes: 300, DownBytes: 300}, // 600 * 2.0 = 1200 >= 1000
	}); err != nil {
		t.Fatal(err)
	}
	upAfter, _ := rt.BillingSvc.GetUserPackage(ctx, up.ID)
	if upAfter.Status != billing.StatusDegraded || upAfter.PackageID != fbNoFwd.ID {
		t.Fatalf("expected degraded to fbNoFwd(%d), got status=%s pkg=%d", fbNoFwd.ID, upAfter.Status, upAfter.PackageID)
	}
	raDegraded, _ := p2.ForwardSvc.Store().GetRule(ctx, ruleA.ID)
	if raDegraded.Enabled {
		t.Fatalf("expected ruleA disabled after degrading to package with AllowSelfForward=false")
	}

	// 3. Degrading to a fallback package with AllowSelfForward=true and narrowed AllowedForwardChains=[chainB]
	//    disables rule on chainA while keeping rule on chainB enabled.
	fbScoped, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "FallbackScoped", BillingDirection: billing.BillingDirectionBoth, TrafficLimitBytes: 1_000_000,
		AllowSelfForward: true, AllowedForwardChains: []string{chainB.ID}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	fbScopedID := fbScoped.ID
	mainPkg2, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "MainFwd2", BillingDirection: billing.BillingDirectionBoth, TrafficLimitBytes: 1000,
		AllowSelfForward: true, AllowedForwardChains: []string{chainA.ID, chainB.ID},
		MaxForwardRules: 5, ForwardMultiplier: 2.0, FallbackPackageID: &fbScopedID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up2, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "bob", PackageID: mainPkg2.ID, Label: "fwd-up2"})
	if err != nil {
		t.Fatal(err)
	}
	ruleA2, err := p2.ForwardSvc.CreateUserRule(ctx, "bob", forward.UserRuleUpsertRequest{
		ChainID: chainA.ID, UserPackageID: up2.ID, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	ruleB2, err := p2.ForwardSvc.CreateUserRule(ctx, "bob", forward.UserRuleUpsertRequest{
		ChainID: chainB.ID, UserPackageID: up2.ID, TargetHost: "93.184.216.34", TargetPort: 443, Protocol: forward.ProtoTCP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p2.ForwardSvc.IngestForwardDeltas(ctx, srv.ID, []forward.ForwardDelta{
		{RuleID: ruleA2.ID, HopIndex: 0, UserPackageID: up2.ID, UpBytes: 300, DownBytes: 300},
	}); err != nil {
		t.Fatal(err)
	}
	ra2After, _ := p2.ForwardSvc.Store().GetRule(ctx, ruleA2.ID)
	rb2After, _ := p2.ForwardSvc.Store().GetRule(ctx, ruleB2.ID)
	if ra2After.Enabled || !rb2After.Enabled {
		t.Fatalf("expected ruleA2 disabled and ruleB2 enabled after degrading to fbScoped, got A2=%v B2=%v", ra2After.Enabled, rb2After.Enabled)
	}
}

func TestWave1_C07StatsReportAckStrictlyAfterBillingCommitAndNoDeadlock(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "c07-node", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "c07-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 25001, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "C07Exhaust", BillingDirection: billing.BillingDirectionBoth,
		TrafficLimitBytes: 1000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		syncHits int
	)
	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		mu.Lock()
		syncHits++
		mu.Unlock()
		return &agenthub.ConfigSyncResultPayload{OK: true, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	connDeadline := time.Now().Add(3 * time.Second)
	for !rt.Hub.IsServerConnected(srv.ID) && time.Now().Before(connDeadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if err := rt.Compiler.SyncServerFullConfig(ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID, Label: "c07-alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Drain initial sync/ratelimit envelopes so we observe stats.report_ack cleanly.
	_ = agent.waitFor(t, agenthub.MsgRateLimitPush, 3*time.Second)

	// Send stats.report that exhausts alice's quota and forces a confirmed remove_users RPC over the SAME WS session.
	now := time.Now().UTC()
	repRaw, _ := json.Marshal(agenthub.StatsReportPayload{
		ReportID:    "rep-c07-exhaust-1",
		WindowStart: now.Add(-10 * time.Second).Unix(),
		WindowEnd:   now.Unix(),
		UserDeltas: []agenthub.UserTrafficDelta{
			{Email: xraywizard.EncodeRuntimeEmail("c07-vless", up.CredentialEmail), UpBytes: 600, DownBytes: 600},
		},
		InboundDeltas: []agenthub.InboundTrafficDelta{
			{Tag: "c07-vless", UpBytes: 600, DownBytes: 600},
		},
	})
	if err := agent.writeJSON(agenthub.Envelope{
		ID: "stats-c07-1", Type: agenthub.MsgStatsReport, Timestamp: now.Unix(), ServerID: srv.ID, Payload: repRaw,
	}); err != nil {
		t.Fatal(err)
	}

	// Wait for stats.report_ack. At the exact moment it arrives, billing (status=exhausted, billed=1200,
	// durable revocation tombstone) AND ledger MUST already be committed without deadlocking wsReadPump.
	// Per R3-02 + R4-03, the remote remove_users WS RPC runs asynchronously via the post-commit dispatcher
	// so RunInStatsTx commit hooks never block on network I/O.
	startWait := time.Now()
	ackEnv := agent.waitFor(t, agenthub.MsgStatsReportAck, 3*time.Second)
	var ack agenthub.StatsReportAckPayload
	if err := json.Unmarshal(ackEnv.Payload, &ack); err != nil || !ack.OK || ack.ReportID != "rep-c07-exhaust-1" {
		t.Fatalf("unexpected stats.report_ack: %s (err=%v)", string(ackEnv.Payload), err)
	}
	if elapsed := time.Since(startWait); elapsed > 2*time.Second {
		t.Fatalf("stats.report_ack took too long (%v); possible wsReadPump deadlock", elapsed)
	}

	upAfter, err := rt.BillingSvc.GetUserPackage(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if upAfter.Status != billing.StatusExhausted || upAfter.TrafficBilled != 1200 {
		t.Fatalf("expected billing exhausted+committed BEFORE stats.report_ack, got status=%s billed=%d synced=%v",
			upAfter.Status, upAfter.TrafficBilled, upAfter.CredentialsSynced)
	}
	page, err := rt.LedgerSvc.QueryLedger(ctx, ledger.Filter{Dimension: ledger.DimUser, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundLedger := false
	for _, row := range page.Rows {
		if row.UserPackageID == up.ID && row.BilledBytes == 1200 {
			foundLedger = true
		}
	}
	if !foundLedger {
		t.Fatalf("expected ledger row (billed=1200) committed BEFORE stats.report_ack, got %+v", page.Rows)
	}
	waitForCondition(t, 2*time.Second, "async post-commit revocation converges credentials_synced and syncHits", func() bool {
		u, uerr := rt.BillingSvc.GetUserPackage(ctx, up.ID)
		if uerr != nil || !u.CredentialsSynced {
			return false
		}
		mu.Lock()
		hits := syncHits
		mu.Unlock()
		return hits >= 3
	})
}
