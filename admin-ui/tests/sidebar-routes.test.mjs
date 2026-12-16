import test from 'node:test'
import assert from 'node:assert/strict'
import { buildSidebarRoutes, canAccessRoute, findSidebarContext } from '../src/layout/components/menu/sidebarRoutes.mjs'

const leaf = (name, hide = false) => ({ name, meta: { title: name, hide }, path: '/' + name })
const root = (name, names) => ({ name, meta: { title: name }, children: names.map(name => leaf(name)) })
const personalNames = ['MyInfo', 'MyPeer', 'MyAddressBookCollection', 'MyAddressBookList', 'MyTagList', 'MyShareRecordList', 'MyLoginLog']
const admin = [
  { path: '/', meta: { hide: true } },
  root('Dashboard', ['DashboardHome']),
  root('AdminDevices', ['Peer', 'DeviceGroup']),
  { ...root('AdminUsers', ['UserList']), children: [leaf('UserList'), leaf('UserAdd', true), leaf('UserEdit', true)] },
  root('AdminGroups', ['UserGroup']),
  root('AdminAddressBook', ['UserAddressBookName', 'UserAddressBook', 'UserTag']),
  root('AdminSecurity', ['Oauth', 'UserToken']),
  root('AdminMonitoring', ['LoginLog', 'AuditConn', 'AuditFile', 'ShareRecord']),
  root('AdminCustomClient', ['CustomClientBuilds']),
  root('AdminServer', ['ServerCmd', 'ServerConfig', 'GithubBuildSettings']),
  root('MyProfile', personalNames),
]
const leaves = routes => routes.flatMap(route => route.children ? leaves(route.children) : [route])
const names = routes => leaves(routes).map(route => route.name)

test('admin sidebar groups personal and administrative resources without duplicating account settings', () => {
  const before = JSON.stringify(admin)
  const menu = buildSidebarRoutes(admin)
  assert.deepEqual(names(menu.find(route => route.name === 'MenuDevices').children), ['Peer', 'MyPeer', 'DeviceGroup'])
  assert.deepEqual(names(menu.find(route => route.name === 'MenuUsersAndGroups').children), ['UserList', 'UserGroup'])
  assert.deepEqual(names(menu.find(route => route.name === 'MenuAddressBook').children), [
    'UserAddressBookName', 'MyAddressBookCollection', 'UserAddressBook', 'MyAddressBookList', 'UserTag', 'MyTagList',
  ])
  assert.equal(names(menu).includes('MyInfo'), false)
  assert.equal(names(menu).includes('MyLoginLog'), false)
  assert.equal(names(menu).includes('MyShareRecordList'), true)
  assert.equal(names(menu).includes('UserAdd'), false)
  assert.deepEqual(new Set(names(menu)), new Set(names(admin).filter(name => name && !['MyInfo', 'MyLoginLog', 'UserAdd', 'UserEdit'].includes(name))))
  assert.equal(JSON.stringify(admin), before)
})

test('ordinary user sidebar includes only authorized personal working resources', () => {
  const menu = buildSidebarRoutes([root('MyProfile', personalNames)])
  assert.deepEqual(names(menu), ['MyPeer', 'MyAddressBookCollection', 'MyAddressBookList', 'MyTagList', 'MyShareRecordList'])
  assert.ok(canAccessRoute(personalNames, 'MyInfo'))
  assert.ok(canAccessRoute(personalNames, 'MyLoginLog'))
  assert.equal(canAccessRoute(personalNames, 'UserList'), false)
  assert.ok(canAccessRoute(['*'], 'UserList'))
  assert.equal(canAccessRoute([], 'MyInfo'), false)
})

test('partial grants and new personal working routes stay reachable without granting absent routes', () => {
  const menu = buildSidebarRoutes([root('MyProfile', ['MyTagList', 'MyFutureResource'])])
  assert.deepEqual(names(menu), ['MyTagList', 'MyFutureResource'])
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
  assert.equal(findSidebarContext(routes, 'MyPeer'), 'Devices')
  assert.equal(findSidebarContext(routes, 'UserList'), 'UsersAndGroups')
  assert.equal(findSidebarContext(routes, 'UserGroup'), 'UsersAndGroups')
  assert.equal(findSidebarContext(routes, 'UserAddressBookName'), 'AddressBook')
  assert.equal(findSidebarContext(routes, 'LoginLog'), 'Monitoring')
  assert.equal(findSidebarContext(routes, 'ServerConfig'), 'Server')
  assert.equal(findSidebarContext(routes, 'CustomClientBuilds'), 'ClientBuilder')
  assert.equal(findSidebarContext(routes, 'MyInfo'), 'MyProfile')
  assert.equal(findSidebarContext(routes, 'MissingRoute'), '')
})
