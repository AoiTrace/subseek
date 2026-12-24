import { useMemo, useState } from 'react'
import { Copy, Link2 } from 'lucide-react'
import {
  buildUserClientSubLinks,
  type UserOverviewRow,
} from '@/lib/phase3-workflows-api'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'

interface UserSubLinksDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  user: UserOverviewRow | null
}

export function UserSubLinksDialog({
  open,
  onOpenChange,
  user,
}: UserSubLinksDialogProps) {
  const [selectedSource, setSelectedSource] = useState('user')

  const codeOptions = useMemo(() => {
    const opts: Array<{ value: string; label: string; shortCode?: string }> = []
    if (!user) return opts
    const userCode = user.custom_user_short_code || user.user_short_code || ''
    opts.push({
      value: 'user',
      label: userCode ? `用户合并短链 (${userCode})` : '用户默认订阅链接',
      shortCode: userCode || undefined,
    })
    for (const p of user.packages ?? []) {
      if (p.sub_short_code) {
        opts.push({
          value: `pkg-${p.id}`,
          label: `套餐「${p.package_name || p.label}」独立短链 (${p.sub_short_code})`,
          shortCode: p.sub_short_code,
        })
      }
    }
    return opts
  }, [user])

  const activeOpt =
    codeOptions.find((o) => o.value === selectedSource) ?? codeOptions[0]

  const links = useMemo(() => {
    if (!user) return []
    return buildUserClientSubLinks({
      username: user.username,
      shortCode: activeOpt?.shortCode,
    })
  }, [user, activeOpt])

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-2xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Link2 className='text-primary size-5' />
            复制各客户端订阅链接 — {user?.username}
          </DialogTitle>
          <DialogDescription>
            支持一键复制 Clash、sing-box、Surge、Loon、QuanX、Shadowrocket 与 V2Ray 专属链接。
          </DialogDescription>
        </DialogHeader>

        {codeOptions.length > 1 && (
          <div className='flex items-center gap-2'>
            <span className='text-muted-foreground shrink-0 text-xs'>链接来源：</span>
            <Select value={activeOpt?.value ?? 'user'} onValueChange={setSelectedSource}>
              <SelectTrigger className='h-8 text-xs'>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {codeOptions.map((o) => (
                  <SelectItem key={o.value} value={o.value}>
                    {o.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
        )}

        <div className='space-y-2'>
          {links.map((item) => (
            <div
              key={item.key}
              className='flex items-center justify-between gap-2 rounded-md border px-3 py-2'
            >
              <div className='min-w-0 flex-1'>
                <div className='flex items-center gap-2'>
                  <Badge variant='outline' className='text-[11px]'>
                    {item.label}
                  </Badge>
                </div>
                <div className='text-muted-foreground mt-1 truncate font-mono text-[11px]'>
                  {item.url}
                </div>
              </div>
              <Button
                size='sm'
                variant='outline'
                className='h-8 shrink-0 text-xs'
                onClick={() => void copyToClipboard(item.url, `${item.label} 订阅链接`)}
              >
                <Copy className='mr-1 size-3.5' />
                复制
              </Button>
            </div>
          ))}
        </div>
      </DialogContent>
    </Dialog>
  )
}
