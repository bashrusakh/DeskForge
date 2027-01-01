import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { buildSidebarRoutes, canAccessRoute, findSidebarContext } from '../src/layout/components/menu/sidebarRoutes.ts'

const leaf = (name, hide = false) => ({ name, meta: { title: name, hide }, path: '/' + name })
const root = (name, names) => ({ name, meta: { title: name }, children: names.map(name => leaf(name)) })
const personalNames = ['MyInfo', 'MyPeer', 'MyAddressBookCollection', 'MyAddressBookList', 'MyTagList', 'MyShareRecordList', 'MyLoginLog']
const workingPersonal = ['MyPeer', 'MyAddressBookCollection', 'MyAddressBookList', 'MyTagList', 'MyShareRecordList']
const admin = [
  { path: '/', meta: { hide: true } },
  root('Dashboard', ['DashboardHome']),
  root('AdminDevices', ['Peer', 'DeviceGroup']),
  { ...root('AdminUsers', ['UserList']), children: [leaf('UserList'), leaf('UserAdd', true), leaf('UserEdit', true)] },
  root('AdminGroups', ['UserGroup']),
  root('AdminAddressBook', ['UserAddressBookName', 'UserAddressBook', 'UserTag']),
  root('AdminSecurity', ['Oauth', 'UserToken', 'AccessControl', 'DeviceToken']),
  root('AdminMonitoring', ['LoginLog', 'AuditConn', 'AuditFile', 'ShareRecord']),
  root('AdminCustomClient', ['CustomClientBuilds']),
  root('AdminServer', ['ServerCmd', 'ServerConfig', 'GithubBuildSettings']),
  root('MyProfile', personalNames),
]
const leaves = routes => routes.flatMap(route => route.children ? leaves(route.children) : [route])
const names = routes => leaves(routes).map(route => route.name)

test('admin sidebar keeps admin sections separate from personal resources without duplicating routes', () => {
  const before = JSON.stringify(admin)
  const menu = buildSidebarRoutes(admin)
  assert.deepEqual(names(menu.find(route => route.name === 'MenuDevices').children), ['Peer', 'DeviceGroup'])
  assert.deepEqual(names(menu.find(route => route.name === 'MenuUsersAndGroups').children), ['UserList', 'UserGroup'])
  assert.deepEqual(names(menu.find(route => route.name === 'MenuAddressBook').children), [
    'UserAddressBookName', 'UserAddressBook', 'UserTag',
  ])
  assert.deepEqual(names(menu.find(route => route.name === 'MenuMonitoring').children), [
    'LoginLog', 'AuditConn', 'AuditFile', 'ShareRecord',
  ])
  const personal = menu.find(route => route.name === 'MenuPersonalResources')
  assert.equal(personal.meta.title, 'PersonalResources')
  assert.equal(personal.meta.icon, 'Folder')
  assert.deepEqual(names(personal.children), workingPersonal)
  assert.deepEqual(menu.find(route => route.name === 'MenuAddressBook').children.map(route => route.meta.title), [
    'UserAddressBookName', 'UserAddressBook', 'UserTag',
  ])
  assert.equal(menu.find(route => route.name === 'MenuMonitoring').children.find(route => route.name === 'ShareRecord').meta.title, 'ShareRecord')
  assert.equal(names(menu).includes('MyInfo'), false)
  assert.equal(names(menu).includes('MyLoginLog'), false)
  assert.equal(names(menu).includes('UserAdd'), false)
  assert.deepEqual(names(menu), names(menu).filter((name, index) => names(menu).indexOf(name) === index))
  assert.deepEqual(new Set(names(menu)), new Set(names(admin).filter(name => name && !['MyInfo', 'MyLoginLog', 'UserAdd', 'UserEdit'].includes(name))))
  assert.equal(JSON.stringify(admin), before)
})

test('ordinary user sidebar includes only authorized personal working resources', () => {
  const menu = buildSidebarRoutes([root('MyProfile', personalNames)])
  assert.deepEqual(menu.map(route => route.name), ['MenuPersonalResources'])
  assert.deepEqual(names(menu), workingPersonal)
  assert.ok(canAccessRoute(personalNames, 'MyInfo'))
  assert.ok(canAccessRoute(personalNames, 'MyLoginLog'))
  assert.equal(canAccessRoute(personalNames, 'UserList'), false)
  assert.ok(canAccessRoute(['*'], 'UserList'))
  assert.equal(canAccessRoute([], 'MyInfo'), false)
})

test('partial grants and new personal working routes stay reachable without granting absent routes', () => {
  const menu = buildSidebarRoutes([root('MyProfile', ['MyTagList', 'MyFutureResource'])])
  assert.deepEqual(names(menu), ['MyTagList', 'MyFutureResource'])
  assert.equal(menu[0].meta.title, 'PersonalResources')
  assert.deepEqual(buildSidebarRoutes([root('MyProfile', ['MyInfo'])]), [])
  assert.deepEqual(buildSidebarRoutes([]), [])
})

