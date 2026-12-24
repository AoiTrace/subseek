import { useMemo } from 'react'
import {
  AlertTriangle,
  BarChart3,
  Clock,
  GitBranch,
  Layers,
  Scale,
  ShieldAlert,
  Sparkles,
} from 'lucide-react'
import { countryCodeToFlag } from '@/lib/country-flag'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Progress } from '@/components/ui/progress'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { formatByteSize, type InsightsResponse, type TopologyGraph } from './types'

interface ProbeInsightsProps {
  insights?: InsightsResponse
  loading?: boolean
}

const RISK_META: Record<string, { label: string; cls: string }> = {
  exhausted: { label: '已耗尽', cls: 'bg-rose-500/20 text-rose-700 dark:text-rose-300 border-rose-500/30' },
  critical: { label: '高危', cls: 'bg-orange-500/20 text-orange-700 dark:text-orange-300 border-orange-500/30' },
  warning: { label: '预警', cls: 'bg-amber-500/20 text-amber-700 dark:text-amber-300 border-amber-500/30' },
  watch: { label: '关注', cls: 'bg-sky-500/15 text-sky-700 dark:text-sky-300 border-sky-500/30' },
  safe: { label: '安全', cls: 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 border-emerald-500/30' },
  unlimited: { label: '不限额', cls: 'bg-slate-500/15 text-slate-600 dark:text-slate-300 border-slate-400/30' },
}

const HEALTH_COLOR: Record<string, string> = {
  healthy: '#10b981',
  degraded: '#f59e0b',
  critical: '#f43f5e',
  offline: '#64748b',
}

function TopologySVG({ graph }: { graph: TopologyGraph }) {
  const layout = useMemo(() => {
    const W = 760
    const H = 260
    const nodes = graph.nodes ?? []
    if (nodes.length === 0) return { width: W, height: H, pos: new Map<string, { x: number; y: number }>() }
    const pos = new Map<string, { x: number; y: number }>()
    // Spread anchor node left, remaining nodes in gentle arc across canvas.
    const anchor = nodes.find((n) => n.id === 'anchor-cn')
    const others = nodes.filter((n) => n.id !== 'anchor-cn')
    if (anchor) {
      pos.set(anchor.id, { x: 86, y: H / 2 })
      others.forEach((n, idx) => {
        const cols = Math.max(1, Math.ceil(Math.sqrt(others.length)))
        const rows = Math.max(1, Math.ceil(others.length / cols))
        const col = idx % cols
        const row = Math.floor(idx / cols)
        const x = 230 + (cols === 1 ? 220 : (col / (cols - 1)) * 440)
        const y = rows === 1 ? H / 2 : 52 + (row / (rows - 1)) * (H - 104)
        pos.set(n.id, { x, y })
      })
    } else {
      nodes.forEach((n, idx) => {
        const angle = (idx / Math.max(1, nodes.length)) * Math.PI * 2 - Math.PI / 2
        const rx = Math.min(260, W * 0.36)
        const ry = Math.min(88, H * 0.34)
        pos.set(n.id, {
          x: W / 2 + Math.cos(angle) * rx,
          y: H / 2 + Math.sin(angle) * ry,
        })
      })
    }
    return { width: W, height: H, pos }
  }, [graph])

  if (!graph.nodes?.length) {
    return (
      <div className='text-muted-foreground flex h-48 items-center justify-center text-sm'>
        暂无拓扑节点数据
      </div>
    )
  }

  return (
    <div className='overflow-x-auto rounded-lg border bg-slate-950/90 p-2'>
      <svg viewBox={`0 0 ${layout.width} ${layout.height}`} className='h-64 w-full min-w-[600px]'>
        <defs>
          <marker id='topo-arrow' viewBox='0 0 10 10' refX='22' refY='5' markerWidth='6' markerHeight='6' orient='auto-start-reverse'>
            <path d='M 0 1 L 10 5 L 0 9 z' fill='#94a3b8' />
          </marker>
        </defs>
        {(graph.edges ?? []).map((edge) => {
          const src = layout.pos.get(edge.source_id)
          const dst = layout.pos.get(edge.target_id)
          if (!src || !dst) return null
          const col = HEALTH_COLOR[edge.health] ?? '#64748b'
          const mx = (src.x + dst.x) / 2
          const my = (src.y + dst.y) / 2 - 8
          return (
            <g key={edge.id}>
              <line
                x1={src.x}
                y1={src.y}
                x2={dst.x}
                y2={dst.y}
                stroke={col}
                strokeWidth={2.2}
                strokeOpacity={0.82}
                strokeDasharray={edge.health === 'offline' ? '4 4' : undefined}
                markerEnd='url(#topo-arrow)'
              />
              <rect x={mx - 42} y={my - 10} width={84} height={18} rx={4} fill='rgba(2,6,23,0.88)' stroke={col} strokeWidth={0.8} />
              <text x={mx} y={my + 3} fill='#e2e8f0' fontSize='10' textAnchor='middle' fontFamily='ui-monospace, monospace'>
                {edge.rtt_ms.toFixed(0)}ms · {edge.loss_pct.toFixed(1)}%
              </text>
            </g>
          )
        })}
        {(graph.nodes ?? []).map((node) => {
          const p = layout.pos.get(node.id)
          if (!p) return null
          const col = HEALTH_COLOR[node.health] ?? '#64748b'
          return (
            <g key={node.id} transform={`translate(${p.x}, ${p.y})`}>
              <circle r={20} fill='#0f172a' stroke={col} strokeWidth={2.5} />
              <text y={4} fill='#f8fafc' fontSize='11' fontWeight='600' textAnchor='middle'>
                {node.region || 'ND'}
              </text>
              <text y={34} fill='#cbd5e1' fontSize='10.5' textAnchor='middle'>
                {node.label.length > 14 ? `${node.label.slice(0, 14)}…` : node.label}
              </text>
              {node.server_id > 0 ? (
                <text y={47} fill='#94a3b8' fontSize='9.5' textAnchor='middle' fontFamily='ui-monospace, monospace'>
                  CPU {node.cpu_pct.toFixed(0)}% · MEM {node.mem_pct.toFixed(0)}%
                </text>
              ) : null}
            </g>
          )
        })}
      </svg>
    </div>
  )
}

export function ProbeInsights({ insights, loading }: ProbeInsightsProps) {
  if (loading && !insights) {
    return (
      <Card>
        <CardContent className='text-muted-foreground py-12 text-center text-sm'>
          正在计算 7 项高级洞察与多跳拓扑延迟图…
        </CardContent>
      </Card>
    )
  }
  if (!insights) {
    return (
      <Card>
        <CardContent className='text-muted-foreground py-12 text-center text-sm'>
          暂无洞察数据，请先添加服务器或点击「立即巡检」。
        </CardContent>
      </Card>
    )
  }

  const tierCounts = insights.return_route_matrix.tier_counts ?? {}

  return (
    <div className='space-y-6'>
      {/* 7. Multi-hop Topology Latency Graph */}
      <Card>
        <CardHeader className='pb-3'>
          <CardTitle className='flex items-center gap-2 text-base'>
            <GitBranch className='text-primary size-4' />
            洞察 7 · 多跳拓扑实时延迟图
          </CardTitle>
          <CardDescription>逐跳 RTT、丢包率与节点负载健康色标（绿健康 · 黄降级 · 红告警 · 灰离线）。</CardDescription>
        </CardHeader>
        <CardContent>
          <TopologySVG graph={insights.topology} />
        </CardContent>
      </Card>

      <div className='grid gap-6 lg:grid-cols-2'>
        {/* 1. Quota Burn Rate & Exhaustion Forecast */}
        <Card>
          <CardHeader className='pb-3'>
            <CardTitle className='flex items-center gap-2 text-base'>
              <Clock className='text-primary size-4' />
              洞察 1 · 配额燃尽速率与耗尽预测
            </CardTitle>
            <CardDescription>基于近 7 天采样流量斜率预测剩余可用天数。</CardDescription>
          </CardHeader>
          <CardContent className='space-y-3'>
            {insights.quota_burn.length === 0 ? (
              <div className='text-muted-foreground text-sm'>暂无服务器配额数据</div>
            ) : (
              insights.quota_burn.map((item) => {
                const rm = RISK_META[item.risk_level] ?? RISK_META.safe
                return (
                  <div key={item.server_id} className='space-y-1.5 rounded-lg border p-3'>
                    <div className='flex items-center justify-between gap-2'>
                      <span className='truncate text-sm font-medium'>
                        {countryCodeToFlag(item.region)} {item.server_name}
                      </span>
                      <Badge className={rm.cls}>{rm.label}</Badge>
                    </div>
                    <Progress value={Math.min(100, item.usage_pct)} className='h-1.5' />
                    <div className='text-muted-foreground flex flex-wrap justify-between gap-2 text-xs'>
                      <span>
                        已用 {formatByteSize(item.used_bytes)} / {item.limit_bytes > 0 ? formatByteSize(item.limit_bytes) : '∞'}
                      </span>
                      <span className='font-mono'>
                        燃尽 {formatByteSize(item.burn_bytes_per_day)}/天 ·{' '}
                        {item.days_remaining >= 0 ? `剩余约 ${item.days_remaining.toFixed(1)} 天` : '充足'}
                      </span>
                    </div>
                  </div>
                )
              })
            )}
          </CardContent>
        </Card>

        {/* 2. Three-Carrier Composite Quality */}
        <Card>
          <CardHeader className='pb-3'>
            <CardTitle className='flex items-center gap-2 text-base'>
              <BarChart3 className='text-primary size-4' />
              洞察 2 · 三网综合质量评分与短板识别
            </CardTitle>
            <CardDescription>
              全网短板运营商：
              <span className='text-foreground ml-1 font-semibold'>
                {insights.carrier_quality.weakest_carrier || '暂无样本'}
              </span>
            </CardDescription>
          </CardHeader>
          <CardContent className='space-y-4'>
            <div className='grid grid-cols-3 gap-2.5'>
              {['CT', 'CU', 'CM'].map((carrier) => {
                const score = insights.carrier_quality.fleet_scores?.[carrier] ?? 0
                return (
                  <div key={carrier} className='rounded-lg border p-3 text-center'>
                    <div className='text-muted-foreground text-xs'>
                      {carrier === 'CT' ? '电信 CT' : carrier === 'CU' ? '联通 CU' : '移动 CM'}
                    </div>
                    <div className='mt-1 font-mono text-2xl font-bold'>
                      {score > 0 ? score.toFixed(0) : '-'}
                    </div>
                    <Progress value={score} className='mt-2 h-1.5' />
                  </div>
                )
              })}
            </div>
            <div className='space-y-2'>
              {insights.carrier_quality.servers.slice(0, 6).map((srv) => (
                <div key={srv.server_id} className='flex items-center justify-between rounded border px-3 py-2 text-xs'>
                  <span className='truncate font-medium'>
                    {countryCodeToFlag(srv.region)} {srv.server_name}
                  </span>
                  <div className='flex items-center gap-2 font-mono'>
                    <span>{srv.overall_score > 0 ? `${srv.overall_score.toFixed(0)}分` : '-'}</span>
                    {srv.weakest_carrier ? (
                      <Badge variant='outline' className='text-[10px]'>
                        短板 {srv.bottleneck_province || srv.weakest_carrier}
                      </Badge>
                    ) : null}
                  </div>
                </div>
              ))}
            </div>
          </CardContent>
        </Card>

        {/* 3. Evening Peak Congestion Index */}
        <Card>
          <CardHeader className='pb-3'>
            <CardTitle className='flex items-center gap-2 text-base'>
              <Sparkles className='text-primary size-4' />
              洞察 3 · 晚高峰拥塞指数 (20:00–23:59 CST)
            </CardTitle>
            <CardDescription>晚高峰 P95 延迟 / 丢包相对平峰劣化倍率。</CardDescription>
          </CardHeader>
          <CardContent className='overflow-x-auto'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>节点</TableHead>
                  <TableHead className='text-right'>倍率</TableHead>
                  <TableHead className='text-right'>丢包增量</TableHead>
                  <TableHead className='text-right'>指数 / 等级</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {insights.peak_congestion.map((pc) => (
                  <TableRow key={pc.server_id}>
                    <TableCell className='font-medium'>{pc.server_name}</TableCell>
                    <TableCell className='text-right font-mono'>
                      {pc.insufficient_data ? '-' : `${pc.latency_ratio.toFixed(2)}x`}
                    </TableCell>
                    <TableCell className='text-right font-mono'>
                      {pc.insufficient_data ? '-' : `${pc.loss_delta_pct >= 0 ? '+' : ''}${pc.loss_delta_pct.toFixed(1)}%`}
                    </TableCell>
                    <TableCell className='text-right'>
                      {pc.insufficient_data ? (
                        <Badge variant='outline'>样本不足</Badge>
                      ) : (
                        <Badge
                          className={
                            pc.severity === 'severe'
                              ? 'border-rose-500/30 bg-rose-500/20 text-rose-700 dark:text-rose-300'
                              : pc.severity === 'moderate'
                                ? 'border-amber-500/30 bg-amber-500/20 text-amber-700 dark:text-amber-300'
                                : 'border-emerald-500/30 bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                          }
                        >
                          {pc.congestion_index.toFixed(0)} ·{' '}
                          {pc.severity === 'severe' ? '拥塞' : pc.severity === 'moderate' ? '轻度' : '平稳'}
                        </Badge>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>

        {/* 4. Return Route Grade Matrix */}
        <Card>
          <CardHeader className='pb-3'>
            <CardTitle className='flex items-center gap-2 text-base'>
              <Layers className='text-primary size-4' />
              洞察 4 · 三网回程线路等级矩阵
            </CardTitle>
            <CardDescription className='flex flex-wrap gap-2 pt-1'>
              <Badge className='border-amber-400/40 bg-amber-500/15 text-amber-700 dark:text-amber-300'>
                精品 {tierCounts.premium ?? 0}
              </Badge>
              <Badge className='border-sky-400/40 bg-sky-500/15 text-sky-700 dark:text-sky-300'>
                优化 {tierCounts.optimized ?? 0}
              </Badge>
              <Badge variant='outline'>普通 {tierCounts.standard ?? 0}</Badge>
              <Badge variant='secondary'>未知 {tierCounts.unknown ?? 0}</Badge>
            </CardDescription>
          </CardHeader>
          <CardContent className='overflow-x-auto'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>节点</TableHead>
                  <TableHead className='text-center'>电信</TableHead>
                  <TableHead className='text-center'>联通</TableHead>
                  <TableHead className='text-center'>移动</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {insights.return_route_matrix.rows.map((row) => (
                  <TableRow key={row.server_id}>
                    <TableCell className='font-medium'>{row.server_name}</TableCell>
                    {['CT', 'CU', 'CM'].map((c) => {
                      const d = row.carriers?.[c]
                      return (
                        <TableCell key={c} className='text-center'>
                          <Badge
                            variant={d?.tier === 'premium' ? 'default' : d?.tier === 'optimized' ? 'secondary' : 'outline'}
                            className='font-mono text-[10px]'
                          >
                            {d?.route_code || '-'}
                          </Badge>
                        </TableCell>
                      )
                    })}
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>

        {/* 5. 24-Item Unlock Coverage & Drift */}
        <Card>
          <CardHeader className='pb-3'>
            <CardTitle className='flex items-center gap-2 text-base'>
              <ShieldAlert className='text-primary size-4' />
              洞察 5 · 24 项解锁覆盖率与区域漂移
            </CardTitle>
            <CardDescription>
              全网平均覆盖率 {insights.unlock_insights.fleet_coverage_pct.toFixed(1)}% · 发现{' '}
              {insights.unlock_insights.drifts.length} 项漂移/掉线
            </CardDescription>
          </CardHeader>
          <CardContent className='space-y-4'>
            <div className='grid grid-cols-3 gap-2 text-xs'>
              {[
                { key: 'streaming', label: '流媒体' },
                { key: 'ai', label: 'AI 平台' },
                { key: 'social_exchange', label: '社媒/交易' },
              ].map((cat) => {
                const pct = insights.unlock_insights.category_coverage_pct?.[cat.key] ?? 0
                return (
                  <div key={cat.key} className='rounded border p-2.5'>
                    <div className='text-muted-foreground'>{cat.label}</div>
                    <div className='mt-0.5 font-mono text-lg font-semibold'>{pct.toFixed(0)}%</div>
                    <Progress value={pct} className='mt-1.5 h-1' />
                  </div>
                )
              })}
            </div>
            {insights.unlock_insights.drifts.length === 0 ? (
              <div className='text-muted-foreground text-xs'>当前无解锁区域漂移或掉线异常。</div>
            ) : (
              <div className='max-h-44 space-y-1.5 overflow-y-auto'>
                {insights.unlock_insights.drifts.map((dr, i) => (
                  <div key={`${dr.server_id}-${dr.item_id}-${i}`} className='flex items-center justify-between gap-2 rounded border px-2.5 py-1.5 text-xs'>
                    <span className='inline-flex items-center gap-1.5 truncate'>
                      <AlertTriangle className={`size-3.5 shrink-0 ${dr.kind === 'unlock_drop' ? 'text-rose-500' : 'text-amber-500'}`} />
                      <span className='font-medium'>{dr.server_name}</span>
                      <span>· {dr.item_name}</span>
                    </span>
                    <Badge variant='outline' className='shrink-0 text-[10px]'>
                      {dr.kind === 'unlock_drop' ? '解锁掉线' : `漂移 ${dr.declared_region}→${dr.region}`}
                    </Badge>
                  </div>
                ))}
              </div>
            )}
          </CardContent>
        </Card>

        {/* 6. NIC vs Xray Traffic Reconciliation */}
        <Card>
          <CardHeader className='pb-3'>
            <CardTitle className='flex items-center gap-2 text-base'>
              <Scale className='text-primary size-4' />
              洞察 6 · 网卡 vs Xray 流量对账异常
            </CardTitle>
            <CardDescription>识别未归属流量差额超阈值（≥10% 且 ≥100MiB）节点。</CardDescription>
          </CardHeader>
          <CardContent className='overflow-x-auto'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>节点</TableHead>
                  <TableHead className='text-right'>差额</TableHead>
                  <TableHead className='text-right'>偏差率</TableHead>
                  <TableHead className='text-right'>状态</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {insights.traffic_reconciliation.map((rec) => (
                  <TableRow key={rec.server_id}>
                    <TableCell className='font-medium'>{rec.server_name}</TableCell>
                    <TableCell className='text-right font-mono text-xs'>
                      {rec.severity === 'unavailable' ? '-' : formatByteSize(Math.abs(rec.unattributed_bytes))}
                    </TableCell>
                    <TableCell className='text-right font-mono text-xs'>
                      {rec.severity === 'unavailable' ? '-' : `${rec.diff_ratio_pct.toFixed(1)}%`}
                    </TableCell>
                    <TableCell className='text-right'>
                      <Badge
                        className={
                          rec.severity === 'critical'
                            ? 'border-rose-500/30 bg-rose-500/20 text-rose-700 dark:text-rose-300'
                            : rec.severity === 'warning'
                              ? 'border-amber-500/30 bg-amber-500/20 text-amber-700 dark:text-amber-300'
                              : rec.severity === 'ok'
                                ? 'border-emerald-500/30 bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                                : 'bg-slate-500/10 text-slate-600 dark:text-slate-300'
                        }
                      >
                        {rec.severity === 'critical'
                          ? '严重偏差'
                          : rec.severity === 'warning'
                            ? '关注'
                            : rec.severity === 'ok'
                              ? '一致'
                              : '无 NIC 基线'}
                      </Badge>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      </div>
    </div>
  )
}
