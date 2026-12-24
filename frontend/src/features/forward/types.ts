export type ForwardMode = 'classic' | 'canvas'
export type ForwardEngine = 'auto' | 'nftables' | 'iptables' | 'relay'
export type RealIPMode = 'none' | 'proxy_v1' | 'proxy_v2' | 'toa'
export type ForwardProtocol = 'tcp' | 'udp' | 'both'
export type CanvasNodeType =
  | 'entry_server'
  | 'relay_server'
  | 'lite_landing'
  | 'xray_inbound'
  | 'external_target'

export interface ServerMeta {
  id: number
  name: string
  host: string
  role: 'full' | 'monitor_only' | 'lite_landing'
  status: string
  region: string
}

export interface InboundMeta {
  id: number
  server_id: number
  tag: string
  remark: string
  protocol: string
  listen: string
  port: number
  port_range: string
  enabled: boolean
}

export interface ChainResourcesResponse {
  servers: ServerMeta[]
  inbounds: InboundMeta[]
}

export interface CanvasNode {
  id: string
  type: CanvasNodeType
  label?: string
  server_id?: number
  inbound_id?: number
  target_host?: string
  target_port?: number
  x: number
  y: number
}

export interface CanvasEdge {
  id: string
  source: string
  target: string
  protocol: ForwardProtocol
  listen_addr?: string
  listen_port: number
  port_end?: number
  target_port?: number
  target_port_end?: number
  use_reverse_tunnel?: boolean
  tunnel_id?: string
  tunnel_listen_port?: number
  tunnel_local_bind_port?: number
  real_ip_mode?: RealIPMode | ''
  proxy_protocol?: string
  accept_proxy_protocol?: boolean
  uoa_enabled?: boolean
  sticky_ip?: boolean
  sticky_ttl_sec?: number
  speed_limit_bps?: number
  max_conns?: number
  enabled?: boolean
}

export interface CompiledHop {
  hop_id: string
  edge_id: string
  rule_id: string
  hop_index: number
  source_node_id: string
  target_node_id: string
  source_server_id: number
  target_server_id?: number
  target_host: string
  target_port: number
  listen_port: number
  port_end?: number
  target_port_end?: number
  protocol: ForwardProtocol
  real_ip_mode: RealIPMode
  proxy_protocol?: string
  accept_proxy_protocol: boolean
  uoa_enabled: boolean
  sticky_ip: boolean
  sticky_ttl_sec: number
  tunnel_id?: string
  use_reverse_tunnel?: boolean
}

export interface TopologyIssue {
  severity: 'error' | 'warning' | 'info'
  code: string
  message: string
  node_ids?: string[]
  edge_ids?: string[]
  server_id?: number
}

export interface TopologyValidationReport {
  valid: boolean
  errors: TopologyIssue[]
  warnings: TopologyIssue[]
  infos: TopologyIssue[]
  cycle_path?: string[]
  compiled_hops?: CompiledHop[]
}

export interface ChainRecord {
  id: string
  name: string
  mode: ForwardMode
  description: string
  nodes: CanvasNode[]
  edges: CanvasEdge[]
  compiled_hops: CompiledHop[]
  entry_domain: string
  dns_provider: 'manual' | 'cloudflare' | 'webhook'
  dns_configured: boolean
  dns_record_id?: string
  dns_last_verified_at?: string
  engine_preference: ForwardEngine
  real_ip_mode: RealIPMode
  uoa_enabled: boolean
  sticky_ip: boolean
  sticky_ttl_sec: number
  allow_user_self_forward: boolean
  enabled: boolean
  status: string
  active_engines?: Record<string, string>
  last_sync_error?: string
  last_synced_at?: string
  config_version: number
  created_at: string
  updated_at: string
}

export interface RuleRecord {
  id: string
  chain_id: string
  chain_name?: string
  hop_index: number
  server_id: number
  server_name?: string
  server_host?: string
  owner_username: string
  user_package_id: number
  listen_addr: string
  listen_port: number
  port_end: number
  target_host: string
  targets: string[]
  target_port: number
  target_port_end: number
  protocol: ForwardProtocol
  speed_limit_bps: number
  max_conns: number
  proxy_protocol: string
  accept_proxy_protocol: boolean
  real_ip_mode: RealIPMode
  uoa_enabled: boolean
  sticky_ip: boolean
  sticky_ttl_sec: number
  tunnel_id: string
  traffic_up: number
  traffic_down: number
  billed_bytes: number
  active_conns: number
  enabled: boolean
  status_reason?: string
  remark: string
  created_at: string
  updated_at: string
}

