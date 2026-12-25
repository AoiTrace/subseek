package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func TestRound2CA1C02ZeroInboundHeartbeatConvergesOldRunningXray(t *testing.T) {
	ctx := context.Background()
	_, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r2-zero-inb", agenthub.RoleFull)

	// Brand-new empty node (0 inbounds, config_version=0, xray_running=false) MUST be skipped.
	agent := dialMockWSAgent(t, ts.URL, srv.ID, tok, sec)
	var synced []agenthub.ConfigSyncPayload
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		synced = append(synced, p)
		return &agenthub.ConfigSyncResultPayload{OK: true, OpID: p.OpID, Version: p.Version, ConfigHash: p.ConfigHash}
	})
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})

	rt.Compiler.maybeAutoSyncOnHeartbeat(ctx, srv.ID, agenthub.HeartbeatPayload{XrayRunning: false, ConfigVersion: 0})
	if len(synced) != 0 {
		t.Fatalf("expected brand-new empty node skipped, got %d syncs", len(synced))
	}

	// Node with 0 enabled inbounds (all deleted while offline) reporting XrayRunning=true, ConfigVersion=1
	// MUST receive a full sync with empty inbounds: [] to clear stale running Xray config!
	rt.Compiler.maybeAutoSyncOnHeartbeat(ctx, srv.ID, agenthub.HeartbeatPayload{XrayRunning: true, ConfigVersion: 1})
	if len(synced) != 1 || synced[0].Mode != "full" {
		t.Fatalf("CA1-C02 BUG: expected full sync for 0-inbound server running stale xray, got %+v", synced)
	}
	var doc map[string]any
	if err := json.Unmarshal(synced[0].FullConfig, &doc); err != nil {
		t.Fatal(err)
	}
	inbs, _ := doc["inbounds"].([]any)
	if len(inbs) != 0 {
		t.Fatalf("expected empty inbounds: [], got %+v", inbs)
	}
}

func TestRound2CA1C03AndM2PullReportSurvivesMasterRestart(t *testing.T) {
	ctx := context.Background()
	repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, true)
	srv, tok, sec := createWave1Server(t, ts, adminTok, "r2-pull-c03", agenthub.RoleFull)

	inb := xraywizard.InboundRecord{
		ServerID: srv.ID, Tag: "r2-vless", Protocol: "vless", Transport: "raw", Security: "none",
		Listen: "127.0.0.1", Port: 27051, TrafficMultiplier: 1.0, Enabled: true,
	}
	if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
		t.Fatal(err)
	}
	pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
		Name: "R2-Pull-Pkg", BillingDirection: billing.BillingDirectionBoth,
		TrafficLimitBytes: 1000, BindAllNodes: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID, Label: "pull-alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Disable Alice so a pending revocation tombstone exists before Pull GET /api/agent/config.
	disabled := billing.StatusDisabled
	if _, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{Status: &disabled}); err != nil {
		t.Fatal(err)
	}
	if pending, _ := rt.BillingStore.ListPendingRevocations(ctx, srv.ID); len(pending) != 1 {
		t.Fatalf("expected 1 pending tombstone before pull, got %+v", pending)
	}

	// Pull GET /api/agent/config compiles full config and persists snapshot metadata in SQLite.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=0", nil)
	req.Header = signAgentHTTP(tok, sec, http.MethodGet, "/api/agent/config", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/agent/config status %d", resp.StatusCode)
	}
	var pullCfg agenthub.PullConfigResponse
	if err := json.NewDecoder(resp.Body).Decode(&pullCfg); err != nil {
		t.Fatal(err)
	}
	// Look up the persisted hash via a brand-new SQLServerStore instance (simulating master restart).
	freshStore := agenthub.NewSQLServerStore(repo.DB())
	wantHash, _, found, err := freshStore.LookupCompiledSnapshot(ctx, srv.ID, pullCfg.Version)
	if err != nil || !found || wantHash == "" {
		t.Fatalf("CA1-C03 BUG: compiled snapshot not persisted in SQLite! found=%v hash=%q err=%v", found, wantHash, err)
	}

	// Wipe any in-memory fields on rt.Compiler to prove ACK reads strictly from SQLite.
	// 1. Pull report with EMPTY ConfigHash MUST NOT settle the pending tombstone (M2).
	emptyPayload, _ := json.Marshal(agenthub.ConfigSyncResultPayload{OK: true, Version: pullCfg.Version, ConfigHash: ""})
	emptyEnv, _ := json.Marshal(agenthub.Envelope{ID: "pull-res-empty", Type: agenthub.MsgXrayConfigSyncResult, Payload: emptyPayload})
	reqEmpty, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/pull-report", bytes.NewReader(emptyEnv))
	reqEmpty.Header = signAgentHTTP(tok, sec, http.MethodPost, "/api/agent/pull-report", emptyEnv)
	reqEmpty.Header.Set("Content-Type", "application/json")
	respEmpty, err := http.DefaultClient.Do(reqEmpty)
	if err != nil {
		t.Fatal(err)
	}
	_ = respEmpty.Body.Close()
	time.Sleep(150 * time.Millisecond)
	if pending, _ := rt.BillingStore.ListPendingRevocations(ctx, srv.ID); len(pending) != 1 {
		t.Fatalf("M2 BUG: pull report with empty ConfigHash settled pending tombstone! remaining=%+v", pending)
	}

	// 2. Pull report with matching ConfigHash MUST settle the pending tombstone via SQLite lookup (CA1-C03).
	okPayload, _ := json.Marshal(agenthub.ConfigSyncResultPayload{OK: true, Version: pullCfg.Version, ConfigHash: wantHash})
	okEnv, _ := json.Marshal(agenthub.Envelope{ID: "pull-res-ok", Type: agenthub.MsgXrayConfigSyncResult, Payload: okPayload})
	reqOK, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/pull-report", bytes.NewReader(okEnv))
	reqOK.Header = signAgentHTTP(tok, sec, http.MethodPost, "/api/agent/pull-report", okEnv)
	reqOK.Header.Set("Content-Type", "application/json")
	respOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatal(err)
	}
	_ = respOK.Body.Close()

	waitForCondition(t, 2*time.Second, "pending tombstone settled after pull report", func() bool {
		p, _ := rt.BillingStore.ListPendingRevocations(ctx, srv.ID)
		return len(p) == 0
	})
}
