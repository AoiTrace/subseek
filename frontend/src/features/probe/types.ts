export type UnlockCategory = 'streaming' | 'ai' | 'social_exchange'
export type UnlockStatus = 'yes' | 'no' | 'partial' | 'unknown'
export type SeriesWindow = '1h' | '6h' | '24h' | '7d'

export interface PublicProbeMode {
  enabled: boolean
  disguise_mode: boolean
  site_title: string
  title: string
  globe_enabled: boolean
  token_required: boolean
}

export interface PortalSettings {
  enabled: boolean
  disguise_mode: boolean
  require_token_for_api: boolean
  probe_token_prefix: string
  has_token: boolean
  site_title: string
  globe_enabled: boolean
  ping_alert_loss_pct: number
  ping_alert_p95_ms: number
  ping_alert_jitter_ms: number
  gfw_consensus_min_sources: number
  gfw_auto_announce: boolean
  schedule_enabled: boolean
  schedule_interval_sec: number
  updated_at: string
}

export interface PortalSettingsUpdate {
  enabled?: boolean
  disguise_mode?: boolean
  require_token_for_api?: boolean
  site_title?: string
  globe_enabled?: boolean
  ping_alert_loss_pct?: number
  ping_alert_p95_ms?: number
  ping_alert_jitter_ms?: number
  gfw_consensus_min_sources?: number
  gfw_auto_announce?: boolean
  schedule_enabled?: boolean
  schedule_interval_sec?: number
}

export interface UnlockSummary {
  total: number
  unlocked: number
  partial: number
  streaming_ok: number
  ai_ok: number
  regions?: string[]
}

export interface PublicProbeServer {
  id: number
  name: string
  region: string
  lat: number
  lng: number
  online: boolean
  status: string
  uptime_sec: number
  cpu_pct: number
  mem_pct: number
  mem_used_bytes: number
  mem_total_bytes: number
  disk_pct: number
  load1: number
  net_rx_bps: number
  net_tx_bps: number
  traffic_pct: number
  traffic_used_bytes: number
  traffic_limit_bytes: number
  return_badges: Record<string, string>
  unlock_summary: UnlockSummary
  updated_at: string
}

export interface ProbeSeriesPoint {
  timestamp: string
  cpu_pct: number
  mem_pct: number
  disk_pct: number
  load1: number
  net_rx_bps: number
  net_tx_bps: number
}

export interface ProbePingSeriesPoint {
  timestamp: string
  target_id: string
  province: string
  carrier: string
  min_ms: number
  avg_ms: number
  p50_ms: number
  p95_ms: number
  jitter_ms: number
  loss_pct: number
}

export interface ProbeSeriesResponse {
  server_id: number
  window: SeriesWindow
  telemetry: ProbeSeriesPoint[]
  pings: ProbePingSeriesPoint[]
}

export interface CNPingRecord {
  id: number
  server_id: number
  target_id: string
  province: string
  carrier: string
  min_ms: number
  avg_ms: number
  p50_ms: number
  p95_ms: number
  jitter_ms: number
  loss_pct: number
  checked_at: string
}

export interface ReturnRouteRecord {
  server_id: number
  carrier: string
  route_code: string
  route_label: string
  asn: string
  hops_summary: string[]
  checked_at: string
}

export interface UnlockItemSpec {
  id: string
  name: string
  category: UnlockCategory
}

export interface MediaUnlockRecord {
  server_id: number
  item_id: string
  name: string
  category: UnlockCategory
  status: UnlockStatus
  region: string
  prev_status: string
  prev_region: string
  latency_ms: number
  detail: string
  checked_at: string
}

export interface AlertRecord {
  id: number
  server_id: number
  server_name: string
  alert_type: 'ping_loss' | 'ping_p95' | 'ping_jitter' | string
  target_id: string
  province: string
  carrier: string
  metric_value: number
  threshold: number
  severity: 'warning' | 'critical' | string
  message: string
  acknowledged: boolean
  created_at: string
}

export interface GFWSourceObservation {
  reachable: boolean
  latency_ms: number
  error?: string
  checked_at: string
}

export interface GFWStateRecord {
  node_key: string
  server_id: number
  server_name: string
  state: 'normal' | 'blocked'
  blocked_sources: number
  reachable_sources: number
  total_sources: number
  consecutive_blocks: number
  consecutive_ok: number
  sources: Record<string, GFWSourceObservation>
  last_transition_at?: string
  last_announced_at?: string
  updated_at: string
}

export interface GFWEventRecord {
  id: number
  node_key: string
  server_id: number
  server_name: string
  previous_state: string
  new_state: string
  action: 'blocked' | 'recovered'
  blocked_sources: number
  reach_sources: number
  sources_summary: string
  detail: string
  announced: boolean
  occurred_at: string
}

export interface OverviewResponse {
  settings: PortalSettings
  scheduler_running: boolean
  ws_clients: number
  servers: PublicProbeServer[]
  latest_pings: CNPingRecord[]
  return_routes: ReturnRouteRecord[]
  media_unlocks: MediaUnlockRecord[]
  alerts: AlertRecord[]
  gfw_states: GFWStateRecord[]
  gfw_events: GFWEventRecord[]
  unlock_catalog: UnlockItemSpec[]
}

