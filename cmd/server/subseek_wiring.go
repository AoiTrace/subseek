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
	"sort"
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
	return xraywizard.EncodeRuntimeEmail(inboundTag, credentialEmail)
}

func splitXrayEmail(raw string) (inboundTag, baseEmail string) {
	return xraywizard.DecodeRuntimeEmail(raw)
}

func serverAddrsFromSettings(settingsJSON string) []string {
	if strings.TrimSpace(settingsJSON) == "" {
		return []string{"10.0.0.1/24"}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(settingsJSON), &m); err != nil {
		return []string{"10.0.0.1/24"}
	}
	if arr, ok := m["address"].([]any); ok {
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{"10.0.0.1/24"}
}

func makeNodesyncProxyBridge(inboundStore *xraywizard.SQLInboundStore) handler.ProxyBuilderFunc {
	return func(node billing.SubscriptionNode, info billing.InboundNodeInfo, up billing.UserPackage) (map[string]any, error) {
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
		if inboundStore != nil && strings.EqualFold(spec.Protocol, "wireguard") && node.InboundID > 0 && credEmail != "" {
			if alloc, err := inboundStore.AllocateOrGetWireGuardPeer(
				context.Background(),
				node.InboundID,
				serverAddrsFromSettings(info.SettingsJSON),
				credEmail,
				up.ID,
				credSecret,
			); err == nil && alloc != nil {
				spec.Credential.AllocatedAllowedIPs = append([]string(nil), alloc.AllowedIPs...)
				spec.Credential.AllocatedIP = nonEmptyStr(alloc.AllocatedIPv4, alloc.AllocatedIPv6)
				spec.Credential.ClientPrivateKey = alloc.ClientPrivateKey
			}
		}
		return nodesync.BuildClashProxy(spec)
	}
}

func buildNodesyncProxyBridge(node billing.SubscriptionNode, info billing.InboundNodeInfo, up billing.UserPackage) (map[string]any, error) {
	return makeNodesyncProxyBridge(nil)(node, info, up)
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

func (d *delegatingRateLimitHook) OnPackageLimitsOrNodesChanged(ctx context.Context, packageID int64, affectedServerIDs []int64, userPackageEmails []string) error {
	d.mu.RLock()
	base := d.base
	d.mu.RUnlock()
	if sh, ok := base.(billing.ServerRateLimitHook); ok {
		return sh.OnPackageLimitsOrNodesChanged(ctx, packageID, affectedServerIDs, userPackageEmails)
	}
	return nil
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
			Email:             u.Email,
			SpeedLimitBps:     u.SpeedLimitBPS,
			TempSpeedLimitBps: u.TempSpeedLimitBPS,
			DeviceLimit:       u.DeviceLimit,
			OnlineIPLimit:     u.OnlineIPLimit,
			IPExceedAction:    u.IPExceedAction,
			TempUntilUnix:     u.TempUntilUnix,
		})
	}
	_, err := p.hub.PushRateLimits(ctx, serverID, agenthub.RateLimitPushPayload{
		Version:      payload.Version,
		ReplaceAll:   payload.ReplaceAll,
		Users:        users,
		RemoveEmails: append([]string(nil), payload.RemoveEmails...),
	})
	return err
}

// hubBillingPusher bridges billing.ConfirmedAgentPusher onto agenthub.Hub using delta syncs.
type hubBillingPusher struct {
	db          *sql.DB
	hub         *agenthub.Hub
	serverStore agenthub.ServerStore
	version     atomic.Int64
	compiler    *XrayConfigCompiler
}

func newHubBillingPusher(db *sql.DB, hub *agenthub.Hub, compiler *XrayConfigCompiler) *hubBillingPusher {
	p := &hubBillingPusher{db: db, hub: hub, compiler: compiler}
	p.version.Store(time.Now().UTC().UnixMilli())
	return p
}

func (p *hubBillingPusher) withServerStore(store agenthub.ServerStore) *hubBillingPusher {
	p.serverStore = store
	return p
}

func (p *hubBillingPusher) nextVersion() int64 {
	return p.version.Add(1)
}

func (p *hubBillingPusher) allocDeltaVersion(ctx context.Context, srvID int64) (baseVer, nextVer int64, err error) {
	if p.compiler != nil {
		svMu := p.compiler.getSnapshotVersionLock(srvID)
		svMu.Lock()
		defer svMu.Unlock()
	}
	if p.serverStore != nil {
		return p.serverStore.NextDeltaConfigVersion(ctx, srvID)
	}
	return 0, p.nextVersion(), nil
}

func (p *hubBillingPusher) syncFullConfirmed(ctx context.Context, srvID int64) billing.SyncServerOutcome {
	if p.compiler == nil {
		return billing.SyncServerOutcome{Err: errors.New("xray config compiler unavailable for full sync")}
	}
	fullVer, fullRes, fullErr := p.compiler.SyncServerFullConfigConfirmed(ctx, srvID)
	if fullErr == nil && fullRes != nil && fullRes.OK {
		return billing.SyncServerOutcome{Version: fullVer, Applied: true}
	}
	if errors.Is(fullErr, agenthub.ErrSyncQueuedOffline) {
		return billing.SyncServerOutcome{Version: fullVer, Queued: true}
	}
	return billing.SyncServerOutcome{Version: fullVer, Err: fullErr}
}

