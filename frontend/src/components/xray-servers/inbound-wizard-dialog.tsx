import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  ArrowRight,
  Copy,
  Globe,
  KeyRound,
  Save,
  Sparkles,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { notifyNodeSyncWarnings } from '@/lib/node-sync-toast'
import {
  copyToClipboard,
  createInbound,
  getProtocolMatrix,
  keygenReality,
  keygenSS2022,
  keygenWireGuard,
  previewXrayInbound,
  updateInbound,
} from '@/lib/subseek-api'
import type {
  BuildOptions,
  BuildRequest,
  BuildResult,
  InboundCreatePayload,
  InboundRecord,
  LoadBalancerRecord,
  ServerRecord,
  XHTTPDownloadSettings,
} from '@/lib/subseek-types'
import { RealityDomainPoolDialog } from '@/components/xray-servers/reality-domain-pool-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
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
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'

interface InboundWizardDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  servers: ServerRecord[]
  loadBalancers: LoadBalancerRecord[]
  defaultServerId?: number | null
  editing?: InboundRecord | null
  onSaved: () => void
}

const SS_METHODS = [
  '2022-blake3-aes-128-gcm',
  '2022-blake3-aes-256-gcm',
  'aes-256-gcm',
  'aes-128-gcm',
  'chacha20-ietf-poly1305',
]

