package nodesync

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/AoiTrace/subseek/internal/xraywizard"
)

func TestWireGuardServerClientParityZeroDrift(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.NewTrafficRepository(filepath.Join(t.TempDir(), "wg_parity.db"))
	if err != nil {
		t.Fatalf("NewTrafficRepository: %v", err)
	}
	defer repo.Close()
	db := repo.DB()

	wgPriv, wgPub, _ := xraywizard.GenerateWireGuardKeyPair()
	settingsJSON := `{"secretKey":"` + wgPriv + `","address":["10.0.0.1/24"],"mtu":1420}`

	_, err = db.Exec(`
		INSERT INTO users (username, password_hash, role, created_at, updated_at) VALUES
			('u1', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u2', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
			('u3', 'h', 'user', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
		INSERT INTO servers (id, name, host, region, token_hash, token_prefix, hmac_secret_enc)
		VALUES (1, 'WG-Node', 'wg.example.com', 'US', 'h1', 'p1', 'e1');
		INSERT INTO xray_inbounds (id, server_id, tag, remark, protocol, transport, security, port, settings_json, stream_json, enabled)
		VALUES (7, 1, 'wg-7', 'WG-7', 'wireguard', 'raw', 'none', 51820, ?, '{}', 1);
		INSERT INTO packages (id, name, enabled) VALUES (1, 'WG-Pkg', 1);
		INSERT INTO package_node_settings (package_id, inbound_id, enabled) VALUES (1, 7, 1);
		INSERT INTO user_packages (id, username, package_id, credential_email, credential_uuid, credential_secret, status) VALUES
			(1, 'u1', 1, 'p1-u1', 'uuid-1', 'wg-secret-1', 'active'),
			(2, 'u2', 1, 'p2-u2', 'uuid-2', 'wg-secret-2', 'active'),
			(3, 'u3', 1, 'p3-u3', 'uuid-3', 'wg-secret-3', 'active');
	`, settingsJSON)
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}

	inbStore := xraywizard.NewSQLInboundStore(db)
	inb, err := inbStore.GetInbound(ctx, 7)
	if err != nil {
		t.Fatalf("GetInbound: %v", err)
	}

	creds := []xraywizard.ProtocolCredInput{
		{UserPackageID: 1, Username: "u1", CredentialEmail: "p1-u1", CredentialSecret: "wg-secret-1"},
		{UserPackageID: 2, Username: "u2", CredentialEmail: "p2-u2", CredentialSecret: "wg-secret-2"},
		{UserPackageID: 3, Username: "u3", CredentialEmail: "p3-u3", CredentialSecret: "wg-secret-3"},
	}

	srvSettings, err := xraywizard.CompileInboundSettingsForInbound(ctx, inbStore, *inb, creds)
	if err != nil {
		t.Fatalf("CompileInboundSettingsForInbound 3 users: %v", err)
	}
	serverIP := func(settings map[string]any, baseEmail string) string {
		for _, p := range settings["peers"].([]map[string]any) {
			_, b := xraywizard.DecodeRuntimeEmail(p["email"].(string))
			if b == baseEmail {
				return p["allowedIPs"].([]string)[0]
			}
		}
		t.Fatalf("peer %s not found in server settings", baseEmail)
		return ""
	}
	checkClientParity := func(email, secret, wantCIDR string) {
		alloc, aerr := inbStore.GetWireGuardPeerAllocation(ctx, inb.ID, email)
		if aerr != nil {
			t.Fatalf("GetWireGuardPeerAllocation(%s): %v", email, aerr)
		}
		wantIP := strings.TrimSuffix(wantCIDR, "/32")
		spec := InboundProxySpec{
			InboundID:    inb.ID,
			ServerID:     inb.ServerID,
			Tag:          inb.Tag,
			Name:         "WG-7",
			Host:         "wg.example.com",
			Port:         51820,
			Protocol:     "wireguard",
			SettingsJSON: settingsJSON,
			Credential: UserCredential{
				Email:               email,
				Password:            secret,
				AllocatedIP:         alloc.AllocatedIPv4,
				AllocatedAllowedIPs: alloc.AllowedIPs,
				ClientPrivateKey:    alloc.ClientPrivateKey,
			},
		}
		clash, cerr := BuildClashProxy(spec)
		if cerr != nil {
			t.Fatalf("BuildClashProxy(%s): %v", email, cerr)
		}
		if clash["ip"] != wantIP || clash["public-key"] != wgPub || clash["private-key"] != alloc.ClientPrivateKey {
			t.Fatalf("Clash mismatch for %s: got %+v want ip=%s pub=%s", email, clash, wantIP, wgPub)
		}
		sb, serr := BuildSingBoxOutbound(spec)
		if serr != nil {
			t.Fatalf("BuildSingBoxOutbound(%s): %v", email, serr)
		}
		localAddrs, _ := sb["local_address"].([]string)
		if len(localAddrs) == 0 || localAddrs[0] != wantCIDR || sb["private_key"] != alloc.ClientPrivateKey {
			t.Fatalf("sing-box mismatch for %s: got %+v want addr=%s", email, sb, wantCIDR)
		}
		wgConf, werr := BuildWireGuardConfig(spec)
		if werr != nil {
			t.Fatalf("BuildWireGuardConfig(%s): %v", email, werr)
		}
		if !strings.Contains(wgConf, "Address = "+wantCIDR) || !strings.Contains(wgConf, "PrivateKey = "+alloc.ClientPrivateKey) {
			t.Fatalf("WG conf mismatch for %s:\n%s", email, wgConf)
		}
		uri := BuildShareURI(spec)
		if !strings.Contains(uri, "address="+wantIP+"%2F32") {
			t.Fatalf("WG URI mismatch for %s: %s", email, uri)
		}
	}

	origU1 := serverIP(srvSettings, "p1-u1")
	origU2 := serverIP(srvSettings, "p2-u2")
	origU3 := serverIP(srvSettings, "p3-u3")
	checkClientParity("p1-u1", "wg-secret-1", origU1)
	checkClientParity("p2-u2", "wg-secret-2", origU2)
	checkClientParity("p3-u3", "wg-secret-3", origU3)

	// Delete u1 and recompile u2, u3.
	srvSettings2, err := xraywizard.CompileInboundSettingsForInbound(ctx, inbStore, *inb, creds[1:])
	if err != nil {
		t.Fatalf("recompile without u1: %v", err)
	}
	if gotU2 := serverIP(srvSettings2, "p2-u2"); gotU2 != origU2 {
		t.Fatalf("u2 IP drifted: %s -> %s", origU2, gotU2)
	}
	if gotU3 := serverIP(srvSettings2, "p3-u3"); gotU3 != origU3 {
		t.Fatalf("u3 IP drifted: %s -> %s", origU3, gotU3)
	}
	checkClientParity("p2-u2", "wg-secret-2", origU2)
	checkClientParity("p3-u3", "wg-secret-3", origU3)

	// ListUserInboundURIs uses persisted allocation for u2 and u3 without drift.
	items, err := ListUserInboundURIs(ctx, db, URIFilter{InboundID: 7}, nil)
	if err != nil {
		t.Fatalf("ListUserInboundURIs: %v", err)
	}
	for _, it := range items {
		switch it.CredentialEmail {
		case "p2-u2":
			if !strings.Contains(it.URI, "address="+strings.TrimSuffix(origU2, "/32")+"%2F32") {
				t.Fatalf("ListUserInboundURIs drifted for p2-u2: %s want %s", it.URI, origU2)
			}
		case "p3-u3":
			if !strings.Contains(it.URI, "address="+strings.TrimSuffix(origU3, "/32")+"%2F32") {
				t.Fatalf("ListUserInboundURIs drifted for p3-u3: %s want %s", it.URI, origU3)
			}
		}
	}

	// Add u4 -> must reclaim u1's freed 10.0.0.2/32 slot!
	u4 := xraywizard.ProtocolCredInput{UserPackageID: 4, Username: "u4", CredentialEmail: "p4-u4", CredentialSecret: "wg-secret-4"}
	srvSettings3, err := xraywizard.CompileInboundSettingsForInbound(ctx, inbStore, *inb, []xraywizard.ProtocolCredInput{creds[1], creds[2], u4})
	if err != nil {
		t.Fatalf("recompile with u4: %v", err)
	}
	if gotU4 := serverIP(srvSettings3, "p4-u4"); gotU4 != origU1 {
		t.Fatalf("u4 did not reclaim freed slot %s, got %s", origU1, gotU4)
	}
	checkClientParity("p4-u4", "wg-secret-4", origU1)
}

