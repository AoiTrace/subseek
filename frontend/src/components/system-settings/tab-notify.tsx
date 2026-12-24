import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Bell, FileText, RotateCcw, Save, Send } from 'lucide-react'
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
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { NotifyChannelsCard } from './notify-channels-card'
import {
  DEFAULT_DAILY_REPORT_TEMPLATE,
  updateExtendedSystemSettings,
  type ExtendedSystemSettings,
  type NotifyConfig,
} from './phase3-settings-api'

interface NotifyTabProps {
  active: boolean
  notifyConfig: NotifyConfig
  setNotifyConfig: (cfg: NotifyConfig) => void
  onSaveNotify: (updates: Partial<NotifyConfig>) => void
  onTestNotify: () => void
  isSavingNotify: boolean
  isTestingNotify: boolean
  extended: ExtendedSystemSettings
}

const TEMPLATE_VARS = [
  '{{date}}',
  '{{total_bytes}}',
  '{{total_up}}',
  '{{total_down}}',
  '{{total_traffic}}',
  '{{active_users}}',
  '{{online_servers}}',
  '{{total_servers}}',
  '{{top_users}}',
  '{{top_nodes}}',
]

const SAMPLE_CONTEXT: Record<string, string> = {
  '{{date}}': '2026-12-24',
  '{{total_bytes}}': '361.4 GiB',
  '{{total_up}}': '42.8 GiB',
  '{{total_down}}': '318.6 GiB',
  '{{total_traffic}}': '361.4 GiB',
  '{{active_users}}': '28',
  '{{online_servers}}': '6',
  '{{total_servers}}': '6',
  '{{top_users}}': '1. alice — 88.2 GiB\n2. bob — 54.7 GiB',
  '{{top_nodes}}': '1. 🇭🇰 HK-IEPL — 142.3 GiB\n2. 🇯🇵 JP-BGP — 96.5 GiB',
}

/**
 * Safe Markdown-like preview rendered strictly with React JSX nodes (no HTML injection).
 */
function SafeMarkdownPreview({ text }: { text: string }) {
  const lines = text.split('\n')
  return (
    <div className='space-y-1.5 text-sm leading-relaxed'>
      {lines.map((line, i) => {
        const trimmed = line.trim()
        if (!trimmed) return <div key={i} className='h-1.5' />
        if (trimmed.startsWith('## ')) {
          return (
            <h4 key={i} className='pt-2 text-sm font-semibold'>
              {trimmed.slice(3)}
            </h4>
          )
        }
        if (trimmed.startsWith('# ')) {
          return (
            <h3 key={i} className='text-base font-bold'>
              {trimmed.slice(2)}
            </h3>
          )
        }
        if (trimmed.startsWith('- ')) {
          return (
            <div key={i} className='flex gap-2 pl-2 text-xs sm:text-sm'>
              <span className='text-muted-foreground'>•</span>
              <span>{renderInlineBold(trimmed.slice(2))}</span>
            </div>
          )
        }
        return (
          <p key={i} className='text-xs sm:text-sm'>
            {renderInlineBold(trimmed)}
          </p>
        )
      })}
    </div>
  )
}

function renderInlineBold(line: string) {
  const parts = line.split(/(\*\*[^*]+\*\*)/g)
  return parts.map((part, idx) =>
    part.startsWith('**') && part.endsWith('**') && part.length > 4 ? (
      <strong key={idx} className='font-semibold'>
        {part.slice(2, -2)}
      </strong>
    ) : (
      <span key={idx}>{part}</span>
    )
  )
}

