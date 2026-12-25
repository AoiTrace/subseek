package xraywizard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
)

var (
	ErrInboundNotFound         = errors.New("xray inbound not found")
	ErrInboundTagConflict      = errors.New("xray inbound tag already exists on this server")
	ErrLoadBalancerNotFound    = errors.New("load balancer not found")
	ErrLoadBalancerTagConflict = errors.New("load balancer tag already exists")
	ErrUserExitNotFound        = errors.New("user exit not found")
)

func isUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") || strings.Contains(msg, "constraint failed: unique")
}

// LoadBalancerRecord maps to the load_balancers table.
type LoadBalancerRecord struct {
	ID            int64     `json:"id"`
	Tag           string    `json:"tag"`
	Name          string    `json:"name"`
	Strategy      string    `json:"strategy"` // random, roundRobin, leastPing, leastLoad
	Selector      []string  `json:"selector"`
	FallbackTag   string    `json:"fallback_tag"`
	ProbeURL      string    `json:"probe_url"`
	ProbeInterval string    `json:"probe_interval"`
	Enabled       bool      `json:"enabled"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// InboundRecord maps to the xray_inbounds table.
type InboundRecord struct {
	ID                int64     `json:"id"`
	ServerID          int64     `json:"server_id"`
	Tag               string    `json:"tag"`
	Remark            string    `json:"remark"`
	Protocol          string    `json:"protocol"`
	Transport         string    `json:"transport"`
	Security          string    `json:"security"`
	Listen            string    `json:"listen"`
	Port              int       `json:"port"`
	PortRange         string    `json:"port_range"`
	SettingsJSON      string    `json:"settings_json"`
	StreamJSON        string    `json:"stream_json"`
	SniffingJSON      string    `json:"sniffing_json"`
	SelfStealDomain   string    `json:"self_steal_domain"`
	SelfStealSock     string    `json:"self_steal_sock"`
	LandingServerID   *int64    `json:"landing_server_id"`
	LandingBalancerID *int64    `json:"landing_balancer_id"`
	TrafficMultiplier float64   `json:"traffic_multiplier"`
	RateLimitMbps     float64   `json:"rate_limit_mbps"`
	IsClaimed         bool      `json:"is_claimed"`
	Enabled           bool      `json:"enabled"`
	Version           int64     `json:"version"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// UserExitRecord maps to the user_exits table.
type UserExitRecord struct {
	ID               int64     `json:"id"`
	Username         string    `json:"username"`
	UserPackageID    *int64    `json:"user_package_id"`
	CredentialEmail  string    `json:"credential_email,omitempty"` // resolved at compile time
	Name             string    `json:"name"`
	ServerID         *int64    `json:"server_id"` // nil = apply to all relays
	ExitType         string    `json:"exit_type"` // socks5/http/wireguard/ss/vless/server_landing/balancer
	TargetConfigEnc  string    `json:"-"`
	TargetServerID   *int64    `json:"target_server_id"`
	TargetBalancerID *int64    `json:"target_balancer_id"`
	OutboundTag      string    `json:"outbound_tag"`
	SilentBind       bool      `json:"silent_bind"`
	Enabled          bool      `json:"enabled"`
	Remark           string    `json:"remark"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// InboundStore abstracts persistence for xray_inbounds and load_balancers.
type InboundStore interface {
	ListInbounds(ctx context.Context, serverID int64) ([]InboundRecord, error)
	GetInbound(ctx context.Context, id int64) (*InboundRecord, error)
	CreateInbound(ctx context.Context, rec *InboundRecord) error
	UpdateInbound(ctx context.Context, rec *InboundRecord) error
	DeleteInbound(ctx context.Context, id int64) error

	ListLoadBalancers(ctx context.Context) ([]LoadBalancerRecord, error)
	GetLoadBalancer(ctx context.Context, id int64) (*LoadBalancerRecord, error)
	CreateLoadBalancer(ctx context.Context, lb *LoadBalancerRecord) error
	UpdateLoadBalancer(ctx context.Context, lb *LoadBalancerRecord) error
	DeleteLoadBalancer(ctx context.Context, id int64) error
}

// UserExitStore abstracts persistence for user_exits.
type UserExitStore interface {
	ListUserExits(ctx context.Context, username string) ([]UserExitRecord, error)
	GetUserExit(ctx context.Context, id int64) (*UserExitRecord, error)
	CreateUserExit(ctx context.Context, rec *UserExitRecord, targetConfigPlainJSON string) error
	UpdateUserExit(ctx context.Context, rec *UserExitRecord, targetConfigPlainJSON *string) error
	DeleteUserExit(ctx context.Context, id int64) error
	DecryptTargetConfig(enc string) (string, error)
}

// SQLInboundStore implements InboundStore against xray_inbounds and load_balancers.
type SQLInboundStore struct {
	db *sql.DB
}

func NewSQLInboundStore(db *sql.DB) *SQLInboundStore {
	if db != nil {
		_ = EnsureWireGuardPeerSchema(context.Background(), db)
	}
	return &SQLInboundStore{db: db}
}

const inboundCols = `id, server_id, tag, remark, protocol, transport, security, listen, port, port_range,
	settings_json, stream_json, sniffing_json, self_steal_domain, self_steal_sock,
	landing_server_id, landing_balancer_id, traffic_multiplier, rate_limit_mbps, is_claimed, enabled, version, created_at, updated_at`

func scanInbound(row interface{ Scan(...any) error }) (*InboundRecord, error) {
	var r InboundRecord
	var landSrv, landLB sql.NullInt64
	var claimed, enabled int
	err := row.Scan(
		&r.ID, &r.ServerID, &r.Tag, &r.Remark, &r.Protocol, &r.Transport, &r.Security,
		&r.Listen, &r.Port, &r.PortRange, &r.SettingsJSON, &r.StreamJSON, &r.SniffingJSON,
		&r.SelfStealDomain, &r.SelfStealSock, &landSrv, &landLB,
		&r.TrafficMultiplier, &r.RateLimitMbps, &claimed, &enabled, &r.Version, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if landSrv.Valid {
		v := landSrv.Int64
		r.LandingServerID = &v
	}
	if landLB.Valid {
		v := landLB.Int64
		r.LandingBalancerID = &v
	}
	r.IsClaimed = claimed == 1
	r.Enabled = enabled == 1
	return &r, nil
}

func (s *SQLInboundStore) ListInbounds(ctx context.Context, serverID int64) ([]InboundRecord, error) {
	var rows *sql.Rows
	var err error
	if serverID > 0 {
		rows, err = s.db.QueryContext(ctx, `SELECT `+inboundCols+` FROM xray_inbounds WHERE server_id = ? ORDER BY id ASC`, serverID)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT `+inboundCols+` FROM xray_inbounds ORDER BY server_id ASC, id ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]InboundRecord, 0)
	for rows.Next() {
		r, err := scanInbound(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *SQLInboundStore) GetInbound(ctx context.Context, id int64) (*InboundRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+inboundCols+` FROM xray_inbounds WHERE id = ?`, id)
	r, err := scanInbound(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInboundNotFound
	}
	return r, err
}

func nullInt64(p *int64) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *p, Valid: true}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *SQLInboundStore) CreateInbound(ctx context.Context, rec *InboundRecord) error {
	now := time.Now().UTC()
	if rec.TrafficMultiplier == 0 {
		rec.TrafficMultiplier = 1.0
	}
	if rec.Version <= 0 {
		rec.Version = 1
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO xray_inbounds (
		server_id, tag, remark, protocol, transport, security, listen, port, port_range,
		settings_json, stream_json, sniffing_json, self_steal_domain, self_steal_sock,
		landing_server_id, landing_balancer_id, traffic_multiplier, rate_limit_mbps, is_claimed, enabled, version, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ServerID, rec.Tag, rec.Remark, rec.Protocol, rec.Transport, rec.Security, rec.Listen, rec.Port, rec.PortRange,
		defaultStr(rec.SettingsJSON, "{}"), defaultStr(rec.StreamJSON, "{}"), defaultStr(rec.SniffingJSON, "{}"),
		rec.SelfStealDomain, rec.SelfStealSock, nullInt64(rec.LandingServerID), nullInt64(rec.LandingBalancerID),
		rec.TrafficMultiplier, rec.RateLimitMbps, boolInt(rec.IsClaimed), boolInt(rec.Enabled), rec.Version, now, now,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return fmt.Errorf("%w: %s", ErrInboundTagConflict, rec.Tag)
		}
		return err
	}
	rec.ID, _ = res.LastInsertId()
	rec.CreatedAt = now
	rec.UpdatedAt = now
	return nil
}

func (s *SQLInboundStore) UpdateInbound(ctx context.Context, rec *InboundRecord) error {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `UPDATE xray_inbounds SET
		tag = ?, remark = ?, protocol = ?, transport = ?, security = ?, listen = ?, port = ?, port_range = ?,
		settings_json = ?, stream_json = ?, sniffing_json = ?, self_steal_domain = ?, self_steal_sock = ?,
		landing_server_id = ?, landing_balancer_id = ?, traffic_multiplier = ?, rate_limit_mbps = ?, enabled = ?,
		version = version + 1, updated_at = ?
		WHERE id = ?`,
		rec.Tag, rec.Remark, rec.Protocol, rec.Transport, rec.Security, rec.Listen, rec.Port, rec.PortRange,
		defaultStr(rec.SettingsJSON, "{}"), defaultStr(rec.StreamJSON, "{}"), defaultStr(rec.SniffingJSON, "{}"),
		rec.SelfStealDomain, rec.SelfStealSock, nullInt64(rec.LandingServerID), nullInt64(rec.LandingBalancerID),
		rec.TrafficMultiplier, rec.RateLimitMbps, boolInt(rec.Enabled), now, rec.ID,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return fmt.Errorf("%w: %s", ErrInboundTagConflict, rec.Tag)
		}
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrInboundNotFound
	}
	rec.UpdatedAt = now
	return nil
}

func (s *SQLInboundStore) DeleteInbound(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM xray_inbounds WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrInboundNotFound
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM wireguard_peer_allocations WHERE inbound_id = ?`, id)
	return nil
}

