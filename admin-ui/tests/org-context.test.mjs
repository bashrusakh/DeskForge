import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import { createPinia, defineStore, setActivePinia } from 'pinia'
import {
  accessibleLandingRoute,
  authRedirectQuery,
  defaultLandingRoute,
  filterRouteRecords,
  isOrganizationsAdminRoute,
  isOrgRoute,
  isOrgRouteName,
  isSafeInternalPath,
  matchesOrgId,
  organizationGateStatus,
  organizationsManagementLocation,
  orgLocation,
  orgScopeQueryFor,
  orgScoped,
  parseOrgId,
  readAuthRedirect,
  routeRecordsForPrincipal,
  safeInternalRedirect,
  stripOrgQuery,
  OrgSelectionRequiredError,
} from '../src/utils/orgContext.ts'
import {
  ORG_ROLES,
  isOrgAdminRole,
  isValidOrgRole,
  normalizeOrgRole,
  orgRoleDisplayLabel,
  orgRoleHelpKey,
  orgRoleLabelKey,
} from '../src/utils/orgRoles.ts'
import { ORG_PERMISSION, ORG_PERMISSIONS, normalizeOrgPermissions } from '../src/utils/orgPermissions.ts'
import { useOrgStore } from '../src/store/org.ts'
import { useTagsStore } from '../src/store/tags.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')

test('parseOrgId accepts only positive safe integers and digit strings', () => {
  for (const value of [2, '2', '001', Number.MAX_SAFE_INTEGER, String(Number.MAX_SAFE_INTEGER)]) {
    assert.equal(parseOrgId(value) > 0, true, String(value))
  }
  for (const value of [0, -1, 1.5, NaN, Infinity, '', '0', '-1', '1.5', ' 2', '2a', '2 ', [2], ['2'], null, undefined, {}, true]) {
    assert.equal(parseOrgId(value), null, String(value))
  }
  assert.equal(parseOrgId(Number.MAX_SAFE_INTEGER + 1), null)
  assert.equal(parseOrgId('999999999999999999999999'), null)
})

test('orgScopeQueryFor injects org_id only for a selected global admin', () => {
  assert.deepEqual(orgScopeQueryFor(true, 2, { page: 3 }), { org_id: 2, page: 3 })
  assert.deepEqual(orgScopeQueryFor(true, '2', { org_id: 9, page: 1 }), { org_id: 2, page: 1 })
  for (const missing of [undefined, null, 0, -1, '2x', [2]]) {
    assert.throws(() => orgScopeQueryFor(true, missing), OrgSelectionRequiredError)
  }
  assert.deepEqual(orgScopeQueryFor(false, 2), {})
  assert.deepEqual(orgScopeQueryFor(false, 2, { org_id: 9, page: 4 }), { page: 4 })
  assert.deepEqual(orgScopeQueryFor(false, null), {})
})

test('stripOrgQuery preserves other query values without mutating the source', () => {
  const query = { org_id: '2', page: '3', tags: ['a', 'b'], empty: null }
  const stripped = stripOrgQuery(query)
  assert.deepEqual(stripped, { page: '3', tags: ['a', 'b'], empty: null })
  assert.equal('org_id' in stripped, false)
  assert.deepEqual(query, { org_id: '2', page: '3', tags: ['a', 'b'], empty: null })
  assert.deepEqual(stripOrgQuery({ org_id: '2' }), {})
  assert.deepEqual(stripOrgQuery(null), {})
})

test('orgLocation keeps org_id on org targets for global admin only', () => {
  assert.deepEqual(orgLocation('OrgUsers', true, 2, { page: 3, org_id: 9 }), {
    name: 'OrgUsers',
    query: { page: 3, org_id: 2 },
  })
  assert.deepEqual(orgLocation('OrgHome', true, null), { name: 'OrgHome', query: {} })
  assert.deepEqual(orgLocation('OrgUsers', false, 2, { org_id: 2, page: 1 }), {
    name: 'OrgUsers',
    query: { page: 1 },
  })
  assert.deepEqual(orgLocation('UserList', true, 2, { org_id: 2, page: 4 }), {
    name: 'UserList',
    query: { page: 4 },
  })
  assert.deepEqual(orgLocation('OrgUsers', true, 2, { org_id: 2, bad: { nested: true } }), {
    name: 'OrgUsers',
    query: { org_id: 2 },
  })
  assert.deepEqual(orgLocation('OrganizationList', true, 2, { page: 2, org_id: 2 }), {
    name: 'OrganizationList',
    query: { page: 2 },
  })
  assert.deepEqual(orgLocation('AdminOrganizations', true, 2), {
    name: 'AdminOrganizations',
    query: {},
  })
})

