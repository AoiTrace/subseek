import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  Bell,
  Check,
  Copy,
  ExternalLink,
  KeyRound,
  Loader2,
  Pin,
  Send,
  Unlink,
} from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  categoryMeta,
  createUserBindToken,
  createUserRenewal,
  getUserAnnouncements,
  getUserTGBinding,
  listUserRenewals,
  unbindUserTG,
} from './api'
import type { BindTokenResult } from './types'

export function UserAnnouncementsView() {
  const queryClient = useQueryClient()
  const [filterCat, setFilterCat] = useState<string>('all')
  const [bindToken, setBindToken] = useState<BindTokenResult | null>(null)
  const [remainingSec, setRemainingSec] = useState(0)
  const [copied, setCopied] = useState(false)
  const [renewDays, setRenewDays] = useState('30')
  const [renewNote, setRenewNote] = useState('')

  const bindingQuery = useQuery({
    queryKey: ['user', 'tg-binding'],
    queryFn: getUserTGBinding,
  })
  const announcementsQuery = useQuery({
    queryKey: ['user', 'announcements'],
    queryFn: getUserAnnouncements,
  })
  const renewalsQuery = useQuery({
    queryKey: ['user', 'renewals'],
    queryFn: listUserRenewals,
  })

  useEffect(() => {
    if (!bindToken) {
      setRemainingSec(0)
      return
    }
    const tick = () => {
      const s = Math.max(
        0,
        Math.floor((new Date(bindToken.expires_at).getTime() - Date.now()) / 1000)
      )
      setRemainingSec(s)
    }
    tick()
    const timer = window.setInterval(tick, 1000)
    return () => window.clearInterval(timer)
  }, [bindToken])

  const tokenMutation = useMutation({
    mutationFn: createUserBindToken,
    onSuccess: (res) => {
      setBindToken(res)
      toast.success('已生成 10 分钟一次性绑定码')
    },
    onError: () => toast.error('生成绑定码失败'),
  })

  const unbindMutation = useMutation({
    mutationFn: unbindUserTG,
    onSuccess: () => {
      setBindToken(null)
      queryClient.invalidateQueries({ queryKey: ['user', 'tg-binding'] })
      toast.success('已解除 Telegram 绑定')
    },
  })

  const renewMutation = useMutation({
    mutationFn: () =>
      createUserRenewal({
        user_package_id: 0,
        requested_days: Number(renewDays) || 30,
        note: renewNote.trim(),
      }),
    onSuccess: () => {
      setRenewNote('')
      queryClient.invalidateQueries({ queryKey: ['user', 'renewals'] })
      toast.success('续费申请已提交，等待管理员处理')
    },
  })

  const filtered = (announcementsQuery.data ?? []).filter(
    (a) => filterCat === 'all' || a.category === filterCat
  )

  const copyCommand = async () => {
    if (!bindToken) return
    await navigator.clipboard.writeText(bindToken.command)
    setCopied(true)
    toast.success('已复制绑定命令')
    setTimeout(() => setCopied(false), 1500)
  }

  const info = bindingQuery.data

  return (
    <div className='grid gap-6 lg:grid-cols-12'>
      {/* Left: Announcements feed */}
      <div className='space-y-4 lg:col-span-8'>
        <div className='flex flex-wrap items-center gap-1.5'>
          {[
            ['all', '全部'],
            ['general', '常规'],
            ['maintenance', '维护'],
            ['gfw_blocked', '被墙告警'],
            ['gfw_recovered', '恢复通知'],
            ['promo', '活动'],
          ].map(([key, label]) => (
            <Button
              key={key}
              size='sm'
              variant={filterCat === key ? 'default' : 'outline'}
              className='h-7 rounded-full px-3 text-xs'
              onClick={() => setFilterCat(key)}
            >
              {label}
            </Button>
          ))}
        </div>

        {announcementsQuery.isLoading ? (
          <Card className='text-muted-foreground flex h-32 items-center justify-center text-sm'>
            <Loader2 className='mr-2 size-4 animate-spin' />
            加载公告...
          </Card>
        ) : filtered.length === 0 ? (
          <Card className='text-muted-foreground p-8 text-center text-sm'>
            当前没有可见公告
          </Card>
        ) : (
          filtered.map((ann) => {
            const meta = categoryMeta(ann.category)
            return (
              <Card key={ann.id}>
                <CardHeader className='pb-2'>
                  <div className='flex flex-wrap items-center gap-2'>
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
                        所属套餐定向通知
                      </Badge>
                    )}
                  </div>
                  <CardTitle className='text-base'>{ann.title}</CardTitle>
                  <CardDescription className='font-mono text-[11px]'>
                    发布于 {new Date(ann.published_at).toLocaleString()}
                  </CardDescription>
                </CardHeader>
                <CardContent>
                  <p className='text-muted-foreground whitespace-pre-wrap text-sm leading-relaxed'>
                    {ann.content}
                  </p>
                </CardContent>
              </Card>
            )
          })
        )}
      </div>

      {/* Right: TG Binding & Renewals */}
      <div className='space-y-4 lg:col-span-4'>
        <Card>
          <CardHeader className='pb-3'>
            <CardTitle className='flex items-center gap-2 text-sm'>
              <Send className='text-primary size-4' />
              Telegram 账号绑定
            </CardTitle>
            <CardDescription className='text-xs'>
              绑定后可接收 7/3/1 天到期提醒、被墙通知，并使用 `/traffic`、`/sub` 与 Mini App。
            </CardDescription>
          </CardHeader>
          <CardContent className='space-y-3'>
            {info?.bound && info.binding ? (
              <div className='space-y-3'>
                <div className='bg-muted/60 rounded-lg p-3 text-xs'>
                  <p className='font-semibold'>已绑定 Telegram</p>
                  <p className='text-muted-foreground mt-1 font-mono'>
                    ID: {info.binding.tg_user_id}
                    {info.binding.tg_username
                      ? ` (@${info.binding.tg_username})`
                      : ''}
                  </p>
                </div>
                <div className='flex gap-2'>
                  <Button asChild size='sm' className='flex-1 gap-1.5 text-xs'>
                    <Link to='/tg-app'>
                      <ExternalLink className='size-3.5' />
                      打开 Mini App
                    </Link>
                  </Button>
                  <Button
                    size='sm'
                    variant='outline'
                    className='gap-1.5 text-xs'
                    disabled={unbindMutation.isPending}
                    onClick={() => unbindMutation.mutate()}
                  >
                    <Unlink className='size-3.5' />
                    解绑
                  </Button>
                </div>
              </div>
            ) : (
              <div className='space-y-3'>
                <Button
                  size='sm'
                  className='w-full gap-1.5 text-xs'
                  disabled={tokenMutation.isPending}
                  onClick={() => tokenMutation.mutate()}
                >
                  <KeyRound className='size-3.5' />
                  生成一次性绑定码
                </Button>
                {bindToken && (
                  <div className='bg-muted/60 space-y-2 rounded-lg border p-3 text-xs'>
                    <div className='flex items-center justify-between'>
                      <span className='font-medium'>向 Bot 发送以下命令</span>
                      <Badge variant='outline' className='font-mono text-[10px]'>
                        {remainingSec > 0 ? `${remainingSec}s` : '已过期'}
                      </Badge>
                    </div>
                    <div className='flex items-center gap-1.5'>
                      <code className='bg-background flex-1 truncate rounded border px-2 py-1 font-mono text-[11px]'>
                        {bindToken.command}
                      </code>
                      <Button
                        size='icon'
                        variant='outline'
                        className='size-7 shrink-0'
                        onClick={copyCommand}
                      >
                        {copied ? (
                          <Check className='size-3.5' />
                        ) : (
                          <Copy className='size-3.5' />
                        )}
                      </Button>
                    </div>
                    {info?.bot_username && (
                      <p className='text-muted-foreground text-[11px]'>
                        Bot：@{info.bot_username}
                      </p>
                    )}
                  </div>
                )}
                <Button asChild size='sm' variant='outline' className='w-full text-xs'>
                  <Link to='/tg-app'>预览 /tg-app 自助门户</Link>
                </Button>
              </div>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className='pb-3'>
            <CardTitle className='flex items-center gap-2 text-sm'>
              <Bell className='text-primary size-4' />
              快速续费申请
            </CardTitle>
          </CardHeader>
          <CardContent className='space-y-3'>
            <div className='grid grid-cols-3 gap-2'>
              <div className='space-y-1'>
                <Label className='text-[11px]'>天数</Label>
                <Input
                  type='number'
                  min={1}
                  max={365}
                  value={renewDays}
                  onChange={(e) => setRenewDays(e.target.value)}
                  className='h-8 font-mono text-xs'
                />
              </div>
              <div className='col-span-2 space-y-1'>
                <Label className='text-[11px]'>备注</Label>
                <Input
                  placeholder='备注信息'
                  value={renewNote}
                  onChange={(e) => setRenewNote(e.target.value)}
                  className='h-8 text-xs'
                />
              </div>
            </div>
            <Button
              size='sm'
              className='w-full text-xs'
              disabled={renewMutation.isPending}
              onClick={() => renewMutation.mutate()}
            >
              提交续费工单
            </Button>

            {(renewalsQuery.data ?? []).slice(0, 4).map((rr) => (
              <div
                key={rr.id}
                className='flex items-center justify-between rounded border px-2.5 py-1.5 text-xs'
              >
                <span className='truncate'>
                  #{rr.id} · +{rr.requested_days}天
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
                  {rr.status}
                </Badge>
              </div>
            ))}
          </CardContent>
        </Card>
      </div>
    </div>
  )
}
