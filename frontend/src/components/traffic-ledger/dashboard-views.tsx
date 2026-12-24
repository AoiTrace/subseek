import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  Area,
  AreaChart,
  CartesianGrid,
  Cell,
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
  CalendarDays,
  Grid2x2,
  TrendingDown,
  Users,
} from 'lucide-react'
import {
  formatBytes,
  getDashboardOverview,
  getNodeTreemap,
  getQuotaForecast,
  getRenewalCalendar,
} from '@/lib/subseek-api'
import type { CalendarDay, ServerQuotaForecast } from '@/lib/subseek-types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'

interface DashboardViewsProps {
  startDate: string
  endDate: string
  serverId?: number
}

const RISK_COLORS: Record<ServerQuotaForecast['risk_level'], string> = {
  exhausted: '#ef4444',
  critical: '#f97316',
  warning: '#eab308',
  watch: '#3b82f6',
  safe: '#10b981',
  unlimited: '#6b7280',
}

const TREEMAP_COLORS = [
  '#e07a5f',
  '#3b82f6',
  '#10b981',
  '#f59e0b',
  '#8b5cf6',
  '#ec4899',
  '#06b6d4',
  '#6366f1',
]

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
  const fill = TREEMAP_COLORS[index % TREEMAP_COLORS.length]
  return (
    <g>
      <rect
        x={x}
        y={y}
        width={width}
        height={height}
        fill={fill}
        fillOpacity={0.85}
        stroke='#09090b'
        strokeWidth={2}
        rx={4}
      />
      {width > 64 && height > 34 && (
        <>
          <text
            x={x + 8}
            y={y + 18}
            fill='#ffffff'
            fontSize={12}
            fontWeight={600}
          >
            {name.length > 16 ? `${name.slice(0, 15)}…` : name}
          </text>
          <text
            x={x + 8}
            y={y + 34}
            fill='rgba(255,255,255,0.85)'
            fontSize={11}
          >
            {formatBytes(size)}
          </text>
        </>
      )}
    </g>
  )
}

