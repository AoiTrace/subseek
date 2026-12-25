package nodesync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AoiTrace/subseek/internal/agenthub"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

// ErrRoutedExitNoAuthorizedInbound is returned when a non-silent routed exit has no authorized
// enabled inbound (or valid credential) to project into a client node.
var ErrRoutedExitNoAuthorizedInbound = errors.New("no authorized enabled inbound found for routed exit")

// Syncer maintains bidirectional consistency between xray_inbounds/user_exits and storage.nodes.
type Syncer struct {
	repo          *storage.TrafficRepository
	inbounds      xraywizard.InboundStore
	servers       agenthub.ServerStore
	userExits     xraywizard.UserExitStore
	entryResolver EntryResolver
}

// NewSyncer constructs a Syncer backed by TrafficRepository, InboundStore, ServerStore, and optional UserExitStore.
func NewSyncer(
	repo *storage.TrafficRepository,
	inbounds xraywizard.InboundStore,
	servers agenthub.ServerStore,
	userExits xraywizard.UserExitStore,
) *Syncer {
	return &Syncer{
		repo:      repo,
		inbounds:  inbounds,
		servers:   servers,
		userExits: userExits,
	}
}

// WithEntryResolver configures optional forward-chain entry rewriting for generated nodes and URIs.
func (s *Syncer) WithEntryResolver(resolver EntryResolver) *Syncer {
	s.entryResolver = resolver
	return s
}

func (s *Syncer) resolveAdminUsername(ctx context.Context) string {
	var username string
	err := s.repo.DB().QueryRowContext(ctx,
		`SELECT username FROM users WHERE LOWER(role) = 'admin' ORDER BY created_at ASC, username ASC LIMIT 1`,
	).Scan(&username)
	if err == nil && strings.TrimSpace(username) != "" {
		return strings.TrimSpace(username)
	}
	return "admin"
}

func dbHasTable(ctx context.Context, db *sql.DB, table string) bool {
	if db == nil {
		return false
	}
	var name string
	err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name)
	return err == nil && name != ""
}

func dbHasTableColumn(ctx context.Context, db *sql.DB, table, col string) bool {
	if db == nil {
		return false
	}
	var query string
	switch table {
	case "packages":
		query = `PRAGMA table_info(packages)`
	case "user_packages":
		query = `PRAGMA table_info(user_packages)`
	case "package_node_settings":
		query = `PRAGMA table_info(package_node_settings)`
	case "xray_inbounds":
		query = `PRAGMA table_info(xray_inbounds)`
	case "servers":
		query = `PRAGMA table_info(servers)`
	default:
		return false
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, ctype string
		var def sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &def, &pk); err == nil {
			if strings.EqualFold(name, col) {
				return true
			}
		}
	}
	return false
}

type inboundAuthQueryFilter struct {
	Username          string
	UserPackageID     int64
	ServerID          int64
	InboundID         int64
	PackageID         int64
	InboundAlreadySet bool // true when caller already joins xray_inbounds i
}

