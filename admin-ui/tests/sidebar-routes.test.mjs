import test from 'node:test'
import assert from 'node:assert/strict'
import { buildSidebarRoutes, canAccessRoute, findSidebarContext } from '../src/layout/components/menu/sidebarRoutes.mjs'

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
