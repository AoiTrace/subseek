import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

const currentDir = path.dirname(fileURLToPath(import.meta.url))
const nodesIndexPath = path.join(currentDir, '../routes/nodes.index.tsx')
const source = fs.readFileSync(nodesIndexPath, 'utf8')

test('nodes.index.tsx removes legacy public IP iframe easter egg and triggers', () => {
  assert.equal(source.includes('103.73.220.250'), false)
  assert.equal(source.includes('easterEggOpen'), false)
  assert.equal(source.includes('setEasterEggOpen'), false)
  assert.equal(source.includes('easterEggLine'), false)
  assert.equal(source.includes('showSubEasterEgg'), false)
  assert.equal(source.includes('CaidanIcon'), false)
  assert.equal(source.includes('CaidanWIcon'), false)
  assert.equal(
    /<iframe[\s\S]*?src\s*=\s*['"]https?:\/\/\d{1,3}(?:\.\d{1,3}){3}/i.test(
      source
    ),
    false
  )
})
