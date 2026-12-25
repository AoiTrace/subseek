import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, join } from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { AxiosError } from 'axios'
import { QueryCache, QueryClient, QueryObserver } from '@tanstack/react-query'
import { renderToStaticMarkup } from 'react-dom/server'
import { Dialog } from '@/components/ui/dialog'
import {
  assertPackageNodesCanSave,
  buildEditablePackageNodeRows,
  buildPackageNodeSavePayload,
  derivePackageNodesDialogState,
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

const { PackageNodesDialogBody } = await import('./package-nodes-dialog.tsx')
const currentDir = dirname(fileURLToPath(import.meta.url))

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

const pkgA = {
  id: 1,
  name: 'VIP-All',
  bind_all_nodes: true,
} as PackageRecord

const pkgB = {
  id: 2,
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

function createTestQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        gcTime: Infinity,
      },
    },
  })
}

function getSaveButtonTag(html: string): string {
  const matches = html.match(/<button\b[^>]*>(?:(?!<\/button>)[\s\S])*保存绑定<\/button>/g)
  assert.ok(matches && matches.length === 1, `expected exactly 1 save button, got ${matches?.length ?? 0}`)
  return matches[0]
}

function renderBody(params: {
  pkg: PackageRecord | null
  state: ReturnType<typeof derivePackageNodesDialogState>
  rows?: ReturnType<typeof buildEditablePackageNodeRows>
  isSaving?: boolean
}) {
  return renderToStaticMarkup(
    <Dialog open={true}>
      <PackageNodesDialogBody
        pkg={params.pkg}
        isBindAll={Boolean(params.pkg?.bind_all_nodes)}
        state={params.state}
        rows={params.rows ?? []}
        isSaving={Boolean(params.isSaving)}
        onRetry={() => {}}
        onClose={() => {}}
        onSave={() => {}}
        onToggleRow={() => {}}
        onMoveRow={() => {}}
        onUpdateRow={() => {}}
      />
    </Dialog>
  )
}

test('pending slow queries keep save button disabled, show loading message, and block setPackageNodes', async () => {
  const qc = createTestQueryClient()
  const serversObs = new QueryObserver(qc, {
    queryKey: ['servers'],
    queryFn: () => new Promise<ServerRecord[]>(() => {}),
  })
  const inboundsObs = new QueryObserver(qc, {
    queryKey: ['xray-inbounds', 'all'],
    queryFn: async () => sampleInbounds,
  })
  const boundObs = new QueryObserver(qc, {
    queryKey: ['package-nodes', pkgA.id],
    queryFn: async () => sampleBoundNodes,
  })
  const unsubs = [
    serversObs.subscribe(() => {}),
    inboundsObs.subscribe(() => {}),
    boundObs.subscribe(() => {}),
  ]
  try {
    await new Promise((resolve) => setTimeout(resolve, 10))
    const state = derivePackageNodesDialogState({
      open: true,
      pkg: pkgA,
      initializedSession: null,
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })

    assert.equal(state.isDialogReady, false)
    assert.equal(state.isLoading, true)
    assert.equal(state.hasQueryError, false)
    assert.equal(state.canSave, false)

    let saveCalled = false
    assert.throws(() => {
      assertPackageNodesCanSave({
        pkg: pkgA,
        isDialogReady: state.isDialogReady,
        hasQueryError: state.hasQueryError,
      })
      saveCalled = true
    })
    assert.equal(saveCalled, false)

    const html = renderBody({ pkg: pkgA, state, rows: [] })
    assert.match(html, /正在加载套餐节点绑定配置/)
    assert.doesNotMatch(html, /暂无可绑定的 Xray 入站节点/)
    assert.match(getSaveButtonTag(html), /\bdisabled=""/)
  } finally {
    unsubs.forEach((fn) => fn())
    qc.clear()
  }
})

