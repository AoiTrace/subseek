import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import {
  Columns2,
  GitCompareArrows,
  Loader2,
  Minus,
  Plus,
  Rows3,
} from 'lucide-react'
import { toast } from 'sonner'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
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
import { Textarea } from '@/components/ui/textarea'
import { listSpeedbenchTemplates, previewTemplateDiff } from './api'
import type {
  DiffClientFormat,
  DiffLine,
  DiffNodeInput,
  TemplateDiffResult,
} from './types'

export interface TemplateDiffDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  initialTemplateId?: number
  initialTemplateContent?: string
  initialFormat?: DiffClientFormat
  sampleNodes?: DiffNodeInput[]
  title?: string
}

interface SplitRow {
  left?: DiffLine
  right?: DiffLine
}

function buildSplitRows(lines: DiffLine[]): SplitRow[] {
  const rows: SplitRow[] = []
  let i = 0
  while (i < lines.length) {
    const cur = lines[i]
    if (cur.kind === 'equal') {
      rows.push({ left: cur, right: cur })
      i++
      continue
    }
    const dels: DiffLine[] = []
    const ins: DiffLine[] = []
    while (i < lines.length && lines[i].kind === 'delete') {
      dels.push(lines[i])
      i++
    }
    while (i < lines.length && lines[i].kind === 'insert') {
      ins.push(lines[i])
      i++
    }
    const maxLen = Math.max(dels.length, ins.length)
    for (let k = 0; k < maxLen; k++) {
      rows.push({ left: dels[k], right: ins[k] })
    }
  }
  return rows
}

const FORMAT_LABELS: Record<DiffClientFormat, string> = {
  clash: 'Clash / Mihomo',
  'sing-box': 'sing-box',
  surge: 'Surge',
  loon: 'Loon',
  'quantumult-x': 'Quantumult X',
}