export interface QuotaBurnInsight {
  server_id: number
  server_name: string
  region: string
  used_bytes: number
  limit_bytes: number
  usage_pct: number
  burn_bytes_per_day: number
  days_remaining: number
  estimated_exhaust?: string
  risk_level: 'exhausted' | 'critical' | 'warning' | 'watch' | 'safe' | 'unlimited'
  sample_window_hours: number
}

export interface CarrierQualityScore {
  server_id: number
  server_name: string
  region: string
  overall_score: number
  carrier_scores: Record<string, number>
  weakest_carrier: string
  bottleneck_province: string
  avg_p95_ms: number
  avg_loss_pct: number
  avg_jitter_ms: number
}

export interface CarrierQualityOverview {
  fleet_scores: Record<string, number>
  weakest_carrier: string
  servers: CarrierQualityScore[]
}

export interface PeakCongestionInsight {
  server_id: number
  server_name: string
  peak_p95_ms: number
  off_peak_p95_ms: number
  peak_loss_pct: number
  off_peak_loss_pct: number
  latency_ratio: number
  loss_delta_pct: number
  congestion_index: number
  severity: 'normal' | 'moderate' | 'severe' | 'insufficient_data'
  insufficient_data: boolean
}

export interface ReturnRouteDetail {
  route_code: string
  route_label: string
  asn: string
  tier: 'premium' | 'optimized' | 'standard' | 'unknown'
}

export interface ReturnRouteMatrixRow {
  server_id: number
  server_name: string
  region: string
  carriers: Record<string, ReturnRouteDetail>
}

export interface ReturnRouteMatrix {
  tier_counts: Record<string, number>
  code_counts: Record<string, number>
  rows: ReturnRouteMatrixRow[]
}

export interface UnlockDriftItem {
  server_id: number
  server_name: string
  declared_region: string
  item_id: string
  item_name: string
  category: UnlockCategory
  status: UnlockStatus
  prev_status: string
  region: string
  prev_region: string
  kind: 'region_drift' | 'unlock_drop'
}

export interface ServerUnlockCoverage {
  server_id: number
  server_name: string
  region: string
  unlocked: number
  partial: number
  total: number
  coverage_pct: number
  streaming_ok: number
  ai_ok: number
  social_ok: number
}

export interface UnlockInsightBundle {
  total_items: number
  fleet_coverage_pct: number
  category_coverage_pct: Record<string, number>
  servers: ServerUnlockCoverage[]
  drifts: UnlockDriftItem[]
}

export interface ReconciliationInsight {
  server_id: number
  server_name: string
  nic_bytes: number
  xray_bytes: number
  unattributed_bytes: number
  diff_ratio_pct: number
  anomaly: boolean
  severity: 'ok' | 'warning' | 'critical' | 'unavailable'
}

export interface TopologyNode {
  id: string
  server_id: number
  label: string
  region: string
  lat: number
  lng: number
  online: boolean
  cpu_pct: number
  mem_pct: number
  health: 'healthy' | 'degraded' | 'critical' | 'offline'
}

export interface TopologyEdge {
  id: string
  chain_id?: string
  source_id: string
  target_id: string
  rtt_ms: number
  loss_pct: number
  load_pct: number
  bandwidth_mbps?: number
  health: 'healthy' | 'degraded' | 'critical' | 'offline'
}

export interface TopologyGraph {
  nodes: TopologyNode[]
  edges: TopologyEdge[]
}

export interface InsightsResponse {
  generated_at: string
  quota_burn: QuotaBurnInsight[]
  carrier_quality: CarrierQualityOverview
  peak_congestion: PeakCongestionInsight[]
  return_route_matrix: ReturnRouteMatrix
  unlock_insights: UnlockInsightBundle
  traffic_reconciliation: ReconciliationInsight[]
  topology: TopologyGraph
}

export interface NetcheckRunSummary {
  checked_servers: number
  failed_servers: number
  new_alerts: number
  gfw_events: number
  errors?: string[]
}

export interface RotateTokenResponse {
  token: string
  probe_token_prefix: string
  header: string
}

export function formatSpeed(bps: number): string {
  if (!Number.isFinite(bps) || bps <= 0) return '0 B/s'
  const units = ['B/s', 'KB/s', 'MB/s', 'GB/s']
  let v = bps
  let idx = 0
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return `${v.toFixed(v >= 100 ? 0 : 1)} ${units[idx]}`
}

export function formatByteSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  let v = bytes
  let idx = 0
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return `${v.toFixed(v >= 100 ? 0 : 1)} ${units[idx]}`
}

export function formatUptime(sec: number): string {
  if (!Number.isFinite(sec) || sec <= 0) return '0m'
  const d = Math.floor(sec / 86400)
  const h = Math.floor((sec % 86400) / 3600)
  const m = Math.floor((sec % 3600) / 60)
  if (d > 0) return `${d}d ${h}h`
  if (h > 0) return `${h}h ${m}m`
  return `${Math.max(1, m)}m`
}

export function formatTimeShort(iso?: string): string {
  if (!iso) return '-'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return d.toLocaleTimeString('zh-CN', { hour12: false, hour: '2-digit', minute: '2-digit' })
}
