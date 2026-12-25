package acme

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	xacme "golang.org/x/crypto/acme"
)

// Deployer pushes issued certificates to remote servers (e.g. via agenthub.Hub).
type Deployer interface {
	DeployNginx(ctx context.Context, serverID int64, req agenthub.NginxDeployPayload) (string, error)
}

// ServiceOptions configures the ACME v2 issuance, renewal, and deployment service.
type ServiceOptions struct {
	Store              ACMEStore
	Encryptor          agenthub.Encryptor
	Deployer           Deployer
	ContactEmail       string
	DirectoryURLs      map[string]string // override provider -> ACME directory URL (used for staging/tests)
	ZeroSSLEAB         *EABCredentials
	HTTPClient         *http.Client
	DNSPropagation     time.Duration
	DNSProviderFactory func(name string, creds map[string]string) (DNSProvider, error)
	StandaloneAddr     string
	SSRFOpts           agenthub.SSRFOptions
	Now                func() time.Time
}

// Service manages ACME v2 certificates end-to-end.
type Service struct {
	store          ACMEStore
	enc            agenthub.Encryptor
	deployer       Deployer
	contactEmail   string
	directoryURLs  map[string]string
	zeroSSLEAB     *EABCredentials
	httpClient     *http.Client
	dnsPropagation time.Duration
	dnsFactory     func(name string, creds map[string]string) (DNSProvider, error)
	standaloneAddr string
	ssrfOpts       agenthub.SSRFOptions
	now            func() time.Time
}

