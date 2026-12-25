package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	ServerRoleFull        = "full"
	ServerRoleMonitorOnly = "monitor_only"
	ServerRoleLiteLanding = "lite_landing"

	ServerCommModeWS   = "ws"
	ServerCommModeHTTP = "http"
	ServerCommModePull = "pull"

	ServerXrayModeEmbedded = "embedded"
	ServerXrayModeExternal = "external"
	ServerXrayModeDisabled = "disabled"

	ServerStatusOnline    = "online"
	ServerStatusOffline   = "offline"
	ServerStatusUpgrading = "upgrading"
	ServerStatusError     = "error"

	ServerTrafficSourceXray = "xray"
	ServerTrafficSourceNIC  = "nic"

	ServerTrafficDirUp   = "up"
	ServerTrafficDirDown = "down"
	ServerTrafficDirBoth = "both"
	ServerTrafficDirMax  = "max"

	ServerResetNone      = "none"
	ServerResetDaily     = "daily"
	ServerResetWeekly    = "weekly"
	ServerResetMonthly   = "monthly"
	ServerResetQuarterly = "quarterly"
	ServerResetYearly    = "yearly"

	maxBackupMasterURLs = 5
)

var (
	ErrServerGroupNotFound   = errors.New("server group not found")
	ErrServerNotFound        = errors.New("server not found")
	ErrLoadBalancerNotFound  = errors.New("load balancer not found")
	ErrInboundNotFound       = errors.New("xray inbound not found")
	ErrRealityDomainNotFound = errors.New("reality domain not found")
	ErrInvalidServerConfig   = errors.New("invalid server configuration")
)

var (
	allowedServerRoles = map[string]struct{}{
		ServerRoleFull:        {},
		ServerRoleMonitorOnly: {},
		ServerRoleLiteLanding: {},
	}
	allowedServerCommModes = map[string]struct{}{
		ServerCommModeWS:   {},
		ServerCommModeHTTP: {},
		ServerCommModePull: {},
	}
	allowedServerXrayModes = map[string]struct{}{
		ServerXrayModeEmbedded: {},
		ServerXrayModeExternal: {},
		ServerXrayModeDisabled: {},
	}
	allowedServerStatuses = map[string]struct{}{
		ServerStatusOnline:    {},
		ServerStatusOffline:   {},
		ServerStatusUpgrading: {},
		ServerStatusError:     {},
	}
	allowedServerTrafficSources = map[string]struct{}{
		ServerTrafficSourceXray: {},
		ServerTrafficSourceNIC:  {},
	}
	allowedServerTrafficDirs = map[string]struct{}{
		ServerTrafficDirUp:   {},
		ServerTrafficDirDown: {},
		ServerTrafficDirBoth: {},
		ServerTrafficDirMax:  {},
	}
	allowedServerResetCycles = map[string]struct{}{
		ServerResetNone:      {},
		ServerResetDaily:     {},
		ServerResetWeekly:    {},
		ServerResetMonthly:   {},
		ServerResetQuarterly: {},
		ServerResetYearly:    {},
	}
	allowedLBStrategies = map[string]struct{}{
		"random":     {},
		"roundRobin": {},
		"leastPing":  {},
		"leastLoad":  {},
	}
	serverSortColumns = map[string]string{
		"id":             "id",
		"name":           "name",
		"sort_order":     "sort_order",
		"status":         "status",
		"last_seen_at":   "last_seen_at",
		"config_version": "config_version",
		"created_at":     "created_at",
	}
)

// ServerGroup organizes remote servers for UI display and batch policies.
type ServerGroup struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	SortOrder   int       `json:"sort_order"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Server represents a managed Subseek remote node.
// TokenHash stores SHA-256(agent_token); HMACSecret is transparently encrypted at rest.
type Server struct {
	ID                int64      `json:"id"`
	Name              string     `json:"name"`
	Host              string     `json:"host"`
	AgentDomain       string     `json:"agent_domain"`
	BackupMasterURLs  []string   `json:"backup_master_urls"`
	GroupID           *int64     `json:"group_id"`
	Role              string     `json:"role"`
	CommMode          string     `json:"comm_mode"`
	XrayMode          string     `json:"xray_mode"`
	TokenHash         string     `json:"token_hash"`
	TokenPrefix       string     `json:"token_prefix"`
	HMACSecret        string     `json:"-"`
	Status            string     `json:"status"`
	AgentVersion      string     `json:"agent_version"`
	XrayVersion       string     `json:"xray_version"`
	Region            string     `json:"region"`
	TrafficSource     string     `json:"traffic_source"`
	TrafficUnit       int        `json:"traffic_unit"`
	TrafficDirection  string     `json:"traffic_direction"`
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"`
	TrafficUsedUp     int64      `json:"traffic_used_up"`
	TrafficUsedDown   int64      `json:"traffic_used_down"`
	ResetCycle        string     `json:"reset_cycle"`
	ResetDay          int        `json:"reset_day"`
	LastResetAt       *time.Time `json:"last_reset_at"`
	LastSeenAt        *time.Time `json:"last_seen_at"`
	ConfigVersion     int64      `json:"config_version"`
	CapabilitiesJSON       string     `json:"capabilities_json"`
	MetricsJSON            string     `json:"metrics_json"`
	SortOrder              int        `json:"sort_order"`
	Remark                 string     `json:"remark"`
	DDNSEnabled            bool       `json:"ddns_enabled"`
	IPv6Enabled            bool       `json:"ipv6_enabled"`
	SelfStealEnabled       bool       `json:"self_steal_enabled"`
	HideIP                 bool       `json:"hide_ip"`
	ExpiresAt              *time.Time `json:"expires_at"`
	RenewalPrice           float64    `json:"renewal_price"`
	RenewalCurrency        string     `json:"renewal_currency"`
	RenewalCycle           string     `json:"renewal_cycle"`
	TrafficCalibratedBytes int64      `json:"traffic_calibrated_bytes"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
}

// ServerFilter specifies optional parameterized filters and whitelisted sorting for ListServers.
type ServerFilter struct {
	GroupID *int64
	Role    string
	Status  string
	SortBy  string
	SortDir string
}

// ServerHeartbeat carries runtime health and telemetry reported by an agent.
type ServerHeartbeat struct {
	Status           string
	AgentVersion     string
	XrayVersion      string
	CapabilitiesJSON string
	MetricsJSON      string
	SeenAt           time.Time
}

// LoadBalancer defines a globally shared outbound load-balancing rule.
type LoadBalancer struct {
	ID            int64     `json:"id"`
	Tag           string    `json:"tag"`
	Name          string    `json:"name"`
	Strategy      string    `json:"strategy"`
	Selector      []string  `json:"selector"`
	FallbackTag   string    `json:"fallback_tag"`
	ProbeURL      string    `json:"probe_url"`
	ProbeInterval string    `json:"probe_interval"`
	Enabled       bool      `json:"enabled"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// XrayInbound describes a managed or claimed Xray inbound listener on a server.
