package forward

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestResolveInboundEntry(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "p3_fwd.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, `
		CREATE TABLE servers (id INTEGER PRIMARY KEY, name TEXT, host TEXT, role TEXT, status TEXT, region TEXT, sort_order INTEGER DEFAULT 0);
		CREATE TABLE xray_inbounds (id INTEGER PRIMARY KEY, server_id INTEGER, tag TEXT, remark TEXT, protocol TEXT, listen TEXT, port INTEGER, port_range TEXT, enabled INTEGER);
		INSERT INTO servers VALUES (1, 'Entry', '1.2.3.4', 'full', 'online', 'HK', 1), (2, 'Landing', '9.8.7.6', 'full', 'online', 'JP', 2);
		INSERT INTO xray_inbounds VALUES (42, 2, 'vless-jp', 'JP', 'vless', '0.0.0.0', 20001, '', 1);
	`)
	if err != nil {
		t.Fatal(err)
	}

	nodesJSON, _ := json.Marshal([]CanvasNode{
		{ID: "n1", Type: NodeEntryServer, ServerID: 1},
		{ID: "n2", Type: NodeXrayInbound, InboundID: 42, ServerID: 2},
	})
	hopsJSON, _ := json.Marshal([]CompiledHop{
		{
			HopID: "h0", HopIndex: 0, SourceNodeID: "n1", TargetNodeID: "n2",
			SourceServerID: 1, TargetServerID: 2, TargetHost: "9.8.7.6",
			TargetPort: 20000, TargetPortEnd: 20010,
			ListenPort: 30000, PortEnd: 30010,
		},
	})
	if _, err := db.ExecContext(ctx, `
		INSERT INTO forward_chains (id, name, mode, nodes_json, edges_json, compiled_hops_json, entry_domain, enabled, status)
		VALUES ('ch1', 'HK->JP', 'classic', ?, '[]', ?, 'entry.example.com', 1, 'active')`,
		string(nodesJSON), string(hopsJSON)); err != nil {
		t.Fatal(err)
	}

	store := NewStore(db)
	// Match by inboundID with port range offset (20001 - 20000 = 1 -> 30001).
	host, port, ok := store.ResolveInboundEntry(ctx, 42, "9.8.7.6", 20001)
	if !ok || host != "entry.example.com" || port != 30001 {
		t.Fatalf("unexpected resolve by inboundID: host=%q port=%d ok=%v", host, port, ok)
	}

	// Match by terminal host:port fallback (no inboundID).
	host, port, ok = store.ResolveInboundEntry(ctx, 0, "9.8.7.6", 20005)
	if !ok || host != "entry.example.com" || port != 30005 {
		t.Fatalf("unexpected resolve by host:port: host=%q port=%d ok=%v", host, port, ok)
	}

	// Empty EntryDomain falls back to entry server host (1.2.3.4).
	if _, err := db.ExecContext(ctx, `UPDATE forward_chains SET entry_domain = '' WHERE id = 'ch1'`); err != nil {
		t.Fatal(err)
	}
	host, port, ok = store.ResolveInboundEntry(ctx, 42, "9.8.7.6", 20000)
	if !ok || host != "1.2.3.4" || port != 30000 {
		t.Fatalf("expected fallback to entry server host, got host=%q port=%d ok=%v", host, port, ok)
	}

	// Disabled chain must not rewrite.
	if _, err := db.ExecContext(ctx, `UPDATE forward_chains SET enabled = 0 WHERE id = 'ch1'`); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := store.ResolveInboundEntry(ctx, 42, "9.8.7.6", 20000); ok {
		t.Fatalf("disabled chain should not rewrite")
	}
}
