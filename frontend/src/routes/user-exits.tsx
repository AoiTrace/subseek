import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import { Plus, Route as RouteIcon, Trash2, Wand2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { notifyNodeSyncWarnings } from '@/lib/node-sync-toast'
import { profileQueryFn } from '@/lib/profile'
import {
  createAdminUserExit,
  createMyRoutedExit,
  deleteAdminUserExit,
  deleteMyRoutedExit,
  listAdminUserExits,
  listLoadBalancers,
  listMyRoutedExits,
  listServers,
} from '@/lib/subseek-api'
import type { ExitType } from '@/lib/subseek-types'
import { useAuthStore } from '@/stores/auth-store'
import { BatchPasteDialog } from '@/components/user-exits/batch-paste-dialog'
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
  DialogFooter,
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

export const Route = createFileRoute('/user-exits')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: UserExitsPage,
})

function UserExitsPage() {
  const queryClient = useQueryClient()
  const { auth } = useAuthStore()
  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
  })
  const isAdmin = Boolean(profile?.is_admin)

  const [batchOpen, setBatchOpen] = useState(false)
  const [createOpen, setCreateOpen] = useState(false)
  const [userFilter, setUserFilter] = useState('')

  const [username, setUsername] = useState('')
  const [name, setName] = useState('')
  const [exitType, setExitType] = useState<ExitType>(isAdmin ? 'socks5' : 'server_landing')
  const [host, setHost] = useState('')
  const [port, setPort] = useState('1080')
  const [proxyUser, setProxyUser] = useState('')
  const [proxyPass, setProxyPass] = useState('')
  const [serverId, setServerId] = useState('all')
  const [targetServerId, setTargetServerId] = useState('')
  const [targetBalancerId, setTargetBalancerId] = useState('')
  const [silentBind, setSilentBind] = useState(true)
  const [remark, setRemark] = useState('')

  const { data: servers = [] } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: isAdmin,
  })

  const { data: loadBalancers = [] } = useQuery({
    queryKey: ['xray-load-balancers'],
    queryFn: listLoadBalancers,
    enabled: isAdmin,
  })

  const { data: adminExits = [] } = useQuery({
    queryKey: ['admin-user-exits', userFilter],
    queryFn: () => listAdminUserExits(userFilter.trim() || undefined),
    enabled: isAdmin,
  })

  const { data: myExits = [] } = useQuery({
    queryKey: ['my-routed-exits'],
    queryFn: listMyRoutedExits,
    enabled: Boolean(profile) && !isAdmin,
  })

  const createMutation = useMutation({
    mutationFn: async () => {
      if (isAdmin) {
        const target_config =
          exitType === 'server_landing' || exitType === 'balancer'
            ? undefined
            : {
                host: host.trim(),
                port: Number(port) || 1080,
                username: proxyUser.trim() || undefined,
                password: proxyPass.trim() || undefined,
              }
        return createAdminUserExit({
          username: username.trim(),
          name: name.trim() || `${username.trim()}-${exitType}`,
          server_id: serverId === 'all' ? null : Number(serverId),
          exit_type: exitType,
          target_config,
          target_server_id:
            exitType === 'server_landing' && targetServerId ? Number(targetServerId) : null,
          target_balancer_id:
            exitType === 'balancer' && targetBalancerId ? Number(targetBalancerId) : null,
          silent_bind: silentBind,
          enabled: true,
          remark: remark.trim(),
        })
      }
      return createMyRoutedExit({
        name: name.trim() || '我的路由出站',
        exit_type: exitType === 'balancer' ? 'balancer' : 'server_landing',
        target_server_id:
          exitType === 'server_landing' && targetServerId ? Number(targetServerId) : null,
        target_balancer_id:
          exitType === 'balancer' && targetBalancerId ? Number(targetBalancerId) : null,
        remark: remark.trim(),
      })
    },
    onSuccess: (res) => {
      const invalidate = () => {
        void queryClient.invalidateQueries({
          queryKey: [isAdmin ? 'admin-user-exits' : 'my-routed-exits'],
        })
        void queryClient.invalidateQueries({ queryKey: ['nodes'] })
      }
      const warned = notifyNodeSyncWarnings(res, {
        title: '出口规则已创建，但节点同步失败',
        canReconcile: isAdmin,
        onReconciled: invalidate,
      })
      if (!warned) {
        toast.success('出口规则已创建')
      }
      setCreateOpen(false)
      invalidate()
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => (isAdmin ? deleteAdminUserExit(id) : deleteMyRoutedExit(id)),
    onSuccess: (res) => {
      const invalidate = () => {
        void queryClient.invalidateQueries({
          queryKey: [isAdmin ? 'admin-user-exits' : 'my-routed-exits'],
        })
        void queryClient.invalidateQueries({ queryKey: ['nodes'] })
      }
      const warned = notifyNodeSyncWarnings(res, {
        title: '出口规则已删除，但节点同步失败',
        canReconcile: isAdmin,
        onReconciled: invalidate,
      })
      if (!warned) {
        toast.success('出口规则已删除')
      }
      invalidate()
    },
    onError: handleServerError,
  })

  const list = isAdmin ? adminExits : myExits

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <div>
            <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
              <RouteIcon className='text-primary size-6' />
              {isAdmin ? '用户专属出口管理（静默绑定）' : '自助路由出站'}
            </h1>
            <p className='text-muted-foreground text-sm'>
              {isAdmin
                ? '静默为用户绑定独立住宅/中转落地出口，支持批量文本粘贴自动按用户名配对导入。'
                : '在套餐授权配额内自助选择落地服务器或负载均衡器作为您的专属路由出口。'}
            </p>
          </div>
          <div className='flex gap-2'>
            {isAdmin && (
              <Button variant='outline' onClick={() => setBatchOpen(true)}>
                <Wand2 className='mr-1.5 size-4' />
                批量粘贴自动配对
              </Button>
            )}
            <Button
              onClick={() => {
                setExitType(isAdmin ? 'socks5' : 'server_landing')
                setCreateOpen(true)
              }}
            >
              <Plus className='mr-1.5 size-4' />
              新增出口
            </Button>
          </div>
        </div>

        {isAdmin && (
          <Input
            placeholder='按用户名过滤...'
            value={userFilter}
            onChange={(e) => setUserFilter(e.target.value)}
            className='max-w-xs'
          />
        )}

        <Card>
          <CardHeader>
            <CardTitle className='text-base'>出口规则列表 ({list.length})</CardTitle>
            {!isAdmin && (
              <CardDescription>
                管理员静默绑定的出口对您不可见且不可修改。
              </CardDescription>
            )}
          </CardHeader>
          <CardContent className='p-0'>
            <Table>
              <TableHeader>
                <TableRow>
                  {isAdmin && <TableHead>用户</TableHead>}
                  <TableHead>名称 / 出站 Tag</TableHead>
                  <TableHead>类型</TableHead>
                  <TableHead>目标</TableHead>
                  <TableHead>模式 / 状态</TableHead>
                  <TableHead className='text-right'>操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {list.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={6} className='text-muted-foreground py-8 text-center'>
                      暂无出口规则。
                    </TableCell>
                  </TableRow>
                ) : (
                  list.map((ex) => (
                    <TableRow key={ex.id}>
                      {isAdmin && <TableCell className='font-medium'>{ex.username}</TableCell>}
                      <TableCell>
                        <div className='text-sm font-medium'>{ex.name || ex.remark || '—'}</div>
                        <div className='text-muted-foreground font-mono text-xs'>
                          {ex.outbound_tag}
                        </div>
                      </TableCell>
                      <TableCell>
                        <Badge variant='outline'>{ex.exit_type}</Badge>
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        {ex.exit_type === 'server_landing'
                          ? `落地服务器 #${ex.target_server_id ?? '—'}`
                          : ex.exit_type === 'balancer'
                            ? `负载均衡器 #${ex.target_balancer_id ?? '—'}`
                            : '加密代理配置已托管'}
                      </TableCell>
                      <TableCell>
                        <div className='flex gap-1'>
                          {ex.silent_bind && <Badge variant='secondary'>静默</Badge>}
                          <Badge variant={ex.enabled ? 'default' : 'outline'}>
                            {ex.enabled ? '启用' : '停用'}
                          </Badge>
                        </div>
                      </TableCell>
                      <TableCell className='text-right'>
                        <Button
                          size='icon'
                          variant='ghost'
                          disabled={!isAdmin && ex.silent_bind}
                          onClick={() => deleteMutation.mutate(ex.id)}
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
      </main>

      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent className='sm:max-w-lg'>
          <DialogHeader>
            <DialogTitle>{isAdmin ? '创建用户专属出口' : '创建自助路由出站'}</DialogTitle>
          </DialogHeader>
          <div className='grid gap-3 sm:grid-cols-2'>
            {isAdmin && (
              <div className='space-y-1'>
                <Label>目标用户名 *</Label>
                <Input value={username} onChange={(e) => setUsername(e.target.value)} />
              </div>
            )}
            <div className='space-y-1'>
              <Label>显示名称</Label>
              <Input value={name} onChange={(e) => setName(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>出口类型</Label>
              <Select value={exitType} onValueChange={(v) => setExitType(v as ExitType)}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  {isAdmin && (
                    <>
                      <SelectItem value='socks5'>SOCKS5</SelectItem>
                      <SelectItem value='http'>HTTP</SelectItem>
                      <SelectItem value='ss'>Shadowsocks</SelectItem>
                      <SelectItem value='vless'>VLESS</SelectItem>
                      <SelectItem value='wireguard'>WireGuard</SelectItem>
                    </>
                  )}
                  <SelectItem value='server_landing'>落地服务器</SelectItem>
                  <SelectItem value='balancer'>负载均衡器</SelectItem>
                </SelectContent>
              </Select>
            </div>
            {isAdmin && (
              <div className='space-y-1'>
                <Label>生效中转机</Label>
                <Select value={serverId} onValueChange={setServerId}>
                  <SelectTrigger><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value='all'>全部中转机</SelectItem>
                    {servers.map((s) => (
                      <SelectItem key={s.id} value={String(s.id)}>{s.name}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            )}

            {exitType === 'server_landing' && (
              <div className='space-y-1 sm:col-span-2'>
                <Label>目标落地服务器 ID</Label>
                {isAdmin && servers.length > 0 ? (
                  <Select value={targetServerId} onValueChange={setTargetServerId}>
                    <SelectTrigger><SelectValue placeholder='选择落地节点' /></SelectTrigger>
                    <SelectContent>
                      {servers.map((s) => (
                        <SelectItem key={s.id} value={String(s.id)}>{s.name} ({s.role})</SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                ) : (
                  <Input type='number' value={targetServerId} onChange={(e) => setTargetServerId(e.target.value)} />
                )}
              </div>
            )}

            {exitType === 'balancer' && (
              <div className='space-y-1 sm:col-span-2'>
                <Label>目标负载均衡器 ID</Label>
                {isAdmin && loadBalancers.length > 0 ? (
                  <Select value={targetBalancerId} onValueChange={setTargetBalancerId}>
                    <SelectTrigger><SelectValue placeholder='选择负载均衡器' /></SelectTrigger>
                    <SelectContent>
                      {loadBalancers.map((lb) => (
                        <SelectItem key={lb.id} value={String(lb.id)}>{lb.name} ({lb.tag})</SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                ) : (
                  <Input type='number' value={targetBalancerId} onChange={(e) => setTargetBalancerId(e.target.value)} />
                )}
              </div>
            )}

            {isAdmin && exitType !== 'server_landing' && exitType !== 'balancer' && (
              <>
                <div className='space-y-1'>
                  <Label>代理主机 IP/域名</Label>
                  <Input value={host} onChange={(e) => setHost(e.target.value)} />
                </div>
                <div className='space-y-1'>
                  <Label>端口</Label>
                  <Input type='number' value={port} onChange={(e) => setPort(e.target.value)} />
                </div>
                <div className='space-y-1'>
                  <Label>认证用户名</Label>
                  <Input value={proxyUser} onChange={(e) => setProxyUser(e.target.value)} />
                </div>
                <div className='space-y-1'>
                  <Label>认证密码</Label>
                  <Input type='password' value={proxyPass} onChange={(e) => setProxyPass(e.target.value)} />
                </div>
              </>
            )}

            <div className='space-y-1 sm:col-span-2'>
              <Label>备注</Label>
              <Input value={remark} onChange={(e) => setRemark(e.target.value)} />
            </div>
            {isAdmin && (
              <div className='flex items-center gap-2 sm:col-span-2'>
                <Switch checked={silentBind} onCheckedChange={setSilentBind} id='ue-silent' />
                <Label htmlFor='ue-silent'>静默绑定（对用户隐藏）</Label>
              </div>
            )}
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setCreateOpen(false)}>取消</Button>
            <Button disabled={createMutation.isPending} onClick={() => createMutation.mutate()}>
              创建
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {isAdmin && (
        <BatchPasteDialog
          open={batchOpen}
          onOpenChange={setBatchOpen}
          servers={servers}
          onImported={() => void queryClient.invalidateQueries({ queryKey: ['admin-user-exits'] })}
        />
      )}
    </div>
  )
}
