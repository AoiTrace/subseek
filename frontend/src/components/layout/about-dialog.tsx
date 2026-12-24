import { CheckCircle2, ExternalLink, Infinity as InfinityIcon, Info, Scale } from 'lucide-react'
import { useVersionCheck } from '@/hooks/use-version-check'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'

interface AboutDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function AboutDialog({ open, onOpenChange }: AboutDialogProps) {
  const { currentVersion, latestVersion, hasUpdate, releaseUrl } = useVersionCheck()

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-md'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Info className='text-primary size-5' />
            关于 Subseek
          </DialogTitle>
          <DialogDescription>
            全功能开源代理订阅、入站编排、流量账本与多客户端分发控制面板。
          </DialogDescription>
        </DialogHeader>

        <div className='space-y-4'>
          <div className='flex items-center gap-3 rounded-lg border p-4'>
            <img
              src={`${import.meta.env.BASE_URL}images/logo.svg`}
              alt='Subseek'
              className='size-12 rounded-lg shadow-sm'
            />
            <div className='min-w-0 flex-1 space-y-1'>
              <div className='flex items-center gap-2'>
                <span className='pixel-text text-primary text-lg font-bold'>Subseek</span>
                <Badge variant='secondary' className='font-mono text-xs'>
                  v{currentVersion}
                </Badge>
                {hasUpdate && (
                  <Badge variant='default' className='text-[10px]'>
                    可更新至 v{latestVersion}
                  </Badge>
                )}
              </div>
              <p className='text-muted-foreground text-xs'>
                纯 Go SQLite WAL 架构 · 主控与 Agent 双仓独立开源
              </p>
            </div>
          </div>

          <div className='space-y-2.5 rounded-lg border border-emerald-500/35 bg-emerald-500/10 p-4'>
            <div className='flex items-center gap-2 text-sm font-semibold text-emerald-700 dark:text-emerald-300'>
              <InfinityIcon className='size-4' />
              MIT 全功能无槽位 / 无配额限制
            </div>
            <ul className='text-muted-foreground space-y-1.5 text-xs'>
              <li className='flex items-center gap-2'>
                <CheckCircle2 className='size-3.5 shrink-0 text-emerald-500' />
                无授权码、无域名绑定、无服务器/用户/节点槽位上限
              </li>
              <li className='flex items-center gap-2'>
                <CheckCircle2 className='size-3.5 shrink-0 text-emerald-500' />
                完整开放双键计费、8 维账本、转发链、探针、TG Bot、联邦与组网
              </li>
              <li className='flex items-center gap-2'>
                <Scale className='size-3.5 shrink-0 text-emerald-500' />
                双仓均采用纯 MIT 开源协议（subseek / subseek-agent）
              </li>
            </ul>
          </div>

          <div className='flex flex-wrap gap-2'>
            <Button asChild size='sm' variant='outline' className='flex-1 gap-1.5'>
              <a
                href='https://github.com/AoiTrace/subseek'
                target='_blank'
                rel='noopener noreferrer'
              >
                <ExternalLink className='size-3.5' />
                subseek (MIT)
              </a>
            </Button>
            <Button asChild size='sm' variant='outline' className='flex-1 gap-1.5'>
              <a
                href='https://github.com/AoiTrace/subseek-agent'
                target='_blank'
                rel='noopener noreferrer'
              >
                <ExternalLink className='size-3.5' />
                subseek-agent (MIT)
              </a>
            </Button>
            <Button asChild size='sm' variant='ghost' className='w-full gap-1.5 text-xs'>
              <a href={releaseUrl} target='_blank' rel='noopener noreferrer'>
                查看发布说明 (Releases)
                <ExternalLink className='size-3' />
              </a>
            </Button>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}
