import { isAdminRole } from './roles.ts'

// Mirrors the server's mandatory-MFA subject predicate. The server remains the
// authority for whether a factor is required; this selects warning subjects.
export type MfaPolicySubject = 'admin' | 'org_admin' | null

export interface MfaPolicyPrincipal {
  role?: unknown
  org_role?: unknown
  organizations_enabled?: unknown
}

export function mfaPolicySubject (user: MfaPolicyPrincipal | null | undefined): MfaPolicySubject {
  if (!user) return null
  if (isAdminRole(user.role)) return 'admin'
  if (user.organizations_enabled === true && user.role === 'self-service' && user.org_role === 'org_admin') {
    return 'org_admin'
  }
  return null
}

export function mfaWarningApplies (user: MfaPolicyPrincipal | null | undefined): boolean {
  return mfaPolicySubject(user) !== null
}
