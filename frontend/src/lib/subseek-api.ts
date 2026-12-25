import { toast } from 'sonner'
import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'
import type {
  ACMECertPayload,
  ActiveTempLimit,
  BatchImportUserExitsResponse,
  BindUserPackagePayload,
  BuildRequest,
  BuildResult,
  CertificateRecord,
  ClaimInboundsResponse,
  CompiledXrayRouting,
  DeleteMutationResponse,
  EnforceReport,
  FingerprintCheckResult,
  FingerprintCheckTarget,
  GenerateRedeemCodesPayload,
  InboundCreatePayload,
  InboundMutationResponse,
  InboundNodeInfo,
  InboundRecord,
  LedgerFilter,
  LedgerPage,
  LoadBalancerRecord,
  MigrationPreview,
  MigrationResult,
  NodeTreemapView,
  OpsOp,
  OpsStreamPayload,
  OverviewView,
  PackageNodeSetting,
  PackageRecord,
  ParsedUserExitLine,
  ProtocolMatrixResponse,
  QuotaForecastView,
  RateLimitAudit,
  RateLimitRule,
  RealityDomainRecord,
  RealityProbeResult,
  ReconcileNodesResponse,
  RedeemCodeRecord,
  RedeemResult,
  RenewalCalendarView,
  RotateTokenResponse,
  ScanCandidate,
  ServerCreateResponse,
  ServerGroupRecord,
  ServerRecord,
  ServerSnapshot,
  ServerUpsertPayload,
  StartOpsResponse,
  SubscriptionBundle,
  UpdateUserPackagePayload,
  UserExitRecord,
  UserExitUpsertPayload,
  UserPackageRecord,
} from '@/lib/subseek-types'

const AUTH_HEADER = 'MM-Authorization'

function resolveUrl(path: string): string {
  const base = (api.defaults.baseURL ?? '').replace(/\/+$/, '')
  return base ? `${base}${path}` : path
}

// --- Servers & Groups ---
export const listServerGroups = async (): Promise<ServerGroupRecord[]> => {
  const res = await api.get<{ groups: ServerGroupRecord[] }>('/api/server-groups')
  return res.data.groups ?? []
}
export const createServerGroup = async (payload: {
  name: string
  description: string
  sort_order: number
}): Promise<ServerGroupRecord> => {
  const res = await api.post<ServerGroupRecord>('/api/server-groups', payload)
  return res.data
}
export const updateServerGroup = async (
  id: number,
  payload: { name: string; description: string; sort_order: number }
): Promise<ServerGroupRecord> => {
  const res = await api.put<ServerGroupRecord>(`/api/server-groups/${id}`, payload)
  return res.data
}
export const deleteServerGroup = async (id: number): Promise<void> => {
  await api.delete(`/api/server-groups/${id}`)
}

export const listServers = async (): Promise<ServerRecord[]> => {
  const res = await api.get<{ servers: ServerRecord[] }>('/api/servers')
  return res.data.servers ?? []
}
export const createServer = async (
  payload: ServerUpsertPayload
): Promise<ServerCreateResponse> => {
  const res = await api.post<ServerCreateResponse>('/api/servers', payload)
  return res.data
}
export const updateServer = async (
  id: number,
  payload: ServerUpsertPayload
): Promise<ServerRecord> => {
  const res = await api.put<ServerRecord>(`/api/servers/${id}`, payload)
  return res.data
}
export const deleteServer = async (id: number): Promise<DeleteMutationResponse> => {
  const res = await api.delete<DeleteMutationResponse>(`/api/servers/${id}`)
  return res.data
}
export const getServerLive = async (id: number): Promise<ServerSnapshot> => {
  const res = await api.get<ServerSnapshot>(`/api/servers/${id}/live`)
  return res.data
}
export const rotateServerToken = async (id: number): Promise<RotateTokenResponse> => {
  const res = await api.post<RotateTokenResponse>(`/api/servers/${id}/rotate-token`)
  return res.data
}
export const switchServerXrayMode = async (
  id: number,
  payload: { target_mode: 'embedded' | 'external'; merge_confdir: boolean; ensure_geodata: boolean }
): Promise<{ msg_id: string }> => {
  const res = await api.post<{ msg_id: string }>(`/api/servers/${id}/xray-mode`, payload)
  return res.data
}
export const startServerOps = async (
  id: number,
  op: OpsOp,
  params?: Record<string, string>
): Promise<StartOpsResponse> => {
  const res = await api.post<StartOpsResponse>(`/api/servers/${id}/ops`, { op, params })
  return res.data
}

