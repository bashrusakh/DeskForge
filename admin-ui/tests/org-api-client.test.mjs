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
const { loadOrgUserDirectoryRows } = await import('../src/utils/orgDirectory.ts')
const { orgErrorKey } = await import('../src/views/org/orgErrors.ts')

const reset = () => {
  requests.length = 0
  toasts.length = 0
  redirects.length = 0
  responseStatus = 200
  responseBody = { code: 0, data: {} }
  orgScope.isGlobalAdmin = false
  orgScope.selectedOrgId = null
}

test('org wrappers send org_id only for a global admin and omit it for every org principal role', async () => {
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

  for (const orgRole of ['org_admin', 'org_operator', 'org_auditor']) {
    for (const [call, path] of [
      [() => client.orgCurrent(), '/api/admin/org/current'],
      [() => client.orgDashboard(), '/api/admin/org/dashboard'],
      [() => client.orgLicense(), '/api/admin/org/license'],
    ]) {
      reset()
      orgScope.isGlobalAdmin = false
      orgScope.selectedOrgId = 2
      orgScope.orgRole = orgRole
      await call()
      const url = new URL(requests.at(-1).url)
      assert.equal(url.pathname, path, `${orgRole} ${path}`)
      assert.equal(url.searchParams.has('org_id'), false, `${orgRole} must omit org_id`)
      delete orgScope.orgRole
    }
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

const organizationAdminCalls = [
  ['organizationDetail', () => client.organizationDetail(7), 'GET', '/api/admin/organization/detail/7', undefined],
  ['organizationCreate', () => client.organizationCreate({ name: 'Alpha', seat_limit: 5 }),
    'POST', '/api/admin/organization/create', { name: 'Alpha', seat_limit: 5 }],
  ['organizationUpdate', () => client.organizationUpdate({ id: 7, name: 'Beta' }),
    'POST', '/api/admin/organization/update', { id: 7, name: 'Beta' }],
  ['organizationUpdateEnable', () => client.organizationUpdate({ id: 7, status: 1 }),
    'POST', '/api/admin/organization/update', { id: 7, status: 1 }],
  ['organizationDisable', () => client.organizationDisable({ id: 7 }),
    'POST', '/api/admin/organization/disable', { id: 7 }],
  ['organizationDelete', () => client.organizationDelete({ id: 7 }),
    'POST', '/api/admin/organization/delete', { id: 7 }],
]

test('global organization management wrappers send exact paths and payloads without org_id', async () => {
  for (const [name, call, method, path, body] of organizationAdminCalls) {
    reset()
    orgScope.isGlobalAdmin = true
    orgScope.selectedOrgId = 2
    await call()
    const request = requests.at(-1)
    const url = new URL(request.url)
    assert.equal(request.method, method, name)
    assert.equal(url.pathname, path, name)
    assert.equal(url.searchParams.has('org_id'), false, `${name} must never send org_id`)
    assert.deepEqual([...url.searchParams.keys()], [], `${name} has no query parameters`)
    if (body !== undefined) assert.deepEqual(JSON.parse(await request.text()), body, name)
    else assert.equal(await request.text(), '', `${name} has no body`)
  }
})

test('global organization management wrappers reject non-global principals before sending', async () => {
  for (const [name, call] of organizationAdminCalls) {
    reset()
    orgScope.isGlobalAdmin = false
    orgScope.selectedOrgId = 2
    await assert.rejects(call(), error => error instanceof OrgAdminRequiredError, name)
    assert.equal(requests.length, 0, name)
  }
})

test('global organization management wrappers keep failures local without toast or reload', async () => {
  const reloads = []
  globalThis.window = { location: { reload: () => { reloads.push('reload') } } }
  try {
    for (const [code, message] of [
      [403, 'NoAccess'],
      [101, 'organization is not empty'],
      [500, 'organization operation failed'],
    ]) {
      for (const [name, call] of organizationAdminCalls) {
        reset()
        orgScope.isGlobalAdmin = true
        orgScope.selectedOrgId = 2
        responseBody = { code, message, data: {} }
        const error = await call().catch(error => error)
        assert.ok(error instanceof Error, name)
        assert.deepEqual(toasts, [], name)
        assert.deepEqual(redirects, [], name)
        assert.deepEqual(reloads, [], name)
      }
    }
  } finally {
    delete globalThis.window
  }
})

test('userLogin suppresses the shared toast so the login page can capture the rejection', async () => {
  reset()
  responseBody = { code: 0, message: 'success', data: { token: 'session-token' } }
  const ok = await client.userLogin({ username: 'alice', password: 'secret', platform: 'linux' })
  assert.equal(ok.code, 0)
  assert.equal(ok.data.token, 'session-token')
  assert.deepEqual(toasts, [])
  const request = requests.at(-1)
  assert.equal(request.method, 'POST')
  assert.equal(new URL(request.url).pathname, '/api/admin/login')
  assert.deepEqual(JSON.parse(await request.text()), {
    username: 'alice', password: 'secret', platform: 'linux',
  })

  for (const [code, message] of [
    [101, 'organization is disabled'],
    [101, 'UsernameOrPasswordError'],
    [110, 'UsernameOrPasswordError'],
  ]) {
    reset()
    responseBody = { code, message, data: null }
    const error = await client.userLogin({ username: 'alice', password: 'secret' }).catch(error => error)
    assert.equal(error.code, code, message)
    assert.equal(error.message, message)
    assert.equal(error.response.data.message, message)
    assert.deepEqual(toasts, [], message)
    assert.deepEqual(redirects, [], message)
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

const orgUserCalls = [
  ['orgUsers', () => client.orgUsers({
    page: 2, page_size: 20, username: 'al', email: 'al@example.test', sort_by: 'username', sort_order: 'desc',
  }), 'GET', '/api/admin/org/users', {
    page: '2', page_size: '20', username: 'al', email: 'al@example.test', sort_by: 'username', sort_order: 'desc',
  }],
  ['orgUserDetail', () => client.orgUserDetail(5), 'GET', '/api/admin/org/users/detail/5', {}],
  ['orgGroupList', () => client.orgGroupList({ page: 1, page_size: 1000, sort_by: 'name', sort_order: 'asc' }), 'GET', '/api/admin/org/group/list', {
    page: '1', page_size: '1000', sort_by: 'name', sort_order: 'asc',
  }],
  ['orgUserCreate', () => client.orgUserCreate({ username: 'al', email: 'al@example.test', org_role: 'org_member', group_id: 0 }),
    'POST', '/api/admin/org/users/create', null, { username: 'al', email: 'al@example.test', org_role: 'org_member', group_id: 0 }],
  ['orgUserUpdate', () => client.orgUserUpdate({ id: 5, nickname: 'Alice', org_role: 'org_admin' }),
    'POST', '/api/admin/org/users/update', null, { id: 5, nickname: 'Alice', org_role: 'org_admin' }],
  ['orgUserUpdateStatus', () => client.orgUserUpdateStatus({ id: 5, status: 2 }),
    'POST', '/api/admin/org/users/status', null, { id: 5, status: 2 }],
  ['orgUserDelete', () => client.orgUserDelete({ id: 5, permanent: true }),
    'POST', '/api/admin/org/users/delete', null, { id: 5, permanent: true }],
  ['orgUserChangePwd', () => client.orgUserChangePwd({ id: 5, password: 'pass1' }),
    'POST', '/api/admin/org/users/changePwd', null, { id: 5, password: 'pass1' }],
]

test('org user wrappers send exact paths, query and bodies for global admin and org_admin', async () => {
  for (const [isGlobalAdmin, selectedOrgId] of [[true, 2], [false, 2]]) {
    for (const [name, call, method, path, params, body] of orgUserCalls) {
      reset()
      orgScope.isGlobalAdmin = isGlobalAdmin
      orgScope.selectedOrgId = selectedOrgId
      await call()
      const request = requests.at(-1)
      const url = new URL(request.url)
      assert.equal(request.method, method, name)
      assert.equal(url.pathname, path, name)
      if (params !== null) {
        for (const [key, value] of Object.entries(params)) {
          assert.equal(url.searchParams.get(key), value, `${name} ${key}`)
        }
      }
      if (isGlobalAdmin) assert.equal(url.searchParams.get('org_id'), '2', name)
      else assert.equal(url.searchParams.has('org_id'), false, `${name} must omit org_id for org_admin`)
      if (body !== undefined) assert.deepEqual(JSON.parse(await request.text()), body, name)
    }
  }
})

test('org user wrappers require a selected org for global admin before sending', async () => {
  reset()
  orgScope.isGlobalAdmin = true
  orgScope.selectedOrgId = null
  for (const call of [
    () => client.orgUsers({ page: 1 }),
    () => client.orgGroupList({ page: 1 }),
    () => client.orgUserDetail(5),
    () => client.orgUserCreate({ username: 'al' }),
    () => client.orgUserDelete({ id: 5, permanent: false }),
  ]) {
    reset()
    orgScope.isGlobalAdmin = true
    orgScope.selectedOrgId = null
    await assert.rejects(call(), error => error instanceof OrgSelectionRequiredError)
    assert.equal(requests.length, 0)
  }
})

test('org user and group wrappers localize 403/402/409 without reload or toast', async () => {
  const reloads = []
  globalThis.window = { location: { reload: () => { reloads.push('reload') } } }
  try {
    for (const [code, message] of [[403, 'NoAccess'], [402, 'license expired'], [409, 'organization seat limit exceeded']]) {
      reset()
      orgScope.isGlobalAdmin = true
      orgScope.selectedOrgId = 2
      responseBody = { code, message, data: {} }
      for (const call of [
        () => client.orgUsers({ page: 1 }),
        () => client.orgGroupList({ page: 1 }),
        () => client.orgUserUpdate({ id: 5, nickname: 'x' }),
      ]) {
        reset()
        orgScope.isGlobalAdmin = true
        orgScope.selectedOrgId = 2
        responseBody = { code, message, data: {} }
        await assert.rejects(call())
        assert.deepEqual(toasts, [])
        assert.deepEqual(redirects, [])
        assert.deepEqual(reloads, [])
      }
    }
  } finally {
    delete globalThis.window
  }
})

test('user directory loader requests username ordering through the org users endpoint', async () => {
  reset()
  orgScope.isGlobalAdmin = true
  orgScope.selectedOrgId = 2
  responseBody = { code: 0, data: { total: 2, list: [{ id: 2 }, { id: 5 }] } }
  const rows = await loadOrgUserDirectoryRows(params => client.orgUsers(params, {
    skipErrorMessage: true,
    skipAuthRedirect: true,
  }))
  assert.deepEqual(rows.map(row => row.id), [2, 5])
  const url = new URL(requests.at(-1).url)
  assert.equal(url.pathname, '/api/admin/org/users')
  assert.equal(url.searchParams.get('sort_by'), 'username')
  assert.equal(url.searchParams.get('sort_order'), 'asc')
  assert.equal(url.searchParams.get('page'), '1')
  assert.equal(url.searchParams.get('page_size'), '1000')
  assert.equal(url.searchParams.get('org_id'), '2')

  reset()
  orgScope.isGlobalAdmin = false
  orgScope.selectedOrgId = 2
  responseBody = { code: 0, data: { total: 1, list: [{ id: 2 }] } }
  await loadOrgUserDirectoryRows(params => client.orgUsers(params, {
    skipErrorMessage: true,
    skipAuthRedirect: true,
  }))
  assert.equal(new URL(requests.at(-1).url).searchParams.has('org_id'), false)
})

const orgDeviceCalls = [
  ['orgPeerList', () => client.orgPeerList({
    page: 2, page_size: 20, time_ago: -3600, presence: 'online', id: '123', hostname: 'host',
    ip: '10.0.0.1', username: 'alice', alias: 'Ali', group_id: 3, match_state: 1,
    assignment_state: 2, uuids: 'uuid-1', sort_by: 'hostname', sort_order: 'desc',
  }), 'GET', '/api/admin/org/peer/list', {
    page: '2', page_size: '20', time_ago: '-3600', presence: 'online', id: '123', hostname: 'host',
    ip: '10.0.0.1', username: 'alice', alias: 'Ali', group_id: '3', match_state: '1',
    assignment_state: '2', uuids: 'uuid-1', sort_by: 'hostname', sort_order: 'desc',
  }],
  ['orgPeerDetail', () => client.orgPeerDetail(9), 'GET', '/api/admin/org/peer/detail/9', {}],
  ['orgPeerStatus', () => client.orgPeerStatus({ row_id: 9, status: 1 }),
    'POST', '/api/admin/org/peer/status', null, { row_id: 9, status: 1 }],
  ['orgPeerAssign', () => client.orgPeerAssign({ row_id: 9, user_id: 5, group_id: 0 }),
    'POST', '/api/admin/org/peer/assign', null, { row_id: 9, user_id: 5, group_id: 0 }],
  ['orgPeerDelete', () => client.orgPeerDelete({ row_id: 9 }),
    'POST', '/api/admin/org/peer/delete', null, { row_id: 9 }],
  ['orgDeviceGroupList', () => client.orgDeviceGroupList({
    page: 1, page_size: 1000, name: 'Offic', sort_by: 'name', sort_order: 'asc',
  }), 'GET', '/api/admin/org/device_group/list', {
    page: '1', page_size: '1000', name: 'Offic', sort_by: 'name', sort_order: 'asc',
  }],
  ['orgDeviceGroupDetail', () => client.orgDeviceGroupDetail(4), 'GET', '/api/admin/org/device_group/detail/4', {}],
  ['orgDeviceGroupCreate', () => client.orgDeviceGroupCreate({ name: 'Office' }),
    'POST', '/api/admin/org/device_group/create', null, { name: 'Office' }],
  ['orgDeviceGroupUpdate', () => client.orgDeviceGroupUpdate({ id: 4, name: 'Office 2' }),
    'POST', '/api/admin/org/device_group/update', null, { id: 4, name: 'Office 2' }],
  ['orgDeviceGroupDelete', () => client.orgDeviceGroupDelete({ id: 4, name: 'Office 2' }),
    'POST', '/api/admin/org/device_group/delete', null, { id: 4, name: 'Office 2' }],
]

test('org device and device-group wrappers send exact paths, query and bodies for both roles', async () => {
  for (const [isGlobalAdmin, selectedOrgId] of [[true, 2], [false, 2]]) {
    for (const [name, call, method, path, params, body] of orgDeviceCalls) {
      reset()
      orgScope.isGlobalAdmin = isGlobalAdmin
      orgScope.selectedOrgId = selectedOrgId
      await call()
      const request = requests.at(-1)
      const url = new URL(request.url)
      assert.equal(request.method, method, name)
      assert.equal(url.pathname, path, name)
      if (params !== null) {
        for (const [key, value] of Object.entries(params)) {
          assert.equal(url.searchParams.get(key), value, `${name} ${key}`)
        }
      }
      if (isGlobalAdmin) assert.equal(url.searchParams.get('org_id'), '2', name)
      else assert.equal(url.searchParams.has('org_id'), false, `${name} must omit org_id for org_admin`)
      if (body !== undefined) assert.deepEqual(JSON.parse(await request.text()), body, name)
    }
  }
})

test('org device wrappers require a selected org for global admin before sending', async () => {
  for (const [, call] of orgDeviceCalls) {
    reset()
    orgScope.isGlobalAdmin = true
    orgScope.selectedOrgId = null
    await assert.rejects(call(), error => error instanceof OrgSelectionRequiredError)
    assert.equal(requests.length, 0)
  }
})

test('org device wrappers keep 403/402/409 failures local without reload or toast', async () => {
  const reloads = []
  globalThis.window = { location: { reload: () => { reloads.push('reload') } } }
  try {
    for (const [code, message] of [[403, 'NoAccess'], [402, 'license expired'], [409, 'organization seat limit exceeded']]) {
      for (const [name, call] of orgDeviceCalls) {
        reset()
        orgScope.isGlobalAdmin = true
        orgScope.selectedOrgId = 2
        responseBody = { code, message, data: {} }
        await assert.rejects(call(), undefined, name)
        assert.deepEqual(toasts, [], name)
        assert.deepEqual(redirects, [], name)
        assert.deepEqual(reloads, [], name)
      }
    }
  } finally {
    delete globalThis.window
  }
})

const auditFrom = '2026-01-01T00:00:00.000Z'
const auditTo = '2026-01-02T00:00:00.000Z'
const orgAuditCalls = [
  ['orgLoginLogList', () => client.orgLoginLogList({
    page: 2, page_size: 20, user_id: 7, created_from: auditFrom, created_to: auditTo,
    sort_by: 'created_at', sort_order: 'desc',
  }), 'GET', '/api/admin/org/login_log/list', {
    page: '2', page_size: '20', user_id: '7', created_from: auditFrom, created_to: auditTo,
    sort_by: 'created_at', sort_order: 'desc',
  }],
  ['orgAuditConnList', () => client.orgAuditConnList({
    page: 3, page_size: 50, peer_id: '123', from_peer: '456', guid: 'abc', source: 'client',
    created_from: auditFrom, created_to: auditTo, sort_by: 'close_time', sort_order: 'asc',
  }), 'GET', '/api/admin/org/audit_conn/list', {
    page: '3', page_size: '50', peer_id: '123', from_peer: '456', guid: 'abc', source: 'client',
    created_from: auditFrom, created_to: auditTo, sort_by: 'close_time', sort_order: 'asc',
  }],
  ['orgAuditFileList', () => client.orgAuditFileList({
    page: 4, page_size: 100, peer_id: '123', from_peer: '456', guid: 'abc', source: 'client',
    created_from: auditFrom, created_to: auditTo, sort_by: 'created_at', sort_order: 'desc',
  }), 'GET', '/api/admin/org/audit_file/list', {
    page: '4', page_size: '100', peer_id: '123', from_peer: '456', guid: 'abc', source: 'client',
    created_from: auditFrom, created_to: auditTo, sort_by: 'created_at', sort_order: 'desc',
  }],
  ['orgServerAuditList', () => client.orgServerAuditList({
    page: 5, page_size: 10, operator_user_id: 0, action: 'peer_delete', object_guid: 'abc',
    object_id: '123', result: 'success', created_from: auditFrom, created_to: auditTo, sort_order: 'asc',
  }), 'GET', '/api/admin/org/server_audit/list', {
    page: '5', page_size: '10', operator_user_id: '0', action: 'peer_delete', object_guid: 'abc',
    object_id: '123', result: 'success', created_from: auditFrom, created_to: auditTo, sort_order: 'asc',
  }],
]

test('org audit wrappers send exact read-only paths, query and org scope for both roles', async () => {
  for (const [isGlobalAdmin, selectedOrgId] of [[true, 2], [false, 2]]) {
    for (const [name, call, method, path, params] of orgAuditCalls) {
      reset()
      orgScope.isGlobalAdmin = isGlobalAdmin
      orgScope.selectedOrgId = selectedOrgId
      await call()
      const request = requests.at(-1)
      const url = new URL(request.url)
      assert.equal(request.method, method, name)
      assert.equal(url.pathname, path, name)
      for (const [key, value] of Object.entries(params)) {
        assert.equal(url.searchParams.get(key), value, `${name} ${key}`)
      }
      const expectedKeys = Object.keys(params).concat(isGlobalAdmin ? ['org_id'] : []).sort()
      assert.deepEqual([...url.searchParams.keys()].sort(), expectedKeys, name)
      if (isGlobalAdmin) assert.equal(url.searchParams.get('org_id'), '2', name)
      else assert.equal(url.searchParams.has('org_id'), false, `${name} must omit org_id for org_admin`)
      assert.equal(await request.text(), '', `${name} has no request body`)
    }
  }
})

test('org audit wrappers require a selected org for global admin before sending', async () => {
  for (const [name, call] of orgAuditCalls) {
    reset()
    orgScope.isGlobalAdmin = true
    orgScope.selectedOrgId = null
    await assert.rejects(call(), error => error instanceof OrgSelectionRequiredError, name)
    assert.equal(requests.length, 0, name)
  }
})

test('org audit wrappers keep 403/402 failures local and map 402 audit errors to localized keys', async () => {
  const reloads = []
  globalThis.window = { location: { reload: () => { reloads.push('reload') } } }
  try {
    for (const [code, message] of [[403, 'NoAccess'], [402, 'feature not included in the current license']]) {
      for (const [name, call] of orgAuditCalls) {
        reset()
        orgScope.isGlobalAdmin = true
        orgScope.selectedOrgId = 2
        responseBody = { code, message, data: {} }
        await assert.rejects(call(), undefined, name)
        assert.deepEqual(toasts, [], name)
        assert.deepEqual(redirects, [], name)
        assert.deepEqual(reloads, [], name)
      }
    }
    reset()
    orgScope.isGlobalAdmin = true
    orgScope.selectedOrgId = 2
    responseBody = { code: 402, message: 'feature not included in the current license', data: {} }
    const featureError = await client.orgAuditConnList({ page: 1 }).catch(error => error)
    assert.equal(orgErrorKey(featureError, null), 'OrgErrorFeatureNotIncluded')
    reset()
    orgScope.isGlobalAdmin = true
    orgScope.selectedOrgId = 2
    responseBody = { code: 402, message: 'license expired', data: {} }
    const expiredError = await client.orgAuditFileList({ page: 1 }).catch(error => error)
    assert.equal(orgErrorKey(expiredError, null), 'OrgErrorLicenseExpired')
  } finally {
    delete globalThis.window
  }
})
