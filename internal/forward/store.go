package forward

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AoiTrace/subseek/internal/storage"
)

// Store implements parameterized SQLite persistence for internal/forward.
type Store struct {
	db    *sql.DB
	nowFn func() time.Time
}

// NewStore wraps an initialized SQLite *sql.DB.
func NewStore(db *sql.DB) *Store {
	return &Store{
		db:    db,
		nowFn: func() time.Time { return time.Now().UTC() },
	}
}

func (s *Store) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Store) tableExistsE(ctx context.Context, db storage.DBTX, table string) (bool, error) {
	var name string
	err := db.QueryRowContext(
		ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`,
		table,
	).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return name != "", nil
}

func (s *Store) tableExists(ctx context.Context, table string) bool {
	ok, err := s.tableExistsE(ctx, storage.DBTXFromContext(ctx, s.db), table)
	return err == nil && ok
}

func (s *Store) withTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if ambient := storage.TxFromContext(ctx); ambient != nil {
		return fn(ambient)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func isNoSuchTable(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table")
}

// --- Chains ---

func scanChain(scanner interface{ Scan(dest ...any) error }) (ChainRecord, error) {
	var (
		c            ChainRecord
		nodesJSON    string
		edgesJSON    string
		hopsJSON     string
		dnsVerified  sql.NullString
		uoa, sticky  int
		allowSelf    int
		enabled      int
		lastSynced   sql.NullString
		created, upd string
	)
	err := scanner.Scan(
		&c.ID, &c.Name, &c.Mode, &c.Description,
		&nodesJSON, &edgesJSON, &hopsJSON,
		&c.EntryDomain, &c.DNSProvider, &c.DNSConfigEnc, &c.DNSRecordID, &dnsVerified,
		&c.EnginePreference, &c.RealIPMode, &uoa, &sticky, &c.StickyTTLSec,
		&allowSelf, &enabled, &c.Status, &c.LastSyncError, &lastSynced, &c.ConfigVersion,
		&created, &upd,
	)
	if err != nil {
		return ChainRecord{}, err
	}
	_ = json.Unmarshal([]byte(nodesJSON), &c.Nodes)
	_ = json.Unmarshal([]byte(edgesJSON), &c.Edges)
	_ = json.Unmarshal([]byte(hopsJSON), &c.CompiledHops)
	if c.Nodes == nil {
		c.Nodes = []CanvasNode{}
	}
	if c.Edges == nil {
		c.Edges = []CanvasEdge{}
	}
	if c.CompiledHops == nil {
		c.CompiledHops = []CompiledHop{}
	}
	c.DNSConfigured = strings.TrimSpace(c.DNSConfigEnc) != ""
	c.DNSLastVerifiedAt = parseSQLiteTimePtr(dnsVerified)
	c.UOAEnabled = uoa != 0
	c.StickyIP = sticky != 0
	c.AllowUserSelfForward = allowSelf != 0
	c.Enabled = enabled != 0
	c.LastSyncedAt = parseSQLiteTimePtr(lastSynced)
	c.CreatedAt = parseSQLiteTime(created)
	c.UpdatedAt = parseSQLiteTime(upd)
	return c, nil
}

const chainSelectCols = `
	id, name, mode, description,
	nodes_json, edges_json, compiled_hops_json,
	entry_domain, dns_provider, dns_config_enc, dns_record_id, dns_last_verified_at,
	engine_preference, real_ip_mode, uoa_enabled, sticky_ip, sticky_ttl_sec,
	allow_user_self_forward, enabled, status, last_sync_error, last_synced_at, config_version,
	created_at, updated_at`

func (s *Store) ListChains(ctx context.Context) ([]ChainRecord, error) {
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `SELECT `+chainSelectCols+` FROM forward_chains ORDER BY updated_at DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ChainRecord, 0)
	for rows.Next() {
		c, err := scanChain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) ListAuthorizedSelfForwardChains(ctx context.Context) ([]ChainRecord, error) {
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `SELECT `+chainSelectCols+` FROM forward_chains WHERE allow_user_self_forward = 1 AND enabled = 1 ORDER BY name ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ChainRecord, 0)
	for rows.Next() {
		c, err := scanChain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ResolveInboundEntry finds an enabled forward chain targeting the given xray inbound
// (by InboundID node or terminal hop matching serverHost:port) and returns the chain's
// public entry host (EntryDomain preferred, else first-hop server host) and mapped entry port.
func (s *Store) ResolveInboundEntry(ctx context.Context, inboundID int64, serverHost string, port int) (entryHost string, entryPort int, rewritten bool) {
	if s == nil || s.db == nil {
		return "", 0, false
	}
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `SELECT `+chainSelectCols+` FROM forward_chains WHERE enabled = 1 ORDER BY updated_at DESC, id ASC`)
	if err != nil {
		return "", 0, false
	}
	defer rows.Close()
	var chains []ChainRecord
	for rows.Next() {
		c, err := scanChain(rows)
		if err == nil {
			chains = append(chains, c)
		}
	}
	if len(chains) == 0 {
		return "", 0, false
	}

	srvHostByID := make(map[int64]string)
	if srvs, err := s.ListServersMeta(ctx); err == nil {
		for _, srv := range srvs {
			srvHostByID[srv.ID] = strings.TrimSpace(srv.Host)
		}
	}
	normHost := strings.TrimSpace(serverHost)

	for _, ch := range chains {
		if len(ch.CompiledHops) == 0 {
			continue
		}
		var (
			matched    bool
			targetNode string
		)
		if inboundID > 0 {
			for _, n := range ch.Nodes {
				if n.Type == NodeXrayInbound && n.InboundID == inboundID {
					matched = true
					targetNode = n.ID
					break
				}
			}
		}
		var lastHop *CompiledHop
		if matched {
			for i := range ch.CompiledHops {
				h := &ch.CompiledHops[i]
				if h.TargetNodeID == targetNode {
					lastHop = h
					break
				}
			}
		} else if normHost != "" && port > 0 {
			// Match terminal hop by serverHost:port (including port range).
			maxIdx := -1
			for i := range ch.CompiledHops {
				h := &ch.CompiledHops[i]
				if h.HopIndex > maxIdx {
					maxIdx = h.HopIndex
				}
			}
			for i := range ch.CompiledHops {
				h := &ch.CompiledHops[i]
				if h.HopIndex != maxIdx {
					continue
				}
				if !strings.EqualFold(strings.TrimSpace(h.TargetHost), normHost) {
					continue
				}
				endPort := h.TargetPort
				if h.TargetPortEnd > h.TargetPort {
					endPort = h.TargetPortEnd
				}
				if port >= h.TargetPort && port <= endPort {
					matched = true
					lastHop = h
					break
				}
			}
		}
		if !matched {
			continue
		}

		// Locate first hop (HopIndex == 0, or lowest HopIndex).
		firstHop := &ch.CompiledHops[0]
		for i := range ch.CompiledHops {
			if ch.CompiledHops[i].HopIndex < firstHop.HopIndex {
				firstHop = &ch.CompiledHops[i]
			}
		}
		host := strings.TrimSpace(ch.EntryDomain)
		if host == "" && firstHop.SourceServerID > 0 {
			host = srvHostByID[firstHop.SourceServerID]
		}
		if host == "" {
			for _, n := range ch.Nodes {
				if n.Type == NodeEntryServer && n.ServerID > 0 {
					if h := srvHostByID[n.ServerID]; h != "" {
						host = h
						break
					}
				}
			}
		}
		mappedPort := firstHop.ListenPort
		if mappedPort > 0 && firstHop.PortEnd > firstHop.ListenPort && lastHop != nil && lastHop.TargetPortEnd > lastHop.TargetPort {
			if port >= lastHop.TargetPort && port <= lastHop.TargetPortEnd {
				offset := port - lastHop.TargetPort
				if cand := firstHop.ListenPort + offset; cand <= firstHop.PortEnd {
					mappedPort = cand
				}
			}
		}
		if host == "" || mappedPort <= 0 {
			continue
		}
		return host, mappedPort, true
	}
	return "", 0, false
}

func (s *Store) GetChain(ctx context.Context, id string) (*ChainRecord, error) {
	c, err := scanChain(storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, `SELECT `+chainSelectCols+` FROM forward_chains WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Store) DeleteChain(ctx context.Context, id string) ([]int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	dirtyCaps := make(map[int64]dirtyCapability)
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT server_id FROM forward_rules WHERE chain_id = ?`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sid int64
		if err := rows.Scan(&sid); err == nil && sid > 0 {
			c := dirtyCaps[sid]
			c.forward = true
			dirtyCaps[sid] = c
		}
	}
	rows.Close()

	tRows, err := tx.QueryContext(ctx, `SELECT entry_server_id, landing_server_id FROM forward_tunnels WHERE chain_id = ?`, id)
	if err != nil {
		return nil, err
	}
	for tRows.Next() {
		var es, ls int64
		if err := tRows.Scan(&es, &ls); err == nil {
			if es > 0 {
				dirtyCaps[es] = dirtyCapability{forward: true, tunnel: true}
			}
			if ls > 0 {
				dirtyCaps[ls] = dirtyCapability{forward: true, tunnel: true}
			}
		}
	}
	tRows.Close()

	if _, err := tx.ExecContext(ctx, `DELETE FROM forward_rules WHERE chain_id = ?`, id); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM forward_tunnels WHERE chain_id = ?`, id); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM forward_link_tests WHERE chain_id = ?`, id); err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM forward_chains WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return nil, ErrNotFound
	}
	out := make([]int64, 0, len(dirtyCaps))
	for sid := range dirtyCaps {
		out = append(out, sid)
	}
	if len(dirtyCaps) > 0 {
		if err := markServersDirtyCapsTx(storage.WithTx(ctx, tx), tx, dirtyCaps, "chain_deleted"); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// SaveChainArtifacts atomically upserts a chain and replaces its compiled (non-user-owned) rules and tunnels,
// preserving historical traffic counters and monotonically bumping rule revision on matching rule IDs.
func (s *Store) SaveChainArtifacts(ctx context.Context, chain ChainRecord, rules []RuleRecord, tunnels []TunnelRecord) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		txCtx := storage.WithTx(ctx, tx)
		now := formatSQLiteTime(s.now())
		nodesJSON, err := json.Marshal(chain.Nodes)
		if err != nil {
			return err
		}
		edgesJSON, err := json.Marshal(chain.Edges)
		if err != nil {
			return err
		}
		hopsJSON, err := json.Marshal(chain.CompiledHops)
		if err != nil {
			return err
		}

		_, err = tx.ExecContext(txCtx, `
			INSERT INTO forward_chains (
				id, name, mode, description,
				nodes_json, edges_json, compiled_hops_json,
				entry_domain, dns_provider, dns_config_enc, dns_record_id, dns_last_verified_at,
				engine_preference, real_ip_mode, uoa_enabled, sticky_ip, sticky_ttl_sec,
				allow_user_self_forward, enabled, status, last_sync_error, last_synced_at, config_version,
				created_at, updated_at
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				mode = excluded.mode,
				description = excluded.description,
				nodes_json = excluded.nodes_json,
				edges_json = excluded.edges_json,
				compiled_hops_json = excluded.compiled_hops_json,
				entry_domain = excluded.entry_domain,
				engine_preference = excluded.engine_preference,
				real_ip_mode = excluded.real_ip_mode,
				uoa_enabled = excluded.uoa_enabled,
				sticky_ip = excluded.sticky_ip,
				sticky_ttl_sec = excluded.sticky_ttl_sec,
				allow_user_self_forward = excluded.allow_user_self_forward,
				enabled = excluded.enabled,
				status = excluded.status,
				config_version = excluded.config_version,
				updated_at = excluded.updated_at`,
			chain.ID, chain.Name, chain.Mode, chain.Description,
			string(nodesJSON), string(edgesJSON), string(hopsJSON),
			chain.EntryDomain, defaultStr(chain.DNSProvider, DNSProviderManual), chain.DNSConfigEnc, chain.DNSRecordID, formatNullableSQLiteTime(chain.DNSLastVerifiedAt),
			defaultStr(chain.EnginePreference, EngineAuto), defaultStr(chain.RealIPMode, RealIPNone), boolToInt(chain.UOAEnabled), boolToInt(chain.StickyIP), defaultInt(chain.StickyTTLSec, 300),
			boolToInt(chain.AllowUserSelfForward), boolToInt(chain.Enabled), defaultStr(chain.Status, StatusDraft), chain.LastSyncError, formatNullableSQLiteTime(chain.LastSyncedAt), chain.ConfigVersion,
			now, now,
		)
		if err != nil {
			return err
		}

		// Preserve traffic counters and bump revision for existing compiled rules belonging to this chain.
		type ruleCarry struct {
			up, down, billed int64
			conns            int
			revision         int64
		}
		prevRules := make(map[string]ruleCarry)
		rRows, err := tx.QueryContext(txCtx, `SELECT id, server_id, traffic_up, traffic_down, billed_bytes, active_conns, revision FROM forward_rules WHERE chain_id = ? AND owner_username = ''`, chain.ID)
		if err != nil {
			return err
		}
		dirtyCaps := make(map[int64]dirtyCapability)
		markFwd := func(sid int64) {
			if sid <= 0 {
				return
			}
			c := dirtyCaps[sid]
			c.forward = true
			dirtyCaps[sid] = c
		}
		markTun := func(sid int64) {
			if sid <= 0 {
				return
			}
			c := dirtyCaps[sid]
			c.forward = true
			c.tunnel = true
			dirtyCaps[sid] = c
		}
		for rRows.Next() {
			var rid string
			var prevSrvID int64
			var tc ruleCarry
			if err := rRows.Scan(&rid, &prevSrvID, &tc.up, &tc.down, &tc.billed, &tc.conns, &tc.revision); err == nil {
				prevRules[rid] = tc
				markFwd(prevSrvID)
			}
		}
		_ = rRows.Close()

		tRows, err := tx.QueryContext(txCtx, `SELECT entry_server_id, landing_server_id FROM forward_tunnels WHERE chain_id = ?`, chain.ID)
		if err != nil {
			return err
		}
		for tRows.Next() {
			var entryID, landID int64
			if err := tRows.Scan(&entryID, &landID); err == nil {
				markTun(entryID)
				markTun(landID)
			}
		}
		_ = tRows.Close()

		if _, err := tx.ExecContext(txCtx, `DELETE FROM forward_rules WHERE chain_id = ? AND owner_username = ''`, chain.ID); err != nil {
			return err
		}
		for _, r := range rules {
			var prevRev int64
			if tc, ok := prevRules[r.ID]; ok {
				r.TrafficUp = tc.up
				r.TrafficDown = tc.down
				r.BilledBytes = tc.billed
				r.ActiveConns = tc.conns
				prevRev = tc.revision
			}
			nextRev, nerr := s.nextRuleRevisionTx(txCtx, tx, r.ID, prevRev)
			if nerr != nil {
				return nerr
			}
			r.Revision = nextRev
			if err := s.insertRuleTx(txCtx, tx, r, now); err != nil {
				return err
			}
			markFwd(r.ServerID)
		}

		if _, err := tx.ExecContext(txCtx, `DELETE FROM forward_tunnels WHERE chain_id = ?`, chain.ID); err != nil {
			return err
		}
		for _, t := range tunnels {
			markTun(t.EntryServerID)
			markTun(t.LandingServerID)
			allowedJSON, _ := json.Marshal(t.AllowedTargets)
			bindJSON, _ := json.Marshal(t.BindForwards)
			if _, err := tx.ExecContext(txCtx, `
				INSERT INTO forward_tunnels (
					id, chain_id, name, entry_server_id, landing_server_id, entry_host, listen_addr, listen_port,
					token_hash, token_prefix, token_enc, enable_socks5_exit, local_socks5_addr,
					allowed_targets_json, bind_forwards_json, status, enabled, last_sync_error, created_at, updated_at
				) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				t.ID, chain.ID, t.Name, t.EntryServerID, t.LandingServerID, t.EntryHost, defaultStr(t.ListenAddr, "0.0.0.0"), t.ListenPort,
				t.TokenHash, t.TokenPrefix, t.TokenEnc, boolToInt(t.EnableSocks5Exit), defaultStr(t.LocalSocks5Addr, "127.0.0.1:1080"),
				string(allowedJSON), string(bindJSON), defaultStr(t.Status, "pending"), boolToInt(t.Enabled), t.LastSyncError, now, now,
			); err != nil {
				return err
			}
		}

		// R3-07: Reflect chain self-forward availability on user rules and persist dirty server markers in the same tx.
		dirtyReason := "chain_saved"
		if !chain.Enabled || !chain.AllowUserSelfForward {
			uRows, err := tx.QueryContext(txCtx, `
				SELECT DISTINCT server_id FROM forward_rules
				WHERE chain_id = ? AND (owner_username != '' OR user_package_id > 0) AND enabled = 1`, chain.ID)
			if err != nil {
				return err
			}
			var hasDisabledUserRules bool
			for uRows.Next() {
				var sid int64
				if err := uRows.Scan(&sid); err == nil && sid > 0 {
					markFwd(sid)
					hasDisabledUserRules = true
				}
			}
			_ = uRows.Close()
			if hasDisabledUserRules {
				if _, err := tx.ExecContext(txCtx, `
					UPDATE forward_rules
					SET status_reason = 'chain_self_forward_disabled', updated_at = ?
					WHERE chain_id = ? AND (owner_username != '' OR user_package_id > 0) AND enabled = 1`,
					now, chain.ID,
				); err != nil {
					return err
				}
				dirtyReason = "chain_self_forward_disabled"
			}
		} else {
			if _, err := tx.ExecContext(txCtx, `
				UPDATE forward_rules
				SET status_reason = '', updated_at = ?
				WHERE chain_id = ? AND (owner_username != '' OR user_package_id > 0) AND status_reason = 'chain_self_forward_disabled'`,
				now, chain.ID,
			); err != nil {
				return err
			}
		}

		if len(dirtyCaps) > 0 {
			if err := markServersDirtyCapsTx(txCtx, tx, dirtyCaps, dirtyReason); err != nil {
				return err
			}
		}

		return nil
	})
}