/**
 * Streams SSE logs from /api/servers/{id}/ops/{taskId}/stream using fetch so the
 * MM-Authorization header is included (native EventSource cannot attach custom headers).
 */
export async function streamServerOps(
  streamPath: string,
  onEvent: (event: OpsStreamPayload) => void,
  signal: AbortSignal
): Promise<void> {
  const token = useAuthStore.getState().auth.accessToken
  const headers: Record<string, string> = { Accept: 'text/event-stream' }
  if (token) headers[AUTH_HEADER] = token

  const resp = await fetch(resolveUrl(streamPath), { headers, signal })
  if (!resp.ok || !resp.body) {
    const text = await resp.text().catch(() => '')
    throw new Error(text || `SSE 流连接失败 (HTTP ${resp.status})`)
  }

  const reader = resp.body.getReader()
  const decoder = new TextDecoder('utf-8')
  let buffer = ''

  while (true) {
    const { done, value } = await reader.read()
    if (done) break
    buffer += decoder.decode(value, { stream: true })

    let sepIndex = buffer.indexOf('\n\n')
    while (sepIndex !== -1) {
      const block = buffer.slice(0, sepIndex)
      buffer = buffer.slice(sepIndex + 2)
      const dataLines: string[] = []
      for (const rawLine of block.split('\n')) {
        const line = rawLine.replace(/\r$/, '')
        if (line.startsWith('data:')) {
          dataLines.push(line.slice(5).trimStart())
        }
      }
      if (dataLines.length > 0) {
        try {
          const parsed = JSON.parse(dataLines.join('\n')) as OpsStreamPayload
          onEvent(parsed)
        } catch {
          // Ignore non-JSON keepalive comments
        }
      }
      sepIndex = buffer.indexOf('\n\n')
    }
  }
}

// --- Xray Matrix, Wizard, Inbounds, Load Balancers ---
export const getProtocolMatrix = async (): Promise<ProtocolMatrixResponse> => {
  const res = await api.get<ProtocolMatrixResponse>('/api/xray/matrix')
  return res.data
}
export const previewXrayInbound = async (payload: BuildRequest): Promise<BuildResult> => {
  const res = await api.post<BuildResult>('/api/xray/preview', payload)
  return res.data
}
export const keygenReality = async (): Promise<{
  private_key: string
  public_key: string
  short_id: string
}> => {
  const res = await api.post('/api/xray/keygen/reality')
  return res.data as { private_key: string; public_key: string; short_id: string }
}
export const keygenWireGuard = async (): Promise<{
  private_key: string
  public_key: string
}> => {
  const res = await api.post('/api/xray/keygen/wireguard')
  return res.data as { private_key: string; public_key: string }
}
export const keygenSS2022 = async (method: string): Promise<{ key: string }> => {
  const res = await api.post('/api/xray/keygen/ss2022', { method })
  return res.data as { key: string }
}

export const listInbounds = async (serverId?: number): Promise<InboundRecord[]> => {
  const res = await api.get<{ inbounds: InboundRecord[] }>('/api/xray/inbounds', {
    params: serverId ? { server_id: serverId } : undefined,
  })
  return res.data.inbounds ?? []
}
export const createInbound = async (
  payload: InboundCreatePayload
): Promise<InboundMutationResponse> => {
  const res = await api.post<InboundMutationResponse>('/api/xray/inbounds', payload)
  return res.data
}
export const updateInbound = async (
  id: number,
  payload: InboundCreatePayload
): Promise<InboundMutationResponse> => {
  const res = await api.put<InboundMutationResponse>(`/api/xray/inbounds/${id}`, payload)
  return res.data
}
export const deleteInbound = async (id: number): Promise<DeleteMutationResponse> => {
  const res = await api.delete<DeleteMutationResponse>(`/api/xray/inbounds/${id}`)
  return res.data
}
export const reconcileInboundNodes = async (): Promise<ReconcileNodesResponse> => {
  const res = await api.post<ReconcileNodesResponse>('/api/xray/inbounds/reconcile-nodes')
  return res.data
}