export function NotifyTab({
  active,
  notifyConfig,
  setNotifyConfig,
  onSaveNotify,
  onTestNotify,
  isSavingNotify,
  isTestingNotify,
  extended,
}: NotifyTabProps) {
  const queryClient = useQueryClient()
  const [template, setTemplate] = useState(extended.daily_report_template)
  const [dirty, setDirty] = useState(false)

  useEffect(() => {
    if (!dirty) {
      setTemplate(extended.daily_report_template)
    }
  }, [extended.daily_report_template, dirty])

  const saveTemplateMutation = useMutation({
    mutationFn: () =>
      updateExtendedSystemSettings({
        ...extended,
        daily_report_template: template,
      }),
    onSuccess: (saved) => {
      setDirty(false)
      setTemplate(saved.daily_report_template)
      queryClient.setQueryData(['system-settings-extended'], saved)
      toast.success('每日流量日报模板已保存')
    },
    onError: handleServerError,
  })

  const renderedPreview = useMemo(() => {
    let out = template
    for (const [k, v] of Object.entries(SAMPLE_CONTEXT)) {
      out = out.split(k).join(v)
    }
    return out
  }, [template])

  const eventSwitches: Array<{
    key: keyof NotifyConfig
    label: string
    desc: string
  }> = [
    { key: 'notify_subscribe_fetch', label: '订阅获取通知', desc: '客户端拉取订阅时推送' },
    { key: 'notify_login', label: '登录通知', desc: '账户登录面板时推送' },
    { key: 'notify_ip_ban', label: 'IP 封禁通知', desc: '防爆破触发封禁时推送' },
    { key: 'notify_silent_mode', label: '静默模式通知', desc: '静默模式启停变更时推送' },
    { key: 'notify_expiry', label: '订阅到期通知', desc: '用户订阅临近到期时推送' },
    { key: 'notify_daily_traffic', label: '每日流量日报', desc: '按设定时间推送汇总日报' },
    { key: 'notify_node_probe_offline', label: '节点探测离线', desc: '探测判定节点离线时推送' },
    { key: 'notify_node_probe_online', label: '节点探测恢复', desc: '离线节点恢复正常时推送' },
  ]

  return (
    <div className='space-y-6'>
      {/* 内置 Telegram 通知总开关与全局事件 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <Bell className='text-primary size-5' />
              内置 Telegram 通知与全局事件
            </CardTitle>
            <CardDescription className='mt-1'>
              总开关与事件开关控制所有渠道；下方可配置内置 Telegram Bot Token /
              Chat ID 并测试连通性。
            </CardDescription>
          </div>
          <div className='flex items-center gap-2'>
            <Label htmlFor='notify-master-switch' className='text-sm'>
              推送总开关
            </Label>
            <Switch
              id='notify-master-switch'
              checked={notifyConfig.notify_enabled}
              disabled={isSavingNotify}
              onCheckedChange={(checked) =>
                onSaveNotify({ notify_enabled: checked })
              }
            />
          </div>
        </CardHeader>
        <CardContent className='space-y-5'>
          <div className='grid grid-cols-1 gap-4 sm:grid-cols-2'>
            <div className='space-y-1.5'>
              <Label htmlFor='builtin-tg-token'>Telegram Bot Token</Label>
              <Input
                id='builtin-tg-token'
                value={notifyConfig.telegram_bot_token}
                onChange={(e) =>
                  setNotifyConfig({
                    ...notifyConfig,
                    telegram_bot_token: e.target.value,
                  })
                }
                onBlur={() =>
                  onSaveNotify({
                    telegram_bot_token: notifyConfig.telegram_bot_token,
                  })
                }
                placeholder='123456:ABC-DEF...'
                className='font-mono text-xs'
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='builtin-tg-chat'>Telegram Chat ID</Label>
              <Input
                id='builtin-tg-chat'
                value={notifyConfig.telegram_chat_id}
                onChange={(e) =>
                  setNotifyConfig({
                    ...notifyConfig,
                    telegram_chat_id: e.target.value,
                  })
                }
                onBlur={() =>
                  onSaveNotify({
                    telegram_chat_id: notifyConfig.telegram_chat_id,
                  })
                }
                placeholder='-1001234567890'
                className='font-mono text-xs'
              />
            </div>
          </div>

          <div className='grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4'>
            {eventSwitches.map((ev) => (
              <label
                key={ev.key}
                className='flex cursor-pointer items-start gap-2.5 rounded-lg border p-3'
              >
                <Checkbox
                  checked={notifyConfig[ev.key] === true}
                  onCheckedChange={(checked) =>
                    onSaveNotify({ [ev.key]: checked === true })
                  }
                />
                <div>
                  <div className='text-sm font-medium'>{ev.label}</div>
                  <div className='text-muted-foreground text-xs'>{ev.desc}</div>
                </div>
              </label>
            ))}
          </div>

          <div className='flex flex-wrap items-center justify-between gap-3 border-t pt-3'>
            <div className='flex items-center gap-2'>
              <Label htmlFor='daily-report-time' className='text-sm'>
                每日流量日报发送时间
              </Label>
              <Input
                id='daily-report-time'
                type='time'
                value={notifyConfig.notify_daily_traffic_time}
                onChange={(e) =>
                  setNotifyConfig({
                    ...notifyConfig,
                    notify_daily_traffic_time: e.target.value,
                  })
                }
                onBlur={() =>
                  onSaveNotify({
                    notify_daily_traffic_time:
                      notifyConfig.notify_daily_traffic_time,
                  })
                }
                className='h-8 w-28 text-xs'
              />
            </div>
            <div className='flex gap-2'>
              <Button
                type='button'
                variant='outline'
                size='sm'
                disabled={
                  isTestingNotify ||
                  !notifyConfig.telegram_bot_token ||
                  !notifyConfig.telegram_chat_id
                }
                onClick={onTestNotify}
              >
                <Send className='mr-1.5 size-3.5' />
                {isTestingNotify ? '发送中…' : '发送测试通知'}
              </Button>
              <Button
                type='button'
                size='sm'
                disabled={isSavingNotify}
                onClick={() => onSaveNotify({})}
              >
                <Save className='mr-1.5 size-3.5' />
                保存 Telegram 配置
              </Button>
            </div>
          </div>
        </CardContent>
      </Card>

      {/* 6 大外部渠道细粒度事件订阅矩阵 */}
      <NotifyChannelsCard
        active={active}
        notifyEnabled={notifyConfig.notify_enabled}
      />

      {/* 每日流量日报 Markdown 模板编辑器与实时预览 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <FileText className='text-primary size-5' />
              每日流量日报 Markdown 模板
            </CardTitle>
            <CardDescription className='mt-1'>
              编辑日报 Markdown 模板并实时预览渲染效果；点击变量标签即可追加到模板末尾。
            </CardDescription>
          </div>
          <div className='flex items-center gap-2'>
            {dirty && <Badge variant='secondary'>未保存变更</Badge>}
            <Button
              type='button'
              variant='outline'
              size='sm'
              onClick={() => {
                setTemplate(DEFAULT_DAILY_REPORT_TEMPLATE)
                setDirty(true)
              }}
            >
              <RotateCcw className='mr-1.5 size-3.5' />
              恢复默认模板
            </Button>
            <Button
              type='button'
              size='sm'
              disabled={saveTemplateMutation.isPending}
              onClick={() => saveTemplateMutation.mutate()}
            >
              <Save className='mr-1.5 size-3.5' />
              {saveTemplateMutation.isPending ? '保存中…' : '保存日报模板'}
            </Button>
          </div>
        </CardHeader>
        <CardContent className='space-y-4'>
          <div className='flex flex-wrap gap-1.5'>
            {TEMPLATE_VARS.map((v) => (
              <button
                key={v}
                type='button'
                onClick={() => {
                  setTemplate((prev) => `${prev}${prev.endsWith('\n') ? '' : '\n'}${v}`)
                  setDirty(true)
                }}
                className='bg-muted hover:bg-accent rounded border px-2 py-0.5 font-mono text-[11px] transition-colors'
              >
                {v}
              </button>
            ))}
          </div>
          <div className='grid gap-4 lg:grid-cols-2'>
            <div className='space-y-1.5'>
              <Label htmlFor='daily-report-template'>模板源码 (Markdown)</Label>
              <Textarea
                id='daily-report-template'
                value={template}
                onChange={(e) => {
                  setTemplate(e.target.value)
                  setDirty(true)
                }}
                rows={13}
                className='font-mono text-xs'
              />
            </div>
            <div className='space-y-1.5'>
              <Label>实时渲染预览（示例数据）</Label>
              <div className='bg-muted/30 min-h-[270px] rounded-md border p-4'>
                <SafeMarkdownPreview text={renderedPreview} />
              </div>
            </div>
          </div>
        </CardContent>
      </Card>
    </div>
  )
}
