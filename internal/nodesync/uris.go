package nodesync

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// URIFilter filters the admin per-user inbound URI matrix.
type URIFilter struct {
	Username  string
	ServerID  int64
	InboundID int64
	PackageID int64
}

// UserInboundURIItem represents one generated share URI for a (user_package, inbound) pair.
type UserInboundURIItem struct {
	UserPackageID   int64  `json:"user_package_id"`
	Username        string `json:"username"`
	PackageID       int64  `json:"package_id"`
	PackageName     string `json:"package_name"`
	Label           string `json:"label"`
	CredentialEmail string `json:"credential_email"`
	ServerID        int64  `json:"server_id"`
	ServerName      string `json:"server_name"`
	InboundID       int64  `json:"inbound_id"`
	InboundTag      string `json:"inbound_tag"`
	NodeName        string `json:"node_name"`
	Protocol        string `json:"protocol"`
	Transport       string `json:"transport"`
	Security        string `json:"security"`
	Host            string `json:"host"`
	Port            int    `json:"port"`
	EntryRewritten  bool   `json:"entry_rewritten"`
	URI             string `json:"uri"`
}

func hasColumn(ctx context.Context, db *sql.DB, table, col string) bool {
	if table != "packages" {
		return false
	}
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(packages)`)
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

// ListUserInboundURIs computes per-user share URIs across active user_packages x enabled xray_inbounds x servers.
func ListUserInboundURIs(ctx context.Context, db *sql.DB, filter URIFilter, resolver EntryResolver) ([]UserInboundURIItem, error) {
	if db == nil {
		return nil, fmt.Errorf("database handle is nil")
	}

	bindAllExpr := "0"
	if hasColumn(ctx, db, "packages", "bind_all_nodes") {
		bindAllExpr = "COALESCE(p.bind_all_nodes, 0)"
	}

	var clauses []string
	var args []any
	clauses = append(clauses, "up.status = 'active'", "i.enabled = 1")
	if u := strings.TrimSpace(filter.Username); u != "" {
		clauses = append(clauses, "up.username = ?")
		args = append(args, u)
	}
	if filter.ServerID > 0 {
		clauses = append(clauses, "i.server_id = ?")
		args = append(args, filter.ServerID)
	}
	if filter.InboundID > 0 {
		clauses = append(clauses, "i.id = ?")
		args = append(args, filter.InboundID)
	}
	if filter.PackageID > 0 {
		clauses = append(clauses, "up.package_id = ?")
		args = append(args, filter.PackageID)
	}

	// Include inbound if:
	// - bind_all_nodes = 1 (and not explicitly disabled in package_node_settings), OR
	// - package has explicit package_node_settings row with enabled = 1, OR
	// - package has no package_node_settings rows at all (default = all enabled inbounds).
	clauses = append(clauses, fmt.Sprintf(`(
		(%s = 1 AND COALESCE(pns.enabled, 1) = 1)
		OR (pns.id IS NOT NULL AND pns.enabled = 1)
		OR NOT EXISTS (SELECT 1 FROM package_node_settings x WHERE x.package_id = up.package_id)
	)`, bindAllExpr))

	query := `
		SELECT up.id, up.username, up.package_id, COALESCE(p.name, ''), COALESCE(up.label, ''),
		       up.credential_email, up.credential_uuid, up.credential_secret,
		       i.id, i.server_id, i.tag, COALESCE(i.remark, ''), i.protocol, i.transport, i.security,
		       i.port, COALESCE(i.port_range, ''), COALESCE(i.settings_json, '{}'), COALESCE(i.stream_json, '{}'), COALESCE(i.self_steal_domain, ''),
		       COALESCE(s.name, ''), COALESCE(s.host, ''),
		       COALESCE(pns.custom_name, '')
		FROM user_packages up
		JOIN packages p ON p.id = up.package_id
		JOIN xray_inbounds i ON 1 = 1
		JOIN servers s ON s.id = i.server_id
		LEFT JOIN package_node_settings pns ON pns.package_id = up.package_id AND pns.inbound_id = i.id
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY up.username ASC, up.id ASC, COALESCE(pns.sort_order, 0) ASC, i.server_id ASC, i.port ASC, i.id ASC`

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query user inbound uris: %w", err)
	}
	defer rows.Close()

	type pendingURI struct {
		item            UserInboundURIItem
		credUUID        string
		credSecret      string
		remark          string
		portRange       string
		settingsJSON    string
		streamJSON      string
		selfStealDomain string
	}
	pending := make([]pendingURI, 0)
	for rows.Next() {
		var p pendingURI
		var customName string
		if err := rows.Scan(
			&p.item.UserPackageID, &p.item.Username, &p.item.PackageID, &p.item.PackageName, &p.item.Label,
			&p.item.CredentialEmail, &p.credUUID, &p.credSecret,
			&p.item.InboundID, &p.item.ServerID, &p.item.InboundTag, &p.remark, &p.item.Protocol, &p.item.Transport, &p.item.Security,
			&p.item.Port, &p.portRange, &p.settingsJSON, &p.streamJSON, &p.selfStealDomain,
			&p.item.ServerName, &p.item.Host,
			&customName,
		); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan user inbound uri row: %w", err)
		}

		nodeName := strings.TrimSpace(customName)
		if nodeName == "" {
			nodeName = strings.TrimSpace(p.remark)
		}
		if nodeName == "" {
			if p.item.ServerName != "" {
				nodeName = p.item.ServerName + "-" + p.item.InboundTag
			} else {
				nodeName = p.item.InboundTag
			}
		}
		p.item.NodeName = nodeName
		pending = append(pending, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate user inbound uris: %w", err)
	}
	// Release the DB connection before hydrateWireGuardCredential queries wireguard_peer_allocations
	// (avoids deadlocking SQLite pools configured with SetMaxOpenConns(1)).
	_ = rows.Close()

	items := make([]UserInboundURIItem, 0, len(pending))
	for _, p := range pending {
		item := p.item
		if resolver != nil {
			if eHost, ePort, rewritten := resolver(ctx, item.InboundID, item.Host, item.Port); rewritten {
				if strings.TrimSpace(eHost) != "" {
					item.Host = strings.TrimSpace(eHost)
				}
				if ePort > 0 {
					item.Port = ePort
				}
				item.EntryRewritten = true
			}
		}

		cred := UserCredential{
			Email:    item.CredentialEmail,
			UUID:     p.credUUID,
			Password: p.credSecret,
			PSK:      p.credSecret,
			Username: item.CredentialEmail,
		}
		hydrateWireGuardCredential(ctx, db, item.InboundID, item.Protocol, p.settingsJSON, &cred, item.UserPackageID)
		spec := InboundProxySpec{
			InboundID:       item.InboundID,
			ServerID:        item.ServerID,
			Tag:             item.InboundTag,
			Remark:          p.remark,
			Name:            item.NodeName,
			Host:            item.Host,
			Port:            item.Port,
			PortRange:       p.portRange,
			Protocol:        item.Protocol,
			Transport:       item.Transport,
			Security:        item.Security,
			SettingsJSON:    p.settingsJSON,
			StreamJSON:      p.streamJSON,
			SelfStealDomain: p.selfStealDomain,
			Credential:      cred,
		}
		item.URI = BuildShareURI(spec)
		items = append(items, item)
	}
	return items, nil
}
