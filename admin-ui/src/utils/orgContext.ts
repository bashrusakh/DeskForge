// Organization portal context helpers. These functions are pure: the server
// remains the authority for authorization and org selection validation.

export type OrgContextState = 'idle' | 'loading' | 'ready' | 'select' | 'invalid' | 'forbidden' | 'error'

export const ORG_PORTAL_ROUTE_NAMES = [
  'OrgHome', 'OrgUsers', 'OrgUserAdd', 'OrgUserEdit',
  'OrgLicense', 'OrgAudit', 'OrgDevices', 'OrgDeviceGroups',
] as const
export type OrgPortalRouteName = typeof ORG_PORTAL_ROUTE_NAMES[number]

export const ORG_ROUTE_NAMES = ['OrgPortal', ...ORG_PORTAL_ROUTE_NAMES] as const
export type OrgRouteName = typeof ORG_ROUTE_NAMES[number]

export const ORG_HIDDEN_ROUTE_NAMES = ['OrgUserAdd', 'OrgUserEdit'] as const
export const ORG_SIDEBAR_ROUTE_NAMES = [
  'OrgHome', 'OrgUsers', 'OrgDevices', 'OrgDeviceGroups', 'OrgAudit', 'OrgLicense',
] as const

export const ORGANIZATIONS_ADMIN_ROUTE_NAMES = ['AdminOrganizations', 'OrganizationList'] as const
export type OrganizationsAdminRouteName = typeof ORGANIZATIONS_ADMIN_ROUTE_NAMES[number]
export const ORGANIZATIONS_ADMIN_PATH = '/admin/organizations'

export const ORG_HOME_PATH = '/org'
export const MY_INFO_PATH = '/my/info'
export const DASHBOARD_PATH = '/dashboard'

const ORG_LANDING_ROUTES: ReadonlyArray<readonly [string, string]> = [
  ['OrgHome', ORG_HOME_PATH],
  ['OrgUsers', '/org/users'],
  ['OrgDevices', '/org/devices'],
  ['OrgDeviceGroups', '/org/device-groups'],
  ['OrgAudit', '/org/audit'],
  ['OrgLicense', '/org/license'],
]

const ORG_ROUTE_NAME_SET = new Set<string>(ORG_ROUTE_NAMES)
const ORGANIZATIONS_ADMIN_ROUTE_NAME_SET = new Set<string>(ORGANIZATIONS_ADMIN_ROUTE_NAMES)
const AUTH_LOOP_PATHS = new Set(['/login', '/register', '/oauth'])

export function parseOrgId (value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) && value > 0 ? value : null
  }
  if (typeof value !== 'string' || !/^\d+$/.test(value)) return null
  const parsed = Number(value)
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : null
}

export function isOrgRouteName (name: unknown): boolean {
  return typeof name === 'string' && ORG_ROUTE_NAME_SET.has(name)
}

export interface OrganizationLike {
  id?: unknown
  status?: unknown
}

export type OrganizationGateStatus = 'enabled' | 'disabled' | 'unknown'

export function organizationGateStatus (
  organizations: readonly OrganizationLike[] | null | undefined,
  orgId: unknown,
): OrganizationGateStatus {
  const id = parseOrgId(orgId)
  if (id === null || !Array.isArray(organizations)) return 'unknown'
  let known = false
  for (const organization of organizations) {
    if (!organization || typeof organization !== 'object' || parseOrgId(organization.id) !== id) continue
    if (organization.status === 1) return 'enabled'
    known = true
  }
  return known ? 'disabled' : 'unknown'
}

// These routes are defined in src/router/index.ts and registered dynamically by
// the router store after login and flag/principal filtering; the link is enabled
// only once both route names are registered and the principal may access them.
export function organizationsManagementLocation (
  hasAdminRoute: boolean,
  hasListRoute: boolean,
  canAccessAdminRoute: boolean,
): { name: string } | null {
  if (!hasAdminRoute || !hasListRoute || !canAccessAdminRoute) return null
  return { name: 'OrganizationList' }
}

