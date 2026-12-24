import axios from 'axios'
import { api } from '@/lib/api'
import type {
  Announcement,
  AnnouncementPayload,
  BindTokenResult,
  BotConfig,
  BotStatus,
  ExpiryReminderRecord,
  MiniAppAuthResponse,
  MiniAppDashboard,
  RedeemOutcome,
  ReminderScanReport,
  RenewalRequest,
  SimplePackageOption,
  TGBinding,
  TGBindingInfo,
  UpdateBotConfigPayload,
} from './types'

function tgAuthHeaders(miniAppToken?: string | null) {
  if (!miniAppToken) return undefined
  return { Authorization: `Bearer ${miniAppToken}` }
}

// Standalone axios client for /api/tg-app/* so Mini App initData errors do not redirect to /login.
const tgPublicClient = axios.create({
  baseURL: api.defaults.baseURL,
  withCredentials: false,
})

// --- Telegram Mini App (/api/tg-app/*) ---
export async function authMiniApp(
  initData: string
): Promise<MiniAppAuthResponse> {
  const res = await tgPublicClient.post<MiniAppAuthResponse>(
    '/api/tg-app/auth',
    { init_data: initData }
  )
  return res.data
}

export async function bindMiniApp(
  initData: string,
  bindToken: string
): Promise<MiniAppAuthResponse> {
  const res = await tgPublicClient.post<MiniAppAuthResponse>(
    '/api/tg-app/bind',
    { init_data: initData, bind_token: bindToken }
  )
  return res.data
}

export async function getMiniAppDashboard(
  miniAppToken?: string | null
): Promise<MiniAppDashboard> {
  if (miniAppToken) {
    const res = await tgPublicClient.get<MiniAppDashboard>(
      '/api/tg-app/dashboard',
      { headers: tgAuthHeaders(miniAppToken) }
    )
    return res.data
  }
  const res = await api.get<MiniAppDashboard>('/api/tg-app/dashboard')
  return res.data
}

export async function getMiniAppAnnouncements(
  miniAppToken?: string | null
): Promise<Announcement[]> {
  if (miniAppToken) {
    const res = await tgPublicClient.get<{ announcements: Announcement[] }>(
      '/api/tg-app/announcements',
      { headers: tgAuthHeaders(miniAppToken) }
    )
    return res.data.announcements ?? []
  }
  const res = await api.get<{ announcements: Announcement[] }>(
    '/api/tg-app/announcements'
  )
  return res.data.announcements ?? []
}

export async function redeemMiniAppCode(
  code: string,
  userPackageId: number,
  miniAppToken?: string | null
): Promise<RedeemOutcome> {
  if (miniAppToken) {
    const res = await tgPublicClient.post<RedeemOutcome>(
      '/api/tg-app/redeem',
      { code, user_package_id: userPackageId },
      { headers: tgAuthHeaders(miniAppToken) }
    )
    return res.data
  }
  const res = await api.post<RedeemOutcome>('/api/tg-app/redeem', {
    code,
    user_package_id: userPackageId,
  })
  return res.data
}

export async function createMiniAppRenewal(
  payload: {
    user_package_id: number
    package_name?: string
    requested_days: number
    note?: string
  },
  miniAppToken?: string | null
): Promise<RenewalRequest> {
  if (miniAppToken) {
    const res = await tgPublicClient.post<RenewalRequest>(
      '/api/tg-app/renewals',
      payload,
      { headers: tgAuthHeaders(miniAppToken) }
    )
    return res.data
  }
  const res = await api.post<RenewalRequest>('/api/tg-app/renewals', payload)
  return res.data
}

// --- Authenticated panel user (/api/user/*) ---
export async function getUserAnnouncements(): Promise<Announcement[]> {
  const res = await api.get<{ announcements: Announcement[] }>(
    '/api/user/announcements'
  )
  return res.data.announcements ?? []
}

export async function getUserTGBinding(): Promise<TGBindingInfo> {
  const res = await api.get<TGBindingInfo>('/api/user/tg-binding')
  return res.data
}

export async function createUserBindToken(): Promise<BindTokenResult> {
  const res = await api.post<BindTokenResult>('/api/user/tg-binding/token')
  return res.data
}

export async function unbindUserTG(): Promise<void> {
  await api.delete('/api/user/tg-binding')
}

export async function listUserRenewals(): Promise<RenewalRequest[]> {
  const res = await api.get<{ renewals: RenewalRequest[] }>(
    '/api/user/renewals'
  )
  return res.data.renewals ?? []
}

export async function createUserRenewal(payload: {
  user_package_id: number
  package_name?: string
  requested_days: number
  note?: string
}): Promise<RenewalRequest> {
  const res = await api.post<RenewalRequest>('/api/user/renewals', payload)
  return res.data
}

