import assert from 'node:assert/strict'
import test from 'node:test'
import {
  assertPackageFormNodesCanSave,
  assertPackageNodesCanSave,
  buildEditablePackageNodeRows,
  buildPackageNodeSavePayload,
  derivePackageFormNodesState,
  derivePackageNodesDialogState,
  formatPackageNodesQueryError,
  getPackageFormNodesSessionKey,
  getPackageNodesSessionKey,
  refetchFailedPackageNodeQueries,
  togglePackageNodeRow,
} from './package-nodes-state.ts'

const servers = [{ id: 1, name: 'Tokyo-1' }]
const inbounds = [
  {
    id: 10,
    server_id: 1,
    tag: 'vless-10',
    remark: 'Tokyo VLESS',
    protocol: 'vless',
    transport: 'raw',
    port: 443,
    traffic_multiplier: 1,
  },
  {
    id: 20,
    server_id: 1,
    tag: 'ss-20',
    remark: 'Tokyo SS',
    protocol: 'shadowsocks',
    transport: 'raw',
    port: 8388,
    traffic_multiplier: 1.5,
  },
  {
    id: 30,
    server_id: 1,
    tag: 'hy-30',
    remark: 'Tokyo HY',
    protocol: 'hysteria',
    transport: 'udp',
    port: 9443,
    traffic_multiplier: 2,
  },
]

test('bind_all load defaults nodes without disabled override to enabled and keeps disabled override unchecked with metadata', () => {
  const boundNodes = [
    {
      setting_id: 101,
      inbound_id: 10,
      server_name: 'Tokyo-1',
      custom_name: 'VIP Tokyo VLESS',
      sort_order: 2,
      multiplier_override: 2.5,
      speed_override_mbps: 100,
      setting_enabled: true,
    },
    {
      setting_id: 102,
      inbound_id: 20,
      server_name: 'Tokyo-1',
      custom_name: 'Disabled SS Override',
      sort_order: 1,
      multiplier_override: 3,
      speed_override_mbps: 50,
      setting_enabled: false,
    },
  ]

  const rows = buildEditablePackageNodeRows(true, servers, inbounds, boundNodes)
  assert.equal(rows.length, 3)

  const row20 = rows.find((r) => r.inbound_id === 20)!
  assert.equal(row20.selected, false)
  assert.equal(row20.enabled, false)
  assert.equal(row20.custom_name, 'Disabled SS Override')
  assert.equal(row20.sort_order, 1)
  assert.equal(row20.multiplier_override, '3')
  assert.equal(row20.speed_override_mbps, '50')

  const row10 = rows.find((r) => r.inbound_id === 10)!
  assert.equal(row10.selected, true)
  assert.equal(row10.enabled, true)
  assert.equal(row10.custom_name, 'VIP Tokyo VLESS')
  assert.equal(row10.multiplier_override, '2.5')
  assert.equal(row10.speed_override_mbps, '100')

  // Inbound 30 has no explicit override row -> defaults to enabled/checked under bind_all
  const row30 = rows.find((r) => r.inbound_id === 30)!
  assert.equal(row30.selected, true)
  assert.equal(row30.enabled, true)
  assert.equal(row30.has_explicit_setting, false)
  assert.equal(row30.custom_name, '')
})

