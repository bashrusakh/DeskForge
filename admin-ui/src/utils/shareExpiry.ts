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
export function shareExpiry (row: ShareRow | null | undefined, now: number = Date.now()): ShareExpiry {
  if (row?.expire === 0) return { kind: 'forever', label: '' }
  if (!Number.isSafeInteger(row?.expires_at)) return { kind: 'unknown', label: '—' }
  const date = new Date(row.expires_at * 1000)
  if (!Number.isFinite(date.getTime())) return { kind: 'unknown', label: '—' }
  return {
    kind: date.getTime() < now ? 'expired' : 'active',
    label: date.toISOString().replace('T', ' ').replace('.000Z', ' UTC'),
  }
}
