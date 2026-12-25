package agenthub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"
)

func seedCustomServer(t *testing.T, store *SQLServerStore, enc *AESGCMEncryptor, name, role, commMode, xrayMode string) (*ServerRecord, string, string) {
	t.Helper()
	rawToken, tokenHash, prefix, err := GenerateToken()
	if err != nil {
		t.Fatalf("gen token: %v", err)
	}
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatalf("gen secret: %v", err)
	}
	encSecret, err := enc.Encrypt(secret)
	if err != nil {
		t.Fatalf("encrypt secret: %v", err)
	}
	rec := &ServerRecord{
		Name:          name,
		Host:          "203.0.113.50",
		Role:          role,
		CommMode:      commMode,
		XrayMode:      xrayMode,
		TokenHash:     tokenHash,
		TokenPrefix:   prefix,
		HMACSecretEnc: encSecret,
		Status:        StatusOffline,
		ConfigVersion: 1,
	}
	if err := store.CreateServer(context.Background(), rec); err != nil {
		t.Fatalf("create server: %v", err)
	}
	return rec, rawToken, secret
}

func TestRound10PullConfigMarksOnlineAndPopulatesVersions(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedCustomServer(t, store, enc, "pull-full", RoleFull, CommPull, XrayEmbedded)

	if srv.Status != StatusOffline || srv.LastSeenAt != nil {
		t.Fatalf("expected newly seeded pull server offline with nil last_seen_at, got status=%s last_seen=%v", srv.Status, srv.LastSeenAt)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/config?version=0&agent_version=0.1.0&xray_version=embedded-xray/26.10.21&xray_mode=embedded", nil)
	req.Header = signHeaders(rawTok, secret, http.MethodGet, "/api/agent/config", nil, time.Now(), "r10pull0000000000000000000000001")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/agent/config: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	got, err := store.GetServerByID(ctx, srv.ID)
	if err != nil {
		t.Fatalf("GetServerByID: %v", err)
	}
	if got.Status != StatusOnline {
		t.Fatalf("expected pull server status=%q, got %q", StatusOnline, got.Status)
	}
	if got.AgentVersion != "0.1.0" {
		t.Fatalf("expected agent_version=%q, got %q", "0.1.0", got.AgentVersion)
	}
	if got.XrayVersion != "embedded-xray/26.10.21" {
		t.Fatalf("expected xray_version=%q, got %q", "embedded-xray/26.10.21", got.XrayVersion)
	}
	if got.XrayMode != XrayEmbedded {
		t.Fatalf("expected xray_mode=%q, got %q", XrayEmbedded, got.XrayMode)
	}
	if got.LastSeenAt == nil || got.LastSeenAt.IsZero() {
		t.Fatalf("expected last_seen_at populated, got %v", got.LastSeenAt)
	}

	snap, ok := hub.GetLiveSnapshot(srv.ID)
	if !ok {
		t.Fatalf("expected live snapshot present for pull server %d", srv.ID)
	}
	if snap.Status != StatusOnline || snap.XrayMode != XrayEmbedded || snap.LastSeenAt.IsZero() {
		t.Fatalf("unexpected live snapshot: %+v", snap)
	}
}

func TestRound10PullAndHeartbeatGuardXrayModeAndNonXrayRoles(t *testing.T) {
	ctx := context.Background()
	_, store, enc, ts := setupTestHub(t)

	cases := []struct {
		name         string
		role         string
		initialMode  string
		reportedMode string
		reportedXray string
		wantMode     string
		wantXray     string
	}{
		{
			name:         "disabled_pull_ignores_embedded_override",
			role:         RoleFull,
			initialMode:  XrayDisabled,
			reportedMode: XrayEmbedded,
			reportedXray: "embedded-xray/26.10.21",
			wantMode:     XrayDisabled,
			wantXray:     "embedded-xray/26.10.21",
		},
		{
			name:         "monitor_only_pull_ignores_embedded_override",
			role:         RoleMonitorOnly,
			initialMode:  XrayEmbedded,
			reportedMode: XrayEmbedded,
			reportedXray: "embedded-xray/26.10.21",
			wantMode:     XrayEmbedded,
			wantXray:     "embedded-xray/26.10.21",
		},
		{
			name:         "lite_landing_pull_ignores_external_override",
			role:         RoleLiteLanding,
			initialMode:  XrayEmbedded,
			reportedMode: XrayExternal,
			reportedXray: "external-xray/26.10.21",
			wantMode:     XrayEmbedded,
			wantXray:     "external-xray/26.10.21",
		},
		{
			name:         "full_pull_rejects_bogus_mode",
			role:         RoleFull,
			initialMode:  XrayEmbedded,
			reportedMode: "bogus",
			reportedXray: "embedded-xray/26.10.21",
			wantMode:     XrayEmbedded,
			wantXray:     "embedded-xray/26.10.21",
		},
		{
			name:         "full_pull_rejects_disabled_mode",
			role:         RoleFull,
			initialMode:  XrayExternal,
			reportedMode: XrayDisabled,
			reportedXray: "external-xray/26.10.21",
			wantMode:     XrayExternal,
			wantXray:     "external-xray/26.10.21",
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, rawTok, secret := seedCustomServer(t, store, enc, tc.name, tc.role, CommPull, tc.initialMode)
			path := "/api/agent/config"
			query := "?version=0&agent_version=0.2.0&xray_version=" + tc.reportedXray + "&xray_mode=" + tc.reportedMode
			req, _ := http.NewRequest(http.MethodGet, ts.URL+path+query, nil)
			nonce := "r10guard00000000000000000000000" + string(rune('a'+i))
			req.Header = signHeaders(rawTok, secret, http.MethodGet, path, nil, time.Now(), nonce)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("GET /api/agent/config: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("expected 200, got %d", resp.StatusCode)
			}

			got, err := store.GetServerByID(ctx, srv.ID)
			if err != nil {
				t.Fatalf("GetServerByID: %v", err)
			}
			if got.Status != StatusOnline {
				t.Fatalf("expected status=%q, got %q", StatusOnline, got.Status)
			}
			if got.AgentVersion != "0.2.0" {
				t.Fatalf("expected agent_version=%q, got %q", "0.2.0", got.AgentVersion)
			}
			if got.XrayMode != tc.wantMode {
				t.Fatalf("expected xray_mode=%q, got %q", tc.wantMode, got.XrayMode)
			}
			if got.XrayVersion != tc.wantXray {
				t.Fatalf("expected xray_version=%q, got %q", tc.wantXray, got.XrayVersion)
			}
		})
	}
}

