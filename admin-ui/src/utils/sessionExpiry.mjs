// Match the API's whole-second expiry check (expired_at < time.Now().Unix()).
// An unexpired timestamp says nothing about whether the account/token is otherwise valid.
export function sessionExpiry(seconds, now = Date.now()) {
  if (!Number.isSafeInteger(seconds) || !Number.isFinite(now)) {
    return { kind: 'unknown', date: null }
  }
  // The API rejects zero and negative timestamps. Do not treat them as unlimited.
  if (seconds <= 0) return { kind: 'expired', date: null }
  const date = new Date(seconds * 1000)
  if (!Number.isFinite(date.getTime())) return { kind: 'unknown', date: null }
  return { kind: seconds < Math.floor(now / 1000) ? 'expired' : 'current', date }
}