type XrayInbound struct {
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

// XrayInboundFilter filters managed inbounds.
type XrayInboundFilter struct {
	ServerID    *int64
	Protocol    string
	OnlyEnabled bool
	OnlyClaimed bool
}

// RealityDomain represents a candidate SNI target in the shared REALITY pool.
type RealityDomain struct {
	ID            int64      `json:"id"`
	Domain        string     `json:"domain"`
	RegionHint    string     `json:"region_hint"`
	Category      string     `json:"category"`
	LastLatencyMs int        `json:"last_latency_ms"`
	LastTLSOK     bool       `json:"last_tls_ok"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
	CheckedBySrv  *int64     `json:"checked_by_srv"`
	Enabled       bool       `json:"enabled"`
	CreatedAt     time.Time  `json:"created_at"`
}

// RealityDomainProbeResult carries a single probe outcome for batch updates.
type RealityDomainProbeResult struct {
	Domain    string
	LatencyMs int
	TLSOK     bool
	ServerID  *int64
}

func validateBackupMasterURLs(urls []string) ([]string, error) {
	if len(urls) == 0 {
		return []string{}, nil
	}
	cleaned := make([]string, 0, len(urls))
	seen := make(map[string]struct{}, len(urls))
	for _, raw := range urls {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		parsed, err := url.Parse(trimmed)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return nil, fmt.Errorf("%w: invalid backup master URL %q", ErrInvalidServerConfig, trimmed)
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		cleaned = append(cleaned, trimmed)
	}
	if len(cleaned) > maxBackupMasterURLs {
		return nil, fmt.Errorf("%w: at most %d backup master URLs allowed", ErrInvalidServerConfig, maxBackupMasterURLs)
	}
	return cleaned, nil
}

func normalizeServerDefaults(s *Server) error {
	s.Name = strings.TrimSpace(s.Name)
	s.Host = strings.TrimSpace(s.Host)
	s.AgentDomain = strings.TrimSpace(s.AgentDomain)
	if s.Name == "" || s.Host == "" {
		return fmt.Errorf("%w: name and host are required", ErrInvalidServerConfig)
	}
	backupURLs, err := validateBackupMasterURLs(s.BackupMasterURLs)
	if err != nil {
		return err
	}
	s.BackupMasterURLs = backupURLs

	if s.Role == "" {
		s.Role = ServerRoleFull
	}
	if _, ok := allowedServerRoles[s.Role]; !ok {
		return fmt.Errorf("%w: unsupported role %q", ErrInvalidServerConfig, s.Role)
	}
	if s.CommMode == "" {
		s.CommMode = ServerCommModeWS
	}
	if _, ok := allowedServerCommModes[s.CommMode]; !ok {
		return fmt.Errorf("%w: unsupported comm_mode %q", ErrInvalidServerConfig, s.CommMode)
	}
	if s.XrayMode == "" {
		if s.Role == ServerRoleMonitorOnly {
			s.XrayMode = ServerXrayModeDisabled
		} else {
			s.XrayMode = ServerXrayModeEmbedded
		}
	}
	if _, ok := allowedServerXrayModes[s.XrayMode]; !ok {
		return fmt.Errorf("%w: unsupported xray_mode %q", ErrInvalidServerConfig, s.XrayMode)
	}
	if s.Status == "" {
		s.Status = ServerStatusOffline
	}
	if _, ok := allowedServerStatuses[s.Status]; !ok {
		return fmt.Errorf("%w: unsupported status %q", ErrInvalidServerConfig, s.Status)
	}
	if s.TrafficSource == "" {
		s.TrafficSource = ServerTrafficSourceXray
	}
	if _, ok := allowedServerTrafficSources[s.TrafficSource]; !ok {
		return fmt.Errorf("%w: unsupported traffic_source %q", ErrInvalidServerConfig, s.TrafficSource)
	}
	if s.TrafficUnit == 0 {
		s.TrafficUnit = 1024
	}
	if s.TrafficUnit != 1000 && s.TrafficUnit != 1024 {
		return fmt.Errorf("%w: traffic_unit must be 1000 or 1024", ErrInvalidServerConfig)
	}
	if s.TrafficDirection == "" {
		s.TrafficDirection = ServerTrafficDirBoth
	}
	if _, ok := allowedServerTrafficDirs[s.TrafficDirection]; !ok {
		return fmt.Errorf("%w: unsupported traffic_direction %q", ErrInvalidServerConfig, s.TrafficDirection)
	}
	if s.ResetCycle == "" {
		s.ResetCycle = ServerResetMonthly
	}
	if _, ok := allowedServerResetCycles[s.ResetCycle]; !ok {
		return fmt.Errorf("%w: unsupported reset_cycle %q", ErrInvalidServerConfig, s.ResetCycle)
	}
	if s.ResetDay <= 0 {
		s.ResetDay = 1
	}
	if s.ResetDay > 31 {
		s.ResetDay = 31
	}
	if s.TrafficLimitBytes < 0 {
		s.TrafficLimitBytes = 0
	}
	if s.RenewalPrice < 0 {
		s.RenewalPrice = 0
	}
	s.RenewalCurrency = strings.TrimSpace(s.RenewalCurrency)
	if s.RenewalCurrency == "" {
		s.RenewalCurrency = "CNY"
	}
	s.RenewalCycle = strings.TrimSpace(s.RenewalCycle)
	if s.RenewalCycle == "" {
		s.RenewalCycle = "monthly"
	}
	if s.TrafficCalibratedBytes < 0 {
		s.TrafficCalibratedBytes = 0
	}
	if strings.TrimSpace(s.CapabilitiesJSON) == "" {
		s.CapabilitiesJSON = "{}"
	}
	if strings.TrimSpace(s.MetricsJSON) == "" {
		s.MetricsJSON = "{}"
	}
	return nil
}

// ComputeServerTrafficUsed computes quota usage according to the server's traffic direction rule.
func ComputeServerTrafficUsed(srv Server) int64 {
	switch srv.TrafficDirection {
	case ServerTrafficDirUp:
		return srv.TrafficUsedUp
	case ServerTrafficDirDown:
		return srv.TrafficUsedDown
	case ServerTrafficDirMax:
		if srv.TrafficUsedUp > srv.TrafficUsedDown {
			return srv.TrafficUsedUp
		}
		return srv.TrafficUsedDown
	default:
		return srv.TrafficUsedUp + srv.TrafficUsedDown
	}
}

// CreateServerGroup inserts a new server group.
func (r *TrafficRepository) CreateServerGroup(ctx context.Context, g ServerGroup) (ServerGroup, error) {
	if r == nil || r.db == nil {
		return ServerGroup{}, errors.New("traffic repository not initialized")
	}
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		return ServerGroup{}, errors.New("server group name is required")
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO server_groups (name, description, sort_order)
		VALUES (?, ?, ?)
	`, g.Name, strings.TrimSpace(g.Description), g.SortOrder)
	if err != nil {
		return ServerGroup{}, fmt.Errorf("create server group: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return ServerGroup{}, fmt.Errorf("server group last insert id: %w", err)
	}
	return r.GetServerGroup(ctx, id)
}

// GetServerGroup fetches a server group by ID.
func (r *TrafficRepository) GetServerGroup(ctx context.Context, id int64) (ServerGroup, error) {
	if r == nil || r.db == nil {
		return ServerGroup{}, errors.New("traffic repository not initialized")
	}
	var g ServerGroup
	var createdRaw, updatedRaw string
	err := r.db.QueryRowContext(ctx, `
		SELECT id, name, description, sort_order, created_at, updated_at
		FROM server_groups WHERE id = ?
	`, id).Scan(&g.ID, &g.Name, &g.Description, &g.SortOrder, &createdRaw, &updatedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return ServerGroup{}, ErrServerGroupNotFound
	}
	if err != nil {
		return ServerGroup{}, fmt.Errorf("get server group: %w", err)
	}
	g.CreatedAt, _ = parseSQLiteTime(createdRaw)
	g.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
	return g, nil
}

// ListServerGroups returns all server groups ordered by sort_order then id.
func (r *TrafficRepository) ListServerGroups(ctx context.Context) ([]ServerGroup, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, name, description, sort_order, created_at, updated_at
		FROM server_groups
		ORDER BY sort_order ASC, id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list server groups: %w", err)
	}
	defer rows.Close()

	var out []ServerGroup
	for rows.Next() {
		var g ServerGroup
		var createdRaw, updatedRaw string
		if err := rows.Scan(&g.ID, &g.Name, &g.Description, &g.SortOrder, &createdRaw, &updatedRaw); err != nil {
			return nil, fmt.Errorf("scan server group: %w", err)
		}
		g.CreatedAt, _ = parseSQLiteTime(createdRaw)
		g.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
		out = append(out, g)
	}
	return out, rows.Err()
}

// UpdateServerGroup updates an existing server group.
func (r *TrafficRepository) UpdateServerGroup(ctx context.Context, g ServerGroup) (ServerGroup, error) {
	if r == nil || r.db == nil {
		return ServerGroup{}, errors.New("traffic repository not initialized")
	}
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		return ServerGroup{}, errors.New("server group name is required")
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE server_groups
		SET name = ?, description = ?, sort_order = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, g.Name, strings.TrimSpace(g.Description), g.SortOrder, g.ID)
	if err != nil {
		return ServerGroup{}, fmt.Errorf("update server group: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ServerGroup{}, ErrServerGroupNotFound
	}
	return r.GetServerGroup(ctx, g.ID)
}

// DeleteServerGroup deletes a server group; member servers retain NULL group_id.
func (r *TrafficRepository) DeleteServerGroup(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM server_groups WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete server group: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrServerGroupNotFound
	}
	return nil
}

const serverSelectColumns = `
	id, name, host, agent_domain, backup_master_urls, group_id,
	role, comm_mode, xray_mode, token_hash, token_prefix, hmac_secret_enc,
	status, agent_version, xray_version, region,
	traffic_source, traffic_unit, traffic_direction, traffic_limit_bytes,
	traffic_used_up, traffic_used_down, reset_cycle, reset_day,
	last_reset_at, last_seen_at, config_version,
	capabilities_json, metrics_json, sort_order, remark,
	ddns_enabled, ipv6_enabled, self_steal_enabled, hide_ip,
	expires_at, renewal_price, renewal_currency, renewal_cycle,
	traffic_calibrated_bytes,
	created_at, updated_at
`

