import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import { Copy, Plus, Ticket, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { profileQueryFn } from '@/lib/profile'
import {
  copyToClipboard,
  deleteRedeemCode,
  formatBytes,
  formatDateShort,
  generateRedeemCodes,
  gibToBytes,
  listAdminPackages,
  listRedeemCodes,
  redeemUserCode,
  setRedeemCodeEnabled,
} from '@/lib/subseek-api'
import type { RedeemPurpose } from '@/lib/subseek-types'
import { useAuthStore } from '@/stores/auth-store'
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

export const Route = createFileRoute('/redeem-codes')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: RedeemCodesPage,
})

function RedeemCodesPage() {
  const queryClient = useQueryClient()
  const { auth } = useAuthStore()
  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
  })
  const isAdmin = Boolean(profile?.is_admin)

  const [batchFilter, setBatchFilter] = useState('')
  const [genOpen, setGenOpen] = useState(false)
  const [prefix, setPrefix] = useState('SUB-')
  const [count, setCount] = useState('10')
  const [purpose, setPurpose] = useState<RedeemPurpose>('bind_package')
  const [packageId, setPackageId] = useState<string>('none')
  const [durationDays, setDurationDays] = useState('30')
  const [trafficGiB, setTrafficGiB] = useState('0')
  const [maxUses, setMaxUses] = useState('1')
  const [batchTag, setBatchTag] = useState('')

  // User self-redeem
  const [userCode, setUserCode] = useState('')

  const { data: packages = [] } = useQuery({
    queryKey: ['admin-packages'],
    queryFn: () => listAdminPackages(true),
    enabled: isAdmin,
  })

  const { data } = useQuery({
    queryKey: ['redeem-codes', batchFilter],
    queryFn: () => listRedeemCodes({ batch_tag: batchFilter.trim() || undefined, limit: 100, offset: 0 }),
    enabled: isAdmin,
  })

  const genMutation = useMutation({
    mutationFn: () =>
      generateRedeemCodes({
        prefix: prefix.trim() || undefined,
        count: Math.min(500, Math.max(1, Number(count) || 1)),
        purpose,
        package_id: packageId === 'none' ? null : Number(packageId),
        duration_days: Math.max(0, Number(durationDays) || 0),
        traffic_bytes: gibToBytes(Number(trafficGiB) || 0),
        max_uses: Math.max(1, Number(maxUses) || 1),
        batch_tag: batchTag.trim() || undefined,
      }),
    onSuccess: (res) => {
      toast.success(`已批量生成 ${res.count} 个兑换码`)
      setGenOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['redeem-codes'] })
    },
    onError: handleServerError,
  })

  const toggleMutation = useMutation({
    mutationFn: (item: { id: number; enabled: boolean }) =>
      setRedeemCodeEnabled(item.id, item.enabled),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ['redeem-codes'] }),
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: deleteRedeemCode,
    onSuccess: () => {
      toast.success('已删除兑换码')
      void queryClient.invalidateQueries({ queryKey: ['redeem-codes'] })
    },
    onError: handleServerError,
  })

  const redeemMutation = useMutation({
    mutationFn: () => redeemUserCode({ code: userCode.trim() }),
    onSuccess: () => {
      toast.success('兑换成功！')
      setUserCode('')
    },
    onError: handleServerError,
  })

  const codes = data?.codes ?? []

  if (profile && !isAdmin) {
    return (
      <div className='bg-background min-h-svh'>
        <main className='mx-auto w-full max-w-xl px-4 pt-24 pb-12 sm:px-6'>
          <Card>
            <CardHeader>
              <CardTitle className='flex items-center gap-2'>
                <Ticket className='text-primary size-5' />
                兑换码自助核销
              </CardTitle>
              <CardDescription>输入管理员发放的兑换码以激活或续期套餐。</CardDescription>
            </CardHeader>
            <CardContent className='flex gap-2'>
              <Input
                value={userCode}
                onChange={(e) => setUserCode(e.target.value)}
                placeholder='输入兑换码...'
                className='font-mono'
              />
              <Button disabled={!userCode.trim() || redeemMutation.isPending} onClick={() => redeemMutation.mutate()}>
                兑换
              </Button>
            </CardContent>
          </Card>
        </main>
      </div>
    )
  }

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <div>
            <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
              <Ticket className='text-primary size-6' />
              兑换码管理与核销记录
            </h1>
            <p className='text-muted-foreground text-sm'>
              批量生成注册/续期/绑套餐兑换码（共 {data?.total ?? 0} 个），支持批次检索与启停控制。
            </p>
          </div>
          <Button onClick={() => setGenOpen(true)}>
            <Plus className='mr-1.5 size-4' />
            批量生成兑换码
          </Button>
        </div>

        <div className='flex flex-wrap items-center gap-2'>
          <Input
            placeholder='按批次标签筛选...'
            value={batchFilter}
            onChange={(e) => setBatchFilter(e.target.value)}
            className='max-w-xs'
          />
          {codes.length > 0 && (
            <Button
              size='sm'
              variant='outline'
              onClick={() =>
                void copyToClipboard(codes.map((c) => c.code).join('\n'), '当前列表全部兑换码')
              }
            >
              <Copy className='mr-1.5 size-3.5' />
              一键复制全部
            </Button>
          )}
        </div>

        <Card>
          <CardContent className='p-0'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>兑换码</TableHead>
                  <TableHead>用途 / 套餐</TableHead>
                  <TableHead>时长 / 流量</TableHead>
                  <TableHead>核销进度</TableHead>
                  <TableHead>批次 / 到期</TableHead>
                  <TableHead>启用</TableHead>
                  <TableHead className='text-right'>操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {codes.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={7} className='text-muted-foreground py-8 text-center'>
                      暂无兑换码。
                    </TableCell>
                  </TableRow>
                ) : (
                  codes.map((c) => (
                    <TableRow key={c.id}>
                      <TableCell>
                        <div className='flex items-center gap-1 font-mono text-xs'>
                          <span>{c.code}</span>
                          <Button
                            size='icon'
                            variant='ghost'
                            className='h-6 w-6'
                            onClick={() => void copyToClipboard(c.code, '兑换码')}
                          >
                            <Copy className='size-3' />
                          </Button>
                        </div>
                      </TableCell>
                      <TableCell>
                        <Badge variant='outline'>{c.purpose}</Badge>
                        {c.package_id ? (
                          <span className='text-muted-foreground ml-1.5 text-xs'>
                            #{c.package_id}
                          </span>
                        ) : null}
                      </TableCell>
                      <TableCell className='text-xs'>
                        +{c.duration_days}天 /{' '}
                        {c.traffic_bytes > 0 ? formatBytes(c.traffic_bytes) : '按套餐'}
                      </TableCell>
                      <TableCell className='text-xs'>
                        <Badge variant={c.used_count >= c.max_uses ? 'secondary' : 'default'}>
                          {c.used_count} / {c.max_uses}
                        </Badge>
                        {c.used_by?.length > 0 && (
                          <div className='text-muted-foreground mt-0.5 text-[11px]'>
                            {c.used_by.map((u) => u.username).join(', ')}
                          </div>
                        )}
                      </TableCell>
                      <TableCell className='text-xs'>
                        <div>{c.batch_tag || '—'}</div>
                        <div className='text-muted-foreground'>{formatDateShort(c.expires_at)}</div>
                      </TableCell>
                      <TableCell>
                        <Switch
                          checked={c.enabled}
                          onCheckedChange={(checked) =>
                            toggleMutation.mutate({ id: c.id, enabled: checked })
                          }
                        />
                      </TableCell>
                      <TableCell className='text-right'>
                        <Button
                          size='icon'
                          variant='ghost'
                          onClick={() => deleteMutation.mutate(c.id)}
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

      <Dialog open={genOpen} onOpenChange={setGenOpen}>
        <DialogContent className='sm:max-w-md'>
          <DialogHeader>
            <DialogTitle>批量生成兑换码</DialogTitle>
          </DialogHeader>
          <div className='grid gap-3 sm:grid-cols-2'>
            <div className='space-y-1'>
              <Label>前缀</Label>
              <Input value={prefix} onChange={(e) => setPrefix(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>数量 (1-500)</Label>
              <Input type='number' min={1} max={500} value={count} onChange={(e) => setCount(e.target.value)} />
            </div>
            <div className='space-y-1 sm:col-span-2'>
              <Label>用途</Label>
              <Select value={purpose} onValueChange={(v) => setPurpose(v as RedeemPurpose)}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='bind_package'>绑定新套餐 (bind_package)</SelectItem>
                  <SelectItem value='renew'>续期现有套餐 (renew)</SelectItem>
                  <SelectItem value='register'>注册激活 (register)</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1 sm:col-span-2'>
              <Label>关联套餐模板</Label>
              <Select value={packageId} onValueChange={setPackageId}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='none'>不指定</SelectItem>
                  {packages.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>{p.name}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1'>
              <Label>增加天数</Label>
              <Input type='number' value={durationDays} onChange={(e) => setDurationDays(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>流量 GiB (0=继承)</Label>
              <Input type='number' value={trafficGiB} onChange={(e) => setTrafficGiB(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>单码可用次数</Label>
              <Input type='number' min={1} value={maxUses} onChange={(e) => setMaxUses(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>批次标签</Label>
              <Input value={batchTag} onChange={(e) => setBatchTag(e.target.value)} placeholder='2026-Q4' />
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setGenOpen(false)}>取消</Button>
            <Button disabled={genMutation.isPending} onClick={() => genMutation.mutate()}>
              生成
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
