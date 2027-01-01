import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import assert from 'node:assert/strict'
import vm from 'node:vm'
import { mfaPolicySubject, mfaWarningApplies } from '../src/utils/mfaPolicy.ts'

const source = readFileSync(new URL('../src/components/AdminMfaWarning.vue', import.meta.url), 'utf8')
const script = new Bun.Transpiler({ loader: 'ts' })
  .transformSync(source.match(/<script setup[^>]*>([\s\S]*?)<\/script>/)[1])
  .replace(/^import .*$/gm, '')

const adminUser = { id: 1, role: 'admin', organizations_enabled: false, org_role: '' }
const orgAdminUser = { id: 1, role: 'self-service', organizations_enabled: true, org_role: 'org_admin' }

const setup = (identity, response) => {
  const user = typeof identity === 'string'
    ? { id: 1, role: identity, organizations_enabled: false, org_role: '' }
    : { id: 1, ...identity }
  const calls = []
  let callback, cleanup = () => {}
  const ctx = {
    computed: getter => ({ get value() { return getter() } }),
    ref: value => ({ value }),
    useUserStore: () => user,
    mfaPolicySubject,
    userMfaStatus: async options => { calls.push(options); return response() },
    watch: (_, fn) => { callback = fn },
  }
  const state = vm.runInNewContext(script + '\n;({ subject, subjectId, policyOffKey, status, loadError, showWarning })', ctx)
  const refresh = () => {
    cleanup()
    return callback([state.subject.value, state.subjectId.value, 0], [], fn => { cleanup = fn })
  }
  return { ...state, user, calls, refresh }
}

test('mandatory-MFA warning subjects follow the server policy roles', () => {
  assert.equal(mfaPolicySubject(adminUser), 'admin')
  assert.equal(mfaPolicySubject({ ...adminUser, organizations_enabled: true }), 'admin')
  assert.equal(mfaPolicySubject(orgAdminUser), 'org_admin')
  for (const user of [
    { role: 'operator', organizations_enabled: true, org_role: 'org_admin' },
    { role: 'auditor', organizations_enabled: true, org_role: 'org_admin' },
    { role: 'self-service', organizations_enabled: true, org_role: 'org_member' },
    { role: 'self-service', organizations_enabled: true, org_role: 'org_operator' },
    { role: 'self-service', organizations_enabled: true, org_role: 'org_auditor' },
    { role: 'self-service', organizations_enabled: false, org_role: 'org_admin' },
    { role: 'self-service', organizations_enabled: 'true', org_role: 'org_admin' },
    { role: 'unknown', organizations_enabled: true, org_role: 'org_admin' },
    { role: '' },
    {},
    null,
    undefined,
  ]) {
    assert.equal(mfaPolicySubject(user), null, JSON.stringify(user))
    assert.equal(mfaWarningApplies(user), false, JSON.stringify(user))
  }
  assert.equal(mfaWarningApplies(adminUser), true)
  assert.equal(mfaWarningApplies(orgAdminUser), true)
})

test('admin and organization admin warnings distinguish policy, enrollment and encryption key', async () => {
  for (const [identity, subject] of [[adminUser, 'admin'], [orgAdminUser, 'org_admin']]) {
    for (const [required, enabled, configured, expected] of [
      [false, false, true, true], [false, true, true, true],
      [true, true, true, false], [true, true, false, true],
    ]) {
      const s = setup(identity, () => ({ data: { required, enabled, configured } }))
      await s.refresh()
      assert.equal(s.subject.value, subject)
      assert.equal(s.showWarning.value, expected)
      assert.equal(s.loadError.value, false)
      assert.equal(s.calls.length, 1)
      assert.equal(s.calls[0].skipAuthRedirect, true)
      assert.equal(s.calls[0].skipErrorMessage, true)
    }
  }
  assert.match(source, /v-if="status\??\.required === false"/)
  assert.match(source, /v-if="status\??\.enabled === false"/)
  assert.match(source, /v-if="status\??\.configured === false"/)
  assert.match(source, /name: 'MyInfo'/)
})

test('policy-off wording follows the warning subject', async () => {
  const admin = setup(adminUser, () => ({ data: { required: false, enabled: true, configured: true } }))
  const orgAdmin = setup(orgAdminUser, () => ({ data: { required: false, enabled: true, configured: true } }))
  await admin.refresh()
  await orgAdmin.refresh()
  assert.equal(admin.policyOffKey.value, 'MFAAdminPolicyOff')
  assert.equal(orgAdmin.policyOffKey.value, 'MFAOrgAdminPolicyOff')
  assert.match(source, /v-if="status\??\.required === false">\{\{ T\(policyOffKey\) \}\}<\/p>/)
})

test('non-subject roles never fetch or display the warning', async () => {
  for (const identity of [
    { role: 'operator', organizations_enabled: true },
    { role: 'auditor', organizations_enabled: true },
    { role: 'self-service', organizations_enabled: true, org_role: 'org_member' },
    { role: 'self-service', organizations_enabled: true, org_role: 'org_operator' },
    { role: 'self-service', organizations_enabled: true, org_role: 'org_auditor' },
    { role: 'self-service', organizations_enabled: false, org_role: 'org_admin' },
    { role: 'unknown' },
  ]) {
    const s = setup(identity, () => assert.fail('unexpected request'))
    await s.refresh()
    assert.equal(s.calls.length, 0, JSON.stringify(identity))
    assert.equal(s.showWarning.value, false, JSON.stringify(identity))
    assert.equal(s.loadError.value, false, JSON.stringify(identity))
  }
})

test('unknown or failed status is not reported as disabled and can be retried', async () => {
  let response = { data: { required: false } }
  const s = setup('admin', () => response)
  await s.refresh()
  assert.equal(s.showWarning.value, false)
  assert.equal(s.loadError.value, true)
  response = { data: { required: false, enabled: true, configured: true } }
  await s.refresh()
  assert.equal(s.loadError.value, false)
  assert.equal(s.showWarning.value, true)
})

test('a stale response cannot reveal status after a role or feature change', async () => {
  let resolve
  const s = setup('admin', () => new Promise(done => { resolve = done }))
  const pending = s.refresh()
  s.user.role = 'operator'
  await s.refresh()
  resolve({ data: { required: false, enabled: false, configured: false } })
  await pending
  assert.equal(s.status.value, null)
  assert.equal(s.showWarning.value, false)

  let resolveOrg
  const org = setup(orgAdminUser, () => new Promise(done => { resolveOrg = done }))
  const pendingOrg = org.refresh()
  org.user.organizations_enabled = false
  await org.refresh()
  resolveOrg({ data: { required: false, enabled: false, configured: false } })
  await pendingOrg
  assert.equal(org.status.value, null)
  assert.equal(org.showWarning.value, false)
})

test('warning strings exist in all supported catalogs', () => {
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(readFileSync(new URL('../src/utils/i18n/' + lang + '.json', import.meta.url), 'utf8'))
    for (const key of [
      'MFASecurityWarning', 'MFAAdminPolicyOff', 'MFAOrgAdminPolicyOff', 'MFAAdminRequired', 'MFAOrgAdminRequired',
      'MFAEnrollmentRequired', 'MFAOrgAdminEnrollmentUnavailable', 'MFAAccountNotEnabled',
      'MFAStatusUnavailable', 'MFAKeyRequired', 'AccountInfo', 'Refresh',
    ]) {
      assert.ok(catalog[key]?.One?.trim(), lang + ': ' + key)
    }
  }
})

test('revoked-session status check is informational and retryable', async () => {
  let revoked = true
  const s = setup('admin', () => {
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
