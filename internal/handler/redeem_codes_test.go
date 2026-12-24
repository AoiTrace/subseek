package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AoiTrace/subseek/internal/billing"
)

func TestRedeemCodeRoutesAuthAndIDOR(t *testing.T) {
	env := newW4TestEnv(t)
	svc := billing.NewService(billing.NewSQLStore(env.db), nil)
	RegisterRedeemCodeRoutes(env.mux, env.tokens, env.userRepo, svc)

	pkg, err := svc.CreatePackage(context.Background(), billing.Package{
		Name: "VIP", TrafficLimitBytes: 1000, DurationDays: 30, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create pkg: %v", err)
	}
	aliceUP, err := svc.BindUserPackage(context.Background(), billing.BindUserPackageRequest{
		Username: "alice", PackageID: pkg.ID,
	})
	if err != nil {
		t.Fatalf("bind alice: %v", err)
	}

	// Non-admin cannot create or list redeem codes.
	if rec := doJSONReq(env.mux, http.MethodGet, "/api/admin/redeem-codes", env.aliceToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for user listing redeem codes, got %d", rec.Code)
	}

	// Admin generates a renew code.
	rec := doJSONReq(env.mux, http.MethodPost, "/api/admin/redeem-codes", env.adminToken, billing.GenerateRedeemCodesRequest{
		Code: "RENEW-VIP-1", Purpose: billing.RedeemPurposeRenew, DurationDays: 30, TrafficBytes: 2000, MaxUses: 1,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin generate status %d: %s", rec.Code, rec.Body.String())
	}

	// Bob attempts to spoof username="alice" and renew alice's package -> MUST return 403!
	rec = doJSONReq(env.mux, http.MethodPost, "/api/user/redeem", env.bobToken, map[string]any{
		"code":            "RENEW-VIP-1",
		"username":        "alice",
		"user_package_id": aliceUP.ID,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for spoofed cross-user redeem, got %d: %s", rec.Code, rec.Body.String())
	}

	// Alice can still redeem it (failed IDOR did NOT consume it).
	rec = doJSONReq(env.mux, http.MethodPost, "/api/user/redeem", env.aliceToken, map[string]any{
		"code":            "RENEW-VIP-1",
		"user_package_id": aliceUP.ID,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice redeem status %d: %s", rec.Code, rec.Body.String())
	}
	var res billing.RedeemResult
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.UserPackage == nil || res.UserPackage.Username != "alice" {
		t.Fatalf("unexpected redeem result: %+v", res)
	}
}