test('listPackageNodes 500 error shows error banner with retry button, disables save, and retry restores bind_all disabled override', async () => {
  const qc = createTestQueryClient()
  let attempt = 0
  const serversObs = new QueryObserver(qc, {
    queryKey: ['servers'],
    queryFn: async () => sampleServers,
  })
  const inboundsObs = new QueryObserver(qc, {
    queryKey: ['xray-inbounds', 'all'],
    queryFn: async () => sampleInbounds,
  })
  const boundObs = new QueryObserver(qc, {
    queryKey: ['package-nodes', pkgA.id],
    queryFn: async () => {
      attempt += 1
      if (attempt === 1) {
        throw new Error('Request failed with status code 500')
      }
      return sampleBoundNodes
    },
  })
  const unsubs = [
    serversObs.subscribe(() => {}),
    inboundsObs.subscribe(() => {}),
    boundObs.subscribe(() => {}),
  ]
  try {
    await new Promise((resolve) => setTimeout(resolve, 20))

    const errorState = derivePackageNodesDialogState({
      open: true,
      pkg: pkgA,
      initializedSession: null,
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })

    assert.equal(errorState.hasQueryError, true)
    assert.equal(errorState.isDialogReady, false)
    assert.equal(errorState.canSave, false)
    assert.equal(errorState.errorItems.length, 1)
    assert.match(errorState.errorItems[0].message, /500/)

    let saveCalled = false
    assert.throws(() => {
      assertPackageNodesCanSave({
        pkg: pkgA,
        isDialogReady: errorState.isDialogReady,
        hasQueryError: errorState.hasQueryError,
      })
      saveCalled = true
    })
    assert.equal(saveCalled, false)

    const errorHtml = renderBody({ pkg: pkgA, state: errorState, rows: [] })
    assert.match(errorHtml, /套餐节点绑定/)
    assert.match(errorHtml, /500/)
    assert.match(errorHtml, /重试加载/)
    assert.doesNotMatch(errorHtml, /暂无可绑定的 Xray 入站节点/)
    assert.match(getSaveButtonTag(errorHtml), /\bdisabled=""/)

    // Retry only failed queries; once resolved, dialog becomes ready and keeps disabled override intact.
    await refetchFailedPackageNodeQueries({
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
    })

    const readyState = derivePackageNodesDialogState({
      open: true,
      pkg: pkgA,
      initializedSession: '1:all',
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })
    assert.equal(readyState.hasQueryError, false)
    assert.equal(readyState.isDialogReady, true)
    assert.equal(readyState.canSave, true)

    const rows = buildEditablePackageNodeRows(
      true,
      serversObs.getCurrentResult().data ?? [],
      inboundsObs.getCurrentResult().data ?? [],
      boundObs.getCurrentResult().data ?? []
    )
    const readyHtml = renderBody({ pkg: pkgA, state: readyState, rows })
    assert.match(readyHtml, /已禁用/)
    assert.match(readyHtml, /Disabled SS Override/)
    assert.match(readyHtml, /value="3"/)
    assert.match(readyHtml, /value="50"/)
    assert.doesNotMatch(getSaveButtonTag(readyHtml), /\bdisabled=/)
    assert.doesNotMatch(readyHtml, /重试加载/)

    assert.doesNotThrow(() => {
      assertPackageNodesCanSave({
        pkg: pkgA,
        isDialogReady: readyState.isDialogReady,
        hasQueryError: readyState.hasQueryError,
      })
    })
    const payload = buildPackageNodeSavePayload(true, rows, false)
    assert.deepEqual(payload, [
      {
        inbound_id: 20,
        custom_name: 'Disabled SS Override',
        sort_order: 1,
        multiplier_override: 3,
        speed_override_mbps: 50,
        enabled: false,
      },
    ])
  } finally {
    unsubs.forEach((fn) => fn())
    qc.clear()
  }
})

