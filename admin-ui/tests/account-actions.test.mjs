import test from 'node:test'
import assert from 'node:assert/strict'
import { requestStatusChange, isValidAccountPassword, canManageAccount, buildCreateAccountPayload } from '../src/views/user/composables/accountActions.mjs'

test('status changes are submitted without mutating the confirmed row; duplicate requests are rejected', async () => {
  const row = { id: 7, status: 1, username: 'operator' }
  const pending = new Set()
  let resolve
  const first = requestStatusChange(row, 2, pending, payload => {
    assert.deepEqual(payload, { id: row.id, status: 2 })
    return new Promise(r => { resolve = r })
  })
  assert.equal(row.status, 1)
  assert.equal(pending.has(7), true)
  assert.equal(await requestStatusChange(row, 2, pending, () => assert.fail('duplicate')), false)
  resolve({ code: 0 })
  assert.equal(await first, true)
  assert.equal(row.status, 1) // the switch commits its model only on true
  assert.equal(pending.size, 0)
})

test('rejected and non-success responses keep the old status and release the lock', async () => {
  const row = { id: 7, status: 1 }
  const pending = new Set()
  for (const update of [async () => { throw new Error('denied') }, async () => ({ code: 101 })]) {
    assert.equal(await requestStatusChange(row, 2, pending, update), false)
    assert.equal(row.status, 1)
    assert.equal(pending.size, 0)
  }
  assert.equal(await requestStatusChange(row, 1, pending, () => assert.fail('no-op')), false)
})

test('password reset validates API length and bcrypt byte limit', () => {
  for (const value of ['abcd', 'a'.repeat(32), '😀'.repeat(18)]) assert.equal(isValidAccountPassword(value), true)
  for (const value of [undefined, '', 'abc', 'a'.repeat(33), '😀'.repeat(19)]) assert.equal(isValidAccountPassword(value), false)
})

test('account management rejects self, missing identity and invalid IDs', () => {
  assert.equal(canManageAccount({ id: 7 }, 7), false)
  assert.equal(canManageAccount({ id: 7 }, 8), true)
  assert.equal(canManageAccount({ id: 7 }, 0), false)
  assert.equal(canManageAccount({ id: 7 }, undefined), false)
  assert.equal(canManageAccount({ id: 0 }, 7), false)
  assert.equal(canManageAccount({ username: 'operator' }, 7), false)
})

test('account creation sends one valid password and omits UI-only fields', () => {
  const account = { username: 'operator', group_id: 1, status: 1, role: 'self-service' }
  const form = { ...account, password: 'some-password', confirmPassword: 'some-password', withoutLocalPassword: false }
  assert.deepEqual(buildCreateAccountPayload(form), { ...account, password: 'some-password' })
  assert.equal(buildCreateAccountPayload({ ...form, confirmPassword: 'different' }), null)
  assert.equal(buildCreateAccountPayload({ ...form, password: '', confirmPassword: '' }), null)
  assert.deepEqual(buildCreateAccountPayload({ ...form, withoutLocalPassword: true }), account)
})
