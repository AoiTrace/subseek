package branding

import (
	"bytes"
	"context"
	"fmt"
	stdhtml "html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var (
	cssCommentRe    = regexp.MustCompile(`(?s)/\*.*?\*/`)
	htmlTagRe       = regexp.MustCompile(`(?i)</?[a-z!/][^>]*>?`)
	cssImportRe     = regexp.MustCompile(`(?i)@import\s+[^;\n]+;?`)
	cssEscapeRe     = regexp.MustCompile(`\\([0-9a-fA-F]{1,6})\s?`)
	cssExprRe       = regexp.MustCompile(`(?i)\bexpression\s*\(`)
	cssMozBindingRe = regexp.MustCompile(`(?i)-moz-binding\s*:`)
	cssBehaviorRe   = regexp.MustCompile(`(?i)\bbehavior\s*:`)
	cssJSProtoRe    = regexp.MustCompile(`(?i)(javascript|vbscript)\s*:`)
	cssDataHTMLRe   = regexp.MustCompile(`(?i)data\s*:\s*text/html`)
	titleTagRe      = regexp.MustCompile(`(?is)<title>.*?</title>`)

	blockedCIDRs = func() []*net.IPNet {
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
)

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

// ValidateSafeAssetURL permits empty string, single-slash relative paths, or http(s) URLs.
func ValidateSafeAssetURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		if strings.ContainsAny(s, "\"'<>\\") {
			return "", ErrInvalidAssetURL
		}
		return s, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", ErrInvalidAssetURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ErrInvalidAssetURL
	}
	return u.String(), nil
}

// decodeCSSHexEscapes decodes hex escape tricks (e.g. \6a avascript:) solely for security inspection/sanitization.
func decodeCSSHexEscapes(s string) string {
	return cssEscapeRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := cssEscapeRe.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		var r rune
		_, _ = fmt.Sscanf(sub[1], "%x", &r)
		if r >= 0x20 && r <= 0x7e {
			return string(r)
		}
		return ""
	})
}

// SanitizeCSS neutralizes HTML breakout tags and script-execution vectors in untrusted CSS.
func SanitizeCSS(raw string) string {
	if len(raw) > MaxCSSBytes {
		raw = raw[:MaxCSSBytes]
	}
	s := strings.ReplaceAll(raw, "\x00", "")
	// Fixed-point loop catches nested tricks like </st</style>yle> or /* */ inside expression().
	for range 4 {
		prev := s
		s = cssCommentRe.ReplaceAllString(s, "")
		s = strings.ReplaceAll(s, "<!--", "")
		s = strings.ReplaceAll(s, "-->", "")
		s = htmlTagRe.ReplaceAllString(s, "")
		s = strings.ReplaceAll(s, "<", "")
		// Normalize hex escapes only if dangerous keywords might be obfuscated.
		if strings.Contains(s, "\\") {
			decoded := decodeCSSHexEscapes(s)
			if containsDangerousCSSKeyword(decoded) {
				s = decoded
			}
		}
		s = cssImportRe.ReplaceAllString(s, "")
		s = cssExprRe.ReplaceAllString(s, "/*blocked*/(")
		s = cssMozBindingRe.ReplaceAllString(s, "/*blocked*/:")
		s = cssBehaviorRe.ReplaceAllString(s, "/*blocked*/:")
		s = cssJSProtoRe.ReplaceAllString(s, "/*blocked*/:")
		s = cssDataHTMLRe.ReplaceAllString(s, "/*blocked*/")
		if s == prev {
			break
		}
	}
	// Strip any residual lowercase style/script breakout substrings.
	for _, bad := range []string{"</style", "<style", "<script", "</script", "javascript:", "vbscript:", "expression(", "-moz-binding"} {
		if strings.Contains(strings.ToLower(s), bad) {
			s = removeCaseInsensitive(s, bad)
		}
	}
	return strings.TrimSpace(s)
}

