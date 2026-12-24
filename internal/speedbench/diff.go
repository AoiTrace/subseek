package speedbench

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DiffEqual  = "equal"
	DiffInsert = "insert"
	DiffDelete = "delete"
)

// DiffLine represents one line in a computed line-level diff.
type DiffLine struct {
	Kind    string `json:"kind"` // "equal" | "insert" | "delete"
	OldLine int    `json:"old_line,omitempty"`
	NewLine int    `json:"new_line,omitempty"`
	Content string `json:"content"`
}

// DiffHunk groups contiguous edits with surrounding unchanged context lines.
type DiffHunk struct {
	OldStart int        `json:"old_start"`
	OldCount int        `json:"old_count"`
	NewStart int        `json:"new_start"`
	NewCount int        `json:"new_count"`
	Header   string     `json:"header"`
	Lines    []DiffLine `json:"lines"`
}

// DiffStats summarizes line changes and rendered config structure counts.
type DiffStats struct {
	AddedLines      int `json:"added_lines"`
	RemovedLines    int `json:"removed_lines"`
	UnchangedLines  int `json:"unchanged_lines"`
	InjectedNodes   int `json:"injected_nodes"`
	ProxyGroupCount int `json:"proxy_group_count"`
	RuleCount       int `json:"rule_count"`
}

// DiffResult is returned by POST /api/admin/speedbench/template-diff.
type DiffResult struct {
	Format          string     `json:"format"`
	TemplateContent string     `json:"template_content"`
	RenderedContent string     `json:"rendered_content"`
	Unified         string     `json:"unified"`
	Lines           []DiffLine `json:"lines"`
	Hunks           []DiffHunk `json:"hunks"`
	Stats           DiffStats  `json:"stats"`
}

// ComputeLineDiff computes a minimal line-level diff using prefix/suffix trimming
// plus Myers O(ND) shortest edit script with safe LCS fallback bounds.
func ComputeLineDiff(before, after string, contextLines int) DiffResult {
	if contextLines < 0 {
		contextLines = DefaultContextLines
	}
	a := splitNormalizedLines(before)
	b := splitNormalizedLines(after)

	// Fast prefix/suffix trim shrinks the core edit matrix dramatically on config files.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	coreA := a[prefix : len(a)-suffix]
	coreB := b[prefix : len(b)-suffix]

	lines := make([]DiffLine, 0, len(a)+len(b))
	for i := 0; i < prefix; i++ {
		lines = append(lines, DiffLine{Kind: DiffEqual, OldLine: i + 1, NewLine: i + 1, Content: a[i]})
	}

	edits := myersDiff(coreA, coreB)
	oldLine := prefix + 1
	newLine := prefix + 1
	for _, ed := range edits {
		switch ed.kind {
		case DiffEqual:
			lines = append(lines, DiffLine{Kind: DiffEqual, OldLine: oldLine, NewLine: newLine, Content: ed.content})
			oldLine++
			newLine++
		case DiffDelete:
			lines = append(lines, DiffLine{Kind: DiffDelete, OldLine: oldLine, Content: ed.content})
			oldLine++
		case DiffInsert:
			lines = append(lines, DiffLine{Kind: DiffInsert, NewLine: newLine, Content: ed.content})
			newLine++
		}
	}

	for i := 0; i < suffix; i++ {
		idxA := len(a) - suffix + i
		idxB := len(b) - suffix + i
		lines = append(lines, DiffLine{Kind: DiffEqual, OldLine: idxA + 1, NewLine: idxB + 1, Content: a[idxA]})
	}

	var stats DiffStats
	for _, l := range lines {
		switch l.Kind {
		case DiffInsert:
			stats.AddedLines++
		case DiffDelete:
			stats.RemovedLines++
		default:
			stats.UnchangedLines++
		}
	}

	hunks := buildHunks(lines, contextLines)
	unified := formatUnifiedDiff(hunks)

	return DiffResult{
		TemplateContent: before,
		RenderedContent: after,
		Unified:         unified,
		Lines:           lines,
		Hunks:           hunks,
		Stats:           stats,
	}
}

