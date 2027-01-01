import type { OrgLicenseStatus } from '@/types/api'
import { isOrgRoute } from '@/utils/orgContext'
import {
  licenseQuotaLabel,
  type LicenseTranslate,
} from '@/views/license/licenseLabels'

export type OrgTranslate = LicenseTranslate

export function showsOrgLicenseExpiredBanner (
  route: { name?: unknown; path?: unknown; meta?: unknown } | null | undefined,
  mutationBlockedByLicense: boolean,
): boolean {
  if (!mutationBlockedByLicense || !isOrgRoute(route)) return false
  const name = route?.name
  const path = typeof route?.path === 'string' ? route.path.split(/[?#]/, 1)[0] : ''
  const isHome = name === 'OrgHome' || path === '/org' || path === '/org/'
  const isLicense = name === 'OrgLicense' || path === '/org/license' || path === '/org/license/'
  return !isHome && !isLicense
}

export const ORG_QUOTA_NAMES = ['users', 'managed_devices', 'assignments', 'address_book_entries'] as const
export type OrgQuotaName = typeof ORG_QUOTA_NAMES[number]
const ORG_QUOTA_SET = new Set<string>(ORG_QUOTA_NAMES)

export function orgCountValue (value: unknown): number | null {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 ? value : null
}

export function orgCountText (value: unknown): string {
  const count = orgCountValue(value)
  return count === null ? '—' : String(count)
}

export interface OrgSeatSummary {
  used: number | null
  limit: number | null
  unlimited: boolean
  overLimit: boolean
  remaining: number | null
}

export function orgSeatSummary (
  source: { seat_limit?: unknown, seats_used?: unknown } | null | undefined,
): OrgSeatSummary {
  const used = orgCountValue(source?.seats_used)
  const limit = orgCountValue(source?.seat_limit)
  const unlimited = limit === 0
  const remaining = used !== null && limit !== null && limit > 0 ? Math.max(0, limit - used) : null
  const overLimit = used !== null && limit !== null && limit > 0 && used > limit
  return { used, limit, unlimited, overLimit, remaining }
}

export function orgLimitText (limit: unknown, t: OrgTranslate): string {
  const value = orgCountValue(limit)
  if (value === null) return '—'
  return value === 0 ? t('OrgUnlimited') : String(value)
}

export function orgSeatUsedText (
  source: { seat_limit?: unknown, seats_used?: unknown } | null | undefined,
): string {
  return orgCountText(source?.seats_used)
}

export function orgSeatLimitText (
  source: { seat_limit?: unknown, seats_used?: unknown } | null | undefined,
  t: OrgTranslate,
): string {
  return orgLimitText(source?.seat_limit, t)
}

export function orgSeatUsageText (
  source: { seat_limit?: unknown, seats_used?: unknown } | null | undefined,
  t: OrgTranslate,
): string {
  return t('OrgSeatUsage', {
    used: orgSeatUsedText(source),
    limit: orgSeatLimitText(source, t),
  })
}

export interface OrgLicenseWarning {
  code: string
  severity: string
  days_left?: number
}

export interface OrgLicenseProjection {
  profile: string
  enforced: boolean
  state: string
  state_reason: string
  features: string[]
  denied_features: string[]
  quotas: Record<string, number>
  usage: Record<string, number>
  over_quota: string[]
  expires_at: number
  grace_until: number
  warnings: OrgLicenseWarning[]
  grace_period_seconds: number
  now: number
  seat_limit: number | null
  seats_used: number | null
}

const recordOf = (value: unknown): Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {}

const stringList = (value: unknown): string[] =>
  Array.isArray(value) ? value.filter((item): item is string => typeof item === 'string') : []

const nonNegativeNumber = (value: unknown): number =>
  typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : 0

const orgQuotaMap = (value: unknown): Record<string, number> => {
  const source = recordOf(value)
  const result: Record<string, number> = {}
  for (const name of ORG_QUOTA_NAMES) {
    if (!Object.prototype.hasOwnProperty.call(source, name)) continue
    const raw = source[name]
    if (typeof raw === 'number' && Number.isFinite(raw) && raw >= 0) result[name] = raw
  }
  return result
}

const orgWarningList = (value: unknown): OrgLicenseWarning[] => {
  if (!Array.isArray(value)) return []
  return value.map(item => {
    const record = recordOf(item)
    const warning: OrgLicenseWarning = {
      code: typeof record.code === 'string' ? record.code : '',
      severity: typeof record.severity === 'string' ? record.severity : '',
    }
    if (typeof record.days_left === 'number' && Number.isFinite(record.days_left)) {
      warning.days_left = record.days_left
    }
    return warning
  })
}

export function projectOrgLicense (data: OrgLicenseStatus | null | undefined): OrgLicenseProjection {
  const record = recordOf(data)
  return {
    profile: typeof record.profile === 'string' && record.profile ? record.profile : 'off',
    enforced: record.enforced === true,
    state: typeof record.state === 'string' && record.state ? record.state : 'not_activated',
    state_reason: typeof record.state_reason === 'string' ? record.state_reason : '',
    features: stringList(record.features),
    denied_features: stringList(record.denied_features),
    quotas: orgQuotaMap(record.quotas),
    usage: orgQuotaMap(record.usage),
    over_quota: stringList(record.over_quota).filter(name => ORG_QUOTA_SET.has(name)),
    expires_at: nonNegativeNumber(record.expires_at),
    grace_until: nonNegativeNumber(record.grace_until),
    warnings: orgWarningList(record.warnings),
    grace_period_seconds: nonNegativeNumber(record.grace_period_seconds),
    now: nonNegativeNumber(record.now),
    seat_limit: orgCountValue(record.seat_limit),
    seats_used: orgCountValue(record.seats_used),
  }
}

export interface OrgQuotaRow {
  name: string
  limit: number
  used: number | null
  remaining: number | null
  unlimited: boolean
  overQuota: boolean
}

export function orgQuotaRows (license: OrgLicenseProjection | null | undefined): OrgQuotaRow[] {
  if (!license) return []
  const overQuota = new Set(license.over_quota)
  return ORG_QUOTA_NAMES.flatMap(name => {
    if (!Object.prototype.hasOwnProperty.call(license.quotas, name)) return []
    const limit = license.quotas[name] ?? 0
    const used = Object.prototype.hasOwnProperty.call(license.usage, name) ? license.usage[name] ?? null : null
    const unlimited = limit === 0
    const over = !unlimited && (overQuota.has(name) || (used !== null && used > limit))
    const remaining = unlimited || used === null ? null : Math.max(0, limit - used)
    return [{
      name,
      limit,
      used,
      remaining,
      unlimited,
      overQuota: over,
    }]
  })
}

export function orgQuotaLimitText (row: OrgQuotaRow, t: OrgTranslate): string {
  return orgLimitText(row.limit, t)
}

export function orgQuotaUsedText (row: OrgQuotaRow): string {
  return row.used === null ? '—' : String(row.used)
}

export function orgQuotaRemainingText (row: OrgQuotaRow): string {
  if (row.unlimited || row.remaining === null) return '—'
  return String(row.remaining)
}

export interface OrgOverQuotaEntry {
  name: string
  text: string
}

export function orgOverQuotaEntries (
  license: OrgLicenseProjection | null | undefined,
  t: OrgTranslate,
): OrgOverQuotaEntry[] {
  return orgQuotaRows(license)
    .filter(row => row.overQuota)
    .map(row => ({
      name: row.name,
      text: t('LicenseOverQuotaEntry', {
        name: licenseQuotaLabel(row.name, t),
        used: row.used === null ? '—' : row.used,
        limit: orgQuotaLimitText(row, t),
      }),
    }))
}
