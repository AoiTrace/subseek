package probe

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	_ "modernc.org/sqlite"

	"github.com/AoiTrace/subseek/internal/auth"
)

type stubTelemetry struct {
	mu      sync.Mutex
	servers []ServerTelemetry
}

func (s *stubTelemetry) ListServers(ctx context.Context) ([]ServerTelemetry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ServerTelemetry, len(s.servers))
	copy(out, s.servers)
	return out, nil
}

type stubDispatcher struct {
	mu      sync.Mutex
	results map[int64]*NetcheckResult
	calls   int
}

func (d *stubDispatcher) DispatchNetcheck(ctx context.Context, serverID int64, req NetcheckRequest) (*NetcheckResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	if res, ok := d.results[serverID]; ok {
		return res, nil
	}
	return &NetcheckResult{TaskID: req.TaskID, CheckedAt: time.Now().UTC().Unix()}, nil
}

type stubAnnouncer struct {
	mu     sync.Mutex
	events []GFWAnnouncementEvent
}

func (a *stubAnnouncer) PublishGFWEvent(ctx context.Context, evt GFWAnnouncementEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, evt)
	return nil
}

func (a *stubAnnouncer) list() []GFWAnnouncementEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]GFWAnnouncementEvent, len(a.events))
	copy(out, a.events)
	return out
}

type stubUserRepo struct {
	users map[string]auth.User
}

func (r stubUserRepo) GetUser(ctx context.Context, username string) (auth.User, error) {
	u, ok := r.users[username]
	if !ok {
		return auth.User{}, sql.ErrNoRows
	}
	return u, nil
}

type stubTopology struct {
	graph TopologyGraph
}

func (t stubTopology) GetTopology(ctx context.Context) (TopologyGraph, error) {
	return t.graph, nil
}

type testEnv struct {
	db         *sql.DB
	svc        *Service
	mux        *http.ServeMux
	ts         *httptest.Server
	tokenStore *auth.TokenStore
	adminTok   string
	userTok    string
	telemetry  *stubTelemetry
	dispatcher *stubDispatcher
	announcer  *stubAnnouncer
	now        time.Time
	nowMu      sync.Mutex
}

func newTestEnv(t *testing.T, topo TopologySource) *testEnv {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	if err := EnsureSchema(context.Background(), db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	// EnsureSchema must be idempotent.
	if err := EnsureSchema(context.Background(), db); err != nil {
		t.Fatalf("EnsureSchema second call: %v", err)
	}

	env := &testEnv{
		db:        db,
		telemetry: &stubTelemetry{},
		dispatcher: &stubDispatcher{
			results: make(map[int64]*NetcheckResult),
		},
		announcer:  &stubAnnouncer{},
		tokenStore: auth.NewTokenStore(time.Hour),
		now:        time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC),
	}
	env.svc = NewService(Deps{
		DB:             db,
		Telemetry:      env.telemetry,
		Dispatcher:     env.dispatcher,
		Topology:       topo,
		Announcer:      env.announcer,
		GFWCooldown:    15 * time.Minute,
		AlertCooldown:  10 * time.Minute,
		WSPushInterval: 50 * time.Millisecond,
		Clock: func() time.Time {
			env.nowMu.Lock()
			defer env.nowMu.Unlock()
			return env.now
		},
	})
	t.Cleanup(func() { env.svc.Stop() })

	userRepo := stubUserRepo{
		users: map[string]auth.User{
			"admin": {Username: "admin", Role: "admin", IsActive: true},
			"alice": {Username: "alice", Role: "user", IsActive: true},
		},
	}
	env.adminTok, _, err = env.tokenStore.Issue("admin")
	if err != nil {
		t.Fatalf("issue admin token: %v", err)
	}
	env.userTok, _, err = env.tokenStore.Issue("alice")
	if err != nil {
		t.Fatalf("issue user token: %v", err)
	}

	env.mux = http.NewServeMux()
	RegisterRoutes(env.mux, env.tokenStore, userRepo, env.svc)
	env.ts = httptest.NewServer(env.mux)
	t.Cleanup(env.ts.Close)
	return env
}