func (r *TrafficRepository) scanServer(scanner rowScanner) (Server, error) {
	var (
		srv              Server
		backupJSON       string
		groupID          sql.NullInt64
		hmacEnc          string
		lastResetRaw     sql.NullString
		lastSeenRaw      sql.NullString
		ddnsEnabled      int
		ipv6Enabled      int
		selfStealEnabled int
		hideIP           int
		expiresAtRaw     sql.NullString
		createdRaw       string
		updatedRaw       string
	)
	err := scanner.Scan(
		&srv.ID, &srv.Name, &srv.Host, &srv.AgentDomain, &backupJSON, &groupID,
		&srv.Role, &srv.CommMode, &srv.XrayMode, &srv.TokenHash, &srv.TokenPrefix, &hmacEnc,
		&srv.Status, &srv.AgentVersion, &srv.XrayVersion, &srv.Region,
		&srv.TrafficSource, &srv.TrafficUnit, &srv.TrafficDirection, &srv.TrafficLimitBytes,
		&srv.TrafficUsedUp, &srv.TrafficUsedDown, &srv.ResetCycle, &srv.ResetDay,
		&lastResetRaw, &lastSeenRaw, &srv.ConfigVersion,
		&srv.CapabilitiesJSON, &srv.MetricsJSON, &srv.SortOrder, &srv.Remark,
		&ddnsEnabled, &ipv6Enabled, &selfStealEnabled, &hideIP,
		&expiresAtRaw, &srv.RenewalPrice, &srv.RenewalCurrency, &srv.RenewalCycle,
		&srv.TrafficCalibratedBytes,
		&createdRaw, &updatedRaw,
	)
	if err != nil {
		return Server{}, err
	}
	srv.DDNSEnabled = ddnsEnabled != 0
	srv.IPv6Enabled = ipv6Enabled != 0
	srv.SelfStealEnabled = selfStealEnabled != 0
	srv.HideIP = hideIP != 0
	if expiresAtRaw.Valid {
		srv.ExpiresAt = parseSQLiteTimePtr(expiresAtRaw.String)
	}
	if groupID.Valid {
		v := groupID.Int64
		srv.GroupID = &v
	}
	if strings.TrimSpace(backupJSON) != "" {
		if err := json.Unmarshal([]byte(backupJSON), &srv.BackupMasterURLs); err != nil {
			return Server{}, fmt.Errorf("decode backup_master_urls: %w", err)
		}
	}
	if srv.BackupMasterURLs == nil {
		srv.BackupMasterURLs = []string{}
	}
	if hmacEnc != "" {
		decrypted, err := r.DecryptSecret(hmacEnc)
		if err != nil {
			return Server{}, fmt.Errorf("decrypt server hmac secret: %w", err)
		}
		srv.HMACSecret = decrypted
	}
	if lastResetRaw.Valid {
		srv.LastResetAt = parseSQLiteTimePtr(lastResetRaw.String)
	}
	if lastSeenRaw.Valid {
		srv.LastSeenAt = parseSQLiteTimePtr(lastSeenRaw.String)
	}
	srv.CreatedAt, _ = parseSQLiteTime(createdRaw)
	srv.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
	return srv, nil
}

// CreateServer persists a new server, hashing rawAgentToken (SHA-256) and encrypting HMACSecret (AES-256-GCM).
func (r *TrafficRepository) CreateServer(ctx context.Context, srv Server, rawAgentToken string) (Server, error) {
	if r == nil || r.db == nil {
		return Server{}, errors.New("traffic repository not initialized")
	}
	if strings.TrimSpace(rawAgentToken) == "" {
		return Server{}, fmt.Errorf("%w: agent token is required", ErrInvalidServerConfig)
	}
	if err := normalizeServerDefaults(&srv); err != nil {
		return Server{}, err
	}

	tokenHash, tokenPrefix := HashAgentToken(rawAgentToken)
	hmacEnc, err := r.EncryptSecret(srv.HMACSecret)
	if err != nil {
		return Server{}, fmt.Errorf("encrypt server hmac secret: %w", err)
	}
	backupJSON, err := json.Marshal(srv.BackupMasterURLs)
	if err != nil {
		return Server{}, fmt.Errorf("encode backup_master_urls: %w", err)
	}

	var groupID any
	if srv.GroupID != nil {
		groupID = *srv.GroupID
	}

	res, err := r.db.ExecContext(ctx, `
		INSERT INTO servers (
			name, host, agent_domain, backup_master_urls, group_id,
			role, comm_mode, xray_mode, token_hash, token_prefix, hmac_secret_enc,
			status, agent_version, xray_version, region,
			traffic_source, traffic_unit, traffic_direction, traffic_limit_bytes,
			traffic_used_up, traffic_used_down, reset_cycle, reset_day,
			last_reset_at, last_seen_at, config_version,
			capabilities_json, metrics_json, sort_order, remark,
			ddns_enabled, ipv6_enabled, self_steal_enabled, hide_ip,
			expires_at, renewal_price, renewal_currency, renewal_cycle,
			traffic_calibrated_bytes
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		srv.Name, srv.Host, srv.AgentDomain, string(backupJSON), groupID,
		srv.Role, srv.CommMode, srv.XrayMode, tokenHash, tokenPrefix, hmacEnc,
		srv.Status, srv.AgentVersion, srv.XrayVersion, srv.Region,
		srv.TrafficSource, srv.TrafficUnit, srv.TrafficDirection, srv.TrafficLimitBytes,
		srv.TrafficUsedUp, srv.TrafficUsedDown, srv.ResetCycle, srv.ResetDay,
		formatNullableSQLiteTime(srv.LastResetAt), formatNullableSQLiteTime(srv.LastSeenAt), srv.ConfigVersion,
		srv.CapabilitiesJSON, srv.MetricsJSON, srv.SortOrder, srv.Remark,
		boolToInt(srv.DDNSEnabled), boolToInt(srv.IPv6Enabled), boolToInt(srv.SelfStealEnabled), boolToInt(srv.HideIP),
		formatNullableSQLiteTime(srv.ExpiresAt), srv.RenewalPrice, srv.RenewalCurrency, srv.RenewalCycle,
		srv.TrafficCalibratedBytes,
	)
	if err != nil {
		return Server{}, fmt.Errorf("create server: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Server{}, fmt.Errorf("server last insert id: %w", err)
	}
	return r.GetServer(ctx, id)
}

// GetServer retrieves a server by ID with HMACSecret decrypted.
func (r *TrafficRepository) GetServer(ctx context.Context, id int64) (Server, error) {
	if r == nil || r.db == nil {
		return Server{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+serverSelectColumns+` FROM servers WHERE id = ?`, id)
	srv, err := r.scanServer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrServerNotFound
	}
	if err != nil {
		return Server{}, fmt.Errorf("get server: %w", err)
	}
	return srv, nil
}

// GetServerByTokenHash retrieves a server by its SHA-256 hex token hash.
func (r *TrafficRepository) GetServerByTokenHash(ctx context.Context, tokenHash string) (Server, error) {
	if r == nil || r.db == nil {
		return Server{}, errors.New("traffic repository not initialized")
	}
	normalized := strings.ToLower(strings.TrimSpace(tokenHash))
	row := r.db.QueryRowContext(ctx, `SELECT `+serverSelectColumns+` FROM servers WHERE token_hash = ?`, normalized)
	srv, err := r.scanServer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrServerNotFound
	}
	if err != nil {
		return Server{}, fmt.Errorf("get server by token hash: %w", err)
	}
	return srv, nil
}

// GetServerByToken looks up a server by raw agent token and verifies the hash in constant time.
func (r *TrafficRepository) GetServerByToken(ctx context.Context, rawAgentToken string) (Server, error) {
	hashHex, _ := HashAgentToken(rawAgentToken)
	srv, err := r.GetServerByTokenHash(ctx, hashHex)
	if err != nil {
		return Server{}, err
	}
	if !VerifyAgentTokenHash(rawAgentToken, srv.TokenHash) {
		return Server{}, ErrServerNotFound
	}
	return srv, nil
}

// ListServers lists servers matching filter using parameterized predicates and whitelisted sort columns.
func (r *TrafficRepository) ListServers(ctx context.Context, filter ServerFilter) ([]Server, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	var (
		clauses []string
		args    []any
	)
	if filter.GroupID != nil {
		clauses = append(clauses, "group_id = ?")
		args = append(args, *filter.GroupID)
	}
	if role := strings.TrimSpace(filter.Role); role != "" {
		clauses = append(clauses, "role = ?")
		args = append(args, role)
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, status)
	}

	query := `SELECT ` + serverSelectColumns + ` FROM servers`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	sortCol := "sort_order"
	if mapped, ok := serverSortColumns[strings.ToLower(strings.TrimSpace(filter.SortBy))]; ok {
		sortCol = mapped
	}
	sortDir := "ASC"
	if strings.EqualFold(strings.TrimSpace(filter.SortDir), "desc") {
		sortDir = "DESC"
	}
	query += ` ORDER BY ` + sortCol + ` ` + sortDir + `, id ASC`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list servers: %w", err)
	}
	defer rows.Close()

	var out []Server
	for rows.Next() {
		srv, err := r.scanServer(rows)
		if err != nil {
			return nil, fmt.Errorf("scan server: %w", err)
		}
		out = append(out, srv)
	}
	return out, rows.Err()
}

// UpdateServer updates mutable server configuration fields without rotating the agent token hash.
// If srv.HMACSecret is non-empty it is re-encrypted and updated; otherwise the existing encrypted secret is kept.
// Role / xray_mode transitions settle or re-queue outbox and billing sync state in the same transaction.
func (r *TrafficRepository) UpdateServer(ctx context.Context, srv Server) (Server, error) {
	if r == nil || r.db == nil {
		return Server{}, errors.New("traffic repository not initialized")
	}
	if err := normalizeServerDefaults(&srv); err != nil {
		return Server{}, err
	}
	backupJSON, err := json.Marshal(srv.BackupMasterURLs)
	if err != nil {
		return Server{}, fmt.Errorf("encode backup_master_urls: %w", err)
	}

	var groupID any
	if srv.GroupID != nil {
		groupID = *srv.GroupID
	}

	var (
		q     DBTX = DBTXFromContext(ctx, r.db)
		txCtx      = ctx
		tx    *sql.Tx
		ownTx bool
	)
	if TxFromContext(ctx) == nil {
		tx, err = r.db.BeginTx(ctx, nil)
		if err != nil {
			return Server{}, fmt.Errorf("begin update server tx: %w", err)
		}
		defer tx.Rollback()
		q = tx
		txCtx = WithTx(ctx, tx)
		ownTx = true
	}

	var prevRole, prevXrayMode string
	if err := q.QueryRowContext(txCtx, `SELECT role, xray_mode FROM servers WHERE id = ?`, srv.ID).Scan(&prevRole, &prevXrayMode); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Server{}, ErrServerNotFound
		}
		return Server{}, fmt.Errorf("read server before update: %w", err)
	}

	var res sql.Result
	if srv.HMACSecret != "" {
		hmacEnc, err := r.EncryptSecret(srv.HMACSecret)
		if err != nil {
			return Server{}, fmt.Errorf("encrypt server hmac secret: %w", err)
		}
		res, err = q.ExecContext(txCtx, `
			UPDATE servers SET
				name = ?, host = ?, agent_domain = ?, backup_master_urls = ?, group_id = ?,
				role = ?, comm_mode = ?, xray_mode = ?, hmac_secret_enc = ?,
				status = ?, agent_version = ?, xray_version = ?, region = ?,
				traffic_source = ?, traffic_unit = ?, traffic_direction = ?, traffic_limit_bytes = ?,
				reset_cycle = ?, reset_day = ?, capabilities_json = ?, metrics_json = ?,
				sort_order = ?, remark = ?,
				ddns_enabled = ?, ipv6_enabled = ?, self_steal_enabled = ?, hide_ip = ?,
				expires_at = ?, renewal_price = ?, renewal_currency = ?, renewal_cycle = ?,
				traffic_calibrated_bytes = ?,
				updated_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`,
			srv.Name, srv.Host, srv.AgentDomain, string(backupJSON), groupID,
			srv.Role, srv.CommMode, srv.XrayMode, hmacEnc,
			srv.Status, srv.AgentVersion, srv.XrayVersion, srv.Region,
			srv.TrafficSource, srv.TrafficUnit, srv.TrafficDirection, srv.TrafficLimitBytes,
			srv.ResetCycle, srv.ResetDay, srv.CapabilitiesJSON, srv.MetricsJSON,
			srv.SortOrder, srv.Remark,
			boolToInt(srv.DDNSEnabled), boolToInt(srv.IPv6Enabled), boolToInt(srv.SelfStealEnabled), boolToInt(srv.HideIP),
			formatNullableSQLiteTime(srv.ExpiresAt), srv.RenewalPrice, srv.RenewalCurrency, srv.RenewalCycle,
			srv.TrafficCalibratedBytes, srv.ID,
		)
	} else {
		res, err = q.ExecContext(txCtx, `
			UPDATE servers SET
				name = ?, host = ?, agent_domain = ?, backup_master_urls = ?, group_id = ?,
				role = ?, comm_mode = ?, xray_mode = ?,
				status = ?, agent_version = ?, xray_version = ?, region = ?,
				traffic_source = ?, traffic_unit = ?, traffic_direction = ?, traffic_limit_bytes = ?,
				reset_cycle = ?, reset_day = ?, capabilities_json = ?, metrics_json = ?,
				sort_order = ?, remark = ?,
				ddns_enabled = ?, ipv6_enabled = ?, self_steal_enabled = ?, hide_ip = ?,
				expires_at = ?, renewal_price = ?, renewal_currency = ?, renewal_cycle = ?,
				traffic_calibrated_bytes = ?,
				updated_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`,
			srv.Name, srv.Host, srv.AgentDomain, string(backupJSON), groupID,
			srv.Role, srv.CommMode, srv.XrayMode,
			srv.Status, srv.AgentVersion, srv.XrayVersion, srv.Region,
			srv.TrafficSource, srv.TrafficUnit, srv.TrafficDirection, srv.TrafficLimitBytes,
			srv.ResetCycle, srv.ResetDay, srv.CapabilitiesJSON, srv.MetricsJSON,
			srv.SortOrder, srv.Remark,
			boolToInt(srv.DDNSEnabled), boolToInt(srv.IPv6Enabled), boolToInt(srv.SelfStealEnabled), boolToInt(srv.HideIP),
			formatNullableSQLiteTime(srv.ExpiresAt), srv.RenewalPrice, srv.RenewalCurrency, srv.RenewalCycle,
			srv.TrafficCalibratedBytes, srv.ID,
		)
	}
	if err != nil {
		return Server{}, fmt.Errorf("update server: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return Server{}, ErrServerNotFound
	}
	wasCapable := ServerSupportsXray(prevRole, prevXrayMode)
	nowCapable := ServerSupportsXray(srv.Role, srv.XrayMode)
	reason := ServerXrayTransitionReason(srv.Role, srv.XrayMode, nowCapable)
	if err := TransitionServerXrayStateTx(txCtx, q, srv.ID, false, wasCapable, nowCapable, reason); err != nil {
		return Server{}, fmt.Errorf("transition server %d xray state: %w", srv.ID, err)
	}
	if ownTx {
		if err := tx.Commit(); err != nil {
			return Server{}, fmt.Errorf("commit update server tx: %w", err)
		}
	}
	return r.GetServer(ctx, srv.ID)
}

// RotateServerToken replaces a server's agent token hash/prefix and optionally its encrypted HMAC secret.
func (r *TrafficRepository) RotateServerToken(ctx context.Context, id int64, rawAgentToken, newHMACSecret string) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	if strings.TrimSpace(rawAgentToken) == "" {
		return fmt.Errorf("%w: agent token is required", ErrInvalidServerConfig)
	}
	tokenHash, tokenPrefix := HashAgentToken(rawAgentToken)

	var (
		res sql.Result
		err error
	)
	if newHMACSecret != "" {
		hmacEnc, encErr := r.EncryptSecret(newHMACSecret)
		if encErr != nil {
			return fmt.Errorf("encrypt rotated hmac secret: %w", encErr)
		}
		res, err = r.db.ExecContext(ctx, `
			UPDATE servers
			SET token_hash = ?, token_prefix = ?, hmac_secret_enc = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, tokenHash, tokenPrefix, hmacEnc, id)
	} else {
		res, err = r.db.ExecContext(ctx, `
			UPDATE servers
			SET token_hash = ?, token_prefix = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, tokenHash, tokenPrefix, id)
	}
	if err != nil {
		return fmt.Errorf("rotate server token: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrServerNotFound
	}
	return nil
}

// ServerSupportsXray reports whether a server with the given role and xray_mode
// runs Xray and should receive Xray inbound, credential, and rate-limit syncs.
func ServerSupportsXray(role, xrayMode string) bool {
	r := strings.TrimSpace(role)
	m := strings.TrimSpace(xrayMode)
	return r != ServerRoleMonitorOnly && r != ServerRoleLiteLanding && m != ServerXrayModeDisabled
}

func tableExistsTx(ctx context.Context, q DBTX, name string) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type='table' AND name=? LIMIT 1`, name).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return one == 1, nil
}

