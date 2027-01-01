import test from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'
import { useOrgStore } from '../src/store/org.ts'
import { useTagsStore } from '../src/store/tags.ts'

const dashboard = {
  organization_id: 2,
  total_users: 3,
  enabled_users: 2,
  disabled_users: 1,
  total_groups: 2,
  total_device_groups: 1,
  total_devices: 4,
}
const license = {
  profile: 'self_hosted',
  enforced: true,
  state: 'expired',
  state_reason: 'license_expired',
  pro: false,
  features: [],
  denied_features: [],
  quotas: {},
  usage: {},
  over_quota: [],
  expires_at: 1,
  grace_until: 0,
  warnings: [],
  grace_period_seconds: 60,
  now: 2,
  seat_limit: 0,
  seats_used: 3,
}

const fresh = () => {
  const pinia = createPinia()
  setActivePinia(pinia)
  return { pinia, org: useOrgStore(pinia), tags: useTagsStore(pinia) }
}

test('org store initializes its full U1 state and getters', () => {
  const { org } = fresh()
  assert.equal(org.$id, 'org')
  assert.equal(org.organizationsEnabled, false)
  assert.equal(org.selectedOrgId, null)
  assert.equal(org.currentOrg, null)
  assert.equal(org.contextState, 'idle')
  assert.equal(org.contextError, '')
  assert.equal(org.contextEpoch, 0)
  assert.deepEqual(org.organizations, [])
  assert.equal(org.organizationsLoading, false)
  assert.equal(org.organizationsError, '')
  assert.equal(org.dashboard, null)
  assert.equal(org.dashboardLoading, false)
  assert.equal(org.dashboardError, '')
  assert.equal(org.dashboardLoadedAt, 0)
  assert.equal(org.dashboardStale, false)
  assert.equal(org.license, null)
  assert.equal(org.licenseLoading, false)
  assert.equal(org.licenseError, '')
  assert.equal(org.licenseLoadedAt, 0)
  assert.equal(org.licenseStale, false)
  assert.equal(org.isGlobalAdmin, false)
  assert.equal(org.isOrgAdmin, false)
  assert.equal(org.contextOrgId, null)
  assert.equal(org.requestOrgId, null)
  assert.equal(org.mutationBlockedByLicense, false)
})

test('principal mirroring distinguishes org_admin, member and global admin', () => {
  const { org } = fresh()
  org.applyPrincipal({
    role: 'self-service',
    organization_id: 7,
    org_role: 'org_admin',
    organizations_enabled: true,
  })
  assert.equal(org.organizationsEnabled, true)
  assert.equal(org.isOrgAdmin, true)
  assert.equal(org.isGlobalAdmin, false)
  assert.equal(org.selectedOrgId, 7)
  assert.equal(org.contextOrgId, 7)
  assert.equal(org.requestOrgId, null)

  org.applyPrincipal({
    role: 'self-service',
    organization_id: 7,
    org_role: 'org_member',
    organizations_enabled: true,
  })
  assert.equal(org.isOrgAdmin, false)
  assert.equal(org.contextOrgId, null)
  assert.equal(org.requestOrgId, null)
  assert.equal(org.selectedOrgId, null)

  org.applyPrincipal({ role: 'admin', organizations_enabled: true })
  assert.equal(org.isGlobalAdmin, true)
  assert.equal(org.contextOrgId, null)
  assert.equal(org.requestOrgId, null)
  org.setSelectedOrgId(11)
  assert.equal(org.selectedOrgId, 11)
  assert.equal(org.contextOrgId, 11)
  assert.equal(org.requestOrgId, 11)

  org.applyPrincipal({ role: 'operator', organizations_enabled: true })
  assert.equal(org.isGlobalAdmin, false)
  assert.equal(org.contextOrgId, null)
  assert.equal(org.requestOrgId, null)

  org.applyPrincipal({
    role: 'self-service',
    organization_id: 0,
    org_role: 'org_admin',
    organizations_enabled: true,
  })
  assert.equal(org.isOrgAdmin, true)
  assert.equal(org.contextOrgId, null)
  assert.equal(org.requestOrgId, null)
})

