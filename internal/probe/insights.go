package probe

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

var cstLocation = time.FixedZone("CST", 8*3600)

// ComputeInsights aggregates all 7 PRO insights plus the multi-hop topology latency graph.
func (s *Service) ComputeInsights(ctx context.Context) (InsightsResponse, error) {
	now := s.now()
	servers, err := s.listTelemetry(ctx)
	if err != nil {
		return InsightsResponse{}, err
	}
	samples, err := s.store.ListServerSamples(ctx, 0, now.Add(-7*24*time.Hour), 5000)
	if err != nil {
		return InsightsResponse{}, err
	}
	pings7d, err := s.store.ListCNPings(ctx, 0, now.Add(-7*24*time.Hour), 10000)
	if err != nil {
		return InsightsResponse{}, err
	}
	latestPings, err := s.store.ListLatestCNPings(ctx)
	if err != nil {
		return InsightsResponse{}, err
	}
	routes, err := s.store.ListReturnRoutes(ctx, 0)
	if err != nil {
		return InsightsResponse{}, err
	}
	unlocks, err := s.store.ListMediaUnlocks(ctx, 0)
	if err != nil {
		return InsightsResponse{}, err
	}

	var topo TopologyGraph
	if s.topology != nil {
		if g, terr := s.topology.GetTopology(ctx); terr == nil {
			topo = g
		}
	}
	if len(topo.Nodes) == 0 {
		topo = buildFallbackTopology(servers, latestPings)
	} else {
		enrichTopologyHealth(&topo)
	}

	return InsightsResponse{
		GeneratedAt:           now,
		QuotaBurn:             computeQuotaBurn(servers, samples, now),
		CarrierQuality:        computeCarrierQuality(servers, latestPings),
		PeakCongestion:        computePeakCongestion(servers, pings7d),
		ReturnRouteMatrix:     computeReturnRouteMatrix(servers, routes),
		UnlockInsights:        computeUnlockInsights(servers, unlocks),
		TrafficReconciliation: computeReconciliation(servers),
		Topology:              topo,
	}, nil
}

// 1. Quota burn rate & exhaustion forecast using linear regression slope on recent usage samples.
func computeQuotaBurn(servers []ServerTelemetry, samples []ServerSampleRecord, now time.Time) []QuotaBurnInsight {
	byServer := make(map[int64][]ServerSampleRecord)
	for _, sm := range samples {
		byServer[sm.ServerID] = append(byServer[sm.ServerID], sm)
	}

	out := make([]QuotaBurnInsight, 0, len(servers))
	for _, srv := range servers {
		used := maxInt64(0, srv.TrafficUsedUp+srv.TrafficUsedDown)
		limit := maxInt64(0, srv.TrafficLimitBytes)
		usagePct := 0.0
		if limit > 0 {
			usagePct = round2(float64(used) * 100 / float64(limit))
		}
		insight := QuotaBurnInsight{
			ServerID:      srv.ServerID,
			ServerName:    srv.Name,
			Region:        normalizeRegionCode(srv.Region),
			UsedBytes:     used,
			LimitBytes:    limit,
			UsagePct:      usagePct,
			DaysRemaining: -1,
			RiskLevel:     "unlimited",
		}

		if limit <= 0 {
			out = append(out, insight)
			continue
		}
		if used >= limit {
			insight.DaysRemaining = 0
			insight.RiskLevel = "exhausted"
			insight.EstimatedExhaust = now.UTC().Format(time.RFC3339)
			out = append(out, insight)
			continue
		}

		// Prefer 24h+ samples, fall back to full 7d sample window.
		sList := byServer[srv.ServerID]
		burnPerDay, windowHrs := estimateBurnRatePerDay(sList)
		insight.BurnBytesPerDay = round2(burnPerDay)
		insight.SampleWindowHrs = round2(windowHrs)

		if burnPerDay > 0 {
			remainingBytes := float64(limit - used)
			days := remainingBytes / burnPerDay
			insight.DaysRemaining = round2(days)
			exhaustAt := now.UTC().Add(time.Duration(days * 24 * float64(time.Hour)))
			insight.EstimatedExhaust = exhaustAt.Format(time.RFC3339)
			switch {
			case days <= 2:
				insight.RiskLevel = "critical"
			case days <= 7:
				insight.RiskLevel = "warning"
			case days <= 14:
				insight.RiskLevel = "watch"
			default:
				insight.RiskLevel = "safe"
			}
		} else {
			if usagePct >= 90 {
				insight.RiskLevel = "critical"
			} else if usagePct >= 75 {
				insight.RiskLevel = "warning"
			} else {
				insight.RiskLevel = "safe"
			}
		}
		out = append(out, insight)
	}

	sort.Slice(out, func(i, j int) bool {
		return riskRank(out[i].RiskLevel) < riskRank(out[j].RiskLevel)
	})
	return out
}

