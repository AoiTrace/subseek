import { useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  ChevronDown,
  ChevronUp,
  Gauge,
  Globe2,
  Loader2,
  Minimize2,
  Play,
  RefreshCw,
  Server,
  Square,
  Wifi,
  X,
} from 'lucide-react'
import {
  CartesianGrid,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import { toast } from 'sonner'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Progress } from '@/components/ui/progress'
import { ScrollArea } from '@/components/ui/scroll-area'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import {
  cancelSpeedbenchBatch,
  createSpeedbenchBatch,
  getSpeedbenchBatch,
  getSpeedbenchHistory,
  getSpeedbenchLatest,
  getSpeedbenchMeta,
} from './api'
import type {
  SpeedbenchBatchItem,
  SpeedbenchBatchJob,
  SpeedbenchSource,
  WorkbenchNode,
} from './types'

const DEFAULT_THREADS = [1, 8, 16, 32, 64]
const DEFAULT_PACKETS_MB = [1, 2, 4, 8, 16]

export interface SpeedtestWorkbenchDockProps {
  /** Optional nodes injected by parent page (e.g. /nodes); falls back to API meta nodes. */
  nodes?: WorkbenchNode[]
  /** Optional pre-selected node IDs synced from table selection. */
  selectedNodeIds?: number[]
  /** Optional callback fired once each item completes inside a batch. */
  onResultSaved?: (nodeId: number, item: SpeedbenchBatchItem) => void
  /** Controlled open state (optional). */
  open?: boolean
  onOpenChange?: (open: boolean) => void
  defaultOpen?: boolean
  /** Hide the default floating right-edge trigger pill when parent supplies its own button. */
  hideFloatingTrigger?: boolean
  triggerLabel?: string
}

