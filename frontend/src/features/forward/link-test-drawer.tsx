import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Activity, Gauge, Play, RefreshCw } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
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
  formatBytes,
  latencyBadgeTone,
  listChainLinkTests,
  probeChain,
  runChainIperf3,
} from './api'
import type { ChainIperf3Report, ChainProbeReport, ChainRecord } from './types'

interface LinkTestDrawerProps {
  chain: ChainRecord | null
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function LinkTestDrawer({ chain, open, onOpenChange }: LinkTestDrawerProps) {
  const queryClient = useQueryClient()
  const [selectedHop, setSelectedHop] = useState('all')
  const [durationSec, setDurationSec] = useState('5')
  const [streams, setStreams] = useState('4')
  const [reverse, setReverse] = useState(false)
  const [probeReport, setProbeReport] = useState<ChainProbeReport | null>(null)
  const [iperfReport, setIperfReport] = useState<ChainIperf3Report | null>(null)

  const { data: history = [], isFetching: historyLoading } = useQuery({
    queryKey: ['forward-link-tests', chain?.id],
    queryFn: () => listChainLinkTests(chain!.id, 30),
    enabled: Boolean(chain?.id && open),
  })

  const probeMutation = useMutation({
    mutationFn: () => probeChain(chain!.id, { samples: 4, timeout_ms: 2000 }),
    onSuccess: (rep) => {
      setProbeReport(rep)
      toast.success(`已完成 ${rep.results.length} 跳延迟探测`)
      void queryClient.invalidateQueries({ queryKey: ['forward-link-tests', chain?.id] })
    },
    onError: handleServerError,
  })

  const iperfMutation = useMutation({
    mutationFn: () =>
      runChainIperf3(chain!.id, {
        hop_id: selectedHop === 'all' ? undefined : selectedHop,
        duration_sec: Math.min(30, Math.max(1, Number(durationSec) || 5)),
        streams: Math.min(16, Math.max(1, Number(streams) || 4)),
        reverse,
      }),
    onSuccess: (rep) => {
      setIperfReport(rep)
      toast.success(`已完成 ${rep.results.length} 跳吞吐测速`)
      void queryClient.invalidateQueries({ queryKey: ['forward-link-tests', chain?.id] })
    },
    onError: handleServerError,
  })

  if (!chain) return null

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className='flex w-full flex-col gap-5 overflow-y-auto sm:max-w-2xl'>
        <SheetHeader>
          <SheetTitle className='flex items-center gap-2'>
            <Gauge className='text-primary size-5' />
            逐跳延迟与 iperf3 链路测速 — {chain.name}
          </SheetTitle>
          <SheetDescription>
            自动编排下游临时服务端（一次性随机 Token）与上游测速客户端，支持 `iperf3` 与内置 `builtin-tcp` 自动降级。
          </SheetDescription>
        </SheetHeader>

        <div className='space-y-4 rounded-lg border p-4'>
          <div className='flex flex-wrap items-center justify-between gap-2'>
            <div className='flex items-center gap-2 text-sm font-medium'>
              <Activity className='text-primary size-4' />
              逐跳延迟探测 (forward.hop_probe)
            </div>
            <Button
              size='sm'
              variant='outline'
              disabled={probeMutation.isPending}
              onClick={() => probeMutation.mutate()}
            >
              <RefreshCw className={`mr-1.5 size-3.5 ${probeMutation.isPending ? 'animate-spin' : ''}`} />
              立即探测
            </Button>
          </div>

          {probeReport && (
            <div className='grid gap-2 sm:grid-cols-2'>
              {probeReport.results.map((r) => (
                <div
                  key={r.hop_id}
                  className='bg-muted/30 flex items-center justify-between rounded-md border px-3 py-2 text-xs'
                >
                  <div>
                    <div className='font-medium'>{r.hop_id}</div>
                    <div className='text-muted-foreground font-mono'>
                      {r.host}:{r.port}
                    </div>
                  </div>
                  <div className='text-right'>
                    <Badge variant='outline' className={latencyBadgeTone(r.p95_ms, r.ok)}>
                      {r.ok ? `p50 ${r.p50_ms.toFixed(1)}ms / p95 ${r.p95_ms.toFixed(1)}ms` : '探测失败'}
                    </Badge>
                    <div className='text-muted-foreground mt-0.5'>
                      抖动 {r.jitter_ms.toFixed(1)}ms · 丢包 {r.loss_pct.toFixed(0)}%
                    </div>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>

        <div className='space-y-4 rounded-lg border p-4'>
          <div className='flex items-center gap-2 text-sm font-medium'>
            <Gauge className='text-primary size-4' />
            链路吞吐测速 (forward.iperf3)
          </div>

          <div className='grid gap-3 sm:grid-cols-4'>
            <div className='space-y-1.5 sm:col-span-2'>
              <Label className='text-xs'>目标跳</Label>
              <Select value={selectedHop} onValueChange={setSelectedHop}>
                <SelectTrigger className='h-8'>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='all'>全部受管跳</SelectItem>
                  {chain.compiled_hops.map((h) => (
                    <SelectItem key={h.hop_id} value={h.hop_id}>
                      #{h.hop_index + 1} {h.hop_id} ({h.target_host}:{h.target_port})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label className='text-xs'>时长 (s)</Label>
              <Input
                className='h-8'
                type='number'
                min={1}
                max={30}
                value={durationSec}
                onChange={(e) => setDurationSec(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label className='text-xs'>并发流</Label>
              <Input
                className='h-8'
                type='number'
                min={1}
                max={16}
                value={streams}
                onChange={(e) => setStreams(e.target.value)}
              />
            </div>
          </div>

          <div className='flex items-center justify-between'>
            <div className='flex items-center gap-2 text-xs'>
              <Switch id='ipf-reverse' checked={reverse} onCheckedChange={setReverse} />
              <Label htmlFor='ipf-reverse'>反向测速（下载方向）</Label>
            </div>
            <Button
              size='sm'
              disabled={iperfMutation.isPending}
              onClick={() => iperfMutation.mutate()}
            >
              <Play className={`mr-1.5 size-3.5 ${iperfMutation.isPending ? 'animate-pulse' : ''}`} />
              {iperfMutation.isPending ? '测速编排中...' : '一键 iperf3 测速'}
            </Button>
          </div>

          {iperfReport && (
            <div className='space-y-2'>
              {iperfReport.results.map((r) => (
                <div
                  key={r.hop_id}
                  className='bg-muted/30 flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-xs'
                >
                  <div>
                    <div className='flex items-center gap-2 font-medium'>
                      {r.hop_id}
                      <Badge variant='secondary'>{r.engine || 'unknown'}</Badge>
                    </div>
                    <div className='text-muted-foreground font-mono'>{r.target_host}</div>
                  </div>
                  {r.ok ? (
                    <div className='text-right font-mono'>
                      <div className='font-semibold text-emerald-600 dark:text-emerald-400'>
                        ↑ {r.mbps_up.toFixed(1)} Mbps / ↓ {r.mbps_down.toFixed(1)} Mbps
                      </div>
                      <div className='text-muted-foreground'>
                        RTT {r.rtt_ms.toFixed(1)}ms · 重传 {r.retransmits} · {formatBytes(r.bytes)}
                      </div>
                    </div>
                  ) : (
                    <span className='text-destructive'>{r.error || '测速失败'}</span>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>

        <div className='space-y-2'>
          <div className='flex items-center justify-between'>
            <h3 className='text-sm font-medium'>历史测速记录</h3>
            {historyLoading && <span className='text-muted-foreground text-xs'>加载中...</span>}
          </div>
          <div className='rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>类型</TableHead>
                  <TableHead>跳 / 目标</TableHead>
                  <TableHead>结果</TableHead>
                  <TableHead className='text-right'>时间</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {history.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={4} className='text-muted-foreground py-6 text-center text-xs'>
                      暂无测速记录
                    </TableCell>
                  </TableRow>
                ) : (
                  history.map((item) => (
                    <TableRow key={item.id}>
                      <TableCell>
                        <Badge variant={item.test_type === 'iperf3' ? 'default' : 'outline'}>
                          {item.test_type}
                        </Badge>
                      </TableCell>
                      <TableCell className='text-xs'>
                        <div className='font-medium'>{item.hop_id || '-'}</div>
                        <div className='text-muted-foreground font-mono'>
                          {item.target_host}:{item.target_port || '-'}
                        </div>
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        {!item.ok ? (
                          <span className='text-destructive'>{item.error_msg || '失败'}</span>
                        ) : item.test_type === 'probe' ? (
                          <span>
                            p50 {item.p50_ms.toFixed(1)}ms · p95 {item.p95_ms.toFixed(1)}ms · 丢包{' '}
                            {item.loss_pct.toFixed(0)}%
                          </span>
                        ) : (
                          <span>
                            ↑{item.mbps_up.toFixed(1)} / ↓{item.mbps_down.toFixed(1)} Mbps ({item.engine})
                          </span>
                        )}
                      </TableCell>
                      <TableCell className='text-muted-foreground text-right text-xs'>
                        {new Date(item.created_at).toLocaleString()}
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </div>
        </div>
      </SheetContent>
    </Sheet>
  )
}