// ServerXrayTransitionReason returns the canonical audit reason for a server role / xray_mode change.
func ServerXrayTransitionReason(role, xrayMode string, nowCapable bool) string {
	if nowCapable {
		return "server_xray_enabled"
	}
	if strings.TrimSpace(xrayMode) == ServerXrayModeDisabled {
		return "server_xray_disabled"
	}
	return "server_role_" + strings.TrimSpace(role)
}

// TransitionServerXrayStateTx is the single canonical transactional handler for server delete,
// demote (capable -> non-capable), and promote/re-enable (non-capable -> capable) state transitions.
func TransitionServerXrayStateTx(ctx context.Context, q DBTX, serverID int64, deleted, wasCapable, nowCapable bool, reason string) error {
	return transitionServerXrayStateTx(ctx, q, serverID, deleted, wasCapable, nowCapable, reason, true)
}

// CleanupServerSyncStateTx removes server outbox/snapshot rows (and optionally
// settles billing revocation tasks, sync rows, and user_packages.credentials_synced)
// for a deleted or non-Xray server inside the caller's transaction.
func CleanupServerSyncStateTx(ctx context.Context, q DBTX, serverID int64, deleted bool, reason string, settleBilling bool) error {
	return transitionServerXrayStateTx(ctx, q, serverID, deleted, true, false, reason, settleBilling)
}

