package probe

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

type geoCoord struct {
	Lat float64
	Lng float64
}

// regionCoords maps ISO2 country/region codes to approximate geographic coordinates for the 3D globe.
var regionCoords = map[string]geoCoord{
	"CN": {31.23, 121.47}, "HK": {22.32, 114.17}, "MO": {22.20, 113.54}, "TW": {25.03, 121.57},
	"JP": {35.68, 139.69}, "KR": {37.57, 126.98}, "SG": {1.35, 103.82}, "MY": {3.14, 101.69},
	"TH": {13.76, 100.50}, "VN": {10.82, 106.63}, "PH": {14.60, 120.98}, "ID": {-6.21, 106.85},
	"IN": {19.08, 72.88}, "AE": {25.20, 55.27}, "IL": {32.09, 34.78}, "TR": {41.01, 28.98},
	"SA": {24.71, 46.68}, "KZ": {43.24, 76.89}, "PK": {24.86, 67.01}, "MN": {47.92, 106.92},
	"US": {37.77, -122.42}, "CA": {43.65, -79.38}, "MX": {19.43, -99.13}, "BR": {-23.55, -46.63},
	"AR": {-34.60, -58.38}, "CL": {-33.45, -70.67}, "CO": {4.71, -74.07},
	"GB": {51.51, -0.13}, "DE": {50.11, 8.68}, "FR": {48.86, 2.35}, "NL": {52.37, 4.90},
	"CH": {47.37, 8.54}, "AT": {48.21, 16.37}, "IT": {45.46, 9.19}, "ES": {40.42, -3.70},
	"PT": {38.72, -9.14}, "SE": {59.33, 18.07}, "NO": {59.91, 10.75}, "FI": {60.17, 24.94},
	"DK": {55.68, 12.57}, "PL": {52.23, 21.01}, "CZ": {50.08, 14.44}, "RO": {44.43, 26.10},
	"HU": {47.50, 19.04}, "IE": {53.35, -6.26}, "LU": {49.61, 6.13}, "IS": {64.15, -21.94},
	"UA": {50.45, 30.52}, "RU": {55.76, 37.62}, "BG": {42.70, 23.32}, "GR": {37.98, 23.73},
	"AU": {-33.87, 151.21}, "NZ": {-36.85, 174.76},
	"ZA": {-26.20, 28.05}, "EG": {30.04, 31.24}, "NG": {6.52, 3.38}, "KE": {-1.29, 36.82},
}

// ResolveRegionCoords normalizes an ISO2 region code and returns lat/lng coordinates.
func ResolveRegionCoords(region string, lat, lng float64) (iso2 string, outLat, outLng float64) {
	iso2 = normalizeRegionCode(region)
	if lat != 0 || lng != 0 {
		return iso2, lat, lng
	}
	if c, ok := regionCoords[iso2]; ok {
		return iso2, c.Lat, c.Lng
	}
	return iso2, 20.0, 0.0
}

func normalizeRegionCode(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if len(s) == 2 && s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'A' && s[1] <= 'Z' {
		return s
	}
	// Handle common label formats such as "HK-01", "JP Tokyo", or flag emoji + ISO.
	runes := []rune(s)
	if len(runes) >= 2 && runes[0] >= 0x1F1E6 && runes[0] <= 0x1F1FF && runes[1] >= 0x1F1E6 && runes[1] <= 0x1F1FF {
		return string([]byte{byte(runes[0] - 0x1F1E6 + 'A'), byte(runes[1] - 0x1F1E6 + 'A')})
	}
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool {
		return r < 'A' || r > 'Z'
	}) {
		if len(tok) == 2 {
			if _, ok := regionCoords[tok]; ok {
				return tok
			}
		}
	}
	return s
}

// HashToken returns the lowercase SHA-256 hex digest of rawToken.
func HashToken(rawToken string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawToken)))
	return hex.EncodeToString(sum[:])
}

