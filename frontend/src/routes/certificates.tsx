import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import {
  Plus,
  RefreshCw,
  ScanSearch,
  Send,
  ShieldCheck,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { profileQueryFn } from '@/lib/profile'
import {
  createCertificate,
  deleteCertificate,
  deployCertificate,
  formatDateShort,
  issueCertificate,
  listCertificates,
  listServers,
  renewCertificate,
  scanFingerprints,
} from '@/lib/subseek-api'
import type {
  ACMEChallengeType,
  ACMEKeyType,
  ACMEProvider,
  DeployTarget,
  DNSProviderName,
  FingerprintCheckResult,
} from '@/lib/subseek-types'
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

export const Route = createFileRoute('/certificates')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: CertificatesPage,
})

const DNS_FIELDS: Record<DNSProviderName, Array<{ key: string; label: string; secret?: boolean }>> = {
  cloudflare: [{ key: 'api_token', label: 'API Token', secret: true }],
  aliyun: [
    { key: 'access_key_id', label: 'AccessKey ID' },
    { key: 'access_key_secret', label: 'AccessKey Secret', secret: true },
  ],
  tencent: [
    { key: 'secret_id', label: 'SecretId' },
    { key: 'secret_key', label: 'SecretKey', secret: true },
  ],
  dnspod: [{ key: 'login_token', label: 'Login Token (id,token)', secret: true }],
  namesilo: [{ key: 'api_key', label: 'API Key', secret: true }],
  godaddy: [
    { key: 'api_key', label: 'API Key' },
    { key: 'api_secret', label: 'API Secret', secret: true },
  ],
}