func (s *Store) UpdateChainDNS(ctx context.Context, chainID, domain, provider, cfgEnc, recordID string, verifiedAt *time.Time) error {
	now := formatSQLiteTime(time.Now().UTC())
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `
		UPDATE forward_chains
		SET entry_domain = ?, dns_provider = ?, dns_config_enc = ?, dns_record_id = ?, dns_last_verified_at = ?, updated_at = ?
		WHERE id = ?`,
		domain, defaultStr(provider, DNSProviderManual), cfgEnc, recordID, formatNullableSQLiteTime(verifiedAt), now, chainID,
	)
	return err
}

func (s *Store) UpdateChainSyncStatus(ctx context.Context, chainID, status, lastErr string, version int64, syncedAt *time.Time) error {
	now := formatSQLiteTime(time.Now().UTC())
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `
		UPDATE forward_chains
		SET status = ?, last_sync_error = ?, config_version = ?, last_synced_at = COALESCE(?, last_synced_at), updated_at = ?
		WHERE id = ?`,
		status, lastErr, version, formatNullableSQLiteTime(syncedAt), now, chainID,
	)
	return err
}

// --- Rules ---

func (s *Store) resolveRuleBillingSnapshotTx(ctx context.Context, db storage.DBTX, userPackageID int64, allowMissingPkg bool) (packageID int64, multiplier float64, billLanding bool, err error) {
	multiplier = 1.0
	if userPackageID <= 0 {
		return 0, multiplier, false, nil
	}
	hasUp, err := s.tableExistsE(ctx, db, "user_packages")
	if err != nil {
		return 0, 0, false, err
	}
	hasPkg, err := s.tableExistsE(ctx, db, "packages")
	if err != nil {
		return 0, 0, false, err
	}
	if !hasUp || !hasPkg {
		return 0, multiplier, false, nil
	}
	pkgCols, err := s.tableColumnsE(ctx, db, "packages")
	if err != nil {
		return 0, 0, false, err
	}
	multExpr := "1.0"
	if pkgCols["forward_multiplier"] {
		multExpr = "COALESCE(p.forward_multiplier, 1.0)"
	}
	billExpr := "0"
	if pkgCols["bill_landing_nodes"] {
		billExpr = "COALESCE(p.bill_landing_nodes, 0)"
	}
	var billInt int
	err = db.QueryRowContext(ctx, `
		SELECT up.package_id, `+multExpr+`, `+billExpr+`
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.id = ?`, userPackageID).Scan(&packageID, &multiplier, &billInt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if allowMissingPkg {
				return 0, 1.0, false, nil
			}
			return 0, 0, false, fmt.Errorf("%w: user_package %d not found", ErrNotFound, userPackageID)
		}
		return 0, 0, false, err
	}
	return packageID, clampMultiplier(multiplier), billInt != 0, nil
}

