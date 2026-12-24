import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  Area,
  AreaChart,
  CartesianGrid,
  Legend,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import { Activity, Route as RouteIcon } from 'lucide-react'
import { countryCodeToFlag } from '@/lib/country-flag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { getProbeSeries } from './api'
import {
  formatTimeShort,
  type CNPingRecord,
  type PublicProbeServer,
  type ReturnRouteRecord,
  type SeriesWindow,
} from './types'

interface ProbePingMatrixProps {
  servers: PublicProbeServer[]
  latestPings: CNPingRecord[]
  returnRoutes: ReturnRouteRecord[]
  selectedServerId?: number | null
  onSelectServerId?: (id: number) => void
}

const WINDOWS: SeriesWindow[] = ['1h', '6h', '24h', '7d']
const CARRIERS = [
  { key: 'CT', label: '电信 CT' },
  { key: 'CU', label: '联通 CU' },
  { key: 'CM', label: '移动 CM' },
]

function heatCellClass(p95: number, loss: number): string {
  if (loss >= 5 || p95 >= 260) {
    return 'bg-rose-500/20 text-rose-700 dark:text-rose-300 border-rose-500/30'
  }
  if (loss >= 1.5 || p95 >= 160) {
    return 'bg-amber-500/20 text-amber-700 dark:text-amber-300 border-amber-500/30'
  }
  return 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 border-emerald-500/25'
}

function routeBadgeClass(code: string): string {
  const c = code.toUpperCase()
  if (c === 'CN2_GIA' || c === 'AS9929' || c === '9929' || c === 'CMIN2') {
    return 'border-amber-400/50 bg-amber-500/15 text-amber-700 dark:text-amber-300'
  }
  if (c === 'AS4837' || c === '4837' || c === 'CN2_GT') {
    return 'border-sky-400/40 bg-sky-500/15 text-sky-700 dark:text-sky-300'
  }
  return 'border-slate-400/30 bg-slate-500/10 text-slate-700 dark:text-slate-300'
}

