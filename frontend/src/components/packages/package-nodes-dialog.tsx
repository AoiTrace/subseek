import { useEffect, useRef, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { ArrowDown, ArrowUp, Save } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import {
  listInbounds,
  listPackageNodes,
  listServers,
  setPackageNodes,
} from '@/lib/subseek-api'
import type {
  InboundNodeInfo,
  InboundRecord,
  PackageRecord,
  ServerRecord,
} from '@/lib/subseek-types'
import {
  buildEditablePackageNodeRows,
  buildPackageNodeSavePayload,
  togglePackageNodeRow,
  type EditableNodeRow,
} from '@/components/packages/package-nodes-state'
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
import { Input } from '@/components/ui/input'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

interface PackageNodesDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  pkg: PackageRecord | null
  onSaved: () => void
}

const EMPTY_SERVERS: ServerRecord[] = []
const EMPTY_INBOUNDS: InboundRecord[] = []
const EMPTY_BOUND_NODES: InboundNodeInfo[] = []

export function PackageNodesDialog({
  open,
  onOpenChange,
  pkg,
  onSaved,
}: PackageNodesDialogProps) {
  const [rows, setRows] = useState<EditableNodeRow[]>([])
  const [hasReordered, setHasReordered] = useState(false)
  const initializedSessionRef = useRef<string | null>(null)
  const isBindAll = Boolean(pkg?.bind_all_nodes)

  const { data: servers = EMPTY_SERVERS, isFetched: serversFetched } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: open,
  })

  const { data: allInbounds = EMPTY_INBOUNDS, isFetched: inboundsFetched } = useQuery({
    queryKey: ['xray-inbounds', 'all'],
    queryFn: () => listInbounds(),
    enabled: open,
  })

  const { data: boundNodes = EMPTY_BOUND_NODES, isFetched: boundNodesFetched } = useQuery({
    queryKey: ['package-nodes', pkg?.id],
    queryFn: () => listPackageNodes(pkg!.id),
    enabled: open && Boolean(pkg),
  })

  useEffect(() => {
    if (!open || !pkg) {
      initializedSessionRef.current = null
      setHasReordered(false)
      return
    }
    const sessionKey = `${pkg.id}:${pkg.bind_all_nodes ? 'all' : 'explicit'}`
    if (initializedSessionRef.current === sessionKey) return
    if (!serversFetched || !inboundsFetched || !boundNodesFetched) return

    setRows(
      buildEditablePackageNodeRows(
        Boolean(pkg.bind_all_nodes),
        servers,
        allInbounds,
        boundNodes
      )
    )
    setHasReordered(false)
    initializedSessionRef.current = sessionKey
  }, [
    open,
    pkg,
    servers,
    allInbounds,
    boundNodes,
    serversFetched,
    inboundsFetched,
    boundNodesFetched,
  ])

  const moveRow = (index: number, delta: -1 | 1) => {
    setHasReordered(true)
    setRows((prev) => {
      const target = index + delta
      if (target < 0 || target >= prev.length) return prev
      const copy = [...prev]
      const tmp = copy[index]
      copy[index] = copy[target]
      copy[target] = tmp
      return copy.map((r, i) => ({ ...r, sort_order: i + 1 }))
    })
  }

  const saveMutation = useMutation({
    mutationFn: async () => {
      if (!pkg) return
      const payload = buildPackageNodeSavePayload(isBindAll, rows, hasReordered)
      return setPackageNodes(pkg.id, payload)
    },
    onSuccess: () => {
      toast.success(
        isBindAll
          ? '套餐节点覆写与禁用策略已保存'
          : '套餐节点绑定与排序倍率已保存'
      )
      onOpenChange(false)
      onSaved()
    },
    onError: handleServerError,
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[88vh] flex-col sm:max-w-5xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <span>套餐绑定节点配置 — {pkg?.name}</span>
            {isBindAll && <Badge variant='secondary'>自动绑定全部节点</Badge>}
          </DialogTitle>
          <DialogDescription>
            {isBindAll
              ? '当前套餐已启用“绑定全部节点”，取消勾选将显式禁用对应节点，同时保留自定义名称、排序、倍率与限速覆写。'
              : '勾选该套餐开放的入站节点，可独立重命名、调整排序，并覆写倍率与节点级限速（留空表示继承默认）。'}
          </DialogDescription>
        </DialogHeader>

        <div className='min-h-[260px] flex-1 overflow-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className='w-12'>{isBindAll ? '启用' : '绑定'}</TableHead>
                <TableHead className='w-20'>排序</TableHead>
                <TableHead>服务器 / 入站</TableHead>
                <TableHead>对外自定义名称</TableHead>
                <TableHead className='w-32'>倍率覆写</TableHead>
                <TableHead className='w-32'>限速 Mbps</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={6} className='text-muted-foreground py-8 text-center'>
                    暂无可绑定的 Xray 入站节点，请先前往“远程节点”创建或认领入站。
                  </TableCell>
                </TableRow>
              ) : (
                rows.map((row, idx) => {
                  const inputsDisabled = !isBindAll && !row.selected
                  const isExcludedOverride = isBindAll && !row.selected
                  return (
                    <TableRow
                      key={row.inbound_id}
                      className={isExcludedOverride ? 'opacity-70' : undefined}
                    >
                      <TableCell>
                        <Checkbox
                          checked={row.selected}
                          onCheckedChange={(checked) =>
                            setRows((prev) =>
                              togglePackageNodeRow(
                                prev,
                                row.inbound_id,
                                Boolean(checked),
                                isBindAll
                              )
                            )
                          }
                        />
                      </TableCell>
                      <TableCell>
                        <div className='flex items-center gap-0.5'>
                          <Button
                            size='icon'
                            variant='ghost'
                            className='h-6 w-6'
                            disabled={idx === 0}
                            onClick={() => moveRow(idx, -1)}
                          >
                            <ArrowUp className='size-3.5' />
                          </Button>
                          <Button
                            size='icon'
                            variant='ghost'
                            className='h-6 w-6'
                            disabled={idx === rows.length - 1}
                            onClick={() => moveRow(idx, 1)}
                          >
                            <ArrowDown className='size-3.5' />
                          </Button>
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className='flex items-center gap-1.5 text-sm font-medium'>
                          <span>{row.server_name}</span>
                          {isExcludedOverride && (
                            <Badge variant='destructive' className='text-[10px]'>
                              已禁用
                            </Badge>
                          )}
                        </div>
                        <div className='text-muted-foreground flex items-center gap-1 text-xs'>
                          <span className='font-mono'>{row.inbound_tag}</span>
                          <Badge variant='outline' className='text-[10px]'>
                            {row.protocol}:{row.port}
                          </Badge>
                        </div>
                      </TableCell>
                      <TableCell>
                        <Input
                          value={row.custom_name}
                          placeholder={row.default_name}
                          disabled={inputsDisabled}
                          onChange={(e) =>
                            setRows((prev) =>
                              prev.map((item) =>
                                item.inbound_id === row.inbound_id
                                  ? {
                                      ...item,
                                      custom_name: e.target.value,
                                      custom_name_dirty: true,
                                    }
                                  : item
                              )
                            )
                          }
                          className='h-8 text-xs'
                        />
                      </TableCell>
                      <TableCell>
                        <Input
                          type='number'
                          step='0.1'
                          min={0}
                          disabled={inputsDisabled}
                          placeholder={`默认 ${row.default_multiplier}`}
                          value={row.multiplier_override}
                          onChange={(e) =>
                            setRows((prev) =>
                              prev.map((item) =>
                                item.inbound_id === row.inbound_id
                                  ? { ...item, multiplier_override: e.target.value }
                                  : item
                              )
                            )
                          }
                          className='h-8 text-xs'
                        />
                      </TableCell>
                      <TableCell>
                        <Input
                          type='number'
                          step='1'
                          min={0}
                          disabled={inputsDisabled}
                          placeholder='继承套餐'
                          value={row.speed_override_mbps}
                          onChange={(e) =>
                            setRows((prev) =>
                              prev.map((item) =>
                                item.inbound_id === row.inbound_id
                                  ? { ...item, speed_override_mbps: e.target.value }
                                  : item
                              )
                            )
                          }
                          className='h-8 text-xs'
                        />
                      </TableCell>
                    </TableRow>
                  )
                })
              )}
            </TableBody>
          </Table>
        </div>

        <DialogFooter>
          <Button variant='outline' onClick={() => onOpenChange(false)}>取消</Button>
          <Button disabled={saveMutation.isPending} onClick={() => saveMutation.mutate()}>
            <Save className='mr-1.5 size-4' />
            {saveMutation.isPending ? '保存中...' : '保存绑定'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
