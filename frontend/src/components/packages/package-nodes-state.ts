import type { PackageNodeSetting } from '@/lib/subseek-types'

export interface PackageNodesQueryLike {
  isPending: boolean
  isSuccess: boolean
  isError: boolean
  isFetching?: boolean
  error: unknown
}

export interface PackageNodesQueryRefetchLike {
  isError: boolean
  refetch: () => unknown
}

export interface PackageNodesQueryErrorItem {
  label: string
  message: string
}

export interface PackageNodesDialogState {
  sessionKey: string | null
  hasQueryError: boolean
  allQueriesSuccess: boolean
  isFetching: boolean
  canInitialize: boolean
  isDialogReady: boolean
  isLoading: boolean
  canSave: boolean
  errorItems: PackageNodesQueryErrorItem[]
}

export interface PackageFormNodesState extends PackageNodesDialogState {
  isEditMode: boolean
  isReady: boolean
}

export function getPackageNodesSessionKey(
  open: boolean,
  pkg: { id: number; bind_all_nodes?: boolean } | null
): string | null {
  if (!open || !pkg) return null
  return `${pkg.id}:${pkg.bind_all_nodes ? 'all' : 'explicit'}`
}

export function getPackageFormNodesSessionKey(
  open: boolean,
  pkg: { id: number; bind_all_nodes?: boolean } | null
): string | null {
  if (!open) return null
  if (!pkg) return 'new'
  return getPackageNodesSessionKey(true, pkg)
}

export function formatPackageNodesQueryError(error: unknown): string {
  if (error && typeof error === 'object') {
    const maybeAxios = error as {
      response?: { data?: { error?: unknown; message?: unknown } }
      message?: unknown
    }
    const respErr = maybeAxios.response?.data?.error
    if (typeof respErr === 'string' && respErr.trim() !== '') return respErr.trim()
    const respMsg = maybeAxios.response?.data?.message
    if (typeof respMsg === 'string' && respMsg.trim() !== '') return respMsg.trim()
    if (typeof maybeAxios.message === 'string' && maybeAxios.message.trim() !== '') {
      return maybeAxios.message.trim()
    }
  }
  if (typeof error === 'string' && error.trim() !== '') return error.trim()
  return '请求失败，请稍后重试'
}

function deriveQuerySessionState(params: {
  sessionKey: string | null
  initializedSession: string | null
  serversQuery: PackageNodesQueryLike
  inboundsQuery: PackageNodesQueryLike
  boundNodesQuery?: PackageNodesQueryLike
  isSaving: boolean
}): PackageNodesDialogState {
  const errorItems: PackageNodesQueryErrorItem[] = []
  if (params.serversQuery.isError) {
    errorItems.push({
      label: '服务器列表',
      message: formatPackageNodesQueryError(params.serversQuery.error),
    })
  }
  if (params.inboundsQuery.isError) {
    errorItems.push({
      label: '入站节点列表',
      message: formatPackageNodesQueryError(params.inboundsQuery.error),
    })
  }
  if (params.boundNodesQuery?.isError) {
    errorItems.push({
      label: '套餐节点绑定',
      message: formatPackageNodesQueryError(params.boundNodesQuery.error),
    })
  }

  const hasQueryError = errorItems.length > 0
  const isFetching = Boolean(
    params.serversQuery.isFetching ||
      params.inboundsQuery.isFetching ||
      params.boundNodesQuery?.isFetching
  )
  const allQueriesSuccess =
    params.serversQuery.isSuccess &&
    params.inboundsQuery.isSuccess &&
    (params.boundNodesQuery ? params.boundNodesQuery.isSuccess : true) &&
    !hasQueryError
  const isSessionInitialized =
    params.sessionKey !== null && params.initializedSession === params.sessionKey
  // Wait for active refetches to settle before locking a fresh open session so stale cache never wins.
  const canInitialize = Boolean(
    params.sessionKey !== null && allQueriesSuccess && !isFetching && !hasQueryError
  )
  const isDialogReady = Boolean(
    isSessionInitialized && allQueriesSuccess && !hasQueryError
  )
  const isLoading = Boolean(params.sessionKey !== null && !hasQueryError && !isDialogReady)
  const canSave = Boolean(isDialogReady && !params.isSaving)

  return {
    sessionKey: params.sessionKey,
    hasQueryError,
    allQueriesSuccess,
    isFetching,
    canInitialize,
    isDialogReady,
    isLoading,
    canSave,
    errorItems,
  }
}

