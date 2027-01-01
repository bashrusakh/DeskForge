// Canonical organization portal permissions from the admin API payload. The
// server remains the authority for every organization operation; these values
// only drive presentation in the admin UI.

export const ORG_PERMISSIONS = [
  'org.read',
  'org.license.read',
  'org.users.read',
  'org.users.create',
  'org.users.update',
  'org.users.delete',
  'org.users.password_reset',
  'org.roles.assign',
  'org.devices.read',
  'org.devices.update',
  'org.devices.assign',
  'org.devices.delete',
  'org.groups.read',
  'org.groups.manage',
  'org.audit.read',
] as const

export type OrgPermission = typeof ORG_PERMISSIONS[number]

export const ORG_PERMISSION = {
  read: 'org.read',
  licenseRead: 'org.license.read',
  usersRead: 'org.users.read',
  usersCreate: 'org.users.create',
  usersUpdate: 'org.users.update',
  usersDelete: 'org.users.delete',
  usersPasswordReset: 'org.users.password_reset',
  rolesAssign: 'org.roles.assign',
  devicesRead: 'org.devices.read',
  devicesUpdate: 'org.devices.update',
  devicesAssign: 'org.devices.assign',
  devicesDelete: 'org.devices.delete',
  groupsRead: 'org.groups.read',
  groupsManage: 'org.groups.manage',
  auditRead: 'org.audit.read',
} as const satisfies Record<string, OrgPermission>

const ORG_PERMISSION_SET = new Set<string>(ORG_PERMISSIONS)

export function isOrgPermission (value: unknown): value is OrgPermission {
  return typeof value === 'string' && ORG_PERMISSION_SET.has(value)
}

export function normalizeOrgPermissions (value: unknown): OrgPermission[] {
  if (!Array.isArray(value)) return []
  const result: OrgPermission[] = []
  for (const item of value) {
    if (!isOrgPermission(item) || result.includes(item)) continue
    result.push(item)
  }
  return result
}
