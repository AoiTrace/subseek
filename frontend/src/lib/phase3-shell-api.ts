import { api } from '@/lib/api'
import type {
  LedgerDimension,
  LedgerPage,
  LedgerRow,
  RateLimitAudit,
  RenewalCalendarView,
} from '@/lib/subseek-types'

// ============================================================
// Phase 3 WT-P3-F1 专属 API 封装
// 独立于 lib/subseek-api.ts / lib/subseek-types.ts，避免跨分支冲突。
// 对接既有后端接口及 WT-P3-B1 / WT-P3-B2 新增接口，并具备平滑容错。
// ============================================================

// --- 1. 后台任务运行记录 & 清空已完成 ---
export interface TaskRunRecord {
  id: number
  task_name: string
  status: string
  started_at: string
  finished_at?: string | null
  duration_ms: number
  detail?: string
}

export async function listTaskRuns(limit = 100): Promise<TaskRunRecord[]> {
  const res = await api.get<{ runs?: TaskRunRecord[] }>('/api/admin/tasks/runs', {
    params: { limit },
  })
  return res.data?.runs ?? []
}

export async function clearCompletedTaskRuns(): Promise<{ deleted: number }> {
  try {
    const res = await api.post<{ deleted?: number }>('/api/admin/tasks/runs/clear')
    return { deleted: res.data?.deleted ?? 0 }
  } catch (err) {
    // 兼容 DELETE /api/admin/tasks/runs
    const res = await api.delete<{ deleted?: number }>('/api/admin/tasks/runs')
    if (res.data && typeof res.data.deleted === 'number') {
      return { deleted: res.data.deleted }
    }
    throw err
  }
}

export function isTaskRunActive(status?: string): boolean {
  const s = (status ?? '').toLowerCase()
  return s === 'running' || s === 'pending' || s === 'in_progress' || s === 'queued'
}

export function isTaskRunError(status?: string): boolean {
  const s = (status ?? '').toLowerCase()
  return s === 'error' || s === 'failed' || s === 'timeout'
}

// --- 2. Telegram 绑定 ---
export interface TGBindingInfo {
  username?: string
  tg_user_id?: number
  tg_username?: string
  tg_first_name?: string
  bound_at?: string
}

export interface TGBindingStatusResponse {
  bound: boolean
  binding?: TGBindingInfo
  bot_username?: string
  mini_app_url?: string
  bot_enabled?: boolean
}

export interface TGBindTokenResponse {
  token: string
  command: string
  deep_link?: string
  expires_at?: string
  bot_username?: string
}

export async function getTGBindingStatus(): Promise<TGBindingStatusResponse> {
  const res = await api.get<TGBindingStatusResponse>('/api/user/tg-binding')
  return res.data
}

export async function createTGBindToken(botUsername?: string): Promise<TGBindTokenResponse> {
  const res = await api.post<Record<string, unknown>>('/api/user/tg-binding/token')
  const raw = res.data ?? {}
  const token = String(raw.token ?? raw.bind_token ?? raw.code ?? '')
  const resolvedBot = String(raw.bot_username ?? botUsername ?? '').replace(/^@/, '')
  const command = String(raw.command ?? (token ? `/start bind_${token}` : ''))
  const startParam = token ? `bind_${token}` : ''
  const deepLink =
    typeof raw.deep_link === 'string' && raw.deep_link
      ? raw.deep_link
      : typeof raw.bot_url === 'string' && raw.bot_url
        ? raw.bot_url
        : resolvedBot && startParam
          ? `https://t.me/${resolvedBot}?start=${encodeURIComponent(startParam)}`
          : undefined
  return {
    token,
    command,
    deep_link: deepLink,
    expires_at: typeof raw.expires_at === 'string' ? raw.expires_at : undefined,
    bot_username: resolvedBot || undefined,
  }
}

export async function unbindTGAccount(): Promise<void> {
  await api.delete('/api/user/tg-binding')
}

// --- 3. 客户端扫码登录（一次性令牌，本地二维码渲染，严禁外发第三方 API） ---
export interface QRLoginTokenResponse {
  token: string
  deep_link: string
  login_url?: string
  expires_at?: string
  expires_in_sec?: number
}