const orgRoot = {
  name: 'OrgPortal',
  meta: { title: 'Organization' },
  children: [
    leaf('OrgHome'), leaf('OrgUsers'), leaf('OrgUserAdd', true), leaf('OrgUserEdit', true),
    leaf('OrgLicense'), leaf('OrgAudit'), leaf('OrgDevices'), leaf('OrgDeviceGroups'),
  ],
}

test('organization sidebar section follows the required order, hides edit routes and sits after server', () => {
  const routes = [...admin, orgRoot]
  const menu = buildSidebarRoutes(routes)
  const sectionNames = menu.map(route => route.name)
  assert.ok(sectionNames.indexOf('MenuOrganization') > sectionNames.indexOf('AdminServer'))
  assert.ok(sectionNames.indexOf('MenuOrganization') < sectionNames.indexOf('MenuPersonalResources'))
  const organization = menu.find(route => route.name === 'MenuOrganization')
  assert.equal(organization.meta.title, 'Organization')
  assert.equal(organization.meta.icon, 'OfficeBuilding')
  assert.deepEqual(names(organization.children), [
    'OrgHome', 'OrgUsers', 'OrgDevices', 'OrgDeviceGroups', 'OrgAudit', 'OrgLicense',
  ])
  assert.equal(names(organization.children).includes('OrgUserAdd'), false)
  assert.equal(names(organization.children).includes('OrgUserEdit'), false)
  assert.deepEqual(organization.children.map(route => route.meta.title), [
    'OrgHome', 'OrgUsers', 'OrgDevices', 'OrgDeviceGroups', 'OrgAudit', 'OrgLicense',
  ])
})

const organizationsRoot = {
  name: 'AdminOrganizations',
  meta: { title: 'OrganizationManagement', icon: 'OfficeBuilding', organizationsAdmin: true },
  children: [
    {
      name: 'OrganizationList',
      path: '',
      meta: { title: 'OrganizationManagement', organizationsAdmin: true },
    },
  ],
}

test('global organizations section sits between users and address book without role checks', () => {
  const routes = [...admin, organizationsRoot]
  const menu = buildSidebarRoutes(routes)
  const sectionNames = menu.map(route => route.name)
  assert.ok(sectionNames.indexOf('AdminOrganizations') > sectionNames.indexOf('MenuUsersAndGroups'))
  assert.ok(sectionNames.indexOf('AdminOrganizations') < sectionNames.indexOf('MenuAddressBook'))
  const organizations = menu.find(route => route.name === 'AdminOrganizations')
  assert.ok(organizations)
  assert.equal(organizations.meta.title, 'Organizations')
  assert.equal(organizations.meta.icon, 'OfficeBuilding')
  assert.deepEqual(names(organizations.children), ['OrganizationList'])
  assert.equal(organizations.children[0].meta.title, 'Organizations')
  assert.equal(names(menu).includes('AdminOrganizations'), false)
  assert.equal(names(menu).includes('OrganizationList'), true)
  assert.equal(findSidebarContext(routes, 'OrganizationList'), 'Organizations')
  assert.equal(findSidebarContext(routes, 'AdminOrganizations'), 'Organizations')
  assert.equal(JSON.stringify(routes).includes('"Organizations"'), false, 'routes are not mutated')

  const flagOffOrNonAdmin = buildSidebarRoutes(admin)
  assert.equal(flagOffOrNonAdmin.some(route => route.name === 'AdminOrganizations'), false)
  assert.equal(names(flagOffOrNonAdmin).includes('OrganizationList'), false)

  const withOrgPortal = [...admin, organizationsRoot, orgRoot]
  const fullMenu = buildSidebarRoutes(withOrgPortal)
  const fullNames = fullMenu.map(route => route.name)
  assert.ok(fullNames.indexOf('AdminOrganizations') < fullNames.indexOf('MenuOrganization'))
  assert.ok(fullNames.indexOf('MenuOrganization') > fullNames.indexOf('AdminServer'))
  assert.ok(fullNames.indexOf('MenuOrganization') < fullNames.indexOf('MenuPersonalResources'))

  const source = readFileSync(new URL('../src/layout/components/menu/sidebarRoutes.ts', import.meta.url), 'utf8')
  assert.doesNotMatch(source, /org_admin|org_operator|org_auditor|org_member|adminRole/)
})

