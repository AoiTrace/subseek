package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/ledger"
)

func TestTrafficLedgerRoutesIDORAndCSV(t *testing.T) {
	env := newW4TestEnv(t)
	ctx := context.Background()

	billSvc := billing.NewService(billing.NewSQLStore(env.db), nil)
	pkg, _ := billSvc.CreatePackage(ctx, billing.Package{Name: "L", TrafficLimitBytes: 10000, Enabled: true})
	aliceUP, _ := billSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "alice", PackageID: pkg.ID})
	bobUP, _ := billSvc.BindUserPackage(ctx, billing.BindUserPackageRequest{Username: "bob", PackageID: pkg.ID})

	now := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)
	ledSvc := ledger.NewService(ledger.NewSQLStore(env.db), nil, ledger.WithClock(func() time.Time { return now }))
	_ = ledSvc.IngestStatsReport(ctx, ledger.StatsReport{
		ServerID: 1, WindowStart: now.Add(-10 * time.Second), WindowEnd: now,
		UserDeltas: []ledger.UserDelta{
			{Email: aliceUP.CredentialEmail, InboundTag: "vless-hk", UpBytes: 100, DownBytes: 200, BilledBytes: 300, OnlineIPs: []string{"1.1.1.1"}},
			{Email: bobUP.CredentialEmail, InboundTag: "vless-hk", UpBytes: 400, DownBytes: 500, BilledBytes: 900, OnlineIPs: []string{"114.80.1.2"}},
		},
		InboundDeltas: []ledger.InboundDelta{{Tag: "vless-hk", UpBytes: 500, DownBytes: 700}},
		NICDelta:      ledger.NICDelta{RXBytes: 800, TXBytes: 600},
	})

	RegisterTrafficLedgerRoutes(env.mux, env.tokens, env.userRepo, ledSvc)

	// Non-admin blocked from admin ledger & dashboard endpoints.
	for _, path := range []string{
		"/api/traffic-ledger?dimension=server",
		"/api/traffic-ledger/export.csv?dimension=user",
		"/api/traffic-dashboard/overview",
		"/api/traffic-dashboard/quota-forecast",
		"/api/traffic-dashboard/renewal-calendar",
		"/api/traffic-dashboard/node-treemap",
	} {
		if rec := doJSONReq(env.mux, http.MethodGet, path, env.aliceToken, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for user on %s, got %d", path, rec.Code)
		}
	}

	// Regular user querying /api/user/traffic-ledger?username=bob MUST only receive own (alice) rows!
	rec := doJSONReq(env.mux, http.MethodGet, "/api/user/traffic-ledger?dimension=user&username=bob", env.aliceToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("user ledger status %d: %s", rec.Code, rec.Body.String())
	}
	var page ledger.LedgerPage
	_ = json.Unmarshal(rec.Body.Bytes(), &page)
	if len(page.Rows) != 1 || page.Rows[0].Username != "alice" {
		t.Fatalf("IDOR leak in user ledger: got %+v", page.Rows)
	}

	// Regular user passing bob's user_package_id -> 403!
	if rec := doJSONReq(env.mux, http.MethodGet, "/api/user/traffic-ledger?user_package_id="+strconv.FormatInt(bobUP.ID, 10), env.aliceToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-user user_package_id, got %d", rec.Code)
	}

	// Regular user requesting unattributed NIC reconciliation dimension -> 403!
	if rec := doJSONReq(env.mux, http.MethodGet, "/api/user/traffic-ledger?dimension=unattributed", env.aliceToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for user unattributed dimension, got %d", rec.Code)
	}

	// Admin CSV export returns UTF-8 BOM + CSV content-type + unattributed reconciliation data.
	rec = doJSONReq(env.mux, http.MethodGet, "/api/traffic-ledger/export.csv?dimension=unattributed", env.adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin csv status %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/csv") {
		t.Fatalf("unexpected content-type: %s", ct)
	}
	if !strings.HasPrefix(rec.Body.String(), "\xEF\xBB\xBF") || !strings.Contains(rec.Body.String(), "200") {
		t.Fatalf("unexpected csv body: %q", rec.Body.String())
	}
}
