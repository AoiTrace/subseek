import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { ArrowRight, Plus, Trash2 } from 'lucide-react'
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
import { createForwardChain } from './api'
import type {
  ChainResourcesResponse,
  ForwardEngine,
  ForwardProtocol,
  RealIPMode,
} from './types'

interface ClassicForwardDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  resources?: ChainResourcesResponse
}

export function ClassicForwardDialog({
  open,
  onOpenChange,
  resources,
}: ClassicForwardDialogProps) {
  const queryClient = useQueryClient()
  const servers = resources?.servers ?? []
  const inbounds = resources?.inbounds ?? []
  const entryCandidates = servers.filter((s) => s.role !== 'lite_landing')

  const [name, setName] = useState('')
  const [entryServerId, setEntryServerId] = useState('')
  const [relayServerIds, setRelayServerIds] = useState<string[]>([])
  const [targetType, setTargetType] = useState<'external_target' | 'xray_inbound' | 'lite_landing'>('external_target')
  const [targetServerId, setTargetServerId] = useState('')
  const [targetInboundId, setTargetInboundId] = useState('')
  const [targetHost, setTargetHost] = useState('')
  const [listenPort, setListenPort] = useState('20000')
  const [portEnd, setPortEnd] = useState('')
  const [targetPort, setTargetPort] = useState('443')
  const [targetPortEnd, setTargetPortEnd] = useState('')
  const [protocol, setProtocol] = useState<ForwardProtocol>('both')
  const [engine, setEngine] = useState<ForwardEngine>('auto')
  const [realIPMode, setRealIPMode] = useState<RealIPMode>('proxy_v2')
  const [uoaEnabled, setUoaEnabled] = useState(false)
  const [stickyIP, setStickyIP] = useState(true)
  const [useReverseTunnel, setUseReverseTunnel] = useState(false)
  const [allowSelfForward, setAllowSelfForward] = useState(false)
  const [autoSync, setAutoSync] = useState(true)

  const createMutation = useMutation({
    mutationFn: () =>
      createForwardChain({
        name: name.trim(),
        mode: 'classic',
        engine_preference: engine,
        real_ip_mode: realIPMode,
        uoa_enabled: uoaEnabled,
        sticky_ip: stickyIP,
        allow_user_self_forward: allowSelfForward,
        auto_sync: autoSync,
        classic: {
          entry_server_id: Number(entryServerId),
          relay_server_ids: relayServerIds.map(Number).filter((v) => v > 0),
          target_type: targetType,
          target_server_id: targetServerId ? Number(targetServerId) : undefined,
          target_inbound_id: targetInboundId ? Number(targetInboundId) : undefined,
          target_host: targetType === 'external_target' ? targetHost.trim() : undefined,
          listen_port: Number(listenPort),
          port_end: portEnd ? Number(portEnd) : undefined,
          target_port: Number(targetPort),
          target_port_end: targetPortEnd ? Number(targetPortEnd) : undefined,
          protocol,
          use_reverse_tunnel: targetType === 'lite_landing' ? true : useReverseTunnel,
        },
      }),
    onSuccess: (res) => {
      toast.success(`经典三段式转发链「${res.chain.name}」已创建`)
      setName('')
      setRelayServerIds([])
      onOpenChange(false)
      void queryClient.invalidateQueries({ queryKey: ['forward-chains'] })
      void queryClient.invalidateQueries({ queryKey: ['forward-rules'] })
      void queryClient.invalidateQueries({ queryKey: ['forward-tunnels'] })
    },
    onError: handleServerError,
  })

  const canSubmit =
    Boolean(name.trim()) &&
    Number(entryServerId) > 0 &&
    Number(listenPort) > 0 &&
    Number(targetPort) > 0 &&
    (targetType !== 'external_target' || Boolean(targetHost.trim())) &&
    (targetType !== 'xray_inbound' || Number(targetInboundId) > 0) &&
    (targetType !== 'lite_landing' || Number(targetServerId) > 0)

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='max-h-[90vh] overflow-y-auto sm:max-w-2xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            经典三段式转发配置
            <Badge variant='outline'>入口 → 中转 → 落地</Badge>
          </DialogTitle>
          <DialogDescription>
            自动编译为各服务器 `forward.sync` 与反向隧道 `tunnel.sync`，支持端口段批量映射与真实 IP 透传。
          </DialogDescription>
        </DialogHeader>

        <div className='space-y-4'>
          <div className='grid gap-3 sm:grid-cols-2'>
            <div className='space-y-1.5'>
              <Label>转发链名称</Label>
              <Input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder='例如：HK 入口 → JP 中转 → SG 落地'
              />
            </div>
            <div className='space-y-1.5'>
              <Label>入口服务器</Label>
              <Select value={entryServerId} onValueChange={setEntryServerId}>
                <SelectTrigger>
                  <SelectValue placeholder='选择入口服务器' />
                </SelectTrigger>
                <SelectContent>
                  {entryCandidates.map((s) => (
                    <SelectItem key={s.id} value={String(s.id)}>
                      {s.name} ({s.host}) · {s.role}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>

          <div className='space-y-2 rounded-md border p-3'>
            <div className='flex items-center justify-between'>
              <Label className='text-xs font-medium'>可选中转跳（按顺序串联）</Label>
              <Button
                type='button'
                size='sm'
                variant='outline'
                onClick={() => setRelayServerIds((prev) => [...prev, ''])}
              >
                <Plus className='mr-1 size-3.5' />
                添加中转
              </Button>
            </div>
            {relayServerIds.length === 0 ? (
              <p className='text-muted-foreground text-xs'>未添加中转，将从入口直转目标。</p>
            ) : (
              <div className='space-y-2'>
                {relayServerIds.map((rid, idx) => (
                  <div key={idx} className='flex items-center gap-2'>
                    <Badge variant='secondary'>中转 #{idx + 1}</Badge>
                    <ArrowRight className='text-muted-foreground size-3.5' />
                    <Select
                      value={rid}
                      onValueChange={(v) =>
                        setRelayServerIds((prev) => prev.map((x, i) => (i === idx ? v : x)))
                      }
                    >
                      <SelectTrigger className='flex-1'>
                        <SelectValue placeholder='选择中转服务器' />
                      </SelectTrigger>
                      <SelectContent>
                        {entryCandidates.map((s) => (
                          <SelectItem key={s.id} value={String(s.id)}>
                            {s.name} ({s.host})
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                    <Button
                      type='button'
                      size='icon'
                      variant='ghost'
                      onClick={() =>
                        setRelayServerIds((prev) => prev.filter((_, i) => i !== idx))
                      }
                    >
                      <Trash2 className='size-4' />
                    </Button>
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className='grid gap-3 sm:grid-cols-2'>
            <div className='space-y-1.5'>
              <Label>落地目标类型</Label>
              <Select
                value={targetType}
                onValueChange={(v) => {
                  const next = v as 'external_target' | 'xray_inbound' | 'lite_landing'
                  setTargetType(next)
                  if (next === 'lite_landing') {
                    setUseReverseTunnel(true)
                    setTargetPort('1080')
                  }
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='external_target'>自定义外部目标</SelectItem>
                  <SelectItem value='xray_inbound'>受管 Xray 入站</SelectItem>
                  <SelectItem value='lite_landing'>精简落地机（强制反向隧道）</SelectItem>
                </SelectContent>
              </Select>
            </div>

            {targetType === 'external_target' && (
              <div className='space-y-1.5'>
                <Label>目标地址 (IP / 域名)</Label>
                <Input
                  value={targetHost}
                  onChange={(e) => setTargetHost(e.target.value)}
                  placeholder='93.184.216.34'
                />
              </div>
            )}

            {targetType === 'xray_inbound' && (
              <div className='space-y-1.5'>
                <Label>Xray 入站</Label>
                <Select
                  value={targetInboundId}
                  onValueChange={(v) => {
                    setTargetInboundId(v)
                    const inb = inbounds.find((x) => String(x.id) === v)
                    if (inb) {
                      setTargetServerId(String(inb.server_id))
                      setTargetPort(String(inb.port))
                    }
                  }}
                >
                  <SelectTrigger>
                    <SelectValue placeholder='选择入站' />
                  </SelectTrigger>
                  <SelectContent>
                    {inbounds.map((inb) => {
                      const srv = servers.find((s) => s.id === inb.server_id)
                      if (srv?.role === 'lite_landing') return null
                      return (
                        <SelectItem key={inb.id} value={String(inb.id)}>
                          {inb.remark || inb.tag} ({srv?.name ?? `#${inb.server_id}`}:{inb.port})
                        </SelectItem>
                      )
                    })}
                  </SelectContent>
                </Select>
              </div>
            )}

            {targetType === 'lite_landing' && (
              <div className='space-y-1.5'>
                <Label>精简落地服务器</Label>
                <Select value={targetServerId} onValueChange={setTargetServerId}>
                  <SelectTrigger>
                    <SelectValue placeholder='选择 lite_landing 服务器' />
                  </SelectTrigger>
                  <SelectContent>
                    {servers
                      .filter((s) => s.role === 'lite_landing')
                      .map((s) => (
                        <SelectItem key={s.id} value={String(s.id)}>
                          {s.name} ({s.host})
                        </SelectItem>
                      ))}
                  </SelectContent>
                </Select>
              </div>
            )}
          </div>

          <div className='grid gap-3 sm:grid-cols-5'>
            <div className='space-y-1.5'>
              <Label className='text-xs'>监听端口</Label>
              <Input type='number' value={listenPort} onChange={(e) => setListenPort(e.target.value)} />
            </div>
            <div className='space-y-1.5'>
              <Label className='text-xs'>监听结束(可选)</Label>
              <Input
                type='number'
                placeholder='批量段'
                value={portEnd}
                onChange={(e) => setPortEnd(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label className='text-xs'>目标端口</Label>
              <Input type='number' value={targetPort} onChange={(e) => setTargetPort(e.target.value)} />
            </div>
            <div className='space-y-1.5'>
              <Label className='text-xs'>目标结束(可选)</Label>
              <Input
                type='number'
                placeholder='等长段'
                value={targetPortEnd}
                onChange={(e) => setTargetPortEnd(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label className='text-xs'>协议</Label>
              <Select value={protocol} onValueChange={(v) => setProtocol(v as ForwardProtocol)}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='both'>TCP + UDP</SelectItem>
                  <SelectItem value='tcp'>TCP</SelectItem>
                  <SelectItem value='udp'>UDP</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>

          <div className='grid gap-3 sm:grid-cols-2'>
            <div className='space-y-1.5'>
              <Label className='text-xs'>转发引擎偏好</Label>
              <Select value={engine} onValueChange={(v) => setEngine(v as ForwardEngine)}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='auto'>Auto（nftables → iptables → relay）</SelectItem>
                  <SelectItem value='nftables'>nftables</SelectItem>
                  <SelectItem value='iptables'>iptables</SelectItem>
                  <SelectItem value='relay'>relay（用户态）</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label className='text-xs'>真实客户端 IP 透传</Label>
              <Select value={realIPMode} onValueChange={(v) => setRealIPMode(v as RealIPMode)}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='none'>关闭</SelectItem>
                  <SelectItem value='proxy_v1'>PROXY Protocol v1</SelectItem>
                  <SelectItem value='proxy_v2'>PROXY Protocol v2</SelectItem>
                  <SelectItem value='toa'>TOA (TCP Option Address)</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>

          <div className='grid gap-2 rounded-md border p-3 text-xs sm:grid-cols-2'>
            <div className='flex items-center justify-between'>
              <Label htmlFor='cl-uoa'>启用 UDP UOA 透传帧</Label>
              <Switch id='cl-uoa' checked={uoaEnabled} onCheckedChange={setUoaEnabled} />
            </div>
            <div className='flex items-center justify-between'>
              <Label htmlFor='cl-sticky'>启用 Sticky IP 会话保持</Label>
              <Switch id='cl-sticky' checked={stickyIP} onCheckedChange={setStickyIP} />
            </div>
            <div className='flex items-center justify-between'>
              <Label htmlFor='cl-self'>允许用户 /my-forward 自助接入</Label>
              <Switch id='cl-self' checked={allowSelfForward} onCheckedChange={setAllowSelfForward} />
            </div>
            <div className='flex items-center justify-between'>
              <Label htmlFor='cl-sync'>创建后立即编译下发</Label>
              <Switch id='cl-sync' checked={autoSync} onCheckedChange={setAutoSync} />
            </div>
          </div>
        </div>

        <DialogFooter>
          <Button variant='outline' onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            disabled={!canSubmit || createMutation.isPending}
            onClick={() => createMutation.mutate()}
          >
            {createMutation.isPending ? '编译下发中...' : '保存并创建'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
