import { useMemo, useState } from 'react'
import {
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  Copy,
  Gauge,
  KeyRound,
  Layers,
  MoreHorizontal,
  Pencil,
  RefreshCw,
  Send,
  Trash2,
} from 'lucide-react'
import {
  formatDaysUntil,
  type UserOverviewRow,
} from '@/lib/phase3-workflows-api'
import { formatBps, formatBytes } from '@/lib/subseek-api'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Progress } from '@/components/ui/progress'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

type SortField = 'used' | 'ratio' | 'expires' | 'speed' | null

interface UsersOverviewTableProps {
  users: UserOverviewRow[]
  currentUsername?: string
  statusPending: boolean
  onToggleStatus: (username: string, isActive: boolean) => void
  onRenderSubFetch: (user: UserOverviewRow) => React.ReactNode
  onRenderCustomCode: (user: UserOverviewRow) => React.ReactNode
  onManagePackages: (username: string) => void
  onManageOverrides: (username: string) => void
  onResetCredentials: (user: UserOverviewRow) => void
  onCopySubLinks: (user: UserOverviewRow) => void
  onManageStaticSubs: (username: string) => void
  onEditRemark: (username: string, remark: string) => void
  onResetPassword: (username: string) => void
  onDeleteUser: (username: string) => void
}