export interface TunnelRecord {
  id: string
  chain_id: string
  name: string
  entry_server_id: number
  landing_server_id: number
  entry_host: string
  listen_addr: string
  listen_port: number
  token_prefix: string
  enable_socks5_exit: boolean
  local_socks5_addr: string
  status: string
  enabled: boolean
  last_sync_error?: string
}

export interface ClassicForwardSpec {
  entry_server_id: number
  relay_server_ids?: number[]
  target_type: 'lite_landing' | 'xray_inbound' | 'external_target'
  target_server_id?: number
  target_inbound_id?: number
  target_host?: string
  target_port?: number
  target_port_end?: number
  listen_port: number
  port_end?: number
  protocol: ForwardProtocol
  use_reverse_tunnel?: boolean
  speed_limit_bps?: number
  max_conns?: number
}

export interface ChainUpsertRequest {
  name: string
  mode: ForwardMode
  description?: string
  classic?: ClassicForwardSpec
  nodes?: CanvasNode[]
  edges?: CanvasEdge[]
  entry_domain?: string
  engine_preference?: ForwardEngine
  real_ip_mode?: RealIPMode
  uoa_enabled?: boolean
  sticky_ip?: boolean
  sticky_ttl_sec?: number
  allow_user_self_forward?: boolean
  enabled?: boolean
  auto_sync?: boolean
}

export interface DNSBindRequest {
  entry_domain: string
  dns_provider: 'manual' | 'cloudflare' | 'webhook'
  api_token?: string
  zone_id?: string
  record_type?: 'A' | 'AAAA'
  record_value?: string
  proxied?: boolean
  webhook_url?: string
  webhook_secret?: string
}

export interface DNSVerifyResult {
  domain: string
  matched: boolean
  expected_host?: string
  resolved_ips: string[]
  cname?: string
  error?: string
  verified_at: string
}

export interface HopProbeResult {
  hop_id: string
  host: string
  port: number
  ok: boolean
  min_ms: number
  avg_ms: number
  p50_ms: number
  p95_ms: number
  jitter_ms: number
  loss_pct: number
  error?: string
}

export interface ChainProbeReport {
  chain_id: string
  results: HopProbeResult[]
  tested_at: string
}

export interface ChainIperf3HopResult {
  hop_id: string
  source_server_id: number
  target_server_id: number
  target_host: string
  ok: boolean
  engine: string
  mbps_up: number
  mbps_down: number
  bytes: number
  retransmits: number
  rtt_ms: number
  error?: string
}

export interface ChainIperf3Report {
  chain_id: string
  results: ChainIperf3HopResult[]
  tested_at: string
}

export interface LinkTestRecord {
  id: number
  chain_id: string
  test_type: 'probe' | 'iperf3'
  hop_id: string
  source_server_id: number
  target_server_id: number
  target_host: string
  target_port: number
  protocol: string
  ok: boolean
  min_ms: number
  avg_ms: number
  p50_ms: number
  p95_ms: number
  jitter_ms: number
  loss_pct: number
  mbps_up: number
  mbps_down: number
  bytes_transferred: number
  retransmits: number
  rtt_ms: number
  engine: string
  error_msg?: string
  created_at: string
}

export interface UserForwardPackageQuota {
  user_package_id: number
  package_id: number
  package_name: string
  label: string
  status: string
  allow_self_forward: boolean
  max_forward_rules: number
  used_forward_rules: number
  forward_multiplier: number
  speed_limit_mbps: number
  traffic_limit_bytes: number
  traffic_billed: number
  expires_at?: string
}

export interface AuthorizedEntryChain {
  id: string
  name: string
  entry_domain?: string
  entry_host: string
  entry_server_id: number
  real_ip_mode: RealIPMode
  uoa_enabled: boolean
  sticky_ip: boolean
}

export interface UserQuotaResponse {
  packages: UserForwardPackageQuota[]
  authorized_chains: AuthorizedEntryChain[]
}

export interface UserRuleUpsertRequest {
  chain_id: string
  user_package_id: number
  listen_port?: number
  port_end?: number
  target_host: string
  target_port: number
  target_port_end?: number
  protocol: ForwardProtocol
  enabled?: boolean
  remark?: string
}
