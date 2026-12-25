export type ServerRole = 'full' | 'monitor_only' | 'lite_landing'
export type CommMode = 'ws' | 'http' | 'pull'
export type XrayMode = 'embedded' | 'external' | 'disabled'
export type ServerStatus = 'online' | 'offline' | 'upgrading' | 'error'

export type OpsOp =
  | 'xray.install'
  | 'xray.start'
  | 'xray.stop'
  | 'xray.restart'
  | 'xray.uninstall'
  | 'nginx.install'
  | 'nginx.reload'
  | 'agent.upgrade'
  | 'geodata.update'

export interface ServerGroupRecord {
  id: number
  name: string
  description: string
  sort_order: number
  created_at: string
  updated_at: string
}

export interface ServerRecord {
  id: number
  name: string
  host: string
  agent_domain: string
  backup_master_urls: string[]
  group_id: number | null
  role: ServerRole
  comm_mode: CommMode
  xray_mode: XrayMode
  token_prefix: string
  status: ServerStatus
  agent_version: string
  xray_version: string
  region: string
  traffic_source: string
  traffic_unit: number
  traffic_direction: string
  traffic_limit_bytes: number
  traffic_used_up: number
  traffic_used_down: number
  reset_cycle: string
  reset_day: number
  last_reset_at: string | null
  last_seen_at: string | null
  config_version: number
  capabilities_json: string
  metrics_json: string
  sort_order: number
  remark: string
  created_at: string
  updated_at: string
}

export interface ServerUpsertPayload {
  name: string
  host: string
  agent_domain: string
  backup_master_urls: string[]
  group_id: number | null
  role: ServerRole
  comm_mode: CommMode
  xray_mode: XrayMode
  region: string
  traffic_source: string
  traffic_unit: number
  traffic_direction: string
  traffic_limit_bytes: number
  reset_cycle: string
  reset_day: number
  sort_order: number
  remark: string
}

export interface ServerCreateResponse {
  server: ServerRecord
  agent_token: string
  hmac_secret: string
  install_script: string
}

export interface RotateTokenResponse {
  agent_token: string
  token_prefix: string
  hmac_secret: string
  install_script: string
}

export interface HeartbeatPayload {
  uptime_sec: number
  cpu_pct: number
  mem_used: number
  mem_total: number
  disk_used: number
  disk_total: number
  load1: number
  nic_rx_bytes: number
  nic_tx_bytes: number
  xray_running: boolean
  xray_mode: string
  config_version: number
  active_conns: number
  online_users: number
}

export interface OnlineUserSnapshot {
  email: string
  active_conns: number
  online_ips: string[]
  peak_up_bps: number
  peak_down_bps: number
  updated_at: number
}

export interface ServerSnapshot {
  server_id: number
  status?: string
  comm_mode?: string
  role?: string
  xray_mode?: string
  connected: boolean
  last_seen_at?: string
  metrics?: HeartbeatPayload
  online_users: Record<string, OnlineUserSnapshot>
}

export interface OpsStreamPayload {
  task_id: string
  seq: number
  stream: 'stdout' | 'stderr' | 'status' | string
  line: string
  progress: number
  done: boolean
  exit_code: number
  error?: string
}

export interface StartOpsResponse {
  task_id: string
  stream_url: string
}

export interface CombinationSpec {
  id: string
  protocol: string
  transport: string
  security: string
  display_name: string
  supports_flow?: boolean
  supports_split?: boolean
  self_steal_ok?: boolean
  required_alpn?: string[]
  notes?: string
}

export interface WizardField {
  key: string
  label: string
  type: 'string' | 'number' | 'bool' | 'select' | 'textarea' | 'string_array' | string
  required?: boolean
  default?: unknown
  options?: string[]
  description?: string
}

export interface ProtocolSchema {
  protocol: string
  label: string
  transports: string[]
  securities: string[]
  fields: WizardField[]
}

export interface ProtocolMatrixResponse {
  total_combinations: number
  combinations: CombinationSpec[]
  protocols: ProtocolSchema[]
}

export interface XHTTPDownloadSettings {
  address: string
  port: number
  network?: string
  security: 'none' | 'tls' | 'reality'
  path?: string
  host?: string
  mode?: string
  sni?: string
  alpn?: string[]
  fingerprint?: string
  public_key?: string
  short_id?: string
  spider_x?: string
}

export interface WireGuardPeerInput {
  public_key: string
  pre_shared_key?: string
  allowed_ips: string[]
  endpoint?: string
}