test('selection changes clear org caches, tags and epoch but keep the global org list', () => {
  const { org, tags } = fresh()
  org.applyPrincipal({ role: 'admin', organizations_enabled: true })
  org.setOrganizations([{ id: 2, name: 'A', status: 1 }, { id: 3, name: 'B', status: 1 }])
  org.setSelectedOrgId(2)
  org.setCurrentOrg({ id: 2, name: 'A' })
  org.setDashboardCache(dashboard, 123)
  org.setLicenseCache(license, 456)
  org.setContextState('ready')
  org.setContextError('')
  tags.addTag({ name: 'OrgUsers', fullPath: '/org/users?org_id=2', query: { org_id: '2' }, meta: { title: 'OrgUsers' } })
  tags.addTag({ name: 'UserList', fullPath: '/admin/users?page=2', query: { page: '2' }, meta: { title: 'Users' } })
  const epoch = org.contextEpoch

  assert.equal(org.setSelection(2), false)
  assert.equal(org.contextEpoch, epoch)
  assert.equal(org.setSelection(3), true)
  assert.equal(org.selectedOrgId, 3)
  assert.equal(org.contextEpoch, epoch + 1)
  assert.equal(org.currentOrg, null)
  assert.equal(org.dashboard, null)
  assert.equal(org.dashboardLoadedAt, 0)
  assert.equal(org.license, null)
  assert.equal(org.licenseLoadedAt, 0)
  assert.equal(org.contextState, 'idle')
  assert.equal(org.contextError, '')
  assert.deepEqual(org.organizations.map(entry => entry.id), [2, 3])
  assert.deepEqual(tags.tags.map(tag => tag.name), ['UserList'])

  assert.equal(org.setSelection(0), true)
  assert.equal(org.selectedOrgId, null)
  assert.equal(org.contextEpoch, epoch + 2)
})

test('cache helpers track loading, error, loadedAt and mutation invalidation', () => {
  const { org } = fresh()
  org.invalidateDashboard()
  org.invalidateLicense()
  assert.equal(org.dashboardStale, true)
  assert.equal(org.licenseStale, true)

  org.setDashboardCache(dashboard, 1000)
  assert.equal(org.dashboard?.total_users, 3)
  assert.equal(org.dashboardLoadedAt, 1000)
  assert.equal(org.dashboardStale, false)
  assert.equal(org.dashboardError, '')
  org.invalidateDashboard()
  assert.equal(org.dashboardStale, true)
  assert.equal(org.dashboard?.total_users, 3, 'invalidation keeps cached data for refresh')

  org.setLicenseCache(license, 2000)
  assert.equal(org.licenseLoadedAt, 2000)
  assert.equal(org.licenseStale, false)
  org.invalidateMutationCaches()
  assert.equal(org.dashboardStale, true)
  assert.equal(org.licenseStale, true)

  org.setDashboardLoading(true)
  org.setDashboardError('OrgContextErrorHelp')
  org.setLicenseLoading(true)
  org.setLicenseError('OrgContextErrorHelp')
  assert.equal(org.dashboardLoading, true)
  assert.equal(org.dashboardError, 'OrgContextErrorHelp')
  assert.equal(org.licenseLoading, true)
  assert.equal(org.licenseError, 'OrgContextErrorHelp')

  org.clearOrgCaches()
  assert.equal(org.currentOrg, null)
  assert.equal(org.dashboard, null)
  assert.equal(org.dashboardLoading, false)
  assert.equal(org.dashboardError, '')
  assert.equal(org.license, null)
  assert.equal(org.licenseLoading, false)
  assert.equal(org.licenseError, '')
})

