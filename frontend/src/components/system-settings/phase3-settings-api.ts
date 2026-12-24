import { api } from '@/lib/api'

export const SETTINGS_TABS = [
  { value: 'subscription', label: '订阅' },
  { value: 'features', label: '功能' },
  { value: 'users', label: '用户' },
  { value: 'notify', label: '推送' },
  { value: 'security', label: '安全' },
  { value: 'probe', label: '探针' },
  { value: 'appearance', label: '外观' },
  { value: 'announcements', label: '公告' },
  { value: 'tgbot', label: 'TG Bot' },
  { value: 'mesh', label: '组网' },
  { value: 'captcha', label: '验证' },
  { value: 'system', label: '系统' },
  { value: 'database', label: '数据库' },
] as const

export type SettingsTabKey = (typeof SETTINGS_TABS)[number]['value']

const VALID_TAB_KEYS = new Set<string>(SETTINGS_TABS.map((t) => t.value))

export function normalizeSettingsTab(raw?: string): SettingsTabKey {
  if (!raw) return 'subscription'
  const lower = raw.trim().toLowerCase()
  if (lower === 'sub') return 'subscription'
  if (lower === 'advanced') return 'system'
  if (VALID_TAB_KEYS.has(lower)) return lower as SettingsTabKey
  return 'subscription'
}

export interface NotifyConfig {
  notify_enabled: boolean
  telegram_bot_token: string
  telegram_chat_id: string
  notify_subscribe_fetch: boolean
  notify_login: boolean
  notify_ip_ban: boolean
  notify_silent_mode: boolean
  notify_daily_traffic: boolean
  notify_expiry: boolean
  notify_node_probe_offline: boolean
  notify_node_probe_online: boolean
  notify_daily_traffic_time: string
}

export interface UserConfig {
  force_sync_external: boolean
  match_rule: string
  sync_scope: string
  keep_node_name: boolean
  cache_expire_minutes: number
  sync_traffic: boolean
  enable_probe_binding: boolean
  enable_short_link: boolean
  template_version: string
  enable_proxy_provider: boolean
  proxy_groups_source_url: string
  client_compatibility_mode: boolean
  silent_mode: boolean
  silent_mode_timeout: number
  node_name_filter: string
  append_sub_info: boolean
  enable_sub_info_nodes: boolean
  sub_info_v2ray_only: boolean
  sub_info_expire_prefix: string
  sub_info_traffic_prefix: string
  enable_sub_traffic_header: boolean
  enable_override_scripts: boolean
  subscription_output_format: string
  login_rate_max_attempts: number
  login_rate_window: number
  login_rate_lock_duration: number
  brute_force_enabled: boolean
  brute_force_max_failures: number
  brute_force_window: number
  brute_force_block_duration: number
  sub_rate_limit_enabled: boolean
  sub_rate_limit_max: number
  sub_rate_limit_window: number
  skip_local_ip: boolean
  block_unknown_subscription_ua: boolean
}

export interface ProtocolFilterSettings {
  allow_snell_v6: boolean
  allow_anytls_reality: boolean
  allow_naive: boolean
  allow_tailscale: boolean
  allow_easytier: boolean
  allow_surge_vless: boolean
}

export const PROTOCOL_FILTER_ITEMS: Array<{
  key: keyof ProtocolFilterSettings
  label: string
  desc: string
  supportedClients: string[]
}> = [
  {
    key: 'allow_snell_v6',
    label: 'Snell v6',
    desc: 'Snell v6 协议节点按客户端兼容性下发',
    supportedClients: ['surge', 'shadowrocket', 'egern'],
  },
  {
    key: 'allow_anytls_reality',
    label: 'AnyTLS + REALITY',
    desc: 'AnyTLS 叠加 REALITY 传输节点过滤控制',
    supportedClients: ['clashmeta', 'singbox', 'shadowrocket', 'v2ray'],
  },
  {
    key: 'allow_naive',
    label: 'NaiveProxy',
    desc: 'Naive HTTPS 协议兼容性过滤控制',
    supportedClients: ['singbox', 'shadowrocket'],
  },
  {
    key: 'allow_tailscale',
    label: 'Tailscale',
    desc: 'Tailscale 组网隧道节点下发控制',
    supportedClients: ['clashmeta', 'singbox'],
  },
  {
    key: 'allow_easytier',
    label: 'EasyTier',
    desc: 'EasyTier 异地组网节点下发控制',
    supportedClients: [],
  },
  {
    key: 'allow_surge_vless',
    label: 'Surge VLESS',
    desc: '向支持 VLESS 的 Surge 及兼容客户端下发',
    supportedClients: [
      'clash',
      'clashmeta',
      'singbox',
      'surge',
      'loon',
      'quanx',
      'shadowrocket',
      'v2ray',
      'stash',
      'egern',
    ],
  },
]

