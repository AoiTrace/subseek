import { api } from '@/lib/api'

export interface MeshConfig {
  enabled: boolean
  managed_process: boolean
  headscale_binary_path: string
  server_url: string
  listen_addr: string
  metrics_addr: string
  grpc_listen_addr: string
  base_domain: string
  ip_prefix_v4: string
  ip_prefix_v6: string
  derp_enabled: boolean
  derp_region_id: number
  derp_region_code: string
  derp_region_name: string
  derp_hostname: string
  derp_stun_port: number
  derp_port: number
  derp_ipv4: string
  derp_ipv6: string
  external_api_url: string
  has_external_api_key: boolean
  acl_policy_json: string
}

export interface MeshStatus {
  enabled: boolean
  managed_process: boolean
  mode: string
  binary_found: boolean
  binary_path?: string
  running: boolean
  pid?: number
  supervisor_on: boolean
  last_error?: string
  node_count: number
  key_count: number
  derp_map_url: string
}

export interface MeshPreAuthKey {
  id: number
  label: string
  user_name: string
  key_prefix: string
  reusable: boolean
  ephemeral: boolean
  tags: string[]
  expires_at?: string
  used_count: number
  revoked_at?: string
}

export interface MeshNode {
  id: number
  name: string
  given_name: string
  user_name: string
  ipv4: string
  ipv6: string
  approved: boolean
  routes: string[]
  approved_routes: string[]
  tags: string[]
  online: boolean
  expired: boolean
}

export const getMeshConfig = async (): Promise<MeshConfig> =>
  (await api.get<MeshConfig>('/api/admin/mesh/config')).data

export const updateMeshConfig = async (payload: Partial<MeshConfig> & { external_api_key?: string }): Promise<MeshConfig> =>
  (await api.put<MeshConfig>('/api/admin/mesh/config', payload)).data

export const getMeshStatus = async (): Promise<MeshStatus> =>
  (await api.get<MeshStatus>('/api/admin/mesh/status')).data

export const startMesh = async (): Promise<MeshStatus> =>
  (await api.post<MeshStatus>('/api/admin/mesh/start')).data

export const stopMesh = async (): Promise<MeshStatus> =>
  (await api.post<MeshStatus>('/api/admin/mesh/stop')).data

export const listMeshKeys = async (): Promise<MeshPreAuthKey[]> =>
  (await api.get<{ keys: MeshPreAuthKey[] }>('/api/admin/mesh/preauth-keys')).data.keys ?? []

export const createMeshKey = async (payload: {
  label: string
  user_name: string
  reusable: boolean
  ephemeral: boolean
  tags: string[]
  expiry_hours: number
}): Promise<{ key: MeshPreAuthKey; raw_key: string }> =>
  (await api.post<{ key: MeshPreAuthKey; raw_key: string }>('/api/admin/mesh/preauth-keys', payload)).data

export const revokeMeshKey = async (id: number) =>
  (await api.post(`/api/admin/mesh/preauth-keys/${id}/revoke`)).data

export const listMeshNodes = async (): Promise<MeshNode[]> =>
  (await api.get<{ nodes: MeshNode[] }>('/api/admin/mesh/nodes')).data.nodes ?? []

export const createMeshNode = async (payload: Partial<MeshNode> & { name: string }) =>
  (await api.post<MeshNode>('/api/admin/mesh/nodes', payload)).data

export const approveMeshNode = async (id: number, approved_routes?: string[]) =>
  (await api.post<MeshNode>(`/api/admin/mesh/nodes/${id}/approve`, { approved_routes })).data

export const expireMeshNode = async (id: number) =>
  (await api.post<MeshNode>(`/api/admin/mesh/nodes/${id}/expire`)).data

export const deleteMeshNode = async (id: number) =>
  (await api.delete(`/api/admin/mesh/nodes/${id}`)).data

export const validateMeshACL = async (acl_policy_json: string): Promise<{ valid: boolean; rule_count: number; errors?: string[] }> =>
  (await api.post('/api/admin/mesh/acl/validate', { acl_policy_json })).data

export const saveMeshACL = async (acl_policy_json: string) =>
  (await api.put('/api/admin/mesh/acl', { acl_policy_json })).data

export const buildJoinCommand = async (payload: {
  auth_key: string
  hostname: string
  advertise_tags: string[]
  accept_routes: boolean
  advertise_exit: boolean
}): Promise<{ command: string }> =>
  (await api.post<{ command: string }>('/api/admin/mesh/join-command', payload)).data
