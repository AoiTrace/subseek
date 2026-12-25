import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AlertCircle, ArrowDown, ArrowUp, Loader2, RefreshCw, Save } from 'lucide-react'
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
  assertPackageNodesCanSave,
  buildEditablePackageNodeRows,
  buildPackageNodeSavePayload,
  derivePackageNodesDialogState,
  refetchFailedPackageNodeQueries,
  togglePackageNodeRow,
  type EditableNodeRow,
  type PackageNodesDialogState,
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

export interface PackageNodesDialogBodyProps {
  pkg: PackageRecord | null
  isBindAll: boolean
  state: PackageNodesDialogState
  rows: EditableNodeRow[]
  isSaving: boolean
  isRetrying?: boolean
  onRetry: () => void
  onClose: () => void
  onSave: () => void
  onToggleRow: (inboundId: number, checked: boolean) => void
  onMoveRow: (index: number, delta: -1 | 1) => void
  onUpdateRow: (
    inboundId: number,
    patch: Partial<Pick<EditableNodeRow, 'custom_name' | 'custom_name_dirty' | 'multiplier_override' | 'speed_override_mbps'>>
  ) => void
}

const EMPTY_SERVERS: ServerRecord[] = []
const EMPTY_INBOUNDS: InboundRecord[] = []
const EMPTY_BOUND_NODES: InboundNodeInfo[] = []

