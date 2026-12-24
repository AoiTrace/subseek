import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Bell,
  Check,
  Clock,
  Copy,
  Link2,
  Loader2,
  Package,
  Pin,
  QrCode,
  RefreshCw,
  Send,
  ShieldCheck,
  Ticket,
} from 'lucide-react'
import { QRCodeSVG } from 'qrcode.react'
import { toast } from 'sonner'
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
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import {
  authMiniApp,
  bindMiniApp,
  categoryMeta,
  createMiniAppRenewal,
  formatBytes,
  getMiniAppAnnouncements,
  getMiniAppDashboard,
  redeemMiniAppCode,
} from './api'
import type { TGPackageView, TGSubscriptionLink } from './types'

interface TelegramWebApp {
  initData?: string
  ready?: () => void
  expand?: () => void
  colorScheme?: 'light' | 'dark'
}

declare global {
  interface Window {
    Telegram?: {
      WebApp?: TelegramWebApp
    }
  }
}

function TrafficRing({
  used,
  total,
}: {
  used: number
  total: number
}) {
  const pct = total > 0 ? Math.min(100, Math.round((used / total) * 100)) : 0
  const r = 28
  const c = 2 * Math.PI * r
  const offset = c - (pct / 100) * c
  const stroke =
    pct >= 90 ? '#f43f5e' : pct >= 70 ? '#f59e0b' : '#d97757'

  return (
    <div className='relative flex size-16 shrink-0 items-center justify-center'>
      <svg className='size-16 -rotate-90' viewBox='0 0 68 68'>
        <circle
          cx='34'
          cy='34'
          r={r}
          fill='none'
          stroke='currentColor'
          strokeOpacity='0.14'
          strokeWidth='6'
        />
        <circle
          cx='34'
          cy='34'
          r={r}
          fill='none'
          stroke={stroke}
          strokeWidth='6'
          strokeLinecap='round'
          strokeDasharray={c}
          strokeDashoffset={offset}
        />
      </svg>
      <span className='font-mono text-xs font-bold'>{total > 0 ? `${pct}%` : '∞'}</span>
    </div>
  )
}

function daysLeftText(expiresAt?: string | null): string {
  if (!expiresAt) return '永久有效'
  const diffMs = new Date(expiresAt).getTime() - Date.now()
  if (Number.isNaN(diffMs)) return '未知'
  if (diffMs <= 0) return '已到期'
  const days = diffMs / (1000 * 60 * 60 * 24)
  if (days < 1) return `剩余 ${Math.max(1, Math.floor(diffMs / 3600000))} 小时`
  return `剩余 ${days.toFixed(1)} 天`
}

