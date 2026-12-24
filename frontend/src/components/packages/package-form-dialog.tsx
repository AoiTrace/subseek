import { useEffect, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  bytesToGiB,
  createAdminPackage,
  gibToBytes,
  updateAdminPackage,
} from '@/lib/subseek-api'
import type {
  BillingDirection,
  IPExceedAction,
  PackageRecord,
  ResetMode,
} from '@/lib/subseek-types'
import { Button } from '@/components/ui/button'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'

interface PackageFormDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  pkg: PackageRecord | null
  allPackages: PackageRecord[]
  onSaved: () => void
}

export function PackageFormDialog({
  open,
  onOpenChange,
  pkg,
  allPackages,
  onSaved,
}: PackageFormDialogProps) {
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [trafficGiB, setTrafficGiB] = useState('100')
  const [billingDirection, setBillingDirection] = useState<BillingDirection>('both')
  const [durationDays, setDurationDays] = useState('30')
  const [resetMode, setResetMode] = useState<ResetMode>('bind_day')
  const [resetDay, setResetDay] = useState('1')
  const [speedLimitMbps, setSpeedLimitMbps] = useState('0')
  const [deviceLimit, setDeviceLimit] = useState('0')
  const [onlineIPLimit, setOnlineIPLimit] = useState('0')
  const [ipExceedAction, setIpExceedAction] = useState<IPExceedAction>('reject')
  const [fallbackPkgId, setFallbackPkgId] = useState('none')
  const [allowRoutedExit, setAllowRoutedExit] = useState(false)
  const [maxRoutedExits, setMaxRoutedExits] = useState('2')
  const [allowSelfForward, setAllowSelfForward] = useState(false)
  const [maxForwardRules, setMaxForwardRules] = useState('2')
  const [forwardMultiplier, setForwardMultiplier] = useState('1')
  const [enabled, setEnabled] = useState(true)
  const [sortOrder, setSortOrder] = useState('0')

  useEffect(() => {
    if (!open) return
    if (pkg) {
      setName(pkg.name)
      setDescription(pkg.description)
      setTrafficGiB(String(bytesToGiB(pkg.traffic_limit_bytes)))
      setBillingDirection(pkg.billing_direction)
      setDurationDays(String(pkg.duration_days))
      setResetMode(pkg.reset_mode)
      setResetDay(String(pkg.reset_day || 1))
      setSpeedLimitMbps(String(pkg.speed_limit_mbps || 0))
      setDeviceLimit(String(pkg.device_limit || 0))
      setOnlineIPLimit(String(pkg.online_ip_limit || 0))
      setIpExceedAction(pkg.ip_exceed_action || 'reject')
      setFallbackPkgId(pkg.fallback_package_id ? String(pkg.fallback_package_id) : 'none')
      setAllowRoutedExit(pkg.allow_routed_exit)
      setMaxRoutedExits(String(pkg.max_routed_exits || 0))
      setAllowSelfForward(pkg.allow_self_forward)
      setMaxForwardRules(String(pkg.max_forward_rules || 0))
      setForwardMultiplier(String(pkg.forward_multiplier || 1))
      setEnabled(pkg.enabled)
      setSortOrder(String(pkg.sort_order || 0))
    } else {
      setName('')
      setDescription('')
      setTrafficGiB('100')
      setBillingDirection('both')
      setDurationDays('30')
      setResetMode('bind_day')
      setResetDay('1')
      setSpeedLimitMbps('0')
      setDeviceLimit('0')
      setOnlineIPLimit('0')
      setIpExceedAction('reject')
      setFallbackPkgId('none')
      setAllowRoutedExit(false)
      setMaxRoutedExits('2')
      setAllowSelfForward(false)
      setMaxForwardRules('2')
      setForwardMultiplier('1')
      setEnabled(true)
      setSortOrder('0')
    }
  }, [open, pkg])

  const saveMutation = useMutation({
    mutationFn: async () => {
      const payload = {
        name: name.trim(),
        description: description.trim(),
        traffic_limit_bytes: gibToBytes(Number(trafficGiB) || 0),
        billing_direction: billingDirection,
        duration_days: Math.max(0, Number(durationDays) || 0),
        reset_mode: resetMode,
        reset_day: Math.min(28, Math.max(1, Number(resetDay) || 1)),
        speed_limit_mbps: Math.max(0, Number(speedLimitMbps) || 0),
        device_limit: Math.max(0, Number(deviceLimit) || 0),
        online_ip_limit: Math.max(0, Number(onlineIPLimit) || 0),
        ip_exceed_action: ipExceedAction,
        fallback_package_id: fallbackPkgId === 'none' ? null : Number(fallbackPkgId),
        allow_routed_exit: allowRoutedExit,
        max_routed_exits: Math.max(0, Number(maxRoutedExits) || 0),
        allow_self_forward: allowSelfForward,
        max_forward_rules: Math.max(0, Number(maxForwardRules) || 0),
        forward_multiplier: Number(forwardMultiplier) > 0 ? Number(forwardMultiplier) : 1,
        enabled,
        sort_order: Number(sortOrder) || 0,
      }
      if (pkg) {
        return updateAdminPackage(pkg.id, payload)
      }
      return createAdminPackage(payload)
    },
    onSuccess: () => {
      toast.success(pkg ? '套餐模板已更新' : '套餐模板已创建')
      onOpenChange(false)
      onSaved()
    },
    onError: handleServerError,
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='max-h-[90vh] overflow-y-auto sm:max-w-2xl'>
        <DialogHeader>
          <DialogTitle>{pkg ? '编辑套餐模板' : '新建套餐模板'}</DialogTitle>
          <DialogDescription>
            配置流量配额、单/双向计费、周期重置、默认限速/在线 IP 策略与到期降级备用套餐。
          </DialogDescription>
        </DialogHeader>

        <div className='grid gap-4 sm:grid-cols-2'>
          <div className='space-y-1.5 sm:col-span-2'>
            <Label htmlFor='pkg-name'>套餐名称 *</Label>
            <Input id='pkg-name' value={name} onChange={(e) => setName(e.target.value)} placeholder='例如: 轻量标准版 200G' />
          </div>
          <div className='space-y-1.5 sm:col-span-2'>
            <Label htmlFor='pkg-desc'>套餐描述</Label>
            <Textarea id='pkg-desc' rows={2} value={description} onChange={(e) => setDescription(e.target.value)} />
          </div>
          <div className='space-y-1.5'>
            <Label>流量配额 (GiB, 0=不限)</Label>
            <Input type='number' min={0} step='1' value={trafficGiB} onChange={(e) => setTrafficGiB(e.target.value)} />
          </div>
          <div className='space-y-1.5'>
            <Label>计费方向</Label>
            <Select value={billingDirection} onValueChange={(v) => setBillingDirection(v as BillingDirection)}>
              <SelectTrigger><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value='both'>双向计费 (上传+下载 ×2)</SelectItem>
                <SelectItem value='down'>单向计费 (仅下行 ×1)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label>有效天数 (0=永久)</Label>
            <Input type='number' min={0} value={durationDays} onChange={(e) => setDurationDays(e.target.value)} />
          </div>
          <div className='space-y-1.5'>
            <Label>周期重置模式</Label>
            <Select value={resetMode} onValueChange={(v) => setResetMode(v as ResetMode)}>
              <SelectTrigger><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value='bind_day'>按绑定日重置 (bind_day)</SelectItem>
                <SelectItem value='fixed_day'>按每月固定日重置 (fixed_day)</SelectItem>
                <SelectItem value='none'>不重置 (none)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          {resetMode === 'fixed_day' && (
            <div className='space-y-1.5'>
              <Label>固定重置日 (1-28)</Label>
              <Input type='number' min={1} max={28} value={resetDay} onChange={(e) => setResetDay(e.target.value)} />
            </div>
          )}
          <div className='space-y-1.5'>
            <Label>默认限速 (Mbps, 0=不限)</Label>
            <Input type='number' min={0} value={speedLimitMbps} onChange={(e) => setSpeedLimitMbps(e.target.value)} />
          </div>
          <div className='space-y-1.5'>
            <Label>设备数上限 (0=不限)</Label>
            <Input type='number' min={0} value={deviceLimit} onChange={(e) => setDeviceLimit(e.target.value)} />
          </div>
          <div className='space-y-1.5'>
            <Label>同时在线 IP 上限 (0=不限)</Label>
            <Input type='number' min={0} value={onlineIPLimit} onChange={(e) => setOnlineIPLimit(e.target.value)} />
          </div>
          <div className='space-y-1.5'>
            <Label>IP 超限处理策略</Label>
            <Select value={ipExceedAction} onValueChange={(v) => setIpExceedAction(v as IPExceedAction)}>
              <SelectTrigger><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value='reject'>拒绝新连接 (reject)</SelectItem>
                <SelectItem value='kick_oldest'>踢出最早连接 (kick_oldest)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label>到期/耗尽降级备用套餐</Label>
            <Select value={fallbackPkgId} onValueChange={setFallbackPkgId}>
              <SelectTrigger><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value='none'>不降级（直接停用）</SelectItem>
                {allPackages
                  .filter((p) => p.id !== pkg?.id)
                  .map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name}
                    </SelectItem>
                  ))}
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label>排序号</Label>
            <Input type='number' value={sortOrder} onChange={(e) => setSortOrder(e.target.value)} />
          </div>
        </div>

        <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-2'>
          <div className='flex items-center justify-between'>
            <Label htmlFor='pkg-routed-exit'>允许自助路由出站</Label>
            <Switch id='pkg-routed-exit' checked={allowRoutedExit} onCheckedChange={setAllowRoutedExit} />
          </div>
          <div className='space-y-1'>
            <Label>最大路由出站数</Label>
            <Input type='number' min={0} disabled={!allowRoutedExit} value={maxRoutedExits} onChange={(e) => setMaxRoutedExits(e.target.value)} />
          </div>
          <div className='flex items-center justify-between'>
            <Label htmlFor='pkg-self-fwd'>允许自助端口转发</Label>
            <Switch id='pkg-self-fwd' checked={allowSelfForward} onCheckedChange={setAllowSelfForward} />
          </div>
          <div className='flex gap-2'>
            <div className='flex-1 space-y-1'>
              <Label>转发条数上限</Label>
              <Input type='number' min={0} disabled={!allowSelfForward} value={maxForwardRules} onChange={(e) => setMaxForwardRules(e.target.value)} />
            </div>
            <div className='w-28 space-y-1'>
              <Label>转发倍率</Label>
              <Input type='number' step='0.1' min={0.1} disabled={!allowSelfForward} value={forwardMultiplier} onChange={(e) => setForwardMultiplier(e.target.value)} />
            </div>
          </div>
          <div className='flex items-center gap-2 sm:col-span-2'>
            <Switch id='pkg-enabled' checked={enabled} onCheckedChange={setEnabled} />
            <Label htmlFor='pkg-enabled'>启用此套餐模板</Label>
          </div>
        </div>

        <DialogFooter>
          <Button variant='outline' onClick={() => onOpenChange(false)}>取消</Button>
          <Button disabled={!name.trim() || saveMutation.isPending} onClick={() => saveMutation.mutate()}>
            {saveMutation.isPending ? '保存中...' : '保存'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
