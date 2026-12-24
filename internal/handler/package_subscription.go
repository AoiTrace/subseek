package handler

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AoiTrace/subseek/internal/billing"
	"github.com/AoiTrace/subseek/internal/logger"
	"github.com/AoiTrace/subseek/internal/notify"
	"github.com/AoiTrace/subseek/internal/storage"
	"github.com/MMWOrg/mmwX-plugins/proxyparser/substore"
	"gopkg.in/yaml.v3"
)

// InboundEntryResolver resolves an xray inbound to its public forwarding entry domain/host and port
// when an enabled forward chain targets that inbound.
type InboundEntryResolver interface {
	ResolveInboundEntry(ctx context.Context, inboundID int64, serverHost string, port int) (entryHost string, entryPort int, rewritten bool)
}

// ProxyBuilderFunc optionally overrides how a billing.SubscriptionNode + InboundNodeInfo + UserPackage
// is converted into a proxyparser-compatible Clash Meta proxy map.
type ProxyBuilderFunc func(node billing.SubscriptionNode, info billing.InboundNodeInfo, up billing.UserPackage) (map[string]any, error)

var (
	defaultBillingSvcMu    sync.RWMutex
	defaultBillingSvc      *billing.Service
	defaultEntryResolverMu sync.RWMutex
	defaultEntryResolver   InboundEntryResolver
	defaultProxyBuilderMu  sync.RWMutex
	defaultProxyBuilder    ProxyBuilderFunc
	defaultSubInfoNowFn    atomic.Value // func() time.Time (optional test clock)
)

// SetDefaultBillingService registers a process-wide billing.Service fallback used by SubscriptionHandler and short links.
func SetDefaultBillingService(svc *billing.Service) {
	defaultBillingSvcMu.Lock()
	defaultBillingSvc = svc
	defaultBillingSvcMu.Unlock()
}

// SetDefaultInboundEntryResolver registers a process-wide InboundEntryResolver fallback.
func SetDefaultInboundEntryResolver(r InboundEntryResolver) {
	defaultEntryResolverMu.Lock()
	defaultEntryResolver = r
	defaultEntryResolverMu.Unlock()
}

// SetDefaultProxyBuilder registers a process-wide ProxyBuilderFunc fallback.
func SetDefaultProxyBuilder(fn ProxyBuilderFunc) {
	defaultProxyBuilderMu.Lock()
	defaultProxyBuilder = fn
	defaultProxyBuilderMu.Unlock()
}

// SetBillingService attaches a billing.Service directly to this SubscriptionHandler.
func (h *SubscriptionHandler) SetBillingService(svc *billing.Service) {
	if h == nil {
		return
	}
	h.billingSvc = svc
}

// SetInboundEntryResolver attaches an InboundEntryResolver directly to this SubscriptionHandler.
func (h *SubscriptionHandler) SetInboundEntryResolver(r InboundEntryResolver) {
	if h == nil {
		return
	}
	h.entryResolver = r
}

// SetProxyBuilder attaches a custom Clash Meta proxy builder to this SubscriptionHandler.
func (h *SubscriptionHandler) SetProxyBuilder(fn ProxyBuilderFunc) {
	if h == nil {
		return
	}
	h.proxyBuilder = fn
}

func (h *SubscriptionHandler) getBillingService() *billing.Service {
	if h != nil && h.billingSvc != nil {
		return h.billingSvc
	}
	defaultBillingSvcMu.RLock()
	defer defaultBillingSvcMu.RUnlock()
	return defaultBillingSvc
}

func (h *SubscriptionHandler) getEntryResolver() InboundEntryResolver {
	if h != nil && h.entryResolver != nil {
		return h.entryResolver
	}
	defaultEntryResolverMu.RLock()
	defer defaultEntryResolverMu.RUnlock()
	return defaultEntryResolver
}

func (h *SubscriptionHandler) getProxyBuilder() ProxyBuilderFunc {
	if h != nil && h.proxyBuilder != nil {
		return h.proxyBuilder
	}
	defaultProxyBuilderMu.RLock()
	defer defaultProxyBuilderMu.RUnlock()
	return defaultProxyBuilder
}

func pkgSubNow() time.Time {
	if v := defaultSubInfoNowFn.Load(); v != nil {
		if fn, ok := v.(func() time.Time); ok && fn != nil {
			return fn().UTC()
		}
	}
	return time.Now().UTC()
}

const fallbackClashTemplateYAML = `mixed-port: 7890
allow-lan: false
mode: rule
log-level: info
proxies: []
proxy-groups:
  - name: "🚀 节点选择"
    type: select
    include-all: true
    proxies:
      - "♻️ 自动选择"
      - DIRECT
  - name: "♻️ 自动选择"
    type: url-test
    include-all: true
    url: http://www.gstatic.com/generate_204
    interval: 300
    tolerance: 50
    proxies: []
rules:
  - MATCH,🚀 节点选择
`

