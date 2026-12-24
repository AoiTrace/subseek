import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Copy, Eye, EyeOff, KeyRound, RefreshCw } from 'lucide-react'
import { toast } from 'sonner'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import {
  copyToClipboard,
  formatDateTime,
  listMyPackages,
} from '@/lib/subseek-api'
import type { UserPackageRecord } from '@/lib/subseek-types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Label } from '@/components/ui/label'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { resetMyPackageCredentials } from './phase3-profile-api'

interface SubscriptionCredentialsCardProps {
  enabled: boolean
}

export function SubscriptionCredentialsCard({
  enabled,
}: SubscriptionCredentialsCardProps) {
  const queryClient = useQueryClient()
  const [revealIds, setRevealIds] = useState<Set<number>>(new Set())
  const [confirmResetToken, setConfirmResetToken] = useState(false)
  const [confirmResetPkg, setConfirmResetPkg] =
    useState<UserPackageRecord | null>(null)

  const { data: tokenData, isLoading: loadingToken } = useQuery({
    queryKey: ['user-token'],
    queryFn: async () => {
      const response = await api.get('/api/user/token')
      return response.data as { token: string }
    },
    enabled,
    staleTime: 5 * 60 * 1000,
  })

  const { data: myPackages = [], isLoading: loadingPkgs } = useQuery({
    queryKey: ['my-packages'],
    queryFn: listMyPackages,
    enabled,
  })

  const resetTokenMutation = useMutation({
    mutationFn: async () => {
      const response = await api.post('/api/user/token')
      return response.data as { token: string }
    },
    onSuccess: (payload) => {
      queryClient.setQueryData(['user-token'], payload)
      setConfirmResetToken(false)
      toast.success('个人订阅 Token 已重置')
    },
    onError: (error) => {
      handleServerError(error)
      toast.error('重置 Token 失败')
    },
  })

  const resetShortLinkMutation = useMutation({
    mutationFn: async () => {
      const response = await api.post('/api/user/short-link')
      return response.data as { message: string }
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['user-subscriptions'] })
      toast.success('所有订阅的短链接已重置')
    },
    onError: (error) => {
      handleServerError(error)
      toast.error('重置短链接失败')
    },
  })

  const resetPkgCredMutation = useMutation({
    mutationFn: (id: number) => resetMyPackageCredentials(id),
    onSuccess: () => {
      setConfirmResetPkg(null)
      void queryClient.invalidateQueries({ queryKey: ['my-packages'] })
      void queryClient.invalidateQueries({ queryKey: ['user-subscriptions'] })
      toast.success('套餐子账户 Xray 凭据已重置，请更新客户端订阅')
    },
    onError: handleServerError,
  })

  const toggleReveal = (id: number) => {
    setRevealIds((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  const tokenValue = tokenData?.token ?? ''

  return (
    <Card>
      <CardHeader>
        <CardTitle className='flex items-center gap-2'>
          <KeyRound className='text-primary size-5' />
          订阅凭据
        </CardTitle>
        <CardDescription>
          管理个人订阅 Token、短链接，以及各套餐实例专属的 Xray 子账户鉴权凭据。
          <span className='text-destructive mt-1 block text-xs font-medium'>
            泄露后重置个人订阅 Token 仅影响拉取订阅；如需彻底阻断节点盗用，请同步重置对应套餐的子账户
            Xray 凭据。
          </span>
        </CardDescription>
      </CardHeader>
      <CardContent className='space-y-5'>
        {/* 个人订阅 Token */}
        <div className='space-y-2.5'>
          <Label>个人订阅 Token</Label>
          <div className='bg-muted/40 rounded-md border p-3 font-mono text-xs break-all shadow-inner'>
            {loadingToken ? '加载中…' : tokenValue || '尚未生成'}
          </div>
          <div className='flex flex-wrap gap-2'>
            <Button
              size='sm'
              variant='secondary'
              disabled={!tokenValue}
              onClick={() => void copyToClipboard(tokenValue, '订阅 Token')}
            >
              <Copy className='mr-1.5 size-3.5' />
              复制 Token
            </Button>
            <Button
              size='sm'
              variant='outline'
              disabled={resetTokenMutation.isPending}
              onClick={() => setConfirmResetToken(true)}
            >
              <RefreshCw className='mr-1.5 size-3.5' />
              重置 Token
            </Button>
            <Button
              size='sm'
              variant='outline'
              disabled={resetShortLinkMutation.isPending}
              onClick={() => resetShortLinkMutation.mutate()}
            >
              {resetShortLinkMutation.isPending
                ? '重置中…'
                : '重置所有订阅短链接'}
            </Button>
          </div>
        </div>

        {/* 名下套餐专属 Xray 子账户凭据 */}
        <div className='space-y-3 border-t pt-4'>
          <div className='flex items-center justify-between'>
            <Label>套餐专属 Xray 子账户凭据 ({myPackages.length})</Label>
          </div>

          {loadingPkgs ? (
            <p className='text-muted-foreground py-4 text-center text-xs'>
              正在加载套餐实例…
            </p>
          ) : myPackages.length === 0 ? (
            <p className='text-muted-foreground rounded-md border border-dashed py-6 text-center text-xs'>
              当前名下暂无绑定套餐实例。
            </p>
          ) : (
            <div className='space-y-3'>
              {myPackages.map((pkg) => {
                const revealed = revealIds.has(pkg.id)
                const secretDisplay = pkg.credential_secret
                  ? revealed
                    ? pkg.credential_secret
                    : '••••••••••••••••'
                  : '—'
                return (
                  <div
                    key={pkg.id}
                    className='space-y-2.5 rounded-lg border p-3.5'
                  >
                    <div className='flex flex-wrap items-center justify-between gap-2'>
                      <div className='flex flex-wrap items-center gap-2'>
                        <span className='text-sm font-semibold'>
                          {pkg.package_name || `套餐 #${pkg.package_id}`}
                        </span>
                        {pkg.label && (
                          <Badge variant='outline'>{pkg.label}</Badge>
                        )}
                        <Badge
                          variant={
                            pkg.status === 'active' ? 'default' : 'secondary'
                          }
                        >
                          {pkg.status}
                        </Badge>
                      </div>
                      <div className='flex items-center gap-1.5'>
                        <Button
                          type='button'
                          size='sm'
                          variant='ghost'
                          className='h-7 px-2 text-xs'
                          onClick={() => toggleReveal(pkg.id)}
                        >
                          {revealed ? (
                            <>
                              <EyeOff className='mr-1 size-3.5' />
                              隐藏
                            </>
                          ) : (
                            <>
                              <Eye className='mr-1 size-3.5' />
                              显示
                            </>
                          )}
                        </Button>
                        <Button
                          type='button'
                          size='sm'
                          variant='outline'
                          className='h-7 text-xs'
                          disabled={resetPkgCredMutation.isPending}
                          onClick={() => setConfirmResetPkg(pkg)}
                        >
                          <RefreshCw className='mr-1 size-3' />
                          一键重置子账户凭据
                        </Button>
                      </div>
                    </div>

                    <div className='grid grid-cols-1 gap-2 text-xs sm:grid-cols-2'>
                      <div className='bg-muted/30 flex items-center justify-between gap-2 rounded border px-2.5 py-1.5'>
                        <div className='min-w-0'>
                          <div className='text-muted-foreground text-[10px]'>
                            凭据邮箱 (credential_email)
                          </div>
                          <div className='truncate font-mono'>
                            {pkg.credential_email || '—'}
                          </div>
                        </div>
                        {pkg.credential_email && (
                          <Button
                            type='button'
                            size='icon'
                            variant='ghost'
                            className='size-6 shrink-0'
                            onClick={() =>
                              void copyToClipboard(
                                pkg.credential_email,
                                '凭据邮箱'
                              )
                            }
                          >
                            <Copy className='size-3' />
                          </Button>
                        )}
                      </div>

                      <div className='bg-muted/30 flex items-center justify-between gap-2 rounded border px-2.5 py-1.5'>
                        <div className='min-w-0'>
                          <div className='text-muted-foreground text-[10px]'>
                            独立短码 (sub_short_code)
                          </div>
                          <div className='truncate font-mono'>
                            {pkg.sub_short_code || '—'}
                          </div>
                        </div>
                        {pkg.sub_short_code && (
                          <Button
                            type='button'
                            size='icon'
                            variant='ghost'
                            className='size-6 shrink-0'
                            onClick={() =>
                              void copyToClipboard(
                                pkg.sub_short_code,
                                '独立短码'
                              )
                            }
                          >
                            <Copy className='size-3' />
                          </Button>
                        )}
                      </div>

                      <div className='bg-muted/30 flex items-center justify-between gap-2 rounded border px-2.5 py-1.5'>
                        <div className='min-w-0'>
                          <div className='text-muted-foreground text-[10px]'>
                            UUID
                          </div>
                          <div className='truncate font-mono'>
                            {pkg.credential_uuid
                              ? revealed
                                ? pkg.credential_uuid
                                : `${pkg.credential_uuid.slice(0, 8)}…`
                              : '—'}
                          </div>
                        </div>
                        {pkg.credential_uuid && (
                          <Button
                            type='button'
                            size='icon'
                            variant='ghost'
                            className='size-6 shrink-0'
                            onClick={() =>
                              void copyToClipboard(pkg.credential_uuid, 'UUID')
                            }
                          >
                            <Copy className='size-3' />
                          </Button>
                        )}
                      </div>

                      <div className='bg-muted/30 flex items-center justify-between gap-2 rounded border px-2.5 py-1.5'>
                        <div className='min-w-0'>
                          <div className='text-muted-foreground text-[10px]'>
                            密码 / PSK
                          </div>
                          <div className='truncate font-mono'>
                            {secretDisplay}
                          </div>
                        </div>
                        {pkg.credential_secret && (
                          <Button
                            type='button'
                            size='icon'
                            variant='ghost'
                            className='size-6 shrink-0'
                            onClick={() =>
                              void copyToClipboard(
                                pkg.credential_secret,
                                '密码 / PSK'
                              )
                            }
                          >
                            <Copy className='size-3' />
                          </Button>
                        )}
                      </div>
                    </div>

                    {pkg.expires_at && (
                      <p className='text-muted-foreground text-[11px]'>
                        到期时间：{formatDateTime(pkg.expires_at)}
                      </p>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </CardContent>

      <ConfirmDialog
        open={confirmResetToken}
        onOpenChange={setConfirmResetToken}
        title='确认重置个人订阅 Token'
        desc='重置后原订阅链接将立即失效，所有客户端需更换新链接才能更新订阅。'
        cancelBtnText='取消'
        confirmText='确认重置'
        destructive
        isLoading={resetTokenMutation.isPending}
        handleConfirm={() => resetTokenMutation.mutate()}
      />

      <ConfirmDialog
        open={Boolean(confirmResetPkg)}
        onOpenChange={(o) => !o && setConfirmResetPkg(null)}
        title='确认重置套餐子账户 Xray 凭据'
        desc={
          confirmResetPkg
            ? `将重新生成套餐「${confirmResetPkg.package_name || `#${confirmResetPkg.package_id}`}」的 UUID 与密码/PSK 并同步下发至远端节点，旧节点配置会立即断开，请在客户端更新订阅。`
            : ''
        }
        cancelBtnText='取消'
        confirmText='确认重置'
        destructive
        isLoading={resetPkgCredMutation.isPending}
        handleConfirm={() =>
          confirmResetPkg && resetPkgCredMutation.mutate(confirmResetPkg.id)
        }
      />
    </Card>
  )
}
