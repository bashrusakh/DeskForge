import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { shareExpiry } from '../src/utils/shareExpiry.mjs'
import { applyServerSort, sortableColumn } from '../src/utils/serverSort.mjs'

const source = readFileSync(new URL('../src/utils/shareExpiry.mjs', import.meta.url), 'utf8')

test('share expiry uses the server timestamp and distinguishes unlimited and missing values', () => {
  const row = { expire: 3600, expires_at: 1700000000, created_at: 'not a date' }
  assert.deepEqual(shareExpiry(row, 1700000000000), { kind: 'active' })
  assert.deepEqual(shareExpiry(row, 1700000000001), { kind: 'expired' })
  assert.equal('label' in shareExpiry(row, 1700000000000), false)
  assert.equal(shareExpiry({ expire: 0, expires_at: null }).kind, 'forever')
  assert.equal('label' in shareExpiry({ expire: 0, expires_at: null }), false)
  for (const expires_at of [null, undefined, '1700000000', Infinity, Number.MAX_SAFE_INTEGER]) {
    assert.equal(shareExpiry({ expire: 3600, expires_at }).kind, 'unknown')
  }
})

test('share expiry keeps no dead UTC label formatter', () => {
  assert.doesNotMatch(source, /\blabel\b|toISOString|toUTCString|\bUTC\b/)
})

test('absolute expiry is remote sortable; duration is not', () => {
  const allowed = ['created_at', 'expires_at']
  assert.equal(sortableColumn({ prop: 'expires_at' }, allowed).sortable, 'custom')
  assert.equal(sortableColumn({ prop: 'expire' }, allowed).sortable, undefined)
  const query = { page: 3, sort_by: 'created_at', sort_order: 'desc' }
  assert.equal(applyServerSort(query, { prop: 'expires_at', order: 'ascending' }, allowed, () => { query.page = 1 }), true)
  assert.deepEqual(query, { page: 1, sort_by: 'expires_at', sort_order: 'asc' })
})