test('bind_all save preserves disabled overrides, custom overrides, and newly disabled node without freezing untouched nodes', () => {
  const boundNodes = [
    {
      setting_id: 101,
      inbound_id: 10,
      server_name: 'Tokyo-1',
      custom_name: 'VIP Tokyo VLESS',
      sort_order: 2,
      multiplier_override: 2.5,
      speed_override_mbps: 100,
      setting_enabled: true,
    },
    {
      setting_id: 102,
      inbound_id: 20,
      server_name: 'Tokyo-1',
      custom_name: 'Disabled SS Override',
      sort_order: 1,
      multiplier_override: 3,
      speed_override_mbps: 50,
      setting_enabled: false,
    },
  ]

  let rows = buildEditablePackageNodeRows(true, servers, inbounds, boundNodes)
  // Save without touching row 20 -> disabled override MUST remain in payload!
  const untouchedPayload = buildPackageNodeSavePayload(true, rows, false)
  assert.equal(untouchedPayload.length, 2)
  assert.deepEqual(
    untouchedPayload.find((p) => p.inbound_id === 20),
    {
      inbound_id: 20,
      custom_name: 'Disabled SS Override',
      sort_order: 1,
      multiplier_override: 3,
      speed_override_mbps: 50,
      enabled: false,
    }
  )
  assert.deepEqual(
    untouchedPayload.find((p) => p.inbound_id === 10),
    {
      inbound_id: 10,
      custom_name: 'VIP Tokyo VLESS',
      sort_order: 2,
      multiplier_override: 2.5,
      speed_override_mbps: 100,
      enabled: true,
    }
  )

  // Now toggle inbound 30 off -> BOTH inbound 20 and 30 must be persisted as enabled: false
  rows = togglePackageNodeRow(rows, 30, false, true)
  const payloadAfterDisable = buildPackageNodeSavePayload(true, rows, false)
  assert.equal(payloadAfterDisable.length, 3)
  assert.equal(payloadAfterDisable.find((p) => p.inbound_id === 20)?.enabled, false)
  assert.equal(payloadAfterDisable.find((p) => p.inbound_id === 30)?.enabled, false)
  assert.equal(payloadAfterDisable.find((p) => p.inbound_id === 10)?.enabled, true)
})

test('bind_all re-enabling a previously disabled override preserves its custom metadata', () => {
  const boundNodes = [
    {
      setting_id: 102,
      inbound_id: 20,
      server_name: 'Tokyo-1',
      custom_name: 'Paused Node',
      sort_order: 5,
      multiplier_override: 2,
      speed_override_mbps: 80,
      setting_enabled: false,
    },
  ]
  let rows = buildEditablePackageNodeRows(true, servers, inbounds, boundNodes)
  rows = togglePackageNodeRow(rows, 20, true, true)
  const payload = buildPackageNodeSavePayload(true, rows, false)
  assert.deepEqual(payload, [
    {
      inbound_id: 20,
      custom_name: 'Paused Node',
      sort_order: 5,
      multiplier_override: 2,
      speed_override_mbps: 80,
      enabled: true,
    },
  ])
})

test('non-bind_all package keeps classic selected-only save semantics', () => {
  const boundNodes = [
    {
      setting_id: 1,
      inbound_id: 10,
      server_name: 'Tokyo-1',
      custom_name: 'Bound VLESS',
      sort_order: 1,
      multiplier_override: -1,
      speed_override_mbps: -1,
      setting_enabled: true,
    },
  ]
  const rows = buildEditablePackageNodeRows(false, servers, inbounds, boundNodes)
  assert.equal(rows.find((r) => r.inbound_id === 10)?.selected, true)
  assert.equal(rows.find((r) => r.inbound_id === 20)?.selected, false)
  assert.equal(rows.find((r) => r.inbound_id === 20)?.custom_name, 'Tokyo SS')
  const payload = buildPackageNodeSavePayload(false, rows, false)
  assert.deepEqual(payload, [
    {
      inbound_id: 10,
      custom_name: 'Bound VLESS',
      sort_order: 1,
      multiplier_override: -1,
      speed_override_mbps: -1,
      enabled: true,
    },
  ])
})

test('getPackageNodesSessionKey includes open flag, pkg id, and bind_all mode', () => {
  assert.equal(getPackageNodesSessionKey(false, { id: 1, bind_all_nodes: true }), null)
  assert.equal(getPackageNodesSessionKey(true, null), null)
  assert.equal(getPackageNodesSessionKey(true, { id: 7, bind_all_nodes: true }), '7:all')
  assert.equal(getPackageNodesSessionKey(true, { id: 7, bind_all_nodes: false }), '7:explicit')
})

