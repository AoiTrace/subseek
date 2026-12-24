import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Globe2,
  Plus,
  RefreshCw,
  Save,
  ScanSearch,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { MCPCenter } from '@/features/mcp/mcp-center'
import { useSyncProxyGroupCategories } from '@/hooks/use-proxy-groups'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import { listCertificates, scanFingerprints } from '@/lib/subseek-api'
import type { FingerprintCheckResult } from '@/lib/subseek-types'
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
import { AutoBackupCard } from './auto-backup-card'
import {
  updateExtendedSystemSettings,
  type ExtendedSystemSettings,
  type SystemDomainSettings,
  type UserConfig,
} from './phase3-settings-api'

const COMMON_TIMEZONES = [
  'Asia/Shanghai',
  'Asia/Hong_Kong',
  'Asia/Tokyo',
  'Asia/Singapore',
  'UTC',
  'America/Los_Angeles',
  'America/New_York',
  'Europe/London',
  'Europe/Berlin',
]

interface SystemTabProps {
  active: boolean
  config: UserConfig
  loadingConfig: boolean
  isSavingConfig: boolean
  onUpdateConfig: (updates: Partial<UserConfig>) => void
  extended: ExtendedSystemSettings
}

export function SystemTab({
  active,
  config,
  loadingConfig,
  isSavingConfig,
  onUpdateConfig,
  extended,
}: SystemTabProps) {
  const queryClient = useQueryClient()
  const syncProxyGroupsMutation = useSyncProxyGroupCategories()

  const [proxyGroupsSourceUrl, setProxyGroupsSourceUrl] = useState(
    config.proxy_groups_source_url
  )
  const [domains, setDomains] = useState<SystemDomainSettings>(
    extended.system_domains
  )
  const [domainsDirty, setDomainsDirty] = useState(false)
  const [backupInput, setBackupInput] = useState('')
  const [scanResults, setScanResults] = useState<FingerprintCheckResult[]>([])

  useEffect(() => {
    setProxyGroupsSourceUrl(config.proxy_groups_source_url)
  }, [config.proxy_groups_source_url])

  useEffect(() => {
    if (!domainsDirty) {
      setDomains(extended.system_domains)
    }
  }, [extended.system_domains, domainsDirty])

  const { data: certificates = [] } = useQuery({
    queryKey: ['acme-certificates'],
    queryFn: listCertificates,
    enabled: active,
  })

  const saveDomainsMutation = useMutation({
    mutationFn: () =>
      updateExtendedSystemSettings({
        ...extended,
        system_domains: domains,
      }),
    onSuccess: (saved) => {
      setDomainsDirty(false)
      setDomains(saved.system_domains)
      queryClient.setQueryData(['system-settings-extended'], saved)
      toast.success('主控域名与时区设置已保存')
    },
    onError: handleServerError,
  })

  const scanMutation = useMutation({
    mutationFn: () => {
      const targets = certificates.map((c) => ({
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
      toast.success(`已完成 ${results.length} 张出站证书 SHA-256 指纹扫描与修复`)
      void queryClient.invalidateQueries({ queryKey: ['acme-certificates'] })
    },
    onError: handleServerError,
  })

  const addBackupUrl = () => {
    const trimmed = backupInput.trim()
    if (!trimmed) return
    if (domains.backup_master_urls.length >= 5) {
      toast.warning('备用主控地址最多配置 5 个')
      return
    }
    if (domains.backup_master_urls.includes(trimmed)) {
      toast.warning('该备用地址已存在')
      return
    }
    setDomains((p) => ({
      ...p,
      backup_master_urls: [...p.backup_master_urls, trimmed],
    }))
    setBackupInput('')
    setDomainsDirty(true)
  }

  return (
    <div className='space-y-6'>
      {/* 时区与主控/订阅/备用/Agent 通信域名 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <Globe2 className='text-primary size-5' />
              时区与系统域名配置
            </CardTitle>
            <CardDescription className='mt-1'>
              统一管理主控地址、订阅专用域名、最多 5 个备用主控地址与 Agent
              独立通信域名。
            </CardDescription>
          </div>
          {domainsDirty && <Badge variant='secondary'>未保存变更</Badge>}
        </CardHeader>
        <CardContent className='space-y-4'>
          <div className='grid grid-cols-1 gap-4 sm:grid-cols-2'>
            <div className='space-y-1.5'>
              <Label>系统时区</Label>
              <Select
                value={domains.timezone || 'Asia/Shanghai'}
                onValueChange={(v) => {
                  setDomains((p) => ({ ...p, timezone: v }))
                  setDomainsDirty(true)
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {COMMON_TIMEZONES.map((tz) => (
                    <SelectItem key={tz} value={tz}>
                      {tz}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='sys-master-url'>主控地址</Label>
              <Input
                id='sys-master-url'
                value={domains.master_url}
                onChange={(e) => {
                  setDomains((p) => ({ ...p, master_url: e.target.value }))
                  setDomainsDirty(true)
                }}
                placeholder='https://panel.example.com'
                className='font-mono text-xs'
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='sys-sub-domain'>订阅专用域名</Label>
              <Input
                id='sys-sub-domain'
                value={domains.subscription_domain}
                onChange={(e) => {
                  setDomains((p) => ({
                    ...p,
                    subscription_domain: e.target.value,
                  }))
                  setDomainsDirty(true)
                }}
                placeholder='https://sub.example.com'
                className='font-mono text-xs'
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='sys-agent-domain'>Agent 独立通信域名</Label>
              <Input
                id='sys-agent-domain'
                value={domains.agent_domain}
                onChange={(e) => {
                  setDomains((p) => ({
                    ...p,
                    agent_domain: e.target.value,
                  }))
                  setDomainsDirty(true)
                }}
                placeholder='agent.example.com'
                className='font-mono text-xs'
              />
            </div>
          </div>

          <div className='space-y-2 border-t pt-4'>
            <Label>
              备用主控地址（最多 5 个，当前 {domains.backup_master_urls.length}/5）
            </Label>
            <div className='flex gap-2'>
              <Input
                value={backupInput}
                onChange={(e) => setBackupInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault()
                    addBackupUrl()
                  }
                }}
                placeholder='https://backup.example.com'
                className='font-mono text-xs'
                disabled={domains.backup_master_urls.length >= 5}
              />
              <Button
                type='button'
                variant='outline'
                disabled={
                  domains.backup_master_urls.length >= 5 || !backupInput.trim()
                }
                onClick={addBackupUrl}
              >
                <Plus className='mr-1 size-4' />
                添加
              </Button>
            </div>
            {domains.backup_master_urls.length > 0 && (
              <div className='space-y-1.5'>
                {domains.backup_master_urls.map((url, idx) => (
                  <div
                    key={`${url}-${idx}`}
                    className='flex items-center justify-between rounded-md border px-3 py-1.5 font-mono text-xs'
                  >
                    <span className='truncate'>{url}</span>
                    <Button
                      type='button'
                      size='icon'
                      variant='ghost'
                      className='size-6'
                      onClick={() => {
                        setDomains((p) => ({
                          ...p,
                          backup_master_urls: p.backup_master_urls.filter(
                            (_, i) => i !== idx
                          ),
                        }))
                        setDomainsDirty(true)
                      }}
                    >
                      <Trash2 className='text-destructive size-3.5' />
                    </Button>
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className='flex justify-end'>
            <Button
              type='button'
              disabled={saveDomainsMutation.isPending}
              onClick={() => saveDomainsMutation.mutate()}
            >
              <Save className='mr-1.5 size-4' />
              {saveDomainsMutation.isPending ? '保存中…' : '保存域名与时区'}
            </Button>
          </div>
        </CardContent>
      </Card>

      {/* 代理组配置同步 */}
      <Card>
        <CardHeader className='pb-4'>
          <CardTitle>代理组预设远程源与同步</CardTitle>
          <CardDescription>从远程同步最新的预设代理组配置。</CardDescription>
        </CardHeader>
        <CardContent className='space-y-4'>
          <div className='space-y-2'>
            <Label htmlFor='proxy-groups-source-url'>远程配置地址</Label>
            <Input
              id='proxy-groups-source-url'
              value={proxyGroupsSourceUrl}
              placeholder='https://raw.githubusercontent.com/AoiTrace/subseek/refs/heads/main/proxy_groups/proxy_groups.json'
              disabled={loadingConfig || isSavingConfig}
              onChange={(e) => setProxyGroupsSourceUrl(e.target.value)}
              onBlur={() => {
                const trimmed = proxyGroupsSourceUrl.trim()
                setProxyGroupsSourceUrl(trimmed)
                onUpdateConfig({ proxy_groups_source_url: trimmed })
              }}
            />
            <p className='text-muted-foreground text-xs'>
              留空使用系统默认地址或环境变量配置
            </p>
          </div>
          <Button
            onClick={() => {
              const override = proxyGroupsSourceUrl.trim() || undefined
              syncProxyGroupsMutation.mutate(override, {
                onSuccess: (data) => {
                  toast.success(data.message || '代理组配置同步成功')
                },
                onError: (error) => {
                  handleServerError(error)
                },
              })
            }}
            disabled={syncProxyGroupsMutation.isPending}
            className='w-full sm:w-auto'
          >
            <RefreshCw
              className={`mr-2 h-4 w-4 ${syncProxyGroupsMutation.isPending ? 'animate-spin' : ''}`}
            />
            {syncProxyGroupsMutation.isPending ? '同步中...' : '同步代理组配置'}
          </Button>
          {syncProxyGroupsMutation.isSuccess && (
            <p className='text-sm text-green-600 dark:text-green-400'>
              ✓ 同步成功，配置已更新
            </p>
          )}
        </CardContent>
      </Card>

      {/* 访问控制:仅本机访问（关闭公网访问） */}
      <AccessControlCard />

      {/* 自动备份 */}
      <AutoBackupCard />

      {/* TLS 出站证书指纹扫描修复 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-center justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <ScanSearch className='text-primary size-5' />
              TLS 出站证书指纹扫描修复
            </CardTitle>
            <CardDescription className='mt-1'>
              批量探测已托管域名 TLS 证书 SHA-256 指纹，发现不一致时自动修复入库记录（当前共{' '}
              {certificates.length} 张证书）。
            </CardDescription>
          </div>
          <Button
            type='button'
            variant='outline'
            size='sm'
            disabled={scanMutation.isPending || certificates.length === 0}
            onClick={() => scanMutation.mutate()}
          >
            <ScanSearch className='mr-1.5 size-4' />
            {scanMutation.isPending ? '扫描中…' : '立即扫描修复'}
          </Button>
        </CardHeader>
        {scanResults.length > 0 && (
          <CardContent className='overflow-x-auto'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>目标</TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead>观测指纹</TableHead>
                  <TableHead>说明</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {scanResults.map((r, i) => (
                  <TableRow key={`${r.target}-${i}`}>
                    <TableCell className='font-mono text-xs'>{r.target}</TableCell>
                    <TableCell>
                      {r.error ? (
                        <Badge variant='destructive'>异常</Badge>
                      ) : r.repaired ? (
                        <Badge variant='secondary'>已修复</Badge>
                      ) : r.matched ? (
                        <Badge>一致</Badge>
                      ) : (
                        <Badge variant='outline'>不一致</Badge>
                      )}
                    </TableCell>
                    <TableCell className='font-mono text-xs'>
                      {r.observed_sha256
                        ? `${r.observed_sha256.slice(0, 16)}…`
                        : '—'}
                    </TableCell>
                    <TableCell className='text-muted-foreground text-xs'>
                      {r.error || (r.repaired ? '已同步最新 SHA-256' : '正常')}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        )}
      </Card>

      {/* 全局 API Token & MCP 配置中心 */}
      <div className='rounded-xl border'>
        <MCPCenter />
      </div>
    </div>
  )
}

function AccessControlCard() {
  const queryClient = useQueryClient()
  const { data } = useQuery({
    queryKey: ['access-control'],
    queryFn: async () =>
      (await api.get('/api/admin/access-control')).data as {
        local_only: boolean
        is_docker: boolean
      },
  })
  const localOnly = data?.local_only ?? false
  const isDocker = data?.is_docker ?? false

  const mutation = useMutation({
    mutationFn: async (v: boolean) =>
      (await api.put('/api/admin/access-control', { local_only: v })).data,
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['access-control'] })
      toast.success('已保存，重启后生效')
    },
    onError: (e: unknown) =>
      toast.error(
        (e as { response?: { data?: { error?: string } } })?.response?.data
          ?.error || '保存失败'
      ),
  })

  return (
    <Card>
      <CardHeader className='pb-4'>
        <CardTitle>访问控制（关闭公网访问）</CardTitle>
        <CardDescription>限制服务的监听范围</CardDescription>
      </CardHeader>
      <CardContent>
        <div className='flex items-start justify-between gap-4'>
          <div className='flex-1 space-y-1'>
            <Label htmlFor='ac-local-only'>仅本机访问</Label>
            <p className='text-muted-foreground text-xs'>
              开启后服务只监听 127.0.0.1，仅能通过本机或隧道（SSH 转发 /
              反向代理）访问。
              <span className='text-foreground'> 保存后需重启服务才生效。</span>
              {isDocker &&
                ' 当前为 Docker 环境，此开关会被忽略——容器内 127.0.0.1 收不到宿主转发进来的端口。'}
            </p>
          </div>
          <Switch
            id='ac-local-only'
            checked={localOnly}
            disabled={isDocker || mutation.isPending}
            onCheckedChange={(v) => mutation.mutate(v)}
          />
        </div>
      </CardContent>
    </Card>
  )
}
