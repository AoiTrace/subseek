package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	_ "modernc.org/sqlite"
)

const testACMESchema = `
CREATE TABLE IF NOT EXISTS acme_certificates (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    domain              TEXT NOT NULL,
    san_domains_json    TEXT NOT NULL DEFAULT '[]',
    provider            TEXT NOT NULL DEFAULT 'letsencrypt' CHECK (provider IN ('letsencrypt','zerossl')),
    key_type            TEXT NOT NULL DEFAULT 'ec256' CHECK (key_type IN ('ec256','ec384','rsa2048','rsa4096')),
    challenge_type      TEXT NOT NULL DEFAULT 'dns01' CHECK (challenge_type IN ('dns01','standalone','webroot')),
    dns_provider        TEXT NOT NULL DEFAULT '',
    dns_credentials_enc TEXT NOT NULL DEFAULT '',
    webroot_path        TEXT NOT NULL DEFAULT '',
    cert_pem_enc        TEXT NOT NULL DEFAULT '',
    key_pem_enc         TEXT NOT NULL DEFAULT '',
    issuer              TEXT NOT NULL DEFAULT '',
    fingerprint_sha256  TEXT NOT NULL DEFAULT '',
    not_before          DATETIME,
    not_after           DATETIME,
    auto_renew          INTEGER NOT NULL DEFAULT 1,
    renew_before_days   INTEGER NOT NULL DEFAULT 30,
    status              TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','issued','renewing','failed','revoked')),
    last_error          TEXT NOT NULL DEFAULT '',
    deploy_targets_json TEXT NOT NULL DEFAULT '[]',
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_acme_domain ON acme_certificates(domain);`

// mockACMEServer implements a minimal RFC 8555 ACME v2 directory compatible with golang.org/x/crypto/acme.
type mockACMEServer struct {
	srv         *httptest.Server
	caKey       *ecdsa.PrivateKey
	caCert      *x509.Certificate
	mu          sync.Mutex
	orderDomain string
	challengeOK bool
	sawEAB      bool
	certDER     []byte
	wantChal    string
	nonceSeq    int
	lastToken   string
}

