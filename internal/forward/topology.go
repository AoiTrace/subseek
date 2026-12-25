package forward

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// TopologyContext supplies DB metadata for static validation and compilation.
type TopologyContext struct {
	ChainID         string
	ChainRealIPMode string
	ChainUOAEnabled bool
	ChainStickyIP   bool
	ChainStickyTTL  int
	Servers         map[int64]ServerMeta
	Inbounds        map[int64]InboundMeta
	ExistingPorts   map[int64][]OccupiedPortRange // occupied ports per server (excluding this chain)
	ExistingTunnels map[string]TunnelRecord       // preserved tunnel creds by edge/tunnel id
}

// ValidateCanvasTopology performs full static verification of a forward chain DAG:
//   - node/edge schema validity
//   - DFS 3-color cycle detection reporting exact cycle path
//   - isolated node & disconnected graph detection (requires >= 1 complete entry -> terminal path)
//   - port range batch mapping length equality & same-server interval overlap checks (incl. xray_inbounds)
//   - lite_landing role & reverse tunnel constraints
//   - multi-hop real-IP passthrough propagation (proxy_v1/v2 -> accept_proxy_protocol, UDP -> uoa_enabled)
func ValidateCanvasTopology(nodes []CanvasNode, edges []CanvasEdge, tc TopologyContext) TopologyValidationReport {
	report := TopologyValidationReport{
		Valid:    true,
		Errors:   []TopologyIssue{},
		Warnings: []TopologyIssue{},
		Infos:    []TopologyIssue{},
	}
	addErr := func(code, msg string, nodeIDs, edgeIDs []string, srvID int64) {
		report.Valid = false
		report.Errors = append(report.Errors, TopologyIssue{
			Severity: "error", Code: code, Message: msg,
			NodeIDs: nodeIDs, EdgeIDs: edgeIDs, ServerID: srvID,
		})
	}
	addWarn := func(code, msg string, nodeIDs, edgeIDs []string, srvID int64) {
		report.Warnings = append(report.Warnings, TopologyIssue{
			Severity: "warning", Code: code, Message: msg,
			NodeIDs: nodeIDs, EdgeIDs: edgeIDs, ServerID: srvID,
		})
	}
	addInfo := func(code, msg string, nodeIDs, edgeIDs []string, srvID int64) {
		report.Infos = append(report.Infos, TopologyIssue{
			Severity: "info", Code: code, Message: msg,
			NodeIDs: nodeIDs, EdgeIDs: edgeIDs, ServerID: srvID,
		})
	}

	if len(nodes) == 0 {
		addErr("EMPTY_TOPOLOGY", "拓扑图至少需要包含一个入口节点和一个目标节点", nil, nil, 0)
		return report
	}

	// 1. Validate nodes
	nodeMap := make(map[string]CanvasNode, len(nodes))
	for _, n := range nodes {
		id := strings.TrimSpace(n.ID)
		if id == "" {
			addErr("NODE_ID_EMPTY", "节点 ID 不能为空", nil, nil, 0)
			continue
		}
		if _, dup := nodeMap[id]; dup {
			addErr("NODE_ID_DUPLICATE", fmt.Sprintf("重复的节点 ID: %s", id), []string{id}, nil, n.ServerID)
			continue
		}
		n.ID = id
		if !isValidNodeType(n.Type) {
			addErr("NODE_TYPE_INVALID", fmt.Sprintf("节点 %s 类型无效: %s", id, n.Type), []string{id}, nil, n.ServerID)
			continue
		}
		switch n.Type {
		case NodeEntryServer, NodeRelayServer, NodeLiteLanding:
			if n.ServerID <= 0 {
				addErr("NODE_SERVER_REQUIRED", fmt.Sprintf("节点 %s (%s) 必须绑定 server_id", id, n.Type), []string{id}, nil, 0)
			} else if len(tc.Servers) > 0 {
				srv, ok := tc.Servers[n.ServerID]
				if !ok {
					addErr("NODE_SERVER_NOT_FOUND", fmt.Sprintf("节点 %s 绑定的服务器 #%d 不存在", id, n.ServerID), []string{id}, nil, n.ServerID)
				} else if n.Type == NodeEntryServer && srv.Role == RoleLiteLanding {
					addErr("LITE_LANDING_AS_ENTRY", fmt.Sprintf("精简落地机 %s (#%d) 不能作为入口节点", srv.Name, srv.ID), []string{id}, nil, srv.ID)
				}
			}
		case NodeXrayInbound:
			if n.InboundID <= 0 && n.TargetPort <= 0 {
				addErr("NODE_INBOUND_REQUIRED", fmt.Sprintf("Xray 入站节点 %s 必须指定 inbound_id 或端口", id), []string{id}, nil, n.ServerID)
			}
			if inb, ok := tc.Inbounds[n.InboundID]; ok {
				if n.ServerID == 0 {
					n.ServerID = inb.ServerID
				}
				if srv, sok := tc.Servers[inb.ServerID]; sok && srv.Role == RoleLiteLanding {
					addErr("LITE_LANDING_INBOUND_FORBIDDEN", fmt.Sprintf("禁止在精简落地机 %s (#%d) 上直接绑定或下发 Xray 入站 %s", srv.Name, srv.ID, inb.Tag), []string{id}, nil, srv.ID)
				}
			} else if n.ServerID > 0 {
				if srv, sok := tc.Servers[n.ServerID]; sok && srv.Role == RoleLiteLanding {
					addErr("LITE_LANDING_INBOUND_FORBIDDEN", fmt.Sprintf("禁止在精简落地机 %s (#%d) 上直接绑定或下发 Xray 入站", srv.Name, srv.ID), []string{id}, nil, srv.ID)
				}
			}
		case NodeExternalTarget:
			if strings.TrimSpace(n.TargetHost) == "" {
				addErr("TARGET_HOST_REQUIRED", fmt.Sprintf("外部目标节点 %s 必须填写 target_host", id), []string{id}, nil, 0)
			}
			if n.TargetPort < 0 || n.TargetPort > 65535 {
				addErr("TARGET_PORT_INVALID", fmt.Sprintf("外部目标节点 %s 端口无效: %d", id, n.TargetPort), []string{id}, nil, 0)
			}
		}
		nodeMap[id] = n
	}

	if len(edges) == 0 {
		addErr("NO_EDGES", "拓扑图至少需要一条转发连线", nil, nil, 0)
		return report
	}

	// 2. Validate edges and build adjacency lists
	edgeMap := make(map[string]CanvasEdge, len(edges))
	adj := make(map[string][]CanvasEdge)
	revAdj := make(map[string][]CanvasEdge)
	inDeg := make(map[string]int, len(nodeMap))
	outDeg := make(map[string]int, len(nodeMap))
	for id := range nodeMap {
		inDeg[id] = 0
		outDeg[id] = 0
	}

	for _, e := range edges {
		eid := strings.TrimSpace(e.ID)
		if eid == "" {
			addErr("EDGE_ID_EMPTY", "连线 ID 不能为空", nil, nil, 0)
			continue
		}
		if _, dup := edgeMap[eid]; dup {
			addErr("EDGE_ID_DUPLICATE", fmt.Sprintf("重复的连线 ID: %s", eid), nil, []string{eid}, 0)
			continue
		}
		e.ID = eid
		e.Protocol = strings.ToLower(strings.TrimSpace(defaultStr(e.Protocol, ProtoBoth)))
		if !isValidProtocol(e.Protocol) {
			addErr("EDGE_PROTOCOL_INVALID", fmt.Sprintf("连线 %s 协议无效: %s", eid, e.Protocol), nil, []string{eid}, 0)
		}
		src, okS := nodeMap[e.Source]
		dst, okT := nodeMap[e.Target]
		if !okS || !okT {
			addErr("EDGE_ENDPOINT_MISSING", fmt.Sprintf("连线 %s 引用了不存在的端点 (%s -> %s)", eid, e.Source, e.Target), []string{e.Source, e.Target}, []string{eid}, 0)
			continue
		}
		if e.Source == e.Target {
			addErr("SELF_LOOP", fmt.Sprintf("连线 %s 不能自环连接到节点 %s", eid, e.Source), []string{e.Source}, []string{eid}, src.ServerID)
			report.CyclePath = []string{e.Source, e.Target}
		}
		if src.Type == NodeExternalTarget || src.Type == NodeXrayInbound {
			addErr("TERMINAL_HAS_OUTGOING", fmt.Sprintf("终端节点 %s (%s) 不能作为转发源发出连线 %s", src.ID, src.Type, eid), []string{src.ID}, []string{eid}, src.ServerID)
		}
		if src.Type == NodeLiteLanding && !e.UseReverseTunnel {
			addWarn("LITE_LANDING_OUTGOING", fmt.Sprintf("精简落地机 %s 发出连线 %s，建议仅作为反向隧道终点", src.ID, eid), []string{src.ID}, []string{eid}, src.ServerID)
		}
		if dst.Type == NodeEntryServer {
			addErr("ENTRY_HAS_INCOMING", fmt.Sprintf("入口节点 %s 不能作为转发目标接收连线 %s", dst.ID, eid), []string{dst.ID}, []string{eid}, dst.ServerID)
		}

		// Role & reverse tunnel check when destination is lite_landing
		dstIsLite := dst.Type == NodeLiteLanding
		if !dstIsLite && dst.ServerID > 0 {
			if srv, ok := tc.Servers[dst.ServerID]; ok && srv.Role == RoleLiteLanding {
				dstIsLite = true
			}
		}
		if dstIsLite && !e.UseReverseTunnel && strings.TrimSpace(e.TunnelID) == "" {
			addErr("REVERSE_TUNNEL_REQUIRED", fmt.Sprintf("连接到精简落地机 %s 的连线 %s 必须启用反向隧道或绑定已有 tunnel_id", dst.ID, eid), []string{src.ID, dst.ID}, []string{eid}, dst.ServerID)
		}

		// Real-IP mode check
		realIP := normalizeRealIPMode(e.RealIPMode)
		if e.RealIPMode != "" && realIP == "" {
			addErr("REAL_IP_MODE_INVALID", fmt.Sprintf("连线 %s 的 real_ip_mode 无效: %s", eid, e.RealIPMode), nil, []string{eid}, src.ServerID)
		}
		if realIP == RealIPTOA {
			addWarn("TOA_FALLBACK_NOTICE", fmt.Sprintf("连线 %s 使用 TOA 模式，受控端若不支持 IP_TRANSPARENT 将自动回退", eid), nil, []string{eid}, src.ServerID)
		}

		// Port validation & range mapping length consistency
		if e.ListenPort < 1 || e.ListenPort > 65535 {
			addErr("LISTEN_PORT_INVALID", fmt.Sprintf("连线 %s 监听端口无效: %d", eid, e.ListenPort), []string{src.ID}, []string{eid}, src.ServerID)
		}
		if e.PortEnd != 0 && (e.PortEnd < e.ListenPort || e.PortEnd > 65535) {
			addErr("PORT_RANGE_INVALID", fmt.Sprintf("连线 %s 监听端口段无效: %d-%d", eid, e.ListenPort, e.PortEnd), []string{src.ID}, []string{eid}, src.ServerID)
		}
		tgtPort := e.TargetPort
		if tgtPort == 0 {
			tgtPort = inferTargetPort(dst, tc.Inbounds, e.ListenPort)
			e.TargetPort = tgtPort
		}
		if tgtPort < 1 || tgtPort > 65535 {
			addErr("TARGET_PORT_INVALID", fmt.Sprintf("连线 %s 目标端口无效: %d", eid, tgtPort), []string{dst.ID}, []string{eid}, dst.ServerID)
		}
		if e.TargetPortEnd != 0 && (e.TargetPortEnd < tgtPort || e.TargetPortEnd > 65535) {
			addErr("TARGET_PORT_RANGE_INVALID", fmt.Sprintf("连线 %s 目标端口段无效: %d-%d", eid, tgtPort, e.TargetPortEnd), []string{dst.ID}, []string{eid}, dst.ServerID)
		}
		if e.PortEnd > 0 || e.TargetPortEnd > 0 {
			lEnd := e.PortEnd
			if lEnd == 0 {
				lEnd = e.ListenPort
			}
			tEnd := e.TargetPortEnd
			if tEnd == 0 {
				tEnd = tgtPort
			}
			lSpan := lEnd - e.ListenPort + 1
			tSpan := tEnd - tgtPort + 1
			allowManyToOne := dstIsLite && e.TargetPortEnd == 0 && (e.UseReverseTunnel || strings.TrimSpace(e.TunnelID) != "")
			if lSpan != tSpan && !allowManyToOne {
				addErr("PORT_RANGE_LENGTH_MISMATCH",
					fmt.Sprintf("连线 %s 端口段长度不一致: 监听 %d-%d (%d个) 与目标 %d-%d (%d个)", eid, e.ListenPort, lEnd, lSpan, tgtPort, tEnd, tSpan),
					[]string{src.ID, dst.ID}, []string{eid}, src.ServerID)
			}
		}

		edgeMap[eid] = e
		adj[e.Source] = append(adj[e.Source], e)
		revAdj[e.Target] = append(revAdj[e.Target], e)
		outDeg[e.Source]++
		inDeg[e.Target]++
	}

	// 3. DFS 3-color cycle detection
	const (
		colorWhite = 0
		colorGray  = 1
		colorBlack = 2
	)
	color := make(map[string]int, len(nodeMap))
	stack := make([]string, 0, len(nodeMap))
	nodeIDsSorted := sortedNodeIDs(nodeMap)
	var cycle []string
	var dfs func(u string) bool
	dfs = func(u string) bool {
		color[u] = colorGray
		stack = append(stack, u)
		for _, e := range adj[u] {
			v := e.Target
			if color[v] == colorGray {
				idx := 0
				for i := len(stack) - 1; i >= 0; i-- {
					if stack[i] == v {
						idx = i
						break
					}
				}
				cycle = append([]string(nil), stack[idx:]...)
				cycle = append(cycle, v)
				return true
			}
			if color[v] == colorWhite && dfs(v) {
				return true
			}
		}
		stack = stack[:len(stack)-1]
		color[u] = colorBlack
		return false
	}
	for _, id := range nodeIDsSorted {
		if color[id] == colorWhite {
			if dfs(id) {
				report.CyclePath = cycle
				addErr("DAG_CYCLE_DETECTED", fmt.Sprintf("检测到有向环路: %s", strings.Join(cycle, " -> ")), cycle, nil, 0)
				break
			}
		}
	}

	// 4. Isolated nodes & complete entry -> terminal path check
	for _, id := range nodeIDsSorted {
		if inDeg[id] == 0 && outDeg[id] == 0 {
			addErr("ISOLATED_NODE", fmt.Sprintf("节点 %s 为孤立节点，未连接到任何转发链路", id), []string{id}, nil, nodeMap[id].ServerID)
		} else if nodeMap[id].Type == NodeRelayServer && (inDeg[id] == 0 || outDeg[id] == 0) {
			addErr("DISCONNECTED_RELAY", fmt.Sprintf("中转节点 %s 存在断路（必须同时具备入边与出边）", id), []string{id}, nil, nodeMap[id].ServerID)
		}
	}

	// Find nodes reachable from any entry_server and reaching any terminal
	entryReachable := make(map[string]bool)
	queue := make([]string, 0)
	for _, id := range nodeIDsSorted {
		if nodeMap[id].Type == NodeEntryServer {
			entryReachable[id] = true
			queue = append(queue, id)
		}
	}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, e := range adj[u] {
			if !entryReachable[e.Target] {
				entryReachable[e.Target] = true
				queue = append(queue, e.Target)
			}
		}
	}
	hasCompletePath := false
	for _, id := range nodeIDsSorted {
		if !entryReachable[id] {
			continue
		}
		if isTerminalNodeType(nodeMap[id].Type) {
			hasCompletePath = true
			break
		}
	}
	if !hasCompletePath {
		addErr("NO_COMPLETE_PATH", "拓扑图缺少至少一条从入口服务器经中转到目标节点（精简落地/Xray入站/外部目标）的完整通路", nil, nil, 0)
	}

	// 5. Same-server port overlap conflicts (intra-canvas + existing DB rules/inbounds/tunnels)
	edgesByServer := make(map[int64][]CanvasEdge)
	for _, e := range edgeMap {
		src := nodeMap[e.Source]
		if src.ServerID <= 0 || e.ListenPort <= 0 {
			continue
		}
		edgesByServer[src.ServerID] = append(edgesByServer[src.ServerID], e)
	}
	for srvID, list := range edgesByServer {
		sort.Slice(list, func(i, j int) bool {
			if list[i].ListenPort != list[j].ListenPort {
				return list[i].ListenPort < list[j].ListenPort
			}
			return list[i].ID < list[j].ID
		})
		for i := 0; i < len(list); i++ {
			a := list[i]
			aEnd := maxInt(a.ListenPort, a.PortEnd)
			for j := i + 1; j < len(list); j++ {
				b := list[j]
				bEnd := maxInt(b.ListenPort, b.PortEnd)
				if protocolsOverlap(a.Protocol, b.Protocol) && rangesOverlap(a.ListenPort, aEnd, b.ListenPort, bEnd) {
					addErr("PORT_CONFLICT_INTRA_CHAIN",
						fmt.Sprintf("服务器 #%d 上连线 %s (%d-%d/%s) 与连线 %s (%d-%d/%s) 监听端口重叠",
							srvID, a.ID, a.ListenPort, aEnd, a.Protocol, b.ID, b.ListenPort, bEnd, b.Protocol),
						[]string{a.Source, b.Source}, []string{a.ID, b.ID}, srvID)
				}
			}
			for _, occ := range tc.ExistingPorts[srvID] {
				if protocolsOverlap(a.Protocol, occ.Protocol) && rangesOverlap(a.ListenPort, aEnd, occ.Start, occ.End) {
					addErr("PORT_CONFLICT_EXISTING",
						fmt.Sprintf("服务器 #%d 上连线 %s (%d-%d/%s) 与已有资源 %s (%d-%d/%s) 端口冲突",
							srvID, a.ID, a.ListenPort, aEnd, a.Protocol, occ.Source, occ.Start, occ.End, occ.Protocol),
						[]string{a.Source}, []string{a.ID}, srvID)
				}
			}
		}
	}

	// 6. Topological order + hop index assignment + real-IP/UOA auto-propagation
	if len(report.CyclePath) == 0 && len(edgeMap) > 0 {
		hopDepth := make(map[string]int, len(nodeMap))
		remIn := make(map[string]int, len(nodeMap))
		for id, deg := range inDeg {
			remIn[id] = deg
		}
		q := make([]string, 0)
		for _, id := range nodeIDsSorted {
			if remIn[id] == 0 {
				q = append(q, id)
				hopDepth[id] = 0
			}
		}
		topoOrder := make([]string, 0, len(nodeMap))
		for len(q) > 0 {
			u := q[0]
			q = q[1:]
			topoOrder = append(topoOrder, u)
			for _, e := range adj[u] {
				nextDepth := hopDepth[u] + 1
				if nextDepth > hopDepth[e.Target] {
					hopDepth[e.Target] = nextDepth
				}
				remIn[e.Target]--
				if remIn[e.Target] == 0 {
					q = append(q, e.Target)
				}
			}
		}

		// Compute effective per-edge real-IP mode, accept_proxy_protocol, and uoa_enabled.
		nodeAcceptPP := make(map[string]bool)
		chainDefaultRealIP := normalizeRealIPMode(tc.ChainRealIPMode)
		if chainDefaultRealIP == "" {
			chainDefaultRealIP = RealIPNone
		}
		compiled := make([]CompiledHop, 0, len(edgeMap))
		for _, u := range topoOrder {
			srcNode := nodeMap[u]
			for _, rawEdge := range adj[u] {
				e := edgeMap[rawEdge.ID]
				dstNode := nodeMap[e.Target]
				hopIdx := hopDepth[u]

				realIP := normalizeRealIPMode(e.RealIPMode)
				if realIP == "" {
					realIP = chainDefaultRealIP
				}
				proxyProto := strings.ToLower(strings.TrimSpace(e.ProxyProtocol))
				if proxyProto == "" {
					switch realIP {
					case RealIPProxyV1:
						proxyProto = "v1"
					case RealIPProxyV2:
						proxyProto = "v2"
					}
				}
				acceptPP := e.AcceptProxyProtocol
				if nodeAcceptPP[u] && !acceptPP {
					acceptPP = true
					addInfo("AUTO_ACCEPT_PROXY_PROTOCOL",
						fmt.Sprintf("上游跳发送 PROXY Protocol，已自动为跳 %s (服务器 #%d) 开启 accept_proxy_protocol", e.ID, srcNode.ServerID),
						[]string{u}, []string{e.ID}, srcNode.ServerID)
				}
				if proxyProto == "v1" || proxyProto == "v2" {
					nodeAcceptPP[e.Target] = true
				}

				uoa := e.UOAEnabled || tc.ChainUOAEnabled
				isMultiHop := hopIdx > 0 || len(adj[e.Target]) > 0
				if isMultiHop && (e.Protocol == ProtoUDP || e.Protocol == ProtoBoth) && !uoa {
					uoa = true
					addInfo("AUTO_ENABLE_UOA",
						fmt.Sprintf("检测到跨跳 UDP 转发，已自动为跳 %s 开启 uoa_enabled", e.ID),
						[]string{u, e.Target}, []string{e.ID}, srcNode.ServerID)
				}

				targetHost := resolveNodeHost(dstNode, tc.Servers)
				targetPort := e.TargetPort
				if targetPort == 0 {
					targetPort = inferTargetPort(dstNode, tc.Inbounds, e.ListenPort)
				}
				ruleID := fmt.Sprintf("rule-%s-%s", shortHash(tc.ChainID, e.ID), sanitizeIDPart(e.ID))
				tunnelID := strings.TrimSpace(e.TunnelID)
				if e.UseReverseTunnel && tunnelID == "" {
					tunnelID = fmt.Sprintf("tun-%s-%s", shortHash(tc.ChainID, e.ID), sanitizeIDPart(e.ID))
				}
				sticky := e.StickyIP || tc.ChainStickyIP
				stickyTTL := defaultInt(e.StickyTTLSec, defaultInt(tc.ChainStickyTTL, 300))

				compiled = append(compiled, CompiledHop{
					HopID:               e.ID,
					EdgeID:              e.ID,
					RuleID:              ruleID,
					HopIndex:            hopIdx,
					SourceNodeID:        srcNode.ID,
					TargetNodeID:        dstNode.ID,
					SourceServerID:      srcNode.ServerID,
					TargetServerID:      dstNode.ServerID,
					TargetHost:          targetHost,
					TargetPort:          targetPort,
					ListenPort:          e.ListenPort,
					PortEnd:             e.PortEnd,
					TargetPortEnd:       e.TargetPortEnd,
					Protocol:            e.Protocol,
					RealIPMode:          realIP,
					ProxyProtocol:       proxyProto,
					AcceptProxyProtocol: acceptPP,
					UOAEnabled:          uoa,
					StickyIP:            sticky,
					StickyTTLSec:        stickyTTL,
					TunnelID:            tunnelID,
					UseReverseTunnel:    e.UseReverseTunnel || tunnelID != "",
				})
			}
		}
		sort.Slice(compiled, func(i, j int) bool {
			if compiled[i].HopIndex != compiled[j].HopIndex {
				return compiled[i].HopIndex < compiled[j].HopIndex
			}
			return compiled[i].EdgeID < compiled[j].EdgeID
		})
		report.CompiledHops = compiled
	}

	return report
}