func clientTypeToFamily(clientType string) string {
	switch strings.ToLower(strings.TrimSpace(clientType)) {
	case "sing-box", "singbox":
		return "singbox"
	case "surge", "surgemac", "surfboard", "clash-to-surge":
		return "surge"
	case "loon", "clash-to-loon", "clash-to-loon-kelee":
		return "loon"
	case "qx", "quanx", "quantumultx", "quantumult-x":
		return "qx"
	default:
		return "clash"
	}
}

func isUserPackageActiveNow(up billing.UserPackage, pkg billing.Package, now time.Time) bool {
	if up.Status != billing.StatusActive && up.Status != billing.StatusDegraded {
		return false
	}
	if up.ExpiresAt != nil && !up.ExpiresAt.After(now) {
		return false
	}
	effLimit := billing.EffectiveTrafficLimit(up.TrafficLimitBytes, pkg.TrafficLimitBytes)
	if effLimit > 0 && up.TrafficBilled >= effLimit {
		return false
	}
	return true
}

func (h *SubscriptionHandler) hasIndependentValidStaticFile(ctx context.Context, username, filename string) bool {
	if filename == "" || h.repo == nil {
		return false
	}
	sf, err := h.repo.GetSubscribeFileByFilename(ctx, filename)
	if err != nil {
		return false
	}
	if username != "" {
		if ok, perr := h.repo.UserHasAccessToSubscribeFile(ctx, username, sf.ID); perr != nil || !ok {
			return false
		}
	}
	if sf.ExpireAt != nil && !sf.ExpireAt.After(pkgSubNow()) {
		return false
	}
	cleaned := filepath.Clean(filename)
	if strings.HasPrefix(cleaned, "..") || filepath.IsAbs(cleaned) {
		return false
	}
	_, statErr := os.Stat(filepath.Join(h.baseDir, cleaned))
	return statErr == nil
}

// tryServePackageSubscription checks whether the incoming request targets a package-backed user
// (or specifies ?pkg=...). Returns true when the response has already been written.
func (h *SubscriptionHandler) tryServePackageSubscription(w http.ResponseWriter, r *http.Request, username string, requestStart time.Time) bool {
	bSvc := h.getBillingService()
	if bSvc == nil {
		return false
	}
	ctx := r.Context()
	pkgParam := strings.TrimSpace(r.URL.Query().Get("pkg"))
	filename := strings.TrimSpace(r.URL.Query().Get("filename"))

	var allUPs []billing.UserPackage
	if pkgParam != "" {
		var targetUP billing.UserPackage
		var err error
		if id, perr := strconv.ParseInt(pkgParam, 10, 64); perr == nil && id > 0 {
			targetUP, err = bSvc.GetUserPackage(ctx, id)
		} else {
			targetUP, err = bSvc.GetUserPackageByShortCode(ctx, pkgParam)
		}
		if err != nil {
			h.serveTokenInvalidResponse(w, r)
			return true
		}
		// Strict IDOR: when authenticated user doesn't match target package owner, deny with invalid response.
		if username != "" && targetUP.Username != username {
			h.serveTokenInvalidResponse(w, r)
			return true
		}
		if username == "" {
			username = targetUP.Username
		}
		allUPs = []billing.UserPackage{targetUP}
	} else {
		if username == "" {
			return false
		}
		ups, err := bSvc.ListUserPackages(ctx, username)
		if err != nil || len(ups) == 0 {
			// User has no user_packages records -> 100% preserve legacy static subscription behavior.
			return false
		}
		allUPs = ups
	}

	now := pkgSubNow()
	pkgMap := make(map[int64]billing.Package)
	activeUPs := make([]billing.UserPackage, 0, len(allUPs))
	for _, up := range allUPs {
		pkg, ok := pkgMap[up.PackageID]
		if !ok {
			loaded, err := bSvc.GetPackage(ctx, up.PackageID)
			if err != nil {
				continue
			}
			pkg = loaded
			pkgMap[up.PackageID] = pkg
		}
		if isUserPackageActiveNow(up, pkg, now) {
			activeUPs = append(activeUPs, up)
		}
	}

	// Step 1: Immediate cutoff when no active/valid package remains and no independent static file fallback exists.
	if len(activeUPs) == 0 {
		if pkgParam == "" && h.hasIndependentValidStaticFile(ctx, username, filename) {
			return false
		}
		h.serveTokenInvalidResponse(w, r)
		return true
	}

	// Optional subscribe file lookup to honor template/override selections when caller passed ?filename=.
	var (
		subscribeFile    storage.SubscribeFile
		hasSubscribeFile bool
	)
	if filename != "" && h.repo != nil {
		if sf, err := h.repo.GetSubscribeFileByFilename(ctx, filename); err == nil {
			hasAccess := true
			if username != "" {
				if ok, perr := h.repo.UserHasAccessToSubscribeFile(ctx, username, sf.ID); perr == nil {
					hasAccess = ok
				}
			}
			if hasAccess {
				subscribeFile = sf
				hasSubscribeFile = true
			}
		}
	}

	h.serveDynamicPackageSubscription(w, r, username, bSvc, activeUPs, pkgMap, subscribeFile, hasSubscribeFile, requestStart)
	return true
}