test('reopening same package with warm stale cache (isSuccess + isFetching) stays loading/read-only until fresh fetch finishes and then renders updated override', async () => {
  // Match production QueryClient's non-zero default staleTime to ensure per-query overrides force revalidation.
  const qc = new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        gcTime: Infinity,
        staleTime: 10_000,
      },
    },
  })

  let boundFetchCount = 0
  let resolveSecondFetch!: (value: InboundNodeInfo[]) => void
  const updatedBoundNodes = [
    {
      setting_id: 202,
      inbound_id: 20,
      server_name: 'Tokyo-1',
      custom_name: 'Disabled SS Override',
      sort_order: 1,
      multiplier_override: 2.5,
      speed_override_mbps: 50,
      setting_enabled: false,
    },
  ] as InboundNodeInfo[]

  // Seed warm cache from the previous open where all nodes were enabled (no disabled overrides).
  qc.setQueryData(['servers'], sampleServers)
  qc.setQueryData(['xray-inbounds', 'all'], sampleInbounds)
  qc.setQueryData(['package-nodes', pkgA.id], [] as InboundNodeInfo[])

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
    queryKey: ['package-nodes', pkgA.id],
    queryFn: () => {
      boundFetchCount += 1
      if (boundFetchCount === 1) {
        return new Promise<InboundNodeInfo[]>((resolve) => {
          resolveSecondFetch = resolve
        })
      }
      return Promise.resolve(updatedBoundNodes)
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

    const boundResultWhileFetching = boundObs.getCurrentResult()
    assert.equal(boundResultWhileFetching.isSuccess, true)
    assert.equal(boundResultWhileFetching.isFetching, true)

    const staleState = derivePackageNodesDialogState({
      open: true,
      pkg: pkgA,
      initializedSession: null,
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundResultWhileFetching,
      isSaving: false,
    })

    assert.equal(staleState.isFetching, true)
    assert.equal(staleState.canInitialize, false)
    assert.equal(staleState.isDialogReady, false)
    assert.equal(staleState.isLoading, true)
    assert.equal(staleState.canSave, false)
    assert.throws(() =>
      assertPackageNodesCanSave({
        pkg: pkgA,
        isDialogReady: staleState.isDialogReady,
        hasQueryError: staleState.hasQueryError,
      })
    )

    const staleHtml = renderBody({ pkg: pkgA, state: staleState, rows: [] })
    assert.match(staleHtml, /正在加载套餐节点绑定配置/)
    assert.match(getSaveButtonTag(staleHtml), /\bdisabled=""/)

    // Now the background refetch completes with the latest server override (disabled + multiplier 2.5).
    resolveSecondFetch(updatedBoundNodes)
    await new Promise((resolve) => setTimeout(resolve, 20))

    const boundResultFresh = boundObs.getCurrentResult()
    assert.equal(boundResultFresh.isSuccess, true)
    assert.equal(boundResultFresh.isFetching, false)

    const initReadyState = derivePackageNodesDialogState({
      open: true,
      pkg: pkgA,
      initializedSession: null,
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundResultFresh,
      isSaving: false,
    })
    assert.equal(initReadyState.canInitialize, true)
    assert.equal(initReadyState.isFetching, false)

    const rows = buildEditablePackageNodeRows(
      true,
      serversObs.getCurrentResult().data ?? [],
      inboundsObs.getCurrentResult().data ?? [],
      boundResultFresh.data ?? []
    )
    const readyState = derivePackageNodesDialogState({
      open: true,
      pkg: pkgA,
      initializedSession: '1:all',
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundResultFresh,
      isSaving: false,
    })
    assert.equal(readyState.isDialogReady, true)
    assert.equal(readyState.canSave, true)

    const freshHtml = renderBody({ pkg: pkgA, state: readyState, rows })
    assert.match(freshHtml, /已禁用/)
    assert.match(freshHtml, /Disabled SS Override/)
    assert.match(freshHtml, /value="2\.5"/)
    assert.match(freshHtml, /value="50"/)
    assert.doesNotMatch(getSaveButtonTag(freshHtml), /\bdisabled=/)

    assert.deepEqual(buildPackageNodeSavePayload(true, rows, false), [
      {
        inbound_id: 20,
        custom_name: 'Disabled SS Override',
        sort_order: 1,
        multiplier_override: 2.5,
        speed_override_mbps: 50,
        enabled: false,
      },
    ])
  } finally {
    unsubs.forEach((fn) => fn())
    qc.clear()
  }
})

test('switching package invalidates prior initializedSession immediately and renders stale rows read-only', () => {
  const readyForB = derivePackageNodesDialogState({
    open: true,
    pkg: pkgB,
    initializedSession: '1:all',
    serversQuery: { isPending: false, isSuccess: true, isError: false, error: null },
    inboundsQuery: { isPending: false, isSuccess: true, isError: false, error: null },
    boundNodesQuery: { isPending: false, isSuccess: true, isError: false, error: null },
    isSaving: false,
  })
  assert.equal(readyForB.isDialogReady, false)
  assert.equal(readyForB.canSave, false)

  const staleRows = buildEditablePackageNodeRows(true, sampleServers, sampleInbounds, sampleBoundNodes)
  const html = renderBody({ pkg: pkgB, state: readyForB, rows: staleRows })
  assert.match(getSaveButtonTag(html), /\bdisabled=""/)
  assert.match(html, /正在加载套餐节点绑定配置/)
  assert.doesNotMatch(html, /Disabled SS Override/)
})

