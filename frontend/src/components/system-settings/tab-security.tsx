import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Save, Shield } from 'lucide-react'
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
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import {
  updateExtendedSystemSettings,
  type ExtendedSystemSettings,
  type SecuritySettings,
  type UserConfig,
} from './phase3-settings-api'

interface SecurityTabProps {
  config: UserConfig
  loadingConfig: boolean
  isSavingConfig: boolean
  onUpdateConfig: (updates: Partial<UserConfig>) => void
  extended: ExtendedSystemSettings
  onJumpToCaptcha: () => void
}

export function SecurityTab({
  config,
  loadingConfig,
  isSavingConfig,
  onUpdateConfig,
  extended,
  onJumpToCaptcha,
}: SecurityTabProps) {
  const queryClient = useQueryClient()
  const [loginRateMaxAttempts, setLoginRateMaxAttempts] = useState(
    config.login_rate_max_attempts
  )
  const [loginRateWindow, setLoginRateWindow] = useState(
    config.login_rate_window
  )
  const [loginRateLockDuration, setLoginRateLockDuration] = useState(
    config.login_rate_lock_duration
  )
  const [bruteForceMaxFailures, setBruteForceMaxFailures] = useState(
    config.brute_force_max_failures
  )
  const [bruteForceWindow, setBruteForceWindow] = useState(
    config.brute_force_window
  )
  const [bruteForceBlockDuration, setBruteForceBlockDuration] = useState(
    config.brute_force_block_duration
  )
  const [subRateLimitMax, setSubRateLimitMax] = useState(
    config.sub_rate_limit_max
  )
  const [subRateLimitWindow, setSubRateLimitWindow] = useState(
    config.sub_rate_limit_window
  )
  const [security, setSecurity] = useState<SecuritySettings>(extended.security)
  const [securityDirty, setSecurityDirty] = useState(false)

  useEffect(() => {
    setLoginRateMaxAttempts(config.login_rate_max_attempts)
    setLoginRateWindow(config.login_rate_window)
    setLoginRateLockDuration(config.login_rate_lock_duration)
    setBruteForceMaxFailures(config.brute_force_max_failures)
    setBruteForceWindow(config.brute_force_window)
    setBruteForceBlockDuration(config.brute_force_block_duration)
    setSubRateLimitMax(config.sub_rate_limit_max)
    setSubRateLimitWindow(config.sub_rate_limit_window)
  }, [config])

  useEffect(() => {
    if (!securityDirty) {
      setSecurity(extended.security)
    }
  }, [extended.security, securityDirty])

  const saveExtrasMutation = useMutation({
    mutationFn: () =>
      updateExtendedSystemSettings({
        ...extended,
        security,
      }),
    onSuccess: (saved) => {
      setSecurityDirty(false)
      setSecurity(saved.security)
      queryClient.setQueryData(['system-settings-extended'], saved)
      toast.success('安全扩展策略已保存')
    },
    onError: handleServerError,
  })

  return (
    <div className='space-y-6'>
      {/* 存量安全防护配置 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <Shield className='text-primary size-5' />
              访问防护、限流与防爆破
            </CardTitle>
            <CardDescription className='mt-1'>
              配置登录限流、订阅暴力探测自动封禁、未知/浏览器 UA 拦截与订阅频率限制。
            </CardDescription>
          </div>
          <Button type='button' variant='outline' size='sm' onClick={onJumpToCaptcha}>
            前往「验证」配置 Turnstile
          </Button>
        </CardHeader>
        <CardContent className='space-y-6'>
          <div className='flex items-start justify-between gap-4'>
            <div className='flex-1'>
              <h4 className='text-sm font-medium'>不封禁本地 / 内网 IP</h4>
              <p className='text-muted-foreground mt-1 text-xs'>
                反代 / Docker 场景下，若上游未传 X-Forwarded-For，主控可能将所有用户视作同一本机
                IP。开启后，loopback / 内网 / 私有网段 IP 跳过封禁与频率限制（登录账户维度仍生效）。
              </p>
            </div>
            <Switch
              checked={config.skip_local_ip}
              onCheckedChange={(v) => onUpdateConfig({ skip_local_ip: v })}
              disabled={loadingConfig || isSavingConfig}
            />
          </div>

          <hr className='border-border/50' />

          <div className='flex items-start justify-between gap-4'>
            <div className='flex-1'>
              <h4 className='text-sm font-medium'>禁止未知 / 浏览器 UA 访问订阅</h4>
              <p className='text-muted-foreground mt-1 text-xs'>
                开启后仅允许 Clash、Stash、Loon、Quantumult X、Surge、sing-box、v2ray
                等可识别的代理客户端获取订阅；浏览器、爬虫等未知 UA 一律拦截。
              </p>
            </div>
            <Switch
              checked={config.block_unknown_subscription_ua}
              onCheckedChange={(v) =>
                onUpdateConfig({ block_unknown_subscription_ua: v })
              }
              disabled={loadingConfig || isSavingConfig}
            />
          </div>

          <hr className='border-border/50' />

          <div className='space-y-3'>
            <h4 className='text-sm font-medium'>登录限流保护</h4>
            <p className='text-muted-foreground text-xs'>
              限制登录失败次数，防止暴力破解密码
            </p>
            <div className='grid grid-cols-1 gap-3 sm:grid-cols-3'>
              <div className='space-y-1'>
                <Label className='text-xs'>最大尝试次数</Label>
                <Input
                  type='number'
                  min={1}
                  value={loginRateMaxAttempts}
                  onChange={(e) =>
                    setLoginRateMaxAttempts(Number(e.target.value) || 5)
                  }
                  disabled={loadingConfig || isSavingConfig}
                />
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>时间窗口 (分钟)</Label>
                <Input
                  type='number'
                  min={1}
                  value={loginRateWindow}
                  onChange={(e) =>
                    setLoginRateWindow(Number(e.target.value) || 60)
                  }
                  disabled={loadingConfig || isSavingConfig}
                />
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>锁定时长 (分钟)</Label>
                <Input
                  type='number'
                  min={1}
                  value={loginRateLockDuration}
                  onChange={(e) =>
                    setLoginRateLockDuration(Number(e.target.value) || 60)
                  }
                  disabled={loadingConfig || isSavingConfig}
                />
              </div>
            </div>
          </div>

          <hr className='border-border/50' />

          <div className='space-y-3'>
            <div className='flex items-center justify-between'>
              <div>
                <h4 className='text-sm font-medium'>订阅暴力探测自动封禁</h4>
                <p className='text-muted-foreground text-xs'>
                  访问不存在的订阅链接多次后自动封禁来源 IP
                </p>
              </div>
              <Switch
                checked={config.brute_force_enabled}
                onCheckedChange={(v) =>
                  onUpdateConfig({ brute_force_enabled: v })
                }
                disabled={loadingConfig || isSavingConfig}
              />
            </div>
            {config.brute_force_enabled && (
              <div className='grid grid-cols-1 gap-3 sm:grid-cols-3'>
                <div className='space-y-1'>
                  <Label className='text-xs'>最大失败次数</Label>
                  <Input
                    type='number'
                    min={1}
                    value={bruteForceMaxFailures}
                    onChange={(e) =>
                      setBruteForceMaxFailures(Number(e.target.value) || 5)
                    }
                    disabled={loadingConfig || isSavingConfig}
                  />
                </div>
                <div className='space-y-1'>
                  <Label className='text-xs'>统计窗口 (分钟)</Label>
                  <Input
                    type='number'
                    min={1}
                    value={bruteForceWindow}
                    onChange={(e) =>
                      setBruteForceWindow(Number(e.target.value) || 1440)
                    }
                    disabled={loadingConfig || isSavingConfig}
                  />
                </div>
                <div className='space-y-1'>
                  <Label className='text-xs'>封禁时长 (分钟)</Label>
                  <Input
                    type='number'
                    min={1}
                    value={bruteForceBlockDuration}
                    onChange={(e) =>
                      setBruteForceBlockDuration(Number(e.target.value) || 1440)
                    }
                    disabled={loadingConfig || isSavingConfig}
                  />
                </div>
              </div>
            )}
          </div>

          <hr className='border-border/50' />

          <div className='space-y-3'>
            <div className='flex items-center justify-between'>
              <div>
                <h4 className='text-sm font-medium'>订阅拉取频率限制</h4>
                <p className='text-muted-foreground text-xs'>
                  限制每个 IP 获取订阅的频率，防止枚举与恶意抓取
                </p>
              </div>
              <Switch
                checked={config.sub_rate_limit_enabled}
                onCheckedChange={(v) =>
                  onUpdateConfig({ sub_rate_limit_enabled: v })
                }
                disabled={loadingConfig || isSavingConfig}
              />
            </div>
            {config.sub_rate_limit_enabled && (
              <div className='grid grid-cols-1 gap-3 sm:grid-cols-2'>
                <div className='space-y-1'>
                  <Label className='text-xs'>最大请求次数</Label>
                  <Input
                    type='number'
                    min={1}
                    value={subRateLimitMax}
                    onChange={(e) =>
                      setSubRateLimitMax(Number(e.target.value) || 30)
                    }
                    disabled={loadingConfig || isSavingConfig}
                  />
                </div>
                <div className='space-y-1'>
                  <Label className='text-xs'>时间窗口 (分钟)</Label>
                  <Input
                    type='number'
                    min={1}
                    value={subRateLimitWindow}
                    onChange={(e) =>
                      setSubRateLimitWindow(Number(e.target.value) || 120)
                    }
                    disabled={loadingConfig || isSavingConfig}
                  />
                </div>
              </div>
            )}
          </div>

          <Button
            className='w-full sm:w-auto'
            onClick={() =>
              onUpdateConfig({
                login_rate_max_attempts: loginRateMaxAttempts,
                login_rate_window: loginRateWindow,
                login_rate_lock_duration: loginRateLockDuration,
                brute_force_enabled: config.brute_force_enabled,
                brute_force_max_failures: bruteForceMaxFailures,
                brute_force_window: bruteForceWindow,
                brute_force_block_duration: bruteForceBlockDuration,
                sub_rate_limit_enabled: config.sub_rate_limit_enabled,
                sub_rate_limit_max: subRateLimitMax,
                sub_rate_limit_window: subRateLimitWindow,
                skip_local_ip: config.skip_local_ip,
                block_unknown_subscription_ua:
                  config.block_unknown_subscription_ua,
              })
            }
            disabled={loadingConfig || isSavingConfig}
          >
            <Save className='mr-1.5 size-4' />
            保存安全配置
          </Button>
        </CardContent>
      </Card>

      {/* 内网白名单与客户端动态 IP 白名单 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle>内网目标放行与客户端动态 IP 白名单</CardTitle>
            <CardDescription className='mt-1'>
              控制允许转发/抓取的内网终点白名单，以及用户免登录直连加白的有效时长。
            </CardDescription>
          </div>
          {securityDirty && <Badge variant='secondary'>未保存变更</Badge>}
        </CardHeader>
        <CardContent className='space-y-6'>
          <div className='flex items-start justify-between gap-4 rounded-lg border p-4'>
            <div className='space-y-1'>
              <Label
                htmlFor='allow-private-forward-targets'
                className='cursor-pointer'
              >
                允许转发终点指向内网 / 私有地址
              </Label>
              <p className='text-muted-foreground text-xs'>
                关闭时默认拦截 RFC1918 / loopback / link-local
                目标以防内网探测；异地组网或局域网穿透场景可按需开启。
              </p>
            </div>
            <Switch
              id='allow-private-forward-targets'
              checked={security.allow_private_forward_targets}
              onCheckedChange={(v) => {
                setSecurity((p) => ({ ...p, allow_private_forward_targets: v }))
                setSecurityDirty(true)
              }}
            />
          </div>

          <div className='space-y-3 rounded-lg border p-4'>
            <div className='flex items-start justify-between gap-4'>
              <div className='space-y-1'>
                <Label
                  htmlFor='ip-whitelist-enabled'
                  className='cursor-pointer'
                >
                  启用客户端动态 IP 白名单
                </Label>
                <p className='text-muted-foreground text-xs'>
                  开启后，用户可在「个人设置 → 客户端 IP
                  白名单」使用专属免登录直连链接或扫码快速将动态公网 IP 加白。
                </p>
              </div>
              <Switch
                id='ip-whitelist-enabled'
                checked={security.ip_whitelist_enabled}
                onCheckedChange={(v) => {
                  setSecurity((p) => ({ ...p, ip_whitelist_enabled: v }))
                  setSecurityDirty(true)
                }}
              />
            </div>
            {security.ip_whitelist_enabled && (
              <div className='space-y-1.5 border-t pt-3'>
                <Label htmlFor='ip-whitelist-ttl'>
                  白名单记录有效时长（TTL，小时）
                </Label>
                <Input
                  id='ip-whitelist-ttl'
                  type='number'
                  min={1}
                  max={8760}
                  value={security.ip_whitelist_ttl_hours}
                  onChange={(e) => {
                    setSecurity((p) => ({
                      ...p,
                      ip_whitelist_ttl_hours: Math.max(
                        1,
                        Number(e.target.value) || 72
                      ),
                    }))
                    setSecurityDirty(true)
                  }}
                  className='w-36'
                />
              </div>
            )}
          </div>

          <div className='flex justify-end'>
            <Button
              type='button'
              disabled={saveExtrasMutation.isPending}
              onClick={() => saveExtrasMutation.mutate()}
            >
              <Save className='mr-1.5 size-4' />
              {saveExtrasMutation.isPending ? '保存中…' : '保存白名单策略'}
            </Button>
          </div>

          <hr className='border-border/50' />

          <FetchAllowListSettings />
        </CardContent>
      </Card>
    </div>
  )
}

function FetchAllowListSettings() {
  const [allowedHosts, setAllowedHosts] = useState('')
  const settings = useQuery({
    queryKey: ['fetch-allowlist-settings'],
    queryFn: async () =>
      (await api.get('/api/admin/security/fetch-allowlist')).data as {
        allowed_hosts: string
      },
  })
  useEffect(() => {
    if (!settings.data) return
    setAllowedHosts(settings.data.allowed_hosts ?? '')
  }, [settings.data])
  const save = useMutation({
    mutationFn: async () =>
      api.put('/api/admin/security/fetch-allowlist', {
        allowed_hosts: allowedHosts.trim(),
      }),
    onSuccess: () => {
      void settings.refetch()
      toast.success('内网拉取白名单已保存')
    },
    onError: handleServerError,
  })
  return (
    <div className='space-y-3'>
      <div>
        <h4 className='text-sm font-medium'>
          内网抓取白名单（/api/admin/security/fetch-allowlist）
        </h4>
        <p className='text-muted-foreground mt-1 text-xs'>
          拉取外部订阅、远程模板时默认拒绝内网和保留地址。如需使用部署在内网的
          sub-store 等服务，在此每行填写一项：域名（同时匹配其子域名）、IP 或
          CIDR 网段。
        </p>
      </div>
      <Textarea
        value={allowedHosts}
        onChange={(event) => setAllowedHosts(event.target.value)}
        placeholder={'sub.example.com\n192.168.1.10\n10.0.0.0/8'}
        rows={4}
        className='font-mono text-xs'
      />
      <Button
        type='button'
        variant='outline'
        onClick={() => save.mutate()}
        disabled={settings.isLoading || save.isPending}
      >
        {save.isPending ? '保存中...' : '保存抓取白名单'}
      </Button>
    </div>
  )
}
