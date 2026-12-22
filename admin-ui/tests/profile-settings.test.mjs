import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'

const source = readFileSync(new URL('../src/views/my/info.vue', import.meta.url), 'utf8')
const script = new Bun.Transpiler({ loader: 'ts' })
  .transformSync(source.match(/<script setup[^>]*>([\s\S]*?)<\/script>/)[1])
  .replace(/^import .*$/gm, '')

const setup = (overrides = {}) => {
  const calls = { saves: [], success: [], errors: [], loads: 0, binds: [], unbinds: [] }
  const store = { nickname: 'Old', email: 'old@example.com', info: async () => false }
  const popup = {
    closed: false, opener: {}, location: { replace: url => { popup.url = url } },
    close: () => { popup.closed = true },
  }
  const listeners = new Map()
  let mount, unmount
  const context = {
    ref: value => ({ value }),
    reactive: value => value,
    computed: getter => ({ get value() { return getter() } }),
    onMounted: fn => { mount = fn },
    onBeforeUnmount: fn => { unmount = fn },
    useUserStore: () => store,
    updateCurrent: async payload => { calls.saves.push(payload); return { code: 0 } },
    myOauth: async () => { calls.loads++; return { code: 0, data: [] } },
    bind: async data => { calls.binds.push(data.op); return { code: 0, data: { url: 'https://idp.example/authorize' } } },
    unbind: async data => { calls.unbinds.push(data.op); return { code: 0 } },
    ElMessage: { success: text => calls.success.push(text), error: text => calls.errors.push(text) },
    ElMessageBox: { confirm: async () => true },
    window: {
      open: () => popup,
      addEventListener: (name, fn) => { listeners.set(name, fn) },
      removeEventListener: (name, fn) => { if (listeners.get(name) === fn) listeners.delete(name) },
    },
    URL,
    T: key => key,
    ...overrides,
  }
  const state = vm.runInNewContext(script + '\n;({profileForm, dirty, saving, savedProfile, saveProfile, oidcData, oidcInitialized, oidcLoading, oidcError, busyProvider, getMyOauth, refreshProviders, toBind, toUnBind})', context)
  return { ...state, calls, popup, store, mount, unmount, listeners }
}

test('profile saves only real changes and locks duplicate submissions', async () => {
  let complete
  const requests = []
  const s = setup({ updateCurrent: data => {
    requests.push(data)
    return new Promise(resolve => { complete = resolve })
  } })
  s.profileForm.nickname = ' Old '
  await s.saveProfile()
  assert.equal(requests.length, 0)
  s.profileForm.nickname = ' New '
  const pending = s.saveProfile()
  assert.equal(s.saving.value, true)
  await s.saveProfile()
  assert.equal(requests.length, 1)
  assert.equal(requests[0].nickname, 'New')
  complete({ code: 0 })
  await pending
  assert.equal(s.saving.value, false)
  assert.equal(s.profileForm.nickname, 'New')
  assert.equal(s.dirty.value, false)
  assert.deepEqual(s.calls.success, ['OperationSuccess'])
})

test('failed save preserves dirty input and does not report success', async () => {
  for (const updateCurrent of [async () => { throw Error('denied') }, async () => ({ code: 101 })]) {
    const s = setup({ updateCurrent })
    s.profileForm.nickname = 'New'
    await s.saveProfile()
    assert.equal(s.savedProfile.value.nickname, 'Old')
    assert.equal(s.dirty.value, true)
    assert.equal(s.saving.value, false)
    assert.equal(s.calls.success.length, 0)
  }
})

test('provider loading distinguishes empty, malformed and failed results and can retry', async () => {
  let response = { code: 0, data: [{ op: 'github', status: 1 }] }
  const s = setup({ myOauth: async () => {
    if (response instanceof Error) throw response
    return response
  } })
  await s.getMyOauth()
  assert.equal(s.oidcData.value.length, 1)
  for (const bad of [new Error('database'), { code: 101 }, { code: 0, data: null }, { code: 0, data: [{ op: 'github', status: 2 }] }]) {
    response = bad
    await s.getMyOauth()
    assert.equal(s.oidcError.value, true)
    assert.equal(s.oidcData.value.length, 0)
    await s.toBind({ op: 'github', status: 0 })
  }
  assert.equal(s.calls.binds.length, 0)
  response = { code: 0, data: [] }
  await s.getMyOauth()
  assert.equal(s.oidcError.value, false)
  assert.equal(s.oidcLoading.value, false)
  assert.equal(s.oidcData.value.length, 0)
})

