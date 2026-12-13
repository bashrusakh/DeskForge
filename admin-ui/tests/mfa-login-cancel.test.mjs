import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'

const source = readFileSync(new URL('../src/views/login/login.vue', import.meta.url), 'utf8')

test('cancelling MFA leaves single-provider OIDC login available without restarting it', async () => {
  const calls = []
  const context = {
    console,
    ref: value => ({ value }),
    mfaBusy: { value: false },
    mfaChallenge: { value: '' },
    mfaCode: { value: '' },
    options: [],
    loginOptions: async () => ({ data: { ops: ['oidc'], auto_oidc: true, disable_pwd: true, register: false } }),
    handleOIDCLogin: name => calls.push(name),
    loadCaptcha: () => { throw new Error('unexpected CAPTCHA') },
  }
  const cancel = source.slice(source.indexOf('  const cancelMFA = '), source.indexOf('  const login = async '))
  const load = source.slice(source.indexOf('  const allowRegister = '), source.indexOf('  onMounted(async '))
  assert.match(cancel, /const cancelMFA/)
  assert.match(load, /const loadLoginOptions/)
  vm.createContext(context)
  vm.runInContext(cancel + load + '\n globalThis.api = { cancelMFA, loadLoginOptions, disablePwd };', context)
  await context.api.loadLoginOptions()
  assert.deepEqual(calls, ['oidc'], 'initial login retains automatic OIDC')
  context.mfaChallenge.value = 'challenge'
  context.mfaCode.value = '123456'
  await context.api.cancelMFA()
  assert.equal(context.mfaChallenge.value, '')
  assert.equal(context.mfaCode.value, '')
  assert.equal(context.api.disablePwd.value, true)
  assert.deepEqual(calls, ['oidc'], 'cancel must not restart OIDC')
  assert.equal(context.options.length, 1)
  assert.equal(context.options[0].name, 'oidc')
  assert.match(source, /@click="handleOIDCLogin\(option.name\)"/)
  context.handleOIDCLogin(context.options[0].name)
  assert.deepEqual(calls, ['oidc', 'oidc'], 'manual retry remains available')
})