func TestSS2022PreviewMatchesNodeSyncByteForByte(t *testing.T) {
	for _, method := range []string{"2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm"} {
		t.Run(method, func(t *testing.T) {
			res, err := xraywizard.PreviewInboundJSON(xraywizard.BuildRequest{
				Tag:        "ss-parity",
				Remark:     "SS-Parity",
				PublicHost: "ss.example.com",
				Port:       8388,
				Protocol:   "shadowsocks",
				Transport:  "raw",
				Security:   "none",
				Users:      []xraywizard.UserInput{{Email: "u1", Password: "raw-user-secret-value"}},
				Options:    xraywizard.BuildOptions{Method: method},
			})
			if err != nil {
				t.Fatalf("PreviewInboundJSON: %v", err)
			}
			spec := InboundProxySpec{
				Tag:          "ss-parity",
				Name:         "SS-Parity",
				Host:         "ss.example.com",
				Port:         8388,
				Protocol:     "shadowsocks",
				Transport:    "raw",
				Security:     "none",
				SettingsJSON: res.SettingsJSON,
				StreamJSON:   res.StreamJSON,
				Credential:   UserCredential{Email: "u1", Password: "raw-user-secret-value"},
			}
			clash, err := BuildClashProxy(spec)
			if err != nil {
				t.Fatalf("BuildClashProxy: %v", err)
			}
			sb, err := BuildSingBoxOutbound(spec)
			if err != nil {
				t.Fatalf("BuildSingBoxOutbound: %v", err)
			}
			uri := BuildShareURI(spec)

			if clash["password"] != res.ClashMeta["password"] {
				t.Fatalf("Clash password mismatch: nodesync=%v wizard=%v", clash["password"], res.ClashMeta["password"])
			}
			if sb["password"] != res.SingBoxOutbound["password"] {
				t.Fatalf("sing-box password mismatch: nodesync=%v wizard=%v", sb["password"], res.SingBoxOutbound["password"])
			}
			if uri != res.ShareURI {
				t.Fatalf("URI mismatch: nodesync=%s wizard=%s", uri, res.ShareURI)
			}
		})
	}
}

