import test from 'node:test'
import assert from 'node:assert/strict'
import { historyRangeField, historyRangeParams } from '../src/utils/historyRange.mjs'

test('range converts local instants to UTC without changing paging or other filters', () => {
  const q = { page: 2, user_id: 7, createdRange: [new Date('2026-10-25T01:00:00+02:00'), new Date('2026-10-25T03:00:00+01:00')] }
  assert.deepEqual(historyRangeParams(q), { page: 2, user_id: 7, created_from: '2026-10-24T23:00:00.000Z', created_to: '2026-10-25T02:00:00.000Z' })
  assert.equal(q.createdRange.length, 2)
})

test('reset omits range and invalid or reversed range is rejected', () => {
  assert.deepEqual(historyRangeParams({ page: 1, createdRange: null }), { page: 1 })
  assert.deepEqual(historyRangeParams({ createdRange: [] }), {})
  for (const range of [['bad', 'bad'], [null, new Date()], [new Date(2), new Date(1)], [new Date(1), new Date(1)]]) {
    assert.throws(() => historyRangeParams({ createdRange: range }), /Invalid history range/)
  }
})

test('history range field spans two filter columns without a fixed width', () => {
  const field = historyRangeField(key => key)
  assert.equal(field.key, 'createdRange')
  assert.equal(field.component, 'el-date-picker')
  assert.equal(field.span, 2)
  assert.equal(field.style, undefined)
  assert.equal(field.props.type, 'datetimerange')
})
