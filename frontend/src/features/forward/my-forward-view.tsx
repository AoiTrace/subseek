import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowRightLeft, Pencil, Plus, ShieldAlert, Trash2 } from 'lucide-react'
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
  Dialog,
  DialogContent,
  DialogDescription,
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
import {
  createUserForwardRule,
  deleteUserForwardRule,
  formatBytes,
  formatPortRange,
  getUserForwardQuota,
  listUserForwardRules,
  realIPLabel,
  updateUserForwardRule,
} from './api'
import type { ForwardProtocol, RuleRecord } from './types'

export function MyForwardView() {
  const queryClient = useQueryClient()
  const [dialogOpen, setDialogOpen] = useState(false)
  const [editingRule, setEditingRule] = useState<RuleRecord | null>(null)
  const [selectedPkgId, setSelectedPkgId] = useState('')
  const [selectedChainId, setSelectedChainId] = useState('')
  const [listenPort, setListenPort] = useState('')
  const [portEnd, setPortEnd] = useState('')
  const [targetHost, setTargetHost] = useState('')
  const [targetPort, setTargetPort] = useState('443')
  const [targetPortEnd, setTargetPortEnd] = useState('')
  const [protocol, setProtocol] = useState<ForwardProtocol>('both')
  const [remark, setRemark] = useState('')

  const { data: quota } = useQuery({
    queryKey: ['my-forward-quota'],
    queryFn: getUserForwardQuota,
  })
  const { data: rules = [] } = useQuery({
    queryKey: ['my-forward-rules'],
    queryFn: listUserForwardRules,
  })

  const eligiblePackages = (quota?.packages ?? []).filter(
    (p) => p.status === 'active' && p.allow_self_forward
  )
  const authorizedChains = quota?.authorized_chains ?? []

  const packageLabelById = new Map<number, string>()
  for (const p of quota?.packages ?? []) {
    packageLabelById.set(p.user_package_id, p.label || p.package_name || `#${p.user_package_id}`)
  }

  const resetForm = () => {
    setTargetHost('')
    setTargetPort('443')
    setListenPort('')
    setPortEnd('')
    setTargetPortEnd('')
    setProtocol('both')
    setRemark('')
  }

  const createMutation = useMutation({
    mutationFn: () =>
      createUserForwardRule({
        chain_id: selectedChainId || authorizedChains[0]?.id || '',
        user_package_id: Number(selectedPkgId || eligiblePackages[0]?.user_package_id || 0),
        listen_port: listenPort ? Number(listenPort) : undefined,
        port_end: portEnd ? Number(portEnd) : undefined,
        target_host: targetHost.trim(),
        target_port: Number(targetPort),
        target_port_end: targetPortEnd ? Number(targetPortEnd) : undefined,
        protocol,
        remark: remark.trim() || undefined,
      }),
    onSuccess: (created) => {
      toast.success(`转发规则已创建（入口端口 ${formatPortRange(created.listen_port, created.port_end)}）`)
      setDialogOpen(false)
      setEditingRule(null)
      resetForm()
      void queryClient.invalidateQueries({ queryKey: ['my-forward-rules'] })
      void queryClient.invalidateQueries({ queryKey: ['my-forward-quota'] })
    },
    onError: handleServerError,
  })

  const updateMutation = useMutation({
    mutationFn: () => {
      if (!editingRule) throw new Error('no rule selected')
      return updateUserForwardRule(editingRule.id, {
        chain_id: selectedChainId || editingRule.chain_id,
        user_package_id: Number(selectedPkgId || editingRule.user_package_id),
        listen_port: listenPort ? Number(listenPort) : editingRule.listen_port,
        port_end: portEnd ? Number(portEnd) : undefined,
        target_host: targetHost.trim(),
        target_port: Number(targetPort),
        target_port_end: targetPortEnd ? Number(targetPortEnd) : undefined,
        protocol,
        enabled: editingRule.enabled,
        remark: remark.trim(),
      })
    },
    onSuccess: () => {
      toast.success('转发规则已更新')
      setDialogOpen(false)
      setEditingRule(null)
      resetForm()
      void queryClient.invalidateQueries({ queryKey: ['my-forward-rules'] })
      void queryClient.invalidateQueries({ queryKey: ['my-forward-quota'] })
    },
    onError: handleServerError,
  })

  const toggleMutation = useMutation({
    mutationFn: (rule: RuleRecord) =>
      updateUserForwardRule(rule.id, {
        chain_id: rule.chain_id,
        user_package_id: rule.user_package_id,
        listen_port: rule.listen_port,
        port_end: rule.port_end || undefined,
        target_host: rule.target_host,
        target_port: rule.target_port,
        target_port_end: rule.target_port_end || undefined,
        protocol: rule.protocol,
        enabled: !rule.enabled,
        remark: rule.remark,
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['my-forward-rules'] })
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: deleteUserForwardRule,
    onSuccess: () => {
      toast.success('规则已删除')
      void queryClient.invalidateQueries({ queryKey: ['my-forward-rules'] })
      void queryClient.invalidateQueries({ queryKey: ['my-forward-quota'] })
    },
    onError: handleServerError,
  })

  const openCreate = () => {
    setEditingRule(null)
    resetForm()
    setSelectedPkgId(String(eligiblePackages[0]?.user_package_id ?? ''))
    setSelectedChainId(authorizedChains[0]?.id ?? '')
    setDialogOpen(true)
  }

  const openEdit = (rule: RuleRecord) => {
    setEditingRule(rule)
    setSelectedPkgId(String(rule.user_package_id))
    setSelectedChainId(rule.chain_id)
    setListenPort(rule.listen_port ? String(rule.listen_port) : '')
    setPortEnd(rule.port_end ? String(rule.port_end) : '')
    setTargetHost(rule.target_host)
    setTargetPort(String(rule.target_port))
    setTargetPortEnd(rule.target_port_end ? String(rule.target_port_end) : '')
    setProtocol(rule.protocol)
    setRemark(rule.remark || '')
    setDialogOpen(true)
  }

  const isSaving = createMutation.isPending || updateMutation.isPending

  return (
    <div className='mx-auto w-full max-w-6xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
      <div className='flex flex-wrap items-start justify-between gap-4'>
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
            <ArrowRightLeft className='text-primary size-6' />
            我的自助转发工作台
          </h1>
          <p className='text-muted-foreground text-sm'>
            在套餐授权配额内自助创建入口端口转发规则，流量按套餐转发倍率实时计费。
          </p>
        </div>
        <Button
          disabled={eligiblePackages.length === 0 || authorizedChains.length === 0}
          onClick={openCreate}
        >
          <Plus className='mr-1.5 size-4' />
          新建转发规则
        </Button>
      </div>

      <div className='grid gap-4 md:grid-cols-2 lg:grid-cols-3'>
        {(quota?.packages ?? []).length === 0 ? (
          <Card className='md:col-span-2 lg:col-span-3'>
            <CardContent className='text-muted-foreground py-8 text-center text-sm'>
              当前账号暂无绑定套餐，请联系管理员开通包含自助转发权限的套餐。
            </CardContent>
          </Card>
        ) : (
          (quota?.packages ?? []).map((pkg) => {
            const trafficPct =
              pkg.traffic_limit_bytes > 0
                ? Math.min(100, Math.round((pkg.traffic_billed / pkg.traffic_limit_bytes) * 100))
                : 0
            const rulePct =
              pkg.max_forward_rules > 0
                ? Math.min(100, Math.round((pkg.used_forward_rules / pkg.max_forward_rules) * 100))
                : 0
            return (
              <Card key={pkg.user_package_id}>
                <CardHeader className='pb-3'>
                  <div className='flex items-center justify-between gap-2'>
                    <CardTitle className='truncate text-base'>
                      {pkg.label || pkg.package_name}
                    </CardTitle>
                    <Badge variant='default' className='font-mono'>
                      {pkg.forward_multiplier.toFixed(1)}x
                    </Badge>
                  </div>
                  <CardDescription className='flex items-center gap-2'>
                    <Badge variant={pkg.status === 'active' ? 'outline' : 'destructive'}>
                      {pkg.status}
                    </Badge>
                    {!pkg.allow_self_forward && <Badge variant='secondary'>未开通自助转发</Badge>}
                    {pkg.speed_limit_mbps > 0 && (
                      <span className='font-mono text-xs'>限速 {pkg.speed_limit_mbps} Mbps</span>
                    )}
                  </CardDescription>
                </CardHeader>
                <CardContent className='space-y-3 text-xs'>
                  <div className='space-y-1'>
                    <div className='flex justify-between'>
                      <span className='text-muted-foreground'>规则配额</span>
                      <span className='font-mono'>
                        {pkg.used_forward_rules} / {pkg.max_forward_rules > 0 ? pkg.max_forward_rules : '∞'}
                      </span>
                    </div>
                    <Progress value={rulePct} className='h-1.5' />
                  </div>
                  <div className='space-y-1'>
                    <div className='flex justify-between'>
                      <span className='text-muted-foreground'>套餐流量</span>
                      <span className='font-mono'>
                        {formatBytes(pkg.traffic_billed)} /{' '}
                        {pkg.traffic_limit_bytes > 0 ? formatBytes(pkg.traffic_limit_bytes) : '不限'}
                      </span>
                    </div>
                    <Progress value={trafficPct} className='h-1.5' />
                  </div>
                </CardContent>
              </Card>
            )
          })
        )}
      </div>

      <div className='bg-amber-500/10 border-amber-500/30 text-amber-800 dark:text-amber-200 flex items-start gap-2 rounded-md border px-3 py-2 text-xs'>
        <ShieldAlert className='mt-0.5 size-4 shrink-0' />
        <span>
          安全策略：目标地址严禁填写内网、回环（127.0.0.1 / ::1）、云元数据（169.254.169.254）或主控保留端口；域名解析至私网段将被自动拦截。
        </span>
      </div>

      <Card>
        <CardHeader>
          <CardTitle className='text-base'>我的转发规则 ({rules.length})</CardTitle>
        </CardHeader>
        <CardContent>
          <div className='rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>备注 / 入口链</TableHead>
                  <TableHead>监听 → 目标</TableHead>
                  <TableHead>协议 / 透传</TableHead>
                  <TableHead>已用 / 计费流量</TableHead>
                  <TableHead>启停</TableHead>
                  <TableHead className='text-right'>操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rules.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={6} className='text-muted-foreground py-8 text-center text-sm'>
                      尚未创建自助转发规则
                    </TableCell>
                  </TableRow>
                ) : (
                  rules.map((r) => (
                    <TableRow key={r.id}>
                      <TableCell className='text-xs'>
                        <div className='flex flex-wrap items-center gap-1.5 font-medium'>
                          <span>{r.remark || r.id}</span>
                          {r.user_package_id > 0 && (
                            <Badge variant='secondary' className='text-[10px]'>
                              {packageLabelById.get(r.user_package_id) || `套餐 #${r.user_package_id}`}
                            </Badge>
                          )}
                        </div>
                        <div className='text-muted-foreground'>{r.chain_name || r.chain_id}</div>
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
                        </div>
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        <div>{formatBytes(r.traffic_up + r.traffic_down)}</div>
                        <div className='text-muted-foreground'>
                          计费 {formatBytes(r.billed_bytes)}
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className='flex items-center gap-2'>
                          <Switch
                            checked={r.enabled}
                            disabled={toggleMutation.isPending}
                            onCheckedChange={() => toggleMutation.mutate(r)}
                          />
                          {!r.enabled && r.status_reason && (
                            <Badge variant='destructive' className='text-[10px]'>
                              {r.status_reason}
                            </Badge>
                          )}
                        </div>
                      </TableCell>
                      <TableCell className='text-right'>
                        <div className='inline-flex items-center justify-end gap-1'>
                          <Button
                            size='icon'
                            variant='ghost'
                            aria-label='编辑规则'
                            title='编辑'
                            onClick={() => openEdit(r)}
                          >
                            <Pencil className='size-4' />
                          </Button>
                          <Button
                            size='icon'
                            variant='ghost'
                            aria-label='删除规则'
                            title='删除'
                            onClick={() => deleteMutation.mutate(r.id)}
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
          </div>
        </CardContent>
      </Card>

      <Dialog
        open={dialogOpen}
        onOpenChange={(open) => {
          setDialogOpen(open)
          if (!open) setEditingRule(null)
        }}
      >
        <DialogContent className='sm:max-w-lg'>
          <DialogHeader>
            <DialogTitle>{editingRule ? '编辑自助转发规则' : '创建自助转发规则'}</DialogTitle>
            <DialogDescription>
              {editingRule
                ? '可切换绑定套餐（校验目标套餐配额与授权入口链）、调整目标地址、端口或备注。'
                : '入口监听端口留空时将自动分配空闲端口，带宽上限与流量倍率自动跟随所选套餐。'}
            </DialogDescription>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='grid gap-3 sm:grid-cols-2'>
              <div className='space-y-1.5'>
                <Label className='text-xs'>使用套餐</Label>
                <Select value={selectedPkgId} onValueChange={setSelectedPkgId}>
                  <SelectTrigger>
                    <SelectValue placeholder='选择套餐' />
                  </SelectTrigger>
                  <SelectContent>
                    {eligiblePackages.map((p) => (
                      <SelectItem key={p.user_package_id} value={String(p.user_package_id)}>
                        {p.label || p.package_name} ({p.forward_multiplier.toFixed(1)}x)
                      </SelectItem>
                    ))}
                    {editingRule &&
                      !eligiblePackages.some((p) => p.user_package_id === editingRule.user_package_id) && (
                        <SelectItem value={String(editingRule.user_package_id)}>
                          {packageLabelById.get(editingRule.user_package_id) ||
                            `套餐 #${editingRule.user_package_id}`}
                        </SelectItem>
                      )}
                  </SelectContent>
                </Select>
              </div>
              <div className='space-y-1.5'>
                <Label className='text-xs'>授权入口链</Label>
                <Select value={selectedChainId} onValueChange={setSelectedChainId}>
                  <SelectTrigger>
                    <SelectValue placeholder='选择入口链' />
                  </SelectTrigger>
                  <SelectContent>
                    {authorizedChains.map((c) => (
                      <SelectItem key={c.id} value={c.id}>
                        {c.name} ({c.entry_host})
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>
            <div className='grid gap-3 sm:grid-cols-3'>
              <div className='space-y-1.5 sm:col-span-2'>
                <Label className='text-xs'>目标地址（公网 IP / 域名）</Label>
                <Input
                  value={targetHost}
                  onChange={(e) => setTargetHost(e.target.value)}
                  placeholder='93.184.216.34'
                />
              </div>
              <div className='space-y-1.5'>
                <Label className='text-xs'>协议</Label>
                <Select value={protocol} onValueChange={(v) => setProtocol(v as ForwardProtocol)}>
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='both'>TCP + UDP</SelectItem>
                    <SelectItem value='tcp'>TCP</SelectItem>
                    <SelectItem value='udp'>UDP</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
            <div className='grid gap-3 sm:grid-cols-4'>
              <div className='space-y-1.5'>
                <Label className='text-xs'>入口端口(可空)</Label>
                <Input
                  type='number'
                  placeholder='自动'
                  value={listenPort}
                  onChange={(e) => setListenPort(e.target.value)}
                />
              </div>
              <div className='space-y-1.5'>
                <Label className='text-xs'>入口结束</Label>
                <Input
                  type='number'
                  placeholder='可选'
                  value={portEnd}
                  onChange={(e) => setPortEnd(e.target.value)}
                />
              </div>
              <div className='space-y-1.5'>
                <Label className='text-xs'>目标端口</Label>
                <Input
                  type='number'
                  value={targetPort}
                  onChange={(e) => setTargetPort(e.target.value)}
                />
              </div>
              <div className='space-y-1.5'>
                <Label className='text-xs'>目标结束</Label>
                <Input
                  type='number'
                  placeholder='可选'
                  value={targetPortEnd}
                  onChange={(e) => setTargetPortEnd(e.target.value)}
                />
              </div>
            </div>
            <div className='space-y-1.5'>
              <Label className='text-xs'>备注（可选）</Label>
              <Input
                value={remark}
                onChange={(e) => setRemark(e.target.value)}
                placeholder='例如：美西游戏加速'
              />
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setDialogOpen(false)}>
              取消
            </Button>
            <Button
              disabled={!targetHost.trim() || !targetPort || isSaving}
              onClick={() => (editingRule ? updateMutation.mutate() : createMutation.mutate())}
            >
              {isSaving
                ? editingRule
                  ? '保存中...'
                  : '创建中...'
                : editingRule
                  ? '保存修改'
                  : '确认创建'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
