import { formatDateTime, parseDisplayInstant, type DisplayTimeFormatOptions } from '@/utils/displayTime.ts'

export type ShareExpiryKind = 'forever' | 'unknown' | 'expired' | 'active'

export interface ShareExpiry {
  kind: ShareExpiryKind
  label: string
}

export interface ShareRow {
  expire?: number
  expires_at?: number
}

// Use the server-computed Unix timestamp, not browser parsing of a timezone-less
// creation date or the duration alone. Unknown expiry must not look active.
export function shareExpiry (
  row: ShareRow | null | undefined,
  now: number = Date.now(),
  options: Omit<DisplayTimeFormatOptions, 'mode'> = {},
): ShareExpiry {
  if (row?.expire === 0) return { kind: 'forever', label: '' }
  const expiresAt = row?.expires_at
  if (typeof expiresAt !== 'number' || !Number.isSafeInteger(expiresAt)) return { kind: 'unknown', label: '—' }
  const date = parseDisplayInstant(expiresAt)
  if (!date) return { kind: 'unknown', label: '—' }
  return {
    kind: date.getTime() < now ? 'expired' : 'active',
    label: formatDateTime(date, { withTimeZone: true, ...options }),
  }
}
