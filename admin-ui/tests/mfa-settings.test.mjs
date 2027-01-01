// MfaSettings.vue: the account two-factor controls drive the generated client.
// The SFC script runs in a vm with stubbed client functions, so the real
// component logic (request bodies, recovery-code state, failure branches) is
// exercised without a browser.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import vm from 'node:vm'
import { mfaPolicySubject } from '../src/utils/mfaPolicy.ts'

const source = readFileSync(new URL('../src/components/MfaSettings.vue', import.meta.url), 'utf8')
const script = new Bun.Transpiler({ loader: 'ts' })
  .transformSync(source.match(/<script setup[^>]*>([\s\S]*?)<\/script>/)[1])
  .replace(/^import .*$/gm, '')

const EXPORTED = '({ setup, enable, regenerate, disable, status, enrollment, code, recovery, recoveryDialog, enrollDialog, requiredAlertKey })'

function fixture (responses = {}, identity = { id: 1, role: 'admin', organizations_enabled: false, org_role: '' }) {
  const calls = []
  const mounted = []
  const record = name => async (...args) => {
    calls.push({ name, args })
    const respond = responses[name]
    return respond ? respond(...args) : { data: {} }
  }
  const context = {
    ref: value => ({ value }),
    computed: getter => ({ get value() { return getter() } }),
    onMounted: fn => mounted.push(fn),
    onBeforeUnmount: () => {},
    onBeforeRouteLeave: () => {},
    useUserStore: () => identity,
    mfaPolicySubject,
    T: value => value,
    window: {
      addEventListener: () => {},
      removeEventListener: () => {},
      location: { reload: () => calls.push({ name: 'reload', args: [] }) },
    },
    localStorage: { removeItem: () => {} },
    removeToken: () => calls.push({ name: 'removeToken', args: [] }),
    removeCode: () => {},
    userMfaStatus: record('userMfaStatus'),
    userMfaSetup: record('userMfaSetup'),
    userMfaEnable: record('userMfaEnable'),
    userMfaRecovery: record('userMfaRecovery'),
    userMfaDisable: record('userMfaDisable'),
  }
  vm.createContext(context)
  const api = vm.runInContext(script + '\n;' + EXPORTED, context)
  return { api, calls, mounted, identity }
}

const named = (calls, name) => calls.filter(call => call.name === name)

test('the status load reads the admin client envelope', async () => {
  const { api, calls, mounted } = fixture({
    userMfaStatus: async () => ({ code: 0, data: { enabled: true, required: false, configured: true } }),
  })
  for (const run of mounted) await run()
  assert.equal(named(calls, 'userMfaStatus').length, 1)
  assert.equal(api.status.value.enabled, true)
})

test('a failed status load leaves the panel hidden instead of throwing', async () => {
  const { api, mounted } = fixture({ userMfaStatus: async () => { throw new Error('denied') } })
  for (const run of mounted) await run()
  assert.equal(api.status.value, null)
})

test('enrollment keeps the setup payload and opens the dialog', async () => {
  const { api, calls } = fixture({
    userMfaSetup: async () => ({ data: { proof: 'proof-1', qr: 'qr', secret: 'secret' } }),
  })
  await api.setup()
  assert.equal(named(calls, 'userMfaSetup').length, 1)
  assert.equal(api.enrollment.value.proof, 'proof-1')
  assert.equal(api.enrollDialog.value, true)
})

test('enabling sends the proof and code and stores the recovery codes', async () => {
  const { api, calls } = fixture({ userMfaEnable: async () => ({ data: { recovery_codes: ['a', 'b'] } }) })
  api.enrollment.value = { proof: 'proof-1' }
  api.code.value = '123456'
  await api.enable()
  const [enable] = named(calls, 'userMfaEnable')
  assert.equal(enable.args[0].proof, 'proof-1')
  assert.equal(enable.args[0].code, '123456')
  assert.deepEqual([...api.recovery.value], ['a', 'b'])
  assert.equal(api.recoveryDialog.value, true)
  assert.equal(api.enrollment.value, null)
})

test('a rejected enable keeps the recovery list empty and clears the code', async () => {
  const { api } = fixture({ userMfaEnable: async () => { throw new Error('invalid') } })
  api.enrollment.value = { proof: 'proof-1' }
  api.code.value = '123456'
  await api.enable()
  assert.equal(api.code.value, '')
  assert.deepEqual([...api.recovery.value], [])
})

test('regenerating recovery codes opens the recovery dialog', async () => {
  const { api, calls } = fixture({ userMfaRecovery: async () => ({ data: { recovery_codes: ['x'] } }) })
  await api.regenerate()
  assert.equal(named(calls, 'userMfaRecovery').length, 1)
  assert.deepEqual([...api.recovery.value], ['x'])
  assert.equal(api.recoveryDialog.value, true)
})

test('disabling the factor signs the account out', async () => {
  const { api, calls } = fixture()
  await api.disable()
  assert.equal(named(calls, 'userMfaDisable').length, 1)
  assert.equal(named(calls, 'removeToken').length, 1)
  assert.equal(named(calls, 'reload').length, 1)
})

test('required policy message follows the account role', () => {
  const admin = fixture({}, { id: 1, role: 'admin', organizations_enabled: false, org_role: '' })
  const orgAdmin = fixture({}, { id: 2, role: 'self-service', organizations_enabled: true, org_role: 'org_admin' })
  assert.equal(admin.api.requiredAlertKey.value, 'MFAAdminRequired')
  assert.equal(orgAdmin.api.requiredAlertKey.value, 'MFAOrgAdminRequired')
})

test('required policy shows the role alert and hides the disable control', () => {
  const template = source.slice(0, source.indexOf('<script'))
  assert.match(template, /<el-alert v-if="status\.required" :title="T\(requiredAlertKey\)" type="info" :closable="false" \/>/)
  assert.match(template, /<el-button v-if="!status\.required"[^>]*>\{\{ T\('MFADisable'\) \}\}<\/el-button>/)
  assert.match(template, /<el-button v-if="!status\.enabled"[^>]*>\{\{ T\('MFAEnable'\) \}\}<\/el-button>/)
})
