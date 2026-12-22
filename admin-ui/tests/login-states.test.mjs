import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'

const source = readFileSync(new URL('../src/views/login/login.vue', import.meta.url), 'utf8')
// The view is TypeScript; strip types before evaluating its slices as plain JS.
const ts = code => new Bun.Transpiler({ loader: 'ts' }).transformSync(code)
function setup() {
  const ref = value => ({ value })
  const ctx = {
    ref, options: [], form: { captcha: '', captcha_id: '', username: 'admin', password: 'secret' },
    captchaCode: ref(null), captchaRequired: ref(false), captchaState: ref('idle'),
    loginBusy: ref(false), mfaChallenge: ref(''), captchaGeneration: 0,
    loginOptions: async () => ({ code: 0, data: { ops: [], disable_pwd: false, register: false, need_captcha: false, auto_oidc: false } }),
    captcha: async () => ({ code: 0, data: { captcha: { id: 'new-id', b64: 'data:image/png;base64,abc' } } }),
    userStore: { login: async () => ({ token: 'token' }) },
    acceptLogin: () => {}, handleOIDCLogin: () => {},
  }
  vm.createContext(ctx)
  const login = source.slice(source.indexOf('  const login = async '), source.indexOf('  const handleOIDCLogin = async '))
  const options = source.slice(source.indexOf('  const allowRegister = '), source.indexOf('  onMounted(async '))
  vm.runInContext(ts(login + options + '\n globalThis.api = { login, loadCaptcha, retryCaptcha, loadLoginOptions, loginOptionsState, disablePwd };'), ctx)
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