test('org route recognition covers names, meta and paths', () => {
  for (const name of ['OrgPortal', 'OrgHome', 'OrgUsers', 'OrgUserAdd', 'OrgUserEdit', 'OrgLicense', 'OrgAudit', 'OrgDevices', 'OrgDeviceGroups']) {
    assert.equal(isOrgRouteName(name), true, name)
    assert.equal(isOrgRoute({ name }), true, name)
  }
  assert.equal(isOrgRoute({ name: 'OrgHome', meta: { orgScoped: true } }), true)
  assert.equal(isOrgRoute({ name: 'Custom', meta: { orgScoped: true } }), true)
  assert.equal(isOrgRoute('/org'), true)
  assert.equal(isOrgRoute('/org/users?org_id=2'), true)
  assert.equal(isOrgRoute({ path: '/org/device-groups' }), true)
  assert.equal(orgScoped({ meta: { orgScoped: true } }), true)
  for (const value of ['/dashboard', '/organization', { name: 'UserList', path: '/admin/users' }, null, undefined]) {
    assert.equal(isOrgRoute(value), false, String(value))
  }
})

test('response identity checks reject mismatched or missing organization ids', () => {
  assert.equal(matchesOrgId({ id: 2 }, 2), true)
  assert.equal(matchesOrgId({ organization_id: 2 }, '2'), true)
  assert.equal(matchesOrgId({ id: 3 }, 2), false)
  assert.equal(matchesOrgId({}, 2), false)
  assert.equal(matchesOrgId({ id: 0 }, 0), false)
  assert.equal(matchesOrgId(null, 2), false)
})

test('route filtering removes the org subtree when the flag is off even for wildcard admin', () => {
  const orgRoot = {
    name: 'OrgPortal',
    path: '/org',
    meta: { title: 'Organization', orgScoped: true },
    children: [
      { name: 'OrgHome', path: '' },
      { name: 'OrgUsers', path: 'users' },
      { name: 'OrgUserAdd', path: 'users/add', meta: { hide: true } },
      { name: 'OrgUserEdit', path: 'users/edit/:id', meta: { hide: true } },
      { name: 'OrgLicense', path: 'license' },
    ],
  }
  const routes = [
    { name: 'Dashboard', path: '/dashboard', children: [{ name: 'DashboardHome', path: '' }] },
    { name: 'AdminUsers', path: '/admin/users', children: [{ name: 'UserList', path: '' }] },
    orgRoot,
    { name: 'MyProfile', path: '/my', children: [{ name: 'MyInfo', path: '/my/info' }, { name: 'MyPeer', path: '/my/devices' }] },
  ]
  const names = items => items.flatMap(item => item.children ? names(item.children) : [item.name])
  const wildcardOff = routeRecordsForPrincipal(routes, ['*'], false)
  assert.equal(wildcardOff.some(route => route.name === 'OrgPortal'), false)
  assert.equal(names(wildcardOff).some(name => name.startsWith('Org')), false)
  assert.ok(names(wildcardOff).includes('UserList'))
  assert.ok(names(wildcardOff).includes('MyInfo'))
  assert.equal(routes.some(route => route.name === 'OrgPortal'), true, 'source routes are not mutated')

  const wildcardOn = routeRecordsForPrincipal(routes, ['*'], true)
  assert.ok(wildcardOn.some(route => route.name === 'OrgPortal'))
  assert.ok(names(wildcardOn).includes('OrgUserAdd'))

  const orgAdminNames = [
    'MyTagList', 'MyAddressBookList', 'MyInfo', 'MyAddressBookCollection', 'MyPeer', 'MyShareRecordList', 'MyLoginLog',
    'OrgHome', 'OrgUsers', 'OrgUserAdd', 'OrgUserEdit', 'OrgLicense', 'OrgAudit', 'OrgDevices', 'OrgDeviceGroups',
  ]
  const orgAdminRoutes = routeRecordsForPrincipal(routes, orgAdminNames, true)
  const orgAdminNamesOut = names(orgAdminRoutes)
  assert.ok(orgAdminRoutes.some(route => route.name === 'OrgPortal'))
  assert.ok(orgAdminNamesOut.includes('OrgUserAdd'))
  assert.ok(orgAdminNamesOut.includes('OrgUserEdit'))
  assert.ok(orgAdminNamesOut.includes('OrgHome'))
  assert.equal(orgAdminNamesOut.includes('UserList'), false)
  assert.equal(orgAdminNamesOut.includes('DashboardHome'), false)

  const memberRoutes = routeRecordsForPrincipal(routes, ['MyInfo', 'MyPeer', 'MyTagList'], true)
  assert.equal(memberRoutes.some(route => route.name === 'OrgPortal'), false)
  assert.equal(names(memberRoutes).some(name => name.startsWith('Org')), false)
  assert.ok(names(memberRoutes).includes('MyInfo'))

  const explicitFlagOff = routeRecordsForPrincipal(routes, ['OrgHome', 'OrgUsers'], false)
  assert.deepEqual(names(explicitFlagOff), [])

  const partial = filterRouteRecords(routes, ['OrgUsers', 'OrgUserAdd'])
  assert.deepEqual(names(partial), ['OrgUsers', 'OrgUserAdd'])
})