func estimateBurnRatePerDay(samples []ServerSampleRecord) (burnPerDay, windowHrs float64) {
	if len(samples) < 2 {
		return 0, 0
	}
	// Handle counter resets by taking the longest monotonic suffix.
	startIdx := 0
	for i := len(samples) - 1; i > 0; i-- {
		if samples[i].UsedBytes < samples[i-1].UsedBytes {
			startIdx = i
			break
		}
	}
	seq := samples[startIdx:]
	if len(seq) < 2 {
		return 0, 0
	}
	t0 := seq[0].SampledAt
	elapsedSec := seq[len(seq)-1].SampledAt.Sub(t0).Seconds()
	if elapsedSec <= 0 {
		return 0, 0
	}
	windowHrs = elapsedSec / 3600.0

	// Ordinary least squares slope of used_bytes vs elapsed days.
	var sumX, sumY, sumXY, sumXX float64
	n := float64(len(seq))
	for _, pt := range seq {
		x := pt.SampledAt.Sub(t0).Seconds() / 86400.0
		y := float64(pt.UsedBytes)
		sumX += x
		sumY += y
		sumXY += x * y
		sumXX += x * x
	}
	denom := n*sumXX - sumX*sumX
	if denom <= 0 {
		return 0, windowHrs
	}
	slope := (n*sumXY - sumX*sumY) / denom
	if slope < 0 {
		// Fall back to endpoint delta when regression suffers rounding noise.
		delta := float64(seq[len(seq)-1].UsedBytes - seq[0].UsedBytes)
		if delta > 0 {
			slope = delta / (elapsedSec / 86400.0)
		} else {
			slope = 0
		}
	}
	return slope, windowHrs
}

func riskRank(level string) int {
	switch level {
	case "exhausted":
		return 0
	case "critical":
		return 1
	case "warning":
		return 2
	case "watch":
		return 3
	case "safe":
		return 4
	default:
		return 5
	}
}

// 2. Three-carrier (CT/CU/CM) composite quality scoring (0-100) & bottleneck identification.
func computeCarrierQuality(servers []ServerTelemetry, latestPings []CNPingRecord) CarrierQualityOverview {
	byServer := make(map[int64][]CNPingRecord)
	fleetBuckets := map[string][]float64{"CT": {}, "CU": {}, "CM": {}}
	for _, p := range latestPings {
		byServer[p.ServerID] = append(byServer[p.ServerID], p)
	}

	out := CarrierQualityOverview{
		FleetScores: make(map[string]float64),
		Servers:     make([]CarrierQualityScore, 0, len(servers)),
	}

	for _, srv := range servers {
		pings := byServer[srv.ServerID]
		carrierBuckets := map[string][]float64{"CT": {}, "CU": {}, "CM": {}}
		var sumP95, sumLoss, sumJitter float64
		worstProvScore := 101.0
		bottleneckProv := ""

		for _, p := range pings {
			sc := scorePing(p.AvgMs, p.P95Ms, p.JitterMs, p.LossPct)
			carrier := strings.ToUpper(p.Carrier)
			carrierBuckets[carrier] = append(carrierBuckets[carrier], sc)
			fleetBuckets[carrier] = append(fleetBuckets[carrier], sc)
			sumP95 += p.P95Ms
			sumLoss += p.LossPct
			sumJitter += p.JitterMs
			if sc < worstProvScore {
				worstProvScore = sc
				if p.Province != "" {
					bottleneckProv = fmt.Sprintf("%s-%s", p.Province, carrier)
				} else {
					bottleneckProv = carrier
				}
			}
		}

		cScores := make(map[string]float64)
		var overallSum float64
		var overallCnt int
		weakCarrier := ""
		weakScore := 101.0
		for _, c := range []string{"CT", "CU", "CM"} {
			vals := carrierBuckets[c]
			if len(vals) == 0 {
				continue
			}
			avg := mean(vals)
			cScores[c] = round2(avg)
			overallSum += avg
			overallCnt++
			if avg < weakScore {
				weakScore = avg
				weakCarrier = c
			}
		}

		entry := CarrierQualityScore{
			ServerID:           srv.ServerID,
			ServerName:         srv.Name,
			Region:             normalizeRegionCode(srv.Region),
			CarrierScores:      cScores,
			WeakestCarrier:     weakCarrier,
			BottleneckProvince: bottleneckProv,
		}
		if overallCnt > 0 {
			entry.OverallScore = round2(overallSum / float64(overallCnt))
		}
		if len(pings) > 0 {
			entry.AvgP95Ms = round2(sumP95 / float64(len(pings)))
			entry.AvgLossPct = round2(sumLoss / float64(len(pings)))
			entry.AvgJitterMs = round2(sumJitter / float64(len(pings)))
		}
		out.Servers = append(out.Servers, entry)
	}

	fleetWeakScore := 101.0
	for _, c := range []string{"CT", "CU", "CM"} {
		if len(fleetBuckets[c]) == 0 {
			continue
		}
		avg := round2(mean(fleetBuckets[c]))
		out.FleetScores[c] = avg
		if avg < fleetWeakScore {
			fleetWeakScore = avg
			out.WeakestCarrier = c
		}
	}
	return out
}

