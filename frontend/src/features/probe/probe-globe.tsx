import { useEffect, useRef, useState } from 'react'
import { countryCodeToFlag } from '@/lib/country-flag'
import type { PublicProbeServer, TopologyEdge } from './types'

interface ProbeGlobeProps {
  servers: PublicProbeServer[]
  edges?: TopologyEdge[]
  selectedServerId?: number | null
  onSelectServer?: (server: PublicProbeServer) => void
  className?: string
  height?: number
}

// Compact low-poly continent outlines [lng, lat] for crisp zero-dependency Canvas 3D rendering.
const CONTINENTS: Array<Array<[number, number]>> = [
  // North America
  [[-168, 66], [-140, 70], [-115, 70], [-82, 63], [-60, 52], [-70, 42], [-81, 25], [-96, 26], [-98, 18], [-82, 9], [-88, 15], [-105, 21], [-117, 32], [-125, 49], [-146, 61], [-168, 66]],
  // South America
  [[-80, 9], [-62, 10], [-50, 0], [-35, -8], [-40, -23], [-54, -34], [-67, -54], [-74, -48], [-71, -18], [-81, -5], [-80, 9]],
  // Europe + Eurasia
  [[-9, 38], [-9, 43], [-2, 48], [6, 53], [14, 55], [20, 65], [32, 69], [60, 69], [105, 73], [145, 70], [175, 66], [160, 55], [140, 50], [130, 42], [122, 32], [118, 22], [108, 18], [104, 1], [98, 16], [88, 22], [78, 8], [68, 24], [55, 25], [44, 13], [35, 31], [27, 38], [20, 40], [12, 44], [3, 42], [-9, 38]],
  // Africa
  [[-17, 15], [-12, 29], [10, 37], [32, 31], [43, 12], [51, 11], [40, -10], [34, -26], [19, -34], [12, -16], [8, 4], [-8, 5], [-17, 15]],
  // Australia
  [[114, -22], [129, -14], [142, -11], [153, -27], [149, -37], [136, -34], [115, -34], [114, -22]],
  // Japan + UK rough dots
  [[130, 32], [136, 35], [141, 39], [145, 44], [140, 42], [135, 36], [130, 32]],
  [[-6, 50], [1, 51], [-1, 57], [-6, 57], [-6, 50]],
  // Greenland
  [[-52, 60], [-20, 70], [-24, 82], [-56, 81], [-70, 76], [-52, 60]],
]

const CN_ANCHOR = { lat: 31.23, lng: 121.47 }

function degToRad(deg: number): number {
  return (deg * Math.PI) / 180
}

function projectPoint(
  lat: number,
  lng: number,
  yaw: number,
  pitch: number,
  radius: number,
  cx: number,
  cy: number
): { x: number; y: number; z: number; visible: boolean } {
  const phi = degToRad(lat)
  const lam = degToRad(lng) + yaw

  const cosPhi = Math.cos(phi)
  const x0 = cosPhi * Math.sin(lam)
  const y0 = Math.sin(phi)
  const z0 = cosPhi * Math.cos(lam)

  const cosP = Math.cos(pitch)
  const sinP = Math.sin(pitch)
  const y1 = y0 * cosP - z0 * sinP
  const z1 = y0 * sinP + z0 * cosP

  return {
    x: cx + x0 * radius,
    y: cy - y1 * radius,
    z: z1,
    visible: z1 >= 0,
  }
}

