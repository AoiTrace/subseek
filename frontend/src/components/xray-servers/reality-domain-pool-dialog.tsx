import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckCircle2, Globe, Plus, Radar, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  createRealityDomain,
  deleteRealityDomain,
  listRealityDomains,
  probeRealityDomains,
} from '@/lib/subseek-api'
import type { RealityProbeResult, ServerRecord } from '@/lib/subseek-types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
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

interface RealityDomainPoolDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  servers: ServerRecord[]
  onSelectDomain?: (domain: string) => void
}

export function RealityDomainPoolDialog({
  open,
  onOpenChange,
  servers,
  onSelectDomain,
}: RealityDomainPoolDialogProps) {
  const queryClient = useQueryClient()
  const [newDomain, setNewDomain] = useState('')
  const [newRegion, setNewRegion] = useState('global')
  const [newCategory, setNewCategory] = useState('cdn')
  const [probeServerId, setProbeServerId] = useState<string>('master')
  const [probeResults, setProbeResults] = useState<
    Record<string, RealityProbeResult>
  >({})

  const { data: domains = [], isLoading } = useQuery({
    queryKey: ['reality-domains'],
    queryFn: listRealityDomains,
    enabled: open,
  })

  const createMutation = useMutation({
    mutationFn: () =>
      createRealityDomain({
        domain: newDomain.trim(),
        region_hint: newRegion.trim() || 'global',
        category: newCategory.trim() || 'general',
        enabled: true,
      }),
    onSuccess: () => {
      setNewDomain('')
      toast.success('已添加到共享 REALITY 优选域名池')
      void queryClient.invalidateQueries({ queryKey: ['reality-domains'] })
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => deleteRealityDomain(id),
    onSuccess: () => {
      toast.success('已删除域名')
      void queryClient.invalidateQueries({ queryKey: ['reality-domains'] })
    },
    onError: handleServerError,
  })

  const probeMutation = useMutation({
    mutationFn: () =>
      probeRealityDomains({
        server_id: probeServerId === 'master' ? null : Number(probeServerId),
        concurrency: 16,
        timeout_ms: 5000,
      }),
    onSuccess: (results) => {
      const map: Record<string, RealityProbeResult> = {}
      for (const r of results) {
        map[r.domain.toLowerCase()] = r
      }
      setProbeResults(map)
      toast.success(`已完成 16 并发延迟探测（共 ${results.length} 个域名）`)
      void queryClient.invalidateQueries({ queryKey: ['reality-domains'] })
    },
    onError: handleServerError,
  })

  const sortedDomains = useMemo(() => {
    return [...domains].sort((a, b) => {
      const ra = probeResults[a.domain.toLowerCase()]
      const rb = probeResults[b.domain.toLowerCase()]
      const la = ra?.error ? 99999 : (ra?.latency_ms ?? (a.last_latency_ms > 0 ? a.last_latency_ms : 99998))
      const lb = rb?.error ? 99999 : (rb?.latency_ms ?? (b.last_latency_ms > 0 ? b.last_latency_ms : 99998))
      return la - lb
    })
  }, [domains, probeResults])

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[88vh] flex-col sm:max-w-4xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Globe className='text-primary size-5' />
            共享 REALITY 优选域名池（16 并发批量探测）
          </DialogTitle>
          <DialogDescription>
            管理跨服务器共享的 TLS 1.3 / H2 目标域名，按延迟排序后一键填入向导 SNI。
          </DialogDescription>
        </DialogHeader>

        <div className='flex flex-wrap items-center gap-2'>
          <Input
            placeholder='例如: www.cloudflare.com'
            value={newDomain}
            onChange={(e) => setNewDomain(e.target.value)}
            className='max-w-xs'
          />
          <Input
            placeholder='地区标签 (global/jp/us)'
            value={newRegion}
            onChange={(e) => setNewRegion(e.target.value)}
            className='w-36'
          />
          <Input
            placeholder='分类 (cdn/cloud)'
            value={newCategory}
            onChange={(e) => setNewCategory(e.target.value)}
            className='w-32'
          />
          <Button
            size='sm'
            disabled={!newDomain.trim() || createMutation.isPending}
            onClick={() => createMutation.mutate()}
          >
            <Plus className='mr-1 size-4' />
            添加
          </Button>
          <div className='ml-auto flex items-center gap-2'>
            <Select value={probeServerId} onValueChange={setProbeServerId}>
              <SelectTrigger className='w-44'>
                <SelectValue placeholder='选择探测节点' />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='master'>主控本地探测</SelectItem>
                {servers.map((srv) => (
                  <SelectItem key={srv.id} value={String(srv.id)}>
                    节点: {srv.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Button
              size='sm'
              variant='secondary'
              disabled={probeMutation.isPending || domains.length === 0}
              onClick={() => probeMutation.mutate()}
            >
              <Radar className='mr-1 size-4' />
              {probeMutation.isPending ? '探测中...' : '16 并发探测'}
            </Button>
          </div>
        </div>

        <div className='min-h-[260px] flex-1 overflow-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>域名</TableHead>
                <TableHead>地区 / 分类</TableHead>
                <TableHead>延迟</TableHead>
                <TableHead>TLS / ALPN</TableHead>
                <TableHead className='text-right'>操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {isLoading ? (
                <TableRow>
                  <TableCell colSpan={5} className='text-muted-foreground py-8 text-center'>
                    加载域名池中...
                  </TableCell>
                </TableRow>
              ) : sortedDomains.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={5} className='text-muted-foreground py-8 text-center'>
                    暂无域名，请在上方添加优选目标域名。
                  </TableCell>
                </TableRow>
              ) : (
                sortedDomains.map((d) => {
                  const res = probeResults[d.domain.toLowerCase()]
                  const latency = res?.latency_ms ?? d.last_latency_ms
                  const tlsOk = res ? res.tls13 && !res.error : d.last_tls_ok
                  return (
                    <TableRow key={d.id}>
                      <TableCell className='font-mono text-sm'>{d.domain}</TableCell>
                      <TableCell>
                        <div className='flex gap-1'>
                          <Badge variant='outline'>{d.region_hint || 'global'}</Badge>
                          <Badge variant='secondary'>{d.category || 'general'}</Badge>
                        </div>
                      </TableCell>
                      <TableCell>
                        {res?.error ? (
                          <Badge variant='destructive'>失败</Badge>
                        ) : latency > 0 ? (
                          <Badge
                            variant={latency < 80 ? 'default' : latency < 200 ? 'secondary' : 'outline'}
                          >
                            {latency} ms
                          </Badge>
                        ) : (
                          <span className='text-muted-foreground text-xs'>未探测</span>
                        )}
                      </TableCell>
                      <TableCell className='text-xs'>
                        <div className='flex flex-wrap items-center gap-1'>
                          <Badge variant={tlsOk ? 'default' : 'outline'}>
                            {tlsOk ? 'TLS1.3 OK' : '未知/异常'}
                          </Badge>
                          {res?.h2 && <Badge variant='secondary'>H2</Badge>}
                          {res?.alpn && <span className='text-muted-foreground'>{res.alpn}</span>}
                          {res?.error && (
                            <span className='text-destructive max-w-[180px] truncate'>
                              {res.error}
                            </span>
                          )}
                        </div>
                      </TableCell>
                      <TableCell className='text-right'>
                        <div className='flex justify-end gap-1'>
                          {onSelectDomain && (
                            <Button
                              size='sm'
                              variant='outline'
                              onClick={() => {
                                onSelectDomain(d.domain)
                                onOpenChange(false)
                              }}
                            >
                              <CheckCircle2 className='mr-1 size-3.5' />
                              选用
                            </Button>
                          )}
                          <Button
                            size='icon'
                            variant='ghost'
                            disabled={deleteMutation.isPending}
                            onClick={() => deleteMutation.mutate(d.id)}
                          >
                            <Trash2 className='text-destructive size-4' />
                          </Button>
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })
              )}
            </TableBody>
          </Table>
        </div>
      </DialogContent>
    </Dialog>
  )
}