func transitionServerXrayStateTx(ctx context.Context, q DBTX, serverID int64, deleted, wasCapable, nowCapable bool, reason string, settleBilling bool) error {
	if q == nil || serverID <= 0 {
		return nil
	}
	now := time.Now().UTC()
	nowStr := formatSQLiteTime(now)
	nowNano := now.UnixNano()
	trimmedReason := strings.TrimSpace(reason)

	// Promotion / Re-Enable (non-Xray -> Xray-capable): mark durable outbox dirty and queue pending upserts.
	if !deleted && !wasCapable && nowCapable {
		hasDirtySync, err := tableExistsTx(ctx, q, "dirty_sync_servers")
		if err != nil {
			return err
		}
		if hasDirtySync {
			for _, kind := range []string{"xray_full", "ratelimit"} {
				if _, err := q.ExecContext(ctx, `
					INSERT INTO dirty_sync_servers (server_id, kind, reason, updated_at)
					VALUES (?, ?, ?, ?)
					ON CONFLICT(server_id, kind) DO UPDATE SET
						reason = excluded.reason,
						updated_at = CASE
							WHEN excluded.updated_at > dirty_sync_servers.updated_at THEN excluded.updated_at
							ELSE dirty_sync_servers.updated_at + 1
						END`,
					serverID, kind, trimmedReason, nowNano); err != nil {
					return err
				}
			}
		}
		if !settleBilling {
			return nil
		}
		hasUPs, err := tableExistsTx(ctx, q, "user_packages")
		if err != nil {
			return err
		}
		hasPkgs, err := tableExistsTx(ctx, q, "packages")
		if err != nil {
			return err
		}
		hasInb, err := tableExistsTx(ctx, q, "xray_inbounds")
		if err != nil {
			return err
		}
		hasSyncs, err := tableExistsTx(ctx, q, "user_package_server_syncs")
		if err != nil {
			return err
		}
		hasPNS, err := tableExistsTx(ctx, q, "package_node_settings")
		if err != nil {
			return err
		}
		if !hasUPs || !hasPkgs || !hasInb || !hasSyncs || !hasPNS {
			return nil
		}
		hasSeq, err := tableExistsTx(ctx, q, "billing_sync_seq")
		if err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, `
			SELECT DISTINCT up.id
			FROM user_packages up
			JOIN packages p ON p.id = up.package_id
			JOIN xray_inbounds xi ON xi.server_id = ?
			LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = xi.id
			WHERE xi.enabled = 1
			  AND p.enabled = 1
			  AND up.status IN ('active', 'degraded')
			  AND (up.expires_at IS NULL OR up.expires_at = '' OR up.expires_at > ?)
			  AND (
			      (CASE WHEN up.traffic_limit_bytes > 0 THEN up.traffic_limit_bytes ELSE p.traffic_limit_bytes END) = 0
			      OR up.traffic_billed < (CASE WHEN up.traffic_limit_bytes > 0 THEN up.traffic_limit_bytes ELSE p.traffic_limit_bytes END)
			  )
			  AND (p.bind_all_nodes = 1 OR pns.id IS NOT NULL)
			  AND (pns.id IS NULL OR pns.enabled = 1)
			ORDER BY up.id ASC`, serverID, nowStr)
		if err != nil {
			return err
		}
		var upIDs []int64
		for rows.Next() {
			var upID int64
			if serr := rows.Scan(&upID); serr != nil {
				_ = rows.Close()
				return serr
			}
			if upID > 0 {
				upIDs = append(upIDs, upID)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()

		for _, upID := range upIDs {
			var createdSeq int64
			if hasSeq {
				if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO billing_sync_seq (id, seq) VALUES (1, 0)`); err != nil {
					return err
				}
				if _, err := q.ExecContext(ctx, `UPDATE billing_sync_seq SET seq = seq + 1 WHERE id = 1`); err != nil {
					return err
				}
				if err := q.QueryRowContext(ctx, `SELECT seq FROM billing_sync_seq WHERE id = 1`).Scan(&createdSeq); err != nil {
					return err
				}
			}
			if _, err := q.ExecContext(ctx, `
				INSERT INTO user_package_server_syncs (
					user_package_id, server_id, action, required_version, created_seq,
					dispatched_op_id, dispatched_version, state, last_error, updated_at
				) VALUES (?, ?, 'upsert', 0, ?, '', 0, 'pending', '', ?)
				ON CONFLICT(user_package_id, server_id) DO UPDATE SET
					action = 'upsert',
					required_version = 0,
					created_seq = excluded.created_seq,
					dispatched_op_id = '',
					dispatched_version = 0,
					state = 'pending',
					last_error = '',
					updated_at = excluded.updated_at`,
				upID, serverID, createdSeq, nowStr); err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, `UPDATE user_packages SET credentials_synced = 0, updated_at = ? WHERE id = ?`, nowStr, upID); err != nil {
				return err
			}
		}
		return nil
	}

	// Only delete or demote (capable -> non-capable) performs terminal cleanup.
	if !deleted && !(wasCapable && !nowCapable) {
		return nil
	}
	if deleted {
		for _, tbl := range []string{"xray_inbounds", "server_compiled_snapshots", "dirty_forward_servers", "dirty_sync_servers"} {
			exists, err := tableExistsTx(ctx, q, tbl)
			if err != nil {
				return err
			}
			if !exists {
				continue
			}
			if _, err := q.ExecContext(ctx, `DELETE FROM `+tbl+` WHERE server_id = ?`, serverID); err != nil {
				return err
			}
		}
	} else {
		hasDirtySync, err := tableExistsTx(ctx, q, "dirty_sync_servers")
		if err != nil {
			return err
		}
		if hasDirtySync {
			if _, err := q.ExecContext(ctx, `DELETE FROM dirty_sync_servers WHERE server_id = ? AND kind IN ('xray_full', 'ratelimit')`, serverID); err != nil {
				return err
			}
		}
	}
	if !settleBilling {
		return nil
	}
	hasRev, err := tableExistsTx(ctx, q, "credential_revocation_tasks")
	if err != nil {
		return err
	}
	hasSyncs, err := tableExistsTx(ctx, q, "user_package_server_syncs")
	if err != nil {
		return err
	}
	if !hasRev && !hasSyncs {
		return nil
	}
	affectedSet := make(map[int64]struct{})
	collectUPIDs := func(query string, args ...any) error {
		rows, qerr := q.QueryContext(ctx, query, args...)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var upID int64
			if serr := rows.Scan(&upID); serr != nil {
				return serr
			}
			if upID > 0 {
				affectedSet[upID] = struct{}{}
			}
		}
		return rows.Err()
	}
	if hasRev {
		if err := collectUPIDs(`SELECT DISTINCT user_package_id FROM credential_revocation_tasks WHERE server_id = ? AND status IN ('pending', 'dispatched', 'failed')`, serverID); err != nil {
			return err
		}
	}
	if hasSyncs {
		if err := collectUPIDs(`SELECT DISTINCT user_package_id FROM user_package_server_syncs WHERE server_id = ?`, serverID); err != nil {
			return err
		}
	}
	if hasRev {
		if deleted {
			if _, err := q.ExecContext(ctx, `DELETE FROM credential_revocation_tasks WHERE server_id = ?`, serverID); err != nil {
				return err
			}
		} else {
			if _, err := q.ExecContext(ctx, `
				UPDATE credential_revocation_tasks
				SET status = 'superseded', last_error = ?, acked_at = ?, updated_at = ?
				WHERE server_id = ? AND status IN ('pending', 'dispatched', 'failed')`,
				trimmedReason, nowStr, nowStr, serverID); err != nil {
				return err
			}
		}
	}
	if hasSyncs {
		if _, err := q.ExecContext(ctx, `DELETE FROM user_package_server_syncs WHERE server_id = ?`, serverID); err != nil {
			return err
		}
	}
	if len(affectedSet) == 0 {
		return nil
	}
	hasUPs, err := tableExistsTx(ctx, q, "user_packages")
	if err != nil {
		return err
	}
	if !hasUPs {
		return nil
	}
	for upID := range affectedSet {
		if hasSyncs {
			var remaining int
			if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_package_server_syncs WHERE user_package_id = ? AND state != 'applied'`, upID).Scan(&remaining); err != nil {
				return err
			}
			if remaining > 0 {
				continue
			}
		}
		var status string
		err := q.QueryRowContext(ctx, `SELECT status FROM user_packages WHERE id = ?`, upID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if hasRev && (status == "expired" || status == "exhausted" || status == "disabled") {
			var pendingRevokes int
			if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM credential_revocation_tasks WHERE user_package_id = ? AND status IN ('pending', 'dispatched', 'failed')`, upID).Scan(&pendingRevokes); err != nil {
				return err
			}
			if pendingRevokes > 0 {
				continue
			}
		}
		if _, err := q.ExecContext(ctx, `UPDATE user_packages SET credentials_synced = 1, updated_at = ? WHERE id = ? AND credentials_synced = 0`, nowStr, upID); err != nil {
			return err
		}
	}
	return nil
}

// DeleteServer removes a server, cascades its inbounds, and settles its outbox and billing sync state.
func (r *TrafficRepository) DeleteServer(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	var (
		q     DBTX = DBTXFromContext(ctx, r.db)
		tx    *sql.Tx
		ownTx bool
		err   error
	)
	if TxFromContext(ctx) == nil {
		tx, err = r.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin delete server tx: %w", err)
		}
		defer tx.Rollback()
		q = tx
		ownTx = true
	}
	res, err := q.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete server: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrServerNotFound
	}
	if err := TransitionServerXrayStateTx(ctx, q, id, true, true, false, "server_deleted"); err != nil {
		return fmt.Errorf("cleanup server %d sync state: %w", id, err)
	}
	if ownTx {
		return tx.Commit()
	}
	return nil
}

// UpdateServerHeartbeat updates online status, versions, capabilities, metrics, and last_seen_at.
func (r *TrafficRepository) UpdateServerHeartbeat(ctx context.Context, id int64, hb ServerHeartbeat) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	status := hb.Status
	if status == "" {
		status = ServerStatusOnline
	}
	if _, ok := allowedServerStatuses[status]; !ok {
		return fmt.Errorf("%w: unsupported status %q", ErrInvalidServerConfig, status)
	}
	seenAt := hb.SeenAt
	if seenAt.IsZero() {
		seenAt = time.Now().UTC()
	}
	metrics := strings.TrimSpace(hb.MetricsJSON)
	if metrics == "" {
		metrics = "{}"
	}
	caps := strings.TrimSpace(hb.CapabilitiesJSON)
	if caps == "" {
		caps = "{}"
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE servers
		SET status = ?,
		    agent_version = CASE WHEN ? != '' THEN ? ELSE agent_version END,
		    xray_version = CASE WHEN ? != '' THEN ? ELSE xray_version END,
		    capabilities_json = CASE WHEN ? != '{}' THEN ? ELSE capabilities_json END,
		    metrics_json = ?,
		    last_seen_at = ?,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, status, hb.AgentVersion, hb.AgentVersion, hb.XrayVersion, hb.XrayVersion, caps, caps, metrics, formatSQLiteTime(seenAt), id)
	if err != nil {
		return fmt.Errorf("update server heartbeat: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrServerNotFound
	}
	return nil
}

// BumpServerConfigVersion monotonically increments config_version and returns the new value.
func (r *TrafficRepository) BumpServerConfigVersion(ctx context.Context, id int64) (int64, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("traffic repository not initialized")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin bump config version tx: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE servers
		SET config_version = config_version + 1, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, id)
	if err != nil {
		return 0, fmt.Errorf("bump server config version: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return 0, ErrServerNotFound
	}

	var version int64
	if err := tx.QueryRowContext(ctx, `SELECT config_version FROM servers WHERE id = ?`, id).Scan(&version); err != nil {
		return 0, fmt.Errorf("read bumped config version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit bump config version: %w", err)
	}
	return version, nil
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func clampedMonthDate(year int, month time.Month, day int) time.Time {
	maxDay := daysInMonth(year, month)
	if day > maxDay {
		day = maxDay
	}
	if day < 1 {
		day = 1
	}
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// nextResetTime returns the first scheduled reset timestamp strictly after anchor.
func nextResetTime(cycle string, resetDay int, anchor time.Time) (time.Time, bool) {
	a := anchor.UTC()
	switch cycle {
	case ServerResetDaily:
		return time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1), true
	case ServerResetWeekly:
		// Map resetDay 1..7 -> Monday..Sunday (time.Weekday: Sun=0..Sat=6).
		target := resetDay
		if target < 1 || target > 7 {
			target = 1
		}
		targetWD := time.Weekday(target % 7)
		diff := (int(targetWD) - int(a.Weekday()) + 7) % 7
		if diff == 0 {
			diff = 7
		}
		return time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, diff), true
	case ServerResetMonthly:
		cand := clampedMonthDate(a.Year(), a.Month(), resetDay)
		if !cand.After(a) {
			nextMonth := time.Date(a.Year(), a.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0)
			cand = clampedMonthDate(nextMonth.Year(), nextMonth.Month(), resetDay)
		}
		return cand, true
	case ServerResetQuarterly:
		qMonth := ((int(a.Month())-1)/3)*3 + 1
		cand := clampedMonthDate(a.Year(), time.Month(qMonth), resetDay)
		if !cand.After(a) {
			nextQ := time.Date(a.Year(), time.Month(qMonth), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 3, 0)
			cand = clampedMonthDate(nextQ.Year(), nextQ.Month(), resetDay)
		}
		return cand, true
	case ServerResetYearly:
		cand := clampedMonthDate(a.Year(), time.January, resetDay)
		if !cand.After(a) {
			cand = clampedMonthDate(a.Year()+1, time.January, resetDay)
		}
		return cand, true
	default:
		return time.Time{}, false
	}
}

func isServerResetDue(resetCycle string, resetDay int, lastReset *time.Time, createdAt, now time.Time) bool {
	if resetCycle == ServerResetNone || resetCycle == "" {
		return false
	}
	anchor := createdAt
	if lastReset != nil && !lastReset.IsZero() {
		anchor = *lastReset
	}
	if anchor.IsZero() {
		return false
	}
	next, ok := nextResetTime(resetCycle, resetDay, anchor)
	if !ok {
		return false
	}
	return !now.UTC().Before(next)
}

// RecordServerTraffic atomically adds traffic deltas, resetting counters first if the cycle rolled over.
func (r *TrafficRepository) RecordServerTraffic(ctx context.Context, id int64, deltaUp, deltaDown int64, now time.Time) (Server, error) {
	if r == nil || r.db == nil {
		return Server{}, errors.New("traffic repository not initialized")
	}
	if deltaUp < 0 {
		deltaUp = 0
	}
	if deltaDown < 0 {
		deltaDown = 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Server{}, fmt.Errorf("begin server traffic tx: %w", err)
	}
	defer tx.Rollback()

	var (
		resetCycle   string
		resetDay     int
		lastResetRaw sql.NullString
		createdRaw   string
	)
	err = tx.QueryRowContext(ctx, `
		SELECT reset_cycle, reset_day, last_reset_at, created_at
		FROM servers WHERE id = ?
	`, id).Scan(&resetCycle, &resetDay, &lastResetRaw, &createdRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrServerNotFound
	}
	if err != nil {
		return Server{}, fmt.Errorf("query server traffic state: %w", err)
	}

	var lastReset *time.Time
	if lastResetRaw.Valid {
		lastReset = parseSQLiteTimePtr(lastResetRaw.String)
	}
	createdAt, _ := parseSQLiteTime(createdRaw)

	if isServerResetDue(resetCycle, resetDay, lastReset, createdAt, now) {
		if _, err := tx.ExecContext(ctx, `
			UPDATE servers
			SET traffic_used_up = ?, traffic_used_down = ?, last_reset_at = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, deltaUp, deltaDown, formatSQLiteTime(now), id); err != nil {
			return Server{}, fmt.Errorf("reset and record server traffic: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE servers
			SET traffic_used_up = traffic_used_up + ?, traffic_used_down = traffic_used_down + ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, deltaUp, deltaDown, id); err != nil {
			return Server{}, fmt.Errorf("record server traffic: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return Server{}, fmt.Errorf("commit server traffic: %w", err)
	}
	return r.GetServer(ctx, id)
}

// ResetDueServerTraffic resets counters for all servers whose traffic cycle boundary has elapsed.
func (r *TrafficRepository) ResetDueServerTraffic(ctx context.Context, now time.Time) (int64, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("traffic repository not initialized")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin reset due server traffic tx: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT id, reset_cycle, reset_day, last_reset_at, created_at
		FROM servers
		WHERE reset_cycle != 'none'
	`)
	if err != nil {
		return 0, fmt.Errorf("list servers for reset: %w", err)
	}

	var dueIDs []int64
	for rows.Next() {
		var (
			id           int64
			resetCycle   string
			resetDay     int
			lastResetRaw sql.NullString
			createdRaw   string
		)
		if err := rows.Scan(&id, &resetCycle, &resetDay, &lastResetRaw, &createdRaw); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan server for reset: %w", err)
		}
		var lastReset *time.Time
		if lastResetRaw.Valid {
			lastReset = parseSQLiteTimePtr(lastResetRaw.String)
		}
		createdAt, _ := parseSQLiteTime(createdRaw)
		if isServerResetDue(resetCycle, resetDay, lastReset, createdAt, now) {
			dueIDs = append(dueIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	nowStr := formatSQLiteTime(now)
	for _, id := range dueIDs {
		if _, err := tx.ExecContext(ctx, `
			UPDATE servers
			SET traffic_used_up = 0, traffic_used_down = 0, last_reset_at = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, nowStr, id); err != nil {
			return 0, fmt.Errorf("reset server %d traffic: %w", id, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit server traffic resets: %w", err)
	}
	return int64(len(dueIDs)), nil
}

// CreateLoadBalancer inserts a new globally shared load balancer.
func (r *TrafficRepository) CreateLoadBalancer(ctx context.Context, lb LoadBalancer) (LoadBalancer, error) {
	if r == nil || r.db == nil {
		return LoadBalancer{}, errors.New("traffic repository not initialized")
	}
	lb.Tag = strings.TrimSpace(lb.Tag)
	lb.Name = strings.TrimSpace(lb.Name)
	if lb.Tag == "" || lb.Name == "" {
		return LoadBalancer{}, errors.New("load balancer tag and name are required")
	}
	if lb.Strategy == "" {
		lb.Strategy = "roundRobin"
	}
	if _, ok := allowedLBStrategies[lb.Strategy]; !ok {
		return LoadBalancer{}, fmt.Errorf("unsupported load balancer strategy %q", lb.Strategy)
	}
	if lb.ProbeInterval == "" {
		lb.ProbeInterval = "1m"
	}
	if lb.Selector == nil {
		lb.Selector = []string{}
	}
	selectorJSON, err := json.Marshal(lb.Selector)
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("encode selector: %w", err)
	}
	enabled := 0
	if lb.Enabled {
		enabled = 1
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO load_balancers (tag, name, strategy, selector_json, fallback_tag, probe_url, probe_interval, enabled)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, lb.Tag, lb.Name, lb.Strategy, string(selectorJSON), lb.FallbackTag, lb.ProbeURL, lb.ProbeInterval, enabled)
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("create load balancer: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("load balancer last insert id: %w", err)
	}
	return r.GetLoadBalancer(ctx, id)
}

func scanLoadBalancer(scanner rowScanner) (LoadBalancer, error) {
	var (
		lb           LoadBalancer
		selectorJSON string
		enabled      int
		createdRaw   string
		updatedRaw   string
	)
	if err := scanner.Scan(&lb.ID, &lb.Tag, &lb.Name, &lb.Strategy, &selectorJSON, &lb.FallbackTag, &lb.ProbeURL, &lb.ProbeInterval, &enabled, &createdRaw, &updatedRaw); err != nil {
		return LoadBalancer{}, err
	}
	if strings.TrimSpace(selectorJSON) != "" {
		_ = json.Unmarshal([]byte(selectorJSON), &lb.Selector)
	}
	if lb.Selector == nil {
		lb.Selector = []string{}
	}
	lb.Enabled = enabled != 0
	lb.CreatedAt, _ = parseSQLiteTime(createdRaw)
	lb.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
	return lb, nil
}

// GetLoadBalancer retrieves a load balancer by ID.
func (r *TrafficRepository) GetLoadBalancer(ctx context.Context, id int64) (LoadBalancer, error) {
	if r == nil || r.db == nil {
		return LoadBalancer{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `
		SELECT id, tag, name, strategy, selector_json, fallback_tag, probe_url, probe_interval, enabled, created_at, updated_at
		FROM load_balancers WHERE id = ?
	`, id)
	lb, err := scanLoadBalancer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return LoadBalancer{}, ErrLoadBalancerNotFound
	}
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("get load balancer: %w", err)
	}
	return lb, nil
}

// GetLoadBalancerByTag retrieves a load balancer by unique tag.
func (r *TrafficRepository) GetLoadBalancerByTag(ctx context.Context, tag string) (LoadBalancer, error) {
	if r == nil || r.db == nil {
		return LoadBalancer{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `
		SELECT id, tag, name, strategy, selector_json, fallback_tag, probe_url, probe_interval, enabled, created_at, updated_at
		FROM load_balancers WHERE tag = ?
	`, strings.TrimSpace(tag))
	lb, err := scanLoadBalancer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return LoadBalancer{}, ErrLoadBalancerNotFound
	}
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("get load balancer by tag: %w", err)
	}
	return lb, nil
}

// ListLoadBalancers lists all load balancers ordered by id.
func (r *TrafficRepository) ListLoadBalancers(ctx context.Context) ([]LoadBalancer, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tag, name, strategy, selector_json, fallback_tag, probe_url, probe_interval, enabled, created_at, updated_at
		FROM load_balancers
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list load balancers: %w", err)
	}
	defer rows.Close()

	var out []LoadBalancer
	for rows.Next() {
		lb, err := scanLoadBalancer(rows)
		if err != nil {
			return nil, fmt.Errorf("scan load balancer: %w", err)
		}
		out = append(out, lb)
	}
	return out, rows.Err()
}

// UpdateLoadBalancer updates an existing load balancer.
func (r *TrafficRepository) UpdateLoadBalancer(ctx context.Context, lb LoadBalancer) (LoadBalancer, error) {
	if r == nil || r.db == nil {
		return LoadBalancer{}, errors.New("traffic repository not initialized")
	}
	lb.Tag = strings.TrimSpace(lb.Tag)
	lb.Name = strings.TrimSpace(lb.Name)
	if lb.Tag == "" || lb.Name == "" {
		return LoadBalancer{}, errors.New("load balancer tag and name are required")
	}
	if _, ok := allowedLBStrategies[lb.Strategy]; !ok {
		return LoadBalancer{}, fmt.Errorf("unsupported load balancer strategy %q", lb.Strategy)
	}
	if lb.Selector == nil {
		lb.Selector = []string{}
	}
	selectorJSON, err := json.Marshal(lb.Selector)
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("encode selector: %w", err)
	}
	enabled := 0
	if lb.Enabled {
		enabled = 1
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE load_balancers
		SET tag = ?, name = ?, strategy = ?, selector_json = ?, fallback_tag = ?,
		    probe_url = ?, probe_interval = ?, enabled = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, lb.Tag, lb.Name, lb.Strategy, string(selectorJSON), lb.FallbackTag, lb.ProbeURL, lb.ProbeInterval, enabled, lb.ID)
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("update load balancer: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return LoadBalancer{}, ErrLoadBalancerNotFound
	}
	return r.GetLoadBalancer(ctx, lb.ID)
}