function formatTimeTick(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

function statusBadgeVariant(
  status: SpeedbenchBatchItem['status']
): 'default' | 'secondary' | 'destructive' | 'outline' {
  if (status === 'ok') return 'default'
  if (status === 'failed') return 'destructive'
  if (status === 'running') return 'outline'
  return 'secondary'
}

export function SpeedtestWorkbenchDock({
  nodes: externalNodes,
  selectedNodeIds: externalSelectedIds,
  onResultSaved,
  open: controlledOpen,
  onOpenChange,
  defaultOpen = false,
  hideFloatingTrigger = false,
  triggerLabel = '测速工作台',
}: SpeedtestWorkbenchDockProps) {
  const queryClient = useQueryClient()
  const [internalOpen, setInternalOpen] = useState(defaultOpen)
  const isOpen = controlledOpen !== undefined ? controlledOpen : internalOpen
  const setOpen = (next: boolean) => {
    if (controlledOpen === undefined) setInternalOpen(next)
    onOpenChange?.(next)
  }

  const [source, setSource] = useState<SpeedbenchSource>('master_local')
  const [testerId, setTesterId] = useState<string>('')
  const [threads, setThreads] = useState<number>(8)
  const [packetSizeMB, setPacketSizeMB] = useState<number>(4)
  const [durationSec, setDurationSec] = useState<number>(8)
  const [latencyOnly, setLatencyOnly] = useState<boolean>(false)
  const [checkedIds, setCheckedIds] = useState<number[]>(
    externalSelectedIds ?? []
  )
  const [activeBatchId, setActiveBatchId] = useState<string | null>(null)
  const [expandedNodeId, setExpandedNodeId] = useState<number | null>(null)
  const [nodeFilter, setNodeFilter] = useState('')
  const notifiedItemsRef = useRef<Set<string>>(new Set())

  useEffect(() => {
    if (externalSelectedIds && externalSelectedIds.length > 0) {
      setCheckedIds(externalSelectedIds)
    }
  }, [externalSelectedIds])

  const metaQuery = useQuery({
    queryKey: ['speedbench', 'meta'],
    queryFn: getSpeedbenchMeta,
    enabled: isOpen || Boolean(activeBatchId),
    staleTime: 15_000,
  })

  const latestQuery = useQuery({
    queryKey: ['speedbench', 'latest'],
    queryFn: getSpeedbenchLatest,
    enabled: isOpen,
    staleTime: 10_000,
  })

  const batchQuery = useQuery({
    queryKey: ['speedbench', 'batch', activeBatchId],
    queryFn: () => getSpeedbenchBatch(activeBatchId!),
    enabled: Boolean(activeBatchId),
    refetchInterval: (query) => {
      const data = query.state.data as SpeedbenchBatchJob | undefined
      if (!data) return 1000
      return data.status === 'pending' || data.status === 'running'
        ? 1000
        : false
    },
  })

  const historyQuery = useQuery({
    queryKey: ['speedbench', 'history', expandedNodeId],
    queryFn: () => getSpeedbenchHistory(expandedNodeId!, 30),
    enabled: isOpen && expandedNodeId !== null,
  })

  const activeBatch = batchQuery.data
  const isRunning =
    activeBatch?.status === 'pending' || activeBatch?.status === 'running'

  useEffect(() => {
    if (!activeBatch?.items || !onResultSaved) return
    for (const item of activeBatch.items) {
      if (item.status !== 'ok' && item.status !== 'failed') continue
      const key = `${activeBatch.id}:${item.node_id}:${item.status}`
      if (!notifiedItemsRef.current.has(key)) {
        notifiedItemsRef.current.add(key)
        onResultSaved(item.node_id, item)
      }
    }
  }, [activeBatch, onResultSaved])

  useEffect(() => {
    if (!activeBatch) return
    if (
      activeBatch.status === 'completed' ||
      activeBatch.status === 'cancelled' ||
      activeBatch.status === 'failed'
    ) {
      queryClient.invalidateQueries({ queryKey: ['speedbench', 'latest'] })
      if (expandedNodeId !== null) {
        queryClient.invalidateQueries({
          queryKey: ['speedbench', 'history', expandedNodeId],
        })
      }
    }
  }, [activeBatch?.status, expandedNodeId, queryClient])

  const allNodes = useMemo<WorkbenchNode[]>(() => {
    if (externalNodes && externalNodes.length > 0) return externalNodes
    return metaQuery.data?.nodes ?? []
  }, [externalNodes, metaQuery.data?.nodes])

  const filteredNodes = useMemo(() => {
    const q = nodeFilter.trim().toLowerCase()
    if (!q) return allNodes
    return allNodes.filter(
      (n) =>
        n.name.toLowerCase().includes(q) ||
        (n.protocol ?? '').toLowerCase().includes(q)
    )
  }, [allNodes, nodeFilter])

  const latestMap = useMemo(() => {
    const map = new Map<
      number,
      {
        down_mbps: number
        latency_ms: number
        latency_samples_ms: number[]
        egress_ip: string
        egress_location: string
      }
    >()
    for (const r of latestQuery.data ?? []) {
      map.set(r.node_id, r)
    }
    if (activeBatch?.items) {
      for (const it of activeBatch.items) {
        if (it.status === 'ok' || it.status === 'failed') {
          map.set(it.node_id, it)
        }
      }
    }
    return map
  }, [latestQuery.data, activeBatch?.items])

  const itemMap = useMemo(() => {
    const map = new Map<number, SpeedbenchBatchItem>()
    for (const it of activeBatch?.items ?? []) {
      map.set(it.node_id, it)
    }
    return map
  }, [activeBatch?.items])

  const startMutation = useMutation({
    mutationFn: () =>
      createSpeedbenchBatch({
        node_ids: checkedIds,
        source,
        tester_id: source === 'home_tester' ? Number(testerId) : undefined,
        threads,
        packet_size_mb: packetSizeMB,
        duration_sec: Math.min(30, Math.max(1, durationSec || 8)),
        latency_only: latencyOnly,
      }),
    onSuccess: (job) => {
      notifiedItemsRef.current.clear()
      setActiveBatchId(job.id)
      toast.success(`已启动测速队列（${job.total} 个节点）`)
    },
    onError: (err: unknown) => {
      const msg =
        (err as { response?: { data?: { error?: string } } })?.response?.data
          ?.error ?? '启动测速队列失败'
      toast.error(msg)
    },
  })

  const cancelMutation = useMutation({
    mutationFn: (batchId: string) => cancelSpeedbenchBatch(batchId),
    onSuccess: () => {
      toast.info('已请求取消测速队列')
      queryClient.invalidateQueries({
        queryKey: ['speedbench', 'batch', activeBatchId],
      })
    },
  })

  const threadsOptions = metaQuery.data?.threads_options ?? DEFAULT_THREADS
  const packetOptions = metaQuery.data?.packet_sizes_mb ?? DEFAULT_PACKETS_MB
  const testers = metaQuery.data?.testers ?? []

  const toggleNode = (id: number) => {
    setCheckedIds((prev) =>
      prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]
    )
  }

  const toggleAllVisible = () => {
    const visIds = filteredNodes.map((n) => n.id)
    const allChecked =
      visIds.length > 0 && visIds.every((id) => checkedIds.includes(id))
    if (allChecked) {
      setCheckedIds((prev) => prev.filter((id) => !visIds.includes(id)))
    } else {
      setCheckedIds((prev) => Array.from(new Set([...prev, ...visIds])))
    }
  }

  const chartData = useMemo(() => {
    return (historyQuery.data ?? []).map((p) => ({
      time: formatTimeTick(p.created_at),
      mbps: Number((p.down_mbps ?? 0).toFixed(1)),
      latency: p.latency_ms >= 0 ? p.latency_ms : null,
    }))
  }, [historyQuery.data])

  const canStart =
    checkedIds.length > 0 &&
    !isRunning &&
    !startMutation.isPending &&
    (source === 'master_local' || Boolean(testerId))

  return (
    <>
      {/* Minimized floating progress bar (right edge) when collapsed */}
      {!isOpen && activeBatch && isRunning && (
        <button
          type='button'
          onClick={() => setOpen(true)}
          className='bg-card/95 border-primary/40 hover:border-primary fixed right-4 bottom-6 z-40 flex w-72 flex-col gap-1.5 rounded-xl border p-3 text-left shadow-xl backdrop-blur-md transition'
        >
          <div className='flex items-center justify-between gap-2 text-xs font-medium'>
            <span className='flex items-center gap-1.5 truncate'>
              <Loader2 className='text-primary size-3.5 shrink-0 animate-spin' />
              <span className='truncate'>
                {activeBatch.current_node_name || '准备中...'}
              </span>
            </span>
            <Badge variant='outline' className='shrink-0 font-mono text-[10px]'>
              {activeBatch.completed}/{activeBatch.total}
            </Badge>
          </div>
          <Progress value={activeBatch.progress_pct} className='h-1.5' />
          <div className='text-muted-foreground flex items-center justify-between text-[11px]'>
            <span>{activeBatch.progress_pct}% · 点击展开工作台</span>
            <span className='text-foreground font-mono font-semibold'>
              {activeBatch.latency_only
                ? 'CF 204'
                : `${activeBatch.current_mbps.toFixed(1)} Mbps`}
            </span>
          </div>
        </button>
      )}

      {/* Default floating trigger pill when idle & collapsed */}
      {!isOpen && !isRunning && !hideFloatingTrigger && (
        <Button
          size='sm'
          onClick={() => setOpen(true)}
          className='fixed right-4 bottom-6 z-40 gap-2 rounded-full shadow-lg'
        >
          <Gauge className='size-4' />
          {triggerLabel}
        </Button>
      )}

      {/* Expanded right-side workbench dock */}
      {isOpen && (
        <aside className='bg-background/95 fixed top-16 right-0 bottom-0 z-40 flex w-full max-w-[460px] flex-col border-l shadow-2xl backdrop-blur-xl'>
          <div className='flex items-center justify-between border-b px-4 py-3'>
            <div className='flex items-center gap-2'>
              <Gauge className='text-primary size-5' />
              <div>
                <h2 className='text-sm font-semibold leading-tight'>
                  多线程测速工作台
                </h2>
                <p className='text-muted-foreground text-[11px]'>
                  Cloudflare 204 三采样去冷启动 · 8s 定时吞吐
                </p>
              </div>
            </div>
            <div className='flex items-center gap-1'>
              <Button
                variant='ghost'
                size='icon'
                className='size-8'
                title='最小化为悬浮进度条'
                onClick={() => setOpen(false)}
              >
                <Minimize2 className='size-4' />
              </Button>
              <Button
                variant='ghost'
                size='icon'
                className='size-8'
                title='收起'
                onClick={() => setOpen(false)}
              >
                <X className='size-4' />
              </Button>
            </div>
          </div>

          <ScrollArea className='flex-1'>
            <div className='space-y-4 p-4'>
              {/* Source switcher */}
              <div className='space-y-2 rounded-lg border p-3'>
                <div className='flex items-center justify-between'>
                  <Label className='text-xs font-medium'>测速源</Label>
                  <Button
                    variant='ghost'
                    size='sm'
                    className='h-6 gap-1 px-2 text-[11px]'
                    onClick={() => metaQuery.refetch()}
                  >
                    <RefreshCw className='size-3' />
                    刷新
                  </Button>
                </div>
                <div className='grid grid-cols-2 gap-2'>
                  <Button
                    type='button'
                    size='sm'
                    variant={source === 'master_local' ? 'default' : 'outline'}
                    className='justify-start gap-1.5 text-xs'
                    onClick={() => setSource('master_local')}
                  >
                    <Server className='size-3.5' />
                    主控本机
                  </Button>
                  <Button
                    type='button'
                    size='sm'
                    variant={source === 'home_tester' ? 'default' : 'outline'}
                    className='justify-start gap-1.5 text-xs'
                    onClick={() => setSource('home_tester')}
                  >
                    <Wifi className='size-3.5' />
                    家宽 WSS 端
                  </Button>
                </div>
                {source === 'home_tester' && (
                  <Select value={testerId} onValueChange={setTesterId}>
                    <SelectTrigger className='h-8 text-xs'>
                      <SelectValue placeholder='选择在线反向 WSS 家宽测速端' />
                    </SelectTrigger>
                    <SelectContent>
                      {testers.length === 0 && (
                        <SelectItem value='__none' disabled>
                          暂无已注册测速端
                        </SelectItem>
                      )}
                      {testers.map((t) => (
                        <SelectItem
                          key={t.id}
                          value={String(t.id)}
                          disabled={!t.online}
                        >
                          {t.name} ({t.online ? '在线' : '离线'})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}

                {/* Thread buttons: 1 / 8 / 16 / 32 / 64 */}
                <div className='space-y-1 pt-1'>
                  <Label className='text-xs'>并发线程数</Label>
                  <div className='grid grid-cols-5 gap-1.5'>
                    {threadsOptions.map((t) => (
                      <Button
                        key={t}
                        type='button'
                        size='sm'
                        variant={threads === t ? 'default' : 'outline'}
                        className='h-7 px-0 font-mono text-xs'
                        onClick={() => setThreads(t)}
                      >
                        {t}T
                      </Button>
                    ))}
                  </div>
                </div>

                {/* Packet size buttons: 1M / 2M / 4M / 8M / 16M */}
                <div className='space-y-1 pt-1'>
                  <Label className='text-xs'>单包大小</Label>
                  <div className='grid grid-cols-5 gap-1.5'>
                    {packetOptions.map((mb) => (
                      <Button
                        key={mb}
                        type='button'
                        size='sm'
                        variant={packetSizeMB === mb ? 'default' : 'outline'}
                        className='h-7 px-0 font-mono text-xs'
                        onClick={() => setPacketSizeMB(mb)}
                      >
                        {mb}M
                      </Button>
                    ))}
                  </div>
                </div>

                <div className='flex items-center justify-between gap-3 pt-2'>
                  <div className='flex items-center gap-2'>
                    <Switch
                      id='sb-latency-only'
                      checked={latencyOnly}
                      onCheckedChange={setLatencyOnly}
                    />
                    <Label
                      htmlFor='sb-latency-only'
                      className='cursor-pointer text-xs'
                    >
                      仅测真延迟 (CF 204)
                    </Label>
                  </div>
                  {!latencyOnly && (
                    <div className='flex items-center gap-1.5'>
                      <Label className='text-muted-foreground text-xs'>
                        时长(s)
                      </Label>
                      <Input
                        type='number'
                        min={1}
                        max={30}
                        value={durationSec}
                        onChange={(e) =>
                          setDurationSec(Number(e.target.value) || 8)
                        }
                        className='h-7 w-16 font-mono text-xs'
                      />
                    </div>
                  )}
                </div>
              </div>

              {/* Active batch progress bar */}
              {activeBatch && (
                <div className='bg-muted/40 space-y-2 rounded-lg border p-3'>
                  <div className='flex items-center justify-between text-xs'>
                    <span className='flex items-center gap-1.5 font-medium'>
                      {isRunning ? (
                        <Loader2 className='text-primary size-3.5 animate-spin' />
                      ) : (
                        <Activity className='text-primary size-3.5' />
                      )}
                      {activeBatch.status === 'running'
                        ? `正在测速：${activeBatch.current_node_name}`
                        : `任务状态：${activeBatch.status}`}
                    </span>
                    <Badge variant='outline' className='font-mono text-[10px]'>
                      {activeBatch.completed}/{activeBatch.total} (
                      {activeBatch.progress_pct}%)
                    </Badge>
                  </div>
                  <Progress value={activeBatch.progress_pct} className='h-2' />
                  <div className='text-muted-foreground flex items-center justify-between text-[11px]'>
                    <span>
                      成功 {activeBatch.succeeded} · 失败 {activeBatch.failed} ·
                      取消 {activeBatch.cancelled}
                    </span>
                    <span className='text-foreground font-mono font-semibold'>
                      {activeBatch.threads}T / {activeBatch.packet_size_mb}M
                    </span>
                  </div>
                </div>
              )}

              {/* Action buttons */}
              <div className='flex gap-2'>
                <Button
                  className='flex-1 gap-1.5'
                  size='sm'
                  disabled={!canStart}
                  onClick={() => startMutation.mutate()}
                >
                  {startMutation.isPending ? (
                    <Loader2 className='size-4 animate-spin' />
                  ) : (
                    <Play className='size-4' />
                  )}
                  开始批量测速 ({checkedIds.length})
                </Button>
                {isRunning && activeBatch && (
                  <Button
                    variant='destructive'
                    size='sm'
                    className='gap-1.5'
                    disabled={cancelMutation.isPending}
                    onClick={() => cancelMutation.mutate(activeBatch.id)}
                  >
                    <Square className='size-3.5' />
                    取消
                  </Button>
                )}
              </div>

              {/* Node list with egress badge & expandable Recharts dual-axis history */}
              <div className='space-y-2'>
                <div className='flex items-center justify-between gap-2'>
                  <div className='flex items-center gap-2'>
                    <Checkbox
                      checked={
                        filteredNodes.length > 0 &&
                        filteredNodes.every((n) => checkedIds.includes(n.id))
                      }
                      onCheckedChange={toggleAllVisible}
                    />
                    <span className='text-xs font-medium'>
                      节点列表 ({filteredNodes.length})
                    </span>
                  </div>
                  <Input
                    placeholder='筛选节点...'
                    value={nodeFilter}
                    onChange={(e) => setNodeFilter(e.target.value)}
                    className='h-7 w-40 text-xs'
                  />
                </div>

                {filteredNodes.length === 0 ? (
                  <div className='text-muted-foreground rounded-lg border border-dashed py-8 text-center text-xs'>
                    暂无可测速节点
                  </div>
                ) : (
                  <div className='space-y-2'>
                    {filteredNodes.map((node) => {
                      const checked = checkedIds.includes(node.id)
                      const liveItem = itemMap.get(node.id)
                      const last = latestMap.get(node.id)
                      const isExpanded = expandedNodeId === node.id

                      return (
                        <div
                          key={node.id}
                          className={cn(
                            'rounded-lg border p-2.5 transition',
                            liveItem?.status === 'running' &&
                              'border-primary/60 bg-primary/5'
                          )}
                        >
                          <div className='flex items-start gap-2'>
                            <Checkbox
                              checked={checked}
                              onCheckedChange={() => toggleNode(node.id)}
                              className='mt-0.5'
                            />
                            <button
                              type='button'
                              onClick={() =>
                                setExpandedNodeId(isExpanded ? null : node.id)
                              }
                              className='flex min-w-0 flex-1 flex-col gap-1 text-left'
                            >
                              <div className='flex items-center justify-between gap-2'>
                                <span className='truncate text-xs font-medium'>
                                  {node.name}
                                </span>
                                <div className='flex shrink-0 items-center gap-1'>
                                  {liveItem && (
                                    <Badge
                                      variant={statusBadgeVariant(
                                        liveItem.status
                                      )}
                                      className='px-1.5 py-0 text-[10px]'
                                    >
                                      {liveItem.status === 'running'
                                        ? '测速中'
                                        : liveItem.status === 'ok'
                                          ? '完成'
                                          : liveItem.status === 'failed'
                                            ? '失败'
                                            : liveItem.status === 'cancelled'
                                              ? '已取消'
                                              : '排队中'}
                                    </Badge>
                                  )}
                                  {isExpanded ? (
                                    <ChevronUp className='text-muted-foreground size-3.5' />
                                  ) : (
                                    <ChevronDown className='text-muted-foreground size-3.5' />
                                  )}
                                </div>
                              </div>

                              <div className='text-muted-foreground flex flex-wrap items-center gap-x-2.5 gap-y-1 text-[11px]'>
                                {node.protocol && (
                                  <span className='uppercase'>
                                    {node.protocol}
                                  </span>
                                )}
                                {last && (
                                  <>
                                    <span className='text-foreground font-mono font-semibold'>
                                      {last.down_mbps > 0
                                        ? `${last.down_mbps.toFixed(1)} Mbps`
                                        : '-- Mbps'}
                                    </span>
                                    <span
                                      className='font-mono'
                                      title={
                                        last.latency_samples_ms?.length
                                          ? `CF 204 采样: ${last.latency_samples_ms.join(' / ')} ms`
                                          : 'Cloudflare 204 延迟'
                                      }
                                    >
                                      {last.latency_ms >= 0
                                        ? `${last.latency_ms} ms`
                                        : '超时'}
                                    </span>
                                    {last.egress_ip && (
                                      <Badge
                                        variant='secondary'
                                        className='gap-1 px-1.5 py-0 font-mono text-[10px]'
                                      >
                                        <Globe2 className='size-2.5' />
                                        {last.egress_ip}
                                        {last.egress_location
                                          ? ` · ${last.egress_location}`
                                          : ''}
                                      </Badge>
                                    )}
                                  </>
                                )}
                              </div>
                            </button>
                          </div>

                          {/* Expandable Recharts dual-axis historical curve */}
                          {isExpanded && (
                            <div className='mt-3 border-t pt-2.5'>
                              <div className='text-muted-foreground mb-1.5 flex items-center justify-between text-[11px]'>
                                <span>历史下行带宽 & 延迟双轴曲线</span>
                                <span>最近 30 次</span>
                              </div>
                              {historyQuery.isLoading ? (
                                <div className='text-muted-foreground flex h-36 items-center justify-center text-xs'>
                                  <Loader2 className='mr-1.5 size-3.5 animate-spin' />
                                  加载曲线...
                                </div>
                              ) : chartData.length === 0 ? (
                                <div className='text-muted-foreground flex h-24 items-center justify-center text-xs'>
                                  暂无历史测速记录
                                </div>
                              ) : (
                                <div className='h-40 w-full'>
                                  <ResponsiveContainer
                                    width='100%'
                                    height='100%'
                                  >
                                    <LineChart
                                      data={chartData}
                                      margin={{
                                        top: 4,
                                        right: 8,
                                        left: -12,
                                        bottom: 0,
                                      }}
                                    >
                                      <CartesianGrid
                                        strokeDasharray='3 3'
                                        opacity={0.25}
                                      />
                                      <XAxis
                                        dataKey='time'
                                        tick={{ fontSize: 10 }}
                                        minTickGap={24}
                                      />
                                      <YAxis
                                        yAxisId='mbps'
                                        tick={{ fontSize: 10 }}
                                        unit='M'
                                      />
                                      <YAxis
                                        yAxisId='lat'
                                        orientation='right'
                                        tick={{ fontSize: 10 }}
                                        unit='ms'
                                      />
                                      <Tooltip
                                        contentStyle={{
                                          fontSize: 11,
                                          borderRadius: 8,
                                        }}
                                      />
                                      <Line
                                        yAxisId='mbps'
                                        type='monotone'
                                        dataKey='mbps'
                                        name='下行 (Mbps)'
                                        stroke='#d97757'
                                        strokeWidth={2}
                                        dot={{ r: 2 }}
                                        activeDot={{ r: 4 }}
                                      />
                                      <Line
                                        yAxisId='lat'
                                        type='monotone'
                                        dataKey='latency'
                                        name='延迟 (ms)'
                                        stroke='#38bdf8'
                                        strokeWidth={2}
                                        dot={{ r: 2 }}
                                        connectNulls
                                      />
                                    </LineChart>
                                  </ResponsiveContainer>
                                </div>
                              )}
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            </div>
          </ScrollArea>
        </aside>
      )}
    </>
  )
}