func scorePing(avgMs, p95Ms, jitterMs, lossPct float64) float64 {
	// Weighted penalty model yielding 0..100:
	// loss carries highest weight, followed by P95 tail latency, jitter, and baseline RTT.
	lossPenalty := math.Min(60, lossPct*6.0)
	p95Penalty := math.Min(25, math.Max(0, p95Ms-30)*0.08)
	jitterPenalty := math.Min(10, jitterMs*0.25)
	rttPenalty := math.Min(10, math.Max(0, avgMs-20)*0.04)
	score := 100.0 - lossPenalty - p95Penalty - jitterPenalty - rttPenalty
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

// 3. Evening peak congestion index: compares 20:00-23:59 CST (UTC+8) vs off-peak hours.
func computePeakCongestion(servers []ServerTelemetry, pings []CNPingRecord) []PeakCongestionInsight {
	type bucket struct {
		p95Sum  float64
		lossSum float64
		count   int
	}
	peak := make(map[int64]*bucket)
	off := make(map[int64]*bucket)

	for _, p := range pings {
		if p.CheckedAt.IsZero() {
			continue
		}
		hour := p.CheckedAt.In(cstLocation).Hour()
		var target map[int64]*bucket
		if hour >= 20 && hour <= 23 {
			target = peak
		} else {
			target = off
		}
		b := target[p.ServerID]
		if b == nil {
			b = &bucket{}
			target[p.ServerID] = b
		}
		b.p95Sum += p.P95Ms
		b.lossSum += p.LossPct
		b.count++
	}

	out := make([]PeakCongestionInsight, 0, len(servers))
	for _, srv := range servers {
		pb := peak[srv.ServerID]
		ob := off[srv.ServerID]
		item := PeakCongestionInsight{
			ServerID:   srv.ServerID,
			ServerName: srv.Name,
		}
		if pb == nil || pb.count == 0 || ob == nil || ob.count == 0 {
			item.InsufficientData = true
			item.Severity = "insufficient_data"
			if pb != nil && pb.count > 0 {
				item.PeakP95Ms = round2(pb.p95Sum / float64(pb.count))
				item.PeakLossPct = round2(pb.lossSum / float64(pb.count))
			}
			if ob != nil && ob.count > 0 {
				item.OffPeakP95Ms = round2(ob.p95Sum / float64(ob.count))
				item.OffPeakLossPct = round2(ob.lossSum / float64(ob.count))
			}
			out = append(out, item)
			continue
		}

		peakP95 := pb.p95Sum / float64(pb.count)
		offP95 := ob.p95Sum / float64(ob.count)
		peakLoss := pb.lossSum / float64(pb.count)
		offLoss := ob.lossSum / float64(ob.count)
		ratio := 1.0
		if offP95 > 0 {
			ratio = peakP95 / offP95
		}
		lossDelta := peakLoss - offLoss
		// Congestion index blends latency multiplier amplification and positive loss surge.
		index := math.Max(0, (ratio-1.0)*100) + math.Max(0, lossDelta*8.0)

		item.PeakP95Ms = round2(peakP95)
		item.OffPeakP95Ms = round2(offP95)
		item.PeakLossPct = round2(peakLoss)
		item.OffPeakLossPct = round2(offLoss)
		item.LatencyRatio = round2(ratio)
		item.LossDeltaPct = round2(lossDelta)
		item.CongestionIndex = round2(index)
		switch {
		case index >= 50 || ratio >= 1.6 || lossDelta >= 5:
			item.Severity = "severe"
		case index >= 20 || ratio >= 1.25 || lossDelta >= 2:
			item.Severity = "moderate"
		default:
			item.Severity = "normal"
		}
		out = append(out, item)
	}
	return out
}

// 4. Three-carrier return route grade matrix (premium vs optimized vs standard).
func computeReturnRouteMatrix(servers []ServerTelemetry, routes []ReturnRouteRecord) ReturnRouteMatrix {
	byServer := make(map[int64]map[string]ReturnRouteRecord)
	for _, r := range routes {
		m := byServer[r.ServerID]
		if m == nil {
			m = make(map[string]ReturnRouteRecord)
			byServer[r.ServerID] = m
		}
		m[strings.ToUpper(r.Carrier)] = r
	}

	matrix := ReturnRouteMatrix{
		TierCounts: map[string]int{"premium": 0, "optimized": 0, "standard": 0, "unknown": 0},
		CodeCounts: make(map[string]int),
		Rows:       make([]ReturnRouteMatrixRow, 0, len(servers)),
	}

	for _, srv := range servers {
		row := ReturnRouteMatrixRow{
			ServerID:   srv.ServerID,
			ServerName: srv.Name,
			Region:     normalizeRegionCode(srv.Region),
			Carriers:   make(map[string]ReturnRouteDetail),
		}
		sr := byServer[srv.ServerID]
		for _, c := range []string{"CT", "CU", "CM"} {
			rec, ok := sr[c]
			if !ok {
				row.Carriers[c] = ReturnRouteDetail{Tier: "unknown"}
				matrix.TierCounts["unknown"]++
				continue
			}
			code := strings.ToUpper(strings.TrimSpace(rec.RouteCode))
			tier := classifyRouteTier(code, rec.ASN)
			row.Carriers[c] = ReturnRouteDetail{
				RouteCode:  code,
				RouteLabel: rec.RouteLabel,
				ASN:        rec.ASN,
				Tier:       tier,
			}
			matrix.TierCounts[tier]++
			if code != "" {
				matrix.CodeCounts[code]++
			}
		}
		matrix.Rows = append(matrix.Rows, row)
	}
	return matrix
}

func classifyRouteTier(code, asn string) string {
	upperCode := strings.ToUpper(strings.TrimSpace(code))
	upperASN := strings.ToUpper(strings.TrimSpace(asn))
	switch upperCode {
	case "CN2_GIA", "AS9929", "9929", "CMIN2", "CU_9929", "CM_CMIN2":
		return "premium"
	case "CN2_GT", "AS4837", "4837", "CMI_OPT", "9929_OPT":
		return "optimized"
	case "AS4134", "AS4134_163", "163", "CMI", "CMNET", "CHINANET", "UNICOM_169":
		return "standard"
	}
	switch upperASN {
	case "AS4809", "AS9929", "AS58807":
		return "premium"
	case "AS4837":
		return "optimized"
	case "AS4134", "AS58453", "AS9808":
		return "standard"
	default:
		return "unknown"
	}
}

// 5. 24-item streaming & AI unlock coverage, region drift, and unlock drop detection.
func computeUnlockInsights(servers []ServerTelemetry, unlocks []MediaUnlockRecord) UnlockInsightBundle {
	totalItems := len(CanonicalUnlockItems)
	srvByID := make(map[int64]ServerTelemetry, len(servers))
	for _, srv := range servers {
		srvByID[srv.ServerID] = srv
	}
	byServer := make(map[int64][]MediaUnlockRecord)
	for _, u := range unlocks {
		byServer[u.ServerID] = append(byServer[u.ServerID], u)
	}

	catTotals := map[string]int{CategoryStreaming: 0, CategoryAI: 0, CategorySocialExchange: 0}
	for _, spec := range CanonicalUnlockItems {
		catTotals[spec.Category]++
	}
	catOK := map[string]int{CategoryStreaming: 0, CategoryAI: 0, CategorySocialExchange: 0}

	bundle := UnlockInsightBundle{
		TotalItems:       totalItems,
		CategoryCoverage: make(map[string]float64),
		Servers:          make([]ServerUnlockCoverage, 0, len(servers)),
		Drifts:           []UnlockDriftItem{},
	}

	var fleetUnlocked int
	for _, srv := range servers {
		declared := normalizeRegionCode(srv.Region)
		cov := ServerUnlockCoverage{
			ServerID:   srv.ServerID,
			ServerName: srv.Name,
			Region:     declared,
			Total:      totalItems,
		}
		for _, u := range byServer[srv.ServerID] {
			switch u.Status {
			case UnlockYes:
				cov.Unlocked++
				fleetUnlocked++
				catOK[u.Category]++
				switch u.Category {
				case CategoryStreaming:
					cov.StreamingOK++
				case CategoryAI:
					cov.AIOK++
				case CategorySocialExchange:
					cov.SocialOK++
				}
			case UnlockPartial:
				cov.Partial++
			}
			// Region drift: unlocked region differs from server declared ISO2 region.
			actual := normalizeRegionCode(u.Region)
			if u.Status == UnlockYes && len(declared) == 2 && len(actual) == 2 && actual != declared {
				bundle.Drifts = append(bundle.Drifts, UnlockDriftItem{
					ServerID:       srv.ServerID,
					ServerName:     srv.Name,
					DeclaredRegion: declared,
					ItemID:         u.ItemID,
					ItemName:       u.Name,
					Category:       u.Category,
					Status:         u.Status,
					PrevStatus:     u.PrevStatus,
					Region:         actual,
					PrevRegion:     u.PrevRegion,
					Kind:           "region_drift",
				})
			}
			// Unlock drop: previously unlocked item is now blocked or unavailable.
			if u.PrevStatus == UnlockYes && (u.Status == UnlockNo || u.Status == UnlockUnknown) {
				bundle.Drifts = append(bundle.Drifts, UnlockDriftItem{
					ServerID:       srv.ServerID,
					ServerName:     srv.Name,
					DeclaredRegion: declared,
					ItemID:         u.ItemID,
					ItemName:       u.Name,
					Category:       u.Category,
					Status:         u.Status,
					PrevStatus:     u.PrevStatus,
					Region:         actual,
					PrevRegion:     u.PrevRegion,
					Kind:           "unlock_drop",
				})
			}
		}
		if totalItems > 0 {
			cov.CoveragePct = round2(float64(cov.Unlocked) * 100 / float64(totalItems))
		}
		bundle.Servers = append(bundle.Servers, cov)
	}

	if len(servers) > 0 && totalItems > 0 {
		bundle.FleetCoveragePct = round2(float64(fleetUnlocked) * 100 / float64(len(servers)*totalItems))
		for cat, perSrv := range catTotals {
			denom := len(servers) * perSrv
			if denom > 0 {
				bundle.CategoryCoverage[cat] = round2(float64(catOK[cat]) * 100 / float64(denom))
			}
		}
	}
	return bundle
}

// 6. NIC vs Xray traffic reconciliation anomaly detection.
func computeReconciliation(servers []ServerTelemetry) []ReconciliationInsight {
	const minAnomalyBytes = int64(100 * 1024 * 1024) // 100 MiB floor to avoid tiny-counter noise
	out := make([]ReconciliationInsight, 0, len(servers))

	for _, srv := range servers {
		item := ReconciliationInsight{
			ServerID:          srv.ServerID,
			ServerName:        srv.Name,
			NICBytes:          srv.NICTotalBytes,
			XrayBytes:         srv.XrayTotalBytes,
			UnattributedBytes: srv.UnattributedBytes,
			Severity:          "unavailable",
		}
		if item.XrayBytes == 0 && (srv.TrafficUsedUp+srv.TrafficUsedDown) > 0 {
			item.XrayBytes = srv.TrafficUsedUp + srv.TrafficUsedDown
		}
		if item.UnattributedBytes == 0 && item.NICBytes > 0 {
			item.UnattributedBytes = item.NICBytes - item.XrayBytes
		}
		if item.NICBytes == 0 && item.UnattributedBytes == 0 {
			out = append(out, item)
			continue
		}
		denom := math.Max(float64(item.NICBytes), float64(item.XrayBytes))
		if denom > 0 {
			item.DiffRatioPct = round2(math.Abs(float64(item.UnattributedBytes)) * 100 / denom)
		}
		absDiff := item.UnattributedBytes
		if absDiff < 0 {
			absDiff = -absDiff
		}
		switch {
		case item.DiffRatioPct >= 25 && absDiff >= minAnomalyBytes:
			item.Anomaly = true
			item.Severity = "critical"
		case item.DiffRatioPct >= 10 && absDiff >= minAnomalyBytes:
			item.Anomaly = true
			item.Severity = "warning"
		default:
			item.Severity = "ok"
		}
		out = append(out, item)
	}
	return out
}

// 7. Multi-hop topology latency graph fallback & health coloring.
func buildFallbackTopology(servers []ServerTelemetry, latestPings []CNPingRecord) TopologyGraph {
	g := TopologyGraph{
		Nodes: make([]TopologyNode, 0, len(servers)),
		Edges: []TopologyEdge{},
	}
	bestRTT := make(map[int64]CNPingRecord)
	for _, p := range latestPings {
		cur, ok := bestRTT[p.ServerID]
		if !ok || p.AvgMs < cur.AvgMs {
			bestRTT[p.ServerID] = p
		}
	}
	for _, srv := range servers {
		reg, lat, lng := ResolveRegionCoords(srv.Region, srv.Lat, srv.Lng)
		memPct := 0.0
		if srv.MemTotal > 0 {
			memPct = clampPct(float64(srv.MemUsed) * 100 / float64(srv.MemTotal))
		}
		node := TopologyNode{
			ID:       fmt.Sprintf("srv-%d", srv.ServerID),
			ServerID: srv.ServerID,
			Label:    srv.Name,
			Region:   reg,
			Lat:      round2(lat),
			Lng:      round2(lng),
			Online:   srv.Online,
			CPUPct:   clampPct(srv.CPUPct),
			MemPct:   memPct,
		}
		node.Health = nodeHealth(node)
		g.Nodes = append(g.Nodes, node)
	}
	// If servers exist with ping data, synthesize China anchor ingress -> server edges.
	if len(latestPings) > 0 {
		g.Nodes = append(g.Nodes, TopologyNode{
			ID:     "anchor-cn",
			Label:  "CN 三网入口",
			Region: "CN",
			Lat:    31.23,
			Lng:    121.47,
			Online: true,
			Health: "healthy",
		})
		for _, srv := range servers {
			if p, ok := bestRTT[srv.ServerID]; ok {
				edge := TopologyEdge{
					ID:       fmt.Sprintf("cn-%d", srv.ServerID),
					SourceID: "anchor-cn",
					TargetID: fmt.Sprintf("srv-%d", srv.ServerID),
					RTTMs:    round2(p.AvgMs),
					LossPct:  round2(p.LossPct),
					LoadPct:  clampPct(srv.CPUPct),
				}
				edge.Health = edgeHealth(edge, srv.Online)
				g.Edges = append(g.Edges, edge)
			}
		}
	}
	return g
}

func enrichTopologyHealth(g *TopologyGraph) {
	onlineByID := make(map[string]bool, len(g.Nodes))
	for i := range g.Nodes {
		if g.Nodes[i].Health == "" {
			g.Nodes[i].Health = nodeHealth(g.Nodes[i])
		}
		onlineByID[g.Nodes[i].ID] = g.Nodes[i].Online
	}
	for i := range g.Edges {
		if g.Edges[i].Health == "" {
			dstOnline := true
			if o, ok := onlineByID[g.Edges[i].TargetID]; ok {
				dstOnline = o
			}
			g.Edges[i].Health = edgeHealth(g.Edges[i], dstOnline)
		}
	}
}

func nodeHealth(n TopologyNode) string {
	if !n.Online {
		return "offline"
	}
	if n.CPUPct >= 90 || n.MemPct >= 92 {
		return "critical"
	}
	if n.CPUPct >= 70 || n.MemPct >= 80 {
		return "degraded"
	}
	return "healthy"
}

func edgeHealth(e TopologyEdge, targetOnline bool) string {
	if !targetOnline {
		return "offline"
	}
	if e.LossPct >= 5 || e.RTTMs >= 260 {
		return "critical"
	}
	if e.LossPct >= 1.5 || e.RTTMs >= 160 || e.LoadPct >= 85 {
		return "degraded"
	}
	return "healthy"
}

func mean(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}
