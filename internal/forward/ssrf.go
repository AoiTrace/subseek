package forward

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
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
		"::/128",
		"::1/128",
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

// SSRFPolicy configures SSRF validation for user self-forward targets and DNS webhooks.
type SSRFPolicy struct {
	AllowPrivateTargets bool
	BlockedLocalPorts   map[int]struct{}
	Resolver            DNSResolver
}

type stdDNSResolver struct{}

func (stdDNSResolver) LookupHost(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}

// IsBlockedIP reports whether ip falls into loopback, private, link-local, metadata, multicast, or reserved ranges.
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, n := range blockedCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func isBlockedHostname(host string) bool {
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if lower == "" || lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	if lower == "metadata.google.internal" || lower == "metadata.goog" || lower == "metadata" {
		return true
	}
	if strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") {
		return true
	}
	return false
}

// ValidateUserTargetHost enforces strict SSRF checks on user-supplied forward target hosts and ports.
func ValidateUserTargetHost(ctx context.Context, rawHost string, targetPort, targetPortEnd int, policy SSRFPolicy) error {
	host := strings.TrimSpace(rawHost)
	if host == "" {
		return fmt.Errorf("%w: target_host is required", ErrInvalidInput)
	}
	if strings.ContainsAny(host, "/\\ \t\r\n?#@") {
		return fmt.Errorf("%w: invalid target_host format", ErrInvalidInput)
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if host == "" {
		return fmt.Errorf("%w: target_host is required", ErrInvalidInput)
	}

	if policy.AllowPrivateTargets {
		return nil
	}

	// Reject local master/panel listening ports if configured.
	if len(policy.BlockedLocalPorts) > 0 && targetPort > 0 {
		end := targetPortEnd
		if end <= 0 {
			end = targetPort
		}
		for p := targetPort; p <= end; p++ {
			if _, blocked := policy.BlockedLocalPorts[p]; blocked {
				return fmt.Errorf("%w: target port %d is reserved", ErrSSRFBlocked, p)
			}
		}
	}

	if ip := net.ParseIP(host); ip != nil {
		if IsBlockedIP(ip) {
			return fmt.Errorf("%w: IP %s is not permitted", ErrSSRFBlocked, ip.String())
		}
		return nil
	}

	if isBlockedHostname(host) {
		return fmt.Errorf("%w: hostname %q is not permitted", ErrSSRFBlocked, host)
	}

	resolver := policy.Resolver
	if resolver == nil {
		resolver = stdDNSResolver{}
	}
	addrs, err := resolver.LookupHost(ctx, host)
	if err != nil {
		return fmt.Errorf("%w: failed to resolve target_host %q: %v", ErrSSRFBlocked, host, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("%w: target_host %q resolved to no addresses", ErrSSRFBlocked, host)
	}
	for _, raw := range addrs {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil || IsBlockedIP(ip) {
			return fmt.Errorf("%w: target_host %q resolves to blocked IP %q", ErrSSRFBlocked, host, raw)
		}
	}
	return nil
}

// ValidateWebhookURL ensures webhook URLs use http/https and do not target private/metadata hosts.
func ValidateWebhookURL(ctx context.Context, rawURL string, policy SSRFPolicy) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%w: invalid webhook_url", ErrInvalidInput)
	}
	if policy.AllowPrivateTargets {
		return nil
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if IsBlockedIP(ip) {
			return fmt.Errorf("%w: webhook IP %s is not permitted", ErrSSRFBlocked, ip.String())
		}
		return nil
	}
	if isBlockedHostname(host) {
		return fmt.Errorf("%w: webhook host %q is not permitted", ErrSSRFBlocked, host)
	}
	resolver := policy.Resolver
	if resolver == nil {
		resolver = stdDNSResolver{}
	}
	addrs, err := resolver.LookupHost(ctx, host)
	if err != nil || len(addrs) == 0 {
		return fmt.Errorf("%w: failed to resolve webhook host %q", ErrSSRFBlocked, host)
	}
	for _, raw := range addrs {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil || IsBlockedIP(ip) {
			return fmt.Errorf("%w: webhook host %q resolves to blocked IP %q", ErrSSRFBlocked, host, raw)
		}
	}
	return nil
}

// ValidateDomainSyntax validates a bare DNS domain name (no scheme, path, or port).
func ValidateDomainSyntax(domain string) error {
	d := strings.TrimSuffix(strings.TrimSpace(domain), ".")
	if d == "" {
		return nil
	}
	if len(d) > 253 || strings.ContainsAny(d, "/\\ \t\r\n:@?#") {
		return fmt.Errorf("%w: invalid domain %q", ErrInvalidInput, domain)
	}
	if ip := net.ParseIP(d); ip != nil {
		return nil
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return fmt.Errorf("%w: domain %q must contain at least one dot", ErrInvalidInput, domain)
	}
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > 63 {
			return fmt.Errorf("%w: invalid label in domain %q", ErrInvalidInput, domain)
		}
		if lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return fmt.Errorf("%w: invalid hyphen in domain %q", ErrInvalidInput, domain)
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
				return fmt.Errorf("%w: invalid char in domain %q", ErrInvalidInput, domain)
			}
		}
	}
	return nil
}
