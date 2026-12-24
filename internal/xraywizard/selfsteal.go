package xraywizard

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	ErrInvalidSelfStealDomain = errors.New("invalid self_steal_domain")
	ErrInvalidSelfStealTag    = errors.New("invalid tag for self-steal unix socket")
	ErrUnsafeSocketPath       = errors.New("self-steal socket path outside allowed directories")
)

var (
	safeTagPattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,48}$`)
	safeDomainPattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+$`)
)

// ValidateSelfStealDomain ensures self_steal_domain is a clean FQDN (no IP, wildcard, path, port, or control chars).
func ValidateSelfStealDomain(domain string) error {
	d := strings.TrimSpace(strings.TrimSuffix(domain, "."))
	if d == "" || len(d) > 253 {
		return ErrInvalidSelfStealDomain
	}
	if strings.ContainsAny(d, "/\\:*? \t\r\n;@'\"") {
		return ErrInvalidSelfStealDomain
	}
	if net.ParseIP(d) != nil {
		return fmt.Errorf("%w: IP address is not allowed", ErrInvalidSelfStealDomain)
	}
	if !safeDomainPattern.MatchString(d) {
		return fmt.Errorf("%w: %q is not a valid FQDN", ErrInvalidSelfStealDomain, d)
	}
	return nil
}

// BuildSelfStealSocketPath constructs a strictly confined Unix socket path:
// /dev/shm/subseek-reality-<tag>.sock (default) or /run/subseek/<tag>.sock (dirMode=="run").
func BuildSelfStealSocketPath(tag, dirMode string) (string, error) {
	t := strings.TrimSpace(tag)
	if !safeTagPattern.MatchString(t) || strings.Contains(t, "..") {
		return "", fmt.Errorf("%w: %q", ErrInvalidSelfStealTag, tag)
	}
	var sock string
	switch strings.ToLower(strings.TrimSpace(dirMode)) {
	case "", "shm":
		sock = "/dev/shm/subseek-reality-" + t + ".sock"
	case "run":
		sock = "/run/subseek/" + t + ".sock"
	default:
		return "", fmt.Errorf("%w: unsupported dir mode %q", ErrUnsafeSocketPath, dirMode)
	}
	if err := ValidateSelfStealSocketPath(sock); err != nil {
		return "", err
	}
	return sock, nil
}

// ValidateSelfStealSocketPath verifies that sockPath resides strictly within allowed self-steal dirs.
func ValidateSelfStealSocketPath(sockPath string) error {
	if strings.ContainsAny(sockPath, "\x00\r\n;\"'") || strings.Contains(sockPath, "..") {
		return ErrUnsafeSocketPath
	}
	cleaned := filepath.ToSlash(filepath.Clean(sockPath))
	if !strings.HasSuffix(cleaned, ".sock") {
		return ErrUnsafeSocketPath
	}
	if strings.HasPrefix(cleaned, "/dev/shm/subseek-reality-") && filepath.Dir(cleaned) == "/dev/shm" {
		return nil
	}
	if strings.HasPrefix(cleaned, "/run/subseek/") && filepath.Dir(cleaned) == "/run/subseek" {
		return nil
	}
	return fmt.Errorf("%w: %q", ErrUnsafeSocketPath, sockPath)
}

func validateNginxPath(p string) error {
	if p == "" {
		return nil
	}
	if strings.ContainsAny(p, "\x00\r\n;\"'{}") || strings.Contains(p, "..") {
		return fmt.Errorf("unsafe nginx path: %q", p)
	}
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("nginx path must be absolute: %q", p)
	}
	return nil
}

// GenerateSelfStealNginxConfig emits an Nginx site config listening on a validated Unix domain socket with PROXY protocol.
func GenerateSelfStealNginxConfig(domain, sockPath, certPath, keyPath, fallbackRoot string) (string, error) {
	if err := ValidateSelfStealDomain(domain); err != nil {
		return "", err
	}
	if err := ValidateSelfStealSocketPath(sockPath); err != nil {
		return "", err
	}
	if certPath == "" {
		certPath = "/etc/subseek/certs/" + domain + "/fullchain.pem"
	}
	if keyPath == "" {
		keyPath = "/etc/subseek/certs/" + domain + "/privkey.pem"
	}
	if fallbackRoot == "" {
		fallbackRoot = "/var/www/subseek-decoy"
	}
	for _, p := range []string{certPath, keyPath, fallbackRoot} {
		if err := validateNginxPath(p); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf(`server {
    listen unix:%s ssl proxy_protocol;
    http2 on;
    server_name %s;

    ssl_certificate     %s;
    ssl_certificate_key %s;
    ssl_protocols       TLSv1.3 TLSv1.2;
    ssl_prefer_server_ciphers on;

    set_real_ip_from unix:;
    real_ip_header proxy_protocol;

    root %s;
    index index.html;

    location / {
        try_files $uri $uri/ =404;
    }
}
`, sockPath, domain, certPath, keyPath, fallbackRoot), nil
}