function CertificatesPage() {
  const queryClient = useQueryClient()
  const { auth } = useAuthStore()
  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
  })
  const isAdmin = Boolean(profile?.is_admin)

  const [createOpen, setCreateOpen] = useState(false)
  const [domain, setDomain] = useState('')
  const [sanDomains, setSanDomains] = useState('')
  const [provider, setProvider] = useState<ACMEProvider>('letsencrypt')
  const [keyType, setKeyType] = useState<ACMEKeyType>('ec256')
  const [challengeType, setChallengeType] = useState<ACMEChallengeType>('dns01')
  const [dnsProvider, setDnsProvider] = useState<DNSProviderName>('cloudflare')
  const [dnsCreds, setDnsCreds] = useState<Record<string, string>>({})
  const [webrootPath, setWebrootPath] = useState('/var/www/html')
  const [autoRenew, setAutoRenew] = useState(true)
  const [renewDays, setRenewDays] = useState('30')
  const [deployServerId, setDeployServerId] = useState('none')
  const [deployType, setDeployType] = useState<'nginx' | 'xray'>('nginx')

  const [scanOpen, setScanOpen] = useState(false)
  const [scanResults, setScanResults] = useState<FingerprintCheckResult[]>([])

  const { data: certificates = [] } = useQuery({
    queryKey: ['acme-certificates'],
    queryFn: listCertificates,
    enabled: isAdmin,
  })

  const { data: servers = [] } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: isAdmin,
  })

  const createMutation = useMutation({
    mutationFn: () => {
      const deploy_targets: DeployTarget[] =
        deployServerId === 'none'
          ? []
          : [
              {
                server_id: Number(deployServerId),
                target_type: deployType,
                domain: domain.trim(),
                path_cert: `/etc/subseek/certs/${domain.trim().replace(/\*/g, 'wildcard')}.crt`,
                path_key: `/etc/subseek/certs/${domain.trim().replace(/\*/g, 'wildcard')}.key`,
              },
            ]
      return createCertificate({
        domain: domain.trim(),
        san_domains: sanDomains
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean),
        provider,
        key_type: keyType,
        challenge_type: challengeType,
        dns_provider: challengeType === 'dns01' ? dnsProvider : '',
        dns_credentials: challengeType === 'dns01' ? dnsCreds : undefined,
        webroot_path: challengeType === 'webroot' ? webrootPath.trim() : '',
        auto_renew: autoRenew,
        renew_before_days: Number(renewDays) || 30,
        deploy_targets,
      })
    },
    onSuccess: () => {
      toast.success('证书配置已创建，点击“签发”即可向 CA 申请证书')
      setCreateOpen(false)
      setDomain('')
      setSanDomains('')
      setDnsCreds({})
      void queryClient.invalidateQueries({ queryKey: ['acme-certificates'] })
    },
    onError: handleServerError,
  })

  const issueMutation = useMutation({
    mutationFn: (id: number) => issueCertificate(id),
    onSuccess: () => {
      toast.success('证书签发成功')
      void queryClient.invalidateQueries({ queryKey: ['acme-certificates'] })
    },
    onError: handleServerError,
  })

  const renewMutation = useMutation({
    mutationFn: (id: number) => renewCertificate(id),
    onSuccess: () => {
      toast.success('证书续期成功')
      void queryClient.invalidateQueries({ queryKey: ['acme-certificates'] })
    },
    onError: handleServerError,
  })

  const deployMutation = useMutation({
    mutationFn: (id: number) => deployCertificate(id),
    onSuccess: (res) => {
      toast.success(`已远程部署至 ${res.deployed} 个目标`)
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: deleteCertificate,
    onSuccess: () => {
      toast.success('证书记录已删除')
      void queryClient.invalidateQueries({ queryKey: ['acme-certificates'] })
    },
    onError: handleServerError,
  })

  const scanMutation = useMutation({
    mutationFn: () => {
      const targets = certificates
        .filter((c) => c.domain && !c.domain.startsWith('*.'))
        .map((c) => ({
          cert_id: c.id,
          address: c.domain,
          port: 443,
          sni: c.domain,
          repair: true,
        }))
      return scanFingerprints(targets)
    },
    onSuccess: (results) => {
      setScanResults(results)
      setScanOpen(true)
      toast.success(`完成 ${results.length} 张证书 SHA-256 指纹扫描`)
      void queryClient.invalidateQueries({ queryKey: ['acme-certificates'] })
    },
    onError: handleServerError,
  })

  if (profile && !isAdmin) {
    return (
      <main className='mx-auto w-full max-w-5xl px-4 pt-24 pb-12 sm:px-6'>
        <Card>
          <CardHeader>
            <CardTitle>权限不足</CardTitle>
            <CardDescription>仅管理员可管理 ACME TLS 证书。</CardDescription>
          </CardHeader>
        </Card>
      </main>
    )
  }

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <div>
            <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
              <ShieldCheck className='text-primary size-6' />
              ACME 证书管理中心
            </h1>
            <p className='text-muted-foreground text-sm'>
              支持 Let&apos;s Encrypt / ZeroSSL、ECDSA/RSA、6 大 DNS-01 服务商、指纹校验修复及一键远程部署。
            </p>
          </div>
          <div className='flex gap-2'>
            <Button
              variant='outline'
              disabled={scanMutation.isPending || certificates.length === 0}
              onClick={() => scanMutation.mutate()}
            >
              <ScanSearch className='mr-1.5 size-4' />
              指纹扫描修复
            </Button>
            <Button onClick={() => setCreateOpen(true)}>
              <Plus className='mr-1.5 size-4' />
              申请新证书
            </Button>
          </div>
        </div>

        <Card>
          <CardContent className='p-0'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>主域名 / SAN</TableHead>
                  <TableHead>CA / 密钥 / 验证</TableHead>
                  <TableHead>状态 / 到期</TableHead>
                  <TableHead>SHA-256 指纹</TableHead>
                  <TableHead className='text-right'>操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {certificates.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={5} className='text-muted-foreground py-8 text-center'>
                      暂无 ACME 证书配置，点击右上角“申请新证书”。
                    </TableCell>
                  </TableRow>
                ) : (
                  certificates.map((cert) => (
                    <TableRow key={cert.id}>
                      <TableCell>
                        <div className='font-mono text-sm font-medium'>{cert.domain}</div>
                        {cert.san_domains?.length > 0 && (
                          <div className='text-muted-foreground font-mono text-[11px]'>
                            SAN: {cert.san_domains.join(', ')}
                          </div>
                        )}
                      </TableCell>
                      <TableCell>
                        <div className='flex flex-wrap gap-1'>
                          <Badge variant='outline'>{cert.provider}</Badge>
                          <Badge variant='secondary'>{cert.key_type}</Badge>
                          <Badge variant='outline'>
                            {cert.challenge_type}
                            {cert.dns_provider ? `:${cert.dns_provider}` : ''}
                          </Badge>
                        </div>
                      </TableCell>
                      <TableCell className='text-xs'>
                        <div className='flex items-center gap-2'>
                          <Badge
                            variant={
                              cert.status === 'issued'
                                ? 'default'
                                : cert.status === 'failed'
                                  ? 'destructive'
                                  : 'secondary'
                            }
                          >
                            {cert.status}
                          </Badge>
                          <span>{formatDateShort(cert.not_after)}</span>
                        </div>
                        {cert.last_error && (
                          <div className='text-destructive mt-0.5 max-w-[200px] truncate'>
                            {cert.last_error}
                          </div>
                        )}
                      </TableCell>
                      <TableCell className='max-w-[180px] truncate font-mono text-[11px]'>
                        {cert.fingerprint_sha256 || '—'}
                      </TableCell>
                      <TableCell className='text-right'>
                        <div className='flex justify-end gap-1'>
                          {cert.status === 'issued' ? (
                            <Button
                              size='sm'
                              variant='outline'
                              disabled={renewMutation.isPending}
                              onClick={() => renewMutation.mutate(cert.id)}
                            >
                              <RefreshCw className='mr-1 size-3.5' />
                              续期
                            </Button>
                          ) : (
                            <Button
                              size='sm'
                              variant='outline'
                              disabled={issueMutation.isPending}
                              onClick={() => issueMutation.mutate(cert.id)}
                            >
                              签发
                            </Button>
                          )}
                          <Button
                            size='sm'
                            variant='secondary'
                            disabled={cert.status !== 'issued' || deployMutation.isPending}
                            onClick={() => deployMutation.mutate(cert.id)}
                          >
                            <Send className='mr-1 size-3.5' />
                            部署
                          </Button>
                          <Button
                            size='icon'
                            variant='ghost'
                            onClick={() => deleteMutation.mutate(cert.id)}
                          >
                            <Trash2 className='text-destructive size-4' />
                          </Button>
                        </div>
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      </main>

      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent className='max-h-[90vh] overflow-y-auto sm:max-w-xl'>
          <DialogHeader>
            <DialogTitle>申请 ACME TLS 证书</DialogTitle>
            <DialogDescription>
              泛域名 (*.example.com) 需使用 DNS-01 验证方式。
            </DialogDescription>
          </DialogHeader>
          <div className='grid gap-3 sm:grid-cols-2'>
            <div className='space-y-1 sm:col-span-2'>
              <Label>主域名 *</Label>
              <Input value={domain} onChange={(e) => setDomain(e.target.value)} placeholder='example.com 或 *.example.com' />
            </div>
            <div className='space-y-1 sm:col-span-2'>
              <Label>附加 SAN 域名（逗号分隔，可选）</Label>
              <Input value={sanDomains} onChange={(e) => setSanDomains(e.target.value)} placeholder='api.example.com, cdn.example.com' />
            </div>
            <div className='space-y-1'>
              <Label>CA 机构</Label>
              <Select value={provider} onValueChange={(v) => setProvider(v as ACMEProvider)}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='letsencrypt'>Let&apos;s Encrypt</SelectItem>
                  <SelectItem value='zerossl'>ZeroSSL</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1'>
              <Label>密钥算法</Label>
              <Select value={keyType} onValueChange={(v) => setKeyType(v as ACMEKeyType)}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='ec256'>ECDSA P-256</SelectItem>
                  <SelectItem value='ec384'>ECDSA P-384</SelectItem>
                  <SelectItem value='rsa2048'>RSA 2048</SelectItem>
                  <SelectItem value='rsa4096'>RSA 4096</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1'>
              <Label>验证方式</Label>
              <Select value={challengeType} onValueChange={(v) => setChallengeType(v as ACMEChallengeType)}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='dns01'>DNS-01</SelectItem>
                  <SelectItem value='standalone'>Standalone (HTTP-01)</SelectItem>
                  <SelectItem value='webroot'>Webroot</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1'>
              <Label>提前续期天数</Label>
              <Input type='number' min={1} max={60} value={renewDays} onChange={(e) => setRenewDays(e.target.value)} />
            </div>

            {challengeType === 'dns01' && (
              <div className='space-y-3 rounded-md border p-3 sm:col-span-2'>
                <div className='space-y-1'>
                  <Label>DNS 服务商</Label>
                  <Select
                    value={dnsProvider}
                    onValueChange={(v) => {
                      setDnsProvider(v as DNSProviderName)
                      setDnsCreds({})
                    }}
                  >
                    <SelectTrigger><SelectValue /></SelectTrigger>
                    <SelectContent>
                      <SelectItem value='cloudflare'>Cloudflare</SelectItem>
                      <SelectItem value='aliyun'>阿里云 DNS</SelectItem>
                      <SelectItem value='tencent'>腾讯云 DNSPod (CloudAPI)</SelectItem>
                      <SelectItem value='dnspod'>DNSPod Token</SelectItem>
                      <SelectItem value='namesilo'>NameSilo</SelectItem>
                      <SelectItem value='godaddy'>GoDaddy</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                {DNS_FIELDS[dnsProvider].map((field) => (
                  <div key={field.key} className='space-y-1'>
                    <Label>{field.label}</Label>
                    <Input
                      type={field.secret ? 'password' : 'text'}
                      value={dnsCreds[field.key] ?? ''}
                      onChange={(e) =>
                        setDnsCreds((prev) => ({ ...prev, [field.key]: e.target.value }))
                      }
                    />
                  </div>
                ))}
              </div>
            )}

            {challengeType === 'webroot' && (
              <div className='space-y-1 sm:col-span-2'>
                <Label>Webroot 目录路径</Label>
                <Input value={webrootPath} onChange={(e) => setWebrootPath(e.target.value)} />
              </div>
            )}

            <div className='space-y-1'>
              <Label>默认远程部署服务器（可选）</Label>
              <Select value={deployServerId} onValueChange={setDeployServerId}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='none'>暂不绑定</SelectItem>
                  {servers.map((s) => (
                    <SelectItem key={s.id} value={String(s.id)}>{s.name}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1'>
              <Label>部署目标组件</Label>
              <Select value={deployType} onValueChange={(v) => setDeployType(v as 'nginx' | 'xray')}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='nginx'>Nginx</SelectItem>
                  <SelectItem value='xray'>Xray</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <div className='flex items-center gap-2 sm:col-span-2'>
              <Switch checked={autoRenew} onCheckedChange={setAutoRenew} id='acme-autorenew' />
              <Label htmlFor='acme-autorenew'>开启自动续期</Label>
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setCreateOpen(false)}>取消</Button>
            <Button disabled={!domain.trim() || createMutation.isPending} onClick={() => createMutation.mutate()}>
              保存配置
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={scanOpen} onOpenChange={setScanOpen}>
        <DialogContent className='sm:max-w-3xl'>
          <DialogHeader>
            <DialogTitle>TLS 证书 SHA-256 指纹扫描结果</DialogTitle>
          </DialogHeader>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>目标</TableHead>
                <TableHead>匹配状态</TableHead>
                <TableHead>存储 vs 实测指纹</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {scanResults.map((r) => (
                <TableRow key={`${r.cert_id}-${r.target}`}>
                  <TableCell className='font-mono text-xs'>{r.target}</TableCell>
                  <TableCell>
                    {r.error ? (
                      <Badge variant='destructive'>{r.error}</Badge>
                    ) : r.matched ? (
                      <Badge variant='default'>一致</Badge>
                    ) : (
                      <Badge variant='secondary'>{r.repaired ? '已修复' : '不一致'}</Badge>
                    )}
                  </TableCell>
                  <TableCell className='font-mono text-[10px]'>
                    <div>库: {r.stored_sha256 || '—'}</div>
                    <div>测: {r.observed_sha256 || '—'}</div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </DialogContent>
      </Dialog>
    </div>
  )
}