test('organization administration routes are global, never org-scoped and stripped when the flag is off', () => {
  for (const value of [
    { name: 'AdminOrganizations', path: '/admin/organizations', meta: { organizationsAdmin: true } },
    { name: 'OrganizationList', path: '', meta: { organizationsAdmin: true } },
    '/admin/organizations',
    '/admin/organizations?page=2&page_size=20',
    { path: '/admin/organizations' },
    { meta: { organizationsAdmin: true } },
  ]) {
    assert.equal(isOrganizationsAdminRoute(value), true, JSON.stringify(value))
  }
  for (const value of ['/admin/users', '/org', '/org/users', { name: 'OrgHome', path: '/org' }, { name: 'UserList', path: '/admin/users' }, null, undefined, 4]) {
    assert.equal(isOrganizationsAdminRoute(value), false, String(value))
  }
  for (const route of [
    { name: 'AdminOrganizations', path: '/admin/organizations', meta: { organizationsAdmin: true } },
    { name: 'OrganizationList', path: '', meta: { organizationsAdmin: true } },
    { path: '/admin/organizations?page=1' },
  ]) {
    assert.equal(isOrgRoute(route), false)
  }

  const routes = [
    { name: 'AdminUsers', path: '/admin/users', children: [{ name: 'UserList', path: '' }] },
    {
      name: 'AdminOrganizations',
      path: '/admin/organizations',
      meta: { title: 'OrganizationManagement', organizationsAdmin: true },
      children: [{ name: 'OrganizationList', path: '', meta: { title: 'OrganizationManagement', organizationsAdmin: true } }],
    },
  ]
  const allNames = items => items.flatMap(item => item.children ? [item.name, ...allNames(item.children)] : [item.name])
  const flagOffWildcard = routeRecordsForPrincipal(routes, ['*'], false)
  assert.equal(allNames(flagOffWildcard).includes('AdminOrganizations'), false)
  assert.equal(allNames(flagOffWildcard).includes('OrganizationList'), false)
  assert.ok(allNames(flagOffWildcard).includes('UserList'))
  const flagOnWildcard = routeRecordsForPrincipal(routes, ['*'], true)
  assert.ok(allNames(flagOnWildcard).includes('AdminOrganizations'))
  assert.ok(allNames(flagOnWildcard).includes('OrganizationList'))
  const nonAdmin = routeRecordsForPrincipal(routes, ['UserList', 'MyInfo'], true)
  assert.equal(allNames(nonAdmin).includes('AdminOrganizations'), false)
  assert.equal(allNames(nonAdmin).includes('OrganizationList'), false)
  const explicitFlagOff = routeRecordsForPrincipal(routes, ['AdminOrganizations', 'OrganizationList'], false)
  assert.deepEqual(allNames(explicitFlagOff), [])
  assert.equal(routes.some(route => route.name === 'AdminOrganizations'), true, 'source routes are not mutated')
})

test('organization gate status distinguishes enabled, known-disabled and unknown ids', () => {
  const organizations = [
    { id: 2, name: 'Enabled', status: 1 },
    { id: 3, name: 'Disabled', status: 0 },
    { id: 4, name: 'No status' },
    { id: '5', name: 'String id', status: 1 },
    { id: 6, name: 'Disabled duplicate', status: 0 },
    { id: 6, name: 'Enabled duplicate', status: 1 },
  ]
  assert.equal(organizationGateStatus(organizations, 2), 'enabled')
  assert.equal(organizationGateStatus(organizations, '2'), 'enabled')
  assert.equal(organizationGateStatus(organizations, 3), 'disabled')
  assert.equal(organizationGateStatus(organizations, 4), 'disabled')
  assert.equal(organizationGateStatus(organizations, 5), 'enabled')
  assert.equal(organizationGateStatus(organizations, 6), 'enabled')
  for (const missing of [0, -1, 'abc', null, undefined, 7]) {
    assert.equal(organizationGateStatus(organizations, missing), 'unknown', String(missing))
  }
  assert.equal(organizationGateStatus(null, 2), 'unknown')
  assert.equal(organizationGateStatus([], 2), 'unknown')
})

test('organization management location stays closed until both routes and access exist', () => {
  const location = organizationsManagementLocation(true, true, true)
  assert.deepEqual(location, { name: 'OrganizationList' })
  assert.equal('org_id' in location, false)
  assert.equal(organizationsManagementLocation(false, true, true), null)
  assert.equal(organizationsManagementLocation(true, false, true), null)
  assert.equal(organizationsManagementLocation(true, true, false), null)

  const router = src('router/index.ts')
  assert.match(router, /path: '\/admin\/organizations'/)
  assert.match(router, /name: 'AdminOrganizations'/)
  assert.match(router, /organizationsAdmin: true/)
  assert.match(router, /name: 'OrganizationList'/)
  assert.match(router, /@\/views\/organizations\/index\.vue/)
})

