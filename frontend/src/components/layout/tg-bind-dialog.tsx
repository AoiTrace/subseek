import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { QRCodeSVG } from 'qrcode.react'
import { Copy, ExternalLink, Loader2, Send, Unlink } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  createTGBindToken,
  getTGBindingStatus,
  unbindTGAccount,
  type TGBindTokenResponse,
} from '@/lib/phase3-shell-api'
import { copyToClipboard } from '@/lib/subseek-api'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'

interface TgBindDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function TgBindDialog({ open, onOpenChange }: TgBindDialogProps) {
  const queryClient = useQueryClient()
  const [tokenInfo, setTokenInfo] = useState<TGBindTokenResponse | null>(null)

  const { data: status, isLoading, isError } = useQuery({
    queryKey: ['user-tg-binding'],
    queryFn: getTGBindingStatus,
    enabled: open,
    staleTime: 10_000,
  })

  const createTokenMutation = useMutation({
    mutationFn: () => createTGBindToken(status?.bot_username),
    onSuccess: (res) => {
      setTokenInfo(res)
      toast.success('已生成 Telegram 绑定指令')
    },
    onError: (err) => {
      handleServerError(err)
    },
  })

  const unbindMutation = useMutation({
    mutationFn: unbindTGAccount,
    onSuccess: () => {
      setTokenInfo(null)
      toast.success('已解除 Telegram 绑定')
      void queryClient.invalidateQueries({ queryKey: ['user-tg-binding'] })
    },
    onError: (err) => {
      handleServerError(err)
    },
  })

  const botUsername = (tokenInfo?.bot_username || status?.bot_username || '').replace(/^@/, '')
  const binding = status?.binding

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-md'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Send className='text-primary size-5' />
            绑定 Telegram
          </DialogTitle>
          <DialogDescription>
            绑定后可在 Telegram Bot 接收到期提醒、流量日报与打开 Mini App 自助面板。
          </DialogDescription>
        </DialogHeader>

        {isLoading ? (
          <div className='text-muted-foreground flex items-center justify-center gap-2 py-8 text-sm'>
            <Loader2 className='size-4 animate-spin' />
            正在读取绑定状态...
          </div>
        ) : isError ? (
          <div className='space-y-3 rounded-lg border border-amber-500/30 bg-amber-500/10 p-4 text-xs'>
            <p>未能读取 Telegram Bot 状态，请确认管理员已在「系统设置 → TG Bot」完成配置。</p>
            <Button
              size='sm'
              variant='outline'
              disabled={createTokenMutation.isPending}
              onClick={() => createTokenMutation.mutate()}
            >
              尝试直接生成绑定指令
            </Button>
          </div>
        ) : status?.bound && binding ? (
          <div className='space-y-4'>
            <div className='rounded-lg border p-4'>
              <div className='flex items-center justify-between gap-2'>
                <div className='space-y-1'>
                  <div className='flex items-center gap-2'>
                    <Badge variant='default' className='bg-emerald-600 text-white'>
                      已绑定
                    </Badge>
                    <span className='font-semibold'>
                      {binding.tg_first_name || binding.tg_username || 'Telegram 用户'}
                    </span>
                  </div>
                  {binding.tg_username && (
                    <p className='text-muted-foreground font-mono text-xs'>
                      @{binding.tg_username}
                    </p>
                  )}
                  {binding.tg_user_id && (
                    <p className='text-muted-foreground text-xs'>
                      TG ID: <span className='font-mono'>{binding.tg_user_id}</span>
                    </p>
                  )}
                </div>
                <Button
                  size='sm'
                  variant='destructive'
                  disabled={unbindMutation.isPending}
                  onClick={() => unbindMutation.mutate()}
                >
                  {unbindMutation.isPending ? (
                    <Loader2 className='mr-1.5 size-3.5 animate-spin' />
                  ) : (
                    <Unlink className='mr-1.5 size-3.5' />
                  )}
                  解绑
                </Button>
              </div>
            </div>
            <div className='flex flex-wrap gap-2'>
              {botUsername && (
                <Button asChild size='sm' variant='outline' className='flex-1'>
                  <a
                    href={`https://t.me/${botUsername}`}
                    target='_blank'
                    rel='noopener noreferrer'
                  >
                    <ExternalLink className='mr-1.5 size-3.5' />
                    打开 Bot (@{botUsername})
                  </a>
                </Button>
              )}
              {status.mini_app_url && (
                <Button asChild size='sm' variant='outline' className='flex-1'>
                  <a
                    href={status.mini_app_url}
                    target='_blank'
                    rel='noopener noreferrer'
                  >
                    <ExternalLink className='mr-1.5 size-3.5' />
                    打开 Mini App
                  </a>
                </Button>
              )}
            </div>
          </div>
        ) : (
          <div className='space-y-4'>
            {!status?.bot_enabled && (
              <div className='rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-xs text-amber-700 dark:text-amber-300'>
                当前 Telegram Bot 尚未启用，仍可提前生成绑定指令（需管理员启用 Bot 后生效）。
              </div>
            )}

            {tokenInfo ? (
              <div className='space-y-3'>
                <div className='bg-muted/50 space-y-2 rounded-lg border p-3'>
                  <div className='text-muted-foreground text-xs'>
                    请向 Bot 发送以下一次性绑定指令：
                  </div>
                  <div className='flex items-center gap-2'>
                    <code className='bg-background flex-1 truncate rounded border px-2.5 py-1.5 font-mono text-xs'>
                      {tokenInfo.command}
                    </code>
                    <Button
                      size='sm'
                      variant='outline'
                      onClick={() => void copyToClipboard(tokenInfo.command, '绑定指令')}
                    >
                      <Copy className='size-3.5' />
                    </Button>
                  </div>
                  {tokenInfo.expires_at && (
                    <div className='text-muted-foreground text-[11px]'>
                      有效期至：{new Date(tokenInfo.expires_at).toLocaleString('zh-CN', { hour12: false })}
                    </div>
                  )}
                </div>

                {tokenInfo.deep_link && (
                  <div className='flex flex-col items-center gap-3 rounded-lg border p-4'>
                    <div className='rounded-md bg-white p-2.5 shadow-sm'>
                      <QRCodeSVG value={tokenInfo.deep_link} size={148} level='M' />
                    </div>
                    <Button asChild size='sm' className='w-full gap-1.5'>
                      <a
                        href={tokenInfo.deep_link}
                        target='_blank'
                        rel='noopener noreferrer'
                      >
                        <ExternalLink className='size-3.5' />
                        一键跳转 Telegram 完成绑定
                      </a>
                    </Button>
                  </div>
                )}

                <Button
                  size='sm'
                  variant='ghost'
                  className='w-full text-xs'
                  disabled={createTokenMutation.isPending}
                  onClick={() => createTokenMutation.mutate()}
                >
                  重新生成绑定指令
                </Button>
              </div>
            ) : (
              <div className='flex flex-col items-center gap-3 py-4 text-center'>
                <p className='text-muted-foreground text-sm'>
                  点击下方按钮生成一次性绑定令牌与 <code className='bg-muted rounded px-1'>/start</code> 指令。
                </p>
                <Button
                  disabled={createTokenMutation.isPending}
                  onClick={() => createTokenMutation.mutate()}
                >
                  {createTokenMutation.isPending ? (
                    <Loader2 className='mr-2 size-4 animate-spin' />
                  ) : (
                    <Send className='mr-2 size-4' />
                  )}
                  生成绑定指令
                </Button>
              </div>
            )}
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}
