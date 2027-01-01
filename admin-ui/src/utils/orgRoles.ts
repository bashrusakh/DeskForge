// Presentation and validation helpers for organization roles. The server is
// the authority for what an organization role may do and for which roles an
// actor may assign.

export const ORG_ROLES = Object.freeze([
  'org_admin', 'org_operator', 'org_auditor', 'org_member',
] as const)
export type OrgRole = typeof ORG_ROLES[number]
export const DEFAULT_ORG_ROLE: OrgRole = 'org_member'

const ORG_ROLE_SET = new Set<string>(ORG_ROLES)

const LABEL_KEYS = new Map<string, string>([
  ['org_admin', 'OrgRoleAdmin'],
  ['org_operator', 'OrgRoleOperator'],
  ['org_auditor', 'OrgRoleAuditor'],
  ['org_member', 'OrgRoleMember'],
])

const HELP_KEYS = new Map<string, string>([
  ['org_admin', 'OrgRoleAdminHelp'],
  ['org_operator', 'OrgRoleOperatorHelp'],
  ['org_auditor', 'OrgRoleAuditorHelp'],
  ['org_member', 'OrgRoleMemberHelp'],
])

export function isValidOrgRole (role: unknown): role is OrgRole {
  return typeof role === 'string' && ORG_ROLE_SET.has(role)
}

export function normalizeOrgRole (role: unknown): OrgRole {
  return isValidOrgRole(role) ? role : DEFAULT_ORG_ROLE
}

export function orgRoleLabelKey (role: unknown): string | null {
  return typeof role === 'string' ? LABEL_KEYS.get(role) ?? null : null
}

export function orgRoleHelpKey (role: unknown): string | null {
  return typeof role === 'string' ? HELP_KEYS.get(role) ?? null : null
}

// Known roles use their localized label; an unrecognized role is shown as the
// stored raw value rather than being mislabeled as a member.
export function orgRoleDisplayLabel (
  role: unknown,
  translate: (key: string) => string,
): string {
  const key = orgRoleLabelKey(role)
  if (key) return translate(key)
  return typeof role === 'string' && role.trim() ? role : translate('OrgRoleUnknown')
}

export function normalizeOrgAssignableRoles (value: unknown): string[] {
  if (!Array.isArray(value)) return []
  const result: string[] = []
  for (const item of value) {
    if (typeof item !== 'string' || item.length === 0) continue
    if (result.includes(item)) continue
    result.push(item)
  }
  return result
}

export function isOrgAdminRole (role: unknown): boolean {
  return role === 'org_admin'
}