export function TgMiniApp() {
  const queryClient = useQueryClient()
  const panelToken = useAuthStore((s) => s.auth.accessToken)
  const [initData, setInitData] = useState('')
  const [miniAppToken, setMiniAppToken] = useState<string | null>(null)
  const [authState, setAuthState] = useState<
    'init' | 'authenticated' | 'unbound' | 'need_login' | 'error'
  >('init')
  const [authError, setAuthError] = useState('')
  const [bindCodeInput, setBindCodeInput] = useState('')
  const [redeemCode, setRedeemCode] = useState('')
  const [selectedClient, setSelectedClient] = useState<string>('all')
  const [copiedUrl, setCopiedUrl] = useState<string | null>(null)
  const [qrLink, setQrLink] = useState<TGSubscriptionLink | null>(null)
  const [renewOpen, setRenewOpen] = useState(false)
  const [renewTarget, setRenewTarget] = useState<TGPackageView | null>(null)
  const [renewDays, setRenewDays] = useState('30')
  const [renewNote, setRenewNote] = useState('')

  useEffect(() => {
    const tg = window.Telegram?.WebApp
    if (tg) {
      tg.ready?.()
      tg.expand?.()
    }
    const rawInit = tg?.initData?.trim() ?? ''
    if (rawInit) {
      setInitData(rawInit)
      authMiniApp(rawInit)
        .then((res) => {
          if (res.bound && res.token) {
            setMiniAppToken(res.token)
            setAuthState('authenticated')
          } else {
            setAuthState('unbound')
          }
        })
        .catch((err) => {
          setAuthError(
            err?.response?.data?.error ?? 'Telegram initData 验签失败'
          )
          setAuthState('error')
        })
    } else if (panelToken) {
      setAuthState('authenticated')
    } else {
      setAuthState('need_login')
    }
  }, [panelToken])

  const bindMutation = useMutation({
    mutationFn: () => bindMiniApp(initData, bindCodeInput.trim()),
    onSuccess: (res) => {
      if (res.token) {
        setMiniAppToken(res.token)
        setAuthState('authenticated')
        toast.success(`已绑定账号 ${res.username}`)
      }
    },
    onError: (err: unknown) => {
      toast.error(
        (err as { response?: { data?: { error?: string } } })?.response?.data
          ?.error ?? '绑定码无效或已过期'
      )
    },
  })

  const dashboardQuery = useQuery({
    queryKey: ['tg-app', 'dashboard', Boolean(miniAppToken)],
    queryFn: () => getMiniAppDashboard(miniAppToken),
    enabled: authState === 'authenticated',
  })

  const announcementsQuery = useQuery({
    queryKey: ['tg-app', 'announcements', Boolean(miniAppToken)],
    queryFn: () => getMiniAppAnnouncements(miniAppToken),
    enabled: authState === 'authenticated',
  })

  const redeemMutation = useMutation({
    mutationFn: () =>
      redeemMiniAppCode(
        redeemCode.trim(),
        dashboardQuery.data?.packages?.[0]?.id ?? 0,
        miniAppToken
      ),
    onSuccess: (res) => {
      setRedeemCode('')
      toast.success(
        res.message || `兑换成功（${res.purpose}${res.duration_days ? ` +${res.duration_days}天` : ''}）`
      )
      queryClient.invalidateQueries({ queryKey: ['tg-app', 'dashboard'] })
    },
    onError: (err: unknown) => {
      toast.error(
        (err as { response?: { data?: { error?: string } } })?.response?.data
          ?.error ?? '兑换失败'
      )
    },
  })

  const renewMutation = useMutation({
    mutationFn: () =>
      createMiniAppRenewal(
        {
          user_package_id: renewTarget?.id ?? 0,
          package_name: renewTarget?.package_name ?? '',
          requested_days: Number(renewDays) || 30,
          note: renewNote.trim(),
        },
        miniAppToken
      ),
    onSuccess: (rr) => {
      toast.success(`已提交续费工单 #${rr.id}`)
      setRenewOpen(false)
      setRenewTarget(null)
      setRenewNote('')
      queryClient.invalidateQueries({ queryKey: ['tg-app', 'dashboard'] })
    },
    onError: () => toast.error('提交续费申请失败'),
  })

  const clients = useMemo(() => {
    const set = new Set<string>()
    for (const s of dashboardQuery.data?.subscriptions ?? []) {
      set.add(s.client || 'Clash')
    }
    return ['all', ...Array.from(set)]
  }, [dashboardQuery.data?.subscriptions])

  const visibleSubs = useMemo(() => {
    const list = dashboardQuery.data?.subscriptions ?? []
    if (selectedClient === 'all') return list
    return list.filter((s) => (s.client || 'Clash') === selectedClient)
  }, [dashboardQuery.data?.subscriptions, selectedClient])

  const copyText = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text)
      setCopiedUrl(text)
      toast.success('订阅链接已复制')
      setTimeout(() => setCopiedUrl(null), 1500)
    } catch {
      toast.error('复制失败，请手动长按复制')
    }
  }

  if (authState === 'init') {
    return (
      <div className='flex min-h-svh flex-col items-center justify-center gap-3 p-6'>
        <Loader2 className='text-primary size-7 animate-spin' />
        <p className='text-muted-foreground text-sm'>正在验证身份...</p>
      </div>
    )
  }

  if (authState === 'unbound') {
    return (
      <div className='mx-auto flex min-h-svh max-w-md flex-col justify-center p-4'>
        <Card className='border-primary/20 shadow-lg'>
          <CardHeader className='text-center'>
            <div className='bg-primary/10 text-primary mx-auto mb-2 flex size-12 items-center justify-center rounded-2xl'>
              <Send className='size-6' />
            </div>
            <CardTitle className='text-lg'>绑定 Subseek 面板账号</CardTitle>
            <CardDescription className='text-xs'>
              请在面板「公告与 TG Bot」页面点击生成一次性绑定码（10 分钟有效），粘贴至此完成绑定。
            </CardDescription>
          </CardHeader>
          <CardContent className='space-y-3'>
            <Input
              placeholder='BND-XXXXXXXXXXXX'
              value={bindCodeInput}
              onChange={(e) => setBindCodeInput(e.target.value)}
              className='text-center font-mono'
            />
            <Button
              className='w-full'
              disabled={!bindCodeInput.trim() || bindMutation.isPending}
              onClick={() => bindMutation.mutate()}
            >
              {bindMutation.isPending && (
                <Loader2 className='mr-2 size-4 animate-spin' />
              )}
              立即绑定并进入门户
            </Button>
          </CardContent>
        </Card>
      </div>
    )
  }

  if (authState === 'need_login' || authState === 'error') {
    return (
      <div className='mx-auto flex min-h-svh max-w-md flex-col justify-center p-4'>
        <Card>
          <CardHeader className='text-center'>
            <ShieldCheck className='text-primary mx-auto mb-2 size-10' />
            <CardTitle className='text-base'>
              {authState === 'error' ? '身份校验未通过' : '请登录或从 Telegram 打开'}
            </CardTitle>
            <CardDescription className='text-xs'>
              {authError ||
                '本页面支持 Telegram Bot Mini App 自动静默登录，也支持已登录面板用户直接预览。'}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <Button
              className='w-full'
              onClick={() => (window.location.href = '/login')}
            >
              前往面板登录
            </Button>
          </CardContent>
        </Card>
      </div>
    )
  }

  const dash = dashboardQuery.data
  const announcements = announcementsQuery.data ?? []

  return (
    <div className='bg-background min-h-svh pb-12'>
      <div className='mx-auto w-full max-w-lg space-y-4 px-4 pt-6'>
        {/* Compact mobile header */}
        <div className='from-primary/15 via-primary/5 to-transparent flex items-center justify-between rounded-2xl border bg-gradient-to-br p-4'>
          <div>
            <p className='text-muted-foreground text-xs'>Subseek 自助门户</p>
            <h1 className='text-lg font-bold tracking-tight'>
              {dash?.username ?? '...'}
            </h1>
            {dash?.tg_binding && (
              <p className='text-muted-foreground mt-0.5 text-[11px]'>
                已绑定 TG @{dash.tg_binding.tg_username || dash.tg_binding.tg_user_id}
              </p>
            )}
          </div>
          <Button
            variant='outline'
            size='icon'
            className='size-9 rounded-xl'
            onClick={() => {
              dashboardQuery.refetch()
              announcementsQuery.refetch()
            }}
          >
            <RefreshCw className='size-4' />
          </Button>
        </div>

        {/* Quick stats */}
        <div className='grid grid-cols-3 gap-2'>
          <Card className='p-3 text-center'>
            <p className='text-muted-foreground text-[11px]'>有效套餐</p>
            <p className='mt-0.5 font-mono text-lg font-bold'>
              {dash?.packages?.length ?? 0}
            </p>
          </Card>
          <Card className='p-3 text-center'>
            <p className='text-muted-foreground text-[11px]'>待审续费</p>
            <p className='mt-0.5 font-mono text-lg font-bold'>
              {dash?.pending_renewals ?? 0}
            </p>
          </Card>
          <Card className='p-3 text-center'>
            <p className='text-muted-foreground text-[11px]'>可见公告</p>
            <p className='mt-0.5 font-mono text-lg font-bold'>
              {announcements.length}
            </p>
          </Card>
        </div>

        <Tabs defaultValue='packages' className='w-full'>
          <TabsList className='grid w-full grid-cols-4'>
            <TabsTrigger value='packages' className='gap-1 text-xs'>
              <Package className='size-3.5' />
              套餐
            </TabsTrigger>
            <TabsTrigger value='subs' className='gap-1 text-xs'>
              <Link2 className='size-3.5' />
              订阅
            </TabsTrigger>
            <TabsTrigger value='news' className='gap-1 text-xs'>
              <Bell className='size-3.5' />
              公告
            </TabsTrigger>
            <TabsTrigger value='renewals' className='gap-1 text-xs'>
              <Clock className='size-3.5' />
              续费
            </TabsTrigger>
          </TabsList>

          {/* Packages + Traffic Ring + Redeem */}
          <TabsContent value='packages' className='mt-3 space-y-3'>
            <Card>
              <CardHeader className='pb-2'>
                <CardTitle className='flex items-center gap-1.5 text-sm'>
                  <Ticket className='text-primary size-4' />
                  兑换码核销
                </CardTitle>
              </CardHeader>
              <CardContent className='flex gap-2'>
                <Input
                  placeholder='输入续期或套餐兑换码'
                  value={redeemCode}
                  onChange={(e) => setRedeemCode(e.target.value)}
                  className='font-mono text-xs uppercase'
                />
                <Button
                  size='sm'
                  disabled={!redeemCode.trim() || redeemMutation.isPending}
                  onClick={() => redeemMutation.mutate()}
                >
                  {redeemMutation.isPending ? (
                    <Loader2 className='size-4 animate-spin' />
                  ) : (
                    '核销'
                  )}
                </Button>
              </CardContent>
            </Card>

            {(dash?.packages ?? []).length === 0 ? (
              <Card className='p-6 text-center text-xs text-muted-foreground'>
                暂无绑定套餐，请使用上方兑换码激活或联系管理员。
              </Card>
            ) : (
              (dash?.packages ?? []).map((pkg) => (
                <Card key={pkg.id} className='overflow-hidden'>
                  <CardContent className='flex items-center gap-3 p-4'>
                    <TrafficRing
                      used={pkg.traffic_billed || pkg.traffic_used_up + pkg.traffic_used_down}
                      total={pkg.traffic_limit_bytes}
                    />
                    <div className='min-w-0 flex-1 space-y-1'>
                      <div className='flex items-center justify-between gap-2'>
                        <p className='truncate text-sm font-semibold'>
                          {pkg.package_name || `套餐 #${pkg.package_id}`}
                          {pkg.label ? ` · ${pkg.label}` : ''}
                        </p>
                        <Badge
                          variant={pkg.status === 'active' ? 'default' : 'destructive'}
                          className='shrink-0 text-[10px]'
                        >
                          {pkg.status}
                        </Badge>
                      </div>
                      <p className='text-muted-foreground font-mono text-[11px]'>
                        已用 {formatBytes(pkg.traffic_used_up + pkg.traffic_used_down)} /{' '}
                        {pkg.traffic_limit_bytes > 0
                          ? formatBytes(pkg.traffic_limit_bytes)
                          : '不限'}
                      </p>
                      <div className='flex flex-wrap items-center justify-between gap-2 pt-1'>
                        <div className='text-muted-foreground flex items-center gap-2 text-[11px]'>
                          <span>{daysLeftText(pkg.expires_at)}</span>
                          <Badge variant='outline' className='px-1.5 py-0 font-mono text-[10px]'>
                            x{(pkg.multiplier || 1).toFixed(1)}
                          </Badge>
                        </div>
                        <Button
                          size='sm'
                          variant='secondary'
                          className='h-7 px-2.5 text-[11px]'
                          onClick={() => {
                            setRenewTarget(pkg)
                            setRenewDays('30')
                            setRenewOpen(true)
                          }}
                        >
                          申请续费
                        </Button>
                      </div>
                    </div>
                  </CardContent>
                </Card>
              ))
            )}
          </TabsContent>

          {/* Subscriptions + QR */}
          <TabsContent value='subs' className='mt-3 space-y-3'>
            <div className='flex flex-wrap gap-1.5'>
              {clients.map((c) => (
                <Button
                  key={c}
                  size='sm'
                  variant={selectedClient === c ? 'default' : 'outline'}
                  className='h-7 rounded-full px-3 text-xs'
                  onClick={() => setSelectedClient(c)}
                >
                  {c === 'all' ? '全部' : c}
                </Button>
              ))}
            </div>

            {visibleSubs.length === 0 ? (
              <Card className='text-muted-foreground p-6 text-center text-xs'>
                暂无可用订阅链接
              </Card>
            ) : (
              visibleSubs.map((sub, i) => (
                <Card key={`${sub.name}-${i}`}>
                  <CardContent className='space-y-2 p-4'>
                    <div className='flex items-center justify-between gap-2'>
                      <div className='min-w-0'>
                        <p className='truncate text-sm font-semibold'>{sub.name}</p>
                        <p className='text-muted-foreground text-[11px]'>
                          {sub.client || sub.type}
                        </p>
                      </div>
                      <Badge variant='outline' className='text-[10px]'>
                        {sub.client || 'Clash'}
                      </Badge>
                    </div>
                    <p className='bg-muted truncate rounded-md px-2 py-1.5 font-mono text-[11px]'>
                      {sub.url}
                    </p>
                    <div className='flex gap-2'>
                      <Button
                        size='sm'
                        className='flex-1 gap-1.5 text-xs'
                        onClick={() => copyText(sub.url)}
                      >
                        {copiedUrl === sub.url ? (
                          <Check className='size-3.5' />
                        ) : (
                          <Copy className='size-3.5' />
                        )}
                        复制订阅链接
                      </Button>
                      <Button
                        size='sm'
                        variant='outline'
                        className='gap-1.5 text-xs'
                        onClick={() => setQrLink(sub)}
                      >
                        <QrCode className='size-3.5' />
                        二维码
                      </Button>
                    </div>
                  </CardContent>
                </Card>
              ))
            )}
          </TabsContent>

          {/* Announcements & Node Status Timeline */}
          <TabsContent value='news' className='mt-3 space-y-2.5'>
            {announcements.length === 0 ? (
              <Card className='text-muted-foreground p-6 text-center text-xs'>
                暂无公告或节点状态通知
              </Card>
            ) : (
              announcements.map((ann) => {
                const meta = categoryMeta(ann.category)
                return (
                  <Card key={ann.id}>
                    <CardContent className='space-y-1.5 p-4'>
                      <div className='flex flex-wrap items-center gap-1.5'>
                        {ann.pinned && (
                          <Badge className='gap-1 text-[10px]'>
                            <Pin className='size-2.5' />
                            置顶
                          </Badge>
                        )}
                        <Badge
                          variant='outline'
                          className={`text-[10px] ${meta.className}`}
                        >
                          {meta.label}
                        </Badge>
                        {ann.scope === 'packages' && (
                          <Badge variant='secondary' className='text-[10px]'>
                            套餐专属
                          </Badge>
                        )}
                      </div>
                      <h3 className='text-sm font-semibold'>{ann.title}</h3>
                      <p className='text-muted-foreground whitespace-pre-wrap text-xs leading-relaxed'>
                        {ann.content}
                      </p>
                      <p className='text-muted-foreground pt-1 font-mono text-[10px]'>
                        {new Date(ann.published_at).toLocaleString()}
                      </p>
                    </CardContent>
                  </Card>
                )
              })
            )}
          </TabsContent>

          {/* Renewal records */}
          <TabsContent value='renewals' className='mt-3 space-y-2.5'>
            <Button
              size='sm'
              variant='outline'
              className='w-full text-xs'
              onClick={() => {
                setRenewTarget(dash?.packages?.[0] ?? null)
                setRenewDays('30')
                setRenewOpen(true)
              }}
            >
              提交新的续费申请
            </Button>
            {(dash?.renewals ?? []).length === 0 ? (
              <Card className='text-muted-foreground p-6 text-center text-xs'>
                暂无续费申请记录
              </Card>
            ) : (
              (dash?.renewals ?? []).map((rr) => (
                <Card key={rr.id}>
                  <CardContent className='space-y-1 p-3.5 text-xs'>
                    <div className='flex items-center justify-between'>
                      <span className='font-semibold'>
                        #{rr.id} · {rr.package_name || '通用套餐'} (+{rr.requested_days}天)
                      </span>
                      <Badge
                        variant={
                          rr.status === 'approved'
                            ? 'default'
                            : rr.status === 'rejected'
                              ? 'destructive'
                              : 'secondary'
                        }
                        className='text-[10px]'
                      >
                        {rr.status === 'approved'
                          ? '已批准'
                          : rr.status === 'rejected'
                            ? '已驳回'
                            : '待审批'}
                      </Badge>
                    </div>
                    {rr.note && (
                      <p className='text-muted-foreground'>备注：{rr.note}</p>
                    )}
                    {rr.admin_note && (
                      <p className='text-primary'>回复：{rr.admin_note}</p>
                    )}
                    <p className='text-muted-foreground font-mono text-[10px]'>
                      {new Date(rr.created_at).toLocaleString()}
                    </p>
                  </CardContent>
                </Card>
              ))
            )}
          </TabsContent>
        </Tabs>
      </div>

      {/* QR Dialog */}
      <Dialog open={Boolean(qrLink)} onOpenChange={() => setQrLink(null)}>
        <DialogContent className='max-w-xs text-center'>
          <DialogHeader>
            <DialogTitle className='text-sm'>{qrLink?.name}</DialogTitle>
            <DialogDescription className='text-xs'>
              使用客户端扫码导入订阅
            </DialogDescription>
          </DialogHeader>
          {qrLink && (
            <div className='flex justify-center rounded-xl bg-white p-4'>
              <QRCodeSVG value={qrLink.url} size={200} />
            </div>
          )}
        </DialogContent>
      </Dialog>

      {/* Renewal Dialog */}
      <Dialog
        open={renewOpen}
        onOpenChange={(open) => {
          setRenewOpen(open)
          if (!open) {
            setRenewTarget(null)
            setRenewNote('')
          }
        }}
      >
        <DialogContent className='max-w-sm'>
          <DialogHeader>
            <DialogTitle className='text-sm'>提交续费申请</DialogTitle>
            <DialogDescription className='text-xs'>
              {renewTarget
                ? `套餐：${renewTarget.package_name}`
                : '管理员审核后将为您自动延长有效期并推送通知。'}
            </DialogDescription>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'>
              <Label className='text-xs'>期望续费天数</Label>
              <Input
                type='number'
                min={1}
                max={365}
                value={renewDays}
                onChange={(e) => setRenewDays(e.target.value)}
                className='font-mono text-xs'
              />
            </div>
            <div className='space-y-1'>
              <Label className='text-xs'>备注（选填）</Label>
              <Textarea
                value={renewNote}
                onChange={(e) => setRenewNote(e.target.value)}
                placeholder='例如：已转账 / 希望顺便增加流量...'
                className='h-20 text-xs'
              />
            </div>
          </div>
          <DialogFooter>
            <Button
              size='sm'
              disabled={renewMutation.isPending}
              onClick={() => renewMutation.mutate()}
            >
              {renewMutation.isPending && (
                <Loader2 className='mr-1.5 size-3.5 animate-spin' />
              )}
              提交工单
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
