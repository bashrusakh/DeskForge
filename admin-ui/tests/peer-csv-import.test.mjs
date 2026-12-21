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
  assert.deepEqual(result, { results: [], requestFailed: false })
})

test('valid rows are sent as one bounded import request and results stay per row', async () => {
  const data = preparePeerImport([header, ['123','cpu'], ['', 'cpu'], ['456','cpu']])
  assert.equal(data.skipped.length, 1)
  const calls = []
  const result = await importPeerRows(data.valid, async payload => {
    calls.push(payload)
    return {
      code: 0,
      data: [
        { index: 0, id: '123', result: 'updated' },
        { index: 1, id: '456', result: 'not_found', reason: 'registration_not_found' },
      ],
    }
  })
  assert.equal(calls.length, 1)
  assert.deepEqual(calls[0].rows.map(row => row.id), ['123', '456'])
  assert.equal(result.requestFailed, false)
  assert.deepEqual(result.results.map(row => row.result), ['updated', 'not_found'])
  assert.equal(data.skipped.length + result.results.length, data.total)
})

test('a failed import request reports no row as imported', async () => {
  const data = preparePeerImport([header, ['123','cpu']])
  for (const importer of [
    async () => ({ code: 101 }),
    async () => ({ code: 0 }),
    async () => { throw new Error('transport') },
  ]) {
    const result = await importPeerRows(data.valid, importer)
    assert.equal(result.requestFailed, true)
    assert.deepEqual(result.results, [])
  }
})

test('missing columns are rejected before writes', () => {
  assert.deepEqual(preparePeerImport([['id'],['123']]).missing, header.slice(1,-1))
})
