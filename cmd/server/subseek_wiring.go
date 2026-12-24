package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AoiTrace/subseek/internal/acme"
	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/handler"
	"github.com/AoiTrace/subseek/internal/ledger"
	"github.com/AoiTrace/subseek/internal/logger"
	"github.com/AoiTrace/subseek/internal/mcp"
	"github.com/AoiTrace/subseek/internal/nodesync"
	"github.com/AoiTrace/subseek/internal/ratelimit"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

// SubseekRuntime holds all wired Subseek control-plane services and background loops.
type SubseekRuntime struct {
	Hub           *agenthub.Hub
	ServerStore   *agenthub.SQLServerStore
	InboundStore  *xraywizard.SQLInboundStore
	UserExitStore *xraywizard.SQLUserExitStore
	NodeSyncer    *nodesync.Syncer
	RealityPool   *xraywizard.RealityPoolService
	ACMESvc       *acme.Service
	BillingSvc    *billing.Service
	RateLimitSvc  *ratelimit.Service
	LedgerSvc     *ledger.Service
	BillingStore  *billing.SQLStore
	Compiler      *XrayConfigCompiler
	Phase2        *Phase2Runtime

	pkgHook *delegatingRateLimitHook
	cancel  context.CancelFunc
}

func composeXrayEmail(inboundTag, credentialEmail string) string {
	tag := strings.TrimSpace(inboundTag)
	email := strings.TrimSpace(credentialEmail)
	if tag != "" && email != "" && !strings.Contains(email, "::") {
		return tag + "::" + email
	}
	return email
}

func splitXrayEmail(raw string) (inboundTag, baseEmail string) {
	if idx := strings.Index(raw, "::"); idx > 0 {
		return strings.TrimSpace(raw[:idx]), strings.TrimSpace(raw[idx+2:])
	}
	return "", strings.TrimSpace(raw)
}

func buildNodesyncProxyBridge(node billing.SubscriptionNode, info billing.InboundNodeInfo, up billing.UserPackage) (map[string]any, error) {
	transport := strings.TrimSpace(node.Transport)
	if transport == "" {
		transport = strings.TrimSpace(info.Transport)
	}
	security := strings.TrimSpace(node.Security)
	if security == "" {
		security = strings.TrimSpace(info.Security)
	}
	host := strings.TrimSpace(node.ServerHost)
	if host == "" {
		host = strings.TrimSpace(info.ServerHost)
	}
	port := node.Port
	if port <= 0 {
		port = info.Port
	}
	portRange := strings.TrimSpace(node.PortRange)
	if portRange == "" {
		portRange = strings.TrimSpace(info.PortRange)
	}
	flow := ""
	if strings.EqualFold(node.Protocol, "vless") {
		var settings map[string]any
		if strings.TrimSpace(info.SettingsJSON) != "" {
			_ = json.Unmarshal([]byte(info.SettingsJSON), &settings)
		}
		if settings != nil {
			if f, ok := settings["flow"].(string); ok && strings.TrimSpace(f) != "" {
				flow = strings.TrimSpace(f)
			}
		}
		if flow == "" && (strings.EqualFold(transport, "raw") || strings.EqualFold(transport, "tcp") || transport == "") &&
			(strings.EqualFold(security, "reality") || strings.EqualFold(security, "tls")) {
			flow = "xtls-rprx-vision"
		}
	}
	credEmail := nonEmptyStr(node.CredentialEmail, up.CredentialEmail)
	credUUID := nonEmptyStr(node.CredentialUUID, up.CredentialUUID)
	credSecret := nonEmptyStr(node.CredentialSecret, up.CredentialSecret)
	spec := nodesync.InboundProxySpec{
		InboundID:    node.InboundID,
		ServerID:     node.ServerID,
		Tag:          nonEmptyStr(node.InboundTag, info.InboundTag),
		Remark:       info.InboundRemark,
		Name:         nonEmptyStr(node.Name, info.CustomName),
		Host:         host,
		Port:         port,
		PortRange:    portRange,
		Protocol:     nonEmptyStr(node.Protocol, info.Protocol),
		Transport:    transport,
		Security:     security,
		SettingsJSON: info.SettingsJSON,
		StreamJSON:   info.StreamJSON,
		Credential: nodesync.UserCredential{
			Email:    credEmail,
			UUID:     credUUID,
			Password: credSecret,
			PSK:      credSecret,
			Username: credEmail,
			Flow:     flow,
		},
	}
	return nodesync.BuildClashProxy(spec)
}

type delegatingRateLimitHook struct {
	mu       sync.RWMutex
	base     billing.RateLimitHook
	onChange func(ctx context.Context, userPackageID int64)
	onRemove func(ctx context.Context, credentialEmail string, serverIDs []int64)
}

func (d *delegatingRateLimitHook) OnUserPackageChanged(ctx context.Context, userPackageID int64) error {
	var err error
	d.mu.RLock()
	base, fn := d.base, d.onChange
	d.mu.RUnlock()
	if base != nil {
		err = base.OnUserPackageChanged(ctx, userPackageID)
	}
	if fn != nil {
		fn(ctx, userPackageID)
	}
	return err
}

func (d *delegatingRateLimitHook) OnUserPackageRemoved(ctx context.Context, credentialEmail string, serverIDs []int64) error {
	var err error
	d.mu.RLock()
	base, fn := d.base, d.onRemove
	d.mu.RUnlock()
	if base != nil {
		err = base.OnUserPackageRemoved(ctx, credentialEmail, serverIDs)
	}
	if fn != nil {
		fn(ctx, credentialEmail, serverIDs)
	}
	return err
}

// Stop cancels all background schedulers and closes Phase 2 services and AgentHub cleanly.
func (rt *SubseekRuntime) Stop() {
	if rt == nil {
		return
	}
	if rt.Phase2 != nil {
		rt.Phase2.Stop()
	}
	if rt.cancel != nil {
		rt.cancel()
	}
	if rt.Hub != nil {
		rt.Hub.Close()
	}
}

// repoEncryptorAdapter adapts *storage.TrafficRepository AES-256-GCM encryption
// to agenthub.Encryptor so every module shares .subseek.key / SUBSEEK_MASTER_KEY.
type repoEncryptorAdapter struct {
	repo *storage.TrafficRepository
}

func (a repoEncryptorAdapter) Encrypt(plaintext string) (string, error) {
	return a.repo.EncryptSecret(plaintext)
}

