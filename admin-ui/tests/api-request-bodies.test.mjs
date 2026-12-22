// The single-field endpoint helpers must send the object form the Go API
// binds, never a bare scalar. The other suites never execute these helpers, so
// this stubs fetch and asserts the JSON body each one actually sends.
import { afterAll, expect, mock, test } from 'bun:test'

// client.ts pulls in the app stores and auth storage. The request bodies under
// test do not depend on them, so keep the import free of the browser runtime.
mock.module('@/store/user', () => ({ useUserStore: () => ({ token: '' }) }))
mock.module('@/store/app', () => ({ useAppStore: () => ({ setting: { lang: 'en' } }) }))
mock.module('@/store', () => ({ pinia: {} }))
mock.module('@/utils/auth', () => ({ getToken: () => null, removeToken: () => {} }))

// openapi-fetch captures globalThis.fetch when the client is created, which
// happens at import time: install the stub before importing client.ts.
const requests = []
const originalFetch = globalThis.fetch
const originalApiOrigin = process.env.VITE_SERVER_API
// A Request needs an absolute URL outside the browser; the app's default is the
// same-origin /api prefix.
process.env.VITE_SERVER_API = 'http://deskforge.test/api'
globalThis.fetch = async (input, init) => {
  requests.push(input instanceof Request ? input : new Request(input, init))
  return new Response(JSON.stringify({ code: 0, message: 'ok', data: {} }), {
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

const posted = async call => {
  requests.length = 0
  await call()
  expect(requests).toHaveLength(1)
  const request = requests[0]
  expect(request.method).toBe('POST')
  return { url: new URL(request.url).pathname, body: JSON.parse(await request.text()) }
}

test('access rule and grant deletes send the id form object', async () => {
  expect(await posted(() => client.accessUserGroupRuleDelete(7))).toEqual({
    url: '/api/admin/access/user_group_rule/delete',
    body: { id: 7 },
  })
  expect(await posted(() => client.accessDeviceGroupGrantDelete(9))).toEqual({
    url: '/api/admin/access/device_group_grant/delete',
    body: { id: 9 },
  })
})

test('device token revoke sends the id form object', async () => {
  expect(await posted(() => client.deviceTokenRevoke(11))).toEqual({
    url: '/api/admin/device_token/revoke',
    body: { id: 11 },
  })
})

test('license import sends the artifact form object', async () => {
  expect(await posted(() => client.licenseImport('license-artifact'))).toEqual({
    url: '/api/admin/license/import',
    body: { artifact: 'license-artifact' },
  })
})

test('license profile update sends profile and the optional confirm', async () => {
  expect(await posted(() => client.licenseProfileUpdate('self_hosted', true))).toEqual({
    url: '/api/admin/license/profile',
    body: { profile: 'self_hosted', confirm: true },
  })
  // confirm is optional: an undecided caller omits the key instead of sending undefined.
  expect(await posted(() => client.licenseProfileUpdate('off'))).toEqual({
    url: '/api/admin/license/profile',
    body: { profile: 'off' },
  })
})
