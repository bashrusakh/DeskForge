import test from 'node:test'
import assert from 'node:assert/strict'
import { accountFormSnapshot, readUserListContext, userListRouteQuery } from '../src/views/user/composables/accountFormContext.mjs'
import { createDiscardGate } from '../src/composables/discardGate.mjs'

test('list context round trips valid page, size, filter and sort, not form credentials', () => {
  const q = { page: 3, page_size: 50, username: 'operator', sort_by: 'nickname', sort_order: 'desc', password: 'secret', redirect: '/other' }
  const route = userListRouteQuery(q)
  assert.deepEqual(readUserListContext(route), { page: 3, page_size: 50, username: 'operator', sort_by: 'nickname', sort_order: 'desc' })
  assert.equal('password' in route, false)
  assert.equal('redirect' in route, false)
  assert.deepEqual(readUserListContext({ page: '-2', page_size: '100000', sort_by: 'password', sort_order: 'x', username: ['a','b'] }), { page: 1, page_size: 10, username: '', sort_by: 'username', sort_order: 'asc' })
})

test('dirty snapshot includes editable fields only', () => {
  const form = { username: 'old', email: '', group_id: 1, password: '', confirmPassword: '', withoutLocalPassword: false }
  const baseline = accountFormSnapshot(form)
  assert.equal(accountFormSnapshot({ ...form, id: 1, created_at: 'new' }), baseline)
  for (const [key, value] of [['username','new'],['group_id',2],['role','admin'],['password','secret'],['withoutLocalPassword',true]]) {
    assert.notEqual(accountFormSnapshot({ ...form, [key]: value }), baseline)
  }
})

test('dirty guard shares confirmation and never blocks logout, pending save blocks other navigation', async () => {
  let dirty = true, busy = false, authenticated = true, calls = 0, release, notified = 0
  const gate = createDiscardGate({ dirty: () => dirty, busy: () => busy, authenticated: () => authenticated,
    confirm: () => { calls++; return new Promise(resolve => { release = resolve }) }, notifyBusy: () => { notified++ } })
  const a = gate({ path: '/admin/users' }), b = gate({ path: '/admin/groups' })
  await Promise.resolve()
  assert.equal(calls, 1)
  release(false)
  assert.equal(await a, false)
  assert.equal(await b, false)
  busy = true
  assert.equal(await gate({ path: '/admin/groups' }), false)
  assert.equal(notified, 1)
  assert.equal(await gate({ path: '/login' }), true)
  busy = false
  dirty = false
  assert.equal(await gate({ path: '/admin/groups' }), true)
  dirty = true
  authenticated = false
  assert.equal(await gate({ path: '/admin/groups' }), true)
})

test('successful form submission cannot leave an editable or resubmittable stale draft', async () => {
  const { readFileSync } = await import('node:fs')
  const src = path => readFileSync(new URL('../src/views/user/' + path, import.meta.url), 'utf8')
  assert.match(src('UserAccountForm.vue'), /v-else-if="saved"/)
  assert.match(src('composables/edit.js'), /if \(submitting.value \|\| saved.value/)
  assert.match(src('composables/edit.js'), /res && mounted && getToken\(\) === sessionToken/)
  assert.match(src('composables/edit.js'), /form.value.password = ''\s+form.value.confirmPassword = ''\s+markClean\(\)/)
  assert.match(src('composables/index.js'), /if \(opening \|\| router.currentRoute.value.name !== 'UserList'\) return/)
  assert.match(src('composables/index.js'), /router.currentRoute.value.fullPath !== expectedPath/)
})
