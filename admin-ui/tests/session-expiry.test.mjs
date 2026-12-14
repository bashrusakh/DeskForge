import test from 'node:test'
import assert from 'node:assert/strict'
import { sessionExpiry } from '../src/utils/sessionExpiry.mjs'

test('missing or malformed expiry is unknown, never unexpired', () => {
  for (const value of [undefined, null, '', '1700000000', NaN, Infinity, 1.5, Number.MAX_SAFE_INTEGER]) {
    assert.deepEqual(sessionExpiry(value), { kind: 'unknown', date: null })
  }
})

test('zero and negative timestamps are expired, not unlimited', () => {
  for (const value of [0, -1, -1700000000]) {
    assert.deepEqual(sessionExpiry(value, 1700000000000), { kind: 'expired', date: null })
  }
})

test('expiry matches the backend at the whole-second boundary', () => {
  const expiry = 1700000000
  for (const now of [1699999999999, 1700000000000, 1700000000999]) {
    const result = sessionExpiry(expiry, now)
    assert.equal(result.kind, 'current')
    assert.equal(result.date.toISOString(), '2023-11-14T22:13:20.000Z')
  }
  assert.equal(sessionExpiry(expiry, 1700000001000).kind, 'expired')
})
