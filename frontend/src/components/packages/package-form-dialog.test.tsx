import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, join } from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { QueryClient, QueryObserver } from '@tanstack/react-query'
import { renderToStaticMarkup } from 'react-dom/server'
import { Dialog } from '@/components/ui/dialog'
import {
  assertPackageFormNodesCanSave,
  buildEditablePackageNodeRows,
  buildPackageNodeSavePayload,
  derivePackageFormNodesState,
  refetchFailedPackageNodeQueries,
} from './package-nodes-state.ts'
import type {
  InboundNodeInfo,
  InboundRecord,
  PackageRecord,
  ServerRecord,
} from '@/lib/subseek-types'

// Vite injects import.meta.env at build/dev time; supply an empty test env so tsx can load @/lib/api.
registerHooks({
  load(url, context, nextLoad) {
    const result = nextLoad(url, context)
    if (url.endsWith('/src/lib/api.ts') && typeof result.source === 'string') {
      return {
        ...result,
        source: result.source.replace(
          /import\.meta\.env/g,
          '({ VITE_API_BASE_URL: "", DEV: false, PROD: false })'
        ),
      }
    }
    return result
  },
})

const { PackageFormNodesSection, PackageFormFooter } = await import('./package-form-dialog.tsx')

const currentDir = dirname(fileURLToPath(import.meta.url))

const pkgBindAll = {
  id: 11,
  name: 'VIP-All',
  bind_all_nodes: true,
} as PackageRecord

const pkgExplicit = {
  id: 12,
  name: 'Basic-Explicit',
  bind_all_nodes: false,
} as PackageRecord

const sampleServers = [{ id: 1, name: 'Tokyo-1' }] as ServerRecord[]

const sampleInbounds = [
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
] as InboundRecord[]

const sampleBoundNodes = [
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
] as InboundNodeInfo[]

function createTestQueryClient(staleTime = 0) {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        gcTime: Infinity,
        staleTime,
      },
    },
  })
}

function getSaveButtonTag(html: string): string {
  const matches = html.match(/<button\b[^>]*>(?:(?!<\/button>)[\s\S])*保存<\/button>/g)
  assert.ok(matches && matches.length === 1, `expected exactly 1 save button, got ${matches?.length ?? 0}`)
  return matches[0]
}

function getBindAllSwitchTag(html: string): string {
  const match = html.match(/<button\b[^>]*\bid="pkg-bind-all-nodes"[^>]*>/)
  assert.ok(match, 'expected pkg-bind-all-nodes switch button')
  return match[0]
}

function renderSectionAndFooter(params: {
  name?: string
  bindAllNodes: boolean
  state: ReturnType<typeof derivePackageFormNodesState>
  rows?: ReturnType<typeof buildEditablePackageNodeRows>
  isSaving?: boolean
}) {
  return renderToStaticMarkup(
    <Dialog open={true}>
      <PackageFormNodesSection
        bindAllNodes={params.bindAllNodes}
        nodesState={params.state}
        nodeRows={params.rows ?? []}
        isSaving={Boolean(params.isSaving)}
        onRetry={() => {}}
        onToggleBindAll={() => {}}
        onSelectAll={() => {}}
        onClearAll={() => {}}
        onToggleRow={() => {}}
        onUpdateMultiplier={() => {}}
      />
      <PackageFormFooter
        name={params.name ?? '测试套餐'}
        canSave={params.state.canSave}
        isSaving={Boolean(params.isSaving)}
        onClose={() => {}}
        onSave={() => {}}
      />
    </Dialog>
  )
}