// nextRuleRevisionTx allocates a globally monotonic per-rule revision exceeding every
// historical row in forward_rule_revisions as well as currentRev (CA1-R02).
func (s *Store) nextRuleRevisionTx(ctx context.Context, db storage.DBTX, ruleID string, currentRev int64) (int64, error) {
	var maxHist int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) FROM forward_rule_revisions WHERE rule_id = ?`, ruleID).Scan(&maxHist); err != nil {
		return 0, err
	}
	base := maxHist
	if currentRev > base {
		base = currentRev
	}
	return base + 1, nil
}

func (s *Store) recordRuleRevisionTx(ctx context.Context, db storage.DBTX, r RuleRecord, now string) error {
	rev := r.Revision
	if rev <= 0 {
		rev = 1
	}
	pkgID, mult, billLanding, err := s.resolveRuleBillingSnapshotTx(ctx, db, r.UserPackageID, !r.Enabled)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO forward_rule_revisions (
			rule_id, revision, owner_username, user_package_id, package_id,
			chain_id, hop_index, server_id, traffic_multiplier, bill_landing_nodes, created_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, rev, r.OwnerUsername, r.UserPackageID, pkgID,
		strings.TrimSpace(r.ChainID), r.HopIndex, r.ServerID, mult, boolToInt(billLanding), now,
	)
	return err
}

// GetRuleRevision returns the immutable historical attribution snapshot for (ruleID, revision).
func (s *Store) GetRuleRevision(ctx context.Context, ruleID string, revision int64) (*RuleRevisionRecord, error) {
	if strings.TrimSpace(ruleID) == "" || revision <= 0 {
		return nil, ErrNotFound
	}
	var (
		rec     RuleRevisionRecord
		billInt int
		created string
	)
	err := storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, `
		SELECT rule_id, revision, owner_username, user_package_id, package_id,
		       chain_id, hop_index, server_id, traffic_multiplier, bill_landing_nodes, created_at
		FROM forward_rule_revisions
		WHERE rule_id = ? AND revision = ?`, ruleID, revision).Scan(
		&rec.RuleID, &rec.Revision, &rec.OwnerUsername, &rec.UserPackageID, &rec.PackageID,
		&rec.ChainID, &rec.HopIndex, &rec.ServerID, &rec.TrafficMultiplier, &billInt, &created,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rec.TrafficMultiplier = clampMultiplier(rec.TrafficMultiplier)
	rec.BillLandingNodes = billInt != 0
	rec.CreatedAt = parseSQLiteTime(created)
	return &rec, nil
}

func (s *Store) insertRuleTx(ctx context.Context, tx *sql.Tx, r RuleRecord, now string) error {
	if r.Revision <= 0 {
		r.Revision = 1
	}
	targets := r.Targets
	if len(targets) == 0 && r.TargetHost != "" {
		targets = []string{r.TargetHost}
	}
	targetsJSON, _ := json.Marshal(targets)
	var chainID any
	if strings.TrimSpace(r.ChainID) != "" {
		chainID = r.ChainID
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO forward_rules (
			id, chain_id, hop_index, server_id, owner_username, user_package_id,
			listen_addr, listen_port, port_end, target_host, targets_json, target_port, target_port_end,
			protocol, speed_limit_bps, max_conns, proxy_protocol, accept_proxy_protocol,
			real_ip_mode, uoa_enabled, sticky_ip, sticky_ttl_sec, tunnel_id,
			traffic_up, traffic_down, billed_bytes, active_conns, enabled, status_reason, remark,
			revision, created_at, updated_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, chainID, r.HopIndex, r.ServerID, r.OwnerUsername, r.UserPackageID,
		defaultStr(r.ListenAddr, "0.0.0.0"), r.ListenPort, r.PortEnd, r.TargetHost, string(targetsJSON), r.TargetPort, r.TargetPortEnd,
		defaultStr(r.Protocol, ProtoBoth), r.SpeedLimitBps, r.MaxConns, r.ProxyProtocol, boolToInt(r.AcceptProxyProtocol),
		defaultStr(r.RealIPMode, RealIPNone), boolToInt(r.UOAEnabled), boolToInt(r.StickyIP), defaultInt(r.StickyTTLSec, 300), r.TunnelID,
		r.TrafficUp, r.TrafficDown, r.BilledBytes, r.ActiveConns, boolToInt(r.Enabled), r.StatusReason, r.Remark,
		r.Revision, now, now,
	); err != nil {
		return err
	}
	return s.recordRuleRevisionTx(ctx, tx, r, now)
}

func scanRule(scanner interface{ Scan(dest ...any) error }) (RuleRecord, error) {
	var (
		r                  RuleRecord
		chainID            sql.NullString
		targetsJSON        string
		acceptPP, uoa, stk int
		enabled            int
		created, upd       string
	)
	err := scanner.Scan(
		&r.ID, &chainID, &r.HopIndex, &r.ServerID, &r.OwnerUsername, &r.UserPackageID,
		&r.ListenAddr, &r.ListenPort, &r.PortEnd, &r.TargetHost, &targetsJSON, &r.TargetPort, &r.TargetPortEnd,
		&r.Protocol, &r.SpeedLimitBps, &r.MaxConns, &r.ProxyProtocol, &acceptPP,
		&r.RealIPMode, &uoa, &stk, &r.StickyTTLSec, &r.TunnelID,
		&r.TrafficUp, &r.TrafficDown, &r.BilledBytes, &r.ActiveConns, &enabled, &r.StatusReason, &r.Remark,
		&r.Revision, &created, &upd,
	)
	if err != nil {
		return RuleRecord{}, err
	}
	if r.Revision <= 0 {
		r.Revision = 1
	}
	r.ChainID = chainID.String
	_ = json.Unmarshal([]byte(targetsJSON), &r.Targets)
	if len(r.Targets) == 0 && r.TargetHost != "" {
		r.Targets = []string{r.TargetHost}
	}
	r.AcceptProxyProtocol = acceptPP != 0
	r.UOAEnabled = uoa != 0
	r.StickyIP = stk != 0
	r.Enabled = enabled != 0
	r.CreatedAt = parseSQLiteTime(created)
	r.UpdatedAt = parseSQLiteTime(upd)
	return r, nil
}

const ruleSelectCols = `
	id, chain_id, hop_index, server_id, owner_username, user_package_id,
	listen_addr, listen_port, port_end, target_host, targets_json, target_port, target_port_end,
	protocol, speed_limit_bps, max_conns, proxy_protocol, accept_proxy_protocol,
	real_ip_mode, uoa_enabled, sticky_ip, sticky_ttl_sec, tunnel_id,
	traffic_up, traffic_down, billed_bytes, active_conns, enabled, status_reason, remark,
	revision, created_at, updated_at`

const ruleSelectColsAliased = `
	fr.id, fr.chain_id, fr.hop_index, fr.server_id, fr.owner_username, fr.user_package_id,
	fr.listen_addr, fr.listen_port, fr.port_end, fr.target_host, fr.targets_json, fr.target_port, fr.target_port_end,
	fr.protocol, fr.speed_limit_bps, fr.max_conns, fr.proxy_protocol, fr.accept_proxy_protocol,
	fr.real_ip_mode, fr.uoa_enabled, fr.sticky_ip, fr.sticky_ttl_sec, fr.tunnel_id,
	fr.traffic_up, fr.traffic_down, fr.billed_bytes, fr.active_conns, fr.enabled, fr.status_reason, fr.remark,
	fr.revision, fr.created_at, fr.updated_at`

func (s *Store) GetRule(ctx context.Context, id string) (*RuleRecord, error) {
	r, err := scanRule(storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, `SELECT `+ruleSelectCols+` FROM forward_rules WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) ListRules(ctx context.Context, chainID, ownerUsername string, serverID int64) ([]RuleRecord, error) {
	query := `SELECT ` + ruleSelectCols + ` FROM forward_rules WHERE 1=1`
	args := make([]any, 0, 3)
	if strings.TrimSpace(chainID) != "" {
		query += ` AND chain_id = ?`
		args = append(args, chainID)
	}
	if strings.TrimSpace(ownerUsername) != "" {
		query += ` AND owner_username = ?`
		args = append(args, ownerUsername)
	}
	if serverID > 0 {
		query += ` AND server_id = ?`
		args = append(args, serverID)
	}
	query += ` ORDER BY chain_id ASC, hop_index ASC, listen_port ASC, id ASC`
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RuleRecord, 0)
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// activeUserRulePredicates returns the canonical SQL predicate set shared by
// ListEnabledRulesByServer, CountUserRulesExcluding, and IsActiveUserRule so
// runtime enforcement and quota accounting never drift apart (R3-07 / R4-05).
func (s *Store) activeUserRulePredicates(ctx context.Context) (hasPkgTables bool, preds []string, args []any, allowedExpr string) {
	hasUp := s.tableExists(ctx, "user_packages")
	hasPkg := s.tableExists(ctx, "packages")
	preds = []string{
		"fr.enabled = 1",
		"fc.id IS NOT NULL AND fc.enabled = 1 AND fc.allow_user_self_forward = 1",
	}
	allowedExpr = "'[]'"
	if !hasUp || !hasPkg {
		return false, preds, nil, allowedExpr
	}
	pkgCols := s.tableColumns(ctx, "packages")
	upCols := s.tableColumns(ctx, "user_packages")
	preds = append(preds, "up.id IS NOT NULL AND up.status IN ('active', 'degraded')")
	if upCols["expires_at"] {
		preds = append(preds, "(up.expires_at IS NULL OR up.expires_at = '' OR datetime(up.expires_at) > datetime(?))")
		args = append(args, formatSQLiteTime(s.now()))
	}
	if upCols["traffic_billed"] && upCols["traffic_limit_bytes"] && pkgCols["traffic_limit_bytes"] {
		preds = append(preds, "(CASE WHEN up.traffic_limit_bytes > 0 THEN up.traffic_limit_bytes ELSE p.traffic_limit_bytes END = 0 OR up.traffic_billed < CASE WHEN up.traffic_limit_bytes > 0 THEN up.traffic_limit_bytes ELSE p.traffic_limit_bytes END)")
	}
	if pkgCols["enabled"] {
		preds = append(preds, "p.enabled = 1")
	}
	if pkgCols["allow_self_forward"] {
		preds = append(preds, "p.allow_self_forward = 1")
	}
	if pkgCols["allowed_forward_chains_json"] {
		allowedExpr = "COALESCE(p.allowed_forward_chains_json, '[]')"
	}
	return true, preds, args, allowedExpr
}

