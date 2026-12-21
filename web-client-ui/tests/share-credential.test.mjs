import test from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { exchangeShareToken } from '../../api/resources/web/js/src/share.ts'
import { credentialHash, challengeResponse, passwordHash } from '../../api/resources/web/js/src/password.ts'

const salt = 'peer-salt'
const challenge = 'fresh-challenge'
// Independent RustDesk-compatible verifier: SHA256(SHA256(password || salt) || challenge).
const digest = (...parts) => {
  const h = createHash('sha256')
  for (const part of parts) h.update(part)
  return h.digest()
}
const hash = password => digest(password, salt)
const verify = (response, password) => assert.deepEqual(Buffer.from(response), digest(hash(password), challenge))

async function exchange(wire, code = 0, ok = true) {
  const original = globalThis.fetch
  globalThis.fetch = async (input) => {
    const request = input instanceof Request ? input : new Request(input)
    assert.equal(request.url, 'https://test.invalid/api/shared-peer')
    assert.equal(request.method, 'POST')
    assert.equal(request.headers.get('content-type'), 'application/json')
    assert.deepEqual(await request.json(), { share_token: 'fixture' })
    return new Response(
      JSON.stringify({ code, data: { id_server: 'id.test', key: 'key', peer: wire } }),
      { status: ok ? 200 : 500, headers: { 'content-type': 'application/json' } }
    )
  }
  try {
    return await exchangeShareToken('fixture', 'https://test.invalid')
  } finally {
    globalThis.fetch = original
  }
}

test('actual exchange and challenge derivation handle exact raw device password bytes', async () => {
  const old = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true, get() { throw new Error('share must not touch storage') },
  })
  try {
    for (const password of ['123456', 'p@ssword!', ' 密码 🔑 ', 'YWJjZA==']) {
      const result = await exchange({ info: { id: 'peer' }, tmppwd: '', device_password: password })
      assert.ok(result)
      assert.equal(result.credential.kind, 'password')
      assert.equal(result.credential.value, password)
      assert.equal(result.peer.device_password, undefined)
      assert.equal(result.peer.tmppwd, undefined)
      verify(challengeResponse(credentialHash(result.credential, salt), challenge), password)
      verify(challengeResponse(passwordHash(password, salt), challenge), password)
    }
  } finally {
    if (old) Object.defineProperty(globalThis, 'localStorage', old)
    else delete globalThis.localStorage
  }
})

test('valid legacy Base64 salted hash is not hashed a second time', async () => {
  const password = 'legacy-password'
  const result = await exchange({ info: { id: 'peer' }, tmppwd: hash(password).toString('base64') })
  assert.ok(result)
  assert.equal(result.credential.kind, 'hash')
  verify(challengeResponse(credentialHash(result.credential, salt), challenge), password)
})

test('malformed, ambiguous and rejected exchanges cannot produce a guest credential', async () => {
  for (const peer of [
    { info: { id: 'peer' }, tmppwd: '123456' },
    { info: { id: 'peer' }, tmppwd: 'p@ssword!' },
    { info: { id: 'peer' }, device_password: 'password', tmppwd: hash('other').toString('base64') },
    { info: { id: 'peer' }, device_password: '' },
    { info: {}, device_password: 'password' },
  ]) assert.equal(await exchange(peer), null)
  assert.equal(await exchange({ info: { id: 'peer' }, device_password: 'password' }, 101), null)
  assert.equal(await exchange({ info: { id: 'peer' }, device_password: 'password' }, 0, false), null)
})
