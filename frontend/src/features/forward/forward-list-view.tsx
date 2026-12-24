import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  Activity,
  GitBranch,
  Globe,
  Network,
  Pencil,
  Plus,
  RefreshCw,
  Shield,
  Trash2,
  Zap,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import {
  deleteForwardChain,
  formatBytes,
  formatPortRange,
  getForwardResources,
  listAdminForwardRules,
  listAdminForwardTunnels,
  listForwardChains,
  realIPLabel,
  syncForwardChain,
} from './api'
import { ClassicForwardDialog } from './classic-forward-dialog'
import { ChainDNSDialog } from './dns-dialog'
import { LinkTestDrawer } from './link-test-drawer'
import type { ChainRecord } from './types'

export function ForwardListView() {
  const queryClient = useQueryClient()
  const [classicOpen, setClassicOpen] = useState(false)
  const [dnsChain, setDnsChain] = useState<ChainRecord | null>(null)
  const [testChain, setTestChain] = useState<ChainRecord | null>(null)

  const { data: chains = [] } = useQuery({
    queryKey: ['forward-chains'],
    queryFn: listForwardChains,
  })
  const { data: resources } = useQuery({
    queryKey: ['forward-resources'],
    queryFn: getForwardResources,
  })
  const { data: rules = [] } = useQuery({
    queryKey: ['forward-rules'],
    queryFn: () => listAdminForwardRules(),
  })
  const { data: tunnels = [] } = useQuery({
    queryKey: ['forward-tunnels'],
    queryFn: () => listAdminForwardTunnels(),
  })

  const syncMutation = useMutation({
    mutationFn: syncForwardChain,
    onSuccess: (c) => {
      toast.success(`转发链「${c.name}」已重新编译并下发至关联受控端`)
      void queryClient.invalidateQueries({ queryKey: ['forward-chains'] })
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: deleteForwardChain,
    onSuccess: () => {
      toast.success('转发链已删除并重推清理受控端规则')
      void queryClient.invalidateQueries({ queryKey: ['forward-chains'] })
      void queryClient.invalidateQueries({ queryKey: ['forward-rules'] })
      void queryClient.invalidateQueries({ queryKey: ['forward-tunnels'] })
    },
    onError: handleServerError,
  })

  const classicChains = chains.filter((c) => c.mode === 'classic')
  const totalBytes = rules.reduce((acc, r) => acc + r.traffic_up + r.traffic_down, 0)

  const renderChainTable = (items: ChainRecord[]) => (
    <div className='rounded-md border'>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>名称 / 入口</TableHead>
            <TableHead>模式 / 跳数</TableHead>
            <TableHead>引擎状态</TableHead>
            <TableHead>真实 IP 透传</TableHead>
            <TableHead>状态</TableHead>
            <TableHead className='text-right'>操作</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {items.length === 0 ? (
            <TableRow>
              <TableCell colSpan={6} className='text-muted-foreground py-10 text-center text-sm'>
                暂无转发链，点击右上角「新建经典转发」或「画布编排」开始创建。
              </TableCell>
            </TableRow>
          ) : (
            items.map((c) => {
              const engines = Object.values(c.active_engines ?? {})
              const displayEngine = engines[0] || c.engine_preference
              return (
                <TableRow key={c.id}>
                  <TableCell>
                    <div className='flex items-center gap-2 font-medium'>
                      {c.name}
                      {c.allow_user_self_forward && (
                        <Badge variant='secondary' className='text-[10px]'>
                          自助开放
                        </Badge>
                      )}
                    </div>
                    <div className='text-muted-foreground mt-0.5 flex items-center gap-1.5 font-mono text-xs'>
                      {c.entry_domain ? (
                        <>
                          <Globe className='size-3 text-emerald-500' />
                          {c.entry_domain}
                          {c.dns_last_verified_at ? ' ✓' : ''}
                        </>
                      ) : (
                        <span>未绑定域名</span>
                      )}
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className='flex items-center gap-1.5'>
                      <Badge variant={c.mode === 'canvas' ? 'default' : 'outline'}>
                        {c.mode === 'canvas' ? '画布 DAG' : '经典三段式'}
                      </Badge>
                      <Badge variant='secondary'>{c.compiled_hops.length} 跳</Badge>
                    </div>
                  </TableCell>
                  <TableCell>
                    <Badge variant='outline' className='font-mono text-xs'>
                      {displayEngine}
                    </Badge>
                  </TableCell>
                  <TableCell>
                    <div className='flex flex-wrap gap-1'>
                      <Badge variant={c.real_ip_mode !== 'none' ? 'default' : 'outline'}>
                        {realIPLabel(c.real_ip_mode)}
                      </Badge>
                      {c.uoa_enabled && <Badge variant='secondary'>UDP UOA</Badge>}
                      {c.sticky_ip && <Badge variant='outline'>Sticky IP</Badge>}
                    </div>
                  </TableCell>
                  <TableCell>
                    <Badge
                      variant={
                        c.status === 'synced' || c.status === 'active'
                          ? 'default'
                          : c.status === 'error'
                            ? 'destructive'
                            : 'secondary'
                      }
                    >
                      {c.status}
                    </Badge>
                    {c.last_sync_error && (
                      <div className='text-destructive mt-0.5 max-w-[180px] truncate text-[11px]'>
                        {c.last_sync_error}
                      </div>
                    )}
                  </TableCell>
                  <TableCell className='text-right'>
                    <div className='inline-flex items-center gap-1'>
                      <Button
                        size='icon'
                        variant='ghost'
                        title='入口 DNS 绑定'
                        onClick={() => setDnsChain(c)}
                      >
                        <Globe className='size-4' />
                      </Button>
                      <Button
                        size='icon'
                        variant='ghost'
                        title='逐跳延迟与 iperf3 测速'
                        onClick={() => setTestChain(c)}
                      >
                        <Activity className='size-4' />
                      </Button>
                      <Button
                        size='icon'
                        variant='ghost'
                        title='重新下发同步'
                        disabled={syncMutation.isPending}
                        onClick={() => syncMutation.mutate(c.id)}
                      >
                        <RefreshCw className='size-4' />
                      </Button>
                      <Button size='icon' variant='ghost' title='在画布中编辑' asChild>
                        <Link to='/forward/canvas/new' search={{ chainId: c.id }}>
                          <Pencil className='size-4' />
                        </Link>
                      </Button>
                      <Button
                        size='icon'
                        variant='ghost'
                        title='删除转发链'
                        onClick={() => deleteMutation.mutate(c.id)}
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
  )

  return (
    <div className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
      <div className='flex flex-wrap items-start justify-between gap-4'>
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
            <Network className='text-primary size-6' />
            转发链编排与真实 IP 透传中心
          </h1>
          <p className='text-muted-foreground text-sm'>
            统一管理经典三段式转发、可视化 DAG 拓扑画布、反向隧道（精简落地机）、入口 DNS 绑定与逐跳 iperf3 测速。
          </p>
        </div>
        <div className='flex items-center gap-2'>
          <Button variant='outline' onClick={() => setClassicOpen(true)}>
            <Plus className='mr-1.5 size-4' />
            经典三段式转发
          </Button>
          <Button asChild>
            <Link to='/forward/canvas/new'>
              <GitBranch className='mr-1.5 size-4' />
              新建画布拓扑
            </Link>
          </Button>
        </div>
      </div>

      <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
        <Card>
          <CardHeader className='pb-2'>
            <CardDescription>转发链总数</CardDescription>
            <CardTitle className='text-2xl'>{chains.length}</CardTitle>
          </CardHeader>
          <CardContent className='text-muted-foreground text-xs'>
            画布 {chains.filter((c) => c.mode === 'canvas').length} · 经典 {classicChains.length}
          </CardContent>
        </Card>
        <Card>
          <CardHeader className='pb-2'>
            <CardDescription>下发规则数</CardDescription>
            <CardTitle className='text-2xl'>{rules.length}</CardTitle>
          </CardHeader>
          <CardContent className='text-muted-foreground text-xs'>
            用户自助规则 {rules.filter((r) => Boolean(r.owner_username)).length}
          </CardContent>
        </Card>
        <Card>
          <CardHeader className='pb-2'>
            <CardDescription>反向隧道数</CardDescription>
            <CardTitle className='text-2xl'>{tunnels.length}</CardTitle>
          </CardHeader>
          <CardContent className='text-muted-foreground text-xs'>
            精简落地在线配对 {tunnels.filter((t) => t.status === 'connected' || t.status === 'listening').length}
          </CardContent>
        </Card>
        <Card>
          <CardHeader className='pb-2'>
            <CardDescription>累计转发流量</CardDescription>
            <CardTitle className='text-2xl'>{formatBytes(totalBytes)}</CardTitle>
          </CardHeader>
          <CardContent className='text-muted-foreground flex items-center gap-1 text-xs'>
            <Zap className='size-3 text-amber-500' />
            支持 8 维账本逐跳归因
          </CardContent>
        </Card>
      </div>

      <Tabs defaultValue='chains'>
        <TabsList>
          <TabsTrigger value='chains'>全部转发链</TabsTrigger>
          <TabsTrigger value='classic'>经典三段式转发</TabsTrigger>
          <TabsTrigger value='rules'>落地规则 ({rules.length})</TabsTrigger>
          <TabsTrigger value='tunnels'>反向隧道 ({tunnels.length})</TabsTrigger>
        </TabsList>

        <TabsContent value='chains' className='mt-4'>
          {renderChainTable(chains)}
        </TabsContent>

        <TabsContent value='classic' className='mt-4 space-y-3'>
          <div className='bg-muted/40 flex items-center justify-between rounded-md border px-4 py-3 text-sm'>
            <span className='flex items-center gap-2'>
              <Shield className='text-primary size-4' />
              经典三段式向导自动编译入口 → 多跳中转 → 落地（兼容精简落地反向隧道）。
            </span>
            <Button size='sm' onClick={() => setClassicOpen(true)}>
              <Plus className='mr-1 size-3.5' />
              快速创建
            </Button>
          </div>
          {renderChainTable(classicChains)}
        </TabsContent>

        <TabsContent value='rules' className='mt-4'>
          <div className='rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>服务器 / 跳</TableHead>
                  <TableHead>监听 → 目标</TableHead>
                  <TableHead>协议 / 透传</TableHead>
                  <TableHead>归属</TableHead>
                  <TableHead>流量</TableHead>
                  <TableHead>状态</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rules.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={6} className='text-muted-foreground py-8 text-center text-sm'>
                      暂无落地转发规则
                    </TableCell>
                  </TableRow>
                ) : (
                  rules.map((r) => (
                    <TableRow key={r.id}>
                      <TableCell className='text-xs'>
                        <div className='font-medium'>{r.server_name || `#${r.server_id}`}</div>
                        <div className='text-muted-foreground'>
                          {r.chain_name || r.chain_id} · Hop {r.hop_index}
                        </div>
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        :{formatPortRange(r.listen_port, r.port_end)} → {r.target_host}:
                        {formatPortRange(r.target_port, r.target_port_end)}
                      </TableCell>
                      <TableCell>
                        <div className='flex flex-wrap gap-1'>
                          <Badge variant='outline'>{r.protocol.toUpperCase()}</Badge>
                          {r.real_ip_mode !== 'none' && (
                            <Badge variant='secondary'>{realIPLabel(r.real_ip_mode)}</Badge>
                          )}
                          {r.accept_proxy_protocol && <Badge variant='outline'>Accept PP</Badge>}
                          {r.uoa_enabled && <Badge variant='secondary'>UOA</Badge>}
                        </div>
                      </TableCell>
                      <TableCell className='text-xs'>
                        {r.owner_username ? (
                          <Badge variant='outline'>
                            {r.owner_username} (#{r.user_package_id})
                          </Badge>
                        ) : (
                          <span className='text-muted-foreground'>管理员</span>
                        )}
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        {formatBytes(r.traffic_up + r.traffic_down)}
                        <div className='text-muted-foreground'>计费 {formatBytes(r.billed_bytes)}</div>
                      </TableCell>
                      <TableCell>
                        <Badge variant={r.enabled ? 'default' : 'destructive'}>
                          {r.enabled ? '启用' : r.status_reason || '停用'}
                        </Badge>
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </div>
        </TabsContent>

        <TabsContent value='tunnels' className='mt-4'>
          <div className='rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>隧道 ID / 名称</TableHead>
                  <TableHead>入口 → 精简落地</TableHead>
                  <TableHead>监听端口</TableHead>
                  <TableHead>Token 前缀</TableHead>
                  <TableHead>状态</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {tunnels.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={5} className='text-muted-foreground py-8 text-center text-sm'>
                      暂无反向隧道配对
                    </TableCell>
                  </TableRow>
                ) : (
                  tunnels.map((t) => (
                    <TableRow key={t.id}>
                      <TableCell className='text-xs'>
                        <div className='font-medium'>{t.name}</div>
                        <div className='text-muted-foreground font-mono'>{t.id}</div>
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        #{t.entry_server_id} ({t.entry_host}) ← #{t.landing_server_id}
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        {t.listen_addr}:{t.listen_port}
                      </TableCell>
                      <TableCell className='font-mono text-xs'>{t.token_prefix}…</TableCell>
                      <TableCell>
                        <Badge variant={t.status === 'error' ? 'destructive' : 'outline'}>
                          {t.status}
                        </Badge>
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </div>
        </TabsContent>
      </Tabs>

      <ClassicForwardDialog
        open={classicOpen}
        onOpenChange={setClassicOpen}
        resources={resources}
      />
      <ChainDNSDialog
        chain={dnsChain}
        open={Boolean(dnsChain)}
        onOpenChange={(open) => !open && setDnsChain(null)}
      />
      <LinkTestDrawer
        chain={testChain}
        open={Boolean(testChain)}
        onOpenChange={(open) => !open && setTestChain(null)}
      />
    </div>
  )
}