// CompileChainTopology validates and compiles a chain into DB rules, reverse tunnels,
// and ready-to-push per-server forward.sync / tunnel.sync payloads.
func CompileChainTopology(chain ChainRecord, tc TopologyContext, enc Encryptor) (
	report TopologyValidationReport,
	rules []RuleRecord,
	tunnels []TunnelRecord,
	forwardPayloads map[int64]AgentForwardSyncPayload,
	tunnelPayloads map[int64]AgentTunnelSyncPayload,
	err error,
) {
	tc.ChainID = chain.ID
	tc.ChainRealIPMode = chain.RealIPMode
	tc.ChainUOAEnabled = chain.UOAEnabled
	tc.ChainStickyIP = chain.StickyIP
	tc.ChainStickyTTL = chain.StickyTTLSec

	report = ValidateCanvasTopology(chain.Nodes, chain.Edges, tc)
	if !report.Valid {
		return report, nil, nil, nil, nil, ErrTopologyInvalid
	}

	edgeMap := make(map[string]CanvasEdge, len(chain.Edges))
	for _, e := range chain.Edges {
		edgeMap[e.ID] = e
	}
	nodeMap := make(map[string]CanvasNode, len(chain.Nodes))
	for _, n := range chain.Nodes {
		nodeMap[n.ID] = n
	}

	// Track allocated ports per server while assigning tunnel listen & local bind ports.
	extraPorts := make(map[int64][]OccupiedPortRange)
	rules = make([]RuleRecord, 0, len(report.CompiledHops))
	tunnels = make([]TunnelRecord, 0)
	forwardPayloads = make(map[int64]AgentForwardSyncPayload)
	tunnelPayloads = make(map[int64]AgentTunnelSyncPayload)

	nextTunnelPort := 19443
	nextBindPort := 21001

	pickPort := func(serverID int64, start int) int {
		for p := start; p <= 65535; p++ {
			taken := false
			for _, o := range tc.ExistingPorts[serverID] {
				if p >= o.Start && p <= o.End {
					taken = true
					break
				}
			}
			if !taken {
				for _, o := range extraPorts[serverID] {
					if p >= o.Start && p <= o.End {
						taken = true
						break
					}
				}
			}
			if !taken {
				extraPorts[serverID] = append(extraPorts[serverID], OccupiedPortRange{Start: p, End: p, Protocol: ProtoBoth, Source: "compiled"})
				return p
			}
		}
		return start
	}

	rawTokens := make(map[string]string) // tunnelID -> plaintext token for client payload only (never persisted)

	for _, hop := range report.CompiledHops {
		edge := edgeMap[hop.EdgeID]
		srcNode := nodeMap[hop.SourceNodeID]
		dstNode := nodeMap[hop.TargetNodeID]
		edgeEnabled := chain.Enabled
		if edge.Enabled != nil && !*edge.Enabled {
			edgeEnabled = false
		}

		ruleTargetHost := hop.TargetHost
		ruleTargetPort := hop.TargetPort
		ruleTargetPortEnd := hop.TargetPortEnd
		tunnelID := hop.TunnelID

		if hop.UseReverseTunnel {
			if tunnelID == "" {
				tunnelID = fmt.Sprintf("tun-%s-%s", shortHash(chain.ID, edge.ID), sanitizeIDPart(edge.ID))
			}
			tListenPort := edge.TunnelListenPort
			if tListenPort <= 0 {
				tListenPort = pickPort(srcNode.ServerID, nextTunnelPort)
				nextTunnelPort = tListenPort + 1
			}
			localBindPort := edge.TunnelLocalBindPort
			if localBindPort <= 0 {
				localBindPort = pickPort(srcNode.ServerID, nextBindPort)
				nextBindPort = localBindPort + 1
			}

			var tokenHash, tokenPrefix, tokenEnc, rawToken string
			if existing, ok := tc.ExistingTunnels[tunnelID]; ok && existing.TokenHash != "" && existing.TokenEnc != "" {
				tokenHash = existing.TokenHash
				tokenPrefix = existing.TokenPrefix
				tokenEnc = existing.TokenEnc
				if enc != nil {
					if dec, derr := enc.Decrypt(tokenEnc); derr == nil {
						rawToken = dec
					}
				}
			} else {
				rawToken, tokenHash, tokenPrefix, err = generateTunnelToken()
				if err != nil {
					return report, nil, nil, nil, nil, err
				}
				if enc != nil {
					tokenEnc, err = enc.Encrypt(rawToken)
					if err != nil {
						return report, nil, nil, nil, nil, fmt.Errorf("forward: encrypt tunnel token: %w", err)
					}
				} else {
					tokenEnc = ""
				}
			}
			rawTokens[tunnelID] = rawToken

			entryHost := resolveNodeHost(srcNode, tc.Servers)
			bindID := "bind-" + sanitizeIDPart(edge.ID)
			remoteTarget := fmt.Sprintf("127.0.0.1:%d", defaultInt(hop.TargetPort, 1080))
			if dstNode.Type == NodeLiteLanding && hop.TargetPort == 0 {
				remoteTarget = "127.0.0.1:1080"
			}
			bindRule := AgentTunnelBindRule{
				ID:           bindID,
				Protocol:     hop.Protocol,
				ListenAddr:   "127.0.0.1",
				ListenPort:   localBindPort,
				RemoteTarget: remoteTarget,
				UOAEnabled:   hop.UOAEnabled,
			}
			tun := TunnelRecord{
				ID:               tunnelID,
				ChainID:          chain.ID,
				Name:             fmt.Sprintf("%s -> %s", defaultStr(srcNode.Label, srcNode.ID), defaultStr(dstNode.Label, dstNode.ID)),
				EntryServerID:    srcNode.ServerID,
				LandingServerID:  dstNode.ServerID,
				EntryHost:        entryHost,
				ListenAddr:       "0.0.0.0",
				ListenPort:       tListenPort,
				TokenHash:        tokenHash,
				TokenPrefix:      tokenPrefix,
				TokenEnc:         tokenEnc,
				EnableSocks5Exit: dstNode.Type == NodeLiteLanding || (tc.Servers[dstNode.ServerID].Role == RoleLiteLanding),
				LocalSocks5Addr:  "127.0.0.1:1080",
				AllowedTargets:   []string{"*"},
				BindForwards:     []AgentTunnelBindRule{bindRule},
				Status:           "pending",
				Enabled:          edgeEnabled,
			}
			tunnels = append(tunnels, tun)

			// Route entry forward.sync rule into local tunnel listener on entry server.
			ruleTargetHost = "127.0.0.1"
			ruleTargetPort = localBindPort
			ruleTargetPortEnd = 0
			hop.TunnelID = tunnelID

			// Populate tunnel.sync payloads for both entry (server) and landing (client).
			srvPayload := tunnelPayloads[tun.EntryServerID]
			srvPayload.Version = chain.ConfigVersion
			srvPayload.Servers = append(srvPayload.Servers, AgentTunnelServer{
				TunnelID:     tun.ID,
				ListenAddr:   fmt.Sprintf("%s:%d", tun.ListenAddr, tun.ListenPort),
				TokenHash:    tun.TokenHash,
				BindForwards: tun.BindForwards,
				Enabled:      tun.Enabled,
			})
			tunnelPayloads[tun.EntryServerID] = srvPayload

			if tun.LandingServerID > 0 {
				cliPayload := tunnelPayloads[tun.LandingServerID]
				cliPayload.Version = chain.ConfigVersion
				cliPayload.Clients = append(cliPayload.Clients, AgentTunnelClient{
					TunnelID:         tun.ID,
					EntryAddr:        fmt.Sprintf("%s:%d", tun.EntryHost, tun.ListenPort),
					Token:            rawTokens[tun.ID],
					EnableSocks5Exit: tun.EnableSocks5Exit,
					LocalSocks5Addr:  tun.LocalSocks5Addr,
					AllowedTargets:   tun.AllowedTargets,
					Enabled:          tun.Enabled,
				})
				tunnelPayloads[tun.LandingServerID] = cliPayload
			}
		}

		rule := RuleRecord{
			ID:                  hop.RuleID,
			ChainID:             chain.ID,
			HopIndex:            hop.HopIndex,
			ServerID:            hop.SourceServerID,
			ListenAddr:          defaultStr(edge.ListenAddr, "0.0.0.0"),
			ListenPort:          hop.ListenPort,
			PortEnd:             hop.PortEnd,
			TargetHost:          ruleTargetHost,
			Targets:             []string{ruleTargetHost},
			TargetPort:          ruleTargetPort,
			TargetPortEnd:       ruleTargetPortEnd,
			Protocol:            hop.Protocol,
			SpeedLimitBps:       edge.SpeedLimitBps,
			MaxConns:            edge.MaxConns,
			ProxyProtocol:       hop.ProxyProtocol,
			AcceptProxyProtocol: hop.AcceptProxyProtocol,
			RealIPMode:          hop.RealIPMode,
			UOAEnabled:          hop.UOAEnabled,
			StickyIP:            hop.StickyIP,
			StickyTTLSec:        hop.StickyTTLSec,
			TunnelID:            tunnelID,
			Enabled:             edgeEnabled,
			Remark:              fmt.Sprintf("%s [%s]", chain.Name, edge.ID),
		}
		rules = append(rules, rule)

		fp := forwardPayloads[rule.ServerID]
		fp.Version = chain.ConfigVersion
		fp.PreferredEngine = defaultStr(chain.EnginePreference, EngineAuto)
		fp.Rules = append(fp.Rules, ruleToAgentRule(rule))
		forwardPayloads[rule.ServerID] = fp
	}

	return report, rules, tunnels, forwardPayloads, tunnelPayloads, nil
}