export function derivePackageNodesDialogState(params: {
  open: boolean
  pkg: { id: number; bind_all_nodes?: boolean } | null
  initializedSession: string | null
  serversQuery: PackageNodesQueryLike
  inboundsQuery: PackageNodesQueryLike
  boundNodesQuery: PackageNodesQueryLike
  isSaving: boolean
}): PackageNodesDialogState {
  return deriveQuerySessionState({
    sessionKey: getPackageNodesSessionKey(params.open, params.pkg),
    initializedSession: params.initializedSession,
    serversQuery: params.serversQuery,
    inboundsQuery: params.inboundsQuery,
    boundNodesQuery: params.boundNodesQuery,
    isSaving: params.isSaving,
  })
}

export function derivePackageFormNodesState(params: {
  open: boolean
  pkg: { id: number; bind_all_nodes?: boolean } | null
  initializedSession: string | null
  serversQuery: PackageNodesQueryLike
  inboundsQuery: PackageNodesQueryLike
  boundNodesQuery?: PackageNodesQueryLike
  isSaving: boolean
}): PackageFormNodesState {
  const isEditMode = Boolean(params.pkg)
  const base = deriveQuerySessionState({
    sessionKey: getPackageFormNodesSessionKey(params.open, params.pkg),
    initializedSession: params.initializedSession,
    serversQuery: params.serversQuery,
    inboundsQuery: params.inboundsQuery,
    boundNodesQuery: isEditMode ? params.boundNodesQuery : undefined,
    isSaving: params.isSaving,
  })
  return {
    ...base,
    isEditMode,
    isReady: base.isDialogReady,
  }
}

export function assertPackageNodesCanSave(params: {
  pkg: { id: number } | null
  isDialogReady: boolean
  hasQueryError: boolean
}): void {
  if (!params.pkg || !params.isDialogReady || params.hasQueryError) {
    throw new Error('套餐节点配置尚未就绪或加载失败，已禁止保存以防覆盖原有绑定')
  }
}

export function assertPackageFormNodesCanSave(params: {
  isEdit: boolean
  pkg: { id: number } | null
  isReady: boolean
  hasQueryError: boolean
}): void {
  if (params.isEdit) {
    assertPackageNodesCanSave({
      pkg: params.pkg,
      isDialogReady: params.isReady,
      hasQueryError: params.hasQueryError,
    })
    return
  }
  if (!params.isReady || params.hasQueryError) {
    throw new Error('入站节点配置尚未就绪或加载失败，已禁止保存')
  }
}

export async function refetchFailedPackageNodeQueries(queries: {
  serversQuery: PackageNodesQueryRefetchLike
  inboundsQuery: PackageNodesQueryRefetchLike
  boundNodesQuery?: PackageNodesQueryRefetchLike
}): Promise<void> {
  const tasks: Promise<unknown>[] = []
  if (queries.serversQuery.isError) {
    tasks.push(Promise.resolve(queries.serversQuery.refetch()))
  }
  if (queries.inboundsQuery.isError) {
    tasks.push(Promise.resolve(queries.inboundsQuery.refetch()))
  }
  if (queries.boundNodesQuery?.isError) {
    tasks.push(Promise.resolve(queries.boundNodesQuery.refetch()))
  }
  await Promise.all(tasks)
}

export interface ServerSummaryLike {
  id: number
  name: string
}

export interface InboundSummaryLike {
  id: number
  server_id: number
  tag: string
  remark: string
  protocol: string
  transport: string
  port: number
  traffic_multiplier: number
}

export interface BoundNodeLike {
  setting_id: number
  inbound_id: number
  server_name: string
  custom_name: string
  sort_order: number
  multiplier_override: number
  speed_override_mbps: number
  setting_enabled: boolean
}

export interface EditableNodeRow {
  inbound_id: number
  selected: boolean
  has_explicit_setting: boolean
  server_name: string
  inbound_tag: string
  default_name: string
  protocol: string
  port: number
  default_multiplier: number
  custom_name: string
  custom_name_dirty: boolean
  sort_order: number
  has_bound_sort: boolean
  multiplier_override: string
  speed_override_mbps: string
  enabled: boolean
}

