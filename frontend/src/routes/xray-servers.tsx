import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import {
  ArrowLeftRight,
  Cpu,
  Globe,
  HardDrive,
  KeyRound,
  Network,
  Pencil,
  Plus,
  RefreshCw,
  Server,
  Sparkles,
  Terminal,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { profileQueryFn } from '@/lib/profile'
import {
  createLoadBalancer,
  createServerGroup,
  deleteInbound,
  deleteLoadBalancer,
  deleteServer,
  deleteServerGroup,
  formatBytes,
  getServerLive,
  listInbounds,
  listLoadBalancers,
  listServerGroups,
  listServers,
  previewServerRouting,
  rotateServerToken,
  switchServerXrayMode,
} from '@/lib/subseek-api'
import type {
  HeartbeatPayload,
  InboundRecord,
  LoadBalancerRecord,
  ServerRecord,
  ServerSnapshot,
} from '@/lib/subseek-types'
import { useAuthStore } from '@/stores/auth-store'
import { InboundWizardDialog } from '@/components/xray-servers/inbound-wizard-dialog'
import { OpsTerminalDialog } from '@/components/xray-servers/ops-terminal-dialog'
import { RealityDomainPoolDialog } from '@/components/xray-servers/reality-domain-pool-dialog'
import {
  InstallScriptDialog,
  ServerFormDialog,
} from '@/components/xray-servers/server-form-dialog'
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
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Progress } from '@/components/ui/progress'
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
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'

export const Route = createFileRoute('/xray-servers')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: XrayServersPage,
})

const ROLE_LABELS: Record<ServerRecord['role'], string> = {
  full: '完整',
  monitor_only: '仅监控',
  lite_landing: '精简落地',
}

function parseMetrics(raw: string): HeartbeatPayload | null {
  if (!raw) return null
  try {
    return JSON.parse(raw) as HeartbeatPayload
  } catch {
    return null
  }
}

