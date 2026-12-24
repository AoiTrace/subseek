import { Base64 } from 'js-base64'
import { api } from '@/lib/api'
import type {
  BuildOptions,
  BuildRequest,
  InboundRecord,
  PackageRecord,
  ServerRecord,
  ServerUpsertPayload,
  UserPackageRecord,
} from '@/lib/subseek-types'

// ============================================================
// Phase 3 Server Extensions (WT-P3-B1 contract)
// ============================================================

export type RenewalCurrency = 'CNY' | 'USD' | 'EUR' | 'HKD' | 'JPY'
export type RenewalCycle = 'monthly' | 'quarterly' | 'yearly'

export interface Phase3ServerRecord extends ServerRecord {
  ddns_enabled?: boolean
  ipv6_enabled?: boolean
  self_steal_enabled?: boolean
  hide_ip?: boolean
  expires_at?: string | null
  renewal_price?: number
  renewal_currency?: RenewalCurrency | string
  renewal_cycle?: RenewalCycle | string
  traffic_calibrated_bytes?: number
}

export interface Phase3ServerUpsertPayload extends ServerUpsertPayload {
  ddns_enabled?: boolean
  ipv6_enabled?: boolean
  self_steal_enabled?: boolean
  hide_ip?: boolean
  expires_at?: string | null
  renewal_price?: number
  renewal_currency?: RenewalCurrency | string
  renewal_cycle?: RenewalCycle | string
  traffic_calibrated_bytes?: number
}

export interface BatchServerActionResult {
  total?: number
  succeeded?: number
  failed?: number
  updated?: number
  message?: string
  errors?: string[]
}

export const batchUpgradeServers = async (serverIds?: number[]): Promise<BatchServerActionResult> => {
  const res = await api.post<BatchServerActionResult>('/api/servers/batch/upgrade', {
    server_ids: serverIds && serverIds.length > 0 ? serverIds : undefined,
  })
  return res.data
}

export const batchUpdateGeodata = async (serverIds?: number[]): Promise<BatchServerActionResult> => {
  const res = await api.post<BatchServerActionResult>('/api/servers/batch/geodata', {
    server_ids: serverIds && serverIds.length > 0 ? serverIds : undefined,
  })
  return res.data
}

export const batchAddServerFlags = async (serverIds?: number[]): Promise<BatchServerActionResult> => {
  const res = await api.post<BatchServerActionResult>('/api/servers/batch/add-flags', {
    server_ids: serverIds && serverIds.length > 0 ? serverIds : undefined,
  })
  return res.data
}

// ============================================================
// Phase 3 Package Extensions (WT-P3-B2 contract)
// ============================================================

export type ClientTemplateKey = 'clash' | 'singbox' | 'surge' | 'loon' | 'qx'

export interface Phase3PackageRecord extends PackageRecord {
  client_templates?: Partial<Record<ClientTemplateKey, string>>
  bind_all_nodes?: boolean
  bill_landing_nodes?: boolean
  natural_day_renew?: boolean
  allowed_forward_chains?: string[]
}

export type Phase3PackageUpsertPayload = Omit<
  Phase3PackageRecord,
  'id' | 'created_at' | 'updated_at'
>

export interface TemplateOption {
  name: string
  filename: string
  category?: string
  version: 'v3' | 'v2'
}

export const listAvailableTemplates = async (): Promise<TemplateOption[]> => {
  const out: TemplateOption[] = []
  const seen = new Set<string>()
  try {
    const res = await api.get<{ templates?: Array<{ name: string; filename?: string; category?: string }> }>(
      '/api/admin/template-v3/'
    )
    for (const t of res.data?.templates ?? []) {
      const filename = t.filename || t.name
      if (!filename || seen.has(filename)) continue
      seen.add(filename)
      out.push({
        name: t.name || filename,
        filename,
        category: t.category,
        version: 'v3',
      })
    }
  } catch {
    // Ignore V3 fetch failure and try V2 fallback
  }
  try {
    const res = await api.get<{ templates?: Array<{ name: string; filename?: string; category?: string }> }>(
      '/api/admin/templates'
    )
    for (const t of res.data?.templates ?? []) {
      const filename = t.filename || t.name
      if (!filename || seen.has(filename)) continue
      seen.add(filename)
      out.push({
        name: t.name || filename,
        filename,
        category: t.category,
        version: 'v2',
      })
    }
  } catch {
    // Ignore V2 fetch failure
  }
  return out
}