func (e *testEnv) advance(d time.Duration) {
	e.nowMu.Lock()
	e.now = e.now.Add(d)
	e.nowMu.Unlock()
}

func (e *testEnv) doJSON(method, path, authTok, probeTok string, body any) *http.Response {
	var rdr *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if authTok != "" {
		req.Header.Set(auth.AuthHeader, authTok)
	}
	if probeTok != "" {
		req.Header.Set(HeaderProbeToken, probeTok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	return resp
}

func TestTokenAuthDisguiseAndZeroLeakage(t *testing.T) {
	env := newTestEnv(t, nil)
	env.telemetry.servers = []ServerTelemetry{
		{
			ServerID:          1,
			Name:              "HK-Premium-01",
			Region:            "HK",
			Online:            true,
			Status:            "online",
			UptimeSec:         86400,
			CPUPct:            32.5,
			MemUsed:           512 << 20,
			MemTotal:          2048 << 20,
			DiskUsed:          10 << 30,
			DiskTotal:         40 << 30,
			Load1:             0.42,
			NetRxBps:          12_000_000,
			NetTxBps:          8_000_000,
			TrafficLimitBytes: 1000 << 30,
			TrafficUsedUp:     100 << 30,
			TrafficUsedDown:   200 << 30,
			// Strictly sensitive fields that must never leak.
			Host:         "203.0.113.77",
			InboundPorts: []int{443, 28443, 39100},
		},
	}

	// 1. Admin routes enforce auth & role.
	if resp := env.doJSON("GET", "/api/admin/probe-center/settings", "", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated admin settings, got %d", resp.StatusCode)
	}
	if resp := env.doJSON("GET", "/api/admin/probe-center/settings", env.userTok, "", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 non-admin settings, got %d", resp.StatusCode)
	}

	// 2. Public probe-mode works unauthenticated.
	resp := env.doJSON("GET", "/api/public/probe-mode", "", "", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 probe-mode, got %d", resp.StatusCode)
	}
	var mode PublicProbeMode
	if err := json.NewDecoder(resp.Body).Decode(&mode); err != nil {
		t.Fatalf("decode mode: %v", err)
	}
	if !mode.Enabled || mode.DisguiseMode || !mode.TokenRequired {
		t.Fatalf("unexpected default mode: %+v", mode)
	}

	// 3. Without token, /api/public/probe-servers is denied.
	if r := env.doJSON("GET", "/api/public/probe-servers", "", "", nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without probe token, got %d", r.StatusCode)
	}

	// 4. Rotate token, verify hash-only storage, and authenticate via X-Subseek-Probe-Token.
	rotResp := env.doJSON("POST", "/api/admin/probe-center/token/rotate", env.adminTok, "", nil)
	defer rotResp.Body.Close()
	var rot struct {
		Token  string `json:"token"`
		Prefix string `json:"probe_token_prefix"`
	}
	if err := json.NewDecoder(rotResp.Body).Decode(&rot); err != nil {
		t.Fatalf("decode rotate: %v", err)
	}
	if !strings.HasPrefix(rot.Token, TokenPrefixLiteral) {
		t.Fatalf("unexpected token format: %s", rot.Token)
	}
	var storedHash string
	if err := env.db.QueryRow(`SELECT probe_token_hash FROM probe_portal_settings WHERE id = 1`).Scan(&storedHash); err != nil {
		t.Fatalf("query token hash: %v", err)
	}
	if storedHash == rot.Token || storedHash != HashToken(rot.Token) {
		t.Fatalf("expected SHA-256 hash in DB, got %q", storedHash)
	}

	// Wrong token rejected.
	if r := env.doJSON("GET", "/api/public/probe-servers", "", "ssk_prb_wrongtoken", nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", r.StatusCode)
	}

	// Valid token returns sanitized servers with ZERO sensitive fields.
	srvResp := env.doJSON("GET", "/api/public/probe-servers", "", rot.Token, nil)
	defer srvResp.Body.Close()
	if srvResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with valid probe token, got %d", srvResp.StatusCode)
	}
	var rawBuf bytes.Buffer
	_, _ = rawBuf.ReadFrom(srvResp.Body)
	rawStr := rawBuf.String()
	for _, forbidden := range []string{"203.0.113.77", "28443", "39100", "hmac", "token_hash", "agent_domain", rot.Token} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("sensitive string %q leaked in public response: %s", forbidden, rawStr)
		}
	}

	// 5. Enabling disguise_mode with require_token_for_api=false permits anonymous sanitized read-only.
	disguiseOn := true
	reqTokOff := false
	updResp := env.doJSON("PUT", "/api/admin/probe-center/settings", env.adminTok, "", PortalSettingsUpdate{
		DisguiseMode:       &disguiseOn,
		RequireTokenForAPI: &reqTokOff,
	})
	if updResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 updating disguise mode, got %d", updResp.StatusCode)
	}
	_ = updResp.Body.Close()

	if r := env.doJSON("GET", "/api/public/probe-servers", "", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 in public disguise read-only mode, got %d", r.StatusCode)
	} else {
		_ = r.Body.Close()
	}

	// 6. Disabling portal returns 403.
	enabledOff := false
	upd2 := env.doJSON("PUT", "/api/admin/probe-center/settings", env.adminTok, "", PortalSettingsUpdate{Enabled: &enabledOff})
	_ = upd2.Body.Close()
	if r := env.doJSON("GET", "/api/public/probe-servers", "", rot.Token, nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when portal disabled, got %d", r.StatusCode)
	}
}

