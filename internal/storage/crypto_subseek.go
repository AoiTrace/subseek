package storage

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// secretPrefixV1 marks AES-256-GCM encrypted secrets encoded as standard base64(nonce||ciphertext||tag).
	secretPrefixV1 = "enc:v1:"
	// masterKeyFileName stores the auto-generated 32-byte master key hex inside the SQLite data directory.
	masterKeyFileName = ".subseek.key"
	// aes256KeyLen is the required AES-256 key length in bytes.
	aes256KeyLen = 32
	// envMasterKey is the environment variable name used to supply the master key.
	envMasterKey = "SUBSEEK_MASTER_KEY"
)

var (
	// ErrMasterKeyNotSet indicates the repository does not have an initialized AES-256 master key.
	ErrMasterKeyNotSet = errors.New("master encryption key not configured")
	// ErrInvalidMasterKey indicates an empty or unusable master key was provided.
	ErrInvalidMasterKey = errors.New("master encryption key must not be empty")
	// ErrInvalidCiphertext indicates a stored secret is missing its version prefix or failed decoding/authentication.
	ErrInvalidCiphertext = errors.New("invalid encrypted secret")
)

// IsEncryptedSecret reports whether value already carries the versioned encryption prefix.
func IsEncryptedSecret(value string) bool {
	return strings.HasPrefix(value, secretPrefixV1)
}

// deriveMasterKey normalizes arbitrary non-empty key material into a 32-byte AES-256 key.
// Exact 32-byte inputs are copied directly; all other non-empty inputs are hashed with SHA-256.
func deriveMasterKey(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, ErrInvalidMasterKey
	}
	if len(raw) == aes256KeyLen {
		key := make([]byte, aes256KeyLen)
		copy(key, raw)
		return key, nil
	}
	sum := sha256.Sum256(raw)
	key := make([]byte, aes256KeyLen)
	copy(key, sum[:])
	return key, nil
}

// parseMasterKeyString decodes a hex/base64 32-byte key if formatted as such, otherwise derives via SHA-256.
func parseMasterKeyString(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, ErrInvalidMasterKey
	}
	if len(trimmed) == aes256KeyLen*2 {
		if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == aes256KeyLen {
			return decoded, nil
		}
	}
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) == aes256KeyLen {
		return decoded, nil
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(trimmed); err == nil && len(decoded) == aes256KeyLen {
		return decoded, nil
	}
	return deriveMasterKey([]byte(trimmed))
}

func loadOrInitMasterKey(dataDir string) ([]byte, error) {
	if envVal := strings.TrimSpace(os.Getenv(envMasterKey)); envVal != "" {
		return parseMasterKeyString(envVal)
	}

	if dataDir == "" {
		key := make([]byte, aes256KeyLen)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			return nil, fmt.Errorf("generate ephemeral master key: %w", err)
		}
		return key, nil
	}

	keyPath := filepath.Join(dataDir, masterKeyFileName)
	if data, err := os.ReadFile(keyPath); err == nil {
		if len(data) == aes256KeyLen {
			return deriveMasterKey(data)
		}
		return parseMasterKeyString(string(data))
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read master key file: %w", err)
	}

	key := make([]byte, aes256KeyLen)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("generate master key: %w", err)
	}

	f, err := os.OpenFile(keyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			data, readErr := os.ReadFile(keyPath)
			if readErr != nil {
				return nil, fmt.Errorf("read existing master key file: %w", readErr)
			}
			if len(data) == aes256KeyLen {
				return deriveMasterKey(data)
			}
			return parseMasterKeyString(string(data))
		}
		return nil, fmt.Errorf("create master key file: %w", err)
	}

	encoded := hex.EncodeToString(key) + "\n"
	if _, writeErr := f.WriteString(encoded); writeErr != nil {
		_ = f.Close()
		_ = os.Remove(keyPath)
		return nil, fmt.Errorf("write master key file: %w", writeErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		_ = os.Remove(keyPath)
		return nil, fmt.Errorf("close master key file: %w", closeErr)
	}

	return key, nil
}

