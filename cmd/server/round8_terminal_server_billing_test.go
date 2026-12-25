package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/nodesync"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func attachAckingWSAgent(t *testing.T, baseURL string, rt *SubseekRuntime, srv agenthub.ServerRecord, tok, sec string) *mockWSAgent {
	t.Helper()
	agent := dialMockWSAgent(t, baseURL, srv.ID, tok, sec)
	agent.setSyncHandler(func(_ agenthub.Envelope, p agenthub.ConfigSyncPayload) *agenthub.ConfigSyncResultPayload {
		return &agenthub.ConfigSyncResultPayload{
			OK:         true,
			OpID:       p.OpID,
			Version:    p.Version,
			ConfigHash: p.ConfigHash,
		}
	})
	waitForCondition(t, 3*time.Second, "ws agent connected", func() bool {
		return rt.Hub.IsServerConnected(srv.ID)
	})
	return agent
}

func countTableRowsForServer(t *testing.T, rt *SubseekRuntime, query string, args ...any) int {
	t.Helper()
	var cnt int
	if err := rt.Compiler.db.QueryRowContext(context.Background(), query, args...).Scan(&cnt); err != nil {
		t.Fatalf("count query %q failed: %v", query, err)
	}
	return cnt
}

func TestRound8R701DeleteOfflineServerSettlesRevocationsAndSyncs(t *testing.T) {
	modes := []string{"http_delete", "server_store_delete", "traffic_repo_delete"}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
			srvOnline, tokOn, secOn := createWave1Server(t, ts, adminTok, "r8-online-"+mode, agenthub.RoleFull)
			srvDead, _, _ := createWave1Server(t, ts, adminTok, "r8-dead-"+mode, agenthub.RoleFull)

			attachAckingWSAgent(t, ts.URL, rt, srvOnline, tokOn, secOn)

			for _, item := range []struct {
				srvID int64
				tag   string
				port  int
			}{
				{srvOnline.ID, "vless-on", 28801},
				{srvDead.ID, "vless-dead", 28802},
			} {
				inb := xraywizard.InboundRecord{
					ServerID: item.srvID, Tag: item.tag, Protocol: "vless", Transport: "raw", Security: "none",
					Listen: "127.0.0.1", Port: item.port, TrafficMultiplier: 1.0, Enabled: true,
				}
				if err := rt.InboundStore.CreateInbound(ctx, &inb); err != nil {
					t.Fatalf("CreateInbound(%s): %v", item.tag, err)
				}
			}

			pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
				Name: "R8-Del-" + mode, TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
			})
			if err != nil {
				t.Fatalf("CreatePackage: %v", err)
			}
			up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
				Username: "alice", PackageID: pkg.ID,
			})
			if err != nil {
				t.Fatalf("BindUserPackage: %v", err)
			}

			disabled := billing.StatusDisabled
			if _, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{
				Status: &disabled,
			}); err != nil {
				t.Fatalf("UpdateUserPackage(disabled): %v", err)
			}

			// Verify precondition: srvDead has unapplied revocation/sync and alice is not synced yet.
			upBefore, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
			if err != nil {
				t.Fatal(err)
			}
			if upBefore.CredentialsSynced {
				t.Fatalf("precondition failed: expected credentials_synced=false while srvDead is offline")
			}
			if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = ? AND status IN ('pending','dispatched','failed')`, srvDead.ID); got == 0 {
				t.Fatalf("precondition failed: expected pending/dispatched/failed revocation on srvDead")
			}
			if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM user_package_server_syncs WHERE server_id = ?`, srvDead.ID); got == 0 {
				t.Fatalf("precondition failed: expected user_package_server_syncs row on srvDead")
			}

			switch mode {
			case "http_delete":
				st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodDelete, "/api/servers/"+itoa64(srvDead.ID), nil)
				if st != http.StatusOK {
					t.Fatalf("DELETE /api/servers/%d status=%d body=%s", srvDead.ID, st, string(raw))
				}
			case "server_store_delete":
				if err := rt.ServerStore.DeleteServer(ctx, srvDead.ID); err != nil {
					t.Fatalf("ServerStore.DeleteServer: %v", err)
				}
			case "traffic_repo_delete":
				if err := repo.DeleteServer(ctx, srvDead.ID); err != nil {
					t.Fatalf("TrafficRepository.DeleteServer: %v", err)
				}
			}

			// Immediate assertions right after delete.
			if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = ?`, srvDead.ID); got != 0 {
				t.Fatalf("R7-01 P1a: expected 0 credential_revocation_tasks for deleted srvDead=%d, got %d", srvDead.ID, got)
			}
			if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM user_package_server_syncs WHERE server_id = ?`, srvDead.ID); got != 0 {
				t.Fatalf("R7-01 P1a: expected 0 user_package_server_syncs for deleted srvDead=%d, got %d", srvDead.ID, got)
			}
			upAfter, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !upAfter.CredentialsSynced {
				t.Fatalf("R7-01 P1a: expected alice credentials_synced=true immediately after deleting srvDead")
			}

			// Across two replay + enforce ticks, zero errors and still fully converged.
			for tick := 1; tick <= 2; tick++ {
				if err := rt.BillingSvc.ReplayPendingRevocations(ctx, 0); err != nil {
					t.Fatalf("tick %d ReplayPendingRevocations returned error: %v", tick, err)
				}
				rep, err := rt.BillingSvc.ScanAndEnforce(ctx)
				if err != nil {
					t.Fatalf("tick %d ScanAndEnforce returned error: %v", tick, err)
				}
				for _, act := range rep.Actions {
					if act.Error != "" {
						t.Fatalf("tick %d ScanAndEnforce action had error: %+v", tick, act)
					}
				}
				upTick, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !upTick.CredentialsSynced {
					t.Fatalf("tick %d expected credentials_synced=true", tick)
				}
			}
		})
	}
}

