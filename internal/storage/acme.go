package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrACMECertNotFound = errors.New("acme certificate not found")
	ErrInvalidACMECert  = errors.New("invalid acme certificate configuration")
)

var (
	allowedACMEProviders = map[string]struct{}{
		"letsencrypt": {},
		"zerossl":     {},
	}
	allowedACMEKeyTypes = map[string]struct{}{
		"ec256":   {},
		"ec384":   {},
		"rsa2048": {},
		"rsa4096": {},
	}
	allowedACMEChallenges = map[string]struct{}{
		"dns01":      {},
		"standalone": {},
		"webroot":    {},
	}
	allowedACMEStatuses = map[string]struct{}{
		"pending":  {},
		"issued":   {},
		"renewing": {},
		"failed":   {},
		"revoked":  {},
	}
)

// ACMEDeployTarget specifies a remote Nginx or Xray certificate deployment target.
type ACMEDeployTarget struct {
	ServerID   int64  `json:"server_id"`
	TargetType string `json:"target_type"` // "nginx" or "xray"
	PathCert   string `json:"path_cert"`
	PathKey    string `json:"path_key"`
}

// ACMECertificate stores certificate metadata and AES-256-GCM encrypted credentials/PEM material.
type ACMECertificate struct {
	ID                int64              `json:"id"`
	Domain            string             `json:"domain"`
	SANDomains        []string           `json:"san_domains"`
	Provider          string             `json:"provider"`
	KeyType           string             `json:"key_type"`
	ChallengeType     string             `json:"challenge_type"`
	DNSProvider       string             `json:"dns_provider"`
	DNSCredentials    string             `json:"-"`
	WebrootPath       string             `json:"webroot_path"`
	CertPEM           string             `json:"-"`
	KeyPEM            string             `json:"-"`
	Issuer            string             `json:"issuer"`
	FingerprintSHA256 string             `json:"fingerprint_sha256"`
	NotBefore         *time.Time         `json:"not_before"`
	NotAfter          *time.Time         `json:"not_after"`
	AutoRenew         bool               `json:"auto_renew"`
	RenewBeforeDays   int                `json:"renew_before_days"`
	Status            string             `json:"status"`
	LastError         string             `json:"last_error"`
	DeployTargets     []ACMEDeployTarget `json:"deploy_targets"`
	CreatedAt         time.Time          `json:"created_at"`
	UpdatedAt         time.Time          `json:"updated_at"`
}

func normalizeACMECertificate(c *ACMECertificate) error {
	c.Domain = strings.ToLower(strings.TrimSpace(c.Domain))
	if c.Domain == "" {
		return fmt.Errorf("%w: domain is required", ErrInvalidACMECert)
	}
	if c.Provider == "" {
		c.Provider = "letsencrypt"
	}
	if _, ok := allowedACMEProviders[c.Provider]; !ok {
		return fmt.Errorf("%w: unsupported provider %q", ErrInvalidACMECert, c.Provider)
	}
	if c.KeyType == "" {
		c.KeyType = "ec256"
	}
	if _, ok := allowedACMEKeyTypes[c.KeyType]; !ok {
		return fmt.Errorf("%w: unsupported key_type %q", ErrInvalidACMECert, c.KeyType)
	}
	if c.ChallengeType == "" {
		c.ChallengeType = "dns01"
	}
	if _, ok := allowedACMEChallenges[c.ChallengeType]; !ok {
		return fmt.Errorf("%w: unsupported challenge_type %q", ErrInvalidACMECert, c.ChallengeType)
	}
	if c.Status == "" {
		c.Status = "pending"
	}
	if _, ok := allowedACMEStatuses[c.Status]; !ok {
		return fmt.Errorf("%w: unsupported status %q", ErrInvalidACMECert, c.Status)
	}
	if c.RenewBeforeDays <= 0 {
		c.RenewBeforeDays = 30
	}
	if c.SANDomains == nil {
		c.SANDomains = []string{}
	}
	if c.DeployTargets == nil {
		c.DeployTargets = []ACMEDeployTarget{}
	}
	return nil
}

