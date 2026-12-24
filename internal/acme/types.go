package acme

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	xacme "golang.org/x/crypto/acme"
)

const (
	ProviderLetsEncrypt     = "letsencrypt"
	ProviderZeroSSL         = "zerossl"
	LetsEncryptDirectoryURL = xacme.LetsEncryptURL
	LetsEncryptStagingURL   = "https://acme-staging-v02.api.letsencrypt.org/directory"
	ZeroSSLDirectoryURL     = "https://acme.zerossl.com/v2/DV90"
)

const (
	KeyEC256   = "ec256"
	KeyEC384   = "ec384"
	KeyRSA2048 = "rsa2048"
	KeyRSA4096 = "rsa4096"
)

const (
	ChallengeDNS01      = "dns01"
	ChallengeStandalone = "standalone"
	ChallengeWebroot    = "webroot"
)

const (
	StatusPending  = "pending"
	StatusIssued   = "issued"
	StatusRenewing = "renewing"
	StatusFailed   = "failed"
	StatusRevoked  = "revoked"
)

var ErrCertificateNotFound = errors.New("acme certificate not found")

// EABCredentials holds External Account Binding KID + base64url HMAC key (required by ZeroSSL).
type EABCredentials struct {
	KID     string `json:"kid"`
	HMACKey string `json:"hmac_key"`
}

// DeployTarget tells Master where to push issued certificates via agenthub nginx.deploy / Xray reload.
type DeployTarget struct {
	ServerID   int64  `json:"server_id"`
	TargetType string `json:"target_type"` // nginx or xray
	Domain     string `json:"domain,omitempty"`
	SiteID     string `json:"site_id,omitempty"`
	PathCert   string `json:"path_cert"`
	PathKey    string `json:"path_key"`
	NginxCfg   string `json:"nginx_config,omitempty"`
}

// CertificateRecord maps to the acme_certificates table in docs/ARCHITECTURE.md section 2.2.
type CertificateRecord struct {
	ID                int64          `json:"id"`
	Domain            string         `json:"domain"`
	SANDomains        []string       `json:"san_domains"`
	Provider          string         `json:"provider"`
	KeyType           string         `json:"key_type"`
	ChallengeType     string         `json:"challenge_type"`
	DNSProvider       string         `json:"dns_provider"`
	DNSCredentialsEnc string         `json:"-"`
	WebrootPath       string         `json:"webroot_path"`
	CertPEMEnc        string         `json:"-"`
	KeyPEMEnc         string         `json:"-"`
	Issuer            string         `json:"issuer"`
	FingerprintSHA256 string         `json:"fingerprint_sha256"`
	NotBefore         *time.Time     `json:"not_before"`
	NotAfter          *time.Time     `json:"not_after"`
	AutoRenew         bool           `json:"auto_renew"`
	RenewBeforeDays   int            `json:"renew_before_days"`
	Status            string         `json:"status"`
	LastError         string         `json:"last_error"`
	DeployTargets     []DeployTarget `json:"deploy_targets"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
}

// ACMEStore abstracts persistence for ACME certificates.
type ACMEStore interface {
	ListCertificates(ctx context.Context) ([]CertificateRecord, error)
	GetCertificate(ctx context.Context, id int64) (*CertificateRecord, error)
	CreateCertificate(ctx context.Context, rec *CertificateRecord, dnsCredsJSON string) error
	UpdateCertificate(ctx context.Context, rec *CertificateRecord, dnsCredsJSON *string) error
	UpdateIssuedCertificate(ctx context.Context, id int64, certPEMEnc, keyPEMEnc, issuer, fingerprint string, notBefore, notAfter time.Time) error
	UpdateCertificateStatus(ctx context.Context, id int64, status, lastErr string) error
	DeleteCertificate(ctx context.Context, id int64) error
}

// SQLACMEStore implements ACMEStore against the exact acme_certificates table schema.
type SQLACMEStore struct {
	db  *sql.DB
	enc agenthub.Encryptor
}

func NewSQLACMEStore(db *sql.DB, enc agenthub.Encryptor) *SQLACMEStore {
	return &SQLACMEStore{db: db, enc: enc}
}

const acmeSelectCols = `id, domain, san_domains_json, provider, key_type, challenge_type, dns_provider,
	dns_credentials_enc, webroot_path, cert_pem_enc, key_pem_enc, issuer, fingerprint_sha256,
	not_before, not_after, auto_renew, renew_before_days, status, last_error, deploy_targets_json,
	created_at, updated_at`

func scanCert(row interface{ Scan(...any) error }) (*CertificateRecord, error) {
	var r CertificateRecord
	var sanRaw, targetsRaw string
	var notBefore, notAfter sql.NullTime
	var autoRenew int
	err := row.Scan(
		&r.ID, &r.Domain, &sanRaw, &r.Provider, &r.KeyType, &r.ChallengeType, &r.DNSProvider,
		&r.DNSCredentialsEnc, &r.WebrootPath, &r.CertPEMEnc, &r.KeyPEMEnc, &r.Issuer, &r.FingerprintSHA256,
		&notBefore, &notAfter, &autoRenew, &r.RenewBeforeDays, &r.Status, &r.LastError, &targetsRaw,
		&r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(sanRaw), &r.SANDomains); err != nil {
		r.SANDomains = []string{}
	}
	if err := json.Unmarshal([]byte(targetsRaw), &r.DeployTargets); err != nil {
		r.DeployTargets = []DeployTarget{}
	}
	if notBefore.Valid {
		t := notBefore.Time
		r.NotBefore = &t
	}
	if notAfter.Valid {
		t := notAfter.Time
		r.NotAfter = &t
	}
	r.AutoRenew = autoRenew == 1
	return &r, nil
}

func (s *SQLACMEStore) ListCertificates(ctx context.Context) ([]CertificateRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+acmeSelectCols+` FROM acme_certificates ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CertificateRecord, 0)
	for rows.Next() {
		r, err := scanCert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *SQLACMEStore) GetCertificate(ctx context.Context, id int64) (*CertificateRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+acmeSelectCols+` FROM acme_certificates WHERE id = ?`, id)
	r, err := scanCert(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCertificateNotFound
	}
	return r, err
}

