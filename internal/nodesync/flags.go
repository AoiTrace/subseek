package nodesync

import (
	"regexp"
	"strings"
)

type flagRule struct {
	flag     string
	keywords []string
}

var flagRules = []flagRule{
	{flag: "🇭🇰", keywords: []string{"hong kong", "hongkong", "香港", "hk", "hkg", "hkt", "hkbn", "hgc"}},
	{flag: "🇹🇼", keywords: []string{"taiwan", "台湾", "台灣", "台北", "高雄", "tw", "tpe", "hinet"}},
	{flag: "🇯🇵", keywords: []string{"japan", "日本", "东京", "東京", "大阪", "名古屋", "jp", "nrt", "hnd", "kix", "tokyo", "osaka"}},
	{flag: "🇸🇬", keywords: []string{"singapore", "新加坡", "狮城", "sg", "sin"}},
	{flag: "🇰🇷", keywords: []string{"korea", "韩国", "韓國", "首尔", "首爾", "kr", "icn", "seoul"}},
	{flag: "🇺🇸", keywords: []string{"united states", "america", "美国", "美國", "洛杉矶", "圣何塞", "西雅图", "芝加哥", "纽约", "达拉斯", "迈阿密", "凤凰城", "us", "usa", "lax", "sjc", "sea", "ord", "jfk", "ewr", "dfw", "mia", "sfo", "phx"}},
	{flag: "🇬🇧", keywords: []string{"united kingdom", "britain", "england", "英国", "英國", "伦敦", "倫敦", "uk", "gb", "lhr", "london"}},
	{flag: "🇩🇪", keywords: []string{"germany", "德国", "德國", "法兰克福", "柏林", "de", "fra", "frankfurt", "berlin"}},
	{flag: "🇫🇷", keywords: []string{"france", "法国", "法國", "巴黎", "fr", "cdg", "paris"}},
	{flag: "🇳🇱", keywords: []string{"netherlands", "holland", "荷兰", "荷蘭", "阿姆斯特丹", "nl", "ams", "amsterdam"}},
	{flag: "🇨🇦", keywords: []string{"canada", "加拿大", "多伦多", "温哥华", "ca", "yyz", "yvr", "toronto", "vancouver"}},
	{flag: "🇦🇺", keywords: []string{"australia", "澳大利亚", "澳洲", "悉尼", "墨尔本", "au", "syd", "mel", "sydney"}},
	{flag: "🇮🇳", keywords: []string{"india", "印度", "孟买", "新德里", "班加罗尔", "in", "bom", "del", "blr", "mumbai"}},
	{flag: "🇹🇷", keywords: []string{"turkey", "türkiye", "土耳其", "伊斯坦布尔", "tr", "ist", "istanbul"}},
	{flag: "🇷🇺", keywords: []string{"russia", "俄罗斯", "俄羅斯", "莫斯科", "圣彼得堡", "ru", "mow", "dme", "svo", "moscow"}},
	{flag: "🇧🇷", keywords: []string{"brazil", "巴西", "圣保罗", "br", "gru", "sao paulo"}},
	{flag: "🇦🇷", keywords: []string{"argentina", "阿根廷", "ar", "eze"}},
	{flag: "🇲🇾", keywords: []string{"malaysia", "马来西亚", "馬來西亞", "吉隆坡", "my", "kul"}},
	{flag: "🇹🇭", keywords: []string{"thailand", "泰国", "泰國", "曼谷", "th", "bkk"}},
	{flag: "🇻🇳", keywords: []string{"vietnam", "越南", "胡志明", "河内", "vn", "sgn", "han"}},
	{flag: "🇵🇭", keywords: []string{"philippines", "菲律宾", "菲律賓", "马尼拉", "ph", "mnl"}},
	{flag: "🇮🇩", keywords: []string{"indonesia", "印尼", "印度尼西亚", "雅加达", "id", "cgk"}},
	{flag: "🇨🇭", keywords: []string{"switzerland", "瑞士", "苏黎世", "ch", "zrh", "zurich"}},
	{flag: "🇸🇪", keywords: []string{"sweden", "瑞典", "斯德哥尔摩", "se", "arn"}},
	{flag: "🇳🇴", keywords: []string{"norway", "挪威", "奥斯陆", "no", "osl"}},
	{flag: "🇫🇮", keywords: []string{"finland", "芬兰", "赫尔辛基", "fi", "hel"}},
	{flag: "🇮🇹", keywords: []string{"italy", "意大利", "米兰", "罗马", "it", "mxp", "fco"}},
	{flag: "🇪🇸", keywords: []string{"spain", "西班牙", "马德里", "es", "mad"}},
	{flag: "🇵🇱", keywords: []string{"poland", "波兰", "华沙", "pl", "waw"}},
	{flag: "🇦🇹", keywords: []string{"austria", "奥地利", "维也纳", "at", "vie"}},
	{flag: "🇮🇪", keywords: []string{"ireland", "爱尔兰", "都柏林", "ie", "dub"}},
	{flag: "🇦🇪", keywords: []string{"uae", "dubai", "阿联酋", "迪拜", "ae", "dxb"}},
	{flag: "🇮🇱", keywords: []string{"israel", "以色列", "特拉维夫", "il", "tlv"}},
	{flag: "🇿🇦", keywords: []string{"south africa", "南非", "约翰内斯堡", "za", "jnb"}},
	{flag: "🇲🇽", keywords: []string{"mexico", "墨西哥", "mx", "mex"}},
	{flag: "🇨🇳", keywords: []string{"china", "中国", "中國", "北京", "上海", "广州", "深圳", "cn"}},
	{flag: "🇲🇴", keywords: []string{"macau", "macao", "澳门", "澳門", "mo", "mfm"}},
	{flag: "🇺🇦", keywords: []string{"ukraine", "乌克兰", "基辅", "ua", "kbp"}},
	{flag: "🇷🇴", keywords: []string{"romania", "罗马尼亚", "ro", "otp"}},
	{flag: "🇧🇬", keywords: []string{"bulgaria", "保加利亚", "bg", "sof"}},
	{flag: "🇭🇺", keywords: []string{"hungary", "匈牙利", "布达佩斯", "hu", "bud"}},
	{flag: "🇨🇿", keywords: []string{"czech", "捷克", "布拉格", "cz", "prg"}},
	{flag: "🇳🇿", keywords: []string{"new zealand", "新西兰", "奥克兰", "nz", "akl"}},
	{flag: "🇨🇱", keywords: []string{"chile", "智利", "cl", "scl"}},
}

