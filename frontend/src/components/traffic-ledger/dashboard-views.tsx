import { Fragment, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  Area,
  AreaChart,
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  Line,
  LineChart,
  Pie,
  PieChart,
  ResponsiveContainer,
  Scatter,
  ScatterChart,
  Tooltip,
  Treemap,
  XAxis,
  YAxis,
  ZAxis,
} from 'recharts'
import {
  Activity,
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  CalendarDays,
  ChevronDown,
  ChevronRight,
  Cpu,
  LayoutDashboard,
  Loader2,
  Network,
  Search,
  Server,
  TrendingDown,
  Users,
  Wifi,
} from 'lucide-react'
import {
  getDashboardNodes,
  getDashboardServers,
  getDashboardUserNodes,
  getDashboardUsers,
  getRenewalCalendarExtended,
  type CalendarServerRenewal,
  type DashboardUserRow,
  type ExtendedCalendarDay,
} from '@/lib/phase3-shell-api'
import {
  formatBps,
  formatBytes,
  formatDateShort,
  getDashboardOverview,
  getNodeTreemap,
  getQuotaForecast,
} from '@/lib/subseek-api'
import type { ServerQuotaForecast } from '@/lib/subseek-types'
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
import { Progress } from '@/components/ui/progress'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'

interface DashboardViewsProps {
  startDate: string
  endDate: string
  serverId?: number
}

const CHART_COLORS = [
  '#e07a5f',
  '#3b82f6',
  '#10b981',
  '#f59e0b',
  '#8b5cf6',
  '#ec4899',
  '#06b6d4',
  '#6366f1',
]

const RISK_COLORS: Record<ServerQuotaForecast['risk_level'], string> = {
  exhausted: '#ef4444',
  critical: '#f97316',
  warning: '#eab308',
  watch: '#3b82f6',
  safe: '#10b981',
  unlimited: '#6b7280',
}

const RISK_LABELS: Record<ServerQuotaForecast['risk_level'], string> = {
  exhausted: '已耗尽',
  critical: '危急',
  warning: '预警',
  watch: '关注',
  safe: '安全',
  unlimited: '无限',
}

const USER_STATUS_PILLS = [
  { value: '', label: '全部' },
  { value: 'online', label: '在线' },
  { value: 'near_quota', label: '临近额度 (≥80%)' },
  { value: 'exceeded', label: '超额' },
  { value: 'expiring', label: '7 天临期' },
  { value: 'expired', label: '已过期' },
] as const

interface CustomTreemapContentProps {
  x?: number
  y?: number
  width?: number
  height?: number
  index?: number
  name?: string
  size?: number
}

function CustomTreemapCell(props: CustomTreemapContentProps) {
  const { x = 0, y = 0, width = 0, height = 0, index = 0, name = '', size = 0 } = props
  if (width < 4 || height < 4) return null
  const fill = CHART_COLORS[index % CHART_COLORS.length]
  return (
    <g>
      <rect
        x={x}
        y={y}
        width={width}
        height={height}
        fill={fill}
        fillOpacity={0.86}
        stroke='#09090b'
        strokeWidth={2}
        rx={4}
      />
      {width > 68 && height > 36 && (
        <>
          <text x={x + 8} y={y + 18} fill='#ffffff' fontSize={12} fontWeight={600}>
            {name.length > 18 ? `${name.slice(0, 17)}…` : name}
          </text>
          <text x={x + 8} y={y + 34} fill='rgba(255,255,255,0.88)' fontSize={11}>
            {formatBytes(size)}
          </text>
        </>
      )}
    </g>
  )
}