func (h *SubscriptionHandler) serveDynamicPackageSubscription(
	w http.ResponseWriter,
	r *http.Request,
	username string,
	bSvc *billing.Service,
	activeUPs []billing.UserPackage,
	pkgMap map[int64]billing.Package,
	subscribeFile storage.SubscribeFile,
	hasSubscribeFile bool,
	requestStart time.Time,
) {
	ctx := r.Context()
	clientType := resolveClientType(r)
	clientFamily := clientTypeToFamily(clientType)
	extSettings := loadExtendedSystemSettings(ctx, h.repo)
	var sysConfig storage.SystemConfig
	if h.repo != nil {
		if sc, err := h.repo.GetSystemConfig(ctx); err == nil {
			sysConfig = sc
		}
	} else {
		sysConfig.EnableSubTrafficHeader = true
	}
	if sysConfig.SubInfoTrafficPrefix == "" {
		sysConfig.SubInfoTrafficPrefix = "⌛剩余流量"
	}
	if sysConfig.SubInfoExpirePrefix == "" {
		sysConfig.SubInfoExpirePrefix = "📅过期时间"
	}

	appendMultiplier := extSettings.Features.AppendMultiplierToNodeName

	// Step 2 & 3: Build per-package credential-injected Clash Meta proxy maps + forward entry rewrite.
	entryResolver := h.getEntryResolver()
	proxyBuilder := h.getProxyBuilder()

	proxies := make([]map[string]any, 0)
	usedNames := make(map[string]int)

	var (
		totalUp, totalDown, totalBilled, totalLimit int64
		hasUnlimited                                bool
		latestExpire                                *time.Time
		hasPermanent                                bool
	)

	for _, up := range activeUPs {
		pkg := pkgMap[up.PackageID]
		totalUp += up.TrafficUsedUp
		totalDown += up.TrafficUsedDown
		totalBilled += up.TrafficBilled
		effLimit := billing.EffectiveTrafficLimit(up.TrafficLimitBytes, pkg.TrafficLimitBytes)
		if effLimit <= 0 {
			hasUnlimited = true
		} else {
			totalLimit += effLimit
		}
		if up.ExpiresAt == nil {
			hasPermanent = true
		} else if latestExpire == nil || up.ExpiresAt.After(*latestExpire) {
			expCopy := *up.ExpiresAt
			latestExpire = &expCopy
		}

		bundle, err := bSvc.BuildUserPackageSubscriptionBundle(ctx, up.ID)
		if err != nil || len(bundle.Nodes) == 0 {
			continue
		}
		infos, _ := bSvc.ListPackageNodes(ctx, up.PackageID)
		infoByID := make(map[int64]billing.InboundNodeInfo, len(infos))
		for _, info := range infos {
			infoByID[info.InboundID] = info
		}

		for _, node := range bundle.Nodes {
			info := infoByID[node.InboundID]
			var (
				proxy map[string]any
				berr  error
			)
			if proxyBuilder != nil {
				proxy, berr = proxyBuilder(node, info, up)
			} else {
				proxy, berr = buildDynamicClashProxy(node, info, up)
			}
			if berr != nil || len(proxy) == 0 {
				continue
			}

			// Step 3: Forward chain entry rewrite (replace server & port, keep TLS/Reality SNI intact!).
			if entryResolver != nil {
				origHost := node.ServerHost
				if sh, ok := proxy["server"].(string); ok && strings.TrimSpace(sh) != "" {
					origHost = sh
				}
				origPort := node.Port
				if op := intValue(proxy["port"]); op > 0 {
					origPort = op
				}
				if entryHost, entryPort, rewritten := entryResolver.ResolveInboundEntry(ctx, node.InboundID, origHost, origPort); rewritten && entryHost != "" && entryPort > 0 {
					proxy["server"] = entryHost
					proxy["port"] = entryPort
					// If forward maps to a specific port, remove multi-port hopping so clients dial the entry port.
					if _, hasPorts := proxy["ports"]; hasPorts {
						delete(proxy, "ports")
					}
					if _, hasRange := proxy["port-range"]; hasRange {
						delete(proxy, "port-range")
					}
				}
			}

			name := strings.TrimSpace(node.Name)
			if name == "" {
				name = node.InboundTag
			}
			if appendMultiplier && node.Multiplier > 0 && math.Abs(node.Multiplier-1.0) > 1e-6 {
				name += " [" + strconv.FormatFloat(node.Multiplier, 'f', -1, 64) + "x]"
			}
			if count := usedNames[name]; count > 0 {
				suffix := up.Label
				if suffix == "" {
					suffix = strconv.Itoa(count + 1)
				}
				name = fmt.Sprintf("%s (%s)", name, suffix)
			}
			usedNames[name]++
			proxy["name"] = name

			normalizeProxyFields(proxy)
			if missing := clashProxyMissingFields(proxy); len(missing) > 0 {
				continue
			}
			proxies = append(proxies, proxy)
		}
	}

	if hasUnlimited {
		totalLimit = 0
	}
	var expireForHeader *time.Time
	if !hasPermanent {
		expireForHeader = latestExpire
	}

	// Step 4: Protocol filtering by client and system policy + CA unpin.
	proxies = filterProxiesByProtocolPolicy(proxies, clientType, extSettings.ProtocolFilters)
	unpinPublicCACertProxies(proxies)
	if len(proxies) == 0 {
		proxies = append(proxies, noAvailableNodeProxy())
	}

	// Step 5: Choose template (package client template > subscribe file > user default > system default V3 / builtin fallback).
	effectiveTemplate := ""
	for _, up := range activeUPs {
		if pkg, ok := pkgMap[up.PackageID]; ok && len(pkg.ClientTemplates) > 0 {
			if tpl := strings.TrimSpace(pkg.ClientTemplates[clientFamily]); tpl != "" {
				effectiveTemplate = tpl
				break
			}
		}
	}
	if effectiveTemplate == "" && hasSubscribeFile && subscribeFile.TemplateFilename != "" {
		tpl := strings.TrimSpace(subscribeFile.TemplateFilename)
		if !isSingboxTemplateFile(tpl) || clientFamily == "singbox" {
			effectiveTemplate = tpl
		}
	}
	if effectiveTemplate == "" && username != "" && h.repo != nil {
		if settings, err := h.repo.GetUserSettings(ctx, username); err == nil {
			switch clientFamily {
			case "loon":
				effectiveTemplate = settings.DefaultLoonTemplateFilename
			case "surge":
				effectiveTemplate = settings.DefaultSurgeTemplateFilename
			case "qx":
				effectiveTemplate = settings.DefaultQXTemplateFilename
			case "singbox":
				effectiveTemplate = settings.DefaultSingboxTemplateFilename
			default:
				effectiveTemplate = settings.DefaultTemplateFilename
			}
		}
	}

	data, contentType, ext, renderedNative := h.renderPackageSubscriptionWithTemplate(ctx, effectiveTemplate, clientType, clientFamily, proxies)

	// Run post_fetch override scripts & custom rules for Clash YAML before converting to target format.
	if !renderedNative {
		if username != "" && h.repo != nil && sysConfig.EnableOverrideScripts {
			selectedScriptIDs := makeIDSet(subscribeFile.SelectedOverrideScriptIDs)
			if !hasSubscribeFile || subscribeFile.AutoSyncCustomRules {
				scripts, _ := h.repo.ListOverrideScripts(ctx, username, "post_fetch")
				for _, s := range scripts {
					if !s.Enabled {
						continue
					}
					if hasSubscribeFile && len(selectedScriptIDs) > 0 && !selectedScriptIDs[s.ID] {
						continue
					}
					if modified, err := h.runPostFetchScript(ctx, s.Content, data); err == nil {
						data = modified
					}
				}
			}
		}
		if hasSubscribeFile && subscribeFile.AutoSyncCustomRules && h.repo != nil {
			selectedRuleIDs := makeIDSet(subscribeFile.SelectedCustomRuleIDs)
			if modified, _, err := applyCustomRulesToYamlFiltered(ctx, h.repo, data, selectedRuleIDs); err == nil {
				data = modified
			}
		}

		// Step 6a: Prepend virtual info nodes before base64 conversion for v2ray/uri.
		var remaining int64
		if totalLimit > 0 {
			remaining = totalLimit - totalBilled
			if remaining < 0 {
				remaining = 0
			}
		}
		if sysConfig.EnableSubInfoNodes && isV2RayClientType(clientType) {
			if modified, perr := prependSubInfoNodesToClash(data, sysConfig, expireForHeader, remaining); perr == nil {
				data = modified
			}
		}

		data = unpinPublicCACertsInClashYAML(data)

		if clientType == "" || clientType == "clash" || clientType == "clashmeta" {
			data = filterSnellV6FromClashYAML(data)
			contentType = "text/yaml; charset=utf-8"
			ext = ".yaml"
			if sysConfig.EnableSubInfoNodes && !sysConfig.SubInfoV2RayOnly {
				data = injectSubInfoNodesIntoYAML(data, sysConfig, expireForHeader, remaining)
			}
		} else if clientType != "clash-to-shadowrocket" {
			converted, cerr := h.convertSubscription(ctx, data, clientType)
			if cerr != nil {
				writeError(w, http.StatusBadRequest, fmt.Errorf("failed to convert subscription for client %s: %w", clientType, cerr))
				return
			}
			if len(strings.TrimSpace(string(converted))) == 0 {
				if placeholderYAML, perr := yaml.Marshal(map[string]any{"proxies": []map[string]any{noAvailableNodeProxy()}}); perr == nil {
					if pconv, pce := h.convertSubscription(ctx, placeholderYAML, clientType); pce == nil && len(strings.TrimSpace(string(pconv))) > 0 {
						converted = pconv
					}
				}
			}
			data = converted
			switch clientType {
			case "surge", "surgemac", "loon", "qx", "surfboard", "shadowrocket", "clash-to-surge", "clash-to-loon", "clash-to-loon-kelee":
				contentType = "text/plain; charset=utf-8"
				ext = ".txt"
			case "sing-box":
				contentType = "application/json; charset=utf-8"
				ext = ".json"
			case "v2ray", "uri":
				contentType = "text/plain; charset=utf-8"
				ext = ".txt"
			default:
				contentType = "text/yaml; charset=utf-8"
				ext = ".yaml"
			}
		}
	}

	// Step 6b: Exact package subscription-userinfo header (upload + download == total_billed).
	hdrUp, hdrDown := splitBilledUpDown(totalUp, totalDown, totalBilled)
	headerVal := buildPackageSubscriptionHeader(hdrUp, hdrDown, totalLimit, expireForHeader)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("subscription-userinfo", headerVal)
	w.Header().Set("profile-update-interval", "24")

	displayName := "subseek"
	if len(activeUPs) == 1 && strings.TrimSpace(activeUPs[0].Label) != "" {
		displayName = activeUPs[0].Label
	} else if len(activeUPs) == 1 {
		if pkg, ok := pkgMap[activeUPs[0].PackageID]; ok && strings.TrimSpace(pkg.Name) != "" {
			displayName = pkg.Name
		}
	}
	userAgent := r.Header.Get("User-Agent")
	isBrowser := strings.Contains(userAgent, "Mozilla") || strings.Contains(userAgent, "Chrome") || strings.Contains(userAgent, "Safari") || strings.Contains(userAgent, "Edge")
	if !isBrowser {
		w.Header().Set("content-disposition", "attachment;filename*=UTF-8''"+url.PathEscape(displayName+ext))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)

	logger.Info("📥 [PKG_SUB_FETCH] 下发套餐动态订阅",
		"user", username,
		"packages", len(activeUPs),
		"client_type", clientType,
		"bytes", len(data),
		"userinfo", headerVal,
		"duration_ms", time.Since(requestStart).Milliseconds(),
	)

	if n := GetNotifier(); n != nil {
		go n.Send(context.Background(), notify.Event{
			Type:    notify.EventSubscribeFetch,
			Title:   "套餐订阅获取",
			Message: fmt.Sprintf("用户 `%s` 获取了套餐动态订阅\n客户端: %s", username, clientType),
		})
	}
	clientIP := GetClientIP(r)
	if silentMgr := GetSilentModeManager(); silentMgr != nil && username != "" {
		silentMgr.RecordSubscriptionAccessWithIP(username, clientIP)
	}
	if bfp := GetBruteForceProtector(); bfp != nil {
		bfp.RecordSuccess(clientIP)
	}
}