test('org context sync retains every organization and gate links known disabled orgs', () => {
  const sync = src('views/org/composables/useOrgContextSync.ts')
  assert.match(sync, /current\.setOrganizations\(all\)/)
  assert.doesNotMatch(sync, /setOrganizations\(all\.filter/)
  assert.match(sync, /organizationGateStatus\(orgStore\.organizations, parsedOrgId\)/)
  assert.match(sync, /status === 'disabled' \? 'OrgContextDisabledHelp' : 'OrgContextInvalidHelp'/)
  assert.match(sync, /OrgContextForbiddenHelp/)
  assert.match(sync, /if \(!force && organizationsRequest\?\.identity === identity\)/)
  assert.match(sync, /if \(force\) organizationsGeneration \+= 1/)
  assert.match(sync, /generation !== organizationsGeneration/)

  const gate = src('views/org/components/OrgContextState.vue')
  assert.match(gate, /organizationsManagementLocation\(/)
  assert.match(gate, /router\.hasRoute\('AdminOrganizations'\)/)
  assert.match(gate, /router\.hasRoute\('OrganizationList'\)/)
  assert.match(gate, /canAccessRoute\(userStore\.route_names, 'AdminOrganizations'\)/)
  assert.match(gate, /router\.hasRoute\('AdminOrganizations'\),\s*router\.hasRoute\('OrganizationList'\),\s*canAccessRoute/)
  assert.match(gate, /orgStore\.contextError !== 'OrgContextDisabledHelp'/)
  assert.match(gate, /T\('OrgContextManageOrganizations'\)/)
  assert.match(gate, /v-if="managementLocation"/)
  assert.doesNotMatch(gate, /org_id/)

  const control = src('views/org/components/OrgContextControl.vue')
  assert.match(control, /orgStore\.enabledOrganizations/)
  assert.match(control, /orgStore\.isOrgPrincipal/)
  assert.doesNotMatch(control, /orgStore\.isOrgAdmin/)
  assert.match(sync, /orgStore\.isOrgPrincipal/)
  assert.doesNotMatch(sync, /isOrgAdmin|orgRole === 'org_admin'/)
  assert.doesNotMatch(src('utils/orgContext.ts'), /orgRole === 'org_admin|orgRole\s*===/)
})

test('permission parser keeps canonical known permissions only', () => {
  assert.deepEqual([...ORG_PERMISSIONS].length, 15)
  assert.deepEqual(normalizeOrgPermissions([
    'org.read', 'org.roles.assign', 'org.unknown', '', 4, null, 'org.read', 'org.audit.read',
  ]), ['org.read', 'org.roles.assign', 'org.audit.read'])
  assert.deepEqual(normalizeOrgPermissions(undefined), [])
  assert.deepEqual(normalizeOrgPermissions('org.read'), [])
})

test('org principal predicate excludes org_member and empty permission roles', () => {
  const pinia = createPinia()
  setActivePinia(pinia)
  const org = useOrgStore(pinia)
  for (const orgRole of ['org_member', 'org_unknown']) {
    org.applyPrincipal({
      role: 'self-service', organizations_enabled: true, organization_id: 7, org_role: orgRole,
      org_permissions: orgRole === 'org_unknown' ? ['org.read'] : [],
    })
    assert.equal(org.isOrgPrincipal, false, orgRole)
    assert.equal(org.contextOrgId, null, orgRole)
    assert.equal(org.requestOrgId, null, orgRole)
  }
  org.applyPrincipal({
    role: 'self-service', organizations_enabled: true, organization_id: 7,
    org_role: 'org_operator', org_permissions: [],
  })
  assert.equal(org.isOrgPrincipal, false, 'empty org_permissions')
  assert.equal(org.contextOrgId, null)
  assert.equal(org.requestOrgId, null)
  for (const orgRole of ['org_admin', 'org_operator', 'org_auditor']) {
    org.applyPrincipal({
      role: 'self-service', organizations_enabled: true, organization_id: 7,
      org_role: orgRole, org_permissions: ['org.read'],
    })
    assert.equal(org.isOrgPrincipal, true, orgRole)
    assert.equal(org.contextOrgId, 7, orgRole)
    assert.equal(org.requestOrgId, null, orgRole)
  }
})

test('org context sync never loads org context for org_member and loads it for an org principal', async () => {
  const pinia = createPinia()
  setActivePinia(pinia)
  const orgStore = useOrgStore(pinia)
  const route = { fullPath: '/my/info', path: '/my/info', query: {}, hash: '' }
  const userStore = {
    organizations_enabled: true,
    role: 'self-service',
    organization_id: 7,
    org_role: 'org_member',
    org_permissions: [],
    org_assignable_roles: [],
  }
  const calls = []
  const replaced = []
  const ctx = vm.createContext({
    watch: () => {},
    onScopeDispose: () => {},
    useRoute: () => route,
    useRouter: () => ({
      replace: async target => { replaced.push(target) },
      push: async target => { replaced.push(target) },
    }),
    useUserStore: () => userStore,
    useOrgStore: () => orgStore,
    orgCurrent: async () => {
      calls.push('orgCurrent')
      return { data: { id: 7, name: 'Org Seven' } }
    },
    organizationList: async () => {
      calls.push('organizationList')
      return { data: { list: [], total: 0 } }
    },
    getToken: () => 'session-token',
    isOrgRoute,
    matchesOrgId,
    organizationGateStatus,
    parseOrgId,
    stripOrgQuery,
    ORG_PERMISSION,
    loadOrgLicense: async () => { calls.push('loadOrgLicense') },
  })
  const source = new Bun.Transpiler({ loader: 'ts' })
    .transformSync(
      src('views/org/composables/useOrgContextSync.ts')
        .replace(/^import .*$/gm, ''),
    )
    .replace(/\bexport\s+/g, '')
  const useOrgContextSync = vm.runInContext(source + '\nuseOrgContextSync', ctx)
  const { syncOrgContext } = useOrgContextSync()

  await syncOrgContext()
  assert.deepEqual(calls, [])
  assert.equal(orgStore.isOrgPrincipal, false)
  assert.equal(orgStore.contextState, 'idle')

  route.fullPath = '/org/users'
  route.path = '/org/users'
  await syncOrgContext()
  assert.deepEqual(calls, [])
  assert.deepEqual(replaced, ['/404'])

  Object.assign(userStore, {
    org_role: 'org_operator',
    org_permissions: ['org.read', 'org.users.read', 'org.devices.read'],
    org_assignable_roles: [],
  })
  replaced.length = 0
  await syncOrgContext()
  assert.deepEqual(calls, ['orgCurrent'])
  assert.equal(orgStore.isOrgPrincipal, true)
  assert.equal(orgStore.selectedOrgId, 7)
  assert.equal(orgStore.contextState, 'ready')
  assert.equal(orgStore.currentOrg?.name, 'Org Seven')
})

test('route store applies the flag, includes hidden org routes and resets identity routes cleanly', () => {
  const orgRoutes = [
    { name: 'Dashboard', path: '/dashboard', children: [{ name: 'DashboardHome', path: '', meta: { keepAlive: true } }] },
    {
      name: 'OrgPortal',
      path: '/org',
      meta: { title: 'Organization', orgScoped: true },
      children: [
        { name: 'OrgHome', path: '', meta: { title: 'OrgHome', orgScoped: true } },
        { name: 'OrgUsers', path: 'users', meta: { title: 'OrgUsers', orgScoped: true } },
        { name: 'OrgUserAdd', path: 'users/add', meta: { title: 'OrgUserAdd', hide: true, activeMenu: 'OrgUsers', orgScoped: true } },
        { name: 'OrgUserEdit', path: 'users/edit/:id', meta: { title: 'OrgUserEdit', hide: true, activeMenu: 'OrgUsers', orgScoped: true } },
        { name: 'OrgLicense', path: 'license', meta: { title: 'OrgLicense', orgScoped: true } },
      ],
    },
    {
      name: 'AdminOrganizations',
      path: '/admin/organizations',
      meta: { title: 'OrganizationManagement', icon: 'OfficeBuilding', organizationsAdmin: true },
      children: [
        { name: 'OrganizationList', path: '', meta: { title: 'OrganizationManagement', organizationsAdmin: true } },
      ],
    },
    { name: 'MyProfile', path: '/my', children: [{ name: 'MyInfo', path: '/my/info', meta: { title: 'MyInfo' } }] },
  ]
  const lastRoutes = [{ path: '/:catchAll(.*)', redirect: '/404', meta: { hide: true } }]
  const live = new Map()
  const added = []
  const removed = []
  const router = {
    addRoute: route => {
      const key = route.name ?? route.path
      added.push(key)
      live.set(key, route)
      return () => {
        removed.push(key)
        live.delete(key)
      }
    },
  }
  const pinia = createPinia()
  const ctx = vm.createContext({
    defineStore,
    asyncRoutes: orgRoutes,
    lastRoutes,
    router,
    routeRecordsForPrincipal,
  })
  const source = new Bun.Transpiler({ loader: 'ts' })
    .transformSync(src('store/router.ts').replace(/^import .*$/gm, '').split('if (import.meta.hot)')[0])
    .replace(/export const /g, 'const ')
  const useRouteStore = vm.runInContext(source + '\nuseRouteStore', ctx)
  const store = useRouteStore(pinia)

  store.addRoutes(['*'], { organizationsEnabled: false })
  assert.ok(live.has('Dashboard'))
  assert.equal(live.has('OrgPortal'), false)
  assert.equal(live.has('AdminOrganizations'), false)
  assert.equal(store.keepAlive.includes('DashboardHome'), true)

  store.addRoutes(['*'], { organizationsEnabled: true })
  assert.ok(live.has('OrgPortal'))
  assert.ok(live.has('AdminOrganizations'))
  assert.ok(store.routes.some(route => route.name === 'AdminOrganizations'))
  assert.equal(added.filter(key => key === 'Dashboard').length, 2, 'previous dynamic routes were removed before reading')
  assert.equal(removed.includes('Dashboard'), true)
  assert.equal(store.routes.some(route => route.name === 'OrgPortal'), true)

  const orgAdminNames = ['MyInfo', 'OrgHome', 'OrgUsers', 'OrgUserAdd', 'OrgUserEdit', 'OrgLicense']
  store.addRoutes(orgAdminNames, { organizationsEnabled: true })
  assert.ok(live.has('OrgPortal'))
  assert.equal(live.has('AdminOrganizations'), false)
  assert.equal(live.has('Dashboard'), false)
  assert.ok(live.get('OrgPortal').children.some(route => route.name === 'OrgUserAdd'))
  assert.ok(live.get('OrgPortal').children.some(route => route.name === 'OrgUserEdit'))
  const orgRoute = store.routes.find(route => route.name === 'OrgPortal')
  assert.equal(orgRoute.children.some(route => route.name === 'OrgUserAdd'), true)

  store.addRoutes(['MyInfo'], { organizationsEnabled: true })
  assert.equal(live.has('OrgPortal'), false, 'identity change rebuild removes org routes')
  assert.equal(live.has('MyProfile'), true)

  store.addRoutes(orgAdminNames, { organizationsEnabled: true })
  assert.ok(live.has('OrgPortal'))
  store.resetRoutes()
  assert.equal(live.size, 0)
  assert.equal(store.routes.length, 0)
  assert.equal(store.keepAlive.length, 0)

  store.addRoutes(['*'], { organizationsEnabled: false })
  assert.equal(live.has('OrgPortal'), false)
})

test('defaultLandingRoute follows the principal route matrix and safe explicit redirects', () => {
  const orgAdmin = {
    role: 'self-service',
    orgRole: 'org_admin',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'OrgHome', 'OrgUsers', 'OrgDevices', 'OrgDeviceGroups', 'OrgAudit', 'OrgLicense'],
  }
  const orgOperator = {
    role: 'self-service',
    orgRole: 'org_operator',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'OrgHome', 'OrgUsers', 'OrgLicense', 'OrgDevices', 'OrgDeviceGroups'],
  }
  const orgAuditor = {
    role: 'self-service',
    orgRole: 'org_auditor',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'OrgHome', 'OrgUsers', 'OrgLicense', 'OrgAudit', 'OrgDevices', 'OrgDeviceGroups'],
  }
  const member = {
    role: 'self-service',
    orgRole: 'org_member',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'MyPeer'],
  }
  assert.equal(defaultLandingRoute(orgAdmin, '/org/users?org_id=2'), '/org/users?org_id=2')
  assert.equal(defaultLandingRoute(member, '/my/devices?from=login'), '/my/devices?from=login')
  assert.equal(defaultLandingRoute(orgAdmin, '//evil.example'), '/org')
  assert.equal(defaultLandingRoute(orgAdmin, '/login?redirect=/org'), '/org')
  assert.equal(defaultLandingRoute(orgAdmin), '/org')
  assert.equal(defaultLandingRoute(orgOperator), '/org')
  assert.equal(defaultLandingRoute(orgAuditor), '/org')
  assert.equal(defaultLandingRoute(member), '/my/info')
  assert.equal(defaultLandingRoute({ ...orgAdmin, routeNames: ['MyInfo'] }), '/my/info')
  assert.equal(defaultLandingRoute({ ...orgAdmin, routeNames: [] }), '/dashboard')
  for (const [routeNames, expected] of [
    [['MyInfo', 'OrgLicense', 'OrgAudit', 'OrgDeviceGroups', 'OrgDevices', 'OrgUsers'], '/org/users'],
    [['MyInfo', 'OrgLicense', 'OrgAudit', 'OrgDeviceGroups', 'OrgDevices'], '/org/devices'],
    [['MyInfo', 'OrgLicense', 'OrgAudit', 'OrgDeviceGroups'], '/org/device-groups'],
    [['MyInfo', 'OrgLicense', 'OrgAudit'], '/org/audit'],
    [['MyInfo', 'OrgLicense'], '/org/license'],
  ]) {
    assert.equal(defaultLandingRoute({ ...orgOperator, routeNames }), expected, routeNames.join(','))
  }
  assert.equal(defaultLandingRoute({ role: 'admin', organizationsEnabled: true, routeNames: ['*'] }), '/dashboard')
  assert.equal(defaultLandingRoute({ role: 'operator', organizationsEnabled: true, routeNames: ['MyInfo', 'DashboardHome'] }), '/dashboard')
  assert.equal(defaultLandingRoute({ role: 'auditor', organizationsEnabled: true, routeNames: ['MyInfo', 'DashboardHome'] }), '/dashboard')
  assert.equal(defaultLandingRoute({ ...orgAdmin, organizationsEnabled: false }), '/dashboard')
  assert.equal(defaultLandingRoute({ role: 'self-service', organizationsEnabled: false, routeNames: ['MyInfo', 'OrgHome'] }), '/dashboard')
})