func TestPublicWSAndSeries(t *testing.T) {
	env := newTestEnv(t, nil)
	env.telemetry.servers = []ServerTelemetry{
		{ServerID: 7, Name: "JP-Tokyo", Region: "JP", Online: true, Status: "online", CPUPct: 45, Host: "198.51.100.42"},
	}
	rawTok, _, err := env.svc.RotateToken(context.Background())
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}

	// Seed series data across 2h and 48h.
	_ = env.svc.RecordTelemetrySample(context.Background(), ServerSampleRecord{
		ServerID: 7, SampledAt: env.now.Add(-30 * time.Minute), CPUPct: 40, MemPct: 55, NetRxBps: 1024,
	})
	_ = env.svc.RecordTelemetrySample(context.Background(), ServerSampleRecord{
		ServerID: 7, SampledAt: env.now.Add(-48 * time.Hour), CPUPct: 20, MemPct: 30, NetRxBps: 512,
	})

	// 1h window sees only 1 point; 7d window sees 2 points.
	r1 := env.doJSON("GET", "/api/public/probe-series?server_id=7&window=1h", "", rawTok, nil)
	var s1 ProbeSeriesResponse
	_ = json.NewDecoder(r1.Body).Decode(&s1)
	_ = r1.Body.Close()
	if len(s1.Telemetry) != 1 {
		t.Fatalf("expected 1 point in 1h window, got %d", len(s1.Telemetry))
	}
	r7 := env.doJSON("GET", "/api/public/probe-series?server_id=7&window=7d", "", rawTok, nil)
	var s7 ProbeSeriesResponse
	_ = json.NewDecoder(r7.Body).Decode(&s7)
	_ = r7.Body.Close()
	if len(s7.Telemetry) != 2 {
		t.Fatalf("expected 2 points in 7d window, got %d", len(s7.Telemetry))
	}
	// Verify ?range= query alias compatibility on both public and admin series endpoints.
	rRangePub := env.doJSON("GET", "/api/public/probe-series?server_id=7&range=1h", "", rawTok, nil)
	var sRangePub ProbeSeriesResponse
	_ = json.NewDecoder(rRangePub.Body).Decode(&sRangePub)
	_ = rRangePub.Body.Close()
	if sRangePub.Window != "1h" || len(sRangePub.Telemetry) != 1 {
		t.Fatalf("expected range=1h public alias to return 1 point, got %+v", sRangePub)
	}
	rRangeAdm := env.doJSON("GET", "/api/admin/probe-center/series?server_id=7&range=7d", env.adminTok, "", nil)
	var sRangeAdm ProbeSeriesResponse
	_ = json.NewDecoder(rRangeAdm.Body).Decode(&sRangeAdm)
	_ = rRangeAdm.Body.Close()
	if sRangeAdm.Window != "7d" || len(sRangeAdm.Telemetry) != 2 {
		t.Fatalf("expected range=7d admin alias to return 2 points, got %+v", sRangeAdm)
	}

	// WebSocket via Sec-WebSocket-Protocol (Cloudflare Workers / Browser style).
	wsURL := "ws" + strings.TrimPrefix(env.ts.URL, "http") + "/api/public/probe-ws"
	dialer := websocket.Dialer{
		Subprotocols: []string{SubprotocolTokenPrefix + rawTok},
	}
	conn, resp, err := dialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v (resp=%v)", err, resp)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, msg, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ws read initial snapshot: %v", err)
	}
	if strings.Contains(string(msg), "198.51.100.42") {
		t.Fatalf("ws payload leaked real host IP: %s", string(msg))
	}
	if !strings.Contains(string(msg), "JP-Tokyo") {
		t.Fatalf("ws payload missing server name: %s", string(msg))
	}
	_ = conn.Close()

	// Wait briefly for remove cleanup so zero-idle hub drops back to 0.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && env.svc.WSClientCount() > 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if env.svc.WSClientCount() != 0 {
		t.Fatalf("expected 0 WS clients after close, got %d", env.svc.WSClientCount())
	}

	// WebSocket via X-Subseek-Probe-Token header also succeeds.
	hdr := http.Header{}
	hdr.Set(HeaderProbeToken, rawTok)
	conn2, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("ws header auth dial failed: %v", err)
	}
	_ = conn2.Close()
}

