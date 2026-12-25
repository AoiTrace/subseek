package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func createTestServerID(t *testing.T, mux *http.ServeMux, adminTok, name string) int64 {
	t.Helper()
	rec := doServerJSONReq(mux, http.MethodPost, "/api/servers", adminTok, map[string]any{
		"name": name, "host": "203.0.113.10", "role": "full", "comm_mode": "ws",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create server %s: got %d %s", name, rec.Code, rec.Body.String())
	}
	var out struct {
		Server agenthub.ServerRecord `json:"server"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode server: %v", err)
	}
	return out.Server.ID
}

func inboundPayload(serverID int64, tag string, port int) map[string]any {
	return map[string]any{
		"server_id": serverID,
		"build": map[string]any{
			"tag":       tag,
			"remark":    "test inbound",
			"port":      port,
			"protocol":  "vless",
			"transport": "raw",
			"security":  "none",
		},
	}
}

func TestRound10DuplicateInboundTagReturns409(t *testing.T) {
	mux, _, adminTok, _, _, _ := setupW3HandlerTest(t)
	srv1 := createTestServerID(t, mux, adminTok, "srv-1")
	srv2 := createTestServerID(t, mux, adminTok, "srv-2")

	// Create first inbound on srv1.
	r1 := doServerJSONReq(mux, http.MethodPost, "/api/xray/inbounds", adminTok, inboundPayload(srv1, "vless-dup", 1443))
	if r1.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating first inbound, got %d: %s", r1.Code, r1.Body.String())
	}

	// Duplicate (srv1, "vless-dup") MUST return 409 Conflict, not 500.
	rDup := doServerJSONReq(mux, http.MethodPost, "/api/xray/inbounds", adminTok, inboundPayload(srv1, "vless-dup", 1444))
	if rDup.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate (server_id, tag), got %d: %s", rDup.Code, rDup.Body.String())
	}

	// Same tag on a DIFFERENT server MUST succeed with 201 Created.
	rOther := doServerJSONReq(mux, http.MethodPost, "/api/xray/inbounds", adminTok, inboundPayload(srv2, "vless-dup", 1443))
	if rOther.Code != http.StatusCreated {
		t.Fatalf("expected 201 for same tag on different server, got %d: %s", rOther.Code, rOther.Body.String())
	}

	// Create second inbound on srv1, then PUT rename to "vless-dup" -> MUST return 409 Conflict.
	r2 := doServerJSONReq(mux, http.MethodPost, "/api/xray/inbounds", adminTok, inboundPayload(srv1, "vless-other", 1445))
	if r2.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating second inbound, got %d: %s", r2.Code, r2.Body.String())
	}
	var created2 struct {
		Inbound xraywizard.InboundRecord `json:"inbound"`
	}
	if err := json.Unmarshal(r2.Body.Bytes(), &created2); err != nil {
		t.Fatalf("decode inbound 2: %v", err)
	}
	rRename := doServerJSONReq(mux, http.MethodPut, fmt.Sprintf("/api/xray/inbounds/%d", created2.Inbound.ID), adminTok, inboundPayload(srv1, "vless-dup", 1445))
	if rRename.Code != http.StatusConflict {
		t.Fatalf("expected 409 on PUT duplicate (server_id, tag), got %d: %s", rRename.Code, rRename.Body.String())
	}
}

func TestRound10DuplicateLoadBalancerTagReturns409(t *testing.T) {
	mux, _, adminTok, _, _, _ := setupW3HandlerTest(t)

	r1 := doServerJSONReq(mux, http.MethodPost, "/api/xray/load-balancers", adminTok, map[string]any{
		"tag": "lb-hk", "name": "HK LB", "strategy": "roundRobin", "selector": []string{"out-1"}, "enabled": true,
	})
	if r1.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", r1.Code, r1.Body.String())
	}
	rDup := doServerJSONReq(mux, http.MethodPost, "/api/xray/load-balancers", adminTok, map[string]any{
		"tag": "lb-hk", "name": "HK LB Dup", "strategy": "roundRobin", "selector": []string{"out-2"}, "enabled": true,
	})
	if rDup.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate load balancer tag, got %d: %s", rDup.Code, rDup.Body.String())
	}

	r2 := doServerJSONReq(mux, http.MethodPost, "/api/xray/load-balancers", adminTok, map[string]any{
		"tag": "lb-jp", "name": "JP LB", "strategy": "roundRobin", "selector": []string{"out-3"}, "enabled": true,
	})
	if r2.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", r2.Code, r2.Body.String())
	}
	var lb2 xraywizard.LoadBalancerRecord
	_ = json.Unmarshal(r2.Body.Bytes(), &lb2)
	rRename := doServerJSONReq(mux, http.MethodPut, fmt.Sprintf("/api/xray/load-balancers/%d", lb2.ID), adminTok, map[string]any{
		"tag": "lb-hk", "name": "JP LB", "strategy": "roundRobin", "selector": []string{"out-3"}, "enabled": true,
	})
	if rRename.Code != http.StatusConflict {
		t.Fatalf("expected 409 on PUT duplicate load balancer tag, got %d: %s", rRename.Code, rRename.Body.String())
	}
}

func TestRound10DuplicateServerGroupNameReturns409(t *testing.T) {
	mux, _, adminTok, _, _, _ := setupW3HandlerTest(t)

	r1 := doServerJSONReq(mux, http.MethodPost, "/api/server-groups", adminTok, map[string]any{
		"name": "asia", "description": "Asia nodes",
	})
	if r1.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", r1.Code, r1.Body.String())
	}
	rDup := doServerJSONReq(mux, http.MethodPost, "/api/server-groups", adminTok, map[string]any{
		"name": "asia", "description": "Dup Asia",
	})
	if rDup.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate server group name, got %d: %s", rDup.Code, rDup.Body.String())
	}

	r2 := doServerJSONReq(mux, http.MethodPost, "/api/server-groups", adminTok, map[string]any{
		"name": "europe", "description": "EU nodes",
	})
	if r2.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", r2.Code, r2.Body.String())
	}
	var g2 agenthub.ServerGroupRecord
	_ = json.Unmarshal(r2.Body.Bytes(), &g2)
	rRename := doServerJSONReq(mux, http.MethodPut, fmt.Sprintf("/api/server-groups/%d", g2.ID), adminTok, map[string]any{
		"name": "asia", "description": "EU nodes",
	})
	if rRename.Code != http.StatusConflict {
		t.Fatalf("expected 409 on PUT duplicate server group name, got %d: %s", rRename.Code, rRename.Body.String())
	}
}
