import { api } from '@/lib/api'

export type PanelTheme = 'glass' | 'blackgold' | 'flat' | 'anime'

export interface BrandConfig {
  site_title: string
  site_subtitle: string
  site_description: string
  logo_url: string
  favicon_url: string
  footer_text: string
  default_theme: PanelTheme
  wallpaper_opacity: number
  glass_blur_px: number
  glass_saturate_pct: number
  custom_css_enabled: boolean
  auto_sync_enabled: boolean
  auto_sync_interval_min: number
}

export interface CSSProfile {
  id: number
  name: string
  source_type: 'inline' | 'remote_url'
  inline_css: string
  remote_url: string
  cached_css: string
  enabled: boolean
  sort_order: number
  last_synced_at?: string
  last_error?: string
}

export const getBranding = async (): Promise<BrandConfig> =>
  (await api.get<BrandConfig>('/api/admin/branding')).data

export const updateBranding = async (payload: Partial<BrandConfig>): Promise<BrandConfig> =>
  (await api.put<BrandConfig>('/api/admin/branding', payload)).data

export const listCSSProfiles = async (): Promise<CSSProfile[]> =>
  (await api.get<{ profiles: CSSProfile[] }>('/api/admin/branding/css-profiles')).data.profiles ?? []

export const createCSSProfile = async (payload: {
  name: string
  source_type: 'inline' | 'remote_url'
  inline_css: string
  remote_url: string
  enabled: boolean
  sort_order: number
}): Promise<CSSProfile> =>
  (await api.post<CSSProfile>('/api/admin/branding/css-profiles', payload)).data

export const updateCSSProfile = async (
  id: number,
  payload: {
    name: string
    source_type: 'inline' | 'remote_url'
    inline_css: string
    remote_url: string
    enabled: boolean
    sort_order: number
  }
): Promise<CSSProfile> =>
  (await api.put<CSSProfile>(`/api/admin/branding/css-profiles/${id}`, payload)).data

export const deleteCSSProfile = async (id: number) =>
  (await api.delete(`/api/admin/branding/css-profiles/${id}`)).data

export const syncCSSProfile = async (id: number): Promise<CSSProfile> =>
  (await api.post<CSSProfile>(`/api/admin/branding/css-profiles/${id}/sync`)).data