func scanLB(row interface{ Scan(...any) error }) (*LoadBalancerRecord, error) {
	var r LoadBalancerRecord
	var selRaw string
	var enabled int
	if err := row.Scan(&r.ID, &r.Tag, &r.Name, &r.Strategy, &selRaw, &r.FallbackTag, &r.ProbeURL, &r.ProbeInterval, &enabled, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(selRaw), &r.Selector); err != nil {
		r.Selector = []string{}
	}
	r.Enabled = enabled == 1
	return &r, nil
}

func (s *SQLInboundStore) ListLoadBalancers(ctx context.Context) ([]LoadBalancerRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, tag, name, strategy, selector_json, fallback_tag, probe_url, probe_interval, enabled, created_at, updated_at FROM load_balancers ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LoadBalancerRecord, 0)
	for rows.Next() {
		r, err := scanLB(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *SQLInboundStore) GetLoadBalancer(ctx context.Context, id int64) (*LoadBalancerRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, tag, name, strategy, selector_json, fallback_tag, probe_url, probe_interval, enabled, created_at, updated_at FROM load_balancers WHERE id = ?`, id)
	r, err := scanLB(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrLoadBalancerNotFound
	}
	return r, err
}

func (s *SQLInboundStore) CreateLoadBalancer(ctx context.Context, lb *LoadBalancerRecord) error {
	now := time.Now().UTC()
	if lb.Strategy == "" {
		lb.Strategy = "roundRobin"
	}
	if lb.ProbeInterval == "" {
		lb.ProbeInterval = "1m"
	}
	selJSON, _ := json.Marshal(lb.Selector)
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO load_balancers (tag, name, strategy, selector_json, fallback_tag, probe_url, probe_interval, enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		lb.Tag, lb.Name, lb.Strategy, string(selJSON), lb.FallbackTag, lb.ProbeURL, lb.ProbeInterval, boolInt(lb.Enabled), now, now,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return fmt.Errorf("%w: %s", ErrLoadBalancerTagConflict, lb.Tag)
		}
		return err
	}
	lb.ID, _ = res.LastInsertId()
	lb.CreatedAt = now
	lb.UpdatedAt = now
	return nil
}

func (s *SQLInboundStore) UpdateLoadBalancer(ctx context.Context, lb *LoadBalancerRecord) error {
	now := time.Now().UTC()
	selJSON, _ := json.Marshal(lb.Selector)
	res, err := s.db.ExecContext(ctx,
		`UPDATE load_balancers SET tag = ?, name = ?, strategy = ?, selector_json = ?, fallback_tag = ?, probe_url = ?, probe_interval = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		lb.Tag, lb.Name, lb.Strategy, string(selJSON), lb.FallbackTag, lb.ProbeURL, lb.ProbeInterval, boolInt(lb.Enabled), now, lb.ID,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return fmt.Errorf("%w: %s", ErrLoadBalancerTagConflict, lb.Tag)
		}
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrLoadBalancerNotFound
	}
	lb.UpdatedAt = now
	return nil
}

