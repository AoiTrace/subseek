import assert from 'node:assert/strict'
import test from 'node:test'
import {
  buildEditablePackageNodeRows,
  buildPackageNodeSavePayload,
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