func (s *SQLACMEStore) CreateCertificate(ctx context.Context, rec *CertificateRecord, dnsCredsJSON string) error {
	now := time.Now().UTC()
	if rec.Provider == "" {
		rec.Provider = ProviderLetsEncrypt
	}
	if rec.KeyType == "" {
		rec.KeyType = KeyEC256
	}
	if rec.ChallengeType == "" {
		rec.ChallengeType = ChallengeDNS01
	}
	if rec.RenewBeforeDays <= 0 {
		rec.RenewBeforeDays = 30
	}
	if rec.Status == "" {
		rec.Status = StatusPending
	}
	if rec.SANDomains == nil {
		rec.SANDomains = []string{}
	}
	if rec.DeployTargets == nil {
		rec.DeployTargets = []DeployTarget{}
	}
	encCreds, err := s.enc.Encrypt(dnsCredsJSON)
	if err != nil {
		return err
	}
	rec.DNSCredentialsEnc = encCreds
	sanJSON, _ := json.Marshal(rec.SANDomains)
	targetsJSON, _ := json.Marshal(rec.DeployTargets)
	autoInt := 0
	if rec.AutoRenew {
		autoInt = 1
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO acme_certificates (
		domain, san_domains_json, provider, key_type, challenge_type, dns_provider, dns_credentials_enc,
		webroot_path, auto_renew, renew_before_days, status, last_error, deploy_targets_json, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Domain, string(sanJSON), rec.Provider, rec.KeyType, rec.ChallengeType, rec.DNSProvider, rec.DNSCredentialsEnc,
		rec.WebrootPath, autoInt, rec.RenewBeforeDays, rec.Status, rec.LastError, string(targetsJSON), now, now,
	)
	if err != nil {
		return err
	}
	rec.ID, _ = res.LastInsertId()
	rec.CreatedAt = now
	rec.UpdatedAt = now
	return nil
}

func (s *SQLACMEStore) UpdateCertificate(ctx context.Context, rec *CertificateRecord, dnsCredsJSON *string) error {
	now := time.Now().UTC()
	if dnsCredsJSON != nil {
		encCreds, err := s.enc.Encrypt(*dnsCredsJSON)
		if err != nil {
			return err
		}
		rec.DNSCredentialsEnc = encCreds
	}
	sanJSON, _ := json.Marshal(rec.SANDomains)
	targetsJSON, _ := json.Marshal(rec.DeployTargets)
	autoInt := 0
	if rec.AutoRenew {
		autoInt = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE acme_certificates SET
		domain = ?, san_domains_json = ?, provider = ?, key_type = ?, challenge_type = ?, dns_provider = ?,
		dns_credentials_enc = ?, webroot_path = ?, auto_renew = ?, renew_before_days = ?, deploy_targets_json = ?, updated_at = ?
		WHERE id = ?`,
		rec.Domain, string(sanJSON), rec.Provider, rec.KeyType, rec.ChallengeType, rec.DNSProvider,
		rec.DNSCredentialsEnc, rec.WebrootPath, autoInt, rec.RenewBeforeDays, string(targetsJSON), now, rec.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrCertificateNotFound
	}
	rec.UpdatedAt = now
	return nil
}

func (s *SQLACMEStore) UpdateIssuedCertificate(ctx context.Context, id int64, certPEMEnc, keyPEMEnc, issuer, fingerprint string, notBefore, notAfter time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE acme_certificates SET
		cert_pem_enc = ?, key_pem_enc = ?, issuer = ?, fingerprint_sha256 = ?,
		not_before = ?, not_after = ?, status = ?, last_error = '', updated_at = ?
		WHERE id = ?`,
		certPEMEnc, keyPEMEnc, issuer, fingerprint, notBefore.UTC(), notAfter.UTC(), StatusIssued, time.Now().UTC(), id,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrCertificateNotFound
	}
	return nil
}

func (s *SQLACMEStore) UpdateCertificateStatus(ctx context.Context, id int64, status, lastErr string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE acme_certificates SET status = ?, last_error = ?, updated_at = ? WHERE id = ?`,
		status, lastErr, time.Now().UTC(), id,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrCertificateNotFound
	}
	return nil
}

func (s *SQLACMEStore) DeleteCertificate(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM acme_certificates WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrCertificateNotFound
	}
	return nil
}
