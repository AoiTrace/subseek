import { api } from '@/lib/api'

export interface UserAPIToken {
  id: number
  name: string
  token_prefix: string
  scopes: string[]
  allowed_ips?: string[]
  expires_at?: string | null
  revoked_at?: string | null
  last_used_at?: string | null
  last_used_ip?: string
  created_at: string
}

export interface UserAPITokensListResponse {
  tokens: UserAPIToken[]
  allowed_scopes: string[]
  mcp_endpoint: string
  mcp_prompt: string
}

export interface UserAPITokenCreatePayload {
  name: string
  scopes: string[]
  expiry_days: number
  allowed_ips?: string[]
}

export interface UserAPITokenCreateResult {
  token: UserAPIToken
  raw_token: string
  mcp_endpoint?: string
  mcp_prompt?: string
}

export const SCOPE_LABELS: Record<string, string> = {
  'mcp:connect': '连接 MCP 服务 (/mcp)',
  'profile:read': '读取个人资料',
  'packages:read': '读取套餐与用量',
  'subscriptions:read': '读取订阅链接',
  'ledger:read': '读取 8 维流量账本',
  'servers:read': '读取服务器状态',
  'nodes:read': '读取节点列表',
  'exits:manage': '管理路由出站',
  'forward:manage': '管理自助转发',
}

export async function listUserAPITokens(): Promise<UserAPITokensListResponse> {
  const res = await api.get('/api/user/api-tokens')
  const raw = (res.data ?? {}) as Partial<UserAPITokensListResponse>
  return {
    tokens: Array.isArray(raw.tokens) ? raw.tokens : [],
    allowed_scopes: Array.isArray(raw.allowed_scopes)
      ? raw.allowed_scopes
      : ['mcp:connect', 'profile:read', 'packages:read', 'subscriptions:read'],
    mcp_endpoint:
      typeof raw.mcp_endpoint === 'string' && raw.mcp_endpoint.trim()
        ? raw.mcp_endpoint
        : getMCPEndpointURL(),
    mcp_prompt: typeof raw.mcp_prompt === 'string' ? raw.mcp_prompt : '',
  }
}

export async function createUserAPIToken(
  payload: UserAPITokenCreatePayload
): Promise<UserAPITokenCreateResult> {
  const res = await api.post('/api/user/api-tokens', payload)
  const raw = res.data as Record<string, unknown>
  const tokenObj = (raw.token ?? raw) as UserAPIToken
  const rawToken =
    typeof raw.raw_token === 'string' ? raw.raw_token : ''
  return {
    token: tokenObj,
    raw_token: rawToken,
    mcp_endpoint:
      typeof raw.mcp_endpoint === 'string' ? raw.mcp_endpoint : undefined,
    mcp_prompt: typeof raw.mcp_prompt === 'string' ? raw.mcp_prompt : undefined,
  }
}

export async function deleteUserAPIToken(id: number): Promise<void> {
  await api.delete(`/api/user/api-tokens/${id}`)
}

export function getMCPEndpointURL(override?: string): string {
  if (override && override.trim()) return override.trim()
  const base = (api.defaults.baseURL || window.location.origin).replace(
    /\/+$/,
    ''
  )
  return `${base}/mcp`
}

export function buildAgentMCPPrompt(params: {
  endpoint: string
  token: string
  scopes: string[]
  name?: string
}): string {
  const configJSON = JSON.stringify(
    {
      mcpServers: {
        subseek: {
          type: 'http',
          url: params.endpoint,
          headers: {
            Authorization: `Bearer ${params.token}`,
          },
        },
      },
    },
    null,
    2
  )
  const scopeList =
    params.scopes.length > 0 ? params.scopes.join(', ') : 'mcp:connect'

  return [
    `请帮我接入 Subseek MCP 服务（Streamable HTTP）：`,
    `- 令牌名称：${params.name || 'subseek'}`,
    `- MCP 地址：${params.endpoint}`,
    `- 授权范围（Scopes）：${scopeList}`,
    `- 认证方式：HTTP 请求头 Authorization: Bearer ${params.token}`,
    ``,
    `Claude Code / Cursor / MCP 客户端 JSON 配置：`,
    '```json',
    configJSON,
    '```',
    ``,
    `连接成功后请先调用 tools/list 确认可用工具，再协助查询套餐用量、流量账本与节点状态。`,
  ].join('\n')
}

export interface IPWhitelistEntry {
  id: number
  ip: string
  note: string
  expires_at?: string | null
  created_at?: string
}

export interface IPWhitelistResponse {
  enabled: boolean
  ttl_hours: number
  entries: IPWhitelistEntry[]
  has_add_token: boolean
  token_prefix: string
}

export interface RotateWhitelistTokenResult {
  token: string
  token_prefix: string
  add_url: string
}

export async function getUserIPWhitelist(): Promise<IPWhitelistResponse> {
  const res = await api.get('/api/user/ip-whitelist')
  const raw = (res.data ?? {}) as Partial<IPWhitelistResponse>
  return {
    enabled: Boolean(raw.enabled),
    ttl_hours: Number(raw.ttl_hours) || 72,
    entries: Array.isArray(raw.entries) ? raw.entries : [],
    has_add_token: Boolean(raw.has_add_token),
    token_prefix: typeof raw.token_prefix === 'string' ? raw.token_prefix : '',
  }
}

export async function addUserIPWhitelist(payload: {
  ip?: string
  note?: string
  ttl_hours?: number
}): Promise<{ ok: boolean; ip: string; expires_at: string }> {
  const res = await api.post('/api/user/ip-whitelist', payload)
  return res.data as { ok: boolean; ip: string; expires_at: string }
}

export async function rotateUserIPWhitelistToken(): Promise<RotateWhitelistTokenResult> {
  const res = await api.post('/api/user/ip-whitelist', {
    action: 'rotate_token',
  })
  return res.data as RotateWhitelistTokenResult
}

export async function deleteUserIPWhitelist(id: number): Promise<void> {
  await api.delete('/api/user/ip-whitelist', { params: { id } })
}

export async function resetMyPackageCredentials(id: number): Promise<unknown> {
  const res = await api.post(`/api/user/packages/${id}/reset-credentials`)
  return res.data
}

export interface DefaultTemplatesConfig {
  default_template_filename: string
  default_surge_template_filename: string
  default_loon_template_filename: string
  default_qx_template_filename: string
  default_singbox_template_filename: string
}

export async function getUserDefaultTemplates(): Promise<DefaultTemplatesConfig> {
  const res = await api.get('/api/user/default-template')
  const d = (res.data ?? {}) as Partial<DefaultTemplatesConfig>
  return {
    default_template_filename: d.default_template_filename ?? '',
    default_surge_template_filename: d.default_surge_template_filename ?? '',
    default_loon_template_filename: d.default_loon_template_filename ?? '',
    default_qx_template_filename: d.default_qx_template_filename ?? '',
    default_singbox_template_filename:
      d.default_singbox_template_filename ?? '',
  }
}

export async function updateUserDefaultTemplates(
  payload: DefaultTemplatesConfig
): Promise<DefaultTemplatesConfig> {
  const res = await api.put('/api/user/default-template', payload)
  return res.data as DefaultTemplatesConfig
}
