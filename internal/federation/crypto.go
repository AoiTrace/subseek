package federation

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	tokenRawPrefix = "sfed_"
	tokenRandBytes = 32
	tokenDispLen   = 8
	nonceByteLen   = 16
	gcmNonceLen    = 12
)

// GenerateShareToken returns a high-entropy sfed_* token, its SHA-256 hex hash, and an 8-char prefix.
func GenerateShareToken() (raw, hashHex, prefix string, err error) {
	buf := make([]byte, tokenRandBytes)
	if _, err = io.ReadFull(rand.Reader, buf); err != nil {
		return "", "", "", fmt.Errorf("generate share token: %w", err)
	}
	raw = tokenRawPrefix + hex.EncodeToString(buf)
	hashHex = HashToken(raw)
	if len(raw) >= tokenDispLen {
		prefix = raw[:tokenDispLen]
	} else {
		prefix = raw
	}
	return raw, hashHex, prefix, nil
}

// HashToken returns the lowercase SHA-256 hex digest of a raw token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ConstantTimeHashEqual compares two hex SHA-256 digests in constant time.
func ConstantTimeHashEqual(a, b string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// GenerateNonce returns a random 16-byte nonce encoded as 32 lowercase hex chars.
func GenerateNonce() (string, error) {
	buf := make([]byte, nonceByteLen)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// GenerateX25519KeyPair returns a fresh X25519 private key and its base64url public key string.
func GenerateX25519KeyPair() (*ecdh.PrivateKey, string, error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", fmt.Errorf("generate X25519 key: %w", err)
	}
	pub := base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes())
	return priv, pub, nil
}

// EncodePrivateKey encodes an X25519 private key to base64url for encrypted storage.
func EncodePrivateKey(priv *ecdh.PrivateKey) string {
	return base64.RawURLEncoding.EncodeToString(priv.Bytes())
}

// DecodePrivateKey parses a base64url-encoded X25519 private key.
func DecodePrivateKey(encoded string) (*ecdh.PrivateKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) != 32 {
		return nil, ErrInvalidPublicKey
	}
	return ecdh.X25519().NewPrivateKey(raw)
}

// DecodePublicKey parses a base64url-encoded X25519 public key.
func DecodePublicKey(encoded string) (*ecdh.PublicKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) != 32 {
		return nil, ErrInvalidPublicKey
	}
	pub, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, ErrInvalidPublicKey
	}
	return pub, nil
}

// hkdfSHA256 implements RFC 5869 HKDF with SHA-256 using only Go standard library.
func hkdfSHA256(secret, salt, info []byte, outLen int) ([]byte, error) {
	if outLen <= 0 || outLen > 255*sha256.Size {
		return nil, errors.New("invalid HKDF output length")
	}
	if len(salt) == 0 {
		salt = make([]byte, sha256.Size)
	}
	// Extract
	prkMac := hmac.New(sha256.New, salt)
	prkMac.Write(secret)
	prk := prkMac.Sum(nil)

	// Expand
	okm := make([]byte, 0, outLen)
	var prev []byte
	for counter := byte(1); len(okm) < outLen; counter++ {
		h := hmac.New(sha256.New, prk)
		h.Write(prev)
		h.Write(info)
		h.Write([]byte{counter})
		prev = h.Sum(nil)
		okm = append(okm, prev...)
	}
	return okm[:outLen], nil
}

// DeriveSessionKeys computes distinct 32-byte request and response AES-256-GCM keys
// via X25519 ECDH + RFC 5869 HKDF-SHA256(shared, salt=nonce, info="subseek-fed-v1").
func DeriveSessionKeys(localPriv *ecdh.PrivateKey, remotePub *ecdh.PublicKey, nonceBytes []byte) (reqKey, respKey []byte, err error) {
	if localPriv == nil || remotePub == nil {
		return nil, nil, ErrInvalidPublicKey
	}
	shared, err := localPriv.ECDH(remotePub)
	if err != nil {
		return nil, nil, fmt.Errorf("ecdh agreement: %w", err)
	}
	okm, err := hkdfSHA256(shared, nonceBytes, []byte(ProtocolVersion), 64)
	if err != nil {
		return nil, nil, err
	}
	return okm[:32], okm[32:64], nil
}

func requestAAD(method, requestURI, timestamp, nonceHex string) []byte {
	return []byte("REQ\n" + strings.ToUpper(method) + "\n" + requestURI + "\n" + timestamp + "\n" + nonceHex)
}

