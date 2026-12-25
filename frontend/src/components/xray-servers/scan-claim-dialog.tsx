import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, CheckCircle2, Loader2, Radar, Search } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { notifyNodeSyncWarnings } from '@/lib/node-sync-toast'
import { claimRemoteInbounds, scanRemoteInbounds } from '@/lib/subseek-api'
import type { ScanCandidate, ServerRecord } from '@/lib/subseek-types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

interface ScanClaimDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  server: ServerRecord | null
}

export function ScanClaimDialog({ open, onOpenChange, server }: ScanClaimDialogProps) {
  const qc = useQueryClient()
  const [includeUsers, setIncludeUsers] = useState(true)
  const [candidates, setCandidates] = useState<ScanCandidate[]>([])
  const [selectedTags, setSelectedTags] = useState<Set<string>>(new Set())
  const [hasScanned, setHasScanned] = useState(false)

  useEffect(() => {
    if (!open) return
    setCandidates([])
    setSelectedTags(new Set())
    setHasScanned(false)
  }, [open, server?.id])

  const scanMut = useMutation({
    mutationFn: () => scanRemoteInbounds(server!.id, includeUsers),
    onSuccess: (items) => {
      setCandidates(items)
      setHasScanned(true)
      const autoPick = new Set(
        items.filter((c) => !c.already_managed && !c.conflict_reason).map((c) => c.tag)
      )
      setSelectedTags(autoPick)
      if (items.length === 0) {
        toast.info('未扫描到可认领的远程入站')
      } else {
        toast.success(`扫描完成，发现 ${items.length} 个远程入站`)
      }
    },
    onError: handleServerError,
  })

  const claimMut = useMutation({
    mutationFn: () => {
      const picked = candidates.filter((c) => selectedTags.has(c.tag))
      return claimRemoteInbounds(server!.id, picked)
    },
    onSuccess: (res) => {
      const claimed = res.claimed ?? []
      const invalidate = () => {
        void qc.invalidateQueries({ queryKey: ['xray-inbounds'] })
        void qc.invalidateQueries({ queryKey: ['nodes'] })
      }
      const warned = notifyNodeSyncWarnings(res, {
        title: `已认领 ${claimed.length} 个入站，但部分节点同步失败`,
        onReconciled: invalidate,
      })
      if (!warned) {
        toast.success(`已无损认领 ${claimed.length} 个入站并同步至节点列表`)
      }
      invalidate()
      onOpenChange(false)
    },
    onError: handleServerError,
  })

  const toggleTag = (tag: string, checked: boolean) => {
    setSelectedTags((prev) => {
      const next = new Set(prev)
      if (checked) next.add(tag)
      else next.delete(tag)
      return next
    })
  }

  const selectable = candidates.filter((c) => !c.already_managed)
  const allSelected =
    selectable.length > 0 && selectable.every((c) => selectedTags.has(c.tag))

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[88vh] flex-col sm:max-w-4xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Radar className='text-primary size-5' />
            扫描认领远程入站 — {server?.name}
          </DialogTitle>
          <DialogDescription>
            通过 Agent 安全扫描目标服务器现有 Xray 入站配置，自动识别已纳管项与端口冲突，勾选后无损认领并同步至节点管理。
          </DialogDescription>
        </DialogHeader>

        <div className='flex flex-wrap items-center justify-between gap-3 rounded-md border px-3 py-2.5'>
          <div className='flex items-center gap-2'>
            <Switch
              id='scan-include-users'
              checked={includeUsers}
              onCheckedChange={setIncludeUsers}
            />
            <Label htmlFor='scan-include-users' className='text-xs'>
              同步扫描入站内已有客户列表（仅脱敏哈希预览）
            </Label>
          </div>
          <Button
            size='sm'
            disabled={!server || scanMut.isPending}
            onClick={() => scanMut.mutate()}
          >
            {scanMut.isPending ? (
              <Loader2 className='mr-1.5 size-4 animate-spin' />
            ) : (
              <Search className='mr-1.5 size-4' />
            )}
            {scanMut.isPending ? '扫描中...' : '开始扫描'}
          </Button>
        </div>

        <div className='min-h-[240px] flex-1 overflow-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className='w-10'>
                  <Checkbox
                    checked={allSelected}
                    disabled={selectable.length === 0}
                    onCheckedChange={(checked) => {
                      if (checked) {
                        setSelectedTags(new Set(selectable.map((c) => c.tag)))
                      } else {
                        setSelectedTags(new Set())
                      }
                    }}
                  />
                </TableHead>
                <TableHead>Tag / 监听</TableHead>
                <TableHead>协议栈</TableHead>
                <TableHead>端口</TableHead>
                <TableHead>用户数</TableHead>
                <TableHead>冲突 / 纳管状态</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {!hasScanned ? (
                <TableRow>
                  <TableCell colSpan={6} className='text-muted-foreground py-12 text-center text-sm'>
                    点击上方「开始扫描」探测远程服务器上的 Xray 入站。
                  </TableCell>
                </TableRow>
              ) : candidates.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={6} className='text-muted-foreground py-12 text-center text-sm'>
                    未发现远程入站配置。
                  </TableCell>
                </TableRow>
              ) : (
                candidates.map((c) => {
                  const checked = selectedTags.has(c.tag)
                  const hasConflict = Boolean(c.conflict_reason)
                  return (
                    <TableRow key={`${c.tag}-${c.port}`}>
                      <TableCell>
                        <Checkbox
                          checked={checked}
                          disabled={c.already_managed}
                          onCheckedChange={(v) => toggleTag(c.tag, Boolean(v))}
                        />
                      </TableCell>
                      <TableCell>
                        <div className='font-mono text-xs font-medium'>{c.tag}</div>
                        <div className='text-muted-foreground font-mono text-[11px]'>
                          {c.listen || '0.0.0.0'}
                        </div>
                      </TableCell>
                      <TableCell>
                        <Badge variant='outline' className='font-mono text-xs'>
                          {c.protocol} / {c.transport || 'raw'} / {c.security || 'none'}
                        </Badge>
                      </TableCell>
                      <TableCell className='font-mono text-xs'>{c.port}</TableCell>
                      <TableCell className='text-xs'>{c.users?.length ?? 0}</TableCell>
                      <TableCell>
                        {c.already_managed ? (
                          <Badge variant='secondary' className='gap-1 text-xs'>
                            <CheckCircle2 className='size-3' />
                            已纳管
                          </Badge>
                        ) : hasConflict ? (
                          <Badge variant='destructive' className='gap-1 text-xs'>
                            <AlertTriangle className='size-3' />
                            {c.conflict_reason}
                          </Badge>
                        ) : (
                          <Badge variant='default' className='text-xs'>
                            可安全认领
                          </Badge>
                        )}
                      </TableCell>
                    </TableRow>
                  )
                })
              )}
            </TableBody>
          </Table>
        </div>

        <DialogFooter>
          <Button variant='outline' onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            disabled={selectedTags.size === 0 || claimMut.isPending}
            onClick={() => claimMut.mutate()}
          >
            {claimMut.isPending ? '认领同步中...' : `无损认领选中项 (${selectedTags.size})`}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