export const listLoadBalancers = async (): Promise<LoadBalancerRecord[]> => {
  const res = await api.get<{ load_balancers: LoadBalancerRecord[] }>('/api/xray/load-balancers')
  return res.data.load_balancers ?? []
}
export const createLoadBalancer = async (
  payload: Omit<LoadBalancerRecord, 'id' | 'created_at' | 'updated_at'>
): Promise<LoadBalancerRecord> => {
  const res = await api.post<LoadBalancerRecord>('/api/xray/load-balancers', payload)
  return res.data
}
export const updateLoadBalancer = async (
  id: number,
  payload: Omit<LoadBalancerRecord, 'id' | 'created_at' | 'updated_at'>
): Promise<LoadBalancerRecord> => {
  const res = await api.put<LoadBalancerRecord>(`/api/xray/load-balancers/${id}`, payload)
  return res.data
}
export const deleteLoadBalancer = async (id: number): Promise<void> => {
  await api.delete(`/api/xray/load-balancers/${id}`)
}
export const previewServerRouting = async (serverId: number): Promise<CompiledXrayRouting> => {
  const res = await api.get<CompiledXrayRouting>(`/api/servers/${serverId}/xray-routing-preview`)
  return res.data
}

// --- REALITY Domain Pool ---
export const listRealityDomains = async (): Promise<RealityDomainRecord[]> => {
  const res = await api.get<{ domains: RealityDomainRecord[] }>('/api/reality/domains')
  return res.data.domains ?? []
}
export const createRealityDomain = async (payload: {
  domain: string
  region_hint: string
  category: string
  enabled: boolean
}): Promise<RealityDomainRecord> => {
  const res = await api.post<RealityDomainRecord>('/api/reality/domains', payload)
  return res.data
}
export const updateRealityDomain = async (
  id: number,
  payload: { domain: string; region_hint: string; category: string; enabled: boolean }
): Promise<RealityDomainRecord> => {
  const res = await api.put<RealityDomainRecord>(`/api/reality/domains/${id}`, payload)
  return res.data
}
export const deleteRealityDomain = async (id: number): Promise<void> => {
  await api.delete(`/api/reality/domains/${id}`)
}
export const probeRealityDomains = async (payload: {
  server_id?: number | null
  domain_ids?: number[]
  concurrency: number
  timeout_ms: number
}): Promise<RealityProbeResult[]> => {
  const res = await api.post<{ results: RealityProbeResult[] }>(
    '/api/reality/domains/probe',
    payload
  )
  return res.data.results ?? []
}

// --- ACME Certificates ---
export const listCertificates = async (): Promise<CertificateRecord[]> => {
  const res = await api.get<{ certificates: CertificateRecord[] }>('/api/acme/certificates')
  return res.data.certificates ?? []
}
export const createCertificate = async (payload: ACMECertPayload): Promise<CertificateRecord> => {
  const res = await api.post<CertificateRecord>('/api/acme/certificates', payload)
  return res.data
}
export const updateCertificate = async (
  id: number,
  payload: ACMECertPayload
): Promise<CertificateRecord> => {
  const res = await api.put<CertificateRecord>(`/api/acme/certificates/${id}`, payload)
  return res.data
}
export const deleteCertificate = async (id: number): Promise<void> => {
  await api.delete(`/api/acme/certificates/${id}`)
}
export const issueCertificate = async (id: number): Promise<CertificateRecord> => {
  const res = await api.post<CertificateRecord>(`/api/acme/certificates/${id}/issue`)
  return res.data
}
export const renewCertificate = async (id: number): Promise<CertificateRecord> => {
  const res = await api.post<CertificateRecord>(`/api/acme/certificates/${id}/renew`)
  return res.data
}
export const deployCertificate = async (id: number): Promise<{ deployed: number }> => {
  const res = await api.post<{ deployed: number }>(`/api/acme/certificates/${id}/deploy`)
  return res.data
}
export const scanFingerprints = async (
  targets: FingerprintCheckTarget[]
): Promise<FingerprintCheckResult[]> => {
  const res = await api.post<{ results: FingerprintCheckResult[] }>(
    '/api/acme/fingerprints/scan',
    { targets }
  )
  return res.data.results ?? []
}