func responseAAD(status int, requestURI, timestamp, nonceHex string) []byte {
	return []byte("RESP\n" + strconv.Itoa(status) + "\n" + requestURI + "\n" + timestamp + "\n" + nonceHex)
}

// ComputeRequestMAC computes a base64url-encoded HMAC-SHA256 proof over request AAD using reqKey.
func ComputeRequestMAC(reqKey, aad []byte) string {
	mac := hmac.New(sha256.New, reqKey)
	mac.Write(aad)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyRequestMAC verifies a base64url-encoded HMAC-SHA256 proof over request AAD in constant time.
func VerifyRequestMAC(reqKey, aad []byte, macB64 string) bool {
	sig, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(macB64))
	if err != nil || len(sig) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, reqKey)
	mac.Write(aad)
	return hmac.Equal(mac.Sum(nil), sig)
}

// SealEnvelope encrypts plaintext with AES-256-GCM using a fresh 12-byte random nonce and AAD.
func SealEnvelope(key, plaintext, aad []byte, nonceHex, clientPub string) (EncryptedEnvelope, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return EncryptedEnvelope{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return EncryptedEnvelope{}, err
	}
	gcmNonce := make([]byte, gcmNonceLen)
	if _, err := io.ReadFull(rand.Reader, gcmNonce); err != nil {
		return EncryptedEnvelope{}, err
	}
	sealed := aead.Seal(nil, gcmNonce, plaintext, aad)
	return EncryptedEnvelope{
		Version:    1,
		ClientPub:  clientPub,
		Nonce:      nonceHex,
		GCMNonce:   base64.RawURLEncoding.EncodeToString(gcmNonce),
		Ciphertext: base64.RawURLEncoding.EncodeToString(sealed),
	}, nil
}

// OpenEnvelope verifies and decrypts an EncryptedEnvelope using AES-256-GCM and AAD.
func OpenEnvelope(key []byte, env EncryptedEnvelope, aad []byte) ([]byte, error) {
	if env.Version != 1 {
		return nil, ErrDecryptFailed
	}
	gcmNonce, err := base64.RawURLEncoding.DecodeString(env.GCMNonce)
	if err != nil || len(gcmNonce) != gcmNonceLen {
		return nil, ErrDecryptFailed
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(env.Ciphertext)
	if err != nil || len(ciphertext) == 0 {
		return nil, ErrDecryptFailed
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, gcmNonce, ciphertext, aad)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	return plain, nil
}

func validateTimestamp(tsStr string, now time.Time, window time.Duration) error {
	tsStr = strings.TrimSpace(tsStr)
	if tsStr == "" {
		return ErrMissingHeader
	}
	sec, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return ErrInvalidTimestamp
	}
	reqTime := time.Unix(sec, 0)
	diff := now.Sub(reqTime)
	if diff < 0 {
		diff = -diff
	}
	if diff > window {
		return ErrInvalidTimestamp
	}
	return nil
}

func decodeNonceHex(nonceHex string) ([]byte, error) {
	n := strings.ToLower(strings.TrimSpace(nonceHex))
	if len(n) != nonceByteLen*2 {
		return nil, ErrInvalidNonce
	}
	b, err := hex.DecodeString(n)
	if err != nil || len(b) != nonceByteLen {
		return nil, ErrInvalidNonce
	}
	return b, nil
}

type nonceCache struct {
	mu      sync.Mutex
	seen    map[string]time.Time
	ttl     time.Duration
	maxSize int
}

func newNonceCache(ttl time.Duration, maxSize int) *nonceCache {
	if ttl <= 0 {
		ttl = DefaultNonceTTL
	}
	if maxSize <= 0 {
		maxSize = MaxNonceCacheSize
	}
	return &nonceCache{
		seen:    make(map[string]time.Time),
		ttl:     ttl,
		maxSize: maxSize,
	}
}

// CheckAndRecord returns ErrReplayNonce if key was already seen within TTL.
func (c *nonceCache) CheckAndRecord(key string, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.seen) >= c.maxSize {
		for k, exp := range c.seen {
			if !now.Before(exp) {
				delete(c.seen, k)
			}
		}
		if len(c.seen) >= c.maxSize {
			// Evict oldest-ish entry to remain bounded under flood.
			for k := range c.seen {
				delete(c.seen, k)
				break
			}
		}
	}
	if exp, exists := c.seen[key]; exists && now.Before(exp) {
		return ErrReplayNonce
	}
	c.seen[key] = now.Add(c.ttl)
	return nil
}
