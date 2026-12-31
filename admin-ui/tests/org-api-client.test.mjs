import { afterAll, mock, test } from 'bun:test'
import assert from 'node:assert/strict'

mock.module('@/store/user', () => ({ useUserStore: () => ({ token: '' }) }))
mock.module('@/store/app', () => ({ useAppStore: () => ({ setting: { lang: 'en' } }) }))
mock.module('@/store', () => ({ pinia: {} }))
const orgScope = { isGlobalAdmin: false, selectedOrgId: null }
mock.module('@/store/org', () => ({ useOrgStore: () => orgScope }))

const toasts = []
const elementPlus = await import('element-plus')
mock.module('element-plus', () => ({ ...elementPlus, ElMessage: message => { toasts.push(message) } }))
const redirects = []
mock.module('@/utils/auth', () => ({
  getToken: () => null,
  removeToken: () => { redirects.push('removeToken') },
}))

const requests = []
const originalFetch = globalThis.fetch
const originalApiOrigin = process.env.VITE_SERVER_API
process.env.VITE_SERVER_API = 'http://deskforge.test/api'
let responseStatus = 200
let responseBody = { code: 0, data: {} }
globalThis.fetch = async (input, init) => {
  requests.push(input instanceof Request ? input : new Request(input, init))
  return new Response(JSON.stringify(responseBody), {
    status: responseStatus,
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
const { OrgAdminRequiredError, OrgSelectionRequiredError } = await import('../src/utils/orgContext.ts')

const reset = () => {
  requests.length = 0
  toasts.length = 0
  redirects.length = 0
  responseStatus = 200
  responseBody = { code: 0, data: {} }
  orgScope.isGlobalAdmin = false
  orgScope.selectedOrgId = null
}

test('org wrappers send org_id only for a global admin and omit it for org_admin', async () => {
  reset()
  orgScope.isGlobalAdmin = true
  orgScope.selectedOrgId = 2
  for (const [call, path] of [
    [() => client.orgCurrent(), '/api/admin/org/current'],
    [() => client.orgDashboard(), '/api/admin/org/dashboard'],
    [() => client.orgLicense(), '/api/admin/org/license'],
  ]) {
    reset()
    orgScope.isGlobalAdmin = true
    orgScope.selectedOrgId = 2
    await call()
    const url = new URL(requests.at(-1).url)
    assert.equal(url.pathname, path)
    assert.equal(url.searchParams.get('org_id'), '2')
    assert.equal(url.searchParams.get('page'), null)
  }

  reset()
  orgScope.isGlobalAdmin = false
  orgScope.selectedOrgId = 2
  for (const [call, path] of [
    [() => client.orgCurrent(), '/api/admin/org/current'],
    [() => client.orgDashboard(), '/api/admin/org/dashboard'],
    [() => client.orgLicense(), '/api/admin/org/license'],
  ]) {
    reset()
    orgScope.isGlobalAdmin = false
    orgScope.selectedOrgId = 2
    await call()
    const url = new URL(requests.at(-1).url)
    assert.equal(url.pathname, path)
    assert.equal(url.searchParams.has('org_id'), false)
  }

  reset()
  orgScope.isGlobalAdmin = true
  orgScope.selectedOrgId = null
  await assert.rejects(client.orgCurrent(), error => error instanceof OrgSelectionRequiredError)
  assert.equal(requests.length, 0)
})

test('organizationList is global-admin only and forwards page pagination', async () => {
  reset()
  orgScope.isGlobalAdmin = true
  orgScope.selectedOrgId = 2
  await client.organizationList({ page: 2, page_size: 10000 })
  const url = new URL(requests.at(-1).url)
  assert.equal(url.pathname, '/api/admin/organization/list')
  assert.equal(url.searchParams.get('page'), '2')
  assert.equal(url.searchParams.get('page_size'), '10000')
  assert.equal(url.searchParams.has('org_id'), false)

  for (const scope of [
    { isGlobalAdmin: false, selectedOrgId: 2 },
    { isGlobalAdmin: false, selectedOrgId: null },
  ]) {
    reset()
    Object.assign(orgScope, scope)
    await assert.rejects(client.organizationList(), error => error instanceof OrgAdminRequiredError)
    assert.equal(requests.length, 0, 'org_admin/member must never call the organization list endpoint')
  }
})

test('org wrapper 403 stays local and does not remove the token, reload or toast', async () => {
  reset()
  orgScope.isGlobalAdmin = true
  orgScope.selectedOrgId = 2
  responseBody = { code: 403, message: 'NoAccess', data: {} }
  const reloads = []
  globalThis.window = { location: { reload: () => { reloads.push('reload') } } }
  try {
    await assert.rejects(client.orgCurrent())
    assert.equal(new URL(requests.at(-1).url).pathname, '/api/admin/org/current')
    assert.deepEqual(toasts, [])
    assert.deepEqual(redirects, [])
    assert.deepEqual(reloads, [])
  } finally {
    delete globalThis.window
  }
})
