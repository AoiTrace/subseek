import assert from 'node:assert/strict'
import test from 'node:test'
import { formatHopChainIdentity } from './hop-chain-identity.ts'

test('formatHopChainIdentity displays username and package instance id', () => {
  const pkg1 = formatHopChainIdentity({ username: 'alice', user_package_id: 1 })
  assert.deepEqual(pkg1, { username: 'alice', packageLabel: '套餐 #1' })

  const pkg2 = formatHopChainIdentity({ username: 'alice', user_package_id: 2 })
  assert.deepEqual(pkg2, { username: 'alice', packageLabel: '套餐 #2' })

  assert.equal(pkg1.username.includes('(—)'), false)
  assert.equal(pkg1.packageLabel.includes('(—)'), false)
})

test('formatHopChainIdentity falls back cleanly for unbound package or empty username', () => {
  assert.deepEqual(formatHopChainIdentity({ username: 'bob', user_package_id: 0 }), {
    username: 'bob',
    packageLabel: '直连/未绑定',
  })

  assert.deepEqual(formatHopChainIdentity({ username: 'bob' }), {
    username: 'bob',
    packageLabel: '直连/未绑定',
  })

  assert.deepEqual(formatHopChainIdentity({ username: '', user_package_id: undefined }), {
    username: '—',
    packageLabel: '直连/未绑定',
  })
})