func (h *SubscriptionHandler) renderPackageSubscriptionWithTemplate(
	ctx context.Context,
	templateFilename string,
	clientType string,
	clientFamily string,
	proxies []map[string]any,
) (data []byte, contentType string, ext string, renderedNative bool) {
	safeName := filepath.Base(strings.TrimSpace(templateFilename))
	if safeName != "" && safeName != "." && safeName != string(filepath.Separator) {
		if tplBytes, err := os.ReadFile(filepath.Join("rule_templates", safeName)); err == nil && len(tplBytes) > 0 {
			switch {
			case isLoonTemplateFile(safeName) && clientFamily == "loon":
				if out, err := injectProxiesIntoLoonTemplate(string(tplBytes), proxies); err == nil {
					return []byte(out), "text/plain; charset=utf-8", ".lcf", true
				}
			case isSurgeTemplateFile(safeName) && clientFamily == "surge":
				if out, err := injectProxiesIntoSurgeTemplate(string(tplBytes), proxies); err == nil {
					return []byte(out), "text/plain; charset=utf-8", ".conf", true
				}
			case isQXTemplateFile(safeName) && clientFamily == "qx":
				if out, err := injectProxiesIntoQXTemplate(string(tplBytes), proxies); err == nil {
					return []byte(out), "text/plain; charset=utf-8", ".conf", true
				}
			case isSingboxTemplateFile(safeName) && clientFamily == "singbox":
				if out, err := injectProxiesIntoSingboxTemplate(string(tplBytes), proxies, nil); err == nil {
					return []byte(out), "application/json; charset=utf-8", ".json", true
				}
			default:
				if !isLoonTemplateFile(safeName) && !isSurgeTemplateFile(safeName) && !isQXTemplateFile(safeName) && !isSingboxTemplateFile(safeName) {
					proc := substore.NewTemplateV3Processor(nil, nil)
					if processed, err := proc.ProcessTemplate(string(tplBytes), proxies); err == nil {
						if injected, ierr := injectProxiesIntoTemplate(processed, proxies); ierr == nil {
							return []byte(injected), "text/yaml; charset=utf-8", ".yaml", false
						}
					}
				}
			}
		}
	}

	// System default V3 template (rule_templates/fake_ip__v3.yaml), fallback to minimal embedded V3 YAML.
	tplStr := fallbackClashTemplateYAML
	if defaultBytes, err := os.ReadFile(filepath.Join("rule_templates", "fake_ip__v3.yaml")); err == nil && len(defaultBytes) > 0 {
		tplStr = string(defaultBytes)
	}
	proc := substore.NewTemplateV3Processor(nil, nil)
	if processed, err := proc.ProcessTemplate(tplStr, proxies); err == nil {
		if injected, ierr := injectProxiesIntoTemplate(processed, proxies); ierr == nil {
			return []byte(injected), "text/yaml; charset=utf-8", ".yaml", false
		}
	}

	names := make([]string, 0, len(proxies))
	for _, p := range proxies {
		if n, ok := p["name"].(string); ok && n != "" {
			names = append(names, n)
		}
	}
	doc := map[string]any{
		"mixed-port": 7890,
		"allow-lan":  false,
		"mode":       "rule",
		"log-level":  "info",
		"proxies":    proxies,
		"proxy-groups": []map[string]any{
			{"name": "🚀 节点选择", "type": "select", "proxies": append(append([]string{}, names...), "DIRECT")},
		},
		"rules": []string{"MATCH,🚀 节点选择"},
	}
	raw, _ := yaml.Marshal(doc)
	return raw, "text/yaml; charset=utf-8", ".yaml", false
}