export interface BuildOptions {
  path?: string
  host?: string
  service_name?: string
  xhttp_mode?: string
  headers?: Record<string, string>
  download_settings?: XHTTPDownloadSettings
  server_name?: string
  server_names?: string[]
  cert_path?: string
  key_path?: string
  alpn?: string[]
  fingerprint?: string
  reality_dest?: string
  reality_private_key?: string
  reality_public_key?: string
  reality_short_ids?: string[]
  reality_xver?: number
  self_steal_domain?: string
  self_steal_dir_mode?: 'shm' | 'run'
  fallback_root?: string
  flow?: string
  method?: string
  network?: string
  padding_scheme?: string[]
  snell_version?: number
  obfs_mode?: string
  obfs_host?: string
  v6_mode?: string
  shadow_tls_password?: string
  shadow_tls_handshake?: string
  shadow_tls_strict?: boolean
  fallback_url?: string
  fallback_rewrite_host?: boolean
  fallback_x_forwarded?: boolean
  fallback_insecure?: boolean
  up_mbps?: number
  down_mbps?: number
  salamander_password?: string
  host_key?: string
  server_version?: string
  wg_secret_key?: string
  wg_public_key?: string
  wg_addresses?: string[]
  wg_mtu?: number
  wg_reserved?: number[]
  wg_peers?: WireGuardPeerInput[]
  no_kernel_tun?: boolean
  masque_addresses?: string[]
  masque_mtu?: number
  socks_auth?: string
  socks_udp?: boolean
}

export interface UserInput {
  email: string
  uuid?: string
  password?: string
  psk?: string
  username?: string
  flow?: string
  level?: number
  authorized_keys?: string[]
}

export interface BuildRequest {
  tag: string
  remark?: string
  public_host?: string
  listen?: string
  port: number
  port_range?: string
  protocol: string
  transport: string
  security: string
  users?: UserInput[]
  options?: BuildOptions
  enable_sniff?: boolean
}

export interface BuildResult {
  combination: CombinationSpec
  inbound: Record<string, unknown>
  inbound_json: string
  settings_json: string
  stream_json: string
  sniffing_json: string
  self_steal_domain?: string
  self_steal_sock_path?: string
  self_steal_nginx_config?: string
  generated_reality_public_key?: string
  generated_wg_public_key?: string
  share_uri?: string
  clash_meta?: Record<string, unknown>
  singbox_outbound?: Record<string, unknown>
  warnings?: string[]
}

export interface InboundRecord {
  id: number
  server_id: number
  tag: string
  remark: string
  protocol: string
  transport: string
  security: string
  listen: string
  port: number
  port_range: string
  settings_json: string
  stream_json: string
  sniffing_json: string
  self_steal_domain: string
  self_steal_sock: string
  landing_server_id: number | null
  landing_balancer_id: number | null
  traffic_multiplier: number
  rate_limit_mbps: number
  is_claimed: boolean
  enabled: boolean
  version: number
  created_at: string
  updated_at: string
}

export interface InboundCreatePayload {
  server_id: number
  build: BuildRequest
  landing_server_id?: number | null
  landing_balancer_id?: number | null
  traffic_multiplier?: number
  rate_limit_mbps?: number
  enabled?: boolean
  deploy_nginx?: boolean
}

export type NodeSyncErrorDetail =
  | string
  | {
      tag?: string
      exit_id?: number
      username?: string
      error: string
    }

export interface NodeSyncFields {
  node_sync_error?: string
  node_sync_errors?: NodeSyncErrorDetail[]
}

export interface DeleteMutationResponse extends NodeSyncFields {
  deleted: boolean
}

export interface ReconcileNodesResponse {
  ok: boolean
  reconciled: boolean
  node_sync_error?: string
}

export interface ClaimInboundsResponse extends NodeSyncFields {
  claimed: InboundRecord[]
  skipped?: Array<{ tag: string; reason: string }>
}

export interface BatchImportUserExitsResponse extends NodeSyncFields {
  imported: UserExitRecord[]
  skipped: string[]
}

export interface InboundMutationResponse extends NodeSyncFields {
  inbound: InboundRecord
  preview: BuildResult
  nginx_deploy_msg?: string
}

export interface LoadBalancerRecord {
  id: number
  tag: string
  name: string
  strategy: 'random' | 'roundRobin' | 'leastPing' | 'leastLoad'
  selector: string[]
  fallback_tag: string
  probe_url: string
  probe_interval: string
  enabled: boolean
  created_at: string
  updated_at: string
}

export interface CompiledXrayRouting {
  outbounds: Array<Record<string, unknown>>
  routing: Record<string, unknown>
  observatory?: Record<string, unknown>
  burstObservatory?: Record<string, unknown>
}

