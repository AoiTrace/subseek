import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Ban,
  Copy,
  KeyRound,
  Link2,
  Plus,
  RefreshCw,
  ShieldCheck,
  Trash2,
} from 'lucide-react'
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
import { Progress } from '@/components/ui/progress'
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
import {
  cleanupFedShareInbounds,
  createFedPeer,
  createFedShare,
  deleteFedPeer,
  deleteFedShare,
  deletePeerInbound,
  formatFedBytes,
  getFedIdentity,
  getPeerTraffic,
  listFedPeers,
  listFedShares,
  listPeerInbounds,
  revokeFedShare,
  syncFedPeer,
  upsertPeerInbound,
  type FederationInbound,
} from './api'

const PROTO_OPTIONS = ['vless', 'vmess', 'trojan', 'shadowsocks', 'hysteria', 'anytls']

function copyText(text: string, label: string) {
  navigator.clipboard?.writeText(text).then(
    () => toast.success(`已复制${label}`),
    () => toast.error('复制失败，请手动复制')
  )
}

export function FederationConsole() {
  const qc = useQueryClient()
  const [shareOpen, setShareOpen] = useState(false)
  const [issuedToken, setIssuedToken] = useState<string | null>(null)
  const [peerOpen, setPeerOpen] = useState(false)
  const [activePeerId, setActivePeerId] = useState<number | null>(null)
  const [inboundOpen, setInboundOpen] = useState(false)

  // Share form state
  const [sName, setSName] = useState('')
  const [sType, setSType] = useState<'server' | 'package'>('server')
  const [sServerId, setSServerId] = useState('1')
  const [sPrefix, setSPrefix] = useState('fed-')
  const [sLimitGiB, setSLimitGiB] = useState('100')
  const [sMult, setSMult] = useState('1.0')
  const [sUp, setSUp] = useState('200')
  const [sDown, setSDown] = useState('500')
  const [sMaxInb, setSMaxInb] = useState('5')
  const [sPortStart, setSPortStart] = useState('20000')
  const [sPortEnd, setSPortEnd] = useState('20100')
  const [sProtos, setSProtos] = useState<string[]>(['vless', 'vmess', 'trojan'])
  const [sRemark, setSRemark] = useState('')

  // Peer form state
  const [pName, setPName] = useState('')
  const [pURL, setPURL] = useState('')
  const [pToken, setPToken] = useState('')
  const [pPrefix, setPPrefix] = useState('fed-')
  const [pSync, setPSync] = useState(true)

  // Remote inbound form state
  const [iTag, setITag] = useState('')
  const [iProto, setIProto] = useState('vless')
  const [iTransport, setITransport] = useState('raw')
  const [iSecurity, setISecurity] = useState('reality')
  const [iPort, setIPort] = useState('20001')

  const { data: identity } = useQuery({ queryKey: ['fed-identity'], queryFn: getFedIdentity })
  const { data: shares = [] } = useQuery({ queryKey: ['fed-shares'], queryFn: listFedShares })
  const { data: peers = [] } = useQuery({ queryKey: ['fed-peers'], queryFn: listFedPeers })
  const selectedPeer = peers.find((p) => p.id === activePeerId) ?? peers[0] ?? null

  const { data: peerInbounds = [] } = useQuery({
    queryKey: ['fed-peer-inbounds', selectedPeer?.id],
    queryFn: () => listPeerInbounds(selectedPeer!.id),
    enabled: Boolean(selectedPeer),
  })
  const { data: peerTraffic } = useQuery({
    queryKey: ['fed-peer-traffic', selectedPeer?.id],
    queryFn: () => getPeerTraffic(selectedPeer!.id),
    enabled: Boolean(selectedPeer),
  })

  const createShareMut = useMutation({
    mutationFn: () =>
      createFedShare({
        name: sName.trim(),
        share_type: sType,
        server_id: Number(sServerId) || 1,
        fixed_inbound_prefix: sPrefix.trim(),
        traffic_limit_bytes: Math.max(0, Math.round((Number(sLimitGiB) || 0) * 1024 ** 3)),
        reset_cycle: 'monthly',
        server_multiplier: Math.max(0.1, Number(sMult) || 1),
        max_up_mbps: Math.max(0, Number(sUp) || 0),
        max_down_mbps: Math.max(0, Number(sDown) || 0),
        max_inbounds: Math.max(1, Number(sMaxInb) || 5),
        port_start: Number(sPortStart) || 20000,
        port_end: Number(sPortEnd) || 20100,
        allowed_protocols: sProtos,
        remark: sRemark.trim(),
      }),
    onSuccess: (res) => {
      setShareOpen(false)
      setIssuedToken(res.token)
      toast.success('已签发联邦分享令牌，请立即保存（仅展示一次）')
      void qc.invalidateQueries({ queryKey: ['fed-shares'] })
    },
    onError: handleServerError,
  })

  const revokeMut = useMutation({
    mutationFn: ({ id, cleanup }: { id: number; cleanup: boolean }) => revokeFedShare(id, cleanup),
    onSuccess: () => {
      toast.success('已吊销分享令牌并即时失效')
      void qc.invalidateQueries({ queryKey: ['fed-shares'] })
    },
    onError: handleServerError,
  })

  const cleanupMut = useMutation({
    mutationFn: (id: number) => cleanupFedShareInbounds(id),
    onSuccess: () => {
      toast.success('已清理该前缀下的全部远程入站')
      void qc.invalidateQueries({ queryKey: ['fed-shares'] })
    },
    onError: handleServerError,
  })

  const deleteShareMut = useMutation({
    mutationFn: (id: number) => deleteFedShare(id),
    onSuccess: () => {
      toast.success('已删除分享记录')
      void qc.invalidateQueries({ queryKey: ['fed-shares'] })
    },
    onError: handleServerError,
  })

  const createPeerMut = useMutation({
    mutationFn: () =>
      createFedPeer({
        name: pName.trim(),
        owner_url: pURL.trim(),
        token: pToken.trim(),
        fixed_inbound_prefix: pPrefix.trim(),
        sync_enabled: pSync,
      }),
    onSuccess: (peer) => {
      setPeerOpen(false)
      setPToken('')
      setActivePeerId(peer.id)
      toast.success(peer.status === 'connected' ? 'ECDH 握手成功，已接入远端主控' : '已保存远端主控（当前未连上）')
      void qc.invalidateQueries({ queryKey: ['fed-peers'] })
    },
    onError: handleServerError,
  })

  const syncPeerMut = useMutation({
    mutationFn: (id: number) => syncFedPeer(id),
    onSuccess: () => {
      toast.success('已完成 X25519 加密状态同步')
      void qc.invalidateQueries({ queryKey: ['fed-peers'] })
      void qc.invalidateQueries({ queryKey: ['fed-peer-traffic'] })
      void qc.invalidateQueries({ queryKey: ['fed-peer-inbounds'] })
    },
    onError: handleServerError,
  })

  const deletePeerMut = useMutation({
    mutationFn: (id: number) => deleteFedPeer(id),
    onSuccess: () => {
      toast.success('已移除远端主控接入')
      setActivePeerId(null)
      void qc.invalidateQueries({ queryKey: ['fed-peers'] })
    },
    onError: handleServerError,
  })

  const saveInboundMut = useMutation({
    mutationFn: (inb: FederationInbound) => upsertPeerInbound(selectedPeer!.id, inb, false),
    onSuccess: () => {
      setInboundOpen(false)
      toast.success('已通过加密通道创建远端前缀入站')
      void qc.invalidateQueries({ queryKey: ['fed-peer-inbounds', selectedPeer?.id] })
      void qc.invalidateQueries({ queryKey: ['fed-peer-traffic', selectedPeer?.id] })
    },
    onError: handleServerError,
  })

  const deleteInboundMut = useMutation({
    mutationFn: (tag: string) => deletePeerInbound(selectedPeer!.id, tag),
    onSuccess: () => {
      toast.success('已删除远端入站')
      void qc.invalidateQueries({ queryKey: ['fed-peer-inbounds', selectedPeer?.id] })
      void qc.invalidateQueries({ queryKey: ['fed-peer-traffic', selectedPeer?.id] })
    },
    onError: handleServerError,
  })

  const usedPct =
    peerTraffic && peerTraffic.traffic_limit_bytes > 0
      ? Math.min(100, Math.round((peerTraffic.traffic_billed_bytes / peerTraffic.traffic_limit_bytes) * 100))
      : 0

  return (
    <div className='container mx-auto space-y-6 px-4 py-6'>
      <div className='flex flex-wrap items-center justify-between gap-4'>
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-semibold tracking-tight'>
            <ShieldCheck className='text-primary size-6' />
            跨主控 ECDH 联邦分享中心
          </h1>
          <p className='text-muted-foreground mt-1 text-sm'>
            基于 X25519 ECDH + HKDF-SHA256 + AES-256-GCM 双向加密隧道，支持固定前缀隔离、共享套餐与一键吊销（禁止二次分享）。
          </p>
        </div>
        {identity && (
          <Button variant='outline' size='sm' onClick={() => copyText(identity.public_key, '本机 X25519 公钥')}>
            <KeyRound className='mr-2 size-4' />
            公钥: {identity.public_key.slice(0, 14)}…
            <Copy className='ml-2 size-3.5' />
          </Button>
        )}
      </div>

      <Tabs defaultValue='owner' className='space-y-4'>
        <TabsList>
          <TabsTrigger value='owner'>我的对外分享令牌与共享套餐</TabsTrigger>
          <TabsTrigger value='consumer'>接入远端分享主控</TabsTrigger>
        </TabsList>

        <TabsContent value='owner' className='space-y-4'>
          <Card>
            <CardHeader className='flex flex-row items-center justify-between space-y-0'>
              <div>
                <CardTitle>对外授权列表</CardTitle>
                <CardDescription>仅存储 SHA-256 哈希与 8 位前缀；严格限定入站前缀、端口段与协议白名单。</CardDescription>
              </div>
              <Button onClick={() => setShareOpen(true)}>
                <Plus className='mr-2 size-4' />
                签发分享令牌
              </Button>
            </CardHeader>
            <CardContent>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>名称 / 类型</TableHead>
                    <TableHead>前缀 / 令牌前缀</TableHead>
                    <TableHead>端口 / 入站上限</TableHead>
                    <TableHead>流量 / 倍率</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead className='text-right'>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {shares.length === 0 ? (
                    <TableRow>
                      <TableCell colSpan={6} className='text-muted-foreground py-8 text-center'>
                        暂未签发任何对外分享授权
                      </TableCell>
                    </TableRow>
                  ) : (
                    shares.map((sh) => (
                      <TableRow key={sh.id}>
                        <TableCell>
                          <div className='font-medium'>{sh.name}</div>
                          <div className='text-muted-foreground text-xs'>
                            {sh.share_type === 'package' ? '共享套餐' : '单服务器'} · ID #{sh.server_id}
                          </div>
                        </TableCell>
                        <TableCell>
                          <Badge variant='outline' className='font-mono'>{sh.fixed_inbound_prefix}</Badge>
                          <div className='text-muted-foreground mt-1 font-mono text-xs'>{sh.token_prefix}…</div>
                        </TableCell>
                        <TableCell className='text-sm'>
                          {sh.port_start}–{sh.port_end}
                          <div className='text-muted-foreground text-xs'>
                            入站 {sh.inbound_count}/{sh.max_inbounds}
                          </div>
                        </TableCell>
                        <TableCell className='text-sm'>
                          {formatFedBytes(sh.traffic_used_up + sh.traffic_used_down)} / {sh.traffic_limit_bytes > 0 ? formatFedBytes(sh.traffic_limit_bytes) : '不限'}
                          <div className='text-muted-foreground text-xs'>倍率 ×{sh.server_multiplier} · {sh.max_down_mbps} Mbps</div>
                        </TableCell>
                        <TableCell>
                          {sh.revoked_at ? (
                            <Badge variant='destructive'>已吊销</Badge>
                          ) : sh.enabled ? (
                            <Badge>生效中</Badge>
                          ) : (
                            <Badge variant='secondary'>已停用</Badge>
                          )}
                        </TableCell>
                        <TableCell className='space-x-2 text-right'>
                          {!sh.revoked_at && (
                            <Button size='sm' variant='outline' onClick={() => revokeMut.mutate({ id: sh.id, cleanup: true })}>
                              <Ban className='mr-1 size-3.5' />
                              吊销+清理
                            </Button>
                          )}
                          <Button size='sm' variant='ghost' onClick={() => cleanupMut.mutate(sh.id)}>
                            清理入站
                          </Button>
                          <Button size='icon' variant='ghost' onClick={() => deleteShareMut.mutate(sh.id)}>
                            <Trash2 className='size-4' />
                          </Button>
                        </TableCell>
                      </TableRow>
                    ))
                  )}
                </TableBody>
              </Table>
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value='consumer' className='space-y-4'>
          <div className='grid gap-4 lg:grid-cols-3'>
            <Card className='lg:col-span-1'>
              <CardHeader className='flex flex-row items-center justify-between space-y-0'>
                <div>
                  <CardTitle>远端主控</CardTitle>
                  <CardDescription>联邦节点禁止二次分享。</CardDescription>
                </div>
                <Button size='sm' onClick={() => setPeerOpen(true)}>
                  <Link2 className='mr-1 size-4' />
                  接入
                </Button>
              </CardHeader>
              <CardContent className='space-y-2'>
                {peers.length === 0 ? (
                  <p className='text-muted-foreground py-6 text-center text-sm'>尚未接入任何远端分享主控</p>
                ) : (
                  peers.map((peer) => (
                    <div
                      key={peer.id}
                      onClick={() => setActivePeerId(peer.id)}
                      className={`cursor-pointer rounded-md border p-3 transition ${
                        selectedPeer?.id === peer.id ? 'border-primary bg-accent/40' : 'hover:bg-accent/20'
                      }`}
                    >
                      <div className='flex items-center justify-between'>
                        <span className='font-medium'>{peer.name}</span>
                        <Badge variant={peer.status === 'connected' ? 'default' : 'secondary'}>{peer.status}</Badge>
                      </div>
                      <div className='text-muted-foreground mt-1 truncate font-mono text-xs'>{peer.owner_url}</div>
                      <div className='mt-2 flex items-center justify-between text-xs'>
                        <span className='font-mono'>前缀: {peer.fixed_inbound_prefix}</span>
                        <div className='flex gap-1'>
                          <Button
                            size='icon'
                            variant='ghost'
                            className='size-6'
                            onClick={(e) => {
                              e.stopPropagation()
                              syncPeerMut.mutate(peer.id)
                            }}
                          >
                            <RefreshCw className='size-3.5' />
                          </Button>
                          <Button
                            size='icon'
                            variant='ghost'
                            className='size-6'
                            onClick={(e) => {
                              e.stopPropagation()
                              deletePeerMut.mutate(peer.id)
                            }}
                          >
                            <Trash2 className='size-3.5' />
                          </Button>
                        </div>
                      </div>
                    </div>
                  ))
                )}
              </CardContent>
            </Card>

            <Card className='lg:col-span-2'>
              <CardHeader className='flex flex-row items-center justify-between space-y-0'>
                <div>
                  <CardTitle>远端配额与前缀入站</CardTitle>
                  <CardDescription>
                    {selectedPeer ? `${selectedPeer.name} (${selectedPeer.fixed_inbound_prefix})` : '请选择左侧远端主控'}
                  </CardDescription>
                </div>
                {selectedPeer && (
                  <Button
                    size='sm'
                    onClick={() => {
                      setITag(`${selectedPeer.fixed_inbound_prefix}node-1`)
                      setIPort(String(peerTraffic?.port_start ?? 20001))
                      setInboundOpen(true)
                    }}
                  >
                    <Plus className='mr-1 size-4' />
                    创建前缀入站
                  </Button>
                )}
              </CardHeader>
              <CardContent className='space-y-4'>
                {peerTraffic && (
                  <div className='bg-muted/40 space-y-2 rounded-md border p-4'>
                    <div className='flex flex-wrap items-center justify-between gap-2 text-sm'>
                      <span>
                        已计费: <strong>{formatFedBytes(peerTraffic.traffic_billed_bytes)}</strong> /{' '}
                        {peerTraffic.traffic_limit_bytes > 0 ? formatFedBytes(peerTraffic.traffic_limit_bytes) : '不限'}
                      </span>
                      <span className='text-muted-foreground'>
                        入站 {peerTraffic.current_inbounds}/{peerTraffic.max_inbounds} · 端口 {peerTraffic.port_start}–{peerTraffic.port_end} · 倍率 ×{peerTraffic.server_multiplier}
                      </span>
                    </div>
                    {peerTraffic.traffic_limit_bytes > 0 && <Progress value={usedPct} />}
                  </div>
                )}

                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>入站 Tag</TableHead>
                      <TableHead>协议 / 传输 / 安全</TableHead>
                      <TableHead>端口</TableHead>
                      <TableHead className='text-right'>操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {peerInbounds.length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={4} className='text-muted-foreground py-6 text-center'>
                          暂无远端入站
                        </TableCell>
                      </TableRow>
                    ) : (
                      peerInbounds.map((inb) => (
                        <TableRow key={inb.tag}>
                          <TableCell className='font-mono'>{inb.tag}</TableCell>
                          <TableCell className='text-sm'>{inb.protocol} / {inb.transport} / {inb.security}</TableCell>
                          <TableCell>{inb.port}</TableCell>
                          <TableCell className='text-right'>
                            <Button size='icon' variant='ghost' onClick={() => deleteInboundMut.mutate(inb.tag)}>
                              <Trash2 className='size-4' />
                            </Button>
                          </TableCell>
                        </TableRow>
                      ))
                    )}
                  </TableBody>
                </Table>
              </CardContent>
            </Card>
          </div>
        </TabsContent>
      </Tabs>

      {/* Create Share Dialog */}
      <Dialog open={shareOpen} onOpenChange={setShareOpen}>
        <DialogContent className='max-w-lg'>
          <DialogHeader>
            <DialogTitle>签发跨主控分享令牌</DialogTitle>
            <DialogDescription>强制校验固定前缀 `^[a-z0-9][a-z0-9_-]{'{'}1,14{'}'}-$`，令牌明文仅在签发时展示一次。</DialogDescription>
          </DialogHeader>
          <div className='grid grid-cols-2 gap-3'>
            <div className='col-span-2 space-y-1'>
              <Label>授权名称</Label>
              <Input value={sName} onChange={(e) => setSName(e.target.value)} placeholder='东京共享节点包' />
            </div>
            <div className='space-y-1'>
              <Label>分享类型</Label>
              <Select value={sType} onValueChange={(v) => setSType(v as 'server' | 'package')}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='server'>单服务器分享</SelectItem>
                  <SelectItem value='package'>共享套餐</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1'>
              <Label>目标服务器 ID</Label>
              <Input type='number' value={sServerId} onChange={(e) => setSServerId(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>固定入站前缀</Label>
              <Input value={sPrefix} onChange={(e) => setSPrefix(e.target.value)} placeholder='myx-' />
            </div>
            <div className='space-y-1'>
              <Label>流量上限 (GiB, 0=不限)</Label>
              <Input type='number' value={sLimitGiB} onChange={(e) => setSLimitGiB(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>计费倍率</Label>
              <Input value={sMult} onChange={(e) => setSMult(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>最大入站数</Label>
              <Input type='number' value={sMaxInb} onChange={(e) => setSMaxInb(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>起始端口</Label>
              <Input type='number' value={sPortStart} onChange={(e) => setSPortStart(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>结束端口</Label>
              <Input type='number' value={sPortEnd} onChange={(e) => setSPortEnd(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>上行限速 (Mbps)</Label>
              <Input type='number' value={sUp} onChange={(e) => setSUp(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>下行限速 (Mbps)</Label>
              <Input type='number' value={sDown} onChange={(e) => setSDown(e.target.value)} />
            </div>
            <div className='col-span-2 space-y-1'>
              <Label>允许协议</Label>
              <div className='flex flex-wrap gap-2'>
                {PROTO_OPTIONS.map((proto) => {
                  const active = sProtos.includes(proto)
                  return (
                    <Button
                      key={proto}
                      type='button'
                      size='sm'
                      variant={active ? 'default' : 'outline'}
                      onClick={() => setSProtos((prev) => (active ? prev.filter((p) => p !== proto) : [...prev, proto]))}
                    >
                      {proto}
                    </Button>
                  )
                })}
              </div>
            </div>
            <div className='col-span-2 space-y-1'>
              <Label>备注</Label>
              <Input value={sRemark} onChange={(e) => setSRemark(e.target.value)} />
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setShareOpen(false)}>取消</Button>
            <Button onClick={() => createShareMut.mutate()} disabled={!sName.trim() || createShareMut.isPending}>
              签发令牌
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* One-time Token Reveal */}
      <Dialog open={Boolean(issuedToken)} onOpenChange={(open) => !open && setIssuedToken(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>分享令牌已生成（仅展示一次）</DialogTitle>
            <DialogDescription>数据库仅保留 SHA-256 哈希，关闭窗口后将无法再次查看明文。</DialogDescription>
          </DialogHeader>
          <div className='bg-muted rounded-md border p-3 font-mono text-xs break-all'>{issuedToken}</div>
          <DialogFooter>
            <Button onClick={() => issuedToken && copyText(issuedToken, '分享令牌')}>
              <Copy className='mr-2 size-4' />
              复制令牌
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Create Peer Dialog */}
      <Dialog open={peerOpen} onOpenChange={setPeerOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>接入远端分享主控</DialogTitle>
            <DialogDescription>输入拥有方主控 HTTPS URL、分享令牌及授权前缀。</DialogDescription>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'><Label>备注名称</Label><Input value={pName} onChange={(e) => setPName(e.target.value)} /></div>
            <div className='space-y-1'><Label>拥有方 URL</Label><Input value={pURL} onChange={(e) => setPURL(e.target.value)} placeholder='https://owner.example.com' /></div>
            <div className='space-y-1'><Label>分享令牌</Label><Input value={pToken} onChange={(e) => setPToken(e.target.value)} placeholder='sfed_...' /></div>
            <div className='space-y-1'><Label>授权前缀</Label><Input value={pPrefix} onChange={(e) => setPPrefix(e.target.value)} placeholder='myx-' /></div>
            <div className='flex items-center justify-between'>
              <Label>启用后台周期同步</Label>
              <Switch checked={pSync} onCheckedChange={setPSync} />
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setPeerOpen(false)}>取消</Button>
            <Button onClick={() => createPeerMut.mutate()} disabled={!pName.trim() || !pURL.trim() || !pToken.trim()}>
              握手接入
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Remote Inbound Dialog */}
      <Dialog open={inboundOpen} onOpenChange={setInboundOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>创建远端前缀入站</DialogTitle>
            <DialogDescription>入站 Tag 必须以授权前缀开头，且端口/协议须在拥有方白名单内。</DialogDescription>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'><Label>Tag</Label><Input value={iTag} onChange={(e) => setITag(e.target.value)} className='font-mono' /></div>
            <div className='grid grid-cols-3 gap-2'>
              <div className='space-y-1'>
                <Label>协议</Label>
                <Input value={iProto} onChange={(e) => setIProto(e.target.value)} />
              </div>
              <div className='space-y-1'>
                <Label>传输</Label>
                <Input value={iTransport} onChange={(e) => setITransport(e.target.value)} />
              </div>
              <div className='space-y-1'>
                <Label>安全</Label>
                <Input value={iSecurity} onChange={(e) => setISecurity(e.target.value)} />
              </div>
            </div>
            <div className='space-y-1'><Label>端口</Label><Input type='number' value={iPort} onChange={(e) => setIPort(e.target.value)} /></div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setInboundOpen(false)}>取消</Button>
            <Button
              onClick={() =>
                saveInboundMut.mutate({
                  tag: iTag.trim(),
                  protocol: iProto.trim(),
                  transport: iTransport.trim(),
                  security: iSecurity.trim(),
                  port: Number(iPort) || 20001,
                  enabled: true,
                })
              }
            >
              创建
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