// --- User Exits & Self-Service Routed Exits ---
export const listAdminUserExits = async (username?: string): Promise<UserExitRecord[]> => {
  const res = await api.get<{ user_exits: UserExitRecord[] }>('/api/admin/user-exits', {
    params: username ? { username } : undefined,
  })
  return res.data.user_exits ?? []
}
export const createAdminUserExit = async (
  payload: UserExitUpsertPayload
): Promise<UserExitRecord> => {
  const res = await api.post<UserExitRecord>('/api/admin/user-exits', payload)
  return res.data
}
export const updateAdminUserExit = async (
  id: number,
  payload: UserExitUpsertPayload
): Promise<UserExitRecord> => {
  const res = await api.put<UserExitRecord>(`/api/admin/user-exits/${id}`, payload)
  return res.data
}
export const deleteAdminUserExit = async (id: number): Promise<DeleteMutationResponse> => {
  const res = await api.delete<DeleteMutationResponse>(`/api/admin/user-exits/${id}`)
  return res.data
}
export const batchParseUserExits = async (
  text: string,
  knownUsers?: string[]
): Promise<ParsedUserExitLine[]> => {
  const res = await api.post<{ items: ParsedUserExitLine[] }>('/api/admin/user-exits/batch-parse', {
    text,
    known_users: knownUsers ?? [],
  })
  return res.data.items ?? []
}
export const batchImportUserExits = async (payload: {
  items: ParsedUserExitLine[]
  server_id?: number | null
  silent_bind: boolean
}): Promise<BatchImportUserExitsResponse> => {
  const res = await api.post<BatchImportUserExitsResponse>(
    '/api/admin/user-exits/batch-import',
    payload
  )
  return res.data
}

export const listMyRoutedExits = async (): Promise<UserExitRecord[]> => {
  const res = await api.get<{ routed_exits: UserExitRecord[] }>('/api/user/routed-exits')
  return res.data.routed_exits ?? []
}
export const createMyRoutedExit = async (
  payload: UserExitUpsertPayload
): Promise<UserExitRecord> => {
  const res = await api.post<UserExitRecord>('/api/user/routed-exits', payload)
  return res.data
}
export const updateMyRoutedExit = async (
  id: number,
  payload: UserExitUpsertPayload
): Promise<UserExitRecord> => {
  const res = await api.put<UserExitRecord>(`/api/user/routed-exits/${id}`, payload)
  return res.data
}
export const deleteMyRoutedExit = async (id: number): Promise<DeleteMutationResponse> => {
  const res = await api.delete<DeleteMutationResponse>(`/api/user/routed-exits/${id}`)
  return res.data
}

// --- Legacy Migration & Remote Inbound Scan/Claim ---
export const uploadLegacyDB = async (file: File): Promise<MigrationPreview> => {
  const form = new FormData()
  form.append('file', file)
  const res = await api.post<MigrationPreview>('/api/admin/migrate/mmw/upload', form)
  return res.data
}
export const previewLegacyDB = async (fileId: string): Promise<MigrationPreview> => {
  const res = await api.post<MigrationPreview>('/api/admin/migrate/mmw/preview', { file_id: fileId })
  return res.data
}
export const executeLegacyMigration = async (payload: {
  file_id: string
  target_package_id?: number
}): Promise<MigrationResult> => {
  const res = await api.post<MigrationResult>('/api/admin/migrate/mmw/execute', payload)
  return res.data
}
export const scanRemoteInbounds = async (
  serverId: number,
  includeUsers: boolean
): Promise<ScanCandidate[]> => {
  const res = await api.post<{ candidates: ScanCandidate[] }>(
    `/api/servers/${serverId}/inbounds/scan`,
    { include_users: includeUsers, timeout_sec: 20 }
  )
  return res.data.candidates ?? []
}
export const claimRemoteInbounds = async (
  serverId: number,
  inbounds: ScanCandidate[]
): Promise<ClaimInboundsResponse> => {
  const res = await api.post<ClaimInboundsResponse>(
    `/api/servers/${serverId}/inbounds/claim`,
    { inbounds }
  )
  return res.data
}