test('probe P6: edit mode listPackageNodes 502 error shows role=alert banner with retry, blocks save, and retry restores bind_all disabled override', async () => {
  const qc = createTestQueryClient()
  let attempt = 0
  const serversObs = new QueryObserver(qc, {
    queryKey: ['servers'],
    queryFn: async () => sampleServers,
    staleTime: 0,
    refetchOnMount: 'always',
  })
  const inboundsObs = new QueryObserver(qc, {
    queryKey: ['xray-inbounds', 'all'],
    queryFn: async () => sampleInbounds,
    staleTime: 0,
    refetchOnMount: 'always',
  })
  const boundObs = new QueryObserver(qc, {
    queryKey: ['package-nodes', pkgBindAll.id],
    queryFn: async () => {
      attempt += 1
      if (attempt === 1) {
        throw new Error('Request failed with status code 502')
      }
      return sampleBoundNodes
    },
    staleTime: 0,
    refetchOnMount: 'always',
  })
  const unsubs = [
    serversObs.subscribe(() => {}),
    inboundsObs.subscribe(() => {}),
    boundObs.subscribe(() => {}),
  ]
  try {
    await new Promise((resolve) => setTimeout(resolve, 20))

    const errorState = derivePackageFormNodesState({
      open: true,
      pkg: pkgBindAll,
      initializedSession: null,
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })

    assert.equal(errorState.hasQueryError, true)
    assert.equal(errorState.isReady, false)
    assert.equal(errorState.canSave, false)
    assert.equal(errorState.errorItems[0]?.label, '套餐节点绑定')
    assert.match(errorState.errorItems[0]?.message ?? '', /502/)

    let setPackageNodesCalled = false
    assert.throws(() => {
      assertPackageFormNodesCanSave({
        isEdit: true,
        pkg: pkgBindAll,
        isReady: errorState.isReady,
        hasQueryError: errorState.hasQueryError,
      })
      setPackageNodesCalled = true
    })
    assert.equal(setPackageNodesCalled, false)

    const errorHtml = renderSectionAndFooter({
      bindAllNodes: true,
      state: errorState,
      rows: [],
    })
    assert.match(errorHtml, /role="alert"/)
    assert.match(errorHtml, /套餐节点绑定/)
    assert.match(errorHtml, /502/)
    assert.match(errorHtml, /重试加载/)
    assert.doesNotMatch(errorHtml, /暂无受管 Xray 入站节点/)
    assert.match(getSaveButtonTag(errorHtml), /\bdisabled=""/)
    assert.match(getBindAllSwitchTag(errorHtml), /\bdisabled=""/)

    await refetchFailedPackageNodeQueries({
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
    })

    const readyState = derivePackageFormNodesState({
      open: true,
      pkg: pkgBindAll,
      initializedSession: '11:all',
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })
    assert.equal(readyState.hasQueryError, false)
    assert.equal(readyState.isReady, true)
    assert.equal(readyState.canSave, true)

    const rows = buildEditablePackageNodeRows(
      true,
      serversObs.getCurrentResult().data ?? [],
      inboundsObs.getCurrentResult().data ?? [],
      boundObs.getCurrentResult().data ?? []
    )
    const disabledRow = rows.find((r) => r.inbound_id === 20)
    assert.equal(disabledRow?.selected, false)
    assert.equal(disabledRow?.enabled, false)
    assert.equal(disabledRow?.custom_name, 'Disabled SS Override')
    assert.equal(disabledRow?.multiplier_override, '3')
    assert.equal(disabledRow?.speed_override_mbps, '50')

    assert.deepEqual(buildPackageNodeSavePayload(true, rows, false), [
      {
        inbound_id: 20,
        custom_name: 'Disabled SS Override',
        sort_order: 1,
        multiplier_override: 3,
        speed_override_mbps: 50,
        enabled: false,
      },
    ])

    const readyHtml = renderSectionAndFooter({
      bindAllNodes: true,
      state: readyState,
      rows,
    })
    assert.doesNotMatch(readyHtml, /role="alert"/)
    assert.doesNotMatch(readyHtml, /重试加载/)
    assert.match(readyHtml, /1 项已禁用/)
    assert.doesNotMatch(getSaveButtonTag(readyHtml), /\bdisabled=/)
    assert.doesNotMatch(getBindAllSwitchTag(readyHtml), /\bdisabled=/)
  } finally {
    unsubs.forEach((fn) => fn())
    qc.clear()
  }
})

