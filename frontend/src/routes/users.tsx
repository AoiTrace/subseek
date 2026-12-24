// @ts-nocheck
import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link, redirect } from '@tanstack/react-router'
import {
  CalendarClock,
  LayoutList,
  Pencil,
  Plus,
  RefreshCw,
  Ticket,
  Wrench,
} from 'lucide-react'
import { toast } from 'sonner'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import {
  fetchUsersOverview,
  fixUserBillingCycles,
  resetAdminUserPackageCredentials,
  rotateUserSubscriptionToken,
  type UserOverviewRow,
} from '@/lib/phase3-workflows-api'
import { profileQueryFn } from '@/lib/profile'
import { bindUserPackage, listAdminPackages } from '@/lib/subseek-api'
import { useAuthStore } from '@/stores/auth-store'
import { RenewalUsersView } from '@/components/users/renewal-users-view'
import { UserOverrideDialog } from '@/components/users/user-override-dialog'
import { UserPackagesDialog } from '@/components/users/user-packages-dialog'
import { UserSubLinksDialog } from '@/components/users/user-sub-links-dialog'
import { UsersOverviewTable } from '@/components/users/users-overview-table'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'

export const Route = createFileRoute('/users')({
  beforeLoad: () => {
    const token = useAuthStore.getState().auth.accessToken
    if (!token) {
      throw redirect({ to: '/' })
    }
  },
  component: UsersPage,
})

const STORAGE_USERS_VIEW = 'subseek_users_view_mode'

type SubscriptionFetchPayload = {
  username: string
  enabled: boolean
  duration_seconds?: number
}

type ResetState = {
  username: string
  password: string
}

type CreateState = {
  username: string
  email: string
  nickname: string
  password: string
  remark: string
  subscriptionIds: number[]
  initialPackageId: string
  initialPackageDays: string
}

type SubscriptionManageState = {
  username: string
  selectedIds: number[]
  initialized: boolean
}

const SUBSCRIPTION_FETCH_DURATIONS = [
  { label: '10 分钟', seconds: 600 },
  { label: '1 小时', seconds: 3600 },
  { label: '1 天', seconds: 86400 },
  { label: '7 天', seconds: 7 * 86400 },
]

const formatFetchUntil = (until: number) =>
  new Date(until * 1000).toLocaleString('zh-CN', {
    month: 'numeric',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })

function SubscriptionFetchControl({
  user,
  pending,
  onChange,
}: {
  user: UserOverviewRow
  pending: boolean
  onChange: (payload: SubscriptionFetchPayload) => void
}) {
  const [open, setOpen] = useState(false)
  const enabled = user.subscription_fetch !== 'off'
  const until = user.subscription_fetch_until ?? 0
  return (
    <div className='flex items-center gap-1.5'>
      <Switch
        checked={enabled}
        disabled={pending}
        onCheckedChange={(checked) => onChange({ username: user.username, enabled: checked })}
      />
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <Button variant='ghost' size='sm' className='h-7 px-1.5 text-[11px]' disabled={pending}>
            {enabled && until > 0 ? (
              <span className='text-muted-foreground'>{formatFetchUntil(until)} 关</span>
            ) : (
              '限时'
            )}
          </Button>
        </PopoverTrigger>
        <PopoverContent className='w-40 p-2' align='start'>
          <div className='space-y-1'>
            <Label className='text-xs'>限时打开，到期自动关闭</Label>
            {SUBSCRIPTION_FETCH_DURATIONS.map((item) => (
              <Button
                key={item.seconds}
                size='sm'
                variant='outline'
                className='h-7 w-full text-xs'
                disabled={pending}
                onClick={() => {
                  onChange({
                    username: user.username,
                    enabled: true,
                    duration_seconds: item.seconds,
                  })
                  setOpen(false)
                }}
              >
                {item.label}
              </Button>
            ))}
          </div>
        </PopoverContent>
      </Popover>
    </div>
  )
}

const generatePassword = (length = 12) => {
  const alphabet = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789'
  return Array.from(
    { length },
    () => alphabet[Math.floor(Math.random() * alphabet.length)]
  ).join('')
}

function getInitialUsersView(): 'full' | 'renewal' {
  try {
    return localStorage.getItem(STORAGE_USERS_VIEW) === 'renewal' ? 'renewal' : 'full'
  } catch {
    return 'full'
  }
}