func injectSubInfoNodesIntoYAML(data []byte, sysConfig storage.SystemConfig, expireAt *time.Time, remaining int64) []byte {
	out, err := prependSubInfoNodesToClash(data, sysConfig, expireAt, remaining)
	if err != nil {
		return data
	}
	return []byte(RemoveUnicodeEscapeQuotes(string(out)))
}

func splitBilledUpDown(totalUp, totalDown, totalBilled int64) (int64, int64) {
	if totalBilled <= 0 {
		return 0, 0
	}
	rawSum := totalUp + totalDown
	if rawSum <= 0 {
		return 0, totalBilled
	}
	upShare := int64(math.Round(float64(totalBilled) * float64(totalUp) / float64(rawSum)))
	if upShare < 0 {
		upShare = 0
	}
	if upShare > totalBilled {
		upShare = totalBilled
	}
	return upShare, totalBilled - upShare
}

func buildPackageSubscriptionHeader(upload, download, total int64, expireAt *time.Time) string {
	expire := ""
	if expireAt != nil {
		expire = strconv.FormatInt(expireAt.Unix(), 10)
	}
	return fmt.Sprintf("upload=%d; download=%d; total=%d; expire=%s", upload, download, total, expire)
}

func filterProxiesByProtocolPolicy(proxies []map[string]any, clientType string, pf ProtocolFilterSettings) []map[string]any {
	ct := strings.ToLower(strings.TrimSpace(clientType))
	isClashFamily := ct == "" || ct == "clash" || ct == "clashmeta" || ct == "stash" || ct == "subseek"
	isSurgeFamily := ct == "surge" || ct == "surgemac" || ct == "surfboard"

	out := make([]map[string]any, 0, len(proxies))
	for _, p := range proxies {
		typ := strings.ToLower(strings.TrimSpace(stringValue(p["type"])))
		switch typ {
		case "snell":
			if intValue(p["version"]) >= 6 {
				if isClashFamily || !pf.AllowSnellV6 {
					continue
				}
			}
		case "anytls":
			if isRealityProxy(p) {
				if !pf.AllowAnyTLSReality || isSurgeFamily || ct == "loon" || ct == "qx" || ct == "shadowrocket" || ct == "v2ray" {
					continue
				}
			}
		case "naive":
			if !pf.AllowNaive || isClashFamily || isSurgeFamily || ct == "loon" || ct == "qx" {
				continue
			}
		case "tailscale":
			if !pf.AllowTailscale || !isClashFamily {
				continue
			}
		case "easytier":
			if !pf.AllowEasyTier {
				continue
			}
		case "vless":
			if isSurgeFamily && !pf.AllowSurgeVLESS {
				continue
			}
		}
		out = append(out, p)
	}
	return out
}

