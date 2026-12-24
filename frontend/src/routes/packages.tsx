import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, redirect, useNavigate, useSearch } from '@tanstack/react-router'
import {
  Layers,
  LayoutGrid,
  List,
  ListTree,
  Package,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  Share2,
  Ticket,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { FederationConsole } from '@/features/federation/federation-console'
import { handleServerError } from '@/lib/handle-server-error'
import type { Phase3PackageRecord } from '@/lib/phase3-workflows-api'
import { profileQueryFn } from '@/lib/profile'
import {
  bindUserPackage,
  deleteAdminPackage,
  deleteUserPackage,
  enforcePackages,
  formatBytes,
  formatDateShort,
  getMyPackageNodes,
  gibToBytes,
  listAdminPackages,
  listAdminUserPackages,
  listMyPackages,
  redeemUserCode,
  renewUserPackage,
  updateUserPackage,
} from '@/lib/subseek-api'
import type {
  PackageStatus,
  SubscriptionBundle,
  UserPackageRecord,
} from '@/lib/subseek-types'
import { useAuthStore } from '@/stores/auth-store'
import { PackageFormDialog } from '@/components/packages/package-form-dialog'
import { PackageNodesDialog } from '@/components/packages/package-nodes-dialog'
import { SpeedMonitorPanel } from '@/components/packages/speed-monitor-panel'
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
import { Progress } from '@/components/ui/progress'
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

export const Route = createFileRoute('/packages')({
  validateSearch: (search: Record<string, unknown>): { tab?: 'node' | 'shared' } => ({
    tab: search.tab === 'shared' ? 'shared' : search.tab === 'node' ? 'node' : undefined,
  }),
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: PackagesPage,
})

const STORAGE_PKG_VIEW_MODE = 'subseek_packages_view_mode'

function statusVariant(status: PackageStatus): 'default' | 'secondary' | 'destructive' | 'outline' {
  if (status === 'active') return 'default'
  if (status === 'exhausted' || status === 'expired') return 'destructive'
  return 'secondary'
}

function getInitialViewMode(): 'card' | 'list' {
  try {
    return localStorage.getItem(STORAGE_PKG_VIEW_MODE) === 'list' ? 'list' : 'card'
  } catch {
    return 'card'
  }
}

function PackagesPage() {
  const { auth } = useAuthStore()
  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
  })
  const isAdmin = Boolean(profile?.is_admin)

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
            <Package className='text-primary size-6' />
            {isAdmin ? '套餐管理与跨主控共享中心' : '我的套餐与兑换续期'}
          </h1>
          <p className='text-muted-foreground text-sm'>
            {isAdmin
              ? '管理节点套餐模板、客户端专属模板、多套餐拼车用户实例、自动限速策略及 ECDH 联邦共享套餐。'
              : '查看您当前绑定的全部套餐实例、流量进度、可用节点，或使用兑换码自助续期。'}
          </p>
        </div>
        {isAdmin ? <AdminPackagesView /> : <UserPackagesView />}
      </main>
    </div>
  )
}