// DeleteLoadBalancer deletes a load balancer by ID.
func (r *TrafficRepository) DeleteLoadBalancer(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM load_balancers WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete load balancer: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrLoadBalancerNotFound
	}
	return nil
}

const inboundSelectColumns = `
	id, server_id, tag, remark, protocol, transport, security, listen, port, port_range,
	settings_json, stream_json, sniffing_json, self_steal_domain, self_steal_sock,
	landing_server_id, landing_balancer_id, traffic_multiplier, rate_limit_mbps,
	is_claimed, enabled, version, created_at, updated_at
`

func scanXrayInbound(scanner rowScanner) (XrayInbound, error) {
	var (
		inb        XrayInbound
		landSrv    sql.NullInt64
		landLB     sql.NullInt64
		isClaimed  int
		enabled    int
		createdRaw string
		updatedRaw string
	)
	err := scanner.Scan(
		&inb.ID, &inb.ServerID, &inb.Tag, &inb.Remark, &inb.Protocol, &inb.Transport, &inb.Security,
		&inb.Listen, &inb.Port, &inb.PortRange, &inb.SettingsJSON, &inb.StreamJSON, &inb.SniffingJSON,
		&inb.SelfStealDomain, &inb.SelfStealSock, &landSrv, &landLB,
		&inb.TrafficMultiplier, &inb.RateLimitMbps, &isClaimed, &enabled, &inb.Version,
		&createdRaw, &updatedRaw,
	)
	if err != nil {
		return XrayInbound{}, err
	}
	if landSrv.Valid {
		v := landSrv.Int64
		inb.LandingServerID = &v
	}
	if landLB.Valid {
		v := landLB.Int64
		inb.LandingBalancerID = &v
	}
	inb.IsClaimed = isClaimed != 0
	inb.Enabled = enabled != 0
	inb.CreatedAt, _ = parseSQLiteTime(createdRaw)
	inb.UpdatedAt, _ = parseSQLiteTime(updatedRaw)
	return inb, nil
}

