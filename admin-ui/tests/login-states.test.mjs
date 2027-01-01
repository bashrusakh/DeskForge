import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import { isOrganizationDisabledLoginError, loginFailureMessage, loginPolicyMessageKey } from '../src/views/login/loginErrors.ts'

const source = readFileSync(new URL('../src/views/login/login.vue', import.meta.url), 'utf8')
// The view is TypeScript; strip types before evaluating its slices as plain JS.
const ts = code => new Bun.Transpiler({ loader: 'ts' }).transformSync(code)
const loginError = (message = 'organization is disabled', code = 101) => ({
  code,
  message,
  response: { status: 200, data: { code, message, data: null } },
})

function setup() {
  const ref = value => ({ value })
  const toasts = []
  const ElMessage = options => { toasts.push(options) }
  ElMessage.success = () => {}
  const ctx = {
    ref, options: [], form: { captcha: '', captcha_id: '', username: 'admin', password: 'secret' },
    captchaCode: ref(null), captchaRequired: ref(false), captchaState: ref('idle'),
    loginBusy: ref(false), mfaChallenge: ref(''), captchaGeneration: 0,
    organizationDisabled: ref(false),
    ElMessage, isOrganizationDisabledLoginError, loginFailureMessage, loginPolicyMessageKey,
    T: value => 'T:' + value,
    toasts,
    loginOptions: async () => ({ code: 0, data: { ops: [], disable_pwd: false, register: false, need_captcha: false, auto_oidc: false } }),
    captcha: async () => ({ code: 0, data: { captcha: { id: 'new-id', b64: 'data:image/png;base64,abc' } } }),
    userStore: { login: async () => ({ token: 'token' }) },
    acceptLogin: () => {}, handleOIDCLogin: () => {},
  }
  vm.createContext(ctx)
  const notifications = source.slice(
    source.indexOf('  const organizationDisabled = '),
    source.indexOf('  const acceptLogin = '),
  )
  const login = source.slice(source.indexOf('  const login = async '), source.indexOf('  const handleOIDCLogin = async '))
  const options = source.slice(source.indexOf('  const allowRegister = '), source.indexOf('  onMounted(async '))
  vm.runInContext(ts(notifications + login + options + '\n globalThis.api = { login, loadCaptcha, retryCaptcha, loadLoginOptions, loginOptionsState, disablePwd, allowRegister, organizationDisabled, clearOrganizationDisabled };'), ctx)
  return ctx
}

test('password login survives pending or failed login options; only confirmed SSO-only hides it', async () => {
  const c = setup()
  let calls = 0
  c.userStore.login = async () => { calls++ }
  c.loginOptions = async () => { throw Error('offline') }
  await c.api.loadLoginOptions()
  assert.equal(c.api.loginOptionsState.value, 'error')
  assert.equal(c.api.disablePwd.value, false)
  await c.api.login()
  assert.equal(calls, 1)

  let finish
  c.loginOptions = () => new Promise(resolve => { finish = resolve })
  const pending = c.api.loadLoginOptions(false)
  assert.equal(c.api.loginOptionsState.value, 'loading')
  await c.api.login()
  assert.equal(calls, 2)
  finish({ code: 0, data: { ops: ['oidc'], disable_pwd: true, register: false, need_captcha: false, auto_oidc: false } })
  await pending
  assert.equal(c.api.loginOptionsState.value, 'ready')
  assert.equal(c.api.disablePwd.value, true)
  await c.api.login()
  assert.equal(calls, 2)

  c.loginOptions = async () => ({ code: 0, data: { ops: [], disable_pwd: false, register: false, need_captcha: false, auto_oidc: false } })
  await c.api.loadLoginOptions(false)
  assert.equal(c.api.loginOptionsState.value, 'ready')
  assert.equal(c.api.disablePwd.value, false)
  await c.api.login()
  assert.equal(calls, 3)
})

