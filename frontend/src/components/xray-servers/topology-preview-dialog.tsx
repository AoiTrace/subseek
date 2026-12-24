import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ArrowRight, GitBranch, Network, Scale, Server, Shield } from 'lucide-react'
import { listForwardChains } from '@/features/forward/api'
import { maskHostOrIP } from '@/lib/phase3-workflows-api'
import type { InboundRecord, LoadBalancerRecord, ServerRecord } from '@/lib/subseek-types'
import { Badge } from '@/components/ui/badge'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { ScrollArea } from '@/components/ui/scroll-area'

interface TopologyPreviewDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  servers: ServerRecord[]
  inbounds: InboundRecord[]
  loadBalancers: LoadBalancerRecord[]
  hideIP: boolean
}

export function TopologyPreviewDialog({
  open,
  onOpenChange,
  servers,
  inbounds,
  loadBalancers,
  hideIP,
}: TopologyPreviewDialogProps) {
  const { data: chains = [] } = useQuery({
    queryKey: ['forward-chains-topology'],
    queryFn: listForwardChains,
    enabled: open,
  })

  const serverMap = useMemo(() => new Map(servers.map((s) => [s.id, s])), [servers])
  const lbMap = useMemo(() => new Map(loadBalancers.map((lb) => [lb.id, lb])), [loadBalancers])

  const inboundsByServer = useMemo(() => {
    const map = new Map<number, InboundRecord[]>()
    for (const inb of inbounds) {
      const list = map.get(inb.server_id) ?? []
      list.push(inb)
      map.set(inb.server_id, list)
    }
    return map
  }, [inbounds])

  const chainsByInbound = useMemo(() => {
    const map = new Map<number, string[]>()
    for (const ch of chains) {
      if (!ch.enabled) continue
      for (const n of ch.nodes ?? []) {
        if (n.inbound_id) {
          const arr = map.get(n.inbound_id) ?? []
          arr.push(ch.entry_domain ? `${ch.name} (${ch.entry_domain})` : ch.name)
          map.set(n.inbound_id, arr)
        }
      }
    }
    return map
  }, [chains])

  const displayHost = (host: string) => (hideIP ? maskHostOrIP(host) : host)

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[88vh] flex-col sm:max-w-5xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Network className='text-primary size-5' />
            网络拓扑预览
          </DialogTitle>
          <DialogDescription>
            可视化展示转发链入口 → 服务器 → 入站规则 → 落地服务器 / 负载均衡器的实时链路关系。
          </DialogDescription>
        </DialogHeader>

        <div className='grid grid-cols-2 gap-3 text-xs sm:grid-cols-4'>
          <div className='flex items-center gap-2 rounded-lg border px-3 py-2'>
            <Server className='text-primary size-4' />
            <span>服务器：{servers.length} 台</span>
          </div>
          <div className='flex items-center gap-2 rounded-lg border px-3 py-2'>
            <Shield className='text-emerald-500 size-4' />
            <span>入站规则：{inbounds.length} 条</span>
          </div>
          <div className='flex items-center gap-2 rounded-lg border px-3 py-2'>
            <Scale className='text-amber-500 size-4' />
            <span>负载均衡：{loadBalancers.length} 个</span>
          </div>
          <div className='flex items-center gap-2 rounded-lg border px-3 py-2'>
            <GitBranch className='text-sky-500 size-4' />
            <span>转发链：{chains.filter((c) => c.enabled).length} 条启用</span>
          </div>
        </div>

        <ScrollArea className='min-h-[300px] flex-1 rounded-md border p-4'>
          {servers.length === 0 ? (
            <div className='text-muted-foreground py-16 text-center text-sm'>
              暂无服务器数据，无法生成拓扑。
            </div>
          ) : (
            <div className='space-y-4'>
              {servers.map((srv) => {
                const srvInbs = inboundsByServer.get(srv.id) ?? []
                return (
                  <div key={srv.id} className='bg-muted/20 rounded-xl border p-3.5'>
                    <div className='flex flex-wrap items-center justify-between gap-2 border-b pb-2.5'>
                      <div className='flex items-center gap-2'>
                        <span
                          className={`inline-block size-2.5 rounded-full ${
                            srv.status === 'online'
                              ? 'bg-emerald-500'
                              : srv.status === 'error'
                                ? 'bg-red-500'
                                : 'bg-zinc-400'
                          }`}
                        />
                        <span className='font-semibold'>{srv.name}</span>
                        <span className='text-muted-foreground font-mono text-xs'>
                          {displayHost(srv.host)}
                        </span>
                      </div>
                      <div className='flex gap-1.5'>
                        <Badge variant='secondary' className='text-[10px]'>
                          {srv.role}
                        </Badge>
                        <Badge variant='outline' className='text-[10px]'>
                          {srvInbs.length} 入站
                        </Badge>
                      </div>
                    </div>

                    {srvInbs.length === 0 ? (
                      <div className='text-muted-foreground pt-2.5 text-xs'>
                        无受管入站（可作为监控节点、中转入口或精简落地出口）
                      </div>
                    ) : (
                      <div className='mt-3 space-y-2'>
                        {srvInbs.map((inb) => {
                          const landingSrv = inb.landing_server_id
                            ? serverMap.get(inb.landing_server_id)
                            : undefined
                          const landingLb = inb.landing_balancer_id
                            ? lbMap.get(inb.landing_balancer_id)
                            : undefined
                          const fwdLabels = chainsByInbound.get(inb.id) ?? []

                          return (
                            <div
                              key={inb.id}
                              className='bg-background flex flex-wrap items-center gap-2 rounded-lg border px-3 py-2 text-xs'
                            >
                              {fwdLabels.length > 0 && (
                                <>
                                  <Badge variant='outline' className='border-sky-500/40 text-sky-600 dark:text-sky-400'>
                                    <GitBranch className='mr-1 size-3' />
                                    {fwdLabels[0]}
                                  </Badge>
                                  <ArrowRight className='text-muted-foreground size-3.5 shrink-0' />
                                </>
                              )}
                              <div className='flex items-center gap-1.5'>
                                <Badge variant={inb.enabled ? 'default' : 'secondary'} className='font-mono text-[10px]'>
                                  {inb.protocol}:{inb.port}
                                </Badge>
                                <span className='font-mono font-medium'>{inb.tag}</span>
                                <span className='text-muted-foreground'>({inb.transport}/{inb.security})</span>
                              </div>
                              <ArrowRight className='text-muted-foreground size-3.5 shrink-0' />
                              {landingLb ? (
                                <Badge variant='outline' className='border-amber-500/40 text-amber-600 dark:text-amber-400'>
                                  <Scale className='mr-1 size-3' />
                                  LB: {landingLb.name} ({landingLb.strategy})
                                </Badge>
                              ) : landingSrv ? (
                                <Badge variant='outline' className='border-emerald-500/40 text-emerald-600 dark:text-emerald-400'>
                                  <Server className='mr-1 size-3' />
                                  落地: {landingSrv.name} ({displayHost(landingSrv.host)})
                                </Badge>
                              ) : (
                                <Badge variant='secondary' className='text-[10px]'>
                                  本机直出 (direct)
                                </Badge>
                              )}
                            </div>
                          )
                        })}
                      </div>
                    )}
                  </div>
                )
              })}

              {loadBalancers.length > 0 && (
                <div className='rounded-xl border border-dashed p-3.5'>
                  <div className='mb-2 flex items-center gap-2 text-xs font-semibold'>
                    <Scale className='text-amber-500 size-4' />
                    全局负载均衡池
                  </div>
                  <div className='flex flex-wrap gap-2'>
                    {loadBalancers.map((lb) => (
                      <div key={lb.id} className='bg-background flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-xs'>
                        <span className='font-medium'>{lb.name}</span>
                        <Badge variant='secondary' className='text-[10px]'>
                          {lb.strategy}
                        </Badge>
                        <span className='text-muted-foreground font-mono text-[10px]'>
                          [{lb.selector.join(', ')}]
                        </span>
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </div>
          )}
        </ScrollArea>
      </DialogContent>
    </Dialog>
  )
}