// GenerateProbeToken generates a high-entropy token ("ssk_prb_<48 hex chars>"), its SHA-256 hash,
// and an 8-character display prefix (excluding the fixed literal prefix? Prompt specifies "前 8 位前缀").
func GenerateProbeToken() (raw, hash, prefix string, err error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate probe token: %w", err)
	}
	raw = TokenPrefixLiteral + hex.EncodeToString(buf)
	hash = HashToken(raw)
	if len(raw) >= 16 {
		prefix = raw[:16]
	} else {
		prefix = raw
	}
	return raw, hash, prefix, nil
}

// VerifyTokenHash verifies rawToken against expectedHash using constant-time SHA-256 comparison.
func VerifyTokenHash(rawToken, expectedHash string) bool {
	trimmed := strings.TrimSpace(rawToken)
	expected := strings.ToLower(strings.TrimSpace(expectedHash))
	if trimmed == "" || expected == "" {
		return false
	}
	got := HashToken(trimmed)
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

// ExtractProbeToken extracts the probe token from X-Subseek-Probe-Token header, or
// for WebSocket clients (browsers / Cloudflare Workers), from Sec-WebSocket-Protocol:
//   - "subseek-probe-token.<token>"
//   - "subseek-probe, <token>"
func ExtractProbeToken(r *http.Request, allowSubprotocol bool) (token string, subprotocol string) {
	if h := strings.TrimSpace(r.Header.Get(HeaderProbeToken)); h != "" {
		if allowSubprotocol && hasSubprotocol(r, SubprotocolBase) {
			return h, SubprotocolBase
		}
		return h, ""
	}
	if !allowSubprotocol {
		return "", ""
	}
	rawProtos := r.Header.Values("Sec-WebSocket-Protocol")
	var parts []string
	for _, hdr := range rawProtos {
		for _, p := range strings.Split(hdr, ",") {
			if t := strings.TrimSpace(p); t != "" {
				parts = append(parts, t)
			}
		}
	}
	sawBase := false
	for _, p := range parts {
		if strings.HasPrefix(p, SubprotocolTokenPrefix) {
			tok := strings.TrimPrefix(p, SubprotocolTokenPrefix)
			if tok != "" {
				return tok, p
			}
		}
		if p == SubprotocolBase {
			sawBase = true
			continue
		}
		if sawBase && tokLooksLikeProbeToken(p) {
			return p, SubprotocolBase
		}
	}
	if sawBase {
		return "", SubprotocolBase
	}
	return "", ""
}

func hasSubprotocol(r *http.Request, want string) bool {
	for _, hdr := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(hdr, ",") {
			if strings.TrimSpace(p) == want {
				return true
			}
		}
	}
	return false
}

func tokLooksLikeProbeToken(s string) bool {
	return len(s) >= 8 && !strings.ContainsAny(s, " \t\r\n")
}

// AuthorizePublicAccess decides whether a request is allowed to read public probe endpoints.
// Rules:
//   - If settings.Enabled is false -> deny with 403.
//   - If settings.RequireTokenForAPI is true -> require valid X-Subseek-Probe-Token.
//   - If settings.DisguiseMode is true and RequireTokenForAPI is false -> allow sanitized read-only.
//   - Otherwise (disguise_mode=false and require_token_for_api=false) -> require valid token if one exists,
//     or allow sanitized read-only only when enabled explicitly. Wait: keep contract tight:
//     whenever disguise_mode=false, require a configured token (fail-closed) unless disabled.
func AuthorizePublicAccess(settings PortalSettings, rawToken string) (int, string) {
	if !settings.Enabled {
		return http.StatusForbidden, "probe portal is disabled"
	}
	if !settings.RequireTokenForAPI && settings.DisguiseMode {
		return http.StatusOK, ""
	}
	if settings.ProbeTokenHash == "" {
		return http.StatusUnauthorized, "probe API token is not configured"
	}
	if !VerifyTokenHash(rawToken, settings.ProbeTokenHash) {
		return http.StatusUnauthorized, "invalid or missing probe token"
	}
	return http.StatusOK, ""
}