// buildInboundAuthSQL constructs the single authoritative SQL JOIN + WHERE predicate shared by
// Syncer.lookupCredentialForInbound and ListUserInboundURIs (R-11).
func buildInboundAuthSQL(ctx context.Context, db *sql.DB, f inboundAuthQueryFilter) (joinSQL string, whereSQL string, args []any, ok bool) {
	if !dbHasTable(ctx, db, "user_packages") || !dbHasTable(ctx, db, "packages") {
		return "", "", nil, false
	}
	hasPNS := dbHasTable(ctx, db, "package_node_settings")
	hasInb := dbHasTable(ctx, db, "xray_inbounds")
	hasBindAll := dbHasTableColumn(ctx, db, "packages", "bind_all_nodes")
	hasPkgEnabled := dbHasTableColumn(ctx, db, "packages", "enabled")
	hasPkgLimit := dbHasTableColumn(ctx, db, "packages", "traffic_limit_bytes")
	hasExpires := dbHasTableColumn(ctx, db, "user_packages", "expires_at")
	hasUpLimit := dbHasTableColumn(ctx, db, "user_packages", "traffic_limit_bytes")
	hasUpBilled := dbHasTableColumn(ctx, db, "user_packages", "traffic_billed")
	hasInbEnabled := hasInb && dbHasTableColumn(ctx, db, "xray_inbounds", "enabled")
	hasServers := dbHasTable(ctx, db, "servers")
	hasSrvRole := hasServers && dbHasTableColumn(ctx, db, "servers", "role")
	hasSrvXrayMode := hasServers && dbHasTableColumn(ctx, db, "servers", "xray_mode")

	var joins []string
	var joinArgs []any
	checkInbound := f.InboundAlreadySet || (hasInb && f.InboundID > 0)
	if !f.InboundAlreadySet && hasInb && f.InboundID > 0 {
		joins = append(joins, `JOIN xray_inbounds i ON i.id = ?`)
		joinArgs = append(joinArgs, f.InboundID)
	}
	if !f.InboundAlreadySet && checkInbound && hasServers && (hasSrvRole || hasSrvXrayMode) {
		joins = append(joins, `LEFT JOIN servers s ON s.id = i.server_id`)
	}

	authClause := "0 = 1"
	if hasPNS {
		if f.InboundAlreadySet {
			joins = append(joins, `LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = i.id`)
		} else if f.InboundID > 0 {
			joins = append(joins, `LEFT JOIN package_node_settings pns ON pns.package_id = p.id AND pns.inbound_id = ?`)
			joinArgs = append(joinArgs, f.InboundID)
		}
		if hasBindAll {
			authClause = `(COALESCE(p.bind_all_nodes, 0) = 1 OR pns.id IS NOT NULL) AND (pns.id IS NULL OR pns.enabled = 1)`
		} else {
			authClause = `pns.id IS NOT NULL AND pns.enabled = 1`
		}
	} else if hasBindAll {
		authClause = `COALESCE(p.bind_all_nodes, 0) = 1`
	}

	var conditions []string
	var whereArgs []any
	conditions = append(conditions, `up.status IN ('active', 'degraded')`)
	if hasPkgEnabled {
		conditions = append(conditions, `p.enabled = 1`)
	}
	if checkInbound && hasInbEnabled {
		conditions = append(conditions, `i.enabled = 1`)
	}
	if checkInbound && hasServers && (hasSrvRole || hasSrvXrayMode) {
		if !f.InboundAlreadySet {
			conditions = append(conditions, `(s.id IS NOT NULL OR NOT EXISTS (SELECT 1 FROM servers LIMIT 1))`)
		}
		if hasSrvRole {
			conditions = append(conditions, `COALESCE(s.role, 'full') NOT IN ('monitor_only', 'lite_landing')`)
		}
		if hasSrvXrayMode {
			conditions = append(conditions, `COALESCE(s.xray_mode, 'embedded') != 'disabled'`)
		}
	}
	if hasExpires {
		nowUTC := time.Now().UTC().Format("2006-01-02 15:04:05")
		conditions = append(conditions, `(up.expires_at IS NULL OR up.expires_at = '' OR datetime(up.expires_at) > datetime(?))`)
		whereArgs = append(whereArgs, nowUTC)
	}
	if hasUpBilled && hasUpLimit {
		if hasPkgLimit {
			conditions = append(conditions, `(CASE WHEN COALESCE(up.traffic_limit_bytes, 0) > 0 THEN up.traffic_limit_bytes ELSE COALESCE(p.traffic_limit_bytes, 0) END = 0 OR COALESCE(up.traffic_billed, 0) < CASE WHEN COALESCE(up.traffic_limit_bytes, 0) > 0 THEN up.traffic_limit_bytes ELSE COALESCE(p.traffic_limit_bytes, 0) END)`)
		} else {
			conditions = append(conditions, `(COALESCE(up.traffic_limit_bytes, 0) = 0 OR COALESCE(up.traffic_billed, 0) < up.traffic_limit_bytes)`)
		}
	}
	if u := strings.TrimSpace(f.Username); u != "" {
		conditions = append(conditions, `up.username = ?`)
		whereArgs = append(whereArgs, u)
	}
	if f.UserPackageID > 0 {
		conditions = append(conditions, `up.id = ?`)
		whereArgs = append(whereArgs, f.UserPackageID)
	}
	if f.ServerID > 0 && (f.InboundAlreadySet || (hasInb && f.InboundID > 0)) {
		conditions = append(conditions, `i.server_id = ?`)
		whereArgs = append(whereArgs, f.ServerID)
	}
	if f.InboundAlreadySet && f.InboundID > 0 {
		conditions = append(conditions, `i.id = ?`)
		whereArgs = append(whereArgs, f.InboundID)
	}
	if f.PackageID > 0 {
		conditions = append(conditions, `up.package_id = ?`)
		whereArgs = append(whereArgs, f.PackageID)
	}
	conditions = append(conditions, authClause)

	args = append(joinArgs, whereArgs...)
	return strings.Join(joins, "\n\t\t"), strings.Join(conditions, " AND "), args, true
}