export function isOrgRoute (input: unknown): boolean {
  if (typeof input === 'string') {
    if (isOrgRouteName(input)) return true
    const path = input.split(/[?#]/, 1)[0]
    return path === ORG_HOME_PATH || path.startsWith(`${ORG_HOME_PATH}/`)
  }
  if (!input || typeof input !== 'object') return false
  const record = input as {
    name?: unknown
    path?: unknown
    meta?: { orgScoped?: unknown } | null
  }
  if (record.meta?.orgScoped === true) return true
  if (isOrgRouteName(record.name)) return true
  if (typeof record.path !== 'string') return false
  const path = record.path.split(/[?#]/, 1)[0]
  return path === ORG_HOME_PATH || path.startsWith(`${ORG_HOME_PATH}/`)
}

export function isOrgScopedRoute (route: unknown): boolean {
  return isOrgRoute(route)
}

export const orgScoped = isOrgScopedRoute

// Global organization administration routes. They are never org-scoped and
// never carry org_id, so they stay separate from the org portal gate.
export function isOrganizationsAdminRoute (input: unknown): boolean {
  if (typeof input === 'string') {
    if (ORGANIZATIONS_ADMIN_ROUTE_NAME_SET.has(input)) return true
    const path = input.split(/[?#]/, 1)[0]
    return path === ORGANIZATIONS_ADMIN_PATH || path.startsWith(`${ORGANIZATIONS_ADMIN_PATH}/`)
  }
  if (!input || typeof input !== 'object') return false
  const record = input as {
    name?: unknown
    path?: unknown
    meta?: { organizationsAdmin?: unknown } | null
  }
  if (record.meta?.organizationsAdmin === true) return true
  if (typeof record.name === 'string' && ORGANIZATIONS_ADMIN_ROUTE_NAME_SET.has(record.name)) return true
  if (typeof record.path !== 'string') return false
  const path = record.path.split(/[?#]/, 1)[0]
  return path === ORGANIZATIONS_ADMIN_PATH || path.startsWith(`${ORGANIZATIONS_ADMIN_PATH}/`)
}

export interface OrgRouteLike {
  name?: unknown
  path?: unknown
  meta?: unknown
  children?: OrgRouteLike[]
}

function stripOrgRoutes<T extends OrgRouteLike> (routes: T[]): T[] {
  return routes.reduce<T[]>((result, route) => {
    if (isOrgRoute(route)) return result
    if (route.children && route.children.length) {
      result.push({ ...route, children: stripOrgRoutes(route.children as T[]) })
    } else {
      result.push(route)
    }
    return result
  }, [])
}

function stripOrganizationsAdminRoutes<T extends OrgRouteLike> (routes: T[]): T[] {
  return routes.reduce<T[]>((result, route) => {
    if (isOrganizationsAdminRoute(route)) return result
    if (route.children && route.children.length) {
      result.push({ ...route, children: stripOrganizationsAdminRoutes(route.children as T[]) })
    } else {
      result.push(route)
    }
    return result
  }, [])
}

export function filterRouteRecords<T extends OrgRouteLike> (
  routes: T[],
  enableNames: readonly unknown[],
): T[] {
  const allowed = (name: unknown) => enableNames.includes(name)
  return routes.reduce<T[]>((result, route) => {
    if (route.children && route.children.length) {
      const children = filterRouteRecords(route.children as T[], enableNames)
      if (allowed(route.name) || children.length) {
        result.push({ ...route, children })
      }
    } else if (allowed(route.name)) {
      result.push({ ...route })
    }
    return result
  }, [])
}

// Applies the flag gate before authorization filtering so a wildcard admin
// never receives the organization subtree while organizations are disabled.
export function routeRecordsForPrincipal<T extends OrgRouteLike> (
  routes: T[],
  enableNames: readonly unknown[],
  organizationsEnabled: boolean,
): T[] {
  const source = organizationsEnabled
    ? routes
    : stripOrganizationsAdminRoutes(stripOrgRoutes(routes))
  if (enableNames.includes('*')) return source
  return filterRouteRecords(source, enableNames)
}

export class OrgSelectionRequiredError extends Error {
  readonly code = 'org_selection_required'

  constructor (message = 'Organization selection is required') {
    super(message)
    this.name = 'OrgSelectionRequiredError'
  }
}

export class OrgAdminRequiredError extends Error {
  readonly code = 'org_admin_required'

  constructor (message = 'Global administrator access is required') {
    super(message)
    this.name = 'OrgAdminRequiredError'
  }
}

export type OrgScopeQuery = { org_id?: number }

export function orgScopeQueryFor<T extends object = Record<string, never>> (
  isGlobalAdmin: boolean,
  selectedOrgId: unknown,
  extra?: T,
): T & OrgScopeQuery {
  const source: Record<string, unknown> = { ...((extra ?? {}) as Record<string, unknown>) }
  delete source.org_id
  if (!isGlobalAdmin) return source as T & OrgScopeQuery
  const orgId = parseOrgId(selectedOrgId)
  if (orgId === null) throw new OrgSelectionRequiredError()
  return { ...source, org_id: orgId } as T & OrgScopeQuery
}

export function stripOrgQuery<T extends Record<string, unknown>> (
  query: T | null | undefined,
): Omit<T, 'org_id'> {
  const result: Record<string, unknown> = {}
  if (!query || typeof query !== 'object') return result as Omit<T, 'org_id'>
  for (const [key, value] of Object.entries(query)) {
    if (key !== 'org_id') result[key] = value
  }
  return result as Omit<T, 'org_id'>
}

export type OrgQueryScalar = string | number | null | undefined
export type OrgQueryValue = OrgQueryScalar | OrgQueryScalar[]
export type OrgQuery = Record<string, OrgQueryValue>
export type OrgLocation = { name: string; query: OrgQuery }

export function orgLocation (
  name: string,
  isGlobalAdmin: boolean,
  selectedOrgId: unknown,
  extra: Record<string, unknown> = {},
): OrgLocation {
  const query: OrgQuery = {}
  for (const [key, value] of Object.entries(stripOrgQuery(extra))) {
    if (typeof value === 'string' || typeof value === 'number' || value === null || value === undefined) {
      query[key] = value
    } else if (Array.isArray(value) && value.every(item =>
      typeof item === 'string' || typeof item === 'number' || item === null || item === undefined)) {
      query[key] = value as OrgQueryScalar[]
    }
  }
  if (isGlobalAdmin && isOrgRouteName(name)) {
    const orgId = parseOrgId(selectedOrgId)
    if (orgId !== null) query.org_id = orgId
  }
  return { name, query }
}

export function orgResponseId (candidate: unknown): number | null {
  if (!candidate || typeof candidate !== 'object') return null
  const record = candidate as { id?: unknown; organization_id?: unknown }
  const id = parseOrgId(record.id)
  return id !== null ? id : parseOrgId(record.organization_id)
}

export function matchesOrgId (candidate: unknown, expectedOrgId: unknown): boolean {
  const expected = parseOrgId(expectedOrgId)
  if (expected === null) return false
  const actual = orgResponseId(candidate)
  return actual !== null && actual === expected
}

export const matchesOrgIdentity = matchesOrgId

export function isSafeInternalPath (value: unknown): value is string {
  if (typeof value !== 'string' || value.length === 0) return false
  if (!value.startsWith('/') || value.startsWith('//')) return false
  if (value.includes('\\') || /[\u0000-\u001f\u007f]/.test(value)) return false
  const path = value.split(/[?#]/, 1)[0] || '/'
  if (AUTH_LOOP_PATHS.has(path)) return false
  for (const loop of AUTH_LOOP_PATHS) {
    if (path.startsWith(`${loop}/`)) return false
  }
  return true
}

export function safeInternalRedirect (value: unknown): string | null {
  return isSafeInternalPath(value) ? value : null
}

export function readAuthRedirect (query: unknown): string | null {
  if (!query || typeof query !== 'object') return null
  const value = (query as { redirect?: unknown }).redirect
  if (Array.isArray(value)) return null
  return safeInternalRedirect(value)
}

export function authRedirectQuery (fullPath: unknown): { redirect?: string } {
  const safe = safeInternalRedirect(fullPath)
  return safe ? { redirect: safe } : {}
}

export interface LandingPrincipal {
  role?: unknown
  orgRole?: unknown
  org_role?: unknown
  organizationsEnabled?: unknown
  organizations_enabled?: unknown
  routeNames?: readonly unknown[]
  route_names?: readonly unknown[]
}

export function defaultLandingRoute (principal: LandingPrincipal, redirect?: unknown): string {
  const safe = safeInternalRedirect(redirect)
  if (safe) return safe
  const organizationsEnabled = (principal.organizationsEnabled ?? principal.organizations_enabled) === true
  const routeNames = principal.routeNames ?? principal.route_names ?? []
  if (organizationsEnabled && principal.role === 'self-service') {
    if (routeNames.includes('OrgHome')) return ORG_HOME_PATH
    for (const [name, path] of ORG_LANDING_ROUTES) {
      if (name !== 'OrgHome' && routeNames.includes(name)) return path
    }
    if (routeNames.includes('MyInfo')) return MY_INFO_PATH
  }
  return DASHBOARD_PATH
}

const LANDING_ROUTE_NAMES: Record<string, string> = Object.fromEntries(
  ORG_LANDING_ROUTES.map(([name, path]) => [path, name]),
)
Object.assign(LANDING_ROUTE_NAMES, {
  [DASHBOARD_PATH]: 'DashboardHome',
  [MY_INFO_PATH]: 'MyInfo',
})
const ORG_LANDING_PATHS = new Set(ORG_LANDING_ROUTES.map(([, path]) => path))

// A principal's tag/navigation fallback must stay on a route the server
// authorized. Flag-off self-service users have no DashboardHome, so prefer
// their accessible personal landing while preserving the normal matrix.
export function accessibleLandingRoute (principal: LandingPrincipal): string {
  const organizationsEnabled = (principal.organizationsEnabled ?? principal.organizations_enabled) === true
  const routeNames = principal.routeNames ?? principal.route_names ?? []
  const allowed = (name: string): boolean =>
    Array.isArray(routeNames) && (routeNames.includes('*') || routeNames.includes(name))
  const preferred = defaultLandingRoute(principal)
  const preferredName = LANDING_ROUTE_NAMES[preferred]
  if (preferredName && allowed(preferredName) &&
      (!ORG_LANDING_PATHS.has(preferred) || organizationsEnabled)) {
    return preferred
  }
  if (allowed('DashboardHome')) return DASHBOARD_PATH
  if (allowed('MyInfo')) return MY_INFO_PATH
  if (organizationsEnabled && allowed('OrgHome')) return ORG_HOME_PATH
  return DASHBOARD_PATH
}