test('CAPTCHA failure clears stale challenge and blocks password submission until retry succeeds', async () => {
  const c = setup()
  c.loginOptions = async () => ({ code: 0, data: { ops: [], disable_pwd: false, register: false, need_captcha: true, auto_oidc: false } })
  c.captcha = async () => { throw Error('offline') }
  c.form.captcha = 'old'
  c.form.captcha_id = 'stale'
  await c.api.loadLoginOptions()
  assert.equal(c.captchaRequired.value, true)
  assert.equal(c.captchaState.value, 'error')
  assert.equal(c.form.captcha_id, '')
  assert.equal(c.form.captcha, '')
  let calls = 0
  c.userStore.login = async () => { calls++; return { token: 'token' } }
  await c.api.login()
  assert.equal(calls, 0)
  c.captcha = async () => ({ code: 0, data: { captcha: { id: 'new', b64: 'image' } } })
  await c.api.retryCaptcha()
  assert.equal(c.captchaState.value, 'ready')
  assert.equal(c.form.captcha_id, 'new')
  c.form.captcha = '1234'
  await c.api.login()
  assert.equal(calls, 1)
})

test('concurrent password submits issue one request and release pending state', async () => {
  const c = setup()
  await c.api.loadLoginOptions()
  let calls = 0, finish
  c.userStore.login = () => { calls++; return new Promise(resolve => { finish = resolve }) }
  const first = c.api.login()
  await c.api.login()
  assert.equal(calls, 1)
  assert.equal(c.loginBusy.value, true)
  finish({ token: 'token' })
  await first
  assert.equal(c.loginBusy.value, false)
})

test('login options drive register visibility without client-side policy guesses', async () => {
  const c = setup()
  const options = register => ({ code: 0, data: { ops: [], disable_pwd: false, register, need_captcha: false, auto_oidc: false } })
  c.loginOptions = async () => options(false)
  await c.api.loadLoginOptions()
  assert.equal(c.api.allowRegister.value, false)
  c.loginOptions = async () => options(true)
  await c.api.loadLoginOptions()
  assert.equal(c.api.allowRegister.value, true)
  assert.match(source, /<el-button v-if="allowRegister"[^>]*@click="register"/)
  assert.match(source, /const register = \(\) => \{[\s\S]*?!allowRegister\.value\) return/)
})

test('disabled-organization login mapping requires exact envelope text and code 101', () => {
  assert.equal(isOrganizationDisabledLoginError(loginError()), true)
  assert.equal(isOrganizationDisabledLoginError({ code: 101, message: 'organization is disabled' }), true)
  assert.equal(isOrganizationDisabledLoginError({
    response: { status: 200, data: { code: 101, message: 'organization is disabled' } },
  }), true)
  for (const error of [
    loginError(' organization is disabled'),
    loginError('organization is disabled.'),
    loginError('Organization is disabled'),
    loginError('UsernameOrPasswordError'),
    loginError('UserDisabled'),
    loginError('organization is disabled', 110),
    loginError('organization is disabled', 402),
    null,
    undefined,
    'organization is disabled',
    {},
  ]) {
    assert.equal(isOrganizationDisabledLoginError(error), false, JSON.stringify(error))
  }
  assert.equal(loginFailureMessage(loginError('UsernameOrPasswordError')), 'UsernameOrPasswordError')
  assert.equal(loginFailureMessage({ code: 101, message: 'UserDisabled' }), 'UserDisabled')
  assert.equal(loginFailureMessage({ isAdminApiError: true, code: 'ERR_NETWORK', message: 'Network Error' }), 'Network Error')
  assert.equal(loginFailureMessage({ isAdminApiError: true, code: 'ERR_NETWORK', message: '' }), 'error')
  assert.equal(loginFailureMessage(new Error('Missing access token')), '')
  assert.equal(loginFailureMessage({ isAdminApiError: true }), 'error')
})