// --- Packages & Carpooling ---
export const listAdminPackages = async (includeDisabled = true): Promise<PackageRecord[]> => {
  const res = await api.get<{ packages: PackageRecord[] }>('/api/admin/packages', {
    params: { include_disabled: includeDisabled },
  })
  return res.data.packages ?? []
}
export const createAdminPackage = async (
  payload: Omit<PackageRecord, 'id' | 'created_at' | 'updated_at'>
): Promise<PackageRecord> => {
  const res = await api.post<PackageRecord>('/api/admin/packages', payload)
  return res.data
}
export const updateAdminPackage = async (
  id: number,
  payload: Omit<PackageRecord, 'id' | 'created_at' | 'updated_at'>
): Promise<PackageRecord> => {
  const res = await api.put<PackageRecord>(`/api/admin/packages/${id}`, payload)
  return res.data
}
export const deleteAdminPackage = async (id: number): Promise<void> => {
  await api.delete(`/api/admin/packages/${id}`)
}
export const enforcePackages = async (): Promise<EnforceReport> => {
  const res = await api.post<EnforceReport>('/api/admin/packages/enforce')
  return res.data
}
export const listPackageNodes = async (packageId: number): Promise<InboundNodeInfo[]> => {
  const res = await api.get<{ nodes: InboundNodeInfo[] }>(`/api/admin/packages/${packageId}/nodes`)
  return res.data.nodes ?? []
}
export const setPackageNodes = async (
  packageId: number,
  nodes: PackageNodeSetting[]
): Promise<InboundNodeInfo[]> => {
  const res = await api.put<{ nodes: InboundNodeInfo[] }>(`/api/admin/packages/${packageId}/nodes`, {
    nodes,
  })
  return res.data.nodes ?? []
}

export const listAdminUserPackages = async (username?: string): Promise<UserPackageRecord[]> => {
  const res = await api.get<{ user_packages: UserPackageRecord[] }>('/api/admin/user-packages', {
    params: username ? { username } : undefined,
  })
  return res.data.user_packages ?? []
}
export const bindUserPackage = async (
  payload: BindUserPackagePayload
): Promise<UserPackageRecord> => {
  const res = await api.post<UserPackageRecord>('/api/admin/user-packages', payload)
  return res.data
}
export const updateUserPackage = async (
  id: number,
  payload: UpdateUserPackagePayload
): Promise<UserPackageRecord> => {
  const res = await api.put<UserPackageRecord>(`/api/admin/user-packages/${id}`, payload)
  return res.data
}
export const renewUserPackage = async (
  id: number,
  payload: { add_days: number; add_traffic_bytes: number; reset_usage: boolean }
): Promise<UserPackageRecord> => {
  const res = await api.post<UserPackageRecord>(`/api/admin/user-packages/${id}/renew`, payload)
  return res.data
}
export const deleteUserPackage = async (id: number): Promise<void> => {
  await api.delete(`/api/admin/user-packages/${id}`)
}

export const listMyPackages = async (): Promise<UserPackageRecord[]> => {
  const res = await api.get<{ packages: UserPackageRecord[] }>('/api/user/packages')
  return res.data.packages ?? []
}
export const getMyPackageNodes = async (id: number): Promise<SubscriptionBundle> => {
  const res = await api.get<SubscriptionBundle>(`/api/user/packages/${id}/nodes`)
  return res.data
}