function AdminPackagesView() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const search = useSearch({ from: '/packages' })
  const topTab = search.tab === 'shared' ? 'shared' : 'node'

  const [viewMode, setViewMode] = useState<'card' | 'list'>(getInitialViewMode)

  useEffect(() => {
    try {
      localStorage.setItem(STORAGE_PKG_VIEW_MODE, viewMode)
    } catch {
      // ignore
    }
  }, [viewMode])

  const [pkgDialogOpen, setPkgDialogOpen] = useState(false)
  const [editingPkg, setEditingPkg] = useState<Phase3PackageRecord | null>(null)
  const [nodesPkg, setNodesPkg] = useState<Phase3PackageRecord | null>(null)

  const [userFilter, setUserFilter] = useState('')
  const [bindOpen, setBindOpen] = useState(false)
  const [bindUsername, setBindUsername] = useState('')
  const [bindPkgId, setBindPkgId] = useState('')
  const [bindLabel, setBindLabel] = useState('默认套餐')
  const [bindDays, setBindDays] = useState('30')
  const [bindLimitGiB, setBindLimitGiB] = useState('0')
  const [bindSpeed, setBindSpeed] = useState('-1')
  const [bindIP, setBindIP] = useState('-1')

  const [renewTarget, setRenewTarget] = useState<UserPackageRecord | null>(null)
  const [renewDays, setRenewDays] = useState('30')
  const [renewAddGiB, setRenewAddGiB] = useState('0')
  const [renewResetUsage, setRenewResetUsage] = useState(false)

  const [overrideTarget, setOverrideTarget] = useState<UserPackageRecord | null>(null)
  const [ovSpeed, setOvSpeed] = useState('-1')
  const [ovIP, setOvIP] = useState('-1')
  const [ovStatus, setOvStatus] = useState<PackageStatus>('active')

  const { data: packages = [] } = useQuery<Phase3PackageRecord[]>({
    queryKey: ['admin-packages'],
    queryFn: () => listAdminPackages(true),
  })

  const { data: userPackages = [] } = useQuery({
    queryKey: ['admin-user-packages', userFilter],
    queryFn: () => listAdminUserPackages(userFilter.trim() || undefined),
  })

  const deletePkgMutation = useMutation({
    mutationFn: deleteAdminPackage,
    onSuccess: () => {
      toast.success('套餐模板已删除')
      void queryClient.invalidateQueries({ queryKey: ['admin-packages'] })
    },
    onError: handleServerError,
  })

  const enforceMutation = useMutation({
    mutationFn: enforcePackages,
    onSuccess: (report) => {
      toast.success(
        `巡检完成：检查 ${report.checked_count} 个实例（重置 ${report.reset_count} / 过期 ${report.expired_count} / 耗尽 ${report.exhausted_count} / 降级 ${report.degraded_count}）`
      )
      void queryClient.invalidateQueries({ queryKey: ['admin-user-packages'] })
    },
    onError: handleServerError,
  })

  const bindMutation = useMutation({
    mutationFn: () =>
      bindUserPackage({
        username: bindUsername.trim(),
        package_id: Number(bindPkgId),
        label: bindLabel.trim() || '套餐实例',
        traffic_limit_bytes: gibToBytes(Number(bindLimitGiB) || 0),
        duration_days: Number(bindDays) || undefined,
        speed_override_mbps: Number(bindSpeed),
        online_ip_override: Number(bindIP),
      }),
    onSuccess: () => {
      toast.success('已绑定新套餐实例')
      setBindOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['admin-user-packages'] })
    },
    onError: handleServerError,
  })

  const renewMutation = useMutation({
    mutationFn: () =>
      renewUserPackage(renewTarget!.id, {
        add_days: Number(renewDays) || 0,
        add_traffic_bytes: gibToBytes(Number(renewAddGiB) || 0),
        reset_usage: renewResetUsage,
      }),
    onSuccess: () => {
      toast.success('续期成功')
      setRenewTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['admin-user-packages'] })
    },
    onError: handleServerError,
  })

  const overrideMutation = useMutation({
    mutationFn: () =>
      updateUserPackage(overrideTarget!.id, {
        speed_override_mbps: Number(ovSpeed),
        online_ip_override: Number(ovIP),
        status: ovStatus,
      }),
    onSuccess: () => {
      toast.success('实例策略已更新')
      setOverrideTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['admin-user-packages'] })
    },
    onError: handleServerError,
  })

  const deleteUPMutation = useMutation({
    mutationFn: deleteUserPackage,
    onSuccess: () => {
      toast.success('已解除用户套餐实例')
      void queryClient.invalidateQueries({ queryKey: ['admin-user-packages'] })
    },
    onError: handleServerError,
  })

  const tplCount = (pkg: Phase3PackageRecord) =>
    Object.values(pkg.client_templates ?? {}).filter(Boolean).length

  return (
    <>
      <Tabs
        value={topTab}
        onValueChange={(val) => {
          void navigate({
            to: '/packages',
            search: { tab: val === 'shared' ? 'shared' : 'node' },
            replace: true,
          })
        }}
        className='space-y-4'
      >
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <TabsList>
            <TabsTrigger value='node'>
              <Package className='mr-1.5 size-4' />
              节点套餐 ({packages.length})
            </TabsTrigger>
            <TabsTrigger value='shared'>
              <Share2 className='mr-1.5 size-4' />
              共享套餐 (ECDH 联邦)
            </TabsTrigger>
          </TabsList>

          {topTab === 'node' && (
            <div className='flex flex-wrap items-center gap-2'>
              <div className='flex rounded-md border p-0.5'>
                <Button
                  size='sm'
                  variant={viewMode === 'card' ? 'default' : 'ghost'}
                  className='h-7 px-2.5 text-xs'
                  onClick={() => setViewMode('card')}
                >
                  <LayoutGrid className='mr-1 size-3.5' />
                  卡片视图
                </Button>
                <Button
                  size='sm'
                  variant={viewMode === 'list' ? 'default' : 'ghost'}
                  className='h-7 px-2.5 text-xs'
                  onClick={() => setViewMode('list')}
                >
                  <List className='mr-1 size-3.5' />
                  列表视图
                </Button>
              </div>
              <Button
                size='sm'
                variant='outline'
                disabled={enforceMutation.isPending}
                onClick={() => enforceMutation.mutate()}
              >
                <Play className='mr-1.5 size-4' />
                立即巡检到期/耗尽/降级
              </Button>
              <Button
                size='sm'
                onClick={() => {
                  setEditingPkg(null)
                  setPkgDialogOpen(true)
                }}
              >
                <Plus className='mr-1.5 size-4' />
                新建套餐模板
              </Button>
            </div>
          )}
        </div>

        {/* Node Packages Tab */}
        <TabsContent value='node'>
          <Tabs defaultValue='templates' className='space-y-4'>
            <TabsList>
              <TabsTrigger value='templates'>套餐模板 ({packages.length})</TabsTrigger>
              <TabsTrigger value='carpool'>多套餐拼车实例 ({userPackages.length})</TabsTrigger>
              <TabsTrigger value='speedmonitor'>SpeedMonitor 自动限速</TabsTrigger>
            </TabsList>

            <TabsContent value='templates' className='space-y-4'>
              {packages.length === 0 ? (
                <Card>
                  <CardContent className='text-muted-foreground py-12 text-center text-sm'>
                    暂无套餐模板，点击右上角「新建套餐模板」创建。
                  </CardContent>
                </Card>
              ) : viewMode === 'card' ? (
                <div className='grid gap-4 md:grid-cols-2 lg:grid-cols-3'>
                  {packages.map((pkg) => (
                    <Card key={pkg.id}>
                      <CardHeader className='pb-2'>
                        <div className='flex items-start justify-between gap-2'>
                          <CardTitle className='text-base'>{pkg.name}</CardTitle>
                          <Badge variant={pkg.enabled ? 'default' : 'secondary'}>
                            {pkg.enabled ? '启用' : '停用'}
                          </Badge>
                        </div>
                        <CardDescription>{pkg.description || '无描述'}</CardDescription>
                      </CardHeader>
                      <CardContent className='space-y-2 text-xs'>
                        <div className='flex flex-wrap gap-1'>
                          {pkg.bind_all_nodes && (
                            <Badge variant='outline' className='text-[10px]'>
                              全部节点
                            </Badge>
                          )}
                          {pkg.bill_landing_nodes && (
                            <Badge variant='secondary' className='text-[10px]'>
                              落地计费
                            </Badge>
                          )}
                          {pkg.natural_day_renew && (
                            <Badge variant='secondary' className='text-[10px]'>
                              自然日续期
                            </Badge>
                          )}
                          {tplCount(pkg) > 0 && (
                            <Badge variant='outline' className='text-[10px]'>
                              专属模板×{tplCount(pkg)}
                            </Badge>
                          )}
                          {(pkg.allowed_forward_chains?.length ?? 0) > 0 && (
                            <Badge variant='outline' className='text-[10px]'>
                              转发链×{pkg.allowed_forward_chains!.length}
                            </Badge>
                          )}
                        </div>
                        <div className='flex justify-between'>
                          <span className='text-muted-foreground'>流量 / 计费</span>
                          <span className='font-medium'>
                            {pkg.traffic_limit_bytes > 0
                              ? formatBytes(pkg.traffic_limit_bytes)
                              : '无限'}{' '}
                            ({pkg.billing_direction === 'both' ? '双向×2' : '单向×1'})
                          </span>
                        </div>
                        <div className='flex justify-between'>
                          <span className='text-muted-foreground'>周期 / 重置</span>
                          <span>
                            {pkg.duration_days > 0 ? `${pkg.duration_days}天` : '永久'} ·{' '}
                            {pkg.reset_mode}
                          </span>
                        </div>
                        <div className='flex justify-between'>
                          <span className='text-muted-foreground'>限速 / 在线 IP</span>
                          <span>
                            {pkg.speed_limit_mbps > 0 ? `${pkg.speed_limit_mbps} Mbps` : '不限'} /{' '}
                            {pkg.online_ip_limit > 0
                              ? `${pkg.online_ip_limit} (${pkg.ip_exceed_action})`
                              : '不限'}
                          </span>
                        </div>
                        <div className='flex gap-1.5 pt-2'>
                          <Button
                            size='sm'
                            variant='outline'
                            className='flex-1'
                            onClick={() => setNodesPkg(pkg)}
                          >
                            <ListTree className='mr-1 size-3.5' />
                            节点与倍率
                          </Button>
                          <Button
                            size='icon'
                            variant='ghost'
                            onClick={() => {
                              setEditingPkg(pkg)
                              setPkgDialogOpen(true)
                            }}
                          >
                            <Pencil className='size-4' />
                          </Button>
                          <Button
                            size='icon'
                            variant='ghost'
                            onClick={() => deletePkgMutation.mutate(pkg.id)}
                          >
                            <Trash2 className='text-destructive size-4' />
                          </Button>
                        </div>
                      </CardContent>
                    </Card>
                  ))}
                </div>
              ) : (
                <Card>
                  <CardContent className='p-0'>
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>套餐名称</TableHead>
                          <TableHead>流量 / 计费</TableHead>
                          <TableHead>周期 / 续期</TableHead>
                          <TableHead>限速 / 在线 IP</TableHead>
                          <TableHead>扩展策略</TableHead>
                          <TableHead>状态</TableHead>
                          <TableHead className='text-right'>操作</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {packages.map((pkg) => (
                          <TableRow key={pkg.id}>
                            <TableCell>
                              <div className='font-medium'>{pkg.name}</div>
                              <div className='text-muted-foreground max-w-xs truncate text-xs'>
                                {pkg.description || '—'}
                              </div>
                            </TableCell>
                            <TableCell className='text-xs'>
                              <div>
                                {pkg.traffic_limit_bytes > 0
                                  ? formatBytes(pkg.traffic_limit_bytes)
                                  : '无限'}
                              </div>
                              <div className='text-muted-foreground'>
                                {pkg.billing_direction === 'both' ? '双向×2' : '单向×1'}
                              </div>
                            </TableCell>
                            <TableCell className='text-xs'>
                              <div>
                                {pkg.duration_days > 0 ? `${pkg.duration_days}天` : '永久'}
                              </div>
                              <div className='text-muted-foreground'>
                                {pkg.reset_mode}
                                {pkg.natural_day_renew ? ' · 自然日' : ''}
                              </div>
                            </TableCell>
                            <TableCell className='text-xs'>
                              <div>
                                {pkg.speed_limit_mbps > 0 ? `${pkg.speed_limit_mbps} Mbps` : '不限'}
                              </div>
                              <div className='text-muted-foreground'>
                                IP:{' '}
                                {pkg.online_ip_limit > 0
                                  ? `${pkg.online_ip_limit} (${pkg.ip_exceed_action})`
                                  : '不限'}
                              </div>
                            </TableCell>
                            <TableCell>
                              <div className='flex flex-wrap gap-1'>
                                {pkg.bind_all_nodes && (
                                  <Badge variant='outline' className='text-[10px]'>
                                    全部节点
                                  </Badge>
                                )}
                                {pkg.bill_landing_nodes && (
                                  <Badge variant='secondary' className='text-[10px]'>
                                    落地计费
                                  </Badge>
                                )}
                                {tplCount(pkg) > 0 && (
                                  <Badge variant='outline' className='text-[10px]'>
                                    模板×{tplCount(pkg)}
                                  </Badge>
                                )}
                              </div>
                            </TableCell>
                            <TableCell>
                              <Badge variant={pkg.enabled ? 'default' : 'secondary'}>
                                {pkg.enabled ? '启用' : '停用'}
                              </Badge>
                            </TableCell>
                            <TableCell className='text-right'>
                              <div className='flex justify-end gap-1'>
                                <Button
                                  size='sm'
                                  variant='outline'
                                  className='h-7 text-xs'
                                  onClick={() => setNodesPkg(pkg)}
                                >
                                  节点与倍率
                                </Button>
                                <Button
                                  size='icon'
                                  variant='ghost'
                                  className='h-7 w-7'
                                  onClick={() => {
                                    setEditingPkg(pkg)
                                    setPkgDialogOpen(true)
                                  }}
                                >
                                  <Pencil className='size-3.5' />
                                </Button>
                                <Button
                                  size='icon'
                                  variant='ghost'
                                  className='h-7 w-7'
                                  onClick={() => deletePkgMutation.mutate(pkg.id)}
                                >
                                  <Trash2 className='text-destructive size-3.5' />
                                </Button>
                              </div>
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </CardContent>
                </Card>
              )}
            </TabsContent>

            <TabsContent value='carpool' className='space-y-4'>
              <div className='flex flex-wrap items-center justify-between gap-2'>
                <Input
                  placeholder='按用户名筛选拼车实例...'
                  value={userFilter}
                  onChange={(e) => setUserFilter(e.target.value)}
                  className='max-w-xs'
                />
                <Button
                  size='sm'
                  onClick={() => {
                    setBindPkgId(packages[0] ? String(packages[0].id) : '')
                    setBindOpen(true)
                  }}
                >
                  <Layers className='mr-1.5 size-4' />
                  绑定新拼车套餐
                </Button>
              </div>
              <Card>
                <CardContent className='p-0'>
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>用户 / 标签</TableHead>
                        <TableHead>套餐 / 独立凭据</TableHead>
                        <TableHead>用量 / 限额</TableHead>
                        <TableHead>到期 / 状态</TableHead>
                        <TableHead className='text-right'>操作</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {userPackages.length === 0 ? (
                        <TableRow>
                          <TableCell colSpan={5} className='text-muted-foreground py-8 text-center'>
                            暂无用户套餐实例。
                          </TableCell>
                        </TableRow>
                      ) : (
                        userPackages.map((up) => {
                          const pct =
                            up.effective_limit_bytes > 0
                              ? Math.min(100, (up.traffic_billed / up.effective_limit_bytes) * 100)
                              : 0
                          return (
                            <TableRow key={up.id}>
                              <TableCell>
                                <div className='font-medium'>{up.username}</div>
                                <div className='text-muted-foreground text-xs'>{up.label}</div>
                              </TableCell>
                              <TableCell>
                                <div className='text-sm'>{up.package_name || `#${up.package_id}`}</div>
                                <div className='text-muted-foreground font-mono text-[11px]'>
                                  {up.credential_email}
                                </div>
                              </TableCell>
                              <TableCell className='min-w-[160px]'>
                                <div className='font-mono text-xs'>
                                  {formatBytes(up.traffic_billed)} /{' '}
                                  {up.effective_limit_bytes > 0
                                    ? formatBytes(up.effective_limit_bytes)
                                    : '无限'}
                                </div>
                                <Progress value={pct} max={100} className='mt-1 h-1.5' />
                              </TableCell>
                              <TableCell>
                                <div className='flex items-center gap-2'>
                                  <Badge variant={statusVariant(up.status)}>{up.status}</Badge>
                                  <span className='text-xs'>{formatDateShort(up.expires_at)}</span>
                                </div>
                              </TableCell>
                              <TableCell className='text-right'>
                                <div className='flex justify-end gap-1'>
                                  <Button
                                    size='sm'
                                    variant='outline'
                                    onClick={() => setRenewTarget(up)}
                                  >
                                    <RefreshCw className='mr-1 size-3.5' />
                                    续期
                                  </Button>
                                  <Button
                                    size='sm'
                                    variant='ghost'
                                    onClick={() => {
                                      setOverrideTarget(up)
                                      setOvSpeed(String(up.speed_override_mbps))
                                      setOvIP(String(up.online_ip_override))
                                      setOvStatus(up.status)
                                    }}
                                  >
                                    覆写
                                  </Button>
                                  <Button
                                    size='icon'
                                    variant='ghost'
                                    onClick={() => deleteUPMutation.mutate(up.id)}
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
                </CardContent>
              </Card>
            </TabsContent>

            <TabsContent value='speedmonitor'>
              <SpeedMonitorPanel packages={packages} />
            </TabsContent>
          </Tabs>
        </TabsContent>

        {/* Shared Packages (ECDH Federation) Tab */}
        <TabsContent value='shared' className='-mx-4'>
          <FederationConsole />
        </TabsContent>
      </Tabs>

      <PackageFormDialog
        open={pkgDialogOpen}
        onOpenChange={setPkgDialogOpen}
        pkg={editingPkg}
        allPackages={packages}
        onSaved={() => void queryClient.invalidateQueries({ queryKey: ['admin-packages'] })}
      />

      <PackageNodesDialog
        open={Boolean(nodesPkg)}
        onOpenChange={(open) => {
          if (!open) setNodesPkg(null)
        }}
        pkg={nodesPkg}
        onSaved={() => void queryClient.invalidateQueries({ queryKey: ['admin-packages'] })}
      />

      {/* Bind User Package Dialog */}
      <Dialog open={bindOpen} onOpenChange={setBindOpen}>
        <DialogContent className='sm:max-w-md'>
          <DialogHeader>
            <DialogTitle>为用户绑定拼车套餐实例</DialogTitle>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'>
              <Label>用户名 *</Label>
              <Input value={bindUsername} onChange={(e) => setBindUsername(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>套餐模板 *</Label>
              <Select value={bindPkgId} onValueChange={setBindPkgId}>
                <SelectTrigger>
                  <SelectValue placeholder='选择套餐' />
                </SelectTrigger>
                <SelectContent>
                  {packages.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='grid grid-cols-2 gap-2'>
              <div className='space-y-1'>
                <Label>实例标签</Label>
                <Input value={bindLabel} onChange={(e) => setBindLabel(e.target.value)} />
              </div>
              <div className='space-y-1'>
                <Label>天数 (留空按套餐)</Label>
                <Input
                  type='number'
                  value={bindDays}
                  onChange={(e) => setBindDays(e.target.value)}
                />
              </div>
              <div className='space-y-1'>
                <Label>独立配额 GiB (0=继承)</Label>
                <Input
                  type='number'
                  value={bindLimitGiB}
                  onChange={(e) => setBindLimitGiB(e.target.value)}
                />
              </div>
              <div className='space-y-1'>
                <Label>限速覆写 (-1继承/0不限)</Label>
                <Input
                  type='number'
                  value={bindSpeed}
                  onChange={(e) => setBindSpeed(e.target.value)}
                />
              </div>
              <div className='space-y-1'>
                <Label>在线 IP 覆写 (-1继承)</Label>
                <Input type='number' value={bindIP} onChange={(e) => setBindIP(e.target.value)} />
              </div>
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setBindOpen(false)}>
              取消
            </Button>
            <Button
              disabled={!bindUsername.trim() || !bindPkgId || bindMutation.isPending}
              onClick={() => bindMutation.mutate()}
            >
              绑定
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Renew Dialog */}
      <Dialog open={Boolean(renewTarget)} onOpenChange={(o) => !o && setRenewTarget(null)}>
        <DialogContent className='sm:max-w-sm'>
          <DialogHeader>
            <DialogTitle>一键续期 — {renewTarget?.username}</DialogTitle>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'>
              <Label>增加天数</Label>
              <Input
                type='number'
                value={renewDays}
                onChange={(e) => setRenewDays(e.target.value)}
              />
            </div>
            <div className='space-y-1'>
              <Label>追加流量 (GiB)</Label>
              <Input
                type='number'
                value={renewAddGiB}
                onChange={(e) => setRenewAddGiB(e.target.value)}
              />
            </div>
            <div className='flex items-center gap-2'>
              <Switch
                checked={renewResetUsage}
                onCheckedChange={setRenewResetUsage}
                id='renew-reset'
              />
              <Label htmlFor='renew-reset'>同时清零已用流量</Label>
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setRenewTarget(null)}>
              取消
            </Button>
            <Button disabled={renewMutation.isPending} onClick={() => renewMutation.mutate()}>
              确认续期
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Override Dialog */}
      <Dialog open={Boolean(overrideTarget)} onOpenChange={(o) => !o && setOverrideTarget(null)}>
        <DialogContent className='sm:max-w-sm'>
          <DialogHeader>
            <DialogTitle>覆写实例策略 — {overrideTarget?.username}</DialogTitle>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'>
              <Label>状态</Label>
              <Select value={ovStatus} onValueChange={(v) => setOvStatus(v as PackageStatus)}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='active'>active</SelectItem>
                  <SelectItem value='disabled'>disabled</SelectItem>
                  <SelectItem value='expired'>expired</SelectItem>
                  <SelectItem value='exhausted'>exhausted</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1'>
              <Label>限速 Mbps (-1继承 / 0不限)</Label>
              <Input type='number' value={ovSpeed} onChange={(e) => setOvSpeed(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>在线 IP (-1继承 / 0不限)</Label>
              <Input type='number' value={ovIP} onChange={(e) => setOvIP(e.target.value)} />
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setOverrideTarget(null)}>
              取消
            </Button>
            <Button disabled={overrideMutation.isPending} onClick={() => overrideMutation.mutate()}>
              保存
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

function UserPackagesView() {
  const queryClient = useQueryClient()
  const [redeemCode, setRedeemCode] = useState('')
  const [selectedUPId, setSelectedUPId] = useState<string>('new')
  const [bundleModal, setBundleModal] = useState<SubscriptionBundle | null>(null)

  const { data: myPackages = [] } = useQuery({
    queryKey: ['my-packages'],
    queryFn: listMyPackages,
  })

  const redeemMutation = useMutation({
    mutationFn: () =>
      redeemUserCode({
        code: redeemCode.trim(),
        user_package_id: selectedUPId === 'new' ? undefined : Number(selectedUPId),
      }),
    onSuccess: (res) => {
      toast.success(`兑换成功 (${res.purpose})！套餐已即时更新`)
      setRedeemCode('')
      void queryClient.invalidateQueries({ queryKey: ['my-packages'] })
    },
    onError: handleServerError,
  })

  const handleViewNodes = async (id: number) => {
    try {
      const bundle = await getMyPackageNodes(id)
      setBundleModal(bundle)
    } catch (err) {
      handleServerError(err)
    }
  }

  return (
    <div className='space-y-6'>
      {/* Self-service redeem code card */}
      <Card>
        <CardHeader>
          <CardTitle className='flex items-center gap-2 text-base'>
            <Ticket className='text-primary size-4' />
            兑换码自助续期 / 绑定新套餐
          </CardTitle>
        </CardHeader>
        <CardContent className='flex flex-wrap gap-3'>
          <Input
            placeholder='请输入兑换码...'
            value={redeemCode}
            onChange={(e) => setRedeemCode(e.target.value)}
            className='max-w-sm font-mono'
          />
          <Select value={selectedUPId} onValueChange={setSelectedUPId}>
            <SelectTrigger className='w-56'>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value='new'>绑定为新套餐实例</SelectItem>
              {myPackages.map((up) => (
                <SelectItem key={up.id} value={String(up.id)}>
                  续期: {up.label} ({up.package_name || `#${up.package_id}`})
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Button
            disabled={!redeemCode.trim() || redeemMutation.isPending}
            onClick={() => redeemMutation.mutate()}
          >
            {redeemMutation.isPending ? '兑换中...' : '立即兑换'}
          </Button>
        </CardContent>
      </Card>

      {/* My packages grid */}
      <div className='grid gap-4 md:grid-cols-2 lg:grid-cols-3'>
        {myPackages.length === 0 ? (
          <Card className='md:col-span-2 lg:col-span-3'>
            <CardContent className='text-muted-foreground py-12 text-center text-sm'>
              您当前暂未绑定任何套餐，可使用上方兑换码激活。
            </CardContent>
          </Card>
        ) : (
          myPackages.map((up) => {
            const pct =
              up.effective_limit_bytes > 0
                ? Math.min(100, (up.traffic_billed / up.effective_limit_bytes) * 100)
                : 0
            return (
              <Card key={up.id}>
                <CardHeader className='pb-2'>
                  <div className='flex items-center justify-between'>
                    <CardTitle className='text-base'>{up.package_name || up.label}</CardTitle>
                    <Badge variant={statusVariant(up.status)}>{up.status}</Badge>
                  </div>
                  <CardDescription>{up.label}</CardDescription>
                </CardHeader>
                <CardContent className='space-y-3 text-xs'>
                  <div className='space-y-1'>
                    <div className='flex justify-between'>
                      <span>已用 / 配额</span>
                      <span className='font-mono'>
                        {formatBytes(up.traffic_billed)} /{' '}
                        {up.effective_limit_bytes > 0
                          ? formatBytes(up.effective_limit_bytes)
                          : '无限'}
                      </span>
                    </div>
                    <Progress value={pct} max={100} />
                  </div>
                  <div className='flex justify-between'>
                    <span className='text-muted-foreground'>到期日期</span>
                    <span>{formatDateShort(up.expires_at)}</span>
                  </div>
                  <div className='flex justify-between'>
                    <span className='text-muted-foreground'>下次重置</span>
                    <span>{formatDateShort(up.cycle_reset_at)}</span>
                  </div>
                  <Button
                    size='sm'
                    variant='outline'
                    className='w-full'
                    onClick={() => void handleViewNodes(up.id)}
                  >
                    查看可用节点列表
                  </Button>
                </CardContent>
              </Card>
            )
          })
        )}
      </div>

      <Dialog open={Boolean(bundleModal)} onOpenChange={(o) => !o && setBundleModal(null)}>
        <DialogContent className='max-h-[80vh] overflow-auto sm:max-w-3xl'>
          <DialogHeader>
            <DialogTitle>套餐有效节点 ({bundleModal?.nodes.length ?? 0})</DialogTitle>
          </DialogHeader>
          {bundleModal?.notice && (
            <div className='rounded-md bg-amber-500/10 p-3 text-xs text-amber-500'>
              {bundleModal.notice}
            </div>
          )}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>节点名称</TableHead>
                <TableHead>协议</TableHead>
                <TableHead>地址 / 端口</TableHead>
                <TableHead>倍率</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {(bundleModal?.nodes ?? []).map((n) => (
                <TableRow key={n.inbound_id}>
                  <TableCell className='font-medium'>{n.name}</TableCell>
                  <TableCell>
                    <Badge variant='outline' className='font-mono text-xs'>
                      {n.protocol}/{n.transport}/{n.security}
                    </Badge>
                  </TableCell>
                  <TableCell className='font-mono text-xs'>
                    {n.server_host}:{n.port}
                  </TableCell>
                  <TableCell>×{n.multiplier}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </DialogContent>
      </Dialog>
    </div>
  )
}