const acmeSelectColumns = `
	id, domain, san_domains_json, provider, key_type, challenge_type,
	dns_provider, dns_credentials_enc, webroot_path, cert_pem_enc, key_pem_enc,
	issuer, fingerprint_sha256, not_before, not_after,
	auto_renew, renew_before_days, status, last_error, deploy_targets_json,
	created_at, updated_at
`

func (r *TrafficRepository) scanACMECertificate(scanner rowScanner) (ACMECertificate, error) {
	var (
		c            ACMECertificate
		sanJSON      string
		dnsCredEnc   string
		certPEMEnc   string
		keyPEMEnc    string
		notBeforeRaw sql.NullString
		notAfterRaw  sql.NullString
		autoRenew    int
		targetsJSON  string
		createdRaw   string
		updatedRaw   string
	)
	err := scanner.Scan(
		&c.ID, &c.Domain, &sanJSON, &c.Provider, &c.KeyType, &c.ChallengeType,
		&c.DNSProvider, &dnsCredEnc, &c.WebrootPath, &certPEMEnc, &keyPEMEnc,
		&c.Issuer, &c.FingerprintSHA256, &notBeforeRaw, &notAfterRaw,
		&autoRenew, &c.RenewBeforeDays, &c.Status, &c.LastError, &targetsJSON,
		&createdRaw, &updatedRaw,
	)
	if err != nil {
		return ACMECertificate{}, err
	}
	if strings.TrimSpace(sanJSON) != "" {
		_ = json.Unmarshal([]byte(sanJSON), &c.SANDomains)
	}
	if c.SANDomains == nil {
		c.SANDomains = []string{}
	}
	if strings.TrimSpace(targetsJSON) != "" {
		_ = json.Unmarshal([]byte(targetsJSON), &c.DeployTargets)
	}
	if c.DeployTargets == nil {
		c.DeployTargets = []ACMEDeployTarget{}
	}
	if dnsCredEnc != "" {
		val, err := r.DecryptSecret(dnsCredEnc)
		if err != nil {
			return ACMECertificate{}, fmt.Errorf("decrypt acme dns credentials: %w", err)
		}
		c.DNSCredentials = val
	}
	if certPEMEnc != "" {
		val, err := r.DecryptSecret(certPEMEnc)
		if err != nil {
			return ACMECertificate{}, fmt.Errorf("decrypt acme cert pem: %w", err)
		}
		c.CertPEM = val
	}
	if keyPEMEnc != "" {
		val, err := r.DecryptSecret(keyPEMEnc)
		if err != nil {
			return ACMECertificate{}, fmt.Errorf("decrypt acme key pem: %w", err)
		}
		c.KeyPEM = val
	}
	if notBeforeRaw.Valid {
		c.NotBefore = parseSQLiteTimePtr(notBeforeRaw.String)
	}
	if notAfterRaw.Valid {
		c.NotAfter = parseSQLiteTimePtr(notAfterRaw.String)
	}
	c.AutoRenew = autoRenew != 0
	c.CreatedAt, _ = parseSQLiteTime(createdRaw)
	c.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
	return c, nil
}

