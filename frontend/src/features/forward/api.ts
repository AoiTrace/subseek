import { api } from '@/lib/api'
import type {
  ChainIperf3Report,
  ChainProbeReport,
  ChainRecord,
  ChainResourcesResponse,
  ChainUpsertRequest,
  DNSBindRequest,
  DNSVerifyResult,
  LinkTestRecord,
  RealIPMode,
  RuleRecord,
  TopologyValidationReport,
  TunnelRecord,
  UserQuotaResponse,
  UserRuleUpsertRequest,
} from './types'

// --- Admin API ---

export async function getForwardResources(): Promise<ChainResourcesResponse> {
  const res = await api.get<ChainResourcesResponse>('/api/admin/forward/resources')
  return res.data
}

export async function listForwardChains(): Promise<ChainRecord[]> {
  const res = await api.get<{ chains: ChainRecord[] }>('/api/admin/forward/chains')
  return res.data.chains ?? []
}

export async function getForwardChain(id: string): Promise<ChainRecord> {
  const res = await api.get<ChainRecord>(`/api/admin/forward/chains/${encodeURIComponent(id)}`)
  return res.data
}

export async function validateForwardChain(
  payload: ChainUpsertRequest,
  chainId?: string
): Promise<TopologyValidationReport> {
  const res = await api.post<TopologyValidationReport>(
    '/api/admin/forward/chains/validate',
    payload,
    { params: chainId ? { chain_id: chainId } : undefined }
  )
  return res.data
}

export async function createForwardChain(
  payload: ChainUpsertRequest
): Promise<{ chain: ChainRecord; validation: TopologyValidationReport }> {
  const res = await api.post<{ chain: ChainRecord; validation: TopologyValidationReport }>(
    '/api/admin/forward/chains',
    payload
  )
  return res.data
}

export async function updateForwardChain(
  id: string,
  payload: ChainUpsertRequest
): Promise<{ chain: ChainRecord; validation: TopologyValidationReport }> {
  const res = await api.put<{ chain: ChainRecord; validation: TopologyValidationReport }>(
    `/api/admin/forward/chains/${encodeURIComponent(id)}`,
    payload
  )
  return res.data
}

export async function deleteForwardChain(id: string): Promise<void> {
  await api.delete(`/api/admin/forward/chains/${encodeURIComponent(id)}`)
}

export async function syncForwardChain(id: string): Promise<ChainRecord> {
  const res = await api.post<ChainRecord>(`/api/admin/forward/chains/${encodeURIComponent(id)}/sync`)
  return res.data
}

export async function bindChainDNS(id: string, payload: DNSBindRequest): Promise<ChainRecord> {
  const res = await api.post<ChainRecord>(
    `/api/admin/forward/chains/${encodeURIComponent(id)}/dns`,
    payload
  )
  return res.data
}

export async function verifyChainDNS(id: string): Promise<DNSVerifyResult> {
  const res = await api.post<DNSVerifyResult>(
    `/api/admin/forward/chains/${encodeURIComponent(id)}/dns/verify`
  )
  return res.data
}

export async function syncChainDNS(id: string): Promise<ChainRecord> {
  const res = await api.post<ChainRecord>(
    `/api/admin/forward/chains/${encodeURIComponent(id)}/dns/sync`
  )
  return res.data
}

export async function probeChain(
  id: string,
  payload?: { samples?: number; timeout_ms?: number }
): Promise<ChainProbeReport> {
  const res = await api.post<ChainProbeReport>(
    `/api/admin/forward/chains/${encodeURIComponent(id)}/probe`,
    payload ?? {}
  )
  return res.data
}

export async function runChainIperf3(
  id: string,
  payload?: { hop_id?: string; duration_sec?: number; streams?: number; reverse?: boolean }
): Promise<ChainIperf3Report> {
  const res = await api.post<ChainIperf3Report>(
    `/api/admin/forward/chains/${encodeURIComponent(id)}/iperf3`,
    payload ?? {}
  )
  return res.data
}

export async function listChainLinkTests(id: string, limit = 30): Promise<LinkTestRecord[]> {
  const res = await api.get<{ tests: LinkTestRecord[] }>(
    `/api/admin/forward/chains/${encodeURIComponent(id)}/tests`,
    { params: { limit } }
  )
  return res.data.tests ?? []
}

export async function listAdminForwardRules(params?: {
  chain_id?: string
  owner?: string
  server_id?: number
}): Promise<RuleRecord[]> {
  const res = await api.get<{ rules: RuleRecord[] }>('/api/admin/forward/rules', { params })
  return res.data.rules ?? []
}

export async function listAdminForwardTunnels(chainId?: string): Promise<TunnelRecord[]> {
  const res = await api.get<{ tunnels: TunnelRecord[] }>('/api/admin/forward/tunnels', {
    params: chainId ? { chain_id: chainId } : undefined,
  })
  return res.data.tunnels ?? []
}

// --- User /my-forward API ---

export async function getUserForwardQuota(): Promise<UserQuotaResponse> {
  const res = await api.get<UserQuotaResponse>('/api/user/forward/quota')
  return res.data
}

export async function listUserForwardRules(): Promise<RuleRecord[]> {
  const res = await api.get<{ rules: RuleRecord[] }>('/api/user/forward/rules')
  return res.data.rules ?? []
}

export async function createUserForwardRule(payload: UserRuleUpsertRequest): Promise<RuleRecord> {
  const res = await api.post<RuleRecord>('/api/user/forward/rules', payload)
  return res.data
}

export async function updateUserForwardRule(
  id: string,
  payload: UserRuleUpsertRequest
): Promise<RuleRecord> {
  const res = await api.put<RuleRecord>(
    `/api/user/forward/rules/${encodeURIComponent(id)}`,
    payload
  )
  return res.data
}

export async function deleteUserForwardRule(id: string): Promise<void> {
  await api.delete(`/api/user/forward/rules/${encodeURIComponent(id)}`)
}

// --- Formatters ---

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let idx = 0
  let v = bytes
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return `${v >= 100 || idx === 0 ? v.toFixed(0) : v.toFixed(2)} ${units[idx]}`
}

export function formatPortRange(port: number, end?: number): string {
  if (end && end > port) return `${port}-${end}`
  return String(port)
}

export function realIPLabel(mode?: RealIPMode | ''): string {
  switch (mode) {
    case 'proxy_v1':
      return 'PROXY v1'
    case 'proxy_v2':
      return 'PROXY v2'
    case 'toa':
      return 'TOA'
    default:
      return '关闭'
  }
}

export function latencyBadgeTone(p95Ms: number, ok: boolean): string {
  if (!ok) return 'bg-destructive/15 text-destructive border-destructive/30'
  if (p95Ms <= 60) return 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 border-emerald-500/30'
  if (p95Ms <= 160) return 'bg-amber-500/15 text-amber-600 dark:text-amber-400 border-amber-500/30'
  return 'bg-rose-500/15 text-rose-600 dark:text-rose-400 border-rose-500/30'
}
