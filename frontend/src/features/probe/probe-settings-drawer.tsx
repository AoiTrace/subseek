import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Copy, KeyRound, RefreshCw, Shield } from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Separator } from '@/components/ui/separator'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { rotateProbeToken, updateProbeSettings } from './api'
import type { PortalSettings } from './types'

interface ProbeSettingsDrawerProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  settings: PortalSettings
  schedulerRunning: boolean
}

const CF_WORKER_EXAMPLE = `// Cloudflare Workers 外置探针反代示例（HTTP + WebSocket）
export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    const target = new URL(env.SUBSEEK_ORIGIN + url.pathname + url.search);
    const headers = new Headers(request.headers);
    headers.set('X-Subseek-Probe-Token', env.PROBE_TOKEN);
    return fetch(target.toString(), {
      method: request.method,
      headers,
      body: request.body,
    });
  },
};`

export function ProbeSettingsDrawer({
  open,
  onOpenChange,
  settings,
  schedulerRunning,
}: ProbeSettingsDrawerProps) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState<PortalSettings>(settings)
  const [newToken, setNewToken] = useState<string>('')

  useEffect(() => {
    setForm(settings)
  }, [settings, open])

  const saveMutation = useMutation({
    mutationFn: () =>
      updateProbeSettings({
        enabled: form.enabled,
        disguise_mode: form.disguise_mode,
        require_token_for_api: form.require_token_for_api,
        site_title: form.site_title,
        globe_enabled: form.globe_enabled,
        ping_alert_loss_pct: Number(form.ping_alert_loss_pct),
        ping_alert_p95_ms: Number(form.ping_alert_p95_ms),
        ping_alert_jitter_ms: Number(form.ping_alert_jitter_ms),
        gfw_consensus_min_sources: Number(form.gfw_consensus_min_sources),
        gfw_auto_announce: form.gfw_auto_announce,
        schedule_enabled: form.schedule_enabled,
        schedule_interval_sec: Number(form.schedule_interval_sec),
      }),
    onSuccess: () => {
      toast.success('探针门户与伪装设置已保存')
      queryClient.invalidateQueries({ queryKey: ['probe-center-overview'] })
      queryClient.invalidateQueries({ queryKey: ['public-probe-mode'] })
    },
    onError: () => toast.error('保存失败，请检查参数范围'),
  })

  const rotateMutation = useMutation({
    mutationFn: rotateProbeToken,
    onSuccess: (data) => {
      setNewToken(data.token)
      toast.success('已生成新探针 Token，请立即复制保存（仅显示一次）')
      queryClient.invalidateQueries({ queryKey: ['probe-center-overview'] })
    },
    onError: () => toast.error('轮换 Token 失败'),
  })

  const copyText = (text: string, msg: string) => {
    void navigator.clipboard?.writeText(text)
    toast.success(msg)
  }

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className='w-full overflow-y-auto sm:max-w-lg'>
        <SheetHeader>
          <SheetTitle className='flex items-center gap-2'>
            <Shield className='text-primary size-5' />
            伪装探针模式与 Token 管理
          </SheetTitle>
          <SheetDescription>
            配置访客伪装大盘、X-Subseek-Probe-Token 鉴权、告警阈值、被墙共识与按需巡检调度。
          </SheetDescription>
        </SheetHeader>

        <div className='mt-6 space-y-6 pb-8'>
          {/* Disguise & Public Access */}
          <section className='space-y-4'>
            <h3 className='text-sm font-semibold'>门户与伪装模式</h3>
            <div className='flex items-center justify-between gap-4'>
              <div>
                <Label>启用内置探针公开 API</Label>
                <p className='text-muted-foreground text-xs'>关闭后所有 /api/public/probe-* 返回 403。</p>
              </div>
              <Switch checked={form.enabled} onCheckedChange={(v) => setForm({ ...form, enabled: v })} />
            </div>
            <div className='flex items-center justify-between gap-4'>
              <div>
                <Label>开启伪装探针模式</Label>
                <p className='text-muted-foreground text-xs'>
                  未登录访客打开站点时展示纯净状态监控大盘，隐蔽原登录页；管理员可通过{' '}
                  <kbd className='rounded border px-1 font-mono text-[10px]'>Ctrl+Shift+L</kbd> 或连点页脚状态徽章 5 次呼出登录框。
                </p>
              </div>
              <Switch
                checked={form.disguise_mode}
                onCheckedChange={(v) => setForm({ ...form, disguise_mode: v })}
              />
            </div>
            <div className='flex items-center justify-between gap-4'>
              <div>
                <Label>公开 API 强制校验 Token</Label>
                <p className='text-muted-foreground text-xs'>开启后必须携带 X-Subseek-Probe-Token；伪装公开浏览可关闭此项（始终脱敏）。</p>
              </div>
              <Switch
                checked={form.require_token_for_api}
                onCheckedChange={(v) => setForm({ ...form, require_token_for_api: v })}
              />
            </div>
            <div className='flex items-center justify-between gap-4'>
              <div>
                <Label>启用 3D 旋转地球</Label>
              </div>
              <Switch
                checked={form.globe_enabled}
                onCheckedChange={(v) => setForm({ ...form, globe_enabled: v })}
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='probe-site-title'>伪装站点标题</Label>
              <Input
                id='probe-site-title'
                value={form.site_title}
                onChange={(e) => setForm({ ...form, site_title: e.target.value })}
                placeholder='Subseek Status'
              />
            </div>
          </section>

          <Separator />

          {/* Token Management */}
          <section className='space-y-3'>
            <div className='flex items-center justify-between'>
              <h3 className='flex items-center gap-1.5 text-sm font-semibold'>
                <KeyRound className='size-4' />
                X-Subseek-Probe-Token
              </h3>
              <Button
                type='button'
                size='sm'
                variant='outline'
                disabled={rotateMutation.isPending}
                onClick={() => rotateMutation.mutate()}
              >
                <RefreshCw className={`mr-1.5 size-3.5 ${rotateMutation.isPending ? 'animate-spin' : ''}`} />
                轮换生成新 Token
              </Button>
            </div>
            <p className='text-muted-foreground text-xs'>
              服务端仅存储 SHA-256 哈希并使用常量时间比对；当前前缀：
              <code className='bg-muted ml-1 rounded px-1.5 py-0.5'>
                {settings.has_token ? `${settings.probe_token_prefix}…` : '未生成'}
              </code>
            </p>
            {newToken ? (
              <div className='space-y-2 rounded-lg border border-amber-500/40 bg-amber-500/10 p-3'>
                <div className='text-xs font-medium text-amber-800 dark:text-amber-300'>
                  新 Token（关闭抽屉后不再显示）
                </div>
                <div className='flex items-center gap-2'>
                  <code className='bg-background flex-1 overflow-x-auto rounded border px-2 py-1 text-xs'>
                    {newToken}
                  </code>
                  <Button
                    type='button'
                    size='icon'
                    variant='outline'
                    onClick={() => copyText(newToken, 'Token 已复制')}
                  >
                    <Copy className='size-4' />
                  </Button>
                </div>
              </div>
            ) : null}

            <div className='space-y-1.5'>
              <div className='flex items-center justify-between'>
                <span className='text-muted-foreground text-xs'>Cloudflare Workers 外置反代示例</span>
                <Button
                  type='button'
                  variant='ghost'
                  size='sm'
                  className='h-6 px-2 text-xs'
                  onClick={() => copyText(CF_WORKER_EXAMPLE, '已复制 Workers 示例')}
                >
                  复制代码
                </Button>
              </div>
              <pre className='bg-muted overflow-x-auto rounded-md p-2.5 text-[11px] leading-relaxed'>
                {CF_WORKER_EXAMPLE}
              </pre>
            </div>
          </section>

          <Separator />

          {/* Alert & GFW Consensus */}
          <section className='space-y-3'>
            <h3 className='text-sm font-semibold'>Ping 告警阈值与被墙共识</h3>
            <div className='grid grid-cols-3 gap-2.5'>
              <div className='space-y-1'>
                <Label className='text-xs'>丢包 (%)</Label>
                <Input
                  type='number'
                  step='0.5'
                  value={form.ping_alert_loss_pct}
                  onChange={(e) => setForm({ ...form, ping_alert_loss_pct: Number(e.target.value) })}
                />
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>P95 (ms)</Label>
                <Input
                  type='number'
                  value={form.ping_alert_p95_ms}
                  onChange={(e) => setForm({ ...form, ping_alert_p95_ms: Number(e.target.value) })}
                />
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>抖动 (ms)</Label>
                <Input
                  type='number'
                  value={form.ping_alert_jitter_ms}
                  onChange={(e) => setForm({ ...form, ping_alert_jitter_ms: Number(e.target.value) })}
                />
              </div>
            </div>
            <div className='grid grid-cols-2 gap-3 pt-1'>
              <div className='space-y-1'>
                <Label className='text-xs'>GFW 共识最少源数</Label>
                <Input
                  type='number'
                  min={1}
                  max={20}
                  value={form.gfw_consensus_min_sources}
                  onChange={(e) => setForm({ ...form, gfw_consensus_min_sources: Number(e.target.value) })}
                />
              </div>
              <div className='flex items-center justify-between pt-5'>
                <Label className='text-xs'>自动发布公告</Label>
                <Switch
                  checked={form.gfw_auto_announce}
                  onCheckedChange={(v) => setForm({ ...form, gfw_auto_announce: v })}
                />
              </div>
            </div>
          </section>

          <Separator />

          {/* Optional Zero-Idle Scheduler */}
          <section className='space-y-3'>
            <div className='flex items-center justify-between gap-4'>
              <div>
                <h3 className='text-sm font-semibold'>定时巡检调度器</h3>
                <p className='text-muted-foreground text-xs'>
                  默认关闭 = 零常驻后台 Goroutine；当前状态：{schedulerRunning ? '运行中' : '已休眠'}
                </p>
              </div>
              <Switch
                checked={form.schedule_enabled}
                onCheckedChange={(v) => setForm({ ...form, schedule_enabled: v })}
              />
            </div>
            {form.schedule_enabled ? (
              <div className='space-y-1'>
                <Label className='text-xs'>巡检间隔（秒，30–86400）</Label>
                <Input
                  type='number'
                  min={30}
                  max={86400}
                  value={form.schedule_interval_sec}
                  onChange={(e) => setForm({ ...form, schedule_interval_sec: Number(e.target.value) })}
                />
              </div>
            ) : null}
          </section>

          <Button className='w-full' disabled={saveMutation.isPending} onClick={() => saveMutation.mutate()}>
            {saveMutation.isPending ? '保存中…' : '保存全部设置'}
          </Button>
        </div>
      </SheetContent>
    </Sheet>
  )
}
