import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { Import, Wand2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { notifyNodeSyncWarnings } from '@/lib/node-sync-toast'
import { batchImportUserExits, batchParseUserExits } from '@/lib/subseek-api'
import type { ParsedUserExitLine, ServerRecord } from '@/lib/subseek-types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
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
import { Textarea } from '@/components/ui/textarea'

interface BatchPasteDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  servers: ServerRecord[]
  onImported: () => void
}

export function BatchPasteDialog({
  open,
  onOpenChange,
  servers,
  onImported,
}: BatchPasteDialogProps) {
  const [rawText, setRawText] = useState('')
  const [parsed, setParsed] = useState<ParsedUserExitLine[]>([])
  const [serverId, setServerId] = useState<string>('all')
  const [silentBind, setSilentBind] = useState(true)

  const parseMutation = useMutation({
    mutationFn: () => batchParseUserExits(rawText),
    onSuccess: (items) => {
      setParsed(items)
      toast.success(`解析完成：共识别 ${items.length} 行`)
    },
    onError: handleServerError,
  })

  const importMutation = useMutation({
    mutationFn: () =>
      batchImportUserExits({
        items: parsed,
        server_id: serverId === 'all' ? null : Number(serverId),
        silent_bind: silentBind,
      }),
    onSuccess: (res) => {
      const warned = notifyNodeSyncWarnings(res, {
        title: `已导入 ${res.imported.length} 条专属出口，但部分节点同步失败`,
        onReconciled: onImported,
      })
      if (!warned) {
        toast.success(
          `已导入 ${res.imported.length} 条专属出口${res.skipped.length > 0 ? `，跳过 ${res.skipped.length} 条` : ''}`
        )
      }
      setParsed([])
      setRawText('')
      onOpenChange(false)
      onImported()
    },
    onError: handleServerError,
  })

  const validCount = parsed.filter((p) => !p.error && p.matched_user.trim()).length

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[90vh] flex-col sm:max-w-5xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Wand2 className='text-primary size-5' />
            批量文本粘贴智能自动配对导入
          </DialogTitle>
          <DialogDescription>
            每行支持 `user|socks5://u:p@host:port#备注`、`socks5://u:p@host:port#user` 或 `ip:port:user:pass#备注`，自动按系统用户名配对。
          </DialogDescription>
        </DialogHeader>

        <div className='space-y-3'>
          <Textarea
            rows={5}
            value={rawText}
            onChange={(e) => setRawText(e.target.value)}
            placeholder={`alice|socks5://u1:p1@203.0.113.1:1080#东京住宅\n198.51.100.2:1080:u2:p2#bob`}
            className='font-mono text-xs'
          />
          <div className='flex flex-wrap items-center gap-3'>
            <Button
              size='sm'
              disabled={!rawText.trim() || parseMutation.isPending}
              onClick={() => parseMutation.mutate()}
            >
              <Wand2 className='mr-1.5 size-4' />
              {parseMutation.isPending ? '解析中...' : '智能解析预览'}
            </Button>
            <div className='flex items-center gap-2'>
              <Label className='text-xs'>生效中转机</Label>
              <Select value={serverId} onValueChange={setServerId}>
                <SelectTrigger className='h-8 w-44 text-xs'>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='all'>全部中转机</SelectItem>
                  {servers.map((s) => (
                    <SelectItem key={s.id} value={String(s.id)}>
                      {s.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='flex items-center gap-2'>
              <Switch checked={silentBind} onCheckedChange={setSilentBind} id='batch-silent' />
              <Label htmlFor='batch-silent' className='text-xs'>
                静默绑定（对用户隐藏）
              </Label>
            </div>
          </div>
        </div>

        <div className='min-h-[200px] flex-1 overflow-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className='w-12'>行</TableHead>
                <TableHead>配对用户（可编辑）</TableHead>
                <TableHead>置信度</TableHead>
                <TableHead>类型 / 目标地址</TableHead>
                <TableHead>备注 / 错误</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {parsed.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={5} className='text-muted-foreground py-8 text-center text-sm'>
                    粘贴代理列表后点击“智能解析预览”查看自动配对结果。
                  </TableCell>
                </TableRow>
              ) : (
                parsed.map((item, idx) => (
                  <TableRow key={`${item.line_no}-${idx}`}>
                    <TableCell className='text-xs'>{item.line_no}</TableCell>
                    <TableCell>
                      <Input
                        value={item.matched_user}
                        placeholder='未匹配，可手动填入'
                        onChange={(e) =>
                          setParsed((prev) =>
                            prev.map((row, i) =>
                              i === idx ? { ...row, matched_user: e.target.value } : row
                            )
                          )
                        }
                        className='h-8 w-36 text-xs'
                      />
                    </TableCell>
                    <TableCell>
                      <Badge
                        variant={
                          item.confidence === 'explicit' || item.confidence === 'exact_remark'
                            ? 'default'
                            : item.confidence === 'prefix_remark'
                              ? 'secondary'
                              : 'destructive'
                        }
                      >
                        {item.confidence}
                      </Badge>
                    </TableCell>
                    <TableCell className='font-mono text-xs'>
                      {item.exit_type} · {item.target?.host}:{item.target?.port}
                    </TableCell>
                    <TableCell className='text-xs'>
                      {item.error ? (
                        <span className='text-destructive'>{item.error}</span>
                      ) : (
                        item.remark || '—'
                      )}
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </div>

        <DialogFooter>
          <Button variant='outline' onClick={() => onOpenChange(false)}>取消</Button>
          <Button
            disabled={validCount === 0 || importMutation.isPending}
            onClick={() => importMutation.mutate()}
          >
            <Import className='mr-1.5 size-4' />
            一键导入有效项 ({validCount})
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