func (s *Syncer) hasAnyUserPackages(ctx context.Context, username string) bool {
	if !dbHasTable(ctx, s.repo.DB(), "user_packages") {
		return false
	}
	var count int
	err := s.repo.DB().QueryRowContext(ctx, `SELECT COUNT(1) FROM user_packages WHERE username = ?`, username).Scan(&count)
	return err == nil && count > 0
}

func hydrateWireGuardCredential(ctx context.Context, db *sql.DB, inboundID int64, protocol, settingsJSON string, cred *UserCredential, userPkgID int64) error {
	if normalizeProtocol(protocol) != "wireguard" || db == nil || inboundID <= 0 || cred == nil {
		return nil
	}
	email := strings.TrimSpace(cred.Email)
	if email == "" {
		if cred.RequireAllocatedPeer {
			return fmt.Errorf("%w: missing credential email for managed wireguard inbound %d", ErrWireGuardAllocationFailed, inboundID)
		}
		return nil
	}
	alloc, err := xraywizard.GetWireGuardPeerAllocationDB(ctx, db, inboundID, email)
	if errors.Is(err, sql.ErrNoRows) {
		if cred.Password != "" {
			settings := parseJSONObject(settingsJSON)
			addrs := getStringSlice(settings, "address")
			if len(addrs) == 0 {
				addrs = []string{"10.0.0.1/24"}
			}
			alloc, err = xraywizard.AllocateOrGetWireGuardPeerDB(ctx, db, inboundID, addrs, email, userPkgID, cred.Password)
		} else if cred.RequireAllocatedPeer {
			return fmt.Errorf("%w: no persisted peer and empty secret for inbound %d email %s", ErrWireGuardAllocationFailed, inboundID, email)
		}
	}
	if err != nil || alloc == nil {
		if cred.RequireAllocatedPeer {
			if err != nil {
				return fmt.Errorf("%w: inbound %d email %s: %w", ErrWireGuardAllocationFailed, inboundID, email, err)
			}
			return fmt.Errorf("%w: empty allocation for inbound %d email %s", ErrWireGuardAllocationFailed, inboundID, email)
		}
		return nil
	}
	if alloc.AllocatedIPv4 != "" {
		cred.AllocatedIP = alloc.AllocatedIPv4
	} else {
		cred.AllocatedIP = alloc.AllocatedIPv6
	}
	cred.AllocatedAllowedIPs = append([]string(nil), alloc.AllowedIPs...)
	cred.ClientPrivateKey = alloc.ClientPrivateKey
	return nil
}

func (s *Syncer) lookupCredentialForInbound(ctx context.Context, username string, inboundID int64, userPkgID *int64) (UserCredential, int64, bool) {
	f := inboundAuthQueryFilter{
		Username:  username,
		InboundID: inboundID,
	}
	if userPkgID != nil && *userPkgID > 0 {
		f.UserPackageID = *userPkgID
	}
	joinSQL, whereSQL, args, ok := buildInboundAuthSQL(ctx, s.repo.DB(), f)
	if !ok {
		return UserCredential{}, 0, false
	}

	query := `
		SELECT up.id, up.credential_email, up.credential_uuid, up.credential_secret
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		` + joinSQL + `
		WHERE ` + whereSQL + `
		ORDER BY CASE WHEN up.status = 'active' THEN 0 ELSE 1 END, up.id ASC
		LIMIT 1`

	var pkgID int64
	var emailVal, uuidVal, secretVal string
	if err := s.repo.DB().QueryRowContext(ctx, query, args...).Scan(&pkgID, &emailVal, &uuidVal, &secretVal); err != nil {
		return UserCredential{}, 0, false
	}
	return UserCredential{
		Email:                emailVal,
		UUID:                 uuidVal,
		Password:             secretVal,
		PSK:                  secretVal,
		Username:             emailVal,
		RequireAllocatedPeer: true,
	}, pkgID, true
}

