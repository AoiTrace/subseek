import { api } from '@/lib/api'

export interface MCPConfig {
  enabled: boolean
  server_name: string
  session_ttl_sec: number
  active_sessions: number
}

export interface ScopeMeta {
  scope: string
  description: string
  category: string
}

export interface APIToken {
  id: number
  name: string
  token_prefix: string
  scopes: string[]
  allowed_ips: string[]
  expires_at?: string
  revoked_at?: string
  last_used_at?: string
  last_used_ip?: string
  created_at: string
}

export interface MCPSnippets {
  endpoint: string
  claude_code: Record<string, unknown>
  cursor: Record<string, unknown>
  codex_toml: string
}

export const getMCPConfig = async (): Promise<MCPConfig> =>
  (await api.get<MCPConfig>('/api/admin/mcp/config')).data

export const updateMCPConfig = async (payload: Partial<MCPConfig>): Promise<MCPConfig> =>
  (await api.put<MCPConfig>('/api/admin/mcp/config', payload)).data

export const listMCPScopes = async (): Promise<ScopeMeta[]> =>
  (await api.get<{ scopes: ScopeMeta[] }>('/api/admin/mcp/scopes')).data.scopes ?? []

export const getMCPSnippets = async (): Promise<MCPSnippets> =>
  (await api.get<MCPSnippets>('/api/admin/mcp/snippets')).data

export const listAPITokens = async (): Promise<APIToken[]> =>
  (await api.get<{ tokens: APIToken[] }>('/api/admin/api-tokens')).data.tokens ?? []

export const createAPIToken = async (payload: {
  name: string
  scopes: string[]
  allowed_ips: string[]
  expiry_days: number
}): Promise<{ token: APIToken; raw_token: string }> =>
  (await api.post<{ token: APIToken; raw_token: string }>('/api/admin/api-tokens', payload)).data

export const revokeAPIToken = async (id: number) =>
  (await api.post(`/api/admin/api-tokens/${id}/revoke`)).data

export const deleteAPIToken = async (id: number) =>
  (await api.delete(`/api/admin/api-tokens/${id}`)).data