func (s *Store) ListEnabledRulesByServer(ctx context.Context, serverID int64) ([]RuleRecord, error) {
	q := storage.DBTXFromContext(ctx, s.db)
	hasPkgTables, userPreds, predArgs, allowedExpr := s.activeUserRulePredicates(ctx)

	if !hasPkgTables {
		rows, err := q.QueryContext(ctx, `
			SELECT `+ruleSelectColsAliased+`
			FROM forward_rules fr
			LEFT JOIN forward_chains fc ON fc.id = fr.chain_id
			WHERE fr.server_id = ? AND fr.enabled = 1
			  AND fr.owner_username = '' AND fr.user_package_id = 0
			  AND (fr.chain_id IS NULL OR fr.chain_id = '' OR fc.enabled = 1)
			ORDER BY fr.hop_index ASC, fr.listen_port ASC, fr.id ASC`, serverID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]RuleRecord, 0)
		for rows.Next() {
			r, err := scanRule(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}

	userConds := append([]string{"(fr.owner_username != '' OR fr.user_package_id > 0)"}, userPreds...)
	args := append([]any{serverID}, predArgs...)

	query := `
		SELECT ` + ruleSelectColsAliased + `, ` + allowedExpr + `
		FROM forward_rules fr
		LEFT JOIN forward_chains fc ON fc.id = fr.chain_id
		LEFT JOIN user_packages up ON up.id = fr.user_package_id
		LEFT JOIN packages p ON p.id = up.package_id
		WHERE fr.server_id = ? AND fr.enabled = 1
		  AND (
		      (fr.owner_username = '' AND fr.user_package_id = 0 AND (fr.chain_id IS NULL OR fr.chain_id = '' OR fc.enabled = 1))
		      OR (` + strings.Join(userConds, " AND ") + `)
		  )
		ORDER BY fr.hop_index ASC, fr.listen_port ASC, fr.id ASC`

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]RuleRecord, 0)
	for rows.Next() {
		var (
			r                  RuleRecord
			chainID            sql.NullString
			targetsJSON        string
			acceptPP, uoa, stk int
			enabled            int
			created, upd       string
			allowedChainsJSON  string
		)
		if err := rows.Scan(
			&r.ID, &chainID, &r.HopIndex, &r.ServerID, &r.OwnerUsername, &r.UserPackageID,
			&r.ListenAddr, &r.ListenPort, &r.PortEnd, &r.TargetHost, &targetsJSON, &r.TargetPort, &r.TargetPortEnd,
			&r.Protocol, &r.SpeedLimitBps, &r.MaxConns, &r.ProxyProtocol, &acceptPP,
			&r.RealIPMode, &uoa, &stk, &r.StickyTTLSec, &r.TunnelID,
			&r.TrafficUp, &r.TrafficDown, &r.BilledBytes, &r.ActiveConns, &enabled, &r.StatusReason, &r.Remark,
			&r.Revision, &created, &upd, &allowedChainsJSON,
		); err != nil {
			return nil, err
		}
		if r.Revision <= 0 {
			r.Revision = 1
		}
		r.ChainID = chainID.String
		_ = json.Unmarshal([]byte(targetsJSON), &r.Targets)
		if len(r.Targets) == 0 && r.TargetHost != "" {
			r.Targets = []string{r.TargetHost}
		}
		r.AcceptProxyProtocol = acceptPP != 0
		r.UOAEnabled = uoa != 0
		r.StickyIP = stk != 0
		r.Enabled = enabled != 0
		r.CreatedAt = parseSQLiteTime(created)
		r.UpdatedAt = parseSQLiteTime(upd)

		if r.OwnerUsername != "" || r.UserPackageID > 0 {
			if !isChainIDAllowed(r.ChainID, parseAllowedChainsJSON(allowedChainsJSON)) {
				continue
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) CreateRule(ctx context.Context, r RuleRecord) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		txCtx := storage.WithTx(ctx, tx)
		nextRev, err := s.nextRuleRevisionTx(txCtx, tx, r.ID, r.Revision-1)
		if err != nil {
			return err
		}
		r.Revision = nextRev
		if err := s.insertRuleTx(txCtx, tx, r, formatSQLiteTime(s.now())); err != nil {
			return err
		}
		return markServersDirtyTx(txCtx, tx, []int64{r.ServerID}, "rule_created")
	})
}

func (s *Store) UpdateRule(ctx context.Context, r RuleRecord) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		txCtx := storage.WithTx(ctx, tx)
		var (
			prevRev      int64
			prevServerID int64
		)
		if err := tx.QueryRowContext(txCtx, `SELECT revision, server_id FROM forward_rules WHERE id = ?`, r.ID).Scan(&prevRev, &prevServerID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		nextRev, err := s.nextRuleRevisionTx(txCtx, tx, r.ID, prevRev)
		if err != nil {
			return err
		}
		r.Revision = nextRev

		targets := r.Targets
		if len(targets) == 0 && r.TargetHost != "" {
			targets = []string{r.TargetHost}
		}
		targetsJSON, _ := json.Marshal(targets)
		var chainID any
		if strings.TrimSpace(r.ChainID) != "" {
			chainID = r.ChainID
		}
		now := formatSQLiteTime(s.now())
		res, err := tx.ExecContext(txCtx, `
			UPDATE forward_rules SET
				chain_id = ?, server_id = ?, user_package_id = ?, listen_addr = ?, listen_port = ?, port_end = ?,
				target_host = ?, targets_json = ?, target_port = ?, target_port_end = ?,
				protocol = ?, speed_limit_bps = ?, max_conns = ?,
				proxy_protocol = ?, accept_proxy_protocol = ?, real_ip_mode = ?,
				uoa_enabled = ?, sticky_ip = ?, sticky_ttl_sec = ?,
				enabled = ?, status_reason = ?, remark = ?, revision = ?, updated_at = ?
			WHERE id = ?`,
			chainID, r.ServerID, r.UserPackageID, defaultStr(r.ListenAddr, "0.0.0.0"), r.ListenPort, r.PortEnd,
			r.TargetHost, string(targetsJSON), r.TargetPort, r.TargetPortEnd,
			defaultStr(r.Protocol, ProtoBoth), r.SpeedLimitBps, r.MaxConns,
			r.ProxyProtocol, boolToInt(r.AcceptProxyProtocol), defaultStr(r.RealIPMode, RealIPNone),
			boolToInt(r.UOAEnabled), boolToInt(r.StickyIP), defaultInt(r.StickyTTLSec, 300),
			boolToInt(r.Enabled), r.StatusReason, r.Remark, nextRev, now,
			r.ID,
		)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return ErrNotFound
		}
		if err := s.recordRuleRevisionTx(txCtx, tx, r, now); err != nil {
			return err
		}
		return markServersDirtyTx(txCtx, tx, []int64{prevServerID, r.ServerID}, "rule_updated")
	})
}

func (s *Store) DeleteRule(ctx context.Context, id string) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		txCtx := storage.WithTx(ctx, tx)
		var serverID int64
		if err := tx.QueryRowContext(txCtx, `SELECT server_id FROM forward_rules WHERE id = ?`, id).Scan(&serverID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		res, err := tx.ExecContext(txCtx, `DELETE FROM forward_rules WHERE id = ?`, id)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return ErrNotFound
		}
		return markServersDirtyTx(txCtx, tx, []int64{serverID}, "rule_deleted")
	})
}

func (s *Store) CountUserRules(ctx context.Context, username string, userPackageID int64) (int, error) {
	return s.CountUserRulesExcluding(ctx, username, userPackageID, "")
}

func (s *Store) CountUserRulesExcluding(ctx context.Context, username string, userPackageID int64, excludeRuleID string) (int, error) {
	q := storage.DBTXFromContext(ctx, s.db)
	hasPkgTables, preds, args, allowedExpr := s.activeUserRulePredicates(ctx)

	where := append([]string{"fr.owner_username = ?"}, preds...)
	queryArgs := []any{username}
	queryArgs = append(queryArgs, args...)
	if userPackageID > 0 {
		where = append(where, "fr.user_package_id = ?")
		queryArgs = append(queryArgs, userPackageID)
	}
	if excludeRuleID != "" {
		where = append(where, "fr.id != ?")
		queryArgs = append(queryArgs, excludeRuleID)
	}

	var query string
	if hasPkgTables {
		query = `
			SELECT COALESCE(fr.chain_id, ''), ` + allowedExpr + `
			FROM forward_rules fr
			LEFT JOIN forward_chains fc ON fc.id = fr.chain_id
			LEFT JOIN user_packages up ON up.id = fr.user_package_id
			LEFT JOIN packages p ON p.id = up.package_id
			WHERE ` + strings.Join(where, " AND ")
	} else {
		query = `
			SELECT COALESCE(fr.chain_id, ''), '[]'
			FROM forward_rules fr
			LEFT JOIN forward_chains fc ON fc.id = fr.chain_id
			WHERE ` + strings.Join(where, " AND ")
	}
	rows, err := q.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cnt := 0
	for rows.Next() {
		var chainID, allowedChainsJSON string
		if err := rows.Scan(&chainID, &allowedChainsJSON); err != nil {
			return 0, err
		}
		if hasPkgTables && !isChainIDAllowed(chainID, parseAllowedChainsJSON(allowedChainsJSON)) {
			continue
		}
		cnt++
	}
	return cnt, rows.Err()
}