test('derivePackageNodesDialogState requires all three queries isSuccess, no error, and matching initializedSession', () => {
  const ok = { isPending: false, isSuccess: true, isError: false, error: null }
  const pending = { isPending: true, isSuccess: false, isError: false, error: null }
  const failed = {
    isPending: false,
    isSuccess: false,
    isError: true,
    error: new Error('HTTP 500'),
  }

  const loadingState = derivePackageNodesDialogState({
    open: true,
    pkg: { id: 5, bind_all_nodes: true },
    initializedSession: null,
    serversQuery: ok,
    inboundsQuery: pending,
    boundNodesQuery: ok,
    isSaving: false,
  })
  assert.equal(loadingState.isLoading, true)
  assert.equal(loadingState.isDialogReady, false)
  assert.equal(loadingState.hasQueryError, false)
  assert.equal(loadingState.canSave, false)

  const errState = derivePackageNodesDialogState({
    open: true,
    pkg: { id: 5, bind_all_nodes: true },
    initializedSession: '5:all',
    serversQuery: ok,
    inboundsQuery: ok,
    boundNodesQuery: failed,
    isSaving: false,
  })
  assert.equal(errState.isLoading, false)
  assert.equal(errState.isDialogReady, false)
  assert.equal(errState.hasQueryError, true)
  assert.equal(errState.canSave, false)
  assert.deepEqual(
    errState.errorItems.map((item) => item.label),
    ['套餐节点绑定']
  )

  const staleSessionState = derivePackageNodesDialogState({
    open: true,
    pkg: { id: 6, bind_all_nodes: false },
    initializedSession: '5:all',
    serversQuery: ok,
    inboundsQuery: ok,
    boundNodesQuery: ok,
    isSaving: false,
  })
  assert.equal(staleSessionState.isDialogReady, false)
  assert.equal(staleSessionState.canSave, false)

  const readyState = derivePackageNodesDialogState({
    open: true,
    pkg: { id: 5, bind_all_nodes: true },
    initializedSession: '5:all',
    serversQuery: ok,
    inboundsQuery: ok,
    boundNodesQuery: ok,
    isSaving: false,
  })
  assert.equal(readyState.isDialogReady, true)
  assert.equal(readyState.canSave, true)

  const savingState = derivePackageNodesDialogState({
    open: true,
    pkg: { id: 5, bind_all_nodes: true },
    initializedSession: '5:all',
    serversQuery: ok,
    inboundsQuery: ok,
    boundNodesQuery: ok,
    isSaving: true,
  })
  assert.equal(savingState.isDialogReady, true)
  assert.equal(savingState.canSave, false)
})

test('assertPackageNodesCanSave throws when pkg missing, not ready, or query errored', () => {
  assert.throws(() =>
    assertPackageNodesCanSave({ pkg: null, isDialogReady: true, hasQueryError: false })
  )
  assert.throws(() =>
    assertPackageNodesCanSave({ pkg: { id: 1 }, isDialogReady: false, hasQueryError: false })
  )
  assert.throws(() =>
    assertPackageNodesCanSave({ pkg: { id: 1 }, isDialogReady: true, hasQueryError: true })
  )
  assert.doesNotThrow(() =>
    assertPackageNodesCanSave({ pkg: { id: 1 }, isDialogReady: true, hasQueryError: false })
  )
})

test('refetchFailedPackageNodeQueries invokes refetch only on errored queries', async () => {
  const calls: string[] = []
  await refetchFailedPackageNodeQueries({
    serversQuery: { isError: false, refetch: async () => void calls.push('servers') },
    inboundsQuery: { isError: true, refetch: async () => void calls.push('inbounds') },
    boundNodesQuery: { isError: true, refetch: async () => void calls.push('boundNodes') },
  })
  assert.deepEqual(calls, ['inbounds', 'boundNodes'])
})

