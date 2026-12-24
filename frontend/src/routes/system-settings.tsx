import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, redirect, useNavigate } from '@tanstack/react-router'
import {
  Bell,
  Bot,
  Database,
  Globe,
  Megaphone,
  Palette,
  Radar,
  Rss,
  Settings2,
  Shield,
  ShieldCheck,
  Sliders,
  Users,
} from 'lucide-react'
import { toast } from 'sonner'
import { BrandingCenter } from '@/features/branding/branding-center'
import { MeshConsole } from '@/features/mesh/mesh-console'
import { AdminTgBotConsole } from '@/features/tgbot'
import { useAuthStore } from '@/stores/auth-store'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import '@/styles/blackgold-theme.css'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { NavMenuCard } from '@/components/system-settings/nav-menu-card'
import { PanelWallpaperCard } from '@/components/system-settings/panel-wallpaper-card'
import {
  DEFAULT_EXTENDED_SETTINGS,
  SETTINGS_TABS,
  getExtendedSystemSettings,
  normalizeSettingsTab,
  type NotifyConfig,
  type SettingsTabKey,
  type UserConfig,
} from '@/components/system-settings/phase3-settings-api'
import { PWASettingCard } from '@/components/system-settings/pwa-setting-card'
import { AnnouncementsTab } from '@/components/system-settings/tab-announcements'
import { CaptchaTab } from '@/components/system-settings/tab-captcha'
import { DatabaseTab } from '@/components/system-settings/tab-database'
import { FeaturesTab } from '@/components/system-settings/tab-features'
import { NotifyTab } from '@/components/system-settings/tab-notify'
import { ProbeTab } from '@/components/system-settings/tab-probe'
import { SecurityTab } from '@/components/system-settings/tab-security'
import { SubscriptionTab } from '@/components/system-settings/tab-subscription'
import { SystemTab } from '@/components/system-settings/tab-system'
import { UsersTab } from '@/components/system-settings/tab-users'

const TAB_ICONS: Record<SettingsTabKey, typeof Rss> = {
  subscription: Rss,
  features: Sliders,
  users: Users,
  notify: Bell,
  security: Shield,
  probe: Radar,
  appearance: Palette,
  announcements: Megaphone,
  tgbot: Bot,
  mesh: Globe,
  captcha: ShieldCheck,
  system: Settings2,
  database: Database,
}

const DEFAULT_USER_CONFIG: UserConfig = {
  force_sync_external: false,
  match_rule: 'node_name',
  sync_scope: 'saved_only',
  keep_node_name: true,
  cache_expire_minutes: 0,
  sync_traffic: false,
  enable_probe_binding: false,
  enable_short_link: false,
  template_version: 'v2',
  enable_proxy_provider: false,
  proxy_groups_source_url: '',
  client_compatibility_mode: false,
  silent_mode: false,
  silent_mode_timeout: 15,
  node_name_filter: '剩余|流量|到期|订阅|时间|重置',
  append_sub_info: false,
  enable_sub_info_nodes: false,
  sub_info_v2ray_only: false,
  sub_info_expire_prefix: '📅过期时间',
  sub_info_traffic_prefix: '⌛剩余流量',
  enable_sub_traffic_header: true,
  enable_override_scripts: false,
  subscription_output_format: 'yaml',
  login_rate_max_attempts: 5,
  login_rate_window: 60,
  login_rate_lock_duration: 60,
  brute_force_enabled: true,
  brute_force_max_failures: 5,
  brute_force_window: 1440,
  brute_force_block_duration: 1440,
  sub_rate_limit_enabled: true,
  sub_rate_limit_max: 30,
  sub_rate_limit_window: 120,
  skip_local_ip: true,
  block_unknown_subscription_ua: false,
}

const DEFAULT_NOTIFY_CONFIG: NotifyConfig = {
  notify_enabled: false,
  telegram_bot_token: '',
  telegram_chat_id: '',
  notify_subscribe_fetch: true,
  notify_login: true,
  notify_ip_ban: true,
  notify_silent_mode: true,
  notify_daily_traffic: false,
  notify_expiry: true,
  notify_node_probe_offline: false,
  notify_node_probe_online: false,
  notify_daily_traffic_time: '08:00',
}

export const Route = createFileRoute('/system-settings')({
  validateSearch: (search: Record<string, unknown>): { tab?: string } => ({
    tab: typeof search.tab === 'string' ? search.tab : undefined,
  }),
  beforeLoad: () => {
    const token = useAuthStore.getState().auth.accessToken
    if (!token) {
      throw redirect({ to: '/' })
    }
  },
  component: SystemSettingsPage,
})