func (s *SQLInboundStore) DeleteLoadBalancer(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM load_balancers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrLoadBalancerNotFound
	}
	return nil
}

// SQLUserExitStore implements UserExitStore with AES-GCM encrypted target configs.
type SQLUserExitStore struct {
	db  *sql.DB
	enc agenthub.Encryptor
}

func NewSQLUserExitStore(db *sql.DB, enc agenthub.Encryptor) *SQLUserExitStore {
	return &SQLUserExitStore{db: db, enc: enc}
}

func (s *SQLUserExitStore) DecryptTargetConfig(enc string) (string, error) {
	if enc == "" {
		return "", nil
	}
	return s.enc.Decrypt(enc)
}

func scanUserExit(row interface{ Scan(...any) error }) (*UserExitRecord, error) {
	var r UserExitRecord
	var pkgID, srvID, targetSrv, targetLB sql.NullInt64
	var silent, enabled int
	err := row.Scan(
		&r.ID, &r.Username, &pkgID, &r.Name, &srvID, &r.ExitType, &r.TargetConfigEnc,
		&targetSrv, &targetLB, &r.OutboundTag, &silent, &enabled, &r.Remark, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if pkgID.Valid {
		v := pkgID.Int64
		r.UserPackageID = &v
	}
	if srvID.Valid {
		v := srvID.Int64
		r.ServerID = &v
	}
	if targetSrv.Valid {
		v := targetSrv.Int64
		r.TargetServerID = &v
	}
	if targetLB.Valid {
		v := targetLB.Int64
		r.TargetBalancerID = &v
	}
	r.SilentBind = silent == 1
	r.Enabled = enabled == 1
	return &r, nil
}

const userExitCols = `id, username, user_package_id, name, server_id, exit_type, target_config_enc,
	target_server_id, target_balancer_id, outbound_tag, silent_bind, enabled, remark, created_at, updated_at`

func (s *SQLUserExitStore) ListUserExits(ctx context.Context, username string) ([]UserExitRecord, error) {
	var rows *sql.Rows
	var err error
	if username != "" {
		rows, err = s.db.QueryContext(ctx, `SELECT `+userExitCols+` FROM user_exits WHERE username = ? ORDER BY id ASC`, username)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT `+userExitCols+` FROM user_exits ORDER BY id ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserExitRecord, 0)
	for rows.Next() {
		r, err := scanUserExit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *SQLUserExitStore) GetUserExit(ctx context.Context, id int64) (*UserExitRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+userExitCols+` FROM user_exits WHERE id = ?`, id)
	r, err := scanUserExit(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserExitNotFound
	}
	return r, err
}

func (s *SQLUserExitStore) CreateUserExit(ctx context.Context, rec *UserExitRecord, targetConfigPlainJSON string) error {
	now := time.Now().UTC()
	encCfg, err := s.enc.Encrypt(targetConfigPlainJSON)
	if err != nil {
		return err
	}
	rec.TargetConfigEnc = encCfg
	res, err := s.db.ExecContext(ctx, `INSERT INTO user_exits (
		username, user_package_id, name, server_id, exit_type, target_config_enc,
		target_server_id, target_balancer_id, outbound_tag, silent_bind, enabled, remark, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Username, nullInt64(rec.UserPackageID), rec.Name, nullInt64(rec.ServerID), rec.ExitType, rec.TargetConfigEnc,
		nullInt64(rec.TargetServerID), nullInt64(rec.TargetBalancerID), rec.OutboundTag, boolInt(rec.SilentBind), boolInt(rec.Enabled), rec.Remark, now, now,
	)
	if err != nil {
		return err
	}
	rec.ID, _ = res.LastInsertId()
	rec.CreatedAt = now
	rec.UpdatedAt = now
	return nil
}

func (s *SQLUserExitStore) UpdateUserExit(ctx context.Context, rec *UserExitRecord, targetConfigPlainJSON *string) error {
	now := time.Now().UTC()
	if targetConfigPlainJSON != nil {
		encCfg, err := s.enc.Encrypt(*targetConfigPlainJSON)
		if err != nil {
			return err
		}
		rec.TargetConfigEnc = encCfg
	}
	res, err := s.db.ExecContext(ctx, `UPDATE user_exits SET
		user_package_id = ?, name = ?, server_id = ?, exit_type = ?, target_config_enc = ?,
		target_server_id = ?, target_balancer_id = ?, outbound_tag = ?, silent_bind = ?, enabled = ?, remark = ?, updated_at = ?
		WHERE id = ?`,
		nullInt64(rec.UserPackageID), rec.Name, nullInt64(rec.ServerID), rec.ExitType, rec.TargetConfigEnc,
		nullInt64(rec.TargetServerID), nullInt64(rec.TargetBalancerID), rec.OutboundTag, boolInt(rec.SilentBind), boolInt(rec.Enabled), rec.Remark, now, rec.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrUserExitNotFound
	}
	rec.UpdatedAt = now
	return nil
}

func (s *SQLUserExitStore) DeleteUserExit(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM user_exits WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrUserExitNotFound
	}
	return nil
}

// RoutingCompileInput supplies all data required to compile server Xray outbounds, balancers, and rules.
type RoutingCompileInput struct {
	ServerID             int64
	Inbounds             []InboundRecord
	LoadBalancers        []LoadBalancerRecord
	UserExits            []UserExitRecord
	LandingTags          map[int64]string    // landing server_id -> outbound tag on this relay
	UserEmails           map[string][]string // username -> credential_email list
	UserPackageEmails    map[int64][]string  // user_package_id -> runtime emails compiled on this server
	CompositeByBaseEmail map[string][]string // base credential_email -> runtime composite emails on this server
	DecryptFunc          func(enc string) (string, error)
}

// CompiledXrayRouting is ready to merge into a server's full Xray JSON config.
type CompiledXrayRouting struct {
	Outbounds        []map[string]any `json:"outbounds"`
	Routing          map[string]any   `json:"routing"`
	Observatory      map[string]any   `json:"observatory,omitempty"`
	BurstObservatory map[string]any   `json:"burstObservatory,omitempty"`
}

// CompileServerRouting builds prioritized outbounds + routing.rules + balancers for one relay server:
// 1. Silent user-exclusive exits (/user-exits, silent_bind=true)
// 2. Per-user routed exits (exit_type server_landing / balancer / proxy)
// 3. Whole-inbound landing rules (landing_server_id / landing_balancer_id)
func CompileServerRouting(in RoutingCompileInput) (*CompiledXrayRouting, error) {
	outbounds := []map[string]any{
		{"tag": "direct", "protocol": "freedom"},
		{"tag": "block", "protocol": "blackhole"},
	}
	lbByID := make(map[int64]LoadBalancerRecord, len(in.LoadBalancers))
	balancers := make([]map[string]any, 0)
	var probeSelectors []string
	var probeURL string
	var probeInterval string

	for _, lb := range in.LoadBalancers {
		if !lb.Enabled {
			continue
		}
		lbByID[lb.ID] = lb
		strategy := lb.Strategy
		if strategy == "" {
			strategy = "roundRobin"
		}
		b := map[string]any{
			"tag":      lb.Tag,
			"selector": lb.Selector,
			"strategy": map[string]any{"type": strategy},
		}
		if lb.FallbackTag != "" {
			b["fallbackTag"] = lb.FallbackTag
		}
		balancers = append(balancers, b)
		if strategy == "leastPing" || strategy == "leastLoad" {
			probeSelectors = append(probeSelectors, lb.Selector...)
			if probeURL == "" && lb.ProbeURL != "" {
				probeURL = lb.ProbeURL
			}
			if probeInterval == "" && lb.ProbeInterval != "" {
				probeInterval = lb.ProbeInterval
			}
		}
	}

	seenOutbounds := map[string]struct{}{"direct": {}, "block": {}}
	silentRules := make([]map[string]any, 0)
	routedUserRules := make([]map[string]any, 0)
	inboundRules := make([]map[string]any, 0)

	// Xray-core-mmwx socks/http inbounds populate inbound.User.Email with the bare account
	// username (credential_email) instead of the composite "tag~~base" runtime email used by
	// other protocols. Emit a companion inboundTag-scoped rule so user-exits apply uniformly
	// without causing cross-inbound collisions.
	bareEmailInboundTags := make([]string, 0)
	for _, inb := range in.Inbounds {
		if !inb.Enabled || inb.ServerID != in.ServerID || strings.TrimSpace(inb.Tag) == "" {
			continue
		}
		p := normalizeProtoKey(inb.Protocol)
		if p == "socks" || p == "http" {
			bareEmailInboundTags = append(bareEmailInboundTags, strings.TrimSpace(inb.Tag))
		}
	}

	for _, ue := range in.UserExits {
		if !ue.Enabled {
			continue
		}
		if ue.ServerID != nil && *ue.ServerID != in.ServerID {
			continue
		}
		emails := resolveUserExitEmails(ue, in)
		if len(emails) == 0 {
			continue
		}
		rule := map[string]any{
			"type": "field",
			"user": emails,
		}
		var targetKey, targetVal string
		switch ue.ExitType {
		case "balancer":
			if ue.TargetBalancerID == nil {
				continue
			}
			lb, ok := lbByID[*ue.TargetBalancerID]
			if !ok {
				continue
			}
			targetKey, targetVal = "balancerTag", lb.Tag
		case "server_landing":
			if ue.TargetServerID == nil {
				continue
			}
			tag, ok := in.LandingTags[*ue.TargetServerID]
			if !ok {
				continue
			}
			targetKey, targetVal = "outboundTag", tag
		default:
			// Custom proxy outbound (socks5, http, wireguard, ss, vless).
			rawCfg := ""
			if ue.TargetConfigEnc != "" && in.DecryptFunc != nil {
				var err error
				rawCfg, err = in.DecryptFunc(ue.TargetConfigEnc)
				if err != nil {
					return nil, fmt.Errorf("decrypt user exit %d: %w", ue.ID, err)
				}
			}
			if _, exists := seenOutbounds[ue.OutboundTag]; !exists {
				ob, err := buildUserExitOutbound(ue.OutboundTag, ue.ExitType, rawCfg)
				if err != nil {
					return nil, fmt.Errorf("build user exit outbound %s: %w", ue.OutboundTag, err)
				}
				outbounds = append(outbounds, ob)
				seenOutbounds[ue.OutboundTag] = struct{}{}
			}
			targetKey, targetVal = "outboundTag", ue.OutboundTag
		}
		rule[targetKey] = targetVal
		var bareRule map[string]any
		if len(bareEmailInboundTags) > 0 {
			seenBase := make(map[string]struct{}, len(emails))
			baseEmails := make([]string, 0, len(emails))
			for _, e := range emails {
				_, base := DecodeRuntimeEmail(e)
				if base == "" {
					continue
				}
				if _, dup := seenBase[base]; dup {
					continue
				}
				seenBase[base] = struct{}{}
				baseEmails = append(baseEmails, base)
			}
			if len(baseEmails) > 0 {
				tagsCopy := append([]string(nil), bareEmailInboundTags...)
				bareRule = map[string]any{
					"type":       "field",
					"inboundTag": tagsCopy,
					"user":       baseEmails,
					targetKey:    targetVal,
				}
			}
		}
		if ue.SilentBind {
			silentRules = append(silentRules, rule)
			if bareRule != nil {
				silentRules = append(silentRules, bareRule)
			}
		} else {
			routedUserRules = append(routedUserRules, rule)
			if bareRule != nil {
				routedUserRules = append(routedUserRules, bareRule)
			}
		}
	}

	for _, inb := range in.Inbounds {
		if !inb.Enabled || inb.ServerID != in.ServerID {
			continue
		}
		if inb.LandingBalancerID != nil {
			if lb, ok := lbByID[*inb.LandingBalancerID]; ok {
				inboundRules = append(inboundRules, map[string]any{
					"type":        "field",
					"inboundTag":  []string{inb.Tag},
					"balancerTag": lb.Tag,
				})
				continue
			}
		}
		if inb.LandingServerID != nil {
			if tag, ok := in.LandingTags[*inb.LandingServerID]; ok {
				inboundRules = append(inboundRules, map[string]any{
					"type":        "field",
					"inboundTag":  []string{inb.Tag},
					"outboundTag": tag,
				})
			}
		}
	}

	rules := make([]map[string]any, 0, len(silentRules)+len(routedUserRules)+len(inboundRules))
	rules = append(rules, silentRules...)
	rules = append(rules, routedUserRules...)
	rules = append(rules, inboundRules...)

	routing := map[string]any{
		"domainStrategy": "AsIs",
		"rules":          rules,
	}
	if len(balancers) > 0 {
		routing["balancers"] = balancers
	}
	res := &CompiledXrayRouting{
		Outbounds: outbounds,
		Routing:   routing,
	}
	if len(probeSelectors) > 0 {
		res.BurstObservatory = map[string]any{
			"subjectSelector": probeSelectors,
			"pingConfig": map[string]any{
				"destination": defaultStr(probeURL, "https://www.gstatic.com/generate_204"),
				"interval":    defaultStr(probeInterval, "1m"),
				"sampling":    3,
				"timeout":     "5s",
			},
		}
	}
	return res, nil
}

func normalizeRuntimeEmails(list []string) []string {
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, raw := range list {
		norm := EncodeRuntimeEmail("", raw)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

func resolveUserExitEmails(ue UserExitRecord, in RoutingCompileInput) []string {
	if ue.CredentialEmail != "" {
		if !IsCompositeRuntimeEmail(ue.CredentialEmail) && len(in.CompositeByBaseEmail[ue.CredentialEmail]) > 0 {
			return normalizeRuntimeEmails(in.CompositeByBaseEmail[ue.CredentialEmail])
		}
		return normalizeRuntimeEmails([]string{ue.CredentialEmail})
	}
	if ue.UserPackageID != nil {
		if in.UserPackageEmails != nil {
			list := in.UserPackageEmails[*ue.UserPackageID]
			if len(list) == 0 {
				return nil
			}
			return normalizeRuntimeEmails(list)
		}
		base := fmt.Sprintf("p%d-%s", *ue.UserPackageID, ue.Username)
		if list := in.CompositeByBaseEmail[base]; len(list) > 0 {
			return normalizeRuntimeEmails(list)
		}
		return normalizeRuntimeEmails([]string{base})
	}
	if list := in.UserEmails[ue.Username]; len(list) > 0 {
		if in.CompositeByBaseEmail == nil {
			return normalizeRuntimeEmails(list)
		}
		seen := make(map[string]struct{}, len(list))
		out := make([]string, 0, len(list))
		add := func(s string) {
			norm := EncodeRuntimeEmail("", s)
			if norm == "" {
				return
			}
			if _, ok := seen[norm]; ok {
				return
			}
			seen[norm] = struct{}{}
			out = append(out, norm)
		}
		for _, e := range list {
			if !IsCompositeRuntimeEmail(e) && len(in.CompositeByBaseEmail[e]) > 0 {
				for _, comp := range in.CompositeByBaseEmail[e] {
					add(comp)
				}
				continue
			}
			add(e)
		}
		return out
	}
	return normalizeRuntimeEmails([]string{ue.Username})
}

func buildUserExitOutbound(tag, exitType, rawJSON string) (map[string]any, error) {
	cfg := map[string]any{}
	if strings.TrimSpace(rawJSON) != "" {
		if err := json.Unmarshal([]byte(rawJSON), &cfg); err != nil {
			return nil, err
		}
	}
	switch exitType {
	case "socks5", "socks":
		srv := map[string]any{
			"address": cfg["host"],
			"port":    cfg["port"],
		}
		if u, _ := cfg["username"].(string); u != "" {
			p, _ := cfg["password"].(string)
			srv["users"] = []map[string]any{{"user": u, "pass": p}}
		}
		return map[string]any{
			"tag":      tag,
			"protocol": "socks",
			"settings": map[string]any{"servers": []map[string]any{srv}},
		}, nil
	case "http":
		srv := map[string]any{
			"address": cfg["host"],
			"port":    cfg["port"],
		}
		if u, _ := cfg["username"].(string); u != "" {
			p, _ := cfg["password"].(string)
			srv["users"] = []map[string]any{{"user": u, "pass": p}}
		}
		return map[string]any{
			"tag":      tag,
			"protocol": "http",
			"settings": map[string]any{"servers": []map[string]any{srv}},
		}, nil
	case "ss":
		return map[string]any{
			"tag":      tag,
			"protocol": "shadowsocks",
			"settings": map[string]any{"servers": []map[string]any{{
				"address":  cfg["host"],
				"port":     cfg["port"],
				"method":   cfg["method"],
				"password": cfg["password"],
			}}},
		}, nil
	case "vless":
		return map[string]any{
			"tag":      tag,
			"protocol": "vless",
			"settings": map[string]any{"vnext": []map[string]any{{
				"address": cfg["host"],
				"port":    cfg["port"],
				"users":   []map[string]any{{"id": cfg["uuid"], "encryption": "none"}},
			}}},
		}, nil
	case "wireguard":
		return map[string]any{
			"tag":      tag,
			"protocol": "wireguard",
			"settings": cfg,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported exit_type %q", exitType)
	}
}

// ParsedUserExitTarget represents normalized target fields parsed from batch text input.
type ParsedUserExitTarget struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Method   string `json:"method,omitempty"`
	UUID     string `json:"uuid,omitempty"`
	RawURI   string `json:"raw_uri,omitempty"`
}

// ParsedUserExitLine represents one line parsed by the /user-exits batch paste parser.
type ParsedUserExitLine struct {
	LineNo      int                  `json:"line_no"`
	Raw         string               `json:"raw"`
	MatchedUser string               `json:"matched_user"`
	Confidence  string               `json:"confidence"` // explicit, exact_remark, prefix_remark, unmatched
	ExitType    string               `json:"exit_type"`
	Target      ParsedUserExitTarget `json:"target"`
	Remark      string               `json:"remark"`
	Error       string               `json:"error,omitempty"`
}

var splitRemarkRe = regexp.MustCompile(`^([^#]+)#(.*)$`)

// ParseUserExitBatch parses multi-line pasted proxy lists and auto-pairs entries with knownUsers.
// Supported forms:
//   - username|socks5://user:pass@ip:port#remark
//   - socks5://user:pass@ip:port#remark
//   - username|ip:port:user:pass#remark
//   - ip:port:user:pass#remark
//   - username ip:port:user:pass remark
func ParseUserExitBatch(raw string, knownUsers []string) []ParsedUserExitLine {
	lines := strings.Split(raw, "\n")
	userMap := make(map[string]string, len(knownUsers))
	for _, u := range knownUsers {
		t := strings.TrimSpace(u)
		if t != "" {
			userMap[strings.ToLower(t)] = t
		}
	}
	results := make([]ParsedUserExitLine, 0, len(lines))
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") && !strings.Contains(trimmed, "://") {
			continue
		}
		res := parseSingleExitLine(i+1, trimmed, userMap, knownUsers)
		results = append(results, res)
	}
	return results
}

func parseSingleExitLine(lineNo int, line string, userMap map[string]string, knownUsers []string) ParsedUserExitLine {
	out := ParsedUserExitLine{LineNo: lineNo, Raw: line, Confidence: "unmatched"}
	explicitUser := ""
	rest := line

	if idx := strings.Index(line, "|"); idx > 0 {
		explicitUser = strings.TrimSpace(line[:idx])
		rest = strings.TrimSpace(line[idx+1:])
	}
	remark := ""
	if m := splitRemarkRe.FindStringSubmatch(rest); len(m) == 3 {
		rest = strings.TrimSpace(m[1])
		remark = strings.TrimSpace(m[2])
		if dec, err := url.QueryUnescape(remark); err == nil {
			remark = dec
		}
	}
	// Support space/tab separated "username ip:port:user:pass remark" when no explicit "|".
	if explicitUser == "" && !strings.Contains(rest, "://") {
		fields := strings.Fields(rest)
		if len(fields) >= 2 && strings.Contains(fields[1], ":") && !strings.Contains(fields[0], ":") {
			explicitUser = fields[0]
			rest = fields[1]
			if len(fields) >= 3 && remark == "" {
				remark = strings.Join(fields[2:], " ")
			}
		}
	}
	out.Remark = remark

	if strings.Contains(rest, "://") {
		u, err := url.Parse(rest)
		if err != nil {
			out.Error = "invalid URI: " + err.Error()
			return out
		}
		scheme := strings.ToLower(u.Scheme)
		switch scheme {
		case "socks5", "socks5h", "socks":
			out.ExitType = "socks5"
		case "http", "https":
			out.ExitType = "http"
		case "ss", "shadowsocks":
			out.ExitType = "ss"
		case "vless":
			out.ExitType = "vless"
		case "wireguard", "wg":
			out.ExitType = "wireguard"
		default:
			out.Error = "unsupported scheme: " + scheme
			return out
		}
		port, err := strconv.Atoi(u.Port())
		if err != nil || port <= 0 || port > 65535 || u.Hostname() == "" {
			out.Error = "invalid host or port in URI"
			return out
		}
		var usr, pw string
		if u.User != nil {
			usr = u.User.Username()
			pw, _ = u.User.Password()
		}
		out.Target = ParsedUserExitTarget{
			Host:     u.Hostname(),
			Port:     port,
			Username: usr,
			Password: pw,
			RawURI:   rest,
		}
		if scheme == "vless" {
			out.Target.UUID = usr
			out.Target.Username = ""
		}
	} else {
		// Expect host:port[:user:pass]
		parts := strings.Split(rest, ":")
		if len(parts) != 2 && len(parts) != 4 {
			out.Error = "expected URI or ip:port:user:pass"
			return out
		}
		host := strings.TrimSpace(parts[0])
		port, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if host == "" || err != nil || port <= 0 || port > 65535 {
			out.Error = "invalid host or port"
			return out
		}
		out.ExitType = "socks5"
		out.Target = ParsedUserExitTarget{Host: host, Port: port}
		if len(parts) == 4 {
			out.Target.Username = parts[2]
			out.Target.Password = parts[3]
		}
	}

	if explicitUser != "" {
		if canonical, ok := userMap[strings.ToLower(explicitUser)]; ok {
			out.MatchedUser = canonical
		} else {
			out.MatchedUser = explicitUser
		}
		out.Confidence = "explicit"
		return out
	}

	// Smart auto-pairing from remark.
	if remark != "" {
		lowerRemark := strings.ToLower(remark)
		if canonical, ok := userMap[lowerRemark]; ok {
			out.MatchedUser = canonical
			out.Confidence = "exact_remark"
			return out
		}
		for _, u := range knownUsers {
			lu := strings.ToLower(u)
			if lu != "" && (strings.HasPrefix(lowerRemark, lu) || strings.Contains(lowerRemark, lu)) {
				out.MatchedUser = u
				out.Confidence = "prefix_remark"
				return out
			}
		}
	}
	return out
}
