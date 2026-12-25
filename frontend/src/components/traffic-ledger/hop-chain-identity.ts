export interface HopChainIdentity {
  username: string
  packageLabel: string
}

export function formatHopChainIdentity(row: {
  username?: string
  user_package_id?: number
}): HopChainIdentity {
  return {
    username: row.username || '—',
    packageLabel: row.user_package_id ? `套餐 #${row.user_package_id}` : '直连/未绑定',
  }
}
