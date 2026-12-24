package forward

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const defaultCloudflareAPIBase = "https://api.cloudflare.com/client/v4"

var safeCloudflareIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func validateCloudflareID(label, value string) error {
	trimmed := strings.TrimSpace(value)
	if !safeCloudflareIDRe.MatchString(trimmed) {
		return fmt.Errorf("%w: invalid cloudflare %s", ErrInvalidInput, label)
	}
	return nil
}

type storedDNSConfig struct {
	Provider      string `json:"provider"`
	APIToken      string `json:"api_token,omitempty"`
	ZoneID        string `json:"zone_id,omitempty"`
	RecordType    string `json:"record_type,omitempty"`
	RecordValue   string `json:"record_value,omitempty"`
	Proxied       bool   `json:"proxied,omitempty"`
	WebhookURL    string `json:"webhook_url,omitempty"`
	WebhookSecret string `json:"webhook_secret,omitempty"`
}

func (s *Service) normalizeAndEncryptDNS(ctx context.Context, req DNSBindRequest) (provider, domain, enc string, err error) {
	domain = strings.TrimSuffix(strings.TrimSpace(req.EntryDomain), ".")
	if err = ValidateDomainSyntax(domain); err != nil {
		return "", "", "", err
	}
	provider = strings.ToLower(strings.TrimSpace(req.DNSProvider))
	if provider == "" {
		provider = DNSProviderManual
	}
	switch provider {
	case DNSProviderManual:
		return provider, domain, "", nil
	case DNSProviderCloudflare:
		if strings.TrimSpace(req.APIToken) == "" || strings.TrimSpace(req.ZoneID) == "" {
			return "", "", "", fmt.Errorf("%w: cloudflare requires api_token and zone_id", ErrInvalidInput)
		}
		if err = validateCloudflareID("zone_id", req.ZoneID); err != nil {
			return "", "", "", err
		}
	case DNSProviderWebhook:
		if strings.TrimSpace(req.WebhookURL) == "" {
			return "", "", "", fmt.Errorf("%w: webhook requires webhook_url", ErrInvalidInput)
		}
		if err = ValidateWebhookURL(ctx, req.WebhookURL, s.ssrfPolicy); err != nil {
			return "", "", "", err
		}
	default:
		return "", "", "", fmt.Errorf("%w: unsupported dns_provider %q", ErrInvalidInput, provider)
	}

	if s.enc == nil {
		return "", "", "", fmt.Errorf("%w: encryptor is required for DNS credentials", ErrInvalidInput)
	}
	recType := strings.ToUpper(strings.TrimSpace(req.RecordType))
	if recType == "" {
		recType = "A"
		if ip := net.ParseIP(strings.TrimSpace(req.RecordValue)); ip != nil && ip.To4() == nil {
			recType = "AAAA"
		}
	}
	cfg := storedDNSConfig{
		Provider:      provider,
		APIToken:      strings.TrimSpace(req.APIToken),
		ZoneID:        strings.TrimSpace(req.ZoneID),
		RecordType:    recType,
		RecordValue:   strings.TrimSpace(req.RecordValue),
		Proxied:       req.Proxied,
		WebhookURL:    strings.TrimSpace(req.WebhookURL),
		WebhookSecret: strings.TrimSpace(req.WebhookSecret),
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", "", "", err
	}
	enc, err = s.enc.Encrypt(string(raw))
	if err != nil {
		return "", "", "", fmt.Errorf("forward: encrypt dns config: %w", err)
	}
	return provider, domain, enc, nil
}

func (s *Service) decryptDNSConfig(enc string) (*storedDNSConfig, error) {
	if strings.TrimSpace(enc) == "" {
		return nil, nil
	}
	if s.enc == nil {
		return nil, fmt.Errorf("%w: encryptor not configured", ErrDNSFailed)
	}
	plain, err := s.enc.Decrypt(enc)
	if err != nil {
		return nil, fmt.Errorf("%w: decrypt dns config: %v", ErrDNSFailed, err)
	}
	var cfg storedDNSConfig
	if err := json.Unmarshal([]byte(plain), &cfg); err != nil {
		return nil, fmt.Errorf("%w: decode dns config: %v", ErrDNSFailed, err)
	}
	return &cfg, nil
}