// BuildClassicTopology converts a classic 3-segment form spec into canonical CanvasNode & CanvasEdge slices.
func BuildClassicTopology(spec ClassicForwardSpec, servers map[int64]ServerMeta, inbounds map[int64]InboundMeta) ([]CanvasNode, []CanvasEdge, error) {
	if spec.EntryServerID <= 0 {
		return nil, nil, fmt.Errorf("%w: entry_server_id is required", ErrInvalidInput)
	}
	if spec.ListenPort < 1 || spec.ListenPort > 65535 {
		return nil, nil, fmt.Errorf("%w: listen_port must be 1..65535", ErrInvalidInput)
	}
	proto := strings.ToLower(strings.TrimSpace(defaultStr(spec.Protocol, ProtoBoth)))
	if !isValidProtocol(proto) {
		return nil, nil, fmt.Errorf("%w: invalid protocol %q", ErrInvalidInput, proto)
	}

	nodes := make([]CanvasNode, 0, len(spec.RelayServerIDs)+2)
	entrySrv := servers[spec.EntryServerID]
	entryNode := CanvasNode{
		ID:       fmt.Sprintf("entry-%d", spec.EntryServerID),
		Type:     NodeEntryServer,
		Label:    defaultStr(entrySrv.Name, fmt.Sprintf("入口 #%d", spec.EntryServerID)),
		ServerID: spec.EntryServerID,
		X:        80,
		Y:        160,
	}
	nodes = append(nodes, entryNode)

	prevNode := entryNode
	for i, relayID := range spec.RelayServerIDs {
		if relayID <= 0 {
			continue
		}
		srv := servers[relayID]
		n := CanvasNode{
			ID:       fmt.Sprintf("relay-%d-%d", i+1, relayID),
			Type:     NodeRelayServer,
			Label:    defaultStr(srv.Name, fmt.Sprintf("中转 #%d", relayID)),
			ServerID: relayID,
			X:        float64(340 + i*260),
			Y:        160,
		}
		nodes = append(nodes, n)
		prevNode = n
	}

	targetType := strings.ToLower(strings.TrimSpace(defaultStr(spec.TargetType, NodeExternalTarget)))
	var targetNode CanvasNode
	lastX := float64(340 + len(spec.RelayServerIDs)*260)
	switch targetType {
	case NodeLiteLanding:
		srv := servers[spec.TargetServerID]
		targetNode = CanvasNode{
			ID:         fmt.Sprintf("landing-%d", spec.TargetServerID),
			Type:       NodeLiteLanding,
			Label:      defaultStr(srv.Name, fmt.Sprintf("精简落地 #%d", spec.TargetServerID)),
			ServerID:   spec.TargetServerID,
			TargetPort: defaultInt(spec.TargetPort, 1080),
			X:          lastX,
			Y:          160,
		}
	case NodeXrayInbound:
		inb := inbounds[spec.TargetInboundID]
		sid := spec.TargetServerID
		if sid == 0 {
			sid = inb.ServerID
		}
		targetNode = CanvasNode{
			ID:         fmt.Sprintf("inbound-%d", spec.TargetInboundID),
			Type:       NodeXrayInbound,
			Label:      defaultStr(inb.Remark, defaultStr(inb.Tag, fmt.Sprintf("Xray #%d", spec.TargetInboundID))),
			ServerID:   sid,
			InboundID:  spec.TargetInboundID,
			TargetPort: defaultInt(spec.TargetPort, inb.Port),
			X:          lastX,
			Y:          160,
		}
	case NodeExternalTarget:
		targetNode = CanvasNode{
			ID:         "target-ext",
			Type:       NodeExternalTarget,
			Label:      fmt.Sprintf("%s:%d", spec.TargetHost, spec.TargetPort),
			TargetHost: strings.TrimSpace(spec.TargetHost),
			TargetPort: spec.TargetPort,
			X:          lastX,
			Y:          160,
		}
	default:
		return nil, nil, fmt.Errorf("%w: invalid target_type %q", ErrInvalidInput, targetType)
	}
	nodes = append(nodes, targetNode)

	edges := make([]CanvasEdge, 0, len(nodes)-1)
	span := 0
	if spec.PortEnd > spec.ListenPort {
		span = spec.PortEnd - spec.ListenPort
	}
	for i := 0; i < len(nodes)-1; i++ {
		src := nodes[i]
		dst := nodes[i+1]
		isLast := i == len(nodes)-2
		lPort := spec.ListenPort
		lEnd := spec.PortEnd
		tPort := spec.ListenPort
		tEnd := spec.PortEnd
		if isLast {
			tPort = defaultInt(spec.TargetPort, targetNode.TargetPort)
			if spec.TargetPortEnd > 0 {
				tEnd = spec.TargetPortEnd
			} else if span > 0 {
				tEnd = tPort + span
			} else {
				tEnd = 0
			}
		}
		useTunnel := isLast && (spec.UseReverseTunnel || dst.Type == NodeLiteLanding)
		edges = append(edges, CanvasEdge{
			ID:               fmt.Sprintf("hop-%d", i+1),
			Source:           src.ID,
			Target:           dst.ID,
			Protocol:         proto,
			ListenPort:       lPort,
			PortEnd:          lEnd,
			TargetPort:       tPort,
			TargetPortEnd:    tEnd,
			UseReverseTunnel: useTunnel,
			SpeedLimitBps:    spec.SpeedLimitBps,
			MaxConns:         spec.MaxConns,
		})
	}
	_ = prevNode
	return nodes, edges, nil
}

