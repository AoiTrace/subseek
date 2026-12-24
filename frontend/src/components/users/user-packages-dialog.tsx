import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { KeyRound, Layers, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { resetAdminUserPackageCredentials } from '@/lib/phase3-workflows-api'
import {
  bindUserPackage,
  deleteUserPackage,
  formatBytes,
  formatDateShort,
  gibToBytes,
  listAdminPackages,
  listAdminUserPackages,
  renewUserPackage,
  updateUserPackage,
} from '@/lib/subseek-api'
import type { PackageStatus, UserPackageRecord } from '@/lib/subseek-types'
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
import { Progress } from '@/components/ui/progress'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'

interface UserPackagesDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  username: string | null
}

function statusVariant(status: PackageStatus): 'default' | 'secondary' | 'destructive' | 'outline' {
  if (status === 'active') return 'default'
  if (status === 'exhausted' || status === 'expired') return 'destructive'
  return 'secondary'
}

export function UserPackagesDialog({
  open,
  onOpenChange,
  username,
}: UserPackagesDialogProps) {
  const qc = useQueryClient()
  const [bindPkgId, setBindPkgId] = useState('')
  const [bindLabel, setBindLabel] = useState('套餐实例')
  const [bindDays, setBindDays] = useState('30')
  const [bindLimitGiB, setBindLimitGiB] = useState('0')

  const [customAddDays, setCustomAddDays] = useState<Record<number, string>>({})
  const [customAddGiB, setCustomAddGiB] = useState<Record<number, string>>({})

  const { data: packages = [] } = useQuery({
    queryKey: ['admin-packages'],
    queryFn: () => listAdminPackages(true),
    enabled: open,
  })

  const { data: userPackages = [], isLoading } = useQuery({
    queryKey: ['admin-user-packages', username],
    queryFn: () => listAdminUserPackages(username!),
    enabled: open && Boolean(username),
  })

  const invalidateAll = () => {
    void qc.invalidateQueries({ queryKey: ['admin-user-packages'] })
    void qc.invalidateQueries({ queryKey: ['admin-users-overview'] })
    void qc.invalidateQueries({ queryKey: ['admin-users'] })
  }

  const bindMut = useMutation({
    mutationFn: () =>
      bindUserPackage({
        username: username!,
        package_id: Number(bindPkgId),
        label: bindLabel.trim() || '套餐实例',
        traffic_limit_bytes: gibToBytes(Number(bindLimitGiB) || 0),
        duration_days: Number(bindDays) > 0 ? Number(bindDays) : undefined,
      }),
    onSuccess: () => {
      toast.success('已为用户绑定新套餐实例')
      setBindLabel('套餐实例')
      setBindLimitGiB('0')
      invalidateAll()
    },
    onError: handleServerError,
  })

  const renewMut = useMutation({
    mutationFn: (vars: {
      id: number
      add_days: number
      add_traffic_bytes: number
      reset_usage: boolean
      label: string
    }) =>
      renewUserPackage(vars.id, {
        add_days: vars.add_days,
        add_traffic_bytes: vars.add_traffic_bytes,
        reset_usage: vars.reset_usage,
      }),
    onSuccess: (_, vars) => {
      toast.success(`已执行「${vars.label}」`)
      invalidateAll()
    },
    onError: handleServerError,
  })

  const toggleStatusMut = useMutation({
    mutationFn: (up: UserPackageRecord) =>
      updateUserPackage(up.id, {
        status: up.status === 'active' ? 'disabled' : 'active',
      }),
    onSuccess: () => {
      toast.success('套餐实例状态已更新')
      invalidateAll()
    },
    onError: handleServerError,
  })

  const deleteMut = useMutation({
    mutationFn: deleteUserPackage,
    onSuccess: () => {
      toast.success('已解除该套餐实例')
      invalidateAll()
    },
    onError: handleServerError,
  })

  const resetCredMut = useMutation({
    mutationFn: resetAdminUserPackageCredentials,
    onSuccess: () => {
      toast.success('子账户 Xray 凭据已轮换重置')
      invalidateAll()
    },
    onError: handleServerError,
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[88vh] flex-col sm:max-w-3xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Layers className='text-primary size-5' />
            管理套餐与续期 — {username}
          </DialogTitle>
          <DialogDescription>
            查看该用户全部套餐实例、新增绑定、一键快捷续期、重置流量或轮换 Xray 子账户凭据。
          </DialogDescription>
        </DialogHeader>

        {/* Quick bind bar */}
        <div className='bg-muted/30 grid gap-2 rounded-lg border p-3 sm:grid-cols-5'>
          <div className='space-y-1 sm:col-span-2'>
            <Label className='text-xs'>新增绑定套餐</Label>
            <Select value={bindPkgId} onValueChange={setBindPkgId}>
              <SelectTrigger className='h-8 text-xs'>
                <SelectValue placeholder='选择套餐模板' />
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
          <div className='space-y-1'>
            <Label className='text-xs'>天数</Label>
            <Input
              type='number'
              min={0}
              value={bindDays}
              onChange={(e) => setBindDays(e.target.value)}
              className='h-8 text-xs'
            />
          </div>
          <div className='space-y-1'>
            <Label className='text-xs'>独立配额 GiB</Label>
            <Input
              type='number'
              min={0}
              value={bindLimitGiB}
              onChange={(e) => setBindLimitGiB(e.target.value)}
              className='h-8 text-xs'
            />
          </div>
          <div className='flex items-end'>
            <Button
              size='sm'
              className='h-8 w-full text-xs'
              disabled={!bindPkgId || bindMut.isPending}
              onClick={() => bindMut.mutate()}
            >
              <Plus className='mr-1 size-3.5' />
              绑定
            </Button>
          </div>
        </div>

        {/* User package instances */}
        <div className='min-h-[200px] flex-1 space-y-3 overflow-y-auto pr-1'>
          {isLoading ? (
            <div className='text-muted-foreground py-8 text-center text-sm'>加载中...</div>
          ) : userPackages.length === 0 ? (
            <div className='text-muted-foreground rounded-md border border-dashed py-10 text-center text-sm'>
              该用户暂未绑定任何套餐实例，请在上方快速绑定。
            </div>
          ) : (
            userPackages.map((up) => {
              const pct =
                up.effective_limit_bytes > 0
                  ? Math.min(100, (up.traffic_billed / up.effective_limit_bytes) * 100)
                  : 0
              const addDaysVal = customAddDays[up.id] ?? '30'
              const addGiBVal = customAddGiB[up.id] ?? '0'

              return (
                <div key={up.id} className='space-y-2.5 rounded-lg border p-3.5'>
                  <div className='flex flex-wrap items-start justify-between gap-2'>
                    <div>
                      <div className='flex items-center gap-2 font-medium'>
                        <span>{up.package_name || `#${up.package_id}`}</span>
                        <Badge variant={statusVariant(up.status)} className='text-[10px]'>
                          {up.status}
                        </Badge>
                        <span className='text-muted-foreground text-xs'>({up.label})</span>
                      </div>
                      <div className='text-muted-foreground mt-0.5 font-mono text-[11px]'>
                        {up.credential_email} · 到期：{formatDateShort(up.expires_at)}
                        {up.sub_short_code ? ` · 短码：${up.sub_short_code}` : ''}
                      </div>
                    </div>
                    <div className='flex items-center gap-2'>
                      <Switch
                        checked={up.status === 'active'}
                        onCheckedChange={() => toggleStatusMut.mutate(up)}
                      />
                      <Button
                        size='icon'
                        variant='ghost'
                        className='h-7 w-7'
                        title='轮换子账户 Xray 凭据'
                        onClick={() => resetCredMut.mutate(up.id)}
                      >
                        <KeyRound className='size-3.5' />
                      </Button>
                      <Button
                        size='icon'
                        variant='ghost'
                        className='h-7 w-7'
                        title='解除套餐实例'
                        onClick={() => deleteMut.mutate(up.id)}
                      >
                        <Trash2 className='text-destructive size-3.5' />
                      </Button>
                    </div>
                  </div>

                  <div className='space-y-1'>
                    <div className='flex justify-between font-mono text-xs'>
                      <span>
                        {formatBytes(up.traffic_billed)} /{' '}
                        {up.effective_limit_bytes > 0
                          ? formatBytes(up.effective_limit_bytes)
                          : '无限'}
                      </span>
                      <span>{up.effective_limit_bytes > 0 ? `${pct.toFixed(1)}%` : '∞'}</span>
                    </div>
                    <Progress value={pct} max={100} className='h-1.5' />
                  </div>

                  <div className='flex flex-wrap items-center gap-1.5 pt-1'>
                    <Button
                      size='sm'
                      variant='outline'
                      className='h-7 px-2 text-xs'
                      disabled={renewMut.isPending}
                      onClick={() =>
                        renewMut.mutate({
                          id: up.id,
                          add_days: 7,
                          add_traffic_bytes: 0,
                          reset_usage: false,
                          label: '+7天',
                        })
                      }
                    >
                      +7天
                    </Button>
                    <Button
                      size='sm'
                      variant='outline'
                      className='h-7 px-2 text-xs'
                      disabled={renewMut.isPending}
                      onClick={() =>
                        renewMut.mutate({
                          id: up.id,
                          add_days: 30,
                          add_traffic_bytes: 0,
                          reset_usage: false,
                          label: '+30天',
                        })
                      }
                    >
                      +30天
                    </Button>
                    <Button
                      size='sm'
                      variant='outline'
                      className='h-7 px-2 text-xs'
                      disabled={renewMut.isPending}
                      onClick={() =>
                        renewMut.mutate({
                          id: up.id,
                          add_days: 365,
                          add_traffic_bytes: 0,
                          reset_usage: false,
                          label: '+365天',
                        })
                      }
                    >
                      +365天
                    </Button>
                    <Button
                      size='sm'
                      variant='outline'
                      className='h-7 px-2 text-xs'
                      disabled={renewMut.isPending}
                      onClick={() =>
                        renewMut.mutate({
                          id: up.id,
                          add_days: 0,
                          add_traffic_bytes: 0,
                          reset_usage: true,
                          label: '重置流量',
                        })
                      }
                    >
                      <RefreshCw className='mr-1 size-3' />
                      重置流量
                    </Button>

                    <div className='ml-auto flex items-center gap-1.5'>
                      <Input
                        type='number'
                        placeholder='天'
                        value={addDaysVal}
                        onChange={(e) =>
                          setCustomAddDays((prev) => ({ ...prev, [up.id]: e.target.value }))
                        }
                        className='h-7 w-16 text-xs'
                      />
                      <span className='text-muted-foreground text-[11px]'>天</span>
                      <Input
                        type='number'
                        placeholder='GiB'
                        value={addGiBVal}
                        onChange={(e) =>
                          setCustomAddGiB((prev) => ({ ...prev, [up.id]: e.target.value }))
                        }
                        className='h-7 w-16 text-xs'
                      />
                      <span className='text-muted-foreground text-[11px]'>G</span>
                      <Button
                        size='sm'
                        className='h-7 px-2 text-xs'
                        disabled={renewMut.isPending}
                        onClick={() =>
                          renewMut.mutate({
                            id: up.id,
                            add_days: Number(addDaysVal) || 0,
                            add_traffic_bytes: gibToBytes(Number(addGiBVal) || 0),
                            reset_usage: false,
                            label: '自定义续期/加流量',
                          })
                        }
                      >
                        应用
                      </Button>
                    </div>
                  </div>
                </div>
              )
            })
          )}
        </div>
      </DialogContent>
    </Dialog>
  )
}
