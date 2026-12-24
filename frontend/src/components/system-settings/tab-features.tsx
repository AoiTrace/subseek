import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  ArrowRight,
  CircleHelp,
  DatabaseZap,
  Gauge,
  Globe,
  MapPin,
  Save,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  listAdminPackages,
  listRealityDomains,
  listServers,
} from '@/lib/subseek-api'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { SpeedMonitorPanel } from '@/components/packages/speed-monitor-panel'
import { RealityDomainPoolDialog } from '@/components/xray-servers/reality-domain-pool-dialog'
import {
  updateExtendedSystemSettings,
  type ExtendedSystemSettings,
  type FeatureSettings,
  type UserConfig,
} from './phase3-settings-api'

interface FeaturesTabProps {
  active: boolean
  config: UserConfig
  loadingConfig: boolean
  isSavingConfig: boolean
  onUpdateConfig: (updates: Partial<UserConfig>) => void
  extended: ExtendedSystemSettings
}

export function FeaturesTab({
  active,
  config,
  loadingConfig,
  isSavingConfig,
  onUpdateConfig,
  extended,
}: FeaturesTabProps) {
  const queryClient = useQueryClient()
  const [poolOpen, setPoolOpen] = useState(false)
  const [silentModeTimeout, setSilentModeTimeout] = useState(
    config.silent_mode_timeout
  )
  const [subInfoExpirePrefix, setSubInfoExpirePrefix] = useState(
    config.sub_info_expire_prefix
  )
  const [subInfoTrafficPrefix, setSubInfoTrafficPrefix] = useState(
    config.sub_info_traffic_prefix
  )
  const [features, setFeatures] = useState<FeatureSettings>(extended.features)
  const [featuresDirty, setFeaturesDirty] = useState(false)

  useEffect(() => {
    setSilentModeTimeout(config.silent_mode_timeout)
  }, [config.silent_mode_timeout])
  useEffect(() => {
    setSubInfoExpirePrefix(config.sub_info_expire_prefix)
  }, [config.sub_info_expire_prefix])
  useEffect(() => {
    setSubInfoTrafficPrefix(config.sub_info_traffic_prefix)
  }, [config.sub_info_traffic_prefix])
  useEffect(() => {
    if (!featuresDirty) {
      setFeatures(extended.features)
    }
  }, [extended.features, featuresDirty])

  const { data: servers = [] } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: active,
  })
  const { data: packages = [] } = useQuery({
    queryKey: ['admin-packages'],
    queryFn: () => listAdminPackages(true),
    enabled: active,
  })
  const { data: domains = [] } = useQuery({
    queryKey: ['reality-domains'],
    queryFn: listRealityDomains,
    enabled: active,
  })

  const realitySummary = useMemo(() => {
    const enabled = domains.filter((d) => d.enabled).length
    const tlsOk = domains.filter((d) => d.last_tls_ok).length
    const latencies = domains
      .map((d) => d.last_latency_ms)
      .filter((v) => v > 0)
    const best = latencies.length > 0 ? Math.min(...latencies) : null
    return { total: domains.length, enabled, tlsOk, best }
  }, [domains])

  const saveFeaturesMutation = useMutation({
    mutationFn: (next: FeatureSettings) =>
      updateExtendedSystemSettings({
        ...extended,
        features: next,
      }),
    onSuccess: (saved) => {
      setFeaturesDirty(false)
      setFeatures(saved.features)
      queryClient.setQueryData(['system-settings-extended'], saved)
      toast.success('扩展功能设置已保存')
    },
    onError: handleServerError,
  })

  const patchFeatures = (patch: Partial<FeatureSettings>) => {
    setFeatures((prev) => ({ ...prev, ...patch }))
    setFeaturesDirty(true)
  }

  return (
    <div className='space-y-6'>
      {/* 核心功能开关 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle>核心功能开关</CardTitle>
            <CardDescription className='mt-1'>
              管理系统订阅、模板、覆写、合并订阅与自动升级等核心能力开关。
            </CardDescription>
          </div>
          {featuresDirty && <Badge variant='secondary'>未保存变更</Badge>}
        </CardHeader>
        <CardContent className='space-y-4'>
          <div className='grid grid-cols-1 gap-4 sm:grid-cols-2'>
            {/* 节点探针服务器绑定 */}
            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='flex items-center gap-2'>
                <Label htmlFor='enable-probe-binding' className='cursor-pointer'>
                  探针服务器绑定
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      开启后，节点列表将显示探针按钮，可为节点绑定特定的探针服务器。流量统计将只汇总绑定节点的探针流量。
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='enable-probe-binding'
                checked={config.enable_probe_binding}
                onCheckedChange={(checked) =>
                  onUpdateConfig({ enable_probe_binding: checked })
                }
                disabled={loadingConfig || isSavingConfig}
              />
            </div>

            {/* 短链接 */}
            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='flex items-center gap-2'>
                <Label htmlFor='enable-short-link' className='cursor-pointer'>
                  启用短链接
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      开启后，订阅链接页面将显示 6 位字符的短链接。可在个人设置页面重置短链接。
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='enable-short-link'
                checked={config.enable_short_link}
                onCheckedChange={(checked) => {
                  onUpdateConfig({ enable_short_link: checked })
                  patchFeatures({ enable_short_link: checked })
                }}
                disabled={loadingConfig || isSavingConfig}
              />
            </div>

            {/* 合并订阅 */}
            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='flex items-center gap-2'>
                <Label htmlFor='merge-subscriptions' className='cursor-pointer'>
                  合并多套餐订阅
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      开启后，用户直连订阅链接会自动合并其名下所有有效套餐节点与流量头。
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='merge-subscriptions'
                checked={features.enable_merge_subscription}
                onCheckedChange={(checked) =>
                  patchFeatures({ enable_merge_subscription: checked })
                }
              />
            </div>

            {/* 代理集合 */}
            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='flex items-center gap-2'>
                <Label
                  htmlFor='enable-proxy-provider'
                  className='cursor-pointer'
                >
                  启用代理集合（Proxy Provider）
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      允许从外部订阅动态加载节点，并在编辑代理组时将代理集合拖入代理组。
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='enable-proxy-provider'
                checked={config.enable_proxy_provider}
                onCheckedChange={(checked) => {
                  onUpdateConfig({ enable_proxy_provider: checked })
                  patchFeatures({ proxy_provider_enabled: checked })
                }}
                disabled={loadingConfig || isSavingConfig}
              />
            </div>

            {/* 覆写脚本 */}
            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='flex items-center gap-2'>
                <Label
                  htmlFor='enable-override-scripts'
                  className='cursor-pointer'
                >
                  启用覆写脚本
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      开启后，覆写管理页面可使用 JavaScript
                      脚本修改订阅配置或节点属性。
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='enable-override-scripts'
                checked={config.enable_override_scripts}
                onCheckedChange={(checked) => {
                  onUpdateConfig({ enable_override_scripts: checked })
                  patchFeatures({ enable_override_scripts: checked })
                }}
                disabled={loadingConfig || isSavingConfig}
              />
            </div>

            {/* 静默模式 */}
            <div className='flex items-center justify-between rounded-lg border border-orange-200 bg-orange-50 p-3 dark:border-orange-900 dark:bg-orange-950'>
              <div className='flex items-center gap-2'>
                <Label htmlFor='silent-mode' className='cursor-pointer'>
                  静默模式
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      开启后服务响应返回 404，获取一次订阅后恢复访问{' '}
                      {config.silent_mode_timeout} 分钟。
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='silent-mode'
                checked={config.silent_mode}
                onCheckedChange={(checked) => {
                  onUpdateConfig({ silent_mode: checked })
                  patchFeatures({ silent_mode: checked })
                }}
                disabled={loadingConfig || isSavingConfig}
              />
            </div>

            {/* 节点名追加倍率 */}
            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='space-y-0.5'>
                <Label
                  htmlFor='append-multiplier-suffix'
                  className='cursor-pointer'
                >
                  节点名追加倍率 ([1.5x])
                </Label>
                <p className='text-muted-foreground text-xs'>
                  倍率不为 1.0 时在动态订阅节点名末尾标注计费倍率。
                </p>
              </div>
              <Switch
                id='append-multiplier-suffix'
                checked={features.append_multiplier_to_node_name}
                onCheckedChange={(checked) =>
                  patchFeatures({ append_multiplier_to_node_name: checked })
                }
              />
            </div>

            {/* 节点名追加流量有效期 */}
            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='space-y-0.5'>
                <Label
                  htmlFor='append-traffic-expiry'
                  className='cursor-pointer'
                >
                  节点名追加流量 / 有效期
                </Label>
                <p className='text-muted-foreground text-xs'>
                  将套餐剩余流量与到期日期附带在动态节点显示名中。
                </p>
              </div>
              <Switch
                id='append-traffic-expiry'
                checked={features.append_traffic_to_node_name}
                onCheckedChange={(checked) =>
                  patchFeatures({ append_traffic_to_node_name: checked })
                }
              />
            </div>

            {/* 模板版本选择 */}
            <div className='rounded-lg border p-3 sm:col-span-2'>
              <div className='mb-3 flex items-center gap-2'>
                <Label className='font-medium'>模板版本</Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>v1：rule_templates 目录下的文件模板</p>
                    <p>v2：数据库模板（通用后端，支持网页端管理）</p>
                    <p>v3：新版模板系统（类 mihomo 配置，支持可视化编辑）</p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <div className='flex flex-wrap gap-2'>
                {[
                  { value: 'v1', label: '旧 (v1)' },
                  { value: 'v2', label: '通用后端 (v2)' },
                  { value: 'v3', label: '新 (v3)' },
                ].map((option) => (
                  <button
                    key={option.value}
                    type='button'
                    onClick={() =>
                      onUpdateConfig({ template_version: option.value })
                    }
                    disabled={loadingConfig || isSavingConfig}
                    className={`flex items-center gap-2 rounded-md border px-3 py-1.5 text-sm transition-colors ${
                      config.template_version === option.value
                        ? 'bg-primary text-primary-foreground border-primary'
                        : 'bg-background hover:bg-muted border-border'
                    } disabled:cursor-not-allowed disabled:opacity-50`}
                  >
                    <span
                      className={`flex h-3 w-3 items-center justify-center rounded-full border-2 ${
                        config.template_version === option.value
                          ? 'border-primary-foreground'
                          : 'border-muted-foreground'
                      }`}
                    >
                      {config.template_version === option.value && (
                        <span className='bg-primary-foreground h-1.5 w-1.5 rounded-full' />
                      )}
                    </span>
                    {option.label}
                  </button>
                ))}
              </div>
            </div>
          </div>

          {/* 静默模式超时设置 */}
          {config.silent_mode && (
            <div className='space-y-2 rounded-lg border border-orange-200 bg-orange-50 p-3 dark:border-orange-900 dark:bg-orange-950'>
              <Label htmlFor='silent-mode-timeout'>
                静默模式恢复访问时长（分钟）
              </Label>
              <Input
                id='silent-mode-timeout'
                type='number'
                min={1}
                max={1440}
                value={silentModeTimeout}
                disabled={loadingConfig || isSavingConfig}
                onChange={(e) =>
                  setSilentModeTimeout(parseInt(e.target.value, 10) || 15)
                }
                onBlur={() =>
                  onUpdateConfig({ silent_mode_timeout: silentModeTimeout })
                }
                className='max-w-32'
              />
            </div>
          )}

          {/* Agent 自动升级时间窗 */}
          <div className='flex flex-wrap items-end justify-between gap-3 rounded-lg border p-3'>
            <div className='min-w-[240px] flex-1 space-y-1.5'>
              <Label htmlFor='agent-upgrade-window'>
                Agent 自动升级时间窗
              </Label>
              <Input
                id='agent-upgrade-window'
                value={features.agent_auto_upgrade_window}
                onChange={(e) =>
                  patchFeatures({ agent_auto_upgrade_window: e.target.value })
                }
                placeholder='例如：03:00-05:00（留空关闭自动升级）'
                className='max-w-xs font-mono text-sm'
              />
              <p className='text-muted-foreground text-xs'>
                按「系统」选项卡所选时区执行，留空表示仅允许手动触发升级。
              </p>
            </div>
            <Button
              type='button'
              size='sm'
              disabled={saveFeaturesMutation.isPending}
              onClick={() => saveFeaturesMutation.mutate(features)}
            >
              <Save className='mr-1.5 size-3.5' />
              {saveFeaturesMutation.isPending ? '保存中…' : '保存扩展功能设置'}
            </Button>
          </div>

          {/* 订阅信息节点 */}
          <div className='space-y-3 rounded-lg border p-4'>
            <div className='flex items-center justify-between'>
              <div className='flex items-center gap-2'>
                <Label
                  htmlFor='enable-sub-info-nodes'
                  className='cursor-pointer font-medium'
                >
                  订阅信息节点
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      开启后，订阅输出时在节点列表顶部添加过期时间和剩余流量信息节点。
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='enable-sub-info-nodes'
                checked={config.enable_sub_info_nodes}
                onCheckedChange={(checked) => {
                  onUpdateConfig({ enable_sub_info_nodes: checked })
                  patchFeatures({ enable_sub_info_nodes: checked })
                }}
                disabled={loadingConfig || isSavingConfig}
              />
            </div>
            {config.enable_sub_info_nodes && (
              <>
                <div className='flex items-start justify-between gap-4 border-t pt-3'>
                  <div className='flex-1 space-y-1'>
                    <Label htmlFor='sub-info-v2ray-only'>
                      仅 v2ray 系客户端注入
                    </Label>
                    <p className='text-muted-foreground text-xs'>
                      开启后信息节点只出现在 v2ray / base64 订阅里；Clash 等
                      YAML 客户端不再注入，避免与响应头流量信息重复显示。
                    </p>
                  </div>
                  <Switch
                    id='sub-info-v2ray-only'
                    checked={config.sub_info_v2ray_only}
                    onCheckedChange={(checked) =>
                      onUpdateConfig({ sub_info_v2ray_only: checked })
                    }
                    disabled={loadingConfig || isSavingConfig}
                  />
                </div>
                <div className='grid grid-cols-1 gap-3 border-t pt-3 sm:grid-cols-2'>
                  <div className='space-y-2'>
                    <Label htmlFor='sub-info-expire-prefix'>过期时间前缀</Label>
                    <Input
                      id='sub-info-expire-prefix'
                      value={subInfoExpirePrefix}
                      onChange={(e) => setSubInfoExpirePrefix(e.target.value)}
                      onBlur={() =>
                        onUpdateConfig({
                          sub_info_expire_prefix: subInfoExpirePrefix,
                        })
                      }
                      disabled={loadingConfig || isSavingConfig}
                      placeholder='📅过期时间'
                    />
                  </div>
                  <div className='space-y-2'>
                    <Label htmlFor='sub-info-traffic-prefix'>剩余流量前缀</Label>
                    <Input
                      id='sub-info-traffic-prefix'
                      value={subInfoTrafficPrefix}
                      onChange={(e) => setSubInfoTrafficPrefix(e.target.value)}
                      onBlur={() =>
                        onUpdateConfig({
                          sub_info_traffic_prefix: subInfoTrafficPrefix,
                        })
                      }
                      disabled={loadingConfig || isSavingConfig}
                      placeholder='⌛剩余流量'
                    />
                  </div>
                </div>
              </>
            )}
          </div>
        </CardContent>
      </Card>

      {/* ip2region 离线库状态 */}
      <Card>
        <CardHeader className='pb-4'>
          <div className='flex flex-wrap items-center justify-between gap-2'>
            <div>
              <CardTitle className='flex items-center gap-2'>
                <MapPin className='text-primary size-5' />
                ip2region 离线地域库
              </CardTitle>
              <CardDescription className='mt-1'>
                用于 8 维流量账本「连接 IP」视图标注归属地与 ISP，通过环境变量{' '}
                <code className='font-mono text-xs'>SUBSEEK_IP2REGION_PATH</code>{' '}
                指定离线 xdb 数据库路径。
              </CardDescription>
            </div>
            <Badge variant='outline'>按环境变量热挂载 / 降级安全</Badge>
          </div>
        </CardHeader>
        <CardContent className='text-muted-foreground space-y-1.5 text-xs'>
          <p>
            默认加载顺序：环境变量{' '}
            <code className='font-mono'>SUBSEEK_IP2REGION_PATH</code> 指定的{' '}
            <code className='font-mono'>ip2region.xdb</code> 文件。
          </p>
          <p>
            更新离线库文件后重启主控服务即可生效；未配置时系统自动降级为无地域标注解析器，不影响流量账本与订阅服务正常运行。
          </p>
        </CardContent>
      </Card>

      {/* 共享 REALITY 优选域名池管理 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-center justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <Globe className='text-primary size-5' />
              共享 REALITY 优选域名池
            </CardTitle>
            <CardDescription className='mt-1'>
              跨服务器共享的 TLS 1.3 / H2 目标域名池，支持 16 并发批量延迟探测。
            </CardDescription>
          </div>
          <Button size='sm' onClick={() => setPoolOpen(true)}>
            管理优选域名池
          </Button>
        </CardHeader>
        <CardContent>
          <div className='grid grid-cols-2 gap-3 sm:grid-cols-4'>
            <div className='rounded-lg border p-3'>
              <div className='text-muted-foreground text-xs'>域名总数</div>
              <div className='mt-1 text-2xl font-semibold tabular-nums'>
                {realitySummary.total}
              </div>
            </div>
            <div className='rounded-lg border p-3'>
              <div className='text-muted-foreground text-xs'>启用中</div>
              <div className='mt-1 text-2xl font-semibold tabular-nums'>
                {realitySummary.enabled}
              </div>
            </div>
            <div className='rounded-lg border p-3'>
              <div className='text-muted-foreground text-xs'>TLS 1.3 正常</div>
              <div className='mt-1 text-2xl font-semibold tabular-nums'>
                {realitySummary.tlsOk}
              </div>
            </div>
            <div className='rounded-lg border p-3'>
              <div className='text-muted-foreground text-xs'>最低探测延迟</div>
              <div className='mt-1 text-2xl font-semibold tabular-nums'>
                {realitySummary.best !== null ? `${realitySummary.best} ms` : '—'}
              </div>
            </div>
          </div>
        </CardContent>
      </Card>

      {/* 全局默认自动限速规则 */}
      <div className='space-y-3'>
        <div className='flex items-center gap-2'>
          <Gauge className='text-primary size-5' />
          <h3 className='text-lg font-semibold'>
            全局默认自动限速规则（SpeedMonitor）
          </h3>
          <Badge variant='outline'>scope=global</Badge>
        </div>
        <SpeedMonitorPanel packages={packages} />
      </div>

      {/* 旧库无损迁移入口 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-center justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <DatabaseZap className='text-primary size-5' />
              旧库无损迁移与入站认领
            </CardTitle>
            <CardDescription className='mt-1'>
              从原版 SQLite 数据库无损导入用户、短链与节点，或扫描认领远程服务器现有
              Xray 入站。
            </CardDescription>
          </div>
          <Button asChild variant='outline'>
            <Link to='/migrate-legacy'>
              前往迁移向导
              <ArrowRight className='ml-1.5 size-4' />
            </Link>
          </Button>
        </CardHeader>
      </Card>

      <RealityDomainPoolDialog
        open={poolOpen}
        onOpenChange={setPoolOpen}
        servers={servers}
      />
    </div>
  )
}