// ============================================================
// Phase 3 Nodes URI Matrix (WT-P3-B1 contract)
// ============================================================

export interface NodeURIEntry {
  username: string
  user_package_id?: number
  package_name?: string
  server_id: number
  server_name: string
  inbound_id: number
  inbound_tag: string
  node_name: string
  protocol: string
  transport?: string
  security?: string
  port: number
  uri: string
}

export interface NodeURIMatrixResponse {
  uris: NodeURIEntry[]
  total: number
}

export const listAdminNodeURIs = async (params?: {
  username?: string
  server_id?: number
  inbound_id?: number
}): Promise<NodeURIMatrixResponse> => {
  const query: Record<string, string | number> = {}
  if (params?.username?.trim()) query.username = params.username.trim()
  if (params?.server_id && params.server_id > 0) query.server_id = params.server_id
  if (params?.inbound_id && params.inbound_id > 0) query.inbound_id = params.inbound_id
  const res = await api.get<{ uris?: NodeURIEntry[]; items?: NodeURIEntry[]; total?: number }>(
    '/api/admin/nodes/uris',
    { params: query }
  )
  const list = res.data?.uris ?? res.data?.items ?? []
  return { uris: list, total: res.data?.total ?? list.length }
}

// ============================================================
// Phase 3 Users Overview, Fix Cycles & Credential Reset (WT-P3-B2)
// ============================================================

export interface UserOverviewPackageSummary {
  id: number
  package_id: number
  package_name: string
  label: string
  status: string
  traffic_billed: number
  effective_limit_bytes: number
  expires_at?: string | null
  sub_short_code?: string
  speed_override_mbps?: number
  device_override?: number
  online_ip_override?: number
}

export interface UserOverviewRow {
  username: string
  email: string
  nickname: string
  role: string
  is_active: boolean
  remark: string
  custom_user_short_code?: string
  user_short_code?: string
  subscription_fetch?: string
  subscription_fetch_until?: number
  telegram_id?: number | string | null
  telegram_username?: string
  telegram_bound?: boolean
  primary_package_name?: string
  active_package_count?: number
  traffic_used_bytes?: number
  traffic_limit_bytes?: number
  traffic_ratio?: number
  nearest_expires_at?: string | null
  live_up_bps?: number
  live_down_bps?: number
  online_ip_count?: number
  packages?: UserOverviewPackageSummary[]
}