func (a repoEncryptorAdapter) Decrypt(ciphertext string) (string, error) {
	return a.repo.DecryptSecret(ciphertext)
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func subseekSSRFOptions() agenthub.SSRFOptions {
	return agenthub.SSRFOptions{
		AllowLoopback: envBool("SUBSEEK_ALLOW_LOOPBACK_AGENT"),
	}
}

func subseekMasterURL() string {
	for _, key := range []string{"SUBSEEK_MASTER_URL", "PUBLIC_URL"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return strings.TrimRight(v, "/")
		}
	}
	return ""
}

// hubRateLimitPusher bridges ratelimit.AgentPusher onto agenthub.Hub.
type hubRateLimitPusher struct {
	hub *agenthub.Hub
}

func (p *hubRateLimitPusher) PushRateLimits(ctx context.Context, serverID int64, payload ratelimit.PushPayload) error {
	users := make([]agenthub.UserRateLimit, 0, len(payload.Users))
	for _, u := range payload.Users {
		users = append(users, agenthub.UserRateLimit{
			Email:          u.Email,
			SpeedLimitBps:  u.SpeedLimitBPS,
			DeviceLimit:    u.DeviceLimit,
			OnlineIPLimit:  u.OnlineIPLimit,
			IPExceedAction: u.IPExceedAction,
			TempUntilUnix:  u.TempUntilUnix,
		})
	}
	_, err := p.hub.PushRateLimits(ctx, serverID, agenthub.RateLimitPushPayload{
		Version:      payload.Version,
		Users:        users,
		RemoveEmails: append([]string(nil), payload.RemoveEmails...),
	})
	return err
}

// hubBillingPusher bridges billing.AgentPusher onto agenthub.Hub using delta syncs.
type hubBillingPusher struct {
	db       *sql.DB
	hub      *agenthub.Hub
	version  atomic.Int64
	compiler *XrayConfigCompiler
}

func newHubBillingPusher(db *sql.DB, hub *agenthub.Hub, compiler *XrayConfigCompiler) *hubBillingPusher {
	p := &hubBillingPusher{db: db, hub: hub, compiler: compiler}
	p.version.Store(time.Now().UTC().UnixMilli())
	return p
}

func (p *hubBillingPusher) nextVersion() int64 {
	return p.version.Add(1)
}

func (p *hubBillingPusher) lookupInboundSettings(ctx context.Context, inboundID int64) string {
	if p.db == nil || inboundID <= 0 {
		return "{}"
	}
	var raw string
	if err := p.db.QueryRowContext(ctx, `SELECT settings_json FROM xray_inbounds WHERE id = ?`, inboundID).Scan(&raw); err != nil {
		return "{}"
	}
	return raw
}

func (p *hubBillingPusher) lookupInboundFlow(ctx context.Context, inboundID int64) string {
	if p.db == nil || inboundID <= 0 {
		return ""
	}
	var streamRaw, transport, security string
	err := p.db.QueryRowContext(ctx, `SELECT stream_json, transport, security FROM xray_inbounds WHERE id = ?`, inboundID).Scan(&streamRaw, &transport, &security)
	if err != nil {
		return ""
	}
	if strings.EqualFold(transport, "raw") || strings.EqualFold(transport, "tcp") {
		if strings.EqualFold(security, "reality") || strings.EqualFold(security, "tls") {
			return "xtls-rprx-vision"
		}
	}
	return ""
}

func buildXrayAccountJSON(protocol, settingsJSON, flow string, cred billing.UserCredential) (json.RawMessage, error) {
	proto := strings.ToLower(strings.TrimSpace(protocol))
	var settings map[string]any
	_ = json.Unmarshal([]byte(settingsJSON), &settings)

	switch proto {
	case "vless":
		acct := map[string]any{
			"id":         cred.CredentialUUID,
			"encryption": "none",
		}
		if flow != "" {
			acct["flow"] = flow
		}
		return json.Marshal(acct)
	case "vmess":
		return json.Marshal(map[string]any{
			"id": cred.CredentialUUID,
		})
	case "trojan", "anytls":
		return json.Marshal(map[string]any{
			"password": cred.CredentialSecret,
		})
	case "shadowsocks":
		method := "aes-256-gcm"
		if settings != nil {
			if m, ok := settings["method"].(string); ok && strings.TrimSpace(m) != "" {
				method = strings.TrimSpace(m)
			}
		}
		return json.Marshal(map[string]any{
			"password": cred.CredentialSecret,
			"method":   method,
		})
	case "snell":
		version := 4
		if settings != nil {
			if v, ok := settings["version"].(float64); ok && v > 0 {
				version = int(v)
			}
		}
		return json.Marshal(map[string]any{
			"psk":     cred.CredentialSecret,
			"version": version,
		})
	case "mieru", "naive", "ssh":
		return json.Marshal(map[string]any{
			"username": cred.CredentialEmail,
			"password": cred.CredentialSecret,
		})
	default:
		return json.Marshal(map[string]any{
			"password": cred.CredentialSecret,
		})
	}
}

