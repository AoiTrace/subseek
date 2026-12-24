import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  BellRing,
  Bot,
  Check,
  ExternalLink,
  Gauge,
  GitCompareArrows,
  Loader2,
  Pin,
  Plus,
  Send,
  Trash2,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import {
  SpeedtestWorkbenchDock,
  TemplateDiffDialog,
} from '@/features/speedbench'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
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
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import {
  approveRenewal,
  categoryMeta,
  createAnnouncement,
  deleteAnnouncement,
  getBotConfig,
  getBotStatus,
  listAdminAnnouncements,
  listAdminRenewals,
  listPackageOptions,
  listReminderAudits,
  listTGBindings,
  rejectRenewal,
  testBotConnection,
  triggerReminderScan,
  updateAnnouncement,
  updateBotConfig,
} from './api'
import type {
  Announcement,
  AnnouncementCategory,
  AnnouncementScope,
  BotMode,
  RenewalRequest,
} from './types'

export function AdminTgBotConsole() {
  const queryClient = useQueryClient()
  const [dockOpen, setDockOpen] = useState(false)
  const [diffOpen, setDiffOpen] = useState(false)

  // Announcement dialog state
  const [annDialogOpen, setAnnDialogOpen] = useState(false)
  const [editingAnn, setEditingAnn] = useState<Announcement | null>(null)
  const [annTitle, setAnnTitle] = useState('')
  const [annContent, setAnnContent] = useState('')
  const [annScope, setAnnScope] = useState<AnnouncementScope>('all')
  const [annTargetIds, setAnnTargetIds] = useState<number[]>([])
  const [annCategory, setAnnCategory] =
    useState<AnnouncementCategory>('general')
  const [annPinned, setAnnPinned] = useState(false)
  const [annPushUsers, setAnnPushUsers] = useState(false)
  const [annPushChannel, setAnnPushChannel] = useState('')

  // Renewal approval dialog state
  const [approving, setApproving] = useState<RenewalRequest | null>(null)
  const [approveDays, setApproveDays] = useState('30')
  const [approveCode, setApproveCode] = useState('')
  const [approveNote, setApproveNote] = useState('')
  const [rejecting, setRejecting] = useState<RenewalRequest | null>(null)
  const [rejectNote, setRejectNote] = useState('')

  // Bot config form state
  const [botEnabled, setBotEnabled] = useState(false)
  const [botMode, setBotMode] = useState<BotMode>('webhook')
  const [botTokenInput, setBotTokenInput] = useState('')
  const [webhookSecretInput, setWebhookSecretInput] = useState('')
  const [webhookURL, setWebhookURL] = useState('')
  const [miniAppURL, setMiniAppURL] = useState('')
  const [broadcastChatID, setBroadcastChatID] = useState('')
  const [reminderEnabled, setReminderEnabled] = useState(false)
  const [reminderDaysInput, setReminderDaysInput] = useState('7,3,1')

  const configQuery = useQuery({
    queryKey: ['admin', 'tgbot', 'config'],
    queryFn: getBotConfig,
  })
  const statusQuery = useQuery({
    queryKey: ['admin', 'tgbot', 'status'],
    queryFn: getBotStatus,
    refetchInterval: 10_000,
  })
  const announcementsQuery = useQuery({
    queryKey: ['admin', 'announcements'],
    queryFn: listAdminAnnouncements,
  })
  const renewalsQuery = useQuery({
    queryKey: ['admin', 'tgbot', 'renewals'],
    queryFn: () => listAdminRenewals(),
  })
  const bindingsQuery = useQuery({
    queryKey: ['admin', 'tgbot', 'bindings'],
    queryFn: listTGBindings,
  })
  const remindersQuery = useQuery({
    queryKey: ['admin', 'tgbot', 'reminders'],
    queryFn: () => listReminderAudits(50),
  })
  const packagesQuery = useQuery({
    queryKey: ['admin', 'packages', 'options'],
    queryFn: listPackageOptions,
  })

  useEffect(() => {
    const cfg = configQuery.data
    if (!cfg) return
    setBotEnabled(cfg.bot_enabled)
    setBotMode(cfg.bot_mode)
    setWebhookURL(cfg.webhook_url)
    setMiniAppURL(cfg.mini_app_url)
    setBroadcastChatID(cfg.broadcast_chat_id)
    setReminderEnabled(cfg.reminder_enabled)
    setReminderDaysInput((cfg.reminder_days ?? [7, 3, 1]).join(','))
  }, [configQuery.data])

  const saveConfigMutation = useMutation({
    mutationFn: () => {
      const days = reminderDaysInput
        .split(/[,，\s]+/)
        .map((x) => Number(x.trim()))
        .filter((n) => Number.isFinite(n) && n > 0 && n <= 90)
      return updateBotConfig({
        bot_enabled: botEnabled,
        bot_mode: botMode,
        bot_token: botTokenInput.trim() || undefined,
        webhook_secret: webhookSecretInput.trim() || undefined,
        webhook_url: webhookURL.trim(),
        mini_app_url: miniAppURL.trim(),
        broadcast_chat_id: broadcastChatID.trim(),
        reminder_enabled: reminderEnabled,
        reminder_days: days.length > 0 ? days : [7, 3, 1],
      })
    },
    onSuccess: () => {
      setBotTokenInput('')
      setWebhookSecretInput('')
      queryClient.invalidateQueries({ queryKey: ['admin', 'tgbot'] })
      toast.success('Bot 配置已保存并热生效')
    },
    onError: (err: unknown) => {
      toast.error(
        (err as { response?: { data?: { error?: string } } })?.response?.data
          ?.error ?? '保存失败'
      )
    },
  })

  const testBotMutation = useMutation({
    mutationFn: () => testBotConnection(Boolean(broadcastChatID.trim())),
    onSuccess: (res) => {
      toast.success(`Bot 连通正常：@${res.bot.username}`)
      queryClient.invalidateQueries({ queryKey: ['admin', 'tgbot'] })
    },
    onError: (err: unknown) => {
      toast.error(
        (err as { response?: { data?: { error?: string } } })?.response?.data
          ?.error ?? 'Bot 测试失败'
      )
    },
  })

  const scanRemindersMutation = useMutation({
    mutationFn: triggerReminderScan,
    onSuccess: (rep) => {
      toast.success(
        `扫描 ${rep.scanned} 个套餐：触发 ${rep.triggered}（TG ${rep.tg_sent} / SMTP ${rep.smtp_sent}），跳过 ${rep.skipped}`
      )
      queryClient.invalidateQueries({ queryKey: ['admin', 'tgbot', 'reminders'] })
    },
  })

  const saveAnnMutation = useMutation({
    mutationFn: () => {
      const payload = {
        title: annTitle.trim(),
        content: annContent.trim(),
        scope: annScope,
        target_package_ids: annScope === 'packages' ? annTargetIds : [],
        category: annCategory,
        pinned: annPinned,
        push_tg_bound_users: annPushUsers,
        push_tg_channel_id: annPushChannel.trim(),
      }
      return editingAnn
        ? updateAnnouncement(editingAnn.id, payload)
        : createAnnouncement(payload)
    },
    onSuccess: () => {
      setAnnDialogOpen(false)
      resetAnnForm()
      queryClient.invalidateQueries({ queryKey: ['admin', 'announcements'] })
      toast.success(editingAnn ? '公告已更新' : '公告已发布')
    },
    onError: (err: unknown) => {
      toast.error(
        (err as { response?: { data?: { error?: string } } })?.response?.data
          ?.error ?? '保存公告失败'
      )
    },
  })

  const deleteAnnMutation = useMutation({
    mutationFn: deleteAnnouncement,
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['admin', 'announcements'] })
      toast.success('公告已删除')
    },
  })

  const approveMutation = useMutation({
    mutationFn: () =>
      approveRenewal(approving!.id, {
        duration_days: Number(approveDays) || approving!.requested_days,
        redeem_code: approveCode.trim() || undefined,
        admin_note: approveNote.trim() || undefined,
      }),
    onSuccess: () => {
      setApproving(null)
      setApproveCode('')
      setApproveNote('')
      queryClient.invalidateQueries({ queryKey: ['admin', 'tgbot', 'renewals'] })
      toast.success('已批准续费并回推通知')
    },
  })

  const rejectMutation = useMutation({
    mutationFn: () =>
      rejectRenewal(rejecting!.id, { admin_note: rejectNote.trim() }),
    onSuccess: () => {
      setRejecting(null)
      setRejectNote('')
      queryClient.invalidateQueries({ queryKey: ['admin', 'tgbot', 'renewals'] })
      toast.info('已驳回续费工单')
    },
  })

  const resetAnnForm = () => {
    setEditingAnn(null)
    setAnnTitle('')
    setAnnContent('')
    setAnnScope('all')
    setAnnTargetIds([])
    setAnnCategory('general')
    setAnnPinned(false)
    setAnnPushUsers(false)
    setAnnPushChannel('')
  }

  const openEditAnn = (ann: Announcement) => {
    setEditingAnn(ann)
    setAnnTitle(ann.title)
    setAnnContent(ann.content)
    setAnnScope(ann.scope)
    setAnnTargetIds(ann.target_package_ids ?? [])
    setAnnCategory(ann.category)
    setAnnPinned(ann.pinned)
    setAnnPushUsers(ann.push_tg_bound_users)
    setAnnPushChannel(ann.push_tg_channel_id)
    setAnnDialogOpen(true)
  }

  const status = statusQuery.data
  const pendingRenewals = (renewalsQuery.data ?? []).filter(
    (r) => r.status === 'pending'
  ).length

  return (
    <div className='space-y-6'>
      {/* Status & Quick Tools Bar */}
      <div className='flex flex-wrap items-center justify-between gap-3 rounded-xl border p-3'>
        <div className='flex flex-wrap items-center gap-2 text-xs'>
          <Badge variant={status?.bot_enabled ? 'default' : 'secondary'}>
            Bot: {status?.bot_enabled ? `已启用 (${status.bot_mode})` : '已关闭'}
          </Badge>
          <Badge variant={status?.reminder_enabled ? 'default' : 'secondary'}>
            7/3/1 提醒: {status?.reminder_enabled ? '巡检中' : '已关闭'}
          </Badge>
          <Badge variant='outline' className='font-mono'>
            后台协程: {status?.active_workers ?? 0}
          </Badge>
          {status?.bot_username && (
            <Badge variant='outline'>@{status.bot_username}</Badge>
          )}
        </div>
        <div className='flex flex-wrap items-center gap-2'>
          <Button asChild size='sm' variant='outline' className='gap-1.5 text-xs'>
            <Link to='/tg-app'>
              <ExternalLink className='size-3.5' />
              预览 /tg-app
            </Link>
          </Button>
          <Button
            size='sm'
            variant='outline'
            className='gap-1.5 text-xs'
            onClick={() => setDiffOpen(true)}
          >
            <GitCompareArrows className='size-3.5' />
            模板 Diff 预览
          </Button>
          <Button
            size='sm'
            className='gap-1.5 text-xs'
            onClick={() => setDockOpen(true)}
          >
            <Gauge className='size-3.5' />
            多线程测速工作台
          </Button>
        </div>
      </div>

      <Tabs defaultValue='announcements' className='w-full'>
        <TabsList>
          <TabsTrigger value='announcements' className='gap-1.5'>
            <BellRing className='size-4' />
            公告中心 ({announcementsQuery.data?.length ?? 0})
          </TabsTrigger>
          <TabsTrigger value='renewals' className='gap-1.5'>
            <Send className='size-4' />
            续费审批 ({pendingRenewals})
          </TabsTrigger>
          <TabsTrigger value='bot' className='gap-1.5'>
            <Bot className='size-4' />
            Bot 与双渠道提醒
          </TabsTrigger>
        </TabsList>

        {/* Tab 1: Announcements */}
        <TabsContent value='announcements' className='mt-4 space-y-4'>
          <div className='flex justify-end'>
            <Button
              size='sm'
              className='gap-1.5'
              onClick={() => {
                resetAnnForm()
                setAnnDialogOpen(true)
              }}
            >
              <Plus className='size-4' />
              发布新公告
            </Button>
          </div>
          <Card>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>标题与类型</TableHead>
                  <TableHead>定向范围</TableHead>
                  <TableHead>TG 推送数</TableHead>
                  <TableHead>发布时间</TableHead>
                  <TableHead className='text-right'>操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(announcementsQuery.data ?? []).length === 0 ? (
                  <TableRow>
                    <TableCell
                      colSpan={5}
                      className='text-muted-foreground py-8 text-center text-sm'
                    >
                      暂无公告
                    </TableCell>
                  </TableRow>
                ) : (
                  (announcementsQuery.data ?? []).map((ann) => {
                    const meta = categoryMeta(ann.category)
                    return (
                      <TableRow key={ann.id}>
                        <TableCell>
                          <div className='flex flex-wrap items-center gap-1.5'>
                            {ann.pinned && (
                              <Pin className='text-primary size-3.5' />
                            )}
                            <span className='font-medium'>{ann.title}</span>
                            <Badge
                              variant='outline'
                              className={`text-[10px] ${meta.className}`}
                            >
                              {meta.label}
                            </Badge>
                          </div>
                          <p className='text-muted-foreground line-clamp-1 max-w-md text-xs'>
                            {ann.content}
                          </p>
                        </TableCell>
                        <TableCell className='text-xs'>
                          {ann.scope === 'all'
                            ? '全部用户'
                            : `套餐: ${ann.target_package_ids.join(', ')}`}
                        </TableCell>
                        <TableCell className='font-mono text-xs'>
                          {ann.tg_pushed_count}
                        </TableCell>
                        <TableCell className='text-muted-foreground font-mono text-xs'>
                          {new Date(ann.published_at).toLocaleString()}
                        </TableCell>
                        <TableCell className='text-right'>
                          <div className='flex justify-end gap-1'>
                            <Button
                              size='sm'
                              variant='ghost'
                              className='h-7 px-2 text-xs'
                              onClick={() => openEditAnn(ann)}
                            >
                              编辑
                            </Button>
                            <Button
                              size='icon'
                              variant='ghost'
                              className='text-destructive size-7'
                              onClick={() => deleteAnnMutation.mutate(ann.id)}
                            >
                              <Trash2 className='size-3.5' />
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    )
                  })
                )}
              </TableBody>
            </Table>
          </Card>
        </TabsContent>

        {/* Tab 2: Renewals */}
        <TabsContent value='renewals' className='mt-4'>
          <Card>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>工单</TableHead>
                  <TableHead>用户 / 套餐</TableHead>
                  <TableHead>申请天数</TableHead>
                  <TableHead>来源 / 备注</TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead className='text-right'>审批</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(renewalsQuery.data ?? []).length === 0 ? (
                  <TableRow>
                    <TableCell
                      colSpan={6}
                      className='text-muted-foreground py-8 text-center text-sm'
                    >
                      暂无续费工单
                    </TableCell>
                  </TableRow>
                ) : (
                  (renewalsQuery.data ?? []).map((rr) => (
                    <TableRow key={rr.id}>
                      <TableCell className='font-mono text-xs'>
                        #{rr.id}
                      </TableCell>
                      <TableCell>
                        <div className='text-sm font-medium'>{rr.username}</div>
                        <div className='text-muted-foreground text-xs'>
                          {rr.package_name || `实例 #${rr.user_package_id}`}
                        </div>
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        +{rr.requested_days} 天
                      </TableCell>
                      <TableCell className='text-xs'>
                        <Badge variant='outline' className='mr-1 text-[10px]'>
                          {rr.source}
                        </Badge>
                        {rr.note}
                      </TableCell>
                      <TableCell>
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
                      </TableCell>
                      <TableCell className='text-right'>
                        {rr.status === 'pending' ? (
                          <div className='flex justify-end gap-1'>
                            <Button
                              size='sm'
                              className='h-7 gap-1 px-2 text-xs'
                              onClick={() => {
                                setApproving(rr)
                                setApproveDays(String(rr.requested_days))
                              }}
                            >
                              <Check className='size-3.5' />
                              批准
                            </Button>
                            <Button
                              size='sm'
                              variant='destructive'
                              className='h-7 gap-1 px-2 text-xs'
                              onClick={() => setRejecting(rr)}
                            >
                              <X className='size-3.5' />
                              驳回
                            </Button>
                          </div>
                        ) : (
                          <span className='text-muted-foreground text-xs'>
                            {rr.processed_by}
                          </span>
                        )}
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </Card>
        </TabsContent>

        {/* Tab 3: Bot Config & Reminders */}
        <TabsContent value='bot' className='mt-4 space-y-6'>
          <div className='grid gap-6 lg:grid-cols-12'>
            <Card className='lg:col-span-7'>
              <CardHeader>
                <CardTitle className='text-base'>内置 Telegram Bot 配置</CardTitle>
                <CardDescription className='text-xs'>
                  Token 经 AES-256-GCM 加密落盘；Webhook Secret 仅存 SHA-256 哈希；默认关闭实现零常驻开销。
                </CardDescription>
              </CardHeader>
              <CardContent className='space-y-4'>
                <div className='flex flex-wrap items-center gap-6'>
                  <div className='flex items-center gap-2'>
                    <Switch
                      checked={botEnabled}
                      onCheckedChange={setBotEnabled}
                    />
                    <Label className='text-sm'>启用 TG Bot</Label>
                  </div>
                  <div className='flex items-center gap-2'>
                    <Switch
                      checked={reminderEnabled}
                      onCheckedChange={setReminderEnabled}
                    />
                    <Label className='text-sm'>启用临期双渠道提醒</Label>
                  </div>
                </div>

                <div className='grid gap-3 sm:grid-cols-2'>
                  <div className='space-y-1'>
                    <Label className='text-xs'>接收模式</Label>
                    <Select
                      value={botMode}
                      onValueChange={(v) => setBotMode(v as BotMode)}
                    >
                      <SelectTrigger className='h-9 text-xs'>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value='webhook'>
                          Webhook (/api/public/tg/webhook)
                        </SelectItem>
                        <SelectItem value='polling'>
                          Long-Polling (getUpdates)
                        </SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                  <div className='space-y-1'>
                    <Label className='text-xs'>临期提醒档位（天，逗号分隔）</Label>
                    <Input
                      value={reminderDaysInput}
                      onChange={(e) => setReminderDaysInput(e.target.value)}
                      placeholder='7,3,1'
                      className='h-9 font-mono text-xs'
                    />
                  </div>
                </div>

                <div className='space-y-1'>
                  <Label className='text-xs'>
                    Bot Token（留空保持不变
                    {configQuery.data?.bot_token_masked
                      ? ` · 当前: ${configQuery.data.bot_token_masked}`
                      : ''}
                    ）
                  </Label>
                  <Input
                    type='password'
                    placeholder='123456:ABC-DEF...'
                    value={botTokenInput}
                    onChange={(e) => setBotTokenInput(e.target.value)}
                    className='h-9 font-mono text-xs'
                  />
                </div>

                <div className='grid gap-3 sm:grid-cols-2'>
                  <div className='space-y-1'>
                    <Label className='text-xs'>
                      Webhook Secret Token（留空保留
                      {configQuery.data?.webhook_secret_prefix
                        ? ` · 前缀 ${configQuery.data.webhook_secret_prefix}`
                        : ''}
                      ）
                    </Label>
                    <Input
                      type='password'
                      value={webhookSecretInput}
                      onChange={(e) => setWebhookSecretInput(e.target.value)}
                      placeholder='用于 X-Telegram-Bot-Api-Secret-Token 验签'
                      className='h-9 font-mono text-xs'
                    />
                  </div>
                  <div className='space-y-1'>
                    <Label className='text-xs'>群组 / 频道广播 Chat ID</Label>
                    <Input
                      value={broadcastChatID}
                      onChange={(e) => setBroadcastChatID(e.target.value)}
                      placeholder='-1001234567890'
                      className='h-9 font-mono text-xs'
                    />
                  </div>
                </div>

                <div className='grid gap-3 sm:grid-cols-2'>
                  <div className='space-y-1'>
                    <Label className='text-xs'>Webhook 公网回调 URL</Label>
                    <Input
                      value={webhookURL}
                      onChange={(e) => setWebhookURL(e.target.value)}
                      placeholder='https://panel.example.com/api/public/tg/webhook'
                      className='h-9 font-mono text-xs'
                    />
                  </div>
                  <div className='space-y-1'>
                    <Label className='text-xs'>Mini App URL</Label>
                    <Input
                      value={miniAppURL}
                      onChange={(e) => setMiniAppURL(e.target.value)}
                      placeholder='https://panel.example.com/tg-app'
                      className='h-9 font-mono text-xs'
                    />
                  </div>
                </div>

                <div className='flex flex-wrap gap-2 pt-2'>
                  <Button
                    size='sm'
                    disabled={saveConfigMutation.isPending}
                    onClick={() => saveConfigMutation.mutate()}
                  >
                    {saveConfigMutation.isPending && (
                      <Loader2 className='mr-1.5 size-3.5 animate-spin' />
                    )}
                    保存并热应用
                  </Button>
                  <Button
                    size='sm'
                    variant='outline'
                    disabled={testBotMutation.isPending}
                    onClick={() => testBotMutation.mutate()}
                  >
                    测试连通性
                  </Button>
                  <Button
                    size='sm'
                    variant='secondary'
                    disabled={scanRemindersMutation.isPending}
                    onClick={() => scanRemindersMutation.mutate()}
                  >
                    立即执行 7/3/1 提醒扫描
                  </Button>
                </div>
              </CardContent>
            </Card>

            <Card className='lg:col-span-5'>
              <CardHeader>
                <CardTitle className='text-base'>
                  已绑定用户 ({bindingsQuery.data?.length ?? 0})
                </CardTitle>
              </CardHeader>
              <CardContent className='max-h-72 overflow-auto'>
                <div className='space-y-2'>
                  {(bindingsQuery.data ?? []).length === 0 ? (
                    <p className='text-muted-foreground py-6 text-center text-xs'>
                      暂无绑定用户
                    </p>
                  ) : (
                    (bindingsQuery.data ?? []).map((b) => (
                      <div
                        key={b.tg_user_id}
                        className='flex items-center justify-between rounded-lg border px-3 py-2 text-xs'
                      >
                        <div>
                          <p className='font-medium'>{b.username}</p>
                          <p className='text-muted-foreground font-mono text-[11px]'>
                            TG {b.tg_user_id}
                            {b.tg_username ? ` (@${b.tg_username})` : ''}
                          </p>
                        </div>
                        <span className='text-muted-foreground font-mono text-[10px]'>
                          {new Date(b.bound_at).toLocaleDateString()}
                        </span>
                      </div>
                    ))
                  )}
                </div>
              </CardContent>
            </Card>
          </div>

          <Card>
            <CardHeader>
              <CardTitle className='text-base'>
                临期双渠道提醒审计记录
              </CardTitle>
            </CardHeader>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>用户 / 套餐实例</TableHead>
                  <TableHead>档位</TableHead>
                  <TableHead>到期快照</TableHead>
                  <TableHead>TG 状态</TableHead>
                  <TableHead>SMTP 状态</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(remindersQuery.data ?? []).length === 0 ? (
                  <TableRow>
                    <TableCell
                      colSpan={5}
                      className='text-muted-foreground py-6 text-center text-xs'
                    >
                      暂无提醒记录
                    </TableCell>
                  </TableRow>
                ) : (
                  (remindersQuery.data ?? []).map((rem) => (
                    <TableRow key={rem.id}>
                      <TableCell className='text-xs'>
                        {rem.username} · #{rem.user_package_id}
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        {rem.days_before}d
                      </TableCell>
                      <TableCell className='font-mono text-xs'>
                        {rem.expires_at_snapshot}
                      </TableCell>
                      <TableCell>
                        <Badge
                          variant={rem.tg_sent ? 'default' : 'secondary'}
                          className='text-[10px]'
                        >
                          {rem.tg_sent ? '已发送' : rem.tg_error || '未发'}
                        </Badge>
                      </TableCell>
                      <TableCell>
                        <Badge
                          variant={rem.smtp_sent ? 'default' : 'secondary'}
                          className='text-[10px]'
                        >
                          {rem.smtp_sent ? '已发送' : rem.smtp_error || '未发'}
                        </Badge>
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </Card>
        </TabsContent>
      </Tabs>

      {/* Create/Edit Announcement Dialog */}
      <Dialog open={annDialogOpen} onOpenChange={setAnnDialogOpen}>
        <DialogContent className='max-w-lg'>
          <DialogHeader>
            <DialogTitle className='text-base'>
              {editingAnn ? '编辑公告' : '发布新公告'}
            </DialogTitle>
            <DialogDescription className='text-xs'>
              支持全局或按套餐 ID 精准定向可见范围与 TG 推送。
            </DialogDescription>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'>
              <Label className='text-xs'>标题</Label>
              <Input
                value={annTitle}
                onChange={(e) => setAnnTitle(e.target.value)}
                placeholder='例如：香港专线维护通知'
              />
            </div>
            <div className='space-y-1'>
              <Label className='text-xs'>正文内容</Label>
              <Textarea
                value={annContent}
                onChange={(e) => setAnnContent(e.target.value)}
                className='h-28 text-xs'
              />
            </div>
            <div className='grid grid-cols-2 gap-3'>
              <div className='space-y-1'>
                <Label className='text-xs'>分类</Label>
                <Select
                  value={annCategory}
                  onValueChange={(v) =>
                    setAnnCategory(v as AnnouncementCategory)
                  }
                >
                  <SelectTrigger className='h-9 text-xs'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='general'>常规公告</SelectItem>
                    <SelectItem value='maintenance'>维护通知</SelectItem>
                    <SelectItem value='gfw_blocked'>被墙告警</SelectItem>
                    <SelectItem value='gfw_recovered'>恢复通知</SelectItem>
                    <SelectItem value='promo'>优惠活动</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>可见范围</Label>
                <Select
                  value={annScope}
                  onValueChange={(v) => setAnnScope(v as AnnouncementScope)}
                >
                  <SelectTrigger className='h-9 text-xs'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='all'>全部用户</SelectItem>
                    <SelectItem value='packages'>指定套餐定向</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>

            {annScope === 'packages' && (
              <div className='space-y-2 rounded-lg border p-3'>
                <Label className='text-xs'>选择目标套餐</Label>
                {(packagesQuery.data ?? []).length === 0 ? (
                  <p className='text-muted-foreground text-xs'>
                    暂无套餐选项，请先在套餐中心创建套餐
                  </p>
                ) : (
                  <div className='grid grid-cols-2 gap-2'>
                    {(packagesQuery.data ?? []).map((p) => (
                      <label
                        key={p.id}
                        className='flex cursor-pointer items-center gap-2 text-xs'
                      >
                        <Checkbox
                          checked={annTargetIds.includes(p.id)}
                          onCheckedChange={() =>
                            setAnnTargetIds((prev) =>
                              prev.includes(p.id)
                                ? prev.filter((x) => x !== p.id)
                                : [...prev, p.id]
                            )
                          }
                        />
                        <span className='truncate'>
                          {p.name} (#{p.id})
                        </span>
                      </label>
                    ))}
                  </div>
                )}
              </div>
            )}

            <div className='flex flex-wrap items-center gap-5 pt-1'>
              <div className='flex items-center gap-2'>
                <Switch checked={annPinned} onCheckedChange={setAnnPinned} />
                <Label className='text-xs'>置顶显示</Label>
              </div>
              <div className='flex items-center gap-2'>
                <Switch
                  checked={annPushUsers}
                  onCheckedChange={setAnnPushUsers}
                />
                <Label className='text-xs'>推送给受影响 TG 绑定用户</Label>
              </div>
            </div>

            <div className='space-y-1'>
              <Label className='text-xs'>附加推送群组/频道 Chat ID（选填）</Label>
              <Input
                value={annPushChannel}
                onChange={(e) => setAnnPushChannel(e.target.value)}
                placeholder='-1001234567890'
                className='h-8 font-mono text-xs'
              />
            </div>
          </div>
          <DialogFooter>
            <Button
              size='sm'
              disabled={saveAnnMutation.isPending}
              onClick={() => saveAnnMutation.mutate()}
            >
              {editingAnn ? '保存更新' : '发布公告'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Approve Renewal Dialog */}
      <Dialog
        open={Boolean(approving)}
        onOpenChange={(o) => !o && setApproving(null)}
      >
        <DialogContent className='max-w-sm'>
          <DialogHeader>
            <DialogTitle className='text-sm'>
              批准续费工单 #{approving?.id}
            </DialogTitle>
            <DialogDescription className='text-xs'>
              用户：{approving?.username} · 套餐：{approving?.package_name}
            </DialogDescription>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'>
              <Label className='text-xs'>延长天数</Label>
              <Input
                type='number'
                value={approveDays}
                onChange={(e) => setApproveDays(e.target.value)}
                className='font-mono text-xs'
              />
            </div>
            <div className='space-y-1'>
              <Label className='text-xs'>绑定兑换码（选填，优先核销兑换码）</Label>
              <Input
                value={approveCode}
                onChange={(e) => setApproveCode(e.target.value)}
                placeholder='留空则直接延长天数'
                className='font-mono text-xs uppercase'
              />
            </div>
            <div className='space-y-1'>
              <Label className='text-xs'>回复备注</Label>
              <Input
                value={approveNote}
                onChange={(e) => setApproveNote(e.target.value)}
                className='text-xs'
              />
            </div>
          </div>
          <DialogFooter>
            <Button
              size='sm'
              disabled={approveMutation.isPending}
              onClick={() => approveMutation.mutate()}
            >
              确认批准
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Reject Renewal Dialog */}
      <Dialog
        open={Boolean(rejecting)}
        onOpenChange={(o) => !o && setRejecting(null)}
      >
        <DialogContent className='max-w-sm'>
          <DialogHeader>
            <DialogTitle className='text-sm'>
              驳回续费工单 #{rejecting?.id}
            </DialogTitle>
          </DialogHeader>
          <Textarea
            value={rejectNote}
            onChange={(e) => setRejectNote(e.target.value)}
            placeholder='请输入驳回原因...'
            className='h-20 text-xs'
          />
          <DialogFooter>
            <Button
              size='sm'
              variant='destructive'
              disabled={rejectMutation.isPending}
              onClick={() => rejectMutation.mutate()}
            >
              确认驳回
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Mounted standalone speedbench dock & template diff preview for direct access */}
      <SpeedtestWorkbenchDock
        open={dockOpen}
        onOpenChange={setDockOpen}
        hideFloatingTrigger
      />
      <TemplateDiffDialog open={diffOpen} onOpenChange={setDiffOpen} />
    </div>
  )
}
