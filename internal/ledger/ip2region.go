package ledger

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"sort"
	"strings"
)

const (
	xdbHeaderLength      = 256
	xdbVectorIndexRows   = 256
	xdbVectorIndexCols   = 256
	xdbVectorIndexSize   = 8
	xdbSegmentIndexSize  = 14
	xdbVectorIndexLength = xdbVectorIndexRows * xdbVectorIndexCols * xdbVectorIndexSize
)

type cidrEntry struct {
	prefix netip.Prefix
	region string
}

// IPRegionResolver resolves client IPv4/IPv6 addresses purely offline (zero network I/O, zero SSRF).
// If an ip2region.xdb v2 binary file is provided via LoadXDB / NewIPRegionResolver, it performs
// thread-safe in-memory binary search against the xdb buffer; otherwise (and for IPv6 or misses)
// it falls back to a built-in offline CIDR classification table covering private/CGNAT ranges,
// major cloud providers, China's 3 major ISPs, and major global regions.
type IPRegionResolver struct {
	xdb   []byte
	cidrs []cidrEntry
}

// NewIPRegionResolver constructs an offline IPRegionResolver. If xdbPath is non-empty and readable,
// the ip2region.xdb database is loaded into memory; otherwise it falls back cleanly to built-in CIDRs.
func NewIPRegionResolver(xdbPath string) (*IPRegionResolver, error) {
	r := &IPRegionResolver{
		cidrs: buildDefaultCIDRTable(),
	}
	if strings.TrimSpace(xdbPath) != "" {
		data, err := os.ReadFile(xdbPath)
		if err != nil {
			return nil, fmt.Errorf("ledger: load ip2region xdb: %w", err)
		}
		if err := r.LoadXDBBytes(data); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// LoadXDBBytes loads an ip2region v2 .xdb payload directly into memory (thread-safe reads).
func (r *IPRegionResolver) LoadXDBBytes(data []byte) error {
	minLen := xdbHeaderLength + xdbVectorIndexLength
	if len(data) < minLen {
		return fmt.Errorf("ledger: invalid xdb buffer length %d (min %d)", len(data), minLen)
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	r.xdb = cp
	return nil
}

// Resolve returns a human-readable offline region label for ipStr.
func (r *IPRegionResolver) Resolve(ipStr string) string {
	ipStr = strings.TrimSpace(ipStr)
	if ipStr == "" {
		return "Unknown"
	}
	addr, err := netip.ParseAddr(ipStr)
	if err != nil {
		return "Unknown"
	}
	addr = addr.Unmap()

	// Always identify loopback/private/CGNAT immediately (even if an xdb is loaded).
	if addr.IsLoopback() {
		return "本地回环 (Loopback)"
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return "链路本地 (Link-Local)"
	}
	if addr.IsPrivate() {
		return "局域网 (LAN)"
	}

	if addr.Is4() && len(r.xdb) >= xdbHeaderLength+xdbVectorIndexLength {
		if region := r.searchXDBv4(addr.As4()); region != "" {
			return region
		}
	}

	for _, entry := range r.cidrs {
		if entry.prefix.Contains(addr) {
			return entry.region
		}
	}
	if addr.Is6() {
		return "Global|IPv6"
	}
	return "Unknown"
}

func (r *IPRegionResolver) searchXDBv4(octets [4]byte) string {
	ip := binary.BigEndian.Uint32(octets[:])
	il0 := uint32(octets[0])
	il1 := uint32(octets[1])
	idx := int(il0*xdbVectorIndexCols*xdbVectorIndexSize + il1*xdbVectorIndexSize)
	base := xdbHeaderLength + idx
	if base+8 > len(r.xdb) {
		return ""
	}
	sPtr := binary.LittleEndian.Uint32(r.xdb[base : base+4])
	ePtr := binary.LittleEndian.Uint32(r.xdb[base+4 : base+8])
	if sPtr == 0 && ePtr == 0 {
		return ""
	}
	if ePtr < sPtr || int(ePtr)+xdbSegmentIndexSize > len(r.xdb) {
		return ""
	}
	l := 0
	h := int((ePtr - sPtr) / xdbSegmentIndexSize)
	for l <= h {
		m := (l + h) >> 1
		p := int(sPtr) + m*xdbSegmentIndexSize
		sip := binary.LittleEndian.Uint32(r.xdb[p : p+4])
		if ip < sip {
			h = m - 1
			continue
		}
		eip := binary.LittleEndian.Uint32(r.xdb[p+4 : p+8])
		if ip > eip {
			l = m + 1
			continue
		}
		dataLen := int(binary.LittleEndian.Uint16(r.xdb[p+8 : p+10]))
		dataPtr := int(binary.LittleEndian.Uint32(r.xdb[p+10 : p+14]))
		if dataLen <= 0 || dataPtr < 0 || dataPtr+dataLen > len(r.xdb) {
			return ""
		}
		return string(r.xdb[dataPtr : dataPtr+dataLen])
	}
	return ""
}

func buildDefaultCIDRTable() []cidrEntry {
	raw := []struct {
		cidr   string
		region string
	}{
		// Special / Reserved
		{"100.64.0.0/10", "运营商内网 (CGNAT)"},
		{"192.0.2.0/24", "保留测试网段 (TEST-NET-1)"},
		{"198.51.100.0/24", "保留测试网段 (TEST-NET-2)"},
		{"203.0.113.0/24", "保留测试网段 (TEST-NET-3)"},

		// Major Global Cloud / Anycast Providers
		{"1.1.1.0/24", "Anycast|Cloudflare"},
		{"1.0.0.0/24", "Anycast|Cloudflare"},
		{"104.16.0.0/13", "Anycast|Cloudflare"},
		{"104.24.0.0/14", "Anycast|Cloudflare"},
		{"172.64.0.0/13", "Anycast|Cloudflare"},
		{"2606:4700::/32", "Anycast|Cloudflare"},
		{"8.8.8.0/24", "美国|Google Cloud"},
		{"8.8.4.0/24", "美国|Google Cloud"},
		{"34.64.0.0/10", "全球|Google Cloud"},
		{"35.184.0.0/13", "美国|Google Cloud"},
		{"2001:4860::/32", "美国|Google"},
		{"3.0.0.0/8", "全球|AWS"},
		{"13.32.0.0/11", "全球|AWS"},
		{"52.0.0.0/11", "美国|AWS"},
		{"54.144.0.0/12", "美国|AWS"},
		{"20.0.0.0/11", "全球|Azure"},
		{"40.64.0.0/10", "全球|Azure"},
		{"129.146.0.0/16", "美国|Oracle Cloud"},
		{"138.2.0.0/16", "全球|Oracle Cloud"},
		{"104.131.0.0/16", "美国|DigitalOcean"},
		{"167.99.0.0/16", "全球|DigitalOcean"},
		{"45.32.0.0/16", "全球|Vultr"},
		{"149.28.0.0/16", "全球|Vultr"},
		{"172.104.0.0/15", "全球|Akamai Linode"},
		{"65.108.0.0/16", "德国|Hetzner"},
		{"116.202.0.0/16", "德国|Hetzner"},
		{"47.74.0.0/15", "海外|阿里云"},
		{"47.88.0.0/13", "海外|阿里云"},
		{"43.128.0.0/12", "海外|腾讯云"},
		{"101.32.0.0/15", "中国香港|腾讯云"},

		// China 3 Major ISPs (typical representative blocks)
		{"1.192.0.0/13", "中国|中国电信"},
		{"14.112.0.0/12", "中国|广东|中国电信"},
		{"36.96.0.0/11", "中国|中国电信"},
		{"58.32.0.0/13", "中国|上海|中国电信"},
		{"61.128.0.0/10", "中国|中国电信"},
		{"113.64.0.0/10", "中国|中国电信"},
		{"114.80.0.0/12", "中国|上海|中国电信"},
		{"116.16.0.0/12", "中国|中国电信"},
		{"180.96.0.0/11", "中国|中国电信"},
		{"183.0.0.0/10", "中国|中国电信"},
		{"222.64.0.0/11", "中国|上海|中国电信"},
		{"240e::/18", "中国|中国电信 (IPv6)"},

		{"42.80.0.0/12", "中国|中国联通"},
		{"58.240.0.0/12", "中国|中国联通"},
		{"60.16.0.0/13", "中国|中国联通"},
		{"111.0.0.0/10", "中国|中国联通"},
		{"112.80.0.0/12", "中国|中国联通"},
		{"119.160.0.0/12", "中国|中国联通"},
		{"123.112.0.0/12", "中国|北京|中国联通"},
		{"124.128.0.0/12", "中国|中国联通"},
		{"221.192.0.0/12", "中国|中国联通"},
		{"2408::/18", "中国|中国联通 (IPv6)"},

		{"39.128.0.0/10", "中国|中国移动"},
		{"111.192.0.0/10", "中国|中国移动"},
		{"112.0.0.0/11", "中国|中国移动"},
		{"117.128.0.0/11", "中国|中国移动"},
		{"120.192.0.0/10", "中国|中国移动"},
		{"183.192.0.0/10", "中国|中国移动"},
		{"211.136.0.0/13", "中国|中国移动"},
		{"223.64.0.0/11", "中国|中国移动"},
		{"2409::/18", "中国|中国移动 (IPv6)"},

		// Major Regional Fallbacks
		{"103.0.0.0/8", "亚太地区|APNIC"},
		{"1.0.0.0/8", "亚太地区|APNIC"},
		{"14.0.0.0/8", "亚太地区|APNIC"},
		{"27.0.0.0/8", "亚太地区|APNIC"},
		{"118.0.0.0/8", "亚太地区|APNIC"},
		{"202.0.0.0/8", "亚太地区|APNIC"},
		{"203.0.0.0/8", "亚太地区|APNIC"},
		{"4.0.0.0/8", "北美|ARIN"},
		{"8.0.0.0/8", "北美|ARIN"},
		{"12.0.0.0/8", "北美|ARIN"},
		{"15.0.0.0/8", "北美|ARIN"},
		{"24.0.0.0/8", "北美|ARIN"},
		{"64.0.0.0/8", "北美|ARIN"},
		{"66.0.0.0/8", "北美|ARIN"},
		{"72.0.0.0/8", "北美|ARIN"},
		{"74.0.0.0/8", "北美|ARIN"},
		{"96.0.0.0/8", "北美|ARIN"},
		{"173.0.0.0/8", "北美|ARIN"},
		{"198.0.0.0/8", "北美|ARIN"},
		{"199.0.0.0/8", "北美|ARIN"},
		{"2.0.0.0/8", "欧洲|RIPE"},
		{"5.0.0.0/8", "欧洲|RIPE"},
		{"31.0.0.0/8", "欧洲|RIPE"},
		{"37.0.0.0/8", "欧洲|RIPE"},
		{"46.0.0.0/8", "欧洲|RIPE"},
		{"62.0.0.0/8", "欧洲|RIPE"},
		{"77.0.0.0/8", "欧洲|RIPE"},
		{"78.0.0.0/8", "欧洲|RIPE"},
		{"80.0.0.0/8", "欧洲|RIPE"},
		{"81.0.0.0/8", "欧洲|RIPE"},
		{"85.0.0.0/8", "欧洲|RIPE"},
		{"91.0.0.0/8", "欧洲|RIPE"},
		{"95.0.0.0/8", "欧洲|RIPE"},
		{"185.0.0.0/8", "欧洲|RIPE"},
		{"195.0.0.0/8", "欧洲|RIPE"},
	}

	entries := make([]cidrEntry, 0, len(raw))
	for _, item := range raw {
		p, err := netip.ParsePrefix(item.cidr)
		if err != nil {
			continue
		}
		entries = append(entries, cidrEntry{prefix: p, region: item.region})
	}
	// Longest prefix wins.
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].prefix.Bits() > entries[j].prefix.Bits()
	})
	return entries
}