func (p *hubBillingPusher) UpsertUserOnServers(ctx context.Context, cred billing.UserCredential, targets []billing.InboundTarget) error {
	byServer := make(map[int64][]agenthub.InboundUserDelta)
	for _, t := range targets {
		if t.ServerID <= 0 || t.InboundTag == "" {
			continue
		}
		settingsJSON := p.lookupInboundSettings(ctx, t.InboundID)
		flow := ""
		if strings.EqualFold(t.Protocol, "vless") {
			flow = p.lookupInboundFlow(ctx, t.InboundID)
		}
		acct, err := buildXrayAccountJSON(t.Protocol, settingsJSON, flow, cred)
		if err != nil {
			return err
		}
		byServer[t.ServerID] = append(byServer[t.ServerID], agenthub.InboundUserDelta{
			InboundTag: t.InboundTag,
			Email:      composeXrayEmail(t.InboundTag, cred.CredentialEmail),
			Protocol:   strings.ToLower(strings.TrimSpace(t.Protocol)),
			Account:    acct,
		})
	}
	var firstErr error
	for srvID, users := range byServer {
		if _, err := p.hub.SyncXrayConfig(ctx, srvID, agenthub.ConfigSyncPayload{
			Mode:    "delta",
			Version: p.nextVersion(),
			Delta: &agenthub.ConfigDelta{
				UpsertUsers: users,
			},
		}); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (p *hubBillingPusher) RemoveUserFromServers(ctx context.Context, credentialEmail string, targets []billing.InboundTarget) error {
	compositeByServer := make(map[int64][]agenthub.RemoveUserDelta)
	legacyByServer := make(map[int64][]agenthub.RemoveUserDelta)
	for _, t := range targets {
		if t.ServerID <= 0 || t.InboundTag == "" {
			continue
		}
		composed := composeXrayEmail(t.InboundTag, credentialEmail)
		compositeByServer[t.ServerID] = append(compositeByServer[t.ServerID], agenthub.RemoveUserDelta{
			InboundTag: t.InboundTag,
			Email:      composed,
		})
		if composed != credentialEmail {
			legacyByServer[t.ServerID] = append(legacyByServer[t.ServerID], agenthub.RemoveUserDelta{
				InboundTag: t.InboundTag,
				Email:      credentialEmail,
			})
		}
	}
	// Send all composite <inboundTag>::<email> removals first so a missing legacy bare
	// email can never short-circuit subseek-agent's RemoveUsers loop and leave another
	// inbound authorized. Legacy bare emails are removed in isolated best-effort calls.
	var firstErr error
	for srvID, removes := range compositeByServer {
		if _, err := p.hub.SyncXrayConfig(ctx, srvID, agenthub.ConfigSyncPayload{
			Mode:    "delta",
			Version: p.nextVersion(),
			Delta: &agenthub.ConfigDelta{
				RemoveUsers: removes,
			},
		}); err != nil {
			// Retry each composite entry individually so one missing inbound/user cannot block others.
			var srvErr error
			for _, single := range removes {
				if _, rerr := p.hub.SyncXrayConfig(ctx, srvID, agenthub.ConfigSyncPayload{
					Mode:    "delta",
					Version: p.nextVersion(),
					Delta: &agenthub.ConfigDelta{
						RemoveUsers: []agenthub.RemoveUserDelta{single},
					},
				}); rerr != nil && srvErr == nil {
					srvErr = rerr
				}
			}
			if srvErr != nil && firstErr == nil {
				firstErr = srvErr
			}
		}
	}
	for srvID, removes := range legacyByServer {
		for _, single := range removes {
			_, _ = p.hub.SyncXrayConfig(ctx, srvID, agenthub.ConfigSyncPayload{
				Mode:    "delta",
				Version: p.nextVersion(),
				Delta: &agenthub.ConfigDelta{
					RemoveUsers: []agenthub.RemoveUserDelta{single},
				},
			})
		}
	}
	return firstErr
}

// legacyMigratorBridge combines SQLLegacyMigrator.Preview with repo.ImportLegacyBaselineDB.
type legacyMigratorBridge struct {
	previewer *handler.SQLLegacyMigrator
	repo      *storage.TrafficRepository
	uploadDir string
}

func (m *legacyMigratorBridge) Preview(ctx context.Context, dbPath string) (*handler.MigrationPreview, error) {
	return m.previewer.Preview(ctx, dbPath)
}

func (m *legacyMigratorBridge) Execute(ctx context.Context, dbPath string, req handler.MigrationExecuteRequest) (*handler.MigrationResult, error) {
	report, err := m.repo.ImportLegacyBaselineDB(ctx, dbPath, storage.LegacyMigrationOptions{
		AllowedDir:      m.uploadDir,
		TargetPackageID: req.TargetPackageID,
	})
	if err != nil {
		return nil, err
	}
	imported := make(map[string]int, len(report.TableCounts)+1)
	total := 0
	for k, v := range report.TableCounts {
		imported[k] = int(v)
		total += int(v)
	}
	if report.UserPackagesCreated > 0 {
		imported["user_packages"] = int(report.UserPackagesCreated)
		total += int(report.UserPackagesCreated)
	}
	var warnings []string
	if len(report.SkippedMissing) > 0 {
		warnings = append(warnings, "skipped missing legacy tables: "+strings.Join(report.SkippedMissing, ", "))
	}
	return &handler.MigrationResult{
		Imported: imported,
		Total:    total,
		Warnings: warnings,
	}, nil
}

type versionState struct {
	hash    string
	version int64
}

// XrayConfigCompiler builds complete Xray JSON configs combining enabled inbounds,
// active bound user_packages credentials, routing/outbounds/balancers, stats, and policy.
type XrayConfigCompiler struct {
	db            *sql.DB
	serverStore   agenthub.ServerStore
	inboundStore  xraywizard.InboundStore
	userExitStore xraywizard.UserExitStore
	enc           agenthub.Encryptor
	hub           *agenthub.Hub
	allowLoopback bool

	mu         sync.Mutex
	versions   map[int64]versionState
	lastSync   map[int64]time.Time
	extraCreds func(ctx context.Context, serverID int64, inboundTag string) ([]activeCredRow, error)
}

func NewXrayConfigCompiler(
	db *sql.DB,
	serverStore agenthub.ServerStore,
	inboundStore xraywizard.InboundStore,
	userExitStore xraywizard.UserExitStore,
	enc agenthub.Encryptor,
	hub *agenthub.Hub,
	allowLoopback bool,
) *XrayConfigCompiler {
	return &XrayConfigCompiler{
		db:            db,
		serverStore:   serverStore,
		inboundStore:  inboundStore,
		userExitStore: userExitStore,
		enc:           enc,
		hub:           hub,
		allowLoopback: allowLoopback,
		versions:      make(map[int64]versionState),
		lastSync:      make(map[int64]time.Time),
	}
}

type activeCredRow struct {
	Username         string
	CredentialEmail  string
	CredentialUUID   string
	CredentialSecret string
}

func (c *XrayConfigCompiler) listActiveCredsForInbound(ctx context.Context, inboundID int64) ([]activeCredRow, error) {
	rows, err := c.db.QueryContext(ctx, `
		SELECT up.username, up.credential_email, up.credential_uuid, up.credential_secret
		FROM user_packages up
		JOIN package_node_settings pns ON pns.package_id = up.package_id
		WHERE pns.inbound_id = ? AND pns.enabled = 1 AND up.status = 'active'
		ORDER BY up.id ASC`, inboundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activeCredRow
	for rows.Next() {
		var row activeCredRow
		if err := rows.Scan(&row.Username, &row.CredentialEmail, &row.CredentialUUID, &row.CredentialSecret); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func buildInboundClientEntry(inboundTag, protocol, settingsJSON, transport, security string, cred activeCredRow) map[string]any {
	proto := strings.ToLower(strings.TrimSpace(protocol))
	var settings map[string]any
	_ = json.Unmarshal([]byte(settingsJSON), &settings)
	xrayEmail := composeXrayEmail(inboundTag, cred.CredentialEmail)

	switch proto {
	case "vless":
		entry := map[string]any{
			"id":    cred.CredentialUUID,
			"email": xrayEmail,
			"level": 0,
		}
		if (strings.EqualFold(transport, "raw") || strings.EqualFold(transport, "tcp")) &&
			(strings.EqualFold(security, "reality") || strings.EqualFold(security, "tls")) {
			entry["flow"] = "xtls-rprx-vision"
		}
		return entry
	case "vmess":
		return map[string]any{
			"id":    cred.CredentialUUID,
			"email": xrayEmail,
			"level": 0,
		}
	case "trojan", "anytls":
		return map[string]any{
			"password": cred.CredentialSecret,
			"email":    xrayEmail,
			"level":    0,
		}
	case "shadowsocks":
		method := "aes-256-gcm"
		if settings != nil {
			if m, ok := settings["method"].(string); ok && strings.TrimSpace(m) != "" {
				method = strings.TrimSpace(m)
			}
		}
		return map[string]any{
			"password": cred.CredentialSecret,
			"method":   method,
			"email":    xrayEmail,
			"level":    0,
		}
	case "snell":
		ver := 4
		if settings != nil {
			if v, ok := settings["version"].(float64); ok && v > 0 {
				ver = int(v)
			}
		}
		return map[string]any{
			"psk":     cred.CredentialSecret,
			"version": ver,
			"email":   xrayEmail,
			"level":   0,
		}
	case "mieru", "naive", "ssh":
		return map[string]any{
			"username": cred.CredentialEmail,
			"password": cred.CredentialSecret,
			"email":    xrayEmail,
			"level":    0,
		}
	default:
		return nil
	}
}

func (c *XrayConfigCompiler) buildServerVersion(ctx context.Context, serverID int64, payload []byte) int64 {
	sum := sha256.Sum256(payload)
	h := hex.EncodeToString(sum[:])

	c.mu.Lock()
	defer c.mu.Unlock()
	prev, ok := c.versions[serverID]
	if ok && prev.hash == h && prev.version > 0 {
		return prev.version
	}
	nextVer := prev.version + 1
	if !ok {
		if srv, err := c.serverStore.GetServerByID(ctx, serverID); err == nil && srv.ConfigVersion >= nextVer {
			nextVer = srv.ConfigVersion + 1
		}
		if nextVer < 1 {
			nextVer = 1
		}
	}
	c.versions[serverID] = versionState{hash: h, version: nextVer}
	return nextVer
}

// BuildFullServerXrayConfig compiles the full runnable Xray JSON config for a server.
func (c *XrayConfigCompiler) BuildFullServerXrayConfig(ctx context.Context, serverID int64) (json.RawMessage, int64, error) {
	allInbounds, err := c.inboundStore.ListInbounds(ctx, serverID)
	if err != nil {
		return nil, 0, err
	}
	lbs, err := c.inboundStore.ListLoadBalancers(ctx)
	if err != nil {
		return nil, 0, err
	}
	allExits, err := c.userExitStore.ListUserExits(ctx, "")
	if err != nil {
		return nil, 0, err
	}
	exits := make([]xraywizard.UserExitRecord, 0, len(allExits))
	for _, ex := range allExits {
		if ex.ServerID == nil || *ex.ServerID == serverID {
			exits = append(exits, ex)
		}
	}

	userEmails := make(map[string][]string)
	inboundsJSON := make([]map[string]any, 0, len(allInbounds))
	enabledInbounds := make([]xraywizard.InboundRecord, 0, len(allInbounds))

	for _, inb := range allInbounds {
		if !inb.Enabled {
			continue
		}
		enabledInbounds = append(enabledInbounds, inb)

		var settings map[string]any
		if strings.TrimSpace(inb.SettingsJSON) != "" {
			_ = json.Unmarshal([]byte(inb.SettingsJSON), &settings)
		}
		if settings == nil {
			settings = make(map[string]any)
		}

		creds, cerr := c.listActiveCredsForInbound(ctx, inb.ID)
		if cerr != nil {
			return nil, 0, cerr
		}
		c.mu.Lock()
		extraCreds := c.extraCreds
		c.mu.Unlock()
		if extraCreds != nil {
			fedCreds, ferr := extraCreds(ctx, serverID, inb.Tag)
			if ferr != nil {
				return nil, 0, fmt.Errorf("load federated inbound creds: %w", ferr)
			}
			if len(fedCreds) > 0 {
				creds = append(creds, fedCreds...)
			}
		}
		clients := make([]map[string]any, 0, len(creds))
		for _, cred := range creds {
			userEmails[cred.Username] = appendUniqueString(userEmails[cred.Username], cred.CredentialEmail)
			userEmails[cred.Username] = appendUniqueString(userEmails[cred.Username], composeXrayEmail(inb.Tag, cred.CredentialEmail))
			if entry := buildInboundClientEntry(inb.Tag, inb.Protocol, inb.SettingsJSON, inb.Transport, inb.Security, cred); entry != nil {
				clients = append(clients, entry)
			}
		}
		if len(clients) > 0 || supportsClientsArray(inb.Protocol) {
			settings["clients"] = clients
		}
		if strings.EqualFold(inb.Protocol, "vless") {
			if _, ok := settings["decryption"]; !ok {
				settings["decryption"] = "none"
			}
		}

		inbObj := map[string]any{
			"tag":      inb.Tag,
			"listen":   defaultListen(inb.Listen),
			"port":     inb.Port,
			"protocol": strings.ToLower(strings.TrimSpace(inb.Protocol)),
			"settings": settings,
		}
		if strings.TrimSpace(inb.StreamJSON) != "" && strings.TrimSpace(inb.StreamJSON) != "{}" {
			var stream map[string]any
			if json.Unmarshal([]byte(inb.StreamJSON), &stream) == nil && len(stream) > 0 {
				inbObj["streamSettings"] = stream
			}
		}
		if strings.TrimSpace(inb.SniffingJSON) != "" && strings.TrimSpace(inb.SniffingJSON) != "{}" {
			var sniff map[string]any
			if json.Unmarshal([]byte(inb.SniffingJSON), &sniff) == nil && len(sniff) > 0 {
				inbObj["sniffing"] = sniff
			}
		}
		inboundsJSON = append(inboundsJSON, inbObj)
	}

	compiled, err := xraywizard.CompileServerRouting(xraywizard.RoutingCompileInput{
		ServerID:      serverID,
		Inbounds:      enabledInbounds,
		LoadBalancers: lbs,
		UserExits:     exits,
		UserEmails:    userEmails,
		DecryptFunc:   c.enc.Decrypt,
	})
	if err != nil {
		return nil, 0, err
	}

	outbounds := compiled.Outbounds
	if c.allowLoopback {
		for _, ob := range outbounds {
			if ob["tag"] == "direct" && ob["protocol"] == "freedom" {
				ob["settings"] = map[string]any{
					"finalRules": []map[string]any{
						{"action": "allow", "ip": []string{"127.0.0.1/32"}},
					},
				}
			}
		}
	}

	doc := map[string]any{
		"log": map[string]any{
			"loglevel": "warning",
		},
		"stats": map[string]any{},
		"policy": map[string]any{
			"levels": map[string]any{
				"0": map[string]any{
					"statsUserUplink":   true,
					"statsUserDownlink": true,
					"statsUserOnline":   true,
				},
			},
			"system": map[string]any{
				"statsInboundUplink":    true,
				"statsInboundDownlink":  true,
				"statsOutboundUplink":   true,
				"statsOutboundDownlink": true,
			},
		},
		"inbounds":  inboundsJSON,
		"outbounds": outbounds,
		"routing":   compiled.Routing,
	}
	if len(compiled.Observatory) > 0 {
		doc["observatory"] = compiled.Observatory
	}
	if len(compiled.BurstObservatory) > 0 {
		doc["burstObservatory"] = compiled.BurstObservatory
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, 0, err
	}
	ver := c.buildServerVersion(ctx, serverID, raw)
	return raw, ver, nil
}

// SyncServerFullConfig compiles and pushes the latest full Xray config to serverID.
func (c *XrayConfigCompiler) SyncServerFullConfig(ctx context.Context, serverID int64) error {
	if c == nil || c.hub == nil || serverID <= 0 {
		return nil
	}
	srv, err := c.serverStore.GetServerByID(ctx, serverID)
	if err != nil {
		return err
	}
	if srv.Role == agenthub.RoleMonitorOnly || srv.XrayMode == agenthub.XrayDisabled {
		return nil
	}
	raw, ver, err := c.BuildFullServerXrayConfig(ctx, serverID)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.lastSync[serverID] = time.Now()
	c.mu.Unlock()
	_, err = c.hub.SyncXrayConfig(ctx, serverID, agenthub.ConfigSyncPayload{
		Mode:       "full",
		Version:    ver,
		FullConfig: raw,
	})
	return err
}

func (c *XrayConfigCompiler) maybeAutoSyncOnHeartbeat(parentCtx context.Context, serverID int64, hb agenthub.HeartbeatPayload) {
	if parentCtx.Err() != nil {
		return
	}
	c.mu.Lock()
	last := c.lastSync[serverID]
	if time.Since(last) < 10*time.Second {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
	defer cancel()
	inbounds, err := c.inboundStore.ListInbounds(ctx, serverID)
	if err != nil {
		return
	}
	hasEnabled := false
	for _, inb := range inbounds {
		if inb.Enabled {
			hasEnabled = true
			break
		}
	}
	if !hasEnabled {
		return
	}
	raw, ver, err := c.BuildFullServerXrayConfig(ctx, serverID)
	if err != nil {
		return
	}
	if hb.XrayRunning && hb.ConfigVersion >= ver {
		return
	}
	c.mu.Lock()
	c.lastSync[serverID] = time.Now()
	c.mu.Unlock()
	if _, err := c.hub.SyncXrayConfig(ctx, serverID, agenthub.ConfigSyncPayload{
		Mode:       "full",
		Version:    ver,
		FullConfig: raw,
	}); err != nil {
		logger.Warn("Subseek 自动下发 Xray 全量配置失败", "server_id", serverID, "error", err)
	}
}

func defaultListen(listen string) string {
	if strings.TrimSpace(listen) == "" {
		return "0.0.0.0"
	}
	return strings.TrimSpace(listen)
}

func supportsClientsArray(protocol string) bool {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "vless", "vmess", "trojan", "shadowsocks", "anytls", "snell", "mieru", "naive", "ssh":
		return true
	default:
		return false
	}
}

func appendUniqueString(list []string, val string) []string {
	for _, item := range list {
		if item == val {
			return list
		}
	}
	return append(list, val)
}

func buildRateLimitSnapshotForServer(ctx context.Context, db *sql.DB, rlSvc *ratelimit.Service, serverID int64) (*agenthub.RateLimitPushPayload, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT DISTINCT up.id, up.credential_email, up.speed_override_mbps, up.device_override, up.online_ip_override,
		       p.speed_limit_mbps, p.device_limit, p.online_ip_limit, p.ip_exceed_action,
		       COALESCE(pns.speed_override_mbps, -1)
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		JOIN package_node_settings pns ON pns.package_id = up.package_id AND pns.enabled = 1
		JOIN xray_inbounds xi ON xi.id = pns.inbound_id AND xi.enabled = 1
		WHERE xi.server_id = ? AND up.status IN ('active','degraded')`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	activeTemp := make(map[int64]ratelimit.ActiveTempLimit)
	if rlSvc != nil {
		for _, tl := range rlSvc.ListActiveTempLimits() {
			activeTemp[tl.UserPackageID] = tl
		}
	}

	users := make([]agenthub.UserRateLimit, 0)
	for rows.Next() {
		var (
			upID                                 int64
			email, ipAction                      string
			speedOverride, pkgSpeed, nodeSpeed   float64
			deviceOverride, ipOverride, pkgDev, pkgIP int
		)
		if err := rows.Scan(&upID, &email, &speedOverride, &deviceOverride, &ipOverride, &pkgSpeed, &pkgDev, &pkgIP, &ipAction, &nodeSpeed); err != nil {
			return nil, err
		}
		var tempPtr *ratelimit.ActiveTempLimit
		if tl, ok := activeTemp[upID]; ok {
			t := tl
			tempPtr = &t
		}
		eff := ratelimit.MergeEffectiveLimit(
			ratelimit.PackageLimitDefaults{
				SpeedLimitMbps: pkgSpeed,
				DeviceLimit:    pkgDev,
				OnlineIPLimit:  pkgIP,
				IPExceedAction: ipAction,
			},
			ratelimit.UserLimitOverride{
				UserPackageID:     upID,
				CredentialEmail:   email,
				Status:            "active",
				SpeedOverrideMbps: speedOverride,
				DeviceOverride:    deviceOverride,
				OnlineIPOverride:  ipOverride,
			},
			nodeSpeed,
			tempPtr,
			time.Now().UTC(),
		)
		users = append(users, agenthub.UserRateLimit{
			Email:          email,
			SpeedLimitBps:  eff.SpeedLimitBPS,
			DeviceLimit:    eff.DeviceLimit,
			OnlineIPLimit:  eff.OnlineIPLimit,
			IPExceedAction: eff.IPExceedAction,
			TempUntilUnix:  eff.TempUntilUnix,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &agenthub.RateLimitPushPayload{
		Version: time.Now().UTC().UnixMilli(),
		Users:   users,
	}, nil
}

func resolveBillingMultiplier(db *sql.DB, billingStore *billing.SQLStore) ledger.BillingResolver {
	return func(ctx context.Context, serverID int64, delta ledger.UserDelta) int64 {
		up := delta.UpBytes
		down := delta.DownBytes
		if up < 0 {
			up = 0
		}
		if down < 0 {
			down = 0
		}
		if strings.TrimSpace(delta.Email) == "" {
			return up + down
		}
		userPkg, err := billingStore.GetUserPackageByEmail(ctx, delta.Email)
		if err != nil {
			return up + down
		}
		pkg, err := billingStore.GetPackage(ctx, userPkg.PackageID)
		if err != nil {
			return up + down
		}
		mult := 1.0
		if delta.InboundTag != "" {
			if override, inboundDef, found, lerr := billingStore.LookupNodeMultiplier(ctx, userPkg.PackageID, serverID, delta.InboundTag); lerr == nil && found {
				mult = billing.ResolveMultiplier(override, inboundDef)
			}
		} else if db != nil {
			var m float64
			if err := db.QueryRowContext(ctx, `
				SELECT COALESCE(
					(SELECT pns.multiplier_override FROM package_node_settings pns
					 JOIN xray_inbounds xi ON xi.id = pns.inbound_id
					 WHERE pns.package_id = ? AND xi.server_id = ? AND pns.enabled = 1 AND pns.multiplier_override >= 0
					 ORDER BY pns.sort_order ASC LIMIT 1),
					(SELECT xi.traffic_multiplier FROM package_node_settings pns
					 JOIN xray_inbounds xi ON xi.id = pns.inbound_id
					 WHERE pns.package_id = ? AND xi.server_id = ? AND pns.enabled = 1 AND xi.traffic_multiplier >= 0
					 ORDER BY pns.sort_order ASC LIMIT 1),
					1.0)`, userPkg.PackageID, serverID, userPkg.PackageID, serverID).Scan(&m); err == nil && m >= 0 {
				mult = m
			}
		}
		return billing.CalculateBilledBytes(pkg.BillingDirection, up, down, mult)
	}
}

func unixTimeOrNow(unixSec int64) time.Time {
	if unixSec <= 0 {
		return time.Now().UTC()
	}
	return time.Unix(unixSec, 0).UTC()
}

// wireSubseekServices mounts all Subseek AgentHub, Xray wizard, ACME, billing,
// rate-limit, 8D ledger, and legacy migration services & routes onto mux.
func wireSubseekServices(
	parentCtx context.Context,
	mux *http.ServeMux,
	repo *storage.TrafficRepository,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	allowedOrigins []string,
) (*SubseekRuntime, error) {
	if repo == nil || repo.DB() == nil {
		return nil, errors.New("subseek wiring requires initialized TrafficRepository")
	}
	db := repo.DB()
	enc := repoEncryptorAdapter{repo: repo}
	ssrfOpts := subseekSSRFOptions()
	masterURL := subseekMasterURL()

	// 0. Ensure Phase 3 schemas idempotently before constructing stores/services.
	for _, step := range []struct {
		name string
		fn   func(context.Context, *sql.DB) error
	}{
		{"billing", billing.EnsureSchema},
		{"ledger", ledger.EnsureSchema},
		{"mcp", mcp.EnsureSchema},
		{"phase3_user_features", handler.EnsurePhase3UserFeatureSchema},
	} {
		if err := step.fn(parentCtx, db); err != nil {
			return nil, fmt.Errorf("ensure %s schema: %w", step.name, err)
		}
	}

	// 1. Stores backed by the shared WAL+FK SQLite database.
	serverStore := agenthub.NewSQLServerStore(db)
	inboundStore := xraywizard.NewSQLInboundStore(db)
	userExitStore := xraywizard.NewSQLUserExitStore(db, enc)
	nodeSyncer := nodesync.NewSyncer(repo, inboundStore, serverStore, userExitStore)
	realityDomainStore := xraywizard.NewSQLRealityDomainStore(db)
	acmeStore := acme.NewSQLACMEStore(db, enc)
	billingStore := billing.NewSQLStore(db)
	rlStore := ratelimit.NewSQLStore(db)
	ledgerStore := ledger.NewSQLStore(db)

	// 2. AgentHub (WebSocket + HTTP + Pull modes with HMAC-SHA256 auth).
	checkOrigin := func(r *http.Request) bool {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin == "" {
			return true
		}
		if len(allowedOrigins) == 0 || (len(allowedOrigins) == 1 && allowedOrigins[0] == "*") {
			return true
		}
		return originAllowed(origin, allowedOrigins)
	}
	hub, err := agenthub.NewHub(agenthub.HubOptions{
		Store:       serverStore,
		Encryptor:   enc,
		CheckOrigin: checkOrigin,
	})
	if err != nil {
		return nil, fmt.Errorf("init agenthub: %w", err)
	}

	// 3. Shared lifecycle context for background schedulers and hub callbacks.
	bgCtx, bgCancel := context.WithCancel(parentCtx)

	// 4. Full Xray config compiler (inbounds + active credentials + routing + stats/policy).
	compiler := NewXrayConfigCompiler(db, serverStore, inboundStore, userExitStore, enc, hub, ssrfOpts.AllowLoopback)

	// 4. RateLimit service (SpeedMonitor + dynamic ratelimit.push bridge).
	rlSvc := ratelimit.NewService(rlStore, &hubRateLimitPusher{hub: hub})

	// 5. Billing service (multi-package carpooling + delta upsert/remove + RateLimitHook).
	pkgHook := &delegatingRateLimitHook{base: rlSvc}
	billingSvc := billing.NewService(
		billingStore,
		newHubBillingPusher(db, hub, compiler),
		billing.WithRateLimitHook(pkgHook),
	)

	// 6. 8-dimension Traffic Ledger service with offline IP2Region fallback and multiplier resolver.
	ipResolver, err := ledger.NewIPRegionResolver(strings.TrimSpace(os.Getenv("SUBSEEK_IP2REGION_PATH")))
	if err != nil {
		logger.Warn("IP2Region 数据库加载失败，降级为无地域标注解析器", "error", err)
		ipResolver, _ = ledger.NewIPRegionResolver("")
	}
	ledgerSvc := ledger.NewService(
		ledgerStore,
		ipResolver,
		ledger.WithBillingResolver(resolveBillingMultiplier(db, billingStore)),
	)

	// 7. Reality SNI Pool & ACME v2 service.
	realityPool := xraywizard.NewRealityPoolService(realityDomainStore, hub, ssrfOpts)
	acmeSvc, err := acme.NewService(acme.ServiceOptions{
		Store:        acmeStore,
		Encryptor:    enc,
		Deployer:     hub,
		ContactEmail: strings.TrimSpace(os.Getenv("SUBSEEK_ACME_EMAIL")),
		SSRFOpts:     ssrfOpts,
	})
	if err != nil {
		bgCancel()
		hub.Close()
		return nil, fmt.Errorf("init acme service: %w", err)
	}

	// 8. Pull-mode configuration & rate-limit snapshot provider.
	hub.SetPullConfigProvider(func(ctx context.Context, serverID int64, clientVersion int64) (*agenthub.PullConfigResponse, error) {
		srv, serr := serverStore.GetServerByID(ctx, serverID)
		if serr != nil {
			return nil, serr
		}
		raw, ver, cerr := compiler.BuildFullServerXrayConfig(ctx, serverID)
		if cerr != nil {
			return nil, cerr
		}
		rlSnap, _ := buildRateLimitSnapshotForServer(ctx, db, rlSvc, serverID)
		if clientVersion >= ver {
			return &agenthub.PullConfigResponse{
				UpToDate:             true,
				Version:              ver,
				Role:                 srv.Role,
				XrayMode:             srv.XrayMode,
				AgentDomain:          srv.AgentDomain,
				BackupMasterURLs:     srv.BackupMasterURLs,
				HeartbeatIntervalSec: 15,
				StatsIntervalSec:     10,
				PullIntervalSec:      30,
				RateLimits:           rlSnap,
			}, nil
		}
		return &agenthub.PullConfigResponse{
			UpToDate:             false,
			Version:              ver,
			Role:                 srv.Role,
			XrayMode:             srv.XrayMode,
			AgentDomain:          srv.AgentDomain,
			BackupMasterURLs:     srv.BackupMasterURLs,
			HeartbeatIntervalSec: 15,
			StatsIntervalSec:     10,
			PullIntervalSec:      30,
			Config:               raw,
			RateLimits:           rlSnap,
		}, nil
	})

	// 9. Auto-sync compiled full config when an online agent heartbeats with stale/stopped Xray config.
	hub.OnHeartbeat(func(serverID int64, hb agenthub.HeartbeatPayload) {
		if bgCtx.Err() != nil {
			return
		}
		go compiler.maybeAutoSyncOnHeartbeat(bgCtx, serverID, hb)
	})

	// 10. Three-way stats.report ingestion loop:
	//     (a) billingSvc.ApplyStatsReport -> accumulate billed bytes & instant delta.remove_users on exhaustion
	//     (b) rlSvc.EvaluateSpeedReport   -> SpeedMonitor sustained/burst throttling + ratelimit.push
	//     (c) ledgerSvc.IngestStatsReport -> 8-dim daily ledger + IP hops + NIC reconciliation
	hub.OnStatsReport(func(serverID int64, report agenthub.StatsReportPayload) {
		if bgCtx.Err() != nil {
			return
		}
		winStart := unixTimeOrNow(report.WindowStart)
		winEnd := unixTimeOrNow(report.WindowEnd)
		cbCtx, cancel := context.WithTimeout(bgCtx, 15*time.Second)
		defer cancel()

		// Attribute inbound_tag when exactly one inbound carried traffic in this stats window,
		// enabling accurate per-inbound multiplier billing and 8D ledger inbound attribution.
		singleInboundTag := ""
		activeInboundCount := 0
		for _, inb := range report.InboundDeltas {
			if (inb.UpBytes > 0 || inb.DownBytes > 0) && strings.TrimSpace(inb.Tag) != "" {
				singleInboundTag = strings.TrimSpace(inb.Tag)
				activeInboundCount++
			}
		}
		if activeInboundCount != 1 {
			singleInboundTag = ""
		}

		billingDeltas := make([]billing.UserTrafficDelta, 0, len(report.UserDeltas))
		speedSamples := make([]ratelimit.UserSpeedSample, 0, len(report.UserDeltas))
		ledgerUserDeltas := make([]ledger.UserDelta, 0, len(report.UserDeltas))

		for _, u := range report.UserDeltas {
			tagFromEmail, baseEmail := splitXrayEmail(u.Email)
			inbTag := strings.TrimSpace(u.InboundTag)
			if inbTag == "" {
				inbTag = tagFromEmail
			}
			if inbTag == "" && activeInboundCount == 1 {
				inbTag = singleInboundTag
			}
			billingDeltas = append(billingDeltas, billing.UserTrafficDelta{
				Email:       baseEmail,
				InboundTag:  inbTag,
				UpBytes:     u.UpBytes,
				DownBytes:   u.DownBytes,
				PeakUpBPS:   u.PeakUpBps,
				PeakDownBPS: u.PeakDownBps,
				ActiveConns: u.ActiveConns,
				OnlineIPs:   append([]string(nil), u.OnlineIPs...),
			})
			speedSamples = append(speedSamples, ratelimit.UserSpeedSample{
				Email:       baseEmail,
				UpBytes:     u.UpBytes,
				DownBytes:   u.DownBytes,
				PeakUpBPS:   u.PeakUpBps,
				PeakDownBPS: u.PeakDownBps,
			})
			ledgerUserDeltas = append(ledgerUserDeltas, ledger.UserDelta{
				Email:          baseEmail,
				InboundTag:     inbTag,
				ForwardChainID: report.ForwardChainID,
				UpBytes:        u.UpBytes,
				DownBytes:      u.DownBytes,
				PeakUpBPS:      u.PeakUpBps,
				PeakDownBPS:    u.PeakDownBps,
				OnlineIPs:      append([]string(nil), u.OnlineIPs...),
			})
		}

		ledgerInboundDeltas := make([]ledger.InboundDelta, 0, len(report.InboundDeltas))
		for _, inb := range report.InboundDeltas {
			ledgerInboundDeltas = append(ledgerInboundDeltas, ledger.InboundDelta{
				Tag:       inb.Tag,
				UpBytes:   inb.UpBytes,
				DownBytes: inb.DownBytes,
			})
		}

		if _, berr := billingSvc.ApplyStatsReport(cbCtx, billing.StatsReport{
			ServerID:    serverID,
			WindowStart: winStart,
			WindowEnd:   winEnd,
			UserDeltas:  billingDeltas,
		}); berr != nil {
			logger.Warn("Subseek 计费统计摄入失败", "server_id", serverID, "error", berr)
		}

		if _, rerr := rlSvc.EvaluateSpeedReport(cbCtx, ratelimit.SpeedReport{
			ServerID:    serverID,
			WindowStart: winStart,
			WindowEnd:   winEnd,
			Samples:     speedSamples,
		}); rerr != nil {
			logger.Warn("Subseek 自动限速判定失败", "server_id", serverID, "error", rerr)
		}

		if lerr := ledgerSvc.IngestStatsReport(cbCtx, ledger.StatsReport{
			ServerID:      serverID,
			WindowStart:   winStart,
			WindowEnd:     winEnd,
			UserDeltas:    ledgerUserDeltas,
			InboundDeltas: ledgerInboundDeltas,
			NICDelta: ledger.NICDelta{
				RXBytes: report.NICDelta.Rx,
				TXBytes: report.NICDelta.Tx,
			},
		}); lerr != nil {
			logger.Warn("Subseek 8维流量账本摄入失败", "server_id", serverID, "error", lerr)
		}
	})

	// 11. Legacy baseline migrator bridge (Preview via SQLLegacyMigrator, Execute via repo.ImportLegacyBaselineDB).
	uploadDir := filepath.Join("data", "legacy-uploads")
	_ = os.MkdirAll(uploadDir, 0o700)
	migrator := &legacyMigratorBridge{
		previewer: handler.NewSQLLegacyMigrator(db, uploadDir),
		repo:      repo,
		uploadDir: uploadDir,
	}

	// 12. Wire Phase 3 handler defaults & single authoritative Clash proxy builder.
	handler.SetDefaultBillingService(billingSvc)
	handler.SetDefaultProxyBuilder(buildNodesyncProxyBridge)
	handler.SetDefaultTrafficDashboardHub(hub)
	handler.SetDefaultUserCreatePackageBinder(func(ctx context.Context, username string, packageID int64, durationDays *int) error {
		req := billing.BindUserPackageRequest{
			Username:  username,
			PackageID: packageID,
		}
		if durationDays != nil && *durationDays > 0 {
			req.DurationDays = durationDays
		}
		_, err := billingSvc.BindUserPackage(ctx, req)
		return err
	})

	// 13. Mount all Subseek HTTP / WebSocket / SSE route groups.
	onConfigChanged := func(ctx context.Context, serverID int64) {
		if err := compiler.SyncServerFullConfig(ctx, serverID); err != nil {
			logger.Warn("Subseek 入站变更同步 Xray 配置失败", "server_id", serverID, "error", err)
		}
	}
	srvHandler := handler.NewServerHandler(hub, serverStore, enc, masterURL, ssrfOpts).
		WithNodeSyncer(nodeSyncer).
		WithInboundStore(inboundStore).
		WithConfigChanged(onConfigChanged)
	srvHandler.RegisterRoutes(mux, tokenStore, userRepo)
	srvHandler.RegisterInboundScanClaimRoutes(mux, tokenStore, userRepo)
	handler.NewXrayInboundHandler(inboundStore, userExitStore, hub, onConfigChanged).
		WithNodeSyncer(nodeSyncer).
		RegisterRoutes(mux, tokenStore, userRepo)
	handler.RegisterRealityDomainRoutes(mux, tokenStore, userRepo, realityPool)
	handler.NewUserExitHandler(
		userExitStore,
		handler.NewSQLUserExitQuotaChecker(db),
		handler.NewSQLKnownUsersLister(db),
		ssrfOpts,
	).
		WithNodeSyncer(nodeSyncer).
		WithConfigChanged(onConfigChanged).
		RegisterRoutes(mux, tokenStore, userRepo)
	handler.RegisterACMERoutes(mux, tokenStore, userRepo, acmeSvc)
	handler.RegisterPackageRoutes(mux, tokenStore, userRepo, billingSvc)
	handler.RegisterRedeemCodeRoutes(mux, tokenStore, userRepo, billingSvc)
	handler.RegisterRateLimitRoutes(mux, tokenStore, userRepo, rlSvc)
	handler.RegisterTrafficLedgerRoutes(mux, tokenStore, userRepo, ledgerSvc)
	handler.RegisterPhase3SettingsRoutes(mux, tokenStore, userRepo, repo, filepath.Join("data", "traffic.db"))
	handler.RegisterMigrateMMWRoutes(mux, tokenStore, userRepo, migrator, hub, inboundStore, uploadDir)

	// 14. Start background schedulers.
	rlSvc.StartScheduler(bgCtx)
	billingSvc.StartScheduler(bgCtx)
	acmeSvc.StartAutoRenewer(bgCtx, 6*time.Hour)

	logger.Info("Subseek 总装服务已就绪", "allow_loopback_agent", ssrfOpts.AllowLoopback)

	return &SubseekRuntime{
		Hub:           hub,
		ServerStore:   serverStore,
		InboundStore:  inboundStore,
		UserExitStore: userExitStore,
		NodeSyncer:    nodeSyncer,
		RealityPool:   realityPool,
		ACMESvc:       acmeSvc,
		BillingSvc:    billingSvc,
		RateLimitSvc:  rlSvc,
		LedgerSvc:     ledgerSvc,
		BillingStore:  billingStore,
		Compiler:      compiler,
		pkgHook:       pkgHook,
		cancel:        bgCancel,
	}, nil
}