export function UsersOverviewTable({
  users,
  currentUsername,
  statusPending,
  onToggleStatus,
  onRenderSubFetch,
  onRenderCustomCode,
  onManagePackages,
  onManageOverrides,
  onResetCredentials,
  onCopySubLinks,
  onManageStaticSubs,
  onEditRemark,
  onResetPassword,
  onDeleteUser,
}: UsersOverviewTableProps) {
  const [sortField, setSortField] = useState<SortField>(null)
  const [sortDir, setSortDir] = useState<'asc' | 'desc'>('desc')

  const handleSort = (field: Exclude<SortField, null>) => {
    if (sortField === field) {
      setSortDir((d) => (d === 'asc' ? 'desc' : 'asc'))
    } else {
      setSortField(field)
      setSortDir(field === 'expires' ? 'asc' : 'desc')
    }
  }

  const sortedUsers = useMemo(() => {
    if (!sortField) return users
    const copy = [...users]
    copy.sort((a, b) => {
      let av = 0
      let bv = 0
      if (sortField === 'used') {
        av = a.traffic_used_bytes ?? 0
        bv = b.traffic_used_bytes ?? 0
      } else if (sortField === 'ratio') {
        av = a.traffic_ratio ?? 0
        bv = b.traffic_ratio ?? 0
      } else if (sortField === 'expires') {
        av = a.nearest_expires_at ? new Date(a.nearest_expires_at).getTime() : Number.MAX_SAFE_INTEGER
        bv = b.nearest_expires_at ? new Date(b.nearest_expires_at).getTime() : Number.MAX_SAFE_INTEGER
      } else if (sortField === 'speed') {
        av = (a.live_up_bps ?? 0) + (a.live_down_bps ?? 0)
        bv = (b.live_up_bps ?? 0) + (b.live_down_bps ?? 0)
      }
      return sortDir === 'asc' ? av - bv : bv - av
    })
    return copy
  }, [users, sortField, sortDir])

  const renderSortIcon = (field: Exclude<SortField, null>) => {
    if (sortField !== field) return <ArrowUpDown className='text-muted-foreground ml-1 size-3' />
    return sortDir === 'asc' ? (
      <ArrowUp className='text-primary ml-1 size-3' />
    ) : (
      <ArrowDown className='text-primary ml-1 size-3' />
    )
  }

  return (
    <div className='overflow-x-auto'>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className='min-w-[140px]'>用户 / 备注</TableHead>
            <TableHead className='min-w-[120px]'>Telegram</TableHead>
            <TableHead className='min-w-[200px]'>
              <div className='flex items-center gap-1'>
                <button
                  type='button'
                  className='hover:text-foreground inline-flex items-center font-medium'
                  onClick={() => handleSort('used')}
                >
                  套餐 / 已用流量
                  {renderSortIcon('used')}
                </button>
                <span className='text-muted-foreground'>/</span>
                <button
                  type='button'
                  className='hover:text-foreground inline-flex items-center text-xs'
                  onClick={() => handleSort('ratio')}
                >
                  比例
                  {renderSortIcon('ratio')}
                </button>
              </div>
            </TableHead>
            <TableHead className='min-w-[140px]'>
              <button
                type='button'
                className='hover:text-foreground inline-flex items-center font-medium'
                onClick={() => handleSort('expires')}
              >
                到期时间
                {renderSortIcon('expires')}
              </button>
            </TableHead>
            <TableHead className='min-w-[130px]'>
              <button
                type='button'
                className='hover:text-foreground inline-flex items-center font-medium'
                onClick={() => handleSort('speed')}
              >
                实时网速
                {renderSortIcon('speed')}
              </button>
            </TableHead>
            <TableHead className='w-[110px]'>自定义短链</TableHead>
            <TableHead className='w-[72px] text-center'>状态</TableHead>
            <TableHead className='w-[140px]'>订阅获取</TableHead>
            <TableHead className='w-[80px] text-right'>操作</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {sortedUsers.length === 0 ? (
            <TableRow>
              <TableCell colSpan={9} className='text-muted-foreground py-10 text-center text-sm'>
                当前没有可显示的用户
              </TableCell>
            </TableRow>
          ) : (
            sortedUsers.map((user) => {
              const isAdminRow = user.role === 'admin'
              const isSelf = user.username === currentUsername
              const tgBound = Boolean(
                user.telegram_bound || user.telegram_id || user.telegram_username
              )
              const used = user.traffic_used_bytes ?? 0
              const limit = user.traffic_limit_bytes ?? 0
              const ratio = user.traffic_ratio ?? (limit > 0 ? used / limit : 0)
              const pct = Math.min(100, ratio * 100)
              const exp = formatDaysUntil(user.nearest_expires_at)

              return (
                <TableRow key={user.username}>
                  <TableCell>
                    <div className='flex items-center gap-1.5 font-medium'>
                      <span>{user.username}</span>
                      {isAdminRow && (
                        <Badge variant='default' className='px-1.5 py-0 text-[10px]'>
                          管理员
                        </Badge>
                      )}
                    </div>
                    <div className='text-muted-foreground flex items-center gap-1 text-xs'>
                      <span className='max-w-[140px] truncate' title={user.remark || user.email}>
                        {user.remark || user.nickname || user.email || '—'}
                      </span>
                      <Button
                        variant='ghost'
                        size='icon'
                        className='h-5 w-5 shrink-0'
                        onClick={() => onEditRemark(user.username, user.remark || '')}
                      >
                        <Pencil className='size-3' />
                      </Button>
                    </div>
                  </TableCell>

                  <TableCell>
                    {tgBound ? (
                      <Badge
                        variant='outline'
                        className='border-sky-500/40 bg-sky-500/10 text-[11px] text-sky-600 dark:text-sky-400'
                      >
                        <Send className='mr-1 size-3' />
                        {user.telegram_username
                          ? `@${user.telegram_username.replace(/^@/, '')}`
                          : `ID:${user.telegram_id}`}
                      </Badge>
                    ) : (
                      <span className='text-muted-foreground text-xs'>未绑定</span>
                    )}
                  </TableCell>

                  <TableCell>
                    <div className='space-y-1'>
                      <div className='flex items-center justify-between gap-2 text-xs'>
                        <span className='truncate font-medium'>
                          {user.primary_package_name ? (
                            <Badge variant='secondary' className='px-1.5 py-0 text-[10px]'>
                              {user.primary_package_name}
                              {(user.active_package_count ?? 0) > 1
                                ? ` +${user.active_package_count! - 1}`
                                : ''}
                            </Badge>
                          ) : (
                            <span className='text-muted-foreground'>无套餐</span>
                          )}
                        </span>
                        <span className='font-mono text-[11px]'>
                          {limit > 0 ? `${pct.toFixed(0)}%` : '—'}
                        </span>
                      </div>
                      <div className='text-muted-foreground font-mono text-[11px]'>
                        {formatBytes(used)} / {limit > 0 ? formatBytes(limit) : '无限'}
                      </div>
                      {limit > 0 && (
                        <Progress value={pct} max={100} className='h-1.5' />
                      )}
                    </div>
                  </TableCell>

                  <TableCell className='text-xs'>
                    <span
                      className={
                        exp.tone === 'danger'
                          ? 'text-destructive font-semibold'
                          : exp.tone === 'warning'
                            ? 'text-amber-600 dark:text-amber-400 font-medium'
                            : 'text-muted-foreground'
                      }
                    >
                      {user.primary_package_name ? exp.label : '—'}
                    </span>
                  </TableCell>

                  <TableCell className='font-mono text-[11px]'>
                    <div>
                      ↑ {formatBps(user.live_up_bps ?? 0)}
                    </div>
                    <div>
                      ↓ {formatBps(user.live_down_bps ?? 0)}
                    </div>
                    {(user.online_ip_count ?? 0) > 0 && (
                      <div className='text-emerald-600 dark:text-emerald-400'>
                        {user.online_ip_count} IP 在线
                      </div>
                    )}
                  </TableCell>

                  <TableCell>{onRenderCustomCode(user)}</TableCell>

                  <TableCell className='text-center'>
                    <Switch
                      checked={user.is_active}
                      disabled={statusPending || isSelf || isAdminRow}
                      onCheckedChange={(checked) => onToggleStatus(user.username, checked)}
                    />
                  </TableCell>

                  <TableCell>{onRenderSubFetch(user)}</TableCell>

                  <TableCell className='text-right'>
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button size='icon' variant='ghost' className='h-8 w-8'>
                          <MoreHorizontal className='size-4' />
                        </Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align='end' className='w-52'>
                        <DropdownMenuItem onClick={() => onManagePackages(user.username)}>
                          <Layers className='mr-2 size-4' />
                          管理套餐 / 续期
                        </DropdownMenuItem>
                        <DropdownMenuItem onClick={() => onManageOverrides(user.username)}>
                          <Gauge className='mr-2 size-4' />
                          单用户 & 单节点限速覆写
                        </DropdownMenuItem>
                        <DropdownMenuItem onClick={() => onResetCredentials(user)}>
                          <RefreshCw className='mr-2 size-4' />
                          重置订阅与子账户凭据
                        </DropdownMenuItem>
                        <DropdownMenuItem onClick={() => onCopySubLinks(user)}>
                          <Copy className='mr-2 size-4' />
                          复制各客户端订阅链接
                        </DropdownMenuItem>
                        {!isAdminRow && (
                          <>
                            <DropdownMenuSeparator />
                            <DropdownMenuItem onClick={() => onManageStaticSubs(user.username)}>
                              管理静态订阅
                            </DropdownMenuItem>
                            <DropdownMenuItem
                              onClick={() => onEditRemark(user.username, user.remark || '')}
                            >
                              <Pencil className='mr-2 size-4' />
                              编辑备注
                            </DropdownMenuItem>
                            <DropdownMenuItem onClick={() => onResetPassword(user.username)}>
                              <KeyRound className='mr-2 size-4' />
                              重置密码
                            </DropdownMenuItem>
                            <DropdownMenuSeparator />
                            <DropdownMenuItem
                              variant='destructive'
                              onClick={() => onDeleteUser(user.username)}
                            >
                              <Trash2 className='mr-2 size-4' />
                              删除用户
                            </DropdownMenuItem>
                          </>
                        )}
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </TableCell>
                </TableRow>
              )
            })
          )}
        </TableBody>
      </Table>
    </div>
  )
}