func (p *hubBillingPusher) lookupInboundMeta(ctx context.Context, inboundID int64) (settingsJSON, transport, security string) {
	if p.db == nil || inboundID <= 0 {
		return "{}", "", ""
	}
	if err := p.db.QueryRowContext(ctx, `SELECT settings_json, transport, security FROM xray_inbounds WHERE id = ?`, inboundID).Scan(&settingsJSON, &transport, &security); err != nil {
		return "{}", "", ""
	}
	return settingsJSON, transport, security
}

func resolveVLESSFlow(protocol, settingsJSON, transport, security string) string {
	if !strings.EqualFold(strings.TrimSpace(protocol), "vless") {
		return ""
	}
	var settings map[string]any
	if strings.TrimSpace(settingsJSON) != "" {
		_ = json.Unmarshal([]byte(settingsJSON), &settings)
	}
	if settings != nil {
		if f, ok := settings["flow"].(string); ok && strings.TrimSpace(f) != "" {
			return strings.TrimSpace(f)
		}
	}
	t := strings.ToLower(strings.TrimSpace(transport))
	s := strings.ToLower(strings.TrimSpace(security))
	if (t == "" || t == "raw" || t == "tcp") && (s == "reality" || s == "tls") {
		return "xtls-rprx-vision"
	}
	return ""
}

func (p *hubBillingPusher) syncDeltaConfirmed(ctx context.Context, srvID int64, delta *agenthub.ConfigDelta) billing.SyncServerOutcome {
	baseVer, nextVer, err := p.allocDeltaVersion(ctx, srvID)
	if err != nil {
		return billing.SyncServerOutcome{Err: err}
	}
	res, err := p.hub.SyncXrayConfigConfirmed(ctx, srvID, agenthub.ConfigSyncPayload{
		Mode:        "delta",
		BaseVersion: baseVer,
		Version:     nextVer,
		Delta:       delta,
	}, 5*time.Second)
	if res != nil && res.NeedFullSync && p.compiler != nil {
		return p.syncFullConfirmed(ctx, srvID)
	}
	if errors.Is(err, agenthub.ErrSyncQueuedOffline) {
		return billing.SyncServerOutcome{Version: nextVer, Queued: true}
	}
	if err == nil && res != nil && res.OK {
		appliedVer := res.Version
		if appliedVer <= 0 {
			appliedVer = nextVer
		}
		return billing.SyncServerOutcome{Version: appliedVer, Applied: true}
	}
	return billing.SyncServerOutcome{Version: nextVer, Err: err}
}

