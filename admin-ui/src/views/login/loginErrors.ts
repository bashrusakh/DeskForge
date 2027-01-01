// Pure mapping for admin login rejections. The server envelope remains the
// authority; only the exact bounded disabled-organization error gets the
// dedicated inline explanation while other failures keep error feedback.

const DISABLED_ORGANIZATION_MESSAGE = 'organization is disabled'
const ENROLLMENT_REQUIRED_MESSAGE = 'administrator must enroll two-factor authentication in the web admin panel'
const ENROLLMENT_UNAVAILABLE_MESSAGE = 'administrator two-factor enrollment requires SECRET_ENCRYPTION_KEY'

export type LoginPolicyMessageKey = 'MFAEnrollmentRequired' | 'MFAOrgAdminEnrollmentUnavailable'

type UnknownRecord = Record<string, unknown>

const asRecord = (value: unknown): UnknownRecord =>
  typeof value === 'object' && value !== null ? value as UnknownRecord : {}

const responseEnvelope = (error: unknown): UnknownRecord => {
  const record = asRecord(error)
  return asRecord(asRecord(record.response).data)
}

const looksLikeRequestRejection = (record: UnknownRecord): boolean =>
  record.isAdminApiError === true ||
  typeof record.code === 'number' ||
  typeof record.code === 'string' ||
  record.interceptorHandled === true ||
  asRecord(record.response).status !== undefined

export function loginRejectionMessage (error: unknown): string {
  const record = asRecord(error)
  const envelope = responseEnvelope(error)
  for (const value of [record.message, envelope.message]) {
    if (typeof value === 'string' && value.trim()) return value
  }
  return ''
}

export function loginFailureMessage (error: unknown): string {
  const record = asRecord(error)
  if (typeof error !== 'object' || error === null || !looksLikeRequestRejection(record)) return ''
  return loginRejectionMessage(error) || 'error'
}

function boundedCode101Message (error: unknown, expected: string): boolean {
  const record = asRecord(error)
  const envelope = responseEnvelope(error)
  const code = typeof record.code === 'number' ? record.code : envelope.code
  if (code !== 101) return false
  const message = typeof envelope.message === 'string' ? envelope.message : record.message
  return message === expected
}

export function isOrganizationDisabledLoginError (error: unknown): boolean {
  return boundedCode101Message(error, DISABLED_ORGANIZATION_MESSAGE)
}

export function loginPolicyMessageKey (error: unknown): LoginPolicyMessageKey | null {
  if (boundedCode101Message(error, ENROLLMENT_REQUIRED_MESSAGE)) return 'MFAEnrollmentRequired'
  if (boundedCode101Message(error, ENROLLMENT_UNAVAILABLE_MESSAGE)) return 'MFAOrgAdminEnrollmentUnavailable'
  return null
}
