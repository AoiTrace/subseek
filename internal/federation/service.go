package federation

import (
	"context"
	"crypto/ecdh"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

// Service manages owner-side X25519 identity, share tokens, prefix-enforced inbounds/users,
// and consumer-side remote peer connections with zero background goroutines when idle.
type Service struct {
	deps   Deps
	db     *sql.DB
	enc    Encryptor
	nowFn  func() time.Time
	nonces *nonceCache

	idMu    sync.RWMutex
	idPriv  *ecdh.PrivateKey
	idPub   string
	idSaved time.Time

	loopMu     sync.Mutex
	loopCancel context.CancelFunc
	loopWG     sync.WaitGroup
	closed     bool
}

// NewService creates a federation Service. It spawns zero background goroutines until
// StartSyncIfNeeded is triggered by an enabled consumer peer.
func NewService(deps Deps) (*Service, error) {
	if deps.DB == nil {
		return nil, errors.New("federation.NewService: nil db")
	}
	if deps.Encryptor == nil {
		return nil, errors.New("federation.NewService: nil encryptor")
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	if deps.SyncInterval <= 0 {
		deps.SyncInterval = DefaultSyncInterval
	}
	return &Service{
		deps:   deps,
		db:     deps.DB,
		enc:    deps.Encryptor,
		nowFn:  nowFn,
		nonces: newNonceCache(DefaultNonceTTL, MaxNonceCacheSize),
	}, nil
}

// StartSyncIfNeeded starts the single consumer sync loop only when at least one peer has sync_enabled=1.
// Calling it when no peers require sync leaves zero running goroutines.
func (s *Service) StartSyncIfNeeded(parent context.Context) error {
	s.loopMu.Lock()
	defer s.loopMu.Unlock()
	if s.closed {
		return nil
	}
	var count int
	if err := s.db.QueryRowContext(context.WithoutCancel(parent), `SELECT COUNT(1) FROM federation_peers WHERE sync_enabled = 1`).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		if s.loopCancel != nil {
			cancel := s.loopCancel
			s.loopCancel = nil
			s.loopMu.Unlock()
			cancel()
			s.loopWG.Wait()
			s.loopMu.Lock()
		}
		return nil
	}
	if s.loopCancel != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	s.loopCancel = cancel
	s.loopWG.Add(1)
	go s.runSyncLoop(ctx)
	return nil
}

func (s *Service) runSyncLoop(ctx context.Context) {
	defer s.loopWG.Done()
	ticker := time.NewTicker(s.deps.SyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			peers, err := s.ListPeers(ctx)
			if err != nil {
				continue
			}
			active := 0
			for _, p := range peers {
				if !p.SyncEnabled {
					continue
				}
				active++
				_, _ = s.SyncPeer(ctx, p.ID)
			}
			if active == 0 {
				s.loopMu.Lock()
				if s.loopCancel != nil {
					s.loopCancel()
					s.loopCancel = nil
				}
				s.loopMu.Unlock()
				return
			}
		}
	}
}

// Close cancels any active consumer sync loop and waits for exit.
func (s *Service) Close() {
	s.loopMu.Lock()
	s.closed = true
	cancel := s.loopCancel
	s.loopCancel = nil
	s.loopMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.loopWG.Wait()
}

// EnsureIdentity loads or generates the owner's persistent X25519 identity keypair.
func (s *Service) EnsureIdentity(ctx context.Context) (*ecdh.PrivateKey, IdentityInfo, error) {
	s.idMu.RLock()
	if s.idPriv != nil && s.idPub != "" {
		priv, pub, ts := s.idPriv, s.idPub, s.idSaved
		s.idMu.RUnlock()
		return priv, IdentityInfo{PublicKey: pub, Protocol: ProtocolVersion, UpdatedAt: ts}, nil
	}
	s.idMu.RUnlock()

	s.idMu.Lock()
	defer s.idMu.Unlock()
	if s.idPriv != nil && s.idPub != "" {
		return s.idPriv, IdentityInfo{PublicKey: s.idPub, Protocol: ProtocolVersion, UpdatedAt: s.idSaved}, nil
	}

	var pub, privEnc string
	var updated time.Time
	err := s.db.QueryRowContext(ctx, `SELECT public_key, private_key_enc, updated_at FROM federation_identity WHERE id = 1`).Scan(&pub, &privEnc, &updated)
	if err == nil {
		plainPriv, derr := s.enc.Decrypt(privEnc)
		if derr != nil {
			return nil, IdentityInfo{}, fmt.Errorf("decrypt federation identity key: %w", derr)
		}
		priv, perr := DecodePrivateKey(plainPriv)
		if perr != nil {
			return nil, IdentityInfo{}, perr
		}
		s.idPriv, s.idPub, s.idSaved = priv, pub, updated
		return priv, IdentityInfo{PublicKey: pub, Protocol: ProtocolVersion, UpdatedAt: updated}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, IdentityInfo{}, err
	}

	priv, pubB64, err := GenerateX25519KeyPair()
	if err != nil {
		return nil, IdentityInfo{}, err
	}
	privEnc, err = s.enc.Encrypt(EncodePrivateKey(priv))
	if err != nil {
		return nil, IdentityInfo{}, fmt.Errorf("encrypt federation identity key: %w", err)
	}
	now := s.nowFn().UTC()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO federation_identity (id, public_key, private_key_enc, updated_at)
		VALUES (1, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET public_key = excluded.public_key, private_key_enc = excluded.private_key_enc, updated_at = excluded.updated_at
	`, pubB64, privEnc, now); err != nil {
		return nil, IdentityInfo{}, err
	}
	s.idPriv, s.idPub, s.idSaved = priv, pubB64, now
	return priv, IdentityInfo{PublicKey: pubB64, Protocol: ProtocolVersion, UpdatedAt: now}, nil
}

// MarkServerFederated flags a local server ID as imported from federation (prevents re-sharing).
func (s *Service) MarkServerFederated(ctx context.Context, serverID, peerID int64) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO federation_local_node_flags (server_id, is_federated, peer_id, updated_at)
		VALUES (?, 1, ?, ?)
		ON CONFLICT(server_id) DO UPDATE SET is_federated = 1, peer_id = excluded.peer_id, updated_at = excluded.updated_at
	`, serverID, peerID, s.nowFn().UTC())
	return err
}

