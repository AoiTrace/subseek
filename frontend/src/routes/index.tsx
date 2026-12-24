import { useMemo, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, redirect } from '@tanstack/react-router'
import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import {
  Activity,
  ArrowRight,
  BarChart3,
  Clock,
  HardDrive,
  Link as LinkIcon,
  Package,
  PieChart as PieChartIcon,
  RefreshCw,
  TrendingUp,
} from 'lucide-react'
import { getTrafficSummary } from '@/lib/phase3-shell-api'
import { profileQueryFn } from '@/lib/profile'
import {
  formatBytes,
  formatDateShort,
  getDaysAgoISO,
  listMyPackages,
  listServers,
} from '@/lib/subseek-api'
import { useAuthStore } from '@/stores/auth-store'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { DashboardViews } from '@/components/traffic-ledger/dashboard-views'

export const Route = createFileRoute('/')({
  beforeLoad: () => {
    const token = useAuthStore.getState().auth.accessToken
    if (!token) {
      throw redirect({ to: '/login' })
    }
  },
  component: HomeDashboardPage,
})

type QuickRange = 7 | 14 | 30 | 'custom'

function HomeDashboardPage() {
  const { auth } = useAuthStore()
  const { data: profile, isLoading: profileLoading } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
    staleTime: 5 * 60 * 1000,
  })

  if (profileLoading && !profile) {
    return (
      <div className='bg-background min-h-svh'>
        <main className='mx-auto w-full max-w-7xl space-y-4 px-4 pt-24 pb-12 sm:px-6'>
          <Skeleton className='h-9 w-60' />
          <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
            {Array.from({ length: 4 }).map((_, i) => (
              <Skeleton key={i} className='h-28 w-full' />
            ))}
          </div>
        </main>
      </div>
    )
  }

  return profile?.is_admin ? <AdminDashboardHome /> : <UserDashboardHome />
}