test('accessibleLandingRoute keeps tag fallback on a permitted route for every principal', () => {
  const flagOffSelfService = {
    role: 'self-service',
    organizationsEnabled: false,
    routeNames: ['MyTagList', 'MyAddressBookList', 'MyInfo', 'MyPeer', 'MyLoginLog'],
  }
  assert.equal(accessibleLandingRoute(flagOffSelfService), '/my/info')
  assert.equal(accessibleLandingRoute({ ...flagOffSelfService, routeNames: ['MyInfo', 'OrgHome'] }), '/my/info')
  assert.equal(accessibleLandingRoute({
    role: 'self-service',
    orgRole: 'org_admin',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'OrgHome', 'OrgUsers'],
  }), '/org')
  assert.equal(accessibleLandingRoute({
    role: 'self-service',
    orgRole: 'org_member',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'MyPeer'],
  }), '/my/info')
  assert.equal(accessibleLandingRoute({
    role: 'self-service',
    orgRole: 'org_operator',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'OrgUsers', 'OrgLicense'],
  }), '/org/users')
  assert.equal(accessibleLandingRoute({
    role: 'self-service',
    orgRole: 'org_auditor',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'OrgLicense'],
  }), '/org/license')
  assert.equal(accessibleLandingRoute({
    role: 'self-service',
    orgRole: 'org_admin',
    organizationsEnabled: true,
    routeNames: ['OrgHome', 'MyInfo'],
  }), '/org')
  assert.equal(accessibleLandingRoute({ role: 'admin', organizationsEnabled: true, routeNames: ['*'] }), '/dashboard')
  assert.equal(accessibleLandingRoute({ role: 'admin', organizationsEnabled: false, routeNames: ['*'] }), '/dashboard')
  assert.equal(accessibleLandingRoute({
    role: 'operator',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'DashboardHome', 'Peer'],
  }), '/dashboard')
  assert.equal(accessibleLandingRoute({
    role: 'auditor',
    organizationsEnabled: true,
    routeNames: ['MyInfo', 'DashboardHome', 'LoginLog'],
  }), '/dashboard')
  assert.equal(accessibleLandingRoute({
    role: 'self-service',
    orgRole: 'org_admin',
    organizationsEnabled: false,
    routeNames: ['MyInfo'],
  }), '/my/info')
  assert.equal(accessibleLandingRoute({
    role: 'self-service',
    orgRole: 'org_admin',
    organizationsEnabled: false,
    routeNames: ['OrgHome', 'MyInfo'],
  }), '/my/info')
})