export function TemplateDiffDialog({
  open,
  onOpenChange,
  initialTemplateId,
  initialTemplateContent = '',
  initialFormat = 'clash',
  sampleNodes,
  title = '模板 vs 渲染成品 Diff 预览',
}: TemplateDiffDialogProps) {
  const [format, setFormat] = useState<DiffClientFormat>(initialFormat)
  const [templateId, setTemplateId] = useState<string>(
    initialTemplateId ? String(initialTemplateId) : 'default'
  )
  const [templateContent, setTemplateContent] = useState<string>(
    initialTemplateContent
  )
  const [sampleCount, setSampleCount] = useState<number>(3)
  const [viewMode, setViewMode] = useState<'split' | 'unified'>('split')
  const [diffResult, setDiffResult] = useState<TemplateDiffResult | null>(null)

  useEffect(() => {
    setFormat(initialFormat)
  }, [initialFormat])

  useEffect(() => {
    if (initialTemplateContent) {
      setTemplateContent(initialTemplateContent)
    }
  }, [initialTemplateContent])

  useEffect(() => {
    if (initialTemplateId) {
      setTemplateId(String(initialTemplateId))
    }
  }, [initialTemplateId])

  const templatesQuery = useQuery({
    queryKey: ['speedbench', 'templates'],
    queryFn: listSpeedbenchTemplates,
    enabled: open,
    staleTime: 30_000,
  })

  const diffMutation = useMutation({
    mutationFn: () =>
      previewTemplateDiff({
        template_id:
          templateId !== 'default' ? Number(templateId) : undefined,
        template_content: templateContent.trim() || undefined,
        format,
        nodes: sampleNodes && sampleNodes.length > 0 ? sampleNodes : undefined,
        sample_count: sampleCount,
        context_lines: 3,
      }),
    onSuccess: (res) => {
      setDiffResult(res)
    },
    onError: (err: unknown) => {
      const msg =
        (err as { response?: { data?: { error?: string } } })?.response?.data
          ?.error ?? '渲染 Diff 失败，请检查模板语法'
      toast.error(msg)
    },
  })

  // Auto-run preview once when opened.
  useEffect(() => {
    if (open && !diffResult && !diffMutation.isPending) {
      diffMutation.mutate()
    }
  }, [open])

  const splitRows = useMemo(
    () => (diffResult ? buildSplitRows(diffResult.lines ?? []) : []),
    [diffResult]
  )

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[90vh] w-[96vw] max-w-6xl flex-col gap-3 p-4 sm:p-6'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2 text-base'>
            <GitCompareArrows className='text-primary size-5' />
            {title}
          </DialogTitle>
          <DialogDescription className='text-xs'>
            基于纯 Go Myers/LCS 行级差分算法，预览节点与策略组注入前后的配置变更。
          </DialogDescription>
        </DialogHeader>

        {/* Controls */}
        <div className='grid gap-3 rounded-lg border p-3 sm:grid-cols-12'>
          <div className='space-y-1 sm:col-span-3'>
            <Label className='text-xs'>目标客户端格式</Label>
            <Select
              value={format}
              onValueChange={(v) => setFormat(v as DiffClientFormat)}
            >
              <SelectTrigger className='h-8 text-xs'>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {(Object.keys(FORMAT_LABELS) as DiffClientFormat[]).map(
                  (fmt) => (
                    <SelectItem key={fmt} value={fmt}>
                      {FORMAT_LABELS[fmt]}
                    </SelectItem>
                  )
                )}
              </SelectContent>
            </Select>
          </div>

          <div className='space-y-1 sm:col-span-4'>
            <Label className='text-xs'>选择已有模板（可选）</Label>
            <Select value={templateId} onValueChange={setTemplateId}>
              <SelectTrigger className='h-8 text-xs'>
                <SelectValue placeholder='内置示例模板' />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value='default'>内置示例模板</SelectItem>
                {(templatesQuery.data ?? []).map((tpl) => (
                  <SelectItem key={tpl.id} value={String(tpl.id)}>
                    {tpl.name} ({tpl.category})
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          <div className='space-y-1 sm:col-span-2'>
            <Label className='text-xs'>示例节点数</Label>
            <Input
              type='number'
              min={1}
              max={4}
              value={sampleCount}
              onChange={(e) => setSampleCount(Number(e.target.value) || 3)}
              className='h-8 font-mono text-xs'
            />
          </div>

          <div className='flex items-end gap-2 sm:col-span-3'>
            <Button
              size='sm'
              className='h-8 flex-1 gap-1.5 text-xs'
              disabled={diffMutation.isPending}
              onClick={() => diffMutation.mutate()}
            >
              {diffMutation.isPending && (
                <Loader2 className='size-3.5 animate-spin' />
              )}
              生成对比
            </Button>
          </div>

          <div className='space-y-1 sm:col-span-12'>
            <Label className='text-xs'>
              自定义模板原稿（留空则读取所选模板或默认示例）
            </Label>
            <Textarea
              value={templateContent}
              onChange={(e) => setTemplateContent(e.target.value)}
              placeholder='粘贴 Clash YAML / sing-box JSON / Surge / Loon / Quantumult X 模板原稿...'
              className='h-20 resize-y font-mono text-xs'
            />
          </div>
        </div>

        {/* Summary badges & view toggle */}
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <div className='flex flex-wrap items-center gap-1.5'>
            {diffResult && (
              <>
                <Badge className='gap-1 bg-emerald-600 font-mono text-[11px] text-white hover:bg-emerald-600'>
                  <Plus className='size-3' />
                  {diffResult.stats.added_lines} 新增行
                </Badge>
                <Badge
                  variant='destructive'
                  className='gap-1 font-mono text-[11px]'
                >
                  <Minus className='size-3' />
                  {diffResult.stats.removed_lines} 移除行
                </Badge>
                <Badge variant='secondary' className='font-mono text-[11px]'>
                  注入节点 {diffResult.stats.injected_nodes}
                </Badge>
                <Badge variant='outline' className='font-mono text-[11px]'>
                  策略组 {diffResult.stats.proxy_group_count}
                </Badge>
                <Badge variant='outline' className='font-mono text-[11px]'>
                  规则 {diffResult.stats.rule_count}
                </Badge>
              </>
            )}
          </div>
          <div className='flex items-center gap-1 rounded-md border p-0.5'>
            <Button
              type='button'
              size='sm'
              variant={viewMode === 'split' ? 'secondary' : 'ghost'}
              className='h-7 gap-1 px-2.5 text-xs'
              onClick={() => setViewMode('split')}
            >
              <Columns2 className='size-3.5' />
              左右分栏
            </Button>
            <Button
              type='button'
              size='sm'
              variant={viewMode === 'unified' ? 'secondary' : 'ghost'}
              className='h-7 gap-1 px-2.5 text-xs'
              onClick={() => setViewMode('unified')}
            >
              <Rows3 className='size-3.5' />
              统一视图
            </Button>
          </div>
        </div>

        {/* Diff viewport */}
        <div className='bg-muted/20 min-h-[260px] flex-1 overflow-auto rounded-lg border font-mono text-xs'>
          {diffMutation.isPending && !diffResult ? (
            <div className='text-muted-foreground flex h-64 items-center justify-center'>
              <Loader2 className='mr-2 size-4 animate-spin' />
              正在计算行级 Diff...
            </div>
          ) : !diffResult ? (
            <div className='text-muted-foreground flex h-64 items-center justify-center'>
              点击「生成对比」查看差异
            </div>
          ) : viewMode === 'split' ? (
            <table className='w-full border-collapse text-left'>
              <thead className='bg-muted/70 sticky top-0 z-10 border-b text-[11px]'>
                <tr>
                  <th className='w-10 px-2 py-1 text-right font-medium'>#</th>
                  <th className='w-1/2 border-r px-2 py-1 font-medium'>
                    模板原稿
                  </th>
                  <th className='w-10 px-2 py-1 text-right font-medium'>#</th>
                  <th className='w-1/2 px-2 py-1 font-medium'>
                    渲染成品 ({FORMAT_LABELS[diffResult.format]})
                  </th>
                </tr>
              </thead>
              <tbody>
                {splitRows.map((row, idx) => (
                  <tr key={idx} className='border-border/40 border-b'>
                    <td
                      className={cn(
                        'text-muted-foreground w-10 select-none px-2 py-0.5 text-right align-top',
                        row.left?.kind === 'delete' &&
                          'bg-rose-500/15 text-rose-700 dark:text-rose-300'
                      )}
                    >
                      {row.left?.old_line ?? ''}
                    </td>
                    <td
                      className={cn(
                        'w-1/2 border-r px-2 py-0.5 align-top whitespace-pre-wrap break-all',
                        row.left?.kind === 'delete' &&
                          'bg-rose-500/10 text-rose-800 dark:text-rose-200'
                      )}
                    >
                      {row.left?.content ?? ''}
                    </td>
                    <td
                      className={cn(
                        'text-muted-foreground w-10 select-none px-2 py-0.5 text-right align-top',
                        row.right?.kind === 'insert' &&
                          'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                      )}
                    >
                      {row.right?.new_line ?? ''}
                    </td>
                    <td
                      className={cn(
                        'w-1/2 px-2 py-0.5 align-top whitespace-pre-wrap break-all',
                        row.right?.kind === 'insert' &&
                          'bg-emerald-500/10 text-emerald-800 dark:text-emerald-200'
                      )}
                    >
                      {row.right?.content ?? ''}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <div className='divide-border/30 divide-y'>
              {(diffResult.hunks ?? []).length === 0 ? (
                <div className='text-muted-foreground py-12 text-center'>
                  模板原稿与渲染成品无差异
                </div>
              ) : (
                diffResult.hunks.map((hunk, hi) => (
                  <div key={hi}>
                    <div className='bg-sky-500/10 text-sky-700 dark:text-sky-300 px-3 py-1 text-[11px] font-semibold'>
                      {hunk.header}
                    </div>
                    {hunk.lines.map((line, li) => (
                      <div
                        key={li}
                        className={cn(
                          'flex items-start gap-2 px-2 py-0.5 whitespace-pre-wrap break-all',
                          line.kind === 'insert' &&
                            'bg-emerald-500/10 text-emerald-800 dark:text-emerald-200',
                          line.kind === 'delete' &&
                            'bg-rose-500/10 text-rose-800 dark:text-rose-200'
                        )}
                      >
                        <span className='text-muted-foreground w-8 shrink-0 select-none text-right'>
                          {line.old_line || ''}
                        </span>
                        <span className='text-muted-foreground w-8 shrink-0 select-none text-right'>
                          {line.new_line || ''}
                        </span>
                        <span className='w-3 shrink-0 select-none font-bold'>
                          {line.kind === 'insert'
                            ? '+'
                            : line.kind === 'delete'
                              ? '-'
                              : ' '}
                        </span>
                        <span className='min-w-0 flex-1'>{line.content}</span>
                      </div>
                    ))}
                  </div>
                ))
              )}
            </div>
          )}
        </div>
      </DialogContent>
    </Dialog>
  )
}
