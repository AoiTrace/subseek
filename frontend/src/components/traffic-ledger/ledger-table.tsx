import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Download } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  downloadLedgerCSV,
  formatBps,
  formatBytes,
  queryAdminLedger,
  queryUserLedger,
} from '@/lib/subseek-api'
import type { LedgerDimension, ServerRecord } from '@/lib/subseek-types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'

interface LedgerTableProps {
  isAdmin: boolean
  startDate: string
  endDate: string
  onStartDateChange: (val: string) => void
  onEndDateChange: (val: string) => void
  servers: ServerRecord[]
  selectedServerId?: number
  onServerIdChange: (val?: number) => void
}

const ALL_DIMENSIONS: Array<{ id: LedgerDimension; label: string; adminOnly?: boolean }> = [
  { id: 'server', label: '1. 按服务器' },
  { id: 'user', label: '2. 按用户/套餐' },
  { id: 'node', label: '3. 按入站节点' },
  { id: 'ip', label: '4. 连接 IP + 归属地' },
  { id: 'peak_speed', label: '5. 按网速峰值' },
  { id: 'forward', label: '6. 按转发规则' },
  { id: 'hop_chain', label: '7. 逐跳转发链' },
  { id: 'unattributed', label: '8. 未归属网卡差额', adminOnly: true },
]