func ruleToAgentRule(r RuleRecord) AgentForwardRule {
	targets := r.Targets
	if len(targets) == 0 && r.TargetHost != "" {
		targets = []string{r.TargetHost}
	}
	return AgentForwardRule{
		ID:                  r.ID,
		ChainID:             r.ChainID,
		HopIndex:            r.HopIndex,
		UserPackageID:       r.UserPackageID,
		Protocol:            defaultStr(r.Protocol, ProtoBoth),
		ListenAddr:          defaultStr(r.ListenAddr, "0.0.0.0"),
		ListenPort:          r.ListenPort,
		PortEnd:             r.PortEnd,
		TargetHost:          r.TargetHost,
		Targets:             targets,
		TargetPort:          r.TargetPort,
		TargetPortEnd:       r.TargetPortEnd,
		SpeedLimitBps:       r.SpeedLimitBps,
		MaxConns:            r.MaxConns,
		ProxyProtocol:       r.ProxyProtocol,
		AcceptProxyProtocol: r.AcceptProxyProtocol,
		RealIPMode:          defaultStr(r.RealIPMode, RealIPNone),
		UOAEnabled:          r.UOAEnabled,
		StickyIP:            r.StickyIP,
		StickyTTLSec:        r.StickyTTLSec,
		TunnelID:            r.TunnelID,
		Enabled:             r.Enabled,
		Revision:            maxInt64(r.Revision, 1),
	}
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func generateTunnelToken() (raw, hash, prefix string, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", err
	}
	raw = hex.EncodeToString(buf)
	sum := sha256.Sum256([]byte(raw))
	hash = hex.EncodeToString(sum[:])
	prefix = raw[:8]
	return raw, hash, prefix, nil
}

