// Pure mapping for admin login rejections. The server envelope remains the
// authority; only the exact bounded disabled-organization error gets the
// dedicated inline explanation while other failures keep error feedback.

const DISABLED_ORGANIZATION_MESSAGE = 'organization is disabled'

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

export function isOrganizationDisabledLoginError (error: unknown): boolean {
  const record = asRecord(error)
  const envelope = responseEnvelope(error)
  const code = typeof record.code === 'number' ? record.code : envelope.code
  if (code !== 101) return false
  const message = typeof envelope.message === 'string' ? envelope.message : record.message
  return message === DISABLED_ORGANIZATION_MESSAGE
}