export function PackageNodesDialogBody({
  pkg,
  isBindAll,
  state,
  rows,
  isSaving,
  isRetrying = false,
  onRetry,
  onClose,
  onSave,
  onToggleRow,
  onMoveRow,
  onUpdateRow,
}: PackageNodesDialogBodyProps) {
  const controlsDisabled = !state.isDialogReady || isSaving

  return (
    <>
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

      {state.hasQueryError && (
        <div
          role='alert'
          className='border-destructive/50 bg-destructive/10 text-destructive flex flex-wrap items-center justify-between gap-3 rounded-md border px-3 py-2.5 text-sm'
        >
          <div className='flex items-start gap-2'>
            <AlertCircle className='mt-0.5 size-4 shrink-0' />
            <div className='space-y-0.5'>
              <div className='font-medium'>加载节点绑定配置失败，已禁止保存以防覆盖原有数据</div>
              <div className='text-xs opacity-90'>
                {state.errorItems.map((item) => `${item.label}：${item.message}`).join('；')}
              </div>
            </div>
          </div>
          <Button
            type='button'
            size='sm'
            variant='outline'
            disabled={isRetrying}
            onClick={onRetry}
          >
            <RefreshCw className={`mr-1.5 size-3.5 ${isRetrying ? 'animate-spin' : ''}`} />
            {isRetrying ? '重试中...' : '重试加载'}
          </Button>
        </div>
      )}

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
            {state.hasQueryError ? (
              <TableRow>
                <TableCell colSpan={6} className='text-muted-foreground py-8 text-center'>
                  加载失败，当前为只读状态，请重试加载后再修改保存。
                </TableCell>
              </TableRow>
            ) : !state.isDialogReady ? (
              <TableRow>
                <TableCell colSpan={6} className='text-muted-foreground py-8 text-center'>
                  <span className='inline-flex items-center gap-2'>
                    <Loader2 className='size-4 animate-spin' />
                    正在加载套餐节点绑定配置...
                  </span>
                </TableCell>
              </TableRow>
            ) : rows.length === 0 ? (
              <TableRow>
                <TableCell colSpan={6} className='text-muted-foreground py-8 text-center'>
                  暂无可绑定的 Xray 入站节点，请先前往“远程节点”创建或认领入站。
                </TableCell>
              </TableRow>
            ) : (
              rows.map((row, idx) => {
                const inputsDisabled = controlsDisabled || (!isBindAll && !row.selected)
                const isExcludedOverride = isBindAll && !row.selected
                return (
                  <TableRow
                    key={row.inbound_id}
                    className={isExcludedOverride ? 'opacity-70' : undefined}
                  >
                    <TableCell>
                      <Checkbox
                        checked={row.selected}
                        disabled={controlsDisabled}
                        onCheckedChange={(checked) =>
                          onToggleRow(row.inbound_id, Boolean(checked))
                        }
                      />
                    </TableCell>
                    <TableCell>
                      <div className='flex items-center gap-0.5'>
                        <Button
                          size='icon'
                          variant='ghost'
                          className='h-6 w-6'
                          disabled={controlsDisabled || idx === 0}
                          onClick={() => onMoveRow(idx, -1)}
                        >
                          <ArrowUp className='size-3.5' />
                        </Button>
                        <Button
                          size='icon'
                          variant='ghost'
                          className='h-6 w-6'
                          disabled={controlsDisabled || idx === rows.length - 1}
                          onClick={() => onMoveRow(idx, 1)}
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
                          onUpdateRow(row.inbound_id, {
                            custom_name: e.target.value,
                            custom_name_dirty: true,
                          })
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
                          onUpdateRow(row.inbound_id, {
                            multiplier_override: e.target.value,
                          })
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
                          onUpdateRow(row.inbound_id, {
                            speed_override_mbps: e.target.value,
                          })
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
        <Button variant='outline' onClick={onClose}>
          取消
        </Button>
        <Button disabled={!state.canSave} onClick={onSave}>
          <Save className='mr-1.5 size-4' />
          {isSaving ? '保存中...' : '保存绑定'}
        </Button>
      </DialogFooter>
    </>
  )
}

export function PackageNodesDialog({
  open,
  onOpenChange,
  pkg,
  onSaved,
}: PackageNodesDialogProps) {
  const queryClient = useQueryClient()
  const [rows, setRows] = useState<EditableNodeRow[]>([])
  const [hasReordered, setHasReordered] = useState(false)
  const [initializedSession, setInitializedSession] = useState<string | null>(null)
  const isBindAll = Boolean(pkg?.bind_all_nodes)

  const serversQuery = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: open && Boolean(pkg),
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })

  const inboundsQuery = useQuery({
    queryKey: ['xray-inbounds', 'all'],
    queryFn: () => listInbounds(),
    enabled: open && Boolean(pkg),
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })

  const boundNodesQuery = useQuery({
    queryKey: ['package-nodes', pkg?.id],
    queryFn: () => listPackageNodes(pkg!.id),
    enabled: open && Boolean(pkg),
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })

  const servers = serversQuery.data ?? EMPTY_SERVERS
  const allInbounds = inboundsQuery.data ?? EMPTY_INBOUNDS
  const boundNodes = boundNodesQuery.data ?? EMPTY_BOUND_NODES

  const saveMutation = useMutation({
    mutationFn: async (targetPkgId: number | null) => {
      assertPackageNodesCanSave({
        pkg: targetPkgId === null ? null : pkg,
        isDialogReady: dialogState.isDialogReady,
        hasQueryError: dialogState.hasQueryError,
      })
      const payload = buildPackageNodeSavePayload(isBindAll, rows, hasReordered)
      return setPackageNodes(targetPkgId!, payload)
    },
    onSuccess: async (_data, targetPkgId) => {
      if (targetPkgId !== null) {
        await queryClient.invalidateQueries({
          queryKey: ['package-nodes', targetPkgId],
        })
      }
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

  const dialogState = derivePackageNodesDialogState({
    open,
    pkg,
    initializedSession,
    serversQuery,
    inboundsQuery,
    boundNodesQuery,
    isSaving: saveMutation.isPending,
  })

  const isRetrying =
    (serversQuery.isError && serversQuery.isFetching) ||
    (inboundsQuery.isError && inboundsQuery.isFetching) ||
    (boundNodesQuery.isError && boundNodesQuery.isFetching)

  useEffect(() => {
    if (!dialogState.sessionKey || dialogState.hasQueryError) {
      setRows((prev) => (prev.length === 0 ? prev : []))
      setHasReordered((prev) => (prev ? false : prev))
      setInitializedSession((prev) => (prev === null ? prev : null))
      return
    }
    if (initializedSession === dialogState.sessionKey) return
    if (!dialogState.canInitialize) {
      setRows((prev) => (prev.length === 0 ? prev : []))
      setHasReordered((prev) => (prev ? false : prev))
      setInitializedSession((prev) => (prev === null ? prev : null))
      return
    }

    setRows(
      buildEditablePackageNodeRows(
        isBindAll,
        servers,
        allInbounds,
        boundNodes
      )
    )
    setHasReordered(false)
    setInitializedSession(dialogState.sessionKey)
  }, [
    dialogState.sessionKey,
    dialogState.hasQueryError,
    dialogState.canInitialize,
    initializedSession,
    isBindAll,
    servers,
    allInbounds,
    boundNodes,
  ])

  const moveRow = (index: number, delta: -1 | 1) => {
    if (!dialogState.isDialogReady || saveMutation.isPending) return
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

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='flex max-h-[88vh] flex-col sm:max-w-5xl'>
        <PackageNodesDialogBody
          pkg={pkg}
          isBindAll={isBindAll}
          state={dialogState}
          rows={rows}
          isSaving={saveMutation.isPending}
          isRetrying={isRetrying}
          onRetry={() => {
            void refetchFailedPackageNodeQueries({
              serversQuery,
              inboundsQuery,
              boundNodesQuery,
            })
          }}
          onClose={() => onOpenChange(false)}
          onSave={() => saveMutation.mutate(pkg?.id ?? null)}
          onToggleRow={(inboundId, checked) => {
            if (!dialogState.isDialogReady || saveMutation.isPending) return
            setRows((prev) => togglePackageNodeRow(prev, inboundId, checked, isBindAll))
          }}
          onMoveRow={moveRow}
          onUpdateRow={(inboundId, patch) => {
            if (!dialogState.isDialogReady || saveMutation.isPending) return
            setRows((prev) =>
              prev.map((item) =>
                item.inbound_id === inboundId ? { ...item, ...patch } : item
              )
            )
          }}
        />
      </DialogContent>
    </Dialog>
  )
}
