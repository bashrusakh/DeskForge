import test from 'node:test'
import assert from 'node:assert/strict'
import { describeBulkRow, runBulkRemove } from '../src/composables/bulkRemoveResults.mjs'

test('partial deletion identifies exact unconfirmed rows including nonzero responses', async () => {
  const rows = [{ id: 1, name: 'one' }, { id: 2, name: 'two' }, { id: 3, name: 'three' }, { id: 4 }]
  const results = await runBulkRemove(rows, async ({ id }) => {
    if (id === 2) throw new Error('network')
    return id === 1 ? { code: 0 } : id === 3 ? { code: 101 } : undefined
  }, row => ({ id: row.id }))
  assert.deepEqual(results.succeeded, [rows[0]])
  assert.deepEqual(results.failed, rows.slice(1))
  assert.equal(describeBulkRow(rows[1]), 'two (#2)')
  assert.equal(describeBulkRow({ row_id: 8, username: 'operator' }), 'operator (#8)')
})

test('all rejected and payload failures are not counted as success', async () => {
  const rows = [{ id: 1 }, { id: 2 }]
  const result = await runBulkRemove(rows, async () => ({ code: 101 }), row => {
    if (row.id === 1) throw new Error('payload')
    return row
  })
  assert.deepEqual(result.succeeded, [])
  assert.deepEqual(result.failed, rows)
})
