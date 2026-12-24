package tgbot

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// WebAppUser represents the Telegram user embedded inside verified initData.
type WebAppUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name,omitempty"`
	Username  string `json:"username,omitempty"`
	Language  string `json:"language_code,omitempty"`
}

// VerifiedInitData holds the verified Telegram Mini App payload.
type VerifiedInitData struct {
	User     WebAppUser `json:"user"`
	AuthDate time.Time  `json:"auth_date"`
	QueryID  string     `json:"query_id,omitempty"`
	Start    string     `json:"start_param,omitempty"`
}

// MiniAppSession describes an authenticated Mini App session token.
type MiniAppSession struct {
	Username  string    `json:"username"`
	TGUserID  int64     `json:"tg_user_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// VerifyWebAppInitData validates Telegram WebApp initData per the official specification:
//
//	secret_key = HMAC_SHA256(key="WebAppData", msg=bot_token)
//	hash       == hex(HMAC_SHA256(key=secret_key, msg=data_check_string))
//
// It compares digests in constant time and enforces auth_date freshness.
func VerifyWebAppInitData(initData, botToken string, now time.Time, maxAge time.Duration) (VerifiedInitData, error) {
	initData = strings.TrimSpace(initData)
	botToken = strings.TrimSpace(botToken)
	if initData == "" || botToken == "" {
		return VerifiedInitData{}, ErrInvalidInitData
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if maxAge <= 0 {
		maxAge = DefaultInitDataMaxAge
	}

	values, err := url.ParseQuery(initData)
	if err != nil {
		return VerifiedInitData{}, fmt.Errorf("%w: malformed query", ErrInvalidInitData)
	}
	providedHash := strings.ToLower(strings.TrimSpace(values.Get("hash")))
	if len(providedHash) != 64 {
		return VerifiedInitData{}, fmt.Errorf("%w: missing or invalid hash", ErrInvalidInitData)
	}
	if _, err := hex.DecodeString(providedHash); err != nil {
		return VerifiedInitData{}, fmt.Errorf("%w: hash is not valid hex", ErrInvalidInitData)
	}

	// Build sorted data_check_string excluding "hash".
	keys := make([]string, 0, len(values))
	for k := range values {
		if k == "hash" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+values.Get(k))
	}
	dataCheckString := strings.Join(lines, "\n")

	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	secretMAC.Write([]byte(botToken))
	secretKey := secretMAC.Sum(nil)

	checkMAC := hmac.New(sha256.New, secretKey)
	checkMAC.Write([]byte(dataCheckString))
	expectedHash := hex.EncodeToString(checkMAC.Sum(nil))

	if subtle.ConstantTimeCompare([]byte(expectedHash), []byte(providedHash)) != 1 {
		return VerifiedInitData{}, fmt.Errorf("%w: signature mismatch", ErrInvalidInitData)
	}

	authDateRaw := strings.TrimSpace(values.Get("auth_date"))
	authUnix, err := strconv.ParseInt(authDateRaw, 10, 64)
	if err != nil || authUnix <= 0 {
		return VerifiedInitData{}, fmt.Errorf("%w: invalid auth_date", ErrInvalidInitData)
	}
	authTime := time.Unix(authUnix, 0).UTC()
	if now.UTC().Sub(authTime) > maxAge {
		return VerifiedInitData{}, ErrExpiredInitData
	}
	// Allow slight clock skew (5 min) in the future.
	if authTime.Sub(now.UTC()) > 5*time.Minute {
		return VerifiedInitData{}, fmt.Errorf("%w: auth_date is in the future", ErrInvalidInitData)
	}

	userRaw := strings.TrimSpace(values.Get("user"))
	if userRaw == "" {
		return VerifiedInitData{}, fmt.Errorf("%w: missing user payload", ErrInvalidInitData)
	}
	var user WebAppUser
	if err := json.Unmarshal([]byte(userRaw), &user); err != nil || user.ID == 0 {
		return VerifiedInitData{}, fmt.Errorf("%w: invalid user payload", ErrInvalidInitData)
	}

	return VerifiedInitData{
		User:     user,
		AuthDate: authTime,
		QueryID:  values.Get("query_id"),
		Start:    values.Get("start_param"),
	}, nil
}

// VerifyWebhookSecret compares the X-Telegram-Bot-Api-Secret-Token header against
// the stored SHA-256 hex hash in constant time.
func VerifyWebhookSecret(providedSecret, storedHashHex string) bool {
	storedHashHex = strings.ToLower(strings.TrimSpace(storedHashHex))
	if storedHashHex == "" {
		return false
	}
	actualHash := sha256Hex(strings.TrimSpace(providedSecret))
	return subtle.ConstantTimeCompare([]byte(actualHash), []byte(storedHashHex)) == 1
}

func randomOpaqueToken(prefix string, byteLen int) (string, error) {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// IssueMiniAppSession mints a short-lived Mini App session token and stores only its SHA-256 hash.
func (s *Service) IssueMiniAppSession(ctx context.Context, username string, tgUserID int64) (string, time.Time, error) {
	token, err := randomOpaqueToken("tga_", 32)
	if err != nil {
		return "", time.Time{}, err
	}
	now := s.now()
	expiresAt := now.Add(s.miniAppSessionTTL)
	hash := sha256Hex(token)

	// Opportunistically purge expired sessions.
	_, _ = s.db.ExecContext(ctx, `DELETE FROM tgbot_mini_app_sessions WHERE expires_at <= ?`, formatDBTime(now))
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO tgbot_mini_app_sessions (session_hash, username, tg_user_id, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, hash, strings.TrimSpace(username), tgUserID, formatDBTime(expiresAt), formatDBTime(now))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("store mini app session: %w", err)
	}
	return token, expiresAt, nil
}

// LookupMiniAppSession validates a Mini App bearer token by SHA-256 hash and expiry.
func (s *Service) LookupMiniAppSession(ctx context.Context, token string) (MiniAppSession, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return MiniAppSession{}, ErrUnauthorizedSession
	}
	hash := sha256Hex(token)
	var (
		sess       MiniAppSession
		expiresRaw string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT username, tg_user_id, expires_at
		FROM tgbot_mini_app_sessions
		WHERE session_hash = ?
	`, hash).Scan(&sess.Username, &sess.TGUserID, &expiresRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return MiniAppSession{}, ErrUnauthorizedSession
	}
	if err != nil {
		return MiniAppSession{}, err
	}
	sess.ExpiresAt = parseDBTime(expiresRaw)
	if sess.ExpiresAt.IsZero() || !sess.ExpiresAt.After(s.now()) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM tgbot_mini_app_sessions WHERE session_hash = ?`, hash)
		return MiniAppSession{}, ErrUnauthorizedSession
	}
	return sess, nil
}
