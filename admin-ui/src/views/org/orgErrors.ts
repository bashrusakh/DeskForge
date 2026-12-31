// Pure mapping from organization API rejections to localized message keys.
// The server envelope remains authoritative; unknown failures use the generic
// key so callers still render a localized message.

export const ORG_ERROR_FALLBACK = 'OrgRequestFailed'

interface OrgLicenseHint {
  enforced?: unknown
  state?: unknown
}

const numericCode = (value: unknown): number | null => {
  if (typeof value === 'number' && Number.isFinite(value)) return value
  if (typeof value === 'string' && /^\d+$/.test(value)) {
    const parsed = Number(value)
    return Number.isSafeInteger(parsed) ? parsed : null
  }
  return null
}

const errorRecord = (value: unknown): Record<string, unknown> =>
  typeof value === 'object' && value !== null ? value as Record<string, unknown> : {}

const errorMessage = (record: Record<string, unknown>): string => {
  if (typeof record.message === 'string' && record.message) return record.message
  const response = errorRecord(record.response)
  const data = errorRecord(response.data)
  if (typeof data.message === 'string') return data.message
  return ''
}

export function orgErrorKey (error: unknown, cachedLicense?: OrgLicenseHint | null): string {
  const record = errorRecord(error)
  const response = errorRecord(record.response)
  const code = numericCode(record.code) ?? numericCode(response.status)
  const message = errorMessage(record).toLowerCase()
  if (code === 402) {
    if (/license[\s_-]*expired/.test(message)) return 'OrgErrorLicenseExpired'
    if (/feature|not[\s_-]*included/.test(message)) return 'OrgErrorFeatureNotIncluded'
    if (cachedLicense?.enforced === true && cachedLicense?.state === 'expired') return 'OrgErrorLicenseExpired'
    return 'OrgErrorFeatureNotIncluded'
  }
  if (code === 409) {
    if (/seat/.test(message)) return 'OrgErrorSeatLimit'
    if (/user[\s_-]*quota|quota[\s_-]*exceeded:\s*users?/.test(message)) return 'OrgErrorUsersQuota'
    return 'OrgErrorQuotaExceeded'
  }
  return ORG_ERROR_FALLBACK
}
