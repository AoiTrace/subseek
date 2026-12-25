package xraywizard

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

func TestRound3P1WireGuardSubnetExhaustedSkipsOverflowPeer(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	store := NewSQLInboundStore(db)
	wgPriv, _, err := GenerateWireGuardKeyPair()
	if err != nil {
		t.Fatalf("generate wg keypair: %v", err)
	}
	inb := InboundRecord{
		ID:           301,
		Tag:          "wg-small",
		Protocol:     "wireguard",
		Transport:    "raw",
		Security:     "none",
		SettingsJSON: `{"secretKey":"` + wgPriv + `","address":["10.9.0.1/30"],"mtu":1420}`,
	}
	u1 := ProtocolCredInput{UserPackageID: 1, Username: "alice", CredentialEmail: "p1-alice", CredentialSecret: "secret-alice"}
	u2 := ProtocolCredInput{UserPackageID: 2, Username: "bob", CredentialEmail: "p2-bob", CredentialSecret: "secret-bob"}
	u3 := ProtocolCredInput{UserPackageID: 3, Username: "carol", CredentialEmail: "p3-carol", CredentialSecret: "secret-carol"}

	// /30 only has 1 assignable peer slot (10.9.0.2; .0 net, .1 server, .3 bcast).
	// Overflow users bob & carol MUST be skipped cleanly instead of failing compilation.
	settings, err := CompileInboundSettingsForInbound(ctx, store, inb, []ProtocolCredInput{u1, u2, u3})
	if err != nil {
		t.Fatalf("CRIT-01 BUG: expected /30 WireGuard compile to skip overflow peers, got error: %v", err)
	}
	peers, _ := settings["peers"].([]map[string]any)
	if len(peers) != 1 {
		t.Fatalf("expected exactly 1 allocated peer on /30 subnet, got %d: %+v", len(peers), peers)
	}
	_, email := DecodeRuntimeEmail(peers[0]["email"].(string))
	if email != "p1-alice" {
		t.Fatalf("expected alice to keep allocated slot, got %q", email)
	}
	ips, _ := peers[0]["allowedIPs"].([]string)
	if len(ips) != 1 || ips[0] != "10.9.0.2/32" {
		t.Fatalf("unexpected allocated allowedIPs: %+v", ips)
	}

	// Non-exhaustion errors (e.g. missing secret for a new peer) MUST still return an error.
	bad := ProtocolCredInput{UserPackageID: 4, Username: "dave", CredentialEmail: "p4-dave", CredentialSecret: ""}
	if _, err := CompileInboundSettingsForInbound(ctx, store, inb, []ProtocolCredInput{u1, bad}); err == nil {
		t.Fatalf("expected non-exhaustion error (missing secret) to fail compilation")
	}
}