// IsActiveUserRule reports whether ruleID currently counts as an active self-forward rule
// under the same predicate used by ListEnabledRulesByServer and CountUserRules.
func (s *Store) IsActiveUserRule(ctx context.Context, ruleID string) (bool, error) {
	if strings.TrimSpace(ruleID) == "" {
		return false, nil
	}
	q := storage.DBTXFromContext(ctx, s.db)
	hasPkgTables, preds, args, allowedExpr := s.activeUserRulePredicates(ctx)
	where := append([]string{"fr.id = ?"}, preds...)
	queryArgs := append([]any{ruleID}, args...)
	var query string
	if hasPkgTables {
		query = `
			SELECT COALESCE(fr.chain_id, ''), ` + allowedExpr + `
			FROM forward_rules fr
			LEFT JOIN forward_chains fc ON fc.id = fr.chain_id
			LEFT JOIN user_packages up ON up.id = fr.user_package_id
			LEFT JOIN packages p ON p.id = up.package_id
			WHERE ` + strings.Join(where, " AND ")
	} else {
		query = `
			SELECT COALESCE(fr.chain_id, ''), '[]'
			FROM forward_rules fr
			LEFT JOIN forward_chains fc ON fc.id = fr.chain_id
			WHERE ` + strings.Join(where, " AND ")
	}
	var chainID, allowedChainsJSON string
	err := q.QueryRowContext(ctx, query, queryArgs...).Scan(&chainID, &allowedChainsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if hasPkgTables && !isChainIDAllowed(chainID, parseAllowedChainsJSON(allowedChainsJSON)) {
		return false, nil
	}
	return true, nil
}

func (s *Store) ApplyForwardDelta(ctx context.Context, d ForwardDelta, billedBytes int64) (*RuleRecord, error) {
	var out *RuleRecord
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE forward_rules
			SET traffic_up = traffic_up + ?,
			    traffic_down = traffic_down + ?,
			    billed_bytes = billed_bytes + ?,
			    active_conns = ?,
			    updated_at = ?
			WHERE id = ?`,
			d.UpBytes, d.DownBytes, billedBytes, d.ActiveConns, formatSQLiteTime(time.Now().UTC()), d.RuleID,
		)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return nil
		}
		rule, err := scanRule(tx.QueryRowContext(ctx, `SELECT `+ruleSelectCols+` FROM forward_rules WHERE id = ?`, d.RuleID))
		if err != nil {
			return err
		}
		out = &rule
		return nil
	})
	return out, err
}

func (s *Store) DisableRulesByUserPackage(ctx context.Context, userPackageID int64, reason string) ([]int64, int, error) {
	var (
		servers []int64
		count   int
	)
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		txCtx := storage.WithTx(ctx, tx)
		rows, err := tx.QueryContext(txCtx, `SELECT DISTINCT server_id FROM forward_rules WHERE user_package_id = ? AND enabled = 1`, userPackageID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var sid int64
			if err := rows.Scan(&sid); err == nil && sid > 0 {
				servers = append(servers, sid)
			}
		}
		_ = rows.Close()

		res, err := tx.ExecContext(txCtx, `
			UPDATE forward_rules
			SET enabled = 0, status_reason = ?, updated_at = ?
			WHERE user_package_id = ? AND enabled = 1`,
			reason, formatSQLiteTime(s.now()), userPackageID,
		)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		count = int(aff)
		if len(servers) > 0 {
			if err := markServersDirtyTx(txCtx, tx, servers, reason); err != nil {
				return err
			}
		}
		return nil
	})
	return servers, count, err
}

// DirtyServerEntry describes one persisted pending forward/tunnel-sync server marker.
type DirtyServerEntry struct {
	ServerID             int64
	Reason               string
	UpdatedAt            string
	ForwardDirtySeq      int64
	TunnelDirtySeq       int64
	NeedsTunnelSync      bool
	DispatchedFwdVersion int64
	DispatchedFwdSeq     int64
	DispatchedTunVersion int64
	DispatchedTunSeq     int64
}

type dirtyCapability struct {
	forward bool
	tunnel  bool
}

func dirtyTimestampNow() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func normalizeDirtyEntry(e DirtyServerEntry) DirtyServerEntry {
	if e.ForwardDirtySeq == 0 && e.TunnelDirtySeq == 0 && !e.NeedsTunnelSync {
		e.ForwardDirtySeq = 1
	}
	return e
}

func markServersDirtyCapsTx(ctx context.Context, db storage.DBTX, caps map[int64]dirtyCapability, reason string) error {
	now := dirtyTimestampNow()
	sids := make([]int64, 0, len(caps))
	for sid, c := range caps {
		if sid > 0 && (c.forward || c.tunnel) {
			sids = append(sids, sid)
		}
	}
	sort.Slice(sids, func(i, j int) bool { return sids[i] < sids[j] })
	for _, sid := range sids {
		c := caps[sid]
		incFwd := boolToInt(c.forward)
		incTun := boolToInt(c.tunnel)
		var newFwdSeq, newTunSeq int64
		if err := db.QueryRowContext(ctx, `
			INSERT INTO forward_server_sequences (server_id, last_fwd_seq, last_tun_seq)
			VALUES (
				?,
				COALESCE((SELECT forward_dirty_seq FROM dirty_forward_servers WHERE server_id = ?), 0) + ?,
				COALESCE((SELECT tunnel_dirty_seq FROM dirty_forward_servers WHERE server_id = ?), 0) + ?
			)
			ON CONFLICT(server_id) DO UPDATE SET
				last_fwd_seq = MAX(forward_server_sequences.last_fwd_seq, COALESCE((SELECT forward_dirty_seq FROM dirty_forward_servers WHERE server_id = excluded.server_id), 0)) + ?,
				last_tun_seq = MAX(forward_server_sequences.last_tun_seq, COALESCE((SELECT tunnel_dirty_seq FROM dirty_forward_servers WHERE server_id = excluded.server_id), 0)) + ?
			RETURNING last_fwd_seq, last_tun_seq`,
			sid, sid, incFwd, sid, incTun, incFwd, incTun,
		).Scan(&newFwdSeq, &newTunSeq); err != nil {
			return err
		}
		fwdVal := int64(0)
		if c.forward {
			fwdVal = newFwdSeq
		}
		tunVal := int64(0)
		if c.tunnel {
			tunVal = newTunSeq
		}
		if _, err := db.ExecContext(ctx, `
			INSERT INTO dirty_forward_servers (
				server_id, reason, updated_at, forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync
			) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(server_id) DO UPDATE SET
				reason = excluded.reason,
				updated_at = excluded.updated_at,
				forward_dirty_seq = CASE WHEN ? = 1 THEN excluded.forward_dirty_seq ELSE dirty_forward_servers.forward_dirty_seq END,
				tunnel_dirty_seq = CASE WHEN ? = 1 THEN excluded.tunnel_dirty_seq ELSE dirty_forward_servers.tunnel_dirty_seq END,
				needs_tunnel_sync = CASE WHEN ? = 1 THEN 1 ELSE dirty_forward_servers.needs_tunnel_sync END`,
			sid, reason, now, fwdVal, tunVal, incTun, incFwd, incTun, incTun,
		); err != nil {
			return err
		}
	}
	return nil
}

func markServersDirtyTx(ctx context.Context, db storage.DBTX, serverIDs []int64, reason string) error {
	caps := make(map[int64]dirtyCapability, len(serverIDs))
	for _, sid := range serverIDs {
		if sid > 0 {
			caps[sid] = dirtyCapability{forward: true}
		}
	}
	if len(caps) == 0 {
		return nil
	}
	return markServersDirtyCapsTx(ctx, db, caps, reason)
}

// MarkServersDirty persists pending forward-sync markers in dirty_forward_servers inside the ambient transaction if any.
func (s *Store) MarkServersDirty(ctx context.Context, serverIDs []int64, reason string) error {
	if len(serverIDs) == 0 {
		return nil
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		return markServersDirtyTx(storage.WithTx(ctx, tx), tx, serverIDs, reason)
	})
}

// ListDirtyServers returns server IDs awaiting forward-config or tunnel-config re-sync.
func (s *Store) ListDirtyServers(ctx context.Context) ([]int64, error) {
	entries, err := s.listDirtyServerEntries(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]int64, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.ServerID)
	}
	return out, nil
}

const dirtyServerSelectCols = `
	server_id, reason, CAST(updated_at AS TEXT),
	forward_dirty_seq, tunnel_dirty_seq, needs_tunnel_sync,
	dispatched_fwd_version, dispatched_fwd_seq, dispatched_tun_version, dispatched_tun_seq`

func scanDirtyServerEntry(scanner interface{ Scan(dest ...any) error }) (DirtyServerEntry, error) {
	var (
		e          DirtyServerEntry
		needsTun   int
	)
	if err := scanner.Scan(
		&e.ServerID, &e.Reason, &e.UpdatedAt,
		&e.ForwardDirtySeq, &e.TunnelDirtySeq, &needsTun,
		&e.DispatchedFwdVersion, &e.DispatchedFwdSeq, &e.DispatchedTunVersion, &e.DispatchedTunSeq,
	); err != nil {
		return DirtyServerEntry{}, err
	}
	e.NeedsTunnelSync = needsTun != 0
	return normalizeDirtyEntry(e), nil
}

func (s *Store) listDirtyServerEntries(ctx context.Context) ([]DirtyServerEntry, error) {
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `
		SELECT `+dirtyServerSelectCols+`
		FROM dirty_forward_servers
		ORDER BY server_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DirtyServerEntry, 0)
	for rows.Next() {
		e, err := scanDirtyServerEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) getDirtyServerEntry(ctx context.Context, serverID int64) (DirtyServerEntry, bool, error) {
	e, err := scanDirtyServerEntry(storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, `
		SELECT `+dirtyServerSelectCols+`
		FROM dirty_forward_servers
		WHERE server_id = ?`, serverID))
	if errors.Is(err, sql.ErrNoRows) {
		return DirtyServerEntry{}, false, nil
	}
	if err != nil {
		return DirtyServerEntry{}, false, err
	}
	return e, true, nil
}