// NewService creates a new ACME Service.
func NewService(opts ServiceOptions) (*Service, error) {
	if opts.Store == nil {
		return nil, errors.New("acme: Store is required")
	}
	if opts.Encryptor == nil {
		return nil, errors.New("acme: Encryptor is required")
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	dirs := map[string]string{
		ProviderLetsEncrypt: LetsEncryptDirectoryURL,
		ProviderZeroSSL:     ZeroSSLDirectoryURL,
	}
	for k, v := range opts.DirectoryURLs {
		dirs[strings.ToLower(k)] = v
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	factory := opts.DNSProviderFactory
	if factory == nil {
		factory = func(name string, creds map[string]string) (DNSProvider, error) {
			return NewDNSProvider(name, creds, httpClient)
		}
	}
	return &Service{
		store:          opts.Store,
		enc:            opts.Encryptor,
		deployer:       opts.Deployer,
		contactEmail:   opts.ContactEmail,
		directoryURLs:  dirs,
		zeroSSLEAB:     opts.ZeroSSLEAB,
		httpClient:     httpClient,
		dnsPropagation: opts.DNSPropagation,
		dnsFactory:     factory,
		standaloneAddr: opts.StandaloneAddr,
		ssrfOpts:       opts.SSRFOpts,
		now:            nowFn,
	}, nil
}

func (s *Service) Store() ACMEStore { return s.store }

func generateKey(keyType string) (crypto.Signer, error) {
	switch strings.ToLower(strings.TrimSpace(keyType)) {
	case "", KeyEC256:
		return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case KeyEC384:
		return ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case KeyRSA2048:
		return rsa.GenerateKey(rand.Reader, 2048)
	case KeyRSA4096:
		return rsa.GenerateKey(rand.Reader, 4096)
	default:
		return nil, fmt.Errorf("unsupported key_type %q", keyType)
	}
}

func encodePrivateKeyPEM(key crypto.Signer) (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}

func encodeCertChainPEM(ders [][]byte) string {
	var buf bytes.Buffer
	for _, der := range ders {
		_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	return buf.String()
}

// CertPEMSHA256 computes the lowercase SHA-256 hex digest of the leaf certificate DER bytes.
func CertPEMSHA256(certPEM string) (string, error) {
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil || block.Type != "CERTIFICATE" {
		return "", errors.New("certificate PEM block not found")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return "", fmt.Errorf("parse certificate: %w", err)
	}
	sum := sha256.Sum256(block.Bytes)
	return hex.EncodeToString(sum[:]), nil
}

// Issue executes the full ACME v2 lifecycle for certificate record id:
// account registration (with optional ZeroSSL EAB) -> AuthorizeOrder -> DNS-01/HTTP-01 -> CSR Finalize -> persist encrypted.
func (s *Service) Issue(ctx context.Context, id int64) (*CertificateRecord, error) {
	rec, err := s.store.GetCertificate(ctx, id)
	if err != nil {
		return nil, err
	}
	domains := buildDomainList(rec.Domain, rec.SANDomains)
	if len(domains) == 0 {
		return nil, errors.New("at least one domain is required")
	}
	// Wildcard certificates require DNS-01 per RFC 8555 / CA policy.
	for _, d := range domains {
		if strings.HasPrefix(d, "*.") && rec.ChallengeType != ChallengeDNS01 {
			return nil, fmt.Errorf("wildcard domain %s requires dns01 challenge", d)
		}
	}

	dirURL, ok := s.directoryURLs[strings.ToLower(rec.Provider)]
	if !ok || dirURL == "" {
		return nil, fmt.Errorf("unsupported ACME provider %q", rec.Provider)
	}
	_ = s.store.UpdateCertificateStatus(ctx, id, StatusRenewing, "")

	acctKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, s.fail(ctx, id, err)
	}
	client := &xacme.Client{
		Key:          acctKey,
		DirectoryURL: dirURL,
		HTTPClient:   s.httpClient,
		UserAgent:    "Subseek-ACME/1.0",
	}
	acct := &xacme.Account{}
	if s.contactEmail != "" {
		acct.Contact = []string{"mailto:" + s.contactEmail}
	}
	if rec.Provider == ProviderZeroSSL && s.zeroSSLEAB != nil && s.zeroSSLEAB.KID != "" {
		eabKey, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s.zeroSSLEAB.HMACKey, "="))
		if err != nil {
			return nil, s.fail(ctx, id, fmt.Errorf("decode ZeroSSL EAB HMAC key: %w", err))
		}
		acct.ExternalAccountBinding = &xacme.ExternalAccountBinding{
			KID: s.zeroSSLEAB.KID,
			Key: eabKey,
		}
	}
	if _, err := client.Register(ctx, acct, xacme.AcceptTOS); err != nil && !errors.Is(err, xacme.ErrAccountAlreadyExists) {
		return nil, s.fail(ctx, id, fmt.Errorf("acme register: %w", err))
	}

	// Prepare challenge solver.
	var dnsProv DNSProvider
	var httpSolver HTTP01Solver
	switch rec.ChallengeType {
	case ChallengeDNS01:
		creds := map[string]string{}
		if rec.DNSCredentialsEnc != "" {
			plain, err := s.enc.Decrypt(rec.DNSCredentialsEnc)
			if err != nil {
				return nil, s.fail(ctx, id, fmt.Errorf("decrypt dns credentials: %w", err))
			}
			if err := json.Unmarshal([]byte(plain), &creds); err != nil {
				return nil, s.fail(ctx, id, fmt.Errorf("parse dns credentials: %w", err))
			}
		}
		dnsProv, err = s.dnsFactory(rec.DNSProvider, creds)
		if err != nil {
			return nil, s.fail(ctx, id, err)
		}
	case ChallengeWebroot:
		if strings.TrimSpace(rec.WebrootPath) == "" {
			return nil, s.fail(ctx, id, errors.New("webroot_path is required for webroot challenge"))
		}
		httpSolver = &WebrootSolver{Webroot: rec.WebrootPath}
	case ChallengeStandalone:
		httpSolver = NewStandaloneSolver(s.standaloneAddr)
	default:
		return nil, s.fail(ctx, id, fmt.Errorf("unsupported challenge_type %q", rec.ChallengeType))
	}

	// Authorize order.
	authIDs := xacme.DomainIDs(domains...)
	order, err := client.AuthorizeOrder(ctx, authIDs)
	if err != nil {
		return nil, s.fail(ctx, id, fmt.Errorf("authorize order: %w", err))
	}

	for _, authzURL := range order.AuthzURLs {
		authz, err := client.GetAuthorization(ctx, authzURL)
		if err != nil {
			return nil, s.fail(ctx, id, fmt.Errorf("get authorization: %w", err))
		}
		if authz.Status == xacme.StatusValid {
			continue
		}
		if err := s.solveAuthz(ctx, client, authz, rec.ChallengeType, dnsProv, httpSolver); err != nil {
			return nil, s.fail(ctx, id, err)
		}
	}

	order, err = client.WaitOrder(ctx, order.URI)
	if err != nil {
		return nil, s.fail(ctx, id, fmt.Errorf("wait order: %w", err))
	}

	certKey, err := generateKey(rec.KeyType)
	if err != nil {
		return nil, s.fail(ctx, id, err)
	}
	csrTmpl := &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: domains[0]},
		DNSNames: domains,
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, csrTmpl, certKey)
	if err != nil {
		return nil, s.fail(ctx, id, fmt.Errorf("create CSR: %w", err))
	}

	chainDER, _, err := client.CreateOrderCert(ctx, order.FinalizeURL, csrDER, true)
	if err != nil {
		return nil, s.fail(ctx, id, fmt.Errorf("finalize order cert: %w", err))
	}
	if len(chainDER) == 0 {
		return nil, s.fail(ctx, id, errors.New("empty certificate chain returned by CA"))
	}
	leaf, err := x509.ParseCertificate(chainDER[0])
	if err != nil {
		return nil, s.fail(ctx, id, fmt.Errorf("parse issued leaf cert: %w", err))
	}
	sum := sha256.Sum256(chainDER[0])
	fp := hex.EncodeToString(sum[:])

	certPEM := encodeCertChainPEM(chainDER)
	keyPEM, err := encodePrivateKeyPEM(certKey)
	if err != nil {
		return nil, s.fail(ctx, id, err)
	}
	certEnc, err := s.enc.Encrypt(certPEM)
	if err != nil {
		return nil, s.fail(ctx, id, err)
	}
	keyEnc, err := s.enc.Encrypt(keyPEM)
	if err != nil {
		return nil, s.fail(ctx, id, err)
	}
	issuer := leaf.Issuer.CommonName
	if issuer == "" && len(leaf.Issuer.Organization) > 0 {
		issuer = leaf.Issuer.Organization[0]
	}
	if err := s.store.UpdateIssuedCertificate(ctx, id, certEnc, keyEnc, issuer, fp, leaf.NotBefore, leaf.NotAfter); err != nil {
		return nil, err
	}
	return s.store.GetCertificate(ctx, id)
}