// --- Admin (/api/admin/tgbot/* & /api/admin/announcements) ---
export async function getBotConfig(): Promise<BotConfig> {
  const res = await api.get<BotConfig>('/api/admin/tgbot/config')
  return res.data
}

export async function updateBotConfig(
  payload: UpdateBotConfigPayload
): Promise<BotConfig> {
  const res = await api.put<BotConfig>('/api/admin/tgbot/config', payload)
  return res.data
}

export async function getBotStatus(): Promise<BotStatus> {
  const res = await api.get<BotStatus>('/api/admin/tgbot/status')
  return res.data
}

export async function testBotConnection(
  sendMessage = false
): Promise<{ ok: boolean; bot: { username: string; id: number } }> {
  const res = await api.post<{
    ok: boolean
    bot: { username: string; id: number }
  }>('/api/admin/tgbot/test', { send_message: sendMessage })
  return res.data
}

export async function triggerReminderScan(): Promise<ReminderScanReport> {
  const res = await api.post<ReminderScanReport>(
    '/api/admin/tgbot/reminders/run'
  )
  return res.data
}

export async function listReminderAudits(
  limit = 50
): Promise<ExpiryReminderRecord[]> {
  const res = await api.get<{ reminders: ExpiryReminderRecord[] }>(
    '/api/admin/tgbot/reminders',
    { params: { limit } }
  )
  return res.data.reminders ?? []
}

export async function listTGBindings(): Promise<TGBinding[]> {
  const res = await api.get<{ bindings: TGBinding[] }>(
    '/api/admin/tgbot/bindings'
  )
  return res.data.bindings ?? []
}

export async function listAdminRenewals(
  status?: string
): Promise<RenewalRequest[]> {
  const res = await api.get<{ renewals: RenewalRequest[] }>(
    '/api/admin/tgbot/renewals',
    { params: status ? { status } : undefined }
  )
  return res.data.renewals ?? []
}

export async function approveRenewal(
  id: number,
  payload: { duration_days?: number; redeem_code?: string; admin_note?: string }
): Promise<RenewalRequest> {
  const res = await api.post<RenewalRequest>(
    `/api/admin/tgbot/renewals/${id}/approve`,
    payload
  )
  return res.data
}

export async function rejectRenewal(
  id: number,
  payload: { admin_note?: string }
): Promise<RenewalRequest> {
  const res = await api.post<RenewalRequest>(
    `/api/admin/tgbot/renewals/${id}/reject`,
    payload
  )
  return res.data
}

export async function listAdminAnnouncements(): Promise<Announcement[]> {
  const res = await api.get<{ announcements: Announcement[] }>(
    '/api/admin/announcements'
  )
  return res.data.announcements ?? []
}

export async function createAnnouncement(
  payload: AnnouncementPayload
): Promise<Announcement> {
  const res = await api.post<Announcement>('/api/admin/announcements', payload)
  return res.data
}

export async function updateAnnouncement(
  id: number,
  payload: AnnouncementPayload
): Promise<Announcement> {
  const res = await api.put<Announcement>(
    `/api/admin/announcements/${id}`,
    payload
  )
  return res.data
}

export async function deleteAnnouncement(id: number): Promise<void> {
  await api.delete(`/api/admin/announcements/${id}`)
}

export async function listPackageOptions(): Promise<SimplePackageOption[]> {
  try {
    const res = await api.get<{ packages: SimplePackageOption[] }>(
      '/api/admin/packages'
    )
    return res.data.packages ?? []
  } catch {
    return []
  }
}

export function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val.toFixed(val >= 10 || idx === 0 ? 1 : 2)} ${units[idx]}`
}

export function categoryMeta(category: string): {
  label: string
  className: string
} {
  switch (category) {
    case 'gfw_blocked':
      return {
        label: '被墙告警',
        className:
          'bg-rose-500/15 text-rose-700 border-rose-500/30 dark:text-rose-300',
      }
    case 'gfw_recovered':
      return {
        label: '已恢复',
        className:
          'bg-emerald-500/15 text-emerald-700 border-emerald-500/30 dark:text-emerald-300',
      }
    case 'maintenance':
      return {
        label: '维护通知',
        className:
          'bg-amber-500/15 text-amber-700 border-amber-500/30 dark:text-amber-300',
      }
    case 'promo':
      return {
        label: '优惠活动',
        className:
          'bg-sky-500/15 text-sky-700 border-sky-500/30 dark:text-sky-300',
      }
    default:
      return {
        label: '常规公告',
        className: 'bg-muted text-foreground border-border',
      }
  }
}
