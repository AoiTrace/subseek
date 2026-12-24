import { useMemo, useState } from 'react'
import { AlertTriangle, RefreshCw, Search, ShieldCheck } from 'lucide-react'
import { countryCodeToFlag } from '@/lib/country-flag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import type {
  MediaUnlockRecord,
  PublicProbeServer,
  UnlockCategory,
  UnlockItemSpec,
} from './types'

interface ProbeUnlockMatrixProps {
  servers: PublicProbeServer[]
  catalog: UnlockItemSpec[]
  unlocks: MediaUnlockRecord[]
  running?: boolean
  onRunUnlockCheck: (serverId: number) => void
}

const CATEGORY_TABS: Array<{ key: 'all' | UnlockCategory; label: string }> = [
  { key: 'all', label: '全部 (24)' },
  { key: 'streaming', label: '流媒体 (12)' },
  { key: 'ai', label: 'AI 平台 (8)' },
  { key: 'social_exchange', label: '社媒与交易 (4)' },
]

function renderStatusBadge(rec?: MediaUnlockRecord, declaredRegion?: string) {
  if (!rec) {
    return <span className='text-muted-foreground text-xs'>未检测</span>
  }
  const drift =
    rec.status === 'yes' &&
    declaredRegion &&
    rec.region &&
    declaredRegion.length === 2 &&
    rec.region.length === 2 &&
    declaredRegion.toUpperCase() !== rec.region.toUpperCase()
  const dropped = rec.prev_status === 'yes' && (rec.status === 'no' || rec.status === 'unknown')
  const flag = rec.region && rec.region.length === 2 ? countryCodeToFlag(rec.region) : ''

  if (rec.status === 'yes') {
    return (
      <div className='inline-flex items-center gap-1'>
        <Badge className='border-emerald-500/30 bg-emerald-500/15 text-emerald-700 hover:bg-emerald-500/20 dark:text-emerald-300'>
          {flag ? <span>{flag}</span> : null}
          <span>{rec.region || 'YES'}</span>
        </Badge>
        {drift ? (
          <span title={`区域漂移：服务器标注 ${declaredRegion}，实际解锁 ${rec.region}`}>
            <AlertTriangle className='size-3.5 text-amber-500' />
          </span>
        ) : null}
      </div>
    )
  }
  if (rec.status === 'partial') {
    return (
      <Badge className='border-amber-500/30 bg-amber-500/15 text-amber-700 hover:bg-amber-500/20 dark:text-amber-300'>
        部分 {rec.region ? `· ${rec.region}` : ''}
      </Badge>
    )
  }
  if (rec.status === 'no') {
    return (
      <div className='inline-flex items-center gap-1'>
        <Badge className='border-rose-500/30 bg-rose-500/15 text-rose-700 hover:bg-rose-500/20 dark:text-rose-300'>
          不支持
        </Badge>
        {dropped ? (
          <span title='较上次检测发生解锁掉线'>
            <AlertTriangle className='size-3.5 text-rose-500' />
          </span>
        ) : null}
      </div>
    )
  }
  return <Badge variant='outline'>未知</Badge>
}

export function ProbeUnlockMatrix({
  servers,
  catalog,
  unlocks,
  running = false,
  onRunUnlockCheck,
}: ProbeUnlockMatrixProps) {
  const [category, setCategory] = useState<'all' | UnlockCategory>('all')
  const [search, setSearch] = useState('')

  const unlockMap = useMemo(() => {
    const map = new Map<string, MediaUnlockRecord>()
    for (const u of unlocks) {
      map.set(`${u.server_id}:${u.item_id}`, u)
    }
    return map
  }, [unlocks])

  const filteredItems = useMemo(() => {
    const q = search.trim().toLowerCase()
    return catalog.filter((it) => {
      if (category !== 'all' && it.category !== category) return false
      if (q && !it.name.toLowerCase().includes(q) && !it.id.toLowerCase().includes(q)) return false
      return true
    })
  }, [catalog, category, search])

  return (
    <Card>
      <CardHeader className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between'>
        <div>
          <CardTitle className='flex items-center gap-2 text-lg'>
            <ShieldCheck className='text-primary size-5' />
            24 项流媒体 / AI / 交易所解锁矩阵
          </CardTitle>
          <CardDescription>
            自动识别地区旗帜、区域漂移（黄色预警）与解锁掉线（红色预警），支持单服或全服按需重测。
          </CardDescription>
        </div>
        <Button size='sm' onClick={() => onRunUnlockCheck(0)} disabled={running}>
          <RefreshCw className={`mr-1.5 size-4 ${running ? 'animate-spin' : ''}`} />
          全服重测解锁
        </Button>
      </CardHeader>
      <CardContent className='space-y-4'>
        <div className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between'>
          <div className='flex flex-wrap gap-1.5'>
            {CATEGORY_TABS.map((tab) => (
              <Button
                key={tab.key}
                type='button'
                size='sm'
                variant={category === tab.key ? 'default' : 'outline'}
                onClick={() => setCategory(tab.key)}
              >
                {tab.label}
              </Button>
            ))}
          </div>
          <div className='relative w-full sm:w-56'>
            <Search className='text-muted-foreground absolute top-2.5 left-2.5 size-4' />
            <Input
              className='h-9 pl-8'
              placeholder='搜索平台名…'
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
          </div>
        </div>

        <div className='overflow-x-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className='bg-background sticky left-0 z-10 min-w-[160px]'>平台</TableHead>
                {servers.map((srv) => (
                  <TableHead key={srv.id} className='min-w-[130px] text-center'>
                    <div className='flex flex-col items-center gap-1'>
                      <span className='inline-flex items-center gap-1 font-medium'>
                        <span>{countryCodeToFlag(srv.region)}</span>
                        <span className='max-w-[96px] truncate'>{srv.name}</span>
                      </span>
                      <Button
                        type='button'
                        variant='ghost'
                        size='sm'
                        className='h-6 px-1.5 text-[11px]'
                        disabled={running}
                        onClick={() => onRunUnlockCheck(srv.id)}
                      >
                        重测
                      </Button>
                    </div>
                  </TableHead>
                ))}
              </TableRow>
            </TableHeader>
            <TableBody>
              {filteredItems.map((item) => (
                <TableRow key={item.id}>
                  <TableCell className='bg-background sticky left-0 z-10 font-medium'>
                    <div className='flex flex-col'>
                      <span>{item.name}</span>
                      <span className='text-muted-foreground text-[11px]'>
                        {item.category === 'streaming'
                          ? '流媒体'
                          : item.category === 'ai'
                            ? 'AI 平台'
                            : '社媒与交易'}
                      </span>
                    </div>
                  </TableCell>
                  {servers.map((srv) => {
                    const rec = unlockMap.get(`${srv.id}:${item.id}`)
                    return (
                      <TableCell key={srv.id} className='text-center'>
                        <div className='flex flex-col items-center gap-0.5'>
                          {renderStatusBadge(rec, srv.region)}
                          {rec && rec.latency_ms > 0 ? (
                            <span className='text-muted-foreground font-mono text-[10px]'>
                              {rec.latency_ms}ms
                            </span>
                          ) : null}
                        </div>
                      </TableCell>
                    )
                  })}
                </TableRow>
              ))}
              {servers.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={2} className='text-muted-foreground py-8 text-center'>
                    暂无受控服务器数据
                  </TableCell>
                </TableRow>
              ) : null}
            </TableBody>
          </Table>
        </div>
      </CardContent>
    </Card>
  )
}