func sortedServerIDsFromMap[V any](m map[int64]V) []int64 {
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (p *hubBillingPusher) UpsertUserOnServersConfirmed(ctx context.Context, cred billing.UserCredential, targets []billing.InboundTarget) (map[int64]billing.SyncServerOutcome, error) {
	byServer := make(map[int64][]agenthub.InboundUserDelta)
	fullSyncServers := make(map[int64]bool)
	for _, t := range targets {
		if t.ServerID <= 0 || t.InboundTag == "" {
			continue
		}
		if fullSyncServers[t.ServerID] {
			continue
		}
		settingsJSON, transport, security := p.lookupInboundMeta(ctx, t.InboundID)
		if !xraywizard.SupportsDynamicAccountDelta(t.Protocol, settingsJSON) {
			fullSyncServers[t.ServerID] = true
			delete(byServer, t.ServerID)
			continue
		}
		if xraywizard.ShouldOmitDormantInbound(t.Protocol, settingsJSON, 0) && p.compiler != nil {
			activeCreds, cerr := p.compiler.listActiveCredsForInbound(ctx, t.InboundID)
			if cerr != nil || len(activeCreds) <= 1 {
				fullSyncServers[t.ServerID] = true
				delete(byServer, t.ServerID)
				continue
			}
		}
		flow := resolveVLESSFlow(t.Protocol, settingsJSON, transport, security)
		composed := composeXrayEmail(t.InboundTag, cred.CredentialEmail)
		acct, err := xraywizard.BuildDeltaAccountJSON(t.Protocol, settingsJSON, transport, security, xraywizard.ProtocolCredInput{
			UserPackageID:    cred.UserPackageID,
			Username:         cred.Username,
			CredentialEmail:  cred.CredentialEmail,
			RuntimeEmail:     composed,
			CredentialUUID:   cred.CredentialUUID,
			CredentialSecret: cred.CredentialSecret,
			Flow:             flow,
			Level:            0,
		})
		if err != nil {
			if errors.Is(err, xraywizard.ErrDynamicDeltaUnsupported) {
				fullSyncServers[t.ServerID] = true
				delete(byServer, t.ServerID)
				continue
			}
			return nil, err
		}
		byServer[t.ServerID] = append(byServer[t.ServerID], agenthub.InboundUserDelta{
			InboundTag: t.InboundTag,
			Email:      composed,
			Protocol:   strings.ToLower(strings.TrimSpace(t.Protocol)),
			Account:    acct,
		})
	}
	allServers := make(map[int64]struct{}, len(byServer)+len(fullSyncServers))
	for srvID := range byServer {
		allServers[srvID] = struct{}{}
	}
	for srvID := range fullSyncServers {
		allServers[srvID] = struct{}{}
	}
	outcomes := make(map[int64]billing.SyncServerOutcome, len(allServers))
	var firstErr error
	for _, srvID := range sortedServerIDsFromMap(allServers) {
		var oc billing.SyncServerOutcome
		if fullSyncServers[srvID] {
			oc = p.syncFullConfirmed(ctx, srvID)
		} else {
			oc = p.syncDeltaConfirmed(ctx, srvID, &agenthub.ConfigDelta{
				UpsertUsers: byServer[srvID],
			})
		}
		outcomes[srvID] = oc
		if oc.Err != nil && firstErr == nil {
			firstErr = oc.Err
		}
	}
	return outcomes, firstErr
}

func (p *hubBillingPusher) UpsertUserOnServers(ctx context.Context, cred billing.UserCredential, targets []billing.InboundTarget) error {
	_, err := p.UpsertUserOnServersConfirmed(ctx, cred, targets)
	return err
}

func (p *hubBillingPusher) RemoveUserFromServersConfirmed(ctx context.Context, credentialEmail string, targets []billing.InboundTarget) (map[int64]billing.SyncServerOutcome, error) {
	compositeByServer := make(map[int64][]agenthub.RemoveUserDelta)
	fullSyncServers := make(map[int64]bool)
	for _, t := range targets {
		if t.ServerID <= 0 || t.InboundTag == "" {
			continue
		}
		settingsJSON, _, _ := p.lookupInboundMeta(ctx, t.InboundID)
		proto := strings.ToLower(strings.TrimSpace(t.Protocol))
		var (
			activeCreds   []activeCredRow
			activeLoaded  bool
			activeLoadErr error
		)
		loadActive := func() ([]activeCredRow, error) {
			if activeLoaded || p.compiler == nil || t.InboundID <= 0 {
				return activeCreds, activeLoadErr
			}
			activeLoaded = true
			activeCreds, activeLoadErr = p.compiler.listActiveCredsForInbound(ctx, t.InboundID)
			return activeCreds, activeLoadErr
		}
		if (proto == "wireguard" || proto == "wg") && p.compiler != nil && t.InboundID > 0 {
			if creds, cerr := loadActive(); cerr == nil {
				stillActive := false
				for _, c := range creds {
					if c.CredentialEmail == credentialEmail {
						stillActive = true
						break
					}
				}
				if !stillActive {
					if sqlInbStore, ok := p.compiler.inboundStore.(*xraywizard.SQLInboundStore); ok {
						_ = sqlInbStore.ReleaseWireGuardPeer(ctx, t.InboundID, credentialEmail)
					}
				}
			}
		}
		if fullSyncServers[t.ServerID] {
			continue
		}
		if !xraywizard.SupportsDynamicAccountDelta(t.Protocol, settingsJSON) {
			fullSyncServers[t.ServerID] = true
			delete(compositeByServer, t.ServerID)
			continue
		}
		if xraywizard.ShouldOmitDormantInbound(t.Protocol, settingsJSON, 0) && p.compiler != nil {
			creds, cerr := loadActive()
			if cerr != nil || len(creds) == 0 {
				fullSyncServers[t.ServerID] = true
				delete(compositeByServer, t.ServerID)
				continue
			}
		}
		compositeByServer[t.ServerID] = append(compositeByServer[t.ServerID], agenthub.RemoveUserDelta{
			InboundTag: t.InboundTag,
			Email:      composeXrayEmail(t.InboundTag, credentialEmail),
		})
	}
	allServers := make(map[int64]struct{}, len(compositeByServer)+len(fullSyncServers))
	for srvID := range compositeByServer {
		allServers[srvID] = struct{}{}
	}
	for srvID := range fullSyncServers {
		allServers[srvID] = struct{}{}
	}
	outcomes := make(map[int64]billing.SyncServerOutcome, len(allServers))
	var firstErr error
	for _, srvID := range sortedServerIDsFromMap(allServers) {
		var oc billing.SyncServerOutcome
		if fullSyncServers[srvID] {
			oc = p.syncFullConfirmed(ctx, srvID)
		} else {
			removes := compositeByServer[srvID]
			oc = p.syncDeltaConfirmed(ctx, srvID, &agenthub.ConfigDelta{
				RemoveUsers: removes,
			})
			// Retry each composite entry individually only when the agent explicitly rejected
			// a multi-inbound batch (e.g. one missing inbound/user cannot block others).
			if !oc.Applied && !oc.Queued && errors.Is(oc.Err, agenthub.ErrAgentSyncRejected) && len(removes) > 1 {
				var (
					srvErr    error
					lastVer   = oc.Version
					allOK     = true
					anyQueued bool
				)
				for _, single := range removes {
					singleOC := p.syncDeltaConfirmed(ctx, srvID, &agenthub.ConfigDelta{
						RemoveUsers: []agenthub.RemoveUserDelta{single},
					})
					if singleOC.Version > lastVer {
						lastVer = singleOC.Version
					}
					if singleOC.Queued {
						anyQueued = true
						allOK = false
						continue
					}
					if !singleOC.Applied {
						allOK = false
						if singleOC.Err != nil && srvErr == nil {
							srvErr = singleOC.Err
						}
					}
				}
				oc = billing.SyncServerOutcome{
					Version: lastVer,
					Applied: allOK,
					Queued:  anyQueued && srvErr == nil,
					Err:     srvErr,
				}
			}
		}
		outcomes[srvID] = oc
		if oc.Err != nil && firstErr == nil {
			firstErr = oc.Err
		}
	}
	return outcomes, firstErr
}

func (p *hubBillingPusher) RemoveUserFromServers(ctx context.Context, credentialEmail string, targets []billing.InboundTarget) error {
	_, err := p.RemoveUserFromServersConfirmed(ctx, credentialEmail, targets)
	return err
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
	billingStore  *billing.SQLStore
	enc           agenthub.Encryptor
	hub           *agenthub.Hub
	allowLoopback bool

	mu                sync.Mutex
	versions          map[int64]versionState
	lastSync          map[int64]time.Time
	snapshotLocks     map[int64]*sync.Mutex
	extraCreds        func(ctx context.Context, serverID int64, inboundTag string) ([]activeCredRow, error)
	onFullSyncApplied func(ctx context.Context, serverID int64, version int64)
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
		snapshotLocks: make(map[int64]*sync.Mutex),
	}
}

