import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Database,
  HardDrive,
  RefreshCw,
  Save,
  Sparkles,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { formatBytes } from '@/lib/subseek-api'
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
import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  getDatabaseStats,
  runDatabaseCleanup,
  updateDatabaseRetention,
  type DatabaseCleanupResult,
  type DatabaseRetentionSettings,
} from './phase3-settings-api'

interface DatabaseTabProps {
  active: boolean
}

export function DatabaseTab({ active }: DatabaseTabProps) {
  const queryClient = useQueryClient()
  const [retention, setRetention] = useState<DatabaseRetentionSettings>({
    ledger_daily_days: 180,
    traffic_records_days: 90,
    ip_hops_days: 30,
  })
  const [retentionDirty, setRetentionDirty] = useState(false)
  const [confirmCleanup, setConfirmCleanup] = useState(false)
  const [cleanupResult, setCleanupResult] =
    useState<DatabaseCleanupResult | null>(null)

  const statsQuery = useQuery({
    queryKey: ['system-database-stats'],
    queryFn: getDatabaseStats,
    enabled: active,
  })

  useEffect(() => {
    if (statsQuery.data?.retention && !retentionDirty) {
      setRetention(statsQuery.data.retention)
    }
  }, [statsQuery.data?.retention, retentionDirty])

  const saveRetentionMutation = useMutation({
    mutationFn: () => updateDatabaseRetention(retention),
    onSuccess: (saved) => {
      setRetentionDirty(false)
      setRetention(saved)
      toast.success('数据库历史保留天数已保存')
      void queryClient.invalidateQueries({
        queryKey: ['system-database-stats'],
      })
    },
    onError: handleServerError,
  })

  const cleanupMutation = useMutation({
    mutationFn: () =>
      runDatabaseCleanup({
        ledger_daily_days: retention.ledger_daily_days,
        traffic_records_days: retention.traffic_records_days,
        ip_hops_days: retention.ip_hops_days,
        clean_orphans: true,
        checkpoint: true,
      }),
    onSuccess: (res) => {
      setConfirmCleanup(false)
      setCleanupResult(res)
      toast.success(
        `清理完成：共删除 ${res.total_deleted} 条记录，WAL Checkpoint=${res.wal_checkpoint}`
      )
      void queryClient.invalidateQueries({
        queryKey: ['system-database-stats'],
      })
    },
    onError: handleServerError,
  })

  const tableEntries = useMemo(() => {
    const entries = Object.entries(statsQuery.data?.table_counts ?? {})
    entries.sort((a, b) => b[1] - a[1])
    return entries
  }, [statsQuery.data?.table_counts])

  const stats = statsQuery.data

  return (
    <div className='space-y-6'>
      {/* SQLite 文件体积与 WAL 状态 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <Database className='text-primary size-5' />
              纯 Go SQLite 存储引擎状态
            </CardTitle>
            <CardDescription className='mt-1'>
              数据库路径：
              <code className='ml-1 font-mono text-xs'>
                {stats?.db_path ?? '加载中…'}
              </code>
            </CardDescription>
          </div>
          <div className='flex flex-wrap items-center gap-2'>
            <Badge
              variant={
                stats?.journal_mode?.toLowerCase() === 'wal'
                  ? 'default'
                  : 'secondary'
              }
            >
              journal_mode={(stats?.journal_mode ?? 'wal').toUpperCase()}
            </Badge>
            <Badge variant={stats?.foreign_keys ? 'default' : 'destructive'}>
              foreign_keys={stats?.foreign_keys ? 'ON' : 'OFF'}
            </Badge>
            <Button
              type='button'
              size='sm'
              variant='outline'
              disabled={statsQuery.isFetching}
              onClick={() => void statsQuery.refetch()}
            >
              <RefreshCw
                className={`mr-1.5 size-3.5 ${statsQuery.isFetching ? 'animate-spin' : ''}`}
              />
              刷新统计
            </Button>
          </div>
        </CardHeader>
        <CardContent>
          <div className='grid grid-cols-2 gap-3 sm:grid-cols-4'>
            <div className='rounded-lg border p-3'>
              <div className='text-muted-foreground flex items-center gap-1.5 text-xs'>
                <HardDrive className='size-3.5' />
                主库文件大小
              </div>
              <div className='mt-1 text-xl font-semibold tabular-nums'>
                {formatBytes(stats?.db_size_bytes ?? 0)}
              </div>
            </div>
            <div className='rounded-lg border p-3'>
              <div className='text-muted-foreground text-xs'>WAL 文件大小</div>
              <div className='mt-1 text-xl font-semibold tabular-nums'>
                {formatBytes(stats?.wal_size_bytes ?? 0)}
              </div>
            </div>
            <div className='rounded-lg border p-3'>
              <div className='text-muted-foreground text-xs'>SHM 共享内存</div>
              <div className='mt-1 text-xl font-semibold tabular-nums'>
                {formatBytes(stats?.shm_size_bytes ?? 0)}
              </div>
            </div>
            <div className='rounded-lg border p-3'>
              <div className='text-muted-foreground text-xs'>总计占用空间</div>
              <div className='mt-1 text-xl font-semibold tabular-nums'>
                {formatBytes(stats?.total_size_bytes ?? 0)}
              </div>
            </div>
          </div>
        </CardContent>
      </Card>

      {/* 各核心表行数实时网格 */}
      <Card>
        <CardHeader className='pb-4'>
          <CardTitle className='text-base'>
            核心数据表行数实时统计 ({tableEntries.length} 张表)
          </CardTitle>
          <CardDescription>
            按当前记录行数降序排列，辅助定位增长最快的数据表。
          </CardDescription>
        </CardHeader>
        <CardContent>
          {statsQuery.isLoading ? (
            <p className='text-muted-foreground py-8 text-center text-sm'>
              正在读取 SQLite 表统计…
            </p>
          ) : tableEntries.length === 0 ? (
            <p className='text-muted-foreground py-8 text-center text-sm'>
              暂无表统计数据
            </p>
          ) : (
            <div className='grid grid-cols-1 gap-2.5 sm:grid-cols-2 lg:grid-cols-4'>
              {tableEntries.map(([tbl, count]) => (
                <div
                  key={tbl}
                  className='flex items-center justify-between rounded-lg border px-3 py-2.5'
                >
                  <span className='truncate font-mono text-xs'>{tbl}</span>
                  <Badge variant='secondary' className='ml-2 font-mono'>
                    {count.toLocaleString()}
                  </Badge>
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>

      {/* 数据保留周期 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='text-base'>历史数据保留策略</CardTitle>
            <CardDescription>
              控制 8 维日账本、流量快照与连接 IP 历史的保留天数，避免 SQLite
              体积无限膨胀。
            </CardDescription>
          </div>
          {retentionDirty && <Badge variant='secondary'>未保存变更</Badge>}
        </CardHeader>
        <CardContent className='space-y-4'>
          <div className='grid grid-cols-1 gap-4 sm:grid-cols-3'>
            <div className='space-y-1.5'>
              <Label htmlFor='ret-daily-ledger'>日账本保留天数</Label>
              <Input
                id='ret-daily-ledger'
                type='number'
                min={1}
                max={3650}
                value={retention.ledger_daily_days}
                onChange={(e) => {
                  setRetention((p) => ({
                    ...p,
                    ledger_daily_days: Math.max(1, Number(e.target.value) || 1),
                  }))
                  setRetentionDirty(true)
                }}
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='ret-snapshots'>流量快照保留天数</Label>
              <Input
                id='ret-snapshots'
                type='number'
                min={1}
                max={3650}
                value={retention.traffic_records_days}
                onChange={(e) => {
                  setRetention((p) => ({
                    ...p,
                    traffic_records_days: Math.max(
                      1,
                      Number(e.target.value) || 1
                    ),
                  }))
                  setRetentionDirty(true)
                }}
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='ret-conn-ip'>连接 IP 历史保留天数</Label>
              <Input
                id='ret-conn-ip'
                type='number'
                min={1}
                max={3650}
                value={retention.ip_hops_days}
                onChange={(e) => {
                  setRetention((p) => ({
                    ...p,
                    ip_hops_days: Math.max(1, Number(e.target.value) || 1),
                  }))
                  setRetentionDirty(true)
                }}
              />
            </div>
          </div>
          <div className='flex justify-end'>
            <Button
              type='button'
              disabled={saveRetentionMutation.isPending}
              onClick={() => saveRetentionMutation.mutate()}
            >
              <Save className='mr-1.5 size-4' />
              {saveRetentionMutation.isPending ? '保存中…' : '保存保留天数'}
            </Button>
          </div>
        </CardContent>
      </Card>

      {/* 一键清理与 WAL Checkpoint 截断 */}
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-center justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2 text-base'>
              <Sparkles className='text-primary size-4' />
              孤儿流量清理与 WAL Checkpoint 截断
            </CardTitle>
            <CardDescription className='mt-1'>
              清除已删除节点 / 服务器的孤儿流量记录与超期历史数据，并执行{' '}
              <code className='font-mono text-xs'>
                PRAGMA wal_checkpoint(TRUNCATE)
              </code>{' '}
              回收 WAL 磁盘空间。
            </CardDescription>
          </div>
          <Button
            type='button'
            variant='destructive'
            disabled={cleanupMutation.isPending}
            onClick={() => setConfirmCleanup(true)}
          >
            <Trash2 className='mr-1.5 size-4' />
            一键清理孤儿流量并截断 WAL
          </Button>
        </CardHeader>
        {cleanupResult && (
          <CardContent>
            <div className='rounded-lg border border-emerald-500/40 bg-emerald-500/10 p-3 text-xs'>
              <div className='font-medium text-emerald-700 dark:text-emerald-300'>
                清理完成（总计删除 {cleanupResult.total_deleted} 行）
              </div>
              <div className='text-muted-foreground mt-1 flex flex-wrap gap-4 font-mono'>
                <span>孤儿行：{cleanupResult.deleted_orphans}</span>
                <span>日账本：{cleanupResult.deleted_ledger_daily}</span>
                <span>流量快照：{cleanupResult.deleted_traffic_records}</span>
                <span>连接 IP：{cleanupResult.deleted_ip_hops}</span>
                <span>WAL Checkpoint：{cleanupResult.wal_checkpoint}</span>
              </div>
            </div>
          </CardContent>
        )}
      </Card>

      <ConfirmDialog
        open={confirmCleanup}
        onOpenChange={setConfirmCleanup}
        title='确认执行数据库清理与 WAL 截断'
        desc={`将按保留天数（日账本 ${retention.ledger_daily_days} 天、快照 ${retention.traffic_records_days} 天、连接 IP ${retention.ip_hops_days} 天）清理超期记录、删除已删节点/服务器的孤儿流量，并执行 WAL Checkpoint 截断。此操作不可撤销。`}
        cancelBtnText='取消'
        confirmText='确认执行'
        destructive
        isLoading={cleanupMutation.isPending}
        handleConfirm={() => cleanupMutation.mutate()}
      />
    </div>
  )
}