func TestPingAlerts24UnlocksAndPro7Insights(t *testing.T) {
	customTopo := stubTopology{
		graph: TopologyGraph{
			Nodes: []TopologyNode{
				{ID: "srv-1", ServerID: 1, Label: "HK-Entry", Region: "HK", Online: true, CPUPct: 25, MemPct: 40},
				{ID: "srv-2", ServerID: 2, Label: "JP-Exit", Region: "JP", Online: true, CPUPct: 82, MemPct: 60},
			},
			Edges: []TopologyEdge{
				{ID: "edge-1", ChainID: "chain-hk-jp", SourceID: "srv-1", TargetID: "srv-2", RTTMs: 42.5, LossPct: 0.2, LoadPct: 50},
			},
		},
	}
	env := newTestEnv(t, customTopo)
	ctx := context.Background()

	env.telemetry.servers = []ServerTelemetry{
		{
			ServerID: 1, Name: "HK-Entry", Region: "HK", Online: true, Status: "online",
			CPUPct: 25, MemUsed: 400 << 20, MemTotal: 1000 << 20,
			TrafficLimitBytes: 1000 << 30, TrafficUsedUp: 200 << 30, TrafficUsedDown: 300 << 30,
			NICTotalBytes: 800 << 30, XrayTotalBytes: 500 << 30, // 300 GiB diff -> anomaly!
		},
		{
			ServerID: 2, Name: "JP-Exit", Region: "JP", Online: true, Status: "online",
			CPUPct: 82, MemUsed: 600 << 20, MemTotal: 1000 << 20,
			TrafficLimitBytes: 500 << 30, TrafficUsedUp: 50 << 30, TrafficUsedDown: 50 << 30,
			NICTotalBytes: 102 << 30, XrayTotalBytes: 100 << 30,
		},
	}

	// Seed 4 samples over 4 days with +100 GiB/day burn rate on server 1 -> ~5 days remaining.
	for i := 4; i >= 1; i-- {
		_ = env.svc.RecordTelemetrySample(ctx, ServerSampleRecord{
			ServerID:   1,
			SampledAt:  env.now.Add(-time.Duration(i*24) * time.Hour),
			UsedBytes:  int64(500-(i-1)*100) << 30,
			LimitBytes: 1000 << 30,
		})
	}
	// Seed off-peak (10:00 CST = 02:00 UTC) and evening peak (21:00 CST = 13:00 UTC) ping samples.
	offPeakTime := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	peakTime := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	_ = env.svc.store.InsertCNPings(ctx, 1, []CNPingResult{
		{ID: "sh-ct", Province: "上海", Carrier: "CT", MinMs: 30, AvgMs: 35, P50Ms: 34, P95Ms: 40, JitterMs: 3, LossPct: 0},
	}, offPeakTime)
	_ = env.svc.store.InsertCNPings(ctx, 1, []CNPingResult{
		{ID: "sh-ct", Province: "上海", Carrier: "CT", MinMs: 60, AvgMs: 85, P50Ms: 80, P95Ms: 120, JitterMs: 18, LossPct: 6},
	}, peakTime)

	// Build all 24 canonical unlock items (one region drift on Netflix: declared HK, unlocks US).
	if len(CanonicalUnlockItems) != 24 {
		t.Fatalf("expected 24 canonical unlock items, got %d", len(CanonicalUnlockItems))
	}
	unlocksRun1 := make([]MediaUnlockResult, 0, 24)
	for _, spec := range CanonicalUnlockItems {
		reg := "HK"
		if spec.ID == "netflix" {
			reg = "US" // intentional drift
		}
		unlocksRun1 = append(unlocksRun1, MediaUnlockResult{
			ID: spec.ID, Name: spec.Name, Category: spec.Category, Status: UnlockYes, Region: reg, LatencyMs: 45,
		})
	}

	alerts, _, err := env.svc.IngestNetcheckResult(ctx, 1, "HK-Entry", "agent:1", NetcheckResult{
		CheckedAt: env.now.Unix(),
		CNPing: []CNPingResult{
			{ID: "sh-ct", Province: "上海", Carrier: "CT", MinMs: 32, AvgMs: 38, P50Ms: 36, P95Ms: 260, JitterMs: 55, LossPct: 8},
			{ID: "sh-cu", Province: "上海", Carrier: "CU", MinMs: 40, AvgMs: 45, P50Ms: 44, P95Ms: 52, JitterMs: 4, LossPct: 0},
			{ID: "sh-cm", Province: "上海", Carrier: "CM", MinMs: 28, AvgMs: 33, P50Ms: 31, P95Ms: 38, JitterMs: 3, LossPct: 0},
		},
		ReturnRoutes: []ReturnRouteResult{
			{Carrier: "CT", RouteCode: "CN2_GIA", RouteLabel: "电信 CN2 GIA (AS4809)", ASN: "AS4809"},
			{Carrier: "CU", RouteCode: "AS4837", RouteLabel: "联通 AS4837", ASN: "AS4837"},
			{Carrier: "CM", RouteCode: "CMI", RouteLabel: "移动 CMI", ASN: "AS58453"},
		},
		MediaUnlock: unlocksRun1,
	})
	if err != nil {
		t.Fatalf("ingest run1: %v", err)
	}
	if alerts != 3 {
		t.Fatalf("expected 3 ping alerts (loss, p95, jitter) for sh-ct, got %d", alerts)
	}

	// Re-ingest same alert inside cooldown -> deduplicated (0 new alerts).
	// Also flip ChatGPT from yes -> no to verify unlock_drop detection,
	// and verify cross-repo agent statuses: org_only -> partial, idc -> no, error -> unknown.
	unlocksRun2 := make([]MediaUnlockResult, len(unlocksRun1))
	copy(unlocksRun2, unlocksRun1)
	for i := range unlocksRun2 {
		switch unlocksRun2[i].ID {
		case "chatgpt":
			unlocksRun2[i].Status = UnlockNo
		case "disney_plus":
			unlocksRun2[i].Status = "org_only"
			unlocksRun2[i].Detail = ""
		case "claude":
			unlocksRun2[i].Status = "idc"
			unlocksRun2[i].Detail = ""
		case "sora":
			unlocksRun2[i].Status = "error"
			unlocksRun2[i].Detail = "timeout"
		}
	}
	alerts2, _, err := env.svc.IngestNetcheckResult(ctx, 1, "HK-Entry", "agent:1", NetcheckResult{
		CheckedAt: env.now.Add(2 * time.Minute).Unix(),
		CNPing: []CNPingResult{
			{ID: "sh-ct", Province: "上海", Carrier: "CT", MinMs: 32, AvgMs: 38, P50Ms: 36, P95Ms: 260, JitterMs: 55, LossPct: 8},
		},
		MediaUnlock: unlocksRun2,
	})
	if err != nil {
		t.Fatalf("ingest run2: %v", err)
	}
	if alerts2 != 0 {
		t.Fatalf("expected alert dedup inside cooldown (0 alerts), got %d", alerts2)
	}
	storedUnlocks, err := env.svc.store.ListMediaUnlocks(ctx, 1)
	if err != nil {
		t.Fatalf("list media unlocks: %v", err)
	}
	byID := make(map[string]MediaUnlockRecord, len(storedUnlocks))
	for _, u := range storedUnlocks {
		byID[u.ItemID] = u
	}
	if byID["disney_plus"].Status != UnlockPartial || byID["disney_plus"].Detail != "Originals Only" {
		t.Fatalf("expected org_only -> partial/Originals Only, got %+v", byID["disney_plus"])
	}
	if byID["claude"].Status != UnlockNo || byID["claude"].Detail != "IDC IP Restricted" {
		t.Fatalf("expected idc -> no/IDC IP Restricted, got %+v", byID["claude"])
	}
	if byID["sora"].Status != UnlockUnknown || byID["sora"].Detail != "timeout" {
		t.Fatalf("expected error -> unknown/timeout, got %+v", byID["sora"])
	}

	// Acknowledge first alert via API.
	alertList, _ := env.svc.ListAlerts(ctx, true, 10)
	if len(alertList) != 3 {
		t.Fatalf("expected 3 unacked alerts, got %d", len(alertList))
	}
	ackResp := env.doJSON("POST", "/api/admin/probe-center/alerts/1/ack", env.adminTok, "", nil)
	if ackResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 acknowledging alert, got %d", ackResp.StatusCode)
	}
	_ = ackResp.Body.Close()

	// Verify PRO 7 insights endpoint.
	insResp := env.doJSON("GET", "/api/admin/probe-center/insights", env.adminTok, "", nil)
	defer insResp.Body.Close()
	if insResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 insights, got %d", insResp.StatusCode)
	}
	var ins InsightsResponse
	if err := json.NewDecoder(insResp.Body).Decode(&ins); err != nil {
		t.Fatalf("decode insights: %v", err)
	}

	// 1. Quota burn
	if ins.QuotaBurn[0].ServerID != 1 || ins.QuotaBurn[0].BurnBytesPerDay <= 0 || ins.QuotaBurn[0].DaysRemaining <= 0 {
		t.Fatalf("unexpected quota burn insight: %+v", ins.QuotaBurn)
	}
	// 2. Carrier quality: CT should be weakest due to loss/p95/jitter spike.
	if ins.CarrierQuality.WeakestCarrier != "CT" {
		t.Fatalf("expected CT weakest carrier, got %+v", ins.CarrierQuality)
	}
	// 3. Peak congestion: server 1 ratio = 120/40 = 3.0x -> severe.
	foundSevere := false
	for _, pc := range ins.PeakCongestion {
		if pc.ServerID == 1 && !pc.InsufficientData && pc.Severity == "severe" && pc.LatencyRatio >= 2.5 {
			foundSevere = true
		}
	}
	if !foundSevere {
		t.Fatalf("expected severe peak congestion on server 1, got %+v", ins.PeakCongestion)
	}
	// 4. Return route matrix
	if ins.ReturnRouteMatrix.TierCounts["premium"] != 1 || ins.ReturnRouteMatrix.TierCounts["optimized"] != 1 || ins.ReturnRouteMatrix.TierCounts["standard"] != 1 {
		t.Fatalf("unexpected return route tiers: %+v", ins.ReturnRouteMatrix.TierCounts)
	}
	// 5. Unlock insights: 20/24 fully unlocked on server 1 (chatgpt=no, disney_plus=partial, claude=no, sora=unknown),
	//    region_drift on netflix, unlock_drop on chatgpt.
	if ins.UnlockInsights.TotalItems != 24 || ins.UnlockInsights.Servers[0].Unlocked != 20 || ins.UnlockInsights.Servers[0].Partial != 1 {
		t.Fatalf("unexpected unlock coverage: %+v", ins.UnlockInsights)
	}
	var hasDrift, hasDrop bool
	for _, d := range ins.UnlockInsights.Drifts {
		if d.ItemID == "netflix" && d.Kind == "region_drift" {
			hasDrift = true
		}
		if d.ItemID == "chatgpt" && d.Kind == "unlock_drop" {
			hasDrop = true
		}
	}
	if !hasDrift || !hasDrop {
		t.Fatalf("expected both region_drift and unlock_drop, got %+v", ins.UnlockInsights.Drifts)
	}
	// 6. Traffic reconciliation: server 1 flagged critical anomaly.
	if !ins.TrafficReconciliation[0].Anomaly || ins.TrafficReconciliation[0].Severity != "critical" {
		t.Fatalf("expected critical reconciliation anomaly on server 1, got %+v", ins.TrafficReconciliation)
	}
	// 7. Topology graph enriched with health colors.
	if len(ins.Topology.Nodes) != 2 || len(ins.Topology.Edges) != 1 || ins.Topology.Edges[0].Health != "healthy" {
		t.Fatalf("unexpected topology graph: %+v", ins.Topology)
	}
}

