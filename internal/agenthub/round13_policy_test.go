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

func TestRound13_C12_03_CommandAllowedAndRequestPointerOpOnXrayDisabled(t *testing.T) {
	hub, store, enc, _ := setupTestHub(t)
	srv, _, _ := seedServer(t, store, enc, RoleFull, CommHTTP)
	srv.XrayMode = XrayDisabled
	if err := store.UpdateServer(context.Background(), srv); err != nil {
		t.Fatal(err)
	}

	// 1. commandAllowedForServer must reject all xray.* ops when xray_mode is disabled.
	for _, op := range []string{OpXrayInstall, OpXrayStart, OpXrayStop, OpXrayRestart, OpXrayUninstall} {
		raw, _ := json.Marshal(OpsExecPayload{TaskID: "t-" + op, Op: op})
		env := Envelope{Type: MsgOpsExec, Payload: raw}
		if commandAllowedForServer(srv, env) {
			t.Errorf("C12-03 BUG: commandAllowedForServer allowed %s on full+disabled", op)
		}
	}
	// Allowed non-xray ops must stay permitted.
	for _, op := range []string{OpNginxReload, OpNginxInstall, OpAgentUpgrade, OpGeodataUpdate} {
		raw, _ := json.Marshal(OpsExecPayload{TaskID: "t-" + op, Op: op})
		env := Envelope{Type: MsgOpsExec, Payload: raw}
		if !commandAllowedForServer(srv, env) {
			t.Errorf("commandAllowedForServer unexpectedly blocked %s on full+disabled", op)
		}
	}

	// 2. RequestCommand must unwrap *OpsExecPayload pointers and reject xray.* immediately with ErrRoleForbidden.
	start := time.Now()
	_, err := hub.RequestCommand(context.Background(), srv.ID, MsgOpsExec, &OpsExecPayload{
		TaskID: "ptr-task",
		Op:     OpXrayRestart,
	}, 2*time.Second)
	if !errors.Is(err, ErrRoleForbidden) {
		t.Fatalf("C12-03 BUG: RequestCommand(*OpsExecPayload xray.restart) got err=%v after %v, want ErrRoleForbidden", err, time.Since(start))
	}
	if time.Since(start) >= 500*time.Millisecond {
		t.Fatalf("C12-03 BUG: RequestCommand took %v, want immediate ErrRoleForbidden", time.Since(start))
	}

	// 3. RequestCommand with *OpsExecPayload non-whitelisted op must fail immediately with ErrOpNotAllowed.
	_, err = hub.RequestCommand(context.Background(), srv.ID, MsgOpsExec, &OpsExecPayload{
		TaskID: "ptr-bad-op",
		Op:     "rm.rf",
	}, 2*time.Second)
	if !errors.Is(err, ErrOpNotAllowed) {
		t.Fatalf("RequestCommand(*OpsExecPayload rm.rf) got err=%v, want ErrOpNotAllowed", err)
	}
}

func TestRound13_R12_01_LongPollDemotionFiltersForbiddenCommands(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srv, tok, sec := seedServer(t, store, enc, RoleFull, CommHTTP)

	type pollRes struct {
		status int
		cmds   []Envelope
		err    error
	}
	resCh := make(chan pollRes, 1)
	go func() {
		path := "/api/agent/commands"
		req, err := http.NewRequest(http.MethodGet, ts.URL+path+"?wait=5", nil)
		if err != nil {
			resCh <- pollRes{err: err}
			return
		}
		for k, v := range signHeaders(tok, sec, http.MethodGet, path, nil, time.Now(), "r13-demote-nonce-0001") {
			req.Header[k] = v
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			resCh <- pollRes{err: err}
			return
		}
		defer resp.Body.Close()
		var body struct {
			Commands []Envelope `json:"commands"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		resCh <- pollRes{status: resp.StatusCode, cmds: body.Commands, err: err}
	}()

	time.Sleep(150 * time.Millisecond)

	// Demote in DB while HandleCommands is parked, then simulate racing enqueued forbidden commands waking waitCh.
	srv.Role = RoleLiteLanding
	srv.XrayMode = XrayDisabled
	if err := store.UpdateServer(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	q := hub.getOrCreateQueue(srv.ID)
	q.push(Envelope{ID: "race-nginx", Type: MsgNginxDeploy, ServerID: srv.ID})
	q.push(Envelope{ID: "race-xray", Type: MsgXrayConfigSync, ServerID: srv.ID})

	select {
	case res := <-resCh:
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.status != http.StatusOK {
			t.Fatalf("unexpected status=%d", res.status)
		}
		for _, env := range res.cmds {
			if env.Type == MsgNginxDeploy || env.Type == MsgXrayConfigSync {
				t.Fatalf("R12-01 BUG: demoted parked long-poll leaked forbidden command %s (cmds=%+v)", env.Type, res.cmds)
			}
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for demoted long-poll")
	}
}

func TestRound13_R12_01_LongPollServerDeletedReturns401(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srv, tok, sec := seedServer(t, store, enc, RoleFull, CommHTTP)

	statusCh := make(chan int, 1)
	go func() {
		path := "/api/agent/commands"
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path+"?wait=5", nil)
		for k, v := range signHeaders(tok, sec, http.MethodGet, path, nil, time.Now(), "r13-delete-nonce-0001") {
			req.Header[k] = v
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			statusCh <- -1
			return
		}
		defer resp.Body.Close()
		statusCh <- resp.StatusCode
	}()

	time.Sleep(150 * time.Millisecond)
	if err := store.DeleteServer(context.Background(), srv.ID); err != nil {
		t.Fatal(err)
	}
	hub.getOrCreateQueue(srv.ID).push(Envelope{ID: "wake-del", Type: MsgNginxDeploy, ServerID: srv.ID})

	select {
	case st := <-statusCh:
		if st != http.StatusUnauthorized {
			t.Fatalf("expected 401 when server deleted during long-poll, got %d", st)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for deleted-server long-poll")
	}
}

func TestRound13_C12_01_NginxDeployResultInlineAndReport(t *testing.T) {
	hub, store, enc, ts := setupTestHub(t)
	srv, tok, sec := seedServer(t, store, enc, RoleFull, CommHTTP)

	if !isInlineRPCReplyType(MsgNginxDeployResult) {
		t.Fatalf("C12-01 BUG: %s must be treated as inline RPC reply type", MsgNginxDeployResult)
	}

	gotCh := make(chan NginxDeployResultPayload, 1)
	hub.OnNginxDeployResult(func(serverID int64, res NginxDeployResultPayload) {
		if serverID == srv.ID {
			gotCh <- res
		}
	})

	payload, _ := json.Marshal(NginxDeployResultPayload{
		OK:         false,
		SiteID:     "site-42",
		RolledBack: true,
		Output:     "nginx: [emerg] syntax error",
		Error:      "config test failed",
	})
	body, _ := json.Marshal(Envelope{
		ID:        "env-nginx-res-1",
		Type:      MsgNginxDeployResult,
		Timestamp: time.Now().Unix(),
		ServerID:  srv.ID,
		Payload:   payload,
	})
	path := "/api/agent/report"
	req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(body))
	for k, v := range signHeaders(tok, sec, http.MethodPost, path, body, time.Now(), "r13-nginx-res-nonce-1") {
		req.Header[k] = v
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/agent/report nginx.deploy_result got status=%d, want 200", resp.StatusCode)
	}

	select {
	case got := <-gotCh:
		if got.OK || got.SiteID != "site-42" || !got.RolledBack || got.Error != "config test failed" {
			t.Fatalf("unexpected NginxDeployResultPayload: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnNginxDeployResult callback")
	}
}