func containsDangerousCSSKeyword(s string) bool {
	low := strings.ToLower(s)
	for _, kw := range []string{"javascript:", "vbscript:", "expression(", "-moz-binding", "behavior:", "data:text/html", "@import", "</style", "<script"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func removeCaseInsensitive(s, target string) string {
	re := regexp.MustCompile("(?i)" + regexp.QuoteMeta(target))
	return re.ReplaceAllString(s, "")
}

// ApplyBrandingToHTML safely injects escaped title, meta tags, favicon, theme CSS vars,
// and custom stylesheet link into the first-paint SPA index.html.
func ApplyBrandingToHTML(htmlBytes []byte, cfg BrandConfig) []byte {
	title := stdhtml.EscapeString(strings.TrimSpace(cfg.SiteTitle))
	if title == "" {
		title = "Subseek"
	}
	desc := stdhtml.EscapeString(strings.TrimSpace(cfg.SiteDescription))
	subtitle := stdhtml.EscapeString(strings.TrimSpace(cfg.SiteSubtitle))
	footer := stdhtml.EscapeString(strings.TrimSpace(cfg.FooterText))
	theme := safeTheme(cfg.DefaultTheme)
	opacity := clampInt(cfg.WallpaperOpacity, 0, 100)
	blur := clampInt(cfg.GlassBlurPx, 0, 40)
	sat := clampInt(cfg.GlassSaturatePct, 100, 250)
	dim := float64(100-opacity) / 100.0
	if dim < 0 {
		dim = 0
	}
	if dim > 0.92 {
		dim = 0.92
	}

	out := htmlBytes
	newTitle := []byte("<title>" + title + "</title>")
	if titleTagRe.Match(out) {
		out = titleTagRe.ReplaceAll(out, newTitle)
	}

	var head strings.Builder
	fmt.Fprintf(&head, "\n<meta name=\"subseek-brand-title\" content=\"%s\" />", title)
	if subtitle != "" {
		fmt.Fprintf(&head, "\n<meta name=\"subseek-brand-subtitle\" content=\"%s\" />", subtitle)
	}
	if desc != "" {
		fmt.Fprintf(&head, "\n<meta name=\"description\" content=\"%s\" />", desc)
	}
	if footer != "" {
		fmt.Fprintf(&head, "\n<meta name=\"subseek-brand-footer\" content=\"%s\" />", footer)
	}
	fmt.Fprintf(&head, "\n<meta name=\"subseek-default-theme\" content=\"%s\" />", theme)
	if safeFav, err := ValidateSafeAssetURL(cfg.FaviconURL); err == nil && safeFav != "" {
		fmt.Fprintf(&head, "\n<link rel=\"icon\" href=\"%s\" />", stdhtml.EscapeString(safeFav))
	}
	if safeLogo, err := ValidateSafeAssetURL(cfg.LogoURL); err == nil && safeLogo != "" {
		fmt.Fprintf(&head, "\n<meta name=\"subseek-brand-logo\" content=\"%s\" />", stdhtml.EscapeString(safeLogo))
	}
	fmt.Fprintf(&head,
		"\n<style id=\"subseek-branding-vars\">:root{--subseek-wallpaper-opacity:%d%%;--subseek-glass-blur:%dpx;--subseek-glass-saturate:%d%%;--g-dim:%.2f;--g-shell-blur:%dpx;--g-card-blur:%dpx;--g-inset-blur:%dpx;}</style>",
		opacity, blur, sat, dim, min(40, blur+6), blur, max(0, blur-8),
	)
	if cfg.CustomCSSEnabled && !bytes.Contains(out, []byte("/api/public/custom.css")) {
		head.WriteString("\n<link rel=\"stylesheet\" href=\"/api/public/custom.css\" />")
	}

	if idx := bytes.Index(bytes.ToLower(out), []byte("</head>")); idx >= 0 {
		var buf bytes.Buffer
		buf.Write(out[:idx])
		buf.WriteString(head.String())
		buf.WriteByte('\n')
		buf.Write(out[idx:])
		return buf.Bytes()
	}
	return append(out, []byte(head.String())...)
}

type cssFetcher struct {
	allowLoopback bool
	client        *http.Client
	resolver      func(ctx context.Context, host string) ([]net.IPAddr, error)
}

func newCSSFetcher(allowLoopback bool, baseClient *http.Client) *cssFetcher {
	f := &cssFetcher{
		allowLoopback: allowLoopback,
		resolver:      net.DefaultResolver.LookupIPAddr,
	}
	dialer := &net.Dialer{Timeout: RemoteFetchTimeout}
	if baseClient != nil {
		cp := *baseClient
		cp.Timeout = RemoteFetchTimeout
		cp.CheckRedirect = f.checkRedirect
		f.client = &cp
	} else {
		f.client = &http.Client{
			Timeout:       RemoteFetchTimeout,
			CheckRedirect: f.checkRedirect,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					host, port, err := net.SplitHostPort(addr)
					if err != nil {
						return nil, err
					}
					ip, err := f.resolveSafeIP(ctx, host)
					if err != nil {
						return nil, err
					}
					return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				},
			},
		}
	}
	return f
}

func (f *cssFetcher) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= MaxRemoteRedirects {
		return fmt.Errorf("%w: too many redirects", ErrCSSFetchFailed)
	}
	if err := f.validateRemoteURL(req.Context(), req.URL.String()); err != nil {
		return err
	}
	return nil
}

func (f *cssFetcher) resolveSafeIP(ctx context.Context, host string) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip, f.allowLoopback) {
			return nil, ErrSSRFBlocked
		}
		return ip, nil
	}
	addrs, err := f.resolver(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("%w: cannot resolve host", ErrSSRFBlocked)
	}
	for _, a := range addrs {
		if isBlockedIP(a.IP, f.allowLoopback) {
			return nil, ErrSSRFBlocked
		}
	}
	return addrs[0].IP, nil
}

func (f *cssFetcher) validateRemoteURL(ctx context.Context, raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ErrInvalidAssetURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ErrInvalidAssetURL
	}
	_, err = f.resolveSafeIP(ctx, u.Hostname())
	return err
}

func (f *cssFetcher) Fetch(ctx context.Context, rawURL string) (string, error) {
	if err := f.validateRemoteURL(ctx, rawURL); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(rawURL), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/css,text/plain;q=0.9,*/*;q=0.1")
	resp, err := f.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrCSSFetchFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("%w: HTTP %d", ErrCSSFetchFailed, resp.StatusCode)
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if ct != "text/css" && ct != "text/plain" {
		return "", fmt.Errorf("%w: got %q", ErrCSSContentType, ct)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxCSSBytes+1))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrCSSFetchFailed, err)
	}
	if len(body) > MaxCSSBytes {
		return "", ErrCSSTooLarge
	}
	return SanitizeCSS(string(body)), nil
}