export const FILTER_CLIENTS = [
  { key: 'clash', label: 'Clash' },
  { key: 'clashmeta', label: 'Mihomo' },
  { key: 'singbox', label: 'sing-box' },
  { key: 'surge', label: 'Surge' },
  { key: 'loon', label: 'Loon' },
  { key: 'quanx', label: 'QuanX' },
  { key: 'shadowrocket', label: 'Rocket' },
  { key: 'v2ray', label: 'V2Ray' },
  { key: 'stash', label: 'Stash' },
  { key: 'egern', label: 'Egern' },
] as const

export const USER_DEFAULT_MENUS = [
  { key: '/', label: '流量信息', desc: '仪表盘与流量概览' },
  { key: '/subscription', label: '订阅链接', desc: '多客户端订阅获取' },
  { key: '/packages', label: '我的套餐', desc: '查看已购套餐与用量' },
  { key: '/my-forward', label: '我的转发', desc: '自助端口转发规则' },
  { key: '/templates-v3', label: '模板管理', desc: '个人订阅模板配置' },
  { key: '/custom-rules', label: '覆写管理', desc: '自定义规则与脚本' },
  { key: '/announcements', label: '公告中心', desc: '站点公告与 TG 绑定' },
] as const

export interface FeatureSettings {
  append_multiplier_to_node_name: boolean
  append_traffic_to_node_name: boolean
  enable_sub_info_nodes: boolean
  enable_short_link: boolean
  enable_merge_subscription: boolean
  enable_override_scripts: boolean
  agent_auto_upgrade_window: string
  silent_mode: boolean
  proxy_provider_enabled: boolean
}

export interface UserDefaultSettings {
  visible_menus: string[]
  max_templates: number
  max_custom_rules: number
  max_subscriptions: number
  max_routed_exits: number
  allow_custom_package_sub: boolean
}

export interface SecuritySettings {
  login_rate_limit: boolean
  sub_brute_force_ban: boolean
  block_browser_sub: boolean
  sub_rate_limit_per_min: number
  allow_private_forward_targets: boolean
  ip_whitelist_enabled: boolean
  ip_whitelist_ttl_hours: number
}

export interface SystemDomainSettings {
  master_url: string
  subscription_domain: string
  backup_master_urls: string[]
  agent_domain: string
  disable_public_access: boolean
  timezone: string
}

export interface ExtendedSystemSettings {
  protocol_filters: ProtocolFilterSettings
  features: FeatureSettings
  user_defaults: UserDefaultSettings
  security: SecuritySettings
  daily_report_template: string
  system_domains: SystemDomainSettings
}

export const DEFAULT_DAILY_REPORT_TEMPLATE =
  '📊 **Subseek 每日流量日报**\n\n- 日期: `{{date}}`\n- 总流量: `{{total_bytes}}`\n- 活跃用户: `{{active_users}}`\n'

export const DEFAULT_PROTOCOL_FILTERS: ProtocolFilterSettings = {
  allow_snell_v6: true,
  allow_anytls_reality: true,
  allow_naive: false,
  allow_tailscale: true,
  allow_easytier: false,
  allow_surge_vless: true,
}