function UsersPage() {
  const { auth } = useAuthStore()
  const queryClient = useQueryClient()

  const [viewMode, setViewMode] = useState<'full' | 'renewal'>(getInitialUsersView)
  useEffect(() => {
    try {
      localStorage.setItem(STORAGE_USERS_VIEW, viewMode)
    } catch {
      // ignore
    }
  }, [viewMode])

  const [resetState, setResetState] = useState<ResetState | null>(null)
  const [deleteUsername, setDeleteUsername] = useState<string | null>(null)
  const [createOpen, setCreateOpen] = useState(false)
  const [createState, setCreateState] = useState<CreateState>({
    username: '',
    email: '',
    nickname: '',
    password: generatePassword(),
    remark: '',
    subscriptionIds: [],
    initialPackageId: 'none',
    initialPackageDays: '30',
  })
  const [subscriptionManageState, setSubscriptionManageState] =
    useState<SubscriptionManageState | null>(null)
  const [remarkEditState, setRemarkEditState] = useState<{
    username: string
    remark: string
  } | null>(null)
  const [customCodeEditUser, setCustomCodeEditUser] = useState<string | null>(null)
  const [customCodeInput, setCustomCodeInput] = useState('')
  const [searchKeyword, setSearchKeyword] = useState('')

  // Phase 3 dialogs
  const [pkgManageUser, setPkgManageUser] = useState<string | null>(null)
  const [overrideUser, setOverrideUser] = useState<string | null>(null)
  const [subLinksUser, setSubLinksUser] = useState<UserOverviewRow | null>(null)

  const {
    data: profile,
    isLoading: profileLoading,
    isError: profileError,
  } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
    staleTime: 5 * 60 * 1000,
  })

  const isAdmin = Boolean(profile?.is_admin)

  const overviewQuery = useQuery({
    queryKey: ['admin-users-overview'],
    queryFn: fetchUsersOverview,
    enabled: Boolean(isAdmin && auth.accessToken),
    staleTime: 20 * 1000,
    refetchInterval: 30 * 1000,
  })

  const packagesQuery = useQuery({
    queryKey: ['admin-packages'],
    queryFn: () => listAdminPackages(false),
    enabled: Boolean(isAdmin && auth.accessToken),
    staleTime: 60 * 1000,
  })

  const subscriptionsQuery = useQuery({
    queryKey: ['admin-all-subscriptions'],
    queryFn: async () => {
      const response = await api.get('/api/subscriptions')
      return response.data?.subscriptions ?? []
    },
    enabled: Boolean(isAdmin && auth.accessToken),
    staleTime: 60 * 1000,
  })

  const userSubscriptionsQuery = useQuery({
    queryKey: ['user-subscriptions', subscriptionManageState?.username],
    queryFn: async () => {
      if (!subscriptionManageState?.username) return { subscription_ids: [] }
      const response = await api.get(
        `/api/admin/users/${subscriptionManageState.username}/subscriptions`
      )
      return response.data as { subscription_ids: number[] }
    },
    enabled: Boolean(subscriptionManageState?.username && isAdmin && auth.accessToken),
    staleTime: 30 * 1000,
  })

  const invalidateUsers = () => {
    void queryClient.invalidateQueries({ queryKey: ['admin-users-overview'] })
    void queryClient.invalidateQueries({ queryKey: ['admin-users'] })
  }

  const fixCyclesMutation = useMutation({
    mutationFn: fixUserBillingCycles,
    onSuccess: (res) => {
      toast.success(
        res.message ||
          `计费周期修复完成（检查 ${res.checked ?? 0}，修复 ${res.fixed ?? 0}）`
      )
      invalidateUsers()
    },
    onError: handleServerError,
  })

  const statusMutation = useMutation({
    mutationFn: async (payload: { username: string; is_active: boolean }) => {
      await api.post('/api/admin/users/status', payload)
    },
    onSuccess: () => {
      invalidateUsers()
      toast.success('用户状态已更新')
    },
    onError: handleServerError,
  })

  const resetMutation = useMutation({
    mutationFn: async (payload: ResetState) => {
      const response = await api.post('/api/admin/users/reset-password', {
        username: payload.username,
        new_password: payload.password,
      })
      return response.data as { username: string; password: string }
    },
    onSuccess: (data) => {
      toast.success('密码已重置并已复制')
      invalidateUsers()
      setResetState(null)
      if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
        navigator.clipboard.writeText(data.password).catch(() => null)
      }
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: async (username: string) => {
      await api.post('/api/admin/users/delete', { username })
    },
    onSuccess: () => {
      toast.success('用户已删除')
      invalidateUsers()
      setDeleteUsername(null)
    },
    onError: handleServerError,
  })

  const createMutation = useMutation({
    mutationFn: async (payload: CreateState) => {
      const pkgId =
        payload.initialPackageId !== 'none' ? Number(payload.initialPackageId) : undefined
      const response = await api.post('/api/admin/users/create', {
        username: payload.username,
        email: payload.email,
        nickname: payload.nickname,
        password: payload.password,
        remark: payload.remark,
        ...(pkgId ? { initial_package_id: pkgId } : {}),
      })
      const userData = response.data as {
        username: string
        email: string
        nickname: string
        role: string
        password: string
        initial_package_bound?: boolean
      }

      if (payload.subscriptionIds.length > 0) {
        await api.put(`/api/admin/users/${userData.username}/subscriptions`, {
          subscription_ids: payload.subscriptionIds,
        })
      }

      // Ensure initial package binding even if backend /users/create does not process initial_package_id
      if (pkgId && !userData.initial_package_bound) {
        try {
          const days = Number(payload.initialPackageDays)
          await bindUserPackage({
            username: userData.username,
            package_id: pkgId,
            label: '初始套餐',
            traffic_limit_bytes: 0,
            duration_days: Number.isFinite(days) && days > 0 ? days : undefined,
          })
        } catch {
          // Ignore duplicate bind error if backend already auto-bound it
        }
      }

      return userData
    },
    onSuccess: (data) => {
      toast.success('用户已创建，初始密码已复制')
      invalidateUsers()
      void queryClient.invalidateQueries({ queryKey: ['admin-user-packages'] })
      setCreateOpen(false)
      setCreateState({
        username: '',
        email: '',
        nickname: '',
        password: generatePassword(),
        remark: '',
        subscriptionIds: [],
        initialPackageId: 'none',
        initialPackageDays: '30',
      })
      if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
        navigator.clipboard.writeText(data.password).catch(() => null)
      }
    },
    onError: handleServerError,
  })

  const updateSubscriptionsMutation = useMutation({
    mutationFn: async (payload: { username: string; subscription_ids: number[] }) => {
      await api.put(`/api/admin/users/${payload.username}/subscriptions`, {
        subscription_ids: payload.subscription_ids,
      })
    },
    onSuccess: (_, variables) => {
      toast.success('静态订阅已更新')
      void queryClient.invalidateQueries({ queryKey: ['user-subscriptions', variables.username] })
      setSubscriptionManageState(null)
    },
    onError: handleServerError,
  })

  const remarkMutation = useMutation({
    mutationFn: async (payload: { username: string; remark: string }) => {
      await api.post('/api/admin/users/remark', payload)
    },
    onSuccess: () => {
      invalidateUsers()
      toast.success('备注已更新')
      setRemarkEditState(null)
    },
    onError: handleServerError,
  })

  const customCodeMutation = useMutation({
    mutationFn: async (payload: { username: string; custom_short_code: string }) => {
      await api.post('/api/admin/users/custom-short-code', payload)
    },
    onSuccess: () => {
      invalidateUsers()
      void queryClient.invalidateQueries({ queryKey: ['user-subscriptions'] })
      toast.success('自定义短链已更新')
      setCustomCodeEditUser(null)
      setCustomCodeInput('')
    },
    onError: handleServerError,
  })

  const subscriptionFetchMutation = useMutation({
    mutationFn: async (payload: SubscriptionFetchPayload) => {
      await api.post('/api/admin/users/subscription-fetch', payload)
    },
    onSuccess: (_, payload) => {
      invalidateUsers()
      toast.success(payload.enabled ? '订阅获取已打开' : '订阅获取已关闭，该用户的订阅链接将被拒绝')
    },
    onError: handleServerError,
  })

  const resetCredentialsMutation = useMutation({
    mutationFn: async (user: UserOverviewRow) => {
      let tokenRotated = false
      let pkgCount = 0
      try {
        await rotateUserSubscriptionToken(user.username)
        tokenRotated = true
      } catch {
        // Endpoint may not be supported on older backend build
      }
      for (const pkg of user.packages ?? []) {
        await resetAdminUserPackageCredentials(pkg.id)
        pkgCount++
      }
      if (!tokenRotated && pkgCount === 0) {
        throw new Error('该用户暂无可轮换的套餐子账户凭据')
      }
      return { tokenRotated, pkgCount }
    },
    onSuccess: (res) => {
      toast.success(
        `已轮换凭据：${res.tokenRotated ? '个人订阅 Token + ' : ''}${res.pkgCount} 个套餐子账户凭据`
      )
      invalidateUsers()
      void queryClient.invalidateQueries({ queryKey: ['admin-user-packages'] })
    },
    onError: handleServerError,
  })

  const toggleSubscriptionSelection = (id: number, nextState?: boolean) => {
    setSubscriptionManageState((prev) => {
      if (!prev) return prev
      const alreadySelected = prev.selectedIds.includes(id)
      const shouldSelect = typeof nextState === 'boolean' ? nextState : !alreadySelected
      if (shouldSelect === alreadySelected) {
        if (!prev.initialized) return { ...prev, initialized: true }
        return prev
      }
      const selectedIds = shouldSelect
        ? [...prev.selectedIds, id]
        : prev.selectedIds.filter((existingId) => existingId !== id)
      return { ...prev, selectedIds, initialized: true }
    })
  }

  const allUsers = useMemo(() => overviewQuery.data?.users ?? [], [overviewQuery.data])
  const filteredUsers = useMemo(() => {
    const q = searchKeyword.trim().toLowerCase()
    if (!q) return allUsers
    return allUsers.filter(
      (u) =>
        u.username.toLowerCase().includes(q) ||
        (u.nickname ?? '').toLowerCase().includes(q) ||
        (u.email ?? '').toLowerCase().includes(q) ||
        (u.remark ?? '').toLowerCase().includes(q) ||
        (u.telegram_username ?? '').toLowerCase().includes(q) ||
        (u.primary_package_name ?? '').toLowerCase().includes(q)
    )
  }, [allUsers, searchKeyword])

  useEffect(() => {
    if (!subscriptionManageState || subscriptionManageState.initialized) return
    if (!userSubscriptionsQuery.isSuccess) return
    const serverIds = userSubscriptionsQuery.data?.subscription_ids ?? []
    setSubscriptionManageState((prev) => {
      if (!prev || prev.initialized || prev.username !== subscriptionManageState.username) {
        return prev
      }
      return { ...prev, selectedIds: serverIds, initialized: true }
    })
  }, [subscriptionManageState, userSubscriptionsQuery.isSuccess, userSubscriptionsQuery.data])

  if (profileLoading) {
    return (
      <div className='bg-background min-h-svh'>
        <main className='mx-auto w-full max-w-6xl px-4 py-8 pt-24 sm:px-6'>
          <Card className='border-dashed shadow-none'>
            <CardHeader>
              <CardTitle>加载中…</CardTitle>
              <CardDescription>正在获取管理员信息，请稍候。</CardDescription>
            </CardHeader>
          </Card>
        </main>
      </div>
    )
  }

  if (!isAdmin || profileError) {
    return (
      <div className='bg-background min-h-svh'>
        <main className='mx-auto flex w-full max-w-3xl flex-col items-center justify-center gap-4 px-4 py-20 pt-24 text-center sm:px-6'>
          <Card className='w-full border-dashed shadow-none'>
            <CardHeader>
              <CardTitle>权限不足</CardTitle>
              <CardDescription>只有管理员可以访问用户管理页面。</CardDescription>
            </CardHeader>
          </Card>
        </main>
      </div>
    )
  }

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 py-8 pt-24 sm:px-6'>
        <section className='flex flex-wrap items-end justify-between gap-3'>
          <div>
            <h1 className='text-3xl font-semibold tracking-tight'>用户管理</h1>
            <p className='text-muted-foreground mt-1 text-sm'>
              管理账号状态、Telegram 绑定、套餐流量进度、到期续费、限速覆写及子账户凭据轮换。
            </p>
          </div>

          <div className='flex flex-wrap items-center gap-2'>
            <div className='flex rounded-md border p-0.5'>
              <Button
                size='sm'
                variant={viewMode === 'full' ? 'default' : 'ghost'}
                className='h-7 px-2.5 text-xs'
                onClick={() => setViewMode('full')}
              >
                <LayoutList className='mr-1 size-3.5' />
                完整视图
              </Button>
              <Button
                size='sm'
                variant={viewMode === 'renewal' ? 'default' : 'ghost'}
                className='h-7 px-2.5 text-xs'
                onClick={() => setViewMode('renewal')}
              >
                <CalendarClock className='mr-1 size-3.5' />
                续费视图
              </Button>
            </div>
            <Button
              size='sm'
              variant='outline'
              disabled={fixCyclesMutation.isPending}
              onClick={() => fixCyclesMutation.mutate()}
            >
              <Wrench className='mr-1.5 size-4' />
              {fixCyclesMutation.isPending ? '修复中...' : '修复周期'}
            </Button>
            <Button size='sm' variant='outline' asChild>
              <Link to='/redeem-codes'>
                <Ticket className='mr-1.5 size-4' />
                兑换码
              </Link>
            </Button>
            <Button
              size='sm'
              onClick={() => {
                setCreateState({
                  username: '',
                  email: '',
                  nickname: '',
                  password: generatePassword(),
                  remark: '',
                  subscriptionIds: [],
                  initialPackageId: 'none',
                  initialPackageDays: '30',
                })
                setCreateOpen(true)
              }}
            >
              <Plus className='mr-1.5 size-4' />
              新增用户
            </Button>
          </div>
        </section>

        <div className='flex flex-wrap items-center justify-between gap-2'>
          <Input
            placeholder='搜索用户名 / 昵称 / 备注 / Telegram / 套餐...'
            value={searchKeyword}
            onChange={(e) => setSearchKeyword(e.target.value)}
            className='max-w-sm'
          />
          <div className='flex items-center gap-2'>
            {overviewQuery.data?.fromFallback && (
              <Badge variant='outline' className='text-[11px]'>
                兼容聚合视图
              </Badge>
            )}
            <Button
              size='sm'
              variant='ghost'
              onClick={() => void overviewQuery.refetch()}
            >
              <RefreshCw className='mr-1.5 size-3.5' />
              刷新
            </Button>
          </div>
        </div>

        {viewMode === 'renewal' ? (
          <RenewalUsersView
            users={filteredUsers}
            onOpenManagePackages={(u) => setPkgManageUser(u)}
          />
        ) : (
          <Card>
            <CardHeader className='pb-3'>
              <CardTitle>账号列表 ({filteredUsers.length})</CardTitle>
              <CardDescription>
                点击「套餐 / 已用流量」「比例」「到期时间」「实时网速」表头可升降序排列。
              </CardDescription>
            </CardHeader>
            <CardContent className='p-0'>
              <UsersOverviewTable
                users={filteredUsers}
                currentUsername={profile?.username}
                statusPending={statusMutation.isPending}
                onToggleStatus={(username, is_active) =>
                  statusMutation.mutate({ username, is_active })
                }
                onRenderSubFetch={(user) => (
                  <SubscriptionFetchControl
                    user={user}
                    pending={subscriptionFetchMutation.isPending}
                    onChange={(payload) => subscriptionFetchMutation.mutate(payload)}
                  />
                )}
                onRenderCustomCode={(user) => {
                  const code = user.custom_user_short_code || ''
                  return (
                    <Popover
                      open={customCodeEditUser === user.username}
                      onOpenChange={(open) => {
                        if (open) {
                          setCustomCodeEditUser(user.username)
                          setCustomCodeInput(code)
                        } else {
                          setCustomCodeEditUser(null)
                        }
                      }}
                    >
                      <PopoverTrigger asChild>
                        <Button variant='ghost' size='sm' className='h-7 px-2 font-mono text-xs'>
                          {code ? (
                            <Tooltip>
                              <TooltipTrigger asChild>
                                <span>{code.length > 6 ? `${code.slice(0, 6)}…` : code}</span>
                              </TooltipTrigger>
                              {code.length > 6 && <TooltipContent>{code}</TooltipContent>}
                            </Tooltip>
                          ) : (
                            <span className='text-muted-foreground'>设置</span>
                          )}
                        </Button>
                      </PopoverTrigger>
                      <PopoverContent className='w-64 p-3' align='start'>
                        <div className='space-y-2'>
                          <Label className='text-xs'>自定义用户短链</Label>
                          <Input
                            value={customCodeInput}
                            onChange={(e) =>
                              setCustomCodeInput(e.target.value.replace(/[^a-zA-Z0-9]/g, ''))
                            }
                            placeholder='仅字母数字，留空清除'
                            className='h-8 font-mono text-xs'
                          />
                          <div className='flex gap-2'>
                            <Button
                              size='sm'
                              className='h-7 flex-1 text-xs'
                              disabled={customCodeMutation.isPending}
                              onClick={() =>
                                customCodeMutation.mutate({
                                  username: user.username,
                                  custom_short_code: customCodeInput,
                                })
                              }
                            >
                              保存
                            </Button>
                            {code && (
                              <Button
                                size='sm'
                                variant='outline'
                                className='h-7 text-xs'
                                disabled={customCodeMutation.isPending}
                                onClick={() =>
                                  customCodeMutation.mutate({
                                    username: user.username,
                                    custom_short_code: '',
                                  })
                                }
                              >
                                清除
                              </Button>
                            )}
                          </div>
                        </div>
                      </PopoverContent>
                    </Popover>
                  )
                }}
                onManagePackages={(u) => setPkgManageUser(u)}
                onManageOverrides={(u) => setOverrideUser(u)}
                onResetCredentials={(u) => resetCredentialsMutation.mutate(u)}
                onCopySubLinks={(u) => setSubLinksUser(u)}
                onManageStaticSubs={(username) =>
                  setSubscriptionManageState({
                    username,
                    selectedIds: [],
                    initialized: false,
                  })
                }
                onEditRemark={(username, remark) =>
                  setRemarkEditState({ username, remark })
                }
                onResetPassword={(username) =>
                  setResetState({
                    username,
                    password: generatePassword(),
                  })
                }
                onDeleteUser={(u) => setDeleteUsername(u)}
              />
            </CardContent>
          </Card>
        )}
      </main>

      {/* Phase 3 Modals */}
      <UserPackagesDialog
        open={Boolean(pkgManageUser)}
        onOpenChange={(open) => {
          if (!open) setPkgManageUser(null)
        }}
        username={pkgManageUser}
      />
      <UserOverrideDialog
        open={Boolean(overrideUser)}
        onOpenChange={(open) => {
          if (!open) setOverrideUser(null)
        }}
        username={overrideUser}
      />
      <UserSubLinksDialog
        open={Boolean(subLinksUser)}
        onOpenChange={(open) => {
          if (!open) setSubLinksUser(null)
        }}
        user={subLinksUser}
      />

      {/* Create User Dialog (with initial package binding!) */}
      <Dialog open={createOpen} onOpenChange={(open) => setCreateOpen(open)}>
        <DialogContent className='max-h-[90vh] overflow-y-auto sm:max-w-lg'>
          <DialogHeader>
            <DialogTitle>新增用户</DialogTitle>
          </DialogHeader>
          <div className='space-y-4'>
            <div className='grid gap-3 sm:grid-cols-2'>
              <div className='space-y-1.5'>
                <Label htmlFor='create-username'>用户名 *</Label>
                <Input
                  id='create-username'
                  value={createState.username}
                  autoComplete='off'
                  onChange={(event) =>
                    setCreateState((prev) => {
                      const value = event.target.value
                      const shouldSyncNickname =
                        prev.nickname === '' || prev.nickname === prev.username
                      return {
                        ...prev,
                        username: value,
                        nickname: shouldSyncNickname ? value : prev.nickname,
                      }
                    })
                  }
                />
              </div>
              <div className='space-y-1.5'>
                <Label htmlFor='create-nickname'>昵称</Label>
                <Input
                  id='create-nickname'
                  value={createState.nickname}
                  autoComplete='off'
                  onChange={(event) =>
                    setCreateState((prev) => ({ ...prev, nickname: event.target.value }))
                  }
                />
              </div>
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='create-email'>邮箱</Label>
              <Input
                id='create-email'
                type='email'
                value={createState.email}
                autoComplete='off'
                onChange={(event) =>
                  setCreateState((prev) => ({ ...prev, email: event.target.value }))
                }
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='create-password'>初始密码</Label>
              <Input
                id='create-password'
                type='text'
                value={createState.password}
                onChange={(event) =>
                  setCreateState((prev) => ({ ...prev, password: event.target.value }))
                }
              />
              <p className='text-muted-foreground text-xs'>默认生成随机密码，可在创建前调整。</p>
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='create-remark'>备注（可选）</Label>
              <Input
                id='create-remark'
                value={createState.remark}
                placeholder='输入备注信息'
                autoComplete='off'
                onChange={(event) =>
                  setCreateState((prev) => ({ ...prev, remark: event.target.value }))
                }
              />
            </div>

            {/* Direct initial package binding */}
            <div className='bg-muted/30 grid gap-3 rounded-md border p-3 sm:grid-cols-3'>
              <div className='space-y-1.5 sm:col-span-2'>
                <Label>初始绑定套餐（可选）</Label>
                <Select
                  value={createState.initialPackageId}
                  onValueChange={(v) =>
                    setCreateState((prev) => ({ ...prev, initialPackageId: v }))
                  }
                >
                  <SelectTrigger>
                    <SelectValue placeholder='不绑定套餐' />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='none'>暂不绑定套餐</SelectItem>
                    {(packagesQuery.data ?? []).map((p) => (
                      <SelectItem key={p.id} value={String(p.id)}>
                        {p.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className='space-y-1.5'>
                <Label htmlFor='create-pkg-days'>有效天数</Label>
                <Input
                  id='create-pkg-days'
                  type='number'
                  min={0}
                  disabled={createState.initialPackageId === 'none'}
                  value={createState.initialPackageDays}
                  onChange={(e) =>
                    setCreateState((prev) => ({
                      ...prev,
                      initialPackageDays: e.target.value,
                    }))
                  }
                />
              </div>
            </div>

            <div className='space-y-2'>
              <Label>分配静态订阅（可选）</Label>
              {subscriptionsQuery.isLoading ? (
                <div className='text-muted-foreground text-sm'>加载订阅列表...</div>
              ) : subscriptionsQuery.data && subscriptionsQuery.data.length > 0 ? (
                <div className='max-h-48 space-y-2 overflow-y-auto rounded-md border p-3'>
                  {subscriptionsQuery.data.map((sub) => (
                    <div key={sub.id} className='flex items-start space-x-3 py-1'>
                      <Checkbox
                        id={`create-sub-${sub.id}`}
                        checked={createState.subscriptionIds.includes(sub.id)}
                        onCheckedChange={(checked) => {
                          setCreateState((prev) => {
                            const newIds = checked
                              ? [...prev.subscriptionIds, sub.id]
                              : prev.subscriptionIds.filter((id) => id !== sub.id)
                            return { ...prev, subscriptionIds: newIds }
                          })
                        }}
                      />
                      <div className='grid flex-1 gap-1 leading-none'>
                        <label
                          htmlFor={`create-sub-${sub.id}`}
                          className='cursor-pointer text-sm font-medium leading-none'
                        >
                          {sub.name}
                        </label>
                        {sub.description && (
                          <p className='text-muted-foreground text-xs'>{sub.description}</p>
                        )}
                      </div>
                    </div>
                  ))}
                </div>
              ) : (
                <div className='text-muted-foreground text-sm'>暂无可用静态订阅</div>
              )}
            </div>
          </div>
          <DialogFooter className='gap-2'>
            <DialogClose asChild>
              <Button type='button' variant='outline' disabled={createMutation.isPending}>
                取消
              </Button>
            </DialogClose>
            <Button
              type='button'
              disabled={!createState.username || createMutation.isPending}
              onClick={() => createMutation.mutate(createState)}
            >
              {createMutation.isPending ? '创建中…' : '确认创建'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Reset Password Dialog */}
      <Dialog open={Boolean(resetState)} onOpenChange={(open) => (open ? null : setResetState(null))}>
        <DialogContent className='sm:max-w-md'>
          <DialogHeader>
            <DialogTitle>重置密码</DialogTitle>
          </DialogHeader>
          <div className='space-y-4'>
            <div className='space-y-2'>
              <Label>用户名</Label>
              <Input value={resetState?.username ?? ''} readOnly disabled />
            </div>
            <div className='space-y-2'>
              <Label htmlFor='new-password'>新密码</Label>
              <Input
                id='new-password'
                type='text'
                value={resetState?.password ?? ''}
                onChange={(event) =>
                  setResetState((prev) =>
                    prev ? { ...prev, password: event.target.value } : prev
                  )
                }
              />
            </div>
          </div>
          <DialogFooter className='gap-2'>
            <DialogClose asChild>
              <Button type='button' variant='outline' disabled={resetMutation.isPending}>
                取消
              </Button>
            </DialogClose>
            <Button
              type='button'
              disabled={!resetState?.password || resetMutation.isPending}
              onClick={() => resetState && resetMutation.mutate(resetState)}
            >
              {resetMutation.isPending ? '重置中…' : '确认重置'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Manage Static Subscriptions Dialog */}
      <Dialog
        open={Boolean(subscriptionManageState)}
        onOpenChange={(open) => {
          if (!open) setSubscriptionManageState(null)
        }}
      >
        <DialogContent className='sm:max-w-lg'>
          <DialogHeader>
            <DialogTitle>管理静态订阅</DialogTitle>
          </DialogHeader>
          <div className='space-y-4'>
            <div className='space-y-2'>
              <Label>用户名</Label>
              <Input value={subscriptionManageState?.username ?? ''} readOnly disabled />
            </div>
            <div className='space-y-3'>
              <Label>可用订阅</Label>
              {subscriptionsQuery.isLoading ? (
                <div className='text-muted-foreground text-sm'>加载订阅列表...</div>
              ) : subscriptionsQuery.data && subscriptionsQuery.data.length > 0 ? (
                <div className='max-h-80 space-y-2 overflow-y-auto rounded-md border p-3'>
                  {subscriptionsQuery.data.map((sub) => {
                    const isChecked =
                      subscriptionManageState?.selectedIds.includes(sub.id) ?? false
                    return (
                      <div
                        key={sub.id}
                        role='checkbox'
                        tabIndex={0}
                        aria-checked={isChecked}
                        className='hover:bg-muted flex cursor-pointer items-start space-x-3 rounded-md px-3 py-2 transition'
                        onClick={() => toggleSubscriptionSelection(sub.id)}
                      >
                        <div onClick={(event) => event.stopPropagation()} className='pt-0.5'>
                          <Checkbox
                            id={`sub-${sub.id}`}
                            checked={isChecked}
                            onCheckedChange={(checked) =>
                              toggleSubscriptionSelection(sub.id, checked === true)
                            }
                          />
                        </div>
                        <div className='grid flex-1 gap-1 leading-none'>
                          <label
                            htmlFor={`sub-${sub.id}`}
                            className='cursor-pointer text-sm font-medium leading-none'
                          >
                            {sub.name}
                          </label>
                          {sub.description && (
                            <p className='text-muted-foreground text-xs'>{sub.description}</p>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </div>
              ) : (
                <div className='text-muted-foreground text-sm'>暂无可用订阅</div>
              )}
            </div>
          </div>
          <DialogFooter className='gap-2'>
            <DialogClose asChild>
              <Button
                type='button'
                variant='outline'
                disabled={updateSubscriptionsMutation.isPending}
              >
                取消
              </Button>
            </DialogClose>
            <Button
              type='button'
              disabled={!subscriptionManageState || updateSubscriptionsMutation.isPending}
              onClick={() => {
                if (subscriptionManageState) {
                  updateSubscriptionsMutation.mutate({
                    username: subscriptionManageState.username,
                    subscription_ids: subscriptionManageState.selectedIds,
                  })
                }
              }}
            >
              {updateSubscriptionsMutation.isPending ? '保存中…' : '确认保存'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete User Dialog */}
      <Dialog
        open={Boolean(deleteUsername)}
        onOpenChange={(open) => !open && setDeleteUsername(null)}
      >
        <DialogContent className='sm:max-w-md'>
          <DialogHeader>
            <DialogTitle>确认删除用户</DialogTitle>
          </DialogHeader>
          <div className='space-y-4'>
            <p className='text-muted-foreground text-sm'>
              确定要删除用户 <strong>{deleteUsername}</strong> 吗？此操作将删除该用户的所有数据，包括账号信息、订阅绑定、套餐实例、节点及用户设置。
            </p>
            <p className='text-destructive text-sm font-medium'>此操作不可撤销！</p>
          </div>
          <DialogFooter className='gap-2'>
            <DialogClose asChild>
              <Button type='button' variant='outline' disabled={deleteMutation.isPending}>
                取消
              </Button>
            </DialogClose>
            <Button
              type='button'
              variant='destructive'
              disabled={deleteMutation.isPending}
              onClick={() => deleteUsername && deleteMutation.mutate(deleteUsername)}
            >
              {deleteMutation.isPending ? '删除中…' : '确认删除'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Edit Remark Dialog */}
      <Dialog
        open={Boolean(remarkEditState)}
        onOpenChange={(open) => !open && setRemarkEditState(null)}
      >
        <DialogContent className='sm:max-w-md'>
          <DialogHeader>
            <DialogTitle>编辑备注</DialogTitle>
          </DialogHeader>
          <div className='space-y-4'>
            <div className='space-y-2'>
              <Label>用户名</Label>
              <Input value={remarkEditState?.username ?? ''} readOnly disabled />
            </div>
            <div className='space-y-2'>
              <Label htmlFor='edit-remark'>备注</Label>
              <Input
                id='edit-remark'
                value={remarkEditState?.remark ?? ''}
                placeholder='输入备注信息'
                onChange={(event) =>
                  setRemarkEditState((prev) =>
                    prev ? { ...prev, remark: event.target.value } : prev
                  )
                }
              />
            </div>
          </div>
          <DialogFooter className='gap-2'>
            <DialogClose asChild>
              <Button type='button' variant='outline' disabled={remarkMutation.isPending}>
                取消
              </Button>
            </DialogClose>
            <Button
              type='button'
              disabled={remarkMutation.isPending}
              onClick={() => remarkEditState && remarkMutation.mutate(remarkEditState)}
            >
              {remarkMutation.isPending ? '保存中…' : '确认保存'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