func newMockACMEServer(t *testing.T, wantChal string) *mockACMEServer {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Mock ACME CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA: %v", err)
	}
	caCert, _ := x509.ParseCertificate(caDER)

	m := &mockACMEServer{caKey: caKey, caCert: caCert, wantChal: wantChal}
	mux := http.NewServeMux()
	nextNonce := func(w http.ResponseWriter) {
		m.mu.Lock()
		m.nonceSeq++
		n := fmt.Sprintf("nonce-%d", m.nonceSeq)
		m.mu.Unlock()
		w.Header().Set("Replay-Nonce", n)
	}
	decodeJWS := func(r *http.Request) map[string]any {
		raw, _ := io.ReadAll(r.Body)
		var env struct {
			Payload string `json:"payload"`
		}
		_ = json.Unmarshal(raw, &env)
		if env.Payload == "" {
			return map[string]any{}
		}
		b, _ := base64.RawURLEncoding.DecodeString(env.Payload)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out
	}

	mux.HandleFunc("/directory", func(w http.ResponseWriter, r *http.Request) {
		base := m.srv.URL
		_ = json.NewEncoder(w).Encode(map[string]string{
			"newNonce":   base + "/new-nonce",
			"newAccount": base + "/new-acct",
			"newOrder":   base + "/new-order",
		})
	})
	mux.HandleFunc("/new-nonce", func(w http.ResponseWriter, r *http.Request) {
		nextNonce(w)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/new-acct", func(w http.ResponseWriter, r *http.Request) {
		nextNonce(w)
		payload := decodeJWS(r)
		if _, ok := payload["externalAccountBinding"]; ok {
			m.mu.Lock()
			m.sawEAB = true
			m.mu.Unlock()
		}
		w.Header().Set("Location", m.srv.URL+"/acct/1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "valid"})
	})
	mux.HandleFunc("/new-order", func(w http.ResponseWriter, r *http.Request) {
		nextNonce(w)
		payload := decodeJWS(r)
		ids, _ := payload["identifiers"].([]any)
		dom := "example.com"
		if len(ids) > 0 {
			dom = ids[0].(map[string]any)["value"].(string)
		}
		m.mu.Lock()
		m.orderDomain = dom
		m.lastToken = "tok_test_challenge_12345"
		m.mu.Unlock()
		w.Header().Set("Location", m.srv.URL+"/order/1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":         "pending",
			"identifiers":    ids,
			"authorizations": []string{m.srv.URL + "/authz/1"},
			"finalize":       m.srv.URL + "/finalize/1",
		})
	})
	mux.HandleFunc("/authz/1", func(w http.ResponseWriter, r *http.Request) {
		nextNonce(w)
		m.mu.Lock()
		ok := m.challengeOK
		dom := m.orderDomain
		tok := m.lastToken
		m.mu.Unlock()
		status := "pending"
		chStatus := "pending"
		if ok {
			status = "valid"
			chStatus = "valid"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":     status,
			"identifier": map[string]string{"type": "dns", "value": dom},
			"challenges": []map[string]any{{
				"type":   m.wantChal,
				"url":    m.srv.URL + "/chall/1",
				"status": chStatus,
				"token":  tok,
			}},
		})
	})
	mux.HandleFunc("/chall/1", func(w http.ResponseWriter, r *http.Request) {
		nextNonce(w)
		m.mu.Lock()
		m.challengeOK = true
		tok := m.lastToken
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":   m.wantChal,
			"url":    m.srv.URL + "/chall/1",
			"status": "valid",
			"token":  tok,
		})
	})
	mux.HandleFunc("/order/1", func(w http.ResponseWriter, r *http.Request) {
		nextNonce(w)
		m.mu.Lock()
		hasCert := len(m.certDER) > 0
		m.mu.Unlock()
		status := "ready"
		resp := map[string]any{
			"status":         status,
			"authorizations": []string{m.srv.URL + "/authz/1"},
			"finalize":       m.srv.URL + "/finalize/1",
		}
		if hasCert {
			resp["status"] = "valid"
			resp["certificate"] = m.srv.URL + "/cert/1"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/finalize/1", func(w http.ResponseWriter, r *http.Request) {
		nextNonce(w)
		payload := decodeJWS(r)
		csrB64, _ := payload["csr"].(string)
		csrDER, err := base64.RawURLEncoding.DecodeString(csrB64)
		if err != nil {
			http.Error(w, "bad csr", http.StatusBadRequest)
			return
		}
		csr, err := x509.ParseCertificateRequest(csrDER)
		if err != nil {
			http.Error(w, "parse csr", http.StatusBadRequest)
			return
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(42),
			Subject:      csr.Subject,
			DNSNames:     csr.DNSNames,
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(90 * 24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, m.caCert, csr.PublicKey, m.caKey)
		if err != nil {
			http.Error(w, "sign cert", http.StatusInternalServerError)
			return
		}
		m.mu.Lock()
		m.certDER = der
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":      "valid",
			"certificate": m.srv.URL + "/cert/1",
		})
	})
	mux.HandleFunc("/cert/1", func(w http.ResponseWriter, r *http.Request) {
		nextNonce(w)
		m.mu.Lock()
		der := m.certDER
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		_ = pem.Encode(w, &pem.Block{Type: "CERTIFICATE", Bytes: der})
		_ = pem.Encode(w, &pem.Block{Type: "CERTIFICATE", Bytes: m.caCert.Raw})
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

type fakeDNSProvider struct {
	mu        sync.Mutex
	presented []string
	cleaned   []string
}

func (f *fakeDNSProvider) Name() string { return "fake" }
func (f *fakeDNSProvider) Present(_ context.Context, fqdn, val string) error {
	f.mu.Lock()
	f.presented = append(f.presented, fqdn+"="+val)
	f.mu.Unlock()
	return nil
}
func (f *fakeDNSProvider) CleanUp(_ context.Context, fqdn, val string) error {
	f.mu.Lock()
	f.cleaned = append(f.cleaned, fqdn+"="+val)
	f.mu.Unlock()
	return nil
}

type fakeDeployer struct {
	mu    sync.Mutex
	calls []agenthub.NginxDeployPayload
}

func (f *fakeDeployer) DeployNginx(_ context.Context, _ int64, req agenthub.NginxDeployPayload) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()
	return "msg-1", nil
}

func setupACMETestDB(t *testing.T) (*SQLACMEStore, *agenthub.AESGCMEncryptor) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(testACMESchema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	enc, _ := agenthub.NewAESGCMEncryptor([]byte("test-acme-master-key"))
	return NewSQLACMEStore(db, enc), enc
}

func TestACMEIssueDNS01WildcardZeroSSLEABAndDeploy(t *testing.T) {
	store, enc := setupACMETestDB(t)
	mockCA := newMockACMEServer(t, "dns-01")
	dnsProv := &fakeDNSProvider{}
	deployer := &fakeDeployer{}

	svc, err := NewService(ServiceOptions{
		Store:        store,
		Encryptor:    enc,
		Deployer:     deployer,
		ContactEmail: "ops@example.com",
		DirectoryURLs: map[string]string{
			ProviderZeroSSL: mockCA.srv.URL + "/directory",
		},
		ZeroSSLEAB: &EABCredentials{
			KID:     "zerossl-kid-123",
			HMACKey: base64.RawURLEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
		},
		DNSProviderFactory: func(name string, creds map[string]string) (DNSProvider, error) {
			return dnsProv, nil
		},
		SSRFOpts: agenthub.SSRFOptions{AllowLoopback: true},
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	rec := &CertificateRecord{
		Domain:        "*.example.com",
		SANDomains:    []string{"example.com"},
		Provider:      ProviderZeroSSL,
		KeyType:       KeyEC256,
		ChallengeType: ChallengeDNS01,
		DNSProvider:   "cloudflare",
		AutoRenew:     true,
		DeployTargets: []DeployTarget{{ServerID: 7, TargetType: "nginx", PathCert: "/etc/ssl/a.pem", PathKey: "/etc/ssl/a.key"}},
	}
	if err := store.CreateCertificate(context.Background(), rec, `{"api_token":"secret"}`); err != nil {
		t.Fatalf("create cert: %v", err)
	}

	issued, err := svc.Issue(context.Background(), rec.ID)
	if err != nil {
		t.Fatalf("issue cert: %v", err)
	}
	if issued.Status != StatusIssued || issued.Issuer != "Mock ACME CA" || len(issued.FingerprintSHA256) != 64 {
		t.Fatalf("unexpected issued cert: %+v", issued)
	}
	if !mockCA.sawEAB {
		t.Fatalf("expected ZeroSSL EAB payload during account registration")
	}
	if len(dnsProv.presented) != 1 || len(dnsProv.cleaned) != 1 {
		t.Fatalf("expected DNS-01 present and cleanup once each, got %v / %v", dnsProv.presented, dnsProv.cleaned)
	}
	if !strings.HasPrefix(dnsProv.presented[0], "_acme-challenge.example.com.=") {
		t.Fatalf("unexpected TXT fqdn: %s", dnsProv.presented[0])
	}

	// Verify decrypted cert PEM matches stored SHA-256 fingerprint.
	certPEM, _ := enc.Decrypt(issued.CertPEMEnc)
	fp, err := CertPEMSHA256(certPEM)
	if err != nil || fp != issued.FingerprintSHA256 {
		t.Fatalf("fingerprint mismatch: %s vs %s err=%v", fp, issued.FingerprintSHA256, err)
	}

	// Deploy certificate via deployer.
	n, err := svc.DeployCertificate(context.Background(), rec.ID)
	if err != nil || n != 1 || len(deployer.calls) != 1 {
		t.Fatalf("deploy failed: n=%d err=%v calls=%d", n, err, len(deployer.calls))
	}

	// Verify wildcard + webroot HTTP-01 is rejected.
	bad := &CertificateRecord{Domain: "*.bad.example.com", ChallengeType: ChallengeWebroot, WebrootPath: t.TempDir()}
	_ = store.CreateCertificate(context.Background(), bad, "")
	if _, err := svc.Issue(context.Background(), bad.ID); err == nil {
		t.Fatalf("expected wildcard + webroot rejection")
	}
}

func TestACMEIssueHTTP01WebrootAndFingerprintScan(t *testing.T) {
	store, enc := setupACMETestDB(t)
	mockCA := newMockACMEServer(t, "http-01")
	webroot := t.TempDir()

	svc, err := NewService(ServiceOptions{
		Store:     store,
		Encryptor: enc,
		DirectoryURLs: map[string]string{
			ProviderLetsEncrypt: mockCA.srv.URL + "/directory",
		},
		SSRFOpts: agenthub.SSRFOptions{AllowLoopback: true},
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	rec := &CertificateRecord{
		Domain:        "app.example.com",
		Provider:      ProviderLetsEncrypt,
		KeyType:       KeyRSA2048,
		ChallengeType: ChallengeWebroot,
		WebrootPath:   webroot,
	}
	_ = store.CreateCertificate(context.Background(), rec, "")
	issued, err := svc.Issue(context.Background(), rec.ID)
	if err != nil {
		t.Fatalf("issue webroot cert: %v", err)
	}
	if issued.Status != StatusIssued {
		t.Fatalf("expected issued, got %s", issued.Status)
	}
	// Challenge file must have been cleaned up.
	chalFile := filepath.Join(webroot, ".well-known", "acme-challenge", "tok_test_challenge_12345")
	if _, err := os.Stat(chalFile); !os.IsNotExist(err) {
		t.Fatalf("expected challenge file cleaned up")
	}

	// Start local TLS server with a different cert to test fingerprint scan + repair.
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(99),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	sum := sha256.Sum256(der)
	expectedSHA := hex.EncodeToString(sum[:])
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: k}},
	})
	if err != nil {
		t.Fatalf("tls listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.(*tls.Conn).Handshake()
			_ = c.Close()
		}
	}()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)

	res := svc.ScanAndRepairFingerprints(context.Background(), []FingerprintCheckTarget{{
		CertID: rec.ID, Address: "127.0.0.1", Port: port, SNI: "127.0.0.1", Repair: true,
	}})
	if len(res) != 1 || res[0].Matched || !res[0].Repaired || res[0].ObservedSHA != expectedSHA {
		t.Fatalf("unexpected fingerprint repair result: %+v", res)
	}
	after, _ := store.GetCertificate(context.Background(), rec.ID)
	if after.FingerprintSHA256 != expectedSHA {
		t.Fatalf("expected repaired sha %s, got %s", expectedSHA, after.FingerprintSHA256)
	}
}

func TestCloudflareDNSProviderPresentAndCleanup(t *testing.T) {
	var created, deleted bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/zones"):
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []map[string]string{{"id": "z1"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/zones/z1/dns_records":
			created = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]string{"id": "rec1"}})
		case r.Method == http.MethodDelete && r.URL.Path == "/zones/z1/dns_records/rec1":
			deleted = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	p, err := NewDNSProvider("cloudflare", map[string]string{"api_token": "tok", "base_url": ts.URL}, ts.Client())
	if err != nil {
		t.Fatalf("new cloudflare provider: %v", err)
	}
	if err := p.Present(context.Background(), "_acme-challenge.example.com.", "val1"); err != nil {
		t.Fatalf("present: %v", err)
	}
	if err := p.CleanUp(context.Background(), "_acme-challenge.example.com.", "val1"); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if !created || !deleted {
		t.Fatalf("expected created && deleted, got %v / %v", created, deleted)
	}
}
