import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { CheckCircle2, Globe, RefreshCw, ShieldCheck, XCircle } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { Badge } from '@/components/ui/badge'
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
import { bindChainDNS, syncChainDNS, verifyChainDNS } from './api'
import type { ChainRecord, DNSVerifyResult } from './types'

interface ChainDNSDialogProps {
  chain: ChainRecord | null
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function ChainDNSDialog({ chain, open, onOpenChange }: ChainDNSDialogProps) {
  const queryClient = useQueryClient()
  const [entryDomain, setEntryDomain] = useState('')
  const [provider, setProvider] = useState<'manual' | 'cloudflare' | 'webhook'>('manual')
  const [apiToken, setApiToken] = useState('')
  const [zoneId, setZoneId] = useState('')
  const [recordType, setRecordType] = useState<'A' | 'AAAA'>('A')
  const [recordValue, setRecordValue] = useState('')
  const [proxied, setProxied] = useState(false)
  const [webhookUrl, setWebhookUrl] = useState('')
  const [webhookSecret, setWebhookSecret] = useState('')
  const [verifyResult, setVerifyResult] = useState<DNSVerifyResult | null>(null)

  useEffect(() => {
    if (chain && open) {
      setEntryDomain(chain.entry_domain || '')
      setProvider(chain.dns_provider || 'manual')
      setApiToken('')
      setZoneId('')
      setRecordType('A')
      setRecordValue('')
      setProxied(false)
      setWebhookUrl('')
      setWebhookSecret('')
      setVerifyResult(null)
    }
  }, [chain, open])

  const bindMutation = useMutation({
    mutationFn: () =>
      bindChainDNS(chain!.id, {
        entry_domain: entryDomain.trim(),
        dns_provider: provider,
        api_token: apiToken.trim() || undefined,
        zone_id: zoneId.trim() || undefined,
        record_type: recordType,
        record_value: recordValue.trim() || undefined,
        proxied,
        webhook_url: webhookUrl.trim() || undefined,
        webhook_secret: webhookSecret.trim() || undefined,
      }),
    onSuccess: () => {
      toast.success('入口 DNS 绑定配置已加密保存')
      void queryClient.invalidateQueries({ queryKey: ['forward-chains'] })
    },
    onError: handleServerError,
  })

  const verifyMutation = useMutation({
    mutationFn: () => verifyChainDNS(chain!.id),
    onSuccess: (res) => {
      setVerifyResult(res)
      if (res.matched) toast.success(`解析验证通过：${res.resolved_ips.join(', ')}`)
      else toast.warning('解析结果与入口服务器暂不匹配')
      void queryClient.invalidateQueries({ queryKey: ['forward-chains'] })
    },
    onError: handleServerError,
  })

  const syncMutation = useMutation({
    mutationFn: () => syncChainDNS(chain!.id),
    onSuccess: () => {
      toast.success('已触发 DNS 记录同步')
      void queryClient.invalidateQueries({ queryKey: ['forward-chains'] })
    },
    onError: handleServerError,
  })

  if (!chain) return null

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-lg'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Globe className='text-primary size-5' />
            入口 DNS 绑定 — {chain.name}
          </DialogTitle>
          <DialogDescription>
            支持手动 A/CNAME 解析校验，或通过 Cloudflare API / HMAC Webhook 自动维护记录。凭据以 AES-256-GCM 加密存储，不会明文回显。
          </DialogDescription>
        </DialogHeader>

        <div className='space-y-4'>
          <div className='grid gap-3 sm:grid-cols-3'>
            <div className='space-y-1.5 sm:col-span-2'>
              <Label>入口域名</Label>
              <Input
                value={entryDomain}
                onChange={(e) => setEntryDomain(e.target.value)}
                placeholder='hk-entry.example.com'
              />
            </div>
            <div className='space-y-1.5'>
              <Label>DNS 服务商</Label>
              <Select
                value={provider}
                onValueChange={(v) => setProvider(v as 'manual' | 'cloudflare' | 'webhook')}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='manual'>手动解析校验</SelectItem>
                  <SelectItem value='cloudflare'>Cloudflare API</SelectItem>
                  <SelectItem value='webhook'>Webhook 回调</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>

          {chain.dns_configured && (
            <div className='bg-muted/50 flex items-center justify-between rounded-md border px-3 py-2 text-xs'>
              <span className='flex items-center gap-1.5'>
                <ShieldCheck className='size-4 text-emerald-500' />
                当前已加密保存 {chain.dns_provider.toUpperCase()} 凭据
                {chain.dns_record_id ? `（记录 ID: ${chain.dns_record_id}）` : ''}
              </span>
              {chain.dns_last_verified_at && (
                <Badge variant='outline'>已验证</Badge>
              )}
            </div>
          )}

          {provider === 'cloudflare' && (
            <div className='space-y-3 rounded-md border p-3'>
              <div className='grid gap-3 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label>API Token</Label>
                  <Input
                    type='password'
                    value={apiToken}
                    onChange={(e) => setApiToken(e.target.value)}
                    placeholder='Bearer Token'
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>Zone ID</Label>
                  <Input
                    value={zoneId}
                    onChange={(e) => setZoneId(e.target.value)}
                    placeholder='Cloudflare Zone ID'
                  />
                </div>
              </div>
              <div className='grid gap-3 sm:grid-cols-3'>
                <div className='space-y-1.5'>
                  <Label>记录类型</Label>
                  <Select value={recordType} onValueChange={(v) => setRecordType(v as 'A' | 'AAAA')}>
                    <SelectTrigger>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value='A'>A (IPv4)</SelectItem>
                      <SelectItem value='AAAA'>AAAA (IPv6)</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                <div className='space-y-1.5 sm:col-span-2'>
                  <Label>目标值（留空自动取入口 IP）</Label>
                  <Input
                    value={recordValue}
                    onChange={(e) => setRecordValue(e.target.value)}
                    placeholder='自动使用入口服务器地址'
                  />
                </div>
              </div>
              <div className='flex items-center justify-between text-sm'>
                <Label htmlFor='cf-proxied'>开启 Cloudflare 橙色小云朵代理</Label>
                <Switch id='cf-proxied' checked={proxied} onCheckedChange={setProxied} />
              </div>
            </div>
          )}

          {provider === 'webhook' && (
            <div className='space-y-3 rounded-md border p-3'>
              <div className='space-y-1.5'>
                <Label>Webhook URL</Label>
                <Input
                  value={webhookUrl}
                  onChange={(e) => setWebhookUrl(e.target.value)}
                  placeholder='https://dns-hook.example.com/update'
                />
              </div>
              <div className='grid gap-3 sm:grid-cols-2'>
                <div className='space-y-1.5'>
                  <Label>HMAC 签名密钥（可选）</Label>
                  <Input
                    type='password'
                    value={webhookSecret}
                    onChange={(e) => setWebhookSecret(e.target.value)}
                    placeholder='X-Subseek-Signature'
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label>目标 IP（可选）</Label>
                  <Input
                    value={recordValue}
                    onChange={(e) => setRecordValue(e.target.value)}
                    placeholder='留空取入口服务器'
                  />
                </div>
              </div>
            </div>
          )}

          {verifyResult && (
            <div
              className={`rounded-md border p-3 text-xs ${
                verifyResult.matched
                  ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                  : 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300'
              }`}
            >
              <div className='flex items-center gap-1.5 font-medium'>
                {verifyResult.matched ? (
                  <CheckCircle2 className='size-4' />
                ) : (
                  <XCircle className='size-4' />
                )}
                {verifyResult.matched ? 'DNS 解析匹配成功' : 'DNS 解析未匹配'}
              </div>
              <div className='mt-1 space-y-0.5 font-mono'>
                <div>期望目标: {verifyResult.expected_host || '-'}</div>
                <div>解析结果: {verifyResult.resolved_ips.length > 0 ? verifyResult.resolved_ips.join(', ') : '(空)'}</div>
                {verifyResult.cname && <div>CNAME: {verifyResult.cname}</div>}
                {verifyResult.error && <div>错误: {verifyResult.error}</div>}
              </div>
            </div>
          )}
        </div>

        <DialogFooter className='flex-wrap gap-2 sm:justify-between'>
          <div className='flex gap-2'>
            <Button
              type='button'
              variant='outline'
              size='sm'
              disabled={!chain.entry_domain || verifyMutation.isPending}
              onClick={() => verifyMutation.mutate()}
            >
              <RefreshCw className={`mr-1.5 size-3.5 ${verifyMutation.isPending ? 'animate-spin' : ''}`} />
              校验解析
            </Button>
            {provider !== 'manual' && (
              <Button
                type='button'
                variant='secondary'
                size='sm'
                disabled={!chain.dns_configured || syncMutation.isPending}
                onClick={() => syncMutation.mutate()}
              >
                自动同步记录
              </Button>
            )}
          </div>
          <Button
            type='button'
            size='sm'
            disabled={!entryDomain.trim() || bindMutation.isPending}
            onClick={() => bindMutation.mutate()}
          >
            保存绑定
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