// CreateACMECertificate inserts a new ACME certificate record, encrypting DNS credentials and PEMs.
func (r *TrafficRepository) CreateACMECertificate(ctx context.Context, c ACMECertificate) (ACMECertificate, error) {
	if r == nil || r.db == nil {
		return ACMECertificate{}, errors.New("traffic repository not initialized")
	}
	if err := normalizeACMECertificate(&c); err != nil {
		return ACMECertificate{}, err
	}
	sanJSON, err := json.Marshal(c.SANDomains)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encode san domains: %w", err)
	}
	targetsJSON, err := json.Marshal(c.DeployTargets)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encode deploy targets: %w", err)
	}
	dnsCredEnc, err := r.EncryptSecret(c.DNSCredentials)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encrypt acme dns credentials: %w", err)
	}
	certPEMEnc, err := r.EncryptSecret(c.CertPEM)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encrypt acme cert pem: %w", err)
	}
	keyPEMEnc, err := r.EncryptSecret(c.KeyPEM)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encrypt acme key pem: %w", err)
	}
	autoRenew := 0
	if c.AutoRenew {
		autoRenew = 1
	}

	res, err := r.db.ExecContext(ctx, `
		INSERT INTO acme_certificates (
			domain, san_domains_json, provider, key_type, challenge_type,
			dns_provider, dns_credentials_enc, webroot_path, cert_pem_enc, key_pem_enc,
			issuer, fingerprint_sha256, not_before, not_after,
			auto_renew, renew_before_days, status, last_error, deploy_targets_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		c.Domain, string(sanJSON), c.Provider, c.KeyType, c.ChallengeType,
		c.DNSProvider, dnsCredEnc, c.WebrootPath, certPEMEnc, keyPEMEnc,
		c.Issuer, c.FingerprintSHA256, formatNullableSQLiteTime(c.NotBefore), formatNullableSQLiteTime(c.NotAfter),
		autoRenew, c.RenewBeforeDays, c.Status, c.LastError, string(targetsJSON),
	)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("create acme certificate: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("acme certificate last insert id: %w", err)
	}
	return r.GetACMECertificate(ctx, id)
}

// GetACMECertificate retrieves an ACME certificate by ID with sensitive fields decrypted.
func (r *TrafficRepository) GetACMECertificate(ctx context.Context, id int64) (ACMECertificate, error) {
	if r == nil || r.db == nil {
		return ACMECertificate{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+acmeSelectColumns+` FROM acme_certificates WHERE id = ?`, id)
	c, err := r.scanACMECertificate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ACMECertificate{}, ErrACMECertNotFound
	}
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("get acme certificate: %w", err)
	}
	return c, nil
}

// GetACMECertificateByDomain retrieves an ACME certificate by exact domain name.
func (r *TrafficRepository) GetACMECertificateByDomain(ctx context.Context, domain string) (ACMECertificate, error) {
	if r == nil || r.db == nil {
		return ACMECertificate{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+acmeSelectColumns+` FROM acme_certificates WHERE domain = ?`, strings.ToLower(strings.TrimSpace(domain)))
	c, err := r.scanACMECertificate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ACMECertificate{}, ErrACMECertNotFound
	}
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("get acme certificate by domain: %w", err)
	}
	return c, nil
}

// ListACMECertificates lists ACME certificates optionally filtered by status.
func (r *TrafficRepository) ListACMECertificates(ctx context.Context, status string) ([]ACMECertificate, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	query := `SELECT ` + acmeSelectColumns + ` FROM acme_certificates`
	var args []any
	if trimmed := strings.TrimSpace(status); trimmed != "" {
		query += ` WHERE status = ?`
		args = append(args, trimmed)
	}
	query += ` ORDER BY id ASC`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list acme certificates: %w", err)
	}
	defer rows.Close()

	var out []ACMECertificate
	for rows.Next() {
		c, err := r.scanACMECertificate(rows)
		if err != nil {
			return nil, fmt.Errorf("scan acme certificate: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateACMECertificate updates an ACME certificate and re-encrypts updated sensitive fields.
func (r *TrafficRepository) UpdateACMECertificate(ctx context.Context, c ACMECertificate) (ACMECertificate, error) {
	if r == nil || r.db == nil {
		return ACMECertificate{}, errors.New("traffic repository not initialized")
	}
	if err := normalizeACMECertificate(&c); err != nil {
		return ACMECertificate{}, err
	}
	sanJSON, err := json.Marshal(c.SANDomains)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encode san domains: %w", err)
	}
	targetsJSON, err := json.Marshal(c.DeployTargets)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encode deploy targets: %w", err)
	}
	dnsCredEnc, err := r.EncryptSecret(c.DNSCredentials)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encrypt acme dns credentials: %w", err)
	}
	certPEMEnc, err := r.EncryptSecret(c.CertPEM)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encrypt acme cert pem: %w", err)
	}
	keyPEMEnc, err := r.EncryptSecret(c.KeyPEM)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("encrypt acme key pem: %w", err)
	}
	autoRenew := 0
	if c.AutoRenew {
		autoRenew = 1
	}

	res, err := r.db.ExecContext(ctx, `
		UPDATE acme_certificates SET
			domain = ?, san_domains_json = ?, provider = ?, key_type = ?, challenge_type = ?,
			dns_provider = ?, dns_credentials_enc = ?, webroot_path = ?,
			cert_pem_enc = ?, key_pem_enc = ?, issuer = ?, fingerprint_sha256 = ?,
			not_before = ?, not_after = ?, auto_renew = ?, renew_before_days = ?,
			status = ?, last_error = ?, deploy_targets_json = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`,
		c.Domain, string(sanJSON), c.Provider, c.KeyType, c.ChallengeType,
		c.DNSProvider, dnsCredEnc, c.WebrootPath,
		certPEMEnc, keyPEMEnc, c.Issuer, c.FingerprintSHA256,
		formatNullableSQLiteTime(c.NotBefore), formatNullableSQLiteTime(c.NotAfter),
		autoRenew, c.RenewBeforeDays, c.Status, c.LastError, string(targetsJSON), c.ID,
	)
	if err != nil {
		return ACMECertificate{}, fmt.Errorf("update acme certificate: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ACMECertificate{}, ErrACMECertNotFound
	}
	return r.GetACMECertificate(ctx, c.ID)
}

// UpdateACMEDeployTargets replaces the deployment targets JSON for a certificate.
func (r *TrafficRepository) UpdateACMEDeployTargets(ctx context.Context, id int64, targets []ACMEDeployTarget) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	if targets == nil {
		targets = []ACMEDeployTarget{}
	}
	for _, t := range targets {
		if t.TargetType != "nginx" && t.TargetType != "xray" {
			return fmt.Errorf("%w: invalid deploy target_type %q", ErrInvalidACMECert, t.TargetType)
		}
	}
	targetsJSON, err := json.Marshal(targets)
	if err != nil {
		return fmt.Errorf("encode deploy targets: %w", err)
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE acme_certificates
		SET deploy_targets_json = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, string(targetsJSON), id)
	if err != nil {
		return fmt.Errorf("update acme deploy targets: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrACMECertNotFound
	}
	return nil
}

// DeleteACMECertificate removes an ACME certificate record.
func (r *TrafficRepository) DeleteACMECertificate(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM acme_certificates WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete acme certificate: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrACMECertNotFound
	}
	return nil
}

// ListCertificatesDueForRenewal returns auto-renew certificates whose expiry is within renew_before_days of now.
func (r *TrafficRepository) ListCertificatesDueForRenewal(ctx context.Context, now time.Time) ([]ACMECertificate, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+acmeSelectColumns+`
		FROM acme_certificates
		WHERE auto_renew = 1 AND status IN ('issued','failed') AND not_after IS NOT NULL
		ORDER BY not_after ASC, id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list certificates due for renewal: %w", err)
	}
	defer rows.Close()

	var due []ACMECertificate
	nowUTC := now.UTC()
	for rows.Next() {
		c, err := r.scanACMECertificate(rows)
		if err != nil {
			return nil, fmt.Errorf("scan acme certificate for renewal: %w", err)
		}
		if c.NotAfter == nil {
			continue
		}
		threshold := nowUTC.AddDate(0, 0, c.RenewBeforeDays)
		if !c.NotAfter.After(threshold) {
			due = append(due, c)
		}
	}
	return due, rows.Err()
}