export const fetchUsersOverview = async (): Promise<{
  users: UserOverviewRow[]
  fromFallback: boolean
}> => {
  try {
    const res = await api.get<{ users?: UserOverviewRow[]; items?: UserOverviewRow[] }>(
      '/api/admin/users/overview'
    )
    const users = res.data?.users ?? res.data?.items
    if (Array.isArray(users)) {
      return { users, fromFallback: false }
    }
  } catch {
    // Fallback to baseline /api/admin/users + /api/admin/user-packages
  }

  const [usersRes, upRes] = await Promise.all([
    api.get<{ users: UserOverviewRow[] }>('/api/admin/users'),
    api
      .get<{ user_packages: UserPackageRecord[] }>('/api/admin/user-packages')
      .catch(() => ({ data: { user_packages: [] as UserPackageRecord[] } })),
  ])

  const upByUser = new Map<string, UserPackageRecord[]>()
  for (const up of upRes.data?.user_packages ?? []) {
    const arr = upByUser.get(up.username) ?? []
    arr.push(up)
    upByUser.set(up.username, arr)
  }

  const merged: UserOverviewRow[] = (usersRes.data?.users ?? []).map((u) => {
    const pkgs = upByUser.get(u.username) ?? []
    const active = pkgs.filter((p) => p.status === 'active')
    const pool = active.length > 0 ? active : pkgs
    const usedBytes = pool.reduce((sum, p) => sum + (p.traffic_billed || 0), 0)
    const limitBytes = pool.reduce((sum, p) => sum + (p.effective_limit_bytes || 0), 0)
    const ratio = limitBytes > 0 ? usedBytes / limitBytes : 0
    const expiringTimes = pool
      .map((p) => p.expires_at)
      .filter((d): d is string => Boolean(d))
      .sort((a, b) => new Date(a).getTime() - new Date(b).getTime())
    const primary = active[0] ?? pkgs[0]
    return {
      ...u,
      active_package_count: active.length,
      primary_package_name: primary?.package_name || primary?.label || '',
      traffic_used_bytes: usedBytes,
      traffic_limit_bytes: limitBytes,
      traffic_ratio: ratio,
      nearest_expires_at: expiringTimes[0] ?? null,
      live_up_bps: 0,
      live_down_bps: 0,
      online_ip_count: 0,
      packages: pkgs.map((p) => ({
        id: p.id,
        package_id: p.package_id,
        package_name: p.package_name || `#${p.package_id}`,
        label: p.label,
        status: p.status,
        traffic_billed: p.traffic_billed,
        effective_limit_bytes: p.effective_limit_bytes,
        expires_at: p.expires_at,
        sub_short_code: p.sub_short_code,
        speed_override_mbps: p.speed_override_mbps,
        device_override: p.device_override,
        online_ip_override: p.online_ip_override,
      })),
    }
  })

  return { users: merged, fromFallback: true }
}

export const fixUserBillingCycles = async (): Promise<{
  fixed?: number
  checked?: number
  message?: string
}> => {
  const res = await api.post<{ fixed?: number; checked?: number; message?: string }>(
    '/api/admin/users/fix-cycles'
  )
  return res.data
}

export const resetAdminUserPackageCredentials = async (
  userPackageId: number
): Promise<UserPackageRecord> => {
  const res = await api.post<UserPackageRecord>(
    `/api/admin/user-packages/${userPackageId}/reset-credentials`
  )
  return res.data
}

export const rotateUserSubscriptionToken = async (
  username: string
): Promise<{ token?: string; user_short_code?: string; message?: string }> => {
  // Try admin endpoint first; fall back silently if unavailable
  const res = await api.post<{ token?: string; user_short_code?: string; message?: string }>(
    `/api/admin/users/${encodeURIComponent(username)}/reset-token`
  )
  return res.data
}

// ============================================================
// Masking, Subscription Links & Encoding Helpers
// ============================================================

export function maskHostOrIP(value: string): string {
  if (!value) return '—'
  const raw = value.trim()
  // IPv4: 203.0.113.10 -> 203.0.*.*
  const ipv4 = raw.match(/^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/)
  if (ipv4) {
    return `${ipv4[1]}.${ipv4[2]}.*.*`
  }
  // IPv6 (with or without brackets)
  const noBracket = raw.replace(/^\[|\]$/g, '')
  if (noBracket.includes(':') && /^[0-9a-fA-F:]+$/.test(noBracket)) {
    const parts = noBracket.split(':').filter(Boolean)
    const head = parts.slice(0, 2).join(':')
    return `${head || '****'}:*:*`
  }
  // Domain: sub.example.com -> ***.example.com
  const labels = raw.split('.')
  if (labels.length >= 3) {
    return `***.${labels.slice(-2).join('.')}`
  }
  if (labels.length === 2) {
    const first = labels[0]
    return `${first.slice(0, 2)}***.${labels[1]}`
  }
  return `${raw.slice(0, 2)}***`
}

export function encodeURIBatchBase64(uris: string[]): string {
  return Base64.encode(uris.join('\n'))
}

export interface ClientSubLinkItem {
  key: string
  label: string
  param: string
  url: string
}

