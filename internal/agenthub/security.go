package agenthub

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// MaxBackupMasterURLs is the maximum number of backup master URLs per server.
	MaxBackupMasterURLs = 5
	// DefaultTimestampWindow is the allowed clock skew window for agent requests (±300s).
	DefaultTimestampWindow = 300 * time.Second
	// DefaultNonceTTL is how long seen nonces are retained to block replay attacks.
	DefaultNonceTTL = 10 * time.Minute
	// MaxNonceCacheSize bounds memory growth under replay floods.
	MaxNonceCacheSize = 100000

	encPrefix = "enc:v1:"
)

var (
	ErrMissingAuthHeader  = errors.New("missing agent authentication header")
	ErrInvalidTimestamp   = errors.New("invalid or expired agent timestamp")
	ErrInvalidNonce       = errors.New("invalid agent nonce")
	ErrReplayNonce        = errors.New("replayed agent nonce detected")
	ErrInvalidToken       = errors.New("invalid agent token")
	ErrInvalidSignature   = errors.New("invalid agent HMAC signature")
	ErrRoleForbidden      = errors.New("command not permitted for server role")
	ErrOpNotAllowed       = errors.New("operation is not in whitelist")
	ErrSSRFBlocked        = errors.New("target address resolves to a private, loopback, or reserved network")
	ErrTooManyBackupURLs  = errors.New("backup_master_urls exceeds maximum of 5")
	ErrInvalidRole        = errors.New("invalid server role")
	ErrInvalidCommMode    = errors.New("invalid server comm_mode")
	ErrInvalidXrayMode    = errors.New("invalid server xray_mode")
	ErrInvalidBackupURL   = errors.New("invalid backup master URL")
	ErrInvalidDomain      = errors.New("invalid domain or hostname")
	ErrEmptyEncryptionKey = errors.New("encryption key must not be empty")
	ErrInvalidCiphertext  = errors.New("invalid encrypted value")
)

var blockedCIDRs = func() []*net.IPNet {
	cidrs := []string{
		"0.0.0.0/8",
		"10.0.0.0/8",
		"100.64.0.0/10",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"172.16.0.0/12",
		"192.0.0.0/24",
		"192.0.2.0/24",
		"192.168.0.0/16",
		"198.18.0.0/15",
		"198.51.100.0/24",
		"203.0.113.0/24",
		"224.0.0.0/4",
		"240.0.0.0/4",
		"::1/128",
		"::/128",
		"fc00::/7",
		"fe80::/10",
		"ff00::/8",
		"2001:db8::/32",
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		if _, n, err := net.ParseCIDR(c); err == nil {
			out = append(out, n)
		}
	}
	return out
}()

