package speedbench

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/AoiTrace/subseek/internal/auth"
)

type fakeNodes struct {
	list []NodeInfo
}

func (n fakeNodes) GetNode(_ context.Context, nodeID int64) (NodeInfo, error) {
	for _, it := range n.list {
		if it.ID == nodeID {
			return it, nil
		}
	}
	return NodeInfo{}, ErrNotFound
}

func (n fakeNodes) ListNodes(_ context.Context) ([]NodeInfo, error) {
	return n.list, nil
}

type fakeLocalRunner struct {
	delay time.Duration
	calls atomic.Int32
	fn    func(ctx context.Context, req ProbeRequest) (ProbeResult, error)
}

func (r *fakeLocalRunner) Run(ctx context.Context, req ProbeRequest) (ProbeResult, error) {
	r.calls.Add(1)
	if r.delay > 0 {
		select {
		case <-ctx.Done():
			return ProbeResult{}, ctx.Err()
		case <-time.After(r.delay):
		}
	}
	if r.fn != nil {
		return r.fn(ctx, req)
	}
	return ProbeResult{
		DownMbps:         float64(req.Threads)*12.5 + float64(req.PacketSizeMB),
		LatencySamplesMs: []int64{220, 44, 40},
		Bytes:            int64(req.PacketSizeMB) * 1024 * 1024,
		DurationMs:       int64(req.DurationSec) * 1000,
		EgressIP:         "198.51.100.42",
		EgressLocation:   "SG · Singapore · DemoISP",
	}, nil
}

type fakeHomeTesters struct {
	online map[int64]bool
	mu     sync.Mutex
	calls  []int64
}

func (h *fakeHomeTesters) ListTesters(_ context.Context) ([]HomeTesterInfo, error) {
	return []HomeTesterInfo{
		{ID: 1, Name: "Home-CT-GZ", Online: h.online[1]},
		{ID: 2, Name: "Home-CU-BJ", Online: h.online[2]},
	}, nil
}

func (h *fakeHomeTesters) IsOnline(testerID int64) bool {
	return h.online[testerID]
}

func (h *fakeHomeTesters) Dispatch(_ context.Context, testerID int64, req ProbeRequest) (ProbeResult, error) {
	h.mu.Lock()
	h.calls = append(h.calls, testerID)
	h.mu.Unlock()
	return ProbeResult{
		DownMbps:         320.5,
		LatencySamplesMs: []int64{180, 34, 30},
		EgressIP:         "203.0.113.88",
		EgressLocation:   "JP · Tokyo",
		Bytes:            int64(req.PacketSizeMB) * 1024 * 1024,
		DurationMs:       8000,
	}, nil
}

type fakeAuthUsers struct{}

func (fakeAuthUsers) GetUser(_ context.Context, username string) (auth.User, error) {
	role := "user"
	if username == "admin" {
		role = "admin"
	}
	return auth.User{Username: username, Role: role, IsActive: true}, nil
}

func openBenchDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "bench.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;`); err != nil {
		t.Fatalf("pragma: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestTrimmedCloudflareLatencyAndLiveProbe(t *testing.T) {
	cases := []struct {
		name    string
		samples []int64
		want    int64
	}{
		{"drop slowest cold start", []int64{250, 42, 38}, 40},
		{"ignore failed sample", []int64{-1, 55, 45}, 50},
		{"single valid sample", []int64{-1, 77, -1}, 77},
		{"all failed", []int64{-1, -1, -1}, -1},
		{"empty", nil, -1},
	}
	for _, tc := range cases {
		if got := TrimmedCloudflareLatency(tc.samples); got != tc.want {
			t.Fatalf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			time.Sleep(40 * time.Millisecond) // simulate cold-start TLS/proxy spike
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	avg, raw, err := MeasureCloudflare204(context.Background(), srv.Client(), srv.URL, 3, 2*time.Second)
	if err != nil {
		t.Fatalf("MeasureCloudflare204: %v", err)
	}
	if hits.Load() != 3 || len(raw) != 3 {
		t.Fatalf("expected 3 samples, got hits=%d raw=%v", hits.Load(), raw)
	}
	if avg >= raw[0] {
		t.Fatalf("expected cold-start trimmed avg (%d) < first slow sample (%d) raw=%v", avg, raw[0], raw)
	}
}

func TestBatchValidationQueueCancelAndHistory(t *testing.T) {
	db := openBenchDB(t)
	runner := &fakeLocalRunner{}
	testers := &fakeHomeTesters{online: map[int64]bool{1: true, 2: false}}
	nodes := fakeNodes{list: []NodeInfo{
		{ID: 1, Name: "HK-01", Protocol: "vless", Enabled: true},
		{ID: 2, Name: "JP-02", Protocol: "trojan", Enabled: true},
		{ID: 3, Name: "US-03", Protocol: "ss", Enabled: true},
	}}

	svc, err := NewService(context.Background(), Deps{
		DB: db, Nodes: nodes, Testers: testers, LocalRunner: runner,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Shutdown()

	if svc.ActiveBatchWorkers() != 0 {
		t.Fatalf("expected 0 idle workers")
	}

	// Invalid thread / packet size must fail cleanly.
	if _, err := svc.CreateAndStartBatch(context.Background(), BatchCreateRequest{NodeIDs: []int64{1}, Threads: 4}, "admin"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected invalid thread error, got %v", err)
	}
	if _, err := svc.CreateAndStartBatch(context.Background(), BatchCreateRequest{NodeIDs: []int64{1}, PacketSizeMB: 3}, "admin"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected invalid packet size error, got %v", err)
	}
	if _, err := svc.CreateAndStartBatch(context.Background(), BatchCreateRequest{NodeIDs: []int64{1}, Source: SourceHomeTester, TesterID: 2}, "admin"); !errors.Is(err, ErrTesterOffline) {
		t.Fatalf("expected offline tester error, got %v", err)
	}

	// Every valid thread tier (1/8/16/32/64) and packet size (1/2/4/8/16) succeeds.
	for i, th := range ValidThreads {
		mb := ValidPacketSizesMB[i]
		job, err := svc.CreateAndStartBatch(context.Background(), BatchCreateRequest{
			NodeIDs: []int64{1}, Threads: th, PacketSizeMB: mb, DurationSec: 8,
		}, "admin")
		if err != nil {
			t.Fatalf("thread=%d mb=%d failed: %v", th, mb, err)
		}
		waitForBatchDone(t, svc, job.ID)
	}

	// Home tester dispatch records trimmed latency (180, 34, 30 -> 32).
	hJob, err := svc.CreateAndStartBatch(context.Background(), BatchCreateRequest{
		NodeIDs: []int64{2}, Source: SourceHomeTester, TesterID: 1, Threads: 16, PacketSizeMB: 8,
	}, "admin")
	if err != nil {
		t.Fatalf("home tester batch failed: %v", err)
	}
	hDone := waitForBatchDone(t, svc, hJob.ID)
	if hDone.Items[0].LatencyMs != 32 || hDone.Items[0].EgressIP != "203.0.113.88" {
		t.Fatalf("unexpected home tester item result: %+v", hDone.Items[0])
	}

	// History query returns chronological entries for node 1 (5 entries).
	hist, err := svc.ListHistory(context.Background(), 1, 30)
	if err != nil || len(hist) != 5 {
		t.Fatalf("expected 5 history entries for node 1, got %d err=%v", len(hist), err)
	}
	if hist[0].Threads != 1 || hist[4].Threads != 64 || hist[0].LatencyMs != 42 {
		t.Fatalf("unexpected history ordering/trimming: first=%+v last=%+v", hist[0], hist[4])
	}

	// Cancellation test with slow runner.
	slowRunner := &fakeLocalRunner{delay: 120 * time.Millisecond}
	slowSvc, err := NewService(context.Background(), Deps{DB: db, Nodes: nodes, LocalRunner: slowRunner})
	if err != nil {
		t.Fatalf("slow NewService: %v", err)
	}
	defer slowSvc.Shutdown()
	cJob, err := slowSvc.CreateAndStartBatch(context.Background(), BatchCreateRequest{
		NodeIDs: []int64{1, 2, 3}, Threads: 8, PacketSizeMB: 4,
	}, "admin")
	if err != nil {
		t.Fatalf("create slow batch: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	if _, err := slowSvc.CancelBatch(context.Background(), cJob.ID); err != nil {
		t.Fatalf("CancelBatch: %v", err)
	}
	cDone := waitForBatchDone(t, slowSvc, cJob.ID)
	if cDone.Status != BatchCancelled || slowSvc.ActiveBatchWorkers() != 0 {
		t.Fatalf("expected cancelled batch and 0 workers, got status=%s workers=%d", cDone.Status, slowSvc.ActiveBatchWorkers())
	}
}

func waitForBatchDone(t *testing.T, svc *Service, batchID string) BatchJob {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		job, err := svc.GetBatch(context.Background(), batchID)
		if err != nil {
			t.Fatalf("GetBatch(%s): %v", batchID, err)
		}
		if job.Status != BatchPending && job.Status != BatchRunning {
			return job
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("batch %s did not finish in time", batchID)
	return BatchJob{}
}

func TestMyersDiffAccuracyAndMultiFormatRender(t *testing.T) {
	before := "line1\nline2\nline3\nline4\n"
	after := "line1\nline2-mod\nline3\nline3.5\nline4\n"
	diff := ComputeLineDiff(before, after, 1)

	// Reconstruct both sides strictly from diff lines to prove mathematical correctness.
	var recBefore, recAfter []string
	for _, l := range diff.Lines {
		switch l.Kind {
		case DiffEqual:
			recBefore = append(recBefore, l.Content)
			recAfter = append(recAfter, l.Content)
		case DiffDelete:
			recBefore = append(recBefore, l.Content)
		case DiffInsert:
			recAfter = append(recAfter, l.Content)
		}
	}
	if strings.Join(recBefore, "\n")+"\n" != before {
		t.Fatalf("before reconstruction mismatch: %v", recBefore)
	}
	if strings.Join(recAfter, "\n")+"\n" != after {
		t.Fatalf("after reconstruction mismatch: %v", recAfter)
	}
	if diff.Stats.AddedLines != 2 || diff.Stats.RemovedLines != 1 || diff.Stats.UnchangedLines != 3 {
		t.Fatalf("unexpected diff stats: %+v", diff.Stats)
	}
	if len(diff.Hunks) != 1 || !strings.Contains(diff.Unified, "+line3.5") {
		t.Fatalf("unexpected unified diff: %s", diff.Unified)
	}

	db := openBenchDB(t)
	svc, err := NewService(context.Background(), Deps{DB: db})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Shutdown()

	for _, format := range []string{"clash", "sing-box", "surge", "loon", "quantumult-x"} {
		res, err := svc.ComputeTemplateDiff(context.Background(), TemplateRenderRequest{
			Format:      format,
			SampleCount: 3,
		})
		if err != nil {
			t.Fatalf("ComputeTemplateDiff(%s): %v", format, err)
		}
		if res.Stats.InjectedNodes != 3 || res.Stats.ProxyGroupCount < 1 || res.Stats.RuleCount < 1 {
			t.Fatalf("unexpected stats for %s: %+v", format, res.Stats)
		}
		if res.Stats.AddedLines == 0 || len(res.Hunks) == 0 {
			t.Fatalf("expected non-empty diff for %s", format)
		}
	}
}

func TestSpeedbenchHTTPRoutes(t *testing.T) {
	db := openBenchDB(t)
	svc, err := NewService(context.Background(), Deps{
		DB:          db,
		Nodes:       fakeNodes{list: []NodeInfo{{ID: 1, Name: "SG-1", Protocol: "vless", Enabled: true}}},
		LocalRunner: &fakeLocalRunner{},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Shutdown()

	tokenStore := auth.NewTokenStore(time.Hour)
	adminTok, _, _ := tokenStore.Issue("admin")
	userTok, _, _ := tokenStore.Issue("alice")
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, tokenStore, fakeAuthUsers{})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Non-admin rejected with 403.
	reqUser, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/admin/speedbench/meta", nil)
	reqUser.Header.Set(auth.AuthHeader, userTok)
	respUser, _ := http.DefaultClient.Do(reqUser)
	_ = respUser.Body.Close()
	if respUser.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d", respUser.StatusCode)
	}

	// Admin meta & template diff succeed.
	reqMeta, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/admin/speedbench/meta", nil)
	reqMeta.Header.Set(auth.AuthHeader, adminTok)
	respMeta, _ := http.DefaultClient.Do(reqMeta)
	var meta struct {
		ThreadsOptions []int `json:"threads_options"`
		PacketSizesMB  []int `json:"packet_sizes_mb"`
	}
	_ = json.NewDecoder(respMeta.Body).Decode(&meta)
	_ = respMeta.Body.Close()
	if len(meta.ThreadsOptions) != 5 || len(meta.PacketSizesMB) != 5 {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	reqDiff, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/admin/speedbench/template-diff",
		bytes.NewBufferString(`{"format":"clash","sample_count":2}`))
	reqDiff.Header.Set(auth.AuthHeader, adminTok)
	respDiff, _ := http.DefaultClient.Do(reqDiff)
	var diff DiffResult
	_ = json.NewDecoder(respDiff.Body).Decode(&diff)
	_ = respDiff.Body.Close()
	if respDiff.StatusCode != http.StatusOK || diff.Stats.InjectedNodes != 2 {
		t.Fatalf("unexpected diff response: status=%d stats=%+v", respDiff.StatusCode, diff.Stats)
	}
}

func TestSpeedbenchTestURLSSRFValidation(t *testing.T) {
	db := openBenchDB(t)
	nodes := fakeNodes{list: []NodeInfo{{ID: 1, Name: "SG-1", Protocol: "vless", Enabled: true}}}
	runner := &fakeLocalRunner{}

	svcStrict, err := NewService(context.Background(), Deps{
		DB:          db,
		Nodes:       nodes,
		LocalRunner: runner,
	})
	if err != nil {
		t.Fatalf("NewService strict: %v", err)
	}
	defer svcStrict.Shutdown()

	badURLs := []string{
		"ftp://example.com/file.bin",
		"file:///etc/passwd",
		"http://127.0.0.1:8080/dl",
		"http://[::1]:8080/dl",
		"http://10.0.0.1/dl",
		"http://172.16.0.5/dl",
		"http://192.168.1.10/dl",
		"http://169.254.169.254/latest/meta-data",
		"http://100.64.0.1/dl",
		"http://localhost/dl",
		"http://metadata.google.internal/",
	}
	for _, u := range badURLs {
		if _, err := svcStrict.CreateAndStartBatch(context.Background(), BatchCreateRequest{
			NodeIDs: []int64{1}, Threads: 8, PacketSizeMB: 4, TestURL: u,
		}, "admin"); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("expected SSRF rejection for test_url=%q, got %v", u, err)
		}
	}

	// Explicit AllowPrivateTestURL allows local httptest server for tests.
	svcTest, err := NewService(context.Background(), Deps{
		DB:                  db,
		Nodes:               nodes,
		LocalRunner:         runner,
		AllowPrivateTestURL: true,
	})
	if err != nil {
		t.Fatalf("NewService allow private: %v", err)
	}
	defer svcTest.Shutdown()

	job, err := svcTest.CreateAndStartBatch(context.Background(), BatchCreateRequest{
		NodeIDs: []int64{1}, Threads: 8, PacketSizeMB: 4, TestURL: "http://127.0.0.1:18080/dl",
	}, "admin")
	if err != nil {
		t.Fatalf("expected allowed loopback URL when AllowPrivateTestURL=true, got %v", err)
	}
	waitForBatchDone(t, svcTest, job.ID)
}