export const SUB_CLIENT_TARGETS = [
  { key: 'clash', label: 'Clash / Mihomo', param: 'clash' },
  { key: 'singbox', label: 'sing-box', param: 'sing-box' },
  { key: 'surge', label: 'Surge', param: 'surge' },
  { key: 'loon', label: 'Loon', param: 'loon' },
  { key: 'qx', label: 'QuantumultX', param: 'qx' },
  { key: 'shadowrocket', label: 'Shadowrocket', param: 'clash-to-shadowrocket' },
  { key: 'v2ray', label: 'V2Ray / URI', param: 'v2ray' },
] as const

export function buildUserClientSubLinks(params: {
  baseURL?: string
  shortCode?: string
  username: string
  token?: string
}): ClientSubLinkItem[] {
  const origin =
    params.baseURL?.replace(/\/+$/, '') ||
    (typeof window !== 'undefined' ? window.location.origin : 'http://localhost:8080')
  const code = params.shortCode?.trim()
  return SUB_CLIENT_TARGETS.map((c) => {
    if (code) {
      return {
        key: c.key,
        label: c.label,
        param: c.param,
        url: `${origin}/${encodeURIComponent(code)}?t=${encodeURIComponent(c.param)}`,
      }
    }
    const url = new URL('/api/clash/subscribe', origin)
    url.searchParams.set('t', c.param)
    url.searchParams.set('user', params.username)
    if (params.token) url.searchParams.set('token', params.token)
    return {
      key: c.key,
      label: c.label,
      param: c.param,
      url: url.toString(),
    }
  })
}

export function formatDaysUntil(dateStr?: string | null): {
  label: string
  daysLeft: number | null
  tone: 'normal' | 'warning' | 'danger' | 'none'
} {
  if (!dateStr) return { label: '永久', daysLeft: null, tone: 'none' }
  const d = new Date(dateStr)
  if (Number.isNaN(d.getTime())) return { label: dateStr, daysLeft: null, tone: 'normal' }
  const diffMs = d.getTime() - Date.now()
  const days = Math.ceil(diffMs / 86_400_000)
  const short = d.toISOString().slice(0, 10)
  if (days < 0) return { label: `${short} (已过期 ${Math.abs(days)}天)`, daysLeft: days, tone: 'danger' }
  if (days <= 3) return { label: `${short} (剩 ${days}天)`, daysLeft: days, tone: 'danger' }
  if (days <= 7) return { label: `${short} (剩 ${days}天)`, daysLeft: days, tone: 'warning' }
  return { label: `${short} (${days}天)`, daysLeft: days, tone: 'normal' }
}

// ============================================================
// Reconstruct BuildRequest from existing InboundRecord
// (preserves reality keys, paths, ws/grpc/xhttp, tls, etc. on landing update)
// ============================================================

function safeJSONParse(raw?: string): Record<string, unknown> {
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw)
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, unknown>) : {}
  } catch {
    return {}
  }
}

