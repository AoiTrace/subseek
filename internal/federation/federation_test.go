package federation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type testEncryptor struct{}

func (testEncryptor) Encrypt(p string) (string, error) {
	return "enc:" + base64.StdEncoding.EncodeToString([]byte(p)), nil
}
func (testEncryptor) Decrypt(c string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(c, "enc:"))
	return string(b), err
}

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "fed.db")
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if err := EnsureSchema(context.Background(), db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return db
}

func TestFederationEndToEndSecurityAndLifecycle(t *testing.T) {
	ctx := context.Background()
	ownerDB := newTestDB(t)
	consumerDB := newTestDB(t)

	ownerSvc, err := NewService(Deps{
		DB:            ownerDB,
		Encryptor:     testEncryptor{},
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("owner NewService: %v", err)
	}
	defer ownerSvc.Close()

	ownerMux := http.NewServeMux()
	ownerSvc.RegisterRoutes(ownerMux, func(h http.Handler) http.Handler { return h })
	ownerServer := httptest.NewServer(ownerMux)
	defer ownerServer.Close()

	// 1. Validate prefix enforcement and create share grant (only hash stored in DB).
	if _, err := ownerSvc.CreateShare(ctx, CreateShareRequest{
		Name:               "BadPrefix",
		ServerID:           1,
		FixedInboundPrefix: "BAD_NO_DASH",
	}); err == nil {
		t.Fatalf("expected invalid prefix error")
	}

	created, err := ownerSvc.CreateShare(ctx, CreateShareRequest{
		Name:               "Tokyo Shared Package",
		ShareType:          ShareTypePackage,
		ServerID:           10,
		FixedInboundPrefix: "myx-",
		TrafficLimitBytes:  1024 * 1024,
		ServerMultiplier:   2.0,
		MaxUpMbps:          200,
		MaxDownMbps:        500,
		MaxInbounds:        1,
		PortStart:          20000,
		PortEnd:            20010,
		AllowedProtocols:   []string{"vless", "trojan"},
	})
	if err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	rawToken := created.Token
	if !strings.HasPrefix(rawToken, "sfed_") {
		t.Fatalf("unexpected token format: %s", rawToken)
	}

	// Ensure plaintext token is never persisted in DB.
	var storedHash, storedPrefix string
	if err := ownerDB.QueryRowContext(ctx, `SELECT token_hash, token_prefix FROM federation_shares WHERE id = ?`, created.Share.ID).
		Scan(&storedHash, &storedPrefix); err != nil {
		t.Fatalf("query token_hash: %v", err)
	}
	if storedHash == rawToken || storedHash != HashToken(rawToken) {
		t.Fatalf("expected SHA-256 hash stored, got %s", storedHash)
	}

	// 2. Anti-resharing: mark server 99 as federated and verify CreateShare refuses.
	if err := ownerSvc.MarkServerFederated(ctx, 99, 1); err != nil {
		t.Fatalf("MarkServerFederated: %v", err)
	}
	if _, err := ownerSvc.CreateShare(ctx, CreateShareRequest{
		Name:               "Forbidden Reshare",
		ServerID:           99,
		FixedInboundPrefix: "rs-",
	}); err != ErrReshareForbidden {
		t.Fatalf("expected ErrReshareForbidden, got %v", err)
	}

	// 3. Consumer handshake + encrypted CRUD against Owner httptest.Server.
	consumerSvc, err := NewService(Deps{
		DB:            consumerDB,
		Encryptor:     testEncryptor{},
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("consumer NewService: %v", err)
	}
	defer consumerSvc.Close()

	peer, err := consumerSvc.CreatePeer(ctx, CreatePeerRequest{
		Name:               "Upstream Tokyo",
		OwnerURL:           ownerServer.URL,
		Token:              rawToken,
		FixedInboundPrefix: "myx-",
		SyncEnabled:        false,
	})
	if err != nil {
		t.Fatalf("CreatePeer: %v", err)
	}
	if peer.Status != "connected" || !peer.IsFederated || peer.OwnerPubKey == "" {
		t.Fatalf("unexpected peer state after handshake: %+v", peer)
	}

	// 4. Create valid prefixed inbound over X25519+HKDF+AES-256-GCM.
	inb, err := consumerSvc.PeerUpsertInbound(ctx, peer.ID, http.MethodPost, Inbound{
		Tag:       "myx-tokyo-vless",
		Protocol:  "vless",
		Transport: "raw",
		Security:  "reality",
		Port:      20001,
	})
	if err != nil {
		t.Fatalf("PeerUpsertInbound valid: %v", err)
	}
	if inb.Tag != "myx-tokyo-vless" {
		t.Fatalf("unexpected inbound tag: %s", inb.Tag)
	}

	// 5. Security boundary: forbidden prefix ("other-"), port out of range, disallowed protocol, max_inbounds.
	if _, err := consumerSvc.PeerUpsertInbound(ctx, peer.ID, http.MethodPost, Inbound{
		Tag: "other-hijack", Protocol: "vless", Port: 20002,
	}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 prefix violation, got %v", err)
	}
	if _, err := consumerSvc.PeerUpsertInbound(ctx, peer.ID, http.MethodPost, Inbound{
		Tag: "myx-bad-port", Protocol: "vless", Port: 443,
	}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 port violation, got %v", err)
	}
	if _, err := consumerSvc.PeerUpsertInbound(ctx, peer.ID, http.MethodPost, Inbound{
		Tag: "myx-bad-proto", Protocol: "shadowsocks", Port: 20003,
	}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 protocol violation, got %v", err)
	}
	if _, err := consumerSvc.PeerUpsertInbound(ctx, peer.ID, http.MethodPost, Inbound{
		Tag: "myx-exceed-count", Protocol: "trojan", Port: 20004,
	}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 max_inbounds violation, got %v", err)
	}

	// 6. Incremental user sync & traffic query.
	if err := consumerSvc.PeerSyncUsers(ctx, peer.ID, []UserCredential{
		{InboundTag: "myx-tokyo-vless", Email: "alice@fed", UUID: "11111111-1111-1111-1111-111111111111", Protocol: "vless", Enabled: true},
	}); err != nil {
		t.Fatalf("PeerSyncUsers: %v", err)
	}
	if err := ownerSvc.RecordShareTraffic(ctx, created.Share.ID, 100000, 100000); err != nil {
		t.Fatalf("RecordShareTraffic: %v", err)
	}
	traffic, err := consumerSvc.PeerGetTraffic(ctx, peer.ID)
	if err != nil {
		t.Fatalf("PeerGetTraffic: %v", err)
	}
	if traffic.TrafficBilledBytes != 400000 { // (100k + 100k) * 2.0 multiplier
		t.Fatalf("expected billed 400000, got %d", traffic.TrafficBilledBytes)
	}

	// 7. Forbidden non-whitelisted /api/child/* endpoints.
	ts := fmt.Sprintf("%d", time.Now().UTC().Unix())
	nonce, _ := GenerateNonce()
	req, _ := http.NewRequest(http.MethodPost, ownerServer.URL+"/api/child/ops/exec", bytes.NewReader([]byte(`{}`)))
	req.Header.Set(HeaderFedToken, rawToken)
	req.Header.Set(HeaderFedTimestamp, ts)
	req.Header.Set(HeaderFedNonce, nonce)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("ops/exec probe: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on /api/child/ops/exec, got %d", resp.StatusCode)
	}

	// 8. Replay attack detection on handshake using identical nonce.
	_, cPub, _ := GenerateX25519KeyPair()
	hsBody, _ := json.Marshal(HandshakeRequest{ConsumerPub: cPub, Prefix: "myx-"})
	nonce2, _ := GenerateNonce()
	for i := range 2 {
		r, _ := http.NewRequest(http.MethodPost, ownerServer.URL+"/api/child/handshake", bytes.NewReader(hsBody))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(HeaderFedToken, rawToken)
		r.Header.Set(HeaderFedTimestamp, fmt.Sprintf("%d", time.Now().UTC().Unix()))
		r.Header.Set(HeaderFedNonce, nonce2)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("handshake attempt %d: %v", i, err)
		}
		_ = res.Body.Close()
		if i == 0 && res.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on first handshake, got %d", res.StatusCode)
		}
		if i == 1 && res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 replay rejection, got %d", res.StatusCode)
		}
	}

	// 8b. Regression: GET & DELETE /api/child/* must carry a valid reqKey HMAC bound to method + requestURI.
	ownerPub, err := DecodePublicKey(peer.OwnerPubKey)
	if err != nil {
		t.Fatalf("DecodePublicKey owner: %v", err)
	}
	sendSigned := func(method, reqURI, signedURI, authOverride string, forgeClientPub bool) int {
		priv, cPub, _ := GenerateX25519KeyPair()
		nonceH, _ := GenerateNonce()
		nonceB, _ := decodeNonceHex(nonceH)
		remotePub := ownerPub
		if forgeClientPub {
			// Attacker generates their own random keypair instead of knowing ownerPub.
			_, fakePubB64, _ := GenerateX25519KeyPair()
			remotePub, _ = DecodePublicKey(fakePubB64)
		}
		reqKey, _, err := DeriveSessionKeys(priv, remotePub, nonceB)
		if err != nil {
			t.Fatalf("DeriveSessionKeys: %v", err)
		}
		tsH := fmt.Sprintf("%d", time.Now().UTC().Unix())
		r, _ := http.NewRequest(method, ownerServer.URL+reqURI, nil)
		r.Header.Set(HeaderFedToken, rawToken)
		r.Header.Set(HeaderFedTimestamp, tsH)
		r.Header.Set(HeaderFedNonce, nonceH)
		r.Header.Set(HeaderFedClientPub, cPub)
		if authOverride != "<omit>" {
			if authOverride != "" {
				r.Header.Set(HeaderFedAuth, authOverride)
			} else {
				r.Header.Set(HeaderFedAuth, ComputeRequestMAC(reqKey, requestAAD(method, signedURI, tsH, nonceH)))
			}
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("sendSigned %s %s: %v", method, reqURI, err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if code := sendSigned(http.MethodDelete, "/api/child/inbounds?tag=myx-tokyo-vless", "/api/child/inbounds?tag=myx-tokyo-vless", "<omit>", false); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when X-Subseek-Fed-Auth omitted on DELETE, got %d", code)
	}
	if code := sendSigned(http.MethodDelete, "/api/child/inbounds?tag=myx-tokyo-vless", "/api/child/inbounds?tag=myx-other", "", false); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when ?tag= tampered on DELETE, got %d", code)
	}
	if code := sendSigned(http.MethodDelete, "/api/child/inbounds?tag=myx-tokyo-vless", "/api/child/inbounds?tag=myx-tokyo-vless", "", true); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when X-Subseek-Fed-Client-Pub forged without ownerPub MAC, got %d", code)
	}
	if code := sendSigned(http.MethodGet, "/api/child/status", "/api/child/status", "<omit>", false); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when X-Subseek-Fed-Auth omitted on GET, got %d", code)
	}
	if code := sendSigned(http.MethodGet, "/api/child/status", "/api/child/status", "", true); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when X-Subseek-Fed-Client-Pub forged on GET, got %d", code)
	}
	// Ensure inbound is still intact after rejected tampered DELETEs.
	listAfterTamper, err := consumerSvc.PeerListInbounds(ctx, peer.ID)
	if err != nil || len(listAfterTamper) != 1 {
		t.Fatalf("expected inbound intact after tampered DELETEs, got len=%d err=%v", len(listAfterTamper), err)
	}

	// 9. One-click revoke + cleanup immediately invalidates token and wipes prefixed inbounds.
	deleted, err := ownerSvc.RevokeShare(ctx, created.Share.ID, true)
	if err != nil {
		t.Fatalf("RevokeShare: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("expected 1 cleaned inbound, got %d", deleted)
	}
	if _, err := consumerSvc.PeerListInbounds(ctx, peer.ID); err == nil {
		t.Fatalf("expected error after token revocation")
	}
}

func TestFederationIdleZeroGoroutines(t *testing.T) {
	db := newTestDB(t)
	before := runtime.NumGoroutine()
	svc, err := NewService(Deps{DB: db, Encryptor: testEncryptor{}, AllowLoopback: true})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.StartSyncIfNeeded(context.Background()); err != nil {
		t.Fatalf("StartSyncIfNeeded: %v", err)
	}
	after := runtime.NumGoroutine()
	svc.Close()
	if after > before {
		t.Fatalf("expected no background goroutines when no peers enabled (before=%d after=%d)", before, after)
	}
}