func normalizeInboundDefaults(inb *XrayInbound) error {
	inb.Tag = strings.TrimSpace(inb.Tag)
	inb.Protocol = strings.ToLower(strings.TrimSpace(inb.Protocol))
	if inb.ServerID <= 0 || inb.Tag == "" || inb.Protocol == "" {
		return errors.New("inbound server_id, tag, and protocol are required")
	}
	if inb.Transport == "" {
		inb.Transport = "raw"
	}
	if inb.Security == "" {
		inb.Security = "none"
	}
	if inb.Listen == "" {
		inb.Listen = "0.0.0.0"
	}
	if strings.TrimSpace(inb.SettingsJSON) == "" {
		inb.SettingsJSON = "{}"
	}
	if strings.TrimSpace(inb.StreamJSON) == "" {
		inb.StreamJSON = "{}"
	}
	if strings.TrimSpace(inb.SniffingJSON) == "" {
		inb.SniffingJSON = "{}"
	}
	if inb.TrafficMultiplier <= 0 {
		inb.TrafficMultiplier = 1.0
	}
	if inb.RateLimitMbps < 0 {
		inb.RateLimitMbps = 0
	}
	if inb.Version <= 0 {
		inb.Version = 1
	}
	return nil
}

// CreateXrayInbound creates a new Xray inbound on a server.
func (r *TrafficRepository) CreateXrayInbound(ctx context.Context, inb XrayInbound) (XrayInbound, error) {
	if r == nil || r.db == nil {
		return XrayInbound{}, errors.New("traffic repository not initialized")
	}
	if err := normalizeInboundDefaults(&inb); err != nil {
		return XrayInbound{}, err
	}
	var landSrv, landLB any
	if inb.LandingServerID != nil {
		landSrv = *inb.LandingServerID
	}
	if inb.LandingBalancerID != nil {
		landLB = *inb.LandingBalancerID
	}
	isClaimed := 0
	if inb.IsClaimed {
		isClaimed = 1
	}
	enabled := 0
	if inb.Enabled {
		enabled = 1
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO xray_inbounds (
			server_id, tag, remark, protocol, transport, security, listen, port, port_range,
			settings_json, stream_json, sniffing_json, self_steal_domain, self_steal_sock,
			landing_server_id, landing_balancer_id, traffic_multiplier, rate_limit_mbps,
			is_claimed, enabled, version
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		inb.ServerID, inb.Tag, inb.Remark, inb.Protocol, inb.Transport, inb.Security,
		inb.Listen, inb.Port, inb.PortRange, inb.SettingsJSON, inb.StreamJSON, inb.SniffingJSON,
		inb.SelfStealDomain, inb.SelfStealSock, landSrv, landLB,
		inb.TrafficMultiplier, inb.RateLimitMbps, isClaimed, enabled, inb.Version,
	)
	if err != nil {
		return XrayInbound{}, fmt.Errorf("create xray inbound: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return XrayInbound{}, fmt.Errorf("xray inbound last insert id: %w", err)
	}
	return r.GetXrayInbound(ctx, id)
}

// GetXrayInbound retrieves an Xray inbound by ID.
func (r *TrafficRepository) GetXrayInbound(ctx context.Context, id int64) (XrayInbound, error) {
	if r == nil || r.db == nil {
		return XrayInbound{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+inboundSelectColumns+` FROM xray_inbounds WHERE id = ?`, id)
	inb, err := scanXrayInbound(row)
	if errors.Is(err, sql.ErrNoRows) {
		return XrayInbound{}, ErrInboundNotFound
	}
	if err != nil {
		return XrayInbound{}, fmt.Errorf("get xray inbound: %w", err)
	}
	return inb, nil
}

// GetXrayInboundByServerTag retrieves an Xray inbound by (server_id, tag).
func (r *TrafficRepository) GetXrayInboundByServerTag(ctx context.Context, serverID int64, tag string) (XrayInbound, error) {
	if r == nil || r.db == nil {
		return XrayInbound{}, errors.New("traffic repository not initialized")
	}
	row := r.db.QueryRowContext(ctx, `SELECT `+inboundSelectColumns+` FROM xray_inbounds WHERE server_id = ? AND tag = ?`, serverID, strings.TrimSpace(tag))
	inb, err := scanXrayInbound(row)
	if errors.Is(err, sql.ErrNoRows) {
		return XrayInbound{}, ErrInboundNotFound
	}
	if err != nil {
		return XrayInbound{}, fmt.Errorf("get xray inbound by server tag: %w", err)
	}
	return inb, nil
}

// ListXrayInbounds lists inbounds matching filter.
func (r *TrafficRepository) ListXrayInbounds(ctx context.Context, filter XrayInboundFilter) ([]XrayInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	var (
		clauses []string
		args    []any
	)
	if filter.ServerID != nil {
		clauses = append(clauses, "server_id = ?")
		args = append(args, *filter.ServerID)
	}
	if proto := strings.ToLower(strings.TrimSpace(filter.Protocol)); proto != "" {
		clauses = append(clauses, "protocol = ?")
		args = append(args, proto)
	}
	if filter.OnlyEnabled {
		clauses = append(clauses, "enabled = 1")
	}
	if filter.OnlyClaimed {
		clauses = append(clauses, "is_claimed = 1")
	}
	query := `SELECT ` + inboundSelectColumns + ` FROM xray_inbounds`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY server_id ASC, port ASC, id ASC`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list xray inbounds: %w", err)
	}
	defer rows.Close()

	var out []XrayInbound
	for rows.Next() {
		inb, err := scanXrayInbound(rows)
		if err != nil {
			return nil, fmt.Errorf("scan xray inbound: %w", err)
		}
		out = append(out, inb)
	}
	return out, rows.Err()
}

// UpdateXrayInbound updates an inbound and increments its version counter.
func (r *TrafficRepository) UpdateXrayInbound(ctx context.Context, inb XrayInbound) (XrayInbound, error) {
	if r == nil || r.db == nil {
		return XrayInbound{}, errors.New("traffic repository not initialized")
	}
	if err := normalizeInboundDefaults(&inb); err != nil {
		return XrayInbound{}, err
	}
	var landSrv, landLB any
	if inb.LandingServerID != nil {
		landSrv = *inb.LandingServerID
	}
	if inb.LandingBalancerID != nil {
		landLB = *inb.LandingBalancerID
	}
	isClaimed := 0
	if inb.IsClaimed {
		isClaimed = 1
	}
	enabled := 0
	if inb.Enabled {
		enabled = 1
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE xray_inbounds SET
			tag = ?, remark = ?, protocol = ?, transport = ?, security = ?,
			listen = ?, port = ?, port_range = ?,
			settings_json = ?, stream_json = ?, sniffing_json = ?,
			self_steal_domain = ?, self_steal_sock = ?,
			landing_server_id = ?, landing_balancer_id = ?,
			traffic_multiplier = ?, rate_limit_mbps = ?,
			is_claimed = ?, enabled = ?,
			version = version + 1, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`,
		inb.Tag, inb.Remark, inb.Protocol, inb.Transport, inb.Security,
		inb.Listen, inb.Port, inb.PortRange,
		inb.SettingsJSON, inb.StreamJSON, inb.SniffingJSON,
		inb.SelfStealDomain, inb.SelfStealSock,
		landSrv, landLB,
		inb.TrafficMultiplier, inb.RateLimitMbps,
		isClaimed, enabled, inb.ID,
	)
	if err != nil {
		return XrayInbound{}, fmt.Errorf("update xray inbound: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return XrayInbound{}, ErrInboundNotFound
	}
	return r.GetXrayInbound(ctx, inb.ID)
}

// DeleteXrayInbound deletes an Xray inbound by ID.
func (r *TrafficRepository) DeleteXrayInbound(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM xray_inbounds WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete xray inbound: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrInboundNotFound
	}
	return nil
}

// UpsertRealityDomain inserts or updates a domain entry in the shared REALITY pool.
func (r *TrafficRepository) UpsertRealityDomain(ctx context.Context, d RealityDomain) (RealityDomain, error) {
	if r == nil || r.db == nil {
		return RealityDomain{}, errors.New("traffic repository not initialized")
	}
	d.Domain = strings.ToLower(strings.TrimSpace(d.Domain))
	if d.Domain == "" {
		return RealityDomain{}, errors.New("reality domain is required")
	}
	if d.Category == "" {
		d.Category = "general"
	}
	enabled := 0
	if d.Enabled {
		enabled = 1
	}
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO reality_domains (domain, region_hint, category, enabled)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(domain) DO UPDATE SET
			region_hint = excluded.region_hint,
			category = excluded.category,
			enabled = excluded.enabled
	`, d.Domain, strings.TrimSpace(d.RegionHint), strings.TrimSpace(d.Category), enabled); err != nil {
		return RealityDomain{}, fmt.Errorf("upsert reality domain: %w", err)
	}
	row := r.db.QueryRowContext(ctx, `
		SELECT id, domain, region_hint, category, last_latency_ms, last_tls_ok, last_checked_at, checked_by_srv, enabled, created_at
		FROM reality_domains WHERE domain = ?
	`, d.Domain)
	return scanRealityDomain(row)
}

func scanRealityDomain(scanner rowScanner) (RealityDomain, error) {
	var (
		d          RealityDomain
		tlsOK      int
		checkedRaw sql.NullString
		checkedSrv sql.NullInt64
		enabled    int
		createdRaw string
	)
	if err := scanner.Scan(&d.ID, &d.Domain, &d.RegionHint, &d.Category, &d.LastLatencyMs, &tlsOK, &checkedRaw, &checkedSrv, &enabled, &createdRaw); err != nil {
		return RealityDomain{}, err
	}
	d.LastTLSOK = tlsOK != 0
	if checkedRaw.Valid {
		d.LastCheckedAt = parseSQLiteTimePtr(checkedRaw.String)
	}
	if checkedSrv.Valid {
		v := checkedSrv.Int64
		d.CheckedBySrv = &v
	}
	d.Enabled = enabled != 0
	d.CreatedAt, _ = parseSQLiteTime(createdRaw)
	return d, nil
}

// ListRealityDomains returns candidate REALITY domains ordered by TLS health and lowest latency.
func (r *TrafficRepository) ListRealityDomains(ctx context.Context, onlyEnabled, onlyTLSOK bool, limit int) ([]RealityDomain, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("traffic repository not initialized")
	}
	var clauses []string
	if onlyEnabled {
		clauses = append(clauses, "enabled = 1")
	}
	if onlyTLSOK {
		clauses = append(clauses, "last_tls_ok = 1")
	}
	query := `
		SELECT id, domain, region_hint, category, last_latency_ms, last_tls_ok, last_checked_at, checked_by_srv, enabled, created_at
		FROM reality_domains
	`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY last_tls_ok DESC, CASE WHEN last_latency_ms < 0 THEN 1 ELSE 0 END ASC, last_latency_ms ASC, domain ASC`
	var args []any
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list reality domains: %w", err)
	}
	defer rows.Close()

	var out []RealityDomain
	for rows.Next() {
		d, err := scanRealityDomain(rows)
		if err != nil {
			return nil, fmt.Errorf("scan reality domain: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// BatchUpdateRealityDomainProbes atomically updates probe latency and TLS status for multiple domains.
func (r *TrafficRepository) BatchUpdateRealityDomainProbes(ctx context.Context, results []RealityDomainProbeResult, checkedAt time.Time) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	if len(results) == 0 {
		return nil
	}
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}
	checkedStr := formatSQLiteTime(checkedAt)

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reality probe update tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		UPDATE reality_domains
		SET last_latency_ms = ?, last_tls_ok = ?, last_checked_at = ?, checked_by_srv = ?
		WHERE domain = ?
	`)
	if err != nil {
		return fmt.Errorf("prepare reality probe update: %w", err)
	}
	defer stmt.Close()

	for _, res := range results {
		domain := strings.ToLower(strings.TrimSpace(res.Domain))
		if domain == "" {
			continue
		}
		tlsOK := 0
		if res.TLSOK {
			tlsOK = 1
		}
		var srvID any
		if res.ServerID != nil {
			srvID = *res.ServerID
		}
		if _, err := stmt.ExecContext(ctx, res.LatencyMs, tlsOK, checkedStr, srvID, domain); err != nil {
			return fmt.Errorf("update reality domain probe %s: %w", domain, err)
		}
	}

	return tx.Commit()
}

// DeleteRealityDomain deletes a domain from the shared REALITY pool.
func (r *TrafficRepository) DeleteRealityDomain(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("traffic repository not initialized")
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM reality_domains WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete reality domain: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrRealityDomainNotFound
	}
	return nil
}
