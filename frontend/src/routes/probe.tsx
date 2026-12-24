import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, useNavigate } from '@tanstack/react-router'
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Globe,
  Play,
  RefreshCw,
  Server,
  Settings2,
  ShieldAlert,
} from 'lucide-react'
import { toast } from 'sonner'
import { countryCodeToFlag } from '@/lib/country-flag'
import { profileQueryFn } from '@/lib/profile'
import { useAuthStore } from '@/stores/auth-store'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Progress } from '@/components/ui/progress'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import {
  ackProbeAlert,
  getProbeInsights,
  getProbeOverview,
  runProbeNetcheck,
  useProbeModeQuery,
} from '@/features/probe/api'
import { DisguiseProbeView } from '@/features/probe/disguise-probe-view'
import { ExternalProbeTab } from '@/features/probe/external-probe-tab'
import { ProbeGlobe } from '@/features/probe/probe-globe'
import { ProbeInsights } from '@/features/probe/probe-insights'
import { ProbePingMatrix } from '@/features/probe/probe-ping-matrix'
import { ProbeSettingsDrawer } from '@/features/probe/probe-settings-drawer'
import { ProbeUnlockMatrix } from '@/features/probe/probe-unlock-matrix'
import { formatByteSize, formatSpeed, formatUptime } from '@/features/probe/types'

export const Route = createFileRoute('/probe')({
  component: ProbeCenterPage,
})

