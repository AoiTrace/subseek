import { useEffect, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { QRCodeSVG } from 'qrcode.react'
import { Copy, Loader2, QrCode, RefreshCw, ShieldCheck } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { createQRLoginToken, type QRLoginTokenResponse } from '@/lib/phase3-shell-api'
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

interface QrLoginDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function QrLoginDialog({ open, onOpenChange }: QrLoginDialogProps) {
  const [payload, setPayload] = useState<QRLoginTokenResponse | null>(null)
  const [remainingSec, setRemainingSec] = useState<number>(0)

  const createMutation = useMutation({
    mutationFn: createQRLoginToken,
    onSuccess: (res) => {
      setPayload(res)
      if (res.expires_at) {
        const diff = Math.max(0, Math.floor((new Date(res.expires_at).getTime() - Date.now()) / 1000))
        setRemainingSec(diff || res.expires_in_sec || 300)
      } else {
        setRemainingSec(res.expires_in_sec ?? 300)
      }
      toast.success('已生成一次性扫码登录二维码')
    },
    onError: (err) => {
      handleServerError(err)
    },
  })

  useEffect(() => {
    if (!open) {
      setPayload(null)
      setRemainingSec(0)
      return
    }
    if (!payload && !createMutation.isPending && !createMutation.isError) {
      createMutation.mutate()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open])

  useEffect(() => {
    if (!open || remainingSec <= 0) return
    const timer = window.setInterval(() => {
      setRemainingSec((prev) => Math.max(0, prev - 1))
    }, 1000)
    return () => window.clearInterval(timer)
  }, [open, remainingSec])

  const expired = Boolean(payload) && remainingSec <= 0
  const qrValue = payload?.login_url || payload?.deep_link || payload?.token || ''

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-md'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <QrCode className='text-primary size-5' />
            扫码登录客户端
          </DialogTitle>
          <DialogDescription>
            使用客户端或移动端扫码即可一次性登录当前账号，请勿截图分享给他人。
          </DialogDescription>
        </DialogHeader>

        <div className='space-y-4'>
          {createMutation.isPending ? (
            <div className='text-muted-foreground flex flex-col items-center justify-center gap-2 py-12 text-sm'>
              <Loader2 className='size-6 animate-spin' />
              正在生成一次性登录令牌...
            </div>
          ) : createMutation.isError ? (
            <div className='space-y-3 rounded-lg border border-destructive/30 bg-destructive/5 p-4 text-center text-sm'>
              <p className='text-destructive'>生成二维码失败，请确认后端已升级支持扫码登录接口。</p>
              <Button size='sm' variant='outline' onClick={() => createMutation.mutate()}>
                <RefreshCw className='mr-1.5 size-3.5' />
                重试
              </Button>
            </div>
          ) : payload && qrValue ? (
            <>
              <div className='flex flex-col items-center gap-3 rounded-lg border p-5'>
                <div
                  className={`rounded-md bg-white p-3 shadow-sm transition-opacity ${
                    expired ? 'opacity-30 grayscale' : 'opacity-100'
                  }`}
                >
                  {/* 纯本地 SVG 二维码渲染，绝不外发令牌给任何第三方二维码服务 */}
                  <QRCodeSVG value={qrValue} size={188} level='M' />
                </div>
                <div className='flex items-center gap-2'>
                  {expired ? (
                    <Badge variant='destructive'>已过期，请重新生成</Badge>
                  ) : (
                    <Badge variant='secondary' className='font-mono'>
                      剩余 {Math.floor(remainingSec / 60)}:
                      {String(remainingSec % 60).padStart(2, '0')}
                    </Badge>
                  )}
                  <Badge variant='outline' className='gap-1 text-[11px]'>
                    <ShieldCheck className='size-3 text-emerald-500' />
                    本地生成 · 仅限一次
                  </Badge>
                </div>
              </div>

              <div className='space-y-2.5'>
                {payload.login_url && (
                  <div className='space-y-1'>
                    <div className='text-muted-foreground text-xs'>浏览器扫码直达登录链接</div>
                    <div className='flex items-center gap-2'>
                      <code className='bg-muted flex-1 truncate rounded border px-2.5 py-1.5 font-mono text-xs'>
                        {payload.login_url}
                      </code>
                      <Button
                        size='sm'
                        variant='outline'
                        onClick={() => void copyToClipboard(payload.login_url!, '登录链接')}
                      >
                        <Copy className='size-3.5' />
                      </Button>
                    </div>
                  </div>
                )}
                {payload.deep_link && payload.deep_link !== payload.login_url && (
                  <div className='space-y-1'>
                    <div className='text-muted-foreground text-xs'>客户端深链</div>
                    <div className='flex items-center gap-2'>
                      <code className='bg-muted flex-1 truncate rounded border px-2.5 py-1.5 font-mono text-xs'>
                        {payload.deep_link}
                      </code>
                      <Button
                        size='sm'
                        variant='outline'
                        onClick={() => void copyToClipboard(payload.deep_link, '扫码登录深链')}
                      >
                        <Copy className='size-3.5' />
                      </Button>
                    </div>
                  </div>
                )}
              </div>

              <Button
                variant='outline'
                size='sm'
                className='w-full gap-1.5'
                disabled={createMutation.isPending}
                onClick={() => createMutation.mutate()}
              >
                <RefreshCw className='size-3.5' />
                重新生成二维码
              </Button>
            </>
          ) : null}
        </div>
      </DialogContent>
    </Dialog>
  )
}