export async function createQRLoginToken(): Promise<QRLoginTokenResponse> {
  const res = await api.post<Record<string, unknown>>('/api/user/qr-login')
  const raw = res.data ?? {}
  const token = String(raw.token ?? raw.code ?? '')
  const origin = typeof window !== 'undefined' ? window.location.origin : ''
  const deepLink =
    typeof raw.deep_link === 'string' && raw.deep_link
      ? raw.deep_link
      : typeof raw.url === 'string' && raw.url
        ? raw.url
        : `${origin}/login?qr_token=${encodeURIComponent(token)}`
  return {
    token,
    deep_link: deepLink,
    login_url: typeof raw.login_url === 'string' ? raw.login_url : undefined,
    expires_at: typeof raw.expires_at === 'string' ? raw.expires_at : undefined,
    expires_in_sec:
      typeof raw.expires_in_sec === 'number'
        ? raw.expires_in_sec
        : typeof raw.ttl_seconds === 'number'
          ? raw.ttl_seconds
          : 300,
  }
}

// --- 4. 首页 4 视图大盘补充接口（WT-P3-B2） ---
export interface DistributionBucket {
  label: string
  name?: string
  count: number
  bytes?: number
}

export interface DAUPoint {
  date: string
  count: number
  active_users?: number
}

export interface DashboardUserRow {
  username: string
  nickname?: string
  email?: string
  online?: boolean
  status?: string
  package_name?: string
  traffic_used_bytes: number
  traffic_limit_bytes: number
  usage_pct: number
  uplink_bytes?: number
  downlink_bytes?: number
  billed_bytes?: number
  live_up_bps?: number
  live_down_bps?: number
  active_conns?: number
  expires_at?: string | null
  last_active_at?: string | null
  days_remaining?: number | null
}

export interface DashboardUsersResponse {
  total_users: number
  active_today: number
  online_now: number
  exceeded_count: number
  near_quota_80_count: number
  expiring_7d_count: number
  quota_distribution: DistributionBucket[]
  package_distribution: DistributionBucket[]
  dau_series: DAUPoint[]
  users: DashboardUserRow[]
}

export interface DashboardUserNodeRow {
  server_id?: number
  server_name?: string
  inbound_id?: number
  inbound_tag?: string
  node_name?: string
  protocol?: string
  uplink_bytes: number
  downlink_bytes: number
  billed_bytes: number
  multiplier?: number
  last_seen_at?: string | null
}

export interface DashboardUserNodesResponse {
  username: string
  nodes: DashboardUserNodeRow[]
}

export interface ProtocolBreakdownItem {
  protocol: string
  count?: number
  node_count?: number
  bytes?: number
  billed_bytes?: number
  uplink_bytes?: number
  downlink_bytes?: number
  share_pct?: number
}

export interface DashboardNodeRow {
  inbound_id?: number
  inbound_tag: string
  remark?: string
  node_name?: string
  server_id?: number
  server_name?: string
  protocol?: string
  transport?: string
  security?: string
  uplink_bytes: number
  downlink_bytes: number
  billed_bytes: number
  multiplier?: number
  live_connections?: number
  online_users?: number
  speed_bps?: number
}

export interface DashboardNodesResponse {
  busiest_nodes: DashboardNodeRow[]
  protocol_breakdown: ProtocolBreakdownItem[]
  live_connections: number
  online_users: number
  nodes: DashboardNodeRow[]
}

export interface SpeedSparkPoint {
  ts?: string
  time?: string
  up_bps: number
  down_bps: number
}

export interface DashboardServerRow {
  id?: number
  server_id?: number
  name: string
  host?: string
  region?: string
  status: string
  online?: boolean
  cpu_pct?: number
  mem_pct?: number
  disk_pct?: number
  live_up_bps?: number
  live_down_bps?: number
  active_conns?: number
  online_users?: number
  traffic_used_bytes?: number
  traffic_limit_bytes?: number
  expires_at?: string | null
  renewal_price?: number
  renewal_currency?: string
  renewal_cycle?: string
  sparkline?: SpeedSparkPoint[]
}

export interface DashboardServersResponse {
  online_count: number
  offline_count: number
  total_up_bps: number
  total_down_bps: number
  servers: DashboardServerRow[]
}

export interface CalendarServerRenewal {
  server_id: number
  server_name: string
  expires_at?: string
  renewal_price?: number
  renewal_currency?: string
  renewal_cycle?: string
}