// SSRFOptions customizes SSRF checks (primarily for isolated local httptest verification).
type SSRFOptions struct {
	AllowLoopback bool
	SkipDNSLookup bool
	Resolver      func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// IsBlockedIP reports whether ip falls into loopback, private, link-local, metadata, or reserved ranges.
func IsBlockedIP(ip net.IP, allowLoopback bool) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if allowLoopback && ip.IsLoopback() {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, n := range blockedCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateDomainHost rejects empty hosts, URL schemes/paths, localhost, cloud metadata names, and private/reserved IPs.
func ValidateDomainHost(ctx context.Context, rawHost string, opts ...SSRFOptions) error {
	var opt SSRFOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	host := strings.TrimSpace(rawHost)
	if host == "" {
		return ErrInvalidDomain
	}
	if strings.ContainsAny(host, " \t\r\n/@?#\\") {
		return ErrInvalidDomain
	}
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return ErrInvalidDomain
	}
	lower := strings.ToLower(host)
	if !opt.AllowLoopback && (lower == "localhost" || strings.HasSuffix(lower, ".localhost") || strings.HasSuffix(lower, ".local") || lower == "metadata.google.internal") {
		return ErrSSRFBlocked
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsBlockedIP(ip, opt.AllowLoopback) {
			return ErrSSRFBlocked
		}
		return nil
	}
	if opt.SkipDNSLookup {
		return nil
	}
	resolve := opt.Resolver
	if resolve == nil {
		resolve = net.DefaultResolver.LookupIPAddr
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := resolve(lookupCtx, host)
	if err != nil {
		// Unresolvable hostnames cannot be proven safe against DNS rebinding/internal targets.
		return fmt.Errorf("%w: resolve %s: %v", ErrSSRFBlocked, host, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("%w: empty DNS result for %s", ErrSSRFBlocked, host)
	}
	for _, a := range addrs {
		if IsBlockedIP(a.IP, opt.AllowLoopback) {
			return ErrSSRFBlocked
		}
	}
	return nil
}

// ValidateExternalURL validates an http/https URL and enforces SSRF checks on its host.
func ValidateExternalURL(ctx context.Context, rawURL string, opts ...SSRFOptions) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", ErrInvalidBackupURL
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidBackupURL, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%w: scheme must be http or https", ErrInvalidBackupURL)
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("%w: missing hostname", ErrInvalidBackupURL)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: embedded credentials are not allowed", ErrInvalidBackupURL)
	}
	if err := ValidateDomainHost(ctx, u.Hostname(), opts...); err != nil {
		return "", err
	}
	return u.String(), nil
}

// ValidateBackupMasterURLs validates up to 5 backup master URLs with strict SSRF protection.
func ValidateBackupMasterURLs(ctx context.Context, urls []string, opts ...SSRFOptions) ([]string, error) {
	if len(urls) == 0 {
		return []string{}, nil
	}
	if len(urls) > MaxBackupMasterURLs {
		return nil, ErrTooManyBackupURLs
	}
	seen := make(map[string]struct{}, len(urls))
	out := make([]string, 0, len(urls))
	for _, raw := range urls {
		normalized, err := ValidateExternalURL(ctx, raw, opts...)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[normalized]; dup {
			continue
		}
		seen[normalized] = struct{}{}
		out = append(out, normalized)
	}
	return out, nil
}

// ValidateRole validates server role values.
func ValidateRole(role string) error {
	switch role {
	case RoleFull, RoleMonitorOnly, RoleLiteLanding:
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidRole, role)
	}
}

// ValidateCommMode validates server communication mode values.
func ValidateCommMode(mode string) error {
	switch mode {
	case CommWS, CommHTTP, CommPull:
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidCommMode, mode)
	}
}

// ValidateXrayMode validates server Xray mode values.
func ValidateXrayMode(mode string) error {
	switch mode {
	case XrayEmbedded, XrayExternal, XrayDisabled:
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidXrayMode, mode)
	}
}

var allowedOps = map[string]struct{}{
	OpXrayInstall:   {},
	OpXrayStart:     {},
	OpXrayStop:      {},
	OpXrayRestart:   {},
	OpXrayUninstall: {},
	OpNginxInstall:  {},
	OpNginxReload:   {},
	OpAgentUpgrade:  {},
	OpGeodataUpdate: {},
}

// IsAllowedOp checks if op is in the strict ops.exec whitelist.
func IsAllowedOp(op string) bool {
	_, ok := allowedOps[op]
	return ok
}

// CheckRolePermission enforces the 3-role command permission matrix in docs/ARCHITECTURE.md section 3.4.
func CheckRolePermission(role, msgType, op string) error {
	if err := ValidateRole(role); err != nil {
		return err
	}
	if msgType == MsgOpsExec && op != "" && !IsAllowedOp(op) {
		return fmt.Errorf("%w: %q", ErrOpNotAllowed, op)
	}
	if strings.HasPrefix(msgType, "agent.") || msgType == MsgStatsReport {
		return nil
	}
	switch role {
	case RoleFull:
		return nil
	case RoleMonitorOnly:
		switch msgType {
		case MsgForwardStatus, MsgNginxDeploy,
			MsgRealityProbe, MsgRealityProbeResp,
			MsgProbeNetcheck, MsgProbeNetcheckResp,
			MsgForwardHopProbe, MsgForwardHopProbeResp:
			return nil
		case MsgOpsExec:
			if strings.HasPrefix(op, "xray.") {
				return fmt.Errorf("%w: role %s cannot execute %s", ErrRoleForbidden, role, op)
			}
			return nil
		case MsgOpsStream:
			return nil
		default:
			return fmt.Errorf("%w: role %s cannot dispatch %s", ErrRoleForbidden, role, msgType)
		}
	case RoleLiteLanding:
		switch msgType {
		case MsgRealityProbe, MsgRealityProbeResp,
			MsgForwardSync, MsgForwardSyncResult, MsgForwardStatus,
			MsgTunnelSync, MsgTunnelSyncResult,
			MsgForwardHopProbe, MsgForwardHopProbeResp,
			MsgForwardIperf3, MsgForwardIperf3Resp,
			MsgProbeNetcheck, MsgProbeNetcheckResp:
			return nil
		case MsgOpsExec:
			if op != OpAgentUpgrade {
				return fmt.Errorf("%w: role %s only allows %s, got %s", ErrRoleForbidden, role, OpAgentUpgrade, op)
			}
			return nil
		case MsgOpsStream:
			return nil
		default:
			return fmt.Errorf("%w: role %s cannot dispatch %s", ErrRoleForbidden, role, msgType)
		}
	}
	return ErrRoleForbidden
}