test('provider mutation and refresh cannot overlap; successful disconnect refreshes once', async () => {
  let finish
  let mutations = 0
  const s = setup({ unbind: () => {
    mutations++
    return new Promise(resolve => { finish = resolve })
  } })
  const pending = s.toUnBind({ op: 'github', status: 1 })
  await Promise.resolve()
  assert.equal(s.busyProvider.value, 'github')
  await s.refreshProviders()
  await s.toUnBind({ op: 'google', status: 1 })
  assert.equal(mutations, 1)
  assert.equal(s.calls.loads, 0)
  finish({ code: 0 })
  await pending
  assert.equal(s.calls.loads, 1)
  assert.equal(s.busyProvider.value, null)
})

test('provider binding opens in the click gesture, detaches opener and closes on rejection', async () => {
  const s = setup()
  const pending = s.toBind({ op: 'github', status: 0 })
  assert.equal(s.popup.opener, null)
  await pending
  assert.equal(s.popup.url, 'https://idp.example/authorize')
  assert.equal(s.popup.closed, false)
  const rejected = setup({ bind: async () => { throw Error('recent login required') } })
  await rejected.toBind({ op: 'github', status: 0 })
  assert.equal(rejected.popup.closed, true)
  assert.equal(rejected.busyProvider.value, null)
  const blocked = setup({ window: { open: () => null } })
  await blocked.toBind({ op: 'github', status: 0 })
  assert.equal(blocked.calls.binds.length, 0)
  assert.deepEqual(blocked.calls.errors, ['ProfilePopupBlocked'])
})

test('initial provider state is loading and returning to the window reloads actual bindings', async () => {
  let response = { code: 0, data: [{ op: 'github', status: 0 }] }
  const s = setup({ myOauth: async () => response })
  assert.equal(s.oidcInitialized.value, false)
  assert.match(source, /v-if="!oidcInitialized \|\| oidcLoading"/)
  await s.mount()
  assert.equal(s.oidcInitialized.value, true)
  assert.equal(s.oidcData.value[0].status, 0)
  response = { code: 0, data: [{ op: 'github', status: 1 }] }
  await s.listeners.get('focus')()
  assert.equal(s.oidcData.value[0].status, 1)
  s.unmount()
  assert.equal(s.listeners.has('focus'), false)
})

test('focus during a pending read queues exactly one trailing refresh', async () => {
  const reads = []
  const s = setup({ myOauth: () => new Promise(resolve => reads.push(resolve)) })
  const pending = s.mount()
  assert.equal(reads.length, 1)
  await s.listeners.get('focus')()
  await s.listeners.get('focus')()
  assert.equal(reads.length, 1)
  reads[0]({ code: 0, data: [{ op: 'github', status: 0 }] })
  for (let i = 0; i < 10 && reads.length === 1; i++) await Promise.resolve()
  assert.equal(reads.length, 2)
  assert.equal(s.oidcLoading.value, true)
  reads[1]({ code: 0, data: [{ op: 'github', status: 1 }] })
  await pending
  assert.equal(s.oidcData.value[0].status, 1)
  assert.equal(s.oidcLoading.value, false)
  assert.equal(reads.length, 2)
})

test('unmount discards a queued provider refresh', async () => {
  const reads = []
  const s = setup({ myOauth: () => new Promise(resolve => reads.push(resolve)) })
  const pending = s.mount()
  await s.listeners.get('focus')()
  s.unmount()
  reads[0]({ code: 0, data: [] })
  await pending
  assert.equal(reads.length, 1)
})

test('profile keeps the existing MFA component and distinguishes first password', () => {
  assert.match(source, /<mfa-settings\s*\/>/)
  assert.match(source, /userStore\.has_local_password === false \? 'AccountSetPassword' : 'ChangePassword'/)
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(readFileSync(new URL('../src/utils/i18n/' + lang + '.json', import.meta.url), 'utf8'))
    const keys = new Set([...source.matchAll(/['"]((?:Profile\w+|AccountSetPassword|ChangePassword|Username|Save|Password|Refresh|IdP|Status|Actions|OperationSuccess|OperationFailed|Cancel))['"]/g)].map(match => match[1]))
    for (const key of keys) assert.ok(catalog[key]?.One?.trim(), lang + ': ' + key)
    assert.match(catalog.ProfileDisconnectConfirm.One, /\{provider\}/)
  }
})