export function InboundWizardDialog({
  open,
  onOpenChange,
  servers,
  loadBalancers,
  defaultServerId,
  editing,
  onSaved,
}: InboundWizardDialogProps) {
  const [step, setStep] = useState<1 | 2 | 3>(1)
  const [serverId, setServerId] = useState<string>('')
  const [protocol, setProtocol] = useState('vless')
  const [transport, setTransport] = useState('raw')
  const [security, setSecurity] = useState('reality')

  // Core metadata
  const [tag, setTag] = useState('')
  const [remark, setRemark] = useState('')
  const [publicHost, setPublicHost] = useState('')
  const [listen, setListen] = useState('0.0.0.0')
  const [port, setPort] = useState('443')
  const [portRange, setPortRange] = useState('')
  const [multiplier, setMultiplier] = useState('1')
  const [rateLimitMbps, setRateLimitMbps] = useState('0')
  const [landingMode, setLandingMode] = useState<'none' | 'server' | 'balancer'>('none')
  const [landingServerId, setLandingServerId] = useState<string>('')
  const [landingBalancerId, setLandingBalancerId] = useState<string>('')
  const [enableSniff, setEnableSniff] = useState(true)
  const [enabled, setEnabled] = useState(true)

  // Transport & Security options
  const [wsPath, setWsPath] = useState('/')
  const [wsHost, setWsHost] = useState('')
  const [grpcService, setGrpcService] = useState('grpc')
  const [xhttpMode, setXhttpMode] = useState('auto')
  const [enableXhttpSplit, setEnableXhttpSplit] = useState(false)
  const [dlAddress, setDlAddress] = useState('')
  const [dlPort, setDlPort] = useState('443')
  const [dlSecurity, setDlSecurity] = useState<'none' | 'tls' | 'reality'>('tls')
  const [dlPath, setDlPath] = useState('/')
  const [dlHost, setDlHost] = useState('')
  const [dlSni, setDlSni] = useState('')
  const [dlPubKey, setDlPubKey] = useState('')
  const [dlShortId, setDlShortId] = useState('')

  const [serverName, setServerName] = useState('www.cloudflare.com')
  const [certPath, setCertPath] = useState('/etc/subseek/certs/fullchain.pem')
  const [keyPath, setKeyPath] = useState('/etc/subseek/certs/privkey.pem')
  const [alpnText, setAlpnText] = useState('h2,http/1.1')
  const [fingerprint, setFingerprint] = useState('chrome')

  const [realityDest, setRealityDest] = useState('www.cloudflare.com:443')
  const [realityPrivKey, setRealityPrivKey] = useState('')
  const [realityPubKey, setRealityPubKey] = useState('')
  const [realityShortId, setRealityShortId] = useState('')
  const [selfStealEnabled, setSelfStealEnabled] = useState(false)
  const [selfStealDomain, setSelfStealDomain] = useState('')
  const [selfStealDirMode, setSelfStealDirMode] = useState<'shm' | 'run'>('shm')
  const [deployNginx, setDeployNginx] = useState(false)

  // Protocol-specific fields
  const [flow, setFlow] = useState('xtls-rprx-vision')
  const [ssMethod, setSsMethod] = useState('2022-blake3-aes-128-gcm')
  const [ssPassword, setSsPassword] = useState('')
  const [snellVersion, setSnellVersion] = useState('5')
  const [obfsMode, setObfsMode] = useState('')
  const [obfsHost, setObfsHost] = useState('')
  const [shadowTlsPassword, setShadowTlsPassword] = useState('')
  const [shadowTlsHandshake, setShadowTlsHandshake] = useState('www.microsoft.com:443')
  const [hyUpMbps, setHyUpMbps] = useState('100')
  const [hyDownMbps, setHyDownMbps] = useState('100')
  const [hySalamander, setHySalamander] = useState('')
  const [naiveFallbackUrl, setNaiveFallbackUrl] = useState('')
  const [wgPrivKey, setWgPrivKey] = useState('')
  const [wgPubKey, setWgPubKey] = useState('')
  const [wgAddresses, setWgAddresses] = useState('10.8.0.1/24')
  const [wgMtu, setWgMtu] = useState('1420')
  const [noKernelTun, setNoKernelTun] = useState(true)
  const [socksAuth, setSocksAuth] = useState('password')
  const [socksUdp, setSocksUdp] = useState(true)

  const [poolOpen, setPoolOpen] = useState(false)
  const [preview, setPreview] = useState<BuildResult | null>(null)
  const [previewError, setPreviewError] = useState<string>('')
  const [previewLoading, setPreviewLoading] = useState(false)

  const { data: matrix } = useQuery({
    queryKey: ['xray-matrix'],
    queryFn: getProtocolMatrix,
    enabled: open,
    staleTime: 5 * 60 * 1000,
  })

  useEffect(() => {
    if (!open) return
    setStep(editing ? 3 : 1)
    if (editing) {
      setServerId(String(editing.server_id))
      setProtocol(editing.protocol)
      setTransport(editing.transport)
      setSecurity(editing.security)
      setTag(editing.tag)
      setRemark(editing.remark)
      setListen(editing.listen || '0.0.0.0')
      setPort(String(editing.port))
      setPortRange(editing.port_range ?? '')
      setMultiplier(String(editing.traffic_multiplier || 1))
      setRateLimitMbps(String(editing.rate_limit_mbps || 0))
      setEnabled(editing.enabled)
      if (editing.self_steal_domain) {
        setSelfStealEnabled(true)
        setSelfStealDomain(editing.self_steal_domain)
      } else {
        setSelfStealEnabled(false)
        setSelfStealDomain('')
      }
      if (editing.landing_balancer_id) {
        setLandingMode('balancer')
        setLandingBalancerId(String(editing.landing_balancer_id))
      } else if (editing.landing_server_id) {
        setLandingMode('server')
        setLandingServerId(String(editing.landing_server_id))
      } else {
        setLandingMode('none')
      }
    } else {
      const targetSrv = defaultServerId ?? servers[0]?.id
      setServerId(targetSrv ? String(targetSrv) : '')
      setProtocol('vless')
      setTransport('raw')
      setSecurity('reality')
      setTag('')
      setRemark('')
      setPublicHost('')
      setListen('0.0.0.0')
      setPort('443')
      setPortRange('')
      setMultiplier('1')
      setRateLimitMbps('0')
      setLandingMode('none')
      setSelfStealEnabled(false)
      setSelfStealDomain('')
      setDeployNginx(false)
      setEnableXhttpSplit(false)
      setEnabled(true)
    }
  }, [open, editing, defaultServerId, servers])

  const combinations = matrix?.combinations ?? []
  const protocols = matrix?.protocols ?? []

  const availableTransports = useMemo(() => {
    const set = new Set<string>()
    for (const c of combinations) {
      if (c.protocol === protocol) set.add(c.transport)
    }
    return Array.from(set)
  }, [combinations, protocol])

  const availableSecurities = useMemo(() => {
    const set = new Set<string>()
    for (const c of combinations) {
      if (c.protocol === protocol && c.transport === transport) set.add(c.security)
    }
    return Array.from(set)
  }, [combinations, protocol, transport])

  const activeCombo = useMemo(
    () =>
      combinations.find(
        (c) =>
          c.protocol === protocol &&
          c.transport === transport &&
          c.security === security
      ) ?? null,
    [combinations, protocol, transport, security]
  )

  const handleSelectProtocol = (nextProto: string) => {
    setProtocol(nextProto)
    const firstCombo = combinations.find((c) => c.protocol === nextProto)
    if (firstCombo) {
      setTransport(firstCombo.transport)
      setSecurity(firstCombo.security)
    }
  }

  const handleSelectTransport = (nextTransport: string) => {
    setTransport(nextTransport)
    const firstCombo = combinations.find(
      (c) => c.protocol === protocol && c.transport === nextTransport
    )
    if (firstCombo) {
      setSecurity(firstCombo.security)
    }
  }

  const buildRequest = useMemo<BuildRequest>(() => {
    const options: BuildOptions = {}
    if (transport === 'ws' || transport === 'httpupgrade' || transport === 'xhttp') {
      options.path = wsPath.trim() || '/'
      if (wsHost.trim()) options.host = wsHost.trim()
    }
    if (transport === 'grpc') {
      options.service_name = grpcService.trim() || 'grpc'
    }
    if (transport === 'xhttp') {
      options.xhttp_mode = xhttpMode
      if (enableXhttpSplit && dlAddress.trim()) {
        const dl: XHTTPDownloadSettings = {
          address: dlAddress.trim(),
          port: Number(dlPort) || 443,
          network: 'xhttp',
          security: dlSecurity,
          path: dlPath.trim() || '/',
          host: dlHost.trim() || undefined,
          sni: dlSni.trim() || undefined,
          public_key: dlPubKey.trim() || undefined,
          short_id: dlShortId.trim() || undefined,
        }
        options.download_settings = dl
      }
    }
    if (security === 'tls') {
      options.server_name = serverName.trim() || undefined
      options.cert_path = certPath.trim() || undefined
      options.key_path = keyPath.trim() || undefined
      options.alpn = alpnText
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
      options.fingerprint = fingerprint
    }
    if (security === 'reality') {
      options.fingerprint = fingerprint
      if (realityPrivKey.trim()) options.reality_private_key = realityPrivKey.trim()
      if (realityPubKey.trim()) options.reality_public_key = realityPubKey.trim()
      if (realityShortId.trim()) {
        options.reality_short_ids = realityShortId
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean)
      }
      if (selfStealEnabled && selfStealDomain.trim()) {
        options.self_steal_domain = selfStealDomain.trim()
        options.self_steal_dir_mode = selfStealDirMode
        options.server_names = [selfStealDomain.trim()]
      } else {
        options.reality_dest = realityDest.trim() || `${serverName.trim() || 'www.cloudflare.com'}:443`
        options.server_names = serverName
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean)
      }
    }
    if (security === 'shadowtls') {
      options.shadow_tls_password = shadowTlsPassword.trim() || undefined
      options.shadow_tls_handshake = shadowTlsHandshake.trim() || undefined
      options.shadow_tls_strict = true
    }
    if (protocol === 'vless' && activeCombo?.supports_flow && flow.trim()) {
      options.flow = flow.trim()
    }
    if (protocol === 'shadowsocks') {
      options.method = ssMethod
      options.network = 'tcp,udp'
    }
    if (protocol === 'snell') {
      options.snell_version = Number(snellVersion) || 5
      if (security !== 'shadowtls' && obfsMode) {
        options.obfs_mode = obfsMode
        options.obfs_host = obfsHost.trim() || undefined
      }
    }
    if (protocol === 'hysteria') {
      options.up_mbps = Number(hyUpMbps) || 100
      options.down_mbps = Number(hyDownMbps) || 100
      if (hySalamander.trim()) options.salamander_password = hySalamander.trim()
    }
    if (protocol === 'naive' && naiveFallbackUrl.trim()) {
      options.fallback_url = naiveFallbackUrl.trim()
    }
    if (protocol === 'wireguard') {
      if (wgPrivKey.trim()) options.wg_secret_key = wgPrivKey.trim()
      if (wgPubKey.trim()) options.wg_public_key = wgPubKey.trim()
      options.wg_addresses = wgAddresses
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
      options.wg_mtu = Number(wgMtu) || 1420
      options.no_kernel_tun = noKernelTun
    }
    if (protocol === 'socks') {
      options.socks_auth = socksAuth
      options.socks_udp = socksUdp
    }

    const req: BuildRequest = {
      tag: tag.trim(),
      remark: remark.trim() || undefined,
      public_host: publicHost.trim() || undefined,
      listen: listen.trim() || '0.0.0.0',
      port: Number(port) || 443,
      port_range: portRange.trim() || undefined,
      protocol,
      transport,
      security,
      options,
      enable_sniff: enableSniff,
    }
    if (protocol === 'shadowsocks' && ssPassword.trim()) {
      req.users = [{ email: 'preview@subseek.local', password: ssPassword.trim() }]
    }
    return req
  }, [
    tag,
    remark,
    publicHost,
    listen,
    port,
    portRange,
    protocol,
    transport,
    security,
    wsPath,
    wsHost,
    grpcService,
    xhttpMode,
    enableXhttpSplit,
    dlAddress,
    dlPort,
    dlSecurity,
    dlPath,
    dlHost,
    dlSni,
    dlPubKey,
    dlShortId,
    serverName,
    certPath,
    keyPath,
    alpnText,
    fingerprint,
    realityDest,
    realityPrivKey,
    realityPubKey,
    realityShortId,
    selfStealEnabled,
    selfStealDomain,
    selfStealDirMode,
    shadowTlsPassword,
    shadowTlsHandshake,
    activeCombo,
    flow,
    ssMethod,
    ssPassword,
    snellVersion,
    obfsMode,
    obfsHost,
    hyUpMbps,
    hyDownMbps,
    hySalamander,
    naiveFallbackUrl,
    wgPrivKey,
    wgPubKey,
    wgAddresses,
    wgMtu,
    noKernelTun,
    socksAuth,
    socksUdp,
    enableSniff,
  ])

  // Debounced live JSON preview from backend
  useEffect(() => {
    if (!open) return
    const timer = window.setTimeout(async () => {
      setPreviewLoading(true)
      try {
        const res = await previewXrayInbound(buildRequest)
        setPreview(res)
        setPreviewError('')
      } catch (err) {
        const msg =
          (err as { response?: { data?: { error?: string } } })?.response?.data
            ?.error ??
          (err instanceof Error ? err.message : '预览生成失败')
        setPreviewError(msg)
      } finally {
        setPreviewLoading(false)
      }
    }, 300)
    return () => window.clearTimeout(timer)
  }, [open, buildRequest])

  const realityKeygenMutation = useMutation({
    mutationFn: keygenReality,
    onSuccess: (res) => {
      setRealityPrivKey(res.private_key)
      setRealityPubKey(res.public_key)
      setRealityShortId(res.short_id)
      toast.success('已生成 Reality X25519 密钥对与 ShortID')
    },
    onError: handleServerError,
  })

  const wgKeygenMutation = useMutation({
    mutationFn: keygenWireGuard,
    onSuccess: (res) => {
      setWgPrivKey(res.private_key)
      setWgPubKey(res.public_key)
      toast.success('已生成 WireGuard 密钥对')
    },
    onError: handleServerError,
  })

  const ssKeygenMutation = useMutation({
    mutationFn: () => keygenSS2022(ssMethod),
    onSuccess: (res) => {
      setSsPassword(res.key)
      toast.success('已生成 SS2022 密钥')
    },
    onError: handleServerError,
  })

  const saveMutation = useMutation({
    mutationFn: async () => {
      const sid = Number(serverId)
      if (!sid) throw new Error('请选择目标服务器')
      const payload: InboundCreatePayload = {
        server_id: sid,
        build: buildRequest,
        landing_server_id:
          landingMode === 'server' && landingServerId
            ? Number(landingServerId)
            : null,
        landing_balancer_id:
          landingMode === 'balancer' && landingBalancerId
            ? Number(landingBalancerId)
            : null,
        traffic_multiplier: Number(multiplier) > 0 ? Number(multiplier) : 1,
        rate_limit_mbps: Number(rateLimitMbps) > 0 ? Number(rateLimitMbps) : 0,
        enabled,
        deploy_nginx: selfStealEnabled && deployNginx,
      }
      if (editing) {
        return updateInbound(editing.id, payload)
      }
      return createInbound(payload)
    },
    onSuccess: (res) => {
      const warned = notifyNodeSyncWarnings(res, {
        title: editing ? '入站规则已更新，但节点同步失败' : '入站规则已创建，但节点同步失败',
        onReconciled: onSaved,
      })
      if (!warned) {
        toast.success(
          editing
            ? '入站规则已更新'
            : res.nginx_deploy_msg
              ? '入站已创建并触发自偷 Nginx 下发'
              : '入站规则已创建'
        )
      }
      onOpenChange(false)
      onSaved()
    },
    onError: handleServerError,
  })

  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent className='flex max-h-[92vh] flex-col sm:max-w-6xl'>
          <DialogHeader>
            <DialogTitle className='flex items-center gap-2'>
              <Sparkles className='text-primary size-5' />
              {editing ? `编辑入站 — ${editing.tag}` : '三步可视化入站向导'}
              <Badge variant='secondary'>
                {matrix?.total_combinations ?? 41} 种协议组合
              </Badge>
            </DialogTitle>
            <DialogDescription>
              Step 1 选协议 → Step 2 选传输层 → Step 3 选安全层与落地策略，右侧实时预览完整 Xray JSON。
            </DialogDescription>
          </DialogHeader>

          <div className='grid min-h-0 flex-1 gap-4 overflow-hidden lg:grid-cols-12'>
            {/* Left pane: 3-step wizard */}
            <div className='flex min-h-0 flex-col overflow-y-auto pr-1 lg:col-span-7'>
              <div className='mb-3 flex items-center gap-2'>
                {[
                  { n: 1 as const, label: '1. 协议' },
                  { n: 2 as const, label: '2. 传输层' },
                  { n: 3 as const, label: '3. 安全与参数' },
                ].map((s) => (
                  <Button
                    key={s.n}
                    type='button'
                    size='sm'
                    variant={step === s.n ? 'default' : 'outline'}
                    onClick={() => setStep(s.n)}
                  >
                    {s.label}
                  </Button>
                ))}
                <Badge variant='outline' className='ml-auto font-mono'>
                  {protocol} + {transport} + {security}
                </Badge>
              </div>

              {step === 1 && (
                <div className='space-y-4'>
                  <div className='space-y-1.5'>
                    <Label>目标服务器</Label>
                    <Select value={serverId} onValueChange={setServerId}>
                      <SelectTrigger>
                        <SelectValue placeholder='选择挂载服务器' />
                      </SelectTrigger>
                      <SelectContent>
                        {servers.map((srv) => (
                          <SelectItem key={srv.id} value={String(srv.id)}>
                            {srv.name} ({srv.host}) — {srv.xray_mode}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>

                  <div className='grid grid-cols-2 gap-2 sm:grid-cols-3'>
                    {protocols.map((p) => (
                      <button
                        key={p.protocol}
                        type='button'
                        onClick={() => handleSelectProtocol(p.protocol)}
                        className={`rounded-lg border p-3 text-left transition ${
                          protocol === p.protocol
                            ? 'border-primary bg-primary/10 text-primary'
                            : 'hover:bg-accent/40'
                        }`}
                      >
                        <div className='text-sm font-semibold'>{p.label}</div>
                        <div className='text-muted-foreground mt-1 text-xs'>
                          {p.transports.join(' / ')}
                        </div>
                      </button>
                    ))}
                  </div>
                </div>
              )}

              {step === 2 && (
                <div className='space-y-4'>
                  <div className='grid grid-cols-2 gap-2 sm:grid-cols-3'>
                    {availableTransports.map((t) => (
                      <button
                        key={t}
                        type='button'
                        onClick={() => handleSelectTransport(t)}
                        className={`rounded-lg border p-3 text-left transition ${
                          transport === t
                            ? 'border-primary bg-primary/10 text-primary'
                            : 'hover:bg-accent/40'
                        }`}
                      >
                        <div className='text-sm font-semibold uppercase'>{t}</div>
                        <div className='text-muted-foreground mt-1 text-xs'>
                          {t === 'xhttp'
                            ? 'SplitHTTP 上下行分离'
                            : t === 'raw'
                              ? 'TCP/UDP 直连'
                              : t === 'grpc'
                                ? 'HTTP/2 多路复用'
                                : t === 'ws'
                                  ? '兼容 CDN'
                                  : t === 'httpupgrade'
                                    ? '轻量 HTTP 升级'
                                    : `${t} 传输`}
                        </div>
                      </button>
                    ))}
                  </div>

                  {(transport === 'ws' ||
                    transport === 'httpupgrade' ||
                    transport === 'xhttp') && (
                    <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-2'>
                      <div className='space-y-1.5'>
                        <Label>路径 (path)</Label>
                        <Input value={wsPath} onChange={(e) => setWsPath(e.target.value)} />
                      </div>
                      <div className='space-y-1.5'>
                        <Label>伪装 Host（可选）</Label>
                        <Input
                          value={wsHost}
                          onChange={(e) => setWsHost(e.target.value)}
                          placeholder='cdn.example.com'
                        />
                      </div>
                      {transport === 'xhttp' && (
                        <>
                          <div className='space-y-1.5'>
                            <Label>XHTTP 模式</Label>
                            <Select value={xhttpMode} onValueChange={setXhttpMode}>
                              <SelectTrigger>
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                <SelectItem value='auto'>auto</SelectItem>
                                <SelectItem value='packet-up'>packet-up</SelectItem>
                                <SelectItem value='stream-up'>stream-up</SelectItem>
                                <SelectItem value='stream-one'>stream-one</SelectItem>
                              </SelectContent>
                            </Select>
                          </div>
                          <div className='flex items-center gap-2 pt-6'>
                            <Switch
                              checked={enableXhttpSplit}
                              onCheckedChange={setEnableXhttpSplit}
                              id='xhttp-split'
                            />
                            <Label htmlFor='xhttp-split'>启用上下行分离 (downloadSettings)</Label>
                          </div>
                          {enableXhttpSplit && (
                            <div className='grid gap-2 rounded border border-dashed p-3 sm:col-span-2 sm:grid-cols-2'>
                              <div className='space-y-1'>
                                <Label>下行 CDN/节点地址</Label>
                                <Input value={dlAddress} onChange={(e) => setDlAddress(e.target.value)} placeholder='dl.example.com' />
                              </div>
                              <div className='space-y-1'>
                                <Label>下行端口</Label>
                                <Input value={dlPort} onChange={(e) => setDlPort(e.target.value)} />
                              </div>
                              <div className='space-y-1'>
                                <Label>下行安全层</Label>
                                <Select value={dlSecurity} onValueChange={(v) => setDlSecurity(v as 'none' | 'tls' | 'reality')}>
                                  <SelectTrigger><SelectValue /></SelectTrigger>
                                  <SelectContent>
                                    <SelectItem value='tls'>TLS</SelectItem>
                                    <SelectItem value='reality'>REALITY</SelectItem>
                                    <SelectItem value='none'>None</SelectItem>
                                  </SelectContent>
                                </Select>
                              </div>
                              <div className='space-y-1'>
                                <Label>下行 Path / Host</Label>
                                <div className='flex gap-1'>
                                  <Input value={dlPath} onChange={(e) => setDlPath(e.target.value)} placeholder='/' />
                                  <Input value={dlHost} onChange={(e) => setDlHost(e.target.value)} placeholder='host' />
                                </div>
                              </div>
                              <div className='space-y-1'>
                                <Label>下行 SNI</Label>
                                <Input value={dlSni} onChange={(e) => setDlSni(e.target.value)} />
                              </div>
                              {dlSecurity === 'reality' && (
                                <div className='space-y-1'>
                                  <Label>下行 PublicKey / ShortID</Label>
                                  <div className='flex gap-1'>
                                    <Input value={dlPubKey} onChange={(e) => setDlPubKey(e.target.value)} placeholder='pubKey' />
                                    <Input value={dlShortId} onChange={(e) => setDlShortId(e.target.value)} placeholder='shortId' className='w-28' />
                                  </div>
                                </div>
                              )}
                            </div>
                          )}
                        </>
                      )}
                    </div>
                  )}

                  {transport === 'grpc' && (
                    <div className='space-y-1.5 rounded-md border p-3'>
                      <Label>gRPC ServiceName</Label>
                      <Input
                        value={grpcService}
                        onChange={(e) => setGrpcService(e.target.value)}
                      />
                    </div>
                  )}
                </div>
              )}

              {step === 3 && (
                <div className='space-y-4'>
                  {/* Security selector */}
                  <div className='flex flex-wrap gap-2'>
                    {availableSecurities.map((sec) => (
                      <Button
                        key={sec}
                        type='button'
                        size='sm'
                        variant={security === sec ? 'default' : 'outline'}
                        onClick={() => setSecurity(sec)}
                      >
                        安全层: {sec.toUpperCase()}
                      </Button>
                    ))}
                  </div>

                  {/* Base fields */}
                  <div className='grid gap-3 sm:grid-cols-3'>
                    <div className='space-y-1'>
                      <Label>目标服务器</Label>
                      <Select value={serverId} onValueChange={setServerId}>
                        <SelectTrigger><SelectValue /></SelectTrigger>
                        <SelectContent>
                          {servers.map((srv) => (
                            <SelectItem key={srv.id} value={String(srv.id)}>
                              {srv.name}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                    <div className='space-y-1'>
                      <Label>入站 Tag（留空自动）</Label>
                      <Input value={tag} onChange={(e) => setTag(e.target.value)} placeholder={`${protocol}-${transport}-${port}`} />
                    </div>
                    <div className='space-y-1'>
                      <Label>备注名</Label>
                      <Input value={remark} onChange={(e) => setRemark(e.target.value)} placeholder='例如: 东京 Vision' />
                    </div>
                    <div className='space-y-1'>
                      <Label>监听端口</Label>
                      <Input type='number' min={1} max={65535} value={port} onChange={(e) => setPort(e.target.value)} />
                    </div>
                    <div className='space-y-1'>
                      <Label>端口跳跃范围（可选）</Label>
                      <Input value={portRange} onChange={(e) => setPortRange(e.target.value)} placeholder='20000-25000' />
                    </div>
                    <div className='space-y-1'>
                      <Label>监听地址</Label>
                      <Input value={listen} onChange={(e) => setListen(e.target.value)} />
                    </div>
                    <div className='space-y-1'>
                      <Label>客户端公开 Host（可选）</Label>
                      <Input value={publicHost} onChange={(e) => setPublicHost(e.target.value)} placeholder='node.example.com' />
                    </div>
                    <div className='space-y-1'>
                      <Label>流量倍率</Label>
                      <Input type='number' step='0.1' min={0.1} value={multiplier} onChange={(e) => setMultiplier(e.target.value)} />
                    </div>
                    <div className='space-y-1'>
                      <Label>入站限速 (Mbps, 0=不限)</Label>
                      <Input type='number' step='1' min={0} value={rateLimitMbps} onChange={(e) => setRateLimitMbps(e.target.value)} />
                    </div>
                  </div>

                  {/* REALITY section */}
                  {security === 'reality' && (
                    <div className='space-y-3 rounded-md border p-3'>
                      <div className='flex flex-wrap items-center justify-between gap-2'>
                        <Label className='text-sm font-semibold'>REALITY 安全参数</Label>
                        <div className='flex flex-wrap gap-2'>
                          <Button
                            type='button'
                            size='sm'
                            variant='outline'
                            onClick={() => setPoolOpen(true)}
                          >
                            <Globe className='mr-1 size-3.5' />
                            从优选域名池挑选
                          </Button>
                          <Button
                            type='button'
                            size='sm'
                            variant='secondary'
                            disabled={realityKeygenMutation.isPending}
                            onClick={() => realityKeygenMutation.mutate()}
                          >
                            <KeyRound className='mr-1 size-3.5' />
                            一键生成 X25519
                          </Button>
                        </div>
                      </div>

                      {activeCombo?.self_steal_ok && (
                        <div className='flex flex-wrap items-center gap-4 rounded border border-dashed p-2'>
                          <div className='flex items-center gap-2'>
                            <Switch
                              id='self-steal-toggle'
                              checked={selfStealEnabled}
                              onCheckedChange={setSelfStealEnabled}
                            />
                            <Label htmlFor='self-steal-toggle'>
                              启用 Reality「偷自己」自动回落 Socket
                            </Label>
                          </div>
                          {selfStealEnabled && (
                            <div className='flex items-center gap-2'>
                              <Switch
                                id='deploy-nginx-toggle'
                                checked={deployNginx}
                                onCheckedChange={setDeployNginx}
                              />
                              <Label htmlFor='deploy-nginx-toggle'>保存时同步下发 Nginx</Label>
                            </div>
                          )}
                        </div>
                      )}

                      {selfStealEnabled ? (
                        <div className='grid gap-3 sm:grid-cols-2'>
                          <div className='space-y-1'>
                            <Label>自有伪装域名</Label>
                            <Input
                              value={selfStealDomain}
                              onChange={(e) => setSelfStealDomain(e.target.value)}
                              placeholder='www.yourdomain.com'
                            />
                          </div>
                          <div className='space-y-1'>
                            <Label>Unix Socket 目录模式</Label>
                            <Select
                              value={selfStealDirMode}
                              onValueChange={(v) => setSelfStealDirMode(v as 'shm' | 'run')}
                            >
                              <SelectTrigger><SelectValue /></SelectTrigger>
                              <SelectContent>
                                <SelectItem value='shm'>/dev/shm (内存盘低延迟)</SelectItem>
                                <SelectItem value='run'>/run (系统运行目录)</SelectItem>
                              </SelectContent>
                            </Select>
                          </div>
                        </div>
                      ) : (
                        <div className='grid gap-3 sm:grid-cols-2'>
                          <div className='space-y-1'>
                            <Label>SNI ServerNames（逗号分隔）</Label>
                            <Input
                              value={serverName}
                              onChange={(e) => {
                                setServerName(e.target.value)
                                const first = e.target.value.split(',')[0]?.trim()
                                if (first) setRealityDest(`${first}:443`)
                              }}
                            />
                          </div>
                          <div className='space-y-1'>
                            <Label>Dest 目标地址</Label>
                            <Input value={realityDest} onChange={(e) => setRealityDest(e.target.value)} />
                          </div>
                        </div>
                      )}

                      <div className='grid gap-3 sm:grid-cols-2'>
                        <div className='space-y-1'>
                          <Label>Private Key</Label>
                          <Input value={realityPrivKey} onChange={(e) => setRealityPrivKey(e.target.value)} className='font-mono text-xs' />
                        </div>
                        <div className='space-y-1'>
                          <Label>Public Key</Label>
                          <Input value={realityPubKey} onChange={(e) => setRealityPubKey(e.target.value)} className='font-mono text-xs' />
                        </div>
                        <div className='space-y-1'>
                          <Label>Short ID（逗号分隔）</Label>
                          <Input value={realityShortId} onChange={(e) => setRealityShortId(e.target.value)} className='font-mono text-xs' />
                        </div>
                        <div className='space-y-1'>
                          <Label>客户端 Fingerprint</Label>
                          <Select value={fingerprint} onValueChange={setFingerprint}>
                            <SelectTrigger><SelectValue /></SelectTrigger>
                            <SelectContent>
                              <SelectItem value='chrome'>chrome</SelectItem>
                              <SelectItem value='firefox'>firefox</SelectItem>
                              <SelectItem value='safari'>safari</SelectItem>
                              <SelectItem value='edge'>edge</SelectItem>
                              <SelectItem value='random'>random</SelectItem>
                            </SelectContent>
                          </Select>
                        </div>
                      </div>
                    </div>
                  )}

                  {/* TLS section */}
                  {security === 'tls' && (
                    <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-2'>
                      <div className='space-y-1'>
                        <Label>SNI 域名</Label>
                        <Input value={serverName} onChange={(e) => setServerName(e.target.value)} />
                      </div>
                      <div className='space-y-1'>
                        <Label>ALPN（逗号分隔）</Label>
                        <Input value={alpnText} onChange={(e) => setAlpnText(e.target.value)} />
                      </div>
                      <div className='space-y-1'>
                        <Label>证书路径</Label>
                        <Input value={certPath} onChange={(e) => setCertPath(e.target.value)} className='font-mono text-xs' />
                      </div>
                      <div className='space-y-1'>
                        <Label>私钥路径</Label>
                        <Input value={keyPath} onChange={(e) => setKeyPath(e.target.value)} className='font-mono text-xs' />
                      </div>
                    </div>
                  )}

                  {/* ShadowTLS section */}
                  {security === 'shadowtls' && (
                    <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-2'>
                      <div className='space-y-1'>
                        <Label>ShadowTLS v3 密码</Label>
                        <Input value={shadowTlsPassword} onChange={(e) => setShadowTlsPassword(e.target.value)} />
                      </div>
                      <div className='space-y-1'>
                        <Label>握手伪装目标</Label>
                        <Input value={shadowTlsHandshake} onChange={(e) => setShadowTlsHandshake(e.target.value)} />
                      </div>
                    </div>
                  )}

                  {/* Protocol-specific fields */}
                  {protocol === 'vless' && activeCombo?.supports_flow && (
                    <div className='space-y-1 rounded-md border p-3'>
                      <Label>Flow 流控</Label>
                      <Select value={flow || 'none'} onValueChange={(v) => setFlow(v === 'none' ? '' : v)}>
                        <SelectTrigger className='w-64'><SelectValue /></SelectTrigger>
                        <SelectContent>
                          <SelectItem value='xtls-rprx-vision'>xtls-rprx-vision</SelectItem>
                          <SelectItem value='none'>无流控</SelectItem>
                        </SelectContent>
                      </Select>
                    </div>
                  )}

                  {protocol === 'shadowsocks' && (
                    <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-2'>
                      <div className='space-y-1'>
                        <Label>加密方式</Label>
                        <Select value={ssMethod} onValueChange={setSsMethod}>
                          <SelectTrigger><SelectValue /></SelectTrigger>
                          <SelectContent>
                            {SS_METHODS.map((m) => (
                              <SelectItem key={m} value={m}>{m}</SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      </div>
                      <div className='space-y-1'>
                        <Label>密钥 / 密码</Label>
                        <div className='flex gap-2'>
                          <Input value={ssPassword} onChange={(e) => setSsPassword(e.target.value)} className='font-mono text-xs' />
                          <Button type='button' size='sm' variant='secondary' onClick={() => ssKeygenMutation.mutate()}>
                            生成
                          </Button>
                        </div>
                      </div>
                    </div>
                  )}

                  {protocol === 'snell' && (
                    <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-3'>
                      <div className='space-y-1'>
                        <Label>Snell 版本</Label>
                        <Select value={snellVersion} onValueChange={setSnellVersion}>
                          <SelectTrigger><SelectValue /></SelectTrigger>
                          <SelectContent>
                            <SelectItem value='4'>v4</SelectItem>
                            <SelectItem value='5'>v5</SelectItem>
                            <SelectItem value='6'>v6</SelectItem>
                          </SelectContent>
                        </Select>
                      </div>
                      {security !== 'shadowtls' && (
                        <>
                          <div className='space-y-1'>
                            <Label>obfs 模式</Label>
                            <Select value={obfsMode || 'none'} onValueChange={(v) => setObfsMode(v === 'none' ? '' : v)}>
                              <SelectTrigger><SelectValue /></SelectTrigger>
                              <SelectContent>
                                <SelectItem value='none'>关闭</SelectItem>
                                <SelectItem value='http'>http</SelectItem>
                                <SelectItem value='tls'>tls</SelectItem>
                              </SelectContent>
                            </Select>
                          </div>
                          <div className='space-y-1'>
                            <Label>obfs Host</Label>
                            <Input value={obfsHost} onChange={(e) => setObfsHost(e.target.value)} />
                          </div>
                        </>
                      )}
                    </div>
                  )}

                  {protocol === 'hysteria' && (
                    <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-3'>
                      <div className='space-y-1'>
                        <Label>上行带宽 (Mbps)</Label>
                        <Input type='number' value={hyUpMbps} onChange={(e) => setHyUpMbps(e.target.value)} />
                      </div>
                      <div className='space-y-1'>
                        <Label>下行带宽 (Mbps)</Label>
                        <Input type='number' value={hyDownMbps} onChange={(e) => setHyDownMbps(e.target.value)} />
                      </div>
                      <div className='space-y-1'>
                        <Label>Salamander 混淆密码</Label>
                        <Input value={hySalamander} onChange={(e) => setHySalamander(e.target.value)} />
                      </div>
                    </div>
                  )}

                  {protocol === 'naive' && (
                    <div className='space-y-1 rounded-md border p-3'>
                      <Label>伪装回落 URL（可选）</Label>
                      <Input value={naiveFallbackUrl} onChange={(e) => setNaiveFallbackUrl(e.target.value)} placeholder='https://127.0.0.1:8443' />
                    </div>
                  )}

                  {protocol === 'wireguard' && (
                    <div className='space-y-3 rounded-md border p-3'>
                      <div className='flex items-center justify-between'>
                        <Label className='font-semibold'>WireGuard 参数</Label>
                        <Button type='button' size='sm' variant='secondary' onClick={() => wgKeygenMutation.mutate()}>
                          <KeyRound className='mr-1 size-3.5' />
                          生成 WG 密钥对
                        </Button>
                      </div>
                      <div className='grid gap-3 sm:grid-cols-2'>
                        <div className='space-y-1'>
                          <Label>Private Key</Label>
                          <Input value={wgPrivKey} onChange={(e) => setWgPrivKey(e.target.value)} className='font-mono text-xs' />
                        </div>
                        <div className='space-y-1'>
                          <Label>Public Key</Label>
                          <Input value={wgPubKey} onChange={(e) => setWgPubKey(e.target.value)} className='font-mono text-xs' />
                        </div>
                        <div className='space-y-1'>
                          <Label>接口地址（逗号分隔）</Label>
                          <Input value={wgAddresses} onChange={(e) => setWgAddresses(e.target.value)} />
                        </div>
                        <div className='space-y-1'>
                          <Label>MTU / 内核模式</Label>
                          <div className='flex items-center gap-3'>
                            <Input type='number' value={wgMtu} onChange={(e) => setWgMtu(e.target.value)} className='w-24' />
                            <Switch checked={noKernelTun} onCheckedChange={setNoKernelTun} />
                            <span className='text-xs'>noKernelTUN</span>
                          </div>
                        </div>
                      </div>
                    </div>
                  )}

                  {protocol === 'socks' && (
                    <div className='flex flex-wrap items-center gap-4 rounded-md border p-3'>
                      <Select value={socksAuth} onValueChange={setSocksAuth}>
                        <SelectTrigger className='w-40'><SelectValue /></SelectTrigger>
                        <SelectContent>
                          <SelectItem value='password'>password</SelectItem>
                          <SelectItem value='noauth'>noauth</SelectItem>
                        </SelectContent>
                      </Select>
                      <div className='flex items-center gap-2'>
                        <Switch checked={socksUdp} onCheckedChange={setSocksUdp} />
                        <Label>允许 UDP</Label>
                      </div>
                    </div>
                  )}

                  {/* Whole-inbound landing routing */}
                  <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-2'>
                    <div className='space-y-1'>
                      <Label>整节点落地路由策略</Label>
                      <Select value={landingMode} onValueChange={(v) => setLandingMode(v as 'none' | 'server' | 'balancer')}>
                        <SelectTrigger><SelectValue /></SelectTrigger>
                        <SelectContent>
                          <SelectItem value='none'>直出 (direct)</SelectItem>
                          <SelectItem value='server'>转发至指定落地服务器</SelectItem>
                          <SelectItem value='balancer'>转发至负载均衡器</SelectItem>
                        </SelectContent>
                      </Select>
                    </div>
                    {landingMode === 'server' && (
                      <div className='space-y-1'>
                        <Label>落地服务器</Label>
                        <Select value={landingServerId} onValueChange={setLandingServerId}>
                          <SelectTrigger><SelectValue placeholder='选择落地节点' /></SelectTrigger>
                          <SelectContent>
                            {servers.map((srv) => (
                              <SelectItem key={srv.id} value={String(srv.id)}>
                                {srv.name} ({srv.role})
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      </div>
                    )}
                    {landingMode === 'balancer' && (
                      <div className='space-y-1'>
                        <Label>负载均衡器</Label>
                        <Select value={landingBalancerId} onValueChange={setLandingBalancerId}>
                          <SelectTrigger><SelectValue placeholder='选择负载均衡器' /></SelectTrigger>
                          <SelectContent>
                            {loadBalancers.map((lb) => (
                              <SelectItem key={lb.id} value={String(lb.id)}>
                                {lb.name} ({lb.strategy})
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      </div>
                    )}
                    <div className='flex items-center gap-6 sm:col-span-2'>
                      <div className='flex items-center gap-2'>
                        <Switch checked={enableSniff} onCheckedChange={setEnableSniff} id='sniff-toggle' />
                        <Label htmlFor='sniff-toggle'>开启流量嗅探 (Sniffing)</Label>
                      </div>
                      <div className='flex items-center gap-2'>
                        <Switch checked={enabled} onCheckedChange={setEnabled} id='inb-enabled' />
                        <Label htmlFor='inb-enabled'>启用入站</Label>
                      </div>
                    </div>
                  </div>
                </div>
              )}

              <div className='mt-4 flex items-center justify-between border-t pt-3'>
                <Button
                  type='button'
                  variant='outline'
                  disabled={step === 1}
                  onClick={() => setStep((s) => (s > 1 ? ((s - 1) as 1 | 2 | 3) : s))}
                >
                  <ArrowLeft className='mr-1 size-4' />
                  上一步
                </Button>
                <div className='flex gap-2'>
                  {step < 3 ? (
                    <Button
                      type='button'
                      onClick={() => setStep((s) => (s < 3 ? ((s + 1) as 1 | 2 | 3) : s))}
                    >
                      下一步
                      <ArrowRight className='ml-1 size-4' />
                    </Button>
                  ) : (
                    <Button
                      type='button'
                      disabled={saveMutation.isPending || !serverId}
                      onClick={() => saveMutation.mutate()}
                    >
                      <Save className='mr-1 size-4' />
                      {saveMutation.isPending ? '保存中...' : editing ? '保存修改' : '创建入站'}
                    </Button>
                  )}
                </div>
              </div>
            </div>

            {/* Right pane: Live JSON preview */}
            <div className='flex min-h-[340px] flex-col overflow-hidden rounded-lg border bg-zinc-950 text-zinc-100 lg:col-span-5'>
              <div className='flex items-center justify-between border-b border-white/10 px-3 py-2'>
                <span className='text-xs font-semibold'>
                  实时 Xray JSON 预览 {previewLoading ? '· 更新中...' : ''}
                </span>
                {preview?.inbound_json && (
                  <Button
                    type='button'
                    size='sm'
                    variant='ghost'
                    className='h-7 text-xs text-zinc-200 hover:bg-white/10'
                    onClick={() => void copyToClipboard(preview.inbound_json, 'Inbound JSON')}
                  >
                    <Copy className='mr-1 size-3' />
                    复制 JSON
                  </Button>
                )}
              </div>

              {previewError && (
                <div className='flex items-start gap-2 bg-red-950/70 px-3 py-2 text-xs text-red-300'>
                  <AlertTriangle className='mt-0.5 size-4 shrink-0' />
                  <span>{previewError}</span>
                </div>
              )}

              {preview?.warnings && preview.warnings.length > 0 && (
                <div className='space-y-1 bg-amber-950/50 px-3 py-2 text-xs text-amber-300'>
                  {preview.warnings.map((w, idx) => (
                    <div key={idx}>• {w}</div>
                  ))}
                </div>
              )}

              <Tabs defaultValue='inbound' className='flex min-h-0 flex-1 flex-col p-2'>
                <TabsList className='w-full justify-start bg-zinc-900'>
                  <TabsTrigger value='inbound' className='text-xs'>Inbound</TabsTrigger>
                  <TabsTrigger value='uri' className='text-xs'>URI</TabsTrigger>
                  <TabsTrigger value='clash' className='text-xs'>Clash</TabsTrigger>
                  <TabsTrigger value='singbox' className='text-xs'>sing-box</TabsTrigger>
                  {preview?.self_steal_nginx_config && (
                    <TabsTrigger value='nginx' className='text-xs'>Nginx</TabsTrigger>
                  )}
                </TabsList>
                <TabsContent value='inbound' className='mt-2 min-h-0 flex-1 overflow-auto'>
                  <pre className='font-mono text-[11px] leading-relaxed text-emerald-300'>
                    {preview?.inbound_json ?? '// 填写参数以生成 Xray Inbound JSON 预览'}
                  </pre>
                </TabsContent>
                <TabsContent value='uri' className='mt-2 min-h-0 flex-1 overflow-auto'>
                  <pre className='break-all whitespace-pre-wrap font-mono text-[11px] text-sky-300'>
                    {preview?.share_uri || '// 该组合暂无直接分享 URI'}
                  </pre>
                </TabsContent>
                <TabsContent value='clash' className='mt-2 min-h-0 flex-1 overflow-auto'>
                  <pre className='font-mono text-[11px] text-violet-300'>
                    {preview?.clash_meta
                      ? JSON.stringify(preview.clash_meta, null, 2)
                      : '// 暂无 Clash Meta 预览'}
                  </pre>
                </TabsContent>
                <TabsContent value='singbox' className='mt-2 min-h-0 flex-1 overflow-auto'>
                  <pre className='font-mono text-[11px] text-amber-300'>
                    {preview?.singbox_outbound
                      ? JSON.stringify(preview.singbox_outbound, null, 2)
                      : '// 暂无 sing-box 预览'}
                  </pre>
                </TabsContent>
                {preview?.self_steal_nginx_config && (
                  <TabsContent value='nginx' className='mt-2 min-h-0 flex-1 overflow-auto'>
                    <pre className='font-mono text-[11px] text-cyan-300'>
                      {preview.self_steal_nginx_config}
                    </pre>
                  </TabsContent>
                )}
              </Tabs>
            </div>
          </div>
        </DialogContent>
      </Dialog>

      <RealityDomainPoolDialog
        open={poolOpen}
        onOpenChange={setPoolOpen}
        servers={servers}
        onSelectDomain={(domain) => {
          if (selfStealEnabled) {
            setSelfStealDomain(domain)
          } else {
            setServerName(domain)
            setRealityDest(`${domain}:443`)
          }
          toast.success(`已填入优选域名: ${domain}`)
        }}
      />
    </>
  )
}