func (s *Service) solveAuthz(ctx context.Context, client *xacme.Client, authz *xacme.Authorization, challengeType string, dnsProv DNSProvider, httpSolver HTTP01Solver) error {
	want := "http-01"
	if challengeType == ChallengeDNS01 {
		want = "dns-01"
	}
	var chal *xacme.Challenge
	for _, c := range authz.Challenges {
		if c.Type == want {
			chal = c
			break
		}
	}
	if chal == nil {
		return fmt.Errorf("CA did not offer %s challenge for %s", want, authz.Identifier.Value)
	}
	if want == "dns-01" {
		txt, err := client.DNS01ChallengeRecord(chal.Token)
		if err != nil {
			return err
		}
		fqdn := "_acme-challenge." + strings.TrimPrefix(authz.Identifier.Value, "*.") + "."
		if err := dnsProv.Present(ctx, fqdn, txt); err != nil {
			return fmt.Errorf("dns-01 present: %w", err)
		}
		defer func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = dnsProv.CleanUp(cleanCtx, fqdn, txt)
		}()
		if s.dnsPropagation > 0 {
			timer := time.NewTimer(s.dnsPropagation)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	} else {
		keyAuth, err := client.HTTP01ChallengeResponse(chal.Token)
		if err != nil {
			return err
		}
		if err := httpSolver.Present(ctx, chal.Token, keyAuth); err != nil {
			return fmt.Errorf("http-01 present: %w", err)
		}
		defer func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpSolver.CleanUp(cleanCtx, chal.Token)
		}()
	}

	if _, err := client.Accept(ctx, chal); err != nil {
		return fmt.Errorf("accept challenge: %w", err)
	}
	if _, err := client.WaitAuthorization(ctx, authz.URI); err != nil {
		return fmt.Errorf("wait authorization: %w", err)
	}
	return nil
}