test('probe P6: edit mode warm cache reopen (global staleTime 10s, isSuccess + isFetching) waits for fresh fetch before initializing rows', async () => {
  const qc = createTestQueryClient(10_000)
  let boundFetchCount = 0
  let resolveFresh!: (value: InboundNodeInfo[]) => void
  const freshBound = [
    {
      setting_id: 303,
      inbound_id: 20,
      server_name: 'Tokyo-1',
      custom_name: 'Fresh Bound SS',
      sort_order: 1,
      multiplier_override: 2,
      speed_override_mbps: 80,
      setting_enabled: true,
    },
  ] as InboundNodeInfo[]

  qc.setQueryData(['servers'], sampleServers)
  qc.setQueryData(['xray-inbounds', 'all'], sampleInbounds)
  qc.setQueryData(['package-nodes', pkgExplicit.id], [] as InboundNodeInfo[])

  const serversObs = new QueryObserver(qc, {
    queryKey: ['servers'],
    queryFn: async () => sampleServers,
    staleTime: 0,
    refetchOnMount: 'always',
  })
  const inboundsObs = new QueryObserver(qc, {
    queryKey: ['xray-inbounds', 'all'],
    queryFn: async () => sampleInbounds,
    staleTime: 0,
    refetchOnMount: 'always',
  })
  const boundObs = new QueryObserver(qc, {
    queryKey: ['package-nodes', pkgExplicit.id],
    queryFn: () => {
      boundFetchCount += 1
      if (boundFetchCount === 1) {
        return new Promise<InboundNodeInfo[]>((resolve) => {
          resolveFresh = resolve
        })
      }
      return Promise.resolve(freshBound)
    },
    staleTime: 0,
    refetchOnMount: 'always',
  })
  const unsubs = [
    serversObs.subscribe(() => {}),
    inboundsObs.subscribe(() => {}),
    boundObs.subscribe(() => {}),
  ]
  try {
    await new Promise((resolve) => setTimeout(resolve, 10))
    assert.equal(boundFetchCount, 1)
    assert.equal(boundObs.getCurrentResult().isSuccess, true)
    assert.equal(boundObs.getCurrentResult().isFetching, true)

    const staleState = derivePackageFormNodesState({
      open: true,
      pkg: pkgExplicit,
      initializedSession: null,
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })
    assert.equal(staleState.canInitialize, false)
    assert.equal(staleState.isReady, false)
    assert.equal(staleState.isLoading, true)
    assert.equal(staleState.canSave, false)
    assert.throws(() =>
      assertPackageFormNodesCanSave({
        isEdit: true,
        pkg: pkgExplicit,
        isReady: staleState.isReady,
        hasQueryError: staleState.hasQueryError,
      })
    )

    const loadingHtml = renderSectionAndFooter({
      bindAllNodes: false,
      state: staleState,
      rows: [],
    })
    assert.match(loadingHtml, /正在加载/)
    assert.doesNotMatch(loadingHtml, /暂无受管 Xray 入站节点/)
    assert.match(getSaveButtonTag(loadingHtml), /\bdisabled=""/)

    resolveFresh(freshBound)
    await new Promise((resolve) => setTimeout(resolve, 20))

    const initReady = derivePackageFormNodesState({
      open: true,
      pkg: pkgExplicit,
      initializedSession: null,
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })
    assert.equal(initReady.canInitialize, true)

    const rows = buildEditablePackageNodeRows(
      false,
      serversObs.getCurrentResult().data ?? [],
      inboundsObs.getCurrentResult().data ?? [],
      boundObs.getCurrentResult().data ?? []
    )
    const readyState = derivePackageFormNodesState({
      open: true,
      pkg: pkgExplicit,
      initializedSession: '12:explicit',
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })
    assert.equal(readyState.isReady, true)
    assert.equal(readyState.canSave, true)

    const freshHtml = renderSectionAndFooter({
      bindAllNodes: false,
      state: readyState,
      rows,
    })
    assert.match(freshHtml, /限速 80Mbps/)
    assert.match(freshHtml, /value="2"/)
    assert.doesNotMatch(getSaveButtonTag(freshHtml), /\bdisabled=/)
  } finally {
    unsubs.forEach((fn) => fn())
    qc.clear()
  }
})

test('create mode uses servers + inbounds only, shows retry banner on 500 error, and enables save once loaded', async () => {
  const qc = createTestQueryClient()
  let inboundsAttempt = 0
  let boundFetchCalls = 0
  const serversObs = new QueryObserver(qc, {
    queryKey: ['servers'],
    queryFn: async () => sampleServers,
    staleTime: 0,
    refetchOnMount: 'always',
  })
  const inboundsObs = new QueryObserver(qc, {
    queryKey: ['xray-inbounds', 'all'],
    queryFn: async () => {
      inboundsAttempt += 1
      if (inboundsAttempt === 1) {
        throw new Error('Request failed with status code 500')
      }
      return sampleInbounds
    },
    staleTime: 0,
    refetchOnMount: 'always',
  })
  const boundObs = new QueryObserver(qc, {
    queryKey: ['package-nodes', undefined],
    queryFn: async () => {
      boundFetchCalls += 1
      return [] as InboundNodeInfo[]
    },
    enabled: false,
  })
  const unsubs = [
    serversObs.subscribe(() => {}),
    inboundsObs.subscribe(() => {}),
    boundObs.subscribe(() => {}),
  ]
  try {
    await new Promise((resolve) => setTimeout(resolve, 20))

    const errState = derivePackageFormNodesState({
      open: true,
      pkg: null,
      initializedSession: null,
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })
    assert.equal(errState.hasQueryError, true)
    assert.equal(errState.isReady, false)
    assert.equal(errState.canSave, false)
    assert.equal(boundFetchCalls, 0)
    assert.throws(() =>
      assertPackageFormNodesCanSave({
        isEdit: false,
        pkg: null,
        isReady: errState.isReady,
        hasQueryError: errState.hasQueryError,
      })
    )

    const errHtml = renderSectionAndFooter({
      bindAllNodes: false,
      state: errState,
      rows: [],
    })
    assert.match(errHtml, /role="alert"/)
    assert.match(errHtml, /入站节点列表/)
    assert.match(errHtml, /500/)
    assert.match(errHtml, /重试加载/)
    assert.match(getSaveButtonTag(errHtml), /\bdisabled=""/)

    await refetchFailedPackageNodeQueries({
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
    })
    assert.equal(boundFetchCalls, 0)

    const rows = buildEditablePackageNodeRows(
      false,
      serversObs.getCurrentResult().data ?? [],
      inboundsObs.getCurrentResult().data ?? [],
      []
    )
    const readyState = derivePackageFormNodesState({
      open: true,
      pkg: null,
      initializedSession: 'new',
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })
    assert.equal(readyState.hasQueryError, false)
    assert.equal(readyState.isReady, true)
    assert.equal(readyState.canSave, true)

    const readyHtml = renderSectionAndFooter({
      bindAllNodes: false,
      state: readyState,
      rows,
    })
    assert.doesNotMatch(readyHtml, /role="alert"/)
    assert.match(readyHtml, /vless-10/)
    assert.match(readyHtml, /ss-20/)
    assert.doesNotMatch(getSaveButtonTag(readyHtml), /\bdisabled=/)
  } finally {
    unsubs.forEach((fn) => fn())
    qc.clear()
  }
})

