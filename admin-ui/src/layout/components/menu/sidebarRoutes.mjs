// A presentation-only projection of the already authorized route tree.
// Route registration, URLs, names and server authorization are unchanged.
export function buildSidebarRoutes(routes) {
  const roots = new Map(routes.filter(route => route.name).map(route => [route.name, route]))
  const visible = route => !route.meta?.hide
  const childrenOf = name => (roots.get(name)?.children || []).filter(visible)
  const accountRoutes = new Set(['MyInfo', 'MyLoginLog'])
  const find = (root, name) => childrenOf(root).find(route => route.name === name)
  const remaining = (root, names) => childrenOf(root).filter(route => !names.includes(route.name))

  const section = (name, title, icon, children) => {
    const allowed = children.filter(Boolean)
    return allowed.length ? { name, meta: { title, icon }, children: allowed } : null
  }

  const devices = section('MenuDevices', 'Devices', 'Monitor', [
    find('AdminDevices', 'Peer'),
    ...remaining('AdminDevices', ['Peer']),
  ])
  const users = section('MenuUsersAndGroups', 'UsersAndGroups', 'User', [
    ...childrenOf('AdminUsers'), ...childrenOf('AdminGroups'),
  ])
  const addressBook = section('MenuAddressBook', 'AddressBook', 'Notebook', [
    find('AdminAddressBook', 'UserAddressBookName'),
    find('AdminAddressBook', 'UserAddressBook'),
    find('AdminAddressBook', 'UserTag'),
    ...remaining('AdminAddressBook', ['UserAddressBookName', 'UserAddressBook', 'UserTag']),
  ])
  const monitoring = section('MenuMonitoring', 'Monitoring', 'DataAnalysis', [
    ...childrenOf('AdminMonitoring'),
  ])
  const personalResources = section('MenuPersonalResources', 'PersonalResources', 'Folder',
    childrenOf('MyProfile').filter(route => !accountRoutes.has(route.name)))
  const handled = new Set(['Dashboard', 'AdminDevices', 'AdminUsers', 'AdminGroups', 'AdminAddressBook',
    'AdminSecurity', 'AdminMonitoring', 'AdminCustomClient', 'AdminServer', 'MyProfile'])

  return [
    roots.get('Dashboard'),
    devices,
    users,
    addressBook,
    roots.get('AdminSecurity'),
    monitoring,
    roots.get('AdminCustomClient'),
    roots.get('AdminServer'),
    personalResources,
    ...routes.filter(route => visible(route) && !handled.has(route.name)),
  ].filter(Boolean)
}

const containsRoute = (route, activeName) =>
  route?.name === activeName || (route?.children || []).some(child => containsRoute(child, activeName))

export function findSidebarContext(routes, activeName) {
  if (!activeName || !Array.isArray(routes)) return ''
  for (const entry of buildSidebarRoutes(routes)) {
    if (containsRoute(entry, activeName)) return entry.meta?.title || ''
  }
  for (const route of routes) {
    if (containsRoute(route, activeName)) return route.meta?.title || ''
  }
  return ''
}

export function canAccessRoute(routeNames, routeName) {
  return Array.isArray(routeNames) && (routeNames.includes('*') || routeNames.includes(routeName))
}