export interface RealityDomainRecord {
  id: number
  domain: string
  region_hint: string
  category: string
  last_latency_ms: number
  last_tls_ok: boolean
  last_checked_at: string | null
  checked_by_srv: number | null
  enabled: boolean
  created_at: string
}

export interface RealityProbeResult {
  domain: string
  latency_ms: number
  tls13: boolean
  h2: boolean
  alpn: string
  error?: string
}

export type ACMEProvider = 'letsencrypt' | 'zerossl'
export type ACMEKeyType = 'ec256' | 'ec384' | 'rsa2048' | 'rsa4096'
export type ACMEChallengeType = 'dns01' | 'standalone' | 'webroot'
export type ACMEStatus = 'pending' | 'issued' | 'renewing' | 'failed' | 'revoked'
export type DNSProviderName =
  | 'cloudflare'
  | 'aliyun'
  | 'tencent'
  | 'dnspod'
  | 'namesilo'
  | 'godaddy'

export interface DeployTarget {
  server_id: number
  target_type: 'nginx' | 'xray'
  domain?: string
  site_id?: string
  path_cert: string
  path_key: string
  nginx_config?: string
}

export interface CertificateRecord {
  id: number
  domain: string
  san_domains: string[]
  provider: ACMEProvider
  key_type: ACMEKeyType
  challenge_type: ACMEChallengeType
  dns_provider: string
  webroot_path: string
  issuer: string
  fingerprint_sha256: string
  not_before: string | null
  not_after: string | null
  auto_renew: boolean
  renew_before_days: number
  status: ACMEStatus
  last_error: string
  deploy_targets: DeployTarget[]
  created_at: string
  updated_at: string
}

export interface ACMECertPayload {
  domain: string
  san_domains: string[]
  provider: ACMEProvider
  key_type: ACMEKeyType
  challenge_type: ACMEChallengeType
  dns_provider: string
  dns_credentials?: Record<string, string>
  webroot_path: string
  auto_renew: boolean
  renew_before_days: number
  deploy_targets: DeployTarget[]
}

export interface FingerprintCheckTarget {
  cert_id: number
  address: string
  port: number
  sni: string
  repair: boolean
}

export interface FingerprintCheckResult {
  cert_id: number
  target: string
  stored_sha256: string
  observed_sha256: string
  matched: boolean
  repaired: boolean
  error?: string
}

export type ExitType =
  | 'socks5'
  | 'http'
  | 'wireguard'
  | 'ss'
  | 'vless'
  | 'server_landing'
  | 'balancer'

export interface UserExitRecord extends NodeSyncFields {
  id: number
  username: string
  user_package_id: number | null
  credential_email?: string
  name: string
  server_id: number | null
  exit_type: ExitType
  target_server_id: number | null
  target_balancer_id: number | null
  outbound_tag: string
  silent_bind: boolean
  enabled: boolean
  remark: string
  created_at: string
  updated_at: string
}

export interface UserExitUpsertPayload {
  username?: string
  user_package_id?: number | null
  name: string
  server_id?: number | null
  exit_type: ExitType
  target_config?: Record<string, unknown>
  target_server_id?: number | null
  target_balancer_id?: number | null
  outbound_tag?: string
  silent_bind?: boolean
  enabled?: boolean
  remark?: string
}

export interface ParsedUserExitTarget {
  host: string
  port: number
  username?: string
  password?: string
  method?: string
  uuid?: string
  raw_uri?: string
}

export interface ParsedUserExitLine {
  line_no: number
  raw: string
  matched_user: string
  confidence: 'explicit' | 'exact_remark' | 'prefix_remark' | 'unmatched' | string
  exit_type: ExitType
  target: ParsedUserExitTarget
  remark: string
  error?: string
}

export interface MigrationPreview {
  file_id?: string
  tables: Record<string, number>
  total_rows: number
  short_codes: number
  legacy_nodes: number
  warnings?: string[]
}

export interface MigrationResult {
  imported: Record<string, number>
  total: number
  warnings?: string[]
}

export interface ScannedUser {
  email: string
  uuid_hash?: string
  level: number
}

export interface ScannedInbound {
  tag: string
  protocol: string
  listen: string
  port: number
  transport: string
  security: string
  users?: ScannedUser[]
}

export interface ScanCandidate extends ScannedInbound {
  already_managed: boolean
  conflict_reason?: string
}

