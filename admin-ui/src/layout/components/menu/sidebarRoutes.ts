export interface SidebarRoute {
  name?: string | null
  path?: string
  meta?: { title?: string; icon?: string; hide?: boolean }
  children?: SidebarRoute[]
}

// A presentation-only projection of the already authorized route tree.
// Route registration, URLs, names and server authorization are unchanged.
export function buildSidebarRoutes (routes: SidebarRoute[]): SidebarRoute[] {
  const named = routes.filter((route): route is SidebarRoute & { name: string } => typeof route.name === 'string')
  const roots = new Map(named.map(route => [route.name, route]))
  const visible = (route: SidebarRoute) => !route.meta?.hide
  const childrenOf = (name: string) => (roots.get(name)?.children || []).filter(visible)
  const accountRoutes = new Set(['MyInfo', 'MyLoginLog'])
  const find = (root: string, name: string) => childrenOf(root).find(route => route.name === name)
  const remaining = (root: string, names: string[]) => childrenOf(root).filter(route => !names.includes(route.name))

  const section = (name: string, title: string, icon: string, children: (SidebarRoute | null | undefined)[]): SidebarRoute | null => {
    const allowed = children.filter(Boolean) as SidebarRoute[]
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

const containsRoute = (route: SidebarRoute | null | undefined, activeName: string): boolean =>
  route?.name === activeName || (route?.children || []).some(child => containsRoute(child, activeName))

export function findSidebarContext (routes: SidebarRoute[], activeName?: string): string {
  if (!activeName || !Array.isArray(routes)) return ''
  for (const entry of buildSidebarRoutes(routes)) {
    if (containsRoute(entry, activeName)) return entry.meta?.title || ''
  }
  for (const route of routes) {
    if (containsRoute(route, activeName)) return route.meta?.title || ''
  }
  return ''
}

export function canAccessRoute (routeNames: unknown, routeName?: string): boolean {
  return Array.isArray(routeNames) && (routeNames.includes('*') || routeNames.includes(routeName))
}