func (s *Service) isServerFederated(ctx context.Context, serverID int64) (bool, error) {
	if serverID > 0 {
		var flag int
		err := s.db.QueryRowContext(ctx, `SELECT is_federated FROM federation_local_node_flags WHERE server_id = ?`, serverID).Scan(&flag)
		if err == nil && flag != 0 {
			return true, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	if s.deps.IsServerFederated != nil && serverID > 0 {
		return s.deps.IsServerFederated(ctx, serverID)
	}
	return false, nil
}

// CreateShare issues a new owner share grant with SHA-256 hashed token and enforces anti-resharing.
func (s *Service) CreateShare(ctx context.Context, req CreateShareRequest) (*CreateShareResponse, error) {
	if req.IsFederated {
		return nil, ErrReshareForbidden
	}
	fed, err := s.isServerFederated(ctx, req.ServerID)
	if err != nil {
		return nil, err
	}
	if fed {
		return nil, ErrReshareForbidden
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("share name is required")
	}
	shareType := strings.ToLower(strings.TrimSpace(req.ShareType))
	if shareType == "" {
		shareType = ShareTypeServer
	}
	if shareType != ShareTypeServer && shareType != ShareTypePackage {
		return nil, ErrInvalidShareType
	}
	if err := validatePrefix(req.FixedInboundPrefix); err != nil {
		return nil, err
	}
	prefix := strings.TrimSpace(req.FixedInboundPrefix)

	portStart, portEnd := req.PortStart, req.PortEnd
	if portStart == 0 && portEnd == 0 {
		portStart, portEnd = 10000, 60000
	}
	if portStart < 1 || portEnd > 65535 || portStart > portEnd {
		return nil, ErrInvalidPortRange
	}
	maxInbounds := req.MaxInbounds
	if maxInbounds <= 0 {
		maxInbounds = 10
	}
	mult := req.ServerMultiplier
	if mult <= 0 {
		mult = 1.0
	}
	resetCycle := normalizeResetCycle(req.ResetCycle)
	resetDay := req.ResetDay
	if resetDay < 1 || resetDay > 28 {
		resetDay = 1
	}
	protos := normalizeProtocols(req.AllowedProtocols)
	protosJSON, _ := json.Marshal(protos)

	rawToken, tokenHash, tokenPrefix, err := GenerateShareToken()
	if err != nil {
		return nil, err
	}
	now := s.nowFn().UTC()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO federation_shares (
			name, share_type, server_id, package_id, fixed_inbound_prefix,
			token_hash, token_prefix, traffic_limit_bytes, reset_cycle, reset_day,
			last_reset_at, server_multiplier, max_up_mbps, max_down_mbps,
			max_inbounds, port_start, port_end, allowed_protocols, enabled, remark,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)
	`, name, shareType, req.ServerID, req.PackageID, prefix,
		tokenHash, tokenPrefix, maxInt64Zero(req.TrafficLimitBytes), resetCycle, resetDay,
		now, mult, maxFloatZero(req.MaxUpMbps), maxFloatZero(req.MaxDownMbps),
		maxInbounds, portStart, portEnd, string(protosJSON), strings.TrimSpace(req.Remark),
		now, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrConflict
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	share, err := s.GetShare(ctx, id)
	if err != nil {
		return nil, err
	}
	return &CreateShareResponse{Share: *share, Token: rawToken}, nil
}

// ListShares returns all owner-issued shares (never containing raw tokens or hashes).
func (s *Service) ListShares(ctx context.Context) ([]Share, error) {
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `
		SELECT sh.id, sh.name, sh.share_type, sh.server_id, sh.package_id, sh.fixed_inbound_prefix,
		       sh.token_prefix, sh.traffic_limit_bytes, sh.traffic_used_up, sh.traffic_used_down,
		       sh.reset_cycle, sh.reset_day, sh.last_reset_at, sh.server_multiplier,
		       sh.max_up_mbps, sh.max_down_mbps, sh.max_inbounds, sh.port_start, sh.port_end,
		       sh.allowed_protocols, sh.consumer_pub_key, sh.enabled, sh.revoked_at, sh.last_seen_at,
		       sh.remark, sh.created_at, sh.updated_at,
		       (SELECT COUNT(1) FROM federation_inbounds fi WHERE fi.share_id = sh.id)
		FROM federation_shares sh
		ORDER BY sh.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Share, 0)
	for rows.Next() {
		sh, err := scanShare(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// GetShare fetches a single share by ID.
func (s *Service) GetShare(ctx context.Context, id int64) (*Share, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT sh.id, sh.name, sh.share_type, sh.server_id, sh.package_id, sh.fixed_inbound_prefix,
		       sh.token_prefix, sh.traffic_limit_bytes, sh.traffic_used_up, sh.traffic_used_down,
		       sh.reset_cycle, sh.reset_day, sh.last_reset_at, sh.server_multiplier,
		       sh.max_up_mbps, sh.max_down_mbps, sh.max_inbounds, sh.port_start, sh.port_end,
		       sh.allowed_protocols, sh.consumer_pub_key, sh.enabled, sh.revoked_at, sh.last_seen_at,
		       sh.remark, sh.created_at, sh.updated_at,
		       (SELECT COUNT(1) FROM federation_inbounds fi WHERE fi.share_id = sh.id)
		FROM federation_shares sh
		WHERE sh.id = ?`, id)
	sh, err := scanShare(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sh, nil
}

// UpdateShare modifies mutable quota/limit fields on a share.
func (s *Service) UpdateShare(ctx context.Context, id int64, req UpdateShareRequest) (*Share, error) {
	cur, err := s.GetShare(ctx, id)
	if err != nil {
		return nil, err
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		cur.Name = strings.TrimSpace(*req.Name)
	}
	if req.TrafficLimitBytes != nil {
		cur.TrafficLimitBytes = maxInt64Zero(*req.TrafficLimitBytes)
	}
	if req.ResetCycle != nil {
		cur.ResetCycle = normalizeResetCycle(*req.ResetCycle)
	}
	if req.ResetDay != nil && *req.ResetDay >= 1 && *req.ResetDay <= 28 {
		cur.ResetDay = *req.ResetDay
	}
	if req.ServerMultiplier != nil && *req.ServerMultiplier > 0 {
		cur.ServerMultiplier = *req.ServerMultiplier
	}
	if req.MaxUpMbps != nil {
		cur.MaxUpMbps = maxFloatZero(*req.MaxUpMbps)
	}
	if req.MaxDownMbps != nil {
		cur.MaxDownMbps = maxFloatZero(*req.MaxDownMbps)
	}
	if req.MaxInbounds != nil && *req.MaxInbounds > 0 {
		cur.MaxInbounds = *req.MaxInbounds
	}
	if req.PortStart != nil {
		cur.PortStart = *req.PortStart
	}
	if req.PortEnd != nil {
		cur.PortEnd = *req.PortEnd
	}
	if cur.PortStart < 1 || cur.PortEnd > 65535 || cur.PortStart > cur.PortEnd {
		return nil, ErrInvalidPortRange
	}
	if req.AllowedProtocols != nil {
		cur.AllowedProtocols = normalizeProtocols(req.AllowedProtocols)
	}
	if req.Enabled != nil {
		cur.Enabled = *req.Enabled
	}
	if req.Remark != nil {
		cur.Remark = strings.TrimSpace(*req.Remark)
	}
	protosJSON, _ := json.Marshal(cur.AllowedProtocols)
	en := 0
	if cur.Enabled && cur.RevokedAt == nil {
		en = 1
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE federation_shares
		SET name = ?, traffic_limit_bytes = ?, reset_cycle = ?, reset_day = ?,
		    server_multiplier = ?, max_up_mbps = ?, max_down_mbps = ?, max_inbounds = ?,
		    port_start = ?, port_end = ?, allowed_protocols = ?, enabled = ?, remark = ?,
		    updated_at = ?
		WHERE id = ?`,
		cur.Name, cur.TrafficLimitBytes, cur.ResetCycle, cur.ResetDay,
		cur.ServerMultiplier, cur.MaxUpMbps, cur.MaxDownMbps, cur.MaxInbounds,
		cur.PortStart, cur.PortEnd, string(protosJSON), en, cur.Remark,
		s.nowFn().UTC(), id); err != nil {
		return nil, err
	}
	return s.GetShare(ctx, id)
}

// RevokeShare permanently invalidates a share token immediately and optionally removes all its prefixed inbounds.
func (s *Service) RevokeShare(ctx context.Context, id int64, cleanupInbounds bool) (int64, error) {
	now := s.nowFn().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE federation_shares SET enabled = 0, revoked_at = ?, updated_at = ? WHERE id = ?`,
		now, now, id)
	if err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return 0, ErrNotFound
	}
	if cleanupInbounds {
		return s.CleanupShareInbounds(ctx, id)
	}
	return 0, nil
}

// CleanupShareInbounds deletes all federated inbounds and users belonging to a share prefix.
func (s *Service) CleanupShareInbounds(ctx context.Context, shareID int64) (int64, error) {
	sh, err := s.GetShare(ctx, shareID)
	if err != nil {
		return 0, err
	}
	inbounds, err := s.ListShareInbounds(ctx, shareID)
	if err != nil {
		return 0, err
	}
	if s.deps.InboundBackend != nil {
		for _, inb := range inbounds {
			_ = s.deps.InboundBackend.DeleteInbound(ctx, *sh, inb.Tag)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM federation_users WHERE share_id = ?`, shareID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM federation_inbounds WHERE share_id = ?`, shareID)
	if err != nil {
		return 0, err
	}
	deleted, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return deleted, nil
}

// DeleteShare deletes a share and cascades its inbounds/users.
func (s *Service) DeleteShare(ctx context.Context, id int64) error {
	_, _ = s.CleanupShareInbounds(ctx, id)
	res, err := s.db.ExecContext(ctx, `DELETE FROM federation_shares WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AuthenticateShareToken resolves a raw token using SHA-256 + subtle.ConstantTimeCompare.
func (s *Service) AuthenticateShareToken(ctx context.Context, rawToken string) (*Share, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, ErrTokenInvalid
	}
	wantHash := HashToken(rawToken)
	var (
		id         int64
		storedHash string
		revokedAt  sql.NullTime
		enabled    int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, token_hash, revoked_at, enabled
		FROM federation_shares
		WHERE token_hash = ?`, wantHash).Scan(&id, &storedHash, &revokedAt, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTokenInvalid
	}
	if err != nil {
		return nil, err
	}
	if !ConstantTimeHashEqual(wantHash, storedHash) {
		return nil, ErrTokenInvalid
	}
	if revokedAt.Valid || enabled == 0 {
		return nil, ErrTokenRevoked
	}
	sh, err := s.GetShare(ctx, id)
	if err != nil {
		return nil, err
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE federation_shares SET last_seen_at = ? WHERE id = ?`, s.nowFn().UTC(), id)
	return sh, nil
}

// BuildTrafficSummary constructs quota/billing status for a share.
func (s *Service) BuildTrafficSummary(ctx context.Context, sh *Share) TrafficSummary {
	billed := computeBilledBytes(sh.TrafficUsedUp, sh.TrafficUsedDown, sh.ServerMultiplier)
	remaining := int64(-1)
	if sh.TrafficLimitBytes > 0 {
		remaining = sh.TrafficLimitBytes - billed
		if remaining < 0 {
			remaining = 0
		}
	}
	count := sh.InboundCount
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM federation_inbounds WHERE share_id = ?`, sh.ID).Scan(&count)
	return TrafficSummary{
		ShareName:          sh.Name,
		ShareType:          sh.ShareType,
		FixedInboundPrefix: sh.FixedInboundPrefix,
		TrafficLimitBytes:  sh.TrafficLimitBytes,
		TrafficUsedUp:      sh.TrafficUsedUp,
		TrafficUsedDown:    sh.TrafficUsedDown,
		TrafficBilledBytes: billed,
		RemainingBytes:     remaining,
		ServerMultiplier:   sh.ServerMultiplier,
		ResetCycle:         sh.ResetCycle,
		ResetDay:           sh.ResetDay,
		LastResetAt:        sh.LastResetAt,
		MaxUpMbps:          sh.MaxUpMbps,
		MaxDownMbps:        sh.MaxDownMbps,
		MaxInbounds:        sh.MaxInbounds,
		CurrentInbounds:    count,
		PortStart:          sh.PortStart,
		PortEnd:            sh.PortEnd,
		AllowedProtocols:   sh.AllowedProtocols,
		Enabled:            sh.Enabled,
		Revoked:            sh.RevokedAt != nil,
		IsFederated:        true,
	}
}

// RecordShareTraffic increments usage counters on a share (used by billing/metering hooks).
func (s *Service) RecordShareTraffic(ctx context.Context, shareID, upDelta, downDelta int64) error {
	if upDelta < 0 {
		upDelta = 0
	}
	if downDelta < 0 {
		downDelta = 0
	}
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `
		UPDATE federation_shares
		SET traffic_used_up = traffic_used_up + ?, traffic_used_down = traffic_used_down + ?, updated_at = ?
		WHERE id = ?`, upDelta, downDelta, s.nowFn().UTC(), shareID)
	return err
}

// ListShareInbounds lists inbounds belonging to shareID.
func (s *Service) ListShareInbounds(ctx context.Context, shareID int64) ([]Inbound, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, share_id, tag, protocol, transport, security, listen, port,
		       settings_json, stream_json, enabled, remark, created_at, updated_at
		FROM federation_inbounds
		WHERE share_id = ?
		ORDER BY id ASC`, shareID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Inbound, 0)
	for rows.Next() {
		var (
			inb Inbound
			en  int
		)
		if err := rows.Scan(&inb.ID, &inb.ShareID, &inb.Tag, &inb.Protocol, &inb.Transport,
			&inb.Security, &inb.Listen, &inb.Port, &inb.SettingsJSON, &inb.StreamJSON,
			&en, &inb.Remark, &inb.CreatedAt, &inb.UpdatedAt); err != nil {
			return nil, err
		}
		inb.Enabled = en != 0
		out = append(out, inb)
	}
	return out, rows.Err()
}

// UpsertChildInbound enforces prefix, port range, protocol whitelist, max_inbounds, and traffic quota.
func (s *Service) UpsertChildInbound(ctx context.Context, sh *Share, req Inbound, createOnly bool) (*Inbound, error) {
	if err := validateInboundTagForShare(req.Tag, sh.FixedInboundPrefix); err != nil {
		return nil, err
	}
	proto := strings.ToLower(strings.TrimSpace(req.Protocol))
	if !protocolAllowed(sh.AllowedProtocols, proto) {
		return nil, ErrInvalidProtocol
	}
	if req.Port < sh.PortStart || req.Port > sh.PortEnd {
		return nil, ErrPortOutOfRange
	}
	transport := strings.ToLower(strings.TrimSpace(req.Transport))
	if transport == "" {
		transport = "raw"
	}
	security := strings.ToLower(strings.TrimSpace(req.Security))
	if security == "" {
		security = "none"
	}
	listen := strings.TrimSpace(req.Listen)
	if listen == "" {
		listen = "0.0.0.0"
	}
	settingsJSON := normalizeJSONObject(req.SettingsJSON)
	streamJSON := normalizeJSONObject(req.StreamJSON)
	en := 1
	if !req.Enabled && !createOnly {
		en = 0
	}
	now := s.nowFn().UTC()

	var existingID int64
	existsErr := s.db.QueryRowContext(ctx, `SELECT id FROM federation_inbounds WHERE share_id = ? AND tag = ?`, sh.ID, req.Tag).Scan(&existingID)
	if createOnly && existsErr == nil {
		return nil, ErrConflict
	}
	if !createOnly && errors.Is(existsErr, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if existsErr != nil && !errors.Is(existsErr, sql.ErrNoRows) {
		return nil, existsErr
	}

	if createOnly {
		if sh.TrafficLimitBytes > 0 {
			billed := computeBilledBytes(sh.TrafficUsedUp, sh.TrafficUsedDown, sh.ServerMultiplier)
			if billed >= sh.TrafficLimitBytes {
				return nil, ErrQuotaExhausted
			}
		}
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM federation_inbounds WHERE share_id = ?`, sh.ID).Scan(&count); err != nil {
			return nil, err
		}
		if sh.MaxInbounds > 0 && count >= sh.MaxInbounds {
			return nil, ErrMaxInboundsReached
		}
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO federation_inbounds (
				share_id, tag, protocol, transport, security, listen, port,
				settings_json, stream_json, enabled, remark, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sh.ID, req.Tag, proto, transport, security, listen, req.Port,
			settingsJSON, streamJSON, 1, strings.TrimSpace(req.Remark), now, now); err != nil {
			return nil, err
		}
	} else {
		if _, err := s.db.ExecContext(ctx, `
			UPDATE federation_inbounds
			SET protocol = ?, transport = ?, security = ?, listen = ?, port = ?,
			    settings_json = ?, stream_json = ?, enabled = ?, remark = ?, updated_at = ?
			WHERE share_id = ? AND tag = ?`,
			proto, transport, security, listen, req.Port,
			settingsJSON, streamJSON, en, strings.TrimSpace(req.Remark), now, sh.ID, req.Tag); err != nil {
			return nil, err
		}
	}

	var out Inbound
	var enInt int
	if err := s.db.QueryRowContext(ctx, `
		SELECT id, share_id, tag, protocol, transport, security, listen, port,
		       settings_json, stream_json, enabled, remark, created_at, updated_at
		FROM federation_inbounds WHERE share_id = ? AND tag = ?`, sh.ID, req.Tag).
		Scan(&out.ID, &out.ShareID, &out.Tag, &out.Protocol, &out.Transport,
			&out.Security, &out.Listen, &out.Port, &out.SettingsJSON, &out.StreamJSON,
			&enInt, &out.Remark, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return nil, err
	}
	out.Enabled = enInt != 0
	if s.deps.InboundBackend != nil {
		if err := s.deps.InboundBackend.UpsertInbound(ctx, *sh, out); err != nil {
			return nil, err
		}
	}
	return &out, nil
}

// DeleteChildInbound enforces prefix ownership and deletes an inbound under share.
func (s *Service) DeleteChildInbound(ctx context.Context, sh *Share, tag string) error {
	if err := validateInboundTagForShare(tag, sh.FixedInboundPrefix); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM federation_users WHERE share_id = ? AND inbound_tag = ?`, sh.ID, tag); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM federation_inbounds WHERE share_id = ? AND tag = ?`, sh.ID, tag)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if s.deps.InboundBackend != nil {
		_ = s.deps.InboundBackend.DeleteInbound(ctx, *sh, tag)
	}
	return nil
}

// ListChildUsers returns synced user credentials under share (secrets decrypted only when needed).
func (s *Service) ListChildUsers(ctx context.Context, sh *Share) ([]UserCredential, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, share_id, inbound_tag, email, uuid, protocol, enabled, updated_at
		FROM federation_users
		WHERE share_id = ?
		ORDER BY id ASC`, sh.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserCredential, 0)
	for rows.Next() {
		var (
			u  UserCredential
			en int
		)
		if err := rows.Scan(&u.ID, &u.ShareID, &u.InboundTag, &u.Email, &u.UUID, &u.Protocol, &en, &u.UpdatedAt); err != nil {
			return nil, err
		}
		u.Enabled = en != 0
		out = append(out, u)
	}
	return out, rows.Err()
}

// SyncChildUsers performs incremental prefix-checked user credential upsert.
func (s *Service) SyncChildUsers(ctx context.Context, sh *Share, users []UserCredential) error {
	now := s.nowFn().UTC()
	for _, u := range users {
		if err := validateInboundTagForShare(u.InboundTag, sh.FixedInboundPrefix); err != nil {
			return err
		}
		email := strings.TrimSpace(u.Email)
		if email == "" {
			return errors.New("user email is required")
		}
		proto := strings.ToLower(strings.TrimSpace(u.Protocol))
		if proto != "" && !protocolAllowed(sh.AllowedProtocols, proto) {
			return ErrInvalidProtocol
		}
		secretEnc := ""
		if u.Secret != "" {
			var err error
			secretEnc, err = s.enc.Encrypt(u.Secret)
			if err != nil {
				return err
			}
		}
		en := 0
		if u.Enabled {
			en = 1
		}
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO federation_users (share_id, inbound_tag, email, uuid, secret_enc, protocol, enabled, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(share_id, inbound_tag, email) DO UPDATE SET
				uuid = excluded.uuid,
				secret_enc = CASE WHEN excluded.secret_enc <> '' THEN excluded.secret_enc ELSE federation_users.secret_enc END,
				protocol = excluded.protocol,
				enabled = excluded.enabled,
				updated_at = excluded.updated_at`,
			sh.ID, u.InboundTag, email, strings.TrimSpace(u.UUID), secretEnc, proto, en, now); err != nil {
			return err
		}
		if s.deps.InboundBackend != nil {
			u.ShareID = sh.ID
			_ = s.deps.InboundBackend.SyncUser(ctx, *sh, u)
		}
	}
	return nil
}

// DeleteChildUser removes a synced user credential strictly inside the share prefix.
func (s *Service) DeleteChildUser(ctx context.Context, sh *Share, inboundTag, email string) error {
	if err := validateInboundTagForShare(inboundTag, sh.FixedInboundPrefix); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM federation_users WHERE share_id = ? AND inbound_tag = ? AND email = ?`, sh.ID, inboundTag, strings.TrimSpace(email)); err != nil {
		return err
	}
	if s.deps.InboundBackend != nil {
		_ = s.deps.InboundBackend.DeleteUser(ctx, *sh, inboundTag, strings.TrimSpace(email))
	}
	return nil
}

// ---- Consumer Peers ----

// CreatePeer registers a remote owner master connection (always marked is_federated=true) and attempts initial handshake.
func (s *Service) CreatePeer(ctx context.Context, req CreatePeerRequest) (*Peer, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("peer name is required")
	}
	ownerURL, err := validateOwnerURL(req.OwnerURL, s.deps.AllowLoopback)
	if err != nil {
		return nil, err
	}
	rawToken := strings.TrimSpace(req.Token)
	if rawToken == "" {
		return nil, ErrTokenInvalid
	}
	prefix := strings.TrimSpace(req.FixedInboundPrefix)
	if err := validatePrefix(prefix); err != nil {
		return nil, err
	}
	tokenEnc, err := s.enc.Encrypt(rawToken)
	if err != nil {
		return nil, err
	}
	tokenHash := HashToken(rawToken)
	tokenPrefix := rawToken
	if len(tokenPrefix) > tokenDispLen {
		tokenPrefix = tokenPrefix[:tokenDispLen]
	}
	syncEn := 0
	if req.SyncEnabled {
		syncEn = 1
	}
	now := s.nowFn().UTC()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO federation_peers (
			name, owner_url, token_enc, token_hash, token_prefix, fixed_inbound_prefix,
			is_federated, sync_enabled, status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, 1, ?, 'pending', ?, ?)`,
		name, ownerURL, tokenEnc, tokenHash, tokenPrefix, prefix, syncEn, now, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrConflict
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	// Attempt immediate handshake; if remote is offline keep peer saved with status error.
	peer, _ := s.SyncPeer(ctx, id)
	if req.SyncEnabled {
		_ = s.StartSyncIfNeeded(context.Background())
	}
	if peer != nil {
		return peer, nil
	}
	return s.GetPeer(ctx, id)
}

// ListPeers returns all configured consumer peer links.
func (s *Service) ListPeers(ctx context.Context) ([]Peer, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, owner_url, token_prefix, fixed_inbound_prefix, owner_pub_key,
		       is_federated, sync_enabled, status, last_error, last_sync_at, last_status_json,
		       created_at, updated_at
		FROM federation_peers ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Peer, 0)
	for rows.Next() {
		p, err := scanPeer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPeer loads a single peer by ID.
func (s *Service) GetPeer(ctx context.Context, id int64) (*Peer, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, owner_url, token_prefix, fixed_inbound_prefix, owner_pub_key,
		       is_federated, sync_enabled, status, last_error, last_sync_at, last_status_json,
		       created_at, updated_at
		FROM federation_peers WHERE id = ?`, id)
	p, err := scanPeer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// UpdatePeer modifies mutable peer settings and adjusts background sync lifecycle.
func (s *Service) UpdatePeer(ctx context.Context, id int64, req UpdatePeerRequest) (*Peer, error) {
	cur, err := s.GetPeer(ctx, id)
	if err != nil {
		return nil, err
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		cur.Name = strings.TrimSpace(*req.Name)
	}
	if req.OwnerURL != nil {
		u, err := validateOwnerURL(*req.OwnerURL, s.deps.AllowLoopback)
		if err != nil {
			return nil, err
		}
		cur.OwnerURL = u
	}
	if req.SyncEnabled != nil {
		cur.SyncEnabled = *req.SyncEnabled
	}
	syncEn := 0
	if cur.SyncEnabled {
		syncEn = 1
	}
	if req.Token != nil && strings.TrimSpace(*req.Token) != "" {
		raw := strings.TrimSpace(*req.Token)
		tokEnc, err := s.enc.Encrypt(raw)
		if err != nil {
			return nil, err
		}
		pref := raw
		if len(pref) > tokenDispLen {
			pref = pref[:tokenDispLen]
		}
		if _, err := s.db.ExecContext(ctx, `
			UPDATE federation_peers
			SET name = ?, owner_url = ?, token_enc = ?, token_hash = ?, token_prefix = ?,
			    sync_enabled = ?, updated_at = ?
			WHERE id = ?`, cur.Name, cur.OwnerURL, tokEnc, HashToken(raw), pref, syncEn, s.nowFn().UTC(), id); err != nil {
			return nil, err
		}
	} else {
		if _, err := s.db.ExecContext(ctx, `
			UPDATE federation_peers
			SET name = ?, owner_url = ?, sync_enabled = ?, updated_at = ?
			WHERE id = ?`, cur.Name, cur.OwnerURL, syncEn, s.nowFn().UTC(), id); err != nil {
			return nil, err
		}
	}
	_ = s.StartSyncIfNeeded(context.Background())
	return s.GetPeer(ctx, id)
}

// DeletePeer removes a peer and stops the sync loop if no syncing peers remain.
func (s *Service) DeletePeer(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM federation_peers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_ = s.StartSyncIfNeeded(context.Background())
	return nil
}

func (s *Service) peerClient(ctx context.Context, peerID int64) (*Peer, *Client, error) {
	var (
		p      Peer
		tokEnc string
		isFed  int
		syncEn int
		lastAt sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, owner_url, token_enc, token_prefix, fixed_inbound_prefix, owner_pub_key,
		       is_federated, sync_enabled, status, last_error, last_sync_at, last_status_json,
		       created_at, updated_at
		FROM federation_peers WHERE id = ?`, peerID).
		Scan(&p.ID, &p.Name, &p.OwnerURL, &tokEnc, &p.TokenPrefix, &p.FixedInboundPrefix,
			&p.OwnerPubKey, &isFed, &syncEn, &p.Status, &p.LastError, &lastAt, &p.LastStatusJSON,
			&p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	p.IsFederated = isFed != 0
	p.SyncEnabled = syncEn != 0
	if lastAt.Valid {
		t := lastAt.Time
		p.LastSyncAt = &t
	}
	rawToken, err := s.enc.Decrypt(tokEnc)
	if err != nil {
		return nil, nil, err
	}
	c, err := NewClient(p.OwnerURL, rawToken, p.OwnerPubKey, s.deps.AllowLoopback, s.deps.HTTPClient, s.deps.Resolver)
	if err != nil {
		return nil, nil, err
	}
	return &p, c, nil
}

// SyncPeer performs X25519 handshake (if needed) and fetches encrypted /api/child/status.
func (s *Service) SyncPeer(ctx context.Context, peerID int64) (*Peer, error) {
	p, client, err := s.peerClient(ctx, peerID)
	if err != nil {
		return nil, err
	}
	hs, err := client.Handshake(ctx, p.FixedInboundPrefix)
	now := s.nowFn().UTC()
	if err != nil {
		_, _ = s.db.ExecContext(ctx, `
			UPDATE federation_peers SET status = 'error', last_error = ?, updated_at = ? WHERE id = ?`,
			err.Error(), now, peerID)
		return s.GetPeer(ctx, peerID)
	}
	var status TrafficSummary
	if err := client.DoEncrypted(ctx, http.MethodGet, "/api/child/status", nil, &status); err != nil {
		_, _ = s.db.ExecContext(ctx, `
			UPDATE federation_peers SET owner_pub_key = ?, status = 'error', last_error = ?, updated_at = ? WHERE id = ?`,
			hs.OwnerPub, err.Error(), now, peerID)
		return s.GetPeer(ctx, peerID)
	}
	statusBytes, _ := json.Marshal(status)
	_, _ = s.db.ExecContext(ctx, `
		UPDATE federation_peers
		SET owner_pub_key = ?, fixed_inbound_prefix = ?, status = 'connected', last_error = '',
		    last_sync_at = ?, last_status_json = ?, updated_at = ?
		WHERE id = ?`, hs.OwnerPub, hs.FixedInboundPrefix, now, string(statusBytes), now, peerID)
	return s.GetPeer(ctx, peerID)
}

// PeerListInbounds proxies an encrypted GET /api/child/inbounds call for a peer.
func (s *Service) PeerListInbounds(ctx context.Context, peerID int64) ([]Inbound, error) {
	_, client, err := s.peerClient(ctx, peerID)
	if err != nil {
		return nil, err
	}
	if client.ownerPub == nil {
		if _, err := s.SyncPeer(ctx, peerID); err != nil {
			return nil, err
		}
		_, client, err = s.peerClient(ctx, peerID)
		if err != nil {
			return nil, err
		}
	}
	var resp struct {
		Inbounds []Inbound `json:"inbounds"`
	}
	if err := client.DoEncrypted(ctx, http.MethodGet, "/api/child/inbounds", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Inbounds, nil
}

// PeerUpsertInbound proxies an encrypted POST or PUT /api/child/inbounds call.
func (s *Service) PeerUpsertInbound(ctx context.Context, peerID int64, method string, inb Inbound) (*Inbound, error) {
	_, client, err := s.peerClient(ctx, peerID)
	if err != nil {
		return nil, err
	}
	if client.ownerPub == nil {
		if _, err := s.SyncPeer(ctx, peerID); err != nil {
			return nil, err
		}
		_, client, err = s.peerClient(ctx, peerID)
		if err != nil {
			return nil, err
		}
	}
	var out Inbound
	if err := client.DoEncrypted(ctx, method, "/api/child/inbounds", inb, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PeerDeleteInbound proxies an encrypted DELETE /api/child/inbounds?tag=... call.
func (s *Service) PeerDeleteInbound(ctx context.Context, peerID int64, tag string) error {
	_, client, err := s.peerClient(ctx, peerID)
	if err != nil {
		return err
	}
	if client.ownerPub == nil {
		if _, err := s.SyncPeer(ctx, peerID); err != nil {
			return err
		}
		_, client, err = s.peerClient(ctx, peerID)
		if err != nil {
			return err
		}
	}
	path := "/api/child/inbounds?tag=" + url.QueryEscape(strings.TrimSpace(tag))
	return client.DoEncrypted(ctx, http.MethodDelete, path, nil, nil)
}

// PeerGetTraffic fetches encrypted quota & billing details from the remote owner.
func (s *Service) PeerGetTraffic(ctx context.Context, peerID int64) (*TrafficSummary, error) {
	_, client, err := s.peerClient(ctx, peerID)
	if err != nil {
		return nil, err
	}
	if client.ownerPub == nil {
		if _, err := s.SyncPeer(ctx, peerID); err != nil {
			return nil, err
		}
		_, client, err = s.peerClient(ctx, peerID)
		if err != nil {
			return nil, err
		}
	}
	var out TrafficSummary
	if err := client.DoEncrypted(ctx, http.MethodGet, "/api/child/traffic", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PeerSyncUsers pushes incremental user credentials over the encrypted channel.
func (s *Service) PeerSyncUsers(ctx context.Context, peerID int64, users []UserCredential) error {
	_, client, err := s.peerClient(ctx, peerID)
	if err != nil {
		return err
	}
	if client.ownerPub == nil {
		if _, err := s.SyncPeer(ctx, peerID); err != nil {
			return err
		}
		_, client, err = s.peerClient(ctx, peerID)
		if err != nil {
			return err
		}
	}
	payload := map[string]any{"users": users}
	return client.DoEncrypted(ctx, http.MethodPost, "/api/child/users", payload, nil)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanShare(r rowScanner) (Share, error) {
	var (
		sh         Share
		pkgID      sql.NullInt64
		protosRaw  string
		en         int
		lastReset  sql.NullTime
		revokedAt  sql.NullTime
		lastSeenAt sql.NullTime
	)
	err := r.Scan(
		&sh.ID, &sh.Name, &sh.ShareType, &sh.ServerID, &pkgID, &sh.FixedInboundPrefix,
		&sh.TokenPrefix, &sh.TrafficLimitBytes, &sh.TrafficUsedUp, &sh.TrafficUsedDown,
		&sh.ResetCycle, &sh.ResetDay, &lastReset, &sh.ServerMultiplier,
		&sh.MaxUpMbps, &sh.MaxDownMbps, &sh.MaxInbounds, &sh.PortStart, &sh.PortEnd,
		&protosRaw, &sh.ConsumerPubKey, &en, &revokedAt, &lastSeenAt,
		&sh.Remark, &sh.CreatedAt, &sh.UpdatedAt, &sh.InboundCount,
	)
	if err != nil {
		return Share{}, err
	}
	if pkgID.Valid {
		v := pkgID.Int64
		sh.PackageID = &v
	}
	sh.AllowedProtocols = parseProtocolsJSON(protosRaw)
	sh.Enabled = en != 0
	if lastReset.Valid {
		t := lastReset.Time
		sh.LastResetAt = &t
	}
	if revokedAt.Valid {
		t := revokedAt.Time
		sh.RevokedAt = &t
	}
	if lastSeenAt.Valid {
		t := lastSeenAt.Time
		sh.LastSeenAt = &t
	}
	return sh, nil
}

func scanPeer(r rowScanner) (Peer, error) {
	var (
		p      Peer
		isFed  int
		syncEn int
		lastAt sql.NullTime
	)
	err := r.Scan(
		&p.ID, &p.Name, &p.OwnerURL, &p.TokenPrefix, &p.FixedInboundPrefix,
		&p.OwnerPubKey, &isFed, &syncEn, &p.Status, &p.LastError, &lastAt,
		&p.LastStatusJSON, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return Peer{}, err
	}
	p.IsFederated = isFed != 0
	p.SyncEnabled = syncEn != 0
	if lastAt.Valid {
		t := lastAt.Time
		p.LastSyncAt = &t
	}
	return p, nil
}

func maxInt64Zero(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func maxFloatZero(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}
