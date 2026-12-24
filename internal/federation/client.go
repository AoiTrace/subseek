package federation

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var blockedCIDRs = func() []*net.IPNet {
	cidrs := []string{
		"0.0.0.0/8",
		"10.0.0.0/8",
		"100.64.0.0/10",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"172.16.0.0/12",
		"192.0.0.0/24",
		"192.0.2.0/24",
		"192.168.0.0/16",
		"198.18.0.0/15",
		"198.51.100.0/24",
		"203.0.113.0/24",
		"224.0.0.0/4",
		"240.0.0.0/4",
		"::1/128",
		"::/128",
		"fc00::/7",
		"fe80::/10",
		"ff00::/8",
		"2001:db8::/32",
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		if _, n, err := net.ParseCIDR(c); err == nil {
			out = append(out, n)
		}
	}
	return out
}()

func isBlockedIP(ip net.IP, allowLoopback bool) bool {
	if ip == nil {
		return true
	}
	if allowLoopback && ip.IsLoopback() {
		return false
	}
	for _, n := range blockedCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// Client speaks the X25519 ECDH + HKDF-SHA256 + AES-256-GCM /api/child/* protocol to a remote Owner.
type Client struct {
	ownerURL      string
	token         string
	ownerPub      *ecdh.PublicKey
	ownerPubB64   string
	allowLoopback bool
	httpClient    *http.Client
	resolver      func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// NewClient constructs a federation consumer client for a remote owner URL.
func NewClient(ownerURL, token, ownerPubB64 string, allowLoopback bool, baseClient *http.Client, resolver func(ctx context.Context, host string) ([]net.IPAddr, error)) (*Client, error) {
	cleaned, err := validateOwnerURL(ownerURL, allowLoopback)
	if err != nil {
		return nil, err
	}
	if resolver == nil {
		resolver = net.DefaultResolver.LookupIPAddr
	}
	c := &Client{
		ownerURL:      cleaned,
		token:         token,
		ownerPubB64:   strings.TrimSpace(ownerPubB64),
		allowLoopback: allowLoopback,
		resolver:      resolver,
	}
	if c.ownerPubB64 != "" {
		pub, err := DecodePublicKey(c.ownerPubB64)
		if err != nil {
			return nil, err
		}
		c.ownerPub = pub
	}
	if baseClient != nil {
		cp := *baseClient
		cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
		c.httpClient = &cp
	} else {
		dialer := &net.Dialer{Timeout: 8 * time.Second}
		tr := &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				ip, err := c.resolveSafeIP(ctx, host)
				if err != nil {
					return nil, err
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			},
		}
		c.httpClient = &http.Client{
			Timeout:   15 * time.Second,
			Transport: tr,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return c, nil
}

func (c *Client) resolveSafeIP(ctx context.Context, host string) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip, c.allowLoopback) {
			return nil, ErrSSRFBlocked
		}
		return ip, nil
	}
	addrs, err := c.resolver(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("resolve %s: %w", host, ErrSSRFBlocked)
	}
	for _, a := range addrs {
		if isBlockedIP(a.IP, c.allowLoopback) {
			return nil, ErrSSRFBlocked
		}
	}
	return addrs[0].IP, nil
}

// Handshake verifies the share token with the owner and retrieves its X25519 public key and quota limits.
func (c *Client) Handshake(ctx context.Context, expectedPrefix string) (*HandshakeResponse, error) {
	_, consumerPub, err := GenerateX25519KeyPair()
	if err != nil {
		return nil, err
	}
	nonceHex, err := GenerateNonce()
	if err != nil {
		return nil, err
	}
	ts := fmt.Sprintf("%d", time.Now().UTC().Unix())
	body, err := json.Marshal(HandshakeRequest{
		ConsumerPub: consumerPub,
		Prefix:      expectedPrefix,
	})
	if err != nil {
		return nil, err
	}
	endpoint := c.ownerURL + "/api/child/handshake"
	if err := c.checkURLHost(ctx, endpoint); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderFedToken, c.token)
	req.Header.Set(HeaderFedTimestamp, ts)
	req.Header.Set(HeaderFedNonce, nonceHex)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxRequestBodyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, parseRemoteError(resp.StatusCode, raw)
	}
	var out HandshakeResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	pub, err := DecodePublicKey(out.OwnerPub)
	if err != nil {
		return nil, err
	}
	c.ownerPub = pub
	c.ownerPubB64 = out.OwnerPub
	return &out, nil
}

func (c *Client) checkURLHost(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	_, err = c.resolveSafeIP(ctx, u.Hostname())
	return err
}

// DoEncrypted performs a mutually AES-256-GCM encrypted request against a whitelisted /api/child/* endpoint.
func (c *Client) DoEncrypted(ctx context.Context, method, pathAndQuery string, reqPayload any, respOut any) error {
	if c.ownerPub == nil {
		return ErrInvalidPublicKey
	}
	if !strings.HasPrefix(pathAndQuery, "/api/child/") {
		return ErrForbiddenPath
	}
	if err := c.checkURLHost(ctx, c.ownerURL+pathAndQuery); err != nil {
		return err
	}
	priv, clientPubB64, err := GenerateX25519KeyPair()
	if err != nil {
		return err
	}
	nonceHex, err := GenerateNonce()
	if err != nil {
		return err
	}
	nonceBytes, err := decodeNonceHex(nonceHex)
	if err != nil {
		return err
	}
	reqKey, respKey, err := DeriveSessionKeys(priv, c.ownerPub, nonceBytes)
	if err != nil {
		return err
	}
	ts := fmt.Sprintf("%d", time.Now().UTC().Unix())

	var bodyReader io.Reader
	if reqPayload != nil && method != http.MethodGet && method != http.MethodHead {
		plain, err := json.Marshal(reqPayload)
		if err != nil {
			return err
		}
		env, err := SealEnvelope(reqKey, plain, requestAAD(method, pathAndQuery, ts, nonceHex), nonceHex, clientPubB64)
		if err != nil {
			return err
		}
		envBytes, err := json.Marshal(env)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(envBytes)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.ownerURL+pathAndQuery, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set(HeaderFedToken, c.token)
	req.Header.Set(HeaderFedTimestamp, ts)
	req.Header.Set(HeaderFedNonce, nonceHex)
	req.Header.Set(HeaderFedClientPub, clientPubB64)
	req.Header.Set(HeaderFedAuth, ComputeRequestMAC(reqKey, requestAAD(method, pathAndQuery, ts, nonceHex)))
	if bodyReader != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxRequestBodyBytes))
	if err != nil {
		return err
	}

	var env EncryptedEnvelope
	if json.Unmarshal(raw, &env) == nil && env.Version == 1 && env.Ciphertext != "" {
		plain, err := OpenEnvelope(respKey, env, responseAAD(resp.StatusCode, pathAndQuery, ts, nonceHex))
		if err != nil {
			return err
		}
		if resp.StatusCode >= 400 {
			return parseRemoteError(resp.StatusCode, plain)
		}
		if respOut != nil && len(plain) > 0 {
			return json.Unmarshal(plain, respOut)
		}
		return nil
	}

	if resp.StatusCode >= 400 {
		return parseRemoteError(resp.StatusCode, raw)
	}
	return ErrDecryptFailed
}

func parseRemoteError(status int, raw []byte) error {
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil && strings.TrimSpace(body.Error) != "" {
		return fmt.Errorf("remote HTTP %d: %s", status, body.Error)
	}
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		msg = http.StatusText(status)
	}
	return fmt.Errorf("remote HTTP %d: %s", status, msg)
}
