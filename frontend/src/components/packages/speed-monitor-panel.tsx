import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Gauge, Plus, RefreshCw, ShieldOff, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  createRateLimitRule,
  deleteRateLimitRule,
  formatDateTime,
  listActiveTempLimits,
  listRateLimitAudits,
  listRateLimitRules,
  pushRateLimits,
  releaseTempLimit,
  updateRateLimitRule,
} from '@/lib/subseek-api'
import type {
  PackageRecord,
  RateLimitMode,
  RateLimitRule,
  RateLimitScope,
} from '@/lib/subseek-types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import {
  Dialog,
  DialogContent,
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
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

interface SpeedMonitorPanelProps {
  packages: PackageRecord[]
}

export function SpeedMonitorPanel({ packages }: SpeedMonitorPanelProps) {
  const queryClient = useQueryClient()
  const [ruleDialogOpen, setRuleDialogOpen] = useState(false)
  const [scope, setScope] = useState<RateLimitScope>('global')
  const [scopeId, setScopeId] = useState('0')
  const [mode, setMode] = useState<RateLimitMode>('sustained')
  const [thresholdMbps, setThresholdMbps] = useState('200')
  const [sustainSeconds, setSustainSeconds] = useState('180')
  const [windowSeconds, setWindowSeconds] = useState('600')
  const [burstCount, setBurstCount] = useState('3')
  const [limitMbps, setLimitMbps] = useState('50')
  const [durationSeconds, setDurationSeconds] = useState('1800')
  const [cooldownSeconds, setCooldownSeconds] = useState('600')

  const { data: rules = [] } = useQuery({
    queryKey: ['ratelimit-rules'],
    queryFn: () => listRateLimitRules(),
  })

  const { data: activeLimits = [], refetch: refetchActive } = useQuery({
    queryKey: ['ratelimit-active'],
    queryFn: listActiveTempLimits,
    refetchInterval: 15_000,
  })

  const { data: auditData } = useQuery({
    queryKey: ['ratelimit-audits'],
    queryFn: () => listRateLimitAudits({ limit: 50, offset: 0 }),
  })

  const createMutation = useMutation({
    mutationFn: () =>
      createRateLimitRule({
        scope,
        scope_id: scope === 'global' ? 0 : Number(scopeId) || 0,
        mode,
        threshold_mbps: Number(thresholdMbps) || 100,
        sustain_seconds: Number(sustainSeconds) || 0,
        window_seconds: Number(windowSeconds) || 0,
        burst_count: Number(burstCount) || 0,
        limit_mbps: Number(limitMbps) || 20,
        duration_seconds: Number(durationSeconds) || 600,
        cooldown_seconds: Number(cooldownSeconds) || 300,
        enabled: true,
      }),
    onSuccess: () => {
      toast.success('SpeedMonitor 自动限速规则已创建')
      setRuleDialogOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['ratelimit-rules'] })
    },
    onError: handleServerError,
  })

  const toggleMutation = useMutation({
    mutationFn: (r: RateLimitRule) =>
      updateRateLimitRule(r.id, {
        scope: r.scope,
        scope_id: r.scope_id,
        mode: r.mode,
        threshold_mbps: r.threshold_mbps,
        sustain_seconds: r.sustain_seconds,
        window_seconds: r.window_seconds,
        burst_count: r.burst_count,
        limit_mbps: r.limit_mbps,
        duration_seconds: r.duration_seconds,
        cooldown_seconds: r.cooldown_seconds,
        enabled: !r.enabled,
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['ratelimit-rules'] })
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: deleteRateLimitRule,
    onSuccess: () => {
      toast.success('已删除限速规则')
      void queryClient.invalidateQueries({ queryKey: ['ratelimit-rules'] })
    },
    onError: handleServerError,
  })

  const releaseMutation = useMutation({
    mutationFn: releaseTempLimit,
    onSuccess: () => {
      toast.success('已解除该用户的临时限速并推送恢复')
      void queryClient.invalidateQueries({ queryKey: ['ratelimit-active'] })
      void queryClient.invalidateQueries({ queryKey: ['ratelimit-audits'] })
    },
    onError: handleServerError,
  })

  const pushPkgMutation = useMutation({
    mutationFn: (packageId: number) => pushRateLimits({ package_id: packageId }),
    onSuccess: () => toast.success('已向相关服务器热推送限速表'),
    onError: handleServerError,
  })

  return (
    <div className='space-y-6'>
      {/* Active temporary limits */}
      <Card>
        <CardHeader className='flex flex-row items-center justify-between'>
          <div>
            <CardTitle className='flex items-center gap-2 text-base'>
              <Gauge className='text-primary size-4' />
              当前生效的临时限速 ({activeLimits.length})
            </CardTitle>
            <CardDescription>
              由 SpeedMonitor 自动触发，到期自动恢复或可一键手动解除。
            </CardDescription>
          </div>
          <Button size='sm' variant='outline' onClick={() => void refetchActive()}>
            <RefreshCw className='mr-1.5 size-3.5' />
            刷新
          </Button>
        </CardHeader>
        <CardContent>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>用户 / 凭据</TableHead>
                <TableHead>触发模式</TableHead>
                <TableHead>观测速率 → 限速</TableHead>
                <TableHead>恢复时间</TableHead>
                <TableHead className='text-right'>操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {activeLimits.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={5} className='text-muted-foreground py-6 text-center'>
                    当前无生效中的动态临时限速。
                  </TableCell>
                </TableRow>
              ) : (
                activeLimits.map((item) => (
                  <TableRow key={item.user_package_id}>
                    <TableCell>
                      <div className='font-medium'>{item.username}</div>
                      <div className='text-muted-foreground font-mono text-xs'>
                        {item.credential_email}
                      </div>
                    </TableCell>
                    <TableCell>
                      <Badge variant='destructive'>{item.trigger_mode}</Badge>
                    </TableCell>
                    <TableCell className='font-mono text-xs'>
                      {item.observed_mbps.toFixed(1)} → {item.limit_mbps.toFixed(1)} Mbps
                    </TableCell>
                    <TableCell className='text-xs'>{formatDateTime(item.expires_at)}</TableCell>
                    <TableCell className='text-right'>
                      <Button
                        size='sm'
                        variant='outline'
                        disabled={releaseMutation.isPending}
                        onClick={() => releaseMutation.mutate(item.user_package_id)}
                      >
                        <ShieldOff className='mr-1 size-3.5' />
                        一键解除
                      </Button>
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </CardContent>
      </Card>

      {/* Auto-ratelimit rules */}
      <Card>
        <CardHeader className='flex flex-row items-center justify-between'>
          <div>
            <CardTitle className='text-base'>自动限速规则（sustained 持续 / burst 突发）</CardTitle>
            <CardDescription>
              支持全局、套餐、单用户实例三级作用域，热推送到远端令牌桶执行。
            </CardDescription>
          </div>
          <div className='flex gap-2'>
            {packages[0] && (
              <Button
                size='sm'
                variant='outline'
                disabled={pushPkgMutation.isPending}
                onClick={() => pushPkgMutation.mutate(packages[0].id)}
              >
                热推送首套套餐限速
              </Button>
            )}
            <Button size='sm' onClick={() => setRuleDialogOpen(true)}>
              <Plus className='mr-1 size-4' />
              新建规则
            </Button>
          </div>
        </CardHeader>
        <CardContent>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>作用域</TableHead>
                <TableHead>模式</TableHead>
                <TableHead>触发阈值与条件</TableHead>
                <TableHead>临时限速 / 时长 / 冷却</TableHead>
                <TableHead>启用</TableHead>
                <TableHead className='text-right'>操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rules.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={6} className='text-muted-foreground py-6 text-center'>
                    暂未配置自动限速规则。
                  </TableCell>
                </TableRow>
              ) : (
                rules.map((r) => (
                  <TableRow key={r.id}>
                    <TableCell>
                      <Badge variant='outline'>
                        {r.scope}
                        {r.scope_id > 0 ? ` #${r.scope_id}` : ''}
                      </Badge>
                    </TableCell>
                    <TableCell>
                      <Badge variant={r.mode === 'sustained' ? 'default' : 'secondary'}>
                        {r.mode === 'sustained' ? '持续超速' : '突发超速'}
                      </Badge>
                    </TableCell>
                    <TableCell className='text-xs'>
                      {r.mode === 'sustained'
                        ? `≥ ${r.threshold_mbps} Mbps 持续 ${r.sustain_seconds}s`
                        : `≥ ${r.threshold_mbps} Mbps，${r.window_seconds}s 内触发 ${r.burst_count} 次`}
                    </TableCell>
                    <TableCell className='font-mono text-xs'>
                      {r.limit_mbps} Mbps · {r.duration_seconds}s / 冷却 {r.cooldown_seconds}s
                    </TableCell>
                    <TableCell>
                      <Switch
                        checked={r.enabled}
                        onCheckedChange={() => toggleMutation.mutate(r)}
                      />
                    </TableCell>
                    <TableCell className='text-right'>
                      <Button
                        size='icon'
                        variant='ghost'
                        onClick={() => deleteMutation.mutate(r.id)}
                      >
                        <Trash2 className='text-destructive size-4' />
                      </Button>
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </CardContent>
      </Card>

      {/* Audit log */}
      <Card>
        <CardHeader>
          <CardTitle className='text-base'>自动限速审计日志</CardTitle>
          <CardDescription>记录触发、过期恢复、人工解除与覆写动作（共 {auditData?.total ?? 0} 条）。</CardDescription>
        </CardHeader>
        <CardContent>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>时间</TableHead>
                <TableHead>用户</TableHead>
                <TableHead>动作 / 模式</TableHead>
                <TableHead>观测 → 限速</TableHead>
                <TableHead>详情</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {(auditData?.audits ?? []).length === 0 ? (
                <TableRow>
                  <TableCell colSpan={5} className='text-muted-foreground py-6 text-center'>
                    暂无审计日志。
                  </TableCell>
                </TableRow>
              ) : (
                (auditData?.audits ?? []).map((a) => (
                  <TableRow key={a.id}>
                    <TableCell className='whitespace-nowrap text-xs'>
                      {formatDateTime(a.triggered_at)}
                    </TableCell>
                    <TableCell>
                      <div className='text-sm'>{a.username}</div>
                      <div className='text-muted-foreground font-mono text-[11px]'>
                        {a.credential_email}
                      </div>
                    </TableCell>
                    <TableCell>
                      <div className='flex gap-1'>
                        <Badge
                          variant={
                            a.action === 'applied'
                              ? 'destructive'
                              : a.action === 'released'
                                ? 'default'
                                : 'secondary'
                          }
                        >
                          {a.action}
                        </Badge>
                        <Badge variant='outline'>{a.trigger_mode}</Badge>
                      </div>
                    </TableCell>
                    <TableCell className='font-mono text-xs'>
                      {a.observed_mbps.toFixed(1)} → {a.applied_limit_mbps.toFixed(1)} Mbps
                    </TableCell>
                    <TableCell className='text-muted-foreground max-w-xs truncate text-xs'>
                      {a.detail || '—'}
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </CardContent>
      </Card>

      <Dialog open={ruleDialogOpen} onOpenChange={setRuleDialogOpen}>
        <DialogContent className='sm:max-w-lg'>
          <DialogHeader>
            <DialogTitle>新建 SpeedMonitor 自动限速规则</DialogTitle>
          </DialogHeader>
          <div className='grid gap-3 sm:grid-cols-2'>
            <div className='space-y-1'>
              <Label>作用域</Label>
              <Select value={scope} onValueChange={(v) => setScope(v as RateLimitScope)}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='global'>全局 (global)</SelectItem>
                  <SelectItem value='package'>指定套餐 (package)</SelectItem>
                  <SelectItem value='user_package'>指定实例 (user_package)</SelectItem>
                </SelectContent>
              </Select>
            </div>
            {scope !== 'global' && (
              <div className='space-y-1'>
                <Label>{scope === 'package' ? '套餐' : '用户套餐实例 ID'}</Label>
                {scope === 'package' ? (
                  <Select value={scopeId} onValueChange={setScopeId}>
                    <SelectTrigger><SelectValue placeholder='选择套餐' /></SelectTrigger>
                    <SelectContent>
                      {packages.map((p) => (
                        <SelectItem key={p.id} value={String(p.id)}>
                          {p.name}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                ) : (
                  <Input type='number' value={scopeId} onChange={(e) => setScopeId(e.target.value)} />
                )}
              </div>
            )}
            <div className='space-y-1'>
              <Label>检测模式</Label>
              <Select value={mode} onValueChange={(v) => setMode(v as RateLimitMode)}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='sustained'>持续超速 (sustained)</SelectItem>
                  <SelectItem value='burst'>突发超速 (burst)</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1'>
              <Label>触发阈值 (Mbps)</Label>
              <Input type='number' value={thresholdMbps} onChange={(e) => setThresholdMbps(e.target.value)} />
            </div>
            {mode === 'sustained' ? (
              <div className='space-y-1'>
                <Label>持续秒数</Label>
                <Input type='number' value={sustainSeconds} onChange={(e) => setSustainSeconds(e.target.value)} />
              </div>
            ) : (
              <>
                <div className='space-y-1'>
                  <Label>观察窗口 (秒)</Label>
                  <Input type='number' value={windowSeconds} onChange={(e) => setWindowSeconds(e.target.value)} />
                </div>
                <div className='space-y-1'>
                  <Label>窗口内突发次数</Label>
                  <Input type='number' value={burstCount} onChange={(e) => setBurstCount(e.target.value)} />
                </div>
              </>
            )}
            <div className='space-y-1'>
              <Label>临时限速目标 (Mbps)</Label>
              <Input type='number' value={limitMbps} onChange={(e) => setLimitMbps(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>惩罚持续秒数</Label>
              <Input type='number' value={durationSeconds} onChange={(e) => setDurationSeconds(e.target.value)} />
            </div>
            <div className='space-y-1'>
              <Label>冷却时间 (秒)</Label>
              <Input type='number' value={cooldownSeconds} onChange={(e) => setCooldownSeconds(e.target.value)} />
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setRuleDialogOpen(false)}>取消</Button>
            <Button disabled={createMutation.isPending} onClick={() => createMutation.mutate()}>
              创建
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
