// Shared pure license display helpers. The server remains authoritative for
// license evaluation and enforcement; these helpers only map bounded server
// values to localized labels and display state.

export type LicenseTagType = 'success' | 'warning' | 'danger' | 'info'
export type LicenseWarningAlertType = 'error' | 'warning' | 'info'
export type LicenseTranslate = (key: string, params?: unknown, num?: number) => string

export interface LicenseWarningLike {
  code?: string
  severity?: string
  days_left?: number
}

export interface LicenseTimingStatus {
  state?: string
  expires_at?: number
  grace_until?: number
  now?: number
  grace_period_seconds?: number
}

export type LicenseDateTimeFormatter = (unix: number, options: { fallback: string }) => string

const FEATURE_LABEL_KEYS = new Map<string, string>([
  ['sso', 'LicenseFeatureSSO'],
  ['ldap', 'LicenseFeatureLDAP'],
  ['audit', 'LicenseFeatureAudit'],
  ['web_client', 'LicenseFeatureWebClient'],
  ['custom_client_builder', 'LicenseFeatureCustomClientBuilder'],
  ['address_book', 'LicenseFeatureAddressBook'],
  ['device_groups', 'LicenseFeatureDeviceGroups'],
  ['api_tokens', 'LicenseFeatureAPITokens'],
  ['multi_user', 'LicenseFeatureMultiUser'],
  ['concurrent_relay_limit', 'LicenseFeatureConcurrentRelayLimit'],
  ['relay_bandwidth_limit', 'LicenseFeatureRelayBandwidthLimit'],
])

const QUOTA_LABEL_KEYS = new Map<string, string>([
  ['users', 'LicenseQuotaUsers'],
  ['managed_devices', 'LicenseQuotaManagedDevices'],
  ['relay_channels', 'LicenseQuotaRelayChannels'],
  ['address_book_entries', 'LicenseQuotaAddressBookEntries'],
  ['assignments', 'LicenseQuotaAssignments'],
])

const STATE_LABEL_KEYS = new Map<string, string>([
  ['not_activated', 'LicenseStateNotActivated'],
  ['valid', 'LicenseStateValid'],
  ['grace', 'LicenseStateGrace'],
  ['expired', 'LicenseStateExpired'],
  ['invalid', 'LicenseStateInvalid'],
  ['revoked', 'LicenseStateRevoked'],
  ['clock_rollback', 'LicenseStateClockRollback'],
])

// Bounded reasons produced by the server evaluator; an unknown reason is
// shown verbatim so a newer server never renders blank.
const STATE_REASON_LABEL_KEYS = new Map<string, string>([
  ['no_license', 'LicenseStateReasonNoLicense'],
  ['license_valid', 'LicenseStateReasonValid'],
  ['grace_period', 'LicenseStateReasonGrace'],
  ['license_expired', 'LicenseStateReasonExpired'],
  ['revoked', 'LicenseStateReasonRevoked'],
  ['clock_rollback', 'LicenseStateReasonClockRollback'],
  ['scope_mismatch', 'LicenseStateReasonScopeMismatch'],
  ['invalid_claims', 'LicenseStateReasonInvalidClaims'],
  ['not_yet_valid', 'LicenseStateReasonNotYetValid'],
  ['unknown_profile', 'LicenseStateReasonUnknownProfile'],
  ['invalid_quotas', 'LicenseStateReasonInvalidQuotas'],
])

const PROFILE_LABEL_KEYS = new Map<string, string>([
  ['off', 'LicenseProfileOff'],
  ['self_hosted', 'LicenseProfileSelfHosted'],
  ['cloud', 'LicenseProfileCloud'],
])

const SOURCE_LABEL_KEYS = new Map<string, string>([
  ['offline_file', 'LicenseSourceOfflineFile'],
  ['cloud', 'LicenseSourceCloud'],
])

const WARNING_LABEL_KEYS = new Map<string, string>([
  ['license_expiring', 'LicenseWarningExpiring'],
  ['license_grace', 'LicenseWarningGrace'],
  ['license_expired', 'LicenseWarningExpired'],
  ['license_revoked', 'LicenseWarningRevoked'],
  ['clock_rollback', 'LicenseWarningClockRollback'],
  ['license_invalid', 'LicenseWarningInvalid'],
  ['license_quotas_invalid', 'LicenseWarningQuotasInvalid'],
  ['license_not_activated', 'LicenseWarningNotActivated'],
  ['license_profile_unknown', 'LicenseWarningProfileUnknown'],
  ['sso_login_entry', 'LicenseWarningSSOLoginEntry'],
])

const PROFILE_TAG_TYPES = new Map<string, LicenseTagType>([
  ['off', 'info'],
  ['self_hosted', 'success'],
  ['cloud', 'warning'],
])