function ProbeCenterPage() {
  const { auth } = useAuthStore()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [settingsOpen, setSettingsOpen] = useState(false)
  const [selectedServerId, setSelectedServerId] = useState<number | null>(null)
  const [activeTab, setActiveTab] = useState('overview')

  const isAuthenticated = Boolean(auth.accessToken)
  const { data: probeMode, isLoading: probeModeLoading } = useProbeModeQuery()

  useEffect(() => {
    if (isAuthenticated || probeModeLoading) return
    if (!(probeMode?.enabled && probeMode?.disguise_mode)) {
      void navigate({ to: '/login', replace: true })
    }
  }, [isAuthenticated, probeModeLoading, probeMode, navigate])

  const { data: profile, isLoading: profileLoading } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: isAuthenticated,
    staleTime: 5 * 60 * 1000,
  })
  const isAdmin = Boolean(profile?.is_admin)

  const {
    data: overview,
    isLoading: overviewLoading,
    refetch: refetchOverview,
  } = useQuery({
    queryKey: ['probe-center-overview'],
    queryFn: getProbeOverview,
    enabled: Boolean(isAuthenticated && isAdmin),
    refetchInterval: 20_000,
  })

  const {
    data: insights,
    isLoading: insightsLoading,
    refetch: refetchInsights,
  } = useQuery({
    queryKey: ['probe-center-insights'],
    queryFn: getProbeInsights,
    enabled: Boolean(isAuthenticated && isAdmin),
    refetchInterval: 30_000,
  })

  const netcheckMutation = useMutation({
    mutationFn: (serverId: number) =>
      runProbeNetcheck({
        server_id: serverId,
        run_cn_ping: true,
        run_return_route: true,
        run_media_unlock: true,
      }),
    onSuccess: (res) => {
      toast.success(
        `巡检完成：成功 ${res.checked_servers} 台，失败 ${res.failed_servers} 台，新告警 ${res.new_alerts} 条，GFW 事件 ${res.gfw_events} 条`
      )
      queryClient.invalidateQueries({ queryKey: ['probe-center-overview'] })
      queryClient.invalidateQueries({ queryKey: ['probe-center-insights'] })
    },
    onError: (err) => {
      toast.error(err instanceof Error ? err.message : '巡检触发失败（可能未连接受控 Agent）')
    },
  })

  const ackMutation = useMutation({
    mutationFn: ackProbeAlert,
    onSuccess: () => {
      toast.success('告警已确认')
      queryClient.invalidateQueries({ queryKey: ['probe-center-overview'] })
    },
  })

  if (!isAuthenticated) {
    if (probeModeLoading) {
      return (
        <div className='bg-background min-h-svh'>
          <main className='mx-auto w-full max-w-7xl px-4 pt-24 pb-10 sm:px-6'>
            <Card className='border-dashed shadow-none'>
              <CardHeader>
                <CardTitle>加载中…</CardTitle>
                <CardDescription>正在检查探针门户状态。</CardDescription>
              </CardHeader>
            </Card>
          </main>
        </div>
      )
    }
    if (probeMode?.enabled && probeMode?.disguise_mode) {
      return (
        <DisguiseProbeView
          title={probeMode.site_title || probeMode.title}
          globeEnabled={probeMode.globe_enabled}
          onUnlockLogin={() => {
            void navigate({ to: '/login', search: { unlock: '1' } as any })
          }}
        />
      )
    }
    return null
  }

  if (profileLoading || (isAdmin && overviewLoading && !overview)) {
    return (
      <div className='bg-background min-h-svh'>
        <main className='mx-auto w-full max-w-7xl px-4 pt-24 pb-10 sm:px-6'>
          <Card className='border-dashed shadow-none'>
            <CardHeader>
              <CardTitle>加载中…</CardTitle>
              <CardDescription>正在读取内置探针大盘与配置，请稍候。</CardDescription>
            </CardHeader>
          </Card>
        </main>
      </div>
    )
  }

  if (!isAdmin) {
    return (
      <div className='bg-background min-h-svh'>
        <main className='mx-auto flex w-full max-w-3xl flex-col items-center justify-center px-4 pt-24 pb-20 text-center sm:px-6'>
          <Card className='w-full border-dashed shadow-none'>
            <CardHeader>
              <CardTitle>权限不足</CardTitle>
              <CardDescription>仅管理员可管理内置探针中心与外部探针数据源。</CardDescription>
            </CardHeader>
          </Card>
        </main>
      </div>
    )
  }

  const servers = overview?.servers ?? []
  const onlineCount = servers.filter((s) => s.online).length
  const unackedAlerts = (overview?.alerts ?? []).filter((a) => !a.acknowledged)
  const blockedGFW = (overview?.gfw_states ?? []).filter((g) => g.state === 'blocked')
  const avgCpu = servers.length
    ? servers.reduce((acc, s) => acc + s.cpu_pct, 0) / servers.length
    : 0
  const totalBw = servers.reduce((acc, s) => acc + s.net_rx_bps + s.net_tx_bps, 0)

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        {/* Header */}
        <section className='flex flex-col gap-4 lg:flex-row lg:items-center lg:justify-between'>
          <div>
            <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight sm:text-3xl'>
              <Globe className='text-primary size-7' />
              内置探针中心与伪装门户
            </h1>
            <p className='text-muted-foreground mt-1 text-sm'>
              3D 全球态势、PRO 7 项高级洞察、三网 Ping 与回程矩阵、24 项流媒体 / AI 解锁、多源被墙共识，及外部探针数据源兼容。
            </p>
          </div>
          <div className='flex flex-wrap items-center gap-2'>
            <Badge variant={overview?.settings.disguise_mode ? 'default' : 'outline'}>
              {overview?.settings.disguise_mode ? '伪装模式已开启' : '伪装模式未开启'}
            </Badge>
            <Badge variant='secondary'>
              定时巡检：{overview?.scheduler_running ? '运行中' : '休眠（零开销）'}
            </Badge>
            <Button
              size='sm'
              onClick={() => netcheckMutation.mutate(0)}
              disabled={netcheckMutation.isPending}
            >
              <Play className='mr-1.5 size-4' />
              {netcheckMutation.isPending ? '巡检中…' : '立即巡检'}
            </Button>
            <Button
              size='sm'
              variant='outline'
              onClick={() => {
                void refetchOverview()
                void refetchInsights()
              }}
            >
              <RefreshCw className='mr-1.5 size-4' />
              刷新
            </Button>
            <Button size='sm' variant='outline' onClick={() => setSettingsOpen(true)}>
              <Settings2 className='mr-1.5 size-4' />
              伪装与 Token 设置
            </Button>
          </div>
        </section>

        {/* KPI Bar */}
        <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
          <Card>
            <CardContent className='flex items-center justify-between p-4'>
              <div>
                <div className='text-muted-foreground text-xs'>在线节点</div>
                <div className='mt-1 font-mono text-2xl font-bold'>
                  {onlineCount} / {servers.length}
                </div>
              </div>
              <Server className='size-7 text-emerald-500/80' />
            </CardContent>
          </Card>
          <Card>
            <CardContent className='flex items-center justify-between p-4'>
              <div>
                <div className='text-muted-foreground text-xs'>平均负载 / 总吞吐</div>
                <div className='mt-1 font-mono text-lg font-bold'>
                  {avgCpu.toFixed(1)}% · {formatSpeed(totalBw)}
                </div>
              </div>
              <Activity className='size-7 text-sky-500/80' />
            </CardContent>
          </Card>
          <Card>
            <CardContent className='flex items-center justify-between p-4'>
              <div>
                <div className='text-muted-foreground text-xs'>未确认 Ping 告警</div>
                <div className='mt-1 font-mono text-2xl font-bold'>{unackedAlerts.length}</div>
              </div>
              <AlertTriangle className='size-7 text-amber-500/80' />
            </CardContent>
          </Card>
          <Card>
            <CardContent className='flex items-center justify-between p-4'>
              <div>
                <div className='text-muted-foreground text-xs'>共识被墙节点</div>
                <div className='mt-1 font-mono text-2xl font-bold'>{blockedGFW.length}</div>
              </div>
              <ShieldAlert className={`size-7 ${blockedGFW.length > 0 ? 'text-rose-500' : 'text-emerald-500/80'}`} />
            </CardContent>
          </Card>
        </div>

        {/* Main Workspace Tabs */}
        <Tabs value={activeTab} onValueChange={setActiveTab} className='space-y-4'>
          <TabsList className='flex h-auto w-full flex-wrap justify-start gap-1'>
            <TabsTrigger value='overview'>总览与 3D 地球</TabsTrigger>
            <TabsTrigger value='insights'>7 项高级洞察与拓扑</TabsTrigger>
            <TabsTrigger value='ping'>三网 Ping 与回程</TabsTrigger>
            <TabsTrigger value='unlock'>24 项流媒体 / AI 解锁</TabsTrigger>
            <TabsTrigger value='external'>外部探针数据源（哪吒/DStatus/Komari）</TabsTrigger>
          </TabsList>

          <TabsContent value='overview' className='space-y-6'>
            <div className='grid gap-6 lg:grid-cols-3'>
              <div className='lg:col-span-2'>
                {overview?.settings.globe_enabled !== false ? (
                  <ProbeGlobe
                    servers={servers}
                    edges={insights?.topology?.edges}
                    selectedServerId={selectedServerId}
                    onSelectServer={(srv) => {
                      setSelectedServerId(srv.id)
                      setActiveTab('ping')
                    }}
                    height={380}
                  />
                ) : (
                  <Card className='flex h-[380px] items-center justify-center border-dashed'>
                    <p className='text-muted-foreground text-sm'>已在伪装设置中关闭 3D 地球渲染</p>
                  </Card>
                )}
              </div>

              {/* Alerts & GFW Consensus Events */}
              <Card className='flex flex-col'>
                <CardHeader className='pb-2'>
                  <CardTitle className='text-base'>告警与多源被墙共识动态</CardTitle>
                  <CardDescription>丢包 / P95 / 抖动阈值告警及节点被墙/恢复事件。</CardDescription>
                </CardHeader>
                <CardContent className='max-h-[300px] flex-1 space-y-2.5 overflow-y-auto'>
                  {unackedAlerts.map((al) => (
                    <div key={`al-${al.id}`} className='flex items-start justify-between gap-2 rounded-lg border border-amber-500/30 bg-amber-500/5 p-2.5 text-xs'>
                      <div className='min-w-0'>
                        <div className='font-medium'>{al.message}</div>
                        <div className='text-muted-foreground mt-0.5 font-mono text-[10px]'>
                          {new Date(al.created_at).toLocaleString('zh-CN', { hour12: false })}
                        </div>
                      </div>
                      <Button
                        size='sm'
                        variant='ghost'
                        className='h-6 shrink-0 px-1.5 text-[11px]'
                        onClick={() => ackMutation.mutate(al.id)}
                      >
                        <CheckCircle2 className='mr-1 size-3' />
                        确认
                      </Button>
                    </div>
                  ))}
                  {(overview?.gfw_events ?? []).slice(0, 8).map((ev) => (
                    <div
                      key={`gfw-${ev.id}`}
                      className={`rounded-lg border p-2.5 text-xs ${
                        ev.action === 'blocked'
                          ? 'border-rose-500/30 bg-rose-500/5'
                          : 'border-emerald-500/30 bg-emerald-500/5'
                      }`}
                    >
                      <div className='flex items-center justify-between gap-2'>
                        <span className='font-semibold'>
                          {ev.action === 'blocked' ? '节点疑似被墙' : '节点恢复连通'}
                        </span>
                        <Badge variant='outline' className='text-[10px]'>
                          {ev.announced ? '已公告' : '已记录'}
                        </Badge>
                      </div>
                      <div className='mt-1'>{ev.detail}</div>
                    </div>
                  ))}
                  {unackedAlerts.length === 0 && (overview?.gfw_events ?? []).length === 0 ? (
                    <div className='text-muted-foreground py-10 text-center text-xs'>
                      当前无待处理告警或被墙事件
                    </div>
                  ) : null}
                </CardContent>
              </Card>
            </div>

            {/* Sanitized Server Cards */}
            <div className='grid gap-4 md:grid-cols-2 xl:grid-cols-3'>
              {servers.map((srv) => (
                <Card key={srv.id} className='hover:border-primary/40 transition'>
                  <CardContent className='space-y-3 p-4'>
                    <div className='flex items-center justify-between gap-2'>
                      <div className='flex min-w-0 items-center gap-2'>
                        <span className={`size-2.5 shrink-0 rounded-full ${srv.online ? 'bg-emerald-500' : 'bg-slate-400'}`} />
                        <span>{countryCodeToFlag(srv.region)}</span>
                        <span className='truncate font-semibold'>{srv.name}</span>
                      </div>
                      <span className='text-muted-foreground shrink-0 font-mono text-xs'>
                        {formatUptime(srv.uptime_sec)}
                      </span>
                    </div>
                    <div className='grid grid-cols-2 gap-3 text-xs'>
                      <div className='space-y-1'>
                        <div className='flex justify-between'>
                          <span className='text-muted-foreground'>CPU</span>
                          <span className='font-mono'>{srv.cpu_pct.toFixed(1)}%</span>
                        </div>
                        <Progress value={srv.cpu_pct} className='h-1.5' />
                      </div>
                      <div className='space-y-1'>
                        <div className='flex justify-between'>
                          <span className='text-muted-foreground'>内存</span>
                          <span className='font-mono'>{srv.mem_pct.toFixed(1)}%</span>
                        </div>
                        <Progress value={srv.mem_pct} className='h-1.5' />
                      </div>
                    </div>
                    <div className='text-muted-foreground flex items-center justify-between font-mono text-xs'>
                      <span>↓ {formatSpeed(srv.net_rx_bps)}</span>
                      <span>↑ {formatSpeed(srv.net_tx_bps)}</span>
                      <span>
                        {srv.traffic_limit_bytes > 0
                          ? `${formatByteSize(srv.traffic_used_bytes)} / ${formatByteSize(srv.traffic_limit_bytes)}`
                          : formatByteSize(srv.traffic_used_bytes)}
                      </span>
                    </div>
                    <div className='flex flex-wrap items-center justify-between gap-2 pt-1'>
                      <div className='flex flex-wrap gap-1'>
                        {Object.entries(srv.return_badges ?? {}).map(([c, b]) => (
                          <Badge key={c} variant='secondary' className='font-mono text-[10px]'>
                            {c}:{b}
                          </Badge>
                        ))}
                      </div>
                      <Badge variant='outline' className='font-mono text-[10px]'>
                        解锁 {srv.unlock_summary.unlocked}/{srv.unlock_summary.total}
                      </Badge>
                    </div>
                  </CardContent>
                </Card>
              ))}
              {servers.length === 0 ? (
                <Card className='border-dashed md:col-span-2 xl:col-span-3'>
                  <CardContent className='text-muted-foreground py-12 text-center text-sm'>
                    暂无受控服务器，请先在「服务器管理」添加 Agent 节点，或切换到「外部探针数据源」同步哪吒/DStatus/Komari。
                  </CardContent>
                </Card>
              ) : null}
            </div>
          </TabsContent>

          <TabsContent value='insights'>
            <ProbeInsights insights={insights} loading={insightsLoading} />
          </TabsContent>

          <TabsContent value='ping'>
            <ProbePingMatrix
              servers={servers}
              latestPings={overview?.latest_pings ?? []}
              returnRoutes={overview?.return_routes ?? []}
              selectedServerId={selectedServerId}
              onSelectServerId={setSelectedServerId}
            />
          </TabsContent>

          <TabsContent value='unlock'>
            <ProbeUnlockMatrix
              servers={servers}
              catalog={overview?.unlock_catalog ?? []}
              unlocks={overview?.media_unlocks ?? []}
              running={netcheckMutation.isPending}
              onRunUnlockCheck={(id) => netcheckMutation.mutate(id)}
            />
          </TabsContent>

          <TabsContent value='external'>
            <ExternalProbeTab enabled={Boolean(auth.accessToken && isAdmin)} />
          </TabsContent>
        </Tabs>

        {overview?.settings ? (
          <ProbeSettingsDrawer
            open={settingsOpen}
            onOpenChange={setSettingsOpen}
            settings={overview.settings}
            schedulerRunning={overview.scheduler_running}
          />
        ) : null}
      </main>
    </div>
  )
}