// buildDynamicClashProxy translates an xray inbound + UserPackage credentials into a full
// proxyparser-compatible Clash Meta proxy map covering VLESS, VMess, Trojan, Shadowsocks/SS2022,
// Hysteria2, AnyTLS, Snell v4/v5/v6, Mieru, Naive, and WireGuard.
func buildDynamicClashProxy(node billing.SubscriptionNode, info billing.InboundNodeInfo, up billing.UserPackage) (map[string]any, error) {
	proto := strings.ToLower(strings.TrimSpace(node.Protocol))
	if proto == "" {
		return nil, errors.New("empty protocol")
	}
	var settings map[string]any
	if strings.TrimSpace(info.SettingsJSON) != "" {
		_ = json.Unmarshal([]byte(info.SettingsJSON), &settings)
	}
	var stream map[string]any
	if strings.TrimSpace(info.StreamJSON) != "" {
		_ = json.Unmarshal([]byte(info.StreamJSON), &stream)
	}
	if stream == nil {
		stream = map[string]any{}
	}
	if settings == nil {
		settings = map[string]any{}
	}

	clashType := proto
	if proto == "shadowsocks" {
		clashType = "ss"
	}

	p := map[string]any{
		"name":   node.Name,
		"type":   clashType,
		"server": node.ServerHost,
		"port":   node.Port,
		"udp":    true,
	}

	network := strings.ToLower(strings.TrimSpace(node.Transport))
	if network == "" {
		network = strings.ToLower(strings.TrimSpace(stringValue(stream["network"])))
	}
	if network == "raw" {
		network = "tcp"
	}
	security := strings.ToLower(strings.TrimSpace(node.Security))
	if security == "" {
		security = strings.ToLower(strings.TrimSpace(stringValue(stream["security"])))
	}

	switch proto {
	case "vless":
		p["uuid"] = up.CredentialUUID
		if flow := strings.TrimSpace(stringValue(settings["flow"])); flow != "" {
			p["flow"] = flow
		} else if network == "tcp" && (security == "reality" || security == "tls") {
			p["flow"] = "xtls-rprx-vision"
		}
		if network != "" && network != "tcp" {
			p["network"] = network
		}
		applyStreamSecurityToClash(p, stream, security)
		applyTransportOptsToClash(p, stream, network)

	case "vmess":
		p["uuid"] = up.CredentialUUID
		p["alterId"] = 0
		cipher := strings.TrimSpace(stringValue(settings["cipher"]))
		if cipher == "" {
			cipher = "auto"
		}
		p["cipher"] = cipher
		if network != "" && network != "tcp" {
			p["network"] = network
		}
		applyStreamSecurityToClash(p, stream, security)
		applyTransportOptsToClash(p, stream, network)

	case "trojan":
		p["password"] = up.CredentialSecret
		if network != "" && network != "tcp" {
			p["network"] = network
		}
		applyStreamSecurityToClash(p, stream, security)
		applyTransportOptsToClash(p, stream, network)

	case "anytls":
		p["password"] = up.CredentialSecret
		applyStreamSecurityToClash(p, stream, security)

	case "shadowsocks", "ss":
		cipher := strings.TrimSpace(stringValue(settings["method"]))
		if cipher == "" {
			cipher = "aes-256-gcm"
		}
		p["cipher"] = cipher
		p["password"] = up.CredentialSecret
		if strings.HasPrefix(strings.ToLower(cipher), "2022-") {
			if srvKey := strings.TrimSpace(stringValue(settings["password"])); srvKey != "" && strings.Contains(up.CredentialSecret, ":") {
				p["password"] = up.CredentialSecret
			}
		}

	case "hysteria2", "hy2":
		p["type"] = "hysteria2"
		p["password"] = up.CredentialSecret
		if strings.TrimSpace(node.PortRange) != "" {
			p["ports"] = strings.TrimSpace(node.PortRange)
		}
		if obfs := strings.TrimSpace(stringValue(settings["obfs"])); obfs != "" {
			p["obfs"] = obfs
			if op := strings.TrimSpace(stringValue(settings["obfs_password"])); op != "" {
				p["obfs-password"] = op
			}
		}
		applyStreamSecurityToClash(p, stream, "tls")

	case "snell":
		ver := intValue(settings["version"])
		if ver <= 0 {
			ver = 4
		}
		p["version"] = ver
		p["psk"] = up.CredentialSecret
		if obfs := strings.TrimSpace(stringValue(settings["obfs"])); obfs != "" {
			opts := map[string]any{"mode": obfs}
			if h := strings.TrimSpace(stringValue(settings["obfs_host"])); h != "" {
				opts["host"] = h
			}
			p["obfs-opts"] = opts
		}

	case "mieru":
		p["username"] = up.CredentialEmail
		p["password"] = up.CredentialSecret
		if tr := strings.TrimSpace(stringValue(settings["transport"])); tr != "" {
			p["transport"] = strings.ToUpper(tr)
		} else {
			p["transport"] = "TCP"
		}
		if strings.TrimSpace(node.PortRange) != "" {
			p["port-range"] = strings.TrimSpace(node.PortRange)
			delete(p, "port")
		}
		if mux := strings.TrimSpace(stringValue(settings["multiplexing"])); mux != "" {
			p["multiplexing"] = mux
		}

	case "naive":
		p["username"] = up.CredentialEmail
		p["password"] = up.CredentialSecret
		applyStreamSecurityToClash(p, stream, "tls")

	case "wireguard":
		p["private-key"] = up.CredentialSecret
		if pub := strings.TrimSpace(stringValue(settings["public_key"])); pub != "" {
			p["public-key"] = pub
		}
		if ip := strings.TrimSpace(stringValue(settings["ip"])); ip != "" {
			p["ip"] = ip
		}
		if mtu := intValue(settings["mtu"]); mtu > 0 {
			p["mtu"] = mtu
		}
		if psk := strings.TrimSpace(stringValue(settings["pre_shared_key"])); psk != "" {
			p["pre-shared-key"] = psk
		}
		if res, ok := settings["reserved"]; ok && res != nil {
			p["reserved"] = res
		}

	default:
		p["uuid"] = up.CredentialUUID
		p["password"] = up.CredentialSecret
	}

	return p, nil
}