function interpolateGreatCircle(
  lat1: number,
  lng1: number,
  lat2: number,
  lng2: number,
  steps: number
): Array<{ lat: number; lng: number }> {
  const p1 = degToRad(lat1)
  const l1 = degToRad(lng1)
  const p2 = degToRad(lat2)
  const l2 = degToRad(lng2)

  const v1 = [Math.cos(p1) * Math.cos(l1), Math.cos(p1) * Math.sin(l1), Math.sin(p1)]
  const v2 = [Math.cos(p2) * Math.cos(l2), Math.cos(p2) * Math.sin(l2), Math.sin(p2)]
  const dot = Math.max(-1, Math.min(1, v1[0] * v2[0] + v1[1] * v2[1] + v1[2] * v2[2]))
  const omega = Math.acos(dot)
  const sinO = Math.sin(omega)

  const pts: Array<{ lat: number; lng: number }> = []
  for (let i = 0; i <= steps; i++) {
    const t = i / steps
    let x: number, y: number, z: number
    if (sinO < 1e-4) {
      x = v1[0] + (v2[0] - v1[0]) * t
      y = v1[1] + (v2[1] - v1[1]) * t
      z = v1[2] + (v2[2] - v1[2]) * t
    } else {
      const a = Math.sin((1 - t) * omega) / sinO
      const b = Math.sin(t * omega) / sinO
      x = a * v1[0] + b * v2[0]
      y = a * v1[1] + b * v2[1]
      z = a * v1[2] + b * v2[2]
    }
    pts.push({
      lat: (Math.atan2(z, Math.sqrt(x * x + y * y)) * 180) / Math.PI,
      lng: (Math.atan2(y, x) * 180) / Math.PI,
    })
  }
  return pts
}

