import test from 'node:test'
import assert from 'node:assert/strict'
import {
  classifyLoginResponse,
  classifyVerifyResponse,
  isValidCode,
  login,
  logout,
  verifyCode,
} from '../src/api/account-login.ts'

const HEX64 = 'a'.repeat(64)

function sessionBody(extra = {}) {
  return { type: 'access_token', access_token: 'tok-1', user: { name: 'admin' }, ...extra }
}

function jsonResponse(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  })
}

// Bun normalizes Request.credentials, so capture the raw init handed to the
// Request constructor to assert the transport flags the client passes.
function captureRequestInits() {
  const Original = globalThis.Request
  const inits = []
  globalThis.Request = class extends Original {
    constructor(input, init) {
      inits.push(init ?? {})
      super(input, init)
    }
  }
  return {
    inits,
    restore: () => {
      globalThis.Request = Original
    },
  }
}

function memoryStorage() {
  const map = new Map()
  return {
    getItem: (key) => (map.has(key) ? map.get(key) : null),
    setItem: (key, value) => map.set(key, String(value)),
    removeItem: (key) => map.delete(key),
  }
}

test('first factor classification matches the legacy adapter', () => {
  const ok = classifyLoginResponse(sessionBody())
  assert.equal(ok.kind, 'session')
  assert.equal(ok.session.token, 'tok-1')
  assert.equal(ok.session.user.name, 'admin')

  assert.equal(classifyLoginResponse({ ...sessionBody(), access_token: '' }).kind, 'error')
  assert.equal(classifyLoginResponse({ ...sessionBody(), user: ['admin'] }).kind, 'error')
  assert.equal(classifyLoginResponse({ ...sessionBody(), type: 'email_check' }).kind, 'error')

  const challenge = classifyLoginResponse({
    type: 'email_check',
    tfa_type: 'tfa_check',
    secret: HEX64,
    access_token: '',
    user: { name: 'admin' },
  })
  assert.deepEqual(challenge, { kind: 'challenge', secret: HEX64 })

  const withToken = classifyLoginResponse({
    type: 'email_check',
    tfa_type: 'tfa_check',
    secret: HEX64,
    access_token: 'leak',
  })
  assert.equal(withToken.kind, 'error')
  assert.equal(
    classifyLoginResponse({ type: 'email_check', tfa_type: 'tfa_check', secret: 'A'.repeat(64) })
      .kind,
    'error'
  )
  assert.equal(
    classifyLoginResponse({ type: 'email_check', tfa_type: 'tfa_check', secret: HEX64.slice(1) })
      .kind,
    'error'
  )

  const failure = classifyLoginResponse({ error: 'Username or password error' })
  assert.deepEqual(failure, {
    kind: 'error',
    message: 'Username or password error',
    retryable: true,
  })
  for (const malformed of [null, 'nope', {}, { type: 'access_token' }]) {
    assert.equal(classifyLoginResponse(malformed).kind, 'error')
  }
})

test('second factor classification separates terminal and retryable errors', () => {
  assert.equal(classifyVerifyResponse(200, sessionBody()).kind, 'session')

  const blocked = classifyVerifyResponse(400, { error: 'blocked', mfa_error: 'blocked' })
  assert.equal(blocked.retryable, false)
  assert.equal(blocked.mfaError, 'blocked')
  assert.match(blocked.message, /Too many verification attempts/)

  const expired = classifyVerifyResponse(400, { mfa_error: 'expired' })
  assert.equal(expired.retryable, false)
  assert.equal(expired.mfaError, 'expired')

  assert.equal(classifyVerifyResponse(400, { error: 'bad code' }).retryable, true)
  assert.equal(classifyVerifyResponse(500, { mfa_error: 'blocked' }).retryable, true)
  assert.equal(classifyVerifyResponse(200, { type: 'email_check' }).retryable, true)
})

