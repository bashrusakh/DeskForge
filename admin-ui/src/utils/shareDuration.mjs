// Durations are seconds, not dates. Keep every nonzero unit so that a
// configured expiry such as 61 seconds is not rounded down to one minute.
export function shareDurationParts(seconds) {
  if (!Number.isSafeInteger(seconds) || seconds <= 0) return null
  const result = []
  for (const [unit, size] of [['day', 86400], ['hour', 3600], ['minute', 60], ['second', 1]]) {
    const value = Math.floor(seconds / size)
    if (value) result.push({ unit, value })
    seconds %= size
  }
  return result
}

export function formatShareDuration(seconds, locale) {
  const parts = shareDurationParts(seconds)
  if (!parts) return null
  return parts.map(({ unit, value }) =>
    new Intl.NumberFormat(locale, { style: 'unit', unit, unitDisplay: 'short' }).format(value),
  ).join(' ')
}