test('license expiry derivation stays informational', () => {
  const { org } = fresh()
  org.setLicenseCache({ ...license, enforced: true, state: 'expired' })
  assert.equal(org.mutationBlockedByLicense, true)
  org.setLicenseCache({ ...license, enforced: true, state: 'grace' })
  assert.equal(org.mutationBlockedByLicense, false)
  org.setLicenseCache({ ...license, enforced: false, state: 'expired' })
  assert.equal(org.mutationBlockedByLicense, false)
  org.setLicenseCache(null)
  assert.equal(org.mutationBlockedByLicense, false)
})

test('organization list retains disabled entries while the switcher getter filters enabled ones', () => {
  const { org } = fresh()
  const organizations = [
    { id: 2, name: 'Enabled', status: 1 },
    { id: 3, name: 'Disabled', status: 0 },
    { id: 4, name: 'Second enabled', status: 1 },
    { id: 'malformed', name: 'Malformed id', status: 1 },
    { id: 5, name: 'Missing status' },
  ]
  org.setOrganizations(organizations)
  assert.equal(org.organizationsLoaded, true)
  assert.deepEqual(org.organizations.map(entry => entry.id), [2, 3, 4, 'malformed', 5])
  assert.deepEqual(org.enabledOrganizations.map(entry => entry.id), [2, 4])
  assert.equal(org.organizations.find(entry => entry.id === 3)?.status, 0)
  org.clearOrganizations()
  assert.deepEqual(org.organizations, [])
  assert.deepEqual(org.enabledOrganizations, [])
})

test('organization snapshots update metadata, switcher cache and clear disabled or deleted selections', () => {
  const { org, tags } = fresh()
  org.applyPrincipal({ role: 'admin', organizations_enabled: true })
  org.setOrganizations([
    { id: 2, name: 'Two', seat_limit: 10, status: 1 },
    { id: 3, name: 'Three', seat_limit: 0, status: 1 },
  ])
  org.setSelectedOrgId(2)
  org.setCurrentOrg({ id: 2, name: 'Two', seat_limit: 10, status: 1 })
  org.setDashboardCache(dashboard, 100)
  org.setLicenseCache(license, 200)
  org.setContextState('ready')
  tags.addTag({ name: 'OrgUsers', fullPath: '/org/users?org_id=2', query: { org_id: '2' }, meta: { title: 'OrgUsers' } })
  tags.addTag({ name: 'UserList', fullPath: '/admin/users', query: {}, meta: { title: 'Users' } })
  const epoch = org.contextEpoch

  assert.equal(org.applyOrganizationSnapshot({ id: 2, name: 'Two renamed', seat_limit: 25, status: 1 }), false)
  assert.equal(org.selectedOrgId, 2)
  assert.equal(org.contextEpoch, epoch)
  assert.equal(org.currentOrg?.name, 'Two renamed')
  assert.equal(org.currentOrg?.seat_limit, 25)
  assert.equal(org.organizations.find(entry => entry.id === 2)?.name, 'Two renamed')
  assert.equal(org.dashboardLoadedAt, 100)
  assert.equal(org.licenseLoadedAt, 200)

  assert.equal(org.applyOrganizationSnapshot({ id: 2, name: 'Two renamed', seat_limit: 25, status: 0 }), true)
  assert.equal(org.selectedOrgId, null)
  assert.equal(org.currentOrg, null)
  assert.equal(org.contextEpoch, epoch + 1)
  assert.equal(org.dashboard, null)
  assert.equal(org.license, null)
  assert.equal(org.contextState, 'idle')
  assert.equal(org.contextError, '')
  assert.equal(org.organizations.find(entry => entry.id === 2)?.status, 0)
  assert.deepEqual(org.enabledOrganizations.map(entry => entry.id), [3])
  assert.deepEqual(tags.tags.map(tag => tag.name), ['UserList'])

  assert.equal(org.applyOrganizationSnapshot({ id: 2, name: 'Two renamed', seat_limit: 25, status: 1 }), false)
  assert.deepEqual(org.enabledOrganizations.map(entry => entry.id), [2, 3])
  assert.equal(org.applyOrganizationSnapshot({ id: 4, name: 'New', seat_limit: 0, status: 1 }), false)
  assert.ok(org.organizations.some(entry => entry.id === 4))

  org.setSelection(3)
  org.setCurrentOrg({ id: 3, name: 'Three', seat_limit: 0, status: 1 })
  org.setDashboardCache(dashboard, 300)
  const beforeDelete = org.contextEpoch
  assert.equal(org.removeOrganization(3), true)
  assert.equal(org.selectedOrgId, null)
  assert.equal(org.currentOrg, null)
  assert.equal(org.contextEpoch, beforeDelete + 1)
  assert.equal(org.organizations.some(entry => entry.id === 3), false)
  assert.equal(org.dashboard, null)

  org.setSelectedOrgId(2)
  assert.equal(org.removeOrganization(999), false)
  assert.equal(org.selectedOrgId, 2)
  assert.equal(org.applyOrganizationSnapshot({ id: 'bad', status: 1 }), false)
  assert.equal(org.removeOrganization('bad'), false)
})

