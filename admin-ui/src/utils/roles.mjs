// Presentation helpers for the console role vocabulary. The API is the
// authority for what a role may do; these mappings never grant access.

export const ACCOUNT_ROLES = Object.freeze(['admin', 'operator', 'auditor', 'self-service'])

const SELF_SERVICE = 'self-service'

const LABEL_KEYS = new Map([
  ['admin', 'RoleAdmin'],
  ['operator', 'RoleOperator'],
  ['auditor', 'RoleAuditor'],
  [SELF_SERVICE, 'RoleSelfService'],
])

const HELP_KEYS = new Map([
  ['admin', 'RoleAdminHelp'],
  ['operator', 'RoleOperatorHelp'],
  ['auditor', 'RoleAuditorHelp'],
  [SELF_SERVICE, 'RoleSelfServiceHelp'],
])

// Unknown, empty and non-string roles fail closed to the least privileged labels.
export function roleLabelKey (role) {
  return LABEL_KEYS.get(role) ?? LABEL_KEYS.get(SELF_SERVICE)
}

export function roleHelpKey (role) {
  return HELP_KEYS.get(role) ?? HELP_KEYS.get(SELF_SERVICE)
}

export function isAdminRole (role) {
  return role === 'admin'
}