func TestRound8R701NonXrayRoleAndDisabledModeConvergeAcrossDynamicAndStaticInbounds(t *testing.T) {
	t.Run("demote_role_and_xray_disabled_settle_pending_revocations", func(t *testing.T) {
		cases := []struct {
			name     string
			newRole  string
			newMode  string
			useSocks bool
		}{
			{name: "lite_landing", newRole: agenthub.RoleLiteLanding, newMode: agenthub.XrayEmbedded},
			{name: "monitor_only", newRole: agenthub.RoleMonitorOnly, newMode: agenthub.XrayDisabled},
			{name: "full_xray_disabled", newRole: agenthub.RoleFull, newMode: agenthub.XrayDisabled, useSocks: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
				srvOnline, tokOn, secOn := createWave1Server(t, ts, adminTok, "r8-on-"+tc.name, agenthub.RoleFull)
				srvDemote, _, _ := createWave1Server(t, ts, adminTok, "r8-dm-"+tc.name, agenthub.RoleFull)

				attachAckingWSAgent(t, ts.URL, rt, srvOnline, tokOn, secOn)

				inbOn := xraywizard.InboundRecord{
					ServerID: srvOnline.ID, Tag: "vless-on", Protocol: "vless", Transport: "raw", Security: "none",
					Listen: "127.0.0.1", Port: 28811, TrafficMultiplier: 1.0, Enabled: true,
				}
				inbDmVless := xraywizard.InboundRecord{
					ServerID: srvDemote.ID, Tag: "vless-dm", Protocol: "vless", Transport: "raw", Security: "none",
					Listen: "127.0.0.1", Port: 28812, TrafficMultiplier: 1.0, Enabled: true,
				}
				if err := rt.InboundStore.CreateInbound(ctx, &inbOn); err != nil {
					t.Fatal(err)
				}
				if err := rt.InboundStore.CreateInbound(ctx, &inbDmVless); err != nil {
					t.Fatal(err)
				}
				if tc.useSocks {
					inbDmSocks := xraywizard.InboundRecord{
						ServerID: srvDemote.ID, Tag: "socks-dm", Protocol: "socks", Transport: "raw", Security: "none",
						Listen: "127.0.0.1", Port: 28813, SettingsJSON: `{"auth":"password","accounts":[]}`,
						TrafficMultiplier: 1.0, Enabled: true,
					}
					if err := rt.InboundStore.CreateInbound(ctx, &inbDmSocks); err != nil {
						t.Fatal(err)
					}
				}
				if err := rt.NodeSyncer.SyncInbound(ctx, inbDmVless.ID); err != nil {
					t.Fatalf("SyncInbound: %v", err)
				}
				if err := rt.ServerStore.MarkServerDirty(ctx, srvDemote.ID, "xray_full", "stale"); err != nil {
					t.Fatal(err)
				}
				if err := rt.ServerStore.MarkServerDirty(ctx, srvDemote.ID, "ratelimit", "stale"); err != nil {
					t.Fatal(err)
				}

				pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
					Name: "R8-DM-" + tc.name, TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
					Username: "alice", PackageID: pkg.ID,
				})
				if err != nil {
					t.Fatal(err)
				}
				disabled := billing.StatusDisabled
				if _, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{
					Status: &disabled,
				}); err != nil {
					t.Fatal(err)
				}
				if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = ? AND status IN ('pending','dispatched','failed')`, srvDemote.ID); got == 0 {
					t.Fatalf("precondition failed: expected pending/dispatched/failed revocations on srvDemote")
				}

				// Demote via PUT /api/servers/{id}.
				st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPut, "/api/servers/"+itoa64(srvDemote.ID), map[string]any{
					"name":      srvDemote.Name,
					"host":      srvDemote.Host,
					"role":      tc.newRole,
					"comm_mode": agenthub.CommWS,
					"xray_mode": tc.newMode,
				})
				if st != http.StatusOK {
					t.Fatalf("PUT /api/servers/%d status=%d body=%s", srvDemote.ID, st, string(raw))
				}

				if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = ? AND status IN ('pending','dispatched','failed')`, srvDemote.ID); got != 0 {
					t.Fatalf("R7-01 P1b: expected 0 unapplied revocations after demotion, got %d", got)
				}
				if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = ? AND status = ?`, srvDemote.ID, billing.RevocationSuperseded); got == 0 {
					t.Fatalf("R7-01 P1b: expected demoted server revocations marked superseded")
				}
				if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM user_package_server_syncs WHERE server_id = ?`, srvDemote.ID); got != 0 {
					t.Fatalf("R7-01 P1b: expected 0 user_package_server_syncs rows after demotion, got %d", got)
				}
				if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM dirty_sync_servers WHERE server_id = ? AND kind IN ('xray_full','ratelimit')`, srvDemote.ID); got != 0 {
					t.Fatalf("R7-01 P1b: expected dirty_sync_servers cleared after demotion, got %d", got)
				}
				if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM nodes WHERE managed_server_id = ?`, srvDemote.ID); got != 0 {
					t.Fatalf("R7-01 P1b: expected managed nodes removed after demotion, got %d", got)
				}

				upAfter, err := rt.BillingStore.GetUserPackage(ctx, up.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !upAfter.CredentialsSynced {
					t.Fatalf("R7-01 P1b: expected credentials_synced=true after demoting server to %s/%s", tc.newRole, tc.newMode)
				}

				// Replay + ScanAndEnforce must succeed with 0 errors.
				for tick := 1; tick <= 2; tick++ {
					if err := rt.BillingSvc.ReplayPendingRevocations(ctx, 0); err != nil {
						t.Fatalf("tick %d ReplayPendingRevocations: %v", tick, err)
					}
					rep, err := rt.BillingSvc.ScanAndEnforce(ctx)
					if err != nil {
						t.Fatalf("tick %d ScanAndEnforce: %v", tick, err)
					}
					for _, act := range rep.Actions {
						if act.Error != "" {
							t.Fatalf("tick %d ScanAndEnforce error: %+v", tick, act)
						}
					}
				}

				// Active package must also exclude demoted server from subscription nodes and URIs.
				active := billing.StatusActive
				if _, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{
					Status: &active,
				}); err != nil {
					t.Fatal(err)
				}
				subNodes, err := rt.BillingSvc.BuildUserPackageSubscriptionNodes(ctx, up.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, n := range subNodes {
					if n.ServerID == srvDemote.ID {
						t.Fatalf("R7-01 P1b: subscription emitted node on demoted server %d: %+v", srvDemote.ID, n)
					}
				}
				uris, err := nodesync.ListUserInboundURIs(ctx, repo.DB(), nodesync.URIFilter{Username: "alice"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				for _, u := range uris {
					if u.ServerID == srvDemote.ID {
						t.Fatalf("R7-01 P1b: ListUserInboundURIs emitted URI on demoted server %d: %+v", srvDemote.ID, u)
					}
				}
			})
		}
	})

	t.Run("xray_disabled_static_socks_and_dynamic_vless_never_targeted", func(t *testing.T) {
		ctx := context.Background()
		repo, _, adminTok, rt, _, ts := setupWave1TestMaster(t, false)
		srvOnline, tokOn, secOn := createWave1Server(t, ts, adminTok, "r8-xdis-online", agenthub.RoleFull)
		attachAckingWSAgent(t, ts.URL, rt, srvOnline, tokOn, secOn)

		st, raw := doAdminJSON(t, ts.Client(), ts.URL, adminTok, http.MethodPost, "/api/servers", map[string]any{
			"name":      "r8-xdis-target",
			"host":      "127.0.0.1",
			"role":      agenthub.RoleFull,
			"comm_mode": agenthub.CommWS,
			"xray_mode": agenthub.XrayDisabled,
		})
		if st != http.StatusCreated {
			t.Fatalf("create xray_disabled server status=%d body=%s", st, string(raw))
		}
		var created struct {
			Server agenthub.ServerRecord `json:"server"`
		}
		if err := json.Unmarshal(raw, &created); err != nil {
			t.Fatal(err)
		}
		srvDisabled := created.Server

		inbOn := xraywizard.InboundRecord{
			ServerID: srvOnline.ID, Tag: "vless-live", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 28821, TrafficMultiplier: 1.0, Enabled: true,
		}
		inbDisSocks := xraywizard.InboundRecord{
			ServerID: srvDisabled.ID, Tag: "socks-dis", Protocol: "socks", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 28822, SettingsJSON: `{"auth":"password","accounts":[]}`,
			TrafficMultiplier: 1.0, Enabled: true,
		}
		inbDisVless := xraywizard.InboundRecord{
			ServerID: srvDisabled.ID, Tag: "vless-dis", Protocol: "vless", Transport: "raw", Security: "none",
			Listen: "127.0.0.1", Port: 28823, TrafficMultiplier: 1.0, Enabled: true,
		}
		for _, inb := range []*xraywizard.InboundRecord{&inbOn, &inbDisSocks, &inbDisVless} {
			if err := rt.InboundStore.CreateInbound(ctx, inb); err != nil {
				t.Fatal(err)
			}
		}

		pkg, err := rt.BillingSvc.CreatePackage(ctx, billing.Package{
			Name: "R8-XDis", TrafficLimitBytes: 100000, BindAllNodes: true, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		up, err := rt.BillingSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{
			Username: "alice", PackageID: pkg.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !up.CredentialsSynced {
			t.Fatalf("R7-01 P1b Case 2: BindUserPackage left credentials_synced=false due to XrayDisabled server")
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM user_package_server_syncs WHERE server_id = ?`, srvDisabled.ID); got != 0 {
			t.Fatalf("R7-01 P1b Case 2: BindUserPackage created sync rows for XrayDisabled server: %d", got)
		}

		// Runtime subscription nodes and URIs must exclude XrayDisabled server; admin list still sees overrides.
		subNodes, err := rt.BillingSvc.BuildUserPackageSubscriptionNodes(ctx, up.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range subNodes {
			if n.ServerID == srvDisabled.ID {
				t.Fatalf("R7-01 P1b Case 2: runtime subscription emitted XrayDisabled node: %+v", n)
			}
		}
		adminNodes, err := rt.BillingSvc.ListPackageNodesAdmin(ctx, pkg.ID)
		if err != nil {
			t.Fatal(err)
		}
		sawAdminDisabled := false
		for _, n := range adminNodes {
			if n.ServerID == srvDisabled.ID {
				sawAdminDisabled = true
			}
		}
		if !sawAdminDisabled {
			t.Fatalf("expected ListPackageNodesAdmin to keep showing admin config entries for XrayDisabled server")
		}
		uris, err := nodesync.ListUserInboundURIs(ctx, repo.DB(), nodesync.URIFilter{Username: "alice"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range uris {
			if u.ServerID == srvDisabled.ID {
				t.Fatalf("R7-01 P1b Case 2: ListUserInboundURIs emitted URI for XrayDisabled server: %+v", u)
			}
		}

		// Disable user package -> must converge cleanly without "revocation unconfirmed" or failed rows.
		disabled := billing.StatusDisabled
		upDis, err := rt.BillingSvc.UpdateUserPackage(ctx, up.ID, billing.UpdateUserPackageRequest{
			Status: &disabled,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !upDis.CredentialsSynced {
			t.Fatalf("R7-01 P1b Case 2: disable left credentials_synced=false due to XrayDisabled server")
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE server_id = ?`, srvDisabled.ID); got != 0 {
			t.Fatalf("R7-01 P1b Case 2: expected 0 revocations created for XrayDisabled server, got %d", got)
		}
		if got := countTableRowsForServer(t, rt, `SELECT COUNT(*) FROM user_package_server_syncs WHERE server_id = ?`, srvDisabled.ID); got != 0 {
			t.Fatalf("R7-01 P1b Case 2: expected 0 sync rows for XrayDisabled server, got %d", got)
		}
		if err := rt.BillingSvc.ReplayPendingRevocations(ctx, 0); err != nil {
			t.Fatalf("ReplayPendingRevocations: %v", err)
		}
		rep, err := rt.BillingSvc.ScanAndEnforce(ctx)
		if err != nil {
			t.Fatalf("ScanAndEnforce: %v", err)
		}
		for _, act := range rep.Actions {
			if act.Error != "" {
				t.Fatalf("ScanAndEnforce action error: %+v", act)
			}
		}
	})
}

func itoa64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
