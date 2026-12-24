package acme

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// DNSProvider abstracts DNS-01 TXT record provisioning and cleanup.
type DNSProvider interface {
	Name() string
	Present(ctx context.Context, fqdn, value string) error
	CleanUp(ctx context.Context, fqdn, value string) error
}

// NewDNSProvider builds one of the supported built-in DNS-01 providers.
func NewDNSProvider(name string, creds map[string]string, httpClient *http.Client) (DNSProvider, error) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "cloudflare":
		tok := creds["api_token"]
		if tok == "" {
			return nil, errors.New("cloudflare requires api_token")
		}
		return &CloudflareDNSProvider{APIToken: tok, BaseURL: creds["base_url"], Client: httpClient, records: map[string]cfRecordRef{}}, nil
	case "aliyun":
		if creds["access_key_id"] == "" || creds["access_key_secret"] == "" {
			return nil, errors.New("aliyun requires access_key_id and access_key_secret")
		}
		return &AliyunDNSProvider{AccessKeyID: creds["access_key_id"], AccessKeySecret: creds["access_key_secret"], BaseURL: creds["base_url"], Client: httpClient, records: map[string]string{}}, nil
	case "tencent":
		if creds["secret_id"] == "" || creds["secret_key"] == "" {
			return nil, errors.New("tencent requires secret_id and secret_key")
		}
		return &TencentDNSProvider{SecretID: creds["secret_id"], SecretKey: creds["secret_key"], BaseURL: creds["base_url"], Client: httpClient, records: map[string]tcRecordRef{}}, nil
	case "dnspod":
		if creds["login_token"] == "" && (creds["id"] == "" || creds["token"] == "") {
			return nil, errors.New("dnspod requires login_token or id+token")
		}
		lt := creds["login_token"]
		if lt == "" {
			lt = creds["id"] + "," + creds["token"]
		}
		return &DNSPodDNSProvider{LoginToken: lt, BaseURL: creds["base_url"], Client: httpClient, records: map[string]dpRecordRef{}}, nil
	case "namesilo":
		if creds["api_key"] == "" {
			return nil, errors.New("namesilo requires api_key")
		}
		return &NameSiloDNSProvider{APIKey: creds["api_key"], BaseURL: creds["base_url"], Client: httpClient, records: map[string]nsRecordRef{}}, nil
	case "godaddy":
		if creds["api_key"] == "" || creds["api_secret"] == "" {
			return nil, errors.New("godaddy requires api_key and api_secret")
		}
		return &GoDaddyDNSProvider{APIKey: creds["api_key"], APISecret: creds["api_secret"], BaseURL: creds["base_url"], Client: httpClient}, nil
	default:
		return nil, fmt.Errorf("unsupported dns provider: %q", name)
	}
}

func splitRecordFQDN(fqdn string) (domain, rr string) {
	clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(fqdn)), ".")
	parts := strings.Split(clean, ".")
	if len(parts) <= 2 {
		return clean, "@"
	}
	// Heuristic: keep last 2 labels as registrable domain; overrideable in provider zone lookup.
	domain = strings.Join(parts[len(parts)-2:], ".")
	rr = strings.Join(parts[:len(parts)-2], ".")
	return domain, rr
}

// --- Cloudflare ---

type cfRecordRef struct{ ZoneID, RecordID string }

type CloudflareDNSProvider struct {
	APIToken string
	BaseURL  string
	Client   *http.Client
	mu       sync.Mutex
	records  map[string]cfRecordRef
}

func (p *CloudflareDNSProvider) Name() string { return "cloudflare" }

func (p *CloudflareDNSProvider) base() string {
	if p.BaseURL != "" {
		return strings.TrimRight(p.BaseURL, "/")
	}
	return "https://api.cloudflare.com/client/v4"
}

func (p *CloudflareDNSProvider) findZoneID(ctx context.Context, fqdn string) (string, error) {
	labels := strings.Split(strings.TrimSuffix(strings.ToLower(fqdn), "."), ".")
	for i := 0; i <= len(labels)-2; i++ {
		candidate := strings.Join(labels[i:], ".")
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base()+"/zones?name="+url.QueryEscape(candidate), nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+p.APIToken)
		resp, err := p.Client.Do(req)
		if err != nil {
			return "", err
		}
		var out struct {
			Success bool `json:"success"`
			Result  []struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if out.Success && len(out.Result) > 0 {
			return out.Result[0].ID, nil
		}
	}
	return "", fmt.Errorf("cloudflare zone not found for %s", fqdn)
}

