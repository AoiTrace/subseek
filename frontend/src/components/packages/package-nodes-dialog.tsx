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
  PackageNodeSetting,
  PackageRecord,
  ServerRecord,
} from '@/lib/subseek-types'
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

interface EditableNodeRow {
  inbound_id: number
  selected: boolean
  server_name: string
  inbound_tag: string
  protocol: string
  port: number
  default_multiplier: number
  custom_name: string
  sort_order: number
  multiplier_override: string
  speed_override_mbps: string
  enabled: boolean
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
  const initializedSessionRef = useRef<string | null>(null)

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
      return
    }
    const sessionKey = String(pkg.id)
    if (initializedSessionRef.current === sessionKey) return
    if (!serversFetched || !inboundsFetched || !boundNodesFetched) return

    const srvMap = new Map(servers.map((s) => [s.id, s.name]))
    const boundMap = new Map(boundNodes.map((b) => [b.inbound_id, b]))

    const merged: EditableNodeRow[] = allInbounds.map((inb, idx) => {
      const bound = boundMap.get(inb.id)
      return {
        inbound_id: inb.id,
        selected: Boolean(bound),
        server_name: bound?.server_name ?? srvMap.get(inb.server_id) ?? `#${inb.server_id}`,
        inbound_tag: inb.tag,
        protocol: `${inb.protocol}/${inb.transport}`,
        port: inb.port,
        default_multiplier: inb.traffic_multiplier || 1,
        custom_name: bound?.custom_name ?? inb.remark ?? inb.tag,
        sort_order: bound ? bound.sort_order : idx + 1,
        multiplier_override:
          bound && bound.multiplier_override >= 0
            ? String(bound.multiplier_override)
            : '',
        speed_override_mbps:
          bound && bound.speed_override_mbps >= 0
            ? String(bound.speed_override_mbps)
            : '',
        enabled: bound ? bound.setting_enabled : true,
      }
    })
    merged.sort((a, b) => a.sort_order - b.sort_order)
    setRows(merged)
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
      const payload: PackageNodeSetting[] = rows
        .filter((r) => r.selected)
        .map((r, idx) => ({
          inbound_id: r.inbound_id,
          custom_name: r.custom_name.trim(),
          sort_order: idx + 1,
          multiplier_override:
            r.multiplier_override.trim() === ''
              ? -1
              : Number(r.multiplier_override),
          speed_override_mbps:
            r.speed_override_mbps.trim() === ''
              ? -1
              : Number(r.speed_override_mbps),
          enabled: r.enabled,
        }))
      return setPackageNodes(pkg.id, payload)
    },
    onSuccess: () => {
      toast.success('套餐节点绑定与排序倍率已保存')
      onOpenChange(false)
      onSaved()
    },
    onError: handleServerError,
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[88vh] flex-col sm:max-w-5xl'>
        <DialogHeader>
          <DialogTitle>套餐绑定节点配置 — {pkg?.name}</DialogTitle>
          <DialogDescription>
            勾选该套餐开放的入站节点，可独立重命名、调整排序，并覆写倍率与节点级限速（留空表示继承默认）。
          </DialogDescription>
        </DialogHeader>

        <div className='min-h-[260px] flex-1 overflow-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className='w-10'>绑定</TableHead>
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
                rows.map((row, idx) => (
                  <TableRow key={row.inbound_id}>
                    <TableCell>
                      <Checkbox
                        checked={row.selected}
                        onCheckedChange={(checked) =>
                          setRows((prev) =>
                            prev.map((item) =>
                              item.inbound_id === row.inbound_id
                                ? { ...item, selected: Boolean(checked) }
                                : item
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
                      <div className='text-sm font-medium'>{row.server_name}</div>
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
                        disabled={!row.selected}
                        onChange={(e) =>
                          setRows((prev) =>
                            prev.map((item) =>
                              item.inbound_id === row.inbound_id
                                ? { ...item, custom_name: e.target.value }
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
                        disabled={!row.selected}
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
                        disabled={!row.selected}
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
                ))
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