export const DEFAULT_EXTENDED_SETTINGS: ExtendedSystemSettings = {
  protocol_filters: { ...DEFAULT_PROTOCOL_FILTERS },
  features: {
    append_multiplier_to_node_name: true,
    append_traffic_to_node_name: false,
    enable_sub_info_nodes: true,
    enable_short_link: true,
    enable_merge_subscription: true,
    enable_override_scripts: true,
    agent_auto_upgrade_window: '03:00-05:00',
    silent_mode: false,
    proxy_provider_enabled: true,
  },
  user_defaults: {
    visible_menus: [
      '/',
      '/subscription',
      '/packages',
      '/my-forward',
      '/templates-v3',
      '/custom-rules',
      '/announcements',
    ],
    max_templates: 5,
    max_custom_rules: 10,
    max_subscriptions: 10,
    max_routed_exits: 3,
    allow_custom_package_sub: true,
  },
  security: {
    login_rate_limit: true,
    sub_brute_force_ban: true,
    block_browser_sub: false,
    sub_rate_limit_per_min: 60,
    allow_private_forward_targets: false,
    ip_whitelist_enabled: false,
    ip_whitelist_ttl_hours: 72,
  },
  daily_report_template: DEFAULT_DAILY_REPORT_TEMPLATE,
  system_domains: {
    master_url: '',
    subscription_domain: '',
    backup_master_urls: [],
    agent_domain: '',
    disable_public_access: false,
    timezone: 'Asia/Shanghai',
  },
}

export function normalizeExtendedSettings(raw: unknown): ExtendedSystemSettings {
  const data =
    raw && typeof raw === 'object' ? (raw as Record<string, unknown>) : {}
  const pf = (data.protocol_filters ?? {}) as Partial<ProtocolFilterSettings>
  const ff = (data.features ?? {}) as Partial<FeatureSettings>
  const ud = (data.user_defaults ?? {}) as Partial<UserDefaultSettings>
  const sec = (data.security ?? {}) as Partial<SecuritySettings>
  const sd = (data.system_domains ?? {}) as Partial<SystemDomainSettings>

  return {
    protocol_filters: {
      ...DEFAULT_PROTOCOL_FILTERS,
      ...pf,
    },
    features: {
      ...DEFAULT_EXTENDED_SETTINGS.features,
      ...ff,
    },
    user_defaults: {
      ...DEFAULT_EXTENDED_SETTINGS.user_defaults,
      ...ud,
      visible_menus: Array.isArray(ud.visible_menus)
        ? ud.visible_menus.filter((x): x is string => typeof x === 'string')
        : [...DEFAULT_EXTENDED_SETTINGS.user_defaults.visible_menus],
    },
    security: {
      ...DEFAULT_EXTENDED_SETTINGS.security,
      ...sec,
      ip_whitelist_ttl_hours:
        typeof sec.ip_whitelist_ttl_hours === 'number' &&
        sec.ip_whitelist_ttl_hours > 0
          ? sec.ip_whitelist_ttl_hours
          : DEFAULT_EXTENDED_SETTINGS.security.ip_whitelist_ttl_hours,
    },
    daily_report_template:
      typeof data.daily_report_template === 'string' &&
      data.daily_report_template.trim()
        ? data.daily_report_template
        : DEFAULT_DAILY_REPORT_TEMPLATE,
    system_domains: {
      ...DEFAULT_EXTENDED_SETTINGS.system_domains,
      ...sd,
      backup_master_urls: Array.isArray(sd.backup_master_urls)
        ? sd.backup_master_urls
            .filter((x): x is string => typeof x === 'string')
            .slice(0, 5)
        : [],
      timezone:
        typeof sd.timezone === 'string' && sd.timezone.trim()
          ? sd.timezone
          : 'Asia/Shanghai',
    },
  }
}

export async function getExtendedSystemSettings(): Promise<ExtendedSystemSettings> {
  const res = await api.get('/api/admin/system-settings/extended')
  return normalizeExtendedSettings(res.data)
}

export async function updateExtendedSystemSettings(
  payload: ExtendedSystemSettings
): Promise<ExtendedSystemSettings> {
  const res = await api.put('/api/admin/system-settings/extended', payload)
  return normalizeExtendedSettings(res.data ?? payload)
}