// getSnapshotVersionLock returns the per-server mutex serializing DB snapshot reads +
// EnsureFullConfigVersion against concurrent NextDeltaConfigVersion allocations so no
// delta allocated after snapshot capture can ever receive required_version <= compiledVersion.
func (c *XrayConfigCompiler) getSnapshotVersionLock(serverID int64) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snapshotLocks == nil {
		c.snapshotLocks = make(map[int64]*sync.Mutex)
	}
	svMu, ok := c.snapshotLocks[serverID]
	if !ok {
		svMu = &sync.Mutex{}
		c.snapshotLocks[serverID] = svMu
	}
	return svMu
}

// WithBillingStore attaches the canonical billing.SQLStore used to query active inbound credentials.
func (c *XrayConfigCompiler) WithBillingStore(store *billing.SQLStore) *XrayConfigCompiler {
	c.billingStore = store
	return c
}

// SetOnFullSyncApplied registers a callback invoked once a full config version is confirmed on a server.
func (c *XrayConfigCompiler) SetOnFullSyncApplied(fn func(ctx context.Context, serverID int64, version int64)) {
	c.mu.Lock()
	c.onFullSyncApplied = fn
	c.mu.Unlock()
}

func (c *XrayConfigCompiler) fireFullSyncApplied(ctx context.Context, serverID int64, version int64) {
	c.mu.Lock()
	fn := c.onFullSyncApplied
	c.mu.Unlock()
	if fn != nil {
		fn(ctx, serverID, version)
	}
}

type activeCredRow struct {
	UserPackageID    int64
	Username         string
	CredentialEmail  string
	CredentialUUID   string
	CredentialSecret string
}