test('organization roles receive the org section only for org_admin and flag-on trees', () => {
  const myProfile = admin.find(route => route.name === 'MyProfile')
  const orgAdminMenu = buildSidebarRoutes([orgRoot, myProfile])
  assert.deepEqual(orgAdminMenu.map(route => route.name), ['MenuOrganization', 'MenuPersonalResources'])
  assert.deepEqual(names(orgAdminMenu.find(route => route.name === 'MenuOrganization').children), [
    'OrgHome', 'OrgUsers', 'OrgDevices', 'OrgDeviceGroups', 'OrgAudit', 'OrgLicense',
  ])

  const memberMenu = buildSidebarRoutes([myProfile])
  assert.deepEqual(memberMenu.map(route => route.name), ['MenuPersonalResources'])
  assert.equal(JSON.stringify(memberMenu).includes('OrgHome'), false)

  const globalWithOrg = buildSidebarRoutes([...admin, orgRoot])
  assert.ok(globalWithOrg.some(route => route.name === 'MenuOrganization'))
  const globalFlagOff = buildSidebarRoutes(admin)
  assert.equal(globalFlagOff.some(route => route.name === 'MenuOrganization'), false)
})

test('organization route projections render only the granted org subset for delegated roles', () => {
  const myProfile = admin.find(route => route.name === 'MyProfile')
  const operatorRoot = {
    name: 'OrgPortal',
    meta: { title: 'Organization' },
    children: ['OrgHome', 'OrgUsers', 'OrgLicense', 'OrgDevices', 'OrgDeviceGroups'].map(name => leaf(name)),
  }
  const operatorMenu = buildSidebarRoutes([operatorRoot, myProfile])
  assert.deepEqual(names(operatorMenu.find(route => route.name === 'MenuOrganization').children), [
    'OrgHome', 'OrgUsers', 'OrgDevices', 'OrgDeviceGroups', 'OrgLicense',
  ])

  const auditorRoot = {
    name: 'OrgPortal',
    meta: { title: 'Organization' },
    children: ['OrgHome', 'OrgUsers', 'OrgLicense', 'OrgAudit', 'OrgDevices', 'OrgDeviceGroups'].map(name => leaf(name)),
  }
  const auditorMenu = buildSidebarRoutes([auditorRoot, myProfile])
  assert.deepEqual(names(auditorMenu.find(route => route.name === 'MenuOrganization').children), [
    'OrgHome', 'OrgUsers', 'OrgDevices', 'OrgDeviceGroups', 'OrgAudit', 'OrgLicense',
  ])
  assert.equal(names(auditorMenu).includes('OrgUserAdd'), false)
})

test('organization sidebar children never duplicate routes and hidden org routes map to the section', () => {
  const routes = [...admin, orgRoot]
  const menu = buildSidebarRoutes(routes)
  assert.equal(names(menu).includes('OrgUserAdd'), false)
  assert.equal(names(menu).includes('OrgUserEdit'), false)
  assert.deepEqual(names(menu), names(menu).filter((name, index) => names(menu).indexOf(name) === index))
  assert.equal(findSidebarContext(routes, 'OrgHome'), 'Organization')
  assert.equal(findSidebarContext(routes, 'OrgUsers'), 'Organization')
  assert.equal(findSidebarContext(routes, 'OrgDevices'), 'Organization')
  assert.equal(findSidebarContext(routes, 'OrgDeviceGroups'), 'Organization')
  assert.equal(findSidebarContext(routes, 'OrgAudit'), 'Organization')
  assert.equal(findSidebarContext(routes, 'OrgLicense'), 'Organization')
  assert.equal(findSidebarContext(routes, 'OrgUserAdd'), 'Organization')
  assert.equal(findSidebarContext(routes, 'OrgUserEdit'), 'Organization')
})

test('header context resolves sidebar section titles and hidden account routes', () => {
  const titles = { AdminSecurity: 'Security', AdminCustomClient: 'ClientBuilder', AdminServer: 'Server' }
  const routes = admin.map(route => titles[route.name]
    ? { ...route, meta: { ...route.meta, title: titles[route.name] } }
    : route)
  assert.equal(findSidebarContext(routes, 'DashboardHome'), 'Dashboard')
  assert.equal(findSidebarContext(routes, 'Peer'), 'Devices')
  assert.equal(findSidebarContext(routes, 'MyPeer'), 'PersonalResources')
  assert.equal(findSidebarContext(routes, 'MyAddressBookCollection'), 'PersonalResources')
  assert.equal(findSidebarContext(routes, 'MyShareRecordList'), 'PersonalResources')
  assert.equal(findSidebarContext(routes, 'UserList'), 'UsersAndGroups')
  assert.equal(findSidebarContext(routes, 'UserGroup'), 'UsersAndGroups')
  assert.equal(findSidebarContext(routes, 'UserAddressBookName'), 'AddressBook')
  assert.equal(findSidebarContext(routes, 'LoginLog'), 'Monitoring')
  assert.equal(findSidebarContext(routes, 'ShareRecord'), 'Monitoring')
  assert.equal(findSidebarContext(routes, 'ServerConfig'), 'Server')
  assert.equal(findSidebarContext(routes, 'CustomClientBuilds'), 'ClientBuilder')
  assert.equal(findSidebarContext(routes, 'MyInfo'), 'MyProfile')
  assert.equal(findSidebarContext(routes, 'MissingRoute'), '')
})
