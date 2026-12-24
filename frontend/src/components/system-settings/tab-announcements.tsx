import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Megaphone, Pin, Plus, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import {
  categoryMeta,
  createAnnouncement,
  deleteAnnouncement,
  listAdminAnnouncements,
  listPackageOptions,
  updateAnnouncement,
} from '@/features/tgbot/api'
import type {
  Announcement,
  AnnouncementCategory,
  AnnouncementScope,
} from '@/features/tgbot/types'
import { handleServerError } from '@/lib/handle-server-error'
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
import { ConfirmDialog } from '@/components/confirm-dialog'

interface AnnouncementsTabProps {
  active: boolean
}

const ANNOUNCEMENT_TEMPLATES: Array<{
  key: string
  label: string
  category: AnnouncementCategory
  title: string
  content: string
  pinned: boolean
}> = [
  {
    key: 'gfw_blocked',
    label: '被墙告警模板',
    category: 'gfw_blocked',
    title: '【节点异常】部分线路受阻通知',
    content:
      '系统探测到部分线路出现网络阻断，正在切换备用入口与中转路径。请保持订阅自动更新，恢复后我们将第一时间通报。',
    pinned: true,
  },
  {
    key: 'gfw_recovered',
    label: '节点恢复模板',
    category: 'gfw_recovered',
    title: '【恢复通知】线路已恢复正常',
    content:
      '此前受影响节点现已恢复连通并完成三网测试，您可以正常使用。如仍有异常请尝试刷新订阅。',
    pinned: false,
  },
  {
    key: 'maintenance',
    label: '维护通知模板',
    category: 'maintenance',
    title: '【计划维护】节点升级与内核维护',
    content:
      '我们计划于今晚 03:00-04:00 进行例行内核升级与安全补丁维护，期间可能会有短暂波动，敬请谅解。',
    pinned: true,
  },
  {
    key: 'sub_update',
    label: '订阅更新模板',
    category: 'promo',
    title: '【订阅更新】新增高速线路与规则优化',
    content:
      '节点列表与分流规则集已完成更新，建议您在客户端中执行一次手动更新订阅以获取最新体验。',
    pinned: false,
  },
  {
    key: 'general',
    label: '通用公告模板',
    category: 'general',
    title: '系统公告',
    content: '您好，请留意本条站点通知。如有问题请联系管理员获取支持。',
    pinned: false,
  },
]

