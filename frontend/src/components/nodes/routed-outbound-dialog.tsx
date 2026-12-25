import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { GitFork, Plus, Route as RouteIcon, Server, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { notifyNodeSyncWarnings } from '@/lib/node-sync-toast'
import { reconstructBuildRequestFromInbound } from '@/lib/phase3-workflows-api'
import {
  createAdminUserExit,
  deleteAdminUserExit,
  listAdminUserExits,
  listInbounds,
  listLoadBalancers,
  listServers,
  updateAdminUserExit,
  updateInbound,
} from '@/lib/subseek-api'
import type { ExitType, InboundRecord, UserExitRecord } from '@/lib/subseek-types'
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
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'

interface RoutedOutboundDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  onOpenInboundWizard?: (inb: InboundRecord) => void
}

export function RoutedOutboundDialog({
  open,
  onOpenChange,
  onOpenInboundWizard,
}: RoutedOutboundDialogProps) {
  const qc = useQueryClient()

  // Whole-node landing selection
  const [selectedInboundId, setSelectedInboundId] = useState<string>('')
  const [landingMode, setLandingMode] = useState<'none' | 'server' | 'balancer'>('none')
  const [landingServerId, setLandingServerId] = useState<string>('')
  const [landingBalancerId, setLandingBalancerId] = useState<string>('')

  // Per-user virtual routed exit form
  const [username, setUsername] = useState('')
  const [exitName, setExitName] = useState('')
  const [exitServerId, setExitServerId] = useState<string>('none')
  const [exitType, setExitType] = useState<ExitType>('server_landing')
  const [targetServerId, setTargetServerId] = useState<string>('')
  const [targetBalancerId, setTargetBalancerId] = useState<string>('')
  const [targetHost, setTargetHost] = useState('')
  const [targetPort, setTargetPort] = useState('1080')
  const [targetUser, setTargetUser] = useState('')
  const [targetPass, setTargetPass] = useState('')
  const [silentBind, setSilentBind] = useState(false)
  const [remark, setRemark] = useState('')

  const { data: servers = [] } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: open,
  })
  const { data: inbounds = [] } = useQuery({
    queryKey: ['xray-inbounds', 'all'],
    queryFn: () => listInbounds(),
    enabled: open,
  })
  const { data: loadBalancers = [] } = useQuery({
    queryKey: ['xray-load-balancers'],
    queryFn: listLoadBalancers,
    enabled: open,
  })
  const { data: userExits = [] } = useQuery({
    queryKey: ['admin-user-exits'],
    queryFn: () => listAdminUserExits(),
    enabled: open,
  })

  const serverMap = useMemo(() => new Map(servers.map((s) => [s.id, s])), [servers])
  const lbMap = useMemo(() => new Map(loadBalancers.map((l) => [l.id, l])), [loadBalancers])

  const selectInboundForEdit = (inb: InboundRecord) => {
    setSelectedInboundId(String(inb.id))
    if (inb.landing_balancer_id) {
      setLandingMode('balancer')
      setLandingBalancerId(String(inb.landing_balancer_id))
      setLandingServerId('')
    } else if (inb.landing_server_id) {
      setLandingMode('server')
      setLandingServerId(String(inb.landing_server_id))
      setLandingBalancerId('')
    } else {
      setLandingMode('none')
      setLandingServerId('')
      setLandingBalancerId('')
    }
  }

  const updateLandingMut = useMutation({
    mutationFn: async () => {
      const inb = inbounds.find((i) => String(i.id) === selectedInboundId)
      if (!inb) throw new Error('请选择受管入站')
      const srv = serverMap.get(inb.server_id)
      const build = reconstructBuildRequestFromInbound(inb, srv?.host)
      return updateInbound(inb.id, {
        server_id: inb.server_id,
        build,
        landing_server_id:
          landingMode === 'server' && landingServerId ? Number(landingServerId) : null,
        landing_balancer_id:
          landingMode === 'balancer' && landingBalancerId ? Number(landingBalancerId) : null,
        traffic_multiplier: inb.traffic_multiplier,
        rate_limit_mbps: inb.rate_limit_mbps,
        enabled: inb.enabled,
      })
    },
    onSuccess: (res) => {
      const invalidate = () => {
        void qc.invalidateQueries({ queryKey: ['xray-inbounds'] })
        void qc.invalidateQueries({ queryKey: ['nodes'] })
      }
      const warned = notifyNodeSyncWarnings(res, {
        title: '整节点落地策略已更新，但节点同步失败',
        onReconciled: invalidate,
      })
      if (!warned) {
        toast.success('整节点落地策略已更新并同步')
      }
      invalidate()
    },
    onError: handleServerError,
  })

  const createExitMut = useMutation({
    mutationFn: async () => {
      const targetConfig: Record<string, unknown> = {}
      if (exitType === 'socks5' || exitType === 'http') {
        targetConfig.host = targetHost.trim()
        targetConfig.port = Number(targetPort) || 1080
        if (targetUser.trim()) targetConfig.username = targetUser.trim()
        if (targetPass) targetConfig.password = targetPass
      }
      return createAdminUserExit({
        username: username.trim(),
        name: exitName.trim(),
        server_id: exitServerId === 'none' ? null : Number(exitServerId),
        exit_type: exitType,
        target_server_id:
          exitType === 'server_landing' && targetServerId ? Number(targetServerId) : null,
        target_balancer_id:
          exitType === 'balancer' && targetBalancerId ? Number(targetBalancerId) : null,
        target_config: Object.keys(targetConfig).length > 0 ? targetConfig : undefined,
        silent_bind: silentBind,
        enabled: true,
        remark: remark.trim(),
      })
    },
    onSuccess: (res) => {
      const invalidate = () => {
        void qc.invalidateQueries({ queryKey: ['admin-user-exits'] })
        void qc.invalidateQueries({ queryKey: ['nodes'] })
      }
      const warned = notifyNodeSyncWarnings(res, {
        title: '路由出站已创建，但节点同步失败',
        onReconciled: invalidate,
      })
      if (!warned) {
        toast.success(
          silentBind ? '已创建静默路由出站绑定' : '已创建虚拟路由出站子节点并同步至节点列表'
        )
      }
      setExitName('')
      setTargetHost('')
      setTargetUser('')
      setTargetPass('')
      setRemark('')
      invalidate()
    },
    onError: handleServerError,
  })

  const toggleExitMut = useMutation({
    mutationFn: (ex: UserExitRecord) =>
      updateAdminUserExit(ex.id, {
        username: ex.username,
        user_package_id: ex.user_package_id,
        name: ex.name,
        server_id: ex.server_id,
        exit_type: ex.exit_type,
        target_server_id: ex.target_server_id,
        target_balancer_id: ex.target_balancer_id,
        outbound_tag: ex.outbound_tag,
        silent_bind: ex.silent_bind,
        enabled: !ex.enabled,
        remark: ex.remark,
      }),
    onSuccess: (res) => {
      const invalidate = () => {
        void qc.invalidateQueries({ queryKey: ['admin-user-exits'] })
        void qc.invalidateQueries({ queryKey: ['nodes'] })
      }
      notifyNodeSyncWarnings(res, {
        title: '路由出站状态已更新，但节点同步失败',
        onReconciled: invalidate,
      })
      invalidate()
    },
    onError: handleServerError,
  })

  const deleteExitMut = useMutation({
    mutationFn: deleteAdminUserExit,
    onSuccess: (res) => {
      const invalidate = () => {
        void qc.invalidateQueries({ queryKey: ['admin-user-exits'] })
        void qc.invalidateQueries({ queryKey: ['nodes'] })
      }
      const warned = notifyNodeSyncWarnings(res, {
        title: '路由出站已删除，但节点同步失败',
        onReconciled: invalidate,
      })
      if (!warned) {
        toast.success('已删除路由出站子节点')
      }
      invalidate()
    },
    onError: handleServerError,
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[90vh] flex-col sm:max-w-5xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <RouteIcon className='text-primary size-5' />
            路由出站统一管理
          </DialogTitle>
          <DialogDescription>
            管理整节点级默认落地（服务器 / 负载均衡器），以及按用户级虚拟路由出站子节点（支持静默绑定或独立子节点下发）。
          </DialogDescription>
        </DialogHeader>

        <Tabs defaultValue='whole-node' className='flex min-h-0 flex-1 flex-col space-y-3'>
          <TabsList className='w-fit'>
            <TabsTrigger value='whole-node'>
              <Server className='mr-1.5 size-3.5' />
              整节点级落地 ({inbounds.length})
            </TabsTrigger>
            <TabsTrigger value='user-exits'>
              <GitFork className='mr-1.5 size-3.5' />
              按用户虚拟路由出站 ({userExits.length})
            </TabsTrigger>
          </TabsList>

          {/* Whole-node Landing Tab */}
          <TabsContent value='whole-node' className='flex-1 space-y-4 overflow-auto'>
            <div className='bg-muted/30 grid gap-3 rounded-lg border p-3 sm:grid-cols-4'>
              <div className='space-y-1'>
                <Label className='text-xs'>目标受管入站</Label>
                <Select
                  value={selectedInboundId}
                  onValueChange={(id) => {
                    const found = inbounds.find((i) => String(i.id) === id)
                    if (found) selectInboundForEdit(found)
                    else setSelectedInboundId(id)
                  }}
                >
                  <SelectTrigger className='h-8 text-xs'>
                    <SelectValue placeholder='选择入站' />
                  </SelectTrigger>
                  <SelectContent>
                    {inbounds.map((i) => (
                      <SelectItem key={i.id} value={String(i.id)}>
                        {i.tag} ({serverMap.get(i.server_id)?.name ?? `#${i.server_id}`})
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>落地模式</Label>
                <Select
                  value={landingMode}
                  onValueChange={(v) => setLandingMode(v as 'none' | 'server' | 'balancer')}
                >
                  <SelectTrigger className='h-8 text-xs'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='none'>直出 (Direct)</SelectItem>
                    <SelectItem value='server'>指定落地服务器</SelectItem>
                    <SelectItem value='balancer'>指定负载均衡器</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>
                  {landingMode === 'server'
                    ? '落地服务器'
                    : landingMode === 'balancer'
                      ? '负载均衡器'
                      : '目标'}
                </Label>
                {landingMode === 'server' ? (
                  <Select value={landingServerId} onValueChange={setLandingServerId}>
                    <SelectTrigger className='h-8 text-xs'>
                      <SelectValue placeholder='选择落地服务器' />
                    </SelectTrigger>
                    <SelectContent>
                      {servers.map((s) => (
                        <SelectItem key={s.id} value={String(s.id)}>
                          {s.name} ({s.host})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                ) : landingMode === 'balancer' ? (
                  <Select value={landingBalancerId} onValueChange={setLandingBalancerId}>
                    <SelectTrigger className='h-8 text-xs'>
                      <SelectValue placeholder='选择负载均衡器' />
                    </SelectTrigger>
                    <SelectContent>
                      {loadBalancers.map((lb) => (
                        <SelectItem key={lb.id} value={String(lb.id)}>
                          {lb.name} ({lb.strategy})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                ) : (
                  <Input disabled value='本机直出' className='h-8 text-xs' />
                )}
              </div>
              <div className='flex items-end'>
                <Button
                  size='sm'
                  className='h-8 w-full'
                  disabled={
                    !selectedInboundId ||
                    (landingMode === 'server' && !landingServerId) ||
                    (landingMode === 'balancer' && !landingBalancerId) ||
                    updateLandingMut.isPending
                  }
                  onClick={() => updateLandingMut.mutate()}
                >
                  应用落地策略
                </Button>
              </div>
            </div>

            <div className='rounded-md border'>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>入站 Tag / 服务器</TableHead>
                    <TableHead>协议 / 端口</TableHead>
                    <TableHead>当前落地</TableHead>
                    <TableHead className='text-right'>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {inbounds.length === 0 ? (
                    <TableRow>
                      <TableCell colSpan={4} className='text-muted-foreground py-8 text-center'>
                        暂无受管入站。
                      </TableCell>
                    </TableRow>
                  ) : (
                    inbounds.map((inb) => {
                      const lSrv = inb.landing_server_id
                        ? serverMap.get(inb.landing_server_id)
                        : undefined
                      const lLb = inb.landing_balancer_id
                        ? lbMap.get(inb.landing_balancer_id)
                        : undefined
                      return (
                        <TableRow key={inb.id}>
                          <TableCell>
                            <div className='font-mono text-xs font-medium'>{inb.tag}</div>
                            <div className='text-muted-foreground text-xs'>
                              {serverMap.get(inb.server_id)?.name ?? `#${inb.server_id}`}
                            </div>
                          </TableCell>
                          <TableCell>
                            <Badge variant='outline' className='font-mono text-xs'>
                              {inb.protocol}:{inb.port}
                            </Badge>
                          </TableCell>
                          <TableCell>
                            {lLb ? (
                              <Badge className='text-xs'>LB: {lLb.name}</Badge>
                            ) : lSrv ? (
                              <Badge variant='secondary' className='text-xs'>
                                落地: {lSrv.name}
                              </Badge>
                            ) : (
                              <span className='text-muted-foreground text-xs'>直出 (direct)</span>
                            )}
                          </TableCell>
                          <TableCell className='text-right'>
                            <div className='flex justify-end gap-1'>
                              <Button
                                size='sm'
                                variant='outline'
                                className='h-7 text-xs'
                                onClick={() => selectInboundForEdit(inb)}
                              >
                                修改落地
                              </Button>
                              {onOpenInboundWizard && (
                                <Button
                                  size='sm'
                                  variant='ghost'
                                  className='h-7 text-xs'
                                  onClick={() => onOpenInboundWizard(inb)}
                                >
                                  完整编辑
                                </Button>
                              )}
                            </div>
                          </TableCell>
                        </TableRow>
                      )
                    })
                  )}
                </TableBody>
              </Table>
            </div>
          </TabsContent>

          {/* Per-user Virtual Routed Exit Tab */}
          <TabsContent value='user-exits' className='flex-1 space-y-4 overflow-auto'>
            <div className='bg-muted/30 grid gap-3 rounded-lg border p-3 sm:grid-cols-4'>
              <div className='space-y-1'>
                <Label className='text-xs'>用户名 *</Label>
                <Input
                  placeholder='例如: alice'
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  className='h-8 text-xs'
                />
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>子节点名称 *</Label>
                <Input
                  placeholder='例如: JP-专属落地'
                  value={exitName}
                  onChange={(e) => setExitName(e.target.value)}
                  className='h-8 text-xs'
                />
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>入口服务器（可选）</Label>
                <Select value={exitServerId} onValueChange={setExitServerId}>
                  <SelectTrigger className='h-8 text-xs'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='none'>全部入口服务器</SelectItem>
                    {servers.map((s) => (
                      <SelectItem key={s.id} value={String(s.id)}>
                        {s.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>出口类型</Label>
                <Select value={exitType} onValueChange={(v) => setExitType(v as ExitType)}>
                  <SelectTrigger className='h-8 text-xs'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='server_landing'>落地服务器 (server_landing)</SelectItem>
                    <SelectItem value='balancer'>负载均衡器 (balancer)</SelectItem>
                    <SelectItem value='socks5'>SOCKS5 代理</SelectItem>
                    <SelectItem value='http'>HTTP 代理</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              {exitType === 'server_landing' && (
                <div className='space-y-1 sm:col-span-2'>
                  <Label className='text-xs'>目标落地服务器</Label>
                  <Select value={targetServerId} onValueChange={setTargetServerId}>
                    <SelectTrigger className='h-8 text-xs'>
                      <SelectValue placeholder='选择目标服务器' />
                    </SelectTrigger>
                    <SelectContent>
                      {servers.map((s) => (
                        <SelectItem key={s.id} value={String(s.id)}>
                          {s.name} ({s.host})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              )}

              {exitType === 'balancer' && (
                <div className='space-y-1 sm:col-span-2'>
                  <Label className='text-xs'>目标负载均衡器</Label>
                  <Select value={targetBalancerId} onValueChange={setTargetBalancerId}>
                    <SelectTrigger className='h-8 text-xs'>
                      <SelectValue placeholder='选择负载均衡器' />
                    </SelectTrigger>
                    <SelectContent>
                      {loadBalancers.map((lb) => (
                        <SelectItem key={lb.id} value={String(lb.id)}>
                          {lb.name} ({lb.strategy})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              )}

              {(exitType === 'socks5' || exitType === 'http') && (
                <>
                  <div className='space-y-1'>
                    <Label className='text-xs'>目标地址</Label>
                    <Input
                      placeholder='1.2.3.4'
                      value={targetHost}
                      onChange={(e) => setTargetHost(e.target.value)}
                      className='h-8 font-mono text-xs'
                    />
                  </div>
                  <div className='space-y-1'>
                    <Label className='text-xs'>端口</Label>
                    <Input
                      type='number'
                      value={targetPort}
                      onChange={(e) => setTargetPort(e.target.value)}
                      className='h-8 font-mono text-xs'
                    />
                  </div>
                  <div className='space-y-1'>
                    <Label className='text-xs'>账号（可选）</Label>
                    <Input
                      value={targetUser}
                      onChange={(e) => setTargetUser(e.target.value)}
                      className='h-8 text-xs'
                    />
                  </div>
                  <div className='space-y-1'>
                    <Label className='text-xs'>密码（可选）</Label>
                    <Input
                      value={targetPass}
                      onChange={(e) => setTargetPass(e.target.value)}
                      className='h-8 text-xs'
                    />
                  </div>
                </>
              )}

              <div className='space-y-1 sm:col-span-2'>
                <Label className='text-xs'>备注</Label>
                <Input
                  value={remark}
                  onChange={(e) => setRemark(e.target.value)}
                  className='h-8 text-xs'
                />
              </div>

              <div className='flex items-center justify-between gap-2 rounded-md border px-2.5 py-1.5 sm:col-span-3'>
                <div>
                  <div className='text-xs font-medium'>
                    {silentBind ? '静默绑定 (silent_bind=true)' : '创建虚拟路由出站子节点 (silent_bind=false)'}
                  </div>
                  <div className='text-muted-foreground text-[11px]'>
                    关闭时将在节点列表自动生成一个独立虚拟路由出站子节点供下发与筛选
                  </div>
                </div>
                <Switch checked={silentBind} onCheckedChange={setSilentBind} />
              </div>

              <div className='flex items-center justify-end'>
                <Button
                  size='sm'
                  className='w-full'
                  disabled={!username.trim() || !exitName.trim() || createExitMut.isPending}
                  onClick={() => createExitMut.mutate()}
                >
                  <Plus className='mr-1 size-4' />
                  创建路由出站
                </Button>
              </div>
            </div>

            <div className='rounded-md border'>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>名称 / 备注</TableHead>
                    <TableHead>用户 / 绑定方式</TableHead>
                    <TableHead>类型 / 目标</TableHead>
                    <TableHead>启用</TableHead>
                    <TableHead className='text-right'>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {userExits.length === 0 ? (
                    <TableRow>
                      <TableCell colSpan={5} className='text-muted-foreground py-8 text-center'>
                        暂无按用户路由出站记录。
                      </TableCell>
                    </TableRow>
                  ) : (
                    userExits.map((ex) => (
                      <TableRow key={ex.id}>
                        <TableCell>
                          <div className='text-sm font-medium'>{ex.name}</div>
                          <div className='text-muted-foreground text-xs'>{ex.remark || '—'}</div>
                        </TableCell>
                        <TableCell>
                          <div className='font-mono text-xs'>{ex.username}</div>
                          <Badge
                            variant={ex.silent_bind ? 'secondary' : 'outline'}
                            className='mt-0.5 text-[10px]'
                          >
                            {ex.silent_bind ? '静默绑定' : '虚拟子节点'}
                          </Badge>
                        </TableCell>
                        <TableCell className='text-xs'>
                          <Badge variant='outline' className='font-mono text-[10px]'>
                            {ex.exit_type}
                          </Badge>
                          <div className='text-muted-foreground mt-0.5 text-[11px]'>
                            {ex.target_server_id
                              ? serverMap.get(ex.target_server_id)?.name ?? `SRV#${ex.target_server_id}`
                              : ex.target_balancer_id
                                ? lbMap.get(ex.target_balancer_id)?.name ?? `LB#${ex.target_balancer_id}`
                                : ex.outbound_tag || '—'}
                          </div>
                        </TableCell>
                        <TableCell>
                          <Switch
                            checked={ex.enabled}
                            onCheckedChange={() => toggleExitMut.mutate(ex)}
                          />
                        </TableCell>
                        <TableCell className='text-right'>
                          <Button
                            size='icon'
                            variant='ghost'
                            onClick={() => deleteExitMut.mutate(ex.id)}
                          >
                            <Trash2 className='text-destructive size-4' />
                          </Button>
                        </TableCell>
                      </TableRow>
                    ))
                  )}
                </TableBody>
              </Table>
            </div>
          </TabsContent>
        </Tabs>
      </DialogContent>
    </Dialog>
  )
}