test('safe redirect validation preserves fullPath and query while rejecting loops and external paths', () => {
  assert.equal(isSafeInternalPath('/org/users?org_id=2'), true)
  assert.equal(isSafeInternalPath('/dashboard?tab=1#top'), true)
  assert.equal(safeInternalRedirect('/my/info'), '/my/info')
  for (const bad of ['', 'login', 'http://example.test/', '//evil.test/path', '/\\evil', '/login', '/login?redirect=/org', '/login/extra', '/register', '/register?x=1', '/oauth/code', '/oauth', '/org\n/users', null, undefined, 2]) {
    assert.equal(safeInternalRedirect(bad), null, String(bad))
  }
  assert.equal(readAuthRedirect({ redirect: '/org/users?org_id=2' }), '/org/users?org_id=2')
  assert.equal(readAuthRedirect({ redirect: ['/org', '/dashboard'] }), null)
  assert.equal(readAuthRedirect({ redirect: '//evil.test' }), null)
  assert.equal(readAuthRedirect(null), null)
  assert.deepEqual(authRedirectQuery('/org/users?org_id=2'), { redirect: '/org/users?org_id=2' })
  assert.deepEqual(authRedirectQuery('/login?redirect=/org'), {})
})

test('organization roles fail closed and map labels and help keys', () => {
  assert.deepEqual([...ORG_ROLES], ['org_admin', 'org_operator', 'org_auditor', 'org_member'])
  for (const valid of ['org_admin', 'org_operator', 'org_auditor', 'org_member']) {
    assert.equal(isValidOrgRole(valid), true)
  }
  assert.equal(isValidOrgRole('admin'), false)
  for (const unknown of [undefined, null, '', 'Admin', 'owner', 'constructor']) {
    assert.equal(isValidOrgRole(unknown), false)
    assert.equal(normalizeOrgRole(unknown), 'org_member')
    assert.equal(orgRoleLabelKey(unknown), null)
    assert.equal(orgRoleHelpKey(unknown), null)
    assert.equal(isOrgAdminRole(unknown), false)
  }
  assert.equal(orgRoleLabelKey('org_admin'), 'OrgRoleAdmin')
  assert.equal(orgRoleLabelKey('org_operator'), 'OrgRoleOperator')
  assert.equal(orgRoleLabelKey('org_auditor'), 'OrgRoleAuditor')
  assert.equal(orgRoleLabelKey('org_member'), 'OrgRoleMember')
  assert.equal(orgRoleHelpKey('org_admin'), 'OrgRoleAdminHelp')
  assert.equal(orgRoleHelpKey('org_operator'), 'OrgRoleOperatorHelp')
  assert.equal(orgRoleHelpKey('org_auditor'), 'OrgRoleAuditorHelp')
  assert.equal(orgRoleHelpKey('org_member'), 'OrgRoleMemberHelp')
  assert.equal(isOrgAdminRole('org_admin'), true)
  assert.equal(isOrgAdminRole('org_operator'), false)
  assert.equal(isOrgAdminRole('org_auditor'), false)
  const keyTr = key => key
  assert.equal(orgRoleDisplayLabel('org_operator', keyTr), 'OrgRoleOperator')
  assert.equal(orgRoleDisplayLabel('owner', keyTr), 'owner')
  assert.equal(orgRoleDisplayLabel('constructor', keyTr), 'constructor')
  assert.equal(orgRoleDisplayLabel(undefined, keyTr), 'OrgRoleUnknown')
})

