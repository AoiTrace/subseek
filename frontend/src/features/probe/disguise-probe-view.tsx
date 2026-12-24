import { useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import { Activity, Cpu, Globe, HardDrive, Server, Wifi } from 'lucide-react'
import { countryCodeToFlag } from '@/lib/country-flag'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Progress } from '@/components/ui/progress'
import {
  fetchPublicProbeSeries,
  fetchPublicProbeServers,
  openProbeWebSocket,
} from './api'
import { ProbeGlobe } from './probe-globe'
import {
  formatByteSize,
  formatSpeed,
  formatTimeShort,
  formatUptime,
  type PublicProbeServer,
} from './types'

export interface DisguiseProbeViewProps {
  title?: string
  globeEnabled?: boolean
  probeToken?: string
  /** Invoked when admin presses Ctrl+Shift+L / Alt+Shift+L or clicks the status badge 5 times. */
  onUnlockLogin?: () => void
}

/**
 * Pure public server status monitor dashboard used when disguise_mode is active.
 * Contains zero proxy/login references on screen; supports stealth unlock shortcut.
 */
export function DisguiseProbeView({
  title = 'System Status',
  globeEnabled = true,
  probeToken,
  onUnlockLogin,
}: DisguiseProbeViewProps) {
  const [wsServers, setWsServers] = useState<PublicProbeServer[] | null>(null)
  const [wsConnected, setWsConnected] = useState(false)
  const [selectedId, setSelectedId] = useState<number | null>(null)
  const [unlockClicks, setUnlockClicks] = useState(0)

  const { data: initialData } = useQuery({
    queryKey: ['public-probe-servers', probeToken ?? ''],
    queryFn: () => fetchPublicProbeServers(probeToken),
    refetchInterval: wsConnected ? 60_000 : 15_000,
    retry: 1,
  })

  useEffect(() => {
    const close = openProbeWebSocket({
      probeToken,
      onSnapshot: (list) => setWsServers(list),
      onStatus: setWsConnected,
    })
    return close
  }, [probeToken])

  useEffect(() => {
    if (!onUnlockLogin) return
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.altKey) && e.shiftKey && e.key.toLowerCase() === 'l') {
        e.preventDefault()
        onUnlockLogin()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [onUnlockLogin])

  const servers = wsServers ?? initialData?.servers ?? []
  const activeId = selectedId && servers.some((s) => s.id === selectedId) ? selectedId : servers[0]?.id ?? 0

  const { data: series } = useQuery({
    queryKey: ['public-probe-series', activeId, probeToken ?? ''],
    queryFn: () => fetchPublicProbeSeries(activeId, '6h', probeToken),
    enabled: activeId > 0,
    refetchInterval: 60_000,
  })

  const stats = useMemo(() => {
    const online = servers.filter((s) => s.online).length
    const totalRx = servers.reduce((acc, s) => acc + s.net_rx_bps, 0)
    const totalTx = servers.reduce((acc, s) => acc + s.net_tx_bps, 0)
    const avgCpu = servers.length
      ? servers.reduce((acc, s) => acc + s.cpu_pct, 0) / servers.length
      : 0
    return { online, total: servers.length, totalRx, totalTx, avgCpu }
  }, [servers])

  const chartData = useMemo(
    () =>
      (series?.telemetry ?? []).map((p) => ({
        time: formatTimeShort(p.timestamp),
        cpu: p.cpu_pct,
        mem: p.mem_pct,
      })),
    [series]
  )

  const handleFooterClick = () => {
    if (!onUnlockLogin) return
    const next = unlockClicks + 1
    if (next >= 5) {
      setUnlockClicks(0)
      onUnlockLogin()
    } else {
      setUnlockClicks(next)
    }
  }

  return (
    <div className='min-h-svh bg-slate-950 text-slate-100'>
      <header className='border-b border-slate-800/80 bg-slate-950/85 backdrop-blur'>
        <div className='mx-auto flex max-w-7xl items-center justify-between px-4 py-4 sm:px-6'>
          <div className='flex items-center gap-3'>
            <div className='flex size-9 items-center justify-center rounded-lg border border-sky-500/30 bg-sky-500/10 text-sky-400'>
              <Activity className='size-5' />
            </div>
            <div>
              <h1 className='text-lg font-semibold tracking-tight'>{title}</h1>
              <p className='text-xs text-slate-400'>Global Infrastructure Telemetry</p>
            </div>
          </div>
          <Badge className={wsConnected ? 'border-emerald-500/30 bg-emerald-500/15 text-emerald-300' : 'border-slate-700 bg-slate-800 text-slate-300'}>
            <Wifi className='mr-1 size-3' />
            {wsConnected ? 'LIVE' : 'SYNC'}
          </Badge>
        </div>
      </header>

      <main className='mx-auto max-w-7xl space-y-6 px-4 py-6 sm:px-6'>
        {/* Summary KPI Strip */}
        <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
          <Card className='border-slate-800 bg-slate-900/70 text-slate-100'>
            <CardContent className='flex items-center justify-between p-4'>
              <div>
                <p className='text-xs text-slate-400'>Nodes Online</p>
                <p className='mt-1 font-mono text-2xl font-bold'>
                  {stats.online} / {stats.total}
                </p>
              </div>
              <Server className='size-8 text-emerald-400/70' />
            </CardContent>
          </Card>
          <Card className='border-slate-800 bg-slate-900/70 text-slate-100'>
            <CardContent className='flex items-center justify-between p-4'>
              <div>
                <p className='text-xs text-slate-400'>Avg CPU Load</p>
                <p className='mt-1 font-mono text-2xl font-bold'>{stats.avgCpu.toFixed(1)}%</p>
              </div>
              <Cpu className='size-8 text-sky-400/70' />
            </CardContent>
          </Card>
          <Card className='border-slate-800 bg-slate-900/70 text-slate-100'>
            <CardContent className='flex items-center justify-between p-4'>
              <div>
                <p className='text-xs text-slate-400'>Inbound Rate</p>
                <p className='mt-1 font-mono text-2xl font-bold'>{formatSpeed(stats.totalRx)}</p>
              </div>
              <Globe className='size-8 text-indigo-400/70' />
            </CardContent>
          </Card>
          <Card className='border-slate-800 bg-slate-900/70 text-slate-100'>
            <CardContent className='flex items-center justify-between p-4'>
              <div>
                <p className='text-xs text-slate-400'>Outbound Rate</p>
                <p className='mt-1 font-mono text-2xl font-bold'>{formatSpeed(stats.totalTx)}</p>
              </div>
              <HardDrive className='size-8 text-amber-400/70' />
            </CardContent>
          </Card>
        </div>

        {/* Globe + Active Node Series */}
        <div className='grid gap-6 lg:grid-cols-5'>
          {globeEnabled ? (
            <div className='lg:col-span-3'>
              <ProbeGlobe
                servers={servers}
                selectedServerId={activeId}
                onSelectServer={(srv) => setSelectedId(srv.id)}
                height={320}
              />
            </div>
          ) : null}
          <Card className={`border-slate-800 bg-slate-900/70 text-slate-100 ${globeEnabled ? 'lg:col-span-2' : 'lg:col-span-5'}`}>
            <CardHeader className='pb-2'>
              <CardTitle className='text-sm text-slate-200'>
                {servers.find((s) => s.id === activeId)?.name ?? 'Node Telemetry'} · 6h
              </CardTitle>
            </CardHeader>
            <CardContent className='h-64'>
              {chartData.length === 0 ? (
                <div className='flex h-full items-center justify-center text-xs text-slate-500'>
                  No telemetry samples yet
                </div>
              ) : (
                <ResponsiveContainer width='100%' height='100%'>
                  <AreaChart data={chartData}>
                    <CartesianGrid stroke='#1e293b' strokeDasharray='3 3' />
                    <XAxis dataKey='time' stroke='#64748b' fontSize={10} />
                    <YAxis stroke='#64748b' fontSize={10} domain={[0, 100]} unit='%' />
                    <Tooltip contentStyle={{ background: '#0f172a', border: '1px solid #334155', fontSize: 12 }} />
                    <Area type='monotone' dataKey='cpu' name='CPU %' stroke='#38bdf8' fill='#38bdf8' fillOpacity={0.2} />
                    <Area type='monotone' dataKey='mem' name='MEM %' stroke='#a78bfa' fill='#a78bfa' fillOpacity={0.18} />
                  </AreaChart>
                </ResponsiveContainer>
              )}
            </CardContent>
          </Card>
        </div>

        {/* Server Status Grid */}
        <div className='grid gap-4 md:grid-cols-2 xl:grid-cols-3'>
          {servers.map((srv) => (
            <button
              key={srv.id}
              type='button'
              onClick={() => setSelectedId(srv.id)}
              className={`rounded-xl border p-4 text-left transition ${
                srv.id === activeId
                  ? 'border-sky-500/60 bg-slate-900'
                  : 'border-slate-800 bg-slate-900/60 hover:border-slate-700'
              }`}
            >
              <div className='flex items-center justify-between gap-2'>
                <div className='flex min-w-0 items-center gap-2'>
                  <span className={`size-2 shrink-0 rounded-full ${srv.online ? 'bg-emerald-400' : 'bg-slate-500'}`} />
                  <span>{countryCodeToFlag(srv.region)}</span>
                  <span className='truncate font-medium'>{srv.name}</span>
                </div>
                <span className='shrink-0 font-mono text-[11px] text-slate-400'>
                  {formatUptime(srv.uptime_sec)}
                </span>
              </div>
              <div className='mt-3 space-y-2 text-xs text-slate-300'>
                <div className='flex justify-between'>
                  <span>CPU</span>
                  <span className='font-mono'>{srv.cpu_pct.toFixed(1)}%</span>
                </div>
                <Progress value={srv.cpu_pct} className='h-1 bg-slate-800' />
                <div className='flex justify-between'>
                  <span>Memory</span>
                  <span className='font-mono'>{srv.mem_pct.toFixed(1)}%</span>
                </div>
                <Progress value={srv.mem_pct} className='h-1 bg-slate-800' />
                <div className='flex items-center justify-between pt-1 font-mono text-[11px] text-slate-400'>
                  <span>↓ {formatSpeed(srv.net_rx_bps)}</span>
                  <span>↑ {formatSpeed(srv.net_tx_bps)}</span>
                  <span>{srv.traffic_limit_bytes > 0 ? `${formatByteSize(srv.traffic_used_bytes)}` : '∞'}</span>
                </div>
              </div>
            </button>
          ))}
        </div>
      </main>

      <footer className='mt-8 border-t border-slate-800/70 py-5 text-center text-xs text-slate-500'>
        <button type='button' onClick={handleFooterClick} className='cursor-default select-none'>
          All systems operational · Telemetry v2.0
        </button>
      </footer>
    </div>
  )
}