// BindChainDNS validates and persists entry domain binding & AES-256-GCM encrypted provider credentials.
func (s *Service) BindChainDNS(ctx context.Context, chainID string, req DNSBindRequest) (*ChainRecord, error) {
	chain, err := s.store.GetChain(ctx, chainID)
	if err != nil {
		return nil, err
	}
	provider, domain, enc, err := s.normalizeAndEncryptDNS(ctx, req)
	if err != nil {
		return nil, err
	}
	chain.EntryDomain = domain
	chain.DNSProvider = provider
	if provider == DNSProviderManual && req.APIToken == "" && req.WebhookURL == "" {
		chain.DNSConfigEnc = ""
	} else if enc != "" {
		chain.DNSConfigEnc = enc
	}
	if err := s.store.UpdateChainDNS(ctx, chain.ID, chain.EntryDomain, chain.DNSProvider, chain.DNSConfigEnc, chain.DNSRecordID, chain.DNSLastVerifiedAt); err != nil {
		return nil, err
	}
	return s.GetChain(ctx, chain.ID)
}

// VerifyChainDNS checks DNS resolution of the chain's entry_domain against the entry server host.
func (s *Service) VerifyChainDNS(ctx context.Context, chainID string) (*DNSVerifyResult, error) {
	chain, err := s.store.GetChain(ctx, chainID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(chain.EntryDomain) == "" {
		return nil, fmt.Errorf("%w: chain has no entry_domain configured", ErrInvalidInput)
	}
	expectedHost := s.resolveChainEntryHost(ctx, chain)
	expectedIPs := map[string]struct{}{}
	if expectedHost != "" {
		if ip := net.ParseIP(expectedHost); ip != nil {
			expectedIPs[ip.String()] = struct{}{}
		} else if ips, lerr := s.resolver.LookupHost(ctx, expectedHost); lerr == nil {
			for _, v := range ips {
				expectedIPs[v] = struct{}{}
			}
		}
	}

	now := s.now()
	res := &DNSVerifyResult{
		Domain:       chain.EntryDomain,
		ExpectedHost: expectedHost,
		ResolvedIPs:  []string{},
		VerifiedAt:   now,
	}
	if cname, cerr := net.DefaultResolver.LookupCNAME(ctx, chain.EntryDomain); cerr == nil {
		res.CNAME = strings.TrimSuffix(cname, ".")
	}
	ips, lerr := s.resolver.LookupHost(ctx, chain.EntryDomain)
	if lerr != nil {
		res.Error = lerr.Error()
		return res, nil
	}
	res.ResolvedIPs = ips
	if len(expectedIPs) == 0 {
		res.Matched = len(ips) > 0
	} else {
		for _, ip := range ips {
			if _, ok := expectedIPs[ip]; ok {
				res.Matched = true
				break
			}
		}
	}
	if res.Matched {
		_ = s.store.UpdateChainDNS(ctx, chain.ID, chain.EntryDomain, chain.DNSProvider, chain.DNSConfigEnc, chain.DNSRecordID, &now)
	}
	return res, nil
}

// SyncChainDNS automatically creates/updates the entry DNS record via Cloudflare API or Webhook.
func (s *Service) SyncChainDNS(ctx context.Context, chainID string) (*ChainRecord, error) {
	chain, err := s.store.GetChain(ctx, chainID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(chain.EntryDomain) == "" {
		return nil, fmt.Errorf("%w: entry_domain is required", ErrInvalidInput)
	}
	if chain.DNSProvider == DNSProviderManual {
		res, err := s.VerifyChainDNS(ctx, chainID)
		if err != nil {
			return nil, err
		}
		if !res.Matched {
			return nil, fmt.Errorf("%w: manual DNS record for %s does not match %s", ErrDNSFailed, res.Domain, res.ExpectedHost)
		}
		return s.GetChain(ctx, chainID)
	}
	cfg, err := s.decryptDNSConfig(chain.DNSConfigEnc)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, fmt.Errorf("%w: missing encrypted DNS credentials", ErrDNSFailed)
	}
	targetValue := cfg.RecordValue
	if targetValue == "" {
		targetValue = s.resolveChainEntryHost(ctx, chain)
	}
	if targetValue == "" {
		return nil, fmt.Errorf("%w: unable to determine entry server address for DNS record", ErrDNSFailed)
	}

	var recordID string
	switch chain.DNSProvider {
	case DNSProviderCloudflare:
		recordID, err = s.syncCloudflareRecord(ctx, chain.EntryDomain, targetValue, chain.DNSRecordID, cfg)
	case DNSProviderWebhook:
		recordID, err = s.syncWebhookRecord(ctx, chain.ID, chain.EntryDomain, targetValue, cfg)
	default:
		return nil, fmt.Errorf("%w: unsupported dns_provider %q", ErrUnsupported, chain.DNSProvider)
	}
	if err != nil {
		return nil, err
	}
	now := s.now()
	if err := s.store.UpdateChainDNS(ctx, chain.ID, chain.EntryDomain, chain.DNSProvider, chain.DNSConfigEnc, recordID, &now); err != nil {
		return nil, err
	}
	return s.GetChain(ctx, chain.ID)
}

func (s *Service) syncCloudflareRecord(ctx context.Context, domain, value, existingID string, cfg *storedDNSConfig) (string, error) {
	baseURL := strings.TrimRight(s.cloudflareAPIBase, "/")
	if baseURL == "" {
		baseURL = defaultCloudflareAPIBase
	}
	recType := cfg.RecordType
	if recType == "" {
		recType = "A"
		if ip := net.ParseIP(value); ip != nil && ip.To4() == nil {
			recType = "AAAA"
		}
	}
	bodyMap := map[string]any{
		"type":    recType,
		"name":    domain,
		"content": value,
		"ttl":     1,
		"proxied": cfg.Proxied,
	}
	payload, err := json.Marshal(bodyMap)
	if err != nil {
		return "", err
	}

	zoneID := strings.TrimSpace(cfg.ZoneID)
	if err := validateCloudflareID("zone_id", zoneID); err != nil {
		return "", err
	}
	method := http.MethodPost
	endpoint := fmt.Sprintf("%s/zones/%s/dns_records", baseURL, zoneID)
	if recID := strings.TrimSpace(existingID); recID != "" {
		if err := validateCloudflareID("dns_record_id", recID); err != nil {
			return "", err
		}
		method = http.MethodPut
		endpoint = fmt.Sprintf("%s/zones/%s/dns_records/%s", baseURL, zoneID, recID)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	req.Header.Set("Content-Type", "application/json")

	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: cloudflare request failed: %v", ErrDNSFailed, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	var parsed struct {
		Success bool `json:"success"`
		Result  struct {
			ID string `json:"id"`
		} `json:"result"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(respBody, &parsed)
	if resp.StatusCode >= 300 || !parsed.Success {
		msg := http.StatusText(resp.StatusCode)
		if len(parsed.Errors) > 0 && parsed.Errors[0].Message != "" {
			msg = parsed.Errors[0].Message
		}
		return "", fmt.Errorf("%w: cloudflare error: %s", ErrDNSFailed, msg)
	}
	return parsed.Result.ID, nil
}

func (s *Service) syncWebhookRecord(ctx context.Context, chainID, domain, value string, cfg *storedDNSConfig) (string, error) {
	if err := ValidateWebhookURL(ctx, cfg.WebhookURL, s.ssrfPolicy); err != nil {
		return "", err
	}
	recType := cfg.RecordType
	if recType == "" {
		recType = "A"
		if ip := net.ParseIP(value); ip != nil && ip.To4() == nil {
			recType = "AAAA"
		}
	}
	payload, err := json.Marshal(map[string]any{
		"chain_id": chainID,
		"domain":   domain,
		"type":     recType,
		"value":    value,
		"proxied":  cfg.Proxied,
		"ts":       s.now().Unix(),
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.WebhookURL, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.WebhookSecret != "" {
		mac := hmac.New(sha256.New, []byte(cfg.WebhookSecret))
		mac.Write(payload)
		req.Header.Set("X-Subseek-Signature", hex.EncodeToString(mac.Sum(nil)))
	}
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: webhook request failed: %v", ErrDNSFailed, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("%w: webhook returned HTTP %d", ErrDNSFailed, resp.StatusCode)
	}
	var parsed struct {
		RecordID string `json:"record_id"`
	}
	_ = json.Unmarshal(respBody, &parsed)
	return parsed.RecordID, nil
}