test('reopening a package with warm cache (isSuccess + isFetching) blocks initialization until fresh fetch completes, while post-init refetch stays non-blocking', () => {
  const okFetching = {
    isPending: false,
    isSuccess: true,
    isError: false,
    isFetching: true,
    error: null,
  }
  const okIdle = {
    isPending: false,
    isSuccess: true,
    isError: false,
    isFetching: false,
    error: null,
  }

  // Re-opening pkg 5 before initializedSession is locked: stale cache is refetching.
  const staleFetchingState = derivePackageNodesDialogState({
    open: true,
    pkg: { id: 5, bind_all_nodes: true },
    initializedSession: null,
    serversQuery: okIdle,
    inboundsQuery: okIdle,
    boundNodesQuery: okFetching,
    isSaving: false,
  })
  assert.equal(staleFetchingState.isFetching, true)
  assert.equal(staleFetchingState.canInitialize, false)
  assert.equal(staleFetchingState.isDialogReady, false)
  assert.equal(staleFetchingState.isLoading, true)
  assert.equal(staleFetchingState.canSave, false)

  // Refetch finished -> session may now initialize from fresh server data.
  const settledState = derivePackageNodesDialogState({
    open: true,
    pkg: { id: 5, bind_all_nodes: true },
    initializedSession: null,
    serversQuery: okIdle,
    inboundsQuery: okIdle,
    boundNodesQuery: okIdle,
    isSaving: false,
  })
  assert.equal(settledState.isFetching, false)
  assert.equal(settledState.canInitialize, true)
  assert.equal(settledState.isDialogReady, false)

  // After initializedSession is locked, a silent background refetch must NOT flip the form back to loading or disable saving.
  const bgRefetchAfterInit = derivePackageNodesDialogState({
    open: true,
    pkg: { id: 5, bind_all_nodes: true },
    initializedSession: '5:all',
    serversQuery: okIdle,
    inboundsQuery: okIdle,
    boundNodesQuery: okFetching,
    isSaving: false,
  })
  assert.equal(bgRefetchAfterInit.isFetching, true)
  assert.equal(bgRefetchAfterInit.canInitialize, false)
  assert.equal(bgRefetchAfterInit.isDialogReady, true)
  assert.equal(bgRefetchAfterInit.isLoading, false)
  assert.equal(bgRefetchAfterInit.canSave, true)
})

test('formatPackageNodesQueryError extracts response or error message cleanly', () => {
  assert.equal(formatPackageNodesQueryError(new Error('boom 500')), 'boom 500')
  assert.equal(
    formatPackageNodesQueryError({ response: { data: { error: '数据库异常' } } }),
    '数据库异常'
  )
  assert.equal(formatPackageNodesQueryError(null), '请求失败，请稍后重试')
})

test('getPackageFormNodesSessionKey differentiates closed, create, and edit package modes', () => {
  assert.equal(getPackageFormNodesSessionKey(false, null), null)
  assert.equal(getPackageFormNodesSessionKey(false, { id: 3, bind_all_nodes: true }), null)
  assert.equal(getPackageFormNodesSessionKey(true, null), 'new')
  assert.equal(getPackageFormNodesSessionKey(true, { id: 3, bind_all_nodes: false }), '3:explicit')
  assert.equal(getPackageFormNodesSessionKey(true, { id: 3, bind_all_nodes: true }), '3:all')
})