test('package-form-dialog container removes legacy isFetched/nodesInitRef logic and forces fresh queries + invalidates package-nodes', () => {
  const src = readFileSync(join(currentDir, 'package-form-dialog.tsx'), 'utf8')
  assert.doesNotMatch(src, /serversFetched|inboundsFetched|boundNodesFetched/)
  assert.doesNotMatch(src, /isFetched|rlRulesFetched/)
  assert.doesNotMatch(src, /nodesInitRef/)
  assert.match(src, /derivePackageFormNodesState/)
  assert.match(src, /assertPackageFormNodesCanSave/)
  assert.match(src, /refetchFailedPackageNodeQueries/)
  assert.match(src, /staleTime:\s*0/)
  assert.match(src, /refetchOnMount:\s*'always'/)
  assert.match(src, /invalidateQueries\(\{\s*queryKey:\s*\['package-nodes',\s*saved\.id\]\s*\}\)/)
  assert.match(src, /invalidateQueries\(\{\s*queryKey:\s*\['ratelimit-rules',\s*'package',\s*saved\.id\]\s*\}\)/)
})

test('package-form-dialog rate-limit query uses staleTime 0, refetchOnMount always, and initializes rlInitRef only when isSuccess && !isFetching (with error guard)', () => {
  const src = readFileSync(join(currentDir, 'package-form-dialog.tsx'), 'utf8')
  assert.doesNotMatch(src, /isFetched\s*:\s*rlRulesFetched/)
  assert.match(
    src,
    /queryKey:\s*\['ratelimit-rules',\s*'package',\s*pkg\?\.id\][\s\S]{0,180}?staleTime:\s*0[\s\S]{0,80}?refetchOnMount:\s*'always'/
  )
  assert.match(src, /rlRulesQuery\.isSuccess\s*&&\s*!rlRulesQuery\.isFetching/)
  assert.match(src, /rlRulesQuery\.isError/)
  assert.match(src, /await\s+qc\.invalidateQueries\(\{\s*queryKey:\s*\['ratelimit-rules',\s*'package',\s*saved\.id\]\s*\}\)/)
})

function extractBraceBlock(src: string, marker: string): string {
  const markerIdx = src.indexOf(marker)
  assert.notEqual(markerIdx, -1, `expected marker not found: ${marker}`)
  const openIdx = src.indexOf('{', markerIdx + marker.length)
  assert.notEqual(openIdx, -1, `expected opening brace after: ${marker}`)
  let depth = 0
  for (let i = openIdx; i < src.length; i += 1) {
    if (src[i] === '{') depth += 1
    else if (src[i] === '}') {
      depth -= 1
      if (depth === 0) return src.slice(openIdx, i + 1)
    }
  }
  assert.fail(`unclosed brace block after: ${marker}`)
}

test('package-form-dialog disables query retries on serversQuery, inboundsQuery, boundNodesQuery, and rlRulesQuery', () => {
  const src = readFileSync(join(currentDir, 'package-form-dialog.tsx'), 'utf8')
  for (const name of ['serversQuery', 'inboundsQuery', 'boundNodesQuery', 'rlRulesQuery']) {
    const queryBlock = extractBraceBlock(src, `const ${name} = useQuery(`)
    assert.match(queryBlock, /\bretry:\s*false\b/, `${name} must set retry: false`)
    assert.match(queryBlock, /\bstaleTime:\s*0\b/, `${name} must set staleTime: 0`)
    assert.match(
      queryBlock,
      /\brefetchOnMount:\s*'always'/,
      `${name} must set refetchOnMount: 'always'`
    )
  }
})
