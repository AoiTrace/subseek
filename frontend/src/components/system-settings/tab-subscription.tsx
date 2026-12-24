import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  Check,
  CircleHelp,
  Minus,
  RotateCcw,
  Save,
  ShieldCheck,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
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
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { NodeProbePanel } from '@/components/node-probe-dialog'
import { CACertNoPinCard } from './ca-cert-no-pin-card'
import {
  DEFAULT_PROTOCOL_FILTERS,
  FILTER_CLIENTS,
  PROTOCOL_FILTER_ITEMS,
  updateExtendedSystemSettings,
  type ExtendedSystemSettings,
  type ProtocolFilterSettings,
  type UserConfig,
} from './phase3-settings-api'

interface SubscriptionTabProps {
  active: boolean
  config: UserConfig
  loadingConfig: boolean
  isSavingConfig: boolean
  onUpdateConfig: (updates: Partial<UserConfig>) => void
  extended: ExtendedSystemSettings
}

export function SubscriptionTab({
  active,
  config,
  loadingConfig,
  isSavingConfig,
  onUpdateConfig,
  extended,
}: SubscriptionTabProps) {
  const queryClient = useQueryClient()
  const [nodeNameFilter, setNodeNameFilter] = useState(config.node_name_filter)
  const [cacheExpireMinutes, setCacheExpireMinutes] = useState(
    config.cache_expire_minutes
  )
  const [filters, setFilters] = useState<ProtocolFilterSettings>(
    extended.protocol_filters
  )
  const [filtersDirty, setFiltersDirty] = useState(false)

  useEffect(() => {
    setNodeNameFilter(config.node_name_filter)
  }, [config.node_name_filter])

  useEffect(() => {
    setCacheExpireMinutes(config.cache_expire_minutes)
  }, [config.cache_expire_minutes])

  useEffect(() => {
    if (!filtersDirty) {
      setFilters(extended.protocol_filters)
    }
  }, [extended.protocol_filters, filtersDirty])

  const saveFiltersMutation = useMutation({
    mutationFn: (next: ProtocolFilterSettings) =>
      updateExtendedSystemSettings({
        ...extended,
        protocol_filters: next,
      }),
    onSuccess: (saved) => {
      setFiltersDirty(false)
      setFilters(saved.protocol_filters)
      queryClient.setQueryData(['system-settings-extended'], saved)
      toast.success('扩展协议下发过滤策略已保存')
    },
    onError: handleServerError,
  })

  return (
    <div className='space-y-6'>
      {/* 外部订阅同步设置 */}
      <Card>
        <CardHeader className='pb-4'>
          <CardTitle>外部订阅同步与输出格式</CardTitle>
          <CardDescription>
            配置外部订阅定时同步行为、客户端兼容模式与 Clash 输出格式。
          </CardDescription>
        </CardHeader>
        <CardContent className='space-y-4'>
          <div className='grid grid-cols-1 gap-3 sm:grid-cols-2'>
            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='flex items-center gap-2'>
                <Label htmlFor='sync-traffic' className='cursor-pointer'>
                  同步外部订阅流量信息
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>开启后，流量信息数据包含外部订阅的流量信息</p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='sync-traffic'
                checked={config.sync_traffic}
                onCheckedChange={(checked) =>
                  onUpdateConfig({ sync_traffic: checked })
                }
                disabled={loadingConfig || isSavingConfig}
              />
            </div>

            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='flex items-center gap-2'>
                <Label htmlFor='append-sub-info' className='cursor-pointer'>
                  节点名称追加订阅信息
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      开启后，同步外部订阅时在节点名称后追加剩余流量和剩余天数，例如：节点名
                      398.22GB📊 26Days⏳
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='append-sub-info'
                checked={config.append_sub_info}
                onCheckedChange={(checked) =>
                  onUpdateConfig({ append_sub_info: checked })
                }
                disabled={loadingConfig || isSavingConfig}
              />
            </div>

            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='flex items-center gap-2'>
                <Label
                  htmlFor='sub-client-compatibility-mode'
                  className='cursor-pointer'
                >
                  客户端兼容模式
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>自动过滤不兼容的节点（如 WireGuard），仅记录日志不报错。</p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='sub-client-compatibility-mode'
                checked={config.client_compatibility_mode}
                onCheckedChange={(checked) =>
                  onUpdateConfig({ client_compatibility_mode: checked })
                }
                disabled={loadingConfig || isSavingConfig}
              />
            </div>

            <div className='flex items-center justify-between rounded-lg border p-3'>
              <div className='flex items-center gap-2'>
                <Label className='cursor-default'>订阅输出格式</Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      选择 Clash 订阅的输出格式（YAML / JSON）。仅影响 Clash
                      格式订阅，不影响 Surge、sing-box 等格式。
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <div className='flex gap-1'>
                {[
                  { value: 'yaml', label: 'YAML' },
                  { value: 'json', label: 'JSON' },
                ].map((opt) => (
                  <button
                    key={opt.value}
                    type='button'
                    onClick={() =>
                      onUpdateConfig({ subscription_output_format: opt.value })
                    }
                    disabled={loadingConfig || isSavingConfig}
                    className={`rounded-md border px-3 py-1 text-xs transition-colors ${
                      config.subscription_output_format === opt.value
                        ? 'bg-primary text-primary-foreground border-primary'
                        : 'bg-background hover:bg-muted border-border'
                    }`}
                  >
                    {opt.label}
                  </button>
                ))}
              </div>
            </div>

            <div className='flex items-center justify-between rounded-lg border p-3 sm:col-span-2'>
              <div className='flex items-center gap-2'>
                <Label
                  htmlFor='sub-enable-traffic-header'
                  className='cursor-pointer'
                >
                  订阅响应头流量信息（subscription-userinfo）
                </Label>
                <Tooltip>
                  <TooltipTrigger asChild>
                    <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                  </TooltipTrigger>
                  <TooltipContent side='top' className='max-w-xs'>
                    <p>
                      开启后，在响应头写入精确的 upload / download / total /
                      expire 字段。
                    </p>
                  </TooltipContent>
                </Tooltip>
              </div>
              <Switch
                id='sub-enable-traffic-header'
                checked={config.enable_sub_traffic_header}
                onCheckedChange={(checked) =>
                  onUpdateConfig({ enable_sub_traffic_header: checked })
                }
                disabled={loadingConfig || isSavingConfig}
              />
            </div>
          </div>

          <div className='space-y-2 border-t pt-3'>
            <div className='flex items-center gap-2'>
              <Label htmlFor='node-name-filter'>节点名称过滤</Label>
              <Tooltip>
                <TooltipTrigger asChild>
                  <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                </TooltipTrigger>
                <TooltipContent side='right' className='max-w-xs'>
                  <p>
                    使用正则表达式过滤节点名称，匹配的节点将被排除。留空则不过滤。
                  </p>
                </TooltipContent>
              </Tooltip>
            </div>
            <Input
              id='node-name-filter'
              value={nodeNameFilter}
              onChange={(e) => setNodeNameFilter(e.target.value)}
              onBlur={() =>
                onUpdateConfig({ node_name_filter: nodeNameFilter })
              }
              disabled={loadingConfig || isSavingConfig}
              placeholder='剩余|流量|到期|订阅|时间|重置'
            />
            <p className='text-muted-foreground text-xs'>
              正则表达式，匹配的节点将在同步时被过滤掉
            </p>
          </div>

          <div className='flex items-center justify-between border-t pt-3'>
            <div className='flex items-center gap-2'>
              <Label htmlFor='force-sync-external' className='cursor-pointer'>
                拉取订阅时强制同步外部订阅
              </Label>
              <Tooltip>
                <TooltipTrigger asChild>
                  <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                </TooltipTrigger>
                <TooltipContent side='right' className='max-w-xs'>
                  <p>
                    开启后，从订阅链接获取订阅时将重新获取外部订阅链接的最新节点
                  </p>
                </TooltipContent>
              </Tooltip>
            </div>
            <Switch
              id='force-sync-external'
              checked={config.force_sync_external}
              onCheckedChange={(checked) =>
                onUpdateConfig({ force_sync_external: checked })
              }
              disabled={loadingConfig || isSavingConfig}
            />
          </div>

          {config.force_sync_external && (
            <div className='bg-muted/30 -mx-6 space-y-4 rounded-b-lg border-t px-6 py-4 pt-3'>
              <div className='space-y-2'>
                <Label>匹配规则</Label>
                <RadioGroup
                  value={config.match_rule}
                  onValueChange={(value) =>
                    onUpdateConfig({ match_rule: value })
                  }
                  disabled={loadingConfig || isSavingConfig}
                  className='flex flex-wrap gap-4'
                >
                  <div className='flex items-center space-x-2'>
                    <RadioGroupItem value='node_name' id='match-node-name' />
                    <Label
                      htmlFor='match-node-name'
                      className='cursor-pointer font-normal'
                    >
                      节点名称
                    </Label>
                  </div>
                  <div className='flex items-center space-x-2'>
                    <RadioGroupItem
                      value='server_port'
                      id='match-server-port'
                    />
                    <Label
                      htmlFor='match-server-port'
                      className='cursor-pointer font-normal'
                    >
                      服务器:端口
                    </Label>
                  </div>
                  <div className='flex items-center space-x-2'>
                    <RadioGroupItem
                      value='type_server_port'
                      id='match-type-server-port'
                    />
                    <Label
                      htmlFor='match-type-server-port'
                      className='cursor-pointer font-normal'
                    >
                      类型:服务器:端口
                    </Label>
                  </div>
                  <div className='flex items-center space-x-2'>
                    <RadioGroupItem
                      value='type_server_port_cred'
                      id='match-type-server-port-cred'
                    />
                    <Label
                      htmlFor='match-type-server-port-cred'
                      className='cursor-pointer font-normal'
                    >
                      类型:服务器:端口:凭据
                    </Label>
                  </div>
                </RadioGroup>
              </div>

              <div className='border-border/50 space-y-2 border-t pt-3'>
                <Label>同步范围</Label>
                <RadioGroup
                  value={config.sync_scope}
                  onValueChange={(value) =>
                    onUpdateConfig({ sync_scope: value })
                  }
                  disabled={loadingConfig || isSavingConfig}
                  className='flex flex-wrap gap-4'
                >
                  <div className='flex items-center space-x-2'>
                    <RadioGroupItem value='saved_only' id='sync-saved-only' />
                    <Label
                      htmlFor='sync-saved-only'
                      className='cursor-pointer font-normal'
                    >
                      仅同步已保存节点
                    </Label>
                  </div>
                  <div className='flex items-center space-x-2'>
                    <RadioGroupItem value='all' id='sync-all' />
                    <Label
                      htmlFor='sync-all'
                      className='cursor-pointer font-normal'
                    >
                      同步所有节点
                    </Label>
                  </div>
                </RadioGroup>
              </div>

              <div className='border-border/50 flex items-center justify-between border-t pt-3'>
                <div className='flex items-center gap-2'>
                  <Label htmlFor='keep-node-name' className='cursor-pointer'>
                    保留当前节点名称
                  </Label>
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                    </TooltipTrigger>
                    <TooltipContent side='right' className='max-w-xs'>
                      <p>
                        开启后，同步时保留数据库中的节点名称，不使用外部订阅的节点名称
                      </p>
                    </TooltipContent>
                  </Tooltip>
                </div>
                <Switch
                  id='keep-node-name'
                  checked={config.keep_node_name}
                  onCheckedChange={(checked) =>
                    onUpdateConfig({ keep_node_name: checked })
                  }
                  disabled={loadingConfig || isSavingConfig}
                />
              </div>

              <div className='border-border/50 space-y-2 border-t pt-3'>
                <div className='flex items-center gap-2'>
                  <Label htmlFor='cache-expire-minutes'>
                    缓存过期时间（分钟）
                  </Label>
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <CircleHelp className='text-muted-foreground h-4 w-4 cursor-help' />
                    </TooltipTrigger>
                    <TooltipContent side='right' className='max-w-xs'>
                      <p>
                        设置为0表示每次获取订阅时都重新拉取。大于0时，只有超过设置的分钟数才会重新拉取
                      </p>
                    </TooltipContent>
                  </Tooltip>
                </div>
                <Input
                  id='cache-expire-minutes'
                  type='number'
                  min='0'
                  value={cacheExpireMinutes}
                  onChange={(e) =>
                    setCacheExpireMinutes(parseInt(e.target.value, 10) || 0)
                  }
                  onBlur={() =>
                    onUpdateConfig({ cache_expire_minutes: cacheExpireMinutes })
                  }
                  disabled={loadingConfig || isSavingConfig}
                  placeholder='0'
                  className='w-32'
                />
                <p className='text-destructive text-xs'>
                  注意：每次都更新订阅会影响获取订阅接口的响应速度
                </p>
              </div>
            </div>
          )}
        </CardContent>
      </Card>

      {/* 第三方扩展协议按客户端过滤开关矩阵 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <ShieldCheck className='text-primary size-5' />
              第三方扩展协议按客户端过滤开关矩阵
            </CardTitle>
            <CardDescription className='mt-1'>
              开启某项扩展协议后，动态订阅引擎仅会向矩阵中标记兼容的客户端下发对应节点；关闭时对全部客户端自动滤除。
            </CardDescription>
          </div>
          <div className='flex items-center gap-2'>
            {filtersDirty && <Badge variant='secondary'>未保存变更</Badge>}
            <Button
              type='button'
              size='sm'
              variant='outline'
              onClick={() => {
                setFilters({ ...DEFAULT_PROTOCOL_FILTERS })
                setFiltersDirty(true)
              }}
            >
              <RotateCcw className='mr-1.5 size-3.5' />
              恢复默认
            </Button>
            <Button
              type='button'
              size='sm'
              disabled={saveFiltersMutation.isPending}
              onClick={() => saveFiltersMutation.mutate(filters)}
            >
              <Save className='mr-1.5 size-3.5' />
              {saveFiltersMutation.isPending ? '保存中…' : '保存过滤策略'}
            </Button>
          </div>
        </CardHeader>
        <CardContent className='overflow-x-auto'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className='min-w-[180px]'>扩展协议</TableHead>
                <TableHead className='text-center text-xs'>总开关</TableHead>
                {FILTER_CLIENTS.map((c) => (
                  <TableHead key={c.key} className='px-2 text-center text-xs'>
                    {c.label}
                  </TableHead>
                ))}
              </TableRow>
            </TableHeader>
            <TableBody>
              {PROTOCOL_FILTER_ITEMS.map((item) => {
                const enabled = filters[item.key] === true
                return (
                  <TableRow key={item.key}>
                    <TableCell>
                      <div className='text-sm font-medium'>{item.label}</div>
                      <div className='text-muted-foreground text-xs'>
                        {item.desc}
                      </div>
                    </TableCell>
                    <TableCell className='text-center'>
                      <div className='flex justify-center'>
                        <Switch
                          aria-label={item.label}
                          checked={enabled}
                          onCheckedChange={(checked) => {
                            setFilters((prev) => ({
                              ...prev,
                              [item.key]: checked,
                            }))
                            setFiltersDirty(true)
                          }}
                        />
                      </div>
                    </TableCell>
                    {FILTER_CLIENTS.map((c) => {
                      const supported = item.supportedClients.includes(c.key)
                      const activeDeliver = enabled && supported
                      return (
                        <TableCell key={c.key} className='px-2 text-center'>
                          <div className='flex justify-center'>
                            {activeDeliver ? (
                              <span
                                title='下发'
                                className='inline-flex size-5 items-center justify-center rounded-full bg-emerald-500/15 text-emerald-600 dark:text-emerald-400'
                              >
                                <Check className='size-3.5' />
                              </span>
                            ) : (
                              <span
                                title={
                                  supported ? '已被总开关过滤' : '客户端不兼容，自动滤除'
                                }
                                className='text-muted-foreground/50 inline-flex size-5 items-center justify-center'
                              >
                                <Minus className='size-3.5' />
                              </span>
                            )}
                          </div>
                        </TableCell>
                      )
                    })}
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        </CardContent>
      </Card>

      {/* 正规 CA 证书节点不固定证书指纹 */}
      <CACertNoPinCard />

      {/* 外部节点定时连通性探测 */}
      <Card>
        <CardHeader className='pb-4'>
          <CardTitle className='flex items-center gap-2'>
            <Activity className='text-primary size-5' />
            外部节点定时连通性探测
          </CardTitle>
          <CardDescription>
            定时通过 mihomo 真连节点验证可用性与延迟，支持掉线自动重拉外部订阅及自动剔除不可用节点。
          </CardDescription>
        </CardHeader>
        <CardContent>
          <NodeProbePanel active={active} />
        </CardContent>
      </Card>
    </div>
  )
}