export function LedgerTable({
  isAdmin,
  startDate,
  endDate,
  onStartDateChange,
  onEndDateChange,
  servers,
  selectedServerId,
  onServerIdChange,
}: LedgerTableProps) {
  const dimensions = isAdmin
    ? ALL_DIMENSIONS
    : ALL_DIMENSIONS.filter((d) => !d.adminOnly)
  const [dimension, setDimension] = useState<LedgerDimension>(isAdmin ? 'server' : 'user')
  const [usernameFilter, setUsernameFilter] = useState('')
  const [page, setPage] = useState(1)
  const [exporting, setExporting] = useState(false)
  const pageSize = 20

  const filter = {
    dimension,
    start_date: startDate || undefined,
    end_date: endDate || undefined,
    server_id: selectedServerId,
    username: isAdmin && usernameFilter.trim() ? usernameFilter.trim() : undefined,
    page,
    page_size: pageSize,
  }

  const { data, isLoading } = useQuery({
    queryKey: ['traffic-ledger', isAdmin ? 'admin' : 'user', filter],
    queryFn: () => (isAdmin ? queryAdminLedger(filter) : queryUserLedger(filter)),
  })

  const handleExport = async () => {
    setExporting(true)
    try {
      await downloadLedgerCSV(filter, isAdmin)
      toast.success('CSV 已开始下载')
    } catch (err) {
      handleServerError(err)
    } finally {
      setExporting(false)
    }
  }

  const rows = data?.rows ?? []
  const total = data?.total ?? 0
  const totalPages = Math.max(1, Math.ceil(total / pageSize))

  return (
    <Card>
      <CardHeader className='space-y-3'>
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <CardTitle className='text-base'>
            {isAdmin ? '8 维日账本明细' : '个人流量日账本'}
          </CardTitle>
          <Button size='sm' variant='outline' disabled={exporting} onClick={() => void handleExport()}>
            <Download className='mr-1.5 size-4' />
            {exporting ? '导出中...' : '导出安全 CSV'}
          </Button>
        </div>

        <Tabs
          value={dimension}
          onValueChange={(v) => {
            setDimension(v as LedgerDimension)
            setPage(1)
          }}
        >
          <TabsList className='flex h-auto flex-wrap justify-start gap-1'>
            {dimensions.map((d) => (
              <TabsTrigger key={d.id} value={d.id} className='text-xs'>
                {d.label}
              </TabsTrigger>
            ))}
          </TabsList>
        </Tabs>

        <div className='flex flex-wrap items-center gap-2'>
          <Input
            type='date'
            value={startDate}
            onChange={(e) => {
              onStartDateChange(e.target.value)
              setPage(1)
            }}
            className='w-40'
          />
          <span className='text-muted-foreground text-xs'>至</span>
          <Input
            type='date'
            value={endDate}
            onChange={(e) => {
              onEndDateChange(e.target.value)
              setPage(1)
            }}
            className='w-40'
          />
          {isAdmin && (
            <>
              <Select
                value={selectedServerId ? String(selectedServerId) : 'all'}
                onValueChange={(v) => {
                  onServerIdChange(v === 'all' ? undefined : Number(v))
                  setPage(1)
                }}
              >
                <SelectTrigger className='w-44'>
                  <SelectValue placeholder='全部服务器' />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='all'>全部服务器</SelectItem>
                  {servers.map((s) => (
                    <SelectItem key={s.id} value={String(s.id)}>
                      {s.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <Input
                placeholder='按用户名筛选'
                value={usernameFilter}
                onChange={(e) => {
                  setUsernameFilter(e.target.value)
                  setPage(1)
                }}
                className='w-40'
              />
            </>
          )}
        </div>
      </CardHeader>

      <CardContent className='space-y-3'>
        <div className='overflow-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>日期</TableHead>
                {dimension === 'server' && <TableHead>服务器</TableHead>}
                {dimension === 'user' && <TableHead>用户 / 套餐实例</TableHead>}
                {dimension === 'node' && <TableHead>服务器 / 入站节点</TableHead>}
                {dimension === 'ip' && (
                  <>
                    <TableHead>客户端 IP</TableHead>
                    <TableHead>ip2region 归属地</TableHead>
                    <TableHead>连接数</TableHead>
                  </>
                )}
                {dimension === 'peak_speed' && (
                  <>
                    <TableHead>用户 / 服务器</TableHead>
                    <TableHead>上行峰值</TableHead>
                    <TableHead>下行峰值</TableHead>
                  </>
                )}
                {dimension === 'forward' && <TableHead>转发规则链 ID</TableHead>}
                {dimension === 'hop_chain' && (
                  <>
                    <TableHead>用户 / IP</TableHead>
                    <TableHead>跳序 / 目标服务器</TableHead>
                  </>
                )}
                {dimension === 'unattributed' ? (
                  <>
                    <TableHead>服务器</TableHead>
                    <TableHead>Xray 合计</TableHead>
                    <TableHead>网卡合计</TableHead>
                    <TableHead>未归属差额 / 占比</TableHead>
                  </>
                ) : (
                  <>
                    <TableHead>上行</TableHead>
                    <TableHead>下行</TableHead>
                    <TableHead>计费流量</TableHead>
                  </>
                )}
              </TableRow>
            </TableHeader>
            <TableBody>
              {isLoading ? (
                <TableRow>
                  <TableCell colSpan={7} className='text-muted-foreground py-8 text-center'>
                    加载账本数据中...
                  </TableCell>
                </TableRow>
              ) : rows.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={7} className='text-muted-foreground py-8 text-center'>
                    当前筛选条件下无账本记录。
                  </TableCell>
                </TableRow>
              ) : (
                rows.map((row, idx) => (
                  <TableRow key={`${row.ledger_date}-${idx}`}>
                    <TableCell className='whitespace-nowrap font-mono text-xs'>
                      {row.ledger_date || '—'}
                    </TableCell>
                    {dimension === 'server' && (
                      <TableCell>{row.server_name || `#${row.server_id ?? 0}`}</TableCell>
                    )}
                    {dimension === 'user' && (
                      <TableCell>
                        <div className='font-medium'>{row.username || '—'}</div>
                        {row.user_package_id ? (
                          <span className='text-muted-foreground text-xs'>
                            实例 #{row.user_package_id}
                          </span>
                        ) : null}
                      </TableCell>
                    )}
                    {dimension === 'node' && (
                      <TableCell>
                        <div className='text-sm'>{row.server_name || `#${row.server_id ?? 0}`}</div>
                        <div className='text-muted-foreground font-mono text-xs'>
                          {row.inbound_tag || `#${row.inbound_id ?? 0}`}
                        </div>
                      </TableCell>
                    )}
                    {dimension === 'ip' && (
                      <>
                        <TableCell className='font-mono text-xs'>{row.client_ip || '—'}</TableCell>
                        <TableCell className='text-xs'>{row.ip_region || '未知'}</TableCell>
                        <TableCell className='text-xs'>{row.conn_count ?? 0}</TableCell>
                      </>
                    )}
                    {dimension === 'peak_speed' && (
                      <>
                        <TableCell className='text-xs'>
                          {row.username || '—'} / {row.server_name || `#${row.server_id ?? 0}`}
                        </TableCell>
                        <TableCell className='font-mono text-xs'>
                          {formatBps(row.peak_up_bps ?? 0)}
                        </TableCell>
                        <TableCell className='font-mono text-xs'>
                          {formatBps(row.peak_down_bps ?? 0)}
                        </TableCell>
                      </>
                    )}
                    {dimension === 'forward' && (
                      <TableCell className='font-mono text-xs'>
                        {row.forward_chain_id || 'direct'}
                      </TableCell>
                    )}
                    {dimension === 'hop_chain' && (
                      <>
                        <TableCell className='text-xs'>
                          {row.username || '—'} ({row.client_ip || '—'})
                        </TableCell>
                        <TableCell className='font-mono text-xs'>
                          Hop #{row.hop_index ?? 0} → 服务器 #{row.hop_server_id ?? 0}
                        </TableCell>
                      </>
                    )}
                    {dimension === 'unattributed' ? (
                      <>
                        <TableCell>{row.server_name || `#${row.server_id ?? 0}`}</TableCell>
                        <TableCell className='font-mono text-xs'>
                          {formatBytes(row.xray_total_bytes ?? 0)}
                        </TableCell>
                        <TableCell className='font-mono text-xs'>
                          {formatBytes(row.nic_total_bytes ?? 0)}
                        </TableCell>
                        <TableCell>
                          <div className='flex items-center gap-2 font-mono text-xs'>
                            <span>{formatBytes(row.unattributed_bytes ?? 0)}</span>
                            <Badge
                              variant={
                                (row.unattributed_ratio_pct ?? 0) > 15
                                  ? 'destructive'
                                  : 'secondary'
                              }
                            >
                              {(row.unattributed_ratio_pct ?? 0).toFixed(1)}%
                            </Badge>
                          </div>
                        </TableCell>
                      </>
                    ) : (
                      <>
                        <TableCell className='font-mono text-xs'>
                          {formatBytes(row.uplink_bytes)}
                        </TableCell>
                        <TableCell className='font-mono text-xs'>
                          {formatBytes(row.downlink_bytes)}
                        </TableCell>
                        <TableCell className='font-mono text-xs font-semibold'>
                          {formatBytes(row.billed_bytes)}
                        </TableCell>
                      </>
                    )}
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </div>

        <div className='flex items-center justify-between text-xs'>
          <span className='text-muted-foreground'>
            共 {total} 条记录 · 第 {page} / {totalPages} 页
          </span>
          <div className='flex gap-2'>
            <Button
              size='sm'
              variant='outline'
              disabled={page <= 1}
              onClick={() => setPage((p) => Math.max(1, p - 1))}
            >
              上一页
            </Button>
            <Button
              size='sm'
              variant='outline'
              disabled={page >= totalPages}
              onClick={() => setPage((p) => Math.min(totalPages, p + 1))}
            >
              下一页
            </Button>
          </div>
        </div>
      </CardContent>
    </Card>
  )
}