func applyStreamSecurityToClash(p map[string]any, stream map[string]any, security string) {
	switch security {
	case "reality":
		p["tls"] = true
		p["udp"] = true
		rs, _ := stream["realitySettings"].(map[string]any)
		if rs == nil {
			return
		}
		if snis, ok := rs["serverNames"].([]any); ok && len(snis) > 0 {
			if first, ok := snis[0].(string); ok && strings.TrimSpace(first) != "" {
				p["servername"] = strings.TrimSpace(first)
			}
		} else if sn := strings.TrimSpace(stringValue(rs["serverName"])); sn != "" {
			p["servername"] = sn
		}
		fp := strings.TrimSpace(stringValue(rs["fingerprint"]))
		if fp == "" {
			fp = "chrome"
		}
		p["client-fingerprint"] = fp
		pubKey := strings.TrimSpace(stringValue(rs["publicKey"]))
		if pubKey == "" {
			pubKey = deriveX25519PublicKey(stringValue(rs["privateKey"]))
		}
		ro := map[string]any{}
		if pubKey != "" {
			ro["public-key"] = pubKey
		}
		if sids, ok := rs["shortIds"].([]any); ok && len(sids) > 0 {
			if first, ok := sids[0].(string); ok && strings.TrimSpace(first) != "" {
				ro["short-id"] = strings.TrimSpace(first)
			}
		} else if sid := strings.TrimSpace(stringValue(rs["shortId"])); sid != "" {
			ro["short-id"] = sid
		}
		if len(ro) > 0 {
			p["reality-opts"] = ro
		}
	case "tls":
		p["tls"] = true
		ts, _ := stream["tlsSettings"].(map[string]any)
		if ts == nil {
			return
		}
		if sn := strings.TrimSpace(stringValue(ts["serverName"])); sn != "" {
			if p["type"] == "vless" || p["type"] == "vmess" {
				p["servername"] = sn
			} else {
				p["sni"] = sn
			}
		}
		if fp := strings.TrimSpace(stringValue(ts["fingerprint"])); fp != "" {
			p["client-fingerprint"] = fp
		}
		if alpn, ok := ts["alpn"].([]any); ok && len(alpn) > 0 {
			p["alpn"] = alpn
		}
		if skip, ok := ts["allowInsecure"].(bool); ok && skip {
			p["skip-cert-verify"] = true
		}
	}
}

