import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Copy, FileCode2, Link2, RefreshCw } from 'lucide-react'
import {
  encodeURIBatchBase64,
  listAdminNodeURIs,
} from '@/lib/phase3-workflows-api'
import { copyToClipboard, listInbounds, listServers } from '@/lib/subseek-api'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

interface UriManagerDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function UriManagerDialog({ open, onOpenChange }: UriManagerDialogProps) {
  const [usernameFilter, setUsernameFilter] = useState('')
  const [serverFilter, setServerFilter] = useState('all')
  const [inboundFilter, setInboundFilter] = useState('all')
  const [selectedKeys, setSelectedKeys] = useState<Set<string>>(new Set())

  const { data: servers = [] } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: open,
  })
  const { data: inbounds = [] } = useQuery({
    queryKey: ['xray-inbounds', 'all'],
    queryFn: () => listInbounds(),
    enabled: open,
  })

  const filteredInbounds = useMemo(() => {
    if (serverFilter === 'all') return inbounds
    return inbounds.filter((i) => String(i.server_id) === serverFilter)
  }, [inbounds, serverFilter])

  const uriQuery = useQuery({
    queryKey: ['admin-node-uris', usernameFilter, serverFilter, inboundFilter],
    queryFn: () =>
      listAdminNodeURIs({
        username: usernameFilter.trim() || undefined,
        server_id: serverFilter === 'all' ? undefined : Number(serverFilter),
        inbound_id: inboundFilter === 'all' ? undefined : Number(inboundFilter),
      }),
    enabled: open,
  })

  const rows = uriQuery.data?.uris ?? []
  const rowKey = (idx: number, r: { username: string; inbound_id: number; user_package_id?: number }) =>
    `${r.username}-${r.inbound_id}-${r.user_package_id ?? idx}`

  const allSelected =
    rows.length > 0 && rows.every((r, idx) => selectedKeys.has(rowKey(idx, r)))

  const selectedURIs = useMemo(() => {
    const picked = rows
      .filter((r, idx) => selectedKeys.has(rowKey(idx, r)))
      .map((r) => r.uri)
      .filter(Boolean)
    return picked.length > 0 ? picked : rows.map((r) => r.uri).filter(Boolean)
  }, [rows, selectedKeys])

  const toggleAll = (checked: boolean) => {
    if (checked) {
      setSelectedKeys(new Set(rows.map((r, idx) => rowKey(idx, r))))
    } else {
      setSelectedKeys(new Set())
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[88vh] flex-col sm:max-w-6xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Link2 className='text-primary size-5' />
            URI 管理矩阵（用户 × 节点 × 服务器）
          </DialogTitle>
          <DialogDescription>
            查看并批量复制各用户套餐子账户专属协议分享 URI，支持换行拼接或 Base64 订阅编码复制。
          </DialogDescription>
        </DialogHeader>

        <div className='flex flex-wrap items-center gap-2'>
          <Input
            placeholder='按用户名筛选...'
            value={usernameFilter}
            onChange={(e) => setUsernameFilter(e.target.value)}
            className='h-8 w-44 text-xs'
          />
          <Select
            value={serverFilter}
            onValueChange={(v) => {
              setServerFilter(v)
              setInboundFilter('all')
            }}
          >
            <SelectTrigger className='h-8 w-44 text-xs'>
              <SelectValue placeholder='筛选服务器' />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value='all'>全部服务器</SelectItem>
              {servers.map((s) => (
                <SelectItem key={s.id} value={String(s.id)}>
                  {s.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Select value={inboundFilter} onValueChange={setInboundFilter}>
            <SelectTrigger className='h-8 w-52 text-xs'>
              <SelectValue placeholder='筛选节点 / 入站' />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value='all'>全部入站节点</SelectItem>
              {filteredInbounds.map((i) => (
                <SelectItem key={i.id} value={String(i.id)}>
                  {i.tag} ({i.protocol}:{i.port})
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Button
            size='sm'
            variant='ghost'
            className='h-8 text-xs'
            onClick={() => void uriQuery.refetch()}
          >
            <RefreshCw className='mr-1 size-3.5' />
            刷新
          </Button>
          <div className='ml-auto flex flex-wrap gap-2'>
            <Button
              size='sm'
              variant='outline'
              className='h-8 text-xs'
              disabled={selectedURIs.length === 0}
              onClick={() =>
                void copyToClipboard(
                  selectedURIs.join('\n'),
                  `${selectedURIs.length} 条 URI（换行拼接）`
                )
              }
            >
              <Copy className='mr-1 size-3.5' />
              {selectedKeys.size > 0
                ? `批量复制选中 (${selectedKeys.size})`
                : `复制全部 URI (${rows.length})`}
            </Button>
            <Button
              size='sm'
              className='h-8 text-xs'
              disabled={selectedURIs.length === 0}
              onClick={() =>
                void copyToClipboard(
                  encodeURIBatchBase64(selectedURIs),
                  `${selectedURIs.length} 条 Base64 URI`
                )
              }
            >
              <FileCode2 className='mr-1 size-3.5' />
              Base64 批量复制
            </Button>
          </div>
        </div>

        <div className='min-h-[280px] flex-1 overflow-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className='w-10'>
                  <Checkbox
                    checked={allSelected}
                    disabled={rows.length === 0}
                    onCheckedChange={(v) => toggleAll(Boolean(v))}
                  />
                </TableHead>
                <TableHead>用户 / 套餐</TableHead>
                <TableHead>服务器 / 节点</TableHead>
                <TableHead>协议</TableHead>
                <TableHead>专属分享 URI</TableHead>
                <TableHead className='w-20 text-right'>操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {uriQuery.isLoading ? (
                <TableRow>
                  <TableCell colSpan={6} className='text-muted-foreground py-10 text-center text-sm'>
                    正在生成子账户专属 URI 矩阵...
                  </TableCell>
                </TableRow>
              ) : uriQuery.isError ? (
                <TableRow>
                  <TableCell colSpan={6} className='text-destructive py-10 text-center text-sm'>
                    无法加载 /api/admin/nodes/uris，请确认后端服务已更新并支持该接口。
                  </TableCell>
                </TableRow>
              ) : rows.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={6} className='text-muted-foreground py-10 text-center text-sm'>
                    当前筛选条件下暂无子账户 URI 记录。
                  </TableCell>
                </TableRow>
              ) : (
                rows.map((r, idx) => {
                  const key = rowKey(idx, r)
                  const checked = selectedKeys.has(key)
                  return (
                    <TableRow key={key}>
                      <TableCell>
                        <Checkbox
                          checked={checked}
                          onCheckedChange={(v) => {
                            setSelectedKeys((prev) => {
                              const next = new Set(prev)
                              if (v) next.add(key)
                              else next.delete(key)
                              return next
                            })
                          }}
                        />
                      </TableCell>
                      <TableCell>
                        <div className='font-mono text-xs font-medium'>{r.username}</div>
                        <div className='text-muted-foreground text-[11px]'>
                          {r.package_name || (r.user_package_id ? `实例#${r.user_package_id}` : '—')}
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className='text-xs font-medium'>{r.node_name || r.inbound_tag}</div>
                        <div className='text-muted-foreground text-[11px]'>
                          {r.server_name} · :{r.port}
                        </div>
                      </TableCell>
                      <TableCell>
                        <Badge variant='outline' className='font-mono text-[10px] uppercase'>
                          {r.protocol}
                        </Badge>
                      </TableCell>
                      <TableCell className='max-w-[360px]'>
                        <div
                          className='bg-muted/50 truncate rounded px-2 py-1 font-mono text-[11px]'
                          title={r.uri}
                        >
                          {r.uri}
                        </div>
                      </TableCell>
                      <TableCell className='text-right'>
                        <Button
                          size='icon'
                          variant='ghost'
                          className='h-7 w-7'
                          onClick={() => void copyToClipboard(r.uri, `${r.username} - ${r.node_name}`)}
                        >
                          <Copy className='size-3.5' />
                        </Button>
                      </TableCell>
                    </TableRow>
                  )
                })
              )}
            </TableBody>
          </Table>
        </div>
      </DialogContent>
    </Dialog>
  )
}
