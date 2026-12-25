import type { PackageNodeSetting } from '@/lib/subseek-types'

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