export function AnnouncementsTab({ active }: AnnouncementsTabProps) {
  const queryClient = useQueryClient()
  const [dialogOpen, setDialogOpen] = useState(false)
  const [editing, setEditing] = useState<Announcement | null>(null)
  const [removing, setRemoving] = useState<Announcement | null>(null)

  const [title, setTitle] = useState('')
  const [content, setContent] = useState('')
  const [category, setCategory] = useState<AnnouncementCategory>('general')
  const [scope, setScope] = useState<AnnouncementScope>('all')
  const [targetIds, setTargetIds] = useState<number[]>([])
  const [pinned, setPinned] = useState(false)
  const [pushUsers, setPushUsers] = useState(false)
  const [pushChannel, setPushChannel] = useState('')

  const listQuery = useQuery({
    queryKey: ['admin', 'announcements'],
    queryFn: listAdminAnnouncements,
    enabled: active,
  })
  const packagesQuery = useQuery({
    queryKey: ['admin', 'packages', 'options'],
    queryFn: listPackageOptions,
    enabled: active,
  })

  const saveMutation = useMutation({
    mutationFn: () => {
      const payload = {
        title: title.trim(),
        content: content.trim(),
        category,
        scope,
        target_package_ids: scope === 'packages' ? targetIds : [],
        pinned,
        push_tg_bound_users: pushUsers,
        push_tg_channel_id: pushChannel.trim(),
      }
      return editing
        ? updateAnnouncement(editing.id, payload)
        : createAnnouncement(payload)
    },
    onSuccess: () => {
      setDialogOpen(false)
      setEditing(null)
      toast.success(editing ? '公告已更新' : '公告已发布')
      void queryClient.invalidateQueries({
        queryKey: ['admin', 'announcements'],
      })
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => deleteAnnouncement(id),
    onSuccess: () => {
      setRemoving(null)
      toast.success('公告已删除')
      void queryClient.invalidateQueries({
        queryKey: ['admin', 'announcements'],
      })
    },
    onError: handleServerError,
  })

  const openFromTemplate = (tpl?: (typeof ANNOUNCEMENT_TEMPLATES)[number]) => {
    setEditing(null)
    setTitle(tpl?.title ?? '')
    setContent(tpl?.content ?? '')
    setCategory(tpl?.category ?? 'general')
    setScope('all')
    setTargetIds([])
    setPinned(tpl?.pinned ?? false)
    setPushUsers(false)
    setPushChannel('')
    setDialogOpen(true)
  }

  const openEdit = (ann: Announcement) => {
    setEditing(ann)
    setTitle(ann.title)
    setContent(ann.content)
    setCategory(ann.category)
    setScope(ann.scope)
    setTargetIds(ann.target_package_ids ?? [])
    setPinned(ann.pinned)
    setPushUsers(ann.push_tg_bound_users)
    setPushChannel(ann.push_tg_channel_id)
    setDialogOpen(true)
  }

  const rows = listQuery.data ?? []

  return (
    <div className='space-y-6'>
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <Megaphone className='text-primary size-5' />
              公告中心与快捷分类模板
            </CardTitle>
            <CardDescription className='mt-1'>
              支持被墙 / 恢复 / 维护 / 订阅更新 / 通用分类模板一键创建、置顶与按套餐定向推送。
            </CardDescription>
          </div>
          <Button size='sm' onClick={() => openFromTemplate()}>
            <Plus className='mr-1.5 size-4' />
            发布新公告
          </Button>
        </CardHeader>
        <CardContent className='space-y-4'>
          <div className='flex flex-wrap gap-2'>
            {ANNOUNCEMENT_TEMPLATES.map((tpl) => (
              <Button
                key={tpl.key}
                type='button'
                size='sm'
                variant='outline'
                onClick={() => openFromTemplate(tpl)}
              >
                {tpl.label}
              </Button>
            ))}
          </div>

          <div className='overflow-x-auto rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>标题与分类</TableHead>
                  <TableHead>发布范围</TableHead>
                  <TableHead>TG 推送</TableHead>
                  <TableHead>发布时间</TableHead>
                  <TableHead className='text-right'>操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.length === 0 ? (
                  <TableRow>
                    <TableCell
                      colSpan={5}
                      className='text-muted-foreground py-8 text-center text-sm'
                    >
                      暂无公告，点击上方模板或「发布新公告」快速创建。
                    </TableCell>
                  </TableRow>
                ) : (
                  rows.map((ann) => {
                    const meta = categoryMeta(ann.category)
                    return (
                      <TableRow key={ann.id}>
                        <TableCell>
                          <div className='flex flex-wrap items-center gap-1.5'>
                            {ann.pinned && (
                              <Pin className='text-primary size-3.5' />
                            )}
                            <span className='font-medium'>{ann.title}</span>
                            <Badge
                              variant='outline'
                              className={`text-[10px] ${meta.className}`}
                            >
                              {meta.label}
                            </Badge>
                          </div>
                          <p className='text-muted-foreground line-clamp-1 max-w-lg text-xs'>
                            {ann.content}
                          </p>
                        </TableCell>
                        <TableCell className='text-xs'>
                          {ann.scope === 'all'
                            ? '全部用户'
                            : `指定套餐: ${ann.target_package_ids.join(', ')}`}
                        </TableCell>
                        <TableCell className='font-mono text-xs'>
                          {ann.tg_pushed_count}
                        </TableCell>
                        <TableCell className='text-muted-foreground font-mono text-xs whitespace-nowrap'>
                          {new Date(ann.published_at).toLocaleString()}
                        </TableCell>
                        <TableCell className='text-right'>
                          <div className='flex justify-end gap-1'>
                            <Button
                              size='sm'
                              variant='ghost'
                              className='h-7 px-2 text-xs'
                              onClick={() => openEdit(ann)}
                            >
                              编辑
                            </Button>
                            <Button
                              size='icon'
                              variant='ghost'
                              className='text-destructive size-7'
                              onClick={() => setRemoving(ann)}
                            >
                              <Trash2 className='size-3.5' />
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    )
                  })
                )}
              </TableBody>
            </Table>
          </div>
        </CardContent>
      </Card>

      <Dialog open={dialogOpen} onOpenChange={setDialogOpen}>
        <DialogContent className='max-w-lg'>
          <DialogHeader>
            <DialogTitle>{editing ? '编辑公告' : '发布公告'}</DialogTitle>
            <DialogDescription>
              支持全部用户或按套餐定向投放，并同步推送至已绑定 TG 的用户或指定频道。
            </DialogDescription>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'>
              <Label>标题</Label>
              <Input
                value={title}
                onChange={(e) => setTitle(e.target.value)}
                placeholder='输入公告标题'
              />
            </div>
            <div className='space-y-1'>
              <Label>内容</Label>
              <Textarea
                rows={5}
                value={content}
                onChange={(e) => setContent(e.target.value)}
                placeholder='输入公告正文'
              />
            </div>
            <div className='grid grid-cols-2 gap-3'>
              <div className='space-y-1'>
                <Label>分类</Label>
                <Select
                  value={category}
                  onValueChange={(v) => setCategory(v as AnnouncementCategory)}
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='general'>常规公告</SelectItem>
                    <SelectItem value='maintenance'>维护通知</SelectItem>
                    <SelectItem value='gfw_blocked'>被墙告警</SelectItem>
                    <SelectItem value='gfw_recovered'>恢复通知</SelectItem>
                    <SelectItem value='promo'>订阅更新 / 活动</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className='space-y-1'>
                <Label>可见范围</Label>
                <Select
                  value={scope}
                  onValueChange={(v) => setScope(v as AnnouncementScope)}
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='all'>全部用户</SelectItem>
                    <SelectItem value='packages'>指定套餐定向</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
            {scope === 'packages' && (
              <div className='space-y-2 rounded-lg border p-3'>
                <Label className='text-xs'>目标套餐</Label>
                <div className='grid grid-cols-2 gap-2'>
                  {(packagesQuery.data ?? []).map((p) => (
                    <label
                      key={p.id}
                      className='flex cursor-pointer items-center gap-2 text-xs'
                    >
                      <Checkbox
                        checked={targetIds.includes(p.id)}
                        onCheckedChange={() =>
                          setTargetIds((prev) =>
                            prev.includes(p.id)
                              ? prev.filter((x) => x !== p.id)
                              : [...prev, p.id]
                          )
                        }
                      />
                      <span className='truncate'>
                        {p.name} (#{p.id})
                      </span>
                    </label>
                  ))}
                </div>
              </div>
            )}
            <div className='flex flex-wrap gap-6 pt-1'>
              <label className='flex cursor-pointer items-center gap-2 text-sm'>
                <Switch checked={pinned} onCheckedChange={setPinned} />
                置顶公告
              </label>
              <label className='flex cursor-pointer items-center gap-2 text-sm'>
                <Switch checked={pushUsers} onCheckedChange={setPushUsers} />
                推送 TG 绑定用户
              </label>
            </div>
            <div className='space-y-1'>
              <Label className='text-xs'>附加推送群组/频道 Chat ID（选填）</Label>
              <Input
                value={pushChannel}
                onChange={(e) => setPushChannel(e.target.value)}
                placeholder='-1001234567890'
                className='font-mono text-xs'
              />
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setDialogOpen(false)}>
              取消
            </Button>
            <Button
              disabled={
                !title.trim() || !content.trim() || saveMutation.isPending
              }
              onClick={() => saveMutation.mutate()}
            >
              {editing ? '保存更新' : '发布公告'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(removing)}
        onOpenChange={(o) => !o && setRemoving(null)}
        title='删除公告'
        desc={
          removing
            ? `确定删除公告「${removing.title}」吗？删除后用户端将不再显示。`
            : ''
        }
        cancelBtnText='取消'
        confirmText='确认删除'
        destructive
        isLoading={deleteMutation.isPending}
        handleConfirm={() => removing && deleteMutation.mutate(removing.id)}
      />
    </div>
  )
}
