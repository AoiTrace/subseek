package xraywizard

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/AoiTrace/subseek/internal/logger"
)

// ErrWireGuardSubnetExhausted is returned when a WireGuard subnet has no free peer IP slots.
var ErrWireGuardSubnetExhausted = errors.New("wireguard subnet exhausted")

// WireGuardPeerAllocation holds the persisted tunnel IP(s) and Curve25519 keypair for one (inbound, credential_email).
type WireGuardPeerAllocation struct {
	ID               int64     `json:"id"`
	InboundID        int64     `json:"inbound_id"`
	CredentialEmail  string    `json:"credential_email"`
	UserPackageID    int64     `json:"user_package_id"`
	AllocatedIPv4    string    `json:"allocated_ipv4"`
	AllocatedIPv6    string    `json:"allocated_ipv6"`
	AllowedIPs       []string  `json:"allowed_ips"`
	ClientPrivateKey string    `json:"client_private_key"`
	ClientPublicKey  string    `json:"client_public_key"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

const wireGuardPeerSchemaSQL = `
CREATE TABLE IF NOT EXISTS wireguard_peer_allocations (
	id                 INTEGER PRIMARY KEY AUTOINCREMENT,
	inbound_id         INTEGER NOT NULL,
	credential_email   TEXT NOT NULL,
	user_package_id    INTEGER NOT NULL DEFAULT 0,
	allocated_ipv4     TEXT NOT NULL DEFAULT '',
	allocated_ipv6     TEXT NOT NULL DEFAULT '',
	allowed_ips_json   TEXT NOT NULL,
	client_private_key TEXT NOT NULL,
	client_public_key  TEXT NOT NULL,
	created_at         TEXT NOT NULL,
	updated_at         TEXT NOT NULL,
	UNIQUE(inbound_id, credential_email)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_wg_alloc_inbound_ipv4
	ON wireguard_peer_allocations(inbound_id, allocated_ipv4)
	WHERE allocated_ipv4 != '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_wg_alloc_inbound_ipv6
	ON wireguard_peer_allocations(inbound_id, allocated_ipv6)
	WHERE allocated_ipv6 != '';
`

// EnsureWireGuardPeerSchema idempotently creates the wireguard_peer_allocations table and unique indexes.
func EnsureWireGuardPeerSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("wireguard peer allocation db is nil")
	}
	_, err := db.ExecContext(ctx, wireGuardPeerSchemaSQL)
	return err
}

// DeriveWireGuardClientKeypair deterministically derives a clamped Curve25519 (privateKey, publicKey)
// encoded in standard base64 from secret.
func DeriveWireGuardClientKeypair(secret string) (privKey, pubKey string, err error) {
	sum := sha256.Sum256([]byte("subseek-wg:" + secret))
	sum[0] &= 248
	sum[31] &= 127
	sum[31] |= 64
	privKey = base64.StdEncoding.EncodeToString(sum[:])
	pubKey, err = DeriveWireGuardPublicKey(privKey)
	if err != nil {
		return "", "", err
	}
	return privKey, pubKey, nil
}

func selectWireGuardSubnets(serverAddresses []string) (v4Prefix netip.Prefix, v4Srv netip.Addr, hasV4 bool, v6Prefix netip.Prefix, v6Srv netip.Addr, hasV6 bool) {
	for _, raw := range serverAddresses {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if !strings.Contains(trimmed, "/") {
			addr, err := netip.ParseAddr(trimmed)
			if err != nil {
				continue
			}
			if addr.Is4() {
				trimmed += "/24"
			} else if addr.Is6() {
				trimmed += "/64"
			}
		}
		p, err := netip.ParsePrefix(trimmed)
		if err != nil {
			continue
		}
		if p.Addr().Is4() && !hasV4 && p.Bits() <= 30 {
			v4Prefix = p.Masked()
			v4Srv = p.Addr()
			hasV4 = true
		} else if p.Addr().Is6() && !hasV6 && p.Bits() <= 126 {
			v6Prefix = p.Masked()
			v6Srv = p.Addr()
			hasV6 = true
		}
	}
	if !hasV4 && !hasV6 {
		def := netip.MustParsePrefix("10.0.0.1/24")
		v4Prefix = def.Masked()
		v4Srv = def.Addr()
		hasV4 = true
	}
	return
}

func validAllocatedIPv4(raw string, prefix netip.Prefix, serverAddr netip.Addr) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || !addr.Is4() || !prefix.Contains(addr) {
		return false
	}
	numAddrs := uint64(1) << (32 - prefix.Bits())
	baseBytes := prefix.Addr().As4()
	addrBytes := addr.As4()
	base := binary.BigEndian.Uint32(baseBytes[:])
	off := uint64(binary.BigEndian.Uint32(addrBytes[:]) - base)
	if off == 0 || off >= numAddrs-1 {
		return false
	}
	if serverAddr.Is4() && addr == serverAddr {
		return false
	}
	return true
}

func validAllocatedIPv6(raw string, prefix netip.Prefix, serverAddr netip.Addr) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || !addr.Is6() || !prefix.Contains(addr) {
		return false
	}
	if addr == prefix.Addr() {
		return false
	}
	if serverAddr.Is6() && addr == serverAddr {
		return false
	}
	return true
}

func nextFreeIPv4(prefix netip.Prefix, serverAddr netip.Addr, used map[string]bool) (string, error) {
	numAddrs := uint64(1) << (32 - prefix.Bits())
	if numAddrs <= 2 {
		return "", fmt.Errorf("%w: %w: wireguard subnet %s has no assignable peer addresses", ErrValidationFailed, ErrWireGuardSubnetExhausted, prefix.String())
	}
	baseBytes := prefix.Addr().As4()
	base := binary.BigEndian.Uint32(baseBytes[:])
	for off := uint64(1); off < numAddrs-1; off++ {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], base+uint32(off))
		cand := netip.AddrFrom4(b)
		if serverAddr.Is4() && cand == serverAddr {
			continue
		}
		s := cand.String()
		if !used[s] {
			return s, nil
		}
	}
	return "", fmt.Errorf("%w: %w: wireguard subnet %s exhausted", ErrValidationFailed, ErrWireGuardSubnetExhausted, prefix.String())
}

func addUint64ToIPv6(base netip.Addr, delta uint64) (netip.Addr, bool) {
	b := base.As16()
	carry := delta
	for i := 15; i >= 0 && carry > 0; i-- {
		sum := uint64(b[i]) + (carry & 0xff)
		b[i] = byte(sum & 0xff)
		carry = (carry >> 8) + (sum >> 8)
	}
	if carry > 0 {
		return netip.Addr{}, false
	}
	return netip.AddrFrom16(b), true
}

func nextFreeIPv6(prefix netip.Prefix, serverAddr netip.Addr, used map[string]bool) (string, error) {
	base := prefix.Addr()
	maxChecks := uint64(len(used)) + 4
	for off := uint64(1); off <= maxChecks; off++ {
		cand, ok := addUint64ToIPv6(base, off)
		if !ok || !prefix.Contains(cand) {
			return "", fmt.Errorf("%w: %w: wireguard ipv6 subnet %s exhausted", ErrValidationFailed, ErrWireGuardSubnetExhausted, prefix.String())
		}
		if serverAddr.Is6() && cand == serverAddr {
			continue
		}
		s := cand.String()
		if !used[s] {
			return s, nil
		}
	}
	return "", fmt.Errorf("%w: %w: wireguard ipv6 subnet %s exhausted", ErrValidationFailed, ErrWireGuardSubnetExhausted, prefix.String())
}

func scanWGAlloc(row interface{ Scan(...any) error }) (*WireGuardPeerAllocation, error) {
	var a WireGuardPeerAllocation
	var allowedJSON, createdStr, updatedStr string
	if err := row.Scan(
		&a.ID, &a.InboundID, &a.CredentialEmail, &a.UserPackageID,
		&a.AllocatedIPv4, &a.AllocatedIPv6, &allowedJSON,
		&a.ClientPrivateKey, &a.ClientPublicKey, &createdStr, &updatedStr,
	); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(allowedJSON), &a.AllowedIPs); err != nil {
		a.AllowedIPs = nil
	}
	if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
		a.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
		a.UpdatedAt = t
	}
	return &a, nil
}

// AllocateOrGetWireGuardPeerDB returns the persisted peer IP and keypair for (inboundID, credEmail),
// allocating the lowest free host IP(s) inside serverAddresses when absent or when the subnet changed.
func AllocateOrGetWireGuardPeerDB(
	ctx context.Context,
	db *sql.DB,
	inboundID int64,
	serverAddresses []string,
	credEmail string,
	userPkgID int64,
	credSecret string,
) (*WireGuardPeerAllocation, error) {
	email := strings.TrimSpace(credEmail)
	if inboundID <= 0 {
		return nil, fmt.Errorf("%w: wireguard allocation requires positive inbound_id", ErrValidationFailed)
	}
	if email == "" {
		return nil, fmt.Errorf("%w: wireguard allocation requires credential_email", ErrValidationFailed)
	}
	if err := EnsureWireGuardPeerSchema(ctx, db); err != nil {
		return nil, err
	}

	v4Prefix, v4Srv, hasV4, v6Prefix, v6Srv, hasV6 := selectWireGuardSubnets(serverAddresses)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var existing *WireGuardPeerAllocation
	row := tx.QueryRowContext(ctx, `
		SELECT id, inbound_id, credential_email, user_package_id, allocated_ipv4, allocated_ipv6,
		       allowed_ips_json, client_private_key, client_public_key, created_at, updated_at
		FROM wireguard_peer_allocations
		WHERE inbound_id = ? AND credential_email = ?`,
		inboundID, email,
	)
	if ex, serr := scanWGAlloc(row); serr == nil {
		existing = ex
	} else if !errors.Is(serr, sql.ErrNoRows) {
		return nil, serr
	}

	privKey, pubKey := "", ""
	if credSecret != "" {
		privKey, pubKey, err = DeriveWireGuardClientKeypair(credSecret)
		if err != nil {
			return nil, err
		}
	} else if existing != nil {
		privKey = existing.ClientPrivateKey
		pubKey = existing.ClientPublicKey
	} else {
		return nil, fmt.Errorf("%w: wireguard allocation requires credential secret for new peer %q", ErrValidationFailed, email)
	}

	keepV4 := existing != nil && (!hasV4 || validAllocatedIPv4(existing.AllocatedIPv4, v4Prefix, v4Srv))
	keepV6 := existing != nil && (!hasV6 || validAllocatedIPv6(existing.AllocatedIPv6, v6Prefix, v6Srv))

	var allocV4, allocV6 string
	if existing != nil && keepV4 && keepV6 {
		if hasV4 {
			allocV4 = existing.AllocatedIPv4
		}
		if hasV6 {
			allocV6 = existing.AllocatedIPv6
		}
		if (!hasV4 && existing.AllocatedIPv4 == "") && (!hasV6 && existing.AllocatedIPv6 == "") {
			// Fall through to allocate.
		} else if existing.ClientPrivateKey == privKey && existing.ClientPublicKey == pubKey && existing.UserPackageID == userPkgID &&
			existing.AllocatedIPv4 == allocV4 && existing.AllocatedIPv6 == allocV6 {
			if err := tx.Commit(); err != nil {
				return nil, err
			}
			return existing, nil
		}
	}

	usedV4 := make(map[string]bool)
	usedV6 := make(map[string]bool)
	rows, err := tx.QueryContext(ctx,
		`SELECT credential_email, allocated_ipv4, allocated_ipv6 FROM wireguard_peer_allocations WHERE inbound_id = ?`,
		inboundID,
	)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var rowEmail, rv4, rv6 string
		if err := rows.Scan(&rowEmail, &rv4, &rv6); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if rowEmail == email {
			continue
		}
		if rv4 != "" {
			usedV4[rv4] = true
		}
		if rv6 != "" {
			usedV6[rv6] = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	if hasV4 {
		if existing != nil && validAllocatedIPv4(existing.AllocatedIPv4, v4Prefix, v4Srv) && !usedV4[existing.AllocatedIPv4] {
			allocV4 = existing.AllocatedIPv4
		} else {
			allocV4, err = nextFreeIPv4(v4Prefix, v4Srv, usedV4)
			if err != nil {
				return nil, err
			}
		}
	}
	if hasV6 {
		if existing != nil && validAllocatedIPv6(existing.AllocatedIPv6, v6Prefix, v6Srv) && !usedV6[existing.AllocatedIPv6] {
			allocV6 = existing.AllocatedIPv6
		} else {
			allocV6, err = nextFreeIPv6(v6Prefix, v6Srv, usedV6)
			if err != nil {
				return nil, err
			}
		}
	}

	allowedIPs := make([]string, 0, 2)
	if allocV4 != "" {
		allowedIPs = append(allowedIPs, allocV4+"/32")
	}
	if allocV6 != "" {
		allowedIPs = append(allowedIPs, allocV6+"/128")
	}
	allowedJSONBytes, err := json.Marshal(allowedIPs)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)

	out := &WireGuardPeerAllocation{
		InboundID:        inboundID,
		CredentialEmail:  email,
		UserPackageID:    userPkgID,
		AllocatedIPv4:    allocV4,
		AllocatedIPv6:    allocV6,
		AllowedIPs:       allowedIPs,
		ClientPrivateKey: privKey,
		ClientPublicKey:  pubKey,
		UpdatedAt:        now,
	}

	if existing != nil {
		_, err = tx.ExecContext(ctx, `
			UPDATE wireguard_peer_allocations
			SET user_package_id = ?, allocated_ipv4 = ?, allocated_ipv6 = ?, allowed_ips_json = ?,
			    client_private_key = ?, client_public_key = ?, updated_at = ?
			WHERE id = ?`,
			userPkgID, allocV4, allocV6, string(allowedJSONBytes), privKey, pubKey, nowStr, existing.ID,
		)
		if err != nil {
			return nil, err
		}
		out.ID = existing.ID
		out.CreatedAt = existing.CreatedAt
	} else {
		res, ierr := tx.ExecContext(ctx, `
			INSERT INTO wireguard_peer_allocations (
				inbound_id, credential_email, user_package_id, allocated_ipv4, allocated_ipv6,
				allowed_ips_json, client_private_key, client_public_key, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			inboundID, email, userPkgID, allocV4, allocV6, string(allowedJSONBytes), privKey, pubKey, nowStr, nowStr,
		)
		if ierr != nil {
			return nil, ierr
		}
		out.ID, _ = res.LastInsertId()
		out.CreatedAt = now
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// GetWireGuardPeerAllocationDB retrieves a persisted WireGuard peer allocation by (inboundID, credEmail).
func GetWireGuardPeerAllocationDB(ctx context.Context, db *sql.DB, inboundID int64, credEmail string) (*WireGuardPeerAllocation, error) {
	if err := EnsureWireGuardPeerSchema(ctx, db); err != nil {
		return nil, err
	}
	row := db.QueryRowContext(ctx, `
		SELECT id, inbound_id, credential_email, user_package_id, allocated_ipv4, allocated_ipv6,
		       allowed_ips_json, client_private_key, client_public_key, created_at, updated_at
		FROM wireguard_peer_allocations
		WHERE inbound_id = ? AND credential_email = ?`,
		inboundID, strings.TrimSpace(credEmail),
	)
	return scanWGAlloc(row)
}

// ListWireGuardPeerAllocationsDB returns all persisted allocations for inboundID ordered by id.
func ListWireGuardPeerAllocationsDB(ctx context.Context, db *sql.DB, inboundID int64) ([]WireGuardPeerAllocation, error) {
	if err := EnsureWireGuardPeerSchema(ctx, db); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, inbound_id, credential_email, user_package_id, allocated_ipv4, allocated_ipv6,
		       allowed_ips_json, client_private_key, client_public_key, created_at, updated_at
		FROM wireguard_peer_allocations
		WHERE inbound_id = ?
		ORDER BY id ASC`,
		inboundID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WireGuardPeerAllocation, 0)
	for rows.Next() {
		a, err := scanWGAlloc(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// PruneWireGuardPeersExceptDB deletes allocations for inboundID whose credential_email is not in activeEmails.
func PruneWireGuardPeersExceptDB(ctx context.Context, db *sql.DB, inboundID int64, activeEmails []string) error {
	if err := EnsureWireGuardPeerSchema(ctx, db); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(activeEmails))
	args := make([]any, 0, len(activeEmails)+1)
	args = append(args, inboundID)
	placeholders := make([]string, 0, len(activeEmails))
	for _, raw := range activeEmails {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		if _, dup := seen[e]; dup {
			continue
		}
		seen[e] = struct{}{}
		placeholders = append(placeholders, "?")
		args = append(args, e)
	}
	if len(placeholders) == 0 {
		_, err := db.ExecContext(ctx, `DELETE FROM wireguard_peer_allocations WHERE inbound_id = ?`, inboundID)
		return err
	}
	q := `DELETE FROM wireguard_peer_allocations WHERE inbound_id = ? AND credential_email NOT IN (` + strings.Join(placeholders, ",") + `)`
	_, err := db.ExecContext(ctx, q, args...)
	return err
}

// ReleaseWireGuardPeerDB deletes a single peer allocation so its IP slot can be reclaimed.
func ReleaseWireGuardPeerDB(ctx context.Context, db *sql.DB, inboundID int64, credEmail string) error {
	if err := EnsureWireGuardPeerSchema(ctx, db); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `DELETE FROM wireguard_peer_allocations WHERE inbound_id = ? AND credential_email = ?`, inboundID, strings.TrimSpace(credEmail))
	return err
}

func (s *SQLInboundStore) AllocateOrGetWireGuardPeer(ctx context.Context, inboundID int64, serverAddresses []string, credEmail string, userPkgID int64, credSecret string) (*WireGuardPeerAllocation, error) {
	return AllocateOrGetWireGuardPeerDB(ctx, s.db, inboundID, serverAddresses, credEmail, userPkgID, credSecret)
}

func (s *SQLInboundStore) GetWireGuardPeerAllocation(ctx context.Context, inboundID int64, credEmail string) (*WireGuardPeerAllocation, error) {
	return GetWireGuardPeerAllocationDB(ctx, s.db, inboundID, credEmail)
}

func (s *SQLInboundStore) ListWireGuardPeerAllocations(ctx context.Context, inboundID int64) ([]WireGuardPeerAllocation, error) {
	return ListWireGuardPeerAllocationsDB(ctx, s.db, inboundID)
}

func (s *SQLInboundStore) PruneWireGuardPeersExcept(ctx context.Context, inboundID int64, activeEmails []string) error {
	return PruneWireGuardPeersExceptDB(ctx, s.db, inboundID, activeEmails)
}

func (s *SQLInboundStore) ReleaseWireGuardPeer(ctx context.Context, inboundID int64, credEmail string) error {
	return ReleaseWireGuardPeerDB(ctx, s.db, inboundID, credEmail)
}

// CompileInboundSettingsForInbound compiles inbound settings using persistent SQLite peer allocations
// for WireGuard inbounds (pruning revoked peers first so remaining active peers suffer zero IP drift
// and newly bound peers can reclaim freed slots immediately).
func CompileInboundSettingsForInbound(ctx context.Context, store *SQLInboundStore, inb InboundRecord, creds []ProtocolCredInput) (map[string]any, error) {
	enriched := make([]ProtocolCredInput, len(creds))
	copy(enriched, creds)

	if normalizeProtoKey(inb.Protocol) == "wireguard" && store != nil && store.db != nil && inb.ID > 0 {
		settings := parseSettingsObject(inb.SettingsJSON)
		addrs := mapStringSlice(settings, "address")
		if len(addrs) == 0 {
			addrs = []string{"10.0.0.1/24"}
		}
		activeEmails := make([]string, 0, len(enriched))
		for _, c := range enriched {
			if e := resolveBaseEmail(c); e != "" {
				activeEmails = append(activeEmails, e)
			}
		}
		// Prune revoked peers BEFORE allocating new peers so freed slots are immediately reusable.
		if err := store.PruneWireGuardPeersExcept(ctx, inb.ID, activeEmails); err != nil {
			return nil, fmt.Errorf("prune wireguard peers for inbound %d: %w", inb.ID, err)
		}
		kept := make([]ProtocolCredInput, 0, len(enriched))
		for i := range enriched {
			baseEmail := resolveBaseEmail(enriched[i])
			alloc, err := store.AllocateOrGetWireGuardPeer(ctx, inb.ID, addrs, baseEmail, enriched[i].UserPackageID, enriched[i].CredentialSecret)
			if err != nil {
				if errors.Is(err, ErrWireGuardSubnetExhausted) {
					logger.Warn("WireGuard 子网地址池耗尽，跳过溢出 peer", "inbound_id", inb.ID, "tag", inb.Tag, "email", baseEmail, "error", err)
					continue
				}
				return nil, fmt.Errorf("allocate wireguard peer %q for inbound %d: %w", baseEmail, inb.ID, err)
			}
			enriched[i].AllocatedAllowedIPs = alloc.AllowedIPs
			enriched[i].WireGuardPublicKey = alloc.ClientPublicKey
			enriched[i].WireGuardPrivateKey = alloc.ClientPrivateKey
			kept = append(kept, enriched[i])
		}
		enriched = kept
	}

	return CompileInboundSettings(inb.Tag, inb.Protocol, inb.SettingsJSON, inb.Transport, inb.Security, enriched)
}