export function reconstructBuildRequestFromInbound(
  inb: InboundRecord,
  serverHost?: string
): BuildRequest {
  const settings = safeJSONParse(inb.settings_json)
  const stream = safeJSONParse(inb.stream_json)
  const options: BuildOptions = {}

  const ws = stream.wsSettings as Record<string, unknown> | undefined
  if (ws) {
    if (typeof ws.path === 'string') options.path = ws.path
    const headers = ws.headers as Record<string, string> | undefined
    if (headers?.Host) options.host = headers.Host
    if (headers) options.headers = headers
  }
  const grpc = stream.grpcSettings as Record<string, unknown> | undefined
  if (grpc && typeof grpc.serviceName === 'string') {
    options.service_name = grpc.serviceName
  }
  const xhttp = (stream.xhttpSettings ?? stream.splithttpSettings) as
    | Record<string, unknown>
    | undefined
  if (xhttp) {
    if (typeof xhttp.path === 'string') options.path = xhttp.path
    if (typeof xhttp.host === 'string') options.host = xhttp.host
    if (typeof xhttp.mode === 'string') options.xhttp_mode = xhttp.mode
  }
  const httpup = stream.httpupgradeSettings as Record<string, unknown> | undefined
  if (httpup) {
    if (typeof httpup.path === 'string') options.path = httpup.path
    if (typeof httpup.host === 'string') options.host = httpup.host
  }

  const tls = stream.tlsSettings as Record<string, unknown> | undefined
  if (tls) {
    if (typeof tls.serverName === 'string') options.server_name = tls.serverName
    if (Array.isArray(tls.alpn)) options.alpn = tls.alpn.map(String)
    const certs = tls.certificates as Array<Record<string, unknown>> | undefined
    if (certs?.[0]) {
      if (typeof certs[0].certificateFile === 'string') options.cert_path = certs[0].certificateFile
      if (typeof certs[0].keyFile === 'string') options.key_path = certs[0].keyFile
    }
  }
  const reality = stream.realitySettings as Record<string, unknown> | undefined
  if (reality) {
    if (typeof reality.dest === 'string') options.reality_dest = reality.dest
    if (typeof reality.privateKey === 'string') options.reality_private_key = reality.privateKey
    if (Array.isArray(reality.serverNames)) options.server_names = reality.serverNames.map(String)
    if (Array.isArray(reality.shortIds)) options.reality_short_ids = reality.shortIds.map(String)
    if (typeof reality.xver === 'number') options.reality_xver = reality.xver
  }
  if (inb.self_steal_domain) {
    options.self_steal_domain = inb.self_steal_domain
  }
  if (typeof settings.method === 'string') options.method = settings.method
  if (typeof settings.network === 'string') options.network = settings.network
  if (typeof settings.secretKey === 'string') options.wg_secret_key = settings.secretKey
  if (typeof settings.mtu === 'number') options.wg_mtu = settings.mtu

  const clients = Array.isArray(settings.clients)
    ? (settings.clients as Array<Record<string, unknown>>)
    : []
  const users = clients.map((c) => ({
    email: String(c.email ?? 'default@subseek'),
    uuid: typeof c.id === 'string' ? c.id : undefined,
    password: typeof c.password === 'string' ? c.password : undefined,
    flow: typeof c.flow === 'string' ? c.flow : undefined,
    level: typeof c.level === 'number' ? c.level : 0,
  }))

  return {
    tag: inb.tag,
    remark: inb.remark,
    public_host: serverHost,
    listen: inb.listen || '0.0.0.0',
    port: inb.port,
    port_range: inb.port_range || undefined,
    protocol: inb.protocol,
    transport: inb.transport,
    security: inb.security,
    users: users.length > 0 ? users : undefined,
    options,
    enable_sniff: Boolean(inb.sniffing_json),
  }
}

export function buildTailscaleClashProxy(params: {
  name: string
  host: string
  port: number
  mode: 'tailscale' | 'socks5'
  username?: string
  password?: string
}): { proxy: Record<string, unknown>; rawUrl: string } {
  const cleanName = params.name.trim()
  const cleanHost = params.host.trim()
  const cleanPort = params.port > 0 ? params.port : 1080
  if (params.mode === 'tailscale') {
    const proxy: Record<string, unknown> = {
      name: cleanName,
      type: 'tailscale',
      server: cleanHost,
      port: cleanPort,
      udp: true,
    }
    return {
      proxy,
      rawUrl: `tailscale://${cleanHost}:${cleanPort}#${encodeURIComponent(cleanName)}`,
    }
  }
  const proxy: Record<string, unknown> = {
    name: cleanName,
    type: 'socks5',
    server: cleanHost,
    port: cleanPort,
    udp: true,
  }
  let auth = ''
  if (params.username?.trim()) {
    proxy.username = params.username.trim()
    proxy.password = params.password ?? ''
    auth = `${encodeURIComponent(params.username.trim())}:${encodeURIComponent(params.password ?? '')}@`
  }
  return {
    proxy,
    rawUrl: `socks5://${auth}${cleanHost}:${cleanPort}#${encodeURIComponent(cleanName)}`,
  }
}