func (s *Service) fail(ctx context.Context, id int64, err error) error {
	_ = s.store.UpdateCertificateStatus(ctx, id, StatusFailed, err.Error())
	return err
}

func buildDomainList(primary string, sans []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, 1+len(sans))
	add := func(d string) {
		v := strings.ToLower(strings.TrimSpace(d))
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	add(primary)
	for _, s := range sans {
		add(s)
	}
	return out
}

// DeployCertificate decrypts cert/key and dispatches nginx.deploy to all configured targets.
func (s *Service) DeployCertificate(ctx context.Context, id int64) (int, error) {
	if s.deployer == nil {
		return 0, errors.New("no deployer configured")
	}
	rec, err := s.store.GetCertificate(ctx, id)
	if err != nil {
		return 0, err
	}
	if rec.CertPEMEnc == "" || rec.KeyPEMEnc == "" {
		return 0, errors.New("certificate has not been issued yet")
	}
	certPEM, err := s.enc.Decrypt(rec.CertPEMEnc)
	if err != nil {
		return 0, err
	}
	keyPEM, err := s.enc.Decrypt(rec.KeyPEMEnc)
	if err != nil {
		return 0, err
	}
	dispatched := 0
	for _, tgt := range rec.DeployTargets {
		dom := tgt.Domain
		if dom == "" {
			dom = rec.Domain
		}
		siteID := tgt.SiteID
		if siteID == "" {
			siteID = fmt.Sprintf("acme-%d-%s", rec.ID, tgt.TargetType)
		}
		_, err := s.deployer.DeployNginx(ctx, tgt.ServerID, agenthub.NginxDeployPayload{
			SiteID:        siteID,
			Domain:        dom,
			ConfigContent: tgt.NginxCfg,
			CertPEM:       certPEM,
			KeyPEM:        keyPEM,
			PathCert:      tgt.PathCert,
			PathKey:       tgt.PathKey,
			Reload:        true,
		})
		if err != nil {
			return dispatched, fmt.Errorf("deploy cert %d to server %d: %w", rec.ID, tgt.ServerID, err)
		}
		dispatched++
	}
	return dispatched, nil
}

// RenewResult summarizes a renewal check cycle.
type RenewResult struct {
	Checked  int      `json:"checked"`
	Renewed  []int64  `json:"renewed"`
	Deployed int      `json:"deployed"`
	Errors   []string `json:"errors,omitempty"`
}

// RenewDue renews certificates whose expiration falls within renew_before_days and redeploys them.
func (s *Service) RenewDue(ctx context.Context) (*RenewResult, error) {
	certs, err := s.store.ListCertificates(ctx)
	if err != nil {
		return nil, err
	}
	res := &RenewResult{Renewed: []int64{}}
	now := s.now()
	for _, c := range certs {
		if !c.AutoRenew {
			continue
		}
		res.Checked++
		due := c.NotAfter == nil || c.NotAfter.Sub(now) <= time.Duration(c.RenewBeforeDays)*24*time.Hour
		if !due {
			continue
		}
		if _, err := s.Issue(ctx, c.ID); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("cert %d (%s): %v", c.ID, c.Domain, err))
			continue
		}
		res.Renewed = append(res.Renewed, c.ID)
		if s.deployer != nil && len(c.DeployTargets) > 0 {
			n, err := s.DeployCertificate(ctx, c.ID)
			if err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("deploy cert %d: %v", c.ID, err))
			} else {
				res.Deployed += n
			}
		}
	}
	return res, nil
}

// RunAutoRenewer runs RenewDue periodically until ctx is cancelled.
func (s *Service) RunAutoRenewer(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = s.RenewDue(ctx)
		}
	}
}

// StartAutoRenewer starts RenewDue periodically in a background goroutine until ctx is cancelled.
func (s *Service) StartAutoRenewer(ctx context.Context, interval time.Duration) {
	go s.RunAutoRenewer(ctx, interval)
}

