import { useMemo } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckCircle2, Clock, ListTodo, Loader2, RefreshCw, Trash2, XCircle } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  clearCompletedTaskRuns,
  isTaskRunActive,
  isTaskRunError,
  listTaskRuns,
  type TaskRunRecord,
} from '@/lib/phase3-shell-api'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { ScrollArea } from '@/components/ui/scroll-area'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'

interface TaskDrawerProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  enabled: boolean
}

function formatDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '—'
  if (ms < 1000) return `${Math.round(ms)} ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`
  return `${Math.floor(ms / 60_000)}m ${Math.round((ms % 60_000) / 1000)}s`
}

function formatTimeShort(value?: string | null): string {
  if (!value) return '—'
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value
  return d.toLocaleString('zh-CN', { hour12: false })
}

function TaskStatusBadge({ run }: { run: TaskRunRecord }) {
  if (isTaskRunActive(run.status)) {
    return (
      <Badge variant='default' className='gap-1.5 text-[11px]'>
        <span className='relative flex size-2'>
          <span className='absolute inline-flex h-full w-full animate-ping rounded-full bg-current opacity-75' />
          <span className='relative inline-flex size-2 rounded-full bg-current' />
        </span>
        运行中
      </Badge>
    )
  }
  if (isTaskRunError(run.status)) {
    return (
      <Badge variant='destructive' className='gap-1 text-[11px]'>
        <XCircle className='size-3' />
        {run.status}
      </Badge>
    )
  }
  return (
    <Badge variant='secondary' className='gap-1 text-[11px]'>
      <CheckCircle2 className='size-3 text-emerald-500' />
      {run.status || 'ok'}
    </Badge>
  )
}

export function useActiveTaskCount(enabled: boolean): number {
  const { data = [] } = useQuery({
    queryKey: ['admin-task-runs-drawer'],
    queryFn: () => listTaskRuns(100),
    enabled,
    refetchInterval: 15_000,
    staleTime: 5_000,
  })
  return useMemo(() => data.filter((r) => isTaskRunActive(r.status)).length, [data])
}

export function TaskDrawer({ open, onOpenChange, enabled }: TaskDrawerProps) {
  const queryClient = useQueryClient()

  const { data: runs = [], isFetching, refetch } = useQuery({
    queryKey: ['admin-task-runs-drawer'],
    queryFn: () => listTaskRuns(100),
    enabled,
    refetchInterval: open ? 4_000 : 15_000,
    staleTime: 3_000,
  })

  const clearMutation = useMutation({
    mutationFn: clearCompletedTaskRuns,
    onSuccess: (res) => {
      toast.success(res.deleted > 0 ? `已清空 ${res.deleted} 条已完成任务` : '已清空已完成任务')
      void queryClient.invalidateQueries({ queryKey: ['admin-task-runs-drawer'] })
      void queryClient.invalidateQueries({ queryKey: ['task-runs'] })
    },
    onError: (err) => {
      handleServerError(err)
    },
  })

  const activeCount = runs.filter((r) => isTaskRunActive(r.status)).length
  const errorCount = runs.filter((r) => isTaskRunError(r.status)).length
  const completedCount = runs.length - activeCount

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side='right' className='flex w-full flex-col p-0 sm:max-w-md'>
        <SheetHeader className='border-b px-5 pt-5 pb-4'>
          <SheetTitle className='flex items-center gap-2 pr-6 text-base'>
            <ListTodo className='text-primary size-5' />
            后台任务
            {activeCount > 0 && (
              <Badge variant='default' className='ml-1 gap-1.5 text-[11px]'>
                <span className='relative flex size-1.5'>
                  <span className='absolute inline-flex h-full w-full animate-ping rounded-full bg-current opacity-75' />
                  <span className='relative inline-flex size-1.5 rounded-full bg-current' />
                </span>
                {activeCount} 运行中
              </Badge>
            )}
          </SheetTitle>
          <SheetDescription className='text-xs'>
            共 {runs.length} 条最近记录 · 异常 {errorCount} 条（打开期间每 4 秒自动刷新）
          </SheetDescription>
          <div className='flex items-center gap-2 pt-2'>
            <Button
              size='sm'
              variant='outline'
              className='h-8 gap-1.5 text-xs'
              onClick={() => void refetch()}
              disabled={isFetching}
            >
              <RefreshCw className={`size-3.5 ${isFetching ? 'animate-spin' : ''}`} />
              刷新
            </Button>
            <Button
              size='sm'
              variant='outline'
              className='h-8 gap-1.5 text-xs'
              disabled={completedCount <= 0 || clearMutation.isPending}
              onClick={() => clearMutation.mutate()}
            >
              {clearMutation.isPending ? (
                <Loader2 className='size-3.5 animate-spin' />
              ) : (
                <Trash2 className='size-3.5' />
              )}
              清空已完成
            </Button>
          </div>
        </SheetHeader>

        <ScrollArea className='flex-1 px-5 py-4'>
          {runs.length === 0 ? (
            <div className='text-muted-foreground flex flex-col items-center justify-center gap-2 py-16 text-center text-sm'>
              <ListTodo className='size-10 opacity-30' />
              <span>暂无后台任务运行记录</span>
            </div>
          ) : (
            <div className='space-y-2.5'>
              {runs.map((run) => {
                const active = isTaskRunActive(run.status)
                const isErr = isTaskRunError(run.status)
                return (
                  <div
                    key={run.id}
                    className={`rounded-lg border p-3 text-xs transition-colors ${
                      active
                        ? 'border-primary/50 bg-primary/5'
                        : isErr
                          ? 'border-destructive/40 bg-destructive/5'
                          : 'bg-card/60'
                    }`}
                  >
                    <div className='flex items-start justify-between gap-2'>
                      <div className='min-w-0 flex-1'>
                        <div className='truncate font-mono text-xs font-semibold'>
                          {run.task_name}
                        </div>
                        <div className='text-muted-foreground mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px]'>
                          <span>{formatTimeShort(run.started_at)}</span>
                          <span className='inline-flex items-center gap-0.5'>
                            <Clock className='size-3' />
                            {formatDuration(run.duration_ms)}
                          </span>
                        </div>
                      </div>
                      <TaskStatusBadge run={run} />
                    </div>
                    {active && (
                      <div className='bg-muted mt-2 h-1.5 w-full overflow-hidden rounded-full'>
                        <div className='bg-primary h-full w-2/3 animate-pulse rounded-full' />
                      </div>
                    )}
                    {run.detail && (
                      <p className='text-muted-foreground mt-2 line-clamp-3 break-all leading-relaxed'>
                        {run.detail}
                      </p>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </ScrollArea>
      </SheetContent>
    </Sheet>
  )
}
