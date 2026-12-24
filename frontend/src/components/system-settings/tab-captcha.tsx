import { useEffect, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { CheckCircle2, ShieldAlert, ShieldCheck, Stethoscope } from 'lucide-react'
import { toast } from 'sonner'
import { api } from '@/lib/api'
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
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

interface SelfTestResult {
  ok: boolean
  public_enabled: boolean
  site_key_present: boolean
  secret_key_present: boolean
  message: string
  checked_at: string
}

export function CaptchaTab() {
  const [siteKey, setSiteKey] = useState('')
  const [secretKey, setSecretKey] = useState('')
  const [testResult, setTestResult] = useState<SelfTestResult | null>(null)

  const settings = useQuery({
    queryKey: ['turnstile-settings'],
    queryFn: async () =>
      (await api.get('/api/admin/security/turnstile')).data as {
        site_key: string
        secret_key: string
        enabled: boolean
      },
  })

  useEffect(() => {
    if (!settings.data) return
    setSiteKey(settings.data.site_key ?? '')
    setSecretKey(settings.data.secret_key ?? '')
  }, [settings.data])

  const saveMutation = useMutation({
    mutationFn: async () =>
      api.put('/api/admin/security/turnstile', {
        site_key: siteKey.trim(),
        secret_key: secretKey.trim(),
      }),
    onSuccess: () => {
      void settings.refetch()
      toast.success('Turnstile 设置已保存')
    },
    onError: handleServerError,
  })

  const selfTestMutation = useMutation({
    mutationFn: async (): Promise<SelfTestResult> => {
      const pubRes = await api.get('/api/captcha/config')
      const pub = pubRes.data as { enabled?: boolean; site_key?: string }
      const adminRes = await api.get('/api/admin/security/turnstile')
      const adm = adminRes.data as {
        enabled?: boolean
        site_key?: string
        secret_key?: string
      }
      const siteOk = Boolean(adm.site_key?.trim() && pub.site_key?.trim())
      const secretOk = Boolean(adm.secret_key?.trim())
      const pubEnabled = Boolean(pub.enabled)
      const ok = pubEnabled ? siteOk && secretOk : !adm.site_key && !adm.secret_key
      let message = 'Turnstile 当前已关闭（两项密钥均为留空）'
      if (pubEnabled && siteOk && secretOk) {
        message = '在线自测通过：公共接口 /api/captcha/config 已下发 Site Key 且密钥配置完整'
      } else if (!ok) {
        message = '配置不一致：请确认 Site Key 与 Secret Key 均已填写并点击保存'
      }
      return {
        ok,
        public_enabled: pubEnabled,
        site_key_present: siteOk,
        secret_key_present: secretOk,
        message,
        checked_at: new Date().toLocaleTimeString(),
      }
    },
    onSuccess: (res) => {
      setTestResult(res)
      if (res.ok) toast.success('Turnstile 配置状态自测正常')
      else toast.warning(res.message)
    },
    onError: () => toast.error('自测请求失败，请检查后端 /api/captcha/config'),
  })

  return (
    <div className='space-y-6'>
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <ShieldCheck className='text-primary size-5' />
              Cloudflare Turnstile 人机验证
            </CardTitle>
            <CardDescription className='mt-1'>
              同时填写 Site Key 和 Secret Key 后，登录页自动启用 Turnstile 人机验证；两项留空保存即可关闭。
            </CardDescription>
          </div>
          <Badge variant={settings.data?.enabled ? 'default' : 'secondary'}>
            {settings.data?.enabled ? '已启用' : '未启用'}
          </Badge>
        </CardHeader>
        <CardContent className='space-y-4'>
          <div className='grid grid-cols-1 gap-4 sm:grid-cols-2'>
            <div className='space-y-1.5'>
              <Label htmlFor='turnstile-site-key'>Site Key（公钥）</Label>
              <Input
                id='turnstile-site-key'
                value={siteKey}
                onChange={(e) => setSiteKey(e.target.value)}
                placeholder='0x4AAAA...'
                className='font-mono text-xs'
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='turnstile-secret-key'>Secret Key（私钥）</Label>
              <Input
                id='turnstile-secret-key'
                type='password'
                value={secretKey}
                onChange={(e) => setSecretKey(e.target.value)}
                placeholder='0x4AAAA...'
                className='font-mono text-xs'
              />
            </div>
          </div>

          <div className='flex flex-wrap gap-2'>
            <Button
              type='button'
              disabled={settings.isLoading || saveMutation.isPending}
              onClick={() => saveMutation.mutate()}
            >
              {saveMutation.isPending ? '保存中…' : '保存 Turnstile 设置'}
            </Button>
            <Button
              type='button'
              variant='outline'
              disabled={selfTestMutation.isPending}
              onClick={() => selfTestMutation.mutate()}
            >
              <Stethoscope className='mr-1.5 size-4' />
              {selfTestMutation.isPending ? '自测中…' : '在线配置状态自测'}
            </Button>
          </div>

          {testResult && (
            <div
              className={`rounded-lg border p-4 text-sm ${
                testResult.ok
                  ? 'border-emerald-500/40 bg-emerald-500/10'
                  : 'border-amber-500/40 bg-amber-500/10'
              }`}
            >
              <div className='flex items-center gap-2 font-medium'>
                {testResult.ok ? (
                  <CheckCircle2 className='size-4 text-emerald-600 dark:text-emerald-400' />
                ) : (
                  <ShieldAlert className='size-4 text-amber-600 dark:text-amber-400' />
                )}
                <span>{testResult.message}</span>
              </div>
              <div className='text-muted-foreground mt-2 flex flex-wrap gap-3 text-xs'>
                <span>
                  公共端点状态：{testResult.public_enabled ? '已开启' : '未开启'}
                </span>
                <span>
                  Site Key：{testResult.site_key_present ? '已下发' : '缺失'}
                </span>
                <span>
                  Secret Key：{testResult.secret_key_present ? '已存储' : '缺失'}
                </span>
                <span>检测时间：{testResult.checked_at}</span>
              </div>
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  )
}
