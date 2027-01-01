import type { RouteRecordRaw } from 'vue-router'

// Presentation-only shape of an authorized route in the sidebar. The router
// records this projection consumes are named in this app, so the name is a
// string by the time it reaches the menu.
export interface SidebarRoute {
  name: string
  path?: string
  meta?: { title?: string; icon?: string; hide?: boolean }
  children?: SidebarRoute[]
}

// A router record is a menu entry only when it carries the presentation shape
// the sidebar reads: a string name, string title/icon, boolean hide and
// recursively valid children. Redirect-only and catch-all records are not menu
// entries. The check narrows the union of router record shapes without
// rebuilding the already authorized route objects.
const isSidebarRoute = (route: RouteRecordRaw): route is RouteRecordRaw & SidebarRoute =>
  typeof route.name === 'string' &&
  (route.meta?.title === undefined || typeof route.meta.title === 'string') &&
  (route.meta?.icon === undefined || typeof route.meta.icon === 'string') &&
  (route.meta?.hide === undefined || typeof route.meta.hide === 'boolean') &&
  (route.children === undefined || route.children.every(isSidebarRoute))

// A presentation-only projection of the already authorized route tree.
// Route registration, URLs, names and server authorization are unchanged.
export function buildSidebarRoutes (routeRecords: RouteRecordRaw[]): SidebarRoute[] {
  const routes = routeRecords.filter(isSidebarRoute)
  const visible = (route: SidebarRoute) => !route.meta?.hide
  const roots = new Map(routes.map(route => [route.name, route]))
  const childrenOf = (name: string) => (roots.get(name)?.children || []).filter(visible)
  const accountRoutes = new Set(['MyInfo', 'MyLoginLog'])
  const find = (root: string, name: string) => childrenOf(root).find(route => route.name === name)
  const remaining = (root: string, names: string[]) => childrenOf(root).filter(route => !names.some(name => name === route.name))

  const section = (name: string, title: string, icon: string, children: (SidebarRoute | null | undefined)[]): SidebarRoute | null => {
    const allowed = children.filter((route): route is SidebarRoute => Boolean(route))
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
  const organizationsRoot = roots.get('AdminOrganizations')
  const organizations = organizationsRoot
    ? {
        ...organizationsRoot,
        meta: { ...organizationsRoot.meta, title: 'Organizations' },
        children: organizationsRoot.children?.map(child => ({
          ...child,
          meta: {
            ...child.meta,
            title: 'Organizations',
            icon: child.meta?.icon ?? organizationsRoot.meta?.icon,
          },
        })),
      }
    : null
  const monitoring = section('MenuMonitoring', 'Monitoring', 'DataAnalysis', [
    ...childrenOf('AdminMonitoring'),
  ])
  const organization = section('MenuOrganization', 'Organization', 'OfficeBuilding', [
    find('OrgPortal', 'OrgHome'),
    find('OrgPortal', 'OrgUsers'),
    find('OrgPortal', 'OrgDevices'),
    find('OrgPortal', 'OrgDeviceGroups'),
    find('OrgPortal', 'OrgAudit'),
    find('OrgPortal', 'OrgLicense'),
    ...remaining('OrgPortal', [
      'OrgHome', 'OrgUsers', 'OrgDevices', 'OrgDeviceGroups', 'OrgAudit', 'OrgLicense',
      'OrgUserAdd', 'OrgUserEdit',
    ]),
  ])
  const personalResources = section('MenuPersonalResources', 'PersonalResources', 'Folder',
    childrenOf('MyProfile').filter(route => !accountRoutes.has(route.name)))
  const handled = new Set(['Dashboard', 'AdminDevices', 'AdminUsers', 'AdminGroups', 'AdminAddressBook',
    'AdminSecurity', 'AdminMonitoring', 'AdminCustomClient', 'AdminServer', 'AdminOrganizations',
    'OrgPortal', 'MyProfile'])

  return [
    roots.get('Dashboard'),
    devices,
    users,
    organizations,
    addressBook,
    roots.get('AdminSecurity'),
    monitoring,
    roots.get('AdminCustomClient'),
    roots.get('AdminServer'),
    organization,
    personalResources,
    ...routes.filter(route => visible(route) && !handled.has(route.name)),
  ].filter((route): route is SidebarRoute => Boolean(route))
}

const containsRoute = (route: SidebarRoute | null | undefined, activeName: string): boolean =>
  route?.name === activeName || (route?.children || []).some(child => containsRoute(child, activeName))

export function findSidebarContext (routeRecords: RouteRecordRaw[], activeName?: string): string {
  if (!activeName || !Array.isArray(routeRecords)) return ''
  const routes = routeRecords.filter(isSidebarRoute)
  for (const entry of buildSidebarRoutes(routeRecords)) {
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
