package mesh

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Service orchestrates on-demand Headscale + DERP config, keys, nodes, ACL, and process lifecycle.
// Default state (enabled=false) keeps zero running goroutines and zero subprocesses.
type Service struct {
	deps  Deps
	db    *sql.DB
	enc   Encryptor
	nowFn func() time.Time
	proc  *ProcessManager

	supMu     sync.Mutex
	supCancel context.CancelFunc
	supWG     sync.WaitGroup
}

// NewService constructs a mesh Service without spawning any goroutines or subprocesses.
func NewService(deps Deps) (*Service, error) {
	if deps.DB == nil {
		return nil, errors.New("mesh.NewService: nil db")
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		deps:  deps,
		db:    deps.DB,
		enc:   deps.Encryptor,
		nowFn: nowFn,
		proc:  newProcessManager(deps.DataDir, deps.LookPath),
	}, nil
}

// GetConfig returns the singleton mesh configuration without exposing any encrypted API key.
func (s *Service) GetConfig(ctx context.Context) (Config, error) {
	var (
		cfg       Config
		en, mp, de int
		apiKeyEnc string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT enabled, managed_process, headscale_binary_path, server_url, listen_addr,
		       metrics_addr, grpc_listen_addr, base_domain, ip_prefix_v4, ip_prefix_v6,
		       derp_enabled, derp_region_id, derp_region_code, derp_region_name,
		       derp_hostname, derp_stun_port, derp_port, derp_ipv4, derp_ipv6,
		       external_api_url, external_api_key_enc, acl_policy_json, updated_at
		FROM mesh_config WHERE id = 1`).
		Scan(&en, &mp, &cfg.HeadscaleBinaryPath, &cfg.ServerURL, &cfg.ListenAddr,
			&cfg.MetricsAddr, &cfg.GRPCListenAddr, &cfg.BaseDomain, &cfg.IPPrefixV4, &cfg.IPPrefixV6,
			&de, &cfg.DERPRegionID, &cfg.DERPRegionCode, &cfg.DERPRegionName,
			&cfg.DERPHostname, &cfg.DERPSTUNPort, &cfg.DERPPort, &cfg.DERPIPv4, &cfg.DERPIPv6,
			&cfg.ExternalAPIURL, &apiKeyEnc, &cfg.ACLPolicyJSON, &cfg.UpdatedAt)
	if err != nil {
		return Config{}, err
	}
	cfg.Enabled = en != 0
	cfg.ManagedProcess = mp != 0
	cfg.DERPEnabled = de != 0
	cfg.HasExternalAPIKey = strings.TrimSpace(apiKeyEnc) != ""
	if strings.TrimSpace(cfg.ACLPolicyJSON) == "" {
		cfg.ACLPolicyJSON = DefaultACLPolicy
	}
	return cfg, nil
}

// UpdateConfig validates and persists mesh configuration. Disabling stops any active supervisor/process immediately.
func (s *Service) UpdateConfig(ctx context.Context, req UpdateConfigRequest) (Config, error) {
	cfg, err := s.GetConfig(ctx)
	if err != nil {
		return Config{}, err
	}
	if req.Enabled != nil {
		cfg.Enabled = *req.Enabled
	}
	if req.ManagedProcess != nil {
		cfg.ManagedProcess = *req.ManagedProcess
	}
	if req.HeadscaleBinaryPath != nil {
		cfg.HeadscaleBinaryPath = strings.TrimSpace(*req.HeadscaleBinaryPath)
	}
	if req.ServerURL != nil {
		cfg.ServerURL = strings.TrimRight(strings.TrimSpace(*req.ServerURL), "/")
	}
	if req.ListenAddr != nil {
		cfg.ListenAddr = strings.TrimSpace(*req.ListenAddr)
	}
	if req.MetricsAddr != nil {
		cfg.MetricsAddr = strings.TrimSpace(*req.MetricsAddr)
	}
	if req.GRPCListenAddr != nil {
		cfg.GRPCListenAddr = strings.TrimSpace(*req.GRPCListenAddr)
	}
	if req.BaseDomain != nil {
		cfg.BaseDomain = strings.TrimSpace(*req.BaseDomain)
	}
	if req.IPPrefixV4 != nil {
		cfg.IPPrefixV4 = strings.TrimSpace(*req.IPPrefixV4)
	}
	if req.IPPrefixV6 != nil {
		cfg.IPPrefixV6 = strings.TrimSpace(*req.IPPrefixV6)
	}
	if req.DERPEnabled != nil {
		cfg.DERPEnabled = *req.DERPEnabled
	}
	if req.DERPRegionID != nil && *req.DERPRegionID > 0 {
		cfg.DERPRegionID = *req.DERPRegionID
	}
	if req.DERPRegionCode != nil {
		cfg.DERPRegionCode = strings.TrimSpace(*req.DERPRegionCode)
	}
	if req.DERPRegionName != nil {
		cfg.DERPRegionName = strings.TrimSpace(*req.DERPRegionName)
	}
	if req.DERPHostname != nil {
		cfg.DERPHostname = strings.TrimSpace(*req.DERPHostname)
	}
	if req.DERPSTUNPort != nil {
		cfg.DERPSTUNPort = *req.DERPSTUNPort
	}
	if req.DERPPort != nil {
		cfg.DERPPort = *req.DERPPort
	}
	if req.DERPIPv4 != nil {
		cfg.DERPIPv4 = strings.TrimSpace(*req.DERPIPv4)
	}
	if req.DERPIPv6 != nil {
		cfg.DERPIPv6 = strings.TrimSpace(*req.DERPIPv6)
	}
	if req.ExternalAPIURL != nil {
		cfg.ExternalAPIURL = strings.TrimRight(strings.TrimSpace(*req.ExternalAPIURL), "/")
	}
	if req.ACLPolicyJSON != nil {
		cfg.ACLPolicyJSON = *req.ACLPolicyJSON
	}

	if err := validateConfigFields(cfg); err != nil {
		return Config{}, err
	}

	var apiKeyEnc string
	_ = s.db.QueryRowContext(ctx, `SELECT external_api_key_enc FROM mesh_config WHERE id = 1`).Scan(&apiKeyEnc)
	if req.ExternalAPIKey != nil && strings.TrimSpace(*req.ExternalAPIKey) != "" {
		rawKey := strings.TrimSpace(*req.ExternalAPIKey)
		if s.enc != nil {
			encVal, err := s.enc.Encrypt(rawKey)
			if err != nil {
				return Config{}, err
			}
			apiKeyEnc = encVal
		} else {
			return Config{}, errors.New("encryptor required to store external_api_key")
		}
	}

	now := s.nowFn().UTC()
	if _, err := s.db.ExecContext(ctx, `
		UPDATE mesh_config SET
			enabled = ?, managed_process = ?, headscale_binary_path = ?, server_url = ?,
			listen_addr = ?, metrics_addr = ?, grpc_listen_addr = ?, base_domain = ?,
			ip_prefix_v4 = ?, ip_prefix_v6 = ?, derp_enabled = ?, derp_region_id = ?,
			derp_region_code = ?, derp_region_name = ?, derp_hostname = ?, derp_stun_port = ?,
			derp_port = ?, derp_ipv4 = ?, derp_ipv6 = ?, external_api_url = ?,
			external_api_key_enc = ?, acl_policy_json = ?, updated_at = ?
		WHERE id = 1`,
		boolToInt(cfg.Enabled), boolToInt(cfg.ManagedProcess), cfg.HeadscaleBinaryPath, cfg.ServerURL,
		cfg.ListenAddr, cfg.MetricsAddr, cfg.GRPCListenAddr, cfg.BaseDomain,
		cfg.IPPrefixV4, cfg.IPPrefixV6, boolToInt(cfg.DERPEnabled), cfg.DERPRegionID,
		cfg.DERPRegionCode, cfg.DERPRegionName, cfg.DERPHostname, cfg.DERPSTUNPort,
		cfg.DERPPort, cfg.DERPIPv4, cfg.DERPIPv6, cfg.ExternalAPIURL,
		apiKeyEnc, cfg.ACLPolicyJSON, now); err != nil {
		return Config{}, err
	}

	if !cfg.Enabled {
		s.Stop()
	}
	return s.GetConfig(ctx)
}

// Start activates the on-demand supervisor loop (and managed headscale subprocess if configured and present).
func (s *Service) Start(ctx context.Context) (RuntimeStatus, error) {
	cfg, err := s.GetConfig(ctx)
	if err != nil {
		return RuntimeStatus{}, err
	}
	if !cfg.Enabled {
		return s.Status(ctx), ErrDisabled
	}

	s.supMu.Lock()
	if s.supCancel == nil {
		supCtx, cancel := context.WithCancel(context.Background())
		s.supCancel = cancel
		s.supWG.Add(1)
		go s.runSupervisor(supCtx)
	}
	s.supMu.Unlock()

	if cfg.ManagedProcess {
		if found, _ := s.proc.DetectBinary(cfg.HeadscaleBinaryPath); found {
			if err := s.proc.Start(context.Background(), cfg); err != nil {
				return s.Status(ctx), err
			}
		}
	}
	return s.Status(ctx), nil
}

func (s *Service) runSupervisor(ctx context.Context) {
	defer s.supWG.Done()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Lightweight expiration sweep for pre-auth keys / nodes when enabled.
			_, _ = s.db.ExecContext(ctx, `
				UPDATE mesh_nodes SET expired = 1, online = 0, updated_at = ?
				WHERE expires_at IS NOT NULL AND expires_at <= ? AND expired = 0`,
				s.nowFn().UTC(), s.nowFn().UTC())
		}
	}
}

// Stop halts any managed headscale process and cancels the supervisor goroutine, waiting for exit.
func (s *Service) Stop() {
	s.proc.Stop()
	s.supMu.Lock()
	cancel := s.supCancel
	s.supCancel = nil
	s.supMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.supWG.Wait()
}

// Close aliases Stop for clean shutdown wiring.
func (s *Service) Close() {
	s.Stop()
}

// Status returns host binary detection, running state, and counts.
func (s *Service) Status(ctx context.Context) RuntimeStatus {
	cfg, err := s.GetConfig(ctx)
	if err != nil {
		return RuntimeStatus{Mode: "disabled", LastError: err.Error(), DERPMapURL: "/api/public/mesh/derp.json"}
	}
	found, binPath := s.proc.DetectBinary(cfg.HeadscaleBinaryPath)
	running, pid, lastErr := s.proc.State()
	s.supMu.Lock()
	supOn := s.supCancel != nil
	s.supMu.Unlock()

	mode := "disabled"
	if cfg.Enabled {
		switch {
		case cfg.ManagedProcess && found:
			mode = "managed"
		case cfg.ExternalAPIURL != "":
			mode = "external_only"
		case cfg.DERPEnabled:
			mode = "derp_only"
		default:
			mode = "external_only"
		}
	}
	var nodeCount, keyCount int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM mesh_nodes`).Scan(&nodeCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM mesh_preauth_keys WHERE revoked_at IS NULL`).Scan(&keyCount)

	return RuntimeStatus{
		Enabled:        cfg.Enabled,
		ManagedProcess: cfg.ManagedProcess,
		Mode:           mode,
		BinaryFound:    found,
		BinaryPath:     binPath,
		Running:        running,
		PID:            pid,
		SupervisorOn:   supOn,
		LastError:      lastErr,
		NodeCount:      nodeCount,
		KeyCount:       keyCount,
		DERPMapURL:     "/api/public/mesh/derp.json",
	}
}

// GetDERPMap returns the generated DERP map when mesh & DERP are enabled.
func (s *Service) GetDERPMap(ctx context.Context) (DERPMap, error) {
	cfg, err := s.GetConfig(ctx)
	if err != nil {
		return DERPMap{}, err
	}
	if !cfg.Enabled || !cfg.DERPEnabled {
		return DERPMap{}, ErrDERPDisabled
	}
	return BuildDERPMap(cfg), nil
}

// CreatePreAuthKey generates a high-entropy pre-auth key (only SHA-256 hash stored).
func (s *Service) CreatePreAuthKey(ctx context.Context, req CreatePreAuthKeyRequest) (*CreatePreAuthKeyResponse, error) {
	buf := make([]byte, 24)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return nil, err
	}
	rawKey := "hskey_" + hex.EncodeToString(buf)
	sum := sha256.Sum256([]byte(rawKey))
	keyHash := hex.EncodeToString(sum[:])
	keyPrefix := rawKey[:12]

	userName := strings.TrimSpace(req.UserName)
	if userName == "" {
		userName = "default"
	}
	tagsJSON, _ := json.Marshal(cleanStringList(req.Tags))
	var expiresAt *time.Time
	if req.ExpiryHours > 0 {
		t := s.nowFn().UTC().Add(time.Duration(req.ExpiryHours) * time.Hour)
		expiresAt = &t
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO mesh_preauth_keys (label, user_name, key_hash, key_prefix, reusable, ephemeral, tags_json, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(req.Label), userName, keyHash, keyPrefix,
		boolToInt(req.Reusable), boolToInt(req.Ephemeral), string(tagsJSON), expiresAt, s.nowFn().UTC())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	key, err := s.getPreAuthKey(ctx, id)
	if err != nil {
		return nil, err
	}
	return &CreatePreAuthKeyResponse{Key: key, RawKey: rawKey}, nil
}

// ListPreAuthKeys lists all pre-auth key records without raw keys or hashes.
func (s *Service) ListPreAuthKeys(ctx context.Context) ([]PreAuthKey, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, label, user_name, key_prefix, reusable, ephemeral, tags_json, expires_at, used_count, revoked_at, created_at
		FROM mesh_preauth_keys ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PreAuthKey, 0)
	for rows.Next() {
		k, err := scanPreAuthKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Service) getPreAuthKey(ctx context.Context, id int64) (PreAuthKey, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, label, user_name, key_prefix, reusable, ephemeral, tags_json, expires_at, used_count, revoked_at, created_at
		FROM mesh_preauth_keys WHERE id = ?`, id)
	k, err := scanPreAuthKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return PreAuthKey{}, ErrNotFound
	}
	return k, err
}