const STATE_TAG_TYPES = new Map<string, LicenseTagType>([
  ['valid', 'success'],
  ['grace', 'warning'],
  ['not_activated', 'info'],
  ['expired', 'danger'],
  ['invalid', 'danger'],
  ['revoked', 'danger'],
  ['clock_rollback', 'danger'],
])

export function licenseProfileLabel (profile: unknown, t: LicenseTranslate): string {
  const value = typeof profile === 'string' ? profile : ''
  return t(PROFILE_LABEL_KEYS.get(value) ?? 'LicenseProfileUnknown')
}

export function licenseStateLabel (state: unknown, t: LicenseTranslate): string {
  const value = typeof state === 'string' ? state : ''
  return t(STATE_LABEL_KEYS.get(value) ?? 'LicenseStateUnknown')
}

export function licenseStateReasonLabel (reason: unknown, t: LicenseTranslate): string {
  if (typeof reason !== 'string') return ''
  const key = STATE_REASON_LABEL_KEYS.get(reason)
  return key ? t(key) : reason
}

export function licenseFeatureLabel (id: unknown, t: LicenseTranslate): string {
  const value = typeof id === 'string' ? id : id === null || id === undefined ? '' : String(id)
  const key = FEATURE_LABEL_KEYS.get(value)
  return key ? t(key) : value
}

export function licenseQuotaLabel (name: unknown, t: LicenseTranslate): string {
  const value = typeof name === 'string' ? name : name === null || name === undefined ? '' : String(name)
  const key = QUOTA_LABEL_KEYS.get(value)
  return key ? t(key) : value
}

export function licenseSourceLabel (source: unknown, t: LicenseTranslate): string {
  const value = typeof source === 'string' ? source : ''
  const key = SOURCE_LABEL_KEYS.get(value)
  return key ? t(key) : value || '—'
}

export function licenseCapOrNone (value: number, t: LicenseTranslate): string | number {
  return value ? value : t('LicenseNoCap')
}

export function licenseQuotaUsageText (
  name: string,
  limit: number,
  usage: Record<string, number> | null | undefined,
  t: LicenseTranslate,
): string {
  const used = usage && Object.prototype.hasOwnProperty.call(usage, name) ? usage[name] : undefined
  return t('LicenseQuotaUsage', { used: used === undefined ? '—' : used, limit })
}

export function licenseGracePeriodDays (seconds: number | null | undefined): number {
  return Math.round((seconds || 0) / 86400)
}

export function licenseDaysLeft (
  status: LicenseTimingStatus | null | undefined,
  fallbackNow?: number | null,
): number | null {
  if (!status?.expires_at) return null
  const target = status.state === 'grace' ? status.grace_until : status.expires_at
  if (!target) return null
  const serverNow = typeof status.now === 'number' && Number.isFinite(status.now) && status.now > 0
    ? status.now
    : null
  const fallback = typeof fallbackNow === 'number' && Number.isFinite(fallbackNow) && fallbackNow > 0
    ? fallbackNow
    : null
  const now = serverNow ?? fallback
  if (now === null) return null
  return Math.max(0, Math.ceil((target - now) / 86400))
}

export function licenseWarningType (warning: LicenseWarningLike | null | undefined): LicenseWarningAlertType {
  const severity = warning?.severity
  return severity === 'error' ? 'error' : severity === 'warning' ? 'warning' : 'info'
}

export function licenseWarningText (warning: LicenseWarningLike | null | undefined, t: LicenseTranslate): string {
  const code = typeof warning?.code === 'string' ? warning.code : ''
  const key = WARNING_LABEL_KEYS.get(code)
  if (key) return t(key, { count: warning?.days_left ?? 0 })
  return code
}

export function licenseProfileTagType (profile: unknown): LicenseTagType {
  const value = typeof profile === 'string' ? profile : ''
  return PROFILE_TAG_TYPES.get(value) ?? 'info'
}

export function licenseStateTagType (state: unknown): LicenseTagType {
  const value = typeof state === 'string' ? state : ''
  return STATE_TAG_TYPES.get(value) ?? 'info'
}

export function licenseIsExpired (status: { enforced?: unknown, state?: unknown } | null | undefined): boolean {
  return status?.enforced === true && status?.state === 'expired'
}

export function licenseIsGrace (status: { enforced?: unknown, state?: unknown } | null | undefined): boolean {
  return status?.enforced === true && status?.state === 'grace'
}

export function formatLicenseTime (
  unix: number | null | undefined,
  formatDateTime: LicenseDateTimeFormatter,
): string {
  return unix ? formatDateTime(unix, { fallback: '—' }) : '—'
}