// --- RateLimit & SpeedMonitor ---
export const listRateLimitRules = async (
  scope?: string,
  scopeId?: number
): Promise<RateLimitRule[]> => {
  const res = await api.get<{ rules: RateLimitRule[] }>('/api/admin/ratelimit/rules', {
    params: {
      ...(scope ? { scope } : {}),
      ...(scopeId !== undefined ? { scope_id: scopeId } : {}),
    },
  })
  return res.data.rules ?? []
}
export const createRateLimitRule = async (
  payload: Omit<RateLimitRule, 'id' | 'created_at' | 'updated_at'>
): Promise<RateLimitRule> => {
  const res = await api.post<RateLimitRule>('/api/admin/ratelimit/rules', payload)
  return res.data
}
export const updateRateLimitRule = async (
  id: number,
  payload: Omit<RateLimitRule, 'id' | 'created_at' | 'updated_at'>
): Promise<RateLimitRule> => {
  const res = await api.put<RateLimitRule>(`/api/admin/ratelimit/rules/${id}`, payload)
  return res.data
}
export const deleteRateLimitRule = async (id: number): Promise<void> => {
  await api.delete(`/api/admin/ratelimit/rules/${id}`)
}
export const listActiveTempLimits = async (): Promise<ActiveTempLimit[]> => {
  const res = await api.get<{ active_limits: ActiveTempLimit[] }>('/api/admin/ratelimit/active')
  return res.data.active_limits ?? []
}
export const releaseTempLimit = async (userPackageId: number): Promise<RateLimitAudit> => {
  const res = await api.post<RateLimitAudit>('/api/admin/ratelimit/release', {
    user_package_id: userPackageId,
  })
  return res.data
}
export const pushRateLimits = async (payload: {
  user_package_id?: number
  package_id?: number
}): Promise<void> => {
  await api.post('/api/admin/ratelimit/push', payload)
}
export const listRateLimitAudits = async (params?: {
  user_package_id?: number
  username?: string
  limit?: number
  offset?: number
}): Promise<{ audits: RateLimitAudit[]; total: number }> => {
  const res = await api.get<{ audits: RateLimitAudit[]; total: number }>(
    '/api/admin/ratelimit/audits',
    { params }
  )
  return { audits: res.data.audits ?? [], total: res.data.total ?? 0 }
}

// --- Redeem Codes ---
export const listRedeemCodes = async (params?: {
  batch_tag?: string
  limit?: number
  offset?: number
}): Promise<{ codes: RedeemCodeRecord[]; total: number }> => {
  const res = await api.get<{ codes: RedeemCodeRecord[]; total: number }>(
    '/api/admin/redeem-codes',
    { params }
  )
  return { codes: res.data.codes ?? [], total: res.data.total ?? 0 }
}
export const generateRedeemCodes = async (
  payload: GenerateRedeemCodesPayload
): Promise<{ codes: RedeemCodeRecord[]; count: number }> => {
  const res = await api.post<{ codes: RedeemCodeRecord[]; count: number }>(
    '/api/admin/redeem-codes',
    payload
  )
  return res.data
}
export const setRedeemCodeEnabled = async (id: number, enabled: boolean): Promise<void> => {
  await api.put(`/api/admin/redeem-codes/${id}`, { enabled })
}
export const deleteRedeemCode = async (id: number): Promise<void> => {
  await api.delete(`/api/admin/redeem-codes/${id}`)
}
export const redeemUserCode = async (payload: {
  code: string
  user_package_id?: number
  label?: string
}): Promise<RedeemResult> => {
  const res = await api.post<RedeemResult>('/api/user/redeem', payload)
  return res.data
}

// --- Traffic Dashboard (4 Views) & 8D Ledger ---
function cleanLedgerParams(f: LedgerFilter): Record<string, string | number> {
  const out: Record<string, string | number> = { dimension: f.dimension }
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
  return out
}