test('identity change and logout reset org state, caches, organizations and tags', () => {
  const { org, tags } = fresh()
  org.applyPrincipal({
    role: 'self-service',
    organization_id: 5,
    org_role: 'org_admin',
    organizations_enabled: true,
  })
  org.setCurrentOrg({ id: 5, name: 'Five' })
  org.setDashboardCache(dashboard, 10)
  org.setLicenseCache(license, 20)
  org.setOrganizations([{ id: 5, name: 'Five', status: 1 }])
  org.setContextState('ready')
  tags.addTag({ name: 'OrgUsers', fullPath: '/org/users?org_id=5', query: { org_id: '5' }, meta: { title: 'OrgUsers' } })
  tags.addTag({ name: 'UserList', fullPath: '/admin/users', query: {}, meta: { title: 'Users' } })
  const beforeIdentity = org.contextEpoch

  org.applyPrincipal({
    role: 'self-service',
    organization_id: 6,
    org_role: 'org_admin',
    organizations_enabled: true,
  })
  assert.equal(org.contextEpoch, beforeIdentity + 1)
  assert.equal(org.selectedOrgId, 6)
  assert.equal(org.currentOrg, null)
  assert.equal(org.dashboard, null)
  assert.equal(org.license, null)
  assert.deepEqual(org.organizations, [])
  assert.deepEqual(tags.tags, [])
  assert.equal(org.contextState, 'idle')

  org.setCurrentOrg({ id: 6, name: 'Six' })
  org.setDashboardCache(dashboard, 10)
  org.setContextState('ready')
  org.setContextError('OrgContextErrorHelp')
  org.setOrganizations([{ id: 6, name: 'Six', status: 1 }])
  tags.addTag({ name: 'OrgUsers', fullPath: '/org/users?org_id=6', query: { org_id: '6' }, meta: { title: 'OrgUsers' } })
  const beforeReset = org.contextEpoch

  org.reset()
  assert.equal(org.contextEpoch, beforeReset + 1)
  assert.equal(org.organizationsEnabled, false)
  assert.equal(org.role, '')
  assert.equal(org.organizationId, 0)
  assert.equal(org.orgRole, '')
  assert.equal(org.selectedOrgId, null)
  assert.equal(org.currentOrg, null)
  assert.equal(org.contextState, 'idle')
  assert.equal(org.contextError, '')
  assert.deepEqual(org.organizations, [])
  assert.equal(org.organizationsLoaded, false)
  assert.equal(org.dashboard, null)
  assert.equal(org.license, null)
  assert.deepEqual(tags.tags, [])
  assert.deepEqual(tags.cached, [])
  assert.equal(org.isGlobalAdmin, false)
  assert.equal(org.isOrgAdmin, false)
})
