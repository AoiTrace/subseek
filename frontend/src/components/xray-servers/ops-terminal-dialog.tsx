import { useCallback, useEffect, useRef, useState } from 'react'
import { Copy, Play, Square, Terminal, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import {
  copyToClipboard,
  startServerOps,
  streamServerOps,
} from '@/lib/subseek-api'
import type { OpsOp, OpsStreamPayload, ServerRecord } from '@/lib/subseek-types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Progress } from '@/components/ui/progress'

interface OpsTerminalDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  server: ServerRecord | null
}

const OPS_OPTIONS: Array<{ op: OpsOp; label: string; destructive?: boolean }> = [
  { op: 'xray.install', label: '安装 Xray' },
  { op: 'xray.start', label: '启动 Xray' },
  { op: 'xray.restart', label: '重启 Xray' },
  { op: 'xray.stop', label: '停止 Xray' },
  { op: 'geodata.update', label: '更新 Geodata' },
  { op: 'nginx.install', label: '安装 Nginx' },
  { op: 'nginx.reload', label: '重载 Nginx' },
  { op: 'agent.upgrade', label: '升级 Agent' },
  { op: 'xray.uninstall', label: '卸载 Xray', destructive: true },
]

export function OpsTerminalDialog({
  open,
  onOpenChange,
  server,
}: OpsTerminalDialogProps) {
  const [selectedOp, setSelectedOp] = useState<OpsOp>('xray.restart')
  const [running, setRunning] = useState(false)
  const [progress, setProgress] = useState(0)
  const [exitCode, setExitCode] = useState<number | null>(null)
  const [taskId, setTaskId] = useState('')
  const [logs, setLogs] = useState<OpsStreamPayload[]>([])
  const abortRef = useRef<AbortController | null>(null)
  const scrollEndRef = useRef<HTMLDivElement | null>(null)

  const stopStream = useCallback(() => {
    abortRef.current?.abort()
    abortRef.current = null
    setRunning(false)
  }, [])

  useEffect(() => {
    if (!open) {
      stopStream()
    }
    return () => {
      abortRef.current?.abort()
    }
  }, [open, stopStream])

  useEffect(() => {
    scrollEndRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [logs.length])

  const handleRunOp = async (op: OpsOp) => {
    if (!server) return
    stopStream()
    setSelectedOp(op)
    setLogs([])
    setProgress(0)
    setExitCode(null)
    setRunning(true)

    const controller = new AbortController()
    abortRef.current = controller

    try {
      const started = await startServerOps(server.id, op)
      setTaskId(started.task_id)
      setLogs([
        {
          task_id: started.task_id,
          seq: 0,
          stream: 'status',
          line: `[system] 已创建运维任务 ${started.task_id} (${op})，正在连接实时流...`,
          progress: 5,
          done: false,
          exit_code: 0,
        },
      ])

      await streamServerOps(
        started.stream_url,
        (ev) => {
          setLogs((prev) => [...prev, ev])
          if (typeof ev.progress === 'number' && ev.progress >= 0) {
            setProgress(Math.min(100, ev.progress))
          }
          if (ev.done) {
            setExitCode(ev.exit_code)
            setProgress(ev.exit_code === 0 ? 100 : ev.progress)
            setRunning(false)
            if (ev.exit_code === 0) {
              toast.success(`${op} 执行完成`)
            } else {
              toast.error(`${op} 执行失败 (退出码 ${ev.exit_code})`)
            }
          }
        },
        controller.signal
      )
    } catch (err) {
      if (controller.signal.aborted) return
      const msg = err instanceof Error ? err.message : '执行远程运维任务失败'
      setLogs((prev) => [
        ...prev,
        {
          task_id: taskId || 'error',
          seq: prev.length + 1,
          stream: 'stderr',
          line: `[error] ${msg}`,
          progress,
          done: true,
          exit_code: -1,
          error: msg,
        },
      ])
      setExitCode(-1)
      toast.error(msg)
    } finally {
      if (abortRef.current === controller) {
        setRunning(false)
        abortRef.current = null
      }
    }
  }

  const allLogText = logs.map((l) => l.line).join('\n')

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[88vh] flex-col sm:max-w-4xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Terminal className='text-primary size-5' />
            远程运维流式终端 — {server?.name ?? '未选择'}
          </DialogTitle>
          <DialogDescription>
            通过 SSE 实时订阅节点执行 stdout/stderr 输出与进度
            {server ? `（${server.host} · 角色 ${server.role}）` : ''}。
          </DialogDescription>
        </DialogHeader>

        <div className='flex flex-wrap gap-2'>
          {OPS_OPTIONS.map((item) => (
            <Button
              key={item.op}
              size='sm'
              variant={
                item.destructive
                  ? 'destructive'
                  : selectedOp === item.op
                    ? 'default'
                    : 'outline'
              }
              disabled={running || !server}
              onClick={() => void handleRunOp(item.op)}
            >
              <Play className='mr-1 size-3.5' />
              {item.label}
            </Button>
          ))}
        </div>

        <div className='flex flex-wrap items-center justify-between gap-2 text-xs'>
          <div className='flex items-center gap-2'>
            <Badge variant={running ? 'default' : 'secondary'}>
              {running ? '执行中' : exitCode === null ? '待命' : exitCode === 0 ? '成功' : `失败 (${exitCode})`}
            </Badge>
            {taskId && (
              <span className='text-muted-foreground font-mono'>
                task: {taskId}
              </span>
            )}
          </div>
          <div className='flex items-center gap-2'>
            {running && (
              <Button size='sm' variant='outline' onClick={stopStream}>
                <Square className='mr-1 size-3.5' />
                断开流
              </Button>
            )}
            <Button
              size='sm'
              variant='ghost'
              disabled={!allLogText}
              onClick={() => void copyToClipboard(allLogText, '运维日志')}
            >
              <Copy className='mr-1 size-3.5' />
              复制日志
            </Button>
            <Button
              size='sm'
              variant='ghost'
              disabled={logs.length === 0}
              onClick={() => setLogs([])}
            >
              <Trash2 className='mr-1 size-3.5' />
              清空
            </Button>
          </div>
        </div>

        <div className='space-y-1'>
          <div className='text-muted-foreground flex justify-between text-xs'>
            <span>任务进度</span>
            <span>{progress}%</span>
          </div>
          <Progress value={progress} max={100} />
        </div>

        <div className='min-h-[300px] flex-1 overflow-y-auto rounded-lg border border-white/10 bg-zinc-950 p-3 font-mono text-xs leading-relaxed text-zinc-100'>
          {logs.length === 0 ? (
            <div className='text-zinc-500'>
              点击上方任一运维动作按钮开始执行并实时输出日志...
            </div>
          ) : (
            logs.map((entry, idx) => (
              <div
                key={`${entry.task_id}-${entry.seq}-${idx}`}
                className={
                  entry.stream === 'stderr'
                    ? 'whitespace-pre-wrap text-red-400'
                    : entry.stream === 'status'
                      ? 'whitespace-pre-wrap text-amber-300'
                      : 'whitespace-pre-wrap text-emerald-300'
                }
              >
                {entry.line}
              </div>
            ))
          )}
          <div ref={scrollEndRef} />
        </div>
      </DialogContent>
    </Dialog>
  )
}