function UserNodeExpansionRow({
  username,
  startDate,
  endDate,
}: {
  username: string
  startDate: string
  endDate: string
}) {
  const { data, isLoading, isError } = useQuery({
    queryKey: ['traffic-dashboard-user-nodes', username, startDate, endDate],
    queryFn: () =>
      getDashboardUserNodes(username, { start_date: startDate, end_date: endDate }),
    staleTime: 30_000,
  })

  if (isLoading) {
    return (
      <div className='text-muted-foreground flex items-center gap-2 py-3 text-xs'>
        <Loader2 className='size-3.5 animate-spin' />
        正在加载 {username} 的节点流量明细...
      </div>
    )
  }

  if (isError) {
    return (
      <div className='text-muted-foreground py-2 text-xs'>
        暂无法读取 {username} 的节点明细（请确认后端大盘用户明细接口已就绪）。
      </div>
    )
  }

  const nodes = data?.nodes ?? []
  if (nodes.length === 0) {
    return (
      <div className='text-muted-foreground py-2 text-xs'>
        {username} 在所选时间范围内暂无节点流量记录。
      </div>
    )
  }

  return (
    <div className='rounded-md border bg-background/80 p-2'>
      <div className='mb-1.5 text-[11px] font-medium text-muted-foreground'>
        {username} — 各节点流量分布（共 {nodes.length} 个入站）
      </div>
      <div className='overflow-x-auto'>
        <table className='w-full text-xs'>
          <thead>
            <tr className='border-b text-left text-muted-foreground'>
              <th className='py-1.5 pr-3'>服务器 / 节点</th>
              <th className='py-1.5 pr-3'>协议</th>
              <th className='py-1.5 pr-3'>倍率</th>
              <th className='py-1.5 pr-3'>上行</th>
              <th className='py-1.5 pr-3'>下行</th>
              <th className='py-1.5'>计费流量</th>
            </tr>
          </thead>
          <tbody>
            {nodes.map((n, idx) => (
              <tr key={`${n.server_id ?? 0}-${n.inbound_id ?? idx}`} className='border-b last:border-0'>
                <td className='py-1.5 pr-3'>
                  <span className='font-medium'>{n.node_name || n.inbound_tag || `#${n.inbound_id ?? idx}`}</span>
                  {n.server_name && (
                    <span className='text-muted-foreground ml-1.5 text-[11px]'>({n.server_name})</span>
                  )}
                </td>
                <td className='py-1.5 pr-3 font-mono uppercase'>{n.protocol || '—'}</td>
                <td className='py-1.5 pr-3 font-mono'>
                  {typeof n.multiplier === 'number' ? `${n.multiplier}x` : '1x'}
                </td>
                <td className='py-1.5 pr-3 font-mono'>{formatBytes(n.uplink_bytes)}</td>
                <td className='py-1.5 pr-3 font-mono'>{formatBytes(n.downlink_bytes)}</td>
                <td className='text-primary py-1.5 font-mono font-semibold'>
                  {formatBytes(n.billed_bytes)}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}

function userMatchesStatusFilter(user: DashboardUserRow, status: string): boolean {
  if (!status) return true
  const s = (user.status ?? '').toLowerCase()
  switch (status) {
    case 'online':
      return Boolean(user.online || (user.active_conns ?? 0) > 0 || (user.live_up_bps ?? 0) + (user.live_down_bps ?? 0) > 0)
    case 'near_quota':
      return user.usage_pct >= 80 && user.usage_pct < 100
    case 'exceeded':
      return user.usage_pct >= 100 || s === 'exhausted' || s === 'exceeded'
    case 'expiring': {
      if (typeof user.days_remaining === 'number') {
        return user.days_remaining >= 0 && user.days_remaining <= 7
      }
      if (!user.expires_at) return false
      const diff = (new Date(user.expires_at).getTime() - Date.now()) / 86_400_000
      return diff >= 0 && diff <= 7
    }
    case 'expired':
      return s === 'expired' || (typeof user.days_remaining === 'number' && user.days_remaining < 0)
    default:
      return true
  }
}

export function DashboardViews({
  startDate,
  endDate,
  serverId,
}: DashboardViewsProps) {
  const [trendMode, setTrendMode] = useState<'daily' | 'hourly'>('daily')
  const [userStatus, setUserStatus] = useState<string>('')
  const [userSearch, setUserSearch] = useState('')
  const [expandedUser, setExpandedUser] = useState<string | null>(null)
  const [selectedDay, setSelectedDay] = useState<ExtendedCalendarDay | null>(null)

  const overviewQuery = useQuery({
    queryKey: ['traffic-dashboard-overview', startDate, endDate, serverId],
    queryFn: () =>
      getDashboardOverview({
        start_date: startDate,
        end_date: endDate,
        server_id: serverId,
      }),
    refetchInterval: 30_000,
  })

  const usersQuery = useQuery({
    queryKey: ['traffic-dashboard-users', startDate, endDate, userStatus],
    queryFn: () =>
      getDashboardUsers({
        start_date: startDate,
        end_date: endDate,
        status: userStatus || undefined,
      }),
    refetchInterval: 30_000,
    retry: 1,
  })

  const nodesQuery = useQuery({
    queryKey: ['traffic-dashboard-nodes', startDate, endDate, serverId],
    queryFn: () =>
      getDashboardNodes({
        start_date: startDate,
        end_date: endDate,
        server_id: serverId,
      }),
    refetchInterval: 30_000,
    retry: 1,
  })

  const serversQuery = useQuery({
    queryKey: ['traffic-dashboard-servers'],
    queryFn: getDashboardServers,
    refetchInterval: 15_000,
    retry: 1,
  })

  const forecastQuery = useQuery({
    queryKey: ['traffic-dashboard-forecast'],
    queryFn: () => getQuotaForecast(14),
    staleTime: 60_000,
  })

  const calendarQuery = useQuery({
    queryKey: ['traffic-dashboard-calendar-ext'],
    queryFn: () => getRenewalCalendarExtended(60),
    staleTime: 60_000,
  })

  const treemapQuery = useQuery({
    queryKey: ['traffic-dashboard-treemap', startDate, endDate, serverId],
    queryFn: () =>
      getNodeTreemap({
        start_date: startDate,
        end_date: endDate,
        server_id: serverId,
      }),
    staleTime: 60_000,
  })

  const overview = overviewQuery.data
  const usersData = usersQuery.data
  const nodesData = nodesQuery.data
  const serversData = serversQuery.data
  const forecast = forecastQuery.data
  const calendar = calendarQuery.data
  const treemap = treemapQuery.data

  const trendSeries = useMemo(() => {
    const raw =
      trendMode === 'daily'
        ? (overview?.daily_trend ?? [])
        : (overview?.hourly_trend ?? [])
    return raw.map((pt) => ({
      bucket: pt.bucket.length > 10 ? pt.bucket.slice(5, 16) : pt.bucket.slice(5),
      uplink_mb: Number((pt.uplink_bytes / (1024 * 1024)).toFixed(2)),
      downlink_mb: Number((pt.downlink_bytes / (1024 * 1024)).toFixed(2)),
      billed_mb: Number((pt.billed_bytes / (1024 * 1024)).toFixed(2)),
    }))
  }, [overview, trendMode])

  const liveSpeedSeries = useMemo(() => {
    const srvList = serversData?.servers ?? []
    return srvList.slice(0, 10).map((s) => ({
      name: s.name.length > 10 ? `${s.name.slice(0, 9)}…` : s.name,
      upMbps: Number(((s.live_up_bps ?? 0) / 1_000_000).toFixed(2)),
      downMbps: Number(((s.live_down_bps ?? 0) / 1_000_000).toFixed(2)),
    }))
  }, [serversData])

  const topUsers = useMemo(() => {
    return [...(usersData?.users ?? [])]
      .sort((a, b) => (b.billed_bytes ?? b.traffic_used_bytes) - (a.billed_bytes ?? a.traffic_used_bytes))
      .slice(0, 6)
  }, [usersData])

  const topNodes = useMemo(() => {
    if (nodesData?.busiest_nodes && nodesData.busiest_nodes.length > 0) {
      return nodesData.busiest_nodes.slice(0, 6)
    }
    return [...(nodesData?.nodes ?? [])]
      .sort((a, b) => b.billed_bytes - a.billed_bytes)
      .slice(0, 6)
  }, [nodesData])

  const alertServers = useMemo(() => {
    return (forecast?.servers ?? []).filter(
      (s) => s.risk_level === 'exhausted' || s.risk_level === 'critical' || s.risk_level === 'warning'
    )
  }, [forecast])

  const filteredUsers = useMemo(() => {
    const kw = userSearch.trim().toLowerCase()
    return (usersData?.users ?? []).filter((u) => {
      if (!userMatchesStatusFilter(u, userStatus)) return false
      if (!kw) return true
      return (
        u.username.toLowerCase().includes(kw) ||
        (u.nickname ?? '').toLowerCase().includes(kw) ||
        (u.package_name ?? '').toLowerCase().includes(kw)
      )
    })
  }, [usersData, userStatus, userSearch])

  const protocolChartData = useMemo(() => {
    const src = nodesData?.protocol_breakdown ?? []
    if (src.length > 0) {
      return src.map((p) => ({
        name: p.protocol.toUpperCase(),
        value: Math.max(1, p.billed_bytes ?? p.bytes ?? p.count ?? p.node_count ?? 0),
        rawBytes: p.billed_bytes ?? p.bytes ?? 0,
        count: p.count ?? p.node_count ?? 0,
      }))
    }
    // 从 Treemap 兜底聚合协议分布
    const map = new Map<string, { rawBytes: number; count: number }>()
    for (const srv of treemap?.servers ?? []) {
      for (const n of srv.nodes) {
        const key = (n.protocol || 'unknown').toUpperCase()
        const cur = map.get(key) ?? { rawBytes: 0, count: 0 }
        cur.rawBytes += n.raw_total_bytes
        cur.count += 1
        map.set(key, cur)
      }
    }
    return Array.from(map.entries()).map(([name, val]) => ({
      name,
      value: Math.max(1, val.rawBytes),
      rawBytes: val.rawBytes,
      count: val.count,
    }))
  }, [nodesData, treemap])

  const treemapData = useMemo(() => {
    const items: Array<{ name: string; size: number; server: string }> = []
    for (const srv of treemap?.servers ?? []) {
      if (srv.nodes.length === 0 && srv.raw_total_bytes > 0) {
        items.push({ name: srv.server_name, size: srv.raw_total_bytes, server: srv.server_name })
      } else {
        for (const n of srv.nodes) {
          if (n.raw_total_bytes <= 0) continue
          items.push({
            name: `${srv.server_name}/${n.remark || n.inbound_tag}`,
            size: n.raw_total_bytes,
            server: srv.server_name,
          })
        }
      }
    }
    return items
  }, [treemap])

  const scatterPoints = useMemo(() => {
    return (forecast?.servers ?? [])
      .filter((s) => !s.unlimited)
      .map((s) => ({
        name: s.server_name,
        burnGiB: Number((s.daily_burn_bytes / (1024 * 1024 * 1024)).toFixed(2)),
        remainingDays: Number((s.remaining_days ?? 0).toFixed(1)),
        usagePct: Number(s.usage_pct.toFixed(1)),
        risk: s.risk_level,
      }))
  }, [forecast])

  const dayServerRenewals = (day: ExtendedCalendarDay): CalendarServerRenewal[] => {
    return day.server_renewals ?? day.renewal_servers ?? []
  }

  return (
    <Tabs defaultValue='overview' className='space-y-4'>
      <TabsList className='flex h-auto flex-wrap justify-start gap-1'>
        <TabsTrigger value='overview' className='gap-1.5'>
          <LayoutDashboard className='size-4' />
          仪表盘
        </TabsTrigger>
        <TabsTrigger value='users' className='gap-1.5'>
          <Users className='size-4' />
          用户
        </TabsTrigger>
        <TabsTrigger value='nodes' className='gap-1.5'>
          <Network className='size-4' />
          节点
        </TabsTrigger>
        <TabsTrigger value='servers' className='gap-1.5'>
          <Server className='size-4' />
          服务器
        </TabsTrigger>
      </TabsList>

      {/* ==================== Tab 1: 仪表盘 ==================== */}
      <TabsContent value='overview' className='space-y-4'>
        <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-5'>
          {overviewQuery.isLoading ? (
            Array.from({ length: 5 }).map((_, i) => (
              <Card key={i}>
                <CardHeader className='pb-2'>
                  <Skeleton className='h-4 w-20' />
                  <Skeleton className='h-7 w-28' />
                </CardHeader>
              </Card>
            ))
          ) : (
            <>
              <Card>
                <CardHeader className='pb-2'>
                  <CardDescription className='flex items-center gap-1'>
                    <ArrowUp className='size-3.5 text-orange-500' />
                    总上行流量
                  </CardDescription>
                  <CardTitle className='text-xl font-mono'>
                    {formatBytes(overview?.total_uplink_bytes ?? 0)}
                  </CardTitle>
                </CardHeader>
              </Card>
              <Card>
                <CardHeader className='pb-2'>
                  <CardDescription className='flex items-center gap-1'>
                    <ArrowDown className='size-3.5 text-blue-500' />
                    总下行流量
                  </CardDescription>
                  <CardTitle className='text-xl font-mono'>
                    {formatBytes(overview?.total_downlink_bytes ?? 0)}
                  </CardTitle>
                </CardHeader>
              </Card>
              <Card>
                <CardHeader className='pb-2'>
                  <CardDescription>计费总流量</CardDescription>
                  <CardTitle className='text-primary text-xl font-mono'>
                    {formatBytes(overview?.total_billed_bytes ?? 0)}
                  </CardTitle>
                </CardHeader>
              </Card>
              <Card>
                <CardHeader className='pb-2'>
                  <CardDescription className='flex items-center gap-1'>
                    <Wifi className='size-3.5 text-emerald-500' />
                    在线用户 / 连接
                  </CardDescription>
                  <CardTitle className='text-xl font-mono'>
                    {usersData?.online_now ?? overview?.active_users ?? 0} /{' '}
                    {nodesData?.live_connections ?? overview?.online_ips ?? 0}
                  </CardTitle>
                </CardHeader>
              </Card>
              <Card>
                <CardHeader className='pb-2'>
                  <CardDescription className='flex items-center gap-1'>
                    <Server className='size-3.5' />
                    在线服务器
                  </CardDescription>
                  <CardTitle className='text-xl font-mono'>
                    {serversData
                      ? `${serversData.online_count} / ${serversData.online_count + serversData.offline_count}`
                      : `${forecast?.servers.length ?? 0} 台`}
                  </CardTitle>
                </CardHeader>
              </Card>
            </>
          )}
        </div>

        <div className='grid gap-4 lg:grid-cols-3'>
          <Card className='lg:col-span-2'>
            <CardHeader className='flex flex-row items-center justify-between gap-2'>
              <div>
                <CardTitle className='text-base'>流量趋势（MiB）</CardTitle>
                <CardDescription>
                  统计区间：{overview?.start_date ?? startDate} ~ {overview?.end_date ?? endDate}
                </CardDescription>
              </div>
              <div className='flex gap-1'>
                <Button
                  size='sm'
                  variant={trendMode === 'daily' ? 'default' : 'outline'}
                  onClick={() => setTrendMode('daily')}
                >
                  按日
                </Button>
                <Button
                  size='sm'
                  variant={trendMode === 'hourly' ? 'default' : 'outline'}
                  onClick={() => setTrendMode('hourly')}
                >
                  按小时
                </Button>
              </div>
            </CardHeader>
            <CardContent className='h-72'>
              {trendSeries.length === 0 ? (
                <div className='text-muted-foreground flex h-full items-center justify-center text-sm'>
                  当前时间范围暂无流量趋势数据。
                </div>
              ) : (
                <ResponsiveContainer width='100%' height='100%'>
                  <AreaChart data={trendSeries}>
                    <CartesianGrid strokeDasharray='3 3' strokeOpacity={0.2} />
                    <XAxis dataKey='bucket' tick={{ fontSize: 11 }} />
                    <YAxis tick={{ fontSize: 11 }} />
                    <Tooltip />
                    <Area
                      type='monotone'
                      dataKey='downlink_mb'
                      name='下行 (MiB)'
                      stroke='#3b82f6'
                      fill='#3b82f6'
                      fillOpacity={0.22}
                    />
                    <Area
                      type='monotone'
                      dataKey='uplink_mb'
                      name='上行 (MiB)'
                      stroke='#e07a5f'
                      fill='#e07a5f'
                      fillOpacity={0.22}
                    />
                  </AreaChart>
                </ResponsiveContainer>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className='flex items-center gap-1.5 text-base'>
                <Activity className='text-primary size-4' />
                实时上下行速率（Mbps）
              </CardTitle>
              <CardDescription>
                合计 ↑ {formatBps(serversData?.total_up_bps ?? 0)} · ↓{' '}
                {formatBps(serversData?.total_down_bps ?? 0)}
              </CardDescription>
            </CardHeader>
            <CardContent className='h-72'>
              {liveSpeedSeries.length === 0 ? (
                <div className='text-muted-foreground flex h-full items-center justify-center text-sm'>
                  暂无实时速率采样数据。
                </div>
              ) : (
                <ResponsiveContainer width='100%' height='100%'>
                  <BarChart data={liveSpeedSeries}>
                    <CartesianGrid strokeDasharray='3 3' strokeOpacity={0.2} />
                    <XAxis dataKey='name' tick={{ fontSize: 10 }} />
                    <YAxis tick={{ fontSize: 11 }} />
                    <Tooltip />
                    <Bar dataKey='downMbps' name='下行 Mbps' fill='#3b82f6' radius={[3, 3, 0, 0]} />
                    <Bar dataKey='upMbps' name='上行 Mbps' fill='#e07a5f' radius={[3, 3, 0, 0]} />
                  </BarChart>
                </ResponsiveContainer>
              )}
            </CardContent>
          </Card>
        </div>

        <div className='grid gap-4 lg:grid-cols-3'>
          <Card>
            <CardHeader>
              <CardTitle className='text-base'>用户流量 Top 排行</CardTitle>
              <CardDescription>当前统计区间计费消耗前列</CardDescription>
            </CardHeader>
            <CardContent className='space-y-3'>
              {topUsers.length === 0 ? (
                <div className='text-muted-foreground py-6 text-center text-xs'>暂无用户排行数据</div>
              ) : (
                topUsers.map((u, idx) => (
                  <div key={u.username} className='space-y-1'>
                    <div className='flex items-center justify-between gap-2 text-xs'>
                      <span className='truncate font-medium'>
                        <span className='text-muted-foreground mr-1.5 font-mono'>#{idx + 1}</span>
                        {u.nickname || u.username}
                      </span>
                      <span className='shrink-0 font-mono font-semibold'>
                        {formatBytes(u.billed_bytes ?? u.traffic_used_bytes)}
                      </span>
                    </div>
                    <Progress value={Math.min(100, Math.max(0, u.usage_pct))} className='h-1.5' />
                  </div>
                ))
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className='text-base'>节点流量 Top 排行</CardTitle>
              <CardDescription>按入站计费总流量排序</CardDescription>
            </CardHeader>
            <CardContent className='space-y-2.5'>
              {topNodes.length === 0 ? (
                <div className='text-muted-foreground py-6 text-center text-xs'>暂无节点排行数据</div>
              ) : (
                topNodes.map((n, idx) => (
                  <div
                    key={`${n.server_id ?? 0}-${n.inbound_id ?? n.inbound_tag}-${idx}`}
                    className='flex items-center justify-between gap-2 rounded-md border px-2.5 py-2 text-xs'
                  >
                    <div className='min-w-0 flex-1'>
                      <div className='truncate font-medium'>
                        #{idx + 1} {n.node_name || n.remark || n.inbound_tag}
                      </div>
                      <div className='text-muted-foreground truncate text-[11px]'>
                        {n.server_name || '—'} · {(n.protocol || 'xray').toUpperCase()}
                      </div>
                    </div>
                    <div className='shrink-0 text-right font-mono'>
                      <div className='font-semibold'>{formatBytes(n.billed_bytes)}</div>
                      {typeof n.live_connections === 'number' && (
                        <div className='text-muted-foreground text-[10px]'>
                          {n.live_connections} 连接
                        </div>
                      )}
                    </div>
                  </div>
                ))
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className='flex items-center gap-1.5 text-base'>
                <AlertTriangle className='size-4 text-amber-500' />
                异常告警与配额概览
              </CardTitle>
              <CardDescription>未归属差额：{formatBytes(overview?.unattributed_bytes ?? 0)}</CardDescription>
            </CardHeader>
            <CardContent className='space-y-2.5'>
              {alertServers.length === 0 ? (
                <div className='rounded-md border border-emerald-500/30 bg-emerald-500/10 p-3 text-xs text-emerald-700 dark:text-emerald-300'>
                  所有受限服务器配额均处于安全或无限状态。
                </div>
              ) : (
                alertServers.map((s) => (
                  <div
                    key={s.server_id}
                    className='flex items-center justify-between gap-2 rounded-md border border-amber-500/30 bg-amber-500/10 px-2.5 py-2 text-xs'
                  >
                    <div className='min-w-0'>
                      <div className='truncate font-semibold'>{s.server_name}</div>
                      <div className='text-muted-foreground text-[11px]'>
                        已用 {s.usage_pct.toFixed(1)}%
                        {s.remaining_days !== undefined ? ` · 约剩 ${s.remaining_days.toFixed(1)} 天` : ''}
                      </div>
                    </div>
                    <Badge
                      variant={
                        s.risk_level === 'exhausted' || s.risk_level === 'critical'
                          ? 'destructive'
                          : 'secondary'
                      }
                    >
                      {RISK_LABELS[s.risk_level]}
                    </Badge>
                  </div>
                ))
              )}
              {(forecast?.servers ?? []).slice(0, 4).map((s) => (
                <div key={`q-${s.server_id}`} className='space-y-1 text-xs'>
                  <div className='flex items-center justify-between'>
                    <span className='truncate'>{s.server_name}</span>
                    <span className='text-muted-foreground font-mono'>
                      {s.unlimited ? '无限' : `${s.usage_pct.toFixed(1)}%`}
                    </span>
                  </div>
                  {!s.unlimited && (
                    <Progress value={Math.min(100, Math.max(0, s.usage_pct))} className='h-1.5' />
                  )}
                </div>
              ))}
            </CardContent>
          </Card>
        </div>
      </TabsContent>

      {/* ==================== Tab 2: 用户 ==================== */}
      <TabsContent value='users' className='space-y-4'>
        <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-5'>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>用户总数</CardDescription>
              <CardTitle className='text-xl font-mono'>{usersData?.total_users ?? 0}</CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>今日活跃</CardDescription>
              <CardTitle className='text-xl font-mono'>{usersData?.active_today ?? 0}</CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>当前在线</CardDescription>
              <CardTitle className='text-xl font-mono text-emerald-500'>
                {usersData?.online_now ?? 0}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>超额 / 临近额度 (≥80%)</CardDescription>
              <CardTitle className='text-xl font-mono text-amber-500'>
                {usersData?.exceeded_count ?? 0} / {usersData?.near_quota_80_count ?? 0}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>7 天临期</CardDescription>
              <CardTitle className='text-destructive text-xl font-mono'>
                {usersData?.expiring_7d_count ?? 0}
              </CardTitle>
            </CardHeader>
          </Card>
        </div>

        <div className='grid gap-4 lg:grid-cols-3'>
          <Card>
            <CardHeader>
              <CardTitle className='text-sm'>配额使用分布</CardTitle>
            </CardHeader>
            <CardContent className='h-56'>
              {(usersData?.quota_distribution ?? []).length === 0 ? (
                <div className='text-muted-foreground flex h-full items-center justify-center text-xs'>
                  暂无配额分布数据
                </div>
              ) : (
                <ResponsiveContainer width='100%' height='100%'>
                  <BarChart data={usersData?.quota_distribution ?? []}>
                    <CartesianGrid strokeDasharray='3 3' strokeOpacity={0.2} />
                    <XAxis dataKey='label' tick={{ fontSize: 10 }} />
                    <YAxis tick={{ fontSize: 10 }} allowDecimals={false} />
                    <Tooltip />
                    <Bar dataKey='count' name='用户数' fill='#e07a5f' radius={[4, 4, 0, 0]} />
                  </BarChart>
                </ResponsiveContainer>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className='text-sm'>套餐分布</CardTitle>
            </CardHeader>
            <CardContent className='h-56'>
              {(usersData?.package_distribution ?? []).length === 0 ? (
                <div className='text-muted-foreground flex h-full items-center justify-center text-xs'>
                  暂无套餐分布数据
                </div>
              ) : (
                <ResponsiveContainer width='100%' height='100%'>
                  <PieChart>
                    <Pie
                      data={(usersData?.package_distribution ?? []).map((item) => ({
                        label: item.label || item.name || '未分类',
                        count: item.count,
                      }))}
                      dataKey='count'
                      nameKey='label'
                      cx='50%'
                      cy='50%'
                      innerRadius={42}
                      outerRadius={76}
                      paddingAngle={2}
                    >
                      {(usersData?.package_distribution ?? []).map((_, idx) => (
                        <Cell key={idx} fill={CHART_COLORS[idx % CHART_COLORS.length]} />
                      ))}
                    </Pie>
                    <Tooltip />
                  </PieChart>
                </ResponsiveContainer>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle className='text-sm'>日活跃用户（DAU）</CardTitle>
            </CardHeader>
            <CardContent className='h-56'>
              {(usersData?.dau_series ?? []).length === 0 ? (
                <div className='text-muted-foreground flex h-full items-center justify-center text-xs'>
                  暂无 DAU 趋势数据
                </div>
              ) : (
                <ResponsiveContainer width='100%' height='100%'>
                  <AreaChart data={usersData?.dau_series ?? []}>
                    <CartesianGrid strokeDasharray='3 3' strokeOpacity={0.2} />
                    <XAxis
                      dataKey='date'
                      tick={{ fontSize: 10 }}
                      tickFormatter={(v: string) => v.slice(5)}
                    />
                    <YAxis tick={{ fontSize: 10 }} allowDecimals={false} />
                    <Tooltip />
                    <Area
                      type='monotone'
                      dataKey='count'
                      name='活跃用户'
                      stroke='#10b981'
                      fill='#10b981'
                      fillOpacity={0.2}
                    />
                  </AreaChart>
                </ResponsiveContainer>
              )}
            </CardContent>
          </Card>
        </div>

        <Card>
          <CardHeader className='space-y-3'>
            <div className='flex flex-wrap items-center justify-between gap-2'>
              <div>
                <CardTitle className='text-base'>用户流量明细（点击任意行展开各节点流量）</CardTitle>
                <CardDescription>
                  当前显示 {filteredUsers.length} 位用户
                </CardDescription>
              </div>
              <div className='relative w-full sm:w-64'>
                <Search className='text-muted-foreground absolute top-2.5 left-2.5 size-4' />
                <Input
                  value={userSearch}
                  onChange={(e) => setUserSearch(e.target.value)}
                  placeholder='搜索用户名 / 昵称 / 套餐'
                  className='pl-8'
                />
              </div>
            </div>
            <div className='flex flex-wrap gap-1.5'>
              {USER_STATUS_PILLS.map((pill) => (
                <Button
                  key={pill.value || 'all'}
                  size='sm'
                  variant={userStatus === pill.value ? 'default' : 'outline'}
                  className='h-7 rounded-full px-3 text-xs'
                  onClick={() => setUserStatus(pill.value)}
                >
                  {pill.label}
                </Button>
              ))}
            </div>
          </CardHeader>
          <CardContent>
            {usersQuery.isError ? (
              <div className='text-muted-foreground py-8 text-center text-sm'>
                暂无法读取用户大盘数据（请确认 `/api/traffic-dashboard/users` 接口可用）。
              </div>
            ) : (
              <div className='overflow-x-auto rounded-md border'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead className='w-8' />
                      <TableHead>用户</TableHead>
                      <TableHead>套餐</TableHead>
                      <TableHead>状态</TableHead>
                      <TableHead>已用 / 配额</TableHead>
                      <TableHead>实时速率</TableHead>
                      <TableHead>到期时间</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {usersQuery.isLoading ? (
                      <TableRow>
                        <TableCell colSpan={7} className='text-muted-foreground py-8 text-center'>
                          加载用户大盘中...
                        </TableCell>
                      </TableRow>
                    ) : filteredUsers.length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={7} className='text-muted-foreground py-8 text-center'>
                          当前筛选条件下无匹配用户。
                        </TableCell>
                      </TableRow>
                    ) : (
                      filteredUsers.map((u) => {
                        const expanded = expandedUser === u.username
                        return (
                          <Fragment key={u.username}>
                            <TableRow
                              className='hover:bg-accent/40 cursor-pointer'
                              onClick={() =>
                                setExpandedUser((prev) => (prev === u.username ? null : u.username))
                              }
                            >
                              <TableCell className='w-8 pr-0'>
                                {expanded ? (
                                  <ChevronDown className='size-4' />
                                ) : (
                                  <ChevronRight className='size-4' />
                                )}
                              </TableCell>
                              <TableCell>
                                <div className='font-medium'>{u.nickname || u.username}</div>
                                <div className='text-muted-foreground font-mono text-[11px]'>
                                  {u.username}
                                </div>
                              </TableCell>
                              <TableCell className='text-xs'>{u.package_name || '—'}</TableCell>
                              <TableCell>
                                {u.online ? (
                                  <Badge className='bg-emerald-600 text-white'>在线</Badge>
                                ) : u.usage_pct >= 100 ? (
                                  <Badge variant='destructive'>超额</Badge>
                                ) : u.usage_pct >= 80 ? (
                                  <Badge variant='secondary' className='text-amber-600 dark:text-amber-400'>
                                    临近额度
                                  </Badge>
                                ) : (
                                  <Badge variant='outline'>{u.status || '正常'}</Badge>
                                )}
                              </TableCell>
                              <TableCell className='min-w-[160px]'>
                                <div className='font-mono text-xs'>
                                  {formatBytes(u.traffic_used_bytes)} /{' '}
                                  {u.traffic_limit_bytes > 0 ? formatBytes(u.traffic_limit_bytes) : '无限'}
                                </div>
                                {u.traffic_limit_bytes > 0 && (
                                  <Progress
                                    value={Math.min(100, Math.max(0, u.usage_pct))}
                                    className='mt-1 h-1.5'
                                  />
                                )}
                              </TableCell>
                              <TableCell className='font-mono text-xs'>
                                ↑ {formatBps(u.live_up_bps ?? 0)}
                                <br />↓ {formatBps(u.live_down_bps ?? 0)}
                              </TableCell>
                              <TableCell className='font-mono text-xs'>
                                {formatDateShort(u.expires_at)}
                              </TableCell>
                            </TableRow>
                            {expanded && (
                              <TableRow className='bg-muted/30 hover:bg-muted/30'>
                                <TableCell colSpan={7} className='p-3'>
                                  <UserNodeExpansionRow
                                    username={u.username}
                                    startDate={startDate}
                                    endDate={endDate}
                                  />
                                </TableCell>
                              </TableRow>
                            )}
                          </Fragment>
                        )
                      })
                    )}
                  </TableBody>
                </Table>
              </div>
            )}
          </CardContent>
        </Card>
      </TabsContent>

      {/* ==================== Tab 3: 节点 ==================== */}
      <TabsContent value='nodes' className='space-y-4'>
        <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>活跃入站节点</CardDescription>
              <CardTitle className='text-xl font-mono'>
                {nodesData?.nodes.length ?? treemapData.length}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>实时连接数</CardDescription>
              <CardTitle className='text-xl font-mono'>{nodesData?.live_connections ?? 0}</CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>在线用户数</CardDescription>
              <CardTitle className='text-xl font-mono text-emerald-500'>
                {nodesData?.online_users ?? 0}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>原始总流量 / 计费流量</CardDescription>
              <CardTitle className='text-base font-mono'>
                {formatBytes(treemap?.total_raw_bytes ?? 0)} /{' '}
                {formatBytes(treemap?.total_billed_bytes ?? 0)}
              </CardTitle>
            </CardHeader>
          </Card>
        </div>

        {/* 最忙节点卡片 */}
        <div className='grid gap-3 sm:grid-cols-2 lg:grid-cols-3'>
          {topNodes.slice(0, 3).map((n, idx) => (
            <Card key={`busy-${n.server_id ?? 0}-${n.inbound_id ?? idx}`}>
              <CardHeader className='pb-2'>
                <div className='flex items-center justify-between gap-2'>
                  <Badge variant={idx === 0 ? 'default' : 'secondary'}>最忙 Top {idx + 1}</Badge>
                  <Badge variant='outline' className='font-mono uppercase'>
                    {n.protocol || 'xray'}
                  </Badge>
                </div>
                <CardTitle className='truncate text-sm'>
                  {n.node_name || n.remark || n.inbound_tag}
                </CardTitle>
                <CardDescription className='text-xs'>
                  {n.server_name || '—'} · 倍率 {n.multiplier ?? 1}x
                </CardDescription>
              </CardHeader>
              <CardContent className='flex items-center justify-between font-mono text-xs'>
                <span>计费 {formatBytes(n.billed_bytes)}</span>
                <span className='text-muted-foreground'>
                  {n.live_connections ?? 0} 连接 · {n.online_users ?? 0} 在线
                </span>
              </CardContent>
            </Card>
          ))}
        </div>

        <div className='grid gap-4 lg:grid-cols-3'>
          <Card>
            <CardHeader>
              <CardTitle className='text-base'>协议构成饼图</CardTitle>
              <CardDescription>按入站流量 / 数量统计</CardDescription>
            </CardHeader>
            <CardContent className='h-80'>
              {protocolChartData.length === 0 ? (
                <div className='text-muted-foreground flex h-full items-center justify-center text-sm'>
                  暂无协议分布数据。
                </div>
              ) : (
                <ResponsiveContainer width='100%' height='100%'>
                  <PieChart>
                    <Pie
                      data={protocolChartData}
                      dataKey='value'
                      nameKey='name'
                      cx='50%'
                      cy='50%'
                      innerRadius={52}
                      outerRadius={94}
                      paddingAngle={2}
                      label={({ name }) => String(name)}
                    >
                      {protocolChartData.map((_, idx) => (
                        <Cell key={idx} fill={CHART_COLORS[idx % CHART_COLORS.length]} />
                      ))}
                    </Pie>
                    <Tooltip
                      formatter={(val, name) => [
                        formatBytes(Number(val)),
                        String(name),
                      ]}
                    />
                  </PieChart>
                </ResponsiveContainer>
              )}
            </CardContent>
          </Card>

          <Card className='lg:col-span-2'>
            <CardHeader>
              <CardTitle className='text-base'>节点流量地图（Treemap）</CardTitle>
              <CardDescription>
                按服务器聚合入站流量占比 · 原始总计 {formatBytes(treemap?.total_raw_bytes ?? 0)}
              </CardDescription>
            </CardHeader>
            <CardContent className='h-80'>
              {treemapData.length === 0 ? (
                <div className='text-muted-foreground flex h-full items-center justify-center text-sm'>
                  当前区间暂无入站节点流量分布数据。
                </div>
              ) : (
                <ResponsiveContainer width='100%' height='100%'>
                  <Treemap
                    data={treemapData}
                    dataKey='size'
                    aspectRatio={4 / 3}
                    stroke='#09090b'
                    content={<CustomTreemapCell />}
                  >
                    <Tooltip formatter={(value) => [formatBytes(Number(value)), '原始流量']} />
                  </Treemap>
                </ResponsiveContainer>
              )}
            </CardContent>
          </Card>
        </div>
      </TabsContent>

      {/* ==================== Tab 4: 服务器 ==================== */}
      <TabsContent value='servers' className='space-y-4'>
        <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>在线服务器</CardDescription>
              <CardTitle className='text-xl font-mono text-emerald-500'>
                {serversData?.online_count ?? 0}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>离线服务器</CardDescription>
              <CardTitle className='text-xl font-mono text-muted-foreground'>
                {serversData?.offline_count ?? 0}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription className='flex items-center gap-1'>
                <ArrowUp className='size-3.5 text-orange-500' />
                总实时上行速率
              </CardDescription>
              <CardTitle className='text-xl font-mono'>
                {formatBps(serversData?.total_up_bps ?? 0)}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription className='flex items-center gap-1'>
                <ArrowDown className='size-3.5 text-blue-500' />
                总实时下行速率
              </CardDescription>
              <CardTitle className='text-xl font-mono'>
                {formatBps(serversData?.total_down_bps ?? 0)}
              </CardTitle>
            </CardHeader>
          </Card>
        </div>

        {/* 服务器卡片 + 实时网速 Sparkline */}
        {(serversData?.servers ?? []).length > 0 && (
          <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-3'>
            {(serversData?.servers ?? []).map((srv, idx) => {
              const isOnline = srv.online ?? srv.status === 'online'
              const spark = (srv.sparkline ?? []).map((pt, i) => ({
                idx: i,
                totalMbps: Number(((pt.up_bps + pt.down_bps) / 1_000_000).toFixed(2)),
              }))
              return (
                <Card key={srv.server_id ?? srv.id ?? idx}>
                  <CardHeader className='pb-2'>
                    <div className='flex items-center justify-between gap-2'>
                      <CardTitle className='truncate text-sm'>{srv.name}</CardTitle>
                      <Badge
                        variant={isOnline ? 'default' : 'secondary'}
                        className={isOnline ? 'bg-emerald-600 text-white' : ''}
                      >
                        {isOnline ? '在线' : srv.status || '离线'}
                      </Badge>
                    </div>
                    <CardDescription className='flex flex-wrap items-center gap-x-2 text-xs'>
                      <span>{srv.region || '默认区域'}</span>
                      {typeof srv.cpu_pct === 'number' && (
                        <span className='inline-flex items-center gap-0.5 font-mono'>
                          <Cpu className='size-3' />
                          {srv.cpu_pct.toFixed(0)}%
                        </span>
                      )}
                      {srv.expires_at && (
                        <span className='font-mono'>
                          到期 {formatDateShort(srv.expires_at)}
                        </span>
                      )}
                      {typeof srv.renewal_price === 'number' && srv.renewal_price > 0 && (
                        <span className='font-mono text-amber-600 dark:text-amber-400'>
                          {srv.renewal_currency || 'CNY'} {srv.renewal_price}
                        </span>
                      )}
                    </CardDescription>
                  </CardHeader>
                  <CardContent className='space-y-2'>
                    <div className='flex items-center justify-between font-mono text-xs'>
                      <span>↑ {formatBps(srv.live_up_bps ?? 0)}</span>
                      <span>↓ {formatBps(srv.live_down_bps ?? 0)}</span>
                    </div>
                    <div className='h-12 w-full'>
                      {spark.length > 1 ? (
                        <ResponsiveContainer width='100%' height='100%'>
                          <LineChart data={spark}>
                            <Line
                              type='monotone'
                              dataKey='totalMbps'
                              stroke='#3b82f6'
                              strokeWidth={2}
                              dot={false}
                            />
                          </LineChart>
                        </ResponsiveContainer>
                      ) : (
                        <div className='text-muted-foreground bg-muted/40 flex h-full items-center justify-center rounded text-[11px]'>
                          实时速率火花线采集等待中
                        </div>
                      )}
                    </div>
                  </CardContent>
                </Card>
              )
            })}
          </div>
        )}

        {/* 配额会不会提前用完散点图 */}
        <Card>
          <CardHeader>
            <CardTitle className='flex items-center gap-1.5 text-base'>
              <TrendingDown className='text-primary size-4' />
              配额会不会提前用完（预测散点图）
            </CardTitle>
            <CardDescription>
              横轴为近 {forecast?.lookback_days ?? 14} 天日均消耗（GiB/天），纵轴为预计剩余天数，气泡大小代表当前已用比例。
            </CardDescription>
          </CardHeader>
          <CardContent className='h-72'>
            {scatterPoints.length === 0 ? (
              <div className='text-muted-foreground flex h-full items-center justify-center text-sm'>
                暂无设置了流量上限的服务器预测数据。
              </div>
            ) : (
              <ResponsiveContainer width='100%' height='100%'>
                <ScatterChart margin={{ top: 16, right: 24, bottom: 16, left: 8 }}>
                  <CartesianGrid strokeDasharray='3 3' strokeOpacity={0.2} />
                  <XAxis type='number' dataKey='burnGiB' name='日均消耗' unit=' GiB' tick={{ fontSize: 11 }} />
                  <YAxis type='number' dataKey='remainingDays' name='预计剩余' unit=' 天' tick={{ fontSize: 11 }} />
                  <ZAxis type='number' dataKey='usagePct' range={[80, 440]} name='使用率' unit='%' />
                  <Tooltip
                    cursor={{ strokeDasharray: '3 3' }}
                    formatter={(val, name) => [String(val), String(name)]}
                  />
                  <Scatter name='服务器' data={scatterPoints}>
                    {scatterPoints.map((pt, idx) => (
                      <Cell key={idx} fill={RISK_COLORS[pt.risk]} />
                    ))}
                  </Scatter>
                </ScatterChart>
              </ResponsiveContainer>
            )}
          </CardContent>
        </Card>

        {/* 60 天服务器续费与重置日历 */}
        <Card>
          <CardHeader>
            <CardTitle className='flex items-center gap-1.5 text-base'>
              <CalendarDays className='text-primary size-4' />
              60 天服务器续费与重置日历
            </CardTitle>
            <CardDescription>
              点击日期格查看当日服务器到期续费金额/币种、流量重置日及到期用户套餐。
            </CardDescription>
          </CardHeader>
          <CardContent className='space-y-4'>
            <div className='grid grid-cols-5 gap-2 sm:grid-cols-10'>
              {(calendar?.calendar ?? []).map((day) => {
                const renewals = dayServerRenewals(day)
                const hasEvents =
                  day.expiring_count > 0 ||
                  day.reset_server_count > 0 ||
                  renewals.length > 0
                const isSelected = selectedDay?.date === day.date
                return (
                  <button
                    key={day.date}
                    type='button'
                    onClick={() => setSelectedDay(day)}
                    className={`rounded-md border p-2 text-left text-xs transition ${
                      isSelected
                        ? 'border-primary bg-primary/15'
                        : hasEvents
                          ? 'border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20'
                          : 'hover:bg-accent/40'
                    }`}
                  >
                    <div className='font-mono font-medium'>{day.date.slice(5)}</div>
                    <div className='mt-1 flex flex-wrap gap-1'>
                      {renewals.length > 0 && (
                        <Badge variant='default' className='bg-orange-600 px-1 py-0 text-[10px] text-white'>
                          续 {renewals.length}
                        </Badge>
                      )}
                      {day.reset_server_count > 0 && (
                        <Badge variant='default' className='px-1 py-0 text-[10px]'>
                          重 {day.reset_server_count}
                        </Badge>
                      )}
                      {day.expiring_count > 0 && (
                        <Badge variant='destructive' className='px-1 py-0 text-[10px]'>
                          到 {day.expiring_count}
                        </Badge>
                      )}
                    </div>
                  </button>
                )
              })}
            </div>

            {selectedDay && (
              <div className='space-y-2 rounded-md border p-3 text-sm'>
                <div className='font-semibold'>{selectedDay.date} 当日事件</div>
                <div className='text-xs'>
                  <span className='font-medium'>服务器到期续费：</span>
                  {dayServerRenewals(selectedDay).length > 0 ? (
                    <ul className='mt-1 list-inside list-disc space-y-0.5'>
                      {dayServerRenewals(selectedDay).map((sr) => (
                        <li key={sr.server_id}>
                          {sr.server_name}
                          {typeof sr.renewal_price === 'number' && sr.renewal_price > 0
                            ? ` — ${sr.renewal_currency || 'CNY'} ${sr.renewal_price}${sr.renewal_cycle ? ` / ${sr.renewal_cycle}` : ''}`
                            : ''}
                        </li>
                      ))}
                    </ul>
                  ) : (
                    '无'
                  )}
                </div>
                <div className='text-xs'>
                  <span className='font-medium'>流量重置服务器：</span>
                  {(selectedDay.reset_server_names ?? []).length > 0
                    ? selectedDay.reset_server_names?.join('、')
                    : '无'}
                </div>
                <div className='text-xs'>
                  <span className='font-medium'>到期用户套餐：</span>
                  {(selectedDay.expiring_users ?? []).length > 0 ? (
                    <ul className='mt-1 list-inside list-disc space-y-0.5'>
                      {selectedDay.expiring_users?.map((u) => (
                        <li key={u.user_package_id}>
                          {u.username} — {u.package_name} ({u.label})
                        </li>
                      ))}
                    </ul>
                  ) : (
                    '无'
                  )}
                </div>
              </div>
            )}
          </CardContent>
        </Card>
      </TabsContent>
    </Tabs>
  )
}
