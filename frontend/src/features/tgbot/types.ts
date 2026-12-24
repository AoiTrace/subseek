export type BotMode = 'webhook' | 'polling'
export type AnnouncementScope = 'all' | 'packages'
export type AnnouncementCategory =
  | 'general'
  | 'maintenance'
  | 'gfw_blocked'
  | 'gfw_recovered'
  | 'promo'
export type RenewalStatus = 'pending' | 'approved' | 'rejected'

export interface BotConfig {
  bot_enabled: boolean
  bot_mode: BotMode
  token_configured: boolean
  bot_token_masked: string
  webhook_configured: boolean
  webhook_secret_prefix: string
  webhook_url: string
  mini_app_url: string
  bot_username: string
  broadcast_chat_id: string
  reminder_enabled: boolean
  reminder_days: number[]
  reminder_interval_sec: number
  poll_timeout_sec: number
  updated_at: string
}

export interface UpdateBotConfigPayload {
  bot_enabled?: boolean
  bot_mode?: BotMode
  bot_token?: string
  clear_bot_token?: boolean
  webhook_secret?: string
  webhook_url?: string
  mini_app_url?: string
  bot_username?: string
  broadcast_chat_id?: string
  reminder_enabled?: boolean
  reminder_days?: number[]
  reminder_interval_sec?: number
  poll_timeout_sec?: number
}

export interface BotStatus {
  bot_enabled: boolean
  bot_mode: BotMode
  reminder_enabled: boolean
  active_workers: number
  polling_active: boolean
  reminder_active: boolean
  bot_username: string
  token_configured: boolean
  webhook_configured: boolean
}

export interface TGBinding {
  tg_user_id: number
  username: string
  tg_username: string
  tg_first_name: string
  bound_at: string
}

export interface TGBindingInfo {
  bound: boolean
  binding?: TGBinding
  bot_username: string
  mini_app_url: string
  bot_enabled: boolean
}

export interface BindTokenResult {
  token: string
  token_prefix: string
  command: string
  expires_at: string
}

export interface ExpiryReminderRecord {
  id: number
  user_package_id: number
  days_before: number
  expires_at_snapshot: string
  username: string
  tg_sent: boolean
  tg_error?: string
  smtp_sent: boolean
  smtp_error?: string
  sent_at?: string | null
}

export interface ReminderScanReport {
  scanned: number
  triggered: number
  skipped: number
  tg_sent: number
  smtp_sent: number
  errors: number
}

export interface RenewalRequest {
  id: number
  username: string
  user_package_id: number
  package_name: string
  requested_days: number
  note: string
  source: string
  status: RenewalStatus
  redeem_code?: string
  admin_note?: string
  processed_by?: string
  processed_at?: string | null
  created_at: string
  updated_at: string
}

export interface Announcement {
  id: number
  title: string
  content: string
  scope: AnnouncementScope
  target_package_ids: number[]
  category: AnnouncementCategory
  pinned: boolean
  push_tg_bound_users: boolean
  push_tg_channel_id: string
  tg_pushed_count: number
  created_by: string
  published_at: string
  created_at: string
  updated_at: string
}

export interface AnnouncementPayload {
  title: string
  content: string
  scope: AnnouncementScope
  target_package_ids: number[]
  category: AnnouncementCategory
  pinned: boolean
  push_tg_bound_users: boolean
  push_tg_channel_id: string
}

export interface TGPackageView {
  id: number
  username: string
  package_id: number
  package_name: string
  label: string
  status: string
  traffic_limit_bytes: number
  traffic_used_up: number
  traffic_used_down: number
  traffic_billed: number
  multiplier: number
  speed_limit_mbps: number
  sub_short_code: string
  started_at: string
  expires_at?: string | null
}

export interface TGSubscriptionLink {
  name: string
  type: string
  client: string
  url: string
  short_code?: string
  description?: string
}

export interface MiniAppAuthResponse {
  bound: boolean
  init_data_verified: boolean
  token?: string
  expires_at?: string
  username?: string
  tg_user?: {
    id: number
    first_name: string
    last_name?: string
    username?: string
  }
  start_param?: string
}

export interface MiniAppDashboard {
  username: string
  tg_binding?: TGBinding | null
  bot_username: string
  packages: TGPackageView[]
  subscriptions: TGSubscriptionLink[]
  announcements_count: number
  pending_renewals: number
  renewals: RenewalRequest[]
}

export interface RedeemOutcome {
  purpose: string
  package_name?: string
  user_package_id?: number
  duration_days?: number
  traffic_bytes?: number
  message?: string
}

export interface SimplePackageOption {
  id: number
  name: string
}