export type BillingDirection = 'down' | 'both'
export type ResetMode = 'none' | 'bind_day' | 'fixed_day'
export type IPExceedAction = 'reject' | 'kick_oldest'
export type PackageStatus = 'active' | 'expired' | 'exhausted' | 'disabled' | 'degraded'
export type RedeemPurpose = 'register' | 'renew' | 'bind_package'

export interface PackageRecord {
  id: number
  name: string
  description: string
  traffic_limit_bytes: number
  billing_direction: BillingDirection
  duration_days: number
  reset_mode: ResetMode
  reset_day: number
  speed_limit_mbps: number
  device_limit: number
  online_ip_limit: number
  ip_exceed_action: IPExceedAction
  fallback_package_id?: number | null
  allow_routed_exit: boolean
  max_routed_exits: number
  allow_self_forward: boolean
  max_forward_rules: number
  forward_multiplier: number
  client_templates?: Record<string, string>
  bind_all_nodes?: boolean
  bill_landing_nodes?: boolean
  natural_day_renew?: boolean
  allowed_forward_chains?: string[]
  enabled: boolean
  sort_order: number
  created_at: string
  updated_at: string
}

export interface PackageNodeSetting {
  id?: number
  package_id?: number
  inbound_id: number
  custom_name: string
  sort_order: number
  multiplier_override: number
  speed_override_mbps: number
  enabled: boolean
}

export interface InboundNodeInfo {
  setting_id: number
  package_id: number
  inbound_id: number
  server_id: number
  server_name: string
  server_host: string
  inbound_tag: string
  inbound_remark: string
  protocol: string
  transport: string
  security: string
  listen: string
  port: number
  port_range: string
  traffic_multiplier: number
  inbound_enabled: boolean
  custom_name: string
  sort_order: number
  multiplier_override: number
  speed_override_mbps: number
  setting_enabled: boolean
}

export interface UserPackageRecord {
  id: number
  username: string
  package_id: number
  package_name?: string
  label: string
  credential_email: string
  credential_uuid: string
  credential_secret: string
  status: PackageStatus
  traffic_limit_bytes: number
  effective_limit_bytes: number
  traffic_used_up: number
  traffic_used_down: number
  traffic_billed: number
  speed_override_mbps: number
  device_override: number
  online_ip_override: number
  sub_short_code: string
  started_at: string
  expires_at?: string | null
  cycle_reset_at?: string | null
  degraded_to_id?: number | null
  credentials_synced: boolean
  created_at: string
  updated_at: string
}

export interface SubscriptionNode {
  user_package_id: number
  package_id: number
  server_id: number
  server_name: string
  server_host: string
  inbound_id: number
  inbound_tag: string
  name: string
  sort_order: number
  protocol: string
  transport: string
  security: string
  port: number
  port_range?: string
  multiplier: number
  credential_email: string
  credential_uuid: string
  credential_secret: string
}

export interface SubscriptionBundle {
  user_package_id: number
  status: string
  notice?: string
  nodes: SubscriptionNode[]
}

export interface BindUserPackagePayload {
  username: string
  package_id: number
  label: string
  traffic_limit_bytes: number
  duration_days?: number
  expires_at?: string
  speed_override_mbps?: number
  device_override?: number
  online_ip_override?: number
  sub_short_code?: string
}

export interface UpdateUserPackagePayload {
  label?: string
  status?: PackageStatus
  traffic_limit_bytes?: number
  expires_at?: string
  clear_expires_at?: boolean
  speed_override_mbps?: number
  device_override?: number
  online_ip_override?: number
  sub_short_code?: string
}

export interface EnforceReport {
  checked_count: number
  reset_count: number
  expired_count: number
  exhausted_count: number
  degraded_count: number
}

export type RateLimitScope = 'global' | 'package' | 'user_package'
export type RateLimitMode = 'sustained' | 'burst'

export interface RateLimitRule {
  id: number
  scope: RateLimitScope
  scope_id: number
  mode: RateLimitMode
  threshold_mbps: number
  sustain_seconds: number
  window_seconds: number
  burst_count: number
  limit_mbps: number
  duration_seconds: number
  cooldown_seconds: number
  enabled: boolean
  created_at: string
  updated_at: string
}

export interface ActiveTempLimit {
  user_package_id: number
  package_id: number
  username: string
  credential_email: string
  rule_id: number
  trigger_mode: string
  observed_mbps: number
  limit_mbps: number
  duration_seconds: number
  cooldown_seconds: number
  started_at: string
  expires_at: string
  server_ids: number[]
}

export interface RateLimitAudit {
  id: number
  server_id?: number | null
  user_package_id?: number | null
  username: string
  credential_email: string
  rule_id?: number | null
  trigger_mode: string
  observed_mbps: number
  applied_limit_mbps: number
  duration_seconds: number
  action: 'applied' | 'expired' | 'released' | 'override' | string
  detail: string
  triggered_at: string
  expires_at?: string | null
}