export function ProbePingMatrix({
  servers,
  latestPings,
  returnRoutes,
  selectedServerId,
  onSelectServerId,
}: ProbePingMatrixProps) {
  const [windowKey, setWindowKey] = useState<SeriesWindow>('24h')
  const activeId = selectedServerId && servers.some((s) => s.id === selectedServerId)
    ? selectedServerId
    : servers[0]?.id ?? 0

  const { data: series } = useQuery({
    queryKey: ['probe-admin-series', activeId, windowKey],
    queryFn: () => getProbeSeries(activeId, windowKey),
    enabled: activeId > 0,
    refetchInterval: 30_000,
  })

  const pingMatrix = useMemo(() => {
    const byProv = new Map<string, Record<string, CNPingRecord>>()
    for (const p of latestPings) {
      if (p.server_id !== activeId) continue
      const prov = p.province || p.target_id
      const row = byProv.get(prov) ?? {}
      row[p.carrier.toUpperCase()] = p
      byProv.set(prov, row)
    }
    return Array.from(byProv.entries()).map(([province, carriers]) => ({ province, carriers }))
  }, [latestPings, activeId])

  const activeRoutes = useMemo(
    () => returnRoutes.filter((r) => r.server_id === activeId),
    [returnRoutes, activeId]
  )

  const pingChartData = useMemo(() => {
    const buckets = new Map<string, { time: string; p50Sum: number; p95Sum: number; jitSum: number; lossSum: number; n: number }>()
    for (const p of series?.pings ?? []) {
      const label = formatTimeShort(p.timestamp)
      const cur = buckets.get(label) ?? { time: label, p50Sum: 0, p95Sum: 0, jitSum: 0, lossSum: 0, n: 0 }
      cur.p50Sum += p.p50_ms
      cur.p95Sum += p.p95_ms
      cur.jitSum += p.jitter_ms
      cur.lossSum += p.loss_pct
      cur.n++
      buckets.set(label, cur)
    }
    return Array.from(buckets.values()).map((b) => ({
      time: b.time,
      p50: Number((b.p50Sum / b.n).toFixed(1)),
      p95: Number((b.p95Sum / b.n).toFixed(1)),
      jitter: Number((b.jitSum / b.n).toFixed(1)),
      loss: Number((b.lossSum / b.n).toFixed(2)),
    }))
  }, [series])

  const telemetryChartData = useMemo(
    () =>
      (series?.telemetry ?? []).map((pt) => ({
        time: formatTimeShort(pt.timestamp),
        cpu: pt.cpu_pct,
        mem: pt.mem_pct,
        rxMB: Number((pt.net_rx_bps / (1024 * 1024)).toFixed(2)),
        txMB: Number((pt.net_tx_bps / (1024 * 1024)).toFixed(2)),
      })),
    [series]
  )

  return (
    <div className='space-y-6'>
      <div className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between'>
        <div className='flex items-center gap-3'>
          <Select
            value={activeId ? String(activeId) : ''}
            onValueChange={(v) => onSelectServerId?.(Number(v))}
          >
            <SelectTrigger className='w-64'>
              <SelectValue placeholder='选择服务器' />
            </SelectTrigger>
            <SelectContent>
              {servers.map((srv) => (
                <SelectItem key={srv.id} value={String(srv.id)}>
                  {countryCodeToFlag(srv.region)} {srv.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div className='flex gap-1.5'>
          {WINDOWS.map((w) => (
            <Button
              key={w}
              type='button'
              size='sm'
              variant={windowKey === w ? 'default' : 'outline'}
              onClick={() => setWindowKey(w)}
            >
              {w}
            </Button>
          ))}
        </div>
      </div>

      {/* Return Route Badge Wall */}
      <Card>
        <CardHeader className='pb-3'>
          <CardTitle className='flex items-center gap-2 text-base'>
            <RouteIcon className='text-primary size-4' />
            三网回程路由等级墙
          </CardTitle>
          <CardDescription>识别电信 CN2 GIA / 联通 9929 / 移动 CMIN2 等精品回程及 ASN 详情。</CardDescription>
        </CardHeader>
        <CardContent>
          {activeRoutes.length === 0 ? (
            <div className='text-muted-foreground py-4 text-sm'>暂无该节点的回程探测记录，请点击「立即巡检」。</div>
          ) : (
            <div className='grid gap-3 md:grid-cols-3'>
              {activeRoutes.map((rt) => (
                <div key={rt.carrier} className='rounded-lg border p-3.5'>
                  <div className='flex items-center justify-between gap-2'>
                    <span className='text-sm font-semibold'>
                      {rt.carrier === 'CT' ? '电信 CT' : rt.carrier === 'CU' ? '联通 CU' : '移动 CM'}
                    </span>
                    <Badge className={routeBadgeClass(rt.route_code)}>
                      {rt.route_code || 'UNKNOWN'}
                    </Badge>
                  </div>
                  <div className='mt-2 text-sm'>{rt.route_label || '-'}</div>
                  <div className='text-muted-foreground mt-1 font-mono text-xs'>ASN: {rt.asn || '-'}</div>
                  {rt.hops_summary?.length > 0 ? (
                    <div className='text-muted-foreground mt-2 truncate font-mono text-[11px]' title={rt.hops_summary.join(' → ')}>
                      {rt.hops_summary.join(' → ')}
                    </div>
                  ) : null}
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>

      {/* Province x Carrier Ping Heatmap Matrix */}
      <Card>
        <CardHeader className='pb-3'>
          <CardTitle className='flex items-center gap-2 text-base'>
            <Activity className='text-primary size-4' />
            各省三网 Ping 热力矩阵
          </CardTitle>
          <CardDescription>绿色良好 · 黄色波动/轻度丢包 · 红色高延迟或丢包 ≥ 5%。</CardDescription>
        </CardHeader>
        <CardContent>
          <div className='overflow-x-auto rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className='w-32'>省份</TableHead>
                  {CARRIERS.map((c) => (
                    <TableHead key={c.key} className='text-center'>{c.label}</TableHead>
                  ))}
                </TableRow>
              </TableHeader>
              <TableBody>
                {pingMatrix.map((row) => (
                  <TableRow key={row.province}>
                    <TableCell className='font-medium'>{row.province}</TableCell>
                    {CARRIERS.map((c) => {
                      const rec = row.carriers[c.key]
                      if (!rec) {
                        return (
                          <TableCell key={c.key} className='text-muted-foreground text-center text-xs'>
                            -
                          </TableCell>
                        )
                      }
                      return (
                        <TableCell key={c.key} className='p-2'>
                          <div className={`rounded-md border px-2.5 py-1.5 text-center font-mono text-xs ${heatCellClass(rec.p95_ms, rec.loss_pct)}`}>
                            <div className='font-semibold'>
                              {rec.avg_ms.toFixed(1)}ms <span className='opacity-75'>(P95 {rec.p95_ms.toFixed(1)})</span>
                            </div>
                            <div className='mt-0.5 text-[11px] opacity-85'>
                              抖动 {rec.jitter_ms.toFixed(1)}ms · 丢包 {rec.loss_pct.toFixed(1)}%
                            </div>
                          </div>
                        </TableCell>
                      )
                    })}
                  </TableRow>
                ))}
                {pingMatrix.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={4} className='text-muted-foreground py-8 text-center'>
                      暂无 Ping 矩阵数据
                    </TableCell>
                  </TableRow>
                ) : null}
              </TableBody>
            </Table>
          </div>
        </CardContent>
      </Card>

      {/* Recharts P50 / P95 / Jitter / Loss + CPU/Mem/Net Curves */}
      <div className='grid gap-6 lg:grid-cols-2'>
        <Card>
          <CardHeader className='pb-2'>
            <CardTitle className='text-base'>P50 / P95 延迟与抖动丢包趋势</CardTitle>
          </CardHeader>
          <CardContent className='h-64'>
            {pingChartData.length === 0 ? (
              <div className='text-muted-foreground flex h-full items-center justify-center text-sm'>当前时间窗口暂无延迟曲线</div>
            ) : (
              <ResponsiveContainer width='100%' height='100%'>
                <LineChart data={pingChartData}>
                  <CartesianGrid strokeDasharray='3 3' strokeOpacity={0.2} />
                  <XAxis dataKey='time' fontSize={11} />
                  <YAxis yAxisId='ms' fontSize={11} unit='ms' />
                  <YAxis yAxisId='loss' orientation='right' fontSize={11} unit='%' />
                  <Tooltip />
                  <Legend />
                  <Line yAxisId='ms' type='monotone' dataKey='p50' name='P50 (ms)' stroke='#10b981' strokeWidth={2} dot={false} />
                  <Line yAxisId='ms' type='monotone' dataKey='p95' name='P95 (ms)' stroke='#f59e0b' strokeWidth={2} dot={false} />
                  <Line yAxisId='ms' type='monotone' dataKey='jitter' name='抖动 (ms)' stroke='#6366f1' strokeWidth={1.5} dot={false} />
                  <Line yAxisId='loss' type='monotone' dataKey='loss' name='丢包 (%)' stroke='#f43f5e' strokeWidth={1.5} dot={false} />
                </LineChart>
              </ResponsiveContainer>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className='pb-2'>
            <CardTitle className='text-base'>CPU / 内存与实时吞吐趋势</CardTitle>
          </CardHeader>
          <CardContent className='h-64'>
            {telemetryChartData.length === 0 ? (
              <div className='text-muted-foreground flex h-full items-center justify-center text-sm'>当前时间窗口暂无系统时序采样</div>
            ) : (
              <ResponsiveContainer width='100%' height='100%'>
                <AreaChart data={telemetryChartData}>
                  <CartesianGrid strokeDasharray='3 3' strokeOpacity={0.2} />
                  <XAxis dataKey='time' fontSize={11} />
                  <YAxis fontSize={11} unit='%' domain={[0, 100]} />
                  <Tooltip />
                  <Legend />
                  <Area type='monotone' dataKey='cpu' name='CPU %' stroke='#38bdf8' fill='#38bdf8' fillOpacity={0.2} />
                  <Area type='monotone' dataKey='mem' name='内存 %' stroke='#8b5cf6' fill='#8b5cf6' fillOpacity={0.18} />
                </AreaChart>
              </ResponsiveContainer>
            )}
          </CardContent>
        </Card>
      </div>
    </div>
  )
}