test('verification codes accept 6 digits or a 32 hex recovery code', () => {
  assert.equal(isValidCode('123456'), true)
  assert.equal(isValidCode(' 123456 '), true)
  assert.equal(isValidCode('A'.repeat(32)), true)
  assert.equal(isValidCode('a1'.repeat(16)), true)
  assert.equal(isValidCode('12345'), false)
  assert.equal(isValidCode('1234567'), false)
  assert.equal(isValidCode('A'.repeat(31)), false)
  assert.equal(isValidCode('g'.repeat(32)), false)
})

test('login persists the session with the legacy transport flags', async () => {
  const requests = []
  const storage = memoryStorage()
  const refreshed = []
  const capture = captureRequestInits()
  let result
  try {
    result = await login('admin', 'secret', {
      storage,
      apiBase: () => 'https://api.example.test/',
      refreshServerConf: (token, base) => refreshed.push([token, base]),
      fetch: async (request) => {
        requests.push(request)
        return jsonResponse(sessionBody())
      },
    })
  } finally {
    capture.restore()
  }
  assert.equal(result.kind, 'session')
  assert.equal(requests.length, 1)
  const request = requests[0]
  assert.ok(request instanceof Request)
  assert.equal(request.url, 'https://api.example.test/api/login')
  assert.equal(request.method, 'POST')
  assert.equal(request.headers.get('content-type'), 'application/json')
  assert.equal(capture.inits[0].credentials, 'omit')
  assert.equal(capture.inits[0].cache, 'no-store')
  assert.equal(capture.inits[0].redirect, 'error')
  assert.ok(capture.inits[0].signal instanceof AbortSignal)
  assert.deepEqual(await request.json(), { username: 'admin', password: 'secret' })
  assert.equal(storage.getItem('access_token'), 'tok-1')
  assert.equal(JSON.parse(storage.getItem('user_info')).name, 'admin')
  assert.deepEqual(refreshed, [['tok-1', 'https://api.example.test/']])
})

test('verify posts the in-memory secret and trims the code', async () => {
  const bodies = []
  const storage = memoryStorage()
  const deps = {
    storage,
    apiBase: () => 'https://api.example.test',
    refreshServerConf: () => {},
    fetch: async (request) => {
      bodies.push({ url: request.url, body: await request.json() })
      if (bodies.length === 1) {
        return jsonResponse({
          type: 'email_check',
          tfa_type: 'tfa_check',
          secret: HEX64,
          access_token: '',
        })
      }
      return jsonResponse(sessionBody())
    },
  }
  assert.equal((await login('admin', 'pw', deps)).kind, 'challenge')
  assert.equal((await verifyCode('123', deps)).kind, 'error')
  assert.equal(bodies.length, 1)
  const recovery = ` ${'B'.repeat(32)} `
  const result = await verifyCode(recovery, deps)
  assert.equal(result.kind, 'session')
  assert.equal(bodies[1].url, 'https://api.example.test/api/login')
  assert.deepEqual(bodies[1].body, {
    type: 'email_code',
    tfaCode: 'B'.repeat(32),
    secret: HEX64,
  })
})

test('logout clears the local session even when the request fails', async () => {
  const storage = memoryStorage()
  storage.setItem('access_token', 'tok')
  storage.setItem('user_info', '{"name":"admin"}')
  const requests = []
  const capture = captureRequestInits()
  try {
    await logout({
      storage,
      apiBase: () => 'https://api.example.test',
      fetch: async (request) => {
        requests.push(request)
        throw new Error('offline')
      },
    })
  } finally {
    capture.restore()
  }
  assert.equal(requests.length, 1)
  assert.equal(requests[0].url, 'https://api.example.test/api/logout')
  assert.equal(requests[0].headers.get('authorization'), 'Bearer tok')
  assert.equal(capture.inits[0].credentials, 'omit')
  assert.equal(capture.inits[0].cache, 'no-store')
  assert.equal(capture.inits[0].redirect, 'error')
  assert.equal(storage.getItem('access_token'), null)
  assert.equal(storage.getItem('user_info'), null)
})