func TestGFWConsensusQuorumAndCooldownDebounce(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()

	// Single source blocked -> does NOT flip state or announce.
	evts, err := env.svc.EvaluateGFWChecks(ctx, "cn-probe-1", 10, "US-LAX", []GFWCheckResult{
		{NodeKey: "srv-10:443", Reachable: false, Error: "timeout"},
	})
	if err != nil {
		t.Fatalf("eval 1: %v", err)
	}
	if len(evts) != 0 || len(env.announcer.list()) != 0 {
		t.Fatalf("single source should not trigger consensus")
	}

	// Duplicate report from SAME source still counts as 1 distinct source.
	evts, _ = env.svc.EvaluateGFWChecks(ctx, "cn-probe-1", 10, "US-LAX", []GFWCheckResult{
		{NodeKey: "srv-10:443", Reachable: false, Error: "timeout"},
	})
	if len(evts) != 0 {
		t.Fatalf("same source duplicate should not reach quorum")
	}

	// Second distinct source blocked -> quorum reached -> blocked + announced!
	evts, err = env.svc.EvaluateGFWChecks(ctx, "cn-probe-2", 10, "US-LAX", []GFWCheckResult{
		{NodeKey: "srv-10:443", Reachable: false, Error: "reset"},
	})
	if err != nil {
		t.Fatalf("eval 2: %v", err)
	}
	if len(evts) != 1 || evts[0].Action != "blocked" || !evts[0].Announced {
		t.Fatalf("expected blocked announced event, got %+v", evts)
	}

	// Immediate recovery inside 15m cooldown window -> debounced (no flap announce).
	env.advance(5 * time.Minute)
	_, _ = env.svc.EvaluateGFWChecks(ctx, "cn-probe-1", 10, "US-LAX", []GFWCheckResult{
		{NodeKey: "srv-10:443", Reachable: true, LatencyMs: 42},
	})
	evts, _ = env.svc.EvaluateGFWChecks(ctx, "cn-probe-2", 10, "US-LAX", []GFWCheckResult{
		{NodeKey: "srv-10:443", Reachable: true, LatencyMs: 48},
	})
	if len(evts) != 0 {
		t.Fatalf("expected recovery inside cooldown window to be debounced, got %+v", evts)
	}

	// After cooldown expires -> quorum reachable transitions back to normal + announces recovered exactly once.
	env.advance(15 * time.Minute)
	evtsR1, err := env.svc.EvaluateGFWChecks(ctx, "cn-probe-1", 10, "US-LAX", []GFWCheckResult{
		{NodeKey: "srv-10:443", Reachable: true, LatencyMs: 40},
	})
	if err != nil {
		t.Fatalf("eval recover 1: %v", err)
	}
	evtsR2, err := env.svc.EvaluateGFWChecks(ctx, "cn-probe-2", 10, "US-LAX", []GFWCheckResult{
		{NodeKey: "srv-10:443", Reachable: true, LatencyMs: 44},
	})
	if err != nil {
		t.Fatalf("eval recover 2: %v", err)
	}
	allRecover := append(evtsR1, evtsR2...)
	if len(allRecover) != 1 || allRecover[0].Action != "recovered" || !allRecover[0].Announced {
		t.Fatalf("expected exactly 1 recovered announced event, got %+v", allRecover)
	}

	anns := env.announcer.list()
	if len(anns) != 2 || anns[0].Action != "blocked" || anns[1].Action != "recovered" {
		t.Fatalf("unexpected announcements: %+v", anns)
	}
}