func serverSupportsXrayPolicy(srv *ServerRecord) bool {
	return srv != nil && srv.Role == RoleFull && srv.XrayMode != XrayDisabled
}

// CheckServerCommandPermission is the canonical policy gate combining role and xray_mode checks.
func CheckServerCommandPermission(srv *ServerRecord, msgType, op string) error {
	if srv == nil {
		return ErrServerNotFound
	}
	if err := CheckRolePermission(srv.Role, msgType, op); err != nil {
		return err
	}
	if !serverSupportsXrayPolicy(srv) {
		switch msgType {
		case MsgXrayConfigSync, MsgXrayModeSwitch, MsgRateLimitPush, MsgXrayInboundsScan:
			return fmt.Errorf("%w: xray_mode is disabled on server %d", ErrRoleForbidden, srv.ID)
		case MsgOpsExec:
			if strings.HasPrefix(op, "xray.") {
				return fmt.Errorf("%w: cannot execute %s while xray_mode is disabled", ErrRoleForbidden, op)
			}
		}
	}
	return nil
}

// HashToken returns the lowercase SHA-256 hex digest of raw.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// GenerateToken produces a random agent token, its SHA-256 hash, and an 8-char UI prefix.
func GenerateToken() (raw, hash, prefix string, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", err
	}
	raw = hex.EncodeToString(buf)
	hash = HashToken(raw)
	prefix = raw[:8]
	return raw, hash, prefix, nil
}

// GenerateSecret produces a 32-byte random hex secret suitable for HMAC-SHA256.
func GenerateSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// SignRequest computes hex(HMAC-SHA256(secret, ts+"\n"+nonce+"\n"+method+"\n"+path+"\n"+sha256hex(body))).
func SignRequest(secret, timestamp, nonce, method, path string, body []byte) string {
	bodySum := sha256.Sum256(body)
	canonical := strings.Join([]string{
		timestamp,
		nonce,
		strings.ToUpper(method),
		path,
		hex.EncodeToString(bodySum[:]),
	}, "\n")
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(canonical))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyTokenHash compares raw token's SHA-256 digest against expectedHash in constant time.
func VerifyTokenHash(rawToken, expectedHash string) bool {
	if rawToken == "" || expectedHash == "" {
		return false
	}
	got := HashToken(rawToken)
	return subtle.ConstantTimeCompare([]byte(got), []byte(strings.ToLower(expectedHash))) == 1
}

