import test from 'node:test'
import assert from 'node:assert/strict'
import { shareExpiry } from '../src/utils/shareExpiry.ts'
import { applyServerSort, sortableColumn } from '../src/utils/serverSort.ts'

test('share expiry uses the server timestamp and distinguishes unlimited and missing values', () => {
  const row = { expire: 3600, expires_at: 1700000000, created_at: 'not a date' }
  assert.deepEqual(shareExpiry(row, 1700000000000, { locale: 'en', timeZone: 'UTC' }), {
    kind: 'active', label: '11/14/2023, 22:13:20 (UTC)',
  })
  assert.equal(shareExpiry(row, 1700000000000, { locale: 'zh-CN', timeZone: 'Asia/Tokyo' }).label, '2023/11/15 07:13:20 (GMT+9)')
  assert.equal(shareExpiry(row, 1700000000001, { locale: 'en', timeZone: 'UTC' }).kind, 'expired')
  assert.equal(shareExpiry({ expire: 0, expires_at: null }).kind, 'forever')
  for (const expires_at of [null, undefined, '1700000000', Infinity, Number.MAX_SAFE_INTEGER]) {
    assert.equal(shareExpiry({ expire: 3600, expires_at }).kind, 'unknown')
  }
})

test('absolute expiry is remote sortable; duration is not', () => {
  const allowed = ['created_at', 'expires_at']
  assert.equal(sortableColumn({ prop: 'expires_at' }, allowed).sortable, 'custom')
  assert.equal(sortableColumn({ prop: 'expire' }, allowed).sortable, undefined)
  const query = { page: 3, sort_by: 'created_at', sort_order: 'desc' }
  assert.equal(applyServerSort(query, { prop: 'expires_at', order: 'ascending' }, allowed, () => { query.page = 1 }), true)
  assert.deepEqual(query, { page: 1, sort_by: 'expires_at', sort_order: 'asc' })
})