func applyTransportOptsToClash(p map[string]any, stream map[string]any, network string) {
	switch network {
	case "ws":
		ws, _ := stream["wsSettings"].(map[string]any)
		if ws == nil {
			return
		}
		opts := map[string]any{}
		if path := strings.TrimSpace(stringValue(ws["path"])); path != "" {
			opts["path"] = path
		}
		if hdrs, ok := ws["headers"].(map[string]any); ok && len(hdrs) > 0 {
			opts["headers"] = hdrs
		} else if host := strings.TrimSpace(stringValue(ws["host"])); host != "" {
			opts["headers"] = map[string]any{"Host": host}
		}
		if len(opts) > 0 {
			p["ws-opts"] = opts
		}
	case "grpc":
		gs, _ := stream["grpcSettings"].(map[string]any)
		if gs == nil {
			return
		}
		if sn := strings.TrimSpace(stringValue(gs["serviceName"])); sn != "" {
			p["grpc-opts"] = map[string]any{"grpc-service-name": sn}
		}
	case "httpupgrade":
		hs, _ := stream["httpupgradeSettings"].(map[string]any)
		if hs == nil {
			return
		}
		opts := map[string]any{"v2ray-http-upgrade": true}
		if path := strings.TrimSpace(stringValue(hs["path"])); path != "" {
			opts["path"] = path
		}
		if host := strings.TrimSpace(stringValue(hs["host"])); host != "" {
			opts["headers"] = map[string]any{"Host": host}
		}
		p["ws-opts"] = opts
	case "xhttp", "splithttp":
		p["network"] = "xhttp"
		xs, _ := stream["xhttpSettings"].(map[string]any)
		if xs == nil {
			xs, _ = stream["splithttpSettings"].(map[string]any)
		}
		if xs == nil {
			return
		}
		opts := map[string]any{}
		for _, k := range []string{"mode", "path", "host", "extra"} {
			if v, ok := xs[k]; ok && v != nil {
				opts[k] = v
			}
		}
		if ds, ok := xs["downloadSettings"]; ok && ds != nil {
			if extra, ok := opts["extra"].(map[string]any); ok && extra != nil {
				extra["downloadSettings"] = ds
			} else {
				opts["extra"] = map[string]any{"downloadSettings": ds}
			}
		}
		if len(opts) > 0 {
			p["xhttp-opts"] = opts
		}
	}
}

func deriveX25519PublicKey(privB64 string) string {
	privB64 = strings.TrimSpace(privB64)
	if privB64 == "" {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(privB64)
	if err != nil {
		raw, err = base64.URLEncoding.DecodeString(privB64)
		if err != nil {
			raw, err = base64.StdEncoding.DecodeString(privB64)
			if err != nil {
				return ""
			}
		}
	}
	if len(raw) != 32 {
		return ""
	}
	key, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
}