export interface ExtendedCalendarDay {
  date: string
  expiring_count: number
  expiring_users?: Array<{
    user_package_id: number
    username: string
    label: string
    package_name: string
    expires_at: string
  }>
  reset_server_count: number
  reset_server_names?: string[]
  server_renewals?: CalendarServerRenewal[]
  renewal_servers?: CalendarServerRenewal[]
}

export interface ExtendedRenewalCalendarView extends Omit<RenewalCalendarView, 'calendar'> {
  calendar: ExtendedCalendarDay[]
}

export async function getDashboardUsers(params: {
  start_date?: string
  end_date?: string
  status?: string
}): Promise<DashboardUsersResponse> {
  const res = await api.get<DashboardUsersResponse>('/api/traffic-dashboard/users', { params })
  return res.data
}

export async function getDashboardUserNodes(
  username: string,
  params: { start_date?: string; end_date?: string }
): Promise<DashboardUserNodesResponse> {
  const res = await api.get<DashboardUserNodesResponse>(
    `/api/traffic-dashboard/users/${encodeURIComponent(username)}/nodes`,
    { params }
  )
  return res.data
}

export async function getDashboardNodes(params: {
  start_date?: string
  end_date?: string
  server_id?: number
}): Promise<DashboardNodesResponse> {
  const res = await api.get<DashboardNodesResponse>('/api/traffic-dashboard/nodes', { params })
  return res.data
}

export async function getDashboardServers(): Promise<DashboardServersResponse> {
  const res = await api.get<DashboardServersResponse>('/api/traffic-dashboard/servers')
  return res.data
}

export async function getRenewalCalendarExtended(days = 60): Promise<ExtendedRenewalCalendarView> {
  const res = await api.get<ExtendedRenewalCalendarView>(
    '/api/traffic-dashboard/renewal-calendar',
    { params: { days } }
  )
  return res.data
}

// --- 5. 普通用户个人流量摘要 ---
export interface TrafficSummaryResponse {
  metrics: {
    total_limit_gb: number
    total_used_gb: number
    total_remaining_gb: number
    usage_percentage: number
  }
  history: Array<{ date: string; used_gb: number }>
}

export async function getTrafficSummary(): Promise<TrafficSummaryResponse> {
  const res = await api.get<TrafficSummaryResponse>('/api/traffic/summary')
  return res.data
}

// --- 6. 8 维日账本 Phase 3 扩展（支持 weighted 与 granularity 参数） ---
export interface ExtendedLedgerFilter {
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
  weighted?: boolean
  granularity?: 'daily' | 'hourly'
}

export interface ExtendedLedgerRow extends LedgerRow {
  first_seen_at?: string | null
  last_seen_at?: string | null
  raw_uplink_bytes?: number
  raw_downlink_bytes?: number
  raw_total_bytes?: number
  multiplier?: number
  isp?: string
  bucket?: string
}

export interface ExtendedLedgerPage extends Omit<LedgerPage, 'rows'> {
  rows: ExtendedLedgerRow[]
  weighted?: boolean
  granularity?: string
}

function buildExtendedLedgerParams(f: ExtendedLedgerFilter): Record<string, string | number | boolean> {
  const out: Record<string, string | number | boolean> = { dimension: f.dimension }
  if (f.start_date) out.start_date = f.start_date
  if (f.end_date) out.end_date = f.end_date
  if (f.server_id && f.server_id > 0) out.server_id = f.server_id
  if (f.username) out.username = f.username
  if (f.user_package_id && f.user_package_id > 0) out.user_package_id = f.user_package_id
  if (f.inbound_id && f.inbound_id > 0) out.inbound_id = f.inbound_id
  if (f.sort_by) out.sort_by = f.sort_by
  if (f.sort_dir) out.sort_dir = f.sort_dir
  if (f.page && f.page > 0) out.page = f.page
  if (f.page_size && f.page_size > 0) out.page_size = f.page_size
  if (typeof f.weighted === 'boolean') out.weighted = f.weighted
  if (f.granularity) out.granularity = f.granularity
  return out
}

