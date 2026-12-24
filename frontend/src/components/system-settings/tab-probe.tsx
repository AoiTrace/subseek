import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  Copy,
  ExternalLink,
  KeyRound,
  Radar,
  RefreshCw,
  Save,
  Shield,
} from 'lucide-react'
import { toast } from 'sonner'
import {
  getProbeOverview,
  rotateProbeToken,
  runProbeNetcheck,
  updateProbeSettings,
} from '@/features/probe/api'
import { ExternalProbeTab } from '@/features/probe/external-probe-tab'
import type { PortalSettings } from '@/features/probe/types'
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
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'

interface ProbeTabProps {
  active: boolean
}

const EMPTY_PORTAL_SETTINGS: PortalSettings = {
  enabled: false,
  disguise_mode: false,
  require_token_for_api: false,
  probe_token_prefix: '',
  has_token: false,
  site_title: 'Subseek Status',
  globe_enabled: true,
  ping_alert_loss_pct: 5,
  ping_alert_p95_ms: 250,
  ping_alert_jitter_ms: 40,
  gfw_consensus_min_sources: 2,
  gfw_auto_announce: false,
  schedule_enabled: false,
  schedule_interval_sec: 300,
  updated_at: '',
}

export function ProbeTab({ active }: ProbeTabProps) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState<PortalSettings>(EMPTY_PORTAL_SETTINGS)
  const [newToken, setNewToken] = useState('')
  const [dirty, setDirty] = useState(false)

  const overviewQuery = useQuery({
    queryKey: ['probe-center-overview'],
    queryFn: getProbeOverview,
    enabled: active,
  })

  useEffect(() => {
    if (overviewQuery.data?.settings && !dirty) {
      setForm(overviewQuery.data.settings)
    }
  }, [overviewQuery.data?.settings, dirty])

  const patchForm = (patch: Partial<PortalSettings>) => {
    setForm((prev) => ({ ...prev, ...patch }))
    setDirty(true)
  }

  const saveMutation = useMutation({
    mutationFn: () =>
      updateProbeSettings({
        enabled: form.enabled,
        disguise_mode: form.disguise_mode,
        require_token_for_api: form.require_token_for_api,
        site_title: form.site_title.trim() || 'Subseek Status',
        globe_enabled: form.globe_enabled,
        ping_alert_loss_pct: Number(form.ping_alert_loss_pct),
        ping_alert_p95_ms: Number(form.ping_alert_p95_ms),
        ping_alert_jitter_ms: Number(form.ping_alert_jitter_ms),
        gfw_consensus_min_sources: Number(form.gfw_consensus_min_sources),
        gfw_auto_announce: form.gfw_auto_announce,
        schedule_enabled: form.schedule_enabled,
        schedule_interval_sec: Number(form.schedule_interval_sec),
      }),
    onSuccess: (res) => {
      setDirty(false)
      if (res.settings) setForm(res.settings)
      toast.success('内置探针设置已保存')
      void queryClient.invalidateQueries({ queryKey: ['probe-center-overview'] })
      void queryClient.invalidateQueries({ queryKey: ['public-probe-mode'] })
    },
    onError: () => toast.error('保存探针设置失败，请检查参数范围'),
  })

  const rotateMutation = useMutation({
    mutationFn: rotateProbeToken,
    onSuccess: (data) => {
      setNewToken(data.token)
      toast.success('已生成新探针 Token（仅显示一次）')
      void queryClient.invalidateQueries({ queryKey: ['probe-center-overview'] })
    },
    onError: () => toast.error('轮换探针 Token 失败'),
  })

  const netcheckMutation = useMutation({
    mutationFn: () =>
      runProbeNetcheck({
        run_cn_ping: true,
        run_return_route: true,
        run_media_unlock: true,
      }),
    onSuccess: (res) => {
      toast.success(
        `已完成巡检：${res.checked_servers} 台成功，${res.failed_servers} 台失败，新增告警 ${res.new_alerts}`
      )
      void queryClient.invalidateQueries({ queryKey: ['probe-center-overview'] })
    },
    onError: () => toast.error('触发立即巡检失败'),
  })

  const servers = overviewQuery.data?.servers ?? []
  const schedulerRunning = Boolean(overviewQuery.data?.scheduler_running)

  return (
    <div className='space-y-6'>
      <div className='flex flex-wrap items-center justify-between gap-3 rounded-lg border p-4'>
        <div>
          <h3 className='flex items-center gap-2 text-base font-semibold'>
            <Radar className='text-primary size-5' />
            探针中心与伪装状态页配置
          </h3>
          <p className='text-muted-foreground mt-0.5 text-xs'>
            内置探针支持伪装状态页、3D 地球、CN Ping P95 告警、三网回程及 24 项流媒体 /
            AI 解锁巡检，并兼容旧版外部探针数据源。
          </p>
        </div>
        <div className='flex flex-wrap items-center gap-2'>
          <Button
            type='button'
            variant='outline'
            size='sm'
            disabled={netcheckMutation.isPending}
            onClick={() => netcheckMutation.mutate()}
          >
            <RefreshCw
              className={`mr-1.5 size-3.5 ${netcheckMutation.isPending ? 'animate-spin' : ''}`}
            />
            {netcheckMutation.isPending ? '巡检中…' : '立即执行三网/解锁巡检'}
          </Button>
          <Button asChild size='sm'>
            <Link to='/probe'>
              打开探针页
              <ExternalLink className='ml-1.5 size-3.5' />
            </Link>
          </Button>
        </div>
      </div>

      <Tabs defaultValue='builtin' className='space-y-4'>
        <TabsList>
          <TabsTrigger value='builtin'>内置探针门户设置</TabsTrigger>
          <TabsTrigger value='external'>兼容旧外部探针（哪吒 / Komari）</TabsTrigger>
        </TabsList>

        <TabsContent value='builtin' className='space-y-6'>
          <Card>
            <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
              <div>
                <CardTitle className='flex items-center gap-2 text-base'>
                  <Shield className='text-primary size-4' />
                  伪装模式与页面展示
                </CardTitle>
                <CardDescription>
                  控制访客伪装大盘、公开 API 鉴权与 3D 地球展示选项。
                </CardDescription>
              </div>
              <div className='flex items-center gap-2'>
                {dirty && <Badge variant='secondary'>未保存变更</Badge>}
                <Badge variant={schedulerRunning ? 'default' : 'outline'}>
                  调度器：{schedulerRunning ? '运行中' : '休眠（零开销）'}
                </Badge>
              </div>
            </CardHeader>
            <CardContent className='space-y-5'>
              <div className='grid grid-cols-1 gap-4 sm:grid-cols-2'>
                <div className='flex items-center justify-between rounded-lg border p-3'>
                  <div>
                    <Label>启用内置探针公开 API</Label>
                    <p className='text-muted-foreground text-xs'>
                      关闭后 /api/public/probe-* 返回 403
                    </p>
                  </div>
                  <Switch
                    checked={form.enabled}
                    onCheckedChange={(v) => patchForm({ enabled: v })}
                  />
                </div>
                <div className='flex items-center justify-between rounded-lg border p-3'>
                  <div>
                    <Label>伪装成探针模式</Label>
                    <p className='text-muted-foreground text-xs'>
                      未登录访客默认展示纯净监控页；Ctrl+Shift+L 呼出登录
                    </p>
                  </div>
                  <Switch
                    checked={form.disguise_mode}
                    onCheckedChange={(v) => patchForm({ disguise_mode: v })}
                  />
                </div>
                <div className='flex items-center justify-between rounded-lg border p-3'>
                  <div>
                    <Label>公开 API 强制校验 Token</Label>
                    <p className='text-muted-foreground text-xs'>
                      开启后须携带 X-Subseek-Probe-Token 请求头
                    </p>
                  </div>
                  <Switch
                    checked={form.require_token_for_api}
                    onCheckedChange={(v) =>
                      patchForm({ require_token_for_api: v })
                    }
                  />
                </div>
                <div className='flex items-center justify-between rounded-lg border p-3'>
                  <div>
                    <Label>启用 3D 旋转地球</Label>
                    <p className='text-muted-foreground text-xs'>
                      在公开状态页展示节点地理分布地球仪
                    </p>
                  </div>
                  <Switch
                    checked={form.globe_enabled}
                    onCheckedChange={(v) => patchForm({ globe_enabled: v })}
                  />
                </div>
              </div>

              <div className='grid grid-cols-1 gap-4 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label htmlFor='probe-title-input'>公开探针标题</Label>
                  <Input
                    id='probe-title-input'
                    value={form.site_title}
                    onChange={(e) => patchForm({ site_title: e.target.value })}
                    placeholder='Subseek Status'
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>X-Subseek-Probe-Token</Label>
                  <div className='flex items-center gap-2'>
                    <code className='bg-muted flex-1 rounded border px-2.5 py-2 font-mono text-xs'>
                      {form.has_token
                        ? `${form.probe_token_prefix}…`
                        : '尚未生成'}
                    </code>
                    <Button
                      type='button'
                      size='sm'
                      variant='outline'
                      disabled={rotateMutation.isPending}
                      onClick={() => rotateMutation.mutate()}
                    >
                      <KeyRound className='mr-1 size-3.5' />
                      轮换
                    </Button>
                  </div>
                </div>
              </div>

              {newToken && (
                <div className='flex items-center gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 p-3'>
                  <code className='flex-1 overflow-x-auto font-mono text-xs'>
                    {newToken}
                  </code>
                  <Button
                    type='button'
                    size='sm'
                    variant='outline'
                    onClick={() => {
                      navigator.clipboard?.writeText(newToken)
                      toast.success('已复制新探针 Token')
                    }}
                  >
                    <Copy className='mr-1 size-3.5' />
                    复制
                  </Button>
                </div>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className='pb-4'>
              <CardTitle className='text-base'>
                网络延迟预警阈值、GFW 共识与巡检周期
              </CardTitle>
              <CardDescription>
                配置丢包 / P95 延迟 / 抖动告警阈值，以及三网回程与 24 项流媒体 / AI
                解锁定时巡检间隔。
              </CardDescription>
            </CardHeader>
            <CardContent className='space-y-5'>
              <div className='grid grid-cols-1 gap-4 sm:grid-cols-3'>
                <div className='space-y-1.5'>
                  <Label>丢包告警阈值 (%)</Label>
                  <Input
                    type='number'
                    step='0.5'
                    min={0}
                    max={100}
                    value={form.ping_alert_loss_pct}
                    onChange={(e) =>
                      patchForm({
                        ping_alert_loss_pct: Number(e.target.value) || 0,
                      })
                    }
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>P95 延迟预警阈值 (ms)</Label>
                  <Input
                    type='number'
                    min={10}
                    value={form.ping_alert_p95_ms}
                    onChange={(e) =>
                      patchForm({
                        ping_alert_p95_ms: Number(e.target.value) || 0,
                      })
                    }
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>网络抖动阈值 (ms)</Label>
                  <Input
                    type='number'
                    min={0}
                    value={form.ping_alert_jitter_ms}
                    onChange={(e) =>
                      patchForm({
                        ping_alert_jitter_ms: Number(e.target.value) || 0,
                      })
                    }
                  />
                </div>
              </div>

              <div className='grid grid-cols-1 gap-4 border-t pt-4 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label>被墙共识最少探测源数</Label>
                  <Input
                    type='number'
                    min={1}
                    max={20}
                    value={form.gfw_consensus_min_sources}
                    onChange={(e) =>
                      patchForm({
                        gfw_consensus_min_sources: Number(e.target.value) || 1,
                      })
                    }
                  />
                </div>
                <div className='flex items-center justify-between rounded-lg border p-3'>
                  <div>
                    <Label>被墙 / 恢复自动发布公告</Label>
                    <p className='text-muted-foreground text-xs'>
                      共识状态切换时自动推送至公告中心与 TG
                    </p>
                  </div>
                  <Switch
                    checked={form.gfw_auto_announce}
                    onCheckedChange={(v) =>
                      patchForm({ gfw_auto_announce: v })
                    }
                  />
                </div>
              </div>

              <div className='grid grid-cols-1 gap-4 border-t pt-4 sm:grid-cols-2'>
                <div className='flex items-center justify-between rounded-lg border p-3'>
                  <div>
                    <Label>启用定时巡检调度</Label>
                    <p className='text-muted-foreground text-xs'>
                      关闭时零常驻后台协程，仅手动点击触发
                    </p>
                  </div>
                  <Switch
                    checked={form.schedule_enabled}
                    onCheckedChange={(v) => patchForm({ schedule_enabled: v })}
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>三网回程 / 解锁巡检周期 (秒)</Label>
                  <Input
                    type='number'
                    min={30}
                    max={86400}
                    disabled={!form.schedule_enabled}
                    value={form.schedule_interval_sec}
                    onChange={(e) =>
                      patchForm({
                        schedule_interval_sec: Number(e.target.value) || 300,
                      })
                    }
                  />
                </div>
              </div>

              <div className='flex justify-end'>
                <Button
                  disabled={saveMutation.isPending || overviewQuery.isLoading}
                  onClick={() => saveMutation.mutate()}
                >
                  <Save className='mr-1.5 size-4' />
                  {saveMutation.isPending ? '保存中…' : '保存探针设置'}
                </Button>
              </div>
            </CardContent>
          </Card>

          <Card>
            <CardHeader className='pb-3'>
              <CardTitle className='text-base'>
                探针服务器可见性与采集概览 ({servers.length})
              </CardTitle>
              <CardDescription>
                公开状态页默认脱敏输出，仅展示主机名称、地区、负载、回程徽标与解锁汇总，绝不泄露真实
                IP。
              </CardDescription>
            </CardHeader>
            <CardContent className='overflow-x-auto'>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>服务器</TableHead>
                    <TableHead>地区</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead>CPU / 内存</TableHead>
                    <TableHead>回程标识</TableHead>
                    <TableHead>解锁汇总</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {servers.length === 0 ? (
                    <TableRow>
                      <TableCell
                        colSpan={6}
                        className='text-muted-foreground py-6 text-center text-sm'
                      >
                        暂无纳入探针采集的服务器
                      </TableCell>
                    </TableRow>
                  ) : (
                    servers.map((srv) => (
                      <TableRow key={srv.id}>
                        <TableCell className='font-medium'>{srv.name}</TableCell>
                        <TableCell className='text-xs'>
                          {srv.region || '—'}
                        </TableCell>
                        <TableCell>
                          <Badge
                            variant={srv.online ? 'default' : 'secondary'}
                          >
                            {srv.online ? '在线' : '离线'}
                          </Badge>
                        </TableCell>
                        <TableCell className='font-mono text-xs'>
                          {srv.cpu_pct.toFixed(1)}% / {srv.mem_pct.toFixed(1)}%
                        </TableCell>
                        <TableCell>
                          <div className='flex flex-wrap gap-1'>
                            {Object.entries(srv.return_badges ?? {}).length ===
                            0 ? (
                              <span className='text-muted-foreground text-xs'>
                                —
                              </span>
                            ) : (
                              Object.entries(srv.return_badges).map(
                                ([carrier, code]) => (
                                  <Badge
                                    key={carrier}
                                    variant='outline'
                                    className='text-[10px]'
                                  >
                                    {carrier}: {code}
                                  </Badge>
                                )
                              )
                            )}
                          </div>
                        </TableCell>
                        <TableCell className='font-mono text-xs'>
                          {srv.unlock_summary
                            ? `${srv.unlock_summary.unlocked}/${srv.unlock_summary.total}`
                            : '—'}
                        </TableCell>
                      </TableRow>
                    ))
                  )}
                </TableBody>
              </Table>
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value='external'>
          <ExternalProbeTab enabled={active} />
        </TabsContent>
      </Tabs>
    </div>
  )
}