func (s *Store) maxDispatchedVersion(ctx context.Context) (int64, error) {
	db := storage.DBTXFromContext(ctx, s.db)
	var maxVer int64
	updateMax := func(v int64) {
		if v > maxVer {
			maxVer = v
		}
	}

	var v1, v2 int64
	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(last_fwd_version), 0), COALESCE(MAX(last_tun_version), 0)
		FROM forward_server_sequences`).Scan(&v1, &v2); err == nil {
		updateMax(v1)
		updateMax(v2)
	} else if !isNoSuchTable(err) {
		return 0, err
	}

	v1, v2 = 0, 0
	if err := db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(dispatched_fwd_version), 0), COALESCE(MAX(dispatched_tun_version), 0)
		FROM dirty_forward_servers`).Scan(&v1, &v2); err == nil {
		updateMax(v1)
		updateMax(v2)
	} else if !isNoSuchTable(err) {
		return 0, err
	}

	var cv int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(config_version), 0) FROM forward_chains`).Scan(&cv); err == nil {
		updateMax(cv)
	} else if !isNoSuchTable(err) {
		return 0, err
	}

	return maxVer, nil
}

func (s *Store) recordDispatchedForward(ctx context.Context, serverID, version, targetSeq int64) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE dirty_forward_servers
			SET forward_dirty_seq = CASE WHEN forward_dirty_seq = 0 AND tunnel_dirty_seq = 0 AND needs_tunnel_sync = 0 THEN 1 ELSE forward_dirty_seq END,
			    dispatched_fwd_version = ?,
			    dispatched_fwd_seq = ?
			WHERE server_id = ?`,
			version, targetSeq, serverID,
		); err != nil {
			return err
		}
		if serverID > 0 && version > 0 {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO forward_server_sequences (server_id, last_fwd_version)
				VALUES (?, ?)
				ON CONFLICT(server_id) DO UPDATE SET
				    last_fwd_version = CASE WHEN excluded.last_fwd_version > forward_server_sequences.last_fwd_version THEN excluded.last_fwd_version ELSE forward_server_sequences.last_fwd_version END`,
				serverID, version,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) recordDispatchedTunnel(ctx context.Context, serverID, version, targetSeq int64) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE dirty_forward_servers
			SET dispatched_tun_version = ?,
			    dispatched_tun_seq = ?
			WHERE server_id = ?`,
			version, targetSeq, serverID,
		); err != nil {
			return err
		}
		if serverID > 0 && version > 0 {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO forward_server_sequences (server_id, last_tun_version)
				VALUES (?, ?)
				ON CONFLICT(server_id) DO UPDATE SET
				    last_tun_version = CASE WHEN excluded.last_tun_version > forward_server_sequences.last_tun_version THEN excluded.last_tun_version ELSE forward_server_sequences.last_tun_version END`,
				serverID, version,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// ClearDirtyServer removes a dirty server marker unconditionally.
func (s *Store) ClearDirtyServer(ctx context.Context, serverID int64) error {
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `DELETE FROM dirty_forward_servers WHERE server_id = ?`, serverID)
	return err
}

func (s *Store) clearDirtyServerIfUnchanged(ctx context.Context, serverID int64, updatedAt string) error {
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(
		ctx,
		`DELETE FROM dirty_forward_servers WHERE server_id = ? AND CAST(updated_at AS TEXT) = ?`,
		serverID, updatedAt,
	)
	return err
}

func (s *Store) clearDirtyForwardIfSeqLE(ctx context.Context, serverID, targetSeq int64) error {
	if targetSeq <= 0 {
		return nil
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var acked int64
		if err := tx.QueryRowContext(ctx, `SELECT acked_fwd_seq FROM forward_server_sequences WHERE server_id = ?`, serverID).Scan(&acked); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if targetSeq <= acked {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO forward_server_sequences (server_id, last_fwd_seq, acked_fwd_seq)
			VALUES (?, ?, ?)
			ON CONFLICT(server_id) DO UPDATE SET
				last_fwd_seq = MAX(forward_server_sequences.last_fwd_seq, excluded.last_fwd_seq),
				acked_fwd_seq = MAX(forward_server_sequences.acked_fwd_seq, excluded.acked_fwd_seq)`,
			serverID, targetSeq, targetSeq,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE dirty_forward_servers
			SET forward_dirty_seq = CASE WHEN forward_dirty_seq <= ? THEN 0 ELSE forward_dirty_seq END,
			    dispatched_fwd_version = CASE WHEN dispatched_fwd_seq <= ? THEN 0 ELSE dispatched_fwd_version END,
			    dispatched_fwd_seq = CASE WHEN dispatched_fwd_seq <= ? THEN 0 ELSE dispatched_fwd_seq END
			WHERE server_id = ? AND forward_dirty_seq > 0`,
			targetSeq, targetSeq, targetSeq, serverID,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			DELETE FROM dirty_forward_servers
			WHERE server_id = ? AND forward_dirty_seq = 0 AND tunnel_dirty_seq = 0 AND needs_tunnel_sync = 0`,
			serverID,
		)
		return err
	})
}

func (s *Store) clearDirtyTunnelIfSeqLE(ctx context.Context, serverID, targetSeq int64) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if targetSeq > 0 {
			var acked int64
			if err := tx.QueryRowContext(ctx, `SELECT acked_tun_seq FROM forward_server_sequences WHERE server_id = ?`, serverID).Scan(&acked); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if targetSeq <= acked {
				return nil
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO forward_server_sequences (server_id, last_tun_seq, acked_tun_seq)
				VALUES (?, ?, ?)
				ON CONFLICT(server_id) DO UPDATE SET
					last_tun_seq = MAX(forward_server_sequences.last_tun_seq, excluded.last_tun_seq),
					acked_tun_seq = MAX(forward_server_sequences.acked_tun_seq, excluded.acked_tun_seq)`,
				serverID, targetSeq, targetSeq,
			); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE dirty_forward_servers
			SET tunnel_dirty_seq = CASE WHEN tunnel_dirty_seq <= ? THEN 0 ELSE tunnel_dirty_seq END,
			    needs_tunnel_sync = CASE WHEN tunnel_dirty_seq <= ? THEN 0 ELSE needs_tunnel_sync END,
			    dispatched_tun_version = CASE WHEN dispatched_tun_seq <= ? THEN 0 ELSE dispatched_tun_version END,
			    dispatched_tun_seq = CASE WHEN dispatched_tun_seq <= ? THEN 0 ELSE dispatched_tun_seq END
			WHERE server_id = ?`,
			targetSeq, targetSeq, targetSeq, targetSeq, serverID,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			DELETE FROM dirty_forward_servers
			WHERE server_id = ? AND forward_dirty_seq = 0 AND tunnel_dirty_seq = 0 AND needs_tunnel_sync = 0`,
			serverID,
		)
		return err
	})
}

func (s *Store) clearDirtyTunnelIfUnchangedSeq(ctx context.Context, serverID int64) (int64, error) {
	var clearedSeq int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var tunSeq, dispVer, dispSeq int64
		err := tx.QueryRowContext(ctx, `
			SELECT tunnel_dirty_seq, dispatched_tun_version, dispatched_tun_seq
			FROM dirty_forward_servers
			WHERE server_id = ?`, serverID).Scan(&tunSeq, &dispVer, &dispSeq)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if dispVer <= 0 || dispSeq != tunSeq {
			return nil
		}
		if dispSeq > 0 {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO forward_server_sequences (server_id, last_tun_seq, acked_tun_seq)
				VALUES (?, ?, ?)
				ON CONFLICT(server_id) DO UPDATE SET
					last_tun_seq = MAX(forward_server_sequences.last_tun_seq, excluded.last_tun_seq),
					acked_tun_seq = MAX(forward_server_sequences.acked_tun_seq, excluded.acked_tun_seq)`,
				serverID, dispSeq, dispSeq,
			); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE dirty_forward_servers
			SET tunnel_dirty_seq = 0,
			    needs_tunnel_sync = 0,
			    dispatched_tun_version = 0,
			    dispatched_tun_seq = 0
			WHERE server_id = ?
			  AND dispatched_tun_version > 0
			  AND dispatched_tun_seq = tunnel_dirty_seq`,
			serverID,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM dirty_forward_servers
			WHERE server_id = ? AND forward_dirty_seq = 0 AND tunnel_dirty_seq = 0 AND needs_tunnel_sync = 0`,
			serverID,
		); err != nil {
			return err
		}
		clearedSeq = dispSeq
		return nil
	})
	if err != nil {
		return 0, err
	}
	return clearedSeq, nil
}

// --- Tunnels ---

func scanTunnel(scanner interface{ Scan(dest ...any) error }) (TunnelRecord, error) {
	var (
		t            TunnelRecord
		socks5, en   int
		allowedJSON  string
		bindJSON     string
		created, upd string
	)
	err := scanner.Scan(
		&t.ID, &t.ChainID, &t.Name, &t.EntryServerID, &t.LandingServerID, &t.EntryHost, &t.ListenAddr, &t.ListenPort,
		&t.TokenHash, &t.TokenPrefix, &t.TokenEnc, &socks5, &t.LocalSocks5Addr,
		&allowedJSON, &bindJSON, &t.Status, &en, &t.LastSyncError, &created, &upd,
	)
	if err != nil {
		return TunnelRecord{}, err
	}
	t.EnableSocks5Exit = socks5 != 0
	t.Enabled = en != 0
	_ = json.Unmarshal([]byte(allowedJSON), &t.AllowedTargets)
	_ = json.Unmarshal([]byte(bindJSON), &t.BindForwards)
	if t.AllowedTargets == nil {
		t.AllowedTargets = []string{"*"}
	}
	if t.BindForwards == nil {
		t.BindForwards = []AgentTunnelBindRule{}
	}
	t.CreatedAt = parseSQLiteTime(created)
	t.UpdatedAt = parseSQLiteTime(upd)
	return t, nil
}

const tunnelSelectCols = `
	id, chain_id, name, entry_server_id, landing_server_id, entry_host, listen_addr, listen_port,
	token_hash, token_prefix, token_enc, enable_socks5_exit, local_socks5_addr,
	allowed_targets_json, bind_forwards_json, status, enabled, last_sync_error, created_at, updated_at`