func (c *XrayConfigCompiler) listActiveCredsForInbound(ctx context.Context, inboundID int64) ([]activeCredRow, error) {
	if c.billingStore != nil {
		creds, err := c.billingStore.ListActiveInboundCredentials(ctx, inboundID, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		out := make([]activeCredRow, 0, len(creds))
		for _, cred := range creds {
			out = append(out, activeCredRow{
				UserPackageID:    cred.UserPackageID,
				Username:         cred.Username,
				CredentialEmail:  cred.CredentialEmail,
				CredentialUUID:   cred.CredentialUUID,
				CredentialSecret: cred.CredentialSecret,
			})
		}
		return out, nil
	}
	nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	rows, err := c.db.QueryContext(ctx, `
		SELECT up.id, up.username, up.credential_email, up.credential_uuid, up.credential_secret
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		JOIN xray_inbounds xi ON xi.id = ?
		LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = xi.id
		WHERE xi.enabled = 1
		  AND p.enabled = 1
		  AND up.status IN ('active', 'degraded')
		  AND (up.expires_at IS NULL OR up.expires_at = '' OR up.expires_at > ?)
		  AND (p.bind_all_nodes = 1 OR pns.id IS NOT NULL)
		  AND (pns.id IS NULL OR pns.enabled = 1)
		ORDER BY up.id ASC`, inboundID, nowStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activeCredRow
	for rows.Next() {
		var row activeCredRow
		if err := rows.Scan(&row.UserPackageID, &row.Username, &row.CredentialEmail, &row.CredentialUUID, &row.CredentialSecret); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (c *XrayConfigCompiler) buildServerVersionFallback(serverID int64, configHash string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	prev, ok := c.versions[serverID]
	if ok && prev.hash == configHash && prev.version > 0 {
		return prev.version
	}
	nextVer := prev.version + 1
	if nextVer < 1 {
		nextVer = 1
	}
	c.versions[serverID] = versionState{hash: configHash, version: nextVer}
	return nextVer
}

// BuildFullServerXrayConfig compiles the full runnable Xray JSON config for a server.
func (c *XrayConfigCompiler) BuildFullServerXrayConfig(ctx context.Context, serverID int64) (json.RawMessage, int64, error) {
	raw, ver, _, err := c.BuildFullServerXrayConfigWithHash(ctx, serverID)
	return raw, ver, err
}

// BuildFullServerXrayConfigWithHash compiles the full runnable Xray JSON config for a server
// and returns its persistent monotonic config version alongside its SHA-256 hex digest.
func (c *XrayConfigCompiler) BuildFullServerXrayConfigWithHash(ctx context.Context, serverID int64) (json.RawMessage, int64, string, error) {
	svMu := c.getSnapshotVersionLock(serverID)
	svMu.Lock()
	defer svMu.Unlock()

	allInbounds, err := c.inboundStore.ListInbounds(ctx, serverID)
	if err != nil {
		return nil, 0, "", err
	}
	lbs, err := c.inboundStore.ListLoadBalancers(ctx)
	if err != nil {
		return nil, 0, "", err
	}
	allExits, err := c.userExitStore.ListUserExits(ctx, "")
	if err != nil {
		return nil, 0, "", err
	}
	exits := make([]xraywizard.UserExitRecord, 0, len(allExits))
	for _, ex := range allExits {
		if ex.ServerID == nil || *ex.ServerID == serverID {
			exits = append(exits, ex)
		}
	}

	userEmails := make(map[string][]string)
	userPackageEmails := make(map[int64][]string)
	compositeByBase := make(map[string][]string)
	inboundsJSON := make([]map[string]any, 0, len(allInbounds))
	enabledInbounds := make([]xraywizard.InboundRecord, 0, len(allInbounds))

	for _, inb := range allInbounds {
		if !inb.Enabled {
			continue
		}

		creds, cerr := c.listActiveCredsForInbound(ctx, inb.ID)
		if cerr != nil {
			return nil, 0, "", cerr
		}
		c.mu.Lock()
		extraCreds := c.extraCreds
		c.mu.Unlock()
		if extraCreds != nil {
			fedCreds, ferr := extraCreds(ctx, serverID, inb.Tag)
			if ferr != nil {
				return nil, 0, "", fmt.Errorf("load federated inbound creds: %w", ferr)
			}
			if len(fedCreds) > 0 {
				creds = append(creds, fedCreds...)
			}
		}

		if xraywizard.ShouldOmitDormantInbound(inb.Protocol, inb.SettingsJSON, len(creds)) {
			// Keep inb.Enabled=true in DB, but omit from both inboundsJSON and enabledInbounds
			// so routing rules never reference a non-existent dormant inboundTag.
			continue
		}
		enabledInbounds = append(enabledInbounds, inb)

		flow := resolveVLESSFlow(inb.Protocol, inb.SettingsJSON, inb.Transport, inb.Security)
		protoCreds := make([]xraywizard.ProtocolCredInput, 0, len(creds))
		for _, cred := range creds {
			composed := composeXrayEmail(inb.Tag, cred.CredentialEmail)
			userEmails[cred.Username] = appendUniqueString(userEmails[cred.Username], cred.CredentialEmail)
			userEmails[cred.Username] = appendUniqueString(userEmails[cred.Username], composed)
			if cred.UserPackageID > 0 {
				userPackageEmails[cred.UserPackageID] = appendUniqueString(userPackageEmails[cred.UserPackageID], composed)
			}
			compositeByBase[cred.CredentialEmail] = appendUniqueString(compositeByBase[cred.CredentialEmail], composed)
			protoCreds = append(protoCreds, xraywizard.ProtocolCredInput{
				UserPackageID:    cred.UserPackageID,
				Username:         cred.Username,
				CredentialEmail:  cred.CredentialEmail,
				RuntimeEmail:     composed,
				CredentialUUID:   cred.CredentialUUID,
				CredentialSecret: cred.CredentialSecret,
				Flow:             flow,
				Level:            0,
			})
		}

		var (
			settings map[string]any
			serr     error
		)
		if sqlInbStore, ok := c.inboundStore.(*xraywizard.SQLInboundStore); ok {
			settings, serr = xraywizard.CompileInboundSettingsForInbound(ctx, sqlInbStore, inb, protoCreds)
		} else {
			settings, serr = xraywizard.CompileInboundSettings(inb.Tag, inb.Protocol, inb.SettingsJSON, inb.Transport, inb.Security, protoCreds)
		}
		if serr != nil {
			return nil, 0, "", fmt.Errorf("compile inbound %s (%s) settings: %w", inb.Tag, inb.Protocol, serr)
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
		ServerID:             serverID,
		Inbounds:             enabledInbounds,
		LoadBalancers:        lbs,
		UserExits:            exits,
		UserEmails:           userEmails,
		UserPackageEmails:    userPackageEmails,
		CompositeByBaseEmail: compositeByBase,
		DecryptFunc:          c.enc.Decrypt,
	})
	if err != nil {
		return nil, 0, "", err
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
		return nil, 0, "", err
	}
	sum := sha256.Sum256(raw)
	configHash := hex.EncodeToString(sum[:])

	var ver int64
	if c.serverStore != nil {
		v, _, verr := c.serverStore.EnsureFullConfigVersion(ctx, serverID, configHash)
		if verr != nil && !errors.Is(verr, agenthub.ErrServerNotFound) {
			return nil, 0, "", verr
		}
		ver = v
	}
	if ver <= 0 {
		ver = c.buildServerVersionFallback(serverID, configHash)
	}
	return raw, ver, configHash, nil
}

// SyncServerFullConfigConfirmed compiles and pushes the latest full Xray config, waiting for ACK on WS agents.
func (c *XrayConfigCompiler) SyncServerFullConfigConfirmed(ctx context.Context, serverID int64) (int64, *agenthub.ConfigSyncResultPayload, error) {
	if c == nil || c.hub == nil || serverID <= 0 {
		return 0, nil, nil
	}
	srv, err := c.serverStore.GetServerByID(ctx, serverID)
	if err != nil {
		return 0, nil, err
	}
	if srv.Role == agenthub.RoleMonitorOnly || srv.XrayMode == agenthub.XrayDisabled {
		return 0, nil, nil
	}
	raw, ver, configHash, err := c.BuildFullServerXrayConfigWithHash(ctx, serverID)
	if err != nil {
		return 0, nil, err
	}
	c.mu.Lock()
	c.lastSync[serverID] = time.Now()
	c.mu.Unlock()
	res, err := c.hub.SyncXrayConfigConfirmed(ctx, serverID, agenthub.ConfigSyncPayload{
		Mode:       "full",
		Version:    ver,
		ConfigHash: configHash,
		FullConfig: raw,
	}, 8*time.Second)
	if err == nil && res != nil && res.OK {
		if res.Version > 0 && res.Version != ver {
			return ver, res, fmt.Errorf("%w: version mismatch (got %d want %d)", agenthub.ErrAgentSyncRejected, res.Version, ver)
		}
		if res.ConfigHash != "" && res.ConfigHash != configHash {
			return ver, res, fmt.Errorf("%w: config_hash mismatch (got %s want %s)", agenthub.ErrAgentSyncRejected, res.ConfigHash, configHash)
		}
		c.fireFullSyncApplied(ctx, serverID, ver)
	}
	return ver, res, err
}

// SyncServerFullConfig compiles and pushes the latest full Xray config to serverID.
// Queueing for an offline/HTTP/Pull server is treated as non-fatal so CRUD endpoints stay responsive.
func (c *XrayConfigCompiler) SyncServerFullConfig(ctx context.Context, serverID int64) error {
	_, _, err := c.SyncServerFullConfigConfirmed(ctx, serverID)
	if errors.Is(err, agenthub.ErrSyncQueuedOffline) {
		return nil
	}
	return err
}

func (c *XrayConfigCompiler) maybeAutoSyncOnHeartbeat(parentCtx context.Context, serverID int64, hb agenthub.HeartbeatPayload) {
	if parentCtx.Err() != nil {
		return
	}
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
	raw, ver, configHash, err := c.BuildFullServerXrayConfigWithHash(ctx, serverID)
	if err != nil {
		return
	}
	if hb.XrayRunning && hb.ConfigVersion == ver && (hb.ConfigHash == "" || hb.ConfigHash == configHash) {
		c.fireFullSyncApplied(ctx, serverID, hb.ConfigVersion)
		return
	}
	c.mu.Lock()
	last := c.lastSync[serverID]
	if time.Since(last) < 10*time.Second {
		c.mu.Unlock()
		return
	}
	c.lastSync[serverID] = time.Now()
	c.mu.Unlock()
	res, err := c.hub.SyncXrayConfigConfirmed(ctx, serverID, agenthub.ConfigSyncPayload{
		Mode:       "full",
		Version:    ver,
		ConfigHash: configHash,
		FullConfig: raw,
	}, 8*time.Second)
	if err == nil && res != nil && res.OK {
		if (res.Version == 0 || res.Version == ver) && (res.ConfigHash == "" || res.ConfigHash == configHash) {
			c.fireFullSyncApplied(ctx, serverID, ver)
		} else {
			logger.Warn("Subseek 自动下发 Xray 全量配置确认版本/哈希不匹配", "server_id", serverID, "want_ver", ver, "got_ver", res.Version, "want_hash", configHash, "got_hash", res.ConfigHash)
		}
		return
	}
	if err != nil && !errors.Is(err, agenthub.ErrSyncQueuedOffline) {
		logger.Warn("Subseek 自动下发 Xray 全量配置失败", "server_id", serverID, "error", err)
	}
}

func defaultListen(listen string) string {
	if strings.TrimSpace(listen) == "" {
		return "0.0.0.0"
	}
	return strings.TrimSpace(listen)
}

func appendUniqueString(list []string, val string) []string {
	for _, item := range list {
		if item == val {
			return list
		}
	}
	return append(list, val)
}

func buildRateLimitSnapshotForServer(ctx context.Context, rlSvc *ratelimit.Service, serverID int64) (*agenthub.RateLimitPushPayload, error) {
	if rlSvc == nil {
		return &agenthub.RateLimitPushPayload{
			Version:    time.Now().UTC().UnixMilli(),
			ReplaceAll: true,
			Users:      []agenthub.UserRateLimit{},
		}, nil
	}
	snap, err := rlSvc.BuildServerSnapshot(ctx, serverID)
	if err != nil {
		return nil, err
	}
	users := make([]agenthub.UserRateLimit, 0, len(snap.Users))
	for _, u := range snap.Users {
		users = append(users, agenthub.UserRateLimit{
			Email:             u.Email,
			SpeedLimitBps:     u.SpeedLimitBPS,
			TempSpeedLimitBps: u.TempSpeedLimitBPS,
			DeviceLimit:       u.DeviceLimit,
			OnlineIPLimit:     u.OnlineIPLimit,
			IPExceedAction:    u.IPExceedAction,
			TempUntilUnix:     u.TempUntilUnix,
		})
	}
	return &agenthub.RateLimitPushPayload{
		Version:    snap.Version,
		ReplaceAll: true,
		Users:      users,
	}, nil
}

func resolveBillingMultiplier(_ *sql.DB, billingStore *billing.SQLStore) ledger.BillingResolver {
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
	compiler := NewXrayConfigCompiler(db, serverStore, inboundStore, userExitStore, enc, hub, ssrfOpts.AllowLoopback).
		WithBillingStore(billingStore)

	// 4. RateLimit service (SpeedMonitor + dynamic ratelimit.push bridge).
	rlSvc := ratelimit.NewService(rlStore, &hubRateLimitPusher{hub: hub})

	// 5. Billing service (multi-package carpooling + confirmed delta upsert/remove + RateLimitHook).
	pkgHook := &delegatingRateLimitHook{base: rlSvc}
	billingSvc := billing.NewService(
		billingStore,
		newHubBillingPusher(db, hub, compiler).withServerStore(serverStore),
		billing.WithRateLimitHook(pkgHook),
	)
	compiler.SetOnFullSyncApplied(func(ctx context.Context, serverID int64, version int64) {
		if err := billingSvc.AcknowledgeServerConfigVersion(ctx, serverID, version, true); err != nil {
			logger.Warn("Subseek 全量同步确认回写计费状态失败", "server_id", serverID, "version", version, "error", err)
		}
	})
	hub.OnConfigSyncResult(func(serverID int64, res agenthub.ConfigSyncResultPayload) {
		if bgCtx.Err() != nil || !res.OK || res.Version <= 0 {
			return
		}
		cbCtx, cancel := context.WithTimeout(bgCtx, 5*time.Second)
		defer cancel()
		if err := billingSvc.AcknowledgeServerConfigVersion(cbCtx, serverID, res.Version, false); err != nil {
			logger.Warn("Subseek 配置确认回写计费状态失败", "server_id", serverID, "version", res.Version, "error", err)
		}
	})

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
		raw, ver, _, cerr := compiler.BuildFullServerXrayConfigWithHash(ctx, serverID)
		if cerr != nil {
			return nil, cerr
		}
		rlSnap, _ := buildRateLimitSnapshotForServer(ctx, rlSvc, serverID)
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

	// 9. Auto-sync compiled full config and replay durable revocation tombstones when an online agent heartbeats.
	var revokeReplayMu sync.Mutex
	revokeReplayInFlight := make(map[int64]bool)
	tryAcquireRevokeReplay := func(serverID int64) bool {
		revokeReplayMu.Lock()
		defer revokeReplayMu.Unlock()
		if revokeReplayInFlight[serverID] {
			return false
		}
		revokeReplayInFlight[serverID] = true
		return true
	}
	releaseRevokeReplay := func(serverID int64) {
		revokeReplayMu.Lock()
		delete(revokeReplayInFlight, serverID)
		revokeReplayMu.Unlock()
	}
	hub.OnHeartbeat(func(serverID int64, hb agenthub.HeartbeatPayload) {
		if bgCtx.Err() != nil {
			return
		}
		go func() {
			if bgCtx.Err() != nil {
				return
			}
			compiler.maybeAutoSyncOnHeartbeat(bgCtx, serverID, hb)
			if bgCtx.Err() != nil || !tryAcquireRevokeReplay(serverID) {
				return
			}
			defer releaseRevokeReplay(serverID)
			rctx, cancel := context.WithTimeout(bgCtx, 10*time.Second)
			defer cancel()
			if rerr := billingSvc.ReplayPendingRevocations(rctx, serverID); rerr != nil && !errors.Is(rerr, agenthub.ErrSyncQueuedOffline) {
				logger.Warn("Subseek 离线撤销墓碑重放失败", "server_id", serverID, "error", rerr)
			}
		}()
	})

	// 10. Three-way stats.report ingestion loop:
	//     (a) billingSvc.ApplyStatsReport -> accumulate billed bytes & instant delta.remove_users on exhaustion
	//     (b) rlSvc.EvaluateSpeedReport   -> SpeedMonitor sustained/burst throttling + ratelimit.push
	//     (c) ledgerSvc.IngestStatsReport -> 8-dim daily ledger + IP hops + NIC reconciliation
	//     Executed synchronously inside SQLServerStore.RunInStatsTx so stats.report_ack and
	//     ReportID claiming happen atomically strictly after billing, rate-limit, and ledger commit,
	//     while wsReadPump stays free to receive xray.config.sync_result replies without deadlock.
	hub.OnStatsReportE(func(ctx context.Context, serverID int64, report agenthub.StatsReportPayload) error {
		if bgCtx.Err() != nil {
			return bgCtx.Err()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		winStart := unixTimeOrNow(report.WindowStart)
		winEnd := unixTimeOrNow(report.WindowEnd)
		// Preserve outer RunInStatsTx context when present so post-commit hooks registered
		// via storage.OnTxCommit are not canceled when this callback returns before tx.Commit().
		cbCtx := ctx
		if storage.TxCommitHooksFromContext(ctx) == nil {
			var cancel context.CancelFunc
			cbCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
		}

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
		}

		ledgerInboundDeltas := make([]ledger.InboundDelta, 0, len(report.InboundDeltas))
		for _, inb := range report.InboundDeltas {
			ledgerInboundDeltas = append(ledgerInboundDeltas, ledger.InboundDelta{
				Tag:       inb.Tag,
				UpBytes:   inb.UpBytes,
				DownBytes: inb.DownBytes,
			})
		}

		srvRole := ""
		if srv, serr := serverStore.GetServerByID(cbCtx, serverID); serr == nil && srv != nil {
			srvRole = srv.Role
		}

		applyRes, berr := billingSvc.ApplyStatsReport(cbCtx, billing.StatsReport{
			ServerID:    serverID,
			ServerRole:  srvRole,
			WindowStart: winStart,
			WindowEnd:   winEnd,
			UserDeltas:  billingDeltas,
		})
		if berr != nil {
			logger.Warn("Subseek 计费统计摄入失败", "server_id", serverID, "error", berr)
			return berr
		}

		ledgerUserDeltas := make([]ledger.UserDelta, 0, len(report.UserDeltas))
		if applyRes != nil && len(applyRes.SettledDeltas) == len(report.UserDeltas) {
			for i, u := range report.UserDeltas {
				sd := applyRes.SettledDeltas[i]
				ledgerUserDeltas = append(ledgerUserDeltas, ledger.UserDelta{
					Email:          sd.Email,
					Username:       sd.Username,
					UserPackageID:  sd.UserPackageID,
					InboundTag:     sd.InboundTag,
					ForwardChainID: report.ForwardChainID,
					UpBytes:        sd.UpBytes,
					DownBytes:      sd.DownBytes,
					BilledBytes:    sd.BilledBytes,
					BilledKnown:    sd.BilledKnown,
					Unattributed:   sd.Unattributed,
					PeakUpBPS:      u.PeakUpBps,
					PeakDownBPS:    u.PeakDownBps,
					ActiveConns:    u.ActiveConns,
					OnlineIPs:      append([]string(nil), u.OnlineIPs...),
				})
			}
		} else {
			for i, u := range report.UserDeltas {
				bd := billingDeltas[i]
				ledgerUserDeltas = append(ledgerUserDeltas, ledger.UserDelta{
					Email:          bd.Email,
					InboundTag:     bd.InboundTag,
					ForwardChainID: report.ForwardChainID,
					UpBytes:        bd.UpBytes,
					DownBytes:      bd.DownBytes,
					PeakUpBPS:      u.PeakUpBps,
					PeakDownBPS:    u.PeakDownBps,
					ActiveConns:    u.ActiveConns,
					OnlineIPs:      append([]string(nil), u.OnlineIPs...),
				})
			}
		}

		if _, rerr := rlSvc.EvaluateSpeedReport(cbCtx, ratelimit.SpeedReport{
			ServerID:    serverID,
			WindowStart: winStart,
			WindowEnd:   winEnd,
			Samples:     speedSamples,
		}); rerr != nil {
			logger.Warn("Subseek 自动限速判定失败", "server_id", serverID, "error", rerr)
			return rerr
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
			return lerr
		}
		return nil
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
	handler.SetDefaultProxyBuilder(makeNodesyncProxyBridge(inboundStore))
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
