package handler

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/AoiTrace/subseek/internal/ratelimit"
)

func TestRateLimitRoutesAdminOnlyAndCRUD(t *testing.T) {
	env := newW4TestEnv(t)
	svc := ratelimit.NewService(ratelimit.NewSQLStore(env.db), nil)
	RegisterRateLimitRoutes(env.mux, env.tokens, env.userRepo, svc)

	// Non-admin rejected on all ratelimit endpoints.
	for _, path := range []string{"/api/admin/ratelimit/rules", "/api/admin/ratelimit/audits", "/api/admin/ratelimit/active"} {
		if rec := doJSONReq(env.mux, http.MethodGet, path, env.aliceToken, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on %s for non-admin, got %d", path, rec.Code)
		}
	}

	// Admin creates, lists, updates, and deletes a global sustained rule.
	rec := doJSONReq(env.mux, http.MethodPost, "/api/admin/ratelimit/rules", env.adminToken, ratelimit.Rule{
		Scope: ratelimit.ScopeGlobal, Mode: ratelimit.ModeSustained,
		ThresholdMbps: 100, SustainSeconds: 30, LimitMbps: 20, DurationSeconds: 300, CooldownSeconds: 60, Enabled: true,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create rule status %d: %s", rec.Code, rec.Body.String())
	}
	var created ratelimit.Rule
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	created.LimitMbps = 15
	rec = doJSONReq(env.mux, http.MethodPut, "/api/admin/ratelimit/rules/"+strconv.FormatInt(created.ID, 10), env.adminToken, created)
	if rec.Code != http.StatusOK {
		t.Fatalf("update rule status %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(env.mux, http.MethodGet, "/api/admin/ratelimit/rules", env.adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list rules status %d", rec.Code)
	}

	rec = doJSONReq(env.mux, http.MethodDelete, "/api/admin/ratelimit/rules/"+strconv.FormatInt(created.ID, 10), env.adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete rule status %d", rec.Code)
	}
}