func (s *Syncer) findNodeByManagedInbound(ctx context.Context, inboundID int64) (*storage.Node, error) {
	var id int64
	var username string
	err := s.repo.DB().QueryRowContext(ctx,
		`SELECT id, username FROM nodes WHERE managed_inbound_id = ? ORDER BY id ASC LIMIT 1`,
		inboundID,
	).Scan(&id, &username)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	n, err := s.repo.GetNode(ctx, id, username)
	if errors.Is(err, storage.ErrNodeNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func (s *Syncer) findNodeByRoutedExit(ctx context.Context, exitID int64) (*storage.Node, error) {
	var id int64
	var username string
	err := s.repo.DB().QueryRowContext(ctx,
		`SELECT id, username FROM nodes WHERE routed_user_exit_id = ? ORDER BY id ASC LIMIT 1`,
		exitID,
	).Scan(&id, &username)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	n, err := s.repo.GetNode(ctx, id, username)
	if errors.Is(err, storage.ErrNodeNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func (s *Syncer) ensureUniqueNodeName(ctx context.Context, username, base string, excludeID int64) string {
	candidate := strings.TrimSpace(base)
	if candidate == "" {
		candidate = "managed-node"
	}
	exists, err := s.repo.CheckNodeNameExists(ctx, candidate, username, excludeID)
	if err != nil || !exists {
		return candidate
	}
	for i := 2; ; i++ {
		next := fmt.Sprintf("%s-%d", candidate, i)
		exists, err := s.repo.CheckNodeNameExists(ctx, next, username, excludeID)
		if err != nil || !exists {
			return next
		}
	}
}

func ensureTagsContain(existing []string, required ...string) []string {
	out := make([]string, 0, len(existing)+len(required))
	seen := make(map[string]struct{}, len(existing)+len(required))
	for _, t := range existing {
		trimmed := strings.TrimSpace(t)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	for _, req := range required {
		trimmed := strings.TrimSpace(req)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

// SyncInbound idempotently upserts the managed node row corresponding to inboundID.
// When updating an existing managed node, admin-edited tags (ensuring server name tag stays present),
// flag prefix, probe_enabled, chain_proxy_node_id, and relay_group_* are strictly preserved.
func (s *Syncer) SyncInbound(ctx context.Context, inboundID int64) error {
	if s == nil || s.repo == nil || s.inbounds == nil || s.servers == nil {
		return errors.New("nodesync: syncer not initialized")
	}
	inb, err := s.inbounds.GetInbound(ctx, inboundID)
	if err != nil {
		if errors.Is(err, xraywizard.ErrInboundNotFound) {
			return s.RemoveInboundNodes(ctx, inboundID)
		}
		return fmt.Errorf("load inbound %d: %w", inboundID, err)
	}
	srv, err := s.servers.GetServerByID(ctx, inb.ServerID)
	if err != nil {
		if errors.Is(err, agenthub.ErrServerNotFound) {
			return s.RemoveInboundNodes(ctx, inboundID)
		}
		return fmt.Errorf("load server %d: %w", inb.ServerID, err)
	}
	if !storage.ServerSupportsXray(srv.Role, srv.XrayMode) {
		return s.RemoveInboundNodes(ctx, inboundID)
	}

	adminUser := s.resolveAdminUsername(ctx)
	existing, err := s.findNodeByManagedInbound(ctx, inb.ID)
	if err != nil {
		return fmt.Errorf("find managed node for inbound %d: %w", inb.ID, err)
	}

	baseName := strings.TrimSpace(inb.Remark)
	if baseName == "" {
		if strings.TrimSpace(srv.Name) != "" {
			baseName = strings.TrimSpace(srv.Name) + "-" + inb.Tag
		} else {
			baseName = inb.Tag
		}
	}
	var nodeName string
	var excludeID int64
	if existing != nil {
		excludeID = existing.ID
		// Preserve admin-customized name and flag emoji prefix if present.
		nodeName = existing.NodeName
		if strings.TrimSpace(nodeName) == "" {
			nodeName = baseName
		}
	} else {
		nodeName = s.ensureUniqueNodeName(ctx, adminUser, baseName, excludeID)
	}

	host := srv.Host
	port := inb.Port
	if s.entryResolver != nil {
		if eHost, ePort, rewritten := s.entryResolver(ctx, inb.ID, host, port); rewritten {
			if strings.TrimSpace(eHost) != "" {
				host = strings.TrimSpace(eHost)
			}
			if ePort > 0 {
				port = ePort
			}
		}
	}

	cred, credPkgID, _ := s.lookupCredentialForInbound(ctx, adminUser, inb.ID, nil)
	if credPkgID > 0 {
		cred.RequireAllocatedPeer = true
	}
	if err := hydrateWireGuardCredential(ctx, s.repo.DB(), inb.ID, inb.Protocol, inb.SettingsJSON, &cred, credPkgID); err != nil {
		if existing != nil && errors.Is(err, ErrWireGuardAllocationFailed) {
			_ = s.repo.DeleteNodeForSync(ctx, existing.ID, existing.Username)
		}
		return fmt.Errorf("hydrate wireguard credential for inbound %d: %w", inb.ID, err)
	}
	spec := InboundProxySpec{
		InboundID:       inb.ID,
		ServerID:        inb.ServerID,
		Tag:             inb.Tag,
		Remark:          inb.Remark,
		Name:            nodeName,
		Host:            host,
		Port:            port,
		PortRange:       inb.PortRange,
		Protocol:        inb.Protocol,
		Transport:       inb.Transport,
		Security:        inb.Security,
		SettingsJSON:    inb.SettingsJSON,
		StreamJSON:      inb.StreamJSON,
		SelfStealDomain: inb.SelfStealDomain,
		Credential:      cred,
	}

	proxyMap, err := BuildClashProxy(spec)
	if err != nil {
		return fmt.Errorf("build clash proxy for inbound %d: %w", inb.ID, err)
	}
	clashJSONBytes, err := json.Marshal(proxyMap)
	if err != nil {
		return fmt.Errorf("marshal clash proxy for inbound %d: %w", inb.ID, err)
	}
	clashJSON := string(clashJSONBytes)
	shareURI := BuildShareURI(spec)
	protocolType, _ := proxyMap["type"].(string)
	if protocolType == "" {
		protocolType = strings.ToLower(inb.Protocol)
	}

	srvID := inb.ServerID
	inbID := inb.ID

	if existing != nil {
		existing.RawURL = shareURI
		existing.NodeName = nodeName
		existing.Protocol = protocolType
		existing.ParsedConfig = clashJSON
		existing.ClashConfig = clashJSON
		existing.Enabled = inb.Enabled
		existing.Tags = ensureTagsContain(existing.Tags, srv.Name)
		if len(existing.Tags) > 0 {
			existing.Tag = existing.Tags[0]
		}
		existing.ManagedServerID = &srvID
		existing.ManagedInboundID = &inbID
		// probe_enabled, chain_proxy_node_id, relay_group_name, relay_group_node_ids,
		// probe_server, original_server are intentionally preserved from existing.
		if _, err := s.repo.UpdateNode(ctx, *existing); err != nil {
			return fmt.Errorf("update managed node %d: %w", existing.ID, err)
		}
		return nil
	}

	tags := ensureTagsContain(nil, srv.Name)
	primaryTag := "受管入站"
	if len(tags) > 0 {
		primaryTag = tags[0]
	} else {
		tags = []string{primaryTag}
	}
	node := storage.Node{
		Username:         adminUser,
		RawURL:           shareURI,
		NodeName:         nodeName,
		Protocol:         protocolType,
		ParsedConfig:     clashJSON,
		ClashConfig:      clashJSON,
		Enabled:          inb.Enabled,
		Tag:              primaryTag,
		Tags:             tags,
		ManagedServerID:  &srvID,
		ManagedInboundID: &inbID,
	}
	if _, err := s.repo.CreateNode(ctx, node); err != nil {
		return fmt.Errorf("create managed node for inbound %d: %w", inb.ID, err)
	}
	return nil
}

// RemoveInboundNodes cascades deletion of the managed node and any routed exit child nodes
// attached to inboundID, while pruning dangling chain/relay references.
func (s *Syncer) RemoveInboundNodes(ctx context.Context, inboundID int64) error {
	if s == nil || s.repo == nil {
		return errors.New("nodesync: syncer not initialized")
	}
	return s.deleteNodesWhere(ctx,
		`SELECT id, username FROM nodes WHERE managed_inbound_id = ? OR routed_parent_inbound_id = ?`,
		inboundID, inboundID,
	)
}

// RemoveServerNodes removes all managed nodes and routed exit child nodes belonging to serverID.
func (s *Syncer) RemoveServerNodes(ctx context.Context, serverID int64) error {
	if s == nil || s.repo == nil {
		return errors.New("nodesync: syncer not initialized")
	}
	return s.deleteNodesWhere(ctx,
		`SELECT id, username FROM nodes WHERE managed_server_id = ? OR routed_parent_inbound_id IN (SELECT id FROM xray_inbounds WHERE server_id = ?)`,
		serverID, serverID,
	)
}

// SyncRoutedExitNode maintains a virtual routed-exit child node when silent_bind == false.
// If the exit is deleted or changed to silent_bind == true, the virtual node is removed.
func (s *Syncer) SyncRoutedExitNode(ctx context.Context, exitID int64) error {
	if s == nil || s.repo == nil || s.userExits == nil {
		return errors.New("nodesync: syncer userExits store not configured")
	}
	exit, err := s.userExits.GetUserExit(ctx, exitID)
	if err != nil {
		if errors.Is(err, xraywizard.ErrUserExitNotFound) {
			return s.RemoveRoutedExitNode(ctx, exitID)
		}
		return fmt.Errorf("load user exit %d: %w", exitID, err)
	}
	if exit.SilentBind {
		return s.RemoveRoutedExitNode(ctx, exitID)
	}

	adminUser := s.resolveAdminUsername(ctx)
	var parentInb *xraywizard.InboundRecord
	var parentSrv *agenthub.ServerRecord
	var selectedCred UserCredential
	var selectedPkgID int64
	if s.inbounds != nil {
		var querySrvID int64
		if exit.ServerID != nil && *exit.ServerID > 0 {
			querySrvID = *exit.ServerID
		}
		if list, lerr := s.inbounds.ListInbounds(ctx, querySrvID); lerr == nil && len(list) > 0 {
			for i := range list {
				cand := &list[i]
				if !cand.Enabled {
					continue
				}
				if cred, pkgID, ok := s.lookupCredentialForInbound(ctx, exit.Username, cand.ID, exit.UserPackageID); ok {
					parentInb = cand
					selectedCred = cred
					selectedPkgID = pkgID
					break
				}
			}
			// Fallback ONLY for pure admin exits without any user_packages rows.
			if parentInb == nil && exit.UserPackageID == nil && exit.Username == adminUser && !s.hasAnyUserPackages(ctx, exit.Username) {
				for i := range list {
					cand := &list[i]
					if !cand.Enabled {
						continue
					}
					parentInb = cand
					break
				}
			}
		}
	}
	if parentInb != nil && s.servers != nil {
		if srv, serr := s.servers.GetServerByID(ctx, parentInb.ServerID); serr == nil && storage.ServerSupportsXray(srv.Role, srv.XrayMode) {
			parentSrv = srv
		}
	}
	if parentInb == nil || parentSrv == nil {
		_ = s.RemoveRoutedExitNode(ctx, exit.ID)
		return fmt.Errorf("%w: exit %d (%s)", ErrRoutedExitNoAuthorizedInbound, exit.ID, exit.Username)
	}

	existing, err := s.findNodeByRoutedExit(ctx, exit.ID)
	if err != nil {
		return fmt.Errorf("find routed exit node %d: %w", exit.ID, err)
	}

	baseLabel := strings.TrimSpace(exit.Name)
	if baseLabel == "" {
		baseLabel = exit.OutboundTag
	}
	baseName := fmt.Sprintf("路由出站·%s·%s", exit.Username, baseLabel)
	if existing != nil && strings.TrimSpace(existing.NodeName) != "" {
		baseName = existing.NodeName
	} else {
		baseName = s.ensureUniqueNodeName(ctx, adminUser, baseName, 0)
	}

	host := parentSrv.Host
	port := parentInb.Port
	if s.entryResolver != nil {
		if eHost, ePort, rewritten := s.entryResolver(ctx, parentInb.ID, host, port); rewritten {
			if strings.TrimSpace(eHost) != "" {
				host = strings.TrimSpace(eHost)
			}
			if ePort > 0 {
				port = ePort
			}
		}
	}
	if selectedPkgID > 0 || exit.UserPackageID != nil {
		selectedCred.RequireAllocatedPeer = true
	}
	if err := hydrateWireGuardCredential(ctx, s.repo.DB(), parentInb.ID, parentInb.Protocol, parentInb.SettingsJSON, &selectedCred, selectedPkgID); err != nil {
		_ = s.RemoveRoutedExitNode(ctx, exit.ID)
		return fmt.Errorf("hydrate wireguard credential for exit %d: %w", exit.ID, err)
	}
	spec := InboundProxySpec{
		InboundID:       parentInb.ID,
		ServerID:        parentInb.ServerID,
		Tag:             parentInb.Tag,
		Name:            baseName,
		Host:            host,
		Port:            port,
		PortRange:       parentInb.PortRange,
		Protocol:        parentInb.Protocol,
		Transport:       parentInb.Transport,
		Security:        parentInb.Security,
		SettingsJSON:    parentInb.SettingsJSON,
		StreamJSON:      parentInb.StreamJSON,
		SelfStealDomain: parentInb.SelfStealDomain,
		Credential:      selectedCred,
	}
	proxyMap, perr := BuildClashProxy(spec)
	if perr != nil {
		_ = s.RemoveRoutedExitNode(ctx, exit.ID)
		return fmt.Errorf("build routed exit proxy for exit %d: %w", exit.ID, perr)
	}
	proxyMap["routed-exit-tag"] = exit.OutboundTag
	proxyMap["routed-exit-type"] = exit.ExitType
	proxyMap["routed-exit-user"] = exit.Username
	clashJSONBytes, merr := json.Marshal(proxyMap)
	if merr != nil {
		_ = s.RemoveRoutedExitNode(ctx, exit.ID)
		return fmt.Errorf("marshal routed exit proxy for exit %d: %w", exit.ID, merr)
	}
	clashJSON := string(clashJSONBytes)
	protocol, _ := proxyMap["type"].(string)
	shareURI := BuildShareURI(spec)

	srvIDVal := parentInb.ServerID
	srvIDPtr := &srvIDVal
	parentInbIDVal := parentInb.ID
	parentInbID := &parentInbIDVal
	exitIDVal := exit.ID
	srvName := parentSrv.Name

	if existing != nil {
		existing.RawURL = shareURI
		existing.NodeName = baseName
		existing.Protocol = protocol
		existing.ParsedConfig = clashJSON
		existing.ClashConfig = clashJSON
		existing.Enabled = exit.Enabled
		existing.Tags = ensureTagsContain(existing.Tags, srvName, "路由出站", exit.Username)
		if len(existing.Tags) > 0 {
			existing.Tag = existing.Tags[0]
		}
		existing.ManagedServerID = srvIDPtr
		existing.ManagedInboundID = nil
		existing.RoutedParentInboundID = parentInbID
		existing.RoutedUserExitID = &exitIDVal
		if _, err := s.repo.UpdateNode(ctx, *existing); err != nil {
			return fmt.Errorf("update routed exit node %d: %w", existing.ID, err)
		}
		return nil
	}

	tags := ensureTagsContain(nil, "路由出站", srvName, exit.Username)
	node := storage.Node{
		Username:              adminUser,
		RawURL:                shareURI,
		NodeName:              baseName,
		Protocol:              protocol,
		ParsedConfig:          clashJSON,
		ClashConfig:           clashJSON,
		Enabled:               exit.Enabled,
		Tag:                   tags[0],
		Tags:                  tags,
		ManagedServerID:       srvIDPtr,
		RoutedParentInboundID: parentInbID,
		RoutedUserExitID:      &exitIDVal,
	}
	if _, err := s.repo.CreateNode(ctx, node); err != nil {
		return fmt.Errorf("create routed exit node for exit %d: %w", exit.ID, err)
	}
	return nil
}

// RemoveRoutedExitNode removes any virtual node associated with exitID.
func (s *Syncer) RemoveRoutedExitNode(ctx context.Context, exitID int64) error {
	if s == nil || s.repo == nil {
		return errors.New("nodesync: syncer not initialized")
	}
	return s.deleteNodesWhere(ctx, `SELECT id, username FROM nodes WHERE routed_user_exit_id = ?`, exitID)
}

func (s *Syncer) deleteNodesWhere(ctx context.Context, query string, args ...any) error {
	rows, err := s.repo.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	type target struct {
		id       int64
		username string
	}
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.id, &t.username); err != nil {
			_ = rows.Close()
			return err
		}
		targets = append(targets, t)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	for _, t := range targets {
		if err := s.repo.DeleteNodeForSync(ctx, t.id, t.username); err != nil && !errors.Is(err, storage.ErrNodeNotFound) {
			return err
		}
	}
	return nil
}

// ReconcileAll idempotently reconciles all xray_inbounds and non-silent user_exits with nodes.
func (s *Syncer) ReconcileAll(ctx context.Context) error {
	if s == nil || s.repo == nil || s.inbounds == nil || s.servers == nil {
		return errors.New("nodesync: syncer not initialized")
	}
	inbs, err := s.inbounds.ListInbounds(ctx, 0)
	if err != nil {
		return fmt.Errorf("list inbounds for reconcile: %w", err)
	}
	validInbounds := make(map[int64]bool, len(inbs))
	var reconcileErrs []error
	for _, inb := range inbs {
		validInbounds[inb.ID] = true
		if err := s.SyncInbound(ctx, inb.ID); err != nil {
			reconcileErrs = append(reconcileErrs, fmt.Errorf("reconcile inbound %d: %w", inb.ID, err))
		}
	}

	// Prune orphaned managed inbound nodes.
	rows, err := s.repo.DB().QueryContext(ctx, `SELECT id, username, managed_inbound_id FROM nodes WHERE managed_inbound_id IS NOT NULL`)
	if err != nil {
		return err
	}
	type orphan struct {
		id       int64
		username string
	}
	var orphans []orphan
	for rows.Next() {
		var id, inbID int64
		var u string
		if err := rows.Scan(&id, &u, &inbID); err != nil {
			_ = rows.Close()
			return err
		}
		if !validInbounds[inbID] {
			orphans = append(orphans, orphan{id: id, username: u})
		}
	}
	_ = rows.Close()
	for _, o := range orphans {
		if err := s.repo.DeleteNodeForSync(ctx, o.id, o.username); err != nil && !errors.Is(err, storage.ErrNodeNotFound) {
			return err
		}
	}

	// Reconcile non-silent routed user exits.
	var exitErrs []error
	if s.userExits != nil {
		exits, err := s.userExits.ListUserExits(ctx, "")
		if err != nil {
			return fmt.Errorf("list user exits for reconcile: %w", err)
		}
		validExits := make(map[int64]bool, len(exits))
		for _, ex := range exits {
			if ex.SilentBind {
				continue
			}
			validExits[ex.ID] = true
			if err := s.SyncRoutedExitNode(ctx, ex.ID); err != nil {
				exitErrs = append(exitErrs, fmt.Errorf("reconcile user exit %d: %w", ex.ID, err))
			}
		}

		eRows, err := s.repo.DB().QueryContext(ctx, `SELECT id, username, routed_user_exit_id FROM nodes WHERE routed_user_exit_id IS NOT NULL`)
		if err != nil {
			return err
		}
		var exitOrphans []orphan
		for eRows.Next() {
			var id, exitID int64
			var u string
			if err := eRows.Scan(&id, &u, &exitID); err != nil {
				_ = eRows.Close()
				return err
			}
			if !validExits[exitID] {
				exitOrphans = append(exitOrphans, orphan{id: id, username: u})
			}
		}
		_ = eRows.Close()
		for _, o := range exitOrphans {
			if err := s.repo.DeleteNodeForSync(ctx, o.id, o.username); err != nil && !errors.Is(err, storage.ErrNodeNotFound) {
				return err
			}
		}
	}

	return errors.Join(append(reconcileErrs, exitErrs...)...)
}

// AddFlagsToAll detects and idempotently prepends country flag emojis to servers and managed/admin nodes.
func (s *Syncer) AddFlagsToAll(ctx context.Context, filterServerIDs []int64) (updatedServers int, updatedNodes int, err error) {
	if s == nil || s.servers == nil {
		return 0, 0, errors.New("nodesync: syncer not initialized")
	}
	allow := make(map[int64]bool, len(filterServerIDs))
	for _, id := range filterServerIDs {
		if id > 0 {
			allow[id] = true
		}
	}
	servers, err := s.servers.ListServers(ctx)
	if err != nil {
		return 0, 0, err
	}
	srvMap := make(map[int64]agenthub.ServerRecord, len(servers))
	for _, srv := range servers {
		srvMap[srv.ID] = srv
		if len(allow) > 0 && !allow[srv.ID] {
			continue
		}
		newName := EnsureFlagPrefix(srv.Name, srv.Region, srv.Host)
		if newName != srv.Name {
			srvCopy := srv
			srvCopy.Name = newName
			if err := s.servers.UpdateServer(ctx, &srvCopy); err != nil {
				return updatedServers, updatedNodes, err
			}
			srvMap[srv.ID] = srvCopy
			updatedServers++
		}
	}

	if s.repo != nil {
		adminUser := s.resolveAdminUsername(ctx)
		nodes, err := s.repo.ListNodes(ctx, adminUser)
		if err != nil {
			return updatedServers, updatedNodes, err
		}
		for _, node := range nodes {
			if len(allow) > 0 {
				if node.ManagedServerID == nil || !allow[*node.ManagedServerID] {
					continue
				}
			}
			var hints []string
			if node.ManagedServerID != nil {
				if srv, ok := srvMap[*node.ManagedServerID]; ok {
					hints = append(hints, srv.Region, srv.Name, srv.Host)
				}
			}
			if node.ClashConfig != "" {
				var cfg map[string]any
				if json.Unmarshal([]byte(node.ClashConfig), &cfg) == nil {
					if h, ok := cfg["server"].(string); ok && h != "" {
						hints = append(hints, h)
					}
				}
			}
			newName := EnsureFlagPrefix(node.NodeName, hints...)
			if newName == node.NodeName {
				continue
			}
			node.NodeName = newName
			node.ClashConfig = updateJSONNodeName(node.ClashConfig, newName)
			node.ParsedConfig = updateJSONNodeName(node.ParsedConfig, newName)
			if _, err := s.repo.UpdateNode(ctx, node); err != nil {
				return updatedServers, updatedNodes, err
			}
			updatedNodes++
		}
	}

	return updatedServers, updatedNodes, nil
}

func updateJSONNodeName(raw, name string) string {
	if strings.TrimSpace(raw) == "" {
		return raw
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return raw
	}
	m["name"] = name
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return string(b)
}
