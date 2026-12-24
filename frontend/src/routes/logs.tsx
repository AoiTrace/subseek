import { useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import {
  ChevronDown,
  ChevronRight,
  Gauge,
  Loader2,
  RefreshCw,
  ScrollText,
  Server,
  ShieldBan,
  ShieldCheck,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  clearCompletedTaskRuns,
  createSecurityBan,
  deleteSecurityBan,
  getAgentLogs,
  getSystemLogs,
  isTaskRunActive,
  isTaskRunError,
  listOperationLogs,
  listRateLimitAuditsSafe,
  listSecurityBans,
  listSecurityEvents,
  listTaskRuns,
  type AgentLogLine,
  type SystemLogRow,
} from '@/lib/phase3-shell-api'
import { profileQueryFn } from '@/lib/profile'
import { listActiveTempLimits, listServers } from '@/lib/subseek-api'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { LogFilesPanel } from '@/components/log-files-panel'

export const Route = createFileRoute('/logs')({
  beforeLoad: async ({ context }) => {
    let profile
    try {
      profile = await context.queryClient.fetchQuery({
        queryKey: ['profile'],
        queryFn: profileQueryFn,
      })
    } catch {
      throw redirect({ to: '/login' })
    }
    if (!profile?.is_admin) throw redirect({ to: '/' })
  },
  component: LogsPage,
})

const LEVELS = ['', 'DEBUG', 'INFO', 'WARN', 'ERROR'] as const

function LogsPage() {
  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto max-w-6xl px-4 pt-24 pb-12 sm:px-6'>
        <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight sm:text-3xl'>
          <ScrollText className='text-primary size-6' />
          日志管理
        </h1>
        <p className='text-muted-foreground mt-1.5 text-sm'>
          查看系统运行日志、在线 Agent 日志、定时任务与操作审计、自动限速触发记录及安全事件封禁。
        </p>

        <Tabs defaultValue='system' className='mt-6 space-y-4'>
          <TabsList className='flex h-auto flex-wrap justify-start gap-1'>
            <TabsTrigger value='system'>系统日志</TabsTrigger>
            <TabsTrigger value='agent'>Agent 日志</TabsTrigger>
            <TabsTrigger value='tasks'>定时任务</TabsTrigger>
            <TabsTrigger value='ratelimit'>自动限速</TabsTrigger>
            <TabsTrigger value='security'>安全日志</TabsTrigger>
          </TabsList>

          <TabsContent value='system'>
            <SystemLogPanel />
          </TabsContent>
          <TabsContent value='agent'>
            <AgentLogPanel />
          </TabsContent>
          <TabsContent value='tasks'>
            <TasksAndOperationsPanel />
          </TabsContent>
          <TabsContent value='ratelimit'>
            <RateLimitAuditPanel />
          </TabsContent>
          <TabsContent value='security'>
            <SecurityPanel />
          </TabsContent>
        </Tabs>
      </main>
    </div>
  )
}

function LogLevelColor(level: string): string {
  switch (level.toUpperCase()) {
    case 'ERROR':
      return 'text-red-500'
    case 'WARN':
    case 'WARNING':
      return 'text-amber-500'
    case 'DEBUG':
      return 'text-muted-foreground'
    default:
      return 'text-foreground'
  }
}

function LogLine({ row }: { row: SystemLogRow }) {
  if (row.raw) return <div className='text-muted-foreground'>{row.raw}</div>
  return (
    <div>
      <span className='text-muted-foreground'>{row.time}</span>{' '}
      <span className={LogLevelColor(row.level)}>{row.level.padEnd(5)}</span>{' '}
      <span>{row.msg}</span>
      {row.fields && <span className='text-muted-foreground'> {row.fields}</span>}
    </div>
  )
}