func TestMasqueIncludesCompositeUsernameAcrossOutputs(t *testing.T) {
	spec := InboundProxySpec{
		Tag:          "mq-hk",
		Name:         "MASQUE-HK",
		Host:         "mq.example.com",
		Port:         8443,
		Protocol:     "masque",
		Transport:    "masque",
		Security:     "tls",
		SettingsJSON: `{"address":["10.88.0.1/24"],"mtu":1280}`,
		StreamJSON:   `{"network":"masque","security":"tls","tlsSettings":{"serverName":"mq.example.com"}}`,
		Credential:   UserCredential{Email: "p5-alice", Password: "secret-pw"},
	}
	wantUser := xraywizard.EncodeRuntimeEmail("mq-hk", "p5-alice")
	clash, err := BuildClashProxy(spec)
	if err != nil {
		t.Fatalf("BuildClashProxy: %v", err)
	}
	if clash["username"] != wantUser {
		t.Fatalf("Clash masque username = %v, want %q", clash["username"], wantUser)
	}
	sb, err := BuildSingBoxOutbound(spec)
	if err != nil {
		t.Fatalf("BuildSingBoxOutbound: %v", err)
	}
	if sb["username"] != wantUser {
		t.Fatalf("sing-box masque username = %v, want %q", sb["username"], wantUser)
	}
	uri := BuildShareURI(spec)
	if !strings.HasPrefix(uri, "masque://mq-hk~~p5-alice:secret-pw@mq.example.com:8443") {
		t.Fatalf("MASQUE URI missing composite username: %s", uri)
	}
}