test('exact disabled-organization login rejection shows the inline alert without toast or CAPTCHA refresh', async () => {
  const c = setup()
  await c.api.loadLoginOptions()
  let loginCalls = 0
  c.userStore.login = async () => { loginCalls++; throw loginError() }
  let captchaCalls = 0
  c.captcha = async () => { captchaCalls++; throw new Error('unexpected CAPTCHA request') }
  await c.api.login()
  assert.equal(loginCalls, 1)
  assert.equal(c.api.organizationDisabled.value, true)
  assert.equal(c.captchaRequired.value, false)
  assert.equal(captchaCalls, 0)
  assert.deepEqual(c.toasts, [])
  c.api.clearOrganizationDisabled()
  assert.equal(c.api.organizationDisabled.value, false)
})

test('disabled-organization rejection refreshes CAPTCHA when CAPTCHA is required', async () => {
  const c = setup()
  c.captchaRequired.value = true
  c.captchaState.value = 'ready'
  c.form.captcha = '1234'
  c.form.captcha_id = 'old-captcha'
  let captchaCalls = 0
  c.captcha = async () => {
    captchaCalls += 1
    return { code: 0, data: { captcha: { id: 'new-captcha', b64: 'image' } } }
  }
  c.userStore.login = async () => { throw loginError() }
  await c.api.login()
  assert.equal(c.api.organizationDisabled.value, true)
  assert.equal(captchaCalls, 1)
  assert.equal(c.form.captcha_id, 'new-captcha')
  assert.equal(c.form.captcha, '')
  assert.equal(c.captchaState.value, 'ready')
  assert.deepEqual(c.toasts, [])
})

test('MFA enrollment login rejections map only the exact bounded texts', () => {
  const requiredMessage = 'administrator must enroll two-factor authentication in the web admin panel'
  const unavailableMessage = 'administrator two-factor enrollment requires SECRET_ENCRYPTION_KEY'
  const required = loginError(requiredMessage)
  assert.equal(loginPolicyMessageKey(required), 'MFAEnrollmentRequired')
  assert.equal(loginPolicyMessageKey({ code: 101, message: requiredMessage }), 'MFAEnrollmentRequired')
  assert.equal(loginPolicyMessageKey({
    response: { status: 200, data: { code: 101, message: requiredMessage } },
  }), 'MFAEnrollmentRequired')
  assert.equal(loginPolicyMessageKey(loginError(unavailableMessage)), 'MFAOrgAdminEnrollmentUnavailable')
  for (const error of [
    loginError(requiredMessage, 110),
    loginError(requiredMessage, 403),
    loginError(' ' + requiredMessage),
    loginError('Administrator must enroll two-factor authentication in the web admin panel'),
    loginError(unavailableMessage, 110),
    loginError('organization is disabled'),
    loginError('UsernameOrPasswordError'),
    null,
    undefined,
    requiredMessage,
    {},
  ]) {
    assert.equal(loginPolicyMessageKey(error), null, JSON.stringify(error))
  }
  assert.equal(isOrganizationDisabledLoginError(required), false)
})

test('MFA enrollment rejections surface localized feedback without suppressing CAPTCHA or alerts', async () => {
  const c = setup()
  await c.api.loadLoginOptions()
  let captchaCalls = 0
  c.captcha = async () => {
    captchaCalls++
    return { code: 0, data: { captcha: { id: 'new-enroll', b64: 'image' } } }
  }
  c.userStore.login = async () => {
    throw loginError('administrator must enroll two-factor authentication in the web admin panel')
  }
  await c.api.login()
  assert.equal(c.api.organizationDisabled.value, false)
  assert.equal(c.toasts.length, 1)
  assert.equal(c.toasts[0].message, 'T:MFAEnrollmentRequired')
  assert.equal(c.toasts[0].type, 'error')
  assert.equal(c.toasts[0].duration, 5000)
  assert.equal(c.captchaRequired.value, false)

  c.captchaRequired.value = true
  c.captchaState.value = 'ready'
  c.form.captcha = '1234'
  c.form.captcha_id = 'old'
  c.toasts.length = 0
  await c.api.login()
  assert.equal(captchaCalls, 1)
  assert.equal(c.form.captcha_id, 'new-enroll')
  assert.equal(c.toasts.length, 1)
  assert.equal(c.toasts[0].message, 'T:MFAEnrollmentRequired')

  c.captchaRequired.value = false
  c.toasts.length = 0
  c.userStore.login = async () => {
    throw loginError('administrator two-factor enrollment requires SECRET_ENCRYPTION_KEY')
  }
  await c.api.login()
  assert.equal(c.toasts.length, 1)
  assert.equal(c.toasts[0].message, 'T:MFAOrgAdminEnrollmentUnavailable')
  assert.equal(c.api.organizationDisabled.value, false)
})