export interface DatabaseRetentionSettings {
  ledger_daily_days: number
  traffic_records_days: number
  ip_hops_days: number
}

export interface DatabaseStatsResponse {
  db_path: string
  db_size_bytes: number
  wal_size_bytes: number
  shm_size_bytes: number
  total_size_bytes: number
  journal_mode: string
  foreign_keys: boolean
  table_counts: Record<string, number>
  retention: DatabaseRetentionSettings
  collected_at_unix?: number
}

export async function getDatabaseStats(): Promise<DatabaseStatsResponse> {
  const res = await api.get('/api/admin/system-settings/database-stats')
  const raw = (res.data ?? {}) as Partial<DatabaseStatsResponse> & {
    tables?: Record<string, number>
  }
  const counts =
    raw.table_counts && typeof raw.table_counts === 'object'
      ? raw.table_counts
      : raw.tables && typeof raw.tables === 'object'
        ? raw.tables
        : {}
  const ret = (raw.retention ?? {}) as Partial<DatabaseRetentionSettings>
  return {
    db_path: raw.db_path ?? 'data/traffic.db',
    db_size_bytes: Number(raw.db_size_bytes) || 0,
    wal_size_bytes: Number(raw.wal_size_bytes) || 0,
    shm_size_bytes: Number(raw.shm_size_bytes) || 0,
    total_size_bytes:
      Number(raw.total_size_bytes) ||
      (Number(raw.db_size_bytes) || 0) +
        (Number(raw.wal_size_bytes) || 0) +
        (Number(raw.shm_size_bytes) || 0),
    journal_mode: raw.journal_mode ?? 'wal',
    foreign_keys: raw.foreign_keys !== false,
    table_counts: counts,
    retention: {
      ledger_daily_days: Number(ret.ledger_daily_days) || 180,
      traffic_records_days: Number(ret.traffic_records_days) || 90,
      ip_hops_days: Number(ret.ip_hops_days) || 30,
    },
    collected_at_unix: raw.collected_at_unix,
  }
}

export async function updateDatabaseRetention(
  payload: DatabaseRetentionSettings
): Promise<DatabaseRetentionSettings> {
  const res = await api.put(
    '/api/admin/system-settings/database-retention',
    payload
  )
  const raw = (res.data ?? payload) as Partial<DatabaseRetentionSettings>
  return {
    ledger_daily_days: Number(raw.ledger_daily_days) || payload.ledger_daily_days,
    traffic_records_days:
      Number(raw.traffic_records_days) || payload.traffic_records_days,
    ip_hops_days: Number(raw.ip_hops_days) || payload.ip_hops_days,
  }
}

export interface DatabaseCleanupResult {
  deleted_ledger_daily: number
  deleted_traffic_records: number
  deleted_ip_hops: number
  deleted_orphans: number
  total_deleted: number
  wal_checkpoint: string
  cleaned_at?: string
}

export async function runDatabaseCleanup(payload?: {
  ledger_daily_days?: number
  traffic_records_days?: number
  ip_hops_days?: number
  clean_orphans?: boolean
  checkpoint?: boolean
}): Promise<DatabaseCleanupResult> {
  const res = await api.post(
    '/api/admin/system-settings/database-cleanup',
    payload ?? {
      clean_orphans: true,
      checkpoint: true,
    }
  )
  const raw = (res.data ?? {}) as Partial<DatabaseCleanupResult>
  return {
    deleted_ledger_daily: Number(raw.deleted_ledger_daily) || 0,
    deleted_traffic_records: Number(raw.deleted_traffic_records) || 0,
    deleted_ip_hops: Number(raw.deleted_ip_hops) || 0,
    deleted_orphans: Number(raw.deleted_orphans) || 0,
    total_deleted: Number(raw.total_deleted) || 0,
    wal_checkpoint: raw.wal_checkpoint ?? 'ok',
    cleaned_at: raw.cleaned_at,
  }
}
