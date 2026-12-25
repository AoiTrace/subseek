package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/AoiTrace/subseek/internal/billing"
)

func TestRemediationP105AdminPackageNodesPreservesDisabledOverrideOnBindAll(t *testing.T) {
	env := newW4TestEnv(t)
	ctx := context.Background()
	// Add a second inbound (#2).
	if _, err := env.db.ExecContext(ctx, `INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, port, traffic_multiplier, enabled) VALUES (2, 1, 'vless-vip', 'VIP', 'vless', 8443, 1.0, 1)`); err != nil {
		t.Fatal(err)
	}

	store := billing.NewSQLStore(env.db)
	svc := billing.NewService(store, nil)
	RegisterPackageRoutes(env.mux, env.tokens, env.userRepo, svc)

	// Create bind_all package.
	rec := doJSONReq(env.mux, http.MethodPost, "/api/admin/packages", env.adminToken, billing.Package{
		Name: "AllNodes", BindAllNodes: true, Enabled: true,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create package: %d %s", rec.Code, rec.Body.String())
	}
	var pkg billing.Package
	_ = json.Unmarshal(rec.Body.Bytes(), &pkg)
	pkgIDStr := strconv.FormatInt(pkg.ID, 10)

	// Save explicit override disabling Inbound #2 with multiplier_override=2.5 and custom_name="VIP-2".
	rec = doJSONReq(env.mux, http.MethodPut, "/api/admin/packages/"+pkgIDStr+"/nodes", env.adminToken, map[string]any{
		"nodes": []billing.PackageNodeSetting{
			{InboundID: 2, CustomName: "VIP-2", SortOrder: 5, MultiplierOverride: 2.5, SpeedOverrideMbps: -1, Enabled: false},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT nodes: %d %s", rec.Code, rec.Body.String())
	}

	// Admin GET MUST return Inbound #2 with setting_enabled=false, custom_name="VIP-2", multiplier_override=2.5.
	rec = doJSONReq(env.mux, http.MethodGet, "/api/admin/packages/"+pkgIDStr+"/nodes", env.adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET nodes: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Nodes []billing.InboundNodeInfo `json:"nodes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	var foundInb2 bool
	for _, n := range resp.Nodes {
		if n.InboundID == 2 {
			foundInb2 = true
			if n.SettingEnabled || n.CustomName != "VIP-2" || n.MultiplierOverride != 2.5 {
				t.Fatalf("unexpected inbound #2 override: %+v", n)
			}
		}
	}
	if !foundInb2 {
		t.Fatalf("P1-05 BUG: admin GET /api/admin/packages/%s/nodes hid disabled override for inbound #2: %+v", pkgIDStr, resp.Nodes)
	}

	// Runtime effective nodes query MUST still exclude Inbound #2!
	runtimeNodes, err := svc.ListPackageNodes(ctx, pkg.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range runtimeNodes {
		if n.InboundID == 2 {
			t.Fatalf("runtime ListPackageNodes MUST exclude disabled inbound #2, got %+v", runtimeNodes)
		}
	}
}