test('derivePackageFormNodesState handles edit mode (3 queries, warm-cache refetch, 502 error) and create mode (2 queries only)', () => {
  const okIdle = { isPending: false, isSuccess: true, isError: false, isFetching: false, error: null }
  const okFetching = { isPending: false, isSuccess: true, isError: false, isFetching: true, error: null }
  const pending = { isPending: true, isSuccess: false, isError: false, isFetching: false, error: null }
  const err502 = {
    isPending: false,
    isSuccess: false,
    isError: true,
    isFetching: false,
    error: new Error('Request failed with status code 502'),
  }

  // Create mode: ignores disabled/pending/errored boundNodesQuery; needs servers + inbounds only.
  const createLoading = derivePackageFormNodesState({
    open: true,
    pkg: null,
    initializedSession: null,
    serversQuery: okIdle,
    inboundsQuery: pending,
    boundNodesQuery: err502,
    isSaving: false,
  })
  assert.equal(createLoading.isEditMode, false)
  assert.equal(createLoading.sessionKey, 'new')
  assert.equal(createLoading.hasQueryError, false)
  assert.equal(createLoading.isLoading, true)
  assert.equal(createLoading.isReady, false)
  assert.equal(createLoading.canSave, false)

  const createWarmFetching = derivePackageFormNodesState({
    open: true,
    pkg: null,
    initializedSession: null,
    serversQuery: okFetching,
    inboundsQuery: okIdle,
    boundNodesQuery: pending,
    isSaving: false,
  })
  assert.equal(createWarmFetching.canInitialize, false)
  assert.equal(createWarmFetching.isReady, false)
  assert.equal(createWarmFetching.isLoading, true)
  assert.equal(createWarmFetching.canSave, false)

  const createReady = derivePackageFormNodesState({
    open: true,
    pkg: null,
    initializedSession: 'new',
    serversQuery: okIdle,
    inboundsQuery: okIdle,
    boundNodesQuery: pending,
    isSaving: false,
  })
  assert.equal(createReady.isEditMode, false)
  assert.equal(createReady.hasQueryError, false)
  assert.equal(createReady.isReady, true)
  assert.equal(createReady.canSave, true)

  const createError = derivePackageFormNodesState({
    open: true,
    pkg: null,
    initializedSession: 'new',
    serversQuery: err502,
    inboundsQuery: okIdle,
    boundNodesQuery: pending,
    isSaving: false,
  })
  assert.equal(createError.hasQueryError, true)
  assert.equal(createError.isReady, false)
  assert.equal(createError.canSave, false)
  assert.deepEqual(
    createError.errorItems.map((i) => i.label),
    ['服务器列表']
  )

  // Edit mode: boundNodesQuery 502 error blocks readiness and saving.
  const editBoundError = derivePackageFormNodesState({
    open: true,
    pkg: { id: 9, bind_all_nodes: true },
    initializedSession: '9:all',
    serversQuery: okIdle,
    inboundsQuery: okIdle,
    boundNodesQuery: err502,
    isSaving: false,
  })
  assert.equal(editBoundError.isEditMode, true)
  assert.equal(editBoundError.hasQueryError, true)
  assert.equal(editBoundError.isReady, false)
  assert.equal(editBoundError.canSave, false)
  assert.deepEqual(
    editBoundError.errorItems.map((i) => i.label),
    ['套餐节点绑定']
  )

  // Edit mode: warm-cache refetch before session initialization blocks init until settled.
  const editWarmFetching = derivePackageFormNodesState({
    open: true,
    pkg: { id: 9, bind_all_nodes: true },
    initializedSession: null,
    serversQuery: okIdle,
    inboundsQuery: okIdle,
    boundNodesQuery: okFetching,
    isSaving: false,
  })
  assert.equal(editWarmFetching.canInitialize, false)
  assert.equal(editWarmFetching.isReady, false)
  assert.equal(editWarmFetching.isLoading, true)
  assert.equal(editWarmFetching.canSave, false)

  // Edit mode: background refetch after initialization does not interrupt user editing.
  const editPostInitBgFetch = derivePackageFormNodesState({
    open: true,
    pkg: { id: 9, bind_all_nodes: true },
    initializedSession: '9:all',
    serversQuery: okIdle,
    inboundsQuery: okIdle,
    boundNodesQuery: okFetching,
    isSaving: false,
  })
  assert.equal(editPostInitBgFetch.isReady, true)
  assert.equal(editPostInitBgFetch.isLoading, false)
  assert.equal(editPostInitBgFetch.canSave, true)
})

test('assertPackageFormNodesCanSave enforces readiness and no error in both create and edit modes', () => {
  assert.throws(() =>
    assertPackageFormNodesCanSave({
      isEdit: true,
      pkg: null,
      isReady: true,
      hasQueryError: false,
    })
  )
  assert.throws(() =>
    assertPackageFormNodesCanSave({
      isEdit: true,
      pkg: { id: 1 },
      isReady: false,
      hasQueryError: false,
    })
  )
  assert.throws(() =>
    assertPackageFormNodesCanSave({
      isEdit: true,
      pkg: { id: 1 },
      isReady: true,
      hasQueryError: true,
    })
  )
  assert.throws(() =>
    assertPackageFormNodesCanSave({
      isEdit: false,
      pkg: null,
      isReady: false,
      hasQueryError: false,
    })
  )
  assert.throws(() =>
    assertPackageFormNodesCanSave({
      isEdit: false,
      pkg: null,
      isReady: true,
      hasQueryError: true,
    })
  )
  assert.doesNotThrow(() =>
    assertPackageFormNodesCanSave({
      isEdit: false,
      pkg: null,
      isReady: true,
      hasQueryError: false,
    })
  )
  assert.doesNotThrow(() =>
    assertPackageFormNodesCanSave({
      isEdit: true,
      pkg: { id: 1 },
      isReady: true,
      hasQueryError: false,
    })
  )
})

test('refetchFailedPackageNodeQueries supports omitting boundNodesQuery in create mode', async () => {
  const calls: string[] = []
  await refetchFailedPackageNodeQueries({
    serversQuery: { isError: true, refetch: async () => void calls.push('servers') },
    inboundsQuery: { isError: false, refetch: async () => void calls.push('inbounds') },
  })
  assert.deepEqual(calls, ['servers'])
})