function SystemLogPanel() {
  const [level, setLevel] = useState('')
  const [q, setQ] = useState('')
  const [lines, setLines] = useState(100)
  const [autoRefresh, setAutoRefresh] = useState(true)

  const { data, isFetching, refetch } = useQuery({
    queryKey: ['admin-logs-system', level, q, lines],
    queryFn: () => getSystemLogs({ lines, level: level || undefined, q: q || undefined }),
    refetchInterval: autoRefresh ? 5000 : false,
    refetchIntervalInBackground: true,
  })
  const rows = data?.rows ?? []

  const preRef = useRef<HTMLPreElement>(null)
  useEffect(() => {
    const el = preRef.current
    if (!el) return
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 120
    if (nearBottom) el.scrollTop = el.scrollHeight
  }, [data])

  return (
    <div className='space-y-4'>
      <div className='flex flex-wrap items-center gap-2'>
        <Select value={level || 'all'} onValueChange={(v) => setLevel(v === 'all' ? '' : v)}>
          <SelectTrigger className='w-32'>
            <SelectValue placeholder='级别' />
          </SelectTrigger>
          <SelectContent>
            {LEVELS.map((l) => (
              <SelectItem key={l || 'all'} value={l || 'all'}>
                {l || '全部级别'}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Input
          value={q}
          onChange={(e) => setQ(e.target.value)}
          placeholder='搜索关键字'
          className='w-full sm:w-56'
        />
        <Select value={String(lines)} onValueChange={(v) => setLines(Number(v))}>
          <SelectTrigger className='w-28'>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {[100, 200, 500, 1000, 2000].map((n) => (
              <SelectItem key={n} value={String(n)}>
                {n} 行
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Button
          variant='outline'
          size='sm'
          onClick={() => void refetch()}
          disabled={isFetching}
        >
          <RefreshCw className={`h-4 w-4 ${isFetching ? 'animate-spin' : ''}`} />
        </Button>
        <label className='ml-auto flex items-center gap-2 text-sm'>
          <Switch checked={autoRefresh} onCheckedChange={setAutoRefresh} />
          自动刷新
        </label>
      </div>

      <div className='bg-background/50 rounded-md border'>
        <pre
          ref={preRef}
          className='h-[58svh] overflow-y-auto p-3 font-mono text-xs leading-relaxed break-all whitespace-pre-wrap'
        >
          {rows.length === 0 ? (
            <span className='text-muted-foreground'>
              {data?.error
                ? `读取日志失败: ${data.error}（${data.log_path ?? ''}）`
                : data?.note
                  ? `${data.note}（${data.log_path ?? ''}）`
                  : '暂无日志'}
            </span>
          ) : (
            rows.map((row, i) => <LogLine key={i} row={row} />)
          )}
        </pre>
      </div>

      <LogFilesPanel />
    </div>
  )
}

function AgentLogPanel() {
  const { data: servers = [] } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    staleTime: 30_000,
  })

  const [selectedServerId, setSelectedServerId] = useState<string>('')
  const [level, setLevel] = useState('')
  const [q, setQ] = useState('')
  const [lines, setLines] = useState(200)
  const [autoRefresh, setAutoRefresh] = useState(false)

  useEffect(() => {
    if (!selectedServerId && servers.length > 0) {
      const firstOnline = servers.find((s) => s.status === 'online') ?? servers[0]
      setSelectedServerId(String(firstOnline.id))
    }
  }, [servers, selectedServerId])

  const numericServerId = Number(selectedServerId) || 0
  const selectedServer = servers.find((s) => s.id === numericServerId)

  const logsQuery = useQuery({
    queryKey: ['agent-logs', numericServerId, level, q, lines],
    queryFn: () =>
      getAgentLogs(numericServerId, {
        lines,
        level: level || undefined,
        q: q || undefined,
      }),
    enabled: numericServerId > 0,
    refetchInterval: autoRefresh && numericServerId > 0 ? 5000 : false,
    retry: 0,
  })

  const preRef = useRef<HTMLPreElement>(null)
  useEffect(() => {
    const el = preRef.current
    if (!el) return
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 120
    if (nearBottom) el.scrollTop = el.scrollHeight
  }, [logsQuery.data])

  const structuredLines: AgentLogLine[] = logsQuery.data?.lines ?? []
  const rawLines: string[] = logsQuery.data?.raw_lines ?? []

  return (
    <div className='space-y-4'>
      <div className='flex flex-wrap items-center gap-2'>
        <Select value={selectedServerId} onValueChange={setSelectedServerId}>
          <SelectTrigger className='w-56'>
            <SelectValue placeholder='选择服务器' />
          </SelectTrigger>
          <SelectContent>
            {servers.map((s) => (
              <SelectItem key={s.id} value={String(s.id)}>
                {s.name} ({s.status === 'online' ? '在线' : s.status})
              </SelectItem>
            ))}
          </SelectContent>
        </Select>

        {selectedServer && (
          <Badge
            variant={selectedServer.status === 'online' ? 'default' : 'secondary'}
            className={selectedServer.status === 'online' ? 'bg-emerald-600 text-white' : ''}
          >
            <Server className='mr-1 size-3' />
            {selectedServer.status === 'online' ? '在线' : selectedServer.status}
          </Badge>
        )}

        <Select value={level || 'all'} onValueChange={(v) => setLevel(v === 'all' ? '' : v)}>
          <SelectTrigger className='w-32'>
            <SelectValue placeholder='级别' />
          </SelectTrigger>
          <SelectContent>
            {LEVELS.map((l) => (
              <SelectItem key={l || 'all'} value={l || 'all'}>
                {l || '全部级别'}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>

        <Input
          value={q}
          onChange={(e) => setQ(e.target.value)}
          placeholder='筛选关键字'
          className='w-full sm:w-48'
        />

        <Select value={String(lines)} onValueChange={(v) => setLines(Number(v))}>
          <SelectTrigger className='w-28'>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {[100, 200, 500, 1000].map((n) => (
              <SelectItem key={n} value={String(n)}>
                {n} 行
              </SelectItem>
            ))}
          </SelectContent>
        </Select>

        <Button
          variant='outline'
          size='sm'
          disabled={!numericServerId || logsQuery.isFetching}
          onClick={() => void logsQuery.refetch()}
        >
          <RefreshCw className={`h-4 w-4 ${logsQuery.isFetching ? 'animate-spin' : ''}`} />
        </Button>

        <label className='ml-auto flex items-center gap-2 text-sm'>
          <Switch checked={autoRefresh} onCheckedChange={setAutoRefresh} />
          自动刷新
        </label>
      </div>

      <div className='bg-background/50 rounded-md border'>
        <pre
          ref={preRef}
          className='h-[60svh] overflow-y-auto p-3 font-mono text-xs leading-relaxed break-all whitespace-pre-wrap'
        >
          {servers.length === 0 ? (
            <span className='text-muted-foreground'>暂无已纳管的服务器，请先前往「服务管理」添加服务器。</span>
          ) : logsQuery.isLoading ? (
            <span className='text-muted-foreground'>正在从 Agent 拉取日志...</span>
          ) : logsQuery.isError ? (
            <span className='text-amber-500'>
              拉取 Agent 日志失败：请确认目标服务器在线且 Agent 支持 `agent.logs` 协议。
            </span>
          ) : logsQuery.data?.error ? (
            <span className='text-red-500'>Agent 返回错误：{logsQuery.data.error}</span>
          ) : structuredLines.length > 0 ? (
            structuredLines.map((line, i) => (
              <div key={i}>
                <span className='text-muted-foreground'>{line.time}</span>{' '}
                <span className={LogLevelColor(line.level)}>{(line.level || 'INFO').padEnd(5)}</span>{' '}
                {line.source && (
                  <span className='text-primary/80'>[{line.source}] </span>
                )}
                <span>{line.msg}</span>
              </div>
            ))
          ) : rawLines.length > 0 ? (
            rawLines.map((line, i) => (
              <div key={i} className='text-foreground/90'>
                {line}
              </div>
            ))
          ) : (
            <span className='text-muted-foreground'>暂无 Agent 日志记录。</span>
          )}
        </pre>
      </div>
    </div>
  )
}

function TasksAndOperationsPanel() {
  const queryClient = useQueryClient()
  const [opsOpen, setOpsOpen] = useState(false)

  const runsQuery = useQuery({
    queryKey: ['task-runs'],
    queryFn: () => listTaskRuns(200),
    refetchInterval: 10_000,
  })

  const opsQuery = useQuery({
    queryKey: ['operation-logs'],
    queryFn: () => listOperationLogs(200),
    enabled: opsOpen,
    refetchInterval: opsOpen ? 15_000 : false,
  })

  const clearMutation = useMutation({
    mutationFn: clearCompletedTaskRuns,
    onSuccess: (res) => {
      toast.success(res.deleted > 0 ? `已清空 ${res.deleted} 条已完成任务` : '已清空已完成任务')
      void queryClient.invalidateQueries({ queryKey: ['task-runs'] })
      void queryClient.invalidateQueries({ queryKey: ['admin-task-runs-drawer'] })
    },
    onError: (err) => handleServerError(err),
  })

  const runs = runsQuery.data ?? []
  const completedCount = runs.filter((r) => !isTaskRunActive(r.status)).length

  return (
    <div className='space-y-4'>
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-center justify-between gap-2'>
          <div>
            <CardTitle className='text-base'>后台任务执行记录</CardTitle>
            <CardDescription>
              展示定时任务与异步作业状态（共 {runs.length} 条）
            </CardDescription>
          </div>
          <div className='flex items-center gap-2'>
            <Button
              size='sm'
              variant='outline'
              disabled={completedCount <= 0 || clearMutation.isPending}
              onClick={() => clearMutation.mutate()}
            >
              {clearMutation.isPending ? (
                <Loader2 className='mr-1.5 size-4 animate-spin' />
              ) : (
                <Trash2 className='mr-1.5 size-4' />
              )}
              清空已完成
            </Button>
            <Button
              size='icon'
              variant='ghost'
              onClick={() => void runsQuery.refetch()}
            >
              <RefreshCw className={`h-4 w-4 ${runsQuery.isFetching ? 'animate-spin' : ''}`} />
            </Button>
          </div>
        </CardHeader>
        <CardContent>
          <div className='overflow-x-auto'>
            <table className='w-full text-sm'>
              <thead>
                <tr className='border-b text-left'>
                  <th className='py-2 pr-3'>开始时间</th>
                  <th className='pr-3'>任务</th>
                  <th className='pr-3'>状态</th>
                  <th className='pr-3'>耗时</th>
                  <th>详情</th>
                </tr>
              </thead>
              <tbody>
                {runs.map((run) => (
                  <tr key={run.id} className='border-b last:border-0'>
                    <td className='py-2 pr-3 font-mono text-xs whitespace-nowrap'>
                      {formatTime(run.started_at)}
                    </td>
                    <td className='pr-3 font-mono text-xs'>{run.task_name}</td>
                    <td className='pr-3'>
                      <Badge
                        variant={
                          isTaskRunError(run.status)
                            ? 'destructive'
                            : isTaskRunActive(run.status)
                              ? 'default'
                              : 'outline'
                        }
                      >
                        {run.status}
                      </Badge>
                    </td>
                    <td className='pr-3 font-mono text-xs'>{run.duration_ms} ms</td>
                    <td className='text-muted-foreground max-w-md truncate text-xs'>
                      {run.detail || '-'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            {runs.length === 0 && (
              <p className='text-muted-foreground py-6 text-center text-sm'>暂无任务记录</p>
            )}
          </div>
        </CardContent>
      </Card>

      {/* 折叠式管理员操作审计日志（保留原有操作日志能力） */}
      <Collapsible open={opsOpen} onOpenChange={setOpsOpen}>
        <Card>
          <CardHeader className='py-3'>
            <CollapsibleTrigger asChild>
              <button
                type='button'
                className='flex w-full items-center justify-between text-left'
              >
                <div>
                  <CardTitle className='text-base'>管理员操作审计日志（折叠子视图）</CardTitle>
                  <CardDescription className='text-xs'>
                    点击展开查看管理员 HTTP 操作流水
                  </CardDescription>
                </div>
                {opsOpen ? <ChevronDown className='size-4' /> : <ChevronRight className='size-4' />}
              </button>
            </CollapsibleTrigger>
          </CardHeader>
          <CollapsibleContent>
            <CardContent className='pt-0'>
              <div className='overflow-x-auto'>
                <table className='w-full text-sm'>
                  <thead>
                    <tr className='border-b text-left'>
                      <th className='py-2 pr-3'>时间</th>
                      <th className='pr-3'>操作者</th>
                      <th className='pr-3'>方法</th>
                      <th className='pr-3'>路径</th>
                      <th className='pr-3'>状态</th>
                      <th>来源 IP</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(opsQuery.data ?? []).map((log) => (
                      <tr key={log.id} className='border-b last:border-0'>
                        <td className='py-2 pr-3 text-xs whitespace-nowrap'>
                          {formatTime(log.at)}
                        </td>
                        <td className='pr-3 text-xs'>{log.actor || '-'}</td>
                        <td className='pr-3'>
                          <Badge variant='outline'>{log.method}</Badge>
                        </td>
                        <td className='pr-3 font-mono text-xs'>{log.path}</td>
                        <td className='pr-3 font-mono text-xs'>{log.status}</td>
                        <td className='font-mono text-xs'>{log.ip}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
                {(opsQuery.data ?? []).length === 0 && (
                  <p className='text-muted-foreground py-6 text-center text-sm'>
                    {opsQuery.isLoading ? '加载中...' : '暂无操作记录'}
                  </p>
                )}
              </div>
            </CardContent>
          </CollapsibleContent>
        </Card>
      </Collapsible>
    </div>
  )
}

function RateLimitAuditPanel() {
  const [usernameFilter, setUsernameFilter] = useState('')

  const auditsQuery = useQuery({
    queryKey: ['ratelimit-audits', usernameFilter],
    queryFn: () =>
      listRateLimitAuditsSafe({
        username: usernameFilter.trim() || undefined,
        limit: 100,
        offset: 0,
      }),
    refetchInterval: 15_000,
  })

  const activeQuery = useQuery({
    queryKey: ['ratelimit-active'],
    queryFn: listActiveTempLimits,
    refetchInterval: 15_000,
  })

  const audits = auditsQuery.data?.audits ?? []
  const activeLimits = activeQuery.data ?? []

  return (
    <div className='space-y-4'>
      {activeLimits.length > 0 && (
        <Card className='border-amber-500/40 bg-amber-500/5'>
          <CardHeader className='pb-2'>
            <CardTitle className='flex items-center gap-2 text-base'>
              <Gauge className='size-4 text-amber-500' />
              当前生效中的临时限速（{activeLimits.length}）
            </CardTitle>
          </CardHeader>
          <CardContent className='grid gap-2 sm:grid-cols-2 lg:grid-cols-3'>
            {activeLimits.map((item) => (
              <div
                key={`${item.user_package_id}-${item.rule_id}`}
                className='bg-background rounded-md border p-3 text-xs'
              >
                <div className='flex items-center justify-between gap-2'>
                  <span className='font-semibold'>{item.username}</span>
                  <Badge variant='destructive' className='text-[10px]'>
                    {item.trigger_mode}
                  </Badge>
                </div>
                <div className='text-muted-foreground mt-1 font-mono'>
                  观测 {item.observed_mbps.toFixed(1)} Mbps → 限速 {item.limit_mbps} Mbps
                </div>
                <div className='text-muted-foreground mt-0.5 text-[11px]'>
                  解除时间：{formatTime(item.expires_at)}
                </div>
              </div>
            ))}
          </CardContent>
        </Card>
      )}

      <Card>
        <CardHeader className='flex flex-row flex-wrap items-center justify-between gap-2'>
          <div>
            <CardTitle className='flex items-center gap-2 text-base'>
              <Gauge className='text-primary size-4' />
              SpeedMonitor 自动限速审计记录
            </CardTitle>
            <CardDescription>
              展示 sustained（持续超速）与 burst（突发峰值）触发、应用限速 Mbps、持续时长与恢复流水。
            </CardDescription>
          </div>
          <div className='flex items-center gap-2'>
            <Input
              value={usernameFilter}
              onChange={(e) => setUsernameFilter(e.target.value)}
              placeholder='按用户名筛选'
              className='h-8 w-44 text-xs'
            />
            <Button
              size='icon'
              variant='ghost'
              onClick={() => {
                void auditsQuery.refetch()
                void activeQuery.refetch()
              }}
            >
              <RefreshCw className={`h-4 w-4 ${auditsQuery.isFetching ? 'animate-spin' : ''}`} />
            </Button>
          </div>
        </CardHeader>
        <CardContent>
          <div className='overflow-x-auto'>
            <table className='w-full text-sm'>
              <thead>
                <tr className='border-b text-left'>
                  <th className='py-2 pr-3'>触发时间</th>
                  <th className='pr-3'>用户 / 凭据</th>
                  <th className='pr-3'>触发模式</th>
                  <th className='pr-3'>观测 / 限速</th>
                  <th className='pr-3'>持续时长</th>
                  <th className='pr-3'>动作</th>
                  <th>详情</th>
                </tr>
              </thead>
              <tbody>
                {audits.map((a) => (
                  <tr key={a.id} className='border-b last:border-0'>
                    <td className='py-2 pr-3 font-mono text-xs whitespace-nowrap'>
                      {formatTime(a.triggered_at)}
                    </td>
                    <td className='pr-3 text-xs'>
                      <div className='font-medium'>{a.username}</div>
                      <div className='text-muted-foreground font-mono text-[11px]'>
                        {a.credential_email}
                      </div>
                    </td>
                    <td className='pr-3'>
                      <Badge variant='outline' className='font-mono text-[11px]'>
                        {a.trigger_mode}
                      </Badge>
                    </td>
                    <td className='pr-3 font-mono text-xs whitespace-nowrap'>
                      {a.observed_mbps.toFixed(1)} Mbps →{' '}
                      <span className='font-semibold text-amber-600 dark:text-amber-400'>
                        {a.applied_limit_mbps} Mbps
                      </span>
                    </td>
                    <td className='pr-3 font-mono text-xs'>{a.duration_seconds}s</td>
                    <td className='pr-3'>
                      <Badge
                        variant={
                          a.action === 'applied'
                            ? 'destructive'
                            : a.action === 'expired' || a.action === 'released'
                              ? 'secondary'
                              : 'outline'
                        }
                      >
                        {a.action}
                      </Badge>
                    </td>
                    <td className='text-muted-foreground max-w-xs truncate text-xs'>
                      {a.detail || '-'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            {auditsQuery.isLoading ? (
              <p className='text-muted-foreground py-6 text-center text-sm'>加载审计记录中...</p>
            ) : audits.length === 0 ? (
              <p className='text-muted-foreground py-6 text-center text-sm'>暂无自动限速审计记录</p>
            ) : null}
          </div>
        </CardContent>
      </Card>
    </div>
  )
}

function SecurityPanel() {
  const client = useQueryClient()
  const [ip, setIP] = useState('')

  const bans = useQuery({
    queryKey: ['security-bans'],
    queryFn: listSecurityBans,
    refetchInterval: 15_000,
  })
  const events = useQuery({
    queryKey: ['security-events'],
    queryFn: () => listSecurityEvents(200),
    refetchInterval: 15_000,
  })

  const refresh = () => {
    void client.invalidateQueries({ queryKey: ['security-bans'] })
    void client.invalidateQueries({ queryKey: ['security-events'] })
  }

  const banMutation = useMutation({
    mutationFn: (permanent: boolean) => createSecurityBan(ip.trim(), permanent),
    onSuccess: () => {
      setIP('')
      toast.success('IP 已封禁')
      refresh()
    },
    onError: (err) => handleServerError(err),
  })

  const unbanMutation = useMutation({
    mutationFn: (value: string) => deleteSecurityBan(value),
    onSuccess: () => {
      toast.success('IP 已解封')
      refresh()
    },
    onError: (err) => handleServerError(err),
  })

  const banRows = bans.data ?? []
  const eventRows = events.data ?? []

  return (
    <div className='space-y-4'>
      <Card>
        <CardHeader>
          <CardTitle className='text-base'>手动封禁</CardTitle>
        </CardHeader>
        <CardContent className='flex flex-wrap gap-2'>
          <Input
            className='max-w-xs'
            value={ip}
            onChange={(e) => setIP(e.target.value)}
            placeholder='IPv4 或 IPv6'
          />
          <Button
            disabled={!ip.trim() || banMutation.isPending}
            onClick={() => banMutation.mutate(false)}
          >
            <ShieldBan className='mr-2 h-4 w-4' />
            临时封禁
          </Button>
          <Button
            variant='destructive'
            disabled={!ip.trim() || banMutation.isPending}
            onClick={() => banMutation.mutate(true)}
          >
            永久封禁
          </Button>
        </CardContent>
      </Card>

      <Card>
        <CardHeader className='flex flex-row items-center justify-between'>
          <CardTitle className='text-base'>当前封禁（{banRows.length}）</CardTitle>
          <Button size='icon' variant='ghost' onClick={refresh}>
            <RefreshCw className='h-4 w-4' />
          </Button>
        </CardHeader>
        <CardContent>
          <div className='overflow-x-auto'>
            <table className='w-full text-sm'>
              <thead>
                <tr className='border-b text-left'>
                  <th className='py-2 pr-3'>IP</th>
                  <th className='pr-3'>原因</th>
                  <th className='pr-3'>到期时间</th>
                  <th className='pr-3'>操作者</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {banRows.map((b) => (
                  <tr key={b.ip} className='border-b last:border-0'>
                    <td className='py-2 pr-3 font-mono text-xs'>{b.ip}</td>
                    <td className='pr-3 text-xs'>{b.reason}</td>
                    <td className='pr-3 text-xs'>
                      {b.permanent ? <Badge>永久</Badge> : formatTime(b.expires_at)}
                    </td>
                    <td className='pr-3 text-xs'>{b.actor || '-'}</td>
                    <td className='text-right'>
                      <Button
                        size='sm'
                        variant='outline'
                        onClick={() => unbanMutation.mutate(b.ip)}
                      >
                        <ShieldCheck className='mr-1 h-4 w-4' />
                        解封
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            {banRows.length === 0 && (
              <p className='text-muted-foreground py-6 text-center text-sm'>暂无活动封禁</p>
            )}
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className='text-base'>安全事件流水</CardTitle>
        </CardHeader>
        <CardContent>
          <div className='max-h-[420px] overflow-auto'>
            <table className='w-full text-sm'>
              <thead>
                <tr className='border-b text-left'>
                  <th className='py-2 pr-3'>时间</th>
                  <th className='pr-3'>类型</th>
                  <th className='pr-3'>IP</th>
                  <th>路径 / 详情</th>
                </tr>
              </thead>
              <tbody>
                {eventRows.map((e) => (
                  <tr key={e.id} className='border-b last:border-0'>
                    <td className='py-2 pr-3 text-xs whitespace-nowrap'>{formatTime(e.at)}</td>
                    <td className='pr-3'>
                      <Badge variant='outline'>{e.kind}</Badge>
                    </td>
                    <td className='pr-3 font-mono text-xs'>{e.ip}</td>
                    <td className='text-xs break-all'>{e.path || e.detail || '-'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            {eventRows.length === 0 && (
              <p className='text-muted-foreground py-6 text-center text-sm'>暂无安全事件</p>
            )}
          </div>
        </CardContent>
      </Card>
    </div>
  )
}

function formatTime(value?: string): string {
  return value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '-'
}