// SanitizeServer converts internal ServerTelemetry into a strictly sanitized PublicProbeServer.
// Real IP, host, agent domain, tokens, HMAC secrets, and inbound ports are structurally omitted.
func SanitizeServer(
	srv ServerTelemetry,
	routes []ReturnRouteRecord,
	unlocks []MediaUnlockRecord,
	now time.Time,
) PublicProbeServer {
	region, lat, lng := ResolveRegionCoords(srv.Region, srv.Lat, srv.Lng)
	memPct := 0.0
	if srv.MemTotal > 0 {
		memPct = clampPct(float64(srv.MemUsed) * 100 / float64(srv.MemTotal))
	}
	diskPct := 0.0
	if srv.DiskTotal > 0 {
		diskPct = clampPct(float64(srv.DiskUsed) * 100 / float64(srv.DiskTotal))
	}
	used := srv.TrafficUsedUp + srv.TrafficUsedDown
	if used < 0 {
		used = 0
	}
	trafficPct := 0.0
	if srv.TrafficLimitBytes > 0 {
		trafficPct = round2(float64(used) * 100 / float64(srv.TrafficLimitBytes))
	}

	badges := make(map[string]string, len(routes))
	for _, r := range routes {
		carrier := strings.ToUpper(strings.TrimSpace(r.Carrier))
		if carrier == "" {
			continue
		}
		if badge := shortRouteBadge(r.RouteCode, r.RouteLabel); badge != "" {
			badges[carrier] = badge
		}
	}

	summary := UnlockSummary{Total: len(CanonicalUnlockItems)}
	regionSet := make(map[string]struct{})
	regions := make([]string, 0, 4)
	for _, u := range unlocks {
		switch u.Status {
		case UnlockYes:
			summary.Unlocked++
			switch u.Category {
			case CategoryStreaming:
				summary.StreamingOK++
			case CategoryAI:
				summary.AIOK++
			}
			if reg := normalizeRegionCode(u.Region); len(reg) == 2 {
				if _, ok := regionSet[reg]; !ok {
					regionSet[reg] = struct{}{}
					regions = append(regions, reg)
				}
			}
		case UnlockPartial:
			summary.Partial++
		}
	}
	if len(regions) > 0 {
		summary.Regions = regions
	}

	updated := srv.LastSeenAt
	if updated.IsZero() {
		updated = now.UTC()
	} else {
		updated = updated.UTC()
	}
	status := srv.Status
	if status == "" {
		if srv.Online {
			status = "online"
		} else {
			status = "offline"
		}
	}

	return PublicProbeServer{
		ID:            srv.ServerID,
		Name:          srv.Name,
		Region:        region,
		Lat:           round2(lat),
		Lng:           round2(lng),
		Online:        srv.Online,
		Status:        status,
		UptimeSec:     maxInt64(0, srv.UptimeSec),
		CPUPct:        clampPct(srv.CPUPct),
		MemPct:        memPct,
		MemUsedBytes:  srv.MemUsed,
		MemTotalBytes: srv.MemTotal,
		DiskPct:       diskPct,
		Load1:         round2(math.Max(0, srv.Load1)),
		NetRxBps:      round2(math.Max(0, srv.NetRxBps)),
		NetTxBps:      round2(math.Max(0, srv.NetTxBps)),
		TrafficPct:    trafficPct,
		TrafficUsed:   used,
		TrafficLimit:  maxInt64(0, srv.TrafficLimitBytes),
		ReturnBadges:  badges,
		UnlockSummary: summary,
		UpdatedAt:     updated,
	}
}

func shortRouteBadge(code, label string) string {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "CN2_GIA":
		return "CN2 GIA"
	case "AS9929", "9929":
		return "9929"
	case "CMIN2":
		return "CMIN2"
	case "CN2_GT":
		return "CN2 GT"
	case "AS4837", "4837":
		return "4837"
	case "CMI":
		return "CMI"
	case "AS4134", "AS4134_163", "163":
		return "163"
	case "":
		if len(label) > 16 {
			return label[:16]
		}
		return strings.TrimSpace(label)
	default:
		return strings.ToUpper(strings.TrimSpace(code))
	}
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return round2(v)
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