function XrayServersPage() {
  const queryClient = useQueryClient()
  const { auth } = useAuthStore()

  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
  })
  const isAdmin = Boolean(profile?.is_admin)

  const [serverDialogOpen, setServerDialogOpen] = useState(false)
  const [editingServer, setEditingServer] = useState<ServerRecord | null>(null)
  const [installModal, setInstallModal] = useState<{
    open: boolean
    title: string
    agentToken: string
    hmacSecret: string
    installScript: string
  }>({ open: false, title: '', agentToken: '', hmacSecret: '', installScript: '' })

  const [opsServer, setOpsServer] = useState<ServerRecord | null>(null)
  const [poolOpen, setPoolOpen] = useState(false)

  const [wizardOpen, setWizardOpen] = useState(false)
  const [wizardServerId, setWizardServerId] = useState<number | null>(null)
  const [editingInbound, setEditingInbound] = useState<InboundRecord | null>(null)
  const [selectedInboundServer, setSelectedInboundServer] = useState<string>('all')

  const [routingPreviewOpen, setRoutingPreviewOpen] = useState(false)
  const [routingPreviewJson, setRoutingPreviewJson] = useState('')
  const [routingPreviewTitle, setRoutingPreviewTitle] = useState('')

  const [liveSnapshot, setLiveSnapshot] = useState<ServerSnapshot | null>(null)
  const [liveModalOpen, setLiveModalOpen] = useState(false)

  // Group form state
  const [groupName, setGroupName] = useState('')
  const [groupDesc, setGroupDesc] = useState('')

  // LoadBalancer form state
  const [lbTag, setLbTag] = useState('')
  const [lbName, setLbName] = useState('')
  const [lbStrategy, setLbStrategy] = useState<LoadBalancerRecord['strategy']>('leastPing')
  const [lbSelector, setLbSelector] = useState('')

  const { data: servers = [], refetch: refetchServers } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: isAdmin,
    refetchInterval: 30_000,
  })

  const { data: groups = [] } = useQuery({
    queryKey: ['server-groups'],
    queryFn: listServerGroups,
    enabled: isAdmin,
  })

  const { data: loadBalancers = [] } = useQuery({
    queryKey: ['xray-load-balancers'],
    queryFn: listLoadBalancers,
    enabled: isAdmin,
  })

  const { data: inbounds = [] } = useQuery({
    queryKey: ['xray-inbounds', selectedInboundServer],
    queryFn: () =>
      listInbounds(
        selectedInboundServer === 'all' ? undefined : Number(selectedInboundServer)
      ),
    enabled: isAdmin,
  })

  const groupMap = useMemo(
    () => new Map(groups.map((g) => [g.id, g.name])),
    [groups]
  )
  const serverMap = useMemo(
    () => new Map(servers.map((s) => [s.id, s.name])),
    [servers]
  )

  const deleteServerMutation = useMutation({
    mutationFn: deleteServer,
    onSuccess: () => {
      toast.success('服务器已删除')
      void queryClient.invalidateQueries({ queryKey: ['servers'] })
    },
    onError: handleServerError,
  })

  const rotateTokenMutation = useMutation({
    mutationFn: rotateServerToken,
    onSuccess: (res) => {
      setInstallModal({
        open: true,
        title: '已轮换 Agent 凭据与安装脚本',
        agentToken: res.agent_token,
        hmacSecret: res.hmac_secret,
        installScript: res.install_script,
      })
      void queryClient.invalidateQueries({ queryKey: ['servers'] })
    },
    onError: handleServerError,
  })

  const switchModeMutation = useMutation({
    mutationFn: (srv: ServerRecord) => {
      const target_mode = srv.xray_mode === 'embedded' ? 'external' : 'embedded'
      return switchServerXrayMode(srv.id, {
        target_mode,
        merge_confdir: true,
        ensure_geodata: true,
      })
    },
    onSuccess: () => {
      toast.success('已下发 Xray 内核模式在线热切换指令')
      void queryClient.invalidateQueries({ queryKey: ['servers'] })
    },
    onError: handleServerError,
  })

  const deleteInboundMutation = useMutation({
    mutationFn: deleteInbound,
    onSuccess: () => {
      toast.success('入站已删除')
      void queryClient.invalidateQueries({ queryKey: ['xray-inbounds'] })
    },
    onError: handleServerError,
  })

  const createGroupMutation = useMutation({
    mutationFn: () =>
      createServerGroup({ name: groupName.trim(), description: groupDesc.trim(), sort_order: 0 }),
    onSuccess: () => {
      setGroupName('')
      setGroupDesc('')
      toast.success('分组已创建')
      void queryClient.invalidateQueries({ queryKey: ['server-groups'] })
    },
    onError: handleServerError,
  })

  const deleteGroupMutation = useMutation({
    mutationFn: deleteServerGroup,
    onSuccess: () => {
      toast.success('分组已删除')
      void queryClient.invalidateQueries({ queryKey: ['server-groups'] })
    },
    onError: handleServerError,
  })

  const createLbMutation = useMutation({
    mutationFn: () =>
      createLoadBalancer({
        tag: lbTag.trim(),
        name: lbName.trim(),
        strategy: lbStrategy,
        selector: lbSelector
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean),
        fallback_tag: 'direct',
        probe_url: 'https://www.gstatic.com/generate_204',
        probe_interval: '60s',
        enabled: true,
      }),
    onSuccess: () => {
      setLbTag('')
      setLbName('')
      setLbSelector('')
      toast.success('负载均衡器已创建')
      void queryClient.invalidateQueries({ queryKey: ['xray-load-balancers'] })
    },
    onError: handleServerError,
  })

  const deleteLbMutation = useMutation({
    mutationFn: deleteLoadBalancer,
    onSuccess: () => {
      toast.success('负载均衡器已删除')
      void queryClient.invalidateQueries({ queryKey: ['xray-load-balancers'] })
    },
    onError: handleServerError,
  })

  const handleOpenLive = async (srv: ServerRecord) => {
    try {
      const snap = await getServerLive(srv.id)
      setLiveSnapshot(snap)
      setLiveModalOpen(true)
    } catch (err) {
      handleServerError(err)
    }
  }

  const handlePreviewRouting = async (srv: ServerRecord) => {
    try {
      const compiled = await previewServerRouting(srv.id)
      setRoutingPreviewTitle(`${srv.name} — 落地路由编译预览`)
      setRoutingPreviewJson(JSON.stringify(compiled, null, 2))
      setRoutingPreviewOpen(true)
    } catch (err) {
      handleServerError(err)
    }
  }

  if (profile && !isAdmin) {
    return (
      <main className='mx-auto w-full max-w-5xl px-4 pt-24 pb-12 sm:px-6'>
        <Card>
          <CardHeader>
            <CardTitle>权限不足</CardTitle>
            <CardDescription>仅管理员可管理远程服务器与入站编排。</CardDescription>
          </CardHeader>
        </Card>
      </main>
    )
  }

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <div>
            <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
              <Server className='text-primary size-6' />
              远程服务器与入站编排中心
            </h1>
            <p className='text-muted-foreground text-sm'>
              管理多角色远程节点、WS/HTTP/Pull 通信、Xray 热切换、SSE 流式运维终端及三步可视化入站向导。
            </p>
          </div>
          <div className='flex flex-wrap gap-2'>
            <Button variant='outline' onClick={() => setPoolOpen(true)}>
              <Globe className='mr-1.5 size-4' />
              REALITY 域名池
            </Button>
            <Button
              variant='outline'
              onClick={() => {
                setEditingInbound(null)
                setWizardServerId(servers[0]?.id ?? null)
                setWizardOpen(true)
              }}
            >
              <Sparkles className='mr-1.5 size-4' />
              三步入站向导
            </Button>
            <Button
              onClick={() => {
                setEditingServer(null)
                setServerDialogOpen(true)
              }}
            >
              <Plus className='mr-1.5 size-4' />
              新增服务器
            </Button>
          </div>
        </div>

        <Tabs defaultValue='servers' className='space-y-4'>
          <TabsList>
            <TabsTrigger value='servers'>服务器列表 ({servers.length})</TabsTrigger>
            <TabsTrigger value='inbounds'>入站规则 ({inbounds.length})</TabsTrigger>
            <TabsTrigger value='groups'>分组管理 ({groups.length})</TabsTrigger>
            <TabsTrigger value='balancers'>负载均衡器 ({loadBalancers.length})</TabsTrigger>
          </TabsList>

          {/* Servers Tab */}
          <TabsContent value='servers' className='space-y-4'>
            <div className='flex justify-end'>
              <Button size='sm' variant='ghost' onClick={() => void refetchServers()}>
                <RefreshCw className='mr-1.5 size-3.5' />
                刷新状态
              </Button>
            </div>
            {servers.length === 0 ? (
              <Card>
                <CardContent className='text-muted-foreground py-12 text-center text-sm'>
                  暂未添加远程服务器，点击右上角“新增服务器”开始接入 Agent。
                </CardContent>
              </Card>
            ) : (
              <div className='grid gap-4 md:grid-cols-2'>
                {servers.map((srv) => {
                  const metrics = parseMetrics(srv.metrics_json)
                  const unit: 1000 | 1024 = srv.traffic_unit === 1000 ? 1000 : 1024
                  const usedBytes =
                    srv.traffic_direction === 'tx'
                      ? srv.traffic_used_up
                      : srv.traffic_direction === 'rx'
                        ? srv.traffic_used_down
                        : srv.traffic_direction === 'max'
                          ? Math.max(srv.traffic_used_up, srv.traffic_used_down)
                          : srv.traffic_used_up + srv.traffic_used_down
                  const pct =
                    srv.traffic_limit_bytes > 0
                      ? Math.min(100, (usedBytes / srv.traffic_limit_bytes) * 100)
                      : 0
                  const memPct =
                    metrics && metrics.mem_total > 0
                      ? (metrics.mem_used / metrics.mem_total) * 100
                      : 0
                  const diskPct =
                    metrics && metrics.disk_total > 0
                      ? (metrics.disk_used / metrics.disk_total) * 100
                      : 0

                  return (
                    <Card key={srv.id}>
                      <CardHeader className='pb-3'>
                        <div className='flex flex-wrap items-start justify-between gap-2'>
                          <div>
                            <CardTitle className='flex items-center gap-2 text-base'>
                              <span
                                className={`inline-block size-2.5 rounded-full ${
                                  srv.status === 'online'
                                    ? 'bg-emerald-500'
                                    : srv.status === 'error'
                                      ? 'bg-red-500'
                                      : 'bg-zinc-400'
                                }`}
                              />
                              {srv.name}
                              {srv.group_id && (
                                <Badge variant='outline' className='text-[10px]'>
                                  {groupMap.get(srv.group_id) ?? `组#${srv.group_id}`}
                                </Badge>
                              )}
                            </CardTitle>
                            <CardDescription className='mt-1 font-mono text-xs'>
                              {srv.host}
                              {srv.agent_domain ? ` · ${srv.agent_domain}` : ''}
                              {srv.backup_master_urls?.length
                                ? ` · 备用主控×${srv.backup_master_urls.length}`
                                : ''}
                            </CardDescription>
                          </div>
                          <div className='flex flex-wrap gap-1'>
                            <Badge variant='secondary'>{ROLE_LABELS[srv.role]}</Badge>
                            <Badge variant='outline' className='uppercase'>
                              {srv.comm_mode}
                            </Badge>
                            <Badge
                              variant={srv.xray_mode === 'embedded' ? 'default' : 'outline'}
                            >
                              {srv.xray_mode}
                            </Badge>
                          </div>
                        </div>
                      </CardHeader>
                      <CardContent className='space-y-3'>
                        {/* Real-time metrics */}
                        <div className='grid grid-cols-3 gap-2 rounded-md border p-2 text-xs'>
                          <div className='flex items-center gap-1.5'>
                            <Cpu className='text-primary size-3.5' />
                            <span>CPU {metrics ? `${metrics.cpu_pct.toFixed(1)}%` : '—'}</span>
                          </div>
                          <div className='flex items-center gap-1.5'>
                            <HardDrive className='text-primary size-3.5' />
                            <span>内存 {metrics ? `${memPct.toFixed(0)}%` : '—'}</span>
                          </div>
                          <div className='flex items-center gap-1.5'>
                            <Network className='text-primary size-3.5' />
                            <span>磁盘 {metrics ? `${diskPct.toFixed(0)}%` : '—'}</span>
                          </div>
                          <div className='text-muted-foreground col-span-3 flex flex-wrap justify-between gap-2 font-mono text-[11px]'>
                            <span>
                              NIC Rx/Tx:{' '}
                              {metrics
                                ? `${formatBytes(metrics.nic_rx_bytes)} / ${formatBytes(metrics.nic_tx_bytes)}`
                                : '—'}
                            </span>
                            <span>
                              在线: {metrics?.online_users ?? 0} 人 / {metrics?.active_conns ?? 0} 连接
                            </span>
                          </div>
                        </div>

                        {/* Quota bar */}
                        <div className='space-y-1'>
                          <div className='flex justify-between text-xs'>
                            <span>
                              配额 ({srv.traffic_source} · {unit}进制 · {srv.traffic_direction} ·{' '}
                              {srv.reset_cycle === 'monthly' ? `每月${srv.reset_day}日重置` : '不重置'})
                            </span>
                            <span className='font-mono'>
                              {formatBytes(usedBytes, unit)} /{' '}
                              {srv.traffic_limit_bytes > 0
                                ? formatBytes(srv.traffic_limit_bytes, unit)
                                : '无限'}
                            </span>
                          </div>
                          <Progress value={pct} max={100} />
                        </div>

                        {/* Action bar */}
                        <div className='flex flex-wrap gap-1.5 pt-1'>
                          <Button
                            size='sm'
                            variant='outline'
                            onClick={() => switchModeMutation.mutate(srv)}
                          >
                            <ArrowLeftRight className='mr-1 size-3.5' />
                            切至 {srv.xray_mode === 'embedded' ? 'external' : 'embedded'}
                          </Button>
                          <Button
                            size='sm'
                            variant='outline'
                            onClick={() => setOpsServer(srv)}
                          >
                            <Terminal className='mr-1 size-3.5' />
                            运维终端
                          </Button>
                          <Button
                            size='sm'
                            variant='outline'
                            onClick={() => {
                              setEditingInbound(null)
                              setWizardServerId(srv.id)
                              setWizardOpen(true)
                            }}
                          >
                            <Sparkles className='mr-1 size-3.5' />
                            加节点
                          </Button>
                          <Button
                            size='sm'
                            variant='ghost'
                            onClick={() => void handleOpenLive(srv)}
                          >
                            在线快照
                          </Button>
                          <Button
                            size='sm'
                            variant='ghost'
                            onClick={() => void handlePreviewRouting(srv)}
                          >
                            路由预览
                          </Button>
                          <Button
                            size='sm'
                            variant='ghost'
                            onClick={() => rotateTokenMutation.mutate(srv.id)}
                          >
                            <KeyRound className='mr-1 size-3.5' />
                            重签脚本
                          </Button>
                          <Button
                            size='sm'
                            variant='ghost'
                            onClick={() => {
                              setEditingServer(srv)
                              setServerDialogOpen(true)
                            }}
                          >
                            <Pencil className='size-3.5' />
                          </Button>
                          <Button
                            size='sm'
                            variant='ghost'
                            onClick={() => deleteServerMutation.mutate(srv.id)}
                          >
                            <Trash2 className='text-destructive size-3.5' />
                          </Button>
                        </div>
                      </CardContent>
                    </Card>
                  )
                })}
              </div>
            )}
          </TabsContent>

          {/* Inbounds Tab */}
          <TabsContent value='inbounds' className='space-y-4'>
            <div className='flex flex-wrap items-center justify-between gap-2'>
              <Select value={selectedInboundServer} onValueChange={setSelectedInboundServer}>
                <SelectTrigger className='w-56'>
                  <SelectValue placeholder='筛选服务器' />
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
              <Button
                size='sm'
                onClick={() => {
                  setEditingInbound(null)
                  setWizardServerId(
                    selectedInboundServer === 'all'
                      ? servers[0]?.id ?? null
                      : Number(selectedInboundServer)
                  )
                  setWizardOpen(true)
                }}
              >
                <Plus className='mr-1 size-4' />
                新建入站
              </Button>
            </div>

            <Card>
              <CardContent className='p-0'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>服务器</TableHead>
                      <TableHead>Tag / 备注</TableHead>
                      <TableHead>协议栈</TableHead>
                      <TableHead>端口</TableHead>
                      <TableHead>倍率 / 限速</TableHead>
                      <TableHead>来源 / 状态</TableHead>
                      <TableHead className='text-right'>操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {inbounds.length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={7} className='text-muted-foreground py-8 text-center'>
                          暂无入站规则，请使用“三步入站向导”创建或前往“迁移向导”认领现有入站。
                        </TableCell>
                      </TableRow>
                    ) : (
                      inbounds.map((inb) => (
                        <TableRow key={inb.id}>
                          <TableCell>{serverMap.get(inb.server_id) ?? `#${inb.server_id}`}</TableCell>
                          <TableCell>
                            <div className='font-mono text-xs font-medium'>{inb.tag}</div>
                            <div className='text-muted-foreground text-xs'>{inb.remark || '—'}</div>
                          </TableCell>
                          <TableCell>
                            <Badge variant='outline' className='font-mono text-xs'>
                              {inb.protocol} / {inb.transport} / {inb.security}
                            </Badge>
                            {inb.self_steal_domain && (
                              <div className='text-muted-foreground mt-0.5 text-[11px]'>
                                自偷: {inb.self_steal_domain}
                              </div>
                            )}
                          </TableCell>
                          <TableCell className='font-mono text-xs'>
                            {inb.port}
                            {inb.port_range ? ` (${inb.port_range})` : ''}
                          </TableCell>
                          <TableCell className='text-xs'>
                            ×{inb.traffic_multiplier || 1} /{' '}
                            {inb.rate_limit_mbps > 0 ? `${inb.rate_limit_mbps} Mbps` : '不限'}
                          </TableCell>
                          <TableCell>
                            <div className='flex gap-1'>
                              <Badge variant={inb.enabled ? 'default' : 'secondary'}>
                                {inb.enabled ? '启用' : '停用'}
                              </Badge>
                              {inb.is_claimed && <Badge variant='outline'>已认领</Badge>}
                            </div>
                          </TableCell>
                          <TableCell className='text-right'>
                            <div className='flex justify-end gap-1'>
                              <Button
                                size='icon'
                                variant='ghost'
                                onClick={() => {
                                  setEditingInbound(inb)
                                  setWizardServerId(inb.server_id)
                                  setWizardOpen(true)
                                }}
                              >
                                <Pencil className='size-4' />
                              </Button>
                              <Button
                                size='icon'
                                variant='ghost'
                                onClick={() => deleteInboundMutation.mutate(inb.id)}
                              >
                                <Trash2 className='text-destructive size-4' />
                              </Button>
                            </div>
                          </TableCell>
                        </TableRow>
                      ))
                    )}
                  </TableBody>
                </Table>
              </CardContent>
            </Card>
          </TabsContent>

          {/* Groups Tab */}
          <TabsContent value='groups' className='space-y-4'>
            <Card>
              <CardHeader>
                <CardTitle className='text-base'>新增服务器分组</CardTitle>
              </CardHeader>
              <CardContent className='flex flex-wrap gap-2'>
                <Input
                  placeholder='分组名 (例如: 亚太中转)'
                  value={groupName}
                  onChange={(e) => setGroupName(e.target.value)}
                  className='max-w-xs'
                />
                <Input
                  placeholder='描述说明'
                  value={groupDesc}
                  onChange={(e) => setGroupDesc(e.target.value)}
                  className='max-w-sm'
                />
                <Button
                  disabled={!groupName.trim() || createGroupMutation.isPending}
                  onClick={() => createGroupMutation.mutate()}
                >
                  <Plus className='mr-1 size-4' />
                  创建分组
                </Button>
              </CardContent>
            </Card>
            <Card>
              <CardContent className='p-0'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>ID</TableHead>
                      <TableHead>名称</TableHead>
                      <TableHead>说明</TableHead>
                      <TableHead className='text-right'>操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {groups.length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={4} className='text-muted-foreground py-6 text-center'>
                          暂无分组
                        </TableCell>
                      </TableRow>
                    ) : (
                      groups.map((g) => (
                        <TableRow key={g.id}>
                          <TableCell className='font-mono text-xs'>{g.id}</TableCell>
                          <TableCell className='font-medium'>{g.name}</TableCell>
                          <TableCell className='text-muted-foreground text-xs'>
                            {g.description || '—'}
                          </TableCell>
                          <TableCell className='text-right'>
                            <Button
                              size='icon'
                              variant='ghost'
                              onClick={() => deleteGroupMutation.mutate(g.id)}
                            >
                              <Trash2 className='text-destructive size-4' />
                            </Button>
                          </TableCell>
                        </TableRow>
                      ))
                    )}
                  </TableBody>
                </Table>
              </CardContent>
            </Card>
          </TabsContent>

          {/* Load Balancers Tab */}
          <TabsContent value='balancers' className='space-y-4'>
            <Card>
              <CardHeader>
                <CardTitle className='text-base'>新增全局负载均衡器</CardTitle>
              </CardHeader>
              <CardContent className='grid gap-3 sm:grid-cols-5'>
                <Input placeholder='Tag (lb-jp)' value={lbTag} onChange={(e) => setLbTag(e.target.value)} />
                <Input placeholder='名称 (日本均衡)' value={lbName} onChange={(e) => setLbName(e.target.value)} />
                <Select value={lbStrategy} onValueChange={(v) => setLbStrategy(v as LoadBalancerRecord['strategy'])}>
                  <SelectTrigger><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value='leastPing'>leastPing</SelectItem>
                    <SelectItem value='leastLoad'>leastLoad</SelectItem>
                    <SelectItem value='roundRobin'>roundRobin</SelectItem>
                    <SelectItem value='random'>random</SelectItem>
                  </SelectContent>
                </Select>
                <Input placeholder='出站前缀 Selector (逗号分隔)' value={lbSelector} onChange={(e) => setLbSelector(e.target.value)} />
                <Button
                  disabled={!lbTag.trim() || !lbName.trim() || createLbMutation.isPending}
                  onClick={() => createLbMutation.mutate()}
                >
                  <Plus className='mr-1 size-4' />
                  创建
                </Button>
              </CardContent>
            </Card>
            <Card>
              <CardContent className='p-0'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Tag / 名称</TableHead>
                      <TableHead>策略</TableHead>
                      <TableHead>Selector 前缀</TableHead>
                      <TableHead>探测地址 / 间隔</TableHead>
                      <TableHead className='text-right'>操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {loadBalancers.length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={5} className='text-muted-foreground py-6 text-center'>
                          暂无全局负载均衡器
                        </TableCell>
                      </TableRow>
                    ) : (
                      loadBalancers.map((lb) => (
                        <TableRow key={lb.id}>
                          <TableCell>
                            <div className='font-mono text-xs'>{lb.tag}</div>
                            <div className='text-sm font-medium'>{lb.name}</div>
                          </TableCell>
                          <TableCell>
                            <Badge variant='secondary'>{lb.strategy}</Badge>
                          </TableCell>
                          <TableCell className='font-mono text-xs'>
                            {lb.selector.join(', ') || '—'}
                          </TableCell>
                          <TableCell className='text-xs'>
                            {lb.probe_url} ({lb.probe_interval})
                          </TableCell>
                          <TableCell className='text-right'>
                            <Button
                              size='icon'
                              variant='ghost'
                              onClick={() => deleteLbMutation.mutate(lb.id)}
                            >
                              <Trash2 className='text-destructive size-4' />
                            </Button>
                          </TableCell>
                        </TableRow>
                      ))
                    )}
                  </TableBody>
                </Table>
              </CardContent>
            </Card>
          </TabsContent>
        </Tabs>
      </main>

      <ServerFormDialog
        open={serverDialogOpen}
        onOpenChange={setServerDialogOpen}
        server={editingServer}
        groups={groups}
        onSaved={(created) => {
          void queryClient.invalidateQueries({ queryKey: ['servers'] })
          if (created) {
            setInstallModal({
              open: true,
              title: `服务器「${created.server.name}」安装脚本`,
              agentToken: created.agent_token,
              hmacSecret: created.hmac_secret,
              installScript: created.install_script,
            })
          }
        }}
      />

      <InstallScriptDialog
        open={installModal.open}
        onOpenChange={(open) => setInstallModal((prev) => ({ ...prev, open }))}
        title={installModal.title}
        agentToken={installModal.agentToken}
        hmacSecret={installModal.hmacSecret}
        installScript={installModal.installScript}
      />

      <OpsTerminalDialog
        open={Boolean(opsServer)}
        onOpenChange={(open) => {
          if (!open) setOpsServer(null)
        }}
        server={opsServer}
      />

      <RealityDomainPoolDialog
        open={poolOpen}
        onOpenChange={setPoolOpen}
        servers={servers}
      />

      <InboundWizardDialog
        open={wizardOpen}
        onOpenChange={setWizardOpen}
        servers={servers}
        loadBalancers={loadBalancers}
        defaultServerId={wizardServerId}
        editing={editingInbound}
        onSaved={() => {
          void queryClient.invalidateQueries({ queryKey: ['xray-inbounds'] })
        }}
      />

      {/* Routing preview modal */}
      <Dialog open={routingPreviewOpen} onOpenChange={setRoutingPreviewOpen}>
        <DialogContent className='flex max-h-[85vh] flex-col sm:max-w-3xl'>
          <DialogHeader>
            <DialogTitle>{routingPreviewTitle}</DialogTitle>
            <DialogDescription>
              按优先级编译：静默专属出口 → 用户自助路由出站 → 整节点落地规则。
            </DialogDescription>
          </DialogHeader>
          <pre className='min-h-[240px] flex-1 overflow-auto rounded-md bg-zinc-950 p-3 font-mono text-xs text-emerald-300'>
            {routingPreviewJson}
          </pre>
        </DialogContent>
      </Dialog>

      {/* Live snapshot modal */}
      <Dialog open={liveModalOpen} onOpenChange={setLiveModalOpen}>
        <DialogContent className='sm:max-w-2xl'>
          <DialogHeader>
            <DialogTitle>实时在线快照（Server #{liveSnapshot?.server_id}）</DialogTitle>
            <DialogDescription>
              连接状态：{liveSnapshot?.connected ? '已连接' : '离线'}
            </DialogDescription>
          </DialogHeader>
          <div className='max-h-[360px] overflow-auto'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>凭据 Email</TableHead>
                  <TableHead>连接数</TableHead>
                  <TableHead>在线 IP</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {Object.entries(liveSnapshot?.online_users ?? {}).length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={3} className='text-muted-foreground py-6 text-center'>
                      当前无活跃在线用户。
                    </TableCell>
                  </TableRow>
                ) : (
                  Object.entries(liveSnapshot?.online_users ?? {}).map(([email, u]) => (
                    <TableRow key={email}>
                      <TableCell className='font-mono text-xs'>{email}</TableCell>
                      <TableCell>{u.active_conns}</TableCell>
                      <TableCell className='font-mono text-xs'>
                        {(u.online_ips ?? []).join(', ') || '—'}
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </div>
          <DialogFooter>
            <Button onClick={() => setLiveModalOpen(false)}>关闭</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

    </div>
  )
}
