import { toast } from 'sonner'
import { api } from '@/lib/api'
import type {
  NodeSyncErrorDetail,
  NodeSyncFields,
  ReconcileNodesResponse,
} from '@/lib/subseek-types'

function formatDetail(detail: NodeSyncErrorDetail): string {
  if (typeof detail === 'string') return detail
  if (detail.tag) return `${detail.tag}: ${detail.error}`
  if (detail.exit_id !== undefined) {
    const owner = detail.username ? ` (${detail.username})` : ''
    return `exit #${detail.exit_id}${owner}: ${detail.error}`
  }
  return detail.error
}

export function formatNodeSyncWarnings(res?: NodeSyncFields | null): string {
  if (!res) return ''
  const parts: string[] = []
  if (res.node_sync_errors && res.node_sync_errors.length > 0) {
    for (const item of res.node_sync_errors) {
      const text = formatDetail(item).trim()
      if (text) parts.push(text)
    }
  }
  if (parts.length === 0 && typeof res.node_sync_error === 'string' && res.node_sync_error.trim()) {
    parts.push(res.node_sync_error.trim())
  }
  return parts.join('；')
}

export function hasNodeSyncWarnings(res?: NodeSyncFields | null): boolean {
  return formatNodeSyncWarnings(res).length > 0
}

export interface NotifyNodeSyncOptions {
  title?: string
  canReconcile?: boolean
  onReconciled?: () => void
}

async function runNodeReconcile(onReconciled?: () => void): Promise<void> {
  const toastId = toast.loading('正在重新同步节点...')
  try {
    const resp = await api.post<ReconcileNodesResponse>('/api/xray/inbounds/reconcile-nodes')
    if (resp.data?.reconciled === false || resp.data?.node_sync_error) {
      toast.error('节点同步重试仍失败', {
        id: toastId,
        description: resp.data?.node_sync_error || '未知同步错误',
        duration: 12000,
      })
      return
    }
    toast.success('节点同步已重新对齐', { id: toastId })
    onReconciled?.()
  } catch (err) {
    const msg =
      (err as { response?: { data?: { node_sync_error?: string; error?: string } } })?.response
        ?.data?.node_sync_error ??
      (err as { response?: { data?: { error?: string } } })?.response?.data?.error ??
      (err instanceof Error ? err.message : '节点同步重试失败')
    toast.error('节点同步重试失败', {
      id: toastId,
      description: msg,
      duration: 12000,
    })
  }
}

/**
 * Shows a prominent warning toast with exact node_sync_error / node_sync_errors
 * and an optional one-click reconcile retry button.
 * Returns true if a sync warning was displayed.
 */
export function notifyNodeSyncWarnings(
  res?: NodeSyncFields | null,
  options?: NotifyNodeSyncOptions
): boolean {
  const description = formatNodeSyncWarnings(res)
  if (!description) return false

  const canReconcile = options?.canReconcile ?? true
  toast.warning(options?.title ?? '操作已保存，但节点同步失败', {
    description,
    duration: 15000,
    ...(canReconcile
      ? {
          action: {
            label: '重试节点同步',
            onClick: () => {
              void runNodeReconcile(options?.onReconciled)
            },
          },
        }
      : {}),
  })
  return true
}
