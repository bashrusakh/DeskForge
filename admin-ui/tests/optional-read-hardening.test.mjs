// Optional background reads must be able to opt out of the login redirect and
// the error toast so a denied decoration never ends the session.
import { afterAll, mock, test } from 'bun:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'

const src = path => readFileSync(new URL(path, import.meta.url), 'utf8')

// client.ts pulls in the app stores, auth storage and Element Plus. The option
// forwarding under test does not depend on their browser behavior.
mock.module('@/store/user', () => ({ useUserStore: () => ({ token: '' }) }))
mock.module('@/store/app', () => ({ useAppStore: () => ({ setting: { lang: 'en' } }) }))
mock.module('@/store', () => ({ pinia: {} }))
const orgScope = { isGlobalAdmin: true, selectedOrgId: 2 }
mock.module('@/store/org', () => ({ useOrgStore: () => orgScope }))
const toasts = []
const elementPlus = await import('element-plus')
mock.module('element-plus', () => ({ ...elementPlus, ElMessage: message => { toasts.push(message) } }))
const redirects = []
mock.module('@/utils/auth', () => ({
  getToken: () => null,
  removeToken: () => { redirects.push('removeToken') },
}))

// openapi-fetch captures globalThis.fetch when the client is created, which
// happens at import time: install the stub before importing client.ts.
const requests = []
const originalFetch = globalThis.fetch
const originalApiOrigin = process.env.VITE_SERVER_API
process.env.VITE_SERVER_API = 'http://deskforge.test/api'
globalThis.fetch = async (input, init) => {
  requests.push(input instanceof Request ? input : new Request(input, init))
  return new Response(JSON.stringify({ code: 403, message: 'denied', data: {} }), {
    status: 200,
    headers: { 'content-type': 'application/json' },
  })
}

afterAll(() => {
  globalThis.fetch = originalFetch
  if (originalApiOrigin === undefined) delete process.env.VITE_SERVER_API
  else process.env.VITE_SERVER_API = originalApiOrigin
  mock.restore()
})

const client = await import('../src/api/client.ts')

const reset = () => {
  requests.length = 0
  toasts.length = 0
  redirects.length = 0
}

test('optional list readers forward request options and keep the one-argument default', async () => {
  // The default path redirects to login through window; keep the stub scoped to
  // this test so other suites still see a browser-less environment.
  globalThis.window = { location: { reload: () => { redirects.push('reload') } } }
  try {
    const skip = { skipAuthRedirect: true, skipErrorMessage: true }
    for (const [plain, optional, url] of [
      [query => client.peerList(query), query => client.peerList(query, skip), '/api/admin/peer/list'],
      [query => client.myPeerList(query), query => client.myPeerList(query, skip), '/api/admin/my/peer/list'],
      [query => client.userList(query), query => client.userList(query, skip), '/api/admin/user/list'],
    ]) {
      reset()
      await assert.rejects(optional({ page_size: 5 }))
      assert.equal(new URL(requests[0].url).pathname, url)
      assert.deepEqual(toasts, [], url)
      assert.deepEqual(redirects, [], url)

      reset()
      await assert.rejects(plain({ page_size: 5 }))
      assert.equal(new URL(requests[0].url).pathname, url)
      assert.equal(toasts.length, 1, url)
      assert.deepEqual(redirects, ['removeToken', 'reload'], url)
    }
  } finally {
    delete globalThis.window
  }
})

test('background directory labels opt out of the auth redirect and error toast', async () => {
  const calls = []
  const context = {
    ref: value => ({ value }),
    fetchUsers: async (params, options) => { calls.push([params, options]); return { data: { list: [] } } },
  }
  const script = new Bun.Transpiler({ loader: 'ts' })
    .transformSync(src('../src/global.ts'))
    .replace(/^import .*$/gm, '')
    .replace(/\bexport\s+/g, '')
  const { loadAllUsers } = vm.runInNewContext(script + '\n;({ loadAllUsers })', context)
  await loadAllUsers().getAllUsers()
  assert.deepEqual(JSON.parse(JSON.stringify(calls)),
    [[{ page_size: 9999 }, { skipAuthRedirect: true, skipErrorMessage: true }]])
})

test('peer enrichment on the login log opts out of the auth redirect and error toast', () => {
  assert.match(src('../src/views/login/log.ts'),
    /fetchPeers\(\{ uuids: uuid \}, \{ skipAuthRedirect: true, skipErrorMessage: true \}\)/)
})

test('org context 403 does not remove the token, reload or toast', async () => {
  globalThis.window = { location: { reload: () => { redirects.push('reload') } } }
  try {
    reset()
    orgScope.isGlobalAdmin = true
    orgScope.selectedOrgId = 2
    await assert.rejects(client.orgCurrent())
    const url = new URL(requests[0].url)
    assert.equal(url.pathname, '/api/admin/org/current')
    assert.equal(url.searchParams.get('org_id'), '2')
    assert.deepEqual(toasts, [])
    assert.deepEqual(redirects, [])
    assert.equal(src('../src/api/client.ts').includes('skipAuthRedirect: true'), true)
  } finally {
    delete globalThis.window
  }
})
