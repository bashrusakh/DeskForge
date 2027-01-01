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

export function orgErrorCode (error: unknown): number | null {
  const record = errorRecord(error)
  const response = errorRecord(record.response)
  return numericCode(record.code) ?? numericCode(response.status)
}

const orgValidationErrorKey = (message: string): string => {
  if (/item[\s_-]*not[\s_-]*found|данные не найдены|数据不存在/.test(message)) {
    return 'OrgErrorItemNotFound'
  }
  if (/params[\s_-]*(?:validation[\s_-]*failed|error)|ошибка параметра|参数错误/.test(message)) {
    return 'OrgErrorParamsInvalid'
  }
  if (/last[\s_-]*active[\s_-]*organization[\s_-]*administrator|last[\s_-]*admin/.test(message)) {
    return 'OrgErrorLastAdmin'
  }
  if (/org_role[\s_-]*(?:is[\s_-]*)?not[\s_-]*valid|invalid[\s_-]*org_role/.test(message)) {
    return 'OrgErrorInvalidRole'
  }
  if (/global roles cannot be assigned here/.test(message)) return 'OrgErrorRoleAssignForbidden'
  if (/cannot change your own organization role/.test(message)) return 'OrgErrorSelfRole'
  if (/cannot change your own status/.test(message)) return 'OrgErrorSelfStatus'
  if (/cannot delete your own account/.test(message)) return 'OrgErrorSelfDelete'
  if (/verified[\s_-]*device[\s_-]*assignment|verified[\s_-]*assignment/.test(message)) {
    return 'OrgErrorVerifiedAssignment'
  }
  if (/group must belong to the organization/.test(message)) return 'OrgErrorGroupInvalid'
  if (/username already exists/.test(message)) return 'OrgErrorUsernameExists'
  if (/email already exists/.test(message)) return 'OrgErrorEmailExists'
  if (/the operation failed|операция не удалась|操作失败/.test(message)) {
    return 'OrgErrorOperationFailed'
  }
  return ORG_ERROR_FALLBACK
}

const orgAccessErrorKey = (message: string): string => {
  if (/role[\s_-]*assign|assign[\s_-]*role|org_role.*assign|global roles cannot be assigned/.test(message)) {
    return 'OrgErrorRoleAssignForbidden'
  }
  if (/target[\s_-]*privilege|target[\s_-]*role|higher[\s_-]*privileged|privilege.*(?:target|account)|cannot manage.*(?:administrator|privileged)/.test(message)) {
    return 'OrgErrorTargetForbidden'
  }
  return 'OrgErrorPermissionDenied'
}

export function orgErrorKey (error: unknown, cachedLicense?: OrgLicenseHint | null): string {
  const record = errorRecord(error)
  const response = errorRecord(record.response)
  const code = numericCode(record.code) ?? numericCode(response.status)
  const message = errorMessage(record).toLowerCase()
  if (code === 403) return orgAccessErrorKey(message)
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
  if (code === 101) return orgValidationErrorKey(message)
  return ORG_ERROR_FALLBACK
}
