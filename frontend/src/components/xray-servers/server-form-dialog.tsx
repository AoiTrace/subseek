import { useEffect, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { Copy, KeyRound, Plus, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  bytesToGiB,
  copyToClipboard,
  createServer,
  gibToBytes,
  updateServer,
} from '@/lib/subseek-api'
import type {
  Phase3ServerRecord,
  Phase3ServerUpsertPayload,
  RenewalCurrency,
  RenewalCycle,
} from '@/lib/phase3-workflows-api'
import type {
  CommMode,
  ServerCreateResponse,
  ServerGroupRecord,
  ServerRole,
  XrayMode,
} from '@/lib/subseek-types'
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
import { Textarea } from '@/components/ui/textarea'

interface ServerFormDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  server: Phase3ServerRecord | null
  groups: ServerGroupRecord[]
  onSaved: (created?: ServerCreateResponse) => void
}

export function ServerFormDialog({
  open,
  onOpenChange,
  server,
  groups,
  onSaved,
}: ServerFormDialogProps) {
  const [name, setName] = useState('')
  const [host, setHost] = useState('')
  const [agentDomain, setAgentDomain] = useState('')
  const [backupURLs, setBackupURLs] = useState<string[]>([])
  const [groupId, setGroupId] = useState<string>('none')
  const [role, setRole] = useState<ServerRole>('full')
  const [commMode, setCommMode] = useState<CommMode>('ws')
  const [xrayMode, setXrayMode] = useState<XrayMode>('embedded')
  const [region, setRegion] = useState('')
  const [trafficSource, setTrafficSource] = useState('xray')
  const [trafficUnit, setTrafficUnit] = useState<number>(1024)
  const [trafficDirection, setTrafficDirection] = useState('both')
  const [limitGiB, setLimitGiB] = useState('0')
  const [resetCycle, setResetCycle] = useState('monthly')
  const [resetDay, setResetDay] = useState('1')
  const [sortOrder, setSortOrder] = useState('0')
  const [remark, setRemark] = useState('')
  // Phase 3 extended fields
  const [ddnsEnabled, setDdnsEnabled] = useState(false)
  const [ipv6Enabled, setIpv6Enabled] = useState(false)
  const [selfStealEnabled, setSelfStealEnabled] = useState(false)
  const [calibratedGiB, setCalibratedGiB] = useState('0')
  const [expiresAt, setExpiresAt] = useState('')
  const [renewalPrice, setRenewalPrice] = useState('0')
  const [renewalCurrency, setRenewalCurrency] = useState<RenewalCurrency>('CNY')
  const [renewalCycle, setRenewalCycle] = useState<RenewalCycle>('monthly')

  useEffect(() => {
    if (!open) return
    if (server) {
      setName(server.name)
      setHost(server.host)
      setAgentDomain(server.agent_domain ?? '')
      setBackupURLs(server.backup_master_urls ?? [])
      setGroupId(server.group_id ? String(server.group_id) : 'none')
      setRole(server.role)
      setCommMode(server.comm_mode)
      setXrayMode(server.xray_mode)
      setRegion(server.region ?? '')
      setTrafficSource(server.traffic_source || 'xray')
      setTrafficUnit(server.traffic_unit === 1000 ? 1000 : 1024)
      setTrafficDirection(server.traffic_direction || 'both')
      setLimitGiB(String(bytesToGiB(server.traffic_limit_bytes)))
      setResetCycle(server.reset_cycle || 'monthly')
      setResetDay(String(server.reset_day || 1))
      setSortOrder(String(server.sort_order ?? 0))
      setRemark(server.remark ?? '')
      setDdnsEnabled(Boolean(server.ddns_enabled))
      setIpv6Enabled(Boolean(server.ipv6_enabled))
      setSelfStealEnabled(Boolean(server.self_steal_enabled))
      setCalibratedGiB(String(bytesToGiB(server.traffic_calibrated_bytes ?? 0)))
      setExpiresAt(server.expires_at ? server.expires_at.slice(0, 10) : '')
      setRenewalPrice(String(server.renewal_price ?? 0))
      setRenewalCurrency((server.renewal_currency as RenewalCurrency) || 'CNY')
      setRenewalCycle((server.renewal_cycle as RenewalCycle) || 'monthly')
    } else {
      setName('')
      setHost('')
      setAgentDomain('')
      setBackupURLs([])
      setGroupId('none')
      setRole('full')
      setCommMode('ws')
      setXrayMode('embedded')
      setRegion('')
      setTrafficSource('xray')
      setTrafficUnit(1024)
      setTrafficDirection('both')
      setLimitGiB('0')
      setResetCycle('monthly')
      setResetDay('1')
      setSortOrder('0')
      setRemark('')
      setDdnsEnabled(false)
      setIpv6Enabled(false)
      setSelfStealEnabled(false)
      setCalibratedGiB('0')
      setExpiresAt('')
      setRenewalPrice('0')
      setRenewalCurrency('CNY')
      setRenewalCycle('monthly')
    }
  }, [open, server])

  const saveMutation = useMutation({
    mutationFn: async () => {
      const cleanBackups = backupURLs.map((u) => u.trim()).filter(Boolean)
      if (cleanBackups.length > 5) {
        throw new Error('备用主控地址最多支持 5 个')
      }
      const parsedLimit = Number(limitGiB)
      const factor = trafficUnit === 1000 ? 1000 * 1000 * 1000 : 1024 * 1024 * 1024
      const limitBytes =
        Number.isFinite(parsedLimit) && parsedLimit > 0
          ? trafficUnit === 1000
            ? Math.round(parsedLimit * factor)
            : gibToBytes(parsedLimit)
          : 0
      const calibratedVal = Number(calibratedGiB)
      const calibratedBytes =
        Number.isFinite(calibratedVal) && calibratedVal > 0
          ? gibToBytes(calibratedVal)
          : 0

      const payload: Phase3ServerUpsertPayload = {
        name: name.trim(),
        host: host.trim(),
        agent_domain: agentDomain.trim(),
        backup_master_urls: cleanBackups,
        group_id: groupId === 'none' ? null : Number(groupId),
        role,
        comm_mode: commMode,
        xray_mode: xrayMode,
        region: region.trim(),
        traffic_source: trafficSource,
        traffic_unit: trafficUnit,
        traffic_direction: trafficDirection,
        traffic_limit_bytes: limitBytes,
        reset_cycle: resetCycle,
        reset_day: Math.min(31, Math.max(1, Number(resetDay) || 1)),
        sort_order: Number(sortOrder) || 0,
        remark: remark.trim(),
        ddns_enabled: ddnsEnabled,
        ipv6_enabled: ipv6Enabled,
        self_steal_enabled: selfStealEnabled,
        traffic_calibrated_bytes: calibratedBytes,
        expires_at: expiresAt ? `${expiresAt}T00:00:00Z` : null,
        renewal_price: Number(renewalPrice) >= 0 ? Number(renewalPrice) : 0,
        renewal_currency: renewalCurrency,
        renewal_cycle: renewalCycle,
      }
      if (server) {
        await updateServer(server.id, payload)
        return undefined
      }
      return createServer(payload)
    },
    onSuccess: (created) => {
      toast.success(server ? '服务器已更新' : '服务器已创建，请保存安装脚本')
      onOpenChange(false)
      onSaved(created)
    },
    onError: handleServerError,
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='max-h-[90vh] overflow-y-auto sm:max-w-2xl'>
        <DialogHeader>
          <DialogTitle>{server ? '编辑远程服务器' : '新增远程服务器'}</DialogTitle>
          <DialogDescription>
            支持完整/仅监控/精简落地 3 种角色、WS/HTTP/Pull 通信与最多 5 个备用主控地址。
          </DialogDescription>
        </DialogHeader>

        <div className='grid gap-4 sm:grid-cols-2'>
          <div className='space-y-1.5'>
            <Label htmlFor='srv-name'>节点名称 *</Label>
            <Input
              id='srv-name'
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder='例如: 东京-01'
            />
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='srv-host'>主机地址 (IP/域名) *</Label>
            <Input
              id='srv-host'
              value={host}
              onChange={(e) => setHost(e.target.value)}
              placeholder='例如: 203.0.113.10'
            />
          </div>
          <div className='space-y-1.5'>
            <Label>服务器分组</Label>
            <Select value={groupId} onValueChange={setGroupId}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='none'>默认分组</SelectItem>
                {groups.map((g) => (
                  <SelectItem key={g.id} value={String(g.id)}>
                    {g.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='srv-region'>地区标识</Label>
            <Input
              id='srv-region'
              value={region}
              onChange={(e) => setRegion(e.target.value)}
              placeholder='JP / SG / US / DE'
            />
          </div>
          <div className='space-y-1.5'>
            <Label>节点角色</Label>
            <Select value={role} onValueChange={(v) => setRole(v as ServerRole)}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='full'>完整节点 (full)</SelectItem>
                <SelectItem value='monitor_only'>仅监控 (monitor_only)</SelectItem>
                <SelectItem value='lite_landing'>精简落地 (lite_landing)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label>通信模式</Label>
            <Select value={commMode} onValueChange={(v) => setCommMode(v as CommMode)}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='ws'>WebSocket 长连接 (ws)</SelectItem>
                <SelectItem value='http'>HTTP 回调上报 (http)</SelectItem>
                <SelectItem value='pull'>主控主动拉取 (pull)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label>Xray 内核模式</Label>
            <Select value={xrayMode} onValueChange={(v) => setXrayMode(v as XrayMode)}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='embedded'>内嵌扩展内核 (embedded)</SelectItem>
                <SelectItem value='external'>外置 Xray 进程 (external)</SelectItem>
                <SelectItem value='disabled'>禁用 Xray (disabled)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='srv-agent-domain'>独立 Agent 通信域名（可选）</Label>
            <Input
              id='srv-agent-domain'
              value={agentDomain}
              onChange={(e) => setAgentDomain(e.target.value)}
              placeholder='agent.example.com'
            />
          </div>
        </div>

        <div className='space-y-2 rounded-md border p-3'>
          <div className='flex items-center justify-between'>
            <Label>备用主控地址（最多 5 个）</Label>
            <Button
              type='button'
              size='sm'
              variant='outline'
              disabled={backupURLs.length >= 5}
              onClick={() => setBackupURLs((prev) => [...prev, ''])}
            >
              <Plus className='mr-1 size-3.5' />
              添加
            </Button>
          </div>
          {backupURLs.length === 0 ? (
            <p className='text-muted-foreground text-xs'>未配置备用主控地址。</p>
          ) : (
            <div className='space-y-2'>
              {backupURLs.map((url, idx) => (
                <div key={idx} className='flex gap-2'>
                  <Input
                    value={url}
                    onChange={(e) =>
                      setBackupURLs((prev) =>
                        prev.map((item, i) => (i === idx ? e.target.value : item))
                      )
                    }
                    placeholder='https://backup-master.example.com'
                  />
                  <Button
                    type='button'
                    size='icon'
                    variant='ghost'
                    onClick={() =>
                      setBackupURLs((prev) => prev.filter((_, i) => i !== idx))
                    }
                  >
                    <Trash2 className='text-destructive size-4' />
                  </Button>
                </div>
              ))}
            </div>
          )}
        </div>

        <div className='grid gap-4 rounded-md border p-3 sm:grid-cols-3'>
          <div className='space-y-1.5'>
            <Label>流量数据源</Label>
            <Select value={trafficSource} onValueChange={setTrafficSource}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='xray'>Xray 统计 (xray)</SelectItem>
                <SelectItem value='nic'>网卡计量 (nic)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label>计费进制</Label>
            <Select
              value={String(trafficUnit)}
              onValueChange={(v) => setTrafficUnit(Number(v))}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='1024'>1024 (GiB)</SelectItem>
                <SelectItem value='1000'>1000 (GB)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label>流量方向</Label>
            <Select value={trafficDirection} onValueChange={setTrafficDirection}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='both'>双向累计 (both)</SelectItem>
                <SelectItem value='tx'>仅出站 (tx)</SelectItem>
                <SelectItem value='rx'>仅入站 (rx)</SelectItem>
                <SelectItem value='max'>取最大单向 (max)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='srv-limit'>月度配额 ({trafficUnit === 1000 ? 'GB' : 'GiB'}，0=无限)</Label>
            <Input
              id='srv-limit'
              type='number'
              min={0}
              step='0.1'
              value={limitGiB}
              onChange={(e) => setLimitGiB(e.target.value)}
            />
          </div>
          <div className='space-y-1.5'>
            <Label>重置周期</Label>
            <Select value={resetCycle} onValueChange={setResetCycle}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='monthly'>每月重置 (monthly)</SelectItem>
                <SelectItem value='none'>不自动重置 (none)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='srv-reset-day'>重置日 (1-31)</Label>
            <Input
              id='srv-reset-day'
              type='number'
              min={1}
              max={31}
              value={resetDay}
              onChange={(e) => setResetDay(e.target.value)}
            />
          </div>
          <div className='space-y-1.5 sm:col-span-3'>
            <Label htmlFor='srv-calibrated'>
              已用流量初始校准 (GiB，保存时自动换算字节：{gibToBytes(Number(calibratedGiB) || 0)} B)
            </Label>
            <Input
              id='srv-calibrated'
              type='number'
              min={0}
              step='0.01'
              value={calibratedGiB}
              onChange={(e) => setCalibratedGiB(e.target.value)}
              placeholder='例如: 12.5'
            />
          </div>
        </div>

        {/* Phase 3: Network Feature Switches */}
        <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-3'>
          <div className='flex items-center justify-between gap-2'>
            <div>
              <Label htmlFor='srv-ddns' className='text-sm'>DDNS 开关</Label>
              <p className='text-muted-foreground text-[11px]'>动态域名解析跟踪</p>
            </div>
            <Switch id='srv-ddns' checked={ddnsEnabled} onCheckedChange={setDdnsEnabled} />
          </div>
          <div className='flex items-center justify-between gap-2'>
            <div>
              <Label htmlFor='srv-ipv6' className='text-sm'>启用 IPv6</Label>
              <p className='text-muted-foreground text-[11px]'>双栈监听与出站支持</p>
            </div>
            <Switch id='srv-ipv6' checked={ipv6Enabled} onCheckedChange={setIpv6Enabled} />
          </div>
          <div className='flex items-center justify-between gap-2'>
            <div>
              <Label htmlFor='srv-self-steal' className='text-sm'>我要偷自己</Label>
              <p className='text-muted-foreground text-[11px]'>快捷启用自偷 REALITY 标记</p>
            </div>
            <Switch id='srv-self-steal' checked={selfStealEnabled} onCheckedChange={setSelfStealEnabled} />
          </div>
        </div>

        {/* Phase 3: Billing & Renewal Calendar */}
        <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-4'>
          <div className='space-y-1.5 sm:col-span-2'>
            <Label htmlFor='srv-expires-at'>到期日期</Label>
            <Input
              id='srv-expires-at'
              type='date'
              value={expiresAt}
              onChange={(e) => setExpiresAt(e.target.value)}
            />
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='srv-renewal-price'>续费价格</Label>
            <Input
              id='srv-renewal-price'
              type='number'
              min={0}
              step='0.01'
              value={renewalPrice}
              onChange={(e) => setRenewalPrice(e.target.value)}
            />
          </div>
          <div className='space-y-1.5'>
            <Label>币种</Label>
            <Select
              value={renewalCurrency}
              onValueChange={(v) => setRenewalCurrency(v as RenewalCurrency)}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='CNY'>CNY (¥)</SelectItem>
                <SelectItem value='USD'>USD ($)</SelectItem>
                <SelectItem value='EUR'>EUR (€)</SelectItem>
                <SelectItem value='HKD'>HKD (HK$)</SelectItem>
                <SelectItem value='JPY'>JPY (¥)</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5 sm:col-span-2'>
            <Label>续费周期</Label>
            <Select
              value={renewalCycle}
              onValueChange={(v) => setRenewalCycle(v as RenewalCycle)}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='monthly'>按月 (monthly)</SelectItem>
                <SelectItem value='quarterly'>按季 (quarterly)</SelectItem>
                <SelectItem value='yearly'>按年 (yearly)</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>

        <div className='grid gap-4 sm:grid-cols-3'>
          <div className='space-y-1.5'>
            <Label htmlFor='srv-sort'>排序号</Label>
            <Input
              id='srv-sort'
              type='number'
              value={sortOrder}
              onChange={(e) => setSortOrder(e.target.value)}
            />
          </div>
          <div className='space-y-1.5 sm:col-span-2'>
            <Label htmlFor='srv-remark'>备注</Label>
            <Textarea
              id='srv-remark'
              rows={2}
              value={remark}
              onChange={(e) => setRemark(e.target.value)}
              placeholder='供应商、到期日期或线路说明'
            />
          </div>
        </div>

        <DialogFooter>
          <Button variant='outline' onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            disabled={!name.trim() || !host.trim() || saveMutation.isPending}
            onClick={() => saveMutation.mutate()}
          >
            {saveMutation.isPending ? '保存中...' : '保存'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

interface InstallScriptDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  agentToken: string
  hmacSecret: string
  installScript: string
}

export function InstallScriptDialog({
  open,
  onOpenChange,
  title,
  agentToken,
  hmacSecret,
  installScript,
}: InstallScriptDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-2xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <KeyRound className='text-primary size-5' />
            {title}
          </DialogTitle>
          <DialogDescription>
            凭据仅展示一次，请立即复制保存并在目标服务器执行安装命令。
          </DialogDescription>
        </DialogHeader>

        <div className='space-y-3'>
          <div className='space-y-1'>
            <Label>Agent Token</Label>
            <div className='flex gap-2'>
              <Input readOnly value={agentToken} className='font-mono text-xs' />
              <Button
                size='sm'
                variant='outline'
                onClick={() => void copyToClipboard(agentToken, 'Agent Token')}
              >
                <Copy className='size-4' />
              </Button>
            </div>
          </div>
          <div className='space-y-1'>
            <Label>HMAC Secret</Label>
            <div className='flex gap-2'>
              <Input readOnly value={hmacSecret} className='font-mono text-xs' />
              <Button
                size='sm'
                variant='outline'
                onClick={() => void copyToClipboard(hmacSecret, 'HMAC Secret')}
              >
                <Copy className='size-4' />
              </Button>
            </div>
          </div>
          <div className='space-y-1'>
            <Label>一键安装命令</Label>
            <Textarea
              readOnly
              rows={6}
              value={installScript || '主控未配置 masterURL，请手动结合上方 Token 与 HMAC Secret 安装 Agent。'}
              className='font-mono text-xs'
            />
            {installScript && (
              <Button
                size='sm'
                onClick={() => void copyToClipboard(installScript, '安装命令')}
              >
                <Copy className='mr-1.5 size-4' />
                复制一键安装命令
              </Button>
            )}
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}