// RevokePreAuthKey marks a pre-auth key revoked.
func (s *Service) RevokePreAuthKey(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE mesh_preauth_keys SET revoked_at = ? WHERE id = ?`, s.nowFn().UTC(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeletePreAuthKey removes a pre-auth key record.
func (s *Service) DeletePreAuthKey(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM mesh_preauth_keys WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateNode adds a mesh node/machine entry.
func (s *Service) CreateNode(ctx context.Context, req UpsertNodeRequest) (*Node, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("node name is required")
	}
	given := strings.TrimSpace(req.GivenName)
	if given == "" {
		given = name
	}
	user := strings.TrimSpace(req.UserName)
	if user == "" {
		user = "default"
	}
	routesJSON, _ := json.Marshal(cleanStringList(req.Routes))
	approvedRoutesJSON, _ := json.Marshal(cleanStringList(req.ApprovedRoutes))
	tagsJSON, _ := json.Marshal(cleanStringList(req.Tags))
	now := s.nowFn().UTC()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO mesh_nodes (
			name, given_name, user_name, ipv4, ipv6, public_key,
			approved, routes_json, approved_routes_json, tags_json, online, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		name, given, user, strings.TrimSpace(req.IPv4), strings.TrimSpace(req.IPv6), strings.TrimSpace(req.PublicKey),
		boolToInt(req.Approved), string(routesJSON), string(approvedRoutesJSON), string(tagsJSON),
		boolToInt(req.Online), now, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrConflict
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetNode(ctx, id)
}

// ListNodes returns all mesh nodes.
func (s *Service) ListNodes(ctx context.Context) ([]Node, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, given_name, user_name, ipv4, ipv6, public_key, approved,
		       routes_json, approved_routes_json, tags_json, online, last_seen_at,
		       expires_at, expired, created_at, updated_at
		FROM mesh_nodes ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Node, 0)
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// GetNode fetches a single node by ID.
func (s *Service) GetNode(ctx context.Context, id int64) (*Node, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, given_name, user_name, ipv4, ipv6, public_key, approved,
		       routes_json, approved_routes_json, tags_json, online, last_seen_at,
		       expires_at, expired, created_at, updated_at
		FROM mesh_nodes WHERE id = ?`, id)
	n, err := scanNode(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// UpdateNode updates editable node properties.
func (s *Service) UpdateNode(ctx context.Context, id int64, req UpsertNodeRequest) (*Node, error) {
	cur, err := s.GetNode(ctx, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.GivenName) != "" {
		cur.GivenName = strings.TrimSpace(req.GivenName)
	}
	if strings.TrimSpace(req.UserName) != "" {
		cur.UserName = strings.TrimSpace(req.UserName)
	}
	if req.IPv4 != "" {
		cur.IPv4 = strings.TrimSpace(req.IPv4)
	}
	if req.IPv6 != "" {
		cur.IPv6 = strings.TrimSpace(req.IPv6)
	}
	if req.Routes != nil {
		cur.Routes = cleanStringList(req.Routes)
	}
	if req.ApprovedRoutes != nil {
		cur.ApprovedRoutes = cleanStringList(req.ApprovedRoutes)
	}
	if req.Tags != nil {
		cur.Tags = cleanStringList(req.Tags)
	}
	cur.Approved = req.Approved
	cur.Online = req.Online

	routesJSON, _ := json.Marshal(cur.Routes)
	approvedRoutesJSON, _ := json.Marshal(cur.ApprovedRoutes)
	tagsJSON, _ := json.Marshal(cur.Tags)
	if _, err := s.db.ExecContext(ctx, `
		UPDATE mesh_nodes
		SET given_name = ?, user_name = ?, ipv4 = ?, ipv6 = ?, approved = ?,
		    routes_json = ?, approved_routes_json = ?, tags_json = ?, online = ?, updated_at = ?
		WHERE id = ?`,
		cur.GivenName, cur.UserName, cur.IPv4, cur.IPv6, boolToInt(cur.Approved),
		string(routesJSON), string(approvedRoutesJSON), string(tagsJSON), boolToInt(cur.Online),
		s.nowFn().UTC(), id); err != nil {
		return nil, err
	}
	return s.GetNode(ctx, id)
}

// ApproveNode marks a node approved and optionally approves advertised subnet routes.
func (s *Service) ApproveNode(ctx context.Context, id int64, approvedRoutes []string) (*Node, error) {
	cur, err := s.GetNode(ctx, id)
	if err != nil {
		return nil, err
	}
	routes := approvedRoutes
	if routes == nil {
		routes = cur.Routes
	}
	routesJSON, _ := json.Marshal(cleanStringList(routes))
	if _, err := s.db.ExecContext(ctx, `
		UPDATE mesh_nodes SET approved = 1, expired = 0, approved_routes_json = ?, updated_at = ? WHERE id = ?`,
		string(routesJSON), s.nowFn().UTC(), id); err != nil {
		return nil, err
	}
	return s.GetNode(ctx, id)
}

// ExpireNode expires/disconnects a mesh node.
func (s *Service) ExpireNode(ctx context.Context, id int64) (*Node, error) {
	now := s.nowFn().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE mesh_nodes SET expired = 1, online = 0, expires_at = ?, updated_at = ? WHERE id = ?`,
		now, now, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetNode(ctx, id)
}

// DeleteNode removes a mesh node.
func (s *Service) DeleteNode(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM mesh_nodes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateACL validates and persists the ACL policy JSON.
func (s *Service) UpdateACL(ctx context.Context, raw string) (ACLValidationResult, error) {
	res := ValidateACLPolicy(raw)
	if !res.Valid {
		return res, fmt.Errorf("%w: %s", ErrInvalidACL, strings.Join(res.Errors, "; "))
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE mesh_config SET acl_policy_json = ?, updated_at = ? WHERE id = 1`,
		strings.TrimSpace(raw), s.nowFn().UTC()); err != nil {
		return res, err
	}
	return res, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanPreAuthKey(r scanner) (PreAuthKey, error) {
	var (
		k         PreAuthKey
		reus, eph int
		tagsRaw   string
		exp, rev  sql.NullTime
	)
	if err := r.Scan(&k.ID, &k.Label, &k.UserName, &k.KeyPrefix, &reus, &eph, &tagsRaw, &exp, &k.UsedCount, &rev, &k.CreatedAt); err != nil {
		return PreAuthKey{}, err
	}
	k.Reusable = reus != 0
	k.Ephemeral = eph != 0
	_ = json.Unmarshal([]byte(tagsRaw), &k.Tags)
	if k.Tags == nil {
		k.Tags = []string{}
	}
	if exp.Valid {
		t := exp.Time
		k.ExpiresAt = &t
	}
	if rev.Valid {
		t := rev.Time
		k.RevokedAt = &t
	}
	return k, nil
}

func scanNode(r scanner) (Node, error) {
	var (
		n                       Node
		app, onl, expd          int
		routesRaw, appRoutesRaw string
		tagsRaw                 string
		lastSeen, expAt         sql.NullTime
	)
	if err := r.Scan(&n.ID, &n.Name, &n.GivenName, &n.UserName, &n.IPv4, &n.IPv6, &n.PublicKey,
		&app, &routesRaw, &appRoutesRaw, &tagsRaw, &onl, &lastSeen, &expAt, &expd, &n.CreatedAt, &n.UpdatedAt); err != nil {
		return Node{}, err
	}
	n.Approved = app != 0
	n.Online = onl != 0
	n.Expired = expd != 0
	_ = json.Unmarshal([]byte(routesRaw), &n.Routes)
	_ = json.Unmarshal([]byte(appRoutesRaw), &n.ApprovedRoutes)
	_ = json.Unmarshal([]byte(tagsRaw), &n.Tags)
	if n.Routes == nil {
		n.Routes = []string{}
	}
	if n.ApprovedRoutes == nil {
		n.ApprovedRoutes = []string{}
	}
	if n.Tags == nil {
		n.Tags = []string{}
	}
	if lastSeen.Valid {
		t := lastSeen.Time
		n.LastSeenAt = &t
	}
	if expAt.Valid {
		t := expAt.Time
		n.ExpiresAt = &t
	}
	return n, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func cleanStringList(list []string) []string {
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}