type rawEdit struct {
	kind    string
	content string
}

// myersDiff computes the exact shortest edit script between two slices of lines.
func myersDiff(a, b []string) []rawEdit {
	n, m := len(a), len(b)
	if n == 0 && m == 0 {
		return nil
	}
	if n == 0 {
		out := make([]rawEdit, m)
		for i, s := range b {
			out[i] = rawEdit{kind: DiffInsert, content: s}
		}
		return out
	}
	if m == 0 {
		out := make([]rawEdit, n)
		for i, s := range a {
			out[i] = rawEdit{kind: DiffDelete, content: s}
		}
		return out
	}

	maxD := n + m
	// Bound worst-case quadratic memory on huge pathological inputs.
	const maxMyersEditDistance = 4096
	if maxD > maxMyersEditDistance {
		out := make([]rawEdit, 0, n+m)
		for _, s := range a {
			out = append(out, rawEdit{kind: DiffDelete, content: s})
		}
		for _, s := range b {
			out = append(out, rawEdit{kind: DiffInsert, content: s})
		}
		return out
	}

	offset := maxD
	v := make([]int, 2*maxD+1)
	trace := make([][]int, 0, maxD+1)

	found := false
	for d := 0; d <= maxD; d++ {
		snap := make([]int, len(v))
		copy(snap, v)
		trace = append(trace, snap)

		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[k-1+offset] < v[k+1+offset]) {
				x = v[k+1+offset]
			} else {
				x = v[k-1+offset] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[k+offset] = x
			if x >= n && y >= m {
				found = true
				break
			}
		}
		if found {
			break
		}
	}

	// Backtrack from (n, m) through saved V vectors.
	rev := make([]rawEdit, 0, n+m)
	x, y := n, m
	for d := len(trace) - 1; d >= 0; d-- {
		snap := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && snap[k-1+offset] < snap[k+1+offset]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := snap[prevK+offset]
		prevY := prevX - prevK

		for x > prevX && y > prevY {
			rev = append(rev, rawEdit{kind: DiffEqual, content: a[x-1]})
			x--
			y--
		}
		if d > 0 {
			if x == prevX {
				rev = append(rev, rawEdit{kind: DiffInsert, content: b[y-1]})
				y--
			} else {
				rev = append(rev, rawEdit{kind: DiffDelete, content: a[x-1]})
				x--
			}
		}
	}

	// Reverse to forward order.
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

func buildHunks(lines []DiffLine, contextLines int) []DiffHunk {
	var hunks []DiffHunk
	i := 0
	for i < len(lines) {
		if lines[i].Kind == DiffEqual {
			i++
			continue
		}
		start := i - contextLines
		if start < 0 {
			start = 0
		}
		end := i
		for end < len(lines) {
			if lines[end].Kind != DiffEqual {
				end++
				continue
			}
			// Merge nearby changes separated by <= 2*contextLines unchanged lines.
			nextChange := end
			for nextChange < len(lines) && lines[nextChange].Kind == DiffEqual {
				nextChange++
			}
			if nextChange < len(lines) && nextChange-end <= contextLines*2 {
				end = nextChange
				continue
			}
			break
		}
		stop := end + contextLines
		if stop > len(lines) {
			stop = len(lines)
		}

		slice := make([]DiffLine, stop-start)
		copy(slice, lines[start:stop])
		oldStart, oldCount, newStart, newCount := 0, 0, 0, 0
		for _, l := range slice {
			if l.OldLine > 0 {
				if oldStart == 0 {
					oldStart = l.OldLine
				}
				oldCount++
			}
			if l.NewLine > 0 {
				if newStart == 0 {
					newStart = l.NewLine
				}
				newCount++
			}
		}
		header := fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount)
		hunks = append(hunks, DiffHunk{
			OldStart: oldStart,
			OldCount: oldCount,
			NewStart: newStart,
			NewCount: newCount,
			Header:   header,
			Lines:    slice,
		})
		i = stop
	}
	if hunks == nil {
		return []DiffHunk{}
	}
	return hunks
}