export function buildEditablePackageNodeRows(
  isBindAll: boolean,
  servers: ServerSummaryLike[],
  allInbounds: InboundSummaryLike[],
  boundNodes: BoundNodeLike[]
): EditableNodeRow[] {
  const srvMap = new Map(servers.map((s) => [s.id, s.name]))
  const boundMap = new Map(boundNodes.map((b) => [b.inbound_id, b]))

  const merged: EditableNodeRow[] = allInbounds.map((inb, idx) => {
    const bound = boundMap.get(inb.id)
    const hasExplicitSetting = Boolean(bound && bound.setting_id > 0)
    const defaultName = inb.remark || inb.tag

    if (isBindAll) {
      // Under bind_all packages, nodes default to enabled unless an explicit override disables them.
      const isExplicitlyDisabled = hasExplicitSetting && bound?.setting_enabled === false
      return {
        inbound_id: inb.id,
        selected: !isExplicitlyDisabled,
        has_explicit_setting: hasExplicitSetting,
        server_name: bound?.server_name ?? srvMap.get(inb.server_id) ?? `#${inb.server_id}`,
        inbound_tag: inb.tag,
        default_name: defaultName,
        protocol: `${inb.protocol}/${inb.transport}`,
        port: inb.port,
        default_multiplier: inb.traffic_multiplier || 1,
        custom_name: hasExplicitSetting ? (bound?.custom_name ?? '') : '',
        custom_name_dirty: false,
        sort_order: hasExplicitSetting ? bound!.sort_order : idx + 1,
        has_bound_sort: hasExplicitSetting,
        multiplier_override:
          bound && bound.multiplier_override >= 0 ? String(bound.multiplier_override) : '',
        speed_override_mbps:
          bound && bound.speed_override_mbps >= 0 ? String(bound.speed_override_mbps) : '',
        enabled: !isExplicitlyDisabled,
      }
    }

    return {
      inbound_id: inb.id,
      selected: Boolean(bound),
      has_explicit_setting: hasExplicitSetting,
      server_name: bound?.server_name ?? srvMap.get(inb.server_id) ?? `#${inb.server_id}`,
      inbound_tag: inb.tag,
      default_name: defaultName,
      protocol: `${inb.protocol}/${inb.transport}`,
      port: inb.port,
      default_multiplier: inb.traffic_multiplier || 1,
      custom_name: bound?.custom_name ?? inb.remark ?? inb.tag,
      custom_name_dirty: false,
      sort_order: bound ? bound.sort_order : idx + 1,
      has_bound_sort: Boolean(bound),
      multiplier_override:
        bound && bound.multiplier_override >= 0 ? String(bound.multiplier_override) : '',
      speed_override_mbps:
        bound && bound.speed_override_mbps >= 0 ? String(bound.speed_override_mbps) : '',
      enabled: bound ? bound.setting_enabled : true,
    }
  })

  if (isBindAll) {
    merged.sort((a, b) => {
      if (a.has_bound_sort !== b.has_bound_sort) {
        return a.has_bound_sort ? -1 : 1
      }
      if (a.sort_order !== b.sort_order) {
        return a.sort_order - b.sort_order
      }
      return a.inbound_id - b.inbound_id
    })
  } else {
    merged.sort((a, b) => a.sort_order - b.sort_order)
  }

  return merged
}

export function togglePackageNodeRow(
  rows: EditableNodeRow[],
  inboundId: number,
  checked: boolean,
  isBindAll: boolean
): EditableNodeRow[] {
  return rows.map((item) =>
    item.inbound_id === inboundId
      ? {
          ...item,
          selected: checked,
          enabled: isBindAll ? checked : item.enabled,
        }
      : item
  )
}

export function buildPackageNodeSavePayload(
  isBindAll: boolean,
  rows: EditableNodeRow[],
  hasReordered: boolean
): PackageNodeSetting[] {
  if (!isBindAll) {
    return rows
      .filter((r) => r.selected)
      .map((r, idx) => ({
        inbound_id: r.inbound_id,
        custom_name: r.custom_name.trim(),
        sort_order: idx + 1,
        multiplier_override:
          r.multiplier_override.trim() === '' ? -1 : Number(r.multiplier_override),
        speed_override_mbps:
          r.speed_override_mbps.trim() === '' ? -1 : Number(r.speed_override_mbps),
        enabled: r.enabled,
      }))
  }

  const out: PackageNodeSetting[] = []
  rows.forEach((r, idx) => {
    const isEnabled = Boolean(r.selected && r.enabled)
    const hasMultiplier = r.multiplier_override.trim() !== ''
    const hasSpeed = r.speed_override_mbps.trim() !== ''
    const shouldPersist =
      hasReordered ||
      !isEnabled ||
      r.has_explicit_setting ||
      r.custom_name_dirty ||
      hasMultiplier ||
      hasSpeed

    if (!shouldPersist) return

    out.push({
      inbound_id: r.inbound_id,
      custom_name: r.custom_name.trim(),
      sort_order: hasReordered ? idx + 1 : r.has_bound_sort ? r.sort_order : idx + 1,
      multiplier_override: hasMultiplier ? Number(r.multiplier_override) : -1,
      speed_override_mbps: hasSpeed ? Number(r.speed_override_mbps) : -1,
      enabled: isEnabled,
    })
  })
  return out
}
