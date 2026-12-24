package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const rawTokenPrefix = "ssk_"

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func generateRawToken() (raw, hashHex, prefix string, err error) {
	buf := make([]byte, 32)
	if _, err = io.ReadFull(rand.Reader, buf); err != nil {
		return "", "", "", fmt.Errorf("generate api token: %w", err)
	}
	raw = rawTokenPrefix + hex.EncodeToString(buf)
	hashHex = hashToken(raw)
	prefix = raw[:12]
	return raw, hashHex, prefix, nil
}

// CreateToken mints a new ssk_* scoped token storing only SHA-256 hash and display prefix.
func (s *Service) CreateToken(ctx context.Context, req CreateTokenRequest) (*CreateTokenResponse, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("token name is required")
	}
	scopes, err := validateScopes(req.Scopes)
	if err != nil {
		return nil, err
	}
	allowedIPs, err := validateAllowedIPs(req.AllowedIPs)
	if err != nil {
		return nil, err
	}
	raw, hashHex, prefix, err := generateRawToken()
	if err != nil {
		return nil, err
	}
	scopesJSON, _ := json.Marshal(scopes)
	ipsJSON, _ := json.Marshal(allowedIPs)

	var expiresAt *time.Time
	if req.ExpiryDays > 0 {
		t := s.nowFn().UTC().Add(time.Duration(req.ExpiryDays) * 24 * time.Hour)
		expiresAt = &t
	}
	now := s.nowFn().UTC()
	owner := strings.TrimSpace(req.OwnerUsername)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO api_tokens (
			name, token_hash, token_prefix, scopes_json, allowed_ips_json,
			expires_at, created_by, owner_username, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		name, hashHex, prefix, string(scopesJSON), string(ipsJSON),
		expiresAt, strings.TrimSpace(req.CreatedBy), owner, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	tok, err := s.GetToken(ctx, id)
	if err != nil {
		return nil, err
	}
	return &CreateTokenResponse{Token: *tok, RawToken: raw}, nil
}

// ListTokens lists all scoped API tokens (never returning raw token or hash).
func (s *Service) ListTokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, token_prefix, scopes_json, allowed_ips_json,
		       expires_at, revoked_at, last_used_at, last_used_ip, created_by, owner_username, created_at
		FROM api_tokens ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]APIToken, 0)
	for rows.Next() {
		tok, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tok)
	}
	return out, rows.Err()
}

// ListTokensByOwner lists scoped API tokens owned by a specific user.
func (s *Service) ListTokensByOwner(ctx context.Context, ownerUsername string) ([]APIToken, error) {
	owner := strings.TrimSpace(ownerUsername)
	if owner == "" {
		return []APIToken{}, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, token_prefix, scopes_json, allowed_ips_json,
		       expires_at, revoked_at, last_used_at, last_used_ip, created_by, owner_username, created_at
		FROM api_tokens WHERE owner_username = ? ORDER BY id DESC`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]APIToken, 0)
	for rows.Next() {
		tok, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tok)
	}
	return out, rows.Err()
}

// GetToken fetches a single token metadata record by ID.
func (s *Service) GetToken(ctx context.Context, id int64) (*APIToken, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, token_prefix, scopes_json, allowed_ips_json,
		       expires_at, revoked_at, last_used_at, last_used_ip, created_by, owner_username, created_at
		FROM api_tokens WHERE id = ?`, id)
	tok, err := scanToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &tok, nil
}

// RevokeToken marks a token revoked immediately.
func (s *Service) RevokeToken(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ? WHERE id = ?`, s.nowFn().UTC(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteToken deletes a token row permanently.
func (s *Service) DeleteToken(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AuthenticateToken validates a raw ssk_* Bearer token via SHA-256 + subtle.ConstantTimeCompare,
// checks revocation, expiration, and optional IP allowlist, and updates last_used metadata.
func (s *Service) AuthenticateToken(ctx context.Context, rawToken, clientIP string) (*APIToken, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" || !strings.HasPrefix(rawToken, rawTokenPrefix) {
		return nil, ErrUnauthorized
	}
	wantHash := hashToken(rawToken)
	var (
		tok                        APIToken
		storedHash                 string
		scopesRaw, ipsRaw          string
		expiresAt, revokedAt, used sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, token_hash, token_prefix, scopes_json, allowed_ips_json,
		       expires_at, revoked_at, last_used_at, last_used_ip, created_by, owner_username, created_at
		FROM api_tokens WHERE token_hash = ?`, wantHash).
		Scan(&tok.ID, &tok.Name, &storedHash, &tok.TokenPrefix, &scopesRaw, &ipsRaw,
			&expiresAt, &revokedAt, &used, &tok.LastUsedIP, &tok.CreatedBy, &tok.OwnerUsername, &tok.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	if len(storedHash) != len(wantHash) || subtle.ConstantTimeCompare([]byte(wantHash), []byte(storedHash)) != 1 {
		return nil, ErrUnauthorized
	}
	if revokedAt.Valid {
		return nil, ErrUnauthorized
	}
	now := s.nowFn().UTC()
	if expiresAt.Valid && !now.Before(expiresAt.Time) {
		return nil, ErrUnauthorized
	}
	_ = json.Unmarshal([]byte(scopesRaw), &tok.Scopes)
	_ = json.Unmarshal([]byte(ipsRaw), &tok.AllowedIPs)
	if expiresAt.Valid {
		t := expiresAt.Time
		tok.ExpiresAt = &t
	}
	if !ipAllowed(tok.AllowedIPs, clientIP) {
		return nil, ErrForbidden
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ?, last_used_ip = ? WHERE id = ?`,
		now, clientIP, tok.ID)
	tok.LastUsedAt = &now
	tok.LastUsedIP = clientIP
	return &tok, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanToken(r rowScanner) (APIToken, error) {
	var (
		tok                        APIToken
		scopesRaw, ipsRaw          string
		expiresAt, revokedAt, used sql.NullTime
	)
	err := r.Scan(
		&tok.ID, &tok.Name, &tok.TokenPrefix, &scopesRaw, &ipsRaw,
		&expiresAt, &revokedAt, &used, &tok.LastUsedIP, &tok.CreatedBy, &tok.OwnerUsername, &tok.CreatedAt,
	)
	if err != nil {
		return APIToken{}, err
	}
	_ = json.Unmarshal([]byte(scopesRaw), &tok.Scopes)
	_ = json.Unmarshal([]byte(ipsRaw), &tok.AllowedIPs)
	if tok.Scopes == nil {
		tok.Scopes = []string{}
	}
	if tok.AllowedIPs == nil {
		tok.AllowedIPs = []string{}
	}
	if expiresAt.Valid {
		t := expiresAt.Time
		tok.ExpiresAt = &t
	}
	if revokedAt.Valid {
		t := revokedAt.Time
		tok.RevokedAt = &t
	}
	if used.Valid {
		t := used.Time
		tok.LastUsedAt = &t
	}
	return tok, nil
}
