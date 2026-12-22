import test from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'
import { useSessionStore } from '../src/store/session.ts'
import { login, verifyCode } from '../src/api/account-login.ts'

const HEX64 = 'a'.repeat(64)

function setup() {
  setActivePinia(createPinia())
  return useSessionStore()
}

function memoryStorage() {
  const map = new Map()
  return {
    getItem: (key) => (map.has(key) ? map.get(key) : null),
    setItem: (key, value) => map.set(key, String(value)),
    removeItem: (key) => map.delete(key),
  }
}

// First factor that returns an MFA challenge: the secret is held by
// account-login.ts module memory, not by the Pinia store.
async function loginChallenge() {
  const result = await login('admin', 'pw', {
    storage: memoryStorage(),
    apiBase: () => 'https://api.example.test',
    refreshServerConf: () => {},
    fetch: async () =>
      new Response(
        JSON.stringify({
          type: 'email_check',
          tfa_type: 'tfa_check',
          secret: HEX64,
          access_token: '',
        }),
        { status: 200, headers: { 'content-type': 'application/json' } }
      ),
  })
  assert.equal(result.kind, 'challenge')
}

test('MFA state machine: open -> busy -> retryable -> terminal -> cancel', () => {
  const store = setup()
  assert.equal(store.mfa.open, false)

  store.openMfa()
  assert.deepEqual({ ...store.mfa }, {
    open: true,
    busy: false,
    error: '',
    terminal: false,
  })
  // The challenge secret is never mirrored into Pinia.
  assert.equal('secret' in store.mfa, false)

  store.mfaBusy()
  assert.equal(store.mfa.busy, true)
  assert.equal(store.mfa.error, '')

  store.mfaRetryable('Verification failed.')
  assert.equal(store.mfa.busy, false)
  assert.equal(store.mfa.error, 'Verification failed.')
  assert.equal(store.mfa.terminal, false)

  store.mfaTerminal('Verification expired.')
  assert.equal(store.mfa.terminal, true)
  assert.equal(store.mfa.error, 'Verification expired.')

  store.closeMfa()
  assert.deepEqual({ ...store.mfa }, {
    open: false,
    busy: false,
    error: '',
    terminal: false,
  })
})

test('a terminal failure retires the challenge immediately, not only on cancel', async () => {
  const store = setup()
  await loginChallenge()
  store.openMfa()
  store.mfaTerminal('Verification expired.')

  // The dead challenge is gone: verification fails locally without a request.
  let requests = 0
  const result = await verifyCode('123456', {
    storage: memoryStorage(),
    apiBase: () => '',
    fetch: async () => {
      requests++
      return { status: 200, json: async () => ({}) }
    },
  })
  assert.equal(result.kind, 'error')
  assert.equal(requests, 0)
})

test('cancel also retires the challenge', async () => {
  const store = setup()
  await loginChallenge()
  store.openMfa()
  store.closeMfa()

  let requests = 0
  const result = await verifyCode('123456', {
    storage: memoryStorage(),
    apiBase: () => '',
    fetch: async () => {
      requests++
      return { status: 200, json: async () => ({}) }
    },
  })
  assert.equal(result.kind, 'error')
  assert.equal(requests, 0)
})

test('a successful MFA verify signs in and closes the dialog', () => {
  const store = setup()
  store.openMfa()
  store.mfaSucceeded({ name: 'admin' })
  assert.equal(store.mfa.open, false)
  assert.equal(store.user.name, 'admin')
  assert.equal(store.hasAccessToken, true)

  store.signedOut()
  assert.equal(store.user, null)
  assert.equal(store.hasAccessToken, false)
})

test('guest banner and connect tab state', () => {
  const store = setup()
  assert.equal(store.connectTab, 'remote')
  assert.equal(store.guest, null)

  store.setConnectTab('account')
  assert.equal(store.connectTab, 'account')

  store.enterGuest('123456')
  assert.deepEqual({ ...store.guest }, { remoteId: '123456' })
  store.leaveGuest()
  assert.equal(store.guest, null)
})
