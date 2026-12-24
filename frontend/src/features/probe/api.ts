import { useQuery } from '@tanstack/react-query'
import axios from 'axios'
import { api } from '@/lib/api'
import type {
  GFWEventRecord,
  GFWStateRecord,
  InsightsResponse,
  NetcheckRunSummary,
  OverviewResponse,
  PortalSettings,
  PortalSettingsUpdate,
  ProbeSeriesResponse,
  PublicProbeMode,
  PublicProbeServer,
  RotateTokenResponse,
  SeriesWindow,
} from './types'

const publicHttp = axios.create({
  baseURL: api.defaults.baseURL,
  withCredentials: false,
})

function buildPublicHeaders(probeToken?: string): Record<string, string> | undefined {
  const trimmed = probeToken?.trim()
  if (!trimmed) return undefined
  return { 'X-Subseek-Probe-Token': trimmed }
}

/**
 * Unauthenticated query hook for login.tsx stealth disguise guard.
 * Never triggers 401 auth store resets.
 */
export function useProbeModeQuery() {
  return useQuery({
    queryKey: ['public-probe-mode'],
    queryFn: async () => {
      const res = await publicHttp.get<PublicProbeMode>('/api/public/probe-mode')
      return res.data
    },
    staleTime: 60 * 1000,
    retry: 1,
  })
}

export async function fetchPublicProbeServers(probeToken?: string): Promise<{
  servers: PublicProbeServer[]
  updated_at: string
}> {
  const res = await publicHttp.get<{ servers: PublicProbeServer[]; updated_at: string }>(
    '/api/public/probe-servers',
    { headers: buildPublicHeaders(probeToken) }
  )
  return res.data
}

export async function fetchPublicProbeSeries(
  serverId: number,
  window: SeriesWindow,
  probeToken?: string
): Promise<ProbeSeriesResponse> {
  const res = await publicHttp.get<ProbeSeriesResponse>('/api/public/probe-series', {
    params: { server_id: serverId, window },
    headers: buildPublicHeaders(probeToken),
  })
  return res.data
}

export function openProbeWebSocket(options: {
  probeToken?: string
  onSnapshot: (servers: PublicProbeServer[], timestamp: string) => void
  onStatus?: (connected: boolean) => void
}): () => void {
  const base = (api.defaults.baseURL || window.location.origin).replace(/^http/i, 'ws').replace(/\/$/, '')
  const url = `${base}/api/public/probe-ws`
  const token = options.probeToken?.trim()
  const protocols = token ? [`subseek-probe-token.${token}`] : ['subseek-probe']

  let closed = false
  let ws: WebSocket | null = null
  let timer: number | undefined

  const connect = () => {
    if (closed) return
    try {
      ws = new WebSocket(url, protocols)
    } catch {
      options.onStatus?.(false)
      timer = window.setTimeout(connect, 5000)
      return
    }

    ws.onopen = () => {
      options.onStatus?.(true)
    }
    ws.onmessage = (evt) => {
      try {
        const msg = JSON.parse(String(evt.data)) as {
          type?: string
          timestamp?: string
          servers?: PublicProbeServer[]
        }
        if (Array.isArray(msg.servers)) {
          options.onSnapshot(msg.servers, msg.timestamp ?? new Date().toISOString())
        }
      } catch {
        // Ignore malformed frames
      }
    }
    ws.onerror = () => {
      options.onStatus?.(false)
    }
    ws.onclose = () => {
      options.onStatus?.(false)
      if (!closed) {
        timer = window.setTimeout(connect, 5000)
      }
    }
  }

  connect()
  return () => {
    closed = true
    if (timer !== undefined) window.clearTimeout(timer)
    if (ws) ws.close()
  }
}

// --- Admin Probe Center APIs ---

export async function getProbeOverview(): Promise<OverviewResponse> {
  const res = await api.get<OverviewResponse>('/api/admin/probe-center/overview')
  return res.data
}

export async function getProbeInsights(): Promise<InsightsResponse> {
  const res = await api.get<InsightsResponse>('/api/admin/probe-center/insights')
  return res.data
}

export async function getProbeSeries(
  serverId: number,
  window: SeriesWindow
): Promise<ProbeSeriesResponse> {
  const res = await api.get<ProbeSeriesResponse>('/api/admin/probe-center/series', {
    params: { server_id: serverId, window },
  })
  return res.data
}

export async function updateProbeSettings(patch: PortalSettingsUpdate): Promise<{
  settings: PortalSettings
  scheduler_running: boolean
  ws_clients: number
}> {
  const res = await api.put('/api/admin/probe-center/settings', patch)
  return res.data
}

export async function rotateProbeToken(): Promise<RotateTokenResponse> {
  const res = await api.post<RotateTokenResponse>('/api/admin/probe-center/token/rotate')
  return res.data
}

export async function runProbeNetcheck(payload?: {
  server_id?: number
  run_cn_ping?: boolean
  run_return_route?: boolean
  run_media_unlock?: boolean
}): Promise<NetcheckRunSummary> {
  const res = await api.post<NetcheckRunSummary>('/api/admin/probe-center/netcheck', payload ?? {})
  return res.data
}

export async function ackProbeAlert(id: number): Promise<{ ok: boolean }> {
  const res = await api.post<{ ok: boolean }>(`/api/admin/probe-center/alerts/${id}/ack`)
  return res.data
}

export async function getProbeGFW(): Promise<{
  states: GFWStateRecord[]
  events: GFWEventRecord[]
}> {
  const res = await api.get('/api/admin/probe-center/gfw')
  return res.data
}