func formatUnifiedDiff(hunks []DiffHunk) string {
	if len(hunks) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("--- template\n+++ rendered\n")
	for _, h := range hunks {
		sb.WriteString(h.Header)
		sb.WriteByte('\n')
		for _, l := range h.Lines {
			switch l.Kind {
			case DiffInsert:
				sb.WriteByte('+')
			case DiffDelete:
				sb.WriteByte('-')
			default:
				sb.WriteByte(' ')
			}
			sb.WriteString(l.Content)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

func splitNormalizedLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if s == "" {
		return []string{}
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

// ComputeTemplateDiff renders a template via injected TemplateRenderer (or built-in multi-format
// renderer for clash/sing-box/surge/loon/quantumult-x) and returns structured Diff hunks & stats.
func (s *Service) ComputeTemplateDiff(ctx context.Context, req TemplateRenderRequest) (DiffResult, error) {
	format := normalizeFormat(req.Format)
	req.Format = format
	if req.ContextLines <= 0 {
		req.ContextLines = DefaultContextLines
	}

	templateText := req.TemplateContent
	if strings.TrimSpace(templateText) == "" && req.TemplateID > 0 {
		if raw, err := s.loadTemplateSource(ctx, req.TemplateID); err == nil {
			templateText = raw
		}
	}
	if strings.TrimSpace(templateText) == "" {
		templateText = defaultTemplateForFormat(format)
	}
	req.TemplateContent = templateText

	if len(req.Nodes) == 0 {
		req.Nodes = defaultSampleNodes(req.SampleCount)
	}

	var (
		rendered string
		summary  RenderSummary
		err      error
	)
	if s.templateRenderer != nil {
		rendered, summary, err = s.templateRenderer.Render(ctx, req)
	} else {
		rendered, summary, err = BuiltinRender(req)
	}
	if err != nil {
		return DiffResult{}, err
	}

	diff := ComputeLineDiff(templateText, rendered, req.ContextLines)
	diff.Format = format
	diff.Stats.InjectedNodes = summary.InjectedNodes
	diff.Stats.ProxyGroupCount = summary.ProxyGroupCount
	diff.Stats.RuleCount = summary.RuleCount
	return diff, nil
}

func (s *Service) loadTemplateSource(ctx context.Context, id int64) (string, error) {
	var src string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(rule_source, '') FROM templates WHERE id = ?`, id).Scan(&src)
	return src, err
}

func normalizeFormat(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "sing-box", "singbox":
		return "sing-box"
	case "surge":
		return "surge"
	case "loon":
		return "loon"
	case "quantumult-x", "quantumultx", "qx":
		return "quantumult-x"
	default:
		return "clash"
	}
}

func defaultSampleNodes(count int) []DiffNode {
	pool := []DiffNode{
		{Name: "🇭🇰 HK-Edge-01", Type: "vless", Server: "hk1.example.com", Port: 443, UUID: "00000000-0000-4000-8000-000000000001", Network: "ws", TLS: true},
		{Name: "🇯🇵 JP-Direct-02", Type: "trojan", Server: "jp2.example.com", Port: 443, Password: "sample-password", Network: "tcp", TLS: true},
		{Name: "🇺🇸 US-West-03", Type: "ss", Server: "us3.example.com", Port: 8388, Password: "sample-ss-password", Network: "tcp", TLS: false},
		{Name: "🇸🇬 SG-Transit-04", Type: "vmess", Server: "sg4.example.com", Port: 443, UUID: "00000000-0000-4000-8000-000000000004", Network: "grpc", TLS: true},
	}
	if count <= 0 || count >= len(pool) {
		return pool[:3]
	}
	return pool[:count]
}

func defaultTemplateForFormat(format string) string {
	switch format {
	case "sing-box":
		return `{
  "log": { "level": "info" },
  "outbounds": [
    { "type": "selector", "tag": "PROXY", "outbounds": ["AUTO", "DIRECT"] },
    { "type": "urltest", "tag": "AUTO", "outbounds": [] },
    { "type": "direct", "tag": "DIRECT" }
  ],
  "route": {
    "rules": [
      { "geosite": ["cn"], "outbound": "DIRECT" }
    ],
    "final": "PROXY"
  }
}`
	case "surge":
		return `[General]
loglevel = notify

[Proxy]
DIRECT = direct

[Proxy Group]
PROXY = select, AUTO, DIRECT
AUTO = url-test, policy-path=auto

[Rule]
GEOIP,CN,DIRECT
FINAL,PROXY`
	case "loon":
		return `[General]
skip-proxy = 127.0.0.1,192.168.0.0/16

[Proxy]

[Proxy Group]
PROXY = select,AUTO,DIRECT
AUTO = url-test

[Rule]
GEOIP,CN,DIRECT
FINAL,PROXY`
	case "quantumult-x":
		return `[general]
excluded_routes = 192.168.0.0/16

[server_local]

[policy]
static=PROXY, AUTO, direct

[filter_local]
geoip, cn, direct
final, PROXY`
	default:
		return `mixed-port: 7890
mode: rule
log-level: info
proxies: []
proxy-groups:
  - name: PROXY
    type: select
    proxies:
      - AUTO
      - DIRECT
  - name: AUTO
    type: url-test
    url: https://cp.cloudflare.com/generate_204
    interval: 300
    proxies: []
rules:
  - GEOIP,CN,DIRECT
  - MATCH,PROXY
`
	}
}

// BuiltinRender injects node definitions into templates for clash, sing-box, surge, loon, and quantumult-x.
func BuiltinRender(req TemplateRenderRequest) (string, RenderSummary, error) {
	switch normalizeFormat(req.Format) {
	case "sing-box":
		return renderSingBox(req.TemplateContent, req.Nodes)
	case "surge":
		return renderINI(req.TemplateContent, req.Nodes, "[Proxy]", "[Proxy Group]", "[Rule]", surgeNodeLine)
	case "loon":
		return renderINI(req.TemplateContent, req.Nodes, "[Proxy]", "[Proxy Group]", "[Rule]", loonNodeLine)
	case "quantumult-x":
		return renderINI(req.TemplateContent, req.Nodes, "[server_local]", "[policy]", "[filter_local]", qxNodeLine)
	default:
		return renderClash(req.TemplateContent, req.Nodes)
	}
}

func renderClash(templateYAML string, nodes []DiffNode) (string, RenderSummary, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(templateYAML), &doc); err != nil {
		return "", RenderSummary{}, fmt.Errorf("invalid clash YAML template: %w", err)
	}
	if doc == nil {
		doc = make(map[string]any)
	}
	nodeNames := make([]string, 0, len(nodes))
	proxies := make([]any, 0, len(nodes))
	for _, n := range nodes {
		p := map[string]any{
			"name":   n.Name,
			"type":   n.Type,
			"server": n.Server,
			"port":   n.Port,
		}
		if n.UUID != "" {
			p["uuid"] = n.UUID
		}
		if n.Password != "" {
			p["password"] = n.Password
		}
		if n.Network != "" {
			p["network"] = n.Network
		}
		if n.TLS {
			p["tls"] = true
		}
		proxies = append(proxies, p)
		nodeNames = append(nodeNames, n.Name)
	}
	doc["proxies"] = proxies

	groupCount := 0
	if groups, ok := doc["proxy-groups"].([]any); ok {
		groupCount = len(groups)
		for _, g := range groups {
			gm, ok := g.(map[string]any)
			if !ok {
				continue
			}
			existing, _ := gm["proxies"].([]any)
			merged := make([]any, 0, len(existing)+len(nodeNames))
			merged = append(merged, existing...)
			for _, name := range nodeNames {
				merged = append(merged, name)
			}
			gm["proxies"] = merged
		}
	}
	ruleCount := 0
	if rules, ok := doc["rules"].([]any); ok {
		ruleCount = len(rules)
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return "", RenderSummary{}, err
	}
	return string(out), RenderSummary{
		InjectedNodes:   len(nodes),
		ProxyGroupCount: groupCount,
		RuleCount:       ruleCount,
	}, nil
}

func renderSingBox(templateJSON string, nodes []DiffNode) (string, RenderSummary, error) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(templateJSON), &doc); err != nil {
		return "", RenderSummary{}, fmt.Errorf("invalid sing-box JSON template: %w", err)
	}
	nodeTags := make([]any, 0, len(nodes))
	newOutbounds := make([]any, 0, len(nodes))
	for _, n := range nodes {
		nodeTags = append(nodeTags, n.Name)
		ob := map[string]any{
			"type":        n.Type,
			"tag":         n.Name,
			"server":      n.Server,
			"server_port": n.Port,
		}
		if n.UUID != "" {
			ob["uuid"] = n.UUID
		}
		if n.Password != "" {
			ob["password"] = n.Password
		}
		if n.TLS {
			ob["tls"] = map[string]any{"enabled": true}
		}
		newOutbounds = append(newOutbounds, ob)
	}

	outbounds, _ := doc["outbounds"].([]any)
	groupCount := 0
	for _, raw := range outbounds {
		ob, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := ob["type"].(string)
		if typ == "selector" || typ == "urltest" {
			groupCount++
			existing, _ := ob["outbounds"].([]any)
			ob["outbounds"] = append(existing, nodeTags...)
		}
	}
	doc["outbounds"] = append(outbounds, newOutbounds...)

	ruleCount := 0
	if route, ok := doc["route"].(map[string]any); ok {
		if rules, ok := route["rules"].([]any); ok {
			ruleCount = len(rules)
		}
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", RenderSummary{}, err
	}
	return string(out) + "\n", RenderSummary{
		InjectedNodes:   len(nodes),
		ProxyGroupCount: groupCount,
		RuleCount:       ruleCount,
	}, nil
}

func renderINI(template string, nodes []DiffNode, proxySection, groupSection, ruleSection string, formatNode func(DiffNode) string) (string, RenderSummary, error) {
	nodeLines := make([]string, 0, len(nodes))
	nodeNames := make([]string, 0, len(nodes))
	for _, n := range nodes {
		nodeLines = append(nodeLines, formatNode(n))
		nodeNames = append(nodeNames, n.Name)
	}
	joinedNames := strings.Join(nodeNames, ", ")

	lines := splitNormalizedLines(template)
	out := make([]string, 0, len(lines)+len(nodeLines))
	section := ""
	insertedNodes := false
	groupCount := 0
	ruleCount := 0

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if section == proxySection && !insertedNodes {
				out = append(out, nodeLines...)
				insertedNodes = true
			}
			section = trimmed
			out = append(out, line)
			continue
		}
		if section == groupSection && trimmed != "" && !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, ";") {
			groupCount++
			if joinedNames != "" {
				line = line + ", " + joinedNames
			}
		} else if section == ruleSection && trimmed != "" && !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, ";") {
			ruleCount++
		}
		out = append(out, line)
	}
	if section == proxySection && !insertedNodes {
		out = append(out, nodeLines...)
		insertedNodes = true
	}
	if !insertedNodes && len(nodeLines) > 0 {
		out = append(out, "", proxySection)
		out = append(out, nodeLines...)
	}

	return strings.Join(out, "\n") + "\n", RenderSummary{
		InjectedNodes:   len(nodes),
		ProxyGroupCount: groupCount,
		RuleCount:       ruleCount,
	}, nil
}

func surgeNodeLine(n DiffNode) string {
	return fmt.Sprintf("%s = %s, %s, %d, password=%s, tls=%t", n.Name, n.Type, n.Server, n.Port, nonEmpty(n.Password, n.UUID), n.TLS)
}

func loonNodeLine(n DiffNode) string {
	return fmt.Sprintf("%s = %s,%s,%d,\"%s\",over-tls=%t", n.Name, n.Type, n.Server, n.Port, nonEmpty(n.Password, n.UUID), n.TLS)
}

func qxNodeLine(n DiffNode) string {
	return fmt.Sprintf("%s=%s:%d, password=%s, tag=%s", n.Type, n.Server, n.Port, nonEmpty(n.Password, n.UUID), n.Name)
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
