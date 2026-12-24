import { api } from '@/lib/api'

export interface FederationIdentity {
  public_key: string
  protocol: string
  updated_at: string
}

export interface FederationShare {
  id: number
  name: string
  share_type: 'server' | 'package'
  server_id: number
  package_id?: number
  fixed_inbound_prefix: string
  token_prefix: string
  traffic_limit_bytes: number
  traffic_used_up: number
  traffic_used_down: number
  reset_cycle: string
  reset_day: number
  server_multiplier: number
  max_up_mbps: number
  max_down_mbps: number
  max_inbounds: number
  port_start: number
  port_end: number
  allowed_protocols: string[]
  enabled: boolean
  revoked_at?: string
  last_seen_at?: string
  remark: string
  inbound_count: number
  created_at: string
}

export interface FederationPeer {
  id: number
  name: string
  owner_url: string
  token_prefix: string
  fixed_inbound_prefix: string
  owner_pub_key?: string
  is_federated: boolean
  sync_enabled: boolean
  status: string
  last_error?: string
  last_sync_at?: string
  last_status_json?: string
  created_at: string
}

export interface FederationInbound {
  id?: number
  share_id?: number
  tag: string
  protocol: string
  transport: string
  security: string
  listen?: string
  port: number
  enabled?: boolean
  remark?: string
}

export interface FederationTrafficSummary {
  share_name: string
  share_type: string
  fixed_inbound_prefix: string
  traffic_limit_bytes: number
  traffic_used_up: number
  traffic_used_down: number
  traffic_billed_bytes: number
  remaining_bytes: number
  server_multiplier: number
  max_up_mbps: number
  max_down_mbps: number
  max_inbounds: number
  current_inbounds: number
  port_start: number
  port_end: number
  allowed_protocols: string[]
  enabled: boolean
  revoked: boolean
  is_federated: boolean
}

export const getFedIdentity = async (): Promise<FederationIdentity> =>
  (await api.get<FederationIdentity>('/api/admin/federation/identity')).data

export const listFedShares = async (): Promise<FederationShare[]> =>
  (await api.get<{ shares: FederationShare[] }>('/api/admin/federation/shares')).data.shares ?? []

export const createFedShare = async (payload: {
  name: string
  share_type: 'server' | 'package'
  server_id: number
  fixed_inbound_prefix: string
  traffic_limit_bytes: number
  reset_cycle: string
  server_multiplier: number
  max_up_mbps: number
  max_down_mbps: number
  max_inbounds: number
  port_start: number
  port_end: number
  allowed_protocols: string[]
  remark: string
}): Promise<{ share: FederationShare; token: string }> =>
  (await api.post<{ share: FederationShare; token: string }>('/api/admin/federation/shares', payload)).data

export const revokeFedShare = async (id: number, cleanup_inbounds: boolean) =>
  (await api.post(`/api/admin/federation/shares/${id}/revoke`, { cleanup_inbounds })).data

export const cleanupFedShareInbounds = async (id: number) =>
  (await api.post(`/api/admin/federation/shares/${id}/cleanup`)).data

export const deleteFedShare = async (id: number) =>
  (await api.delete(`/api/admin/federation/shares/${id}`)).data

export const listFedPeers = async (): Promise<FederationPeer[]> =>
  (await api.get<{ peers: FederationPeer[] }>('/api/admin/federation/peers')).data.peers ?? []

export const createFedPeer = async (payload: {
  name: string
  owner_url: string
  token: string
  fixed_inbound_prefix: string
  sync_enabled: boolean
}): Promise<FederationPeer> =>
  (await api.post<FederationPeer>('/api/admin/federation/peers', payload)).data

export const syncFedPeer = async (id: number): Promise<FederationPeer> =>
  (await api.post<FederationPeer>(`/api/admin/federation/peers/${id}/sync`)).data

export const deleteFedPeer = async (id: number) =>
  (await api.delete(`/api/admin/federation/peers/${id}`)).data

export const listPeerInbounds = async (peerId: number): Promise<FederationInbound[]> =>
  (await api.get<{ inbounds: FederationInbound[] }>(`/api/admin/federation/peers/${peerId}/inbounds`)).data.inbounds ?? []

export const upsertPeerInbound = async (peerId: number, inb: FederationInbound, isEdit: boolean) =>
  isEdit
    ? (await api.put<FederationInbound>(`/api/admin/federation/peers/${peerId}/inbounds`, inb)).data
    : (await api.post<FederationInbound>(`/api/admin/federation/peers/${peerId}/inbounds`, inb)).data

export const deletePeerInbound = async (peerId: number, tag: string) =>
  (await api.delete(`/api/admin/federation/peers/${peerId}/inbounds`, { params: { tag } })).data

export const getPeerTraffic = async (peerId: number): Promise<FederationTrafficSummary> =>
  (await api.get<FederationTrafficSummary>(`/api/admin/federation/peers/${peerId}/traffic`)).data

export function formatFedBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '无限'
  if (bytes === 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)))
  return `${(bytes / 1024 ** i).toFixed(i === 0 ? 0 : 2)} ${units[i]}`
}