function SystemSettingsPage() {
  const queryClient = useQueryClient()
  const navigate = useNavigate({ from: '/system-settings' })
  const search = Route.useSearch()
  const { auth } = useAuthStore()

  const activeTab: SettingsTabKey = normalizeSettingsTab(search.tab)

  const handleTabChange = (nextTab: string) => {
    const normalized = normalizeSettingsTab(nextTab)
    void navigate({ search: { tab: normalized }, replace: true })
  }

  const [config, setConfig] = useState<UserConfig>(DEFAULT_USER_CONFIG)
  const [notifyConfig, setNotifyConfig] = useState<NotifyConfig>(
    DEFAULT_NOTIFY_CONFIG
  )

  const { data: userConfig, isLoading: loadingConfig } = useQuery({
    queryKey: ['user-config'],
    queryFn: async () => {
      const response = await api.get('/api/user/config')
      return response.data as UserConfig
    },
    enabled: Boolean(auth.accessToken),
    staleTime: 5 * 60 * 1000,
  })

  useEffect(() => {
    if (!userConfig) return
    setConfig({
      ...DEFAULT_USER_CONFIG,
      ...userConfig,
      keep_node_name: userConfig.keep_node_name !== false,
      enable_sub_traffic_header: userConfig.enable_sub_traffic_header !== false,
      brute_force_enabled: userConfig.brute_force_enabled !== false,
      sub_rate_limit_enabled: userConfig.sub_rate_limit_enabled !== false,
      skip_local_ip: userConfig.skip_local_ip !== false,
      block_unknown_subscription_ua:
        userConfig.block_unknown_subscription_ua === true,
      node_name_filter:
        userConfig.node_name_filter ?? '剩余|流量|到期|订阅|时间|重置',
      sub_info_expire_prefix: userConfig.sub_info_expire_prefix || '📅过期时间',
      sub_info_traffic_prefix:
        userConfig.sub_info_traffic_prefix || '⌛剩余流量',
      subscription_output_format: userConfig.subscription_output_format || 'yaml',
      template_version: userConfig.template_version || 'v2',
      sync_scope: userConfig.sync_scope || 'saved_only',
      match_rule: userConfig.match_rule || 'node_name',
    })
  }, [userConfig])

  const { data: notifyConfigData } = useQuery({
    queryKey: ['notify-config'],
    queryFn: async () => {
      const response = await api.get('/api/admin/notify-config')
      return response.data as NotifyConfig
    },
    enabled: Boolean(auth.accessToken),
    staleTime: 5 * 60 * 1000,
  })

  useEffect(() => {
    if (notifyConfigData) {
      setNotifyConfig({ ...DEFAULT_NOTIFY_CONFIG, ...notifyConfigData })
    }
  }, [notifyConfigData])

  const extendedQuery = useQuery({
    queryKey: ['system-settings-extended'],
    queryFn: getExtendedSystemSettings,
    enabled: Boolean(auth.accessToken),
    staleTime: 5 * 60 * 1000,
    retry: 1,
  })

  const extended = extendedQuery.data ?? DEFAULT_EXTENDED_SETTINGS

  const updateConfigMutation = useMutation({
    mutationFn: async (data: UserConfig) => {
      await api.put('/api/user/config', data)
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['user-config'] })
      if (variables.enable_short_link !== config.enable_short_link) {
        queryClient.invalidateQueries({ queryKey: ['user-subscriptions'] })
      }
      setConfig(variables)
      toast.success('设置已更新')
    },
    onError: (error) => {
      handleServerError(error)
      toast.error('更新设置失败')
    },
  })

  const updateNotifyMutation = useMutation({
    mutationFn: async (data: NotifyConfig) => {
      await api.put('/api/admin/notify-config', data)
    },
    onSuccess: (_data, variables) => {
      queryClient.invalidateQueries({ queryKey: ['notify-config'] })
      setNotifyConfig(variables)
      toast.success('通知配置已更新')
    },
    onError: (error) => {
      handleServerError(error)
      toast.error('更新通知配置失败')
    },
  })

  const testNotifyMutation = useMutation({
    mutationFn: async () => {
      await api.post('/api/admin/notify-config/test')
    },
    onSuccess: () => {
      toast.success('测试通知已发送')
    },
    onError: (error) => {
      handleServerError(error)
      toast.error('发送测试通知失败')
    },
  })

  const updateConfig = (updates: Partial<UserConfig>) => {
    const next = { ...config, ...updates }
    setConfig(next)
    updateConfigMutation.mutate(next)
  }

  const saveNotifyConfig = (updates: Partial<NotifyConfig>) => {
    const next = { ...notifyConfig, ...updates }
    setNotifyConfig(next)
    updateNotifyMutation.mutate(next)
  }

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl px-4 py-8 pt-24 pb-14 sm:px-6'>
        <section className='space-y-1.5'>
          <h1 className='text-3xl font-semibold tracking-tight'>系统设置</h1>
          <p className='text-muted-foreground text-sm'>
            统一配置中心（13 选项卡）：订阅策略、功能开关、默认权限、通知推送、安全风控、探针、外观品牌、公告、TG
            Bot、组网、人机验证、系统与数据库维护。
          </p>
        </section>

        <Tabs
          value={activeTab}
          onValueChange={handleTabChange}
          className='mt-6'
        >
          {/* 移动端: 下拉切换选项卡 */}
          <div className='mb-4 lg:hidden'>
            <Select value={activeTab} onValueChange={handleTabChange}>
              <SelectTrigger className='w-full'>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {SETTINGS_TABS.map((tt) => (
                  <SelectItem key={tt.value} value={tt.value}>
                    {tt.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          {/* 桌面端: 13 选项卡导航栏 */}
          <TabsList className='mb-6 hidden h-auto w-full flex-wrap justify-start gap-1 p-1 lg:flex'>
            {SETTINGS_TABS.map((tt) => {
              const Icon = TAB_ICONS[tt.value]
              return (
                <TabsTrigger
                  key={tt.value}
                  value={tt.value}
                  className='gap-1.5 px-3 py-1.5 text-xs sm:text-sm'
                >
                  <Icon className='size-3.5' />
                  {tt.label}
                </TabsTrigger>
              )
            })}
          </TabsList>

          <TabsContent value='subscription'>
            <SubscriptionTab
              active={activeTab === 'subscription'}
              config={config}
              loadingConfig={loadingConfig}
              isSavingConfig={updateConfigMutation.isPending}
              onUpdateConfig={updateConfig}
              extended={extended}
            />
          </TabsContent>

          <TabsContent value='features'>
            <FeaturesTab
              active={activeTab === 'features'}
              config={config}
              loadingConfig={loadingConfig}
              isSavingConfig={updateConfigMutation.isPending}
              onUpdateConfig={updateConfig}
              extended={extended}
            />
          </TabsContent>

          <TabsContent value='users'>
            <UsersTab extended={extended} />
          </TabsContent>

          <TabsContent value='notify'>
            <NotifyTab
              active={activeTab === 'notify'}
              notifyConfig={notifyConfig}
              setNotifyConfig={setNotifyConfig}
              onSaveNotify={saveNotifyConfig}
              onTestNotify={() => testNotifyMutation.mutate()}
              isSavingNotify={updateNotifyMutation.isPending}
              isTestingNotify={testNotifyMutation.isPending}
              extended={extended}
            />
          </TabsContent>

          <TabsContent value='security'>
            <SecurityTab
              config={config}
              loadingConfig={loadingConfig}
              isSavingConfig={updateConfigMutation.isPending}
              onUpdateConfig={updateConfig}
              extended={extended}
              onJumpToCaptcha={() => handleTabChange('captcha')}
            />
          </TabsContent>

          <TabsContent value='probe'>
            <ProbeTab active={activeTab === 'probe'} />
          </TabsContent>

          <TabsContent value='appearance' className='space-y-6'>
            <div className='rounded-xl border'>
              <BrandingCenter />
            </div>
            <PanelWallpaperCard />
            <NavMenuCard />
            <PWASettingCard />
          </TabsContent>

          <TabsContent value='announcements'>
            <AnnouncementsTab active={activeTab === 'announcements'} />
          </TabsContent>

          <TabsContent value='tgbot'>
            <AdminTgBotConsole />
          </TabsContent>

          <TabsContent value='mesh'>
            <div className='rounded-xl border'>
              <MeshConsole />
            </div>
          </TabsContent>

          <TabsContent value='captcha'>
            <CaptchaTab />
          </TabsContent>

          <TabsContent value='system'>
            <SystemTab
              active={activeTab === 'system'}
              config={config}
              loadingConfig={loadingConfig}
              isSavingConfig={updateConfigMutation.isPending}
              onUpdateConfig={updateConfig}
              extended={extended}
            />
          </TabsContent>

          <TabsContent value='database'>
            <DatabaseTab active={activeTab === 'database'} />
          </TabsContent>
        </Tabs>
      </main>
    </div>
  )
}
