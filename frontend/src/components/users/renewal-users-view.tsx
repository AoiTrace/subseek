import { useMemo } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, RefreshCw } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  formatDaysUntil,
  type UserOverviewRow,
} from '@/lib/phase3-workflows-api'
import { formatBytes, renewUserPackage } from '@/lib/subseek-api'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Progress } from '@/components/ui/progress'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

interface RenewalUsersViewProps {
  users: UserOverviewRow[]
  onOpenManagePackages: (username: string) => void
}

export function RenewalUsersView({
  users,
  onOpenManagePackages,
}: RenewalUsersViewProps) {
  const qc = useQueryClient()

  const renewalRows = useMemo(() => {
    const items = users
      .filter((u) => u.role !== 'admin')
      .map((u) => {
        const exp = formatDaysUntil(u.nearest_expires_at)
        const ratio = u.traffic_ratio ?? 0
        const urgent =
          (exp.daysLeft !== null && exp.daysLeft <= 14) || ratio >= 0.8
        const primaryPkg = u.packages?.[0]
        return { user: u, exp, ratio, urgent, primaryPkg }
      })

    items.sort((a, b) => {
      if (a.urgent !== b.urgent) return a.urgent ? -1 : 1
      const aDays = a.exp.daysLeft ?? 99999
      const bDays = b.exp.daysLeft ?? 99999
      if (aDays !== bDays) return aDays - bDays
      return b.ratio - a.ratio
    })
    return items
  }, [users])

  const quickRenewMut = useMutation({
    mutationFn: (vars: {
      userPackageId: number
      add_days: number
      reset_usage: boolean
      label: string
      username: string
    }) =>
      renewUserPackage(vars.userPackageId, {
        add_days: vars.add_days,
        add_traffic_bytes: 0,
        reset_usage: vars.reset_usage,
      }),
    onSuccess: (_, vars) => {
      toast.success(`已为 ${vars.username} 执行「${vars.label}」`)
      void qc.invalidateQueries({ queryKey: ['admin-users-overview'] })
      void qc.invalidateQueries({ queryKey: ['admin-user-packages'] })
    },
    onError: handleServerError,
  })

  const urgentCount = renewalRows.filter((r) => r.urgent).length

  return (
    <Card>
      <CardHeader>
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <div>
            <CardTitle className='flex items-center gap-2 text-base'>
              <AlertTriangle className='size-4 text-amber-500' />
              续费视图（优先展示临期 / 已超额用户）
            </CardTitle>
            <CardDescription>
              共 {renewalRows.length} 位普通用户，其中 {urgentCount} 位需重点关注（14天内到期或流量已用 ≥80%）。
            </CardDescription>
          </div>
        </div>
      </CardHeader>
      <CardContent className='p-0'>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>用户 / 备注</TableHead>
              <TableHead>主套餐</TableHead>
              <TableHead>流量进度</TableHead>
              <TableHead>到期时间</TableHead>
              <TableHead className='text-right'>一键快捷续期</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {renewalRows.length === 0 ? (
              <TableRow>
                <TableCell colSpan={5} className='text-muted-foreground py-10 text-center'>
                  暂无需要续费管理的用户。
                </TableCell>
              </TableRow>
            ) : (
              renewalRows.map(({ user, exp, ratio, urgent, primaryPkg }) => {
                const used = user.traffic_used_bytes ?? 0
                const limit = user.traffic_limit_bytes ?? 0
                const pct = Math.min(100, ratio * 100)
                return (
                  <TableRow
                    key={user.username}
                    className={urgent ? 'bg-amber-500/5' : undefined}
                  >
                    <TableCell>
                      <div className='flex items-center gap-2 font-medium'>
                        {user.username}
                        {urgent && (
                          <Badge variant='destructive' className='text-[10px]'>
                            {exp.daysLeft !== null && exp.daysLeft < 0
                              ? '已过期'
                              : ratio >= 1
                                ? '已超额'
                                : '临期/预警'}
                          </Badge>
                        )}
                      </div>
                      <div className='text-muted-foreground text-xs'>
                        {user.remark || user.nickname || '—'}
                      </div>
                    </TableCell>
                    <TableCell>
                      {user.primary_package_name ? (
                        <div className='flex items-center gap-1.5'>
                          <Badge variant='outline' className='text-xs'>
                            {user.primary_package_name}
                          </Badge>
                          {(user.active_package_count ?? 0) > 1 && (
                            <span className='text-muted-foreground text-[11px]'>
                              +{user.active_package_count! - 1}
                            </span>
                          )}
                        </div>
                      ) : (
                        <span className='text-muted-foreground text-xs'>未绑定</span>
                      )}
                    </TableCell>
                    <TableCell className='min-w-[170px]'>
                      <div className='flex justify-between font-mono text-xs'>
                        <span>
                          {formatBytes(used)} / {limit > 0 ? formatBytes(limit) : '无限'}
                        </span>
                        <span className={ratio >= 0.8 ? 'text-destructive font-semibold' : ''}>
                          {limit > 0 ? `${pct.toFixed(0)}%` : '—'}
                        </span>
                      </div>
                      <Progress value={pct} max={100} className='mt-1 h-1.5' />
                    </TableCell>
                    <TableCell className='text-xs'>
                      <span
                        className={
                          exp.tone === 'danger'
                            ? 'text-destructive font-semibold'
                            : exp.tone === 'warning'
                              ? 'text-amber-600 dark:text-amber-400 font-medium'
                              : ''
                        }
                      >
                        {exp.label}
                      </span>
                    </TableCell>
                    <TableCell className='text-right'>
                      {primaryPkg ? (
                        <div className='flex flex-wrap justify-end gap-1'>
                          <Button
                            size='sm'
                            variant='outline'
                            className='h-7 px-2 text-xs'
                            disabled={quickRenewMut.isPending}
                            onClick={() =>
                              quickRenewMut.mutate({
                                userPackageId: primaryPkg.id,
                                add_days: 7,
                                reset_usage: false,
                                label: '+7天',
                                username: user.username,
                              })
                            }
                          >
                            +7天
                          </Button>
                          <Button
                            size='sm'
                            variant='outline'
                            className='h-7 px-2 text-xs'
                            disabled={quickRenewMut.isPending}
                            onClick={() =>
                              quickRenewMut.mutate({
                                userPackageId: primaryPkg.id,
                                add_days: 30,
                                reset_usage: false,
                                label: '+30天',
                                username: user.username,
                              })
                            }
                          >
                            +30天
                          </Button>
                          <Button
                            size='sm'
                            variant='outline'
                            className='h-7 px-2 text-xs'
                            disabled={quickRenewMut.isPending}
                            onClick={() =>
                              quickRenewMut.mutate({
                                userPackageId: primaryPkg.id,
                                add_days: 365,
                                reset_usage: false,
                                label: '+365天',
                                username: user.username,
                              })
                            }
                          >
                            +365天
                          </Button>
                          <Button
                            size='sm'
                            variant='secondary'
                            className='h-7 px-2 text-xs'
                            disabled={quickRenewMut.isPending}
                            onClick={() =>
                              quickRenewMut.mutate({
                                userPackageId: primaryPkg.id,
                                add_days: 0,
                                reset_usage: true,
                                label: '重置流量',
                                username: user.username,
                              })
                            }
                          >
                            <RefreshCw className='mr-1 size-3' />
                            重置流量
                          </Button>
                        </div>
                      ) : (
                        <Button
                          size='sm'
                          variant='outline'
                          className='h-7 text-xs'
                          onClick={() => onOpenManagePackages(user.username)}
                        >
                          绑定套餐
                        </Button>
                      )}
                    </TableCell>
                  </TableRow>
                )
              })
            )}
          </TableBody>
        </Table>
      </CardContent>
    </Card>
  )
}