func isValidNodeType(t string) bool {
	switch t {
	case NodeEntryServer, NodeRelayServer, NodeLiteLanding, NodeXrayInbound, NodeExternalTarget:
		return true
	default:
		return false
	}
}

func isTerminalNodeType(t string) bool {
	switch t {
	case NodeLiteLanding, NodeXrayInbound, NodeExternalTarget:
		return true
	default:
		return false
	}
}

func isValidProtocol(p string) bool {
	switch p {
	case ProtoTCP, ProtoUDP, ProtoBoth:
		return true
	default:
		return false
	}
}

func normalizeRealIPMode(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "":
		return ""
	case RealIPNone:
		return RealIPNone
	case RealIPProxyV1:
		return RealIPProxyV1
	case RealIPProxyV2:
		return RealIPProxyV2
	case RealIPTOA:
		return RealIPTOA
	default:
		return ""
	}
}

func protocolsOverlap(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(defaultStr(a, ProtoBoth)))
	b = strings.ToLower(strings.TrimSpace(defaultStr(b, ProtoBoth)))
	if a == ProtoBoth || b == ProtoBoth {
		return true
	}
	return a == b
}

func rangesOverlap(aStart, aEnd, bStart, bEnd int) bool {
	if aEnd < aStart {
		aEnd = aStart
	}
	if bEnd < bStart {
		bEnd = bStart
	}
	return aStart <= bEnd && bStart <= aEnd
}

func inferTargetPort(n CanvasNode, inbounds map[int64]InboundMeta, fallback int) int {
	if n.TargetPort > 0 {
		return n.TargetPort
	}
	if n.Type == NodeXrayInbound {
		if inb, ok := inbounds[n.InboundID]; ok && inb.Port > 0 {
			return inb.Port
		}
	}
	if n.Type == NodeLiteLanding {
		return 1080
	}
	return fallback
}

func resolveNodeHost(n CanvasNode, servers map[int64]ServerMeta) string {
	if n.Type == NodeExternalTarget {
		return strings.TrimSpace(n.TargetHost)
	}
	if srv, ok := servers[n.ServerID]; ok && strings.TrimSpace(srv.Host) != "" {
		return strings.TrimSpace(srv.Host)
	}
	return strings.TrimSpace(n.TargetHost)
}

func sortedNodeIDs(m map[string]CanvasNode) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func shortHash(a, b string) string {
	sum := sha256.Sum256([]byte(a + ":" + b))
	return hex.EncodeToString(sum[:])[:6]
}

func sanitizeIDPart(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < 24; i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "x"
	}
	return b.String()
}

func maxInt(a, b int) int {
	if a >= b {
		return a
	}
	return b
}