func (s *Store) ListTunnels(ctx context.Context, chainID string) ([]TunnelRecord, error) {
	query := `SELECT ` + tunnelSelectCols + ` FROM forward_tunnels`
	var args []any
	if strings.TrimSpace(chainID) != "" {
		query += ` WHERE chain_id = ?`
		args = append(args, chainID)
	}
	query += ` ORDER BY created_at DESC, id ASC`
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TunnelRecord, 0)
	for rows.Next() {
		t, err := scanTunnel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) ListTunnelsByServer(ctx context.Context, serverID int64) ([]TunnelRecord, error) {
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `
		SELECT `+tunnelSelectCols+`
		FROM forward_tunnels
		WHERE (entry_server_id = ? OR landing_server_id = ?) AND enabled = 1
		ORDER BY id ASC`, serverID, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TunnelRecord, 0)
	for rows.Next() {
		t, err := scanTunnel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) UpdateTunnelStatus(ctx context.Context, tunnelID, status, errMsg string) error {
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `
		UPDATE forward_tunnels SET status = ?, last_sync_error = ?, updated_at = ? WHERE id = ?`,
		status, errMsg, formatSQLiteTime(time.Now().UTC()), tunnelID,
	)
	return err
}

func (s *Store) HasAnyTunnelOnServer(ctx context.Context, serverID int64) (bool, error) {
	var cnt int
	err := storage.DBTXFromContext(ctx, s.db).QueryRowContext(ctx, `
		SELECT COUNT(*) FROM forward_tunnels
		WHERE entry_server_id = ? OR landing_server_id = ?`, serverID, serverID).Scan(&cnt)
	return cnt > 0, err
}

// --- Link tests ---