test('main.tsx QueryCache.onError does not navigate away on HTTP 500 while preserving toast and 401 session redirect', () => {
  const mainSrc = readFileSync(join(currentDir, '../../main.tsx'), 'utf8')
  const queryCacheBlock = extractBraceBlock(mainSrc, 'queryCache: new QueryCache(')
  const status500Block = extractBraceBlock(queryCacheBlock, 'if (error.response?.status === 500)')
  const status401Block = extractBraceBlock(queryCacheBlock, 'if (error.response?.status === 401)')

  assert.match(status500Block, /toast\.error\(/)
  assert.doesNotMatch(status500Block, /router\.navigate/)

  assert.match(status401Block, /toast\.error\(/)
  assert.match(status401Block, /useAuthStore\.getState\(\)\.auth\.reset\(\)/)
  assert.match(status401Block, /router\.navigate\(\{\s*to:\s*'\/'\s*\}\)/)
})

test('package-nodes-dialog disables query retries on serversQuery, inboundsQuery, and boundNodesQuery', () => {
  const src = readFileSync(join(currentDir, 'package-nodes-dialog.tsx'), 'utf8')
  for (const name of ['serversQuery', 'inboundsQuery', 'boundNodesQuery']) {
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

test('HTTP 500 AxiosError with real QueryClient and QueryCache surfaces role=alert immediately without navigating away and retry restores bind_all disabled override', async () => {
  const mainSrc = readFileSync(join(currentDir, '../../main.tsx'), 'utf8')
  const status500Block = extractBraceBlock(
    extractBraceBlock(mainSrc, 'queryCache: new QueryCache('),
    'if (error.response?.status === 500)'
  )
  const shouldNavigateOn500 = /router\.navigate/.test(status500Block)
  const navigations: string[] = []
  const toasts: string[] = []

  // Mirror production retry (up to 4 retries / 15s backoff) and QueryCache.onError contract from main.tsx.
  const qc = new QueryClient({
    defaultOptions: {
      queries: {
        retry: (failureCount, error) => {
          if (failureCount > 3) return false
          return !(error instanceof AxiosError && [401, 403].includes(error.response?.status ?? 0))
        },
        staleTime: 10_000,
        gcTime: Infinity,
      },
    },
    queryCache: new QueryCache({
      onError: (error) => {
        if (error instanceof AxiosError && error.response?.status === 500) {
          toasts.push('Internal Server Error!')
          if (shouldNavigateOn500) navigations.push('/')
        }
      },
    }),
  })

  let boundAttempt = 0
  const serversObs = new QueryObserver(qc, {
    queryKey: ['servers'],
    queryFn: async () => sampleServers,
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })
  const inboundsObs = new QueryObserver(qc, {
    queryKey: ['xray-inbounds', 'all'],
    queryFn: async () => sampleInbounds,
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })
  const boundObs = new QueryObserver(qc, {
    queryKey: ['package-nodes', pkgA.id],
    queryFn: async () => {
      boundAttempt += 1
      if (boundAttempt === 1) {
        throw new AxiosError(
          'Request failed with status code 500',
          'ERR_BAD_RESPONSE',
          undefined,
          undefined,
          {
            status: 500,
            statusText: 'Internal Server Error',
            headers: {},
            config: {} as never,
            data: { error: 'internal server error' },
          }
        )
      }
      return sampleBoundNodes
    },
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })
  const unsubs = [
    serversObs.subscribe(() => {}),
    inboundsObs.subscribe(() => {}),
    boundObs.subscribe(() => {}),
  ]
  try {
    await new Promise((resolve) => setTimeout(resolve, 25))

    assert.equal(boundAttempt, 1)
    assert.deepEqual(toasts, ['Internal Server Error!'])
    assert.deepEqual(navigations, [])

    const errorState = derivePackageNodesDialogState({
      open: true,
      pkg: pkgA,
      initializedSession: null,
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })
    assert.equal(errorState.hasQueryError, true)
    assert.equal(errorState.isDialogReady, false)
    assert.equal(errorState.canSave, false)

    const errorHtml = renderBody({ pkg: pkgA, state: errorState, rows: [] })
    assert.match(errorHtml, /role="alert"/)
    assert.match(errorHtml, /internal server error/)
    assert.match(errorHtml, /重试加载/)
    assert.match(getSaveButtonTag(errorHtml), /\bdisabled=""/)

    await refetchFailedPackageNodeQueries({
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
    })

    assert.equal(boundAttempt, 2)
    assert.deepEqual(navigations, [])

    const readyState = derivePackageNodesDialogState({
      open: true,
      pkg: pkgA,
      initializedSession: '1:all',
      serversQuery: serversObs.getCurrentResult(),
      inboundsQuery: inboundsObs.getCurrentResult(),
      boundNodesQuery: boundObs.getCurrentResult(),
      isSaving: false,
    })
    assert.equal(readyState.hasQueryError, false)
    assert.equal(readyState.isDialogReady, true)
    assert.equal(readyState.canSave, true)

    const rows = buildEditablePackageNodeRows(
      true,
      serversObs.getCurrentResult().data ?? [],
      inboundsObs.getCurrentResult().data ?? [],
      boundObs.getCurrentResult().data ?? []
    )
    const readyHtml = renderBody({ pkg: pkgA, state: readyState, rows })
    assert.match(readyHtml, /已禁用/)
    assert.match(readyHtml, /Disabled SS Override/)
    assert.match(readyHtml, /value="3"/)
    assert.match(readyHtml, /value="50"/)
    assert.doesNotMatch(getSaveButtonTag(readyHtml), /\bdisabled=/)
    assert.doesNotMatch(readyHtml, /role="alert"/)
  } finally {
    unsubs.forEach((fn) => fn())
    qc.clear()
  }
})
