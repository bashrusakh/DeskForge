// Use the server-computed Unix timestamp, not browser parsing of a timezone-less
// creation date or the duration alone. Unknown expiry must not look active.
const MAX_TIMESTAMP_MS = 8.64e15

export function shareExpiry(row, now = Date.now()) {
  if (row?.expire === 0) return { kind: 'forever' }
  if (!Number.isSafeInteger(row?.expires_at)) return { kind: 'unknown' }
  const expiresAtMs = row.expires_at * 1000
  if (!Number.isFinite(expiresAtMs) || Math.abs(expiresAtMs) > MAX_TIMESTAMP_MS) {
    return { kind: 'unknown' }
  }
  return { kind: expiresAtMs < now ? 'expired' : 'active' }
}
