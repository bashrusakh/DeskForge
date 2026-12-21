// Match model.MaxShareExpirySeconds (Go time.Duration in whole seconds).
const maxDurationSeconds = 9223372036
const supportedLocales = new Set(['en', 'ru', 'zh-CN'])
const formatters = new Map<string, Intl.NumberFormat>()

export type DurationUnit = 'day' | 'hour' | 'minute' | 'second'
export interface ShareDurationPart {
  unit: DurationUnit
  value: number
}

function unitFormatter (locale: string, unit: DurationUnit, unitDisplay: 'short' | 'long'): Intl.NumberFormat {
  // The persisted app language is not necessarily a valid locale tag.
  const language = supportedLocales.has(locale) ? locale : 'en'
  const key = language + ':' + unit + ':' + unitDisplay
  const existing = formatters.get(key)
  if (existing) return existing
  const formatter = new Intl.NumberFormat(language, { style: 'unit', unit, unitDisplay })
  formatters.set(key, formatter)
  return formatter
}

// Durations are seconds, not dates. Keep every nonzero unit so that a
// configured expiry such as 61 seconds is not rounded down to one minute.
export function shareDurationParts (seconds: number): ShareDurationPart[] | null {
  if (!Number.isSafeInteger(seconds) || seconds <= 0 || seconds > maxDurationSeconds) return null
  const result: ShareDurationPart[] = []
  for (const [unit, size] of [['day', 86400], ['hour', 3600], ['minute', 60], ['second', 1]] as const) {
    const value = Math.floor(seconds / size)
    if (value) result.push({ unit, value })
    seconds %= size
  }
  return result
}

export function formatShareDuration (seconds: number, locale: string): string | null {
  const parts = shareDurationParts(seconds)
  if (!parts) return null
  return parts.map(({ unit, value }) =>
    unitFormatter(locale, unit, 'short').format(value),
  ).join(' ')
}

export function formatShareDurationSeconds (seconds: number, locale: string): string | undefined {
  if (!Number.isSafeInteger(seconds) || seconds <= 0 || seconds > maxDurationSeconds) return undefined
  return unitFormatter(locale, 'second', 'long').format(seconds)
}
