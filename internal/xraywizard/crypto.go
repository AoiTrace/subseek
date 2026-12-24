package xraywizard

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
)

// GenerateRealityKeyPair creates an X25519 key pair encoded in unpadded base64url (Xray x25519 format).
func GenerateRealityKeyPair() (privateKey, publicKey string, err error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate x25519 key: %w", err)
	}
	privateKey = base64.RawURLEncoding.EncodeToString(priv.Bytes())
	publicKey = base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes())
	return privateKey, publicKey, nil
}

// GenerateWireGuardKeyPair creates an X25519 key pair encoded in standard base64 (WireGuard format).
func GenerateWireGuardKeyPair() (privateKey, publicKey string, err error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate wireguard key: %w", err)
	}
	privateKey = base64.StdEncoding.EncodeToString(priv.Bytes())
	publicKey = base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
	return privateKey, publicKey, nil
}

// DeriveRealityPublicKey derives the unpadded base64url X25519 public key from a Reality private key.
func DeriveRealityPublicKey(privateKey string) (string, error) {
	raw, err := decodeX25519Key(privateKey)
	if err != nil {
		return "", fmt.Errorf("decode reality private key: %w", err)
	}
	priv, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return "", fmt.Errorf("parse reality private key: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()), nil
}

// DeriveWireGuardPublicKey derives the standard base64 X25519 public key from a WireGuard secret key.
func DeriveWireGuardPublicKey(secretKey string) (string, error) {
	raw, err := decodeX25519Key(secretKey)
	if err != nil {
		return "", fmt.Errorf("decode wireguard secret key: %w", err)
	}
	priv, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return "", fmt.Errorf("parse wireguard secret key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), nil
}

func decodeX25519Key(encoded string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.StdEncoding,
		base64.RawStdEncoding,
	} {
		if b, err := enc.DecodeString(encoded); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, errors.New("expected 32-byte base64 X25519 key")
}

// GenerateShortID returns a hex-encoded Reality shortId of byteLen bytes (1..8, default 8).
func GenerateShortID(byteLen int) (string, error) {
	if byteLen <= 0 {
		byteLen = 8
	}
	if byteLen > 8 {
		return "", errors.New("shortId byte length must be between 1 and 8")
	}
	buf := make([]byte, byteLen)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// GenerateSS2022Key generates a base64 server key of the required length for Shadowsocks 2022 ciphers.
func GenerateSS2022Key(method string) (string, error) {
	var keyLen int
	switch method {
	case "2022-blake3-aes-128-gcm":
		keyLen = 16
	case "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305":
		keyLen = 32
	default:
		keyLen = 32
	}
	buf := make([]byte, keyLen)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}

// GenerateUUID returns a random UUIDv4 string.
func GenerateUUID() string {
	return uuid.NewString()
}

// GeneratePassword returns a URL-safe random password string.
func GeneratePassword(byteLen int) (string, error) {
	if byteLen < 8 {
		byteLen = 16
	}
	buf := make([]byte, byteLen)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