export function DashboardViews({
  startDate,
  endDate,
  serverId,
}: DashboardViewsProps) {
  const [trendMode, setTrendMode] = useState<'daily' | 'hourly'>('daily')
  const [selectedDay, setSelectedDay] = useState<CalendarDay | null>(null)

  const { data: overview } = useQuery({
    queryKey: ['traffic-dashboard-overview', startDate, endDate, serverId],
    queryFn: () =>
      getDashboardOverview({
        start_date: startDate,
        end_date: endDate,
        server_id: serverId,
      }),
  })

  const { data: forecast } = useQuery({
    queryKey: ['traffic-dashboard-forecast'],
    queryFn: () => getQuotaForecast(14),
  })

  const { data: calendar } = useQuery({
    queryKey: ['traffic-dashboard-calendar'],
    queryFn: () => getRenewalCalendar(60),
  })

  const { data: treemap } = useQuery({
    queryKey: ['traffic-dashboard-treemap', startDate, endDate, serverId],
    queryFn: () =>
      getNodeTreemap({
        start_date: startDate,
        end_date: endDate,
        server_id: serverId,
      }),
  })

  const trendSeries = useMemo(() => {
    const raw =
      trendMode === 'daily'
        ? overview?.daily_trend ?? []
        : overview?.hourly_trend ?? []
    return raw.map((pt) => ({
      bucket: pt.bucket.length > 10 ? pt.bucket.slice(5, 16) : pt.bucket.slice(5),
      uplink_mb: Number((pt.uplink_bytes / (1024 * 1024)).toFixed(2)),
      downlink_mb: Number((pt.downlink_bytes / (1024 * 1024)).toFixed(2)),
      billed_mb: Number((pt.billed_bytes / (1024 * 1024)).toFixed(2)),
    }))
  }, [overview, trendMode])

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

  return (
    <Tabs defaultValue='overview' className='space-y-4'>
      <TabsList className='flex flex-wrap'>
        <TabsTrigger value='overview'>
          <Activity className='mr-1.5 size-4' />
          1. 全局流量与趋势
        </TabsTrigger>
        <TabsTrigger value='forecast'>
          <TrendingDown className='mr-1.5 size-4' />
          2. 配额耗尽预测散点
        </TabsTrigger>
        <TabsTrigger value='calendar'>
          <CalendarDays className='mr-1.5 size-4' />
          3. 60 天续费与重置日历
        </TabsTrigger>
        <TabsTrigger value='treemap'>
          <Grid2x2 className='mr-1.5 size-4' />
          4. 节点流量 Treemap
        </TabsTrigger>
      </TabsList>

      {/* View 1: Global overview & trend */}
      <TabsContent value='overview' className='space-y-4'>
        <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-5'>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>上行流量</CardDescription>
              <CardTitle className='text-xl'>
                {formatBytes(overview?.total_uplink_bytes ?? 0)}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>下行流量</CardDescription>
              <CardTitle className='text-xl'>
                {formatBytes(overview?.total_downlink_bytes ?? 0)}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>计费总流量</CardDescription>
              <CardTitle className='text-primary text-xl'>
                {formatBytes(overview?.total_billed_bytes ?? 0)}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription>未归属网卡差额</CardDescription>
              <CardTitle className='text-xl'>
                {formatBytes(overview?.unattributed_bytes ?? 0)}
              </CardTitle>
            </CardHeader>
          </Card>
          <Card>
            <CardHeader className='pb-2'>
              <CardDescription className='flex items-center gap-1'>
                <Users className='size-3.5' />
                活跃用户 / 在线 IP
              </CardDescription>
              <CardTitle className='text-xl'>
                {overview?.active_users ?? 0} / {overview?.online_ips ?? 0}
              </CardTitle>
            </CardHeader>
          </Card>
        </div>

        <Card>
          <CardHeader className='flex flex-row items-center justify-between'>
            <div>
              <CardTitle className='text-base'>全局流量与速率趋势（MiB）</CardTitle>
              <CardDescription>
                统计区间: {overview?.start_date ?? startDate} ~ {overview?.end_date ?? endDate}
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
      </TabsContent>

      {/* View 2: Quota exhaust forecast scatter plot */}
      <TabsContent value='forecast' className='space-y-4'>
        <Card>
          <CardHeader>
            <CardTitle className='text-base'>服务器配额耗尽预测散点图</CardTitle>
            <CardDescription>
              横轴为近 {forecast?.lookback_days ?? 14} 天日均消耗（GiB/天），纵轴为预计剩余天数，气泡大小表示当前使用率。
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
                  <ZAxis type='number' dataKey='usagePct' range={[80, 420]} name='使用率' unit='%' />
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
        <div className='grid gap-3 sm:grid-cols-2 lg:grid-cols-4'>
          {(forecast?.servers ?? []).map((s) => (
            <Card key={s.server_id}>
              <CardHeader className='pb-2'>
                <div className='flex items-center justify-between'>
                  <CardTitle className='text-sm'>{s.server_name}</CardTitle>
                  <Badge
                    variant={
                      s.risk_level === 'exhausted' || s.risk_level === 'critical'
                        ? 'destructive'
                        : 'secondary'
                    }
                  >
                    {s.risk_level}
                  </Badge>
                </div>
                <CardDescription className='text-xs'>
                  已用 {s.usage_pct.toFixed(1)}% · 日均 {formatBytes(s.daily_burn_bytes)}
                </CardDescription>
              </CardHeader>
              <CardContent className='text-xs'>
                {s.unlimited
                  ? '无限配额'
                  : s.remaining_days !== undefined
                    ? `预计剩余 ${s.remaining_days.toFixed(1)} 天 (R²=${s.r_squared.toFixed(2)})`
                    : '暂无消耗'}
              </CardContent>
            </Card>
          ))}
        </div>
      </TabsContent>

      {/* View 3: 60-day renewal & reset calendar grid */}
      <TabsContent value='calendar' className='space-y-4'>
        <Card>
          <CardHeader>
            <CardTitle className='text-base'>60 天续费与配额重置日历</CardTitle>
            <CardDescription>
              点击日期格查看当日到期的用户套餐与执行月度配额重置的服务器。
            </CardDescription>
          </CardHeader>
          <CardContent className='space-y-4'>
            <div className='grid grid-cols-5 gap-2 sm:grid-cols-10'>
              {(calendar?.calendar ?? []).map((day) => {
                const hasEvents = day.expiring_count > 0 || day.reset_server_count > 0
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
                      {day.expiring_count > 0 && (
                        <Badge variant='destructive' className='px-1 py-0 text-[10px]'>
                          到 {day.expiring_count}
                        </Badge>
                      )}
                      {day.reset_server_count > 0 && (
                        <Badge variant='default' className='px-1 py-0 text-[10px]'>
                          重 {day.reset_server_count}
                        </Badge>
                      )}
                    </div>
                  </button>
                )
              })}
            </div>

            {selectedDay && (
              <div className='space-y-2 rounded-md border p-3 text-sm'>
                <div className='font-semibold'>
                  {selectedDay.date} 当日事件
                </div>
                <div className='text-xs'>
                  <span className='font-medium'>重置服务器：</span>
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

      {/* View 4: Node traffic Treemap */}
      <TabsContent value='treemap'>
        <Card>
          <CardHeader>
            <CardTitle className='text-base'>节点流量 Treemap 矩形树图</CardTitle>
            <CardDescription>
              原始总流量 {formatBytes(treemap?.total_raw_bytes ?? 0)} · 计费总流量{' '}
              {formatBytes(treemap?.total_billed_bytes ?? 0)}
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
                  <Tooltip
                    formatter={(value) => [formatBytes(Number(value)), '原始流量']}
                  />
                </Treemap>
              </ResponsiveContainer>
            )}
          </CardContent>
        </Card>
      </TabsContent>
    </Tabs>
  )
}