func (s *Store) InsertLinkTest(ctx context.Context, rec LinkTestRecord) error {
	_, err := storage.DBTXFromContext(ctx, s.db).ExecContext(ctx, `
		INSERT INTO forward_link_tests (
			chain_id, test_type, hop_id, source_server_id, target_server_id, target_host, target_port,
			protocol, ok, min_ms, avg_ms, p50_ms, p95_ms, jitter_ms, loss_pct,
			mbps_up, mbps_down, bytes_transferred, retransmits, rtt_ms, engine, error_msg, summary_json, created_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.ChainID, rec.TestType, rec.HopID, rec.SourceServerID, rec.TargetServerID, rec.TargetHost, rec.TargetPort,
		defaultStr(rec.Protocol, ProtoTCP), boolToInt(rec.OK), rec.MinMs, rec.AvgMs, rec.P50Ms, rec.P95Ms, rec.JitterMs, rec.LossPct,
		rec.MbpsUp, rec.MbpsDown, rec.BytesTransferred, rec.Retransmits, rec.RTTMs, rec.Engine, rec.ErrorMsg, defaultStr(rec.SummaryJSON, "{}"), formatSQLiteTime(time.Now().UTC()),
	)
	return err
}

func (s *Store) ListLinkTests(ctx context.Context, chainID string, limit int) ([]LinkTestRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `
		SELECT id, chain_id, test_type, hop_id, source_server_id, target_server_id, target_host, target_port,
		       protocol, ok, min_ms, avg_ms, p50_ms, p95_ms, jitter_ms, loss_pct,
		       mbps_up, mbps_down, bytes_transferred, retransmits, rtt_ms, engine, error_msg, summary_json, created_at
		FROM forward_link_tests
		WHERE chain_id = ?
		ORDER BY created_at DESC, id DESC
		LIMIT ?`, chainID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LinkTestRecord, 0)
	for rows.Next() {
		var r LinkTestRecord
		var okInt int
		var created string
		if err := rows.Scan(
			&r.ID, &r.ChainID, &r.TestType, &r.HopID, &r.SourceServerID, &r.TargetServerID, &r.TargetHost, &r.TargetPort,
			&r.Protocol, &okInt, &r.MinMs, &r.AvgMs, &r.P50Ms, &r.P95Ms, &r.JitterMs, &r.LossPct,
			&r.MbpsUp, &r.MbpsDown, &r.BytesTransferred, &r.Retransmits, &r.RTTMs, &r.Engine, &r.ErrorMsg, &r.SummaryJSON, &created,
		); err != nil {
			return nil, err
		}
		r.OK = okInt != 0
		r.CreatedAt = parseSQLiteTime(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- Cross-table read helpers (servers, xray_inbounds, port intervals) ---

func (s *Store) ListServersMeta(ctx context.Context) ([]ServerMeta, error) {
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, `SELECT id, name, host, role, status, region FROM servers ORDER BY sort_order ASC, id ASC`)
	if err != nil {
		if isNoSuchTable(err) {
			return []ServerMeta{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]ServerMeta, 0)
	for rows.Next() {
		var m ServerMeta
		if err := rows.Scan(&m.ID, &m.Name, &m.Host, &m.Role, &m.Status, &m.Region); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) ListInboundsMeta(ctx context.Context, serverID int64) ([]InboundMeta, error) {
	query := `SELECT id, server_id, tag, remark, protocol, listen, port, port_range, enabled FROM xray_inbounds`
	var args []any
	if serverID > 0 {
		query += ` WHERE server_id = ?`
		args = append(args, serverID)
	}
	query += ` ORDER BY server_id ASC, port ASC, id ASC`
	rows, err := storage.DBTXFromContext(ctx, s.db).QueryContext(ctx, query, args...)
	if err != nil {
		if isNoSuchTable(err) {
			return []InboundMeta{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]InboundMeta, 0)
	for rows.Next() {
		var m InboundMeta
		var en int
		if err := rows.Scan(&m.ID, &m.ServerID, &m.Tag, &m.Remark, &m.Protocol, &m.Listen, &m.Port, &m.PortRange, &en); err != nil {
			return nil, err
		}
		m.Enabled = en != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

type OccupiedPortRange struct {
	Start    int
	End      int
	Protocol string
	Source   string // rule:<id> | inbound:<tag> | tunnel:<id>
}

// ListOccupiedPorts returns all occupied listen port intervals on a server across forward_rules,
// xray_inbounds, and forward_tunnels (excluding rules/tunnels belonging to excludeChainID or excludeRuleID).
func (s *Store) ListOccupiedPorts(ctx context.Context, serverID int64, excludeChainID, excludeRuleID string) ([]OccupiedPortRange, error) {
	out := make([]OccupiedPortRange, 0)
	q := storage.DBTXFromContext(ctx, s.db)

	// 1. Existing forward rules on this server
	rows, err := q.QueryContext(ctx, `
		SELECT id, COALESCE(chain_id,''), listen_port, port_end, protocol, owner_username
		FROM forward_rules
		WHERE server_id = ? AND enabled = 1`, serverID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, cid, proto, owner string
		var start, end int
		if err := rows.Scan(&id, &cid, &start, &end, &proto, &owner); err != nil {
			rows.Close()
			return nil, err
		}
		if excludeRuleID != "" && id == excludeRuleID {
			continue
		}
		if excludeChainID != "" && cid == excludeChainID && owner == "" {
			continue
		}
		if end <= 0 {
			end = start
		}
		out = append(out, OccupiedPortRange{Start: start, End: end, Protocol: proto, Source: "rule:" + id})
	}
	rows.Close()

	// 2. Existing xray_inbounds on this server
	inbounds, err := s.ListInboundsMeta(ctx, serverID)
	if err != nil {
		return nil, err
	}
	for _, inb := range inbounds {
		if !inb.Enabled {
			continue
		}
		if inb.Port > 0 {
			out = append(out, OccupiedPortRange{Start: inb.Port, End: inb.Port, Protocol: ProtoBoth, Source: "inbound:" + inb.Tag})
		}
		for _, rng := range parsePortRangeList(inb.PortRange) {
			out = append(out, OccupiedPortRange{Start: rng[0], End: rng[1], Protocol: ProtoBoth, Source: "inbound:" + inb.Tag})
		}
	}

	// 3. Existing tunnel listener ports on this entry server
	tRows, err := q.QueryContext(ctx, `
		SELECT id, COALESCE(chain_id,''), listen_port
		FROM forward_tunnels
		WHERE entry_server_id = ? AND enabled = 1`, serverID)
	if err != nil {
		return nil, err
	}
	for tRows.Next() {
		var id, cid string
		var port int
		if err := tRows.Scan(&id, &cid, &port); err != nil {
			tRows.Close()
			return nil, err
		}
		if excludeChainID != "" && cid == excludeChainID {
			continue
		}
		if port > 0 {
			out = append(out, OccupiedPortRange{Start: port, End: port, Protocol: ProtoBoth, Source: "tunnel:" + id})
		}
	}
	tRows.Close()

	return out, nil
}

func parsePortRangeList(spec string) [][2]int {
	if strings.TrimSpace(spec) == "" {
		return nil
	}
	var out [][2]int
	for _, part := range strings.Split(spec, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if dash := strings.IndexByte(p, '-'); dash > 0 {
			a, err1 := strconv.Atoi(strings.TrimSpace(p[:dash]))
			b, err2 := strconv.Atoi(strings.TrimSpace(p[dash+1:]))
			if err1 == nil && err2 == nil && a > 0 && b >= a && b <= 65535 {
				out = append(out, [2]int{a, b})
			}
		} else if a, err := strconv.Atoi(p); err == nil && a > 0 && a <= 65535 {
			out = append(out, [2]int{a, a})
		}
	}
	return out
}

// AllocateFreePort finds the first unused port block of given span on serverID.
func (s *Store) AllocateFreePort(ctx context.Context, serverID int64, span int, proto string, startFrom, endAt int, extraOccupied []OccupiedPortRange) (int, error) {
	if span < 1 {
		span = 1
	}
	if startFrom <= 0 {
		startFrom = DefaultAllocPortStart
	}
	if endAt <= 0 {
		endAt = DefaultAllocPortEnd
	}
	occ, err := s.ListOccupiedPorts(ctx, serverID, "", "")
	if err != nil {
		return 0, err
	}
	occ = append(occ, extraOccupied...)
	for candidate := startFrom; candidate+span-1 <= endAt; candidate++ {
		candEnd := candidate + span - 1
		conflict := false
		for _, o := range occ {
			if protocolsOverlap(proto, o.Protocol) && rangesOverlap(candidate, candEnd, o.Start, o.End) {
				conflict = true
				candidate = o.End // skip ahead past conflicting interval
				break
			}
		}
		if !conflict {
			return candidate, nil
		}
	}
	return 0, fmt.Errorf("%w: no free port range of size %d available on server %d", ErrConflict, span, serverID)
}

// --- Built-in SQL PackageQuotaReader & BillingDeductor ---

// SQLPackageQuotaReader queries user_packages joined with packages directly in SQLite.
type SQLPackageQuotaReader struct {
	store *Store
	nowFn func() time.Time
}

func NewSQLPackageQuotaReader(store *Store) *SQLPackageQuotaReader {
	return &SQLPackageQuotaReader{
		store: store,
		nowFn: func() time.Time { return time.Now().UTC() },
	}
}

func (s *Store) tableColumnsE(ctx context.Context, db storage.DBTX, table string) (map[string]bool, error) {
	cols := make(map[string]bool)
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name, typ  string
			notNull    int
			dfltValue  sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dfltValue, &primaryKey); err != nil {
			return nil, err
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return cols, nil
}

func (s *Store) tableColumns(ctx context.Context, table string) map[string]bool {
	cols, err := s.tableColumnsE(ctx, storage.DBTXFromContext(ctx, s.db), table)
	if err != nil {
		return make(map[string]bool)
	}
	return cols
}

func (q *SQLPackageQuotaReader) GetUserForwardPackages(ctx context.Context, username string) ([]UserForwardPackageQuota, error) {
	pkgCols := q.store.tableColumns(ctx, "packages")
	allowedExpr := "'[]'"
	if pkgCols["allowed_forward_chains_json"] {
		allowedExpr = "COALESCE(p.allowed_forward_chains_json, '[]')"
	}
	billLandingExpr := "0"
	if pkgCols["bill_landing_nodes"] {
		billLandingExpr = "COALESCE(p.bill_landing_nodes, 0)"
	}
	pkgEnabledExpr := "1"
	if pkgCols["enabled"] {
		pkgEnabledExpr = "COALESCE(p.enabled, 1)"
	}
	rows, err := storage.DBTXFromContext(ctx, q.store.db).QueryContext(ctx, `
		SELECT up.id, up.package_id, p.name, up.label, up.status,
		       `+pkgEnabledExpr+`, p.allow_self_forward, `+allowedExpr+`, `+billLandingExpr+`,
		       p.max_forward_rules, p.forward_multiplier,
		       p.speed_limit_mbps, up.speed_override_mbps,
		       up.traffic_limit_bytes, p.traffic_limit_bytes, up.traffic_billed, up.expires_at
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.username = ?
		ORDER BY up.id ASC`, username)
	if err != nil {
		if isNoSuchTable(err) {
			return []UserForwardPackageQuota{}, nil
		}
		return nil, err
	}
	defer rows.Close()

	now := q.nowFn().UTC()
	out := make([]UserForwardPackageQuota, 0)
	for rows.Next() {
		var (
			item              UserForwardPackageQuota
			pkgEnabled        int
			allowSelf         int
			allowedChainsJSON string
			billLanding       int
			pkgSpeed, ovSpeed float64
			upLimit, pkgLimit int64
			expRaw            sql.NullString
		)
		if err := rows.Scan(
			&item.UserPackageID, &item.PackageID, &item.PackageName, &item.Label, &item.Status,
			&pkgEnabled, &allowSelf, &allowedChainsJSON, &billLanding,
			&item.MaxForwardRules, &item.ForwardMultiplier,
			&pkgSpeed, &ovSpeed, &upLimit, &pkgLimit, &item.TrafficBilled, &expRaw,
		); err != nil {
			return nil, err
		}
		// R3-07: Disabled package templates must never be considered eligible for self-forwarding.
		item.AllowSelfForward = pkgEnabled != 0 && allowSelf != 0
		item.BillLandingNodes = billLanding != 0
		item.AllowedForwardChains = parseAllowedChainsJSON(allowedChainsJSON)
		item.ForwardMultiplier = clampMultiplier(item.ForwardMultiplier)
		if ovSpeed >= 0 {
			item.SpeedLimitMbps = ovSpeed
		} else {
			item.SpeedLimitMbps = pkgSpeed
		}
		if upLimit > 0 {
			item.TrafficLimitBytes = upLimit
		} else {
			item.TrafficLimitBytes = pkgLimit
		}
		item.ExpiresAt = parseSQLiteTimePtr(expRaw)
		if (item.Status == "active" || item.Status == "degraded") && item.ExpiresAt != nil && !item.ExpiresAt.After(now) {
			item.Status = "expired"
		} else if (item.Status == "active" || item.Status == "degraded") && item.TrafficLimitBytes > 0 && item.TrafficBilled >= item.TrafficLimitBytes {
			item.Status = "exhausted"
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		cnt, err := q.store.CountUserRules(ctx, username, out[i].UserPackageID)
		if err != nil {
			return nil, err
		}
		out[i].UsedForwardRules = cnt
	}
	return out, nil
}

func parseAllowedChainsJSON(raw string) []string {
	out := []string{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	var parsed []string
	if json.Unmarshal([]byte(raw), &parsed) == nil && parsed != nil {
		for _, cid := range parsed {
			if trimmed := strings.TrimSpace(cid); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func isChainIDAllowed(chainID string, allowedChains []string) bool {
	if len(allowedChains) == 0 {
		return true
	}
	cid := strings.TrimSpace(chainID)
	for _, id := range allowedChains {
		if strings.TrimSpace(id) == cid {
			return true
		}
	}
	return false
}

// SQLBillingDeductor atomically updates user_packages traffic and detects quota exhaustion / expiry.
type SQLBillingDeductor struct {
	store *Store
	nowFn func() time.Time
}

func NewSQLBillingDeductor(store *Store) *SQLBillingDeductor {
	return &SQLBillingDeductor{
		store: store,
		nowFn: func() time.Time { return time.Now().UTC() },
	}
}

func (b *SQLBillingDeductor) GetForwardMultiplier(ctx context.Context, userPackageID int64) (float64, error) {
	if userPackageID <= 0 {
		return 1.0, nil
	}
	var mult float64
	err := storage.DBTXFromContext(ctx, b.store.db).QueryRowContext(ctx, `
		SELECT p.forward_multiplier
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.id = ?`, userPackageID).Scan(&mult)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isNoSuchTable(err) {
			return 1.0, nil
		}
		return 1.0, err
	}
	return clampMultiplier(mult), nil
}

func (b *SQLBillingDeductor) ShouldBillLandingHop(ctx context.Context, userPackageID int64) (bool, error) {
	if userPackageID <= 0 {
		return false, nil
	}
	pkgCols := b.store.tableColumns(ctx, "packages")
	if !pkgCols["bill_landing_nodes"] {
		return false, nil
	}
	var billLanding int
	err := storage.DBTXFromContext(ctx, b.store.db).QueryRowContext(ctx, `
		SELECT COALESCE(p.bill_landing_nodes, 0)
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		WHERE up.id = ?`, userPackageID).Scan(&billLanding)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isNoSuchTable(err) {
			return false, nil
		}
		return false, err
	}
	return billLanding != 0, nil
}

func (b *SQLBillingDeductor) DeductForwardTraffic(ctx context.Context, req ForwardBillingDeduction) (ForwardBillingResult, error) {
	if req.UserPackageID <= 0 {
		return ForwardBillingResult{}, nil
	}
	hasCredSynced := b.store.tableColumns(ctx, "user_packages")["credentials_synced"]
	var res ForwardBillingResult
	err := b.store.withTx(ctx, func(tx *sql.Tx) error {
		var (
			curPkgID          int64
			status            string
			upLimit, pkgLimit int64
			usedUp, usedDown  int64
			billed            int64
			expRaw            sql.NullString
		)
		err := tx.QueryRowContext(ctx, `
			SELECT up.package_id, up.status, up.traffic_limit_bytes, p.traffic_limit_bytes,
			       up.traffic_used_up, up.traffic_used_down, up.traffic_billed, up.expires_at
			FROM user_packages up
			JOIN packages p ON p.id = up.package_id
			WHERE up.id = ?`, req.UserPackageID).Scan(
			&curPkgID, &status, &upLimit, &pkgLimit, &usedUp, &usedDown, &billed, &expRaw,
		)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) || isNoSuchTable(err) {
				return nil
			}
			return err
		}
		if req.ExpectedPackageID > 0 && curPkgID != req.ExpectedPackageID {
			return nil
		}

		now := b.nowFn().UTC()
		exp := parseSQLiteTimePtr(expRaw)
		effLimit := upLimit
		if effLimit <= 0 {
			effLimit = pkgLimit
		}

		newUp := usedUp + req.UpBytes
		newDown := usedDown + req.DownBytes
		newBilled := billed + req.BilledBytes
		newStatus := status
		if exp != nil && !exp.After(now) {
			newStatus = "expired"
			res.Expired = true
			res.Reason = "package_expired"
		} else if effLimit > 0 && newBilled >= effLimit {
			newStatus = "exhausted"
			res.Exhausted = true
			res.Reason = "quota_exhausted"
		} else if status != "active" && status != "degraded" {
			res.Reason = "package_" + status
			if status == "expired" {
				res.Expired = true
			} else if status == "exhausted" {
				res.Exhausted = true
			}
		}

		if hasCredSynced && newStatus != status {
			_, err = tx.ExecContext(ctx, `
				UPDATE user_packages
				SET traffic_used_up = ?, traffic_used_down = ?, traffic_billed = ?, status = ?, credentials_synced = 0, updated_at = ?
				WHERE id = ?`,
				newUp, newDown, newBilled, newStatus, formatSQLiteTime(now), req.UserPackageID,
			)
		} else {
			_, err = tx.ExecContext(ctx, `
				UPDATE user_packages
				SET traffic_used_up = ?, traffic_used_down = ?, traffic_billed = ?, status = ?, updated_at = ?
				WHERE id = ?`,
				newUp, newDown, newBilled, newStatus, formatSQLiteTime(now), req.UserPackageID,
			)
		}
		return err
	})
	if err != nil {
		return ForwardBillingResult{}, err
	}
	return res, nil
}

func clampMultiplier(m float64) float64 {
	if m <= 0 {
		return 1.0
	}
	if m < MinForwardMultiplier {
		return MinForwardMultiplier
	}
	if m > MaxForwardMultiplier {
		return MaxForwardMultiplier
	}
	return m
}

func defaultStr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return strings.TrimSpace(v)
}

func defaultInt(v, fallback int) int {
	if v <= 0 {
		return fallback
	}
	return v
}