func TestZeroIdleSchedulerLifecycle(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()

	before := runtime.NumGoroutine()
	if err := env.svc.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if env.svc.SchedulerRunning() {
		t.Fatalf("expected scheduler stopped when schedule_enabled=false")
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("expected zero extra goroutines when disabled (before=%d after=%d)", before, after)
	}

	// Enable scheduler -> spawns exactly 1 loop.
	on := true
	interval := 60
	if _, err := env.svc.UpdateSettings(ctx, PortalSettingsUpdate{
		ScheduleEnabled:     &on,
		ScheduleIntervalSec: &interval,
	}); err != nil {
		t.Fatalf("enable scheduler: %v", err)
	}
	if !env.svc.SchedulerRunning() {
		t.Fatalf("expected scheduler running when enabled")
	}

	// Disable scheduler -> stops and WaitGroup exits cleanly.
	off := false
	if _, err := env.svc.UpdateSettings(ctx, PortalSettingsUpdate{
		ScheduleEnabled: &off,
	}); err != nil {
		t.Fatalf("disable scheduler: %v", err)
	}
	if env.svc.SchedulerRunning() {
		t.Fatalf("expected scheduler stopped after disable")
	}
	time.Sleep(20 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+1 {
		t.Fatalf("scheduler goroutine leaked (before=%d after=%d)", before, after)
	}
}

func TestWSMaxClientsAndCloseRace(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	if err := EnsureSchema(context.Background(), db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	svc := NewService(Deps{
		DB:             db,
		MaxWSClients:   2,
		WSPushInterval: 50 * time.Millisecond,
	})
	rawTok, _, err := svc.RotateToken(context.Background())
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	userRepo := stubUserRepo{users: map[string]auth.User{"admin": {Username: "admin", Role: "admin"}}}
	tokenStore := auth.NewTokenStore(time.Hour)
	mux := http.NewServeMux()
	RegisterRoutes(mux, tokenStore, userRepo, svc)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/public/probe-ws"
	hdr := http.Header{}
	hdr.Set(HeaderProbeToken, rawTok)

	c1, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial 1: %v", err)
	}
	defer c1.Close()
	c2, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial 2: %v", err)
	}
	defer c2.Close()

	// Third connection must be rejected with 503 Service Unavailable.
	c3, resp, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err == nil {
		_ = c3.Close()
		t.Fatalf("expected 3rd ws connection to be rejected at MaxWSClients=2")
	}
	if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected HTTP 503 at WS cap, got resp=%v err=%v", resp, err)
	}

	// Concurrent Stop() and reserve() attempts must not race or panic.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if svc.wsHub.reserve() {
				svc.wsHub.releaseReservation()
			}
		}()
	}
	svc.Stop()
	wg.Wait()
	if svc.wsHub.reserve() {
		t.Fatalf("expected reserve() to return false after Stop()")
	}
}