export function ProbeGlobe({
  servers,
  edges,
  selectedServerId,
  onSelectServer,
  className = '',
  height = 360,
}: ProbeGlobeProps) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const rotRef = useRef({ yaw: -1.9, pitch: 0.42 })
  const dragRef = useRef<{ active: boolean; x: number; y: number; yaw: number; pitch: number; moved: boolean }>({
    active: false,
    x: 0,
    y: 0,
    yaw: -1.9,
    pitch: 0.42,
    moved: false,
  })
  const projectedRef = useRef<Array<{ server: PublicProbeServer; x: number; y: number }>>([])
  const [hovered, setHovered] = useState<{ server: PublicProbeServer; x: number; y: number } | null>(null)
  const hoverPauseRef = useRef(false)

  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return

    let rafId = 0
    let lastTs = performance.now()
    let pulse = 0

    const resize = () => {
      const rect = canvas.getBoundingClientRect()
      const dpr = Math.min(window.devicePixelRatio || 1, 2)
      canvas.width = Math.max(1, Math.round(rect.width * dpr))
      canvas.height = Math.max(1, Math.round(rect.height * dpr))
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
    }

    resize()
    const ro = new ResizeObserver(resize)
    ro.observe(canvas)

    const render = (ts: number) => {
      const dt = Math.min(0.05, (ts - lastTs) / 1000)
      lastTs = ts
      pulse += dt

      if (!dragRef.current.active && !hoverPauseRef.current) {
        rotRef.current.yaw += dt * 0.14
      }

      const rect = canvas.getBoundingClientRect()
      const w = rect.width
      const h = rect.height
      const cx = w / 2
      const cy = h / 2
      const radius = Math.max(70, Math.min(w, h) * 0.42)
      const { yaw, pitch } = rotRef.current

      ctx.clearRect(0, 0, w, h)

      // Outer atmospheric glow
      const glow = ctx.createRadialGradient(cx, cy, radius * 0.85, cx, cy, radius * 1.24)
      glow.addColorStop(0, 'rgba(56, 189, 248, 0.22)')
      glow.addColorStop(0.55, 'rgba(14, 165, 233, 0.08)')
      glow.addColorStop(1, 'rgba(14, 165, 233, 0)')
      ctx.fillStyle = glow
      ctx.beginPath()
      ctx.arc(cx, cy, radius * 1.24, 0, Math.PI * 2)
      ctx.fill()

      // Sphere body
      const sphereGrad = ctx.createRadialGradient(
        cx - radius * 0.35,
        cy - radius * 0.35,
        radius * 0.1,
        cx,
        cy,
        radius
      )
      sphereGrad.addColorStop(0, '#1e293b')
      sphereGrad.addColorStop(0.6, '#0f172a')
      sphereGrad.addColorStop(1, '#020617')
      ctx.fillStyle = sphereGrad
      ctx.beginPath()
      ctx.arc(cx, cy, radius, 0, Math.PI * 2)
      ctx.fill()

      ctx.save()
      ctx.beginPath()
      ctx.arc(cx, cy, radius, 0, Math.PI * 2)
      ctx.clip()

      // Latitude / Longitude graticule
      ctx.strokeStyle = 'rgba(148, 163, 184, 0.14)'
      ctx.lineWidth = 0.8
      for (let lat = -60; lat <= 60; lat += 30) {
        ctx.beginPath()
        let started = false
        for (let lng = -180; lng <= 180; lng += 6) {
          const p = projectPoint(lat, lng, yaw, pitch, radius, cx, cy)
          if (p.visible) {
            if (!started) {
              ctx.moveTo(p.x, p.y)
              started = true
            } else {
              ctx.lineTo(p.x, p.y)
            }
          } else {
            started = false
          }
        }
        ctx.stroke()
      }
      for (let lng = -180; lng < 180; lng += 30) {
        ctx.beginPath()
        let started = false
        for (let lat = -84; lat <= 84; lat += 6) {
          const p = projectPoint(lat, lng, yaw, pitch, radius, cx, cy)
          if (p.visible) {
            if (!started) {
              ctx.moveTo(p.x, p.y)
              started = true
            } else {
              ctx.lineTo(p.x, p.y)
            }
          } else {
            started = false
          }
        }
        ctx.stroke()
      }

      // Stylized continent polygons
      ctx.fillStyle = 'rgba(56, 189, 248, 0.12)'
      ctx.strokeStyle = 'rgba(125, 211, 252, 0.34)'
      ctx.lineWidth = 1
      for (const poly of CONTINENTS) {
        ctx.beginPath()
        let started = false
        for (const [lng, lat] of poly) {
          const p = projectPoint(lat, lng, yaw, pitch, radius, cx, cy)
          if (p.visible) {
            if (!started) {
              ctx.moveTo(p.x, p.y)
              started = true
            } else {
              ctx.lineTo(p.x, p.y)
            }
          } else {
            started = false
          }
        }
        ctx.closePath()
        ctx.fill()
        ctx.stroke()
      }

      // Cross-ocean arcs from China anchor to servers (or topology edges)
      const serverById = new Map<number, PublicProbeServer>()
      for (const srv of servers) serverById.set(srv.id, srv)

      const drawArc = (
        lat1: number,
        lng1: number,
        lat2: number,
        lng2: number,
        color: string,
        packetPhase: number
      ) => {
        const pts = interpolateGreatCircle(lat1, lng1, lat2, lng2, 36)
        ctx.strokeStyle = color
        ctx.lineWidth = 1.4
        ctx.beginPath()
        let started = false
        const liftedPts: Array<{ x: number; y: number; visible: boolean }> = []
        for (let i = 0; i < pts.length; i++) {
          const t = i / (pts.length - 1)
          const lift = 1 + Math.sin(Math.PI * t) * 0.16
          const p = projectPoint(pts[i].lat, pts[i].lng, yaw, pitch, radius * lift, cx, cy)
          liftedPts.push(p)
          if (p.visible) {
            if (!started) {
              ctx.moveTo(p.x, p.y)
              started = true
            } else {
              ctx.lineTo(p.x, p.y)
            }
          } else {
            started = false
          }
        }
        ctx.stroke()

        const dotIdx = Math.floor(((pulse * 0.35 + packetPhase) % 1) * (liftedPts.length - 1))
        const dp = liftedPts[dotIdx]
        if (dp && dp.visible) {
          ctx.fillStyle = '#fef08a'
          ctx.beginPath()
          ctx.arc(dp.x, dp.y, 2.2, 0, Math.PI * 2)
          ctx.fill()
        }
      }

      if (edges && edges.length > 0) {
        edges.forEach((edge, idx) => {
          const srcId = Number(edge.source_id.replace('srv-', ''))
          const dstId = Number(edge.target_id.replace('srv-', ''))
          const src = edge.source_id === 'anchor-cn' ? CN_ANCHOR : serverById.get(srcId)
          const dst = edge.target_id === 'anchor-cn' ? CN_ANCHOR : serverById.get(dstId)
          if (!src || !dst) return
          const col =
            edge.health === 'critical'
              ? 'rgba(244, 63, 94, 0.72)'
              : edge.health === 'degraded'
                ? 'rgba(245, 158, 11, 0.65)'
                : edge.health === 'offline'
                  ? 'rgba(100, 116, 139, 0.35)'
                  : 'rgba(52, 211, 153, 0.58)'
          drawArc(src.lat, src.lng, dst.lat, dst.lng, col, idx * 0.19)
        })
      } else {
        servers.forEach((srv, idx) => {
          if (Math.abs(srv.lat - CN_ANCHOR.lat) < 2 && Math.abs(srv.lng - CN_ANCHOR.lng) < 2) return
          const col = srv.online ? 'rgba(56, 189, 248, 0.5)' : 'rgba(100, 116, 139, 0.3)'
          drawArc(CN_ANCHOR.lat, CN_ANCHOR.lng, srv.lat, srv.lng, col, idx * 0.23)
        })
      }

      // CN Anchor point
      const anchorPt = projectPoint(CN_ANCHOR.lat, CN_ANCHOR.lng, yaw, pitch, radius, cx, cy)
      if (anchorPt.visible) {
        ctx.fillStyle = '#38bdf8'
        ctx.beginPath()
        ctx.arc(anchorPt.x, anchorPt.y, 3.2, 0, Math.PI * 2)
        ctx.fill()
      }

      // Server markers
      const projected: Array<{ server: PublicProbeServer; x: number; y: number }> = []
      for (const srv of servers) {
        const p = projectPoint(srv.lat, srv.lng, yaw, pitch, radius, cx, cy)
        if (!p.visible) continue
        projected.push({ server: srv, x: p.x, y: p.y })

        const isSelected = selectedServerId === srv.id
        const color = !srv.online
          ? '#94a3b8'
          : srv.cpu_pct >= 85
            ? '#f43f5e'
            : srv.cpu_pct >= 65
              ? '#f59e0b'
              : '#10b981'

        if (srv.online) {
          const ringR = 5 + ((pulse * 8 + srv.id) % 10)
          const ringA = Math.max(0, 0.65 - (ringR - 5) / 10)
          ctx.strokeStyle = color
          ctx.globalAlpha = ringA
          ctx.lineWidth = 1.5
          ctx.beginPath()
          ctx.arc(p.x, p.y, ringR, 0, Math.PI * 2)
          ctx.stroke()
          ctx.globalAlpha = 1
        }

        ctx.fillStyle = color
        ctx.beginPath()
        ctx.arc(p.x, p.y, isSelected ? 6 : 4.2, 0, Math.PI * 2)
        ctx.fill()
        ctx.strokeStyle = isSelected ? '#ffffff' : 'rgba(15, 23, 42, 0.9)'
        ctx.lineWidth = isSelected ? 2 : 1.2
        ctx.stroke()

        ctx.fillStyle = 'rgba(241, 245, 249, 0.92)'
        ctx.font = '500 11px ui-sans-serif, system-ui, sans-serif'
        ctx.fillText(srv.region || srv.name.slice(0, 4), p.x + 8, p.y + 4)
      }
      projectedRef.current = projected

      ctx.restore()

      // Rim highlight
      ctx.strokeStyle = 'rgba(125, 211, 252, 0.35)'
      ctx.lineWidth = 1.2
      ctx.beginPath()
      ctx.arc(cx, cy, radius, 0, Math.PI * 2)
      ctx.stroke()

      rafId = requestAnimationFrame(render)
    }

    rafId = requestAnimationFrame(render)
    return () => {
      cancelAnimationFrame(rafId)
      ro.disconnect()
    }
  }, [servers, edges, selectedServerId])

  const findNearest = (clientX: number, clientY: number) => {
    const canvas = canvasRef.current
    if (!canvas) return null
    const rect = canvas.getBoundingClientRect()
    const x = clientX - rect.left
    const y = clientY - rect.top
    let best: { server: PublicProbeServer; x: number; y: number } | null = null
    let bestDist = 18
    for (const item of projectedRef.current) {
      const d = Math.hypot(item.x - x, item.y - y)
      if (d < bestDist) {
        bestDist = d
        best = item
      }
    }
    return best
  }

  return (
    <div
      className={`relative overflow-hidden rounded-xl border border-slate-800/80 bg-gradient-to-br from-slate-950 via-slate-900 to-slate-950 ${className}`}
      style={{ height }}
      onPointerEnter={() => {
        hoverPauseRef.current = true
      }}
      onPointerLeave={() => {
        hoverPauseRef.current = false
        dragRef.current.active = false
        setHovered(null)
      }}
    >
      <canvas
        ref={canvasRef}
        className='h-full w-full cursor-grab touch-none active:cursor-grabbing'
        onPointerDown={(e) => {
          dragRef.current = {
            active: true,
            x: e.clientX,
            y: e.clientY,
            yaw: rotRef.current.yaw,
            pitch: rotRef.current.pitch,
            moved: false,
          }
          e.currentTarget.setPointerCapture(e.pointerId)
        }}
        onPointerMove={(e) => {
          if (dragRef.current.active) {
            const dx = e.clientX - dragRef.current.x
            const dy = e.clientY - dragRef.current.y
            if (Math.hypot(dx, dy) > 3) dragRef.current.moved = true
            rotRef.current.yaw = dragRef.current.yaw + dx * 0.008
            rotRef.current.pitch = Math.max(-1.05, Math.min(1.05, dragRef.current.pitch + dy * 0.008))
            setHovered(null)
            return
          }
          setHovered(findNearest(e.clientX, e.clientY))
        }}
        onPointerUp={(e) => {
          const wasClick = !dragRef.current.moved
          dragRef.current.active = false
          if (wasClick && onSelectServer) {
            const hit = findNearest(e.clientX, e.clientY)
            if (hit) onSelectServer(hit.server)
          }
        }}
      />

      <div className='pointer-events-none absolute top-3 left-3 flex items-center gap-2 rounded-full border border-slate-700/70 bg-slate-950/75 px-3 py-1 text-xs text-slate-300 backdrop-blur'>
        <span className='inline-block size-2 animate-pulse rounded-full bg-emerald-400' />
        <span>拖拽旋转 · 点击节点查看曲线</span>
      </div>

      {hovered ? (
        <div
          className='pointer-events-none absolute z-10 min-w-[168px] -translate-x-1/2 -translate-y-full rounded-lg border border-sky-400/30 bg-slate-950/90 px-3 py-2 text-xs text-slate-100 shadow-xl backdrop-blur'
          style={{ left: hovered.x, top: Math.max(12, hovered.y - 12) }}
        >
          <div className='flex items-center gap-1.5 font-semibold'>
            <span>{countryCodeToFlag(hovered.server.region)}</span>
            <span className='truncate'>{hovered.server.name}</span>
          </div>
          <div className='mt-1 grid grid-cols-2 gap-x-3 gap-y-0.5 text-[11px] text-slate-300'>
            <span>状态</span>
            <span className={hovered.server.online ? 'text-emerald-400' : 'text-slate-400'}>
              {hovered.server.online ? '在线' : '离线'}
            </span>
            <span>CPU / 内存</span>
            <span>
              {hovered.server.cpu_pct.toFixed(0)}% / {hovered.server.mem_pct.toFixed(0)}%
            </span>
            <span>流量占比</span>
            <span>{hovered.server.traffic_limit_bytes > 0 ? `${hovered.server.traffic_pct.toFixed(1)}%` : '∞'}</span>
          </div>
        </div>
      ) : null}
    </div>
  )
}
