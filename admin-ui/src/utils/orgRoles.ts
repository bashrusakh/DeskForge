// Presentation and validation helpers for organization roles. The server is
// the authority for what an organization role may do.

export const ORG_ROLES = Object.freeze(['org_admin', 'org_member'] as const)
export type OrgRole = typeof ORG_ROLES[number]
export const DEFAULT_ORG_ROLE: OrgRole = 'org_member'

const ORG_ROLE_SET = new Set<string>(ORG_ROLES)

const LABEL_KEYS = new Map<string, string>([
  ['org_admin', 'OrgRoleAdmin'],
  ['org_member', 'OrgRoleMember'],
])

const HELP_KEYS = new Map<string, string>([
  ['org_admin', 'OrgRoleAdminHelp'],
  ['org_member', 'OrgRoleMemberHelp'],
])

export function isValidOrgRole (role: unknown): role is OrgRole {
  return typeof role === 'string' && ORG_ROLE_SET.has(role)
}

export function normalizeOrgRole (role: unknown): OrgRole {
  return isValidOrgRole(role) ? role : DEFAULT_ORG_ROLE
}

export function orgRoleLabelKey (role: unknown): string {
  return LABEL_KEYS.get(normalizeOrgRole(role)) ?? 'OrgRoleMember'
}

export function orgRoleHelpKey (role: unknown): string {
  return HELP_KEYS.get(normalizeOrgRole(role)) ?? 'OrgRoleMemberHelp'
}

export function isOrgAdminRole (role: unknown): boolean {
  return role === 'org_admin'
}
