import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import assert from 'node:assert/strict'
import vm from 'node:vm'

const source = readFileSync(new URL('../src/components/AdminMfaWarning.vue', import.meta.url), 'utf8')
const script = new Bun.Transpiler({ loader: 'ts' })
  .transformSync(source.match(/<script setup[^>]*>([\s\S]*?)<\/script>/)[1])
  .replace(/^import .*$/gm, '')

const setup = (roles, response) => {
  const user = { id: 1, route_names: roles }
  const calls = []
  let callback, cleanup = () => {}
  const ctx = {
    computed: getter => ({ get value() { return getter() } }),
    ref: value => ({ value }),
    useUserStore: () => user,
    userMfaStatus: async options => { calls.push(options); return response() },
    watch: (_, fn) => { callback = fn },
  }
  const state = vm.runInNewContext(script + '\n;({ adminId, status, loadError, showWarning })', ctx)
  const refresh = () => {
    cleanup()
    return callback([state.adminId.value], [], fn => { cleanup = fn })
  }
  return { ...state, user, calls, refresh }
}

test('admin warning distinguishes policy, account enrollment and encryption key', async () => {
  for (const [required, enabled, configured, expected] of [
    [false, false, true, true], [false, true, true, true],
    [true, true, true, false], [true, true, false, true],
  ]) {
    const s = setup(['*'], () => ({ data: { required, enabled, configured } }))
    await s.refresh()
    assert.equal(s.showWarning.value, expected)
    assert.equal(s.loadError.value, false)
    assert.equal(s.calls.length, 1)
    assert.equal(s.calls[0].skipAuthRedirect, true)
    assert.equal(s.calls[0].skipErrorMessage, true)
  }
  assert.match(source, /v-if="status\??\.required === false"/)
  assert.match(source, /v-if="status\??\.enabled === false"/)
  assert.match(source, /v-if="status\??\.configured === false"/)
  assert.match(source, /name: 'MyInfo'/)
})

test('ordinary accounts never fetch or display the administrator warning', async () => {
  const s = setup(['MyInfo'], () => assert.fail('unexpected request'))
  await s.refresh()
  assert.equal(s.calls.length, 0)
  assert.equal(s.showWarning.value, false)
  assert.equal(s.loadError.value, false)
})

test('unknown or failed status is not reported as disabled and can be retried', async () => {
  let response = { data: { required: false } }
  const s = setup(['*'], () => response)
  await s.refresh()
  assert.equal(s.showWarning.value, false)
  assert.equal(s.loadError.value, true)
  response = { data: { required: false, enabled: true, configured: true } }
  await s.refresh()
  assert.equal(s.loadError.value, false)
  assert.equal(s.showWarning.value, true)
})

test('a stale response cannot reveal admin status after role change', async () => {
  let resolve
  const s = setup(['*'], () => new Promise(done => { resolve = done }))
  const pending = s.refresh()
  s.user.route_names = ['MyInfo']
  await s.refresh()
  resolve({ data: { required: false, enabled: false, configured: false } })
  await pending
  assert.equal(s.status.value, null)
  assert.equal(s.showWarning.value, false)
})

test('warning strings exist in all supported catalogs', () => {
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(readFileSync(new URL('../src/utils/i18n/' + lang + '.json', import.meta.url), 'utf8'))
    for (const key of ['MFASecurityWarning', 'MFAAdminPolicyOff', 'MFAAccountNotEnabled', 'MFAStatusUnavailable', 'MFAKeyRequired', 'AccountInfo', 'Refresh']) {
      assert.ok(catalog[key]?.One?.trim(), lang + ': ' + key)
    }
  }
})

test('revoked-session status check is informational and retryable', async () => {
  let revoked = true
  const s = setup(['*'], () => {
    if (revoked) throw { code: 403 }
    return { data: { required: true, enabled: true, configured: true } }
  })
  await s.refresh()
  assert.equal(s.calls[0].skipAuthRedirect, true)
  assert.equal(s.loadError.value, true)
  assert.equal(s.showWarning.value, false)
  revoked = false
  await s.refresh()
  assert.equal(s.loadError.value, false)
  assert.equal(s.showWarning.value, false)
})
