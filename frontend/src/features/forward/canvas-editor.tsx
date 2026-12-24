import { useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import {
  AlertCircle,
  AlertTriangle,
  ArrowLeft,
  CheckCircle2,
  Globe,
  Info,
  Minus,
  Plus,
  Rocket,
  RotateCcw,
  Save,
  Server,
  Trash2,
  Waypoints,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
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
  createForwardChain,
  formatPortRange,
  getForwardChain,
  getForwardResources,
  realIPLabel,
  updateForwardChain,
  validateForwardChain,
} from './api'
import type {
  CanvasEdge,
  CanvasNode,
  CanvasNodeType,
  ChainUpsertRequest,
  ForwardEngine,
  ForwardProtocol,
  InboundMeta,
  RealIPMode,
  ServerMeta,
  TopologyValidationReport,
} from './types'

const NODE_W = 200
const NODE_H = 74

interface CanvasEditorProps {
  chainId?: string
}

function nodeAccent(type: CanvasNodeType): string {
  switch (type) {
    case 'entry_server':
      return 'border-emerald-500/60 bg-emerald-500/5'
    case 'relay_server':
      return 'border-sky-500/60 bg-sky-500/5'
    case 'lite_landing':
      return 'border-amber-500/60 bg-amber-500/5'
    case 'xray_inbound':
      return 'border-violet-500/60 bg-violet-500/5'
    case 'external_target':
      return 'border-rose-500/60 bg-rose-500/5'
  }
}

function nodeTypeLabel(type: CanvasNodeType): string {
  switch (type) {
    case 'entry_server':
      return '入口'
    case 'relay_server':
      return '中转'
    case 'lite_landing':
      return '精简落地'
    case 'xray_inbound':
      return 'Xray 入站'
    case 'external_target':
      return '外部目标'
  }
}

function makeBezier(x1: number, y1: number, x2: number, y2: number): string {
  const dx = Math.max(60, Math.abs(x2 - x1) * 0.5)
  return `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`
}

export function CanvasEditor({ chainId }: CanvasEditorProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const canvasRef = useRef<HTMLDivElement | null>(null)

  const [name, setName] = useState('新建可视化转发链')
  const [enginePref, setEnginePref] = useState<ForwardEngine>('auto')
  const [realIPMode, setRealIPMode] = useState<RealIPMode>('proxy_v2')
  const [uoaEnabled, setUoaEnabled] = useState(false)
  const [stickyIP, setStickyIP] = useState(true)
  const [allowSelfForward, setAllowSelfForward] = useState(false)

  const [nodes, setNodes] = useState<CanvasNode[]>([])
  const [edges, setEdges] = useState<CanvasEdge[]>([])
  const [selectedNodeId, setSelectedNodeId] = useState<string | null>(null)
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)

  // Pan & zoom state
  const [pan, setPan] = useState({ x: 40, y: 40 })
  const [zoom, setZoom] = useState(1)
  const [isPanning, setIsPanning] = useState(false)
  const panStartRef = useRef<{ x: number; y: number; ox: number; oy: number } | null>(null)

  // Dragging node state
  const dragNodeRef = useRef<{
    id: string
    startClientX: number
    startClientY: number
    origX: number
    origY: number
  } | null>(null)

  // Drawing edge state
  const [connecting, setConnecting] = useState<{
    sourceId: string
    curX: number
    curY: number
  } | null>(null)

  // External target quick-add inputs
  const [extHost, setExtHost] = useState('')
  const [extPort, setExtPort] = useState('443')

  // Live static validation
  const [validation, setValidation] = useState<TopologyValidationReport | null>(null)

  const { data: resources } = useQuery({
    queryKey: ['forward-resources'],
    queryFn: getForwardResources,
  })
  const { data: existingChain } = useQuery({
    queryKey: ['forward-chain', chainId],
    queryFn: () => getForwardChain(chainId!),
    enabled: Boolean(chainId),
  })

  useEffect(() => {
    if (existingChain) {
      setName(existingChain.name)
      setEnginePref(existingChain.engine_preference)
      setRealIPMode(existingChain.real_ip_mode)
      setUoaEnabled(existingChain.uoa_enabled)
      setStickyIP(existingChain.sticky_ip)
      setAllowSelfForward(existingChain.allow_user_self_forward)
      setNodes(existingChain.nodes ?? [])
      setEdges(existingChain.edges ?? [])
    }
  }, [existingChain])

  const buildPayload = (autoSync: boolean): ChainUpsertRequest => ({
    name: name.trim() || '未命名转发链',
    mode: 'canvas',
    engine_preference: enginePref,
    real_ip_mode: realIPMode,
    uoa_enabled: uoaEnabled,
    sticky_ip: stickyIP,
    allow_user_self_forward: allowSelfForward,
    nodes,
    edges,
    auto_sync: autoSync,
  })

  // Debounced live static validation
  useEffect(() => {
    if (nodes.length === 0) {
      setValidation(null)
      return
    }
    const timer = window.setTimeout(() => {
      void validateForwardChain(buildPayload(false), chainId)
        .then((rep) => setValidation(rep))
        .catch(() => {
          // Ignore transient network errors during live drag
        })
    }, 350)
    return () => window.clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [nodes, edges, enginePref, realIPMode, uoaEnabled, stickyIP, chainId])

  const saveMutation = useMutation({
    mutationFn: (autoSync: boolean) =>
      chainId
        ? updateForwardChain(chainId, buildPayload(autoSync))
        : createForwardChain(buildPayload(autoSync)),
    onSuccess: (res, autoSync) => {
      setValidation(res.validation)
      toast.success(
        autoSync ? '拓扑已编译并下发至受控端' : '画布拓扑已保存'
      )
      void queryClient.invalidateQueries({ queryKey: ['forward-chains'] })
      void queryClient.invalidateQueries({ queryKey: ['forward-rules'] })
      void queryClient.invalidateQueries({ queryKey: ['forward-tunnels'] })
      if (!chainId) {
        void navigate({ to: '/forward/canvas/new', search: { chainId: res.chain.id } })
      }
    },
    onError: handleServerError,
  })

  const screenToWorld = (clientX: number, clientY: number) => {
    const rect = canvasRef.current?.getBoundingClientRect()
    if (!rect) return { x: 0, y: 0 }
    return {
      x: (clientX - rect.left - pan.x) / zoom,
      y: (clientY - rect.top - pan.y) / zoom,
    }
  }

  // Global mouse listeners for node drag, canvas pan, and wire draw
  useEffect(() => {
    const onMove = (e: MouseEvent) => {
      if (dragNodeRef.current) {
        const d = dragNodeRef.current
        const nx = d.origX + (e.clientX - d.startClientX) / zoom
        const ny = d.origY + (e.clientY - d.startClientY) / zoom
        setNodes((prev) =>
          prev.map((n) => (n.id === d.id ? { ...n, x: Math.round(nx), y: Math.round(ny) } : n))
        )
        return
      }
      if (panStartRef.current) {
        const p = panStartRef.current
        setPan({ x: p.ox + (e.clientX - p.x), y: p.oy + (e.clientY - p.y) })
        return
      }
      if (connecting) {
        const w = screenToWorld(e.clientX, e.clientY)
        setConnecting((prev) => (prev ? { ...prev, curX: w.x, curY: w.y } : null))
      }
    }
    const onUp = () => {
      dragNodeRef.current = null
      panStartRef.current = null
      setIsPanning(false)
      if (connecting) setConnecting(null)
    }
    window.addEventListener('mousemove', onMove)
    window.addEventListener('mouseup', onUp)
    return () => {
      window.removeEventListener('mousemove', onMove)
      window.removeEventListener('mouseup', onUp)
    }
  })

  const addServerNode = (srv: ServerMeta, roleOverride?: 'entry_server' | 'relay_server') => {
    const type: CanvasNodeType =
      srv.role === 'lite_landing' ? 'lite_landing' : roleOverride ?? 'relay_server'
    const id = `${type === 'lite_landing' ? 'lite' : type === 'entry_server' ? 'entry' : 'relay'}-${srv.id}-${Date.now().toString(36).slice(-3)}`
    const offset = nodes.length * 36
    const n: CanvasNode = {
      id,
      type,
      label: srv.name,
      server_id: srv.id,
      target_port: type === 'lite_landing' ? 1080 : undefined,
      x: 80 + (nodes.length % 4) * 240,
      y: 90 + (offset % 180),
    }
    setNodes((prev) => [...prev, n])
    setSelectedNodeId(id)
    setSelectedEdgeId(null)
  }

  const addInboundNode = (inb: InboundMeta) => {
    const srv = resources?.servers.find((s) => s.id === inb.server_id)
    if (srv?.role === 'lite_landing') {
      toast.error('禁止在精简落地机上直接绑定 Xray 入站')
      return
    }
    const id = `inb-${inb.id}-${Date.now().toString(36).slice(-3)}`
    const n: CanvasNode = {
      id,
      type: 'xray_inbound',
      label: inb.remark || inb.tag,
      server_id: inb.server_id,
      inbound_id: inb.id,
      target_port: inb.port,
      x: 560,
      y: 120 + (nodes.length % 4) * 100,
    }
    setNodes((prev) => [...prev, n])
    setSelectedNodeId(id)
    setSelectedEdgeId(null)
  }

  const addExternalNode = () => {
    if (!extHost.trim()) return
    const id = `ext-${Date.now().toString(36).slice(-4)}`
    const port = Number(extPort) || 443
    const n: CanvasNode = {
      id,
      type: 'external_target',
      label: `${extHost.trim()}:${port}`,
      target_host: extHost.trim(),
      target_port: port,
      x: 600,
      y: 140 + (nodes.length % 4) * 100,
    }
    setNodes((prev) => [...prev, n])
    setExtHost('')
    setSelectedNodeId(id)
    setSelectedEdgeId(null)
  }

  const finishConnect = (targetId: string) => {
    if (!connecting || connecting.sourceId === targetId) {
      setConnecting(null)
      return
    }
    const src = nodes.find((n) => n.id === connecting.sourceId)
    const dst = nodes.find((n) => n.id === targetId)
    if (!src || !dst) {
      setConnecting(null)
      return
    }
    const edgeId = `e-${Date.now().toString(36).slice(-5)}`
    const listenPort = 20000 + edges.length * 10
    const targetPort = dst.target_port || (dst.type === 'lite_landing' ? 1080 : listenPort)
    const newEdge: CanvasEdge = {
      id: edgeId,
      source: src.id,
      target: dst.id,
      protocol: 'both',
      listen_port: listenPort,
      target_port: targetPort,
      use_reverse_tunnel: dst.type === 'lite_landing',
      real_ip_mode: realIPMode,
      uoa_enabled: uoaEnabled,
      sticky_ip: stickyIP,
      sticky_ttl_sec: 300,
    }
    setEdges((prev) => [...prev, newEdge])
    setSelectedEdgeId(edgeId)
    setSelectedNodeId(null)
    setConnecting(null)
  }

  const nodeMap = useMemo(() => {
    const m = new Map<string, CanvasNode>()
    for (const n of nodes) m.set(n.id, n)
    return m
  }, [nodes])

  const errorNodeSet = useMemo(() => {
    const s = new Set<string>()
    for (const err of validation?.errors ?? []) {
      for (const nid of err.node_ids ?? []) s.add(nid)
    }
    for (const nid of validation?.cycle_path ?? []) s.add(nid)
    return s
  }, [validation])

  const errorEdgeSet = useMemo(() => {
    const s = new Set<string>()
    for (const err of validation?.errors ?? []) {
      for (const eid of err.edge_ids ?? []) s.add(eid)
    }
    return s
  }, [validation])

  const selectedNode = selectedNodeId ? nodeMap.get(selectedNodeId) ?? null : null
  const selectedEdge = selectedEdgeId ? edges.find((e) => e.id === selectedEdgeId) ?? null : null

  const updateEdge = (id: string, patch: Partial<CanvasEdge>) => {
    setEdges((prev) => prev.map((e) => (e.id === id ? { ...e, ...patch } : e)))
  }

  const removeNode = (id: string) => {
    setNodes((prev) => prev.filter((n) => n.id !== id))
    setEdges((prev) => prev.filter((e) => e.source !== id && e.target !== id))
    if (selectedNodeId === id) setSelectedNodeId(null)
  }

  const servers = resources?.servers ?? []
  const inbounds = resources?.inbounds ?? []
  const fullServers = servers.filter((s) => s.role === 'full')
  const monitorServers = servers.filter((s) => s.role === 'monitor_only')
  const liteServers = servers.filter((s) => s.role === 'lite_landing')

  return (
    <div className='bg-background flex h-svh flex-col pt-16'>
      {/* Top Toolbar */}
      <div className='bg-card flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2.5'>
        <div className='flex flex-wrap items-center gap-2'>
          <Button variant='ghost' size='sm' asChild>
            <Link to='/forward'>
              <ArrowLeft className='mr-1 size-4' />
              返回
            </Link>
          </Button>
          <Input
            className='h-8 w-52 text-sm font-medium'
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder='转发链名称'
          />
          <Select value={enginePref} onValueChange={(v) => setEnginePref(v as ForwardEngine)}>
            <SelectTrigger className='h-8 w-28 text-xs'>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value='auto'>Auto 引擎</SelectItem>
              <SelectItem value='nftables'>nftables</SelectItem>
              <SelectItem value='iptables'>iptables</SelectItem>
              <SelectItem value='relay'>relay</SelectItem>
            </SelectContent>
          </Select>
          <Select value={realIPMode} onValueChange={(v) => setRealIPMode(v as RealIPMode)}>
            <SelectTrigger className='h-8 w-28 text-xs'>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value='none'>透传关闭</SelectItem>
              <SelectItem value='proxy_v1'>PROXY v1</SelectItem>
              <SelectItem value='proxy_v2'>PROXY v2</SelectItem>
              <SelectItem value='toa'>TOA</SelectItem>
            </SelectContent>
          </Select>
          <div className='flex items-center gap-1.5 px-1 text-xs'>
            <Switch id='cv-uoa' checked={uoaEnabled} onCheckedChange={setUoaEnabled} />
            <Label htmlFor='cv-uoa' className='text-xs'>UOA</Label>
          </div>
          <div className='flex items-center gap-1.5 px-1 text-xs'>
            <Switch id='cv-sticky' checked={stickyIP} onCheckedChange={setStickyIP} />
            <Label htmlFor='cv-sticky' className='text-xs'>Sticky</Label>
          </div>
          <div className='flex items-center gap-1.5 px-1 text-xs'>
            <Switch id='cv-self' checked={allowSelfForward} onCheckedChange={setAllowSelfForward} />
            <Label htmlFor='cv-self' className='text-xs'>自助入口</Label>
          </div>
        </div>

        <div className='flex items-center gap-2'>
          <div className='flex items-center rounded-md border'>
            <Button
              size='icon'
              variant='ghost'
              className='size-7'
              onClick={() => setZoom((z) => Math.max(0.4, Number((z - 0.1).toFixed(2))))}
            >
              <Minus className='size-3.5' />
            </Button>
            <span className='w-11 text-center font-mono text-xs'>{Math.round(zoom * 100)}%</span>
            <Button
              size='icon'
              variant='ghost'
              className='size-7'
              onClick={() => setZoom((z) => Math.min(2, Number((z + 0.1).toFixed(2))))}
            >
              <Plus className='size-3.5' />
            </Button>
            <Button
              size='icon'
              variant='ghost'
              className='size-7'
              onClick={() => {
                setZoom(1)
                setPan({ x: 40, y: 40 })
              }}
            >
              <RotateCcw className='size-3.5' />
            </Button>
          </div>
          <Button
            size='sm'
            variant='outline'
            disabled={saveMutation.isPending || nodes.length === 0}
            onClick={() => saveMutation.mutate(false)}
          >
            <Save className='mr-1 size-3.5' />
            保存
          </Button>
          <Button
            size='sm'
            disabled={
              saveMutation.isPending ||
              nodes.length === 0 ||
              (validation !== null && !validation.valid)
            }
            onClick={() => saveMutation.mutate(true)}
          >
            <Rocket className='mr-1 size-3.5' />
            一键编译部署
          </Button>
        </div>
      </div>

      {/* Main 3-column Workspace */}
      <div className='relative flex min-h-0 flex-1'>
        {/* Left Node Palette */}
        <aside className='bg-card w-64 shrink-0 space-y-4 overflow-y-auto border-r p-3 text-xs'>
          <div className='space-y-1.5'>
            <div className='text-muted-foreground flex items-center gap-1 font-semibold uppercase'>
              <Server className='size-3.5' />
              完整服务器 (full)
            </div>
            {fullServers.map((s) => (
              <div key={s.id} className='bg-muted/30 flex items-center justify-between rounded border px-2 py-1.5'>
                <div className='min-w-0'>
                  <div className='truncate font-medium'>{s.name}</div>
                  <div className='text-muted-foreground truncate font-mono text-[10px]'>{s.host}</div>
                </div>
                <div className='flex gap-1'>
                  <Button
                    size='sm'
                    variant='outline'
                    className='h-6 px-1.5 text-[10px]'
                    onClick={() => addServerNode(s, 'entry_server')}
                  >
                    入口
                  </Button>
                  <Button
                    size='sm'
                    variant='ghost'
                    className='h-6 px-1.5 text-[10px]'
                    onClick={() => addServerNode(s, 'relay_server')}
                  >
                    中转
                  </Button>
                </div>
              </div>
            ))}
          </div>

          {monitorServers.length > 0 && (
            <div className='space-y-1.5'>
              <div className='text-muted-foreground font-semibold uppercase'>仅转发/监控 (monitor_only)</div>
              {monitorServers.map((s) => (
                <button
                  key={s.id}
                  type='button'
                  className='hover:bg-accent bg-muted/30 flex w-full items-center justify-between rounded border px-2 py-1.5 text-left'
                  onClick={() => addServerNode(s, 'relay_server')}
                >
                  <span className='truncate font-medium'>{s.name}</span>
                  <Plus className='size-3.5 shrink-0' />
                </button>
              ))}
            </div>
          )}

          <div className='space-y-1.5'>
            <div className='text-muted-foreground font-semibold uppercase'>精简落地机 (lite_landing)</div>
            {liteServers.length === 0 ? (
              <p className='text-muted-foreground text-[11px]'>暂无精简落地机</p>
            ) : (
              liteServers.map((s) => (
                <button
                  key={s.id}
                  type='button'
                  className='hover:bg-accent flex w-full items-center justify-between rounded border border-amber-500/40 bg-amber-500/5 px-2 py-1.5 text-left'
                  onClick={() => addServerNode(s)}
                >
                  <span className='truncate font-medium'>{s.name}</span>
                  <Badge variant='outline' className='text-[10px]'>隧道</Badge>
                </button>
              ))
            )}
          </div>

          <div className='space-y-1.5'>
            <div className='text-muted-foreground flex items-center gap-1 font-semibold uppercase'>
              <Waypoints className='size-3.5' />
              Xray 入站池
            </div>
            {inbounds.map((inb) => (
              <button
                key={inb.id}
                type='button'
                className='hover:bg-accent bg-muted/30 flex w-full items-center justify-between rounded border px-2 py-1.5 text-left'
                onClick={() => addInboundNode(inb)}
              >
                <div className='min-w-0'>
                  <div className='truncate font-medium'>{inb.remark || inb.tag}</div>
                  <div className='text-muted-foreground font-mono text-[10px]'>
                    #{inb.server_id}:{inb.port} · {inb.protocol}
                  </div>
                </div>
                <Plus className='size-3.5 shrink-0' />
              </button>
            ))}
          </div>

          <div className='space-y-2 border-t pt-3'>
            <div className='text-muted-foreground flex items-center gap-1 font-semibold uppercase'>
              <Globe className='size-3.5' />
              自定义外部目标
            </div>
            <Input
              className='h-7 text-xs'
              placeholder='IP 或域名'
              value={extHost}
              onChange={(e) => setExtHost(e.target.value)}
            />
            <div className='flex gap-1.5'>
              <Input
                className='h-7 text-xs'
                type='number'
                placeholder='端口'
                value={extPort}
                onChange={(e) => setExtPort(e.target.value)}
              />
              <Button size='sm' className='h-7 px-2.5 text-xs' onClick={addExternalNode}>
                添加
              </Button>
            </div>
          </div>
        </aside>

        {/* Interactive SVG + Node Layer */}
        <div
          ref={canvasRef}
          className={`bg-muted/20 relative flex-1 overflow-hidden select-none ${isPanning ? 'cursor-grabbing' : 'cursor-grab'}`}
          style={{
            backgroundImage: 'radial-gradient(circle, rgba(148,163,184,0.28) 1px, transparent 1px)',
            backgroundSize: `${24 * zoom}px ${24 * zoom}px`,
            backgroundPosition: `${pan.x}px ${pan.y}px`,
          }}
          onWheel={(e) => {
            e.preventDefault()
            const delta = e.deltaY > 0 ? -0.08 : 0.08
            setZoom((z) => Math.min(2, Math.max(0.4, Number((z + delta).toFixed(2)))))
          }}
          onMouseDown={(e) => {
            if (e.target === e.currentTarget || (e.target as HTMLElement).tagName === 'svg') {
              setSelectedEdgeId(null)
              setSelectedNodeId(null)
              setIsPanning(true)
              panStartRef.current = {
                x: e.clientX,
                y: e.clientY,
                ox: pan.x,
                oy: pan.y,
              }
            }
          }}
        >
          {/* Edge SVG Layer */}
          <svg
            className='pointer-events-none absolute inset-0 h-full w-full'
            style={{ overflow: 'visible' }}
          >
            <defs>
              <marker
                id='fwd-arrow'
                markerWidth='8'
                markerHeight='8'
                refX='7'
                refY='4'
                orient='auto'
              >
                <path d='M0,0 L8,4 L0,8 z' fill='#64748b' />
              </marker>
              <marker
                id='fwd-arrow-err'
                markerWidth='8'
                markerHeight='8'
                refX='7'
                refY='4'
                orient='auto'
              >
                <path d='M0,0 L8,4 L0,8 z' fill='#ef4444' />
              </marker>
            </defs>
            <g transform={`translate(${pan.x}, ${pan.y}) scale(${zoom})`}>
              {edges.map((edge) => {
                const src = nodeMap.get(edge.source)
                const dst = nodeMap.get(edge.target)
                if (!src || !dst) return null
                const x1 = src.x + NODE_W
                const y1 = src.y + NODE_H / 2
                const x2 = dst.x
                const y2 = dst.y + NODE_H / 2
                const d = makeBezier(x1, y1, x2, y2)
                const isSelected = selectedEdgeId === edge.id
                const isErr = errorEdgeSet.has(edge.id)
                const mx = (x1 + x2) / 2
                const my = (y1 + y2) / 2
                return (
                  <g key={edge.id}>
                    <path
                      d={d}
                      fill='none'
                      stroke='transparent'
                      strokeWidth={14}
                      className='pointer-events-auto cursor-pointer'
                      onClick={(ev) => {
                        ev.stopPropagation()
                        setSelectedEdgeId(edge.id)
                        setSelectedNodeId(null)
                      }}
                    />
                    <path
                      d={d}
                      fill='none'
                      stroke={isErr ? '#ef4444' : isSelected ? '#2563eb' : '#64748b'}
                      strokeWidth={isSelected || isErr ? 2.8 : 2}
                      strokeDasharray={edge.use_reverse_tunnel ? '6 4' : undefined}
                      markerEnd={isErr ? 'url(#fwd-arrow-err)' : 'url(#fwd-arrow)'}
                    />
                    <g
                      transform={`translate(${mx}, ${my})`}
                      className='pointer-events-auto cursor-pointer'
                      onClick={(ev) => {
                        ev.stopPropagation()
                        setSelectedEdgeId(edge.id)
                        setSelectedNodeId(null)
                      }}
                    >
                      <rect
                        x={-52}
                        y={-12}
                        width={104}
                        height={24}
                        rx={12}
                        fill={isErr ? '#fef2f2' : '#0f172a'}
                        fillOpacity={isErr ? 0.95 : 0.85}
                        stroke={isSelected ? '#3b82f6' : isErr ? '#ef4444' : '#334155'}
                      />
                      <text
                        textAnchor='middle'
                        dominantBaseline='central'
                        fontSize={10}
                        fill={isErr ? '#b91c1c' : '#f8fafc'}
                        fontFamily='monospace'
                      >
                        {formatPortRange(edge.listen_port, edge.port_end)}→
                        {formatPortRange(edge.target_port || edge.listen_port, edge.target_port_end)}
                        {edge.use_reverse_tunnel ? ' ⇆' : ''}
                      </text>
                    </g>
                  </g>
                )
              })}

              {connecting && (() => {
                const src = nodeMap.get(connecting.sourceId)
                if (!src) return null
                return (
                  <path
                    d={makeBezier(
                      src.x + NODE_W,
                      src.y + NODE_H / 2,
                      connecting.curX,
                      connecting.curY
                    )}
                    fill='none'
                    stroke='#2563eb'
                    strokeWidth={2}
                    strokeDasharray='5 4'
                  />
                )
              })()}
            </g>
          </svg>

          {/* Draggable Node Cards */}
          <div
            className='pointer-events-none absolute top-0 left-0 origin-top-left'
            style={{ transform: `translate(${pan.x}px, ${pan.y}px) scale(${zoom})` }}
          >
            {nodes.map((node) => {
              const isSelected = selectedNodeId === node.id
              const isErr = errorNodeSet.has(node.id)
              return (
                <div
                  key={node.id}
                  className={`bg-card pointer-events-auto absolute flex flex-col justify-between rounded-lg border-2 p-2.5 shadow-sm transition-shadow ${nodeAccent(node.type)} ${
                    isErr
                      ? 'ring-2 ring-red-500'
                      : isSelected
                        ? 'ring-primary ring-2 shadow-md'
                        : 'hover:shadow'
                  }`}
                  style={{
                    left: node.x,
                    top: node.y,
                    width: NODE_W,
                    height: NODE_H,
                  }}
                  onMouseDown={(e) => {
                    e.stopPropagation()
                    setSelectedNodeId(node.id)
                    setSelectedEdgeId(null)
                    dragNodeRef.current = {
                      id: node.id,
                      startClientX: e.clientX,
                      startClientY: e.clientY,
                      origX: node.x,
                      origY: node.y,
                    }
                  }}
                >
                  {/* Input Anchor */}
                  {node.type !== 'entry_server' && (
                    <button
                      type='button'
                      title='连接至此节点'
                      className='bg-background border-primary hover:bg-primary absolute top-1/2 -left-2.5 size-4 -translate-y-1/2 rounded-full border-2 transition-colors'
                      onMouseDown={(e) => e.stopPropagation()}
                      onMouseUp={(e) => {
                        e.stopPropagation()
                        finishConnect(node.id)
                      }}
                    />
                  )}

                  <div className='flex items-center justify-between gap-1'>
                    <Badge variant='outline' className='h-4 px-1.5 text-[10px]'>
                      {nodeTypeLabel(node.type)}
                    </Badge>
                    <span className='text-muted-foreground font-mono text-[10px] truncate'>
                      {node.server_id ? `#${node.server_id}` : node.id}
                    </span>
                  </div>
                  <div className='truncate text-xs font-semibold'>{node.label || node.id}</div>

                  {/* Output Anchor */}
                  {node.type !== 'external_target' && node.type !== 'xray_inbound' && (
                    <button
                      type='button'
                      title='拖拽连线至下一跳'
                      className='bg-primary border-background absolute top-1/2 -right-2.5 size-4 -translate-y-1/2 cursor-crosshair rounded-full border-2 hover:scale-125 transition-transform'
                      onMouseDown={(e) => {
                        e.stopPropagation()
                        const w = screenToWorld(e.clientX, e.clientY)
                        setConnecting({ sourceId: node.id, curX: w.x, curY: w.y })
                      }}
                    />
                  )}
                </div>
              )
            })}
          </div>

          {nodes.length === 0 && (
            <div className='text-muted-foreground pointer-events-none absolute inset-0 flex items-center justify-center text-sm'>
              从左侧节点池点击添加入口、中转、精简落地或外部目标，拖拽节点右侧圆点连接拓扑链路。
            </div>
          )}

          {/* Top-Right Floating Validation Report Panel */}
          <div className='bg-card/95 absolute top-3 right-3 z-10 w-80 max-h-72 overflow-y-auto rounded-lg border p-3 shadow-lg backdrop-blur'>
            <div className='flex items-center justify-between pb-2'>
              <span className='text-xs font-semibold'>静态拓扑校验报告</span>
              {!validation ? (
                <Badge variant='outline'>待添加节点</Badge>
              ) : validation.valid ? (
                <Badge className='bg-emerald-600 text-white'>
                  <CheckCircle2 className='mr-1 size-3' />
                  校验通过 ({validation.compiled_hops?.length ?? 0} 跳)
                </Badge>
              ) : (
                <Badge variant='destructive'>
                  {validation.errors.length} 个阻断错误
                </Badge>
              )}
            </div>
            {validation && (
              <div className='space-y-1.5 text-[11px]'>
                {validation.errors.map((err, i) => (
                  <div
                    key={`e-${i}`}
                    className='bg-destructive/10 text-destructive flex items-start gap-1.5 rounded p-1.5'
                  >
                    <AlertCircle className='mt-0.5 size-3.5 shrink-0' />
                    <div>
                      <div className='font-mono font-semibold'>{err.code}</div>
                      <div>{err.message}</div>
                    </div>
                  </div>
                ))}
                {validation.warnings.map((w, i) => (
                  <div
                    key={`w-${i}`}
                    className='bg-amber-500/10 text-amber-700 dark:text-amber-300 flex items-start gap-1.5 rounded p-1.5'
                  >
                    <AlertTriangle className='mt-0.5 size-3.5 shrink-0' />
                    <div>{w.message}</div>
                  </div>
                ))}
                {validation.infos.map((inf, i) => (
                  <div
                    key={`i-${i}`}
                    className='bg-sky-500/10 text-sky-700 dark:text-sky-300 flex items-start gap-1.5 rounded p-1.5'
                  >
                    <Info className='mt-0.5 size-3.5 shrink-0' />
                    <div>{inf.message}</div>
                  </div>
                ))}
              </div>
            )}
          </div>

          {/* Bottom-Right Edge / Node Inspector */}
          {(selectedEdge || selectedNode) && (
            <div className='bg-card/95 absolute right-3 bottom-3 z-10 w-80 max-h-[55vh] overflow-y-auto rounded-lg border p-3 shadow-lg backdrop-blur'>
              {selectedEdge ? (
                <div className='space-y-2.5 text-xs'>
                  <div className='flex items-center justify-between'>
                    <span className='font-semibold'>
                      连线配置 ({selectedEdge.id})
                    </span>
                    <Button
                      size='icon'
                      variant='ghost'
                      className='size-6'
                      onClick={() => {
                        setEdges((prev) => prev.filter((e) => e.id !== selectedEdge.id))
                        setSelectedEdgeId(null)
                      }}
                    >
                      <Trash2 className='text-destructive size-3.5' />
                    </Button>
                  </div>
                  <div className='grid grid-cols-2 gap-2'>
                    <div className='space-y-1'>
                      <Label className='text-[11px]'>监听端口</Label>
                      <Input
                        className='h-7 text-xs'
                        type='number'
                        value={selectedEdge.listen_port}
                        onChange={(e) =>
                          updateEdge(selectedEdge.id, { listen_port: Number(e.target.value) })
                        }
                      />
                    </div>
                    <div className='space-y-1'>
                      <Label className='text-[11px]'>监听结束</Label>
                      <Input
                        className='h-7 text-xs'
                        type='number'
                        placeholder='可选'
                        value={selectedEdge.port_end || ''}
                        onChange={(e) =>
                          updateEdge(selectedEdge.id, {
                            port_end: e.target.value ? Number(e.target.value) : undefined,
                          })
                        }
                      />
                    </div>
                    <div className='space-y-1'>
                      <Label className='text-[11px]'>目标端口</Label>
                      <Input
                        className='h-7 text-xs'
                        type='number'
                        value={selectedEdge.target_port || ''}
                        onChange={(e) =>
                          updateEdge(selectedEdge.id, {
                            target_port: e.target.value ? Number(e.target.value) : undefined,
                          })
                        }
                      />
                    </div>
                    <div className='space-y-1'>
                      <Label className='text-[11px]'>目标结束</Label>
                      <Input
                        className='h-7 text-xs'
                        type='number'
                        placeholder='等长'
                        value={selectedEdge.target_port_end || ''}
                        onChange={(e) =>
                          updateEdge(selectedEdge.id, {
                            target_port_end: e.target.value ? Number(e.target.value) : undefined,
                          })
                        }
                      />
                    </div>
                  </div>
                  <div className='grid grid-cols-2 gap-2'>
                    <div className='space-y-1'>
                      <Label className='text-[11px]'>协议</Label>
                      <Select
                        value={selectedEdge.protocol}
                        onValueChange={(v) =>
                          updateEdge(selectedEdge.id, { protocol: v as ForwardProtocol })
                        }
                      >
                        <SelectTrigger className='h-7 text-xs'>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value='both'>TCP + UDP</SelectItem>
                          <SelectItem value='tcp'>TCP</SelectItem>
                          <SelectItem value='udp'>UDP</SelectItem>
                        </SelectContent>
                      </Select>
                    </div>
                    <div className='space-y-1'>
                      <Label className='text-[11px]'>Real-IP 模式</Label>
                      <Select
                        value={selectedEdge.real_ip_mode || 'none'}
                        onValueChange={(v) =>
                          updateEdge(selectedEdge.id, { real_ip_mode: v as RealIPMode })
                        }
                      >
                        <SelectTrigger className='h-7 text-xs'>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value='none'>{realIPLabel('none')}</SelectItem>
                          <SelectItem value='proxy_v1'>{realIPLabel('proxy_v1')}</SelectItem>
                          <SelectItem value='proxy_v2'>{realIPLabel('proxy_v2')}</SelectItem>
                          <SelectItem value='toa'>{realIPLabel('toa')}</SelectItem>
                        </SelectContent>
                      </Select>
                    </div>
                  </div>
                  <div className='space-y-1.5 border-t pt-2'>
                    <div className='flex items-center justify-between'>
                      <Label className='text-[11px]'>启用反向隧道 (精简落地必选)</Label>
                      <Switch
                        checked={Boolean(selectedEdge.use_reverse_tunnel)}
                        onCheckedChange={(checked) =>
                          updateEdge(selectedEdge.id, { use_reverse_tunnel: checked })
                        }
                      />
                    </div>
                    <div className='flex items-center justify-between'>
                      <Label className='text-[11px]'>UDP UOA 透传帧</Label>
                      <Switch
                        checked={Boolean(selectedEdge.uoa_enabled)}
                        onCheckedChange={(checked) =>
                          updateEdge(selectedEdge.id, { uoa_enabled: checked })
                        }
                      />
                    </div>
                    <div className='flex items-center justify-between'>
                      <Label className='text-[11px]'>Sticky IP 会话保持</Label>
                      <Switch
                        checked={Boolean(selectedEdge.sticky_ip)}
                        onCheckedChange={(checked) =>
                          updateEdge(selectedEdge.id, { sticky_ip: checked })
                        }
                      />
                    </div>
                  </div>
                </div>
              ) : selectedNode ? (
                <div className='space-y-2.5 text-xs'>
                  <div className='flex items-center justify-between'>
                    <span className='font-semibold'>
                      节点属性 ({nodeTypeLabel(selectedNode.type)})
                    </span>
                    <Button
                      size='icon'
                      variant='ghost'
                      className='size-6'
                      onClick={() => removeNode(selectedNode.id)}
                    >
                      <Trash2 className='text-destructive size-3.5' />
                    </Button>
                  </div>
                  <div className='space-y-1'>
                    <Label className='text-[11px]'>显示标签</Label>
                    <Input
                      className='h-7 text-xs'
                      value={selectedNode.label || ''}
                      onChange={(e) =>
                        setNodes((prev) =>
                          prev.map((n) =>
                            n.id === selectedNode.id ? { ...n, label: e.target.value } : n
                          )
                        )
                      }
                    />
                  </div>
                  {selectedNode.type === 'external_target' && (
                    <div className='grid grid-cols-3 gap-2'>
                      <div className='col-span-2 space-y-1'>
                        <Label className='text-[11px]'>目标地址</Label>
                        <Input
                          className='h-7 text-xs'
                          value={selectedNode.target_host || ''}
                          onChange={(e) =>
                            setNodes((prev) =>
                              prev.map((n) =>
                                n.id === selectedNode.id
                                  ? { ...n, target_host: e.target.value }
                                  : n
                              )
                            )
                          }
                        />
                      </div>
                      <div className='space-y-1'>
                        <Label className='text-[11px]'>端口</Label>
                        <Input
                          className='h-7 text-xs'
                          type='number'
                          value={selectedNode.target_port || ''}
                          onChange={(e) =>
                            setNodes((prev) =>
                              prev.map((n) =>
                                n.id === selectedNode.id
                                  ? { ...n, target_port: Number(e.target.value) }
                                  : n
                              )
                            )
                          }
                        />
                      </div>
                    </div>
                  )}
                </div>
              ) : null}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
