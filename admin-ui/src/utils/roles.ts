// Presentation helpers for the console role vocabulary. The API is the
// authority for what a role may do; these mappings never grant access.

export const ACCOUNT_ROLES = Object.freeze(['admin', 'operator', 'auditor', 'self-service'] as const)

const SELF_SERVICE = 'self-service'

const LABEL_KEYS = new Map<string, string>([
  ['admin', 'RoleAdmin'],
  ['operator', 'RoleOperator'],
  ['auditor', 'RoleAuditor'],
  [SELF_SERVICE, 'RoleSelfService'],
])

const HELP_KEYS = new Map<string, string>([
  ['admin', 'RoleAdminHelp'],
  ['operator', 'RoleOperatorHelp'],
  ['auditor', 'RoleAuditorHelp'],
  [SELF_SERVICE, 'RoleSelfServiceHelp'],
])

// The self-service entry is always present, so the final lookup is defined.
const keyFor = (keys: Map<string, string>, role: unknown): string =>
  (typeof role === 'string' ? keys.get(role) : undefined) ?? keys.get(SELF_SERVICE)!

// Unknown, empty and non-string roles fail closed to the least privileged labels.
export function roleLabelKey (role: unknown): string {
  return keyFor(LABEL_KEYS, role)
}

export function roleHelpKey (role: unknown): string {
  return keyFor(HELP_KEYS, role)
}

export function isAdminRole (role: unknown): boolean {
  return role === 'admin'
}