test('tags store fullPath/query and clear org tags on switch or reset', () => {
  const pinia = createPinia()
  setActivePinia(pinia)
  const tags = useTagsStore(pinia)
  const sourceQuery = { org_id: '2', page: ['1', '2'] }
  tags.addTag({
    name: 'OrgUsers',
    fullPath: '/org/users?org_id=2&page=1',
    query: sourceQuery,
    meta: { title: 'OrgUsers', keepAlive: true },
  })
  assert.equal(tags.tags.length, 1)
  assert.equal(tags.tags[0].fullPath, '/org/users?org_id=2&page=1')
  assert.deepEqual(tags.tags[0].query, { org_id: '2', page: ['1', '2'] })
  assert.deepEqual(tags.cached, ['OrgUsers'])
  sourceQuery.page.push('3')
  assert.deepEqual(tags.tags[0].query, { org_id: '2', page: ['1', '2'] }, 'query is copied')

  tags.addTag({
    name: 'OrgUsers',
    fullPath: '/org/users?org_id=2&page=2',
    query: { org_id: '2', page: '2' },
    meta: { title: 'OrgUsers' },
  })
  assert.equal(tags.tags.length, 1)
  assert.equal(tags.tags[0].fullPath, '/org/users?org_id=2&page=2')
  assert.deepEqual(tags.tags[0].query, { org_id: '2', page: '2' })

  tags.addTag({ name: 'UserList', fullPath: '/admin/users?page=3', query: { page: '3' }, meta: { title: 'Users' } })
  assert.equal(tags.tags.length, 2)
  tags.clearOrgTags()
  assert.deepEqual(tags.tags.map(tag => tag.name), ['UserList'])
  assert.deepEqual(tags.cached, [])

  tags.addTag({
    name: 'OrgHome',
    fullPath: '/org?org_id=2',
    query: { org_id: '2' },
    meta: { title: 'OrgHome', keepAlive: true },
  })
  tags.resetTags()
  assert.deepEqual(tags.tags, [])
  assert.deepEqual(tags.cached, [])

  const view = src('layout/components/tags/index.vue')
  assert.match(view, /safeInternalRedirect\(tag\.fullPath\)/)
  assert.match(view, /orgLocation\(tag\.name, orgStore\.isGlobalAdmin, orgStore\.selectedOrgId, tag\.query\)/)
  assert.match(view, /accessibleLandingRoute\(principal\(\)\)/)
  assert.equal((view.match(/accessibleLandingRoute\(principal\(\)\)/g) || []).length, 3)
  assert.doesNotMatch(view, /defaultLandingRoute/)
  assert.match(view, /void router\.push\(tagTarget\(tag\)\)/)
  assert.doesNotMatch(view, /router\.push\(\{\s*name:\s*tag\.name/)
})

test('org context control uses unique switcher ids and the gate does not duplicate it', () => {
  const control = src('views/org/components/OrgContextControl.vue')
  const gate = src('views/org/components/OrgContextState.vue')
  assert.doesNotMatch(gate, /OrgContextControl|org-context-control|org-context-state__switcher/)
  assert.match(control, /<script lang="ts">[\s\S]*?let switcherSequence = 0[\s\S]*?org-context-switcher-\$\{\+\+switcherSequence\}[\s\S]*?<\/script>\s*<script setup lang="ts">/)
  assert.match(control, /const switcherId = nextSwitcherId\(\)/)
  assert.match(control, /:for="switcherId"/)
  assert.match(control, /:id="switcherId"/)
  assert.match(control, /:aria-label="T\('OrgSwitcherLabel'\)"/)
})