// FingerprintCheckTarget specifies an outbound TLS endpoint to validate against stored SHA-256 fingerprint.
type FingerprintCheckTarget struct {
	CertID  int64  `json:"cert_id"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	SNI     string `json:"sni"`
	Repair  bool   `json:"repair"`
}

// FingerprintCheckResult reports live vs stored SHA-256 fingerprint status.
type FingerprintCheckResult struct {
	CertID      int64  `json:"cert_id"`
	Target      string `json:"target"`
	StoredSHA   string `json:"stored_sha256"`
	ObservedSHA string `json:"observed_sha256"`
	Matched     bool   `json:"matched"`
	Repaired    bool   `json:"repaired"`
	Error       string `json:"error,omitempty"`
}

// ScanAndRepairFingerprints verifies live peer TLS certificate SHA-256 fingerprints with SSRF protection.
func (s *Service) ScanAndRepairFingerprints(ctx context.Context, targets []FingerprintCheckTarget) []FingerprintCheckResult {
	results := make([]FingerprintCheckResult, 0, len(targets))
	for _, tgt := range targets {
		res := FingerprintCheckResult{
			CertID: tgt.CertID,
			Target: net.JoinHostPort(tgt.Address, fmt.Sprintf("%d", tgt.Port)),
		}
		if tgt.Port <= 0 || tgt.Port > 65535 {
			res.Error = "invalid port"
			results = append(results, res)
			continue
		}
		if err := agenthub.ValidateDomainHost(ctx, tgt.Address, s.ssrfOpts); err != nil {
			res.Error = err.Error()
			results = append(results, res)
			continue
		}
		rec, err := s.store.GetCertificate(ctx, tgt.CertID)
		if err != nil {
			res.Error = err.Error()
			results = append(results, res)
			continue
		}
		res.StoredSHA = rec.FingerprintSHA256
		sni := tgt.SNI
		if sni == "" {
			sni = rec.Domain
		}
		dialAddr, err := s.resolveSafeAddr(ctx, tgt.Address, tgt.Port)
		if err != nil {
			res.Error = err.Error()
			results = append(results, res)
			continue
		}
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 8 * time.Second}, "tcp", dialAddr, &tls.Config{
			InsecureSkipVerify: true, // #nosec G402 -- fingerprint scan reads raw peer cert SHA-256
			ServerName:         sni,
		})
		if err != nil {
			res.Error = err.Error()
			results = append(results, res)
			continue
		}
		certs := conn.ConnectionState().PeerCertificates
		_ = conn.Close()
		if len(certs) == 0 {
			res.Error = "no peer certificate returned"
			results = append(results, res)
			continue
		}
		sum := sha256.Sum256(certs[0].Raw)
		res.ObservedSHA = hex.EncodeToString(sum[:])
		res.Matched = strings.EqualFold(res.StoredSHA, res.ObservedSHA)
		if !res.Matched && tgt.Repair && rec.CertPEMEnc != "" && rec.KeyPEMEnc != "" {
			if err := s.store.UpdateIssuedCertificate(ctx, rec.ID, rec.CertPEMEnc, rec.KeyPEMEnc, rec.Issuer, res.ObservedSHA, certs[0].NotBefore, certs[0].NotAfter); err == nil {
				res.Repaired = true
			} else {
				res.Error = "repair failed: " + err.Error()
			}
		}
		results = append(results, res)
	}
	return results
}

func (s *Service) resolveSafeAddr(ctx context.Context, host string, port int) (string, error) {
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		if agenthub.IsBlockedIP(ip, s.ssrfOpts.AllowLoopback) {
			return "", agenthub.ErrSSRFBlocked
		}
		return net.JoinHostPort(ip.String(), fmt.Sprintf("%d", port)), nil
	}
	resolve := s.ssrfOpts.Resolver
	if resolve == nil {
		resolve = net.DefaultResolver.LookupIPAddr
	}
	ips, err := resolve(ctx, host)
	if err != nil || len(ips) == 0 {
		return "", fmt.Errorf("resolve %s: %v", host, err)
	}
	for _, a := range ips {
		if agenthub.IsBlockedIP(a.IP, s.ssrfOpts.AllowLoopback) {
			return "", agenthub.ErrSSRFBlocked
		}
	}
	return net.JoinHostPort(ips[0].IP.String(), fmt.Sprintf("%d", port)), nil
}
