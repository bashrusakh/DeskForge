import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import { defaultLandingRoute } from '../src/utils/orgContext.ts'

const source = readFileSync(new URL('../src/views/login/login.vue', import.meta.url), 'utf8')
// The view is TypeScript; strip types before evaluating its slices as plain JS.
const ts = code => new Bun.Transpiler({ loader: 'ts' }).transformSync(code)

test('cancelling MFA leaves single-provider OIDC login available without restarting it', async () => {
  const calls = []
  const context = {
    console,
    ref: value => ({ value }),
    mfaBusy: { value: false },
    mfaChallenge: { value: '' },
    mfaCode: { value: '' },
    mfaEnrollment: { value: null },
    mfaRecovery: { value: [] },
    options: [],
    loginOptions: async () => ({ code: 0, data: { ops: ['oidc'], auto_oidc: true, disable_pwd: true, register: false, need_captcha: false } }),
    captchaRequired: { value: false },
    captchaState: { value: 'idle' },
    invalidateCaptcha: () => {},
    handleOIDCLogin: name => calls.push(name),
    loadCaptcha: () => { throw new Error('unexpected CAPTCHA') },
  }
  const cancel = source.slice(source.indexOf('  const cancelMFA = '), source.indexOf('  const login = async '))
  const load = source.slice(source.indexOf('  const allowRegister = '), source.indexOf('  onMounted(async '))
  assert.match(cancel, /const cancelMFA/)
  assert.match(load, /const loadLoginOptions/)
  vm.createContext(context)
  vm.runInContext(ts(cancel + load + '\n globalThis.api = { cancelMFA, loadLoginOptions, disablePwd };'), context)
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

test('blocked OIDC exchange preserves the error and disables only automatic retry', async () => {
  const storeSource = readFileSync(new URL('../src/store/user.ts', import.meta.url), 'utf8')
  const query = storeSource.slice(storeSource.indexOf('    async query (code'), storeSource.indexOf('\n  },\n})'))
  const blocked = { code: 423, message: 'MFA temporarily blocked' }
  const storeContext = { oidcQuery: async () => { throw blocked } }
  vm.createContext(storeContext)
  vm.runInContext(ts('globalThis.store = {' + query + '}'), storeContext)
  await assert.rejects(storeContext.store.query('state'), error => error === blocked)

  const calls = []
  const context = {
    getCode: () => 'state',
    removeCode: () => calls.push('remove'),
    userStore: storeContext.store,
    loginBusy: { value: false },
    acceptLogin: () => assert.fail('blocked login cannot issue credentials'),
    loadLoginOptions: async value => calls.push(value),
    onMounted: callback => { context.mount = callback },
  }
  vm.createContext(context)
  const mount = source.slice(source.indexOf('  onMounted(async '), source.indexOf('  const acknowledgeEnrollment = '))
  vm.runInContext(ts(mount), context)
  await context.mount()
  assert.deepEqual(calls, ['remove', false])
  assert.equal(context.loginBusy.value, false)
  calls.length = 0
  context.getCode = () => ''
  await context.mount()
  assert.deepEqual(calls, [true], 'fresh visit retains auto-OIDC')
})


test('enrollment completion returns recovery codes without persisting an access token', async () => {
  const storeSource = readFileSync(new URL('../src/store/user.ts', import.meta.url), 'utf8')
  const verify = storeSource.slice(storeSource.indexOf('    async verifyMFA ('), storeSource.indexOf('    async info ('))
  const recovery = Array.from({ length: 10 }, (_, i) => 'recovery-' + i)
  const calls = []
  const ctx = {
    verifyMFA: async data => { calls.push(data); return { data: { recovery_codes: recovery } } },
    useAppStore: () => assert.fail('enrollment must not load protected config'),
  }
  vm.createContext(ctx)
  vm.runInContext(ts('globalThis.store = {' + verify + '}'), ctx)
  ctx.store.saveUserData = () => assert.fail('enrollment must not create a session')
  const result = await ctx.store.verifyMFA('enroll:challenge', '123456', 'proof')
  assert.equal(result.recovery_codes, recovery)
  assert.equal(calls[0].proof, 'proof')
  assert.equal(calls[0].challenge, 'enroll:challenge')
  ctx.verifyMFA = async () => ({ data: { token: 'unexpected-token' } })
  await assert.rejects(ctx.store.verifyMFA('enroll:challenge', '123456', 'proof'), /Invalid enrollment response/)
  assert.match(source, /v-if="mfaRecovery.length"/)
  assert.match(source, /mfaEnrollment.value\?\.proof/)
})

test('organization administrators reuse role-neutral enrollment wording and landing', () => {
  assert.match(source, /T\('MFAEnrollmentRequired'\)/)
  assert.doesNotMatch(source, /T\('MFAAdminRequired'\)/)
  assert.match(source, /@click="cancelMFA"/)
  assert.match(source, /T\('MFAManualSecret'\)/)
  assert.match(source, /T\('MFARecovery'\)/)

  const pushed = []
  const context = {
    T: value => value,
    form: { password: 'secret' },
    route: { query: {} },
    userStore: {
      role: 'self-service', org_role: 'org_admin', organizations_enabled: true,
      route_names: ['OrgHome', 'MyInfo'],
    },
    consumeOidcRedirect: () => null,
    readAuthRedirect: () => null,
    defaultLandingRoute,
    ElMessage: { success: () => {} },
    router: { push: target => pushed.push(target) },
    mfaChallenge: { value: '' },
    mfaEnrollment: { value: null },
    mfaCode: { value: '' },
    mfaRecovery: { value: [] },
  }
  const accept = source.slice(source.indexOf('  const acceptLogin = '), source.indexOf('  const completeMFA = '))
  vm.createContext(context)
  vm.runInContext(ts(accept + '\nglobalThis.acceptLogin = acceptLogin;'), context)
  context.acceptLogin({
    mfa_required: true, challenge: 'enroll:challenge',
    enrollment: { proof: 'proof', secret: 'secret', qr: 'qr' },
  })
  assert.equal(context.mfaChallenge.value, 'enroll:challenge')
  assert.equal(context.mfaEnrollment.value.proof, 'proof')
  assert.equal(context.mfaCode.value, '')
  assert.equal(context.form.password, '')
  assert.deepEqual(pushed, [])
  context.acceptLogin({ token: 'org-admin-session' })
  assert.deepEqual(pushed, ['/org'])
})

test('both navigation guards protect pending enrollment and unacknowledged recovery codes', async () => {
  const ctx = {
    mfaBusy: { value: false },
    mfaEnrollment: { value: { proof: 'proof' } },
    mfaRecovery: { value: [] },
    mfaChallenge: { value: 'enroll:challenge' },
    mfaCode: { value: '123456' },
    loadLoginOptions: async () => {},
    onBeforeRouteLeave: guard => { ctx.routeGuard = guard },
  }
  const guardCode = source.slice(source.indexOf('  const acknowledgeEnrollment = '), source.indexOf("  onMounted(() => window.addEventListener('beforeunload'"))
  const flow = source.slice(source.indexOf('  const acceptLogin = '), source.indexOf('  const cancelMFA = '))
  const recovery = Array.from({ length: 10 }, (_, i) => 'recovery-' + i)
  let resolve, reject
  ctx.userStore = { verifyMFA: () => new Promise((ok, fail) => { resolve = ok; reject = fail }) }
  const api = vm.runInNewContext(ts(flow + guardCode + '\nglobalThis.api = { beforeUnload, completeMFA, acknowledgeEnrollment }'), ctx)
  const check = blocked => {
    let prevented = false
    const event = { preventDefault: () => { prevented = true } }
    api.beforeUnload(event)
    assert.equal(prevented, blocked)
    assert.equal(ctx.routeGuard(), !blocked)
  }
  check(false)
  const failed = api.completeMFA()
  check(true)
  reject(new Error('invalid code'))
  await failed
  check(false)
  ctx.mfaCode.value = '123456'
  const pending = api.completeMFA()
  check(true)
  resolve({ recovery_codes: recovery })
  await pending
  check(true)
  await api.acknowledgeEnrollment()
  check(false)

  // Ordinary second-factor verification must not block its own success navigation.
  ctx.mfaBusy.value = true
  check(false)
})