func (p *CloudflareDNSProvider) Present(ctx context.Context, fqdn, value string) error {
	zoneID, err := p.findZoneID(ctx, fqdn)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{
		"type":    "TXT",
		"name":    strings.TrimSuffix(fqdn, "."),
		"content": value,
		"ttl":     120,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base()+"/zones/"+zoneID+"/dns_records", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out struct {
		Success bool `json:"success"`
		Result  struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	if !out.Success || resp.StatusCode >= 300 {
		return fmt.Errorf("cloudflare create TXT failed: HTTP %d", resp.StatusCode)
	}
	p.mu.Lock()
	if p.records == nil {
		p.records = map[string]cfRecordRef{}
	}
	p.records[fqdn+"|"+value] = cfRecordRef{ZoneID: zoneID, RecordID: out.Result.ID}
	p.mu.Unlock()
	return nil
}

func (p *CloudflareDNSProvider) CleanUp(ctx context.Context, fqdn, value string) error {
	p.mu.Lock()
	ref, ok := p.records[fqdn+"|"+value]
	delete(p.records, fqdn+"|"+value)
	p.mu.Unlock()
	if !ok {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, p.base()+"/zones/"+ref.ZoneID+"/dns_records/"+ref.RecordID, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIToken)
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// --- Aliyun Alidns (HMAC-SHA1 signed API) ---

type AliyunDNSProvider struct {
	AccessKeyID     string
	AccessKeySecret string
	BaseURL         string
	Client          *http.Client
	mu              sync.Mutex
	records         map[string]string
}

func (p *AliyunDNSProvider) Name() string { return "aliyun" }

func (p *AliyunDNSProvider) base() string {
	if p.BaseURL != "" {
		return strings.TrimRight(p.BaseURL, "/")
	}
	return "https://alidns.aliyuncs.com"
}

func aliyunPercentEncode(s string) string {
	enc := url.QueryEscape(s)
	enc = strings.ReplaceAll(enc, "+", "%20")
	enc = strings.ReplaceAll(enc, "*", "%2A")
	enc = strings.ReplaceAll(enc, "%7E", "~")
	return enc
}

func (p *AliyunDNSProvider) call(ctx context.Context, params map[string]string, out any) error {
	params["Format"] = "JSON"
	params["Version"] = "2015-01-09"
	params["AccessKeyId"] = p.AccessKeyID
	params["SignatureMethod"] = "HMAC-SHA1"
	params["Timestamp"] = time.Now().UTC().Format("2006-01-02T15:04:05Z")
	params["SignatureVersion"] = "1.0"
	params["SignatureNonce"] = uuid.NewString()

	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, aliyunPercentEncode(k)+"="+aliyunPercentEncode(params[k]))
	}
	canonical := strings.Join(parts, "&")
	stringToSign := "GET&%2F&" + aliyunPercentEncode(canonical)
	mac := hmac.New(sha1.New, []byte(p.AccessKeySecret+"&"))
	_, _ = mac.Write([]byte(stringToSign))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	fullURL := p.base() + "/?" + canonical + "&Signature=" + aliyunPercentEncode(sig)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return err
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("aliyun DNS error HTTP %d: %s", resp.StatusCode, string(b))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (p *AliyunDNSProvider) Present(ctx context.Context, fqdn, value string) error {
	domain, rr := splitRecordFQDN(fqdn)
	var out struct {
		RecordID string `json:"RecordId"`
	}
	if err := p.call(ctx, map[string]string{
		"Action":     "AddDomainRecord",
		"DomainName": domain,
		"RR":         rr,
		"Type":       "TXT",
		"Value":      value,
	}, &out); err != nil {
		return err
	}
	p.mu.Lock()
	if p.records == nil {
		p.records = map[string]string{}
	}
	p.records[fqdn+"|"+value] = out.RecordID
	p.mu.Unlock()
	return nil
}

func (p *AliyunDNSProvider) CleanUp(ctx context.Context, fqdn, value string) error {
	p.mu.Lock()
	id, ok := p.records[fqdn+"|"+value]
	delete(p.records, fqdn+"|"+value)
	p.mu.Unlock()
	if !ok || id == "" {
		return nil
	}
	return p.call(ctx, map[string]string{
		"Action":   "DeleteDomainRecord",
		"RecordId": id,
	}, nil)
}

// --- Tencent Cloud DNSPod v3 (TC3-HMAC-SHA256) ---

type tcRecordRef struct {
	Domain   string
	RecordID int64
}

type TencentDNSProvider struct {
	SecretID  string
	SecretKey string
	BaseURL   string
	Client    *http.Client
	mu        sync.Mutex
	records   map[string]tcRecordRef
}

func (p *TencentDNSProvider) Name() string { return "tencent" }

func (p *TencentDNSProvider) base() string {
	if p.BaseURL != "" {
		return strings.TrimRight(p.BaseURL, "/")
	}
	return "https://dnspod.tencentcloudapi.com"
}

func tcHMAC(key, msg []byte) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write(msg)
	return h.Sum(nil)
}

func (p *TencentDNSProvider) call(ctx context.Context, action string, payload any, out any) error {
	body, _ := json.Marshal(payload)
	now := time.Now().UTC()
	ts := fmt.Sprintf("%d", now.Unix())
	date := now.Format("2006-01-02")
	service := "dnspod"
	host := "dnspod.tencentcloudapi.com"
	if u, err := url.Parse(p.base()); err == nil && u.Host != "" {
		host = u.Host
	}
	bodyHash := sha256.Sum256(body)
	canonicalHeaders := fmt.Sprintf("content-type:application/json; charset=utf-8\nhost:%s\n", host)
	signedHeaders := "content-type;host"
	canonicalReq := strings.Join([]string{"POST", "/", "", canonicalHeaders, signedHeaders, hex.EncodeToString(bodyHash[:])}, "\n")
	credScope := fmt.Sprintf("%s/%s/tc3_request", date, service)
	canonHash := sha256.Sum256([]byte(canonicalReq))
	strToSign := strings.Join([]string{"TC3-HMAC-SHA256", ts, credScope, hex.EncodeToString(canonHash[:])}, "\n")
	secretDate := tcHMAC([]byte("TC3"+p.SecretKey), []byte(date))
	secretService := tcHMAC(secretDate, []byte(service))
	secretSigning := tcHMAC(secretService, []byte("tc3_request"))
	sig := hex.EncodeToString(tcHMAC(secretSigning, []byte(strToSign)))
	auth := fmt.Sprintf("TC3-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", p.SecretID, credScope, signedHeaders, sig)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base()+"/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Host", host)
	req.Header.Set("X-TC-Action", action)
	req.Header.Set("X-TC-Version", "2021-03-23")
	req.Header.Set("X-TC-Timestamp", ts)

	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("tencent dnspod error HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (p *TencentDNSProvider) Present(ctx context.Context, fqdn, value string) error {
	domain, sub := splitRecordFQDN(fqdn)
	var out struct {
		Response struct {
			RecordID int64 `json:"RecordId"`
			Error    *struct {
				Message string `json:"Message"`
			} `json:"Error"`
		} `json:"Response"`
	}
	if err := p.call(ctx, "CreateRecord", map[string]any{
		"Domain":     domain,
		"SubDomain":  sub,
		"RecordType": "TXT",
		"RecordLine": "默认",
		"Value":      value,
	}, &out); err != nil {
		return err
	}
	if out.Response.Error != nil {
		return errors.New("tencent dnspod: " + out.Response.Error.Message)
	}
	p.mu.Lock()
	if p.records == nil {
		p.records = map[string]tcRecordRef{}
	}
	p.records[fqdn+"|"+value] = tcRecordRef{Domain: domain, RecordID: out.Response.RecordID}
	p.mu.Unlock()
	return nil
}

func (p *TencentDNSProvider) CleanUp(ctx context.Context, fqdn, value string) error {
	p.mu.Lock()
	ref, ok := p.records[fqdn+"|"+value]
	delete(p.records, fqdn+"|"+value)
	p.mu.Unlock()
	if !ok {
		return nil
	}
	return p.call(ctx, "DeleteRecord", map[string]any{
		"Domain":   ref.Domain,
		"RecordId": ref.RecordID,
	}, nil)
}

// --- DNSPod Classic ---

type dpRecordRef struct {
	Domain   string
	RecordID string
}

type DNSPodDNSProvider struct {
	LoginToken string
	BaseURL    string
	Client     *http.Client
	mu         sync.Mutex
	records    map[string]dpRecordRef
}

func (p *DNSPodDNSProvider) Name() string { return "dnspod" }

func (p *DNSPodDNSProvider) base() string {
	if p.BaseURL != "" {
		return strings.TrimRight(p.BaseURL, "/")
	}
	return "https://dnsapi.cn"
}

func (p *DNSPodDNSProvider) postForm(ctx context.Context, path string, form url.Values, out any) error {
	form.Set("login_token", p.LoginToken)
	form.Set("format", "json")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base()+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("dnspod error HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (p *DNSPodDNSProvider) Present(ctx context.Context, fqdn, value string) error {
	domain, sub := splitRecordFQDN(fqdn)
	var out struct {
		Status struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"status"`
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	err := p.postForm(ctx, "/Record.Create", url.Values{
		"domain":      {domain},
		"sub_domain":  {sub},
		"record_type": {"TXT"},
		"record_line": {"默认"},
		"value":       {value},
	}, &out)
	if err != nil {
		return err
	}
	if out.Status.Code != "1" {
		return fmt.Errorf("dnspod create failed: %s", out.Status.Message)
	}
	p.mu.Lock()
	if p.records == nil {
		p.records = map[string]dpRecordRef{}
	}
	p.records[fqdn+"|"+value] = dpRecordRef{Domain: domain, RecordID: out.Record.ID}
	p.mu.Unlock()
	return nil
}

func (p *DNSPodDNSProvider) CleanUp(ctx context.Context, fqdn, value string) error {
	p.mu.Lock()
	ref, ok := p.records[fqdn+"|"+value]
	delete(p.records, fqdn+"|"+value)
	p.mu.Unlock()
	if !ok {
		return nil
	}
	return p.postForm(ctx, "/Record.Remove", url.Values{
		"domain":    {ref.Domain},
		"record_id": {ref.RecordID},
	}, nil)
}

// --- NameSilo ---

type nsRecordRef struct {
	Domain   string
	RecordID string
}

type NameSiloDNSProvider struct {
	APIKey  string
	BaseURL string
	Client  *http.Client
	mu      sync.Mutex
	records map[string]nsRecordRef
}

func (p *NameSiloDNSProvider) Name() string { return "namesilo" }

func (p *NameSiloDNSProvider) base() string {
	if p.BaseURL != "" {
		return strings.TrimRight(p.BaseURL, "/")
	}
	return "https://www.namesilo.com/api"
}

func (p *NameSiloDNSProvider) Present(ctx context.Context, fqdn, value string) error {
	domain, rr := splitRecordFQDN(fqdn)
	q := url.Values{
		"version": {"1"}, "type": {"xml"}, "key": {p.APIKey},
		"domain": {domain}, "rrtype": {"TXT"}, "rrhost": {rr}, "rrvalue": {value}, "rrttl": {"3600"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base()+"/dnsAddRecord?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out struct {
		Reply struct {
			Code     int    `xml:"code"`
			Detail   string `xml:"detail"`
			RecordID string `xml:"record_id"`
		} `xml:"reply"`
	}
	if err := xml.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	if out.Reply.Code != 300 {
		return fmt.Errorf("namesilo dnsAddRecord failed: %d %s", out.Reply.Code, out.Reply.Detail)
	}
	p.mu.Lock()
	if p.records == nil {
		p.records = map[string]nsRecordRef{}
	}
	p.records[fqdn+"|"+value] = nsRecordRef{Domain: domain, RecordID: out.Reply.RecordID}
	p.mu.Unlock()
	return nil
}

func (p *NameSiloDNSProvider) CleanUp(ctx context.Context, fqdn, value string) error {
	p.mu.Lock()
	ref, ok := p.records[fqdn+"|"+value]
	delete(p.records, fqdn+"|"+value)
	p.mu.Unlock()
	if !ok {
		return nil
	}
	q := url.Values{
		"version": {"1"}, "type": {"xml"}, "key": {p.APIKey},
		"domain": {ref.Domain}, "rrid": {ref.RecordID},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base()+"/dnsDeleteRecord?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// --- GoDaddy ---

type GoDaddyDNSProvider struct {
	APIKey    string
	APISecret string
	BaseURL   string
	Client    *http.Client
}

func (p *GoDaddyDNSProvider) Name() string { return "godaddy" }

func (p *GoDaddyDNSProvider) base() string {
	if p.BaseURL != "" {
		return strings.TrimRight(p.BaseURL, "/")
	}
	return "https://api.godaddy.com"
}

func (p *GoDaddyDNSProvider) Present(ctx context.Context, fqdn, value string) error {
	domain, rr := splitRecordFQDN(fqdn)
	body, _ := json.Marshal([]map[string]any{{"data": value, "ttl": 600}})
	u := fmt.Sprintf("%s/v1/domains/%s/records/TXT/%s", p.base(), url.PathEscape(domain), url.PathEscape(rr))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "sso-key "+p.APIKey+":"+p.APISecret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("godaddy PUT TXT failed: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (p *GoDaddyDNSProvider) CleanUp(ctx context.Context, fqdn, _ string) error {
	domain, rr := splitRecordFQDN(fqdn)
	u := fmt.Sprintf("%s/v1/domains/%s/records/TXT/%s", p.base(), url.PathEscape(domain), url.PathEscape(rr))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "sso-key "+p.APIKey+":"+p.APISecret)
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}