test('other login failures keep server feedback and never show the disabled-organization alert', async () => {
  const c = setup()
  await c.api.loadLoginOptions()
  c.userStore.login = async () => { throw loginError() }
  await c.api.login()
  assert.equal(c.api.organizationDisabled.value, true)
  for (const message of [
    'UsernameOrPasswordError', 'UserDisabled', 'Organization is disabled', 'organization is disabled ',
    'Неверный логин или пароль',
  ]) {
    c.toasts.length = 0
    c.userStore.login = async () => { throw loginError(message) }
    await c.api.login()
    assert.equal(c.api.organizationDisabled.value, false, message)
    assert.equal(c.toasts.length, 1, message)
    const toast = c.toasts[0]
    assert.equal(toast.message, message, message)
    assert.equal(toast.type, 'error', message)
    assert.equal(toast.duration, 5000, message)
  }
  c.toasts.length = 0
  c.userStore.login = async () => { throw new Error('Missing access token') }
  await c.api.login()
  assert.equal(c.api.organizationDisabled.value, false)
  assert.deepEqual(c.toasts, [])
})

test('captcha code 110 still refreshes CAPTCHA and keeps toast feedback without the disabled alert', async () => {
  const c = setup()
  let captchaCalls = 0
  c.captcha = async () => {
    captchaCalls += 1
    return { code: 0, data: { captcha: { id: 'new-captcha', b64: 'image' } } }
  }
  c.userStore.login = async () => {
    throw loginError('UsernameOrPasswordError', 110)
  }
  await c.api.login()
  assert.equal(c.captchaRequired.value, true)
  assert.equal(captchaCalls, 1)
  assert.equal(c.form.captcha_id, 'new-captcha')
  assert.equal(c.captchaState.value, 'ready')
  assert.equal(c.api.organizationDisabled.value, false)
  assert.equal(c.toasts.length, 1)
  assert.equal(c.toasts[0].message, 'UsernameOrPasswordError')
  assert.equal(c.toasts[0].type, 'error')
  assert.equal(c.toasts[0].duration, 5000)
})

test('MFA login remains unchanged by the disabled-organization alert', async () => {
  const c = setup()
  await c.api.loadLoginOptions()
  let accepted = null
  c.acceptLogin = result => { accepted = result }
  c.userStore.login = async () => ({ mfa_required: true, challenge: 'challenge' })
  await c.api.login()
  assert.deepEqual(accepted, { mfa_required: true, challenge: 'challenge' })
  assert.equal(c.api.organizationDisabled.value, false)
  assert.deepEqual(c.toasts, [])
})

test('login page renders a persistent inline alert and clears it on edit or resubmit', () => {
  assert.match(source, /v-if="organizationDisabled"/)
  assert.match(
    source,
    /<el-alert[\s\S]*?v-if="organizationDisabled"[\s\S]*?type="error"[\s\S]*?role="alert"[\s\S]*?:closable="false"[\s\S]*?:title="T\('LoginOrganizationDisabled'\)"/,
  )
  assert.equal((source.match(/@input="clearOrganizationDisabled"/g) || []).length, 3)
  assert.match(source, /clearOrganizationDisabled\(\)[\s\S]*?userStore\.login/)
  const errorBranch = source.slice(source.indexOf('isOrganizationDisabledLoginError(res)'), source.indexOf("const invalidateCaptcha"))
  assert.match(errorBranch, /organizationDisabled\.value = true/)
  assert.match(errorBranch, /if \(captchaRequired\.value\) await loadCaptcha\(\)/)
  assert.match(errorBranch, /loginFailureMessage\(res\)/)
  assert.match(errorBranch, /await loadCaptcha\(\)/)
})