func TestRound10HTTPHeartbeatPersistsVersionsAndColdBootRegister(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)
	srv, rawTok, secret := seedCustomServer(t, store, enc, "http-ext", RoleFull, CommHTTP, XrayExternal)

	regCh := make(chan RegisterPayload, 1)
	hub.OnAgentRegister(func(serverID int64, reg RegisterPayload) {
		if serverID == srv.ID {
			regCh <- reg
		}
	})

	body, _ := json.Marshal(map[string]any{
		"agent_version":  "0.1.5",
		"xray_version":   "external-xray/26.10.21",
		"xray_mode":      "bogus",
		"config_version": 0,
		"xray_running":   true,
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/heartbeat", bytes.NewReader(body))
	req.Header = signHeaders(rawTok, secret, http.MethodPost, "/api/agent/heartbeat", body, time.Now(), "r10hb000000000000000000000000001")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/agent/heartbeat: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	got, err := store.GetServerByID(ctx, srv.ID)
	if err != nil {
		t.Fatalf("GetServerByID: %v", err)
	}
	if got.Status != StatusOnline {
		t.Fatalf("expected status=%q, got %q", StatusOnline, got.Status)
	}
	if got.AgentVersion != "0.1.5" {
		t.Fatalf("expected agent_version=%q, got %q", "0.1.5", got.AgentVersion)
	}
	if got.XrayVersion != "external-xray/26.10.21" {
		t.Fatalf("expected xray_version=%q, got %q", "external-xray/26.10.21", got.XrayVersion)
	}
	if got.XrayMode != XrayExternal {
		t.Fatalf("expected bogus xray_mode ignored and kept %q, got %q", XrayExternal, got.XrayMode)
	}
	if got.LastSeenAt == nil || got.LastSeenAt.IsZero() {
		t.Fatalf("expected last_seen_at populated")
	}

	select {
	case reg := <-regCh:
		if reg.AgentVersion != "0.1.5" || reg.XrayVersion != "external-xray/26.10.21" {
			t.Fatalf("expected cold-boot RegisterPayload versions populated, got %+v", reg)
		}
		if reg.XrayMode != XrayExternal {
			t.Fatalf("expected cold-boot RegisterPayload xray_mode=%q, got %q", XrayExternal, reg.XrayMode)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cold-boot OnAgentRegister callback")
	}
}

func TestRound10HTTPCommandsAndStatsReportsTouchPresence(t *testing.T) {
	ctx := context.Background()
	hub, store, enc, ts := setupTestHub(t)

	// 1. GET /api/agent/commands marks HTTP server online in SQLite + snapshot.
	srvCmd, tokCmd, secCmd := seedCustomServer(t, store, enc, "http-cmd", RoleFull, CommHTTP, XrayExternal)
	cmdReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/agent/commands", nil)
	cmdReq.Header = signHeaders(tokCmd, secCmd, http.MethodGet, "/api/agent/commands", nil, time.Now(), "r10cmd00000000000000000000000001")
	cmdResp, err := http.DefaultClient.Do(cmdReq)
	if err != nil {
		t.Fatalf("GET /api/agent/commands: %v", err)
	}
	_ = cmdResp.Body.Close()
	if cmdResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", cmdResp.StatusCode)
	}
	gotCmd, _ := store.GetServerByID(ctx, srvCmd.ID)
	if gotCmd.Status != StatusOnline || gotCmd.LastSeenAt == nil {
		t.Fatalf("expected HTTP commands poll to mark online with last_seen_at, got status=%q last_seen=%v", gotCmd.Status, gotCmd.LastSeenAt)
	}
	if snap, ok := hub.GetLiveSnapshot(srvCmd.ID); !ok || snap.Status != StatusOnline || snap.LastSeenAt.IsZero() {
		t.Fatalf("expected HTTP commands poll to update snapshot, ok=%v snap=%+v", ok, snap)
	}

	// 2. POST /api/agent/pull-report and /api/agent/report keep status=online and last_seen_at fresh inside MaxOpenConns(1).
	for i, tc := range []struct {
		name     string
		commMode string
		path     string
		reportID string
		nonce    string
	}{
		{"pull_report", CommPull, "/api/agent/pull-report", "r10-pr-1", "r10rep00000000000000000000000001"},
		{"http_report", CommHTTP, "/api/agent/report", "r10-hr-1", "r10rep00000000000000000000000002"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, rawTok, secret := seedCustomServer(t, store, enc, tc.name, RoleFull, tc.commMode, XrayEmbedded)
			repRaw, _ := json.Marshal(StatsReportPayload{
				ReportID:   tc.reportID,
				UserDeltas: []UserTrafficDelta{{Email: "u1", UpBytes: int64(i + 1), DownBytes: 10}},
			})
			envRaw, _ := json.Marshal(Envelope{ID: "env-" + tc.reportID, Type: MsgStatsReport, Payload: repRaw})
			req, _ := http.NewRequest(http.MethodPost, ts.URL+tc.path, bytes.NewReader(envRaw))
			req.Header = signHeaders(rawTok, secret, http.MethodPost, tc.path, envRaw, time.Now(), tc.nonce)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("POST %s: %v", tc.path, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("expected 200, got %d", resp.StatusCode)
			}
			got, _ := store.GetServerByID(ctx, srv.ID)
			if got.Status != StatusOnline || got.LastSeenAt == nil {
				t.Fatalf("expected %s to mark server online with last_seen_at, got status=%q last_seen=%v", tc.path, got.Status, got.LastSeenAt)
			}
		})
	}

	// 3. Failed stats report rolls back TouchServerPresence atomically so status stays offline.
	t.Run("stats_report_rollback_keeps_offline", func(t *testing.T) {
		srv, rawTok, secret := seedCustomServer(t, store, enc, "rollback-srv", RoleFull, CommPull, XrayEmbedded)
		hub.OnStatsReportE(func(_ context.Context, serverID int64, _ StatsReportPayload) error {
			if serverID == srv.ID {
				return errors.New("injected callback failure")
			}
			return nil
		})
		repRaw, _ := json.Marshal(StatsReportPayload{
			ReportID:   "r10-rb-1",
			UserDeltas: []UserTrafficDelta{{Email: "u1", UpBytes: 5, DownBytes: 5}},
		})
		envRaw, _ := json.Marshal(Envelope{ID: "env-r10-rb-1", Type: MsgStatsReport, Payload: repRaw})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/pull-report", bytes.NewReader(envRaw))
		req.Header = signHeaders(rawTok, secret, http.MethodPost, "/api/agent/pull-report", envRaw, time.Now(), "r10rep00000000000000000000000003")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /api/agent/pull-report: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode < 500 {
			t.Fatalf("expected 5xx on callback failure, got %d", resp.StatusCode)
		}
		got, _ := store.GetServerByID(ctx, srv.ID)
		if got.Status != StatusOffline || got.LastSeenAt != nil {
			t.Fatalf("expected rolled-back report to leave server offline with nil last_seen_at, got status=%q last_seen=%v", got.Status, got.LastSeenAt)
		}
	})

	// lite_landing server preserves admin xray_mode and reported xray_version across empty-version heartbeat/register.
	t.Run("lite_landing_heartbeat_preserves_xray_version_and_mode", func(t *testing.T) {
		srv, _, _ := seedCustomServer(t, store, enc, "lite-reg", RoleLiteLanding, CommWS, XrayEmbedded)
		now := time.Now().UTC()
		if err := store.UpdateServerRegister(ctx, srv.ID, "0.1.0", "embedded-xray/26.10.21", XrayExternal, `[]`, 1, now); err != nil {
			t.Fatalf("UpdateServerRegister: %v", err)
		}
		if err := store.UpdateServerHeartbeat(ctx, srv.ID, StatusOnline, "", "", XrayExternal, `{}`, 1, now.Add(time.Second)); err != nil {
			t.Fatalf("UpdateServerHeartbeat: %v", err)
		}
		if err := store.UpdateServerRegister(ctx, srv.ID, "", "", XrayExternal, `[]`, 1, now.Add(2*time.Second)); err != nil {
			t.Fatalf("UpdateServerRegister(empty): %v", err)
		}
		got, err := store.GetServerByID(ctx, srv.ID)
		if err != nil {
			t.Fatalf("GetServerByID: %v", err)
		}
		if got.AgentVersion != "0.1.0" {
			t.Fatalf("expected agent_version preserved as %q, got %q", "0.1.0", got.AgentVersion)
		}
		if got.XrayMode != XrayEmbedded {
			t.Fatalf("expected lite_landing xray_mode preserved as %q, got %q", XrayEmbedded, got.XrayMode)
		}
		if got.XrayVersion != "embedded-xray/26.10.21" {
			t.Fatalf("expected lite_landing xray_version preserved as %q, got %q", "embedded-xray/26.10.21", got.XrayVersion)
		}
	})
}
