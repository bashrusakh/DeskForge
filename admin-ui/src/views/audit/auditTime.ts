import { formatDateTime, parseDisplayInstant, type DisplayTimeFormatOptions } from '@/utils/displayTime.ts'

export type AuditTimeOptions = Omit<DisplayTimeFormatOptions, 'mode'>

export function formatAuditInstant (seconds: unknown, options: AuditTimeOptions = {}): string | null {
  const date = parseDisplayInstant(seconds)
  if (!date) return options.fallback ?? null
  return formatDateTime(date, {
    ...options,
    withTimeZone: options.withTimeZone ?? true,
  })
}

export interface AuditConnRow {
  created_at?: unknown
  created_at_unix?: unknown
  close_time?: unknown
  [key: string]: unknown
}

// created_at_unix is the authoritative instant; older rows without it keep the
// raw offset-less text and a localized unknown-zone marker. Both instants use
// the same selected display zone and an explicit zone suffix.
export function formatAuditConnRow (
  row: AuditConnRow,
  unknownTimezone: string,
  options: AuditTimeOptions = {},
): Record<string, unknown> {
  const { created_at_unix, ...rest } = row
  const fallback = options.fallback ?? '-'
  const hasUnixInstant = created_at_unix !== undefined && created_at_unix !== null && created_at_unix !== ''
  const created = hasUnixInstant
    ? (formatAuditInstant(created_at_unix, options) ?? fallback)
    : (typeof row.created_at === 'string' && row.created_at && !row.created_at.startsWith('0001-')
        ? row.created_at + ' (' + unknownTimezone + ')'
        : '-')
  return {
    ...rest,
    created_at: created,
    close_time: formatAuditInstant(row.close_time, options) ?? fallback,
  }
}
