import test from 'node:test'
import assert from 'node:assert/strict'
import { preparePeerImport, importPeerRows } from '../src/views/peer/peerCsvImport.mjs'

const header = ['id','cpu','hostname','memory','os','username','uuid','version','group_id']
test('zero eligible records are counted as skipped, never imported', async () => {
  const data = preparePeerImport([header, ['', 'cpu'], ['   ', 'other']])
  assert.equal(data.total, 2)
  assert.deepEqual(data.valid, [])
  assert.deepEqual(data.skipped.map(row => row.record), [2,3])
  let called = false
  const result = await importPeerRows(data.valid, async () => { called = true })
  assert.equal(called, false)
  assert.equal(result.succeeded.length, 0)
})

test('mixed CSV accounts for all rows, preserving optional group and ID', async () => {
  const data = preparePeerImport([[String.fromCharCode(0xfeff)+'id', ...header.slice(1)], ['123','cpu'], ['', 'cpu'], ['custom-id','cpu'], ['456','cpu']])
  assert.equal(data.total, 4)
  const result = await importPeerRows(data.valid, async payload => {
    if (payload.id === '456') throw new Error('transport')
    return { code: payload.id === '123' ? 0 : 101 }
  })
  assert.deepEqual(result.succeeded.map(row => row.record), [2])
  assert.deepEqual(result.unconfirmed.map(row => row.record), [4,5])
  assert.equal(data.skipped.length + result.succeeded.length + result.unconfirmed.length, data.total)
  assert.equal(result.succeeded[0].payload.group_id, 0)
})

test('missing columns are rejected before writes', () => {
  assert.deepEqual(preparePeerImport([['id'],['123']]).missing, header.slice(1,-1))
})