// VerifyRequest validates token hash, ±300s timestamp window, nonce uniqueness, and HMAC-SHA256 signature.
func VerifyRequest(tokenHash, secret, method, path string, body []byte, hdr Headers, now time.Time, window time.Duration, nonces *NonceCache) error {
	if hdr.Token == "" || hdr.Timestamp == "" || hdr.Nonce == "" || hdr.Signature == "" {
		return ErrMissingAuthHeader
	}
	if !VerifyTokenHash(hdr.Token, tokenHash) {
		return ErrInvalidToken
	}
	if window <= 0 {
		window = DefaultTimestampWindow
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(hdr.Timestamp), 10, 64)
	if err != nil {
		return ErrInvalidTimestamp
	}
	diff := now.Unix() - ts
	if diff < 0 {
		diff = -diff
	}
	if time.Duration(diff)*time.Second > window {
		return ErrInvalidTimestamp
	}
	nonce := strings.TrimSpace(hdr.Nonce)
	if len(nonce) < 16 || len(nonce) > 128 {
		return ErrInvalidNonce
	}
	expectedSig := SignRequest(secret, strings.TrimSpace(hdr.Timestamp), nonce, method, path, body)
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(strings.TrimSpace(hdr.Signature))), []byte(expectedSig)) != 1 {
		return ErrInvalidSignature
	}
	// Only consume nonce after signature verification succeeds so bogus requests cannot poison the cache.
	if nonces != nil {
		if !nonces.CheckAndStore(tokenHash+":"+nonce, now) {
			return ErrReplayNonce
		}
	}
	return nil
}

// NonceCache is a concurrent-safe sliding-window anti-replay cache with TTL eviction.
type NonceCache struct {
	mu          sync.Mutex
	ttl         time.Duration
	maxSize     int
	seen        map[string]time.Time
	lastCleanup time.Time
}

// NewNonceCache constructs a NonceCache with the specified TTL.
func NewNonceCache(ttl time.Duration) *NonceCache {
	if ttl <= 0 {
		ttl = DefaultNonceTTL
	}
	return &NonceCache{
		ttl:         ttl,
		maxSize:     MaxNonceCacheSize,
		seen:        make(map[string]time.Time),
		lastCleanup: time.Now(),
	}
}

// CheckAndStore returns false if key was already seen within TTL; otherwise records it and returns true.
func (c *NonceCache) CheckAndStore(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.lastCleanup) >= time.Minute || len(c.seen) >= c.maxSize {
		c.cleanupLocked(now)
	}
	if exp, exists := c.seen[key]; exists && now.Before(exp) {
		return false
	}
	if len(c.seen) >= c.maxSize {
		// Evict oldest entry when saturated.
		var oldestKey string
		var oldestExp time.Time
		for k, v := range c.seen {
			if oldestKey == "" || v.Before(oldestExp) {
				oldestKey = k
				oldestExp = v
			}
		}
		if oldestKey != "" {
			delete(c.seen, oldestKey)
		}
	}
	c.seen[key] = now.Add(c.ttl)
	return true
}

// Cleanup removes expired entries from the cache.
func (c *NonceCache) Cleanup(now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cleanupLocked(now)
}

func (c *NonceCache) cleanupLocked(now time.Time) int {
	removed := 0
	for k, exp := range c.seen {
		if !now.Before(exp) {
			delete(c.seen, k)
			removed++
		}
	}
	c.lastCleanup = now
	return removed
}

// Encryptor protects sensitive secrets stored in SQLite (HMAC secrets, proxy creds, ACME keys).
type Encryptor interface {
	Encrypt(plaintext string) (string, error)
	Decrypt(ciphertext string) (string, error)
}

// AESGCMEncryptor encrypts strings with AES-256-GCM using a SHA-256-derived master key.
type AESGCMEncryptor struct {
	aead cipher.AEAD
}

// NewAESGCMEncryptor creates an AES-256-GCM encryptor from a master key phrase or bytes.
func NewAESGCMEncryptor(masterKey []byte) (*AESGCMEncryptor, error) {
	if len(masterKey) == 0 {
		return nil, ErrEmptyEncryptionKey
	}
	sum := sha256.Sum256(masterKey)
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &AESGCMEncryptor{aead: aead}, nil
}

// Encrypt returns an "enc:v1:" prefixed base64 ciphertext.
func (e *AESGCMEncryptor) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, e.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := e.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return encPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt decrypts an "enc:v1:" prefixed ciphertext. Legacy empty strings return "".
func (e *AESGCMEncryptor) Decrypt(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if !strings.HasPrefix(ciphertext, encPrefix) {
		return "", ErrInvalidCiphertext
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, encPrefix))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidCiphertext, err)
	}
	ns := e.aead.NonceSize()
	if len(raw) < ns {
		return "", ErrInvalidCiphertext
	}
	plain, err := e.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidCiphertext, err)
	}
	return string(plain), nil
}