function AdminDashboardHome() {
  const queryClient = useQueryClient()
  const [rangePreset, setRangePreset] = useState<QuickRange>(30)
  const [startDate, setStartDate] = useState(() => getDaysAgoISO(30))
  const [endDate, setEndDate] = useState(() => getDaysAgoISO(0))
  const [serverId, setServerId] = useState<number | undefined>(undefined)

  const { data: servers = [] } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    staleTime: 60_000,
  })

  const applyPreset = (days: 7 | 14 | 30) => {
    setRangePreset(days)
    setStartDate(getDaysAgoISO(days))
    setEndDate(getDaysAgoISO(0))
  }

  const handleRefreshAll = () => {
    void queryClient.invalidateQueries({ queryKey: ['traffic-dashboard-overview'] })
    void queryClient.invalidateQueries({ queryKey: ['traffic-dashboard-users'] })
    void queryClient.invalidateQueries({ queryKey: ['traffic-dashboard-nodes'] })
    void queryClient.invalidateQueries({ queryKey: ['traffic-dashboard-servers'] })
    void queryClient.invalidateQueries({ queryKey: ['traffic-dashboard-forecast'] })
    void queryClient.invalidateQueries({ queryKey: ['traffic-dashboard-calendar-ext'] })
    void queryClient.invalidateQueries({ queryKey: ['traffic-dashboard-treemap'] })
  }

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div className='flex flex-wrap items-start justify-between gap-4'>
          <div>
            <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
              <Activity className='text-primary size-6' />
              流量信息
            </h1>
            <p className='text-muted-foreground mt-1 text-sm'>
              全局 4 视图监控大盘：仪表盘、用户、节点与服务器配额/续费全景。
            </p>
          </div>

          <div className='flex flex-wrap items-center gap-2'>
            <div className='flex items-center gap-1 rounded-md border p-0.5'>
              {([7, 14, 30] as const).map((d) => (
                <Button
                  key={d}
                  size='sm'
                  variant={rangePreset === d ? 'default' : 'ghost'}
                  className='h-7 px-2.5 text-xs'
                  onClick={() => applyPreset(d)}
                >
                  近 {d} 天
                </Button>
              ))}
            </div>
            <Input
              type='date'
              value={startDate}
              onChange={(e) => {
                setRangePreset('custom')
                setStartDate(e.target.value)
              }}
              className='h-8 w-36 text-xs'
            />
            <span className='text-muted-foreground text-xs'>至</span>
            <Input
              type='date'
              value={endDate}
              onChange={(e) => {
                setRangePreset('custom')
                setEndDate(e.target.value)
              }}
              className='h-8 w-36 text-xs'
            />
            <Select
              value={serverId ? String(serverId) : 'all'}
              onValueChange={(v) => setServerId(v === 'all' ? undefined : Number(v))}
            >
              <SelectTrigger className='h-8 w-40 text-xs'>
                <SelectValue placeholder='全部服务器' />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='all'>全部服务器</SelectItem>
                {servers.map((s) => (
                  <SelectItem key={s.id} value={String(s.id)}>
                    {s.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Button size='sm' variant='outline' className='h-8 gap-1.5 text-xs' onClick={handleRefreshAll}>
              <RefreshCw className='size-3.5' />
              刷新
            </Button>
            <Button asChild size='sm' variant='outline' className='h-8 gap-1.5 text-xs'>
              <Link to='/traffic-ledger'>
                <BarChart3 className='size-3.5' />
                8 维明细
              </Link>
            </Button>
          </div>
        </div>

        <DashboardViews startDate={startDate} endDate={endDate} serverId={serverId} />
      </main>
    </div>
  )
}

function getCountdownText(expiresAt?: string | null): { text: string; urgent: boolean } {
  if (!expiresAt) return { text: '长期有效', urgent: false }
  const diffMs = new Date(expiresAt).getTime() - Date.now()
  if (Number.isNaN(diffMs)) return { text: '—', urgent: false }
  if (diffMs <= 0) return { text: '已到期', urgent: true }
  const days = Math.floor(diffMs / 86_400_000)
  const hours = Math.floor((diffMs % 86_400_000) / 3_600_000)
  if (days === 0) return { text: `剩余 ${hours} 小时`, urgent: true }
  if (days <= 7) return { text: `剩余 ${days} 天 ${hours} 小时`, urgent: true }
  return { text: `剩余 ${days} 天`, urgent: false }
}

function UserDashboardHome() {
  const { auth } = useAuthStore()

  const numberFormatter = useMemo(
    () =>
      new Intl.NumberFormat('zh-CN', {
        maximumFractionDigits: 2,
        minimumFractionDigits: 0,
      }),
    []
  )

  const summaryQuery = useQuery({
    queryKey: ['traffic-summary'],
    queryFn: getTrafficSummary,
    staleTime: 5 * 60 * 1000,
    refetchInterval: 5 * 60 * 1000,
    enabled: Boolean(auth.accessToken),
  })

  const packagesQuery = useQuery({
    queryKey: ['my-packages'],
    queryFn: listMyPackages,
    staleTime: 60_000,
    enabled: Boolean(auth.accessToken),
  })

  const metrics = summaryQuery.data?.metrics
  const myPackages = packagesQuery.data ?? []

  const chartData = useMemo(
    () =>
      (summaryQuery.data?.history ?? []).map((item) => ({
        date: item.date,
        label: item.date.slice(5),
        used: Number(item.used_gb ?? 0),
      })),
    [summaryQuery.data]
  )

  const summaryCards = [
    {
      title: '总流量配额',
      description: '当前可用总配额',
      value: formatMetric(metrics?.total_limit_gb, numberFormatter),
      icon: TrendingUp,
    },
    {
      title: '已用流量',
      description: '累计消耗流量',
      value: formatMetric(metrics?.total_used_gb, numberFormatter),
      icon: Activity,
    },
    {
      title: '剩余流量',
      description: '当前剩余可用',
      value: formatMetric(metrics?.total_remaining_gb, numberFormatter),
      icon: HardDrive,
    },
    {
      title: '使用率',
      description: '配额已用占比',
      value: formatPercentage(metrics?.usage_percentage, numberFormatter),
      progress: Number(metrics?.usage_percentage ?? 0),
      icon: PieChartIcon,
    },
  ]

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-6xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <div>
            <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
              <Activity className='text-primary size-6' />
              我的流量信息
            </h1>
            <p className='text-muted-foreground mt-1 text-sm'>
              查看您的有效套餐进度、到期倒计时与近 30 天每日流量消耗。
            </p>
          </div>
          <div className='flex flex-wrap gap-2'>
            <Button asChild size='sm' className='gap-1.5'>
              <Link to='/subscription'>
                <LinkIcon className='size-4' />
                订阅链接
              </Link>
            </Button>
            <Button asChild size='sm' variant='outline' className='gap-1.5'>
              <Link to='/packages'>
                <Package className='size-4' />
                我的套餐
              </Link>
            </Button>
          </div>
        </div>

        {/* 个人有效套餐流量进度卡 */}
        {myPackages.length > 0 && (
          <section className='space-y-3'>
            <h2 className='text-base font-semibold'>我的有效套餐</h2>
            <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-3'>
              {myPackages.map((pkg) => {
                const limit = pkg.effective_limit_bytes || pkg.traffic_limit_bytes
                const used = pkg.traffic_billed
                const pct = limit > 0 ? Math.min(100, (used / limit) * 100) : 0
                const countdown = getCountdownText(pkg.expires_at)
                return (
                  <Card key={pkg.id}>
                    <CardHeader className='pb-2'>
                      <div className='flex items-center justify-between gap-2'>
                        <CardTitle className='truncate text-base'>
                          {pkg.label || pkg.package_name || `套餐 #${pkg.id}`}
                        </CardTitle>
                        <Badge
                          variant={pkg.status === 'active' ? 'default' : 'destructive'}
                          className={pkg.status === 'active' ? 'bg-emerald-600 text-white' : ''}
                        >
                          {pkg.status}
                        </Badge>
                      </div>
                      <CardDescription className='flex items-center gap-1.5 text-xs'>
                        <Clock className='size-3.5' />
                        <span className={countdown.urgent ? 'font-semibold text-amber-600 dark:text-amber-400' : ''}>
                          {countdown.text}
                        </span>
                        {pkg.expires_at && (
                          <span className='font-mono'>({formatDateShort(pkg.expires_at)})</span>
                        )}
                      </CardDescription>
                    </CardHeader>
                    <CardContent className='space-y-2'>
                      <div className='flex items-center justify-between font-mono text-xs'>
                        <span>已用 {formatBytes(used)}</span>
                        <span className='text-muted-foreground'>
                          {limit > 0 ? formatBytes(limit) : '不限流量'}
                        </span>
                      </div>
                      {limit > 0 && <Progress value={pct} className='h-2' />}
                      <div className='flex justify-end pt-1'>
                        <Link
                          to='/packages'
                          className='text-primary inline-flex items-center gap-1 text-xs hover:underline'
                        >
                          查看详情
                          <ArrowRight className='size-3' />
                        </Link>
                      </div>
                    </CardContent>
                  </Card>
                )
              })}
            </div>
          </section>
        )}

        {/* 汇总 KPI 卡片 */}
        <section className='grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
          {summaryQuery.isLoading
            ? Array.from({ length: 4 }).map((_, index) => (
                <Card key={index}>
                  <CardHeader className='space-y-2'>
                    <Skeleton className='h-5 w-24' />
                    <Skeleton className='h-4 w-32' />
                  </CardHeader>
                  <CardContent>
                    <Skeleton className='h-9 w-28' />
                  </CardContent>
                </Card>
              ))
            : summaryCards.map(({ title, description, value, icon: Icon, progress }) => (
                <Card key={title}>
                  <CardHeader className='space-y-1 pb-2'>
                    <CardTitle className='flex items-center justify-between text-sm font-medium'>
                      {title}
                      <Icon className='text-primary size-5' />
                    </CardTitle>
                    <CardDescription className='text-xs'>{description}</CardDescription>
                  </CardHeader>
                  <CardContent>
                    <div className='text-2xl font-semibold'>{value}</div>
                    {typeof progress === 'number' && !Number.isNaN(progress) && (
                      <div className='mt-3 space-y-1.5'>
                        <Progress value={Math.min(Math.max(progress, 0), 100)} className='h-1.5' />
                        <div className='text-muted-foreground text-xs'>
                          已使用 {numberFormatter.format(progress)}%
                        </div>
                      </div>
                    )}
                  </CardContent>
                </Card>
              ))}
        </section>

        {/* 近 30 天个人每日流量面积图 */}
        <Card>
          <CardHeader>
            <CardTitle>近 30 天每日流量消耗</CardTitle>
            <CardDescription>最近记录的个人日度流量趋势</CardDescription>
          </CardHeader>
          <CardContent className='pt-0'>
            <div className='h-80'>
              {summaryQuery.isLoading ? (
                <div className='flex h-full items-center justify-center'>
                  <Skeleton className='h-32 w-full max-w-3xl' />
                </div>
              ) : chartData.length === 0 ? (
                <div className='text-muted-foreground flex h-full items-center justify-center text-sm'>
                  {summaryQuery.isError ? '数据加载失败，请稍后重试。' : '暂无历史记录。'}
                </div>
              ) : (
                <ResponsiveContainer width='100%' height='100%'>
                  <AreaChart data={chartData} margin={{ left: 16, right: 16, top: 24, bottom: 8 }}>
                    <defs>
                      <linearGradient id='dailyUsageGradient' x1='0' y1='0' x2='0' y2='1'>
                        <stop offset='0%' stopColor='#d97757' stopOpacity={0.65} />
                        <stop offset='100%' stopColor='#d97757' stopOpacity={0.1} />
                      </linearGradient>
                    </defs>
                    <CartesianGrid strokeDasharray='3 3' strokeOpacity={0.2} />
                    <XAxis dataKey='label' tickLine={false} axisLine={false} stroke='#a1a1aa' />
                    <YAxis
                      tickLine={false}
                      axisLine={false}
                      tickFormatter={(value: number) => `${numberFormatter.format(value)}`}
                      stroke='#a1a1aa'
                    />
                    <Tooltip
                      cursor={{ stroke: '#d97757', strokeWidth: 2 }}
                      labelFormatter={(label) =>
                        `日期：${chartData.find((item) => item.label === String(label))?.date ?? String(label)}`
                      }
                      formatter={(value) => [`${numberFormatter.format(Number(value))} GB`, '日消耗']}
                    />
                    <Area
                      type='monotone'
                      dataKey='used'
                      stroke='#d97757'
                      fill='url(#dailyUsageGradient)'
                      strokeWidth={3}
                      name='日消耗'
                    />
                  </AreaChart>
                </ResponsiveContainer>
              )}
            </div>
          </CardContent>
        </Card>
      </main>
    </div>
  )
}

function formatMetric(value: number | undefined, formatter: Intl.NumberFormat): string {
  if (value === undefined || value === null) return '--'
  if (value >= 1024) return `${formatter.format(value / 1024)} TB`
  return `${formatter.format(value)} GB`
}

function formatPercentage(value: number | undefined, formatter: Intl.NumberFormat): string {
  if (value === undefined || value === null) return '--'
  return `${formatter.format(value)} %`
}