var (
	leadingFlagRe = regexp.MustCompile(`^([\x{1F1E6}-\x{1F1FF}]{2})\s*`)
	wordSplitRe   = regexp.MustCompile(`[^a-z0-9\p{Han}]+`)
)

// ExtractLeadingFlag returns the leading regional indicator flag emoji if present.
func ExtractLeadingFlag(name string) string {
	m := leadingFlagRe.FindStringSubmatch(strings.TrimSpace(name))
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

// ISOToFlag converts a 2-letter ISO 3166-1 alpha-2 code (e.g. "HK") into its flag emoji.
func ISOToFlag(code string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	if len(c) != 2 {
		return ""
	}
	r0, r1 := rune(c[0]), rune(c[1])
	if r0 < 'A' || r0 > 'Z' || r1 < 'A' || r1 > 'Z' {
		return ""
	}
	return string([]rune{0x1F1E6 + (r0 - 'A'), 0x1F1E6 + (r1 - 'A')})
}

// DetectRegionFlag guesses a flag emoji from name, region code/label, and host hints.
func DetectRegionFlag(candidates ...string) string {
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if existing := ExtractLeadingFlag(s); existing != "" {
			return existing
		}
		if len(s) == 2 {
			if f := ISOToFlag(s); f != "" {
				return f
			}
		}
	}
	for _, raw := range candidates {
		lower := strings.ToLower(strings.TrimSpace(raw))
		if lower == "" {
			continue
		}
		tokens := make(map[string]bool)
		for _, tok := range wordSplitRe.Split(lower, -1) {
			if tok != "" {
				tokens[tok] = true
			}
		}
		for _, rule := range flagRules {
			for _, kw := range rule.keywords {
				if len(kw) <= 3 && isASCIIAlpha(kw) {
					if tokens[kw] {
						return rule.flag
					}
				} else if strings.Contains(lower, kw) {
					return rule.flag
				}
			}
		}
	}
	return ""
}

func isASCIIAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return len(s) > 0
}

// EnsureFlagPrefix idempotently prepends a detected regional flag emoji if name doesn't already start with one.
func EnsureFlagPrefix(name string, hints ...string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || ExtractLeadingFlag(trimmed) != "" {
		return trimmed
	}
	all := make([]string, 0, len(hints)+1)
	all = append(all, hints...)
	all = append(all, trimmed)
	flag := DetectRegionFlag(all...)
	if flag == "" {
		return trimmed
	}
	return flag + " " + trimmed
}