export interface RedeemUseRecord {
  username: string
  used_at: string
  user_package_id?: number
}

export interface RedeemCodeRecord {
  id: number
  code: string
  purpose: RedeemPurpose
  package_id?: number | null
  duration_days: number
  traffic_bytes: number
  max_uses: number
  used_count: number
  batch_tag: string
  expires_at?: string | null
  created_by: string
  used_by: RedeemUseRecord[]
  enabled: boolean
  created_at: string
}

export interface GenerateRedeemCodesPayload {
  code?: string
  prefix?: string
  count: number
  purpose: RedeemPurpose
  package_id?: number | null
  duration_days: number
  traffic_bytes: number
  max_uses: number
  batch_tag?: string
  expires_at?: string
}

export interface RedeemResult {
  code: string
  purpose: RedeemPurpose
  package_id?: number | null
  user_package?: UserPackageRecord | null
}

export type LedgerDimension =
  | 'server'
  | 'user'
  | 'node'
  | 'ip'
  | 'peak_speed'
  | 'forward'
  | 'hop_chain'
  | 'unattributed'

export interface LedgerFilter {
  dimension: LedgerDimension
  start_date?: string
  end_date?: string
  server_id?: number
  username?: string
  user_package_id?: number
  inbound_id?: number
  sort_by?: string
  sort_dir?: 'asc' | 'desc'
  page?: number
  page_size?: number
}

export interface LedgerRow {
  ledger_date?: string
  server_id?: number
  server_name?: string
  username?: string
  user_package_id?: number
  inbound_id?: number
  inbound_tag?: string
  forward_chain_id?: string
  client_ip?: string
  ip_region?: string
  hop_index?: number
  hop_server_id?: number
  uplink_bytes: number
  downlink_bytes: number
  billed_bytes: number
  peak_up_bps?: number
  peak_down_bps?: number
  peak_bps?: number
  conn_count?: number
  xray_total_bytes?: number
  nic_total_bytes?: number
  unattributed_bytes?: number
  unattributed_ratio_pct?: number
}

export interface LedgerPage {
  dimension: LedgerDimension
  page: number
  page_size: number
  total: number
  rows: LedgerRow[]
}

export interface TrendPoint {
  bucket: string
  uplink_bytes: number
  downlink_bytes: number
  billed_bytes: number
}

export interface OverviewView {
  start_date: string
  end_date: string
  total_uplink_bytes: number
  total_downlink_bytes: number
  total_billed_bytes: number
  unattributed_bytes: number
  active_users: number
  online_ips: number
  daily_trend: TrendPoint[]
  hourly_trend: TrendPoint[]
}

export interface ServerQuotaForecast {
  server_id: number
  server_name: string
  traffic_direction: string
  limit_bytes: number
  used_bytes: number
  remaining_bytes: number
  usage_pct: number
  daily_burn_bytes: number
  remaining_days?: number
  predicted_exhaust_at?: string
  r_squared: number
  unlimited: boolean
  risk_level: 'unlimited' | 'exhausted' | 'critical' | 'warning' | 'watch' | 'safe'
}

export interface QuotaForecastView {
  lookback_days: number
  generated_at: string
  servers: ServerQuotaForecast[]
}

export interface CalendarExpiringUser {
  user_package_id: number
  username: string
  label: string
  package_name: string
  expires_at: string
}

export interface CalendarDay {
  date: string
  expiring_count: number
  expiring_users?: CalendarExpiringUser[]
  reset_server_count: number
  reset_server_names?: string[]
}

export interface RenewalCalendarView {
  start_date: string
  days: number
  calendar: CalendarDay[]
}

export interface TreemapNode {
  inbound_id: number
  inbound_tag: string
  remark: string
  protocol: string
  multiplier: number
  uplink_bytes: number
  downlink_bytes: number
  raw_total_bytes: number
  billed_bytes: number
  server_share_pct: number
  global_share_pct: number
}

export interface TreemapServer {
  server_id: number
  server_name: string
  uplink_bytes: number
  downlink_bytes: number
  raw_total_bytes: number
  billed_bytes: number
  global_share_pct: number
  nodes: TreemapNode[]
}

export interface NodeTreemapView {
  start_date: string
  end_date: string
  total_raw_bytes: number
  total_billed_bytes: number
  servers: TreemapServer[]
}

export interface SimpleUser {
  username: string
  nickname?: string
  email?: string
  role?: string
}