export const getDashboardOverview = async (params: {
  start_date?: string
  end_date?: string
  server_id?: number
}): Promise<OverviewView> => {
  const res = await api.get<OverviewView>('/api/traffic-dashboard/overview', { params })
  return res.data
}
export const getQuotaForecast = async (lookbackDays = 14): Promise<QuotaForecastView> => {
  const res = await api.get<QuotaForecastView>('/api/traffic-dashboard/quota-forecast', {
    params: { lookback_days: lookbackDays },
  })
  return res.data
}
export const getRenewalCalendar = async (days = 60): Promise<RenewalCalendarView> => {
  const res = await api.get<RenewalCalendarView>('/api/traffic-dashboard/renewal-calendar', {
    params: { days },
  })
  return res.data
}
export const getNodeTreemap = async (params: {
  start_date?: string
  end_date?: string
  server_id?: number
}): Promise<NodeTreemapView> => {
  const res = await api.get<NodeTreemapView>('/api/traffic-dashboard/node-treemap', { params })
  return res.data
}

export const queryAdminLedger = async (filter: LedgerFilter): Promise<LedgerPage> => {
  const res = await api.get<LedgerPage>('/api/traffic-ledger', {
    params: cleanLedgerParams(filter),
  })
  return res.data
}
export const queryUserLedger = async (filter: LedgerFilter): Promise<LedgerPage> => {
  const res = await api.get<LedgerPage>('/api/user/traffic-ledger', {
    params: cleanLedgerParams(filter),
  })
  return res.data
}
export async function downloadLedgerCSV(filter: LedgerFilter, isAdmin: boolean): Promise<void> {
  const endpoint = isAdmin ? '/api/traffic-ledger/export.csv' : '/api/user/traffic-ledger/export.csv'
  const res = await api.get<Blob>(endpoint, {
    params: cleanLedgerParams(filter),
    responseType: 'blob',
  })
  const url = URL.createObjectURL(res.data)
  const link = document.createElement('a')
  link.href = url
  link.download = `traffic-ledger-${filter.dimension}.csv`
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(url)
}

// --- Formatting & Clipboard Helpers ---
export function formatBytes(bytes: number, unit: 1000 | 1024 = 1024): string {
  if (!Number.isFinite(bytes) || bytes === 0) return '0 B'
  const negative = bytes < 0
  let value = Math.abs(bytes)
  const suffixes =
    unit === 1000
      ? ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
      : ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  let idx = 0
  while (value >= unit && idx < suffixes.length - 1) {
    value /= unit
    idx++
  }
  const formatted =
    idx === 0 ? `${Math.round(value)}` : value >= 100 ? value.toFixed(1) : value.toFixed(2)
  return `${negative ? '-' : ''}${formatted} ${suffixes[idx]}`
}

export function formatBps(bps: number): string {
  if (!Number.isFinite(bps) || bps <= 0) return '0 bps'
  if (bps >= 1_000_000_000) return `${(bps / 1_000_000_000).toFixed(2)} Gbps`
  if (bps >= 1_000_000) return `${(bps / 1_000_000).toFixed(2)} Mbps`
  if (bps >= 1_000) return `${(bps / 1_000).toFixed(1)} Kbps`
  return `${Math.round(bps)} bps`
}

export function formatDateTime(value?: string | null): string {
  if (!value) return '—'
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value
  return d.toLocaleString('zh-CN', { hour12: false })
}

export function formatDateShort(value?: string | null): string {
  if (!value) return '—'
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value
  return d.toISOString().slice(0, 10)
}

export async function copyToClipboard(text: string, label = '内容'): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    toast.success(`已复制${label}`)
  } catch {
    toast.error(`复制${label}失败，请手动选择复制`)
  }
}

export function getDaysAgoISO(days: number): string {
  const d = new Date()
  d.setUTCDate(d.getUTCDate() - days)
  return d.toISOString().slice(0, 10)
}

export function gibToBytes(gib: number): number {
  if (!Number.isFinite(gib) || gib <= 0) return 0
  return Math.round(gib * 1024 * 1024 * 1024)
}

export function bytesToGiB(bytes: number): number {
  if (!Number.isFinite(bytes) || bytes <= 0) return 0
  return Number((bytes / (1024 * 1024 * 1024)).toFixed(2))
}