export async function queryExtendedLedger(
  filter: ExtendedLedgerFilter,
  isAdmin: boolean
): Promise<ExtendedLedgerPage> {
  const endpoint = isAdmin ? '/api/traffic-ledger' : '/api/user/traffic-ledger'
  const res = await api.get<ExtendedLedgerPage>(endpoint, {
    params: buildExtendedLedgerParams(filter),
  })
  return res.data
}

export async function downloadExtendedLedgerCSV(
  filter: ExtendedLedgerFilter,
  isAdmin: boolean
): Promise<void> {
  const endpoint = isAdmin ? '/api/traffic-ledger/export.csv' : '/api/user/traffic-ledger/export.csv'
  const res = await api.get<Blob>(endpoint, {
    params: buildExtendedLedgerParams(filter),
    responseType: 'blob',
  })
  const url = URL.createObjectURL(res.data)
  const link = document.createElement('a')
  link.href = url
  const suffix = filter.granularity ? `-${filter.granularity}` : ''
  const weightTag = typeof filter.weighted === 'boolean' ? (filter.weighted ? '-weighted' : '-raw') : ''
  link.download = `traffic-ledger-${filter.dimension}${weightTag}${suffix}.csv`
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(url)
}

// --- 7. 日志管理 5 Tab API ---
export interface SystemLogRow {
  time: string
  level: string
  msg: string
  fields?: string
  raw?: string
}

export interface SystemLogsResponse {
  rows: SystemLogRow[]
  log_path?: string
  note?: string
  error?: string
}

export async function getSystemLogs(params: {
  lines: number
  level?: string
  q?: string
}): Promise<SystemLogsResponse> {
  const res = await api.get<SystemLogsResponse>('/api/admin/logs/system', {
    params: {
      lines: params.lines,
      ...(params.level ? { level: params.level } : {}),
      ...(params.q ? { q: params.q } : {}),
    },
  })
  return res.data
}

export interface AgentLogLine {
  time: string
  level: string
  source?: string
  msg: string
}

export interface AgentLogsResponse {
  ok: boolean
  lines?: AgentLogLine[]
  raw_lines?: string[]
  error?: string
}

export async function getAgentLogs(
  serverId: number,
  params: { lines: number; level?: string; q?: string }
): Promise<AgentLogsResponse> {
  const res = await api.get<AgentLogsResponse>(`/api/servers/${serverId}/logs`, {
    params: {
      lines: params.lines,
      ...(params.level ? { level: params.level } : {}),
      ...(params.q ? { q: params.q } : {}),
    },
  })
  return res.data
}

export interface SecurityBanRecord {
  ip: string
  reason: string
  permanent: boolean
  expires_at?: string
  actor?: string
}

export interface SecurityEventRecord {
  id: number
  at: string
  kind: string
  ip: string
  path?: string
  detail?: string
}

export interface OperationLogRecord {
  id: number
  at: string
  actor?: string
  method: string
  path: string
  status: number
  ip: string
}

export async function listSecurityBans(): Promise<SecurityBanRecord[]> {
  const res = await api.get<{ bans?: SecurityBanRecord[] }>('/api/admin/security/bans')
  return res.data?.bans ?? []
}

export async function listSecurityEvents(limit = 200): Promise<SecurityEventRecord[]> {
  const res = await api.get<{ events?: SecurityEventRecord[] }>('/api/admin/security/events', {
    params: { limit },
  })
  return res.data?.events ?? []
}

export async function createSecurityBan(ip: string, permanent: boolean): Promise<void> {
  await api.post('/api/admin/security/bans', { ip, permanent })
}

export async function deleteSecurityBan(ip: string): Promise<void> {
  await api.delete(`/api/admin/security/bans/${encodeURIComponent(ip)}`)
}

export async function listOperationLogs(limit = 200): Promise<OperationLogRecord[]> {
  const res = await api.get<{ logs?: OperationLogRecord[] }>('/api/admin/operations', {
    params: { limit },
  })
  return res.data?.logs ?? []
}

export async function listRateLimitAuditsSafe(params?: {
  username?: string
  limit?: number
  offset?: number
}): Promise<{ audits: RateLimitAudit[]; total: number }> {
  const res = await api.get<{ audits?: RateLimitAudit[]; total?: number }>(
    '/api/admin/ratelimit/audits',
    { params }
  )
  return { audits: res.data?.audits ?? [], total: res.data?.total ?? 0 }
}