// SetMasterKey configures the AES-256-GCM master key used to encrypt sensitive fields at rest.
// Exact 32-byte keys are copied directly; other non-empty slices are derived via SHA-256.
func (r *TrafficRepository) SetMasterKey(key []byte) error {
	if r == nil {
		return errors.New("traffic repository not initialized")
	}
	derived, err := deriveMasterKey(key)
	if err != nil {
		return err
	}
	r.cryptoMu.Lock()
	defer r.cryptoMu.Unlock()
	r.masterKey = derived
	return nil
}

func (r *TrafficRepository) getGCM() (cipher.AEAD, error) {
	if r == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	r.cryptoMu.RLock()
	if len(r.masterKey) != aes256KeyLen {
		r.cryptoMu.RUnlock()
		return nil, ErrMasterKeyNotSet
	}
	keyCopy := make([]byte, aes256KeyLen)
	copy(keyCopy, r.masterKey)
	r.cryptoMu.RUnlock()

	block, err := aes.NewCipher(keyCopy)
	if err != nil {
		return nil, fmt.Errorf("init aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init aes-gcm: %w", err)
	}
	return gcm, nil
}

// EncryptSecret encrypts plaintext with AES-256-GCM using a fresh random 12-byte nonce.
// Empty strings stay empty, and values already prefixed with "enc:v1:" are returned unchanged
// to prevent accidental double encryption.
func (r *TrafficRepository) EncryptSecret(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if IsEncryptedSecret(plaintext) {
		return plaintext, nil
	}

	gcm, err := r.getGCM()
	if err != nil {
		return "", err
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate gcm nonce: %w", err)
	}

	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return secretPrefixV1 + base64.StdEncoding.EncodeToString(sealed), nil
}

// DecryptSecret verifies and decrypts an "enc:v1:" AES-256-GCM ciphertext produced by EncryptSecret.
// Empty strings stay empty.
func (r *TrafficRepository) DecryptSecret(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if !IsEncryptedSecret(ciphertext) {
		return "", ErrInvalidCiphertext
	}

	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, secretPrefixV1))
	if err != nil {
		return "", fmt.Errorf("%w: base64 decode: %v", ErrInvalidCiphertext, err)
	}

	gcm, err := r.getGCM()
	if err != nil {
		return "", err
	}
	nonceSize := gcm.NonceSize()
	if len(raw) < nonceSize+gcm.Overhead() {
		return "", fmt.Errorf("%w: payload too short", ErrInvalidCiphertext)
	}

	nonce, body := raw[:nonceSize], raw[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, body, nil)
	if err != nil {
		return "", fmt.Errorf("%w: auth failed", ErrInvalidCiphertext)
	}

	return string(plaintext), nil
}

// HashAgentToken returns the lowercase SHA-256 hex digest and short display prefix (up to 8 chars)
// for a raw agent token. Plaintext tokens are never persisted in SQLite.
func HashAgentToken(rawToken string) (hashHex string, prefix string) {
	trimmed := strings.TrimSpace(rawToken)
	sum := sha256.Sum256([]byte(trimmed))
	hashHex = hex.EncodeToString(sum[:])

	runes := []rune(trimmed)
	if len(runes) > 8 {
		runes = runes[:8]
	}
	prefix = string(runes)
	return hashHex, prefix
}

// ConstantTimeEqual compares two strings in constant time.
func ConstantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// VerifyAgentTokenHash checks whether rawToken matches storedHashHex in constant time.
func VerifyAgentTokenHash(rawToken, storedHashHex string) bool {
	trimmedToken := strings.TrimSpace(rawToken)
	trimmedHash := strings.ToLower(strings.TrimSpace(storedHashHex))
	if trimmedToken == "" || trimmedHash == "" {
		return false
	}
	computed, _ := HashAgentToken(trimmedToken)
	return ConstantTimeEqual(computed, trimmedHash)
}

func generateRandomHex(numBytes int) (string, error) {
	if numBytes <= 0 {
		return "", errors.New("random byte length must be positive")
	}
	buf := make([]byte, numBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("generate random bytes: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
