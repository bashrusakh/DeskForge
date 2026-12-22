// Pure display-time helpers shared by every Admin UI surface. No Vue/Pinia
// imports: callers supply the reactive locale and effective time zone.

export const DISPLAY_TIMEZONE_STORAGE_KEY = 'display-timezone'
export const BROWSER_TIMEZONE = 'browser'

export type DisplayTimeMode = 'datetime' | 'date' | 'time'

export interface DisplayTimeFormatOptions {
  locale?: string
  timeZone?: string
  mode?: DisplayTimeMode
  withTimeZone?: boolean
  fallback?: string
}

export interface StorageReader {
  getItem: (key: string) => string | null
}

export interface StorageWriter {
  setItem: (key: string, value: string) => void
}

const DEFAULT_FALLBACK = '—'
const MAX_UNIX_SECONDS = 253402300799 // 9999-12-31T23:59:59Z; rejects millisecond values.
const UTC_ZONES = new Set(['utc', 'etc/utc', 'gmt', 'etc/gmt'])

const FALLBACK_TIME_ZONES = [
  'Africa/Cairo', 'Africa/Johannesburg', 'Africa/Lagos', 'Africa/Nairobi',
  'America/Argentina/Buenos_Aires', 'America/Chicago', 'America/Denver',
  'America/Los_Angeles', 'America/Mexico_City', 'America/New_York',
  'America/Phoenix', 'America/Sao_Paulo', 'America/Toronto', 'America/Vancouver',
  'Asia/Bangkok', 'Asia/Dubai', 'Asia/Hong_Kong', 'Asia/Kolkata', 'Asia/Seoul',
  'Asia/Shanghai', 'Asia/Singapore', 'Asia/Taipei', 'Asia/Tokyo',
  'Australia/Sydney', 'Europe/Amsterdam', 'Europe/Berlin', 'Europe/London',
  'Europe/Madrid', 'Europe/Moscow', 'Europe/Paris', 'Europe/Rome',
  'Europe/Warsaw', 'Pacific/Auckland', 'Pacific/Honolulu', 'UTC',
]

function appStorage (): (StorageReader & StorageWriter) | null {
  try {
    return typeof localStorage === 'undefined' ? null : localStorage
  } catch {
    return null
  }
}

export function appLocaleTag (lang: unknown): string {
  if (typeof lang !== 'string') return 'en'
  const key = lang.trim()
  if (key === 'zh-CN' || key === 'zh_CN' || key === 'zh') return 'zh-CN'
  if (key === 'ru' || key.startsWith('ru-')) return 'ru'
  if (key === 'en' || key.startsWith('en-')) return 'en'
  return 'en'
}

function safeLocale (locale: unknown): string {
  if (typeof locale !== 'string' || !locale.trim()) return 'en'
  const candidate = locale.trim().replace(/_/g, '-')
  try {
    const supported = Intl.DateTimeFormat.supportedLocalesOf([candidate])
    return supported.length ? supported[0] : 'en'
  } catch {
    return 'en'
  }
}

export function isValidTimeZone (value: unknown): value is string {
  if (typeof value !== 'string') return false
  const zone = value.trim()
  if (!zone || zone === BROWSER_TIMEZONE) return false
  try {
    new Intl.DateTimeFormat('en', { timeZone: zone })
    return true
  } catch {
    return false
  }
}

export function normalizeDisplayTimezone (value: unknown): string {
  if (value === BROWSER_TIMEZONE) return BROWSER_TIMEZONE
  if (typeof value === 'string') {
    const candidate = value.trim()
    if (candidate === BROWSER_TIMEZONE) return BROWSER_TIMEZONE
    if (isValidTimeZone(candidate)) return candidate
  }
  return BROWSER_TIMEZONE
}

export function readDisplayTimezone (storage?: StorageReader | null): string {
  try {
    const source = storage === undefined ? appStorage() : storage
    return normalizeDisplayTimezone(source?.getItem(DISPLAY_TIMEZONE_STORAGE_KEY))
  } catch {
    return BROWSER_TIMEZONE
  }
}

export function writeDisplayTimezone (value: unknown, storage?: StorageWriter | null): string {
  const normalized = normalizeDisplayTimezone(value)
  try {
    const target = storage === undefined ? appStorage() : storage
    target?.setItem(DISPLAY_TIMEZONE_STORAGE_KEY, normalized)
  } catch {
    // Storage can be unavailable (private mode, quota); the live preference still applies.
  }
  return normalized
}

export function resolveEffectiveTimeZone (preference?: unknown): string {
  const normalized = normalizeDisplayTimezone(preference)
  if (normalized !== BROWSER_TIMEZONE) return normalized
  try {
    const resolved = Intl.DateTimeFormat().resolvedOptions().timeZone
    return isValidTimeZone(resolved) ? resolved.trim() : 'UTC'
  } catch {
    return 'UTC'
  }
}

let cachedTimeZoneOptions: string[] | null = null

export function timeZoneOptions (): string[] {
  if (cachedTimeZoneOptions) return cachedTimeZoneOptions
  let supported: unknown[] = []
  try {
    const intl = Intl as typeof Intl & { supportedValuesOf?: (key: string) => string[] }
    if (typeof intl.supportedValuesOf === 'function') {
      supported = intl.supportedValuesOf('timeZone')
    }
  } catch {
    supported = []
  }
  if (!Array.isArray(supported) || !supported.length) supported = FALLBACK_TIME_ZONES
  const zones = new Set<string>()
  for (const value of supported) {
    if (typeof value !== 'string') continue
    const zone = value.trim()
    if (!zone || zone === BROWSER_TIMEZONE || !isValidTimeZone(zone)) continue
    zones.add(zone)
  }
  zones.delete('UTC')
  const sorted = [...zones].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
  cachedTimeZoneOptions = ['UTC', ...sorted]
  return cachedTimeZoneOptions
}

const offsetFormatterCache = new Map<string, Intl.DateTimeFormat>()

function isUtcZone (zone: string): boolean {
  return UTC_ZONES.has(zone.toLowerCase())
}

export function timeZoneOffsetLabel (zone: string, locale?: string, date: Date = new Date()): string {
  const safeZone = isValidTimeZone(zone) ? zone.trim() : 'UTC'
  if (isUtcZone(safeZone)) return 'UTC'
  const safeLoc = safeLocale(locale)
  const when = date instanceof Date && Number.isFinite(date.getTime()) ? date : new Date()
  try {
    const key = `${safeLoc}\u0000${safeZone}`
    let formatter = offsetFormatterCache.get(key)
    if (!formatter) {
      formatter = new Intl.DateTimeFormat(safeLoc, { timeZone: safeZone, timeZoneName: 'shortOffset' })
      offsetFormatterCache.set(key, formatter)
    }
    const offset = formatter.formatToParts(when).find(part => part.type === 'timeZoneName')?.value
    return offset || safeZone
  } catch {
    return isUtcZone(safeZone) ? 'UTC' : safeZone
  }
}

export function timeZoneLabel (zone: string, locale?: string, date: Date = new Date()): string {
  if (!isValidTimeZone(zone)) return typeof zone === 'string' ? zone : ''
  const safeZone = zone.trim()
  if (isUtcZone(safeZone)) return 'UTC'
  const offset = timeZoneOffsetLabel(safeZone, locale, date)
  return offset ? `${safeZone} (${offset})` : safeZone
}

function utcMillis (
  year: number, month: number, day: number,
  hour: number, minute: number, second: number, millisecond: number,
): number {
  // setUTCFullYear avoids Date.UTC's 1900 offset for years 0..99.
  const date = new Date(0)
  date.setUTCFullYear(year, month - 1, day)
  date.setUTCHours(hour, minute, second, millisecond)
  return date.getTime()
}

function fromUnixSeconds (seconds: number): Date | null {
  if (!Number.isFinite(seconds) || seconds <= 0 || seconds > MAX_UNIX_SECONDS) return null
  const date = new Date(seconds * 1000)
  return Number.isFinite(date.getTime()) ? date : null
}

const DATE_ONLY = /^(\d{4})-(\d{2})-(\d{2})$/
const DATE_TIME = /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,9}))?)?(?:([zZ])|([+-])(\d{2}):?(\d{2}))?$/
const NUMERIC = /^\d+(?:\.\d+)?$/

export function parseDisplayInstant (value: unknown): Date | null {
  if (value instanceof Date) return Number.isFinite(value.getTime()) ? value : null
  if (typeof value === 'number') return fromUnixSeconds(value)
  if (typeof value !== 'string') return null
  const text = value.trim()
  if (!text) return null
  if (NUMERIC.test(text)) return fromUnixSeconds(Number(text))
  // Go's zero time is not a real event timestamp.
  if (/^0001-01-01(?:[T ]|$)/.test(text)) return null

  const dateOnly = DATE_ONLY.exec(text)
  if (dateOnly) {
    const year = Number(dateOnly[1]), month = Number(dateOnly[2]), day = Number(dateOnly[3])
    const millis = utcMillis(year, month, day, 0, 0, 0, 0)
    const date = new Date(millis)
    if (!Number.isFinite(millis) ||
        date.getUTCFullYear() !== year || date.getUTCMonth() !== month - 1 || date.getUTCDate() !== day) {
      return null
    }
    return date
  }

  const match = DATE_TIME.exec(text)
  if (!match) return null
  const year = Number(match[1]), month = Number(match[2]), day = Number(match[3])
  const hour = Number(match[4]), minute = Number(match[5]), second = match[6] === undefined ? 0 : Number(match[6])
  const fraction = match[7] === undefined ? 0 : Number((match[7] + '000').slice(0, 3))
  if (month < 1 || month > 12 || hour > 23 || minute > 59 || second > 59) return null
  const localMillis = utcMillis(year, month, day, hour, minute, second, fraction)
  const localDate = new Date(localMillis)
  if (!Number.isFinite(localMillis) ||
      localDate.getUTCFullYear() !== year || localDate.getUTCMonth() !== month - 1 || localDate.getUTCDate() !== day ||
      localDate.getUTCHours() !== hour || localDate.getUTCMinutes() !== minute || localDate.getUTCSeconds() !== second) {
    return null
  }

  let offsetMinutes = 0
  if (match[8] === undefined && match[9] !== undefined) {
    const offsetHour = Number(match[10]), offsetMinute = Number(match[11])
    if (offsetHour > 23 || offsetMinute > 59) return null
    offsetMinutes = (match[9] === '-' ? -1 : 1) * (offsetHour * 60 + offsetMinute)
  }
  const utc = new Date(localMillis - offsetMinutes * 60 * 1000)
  return Number.isFinite(utc.getTime()) ? utc : null
}

const FORMAT_OPTIONS: Record<DisplayTimeMode, Intl.DateTimeFormatOptions> = {
  datetime: {
    year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
  },
  date: { year: 'numeric', month: '2-digit', day: '2-digit' },
  time: { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' },
}

const formatterCache = new Map<string, Intl.DateTimeFormat>()

function getFormatter (locale: string, zone: string, mode: DisplayTimeMode): Intl.DateTimeFormat | null {
  const key = `${locale}\u0000${zone}\u0000${mode}`
  const cached = formatterCache.get(key)
  if (cached) return cached
  try {
    const formatter = new Intl.DateTimeFormat(locale, { ...FORMAT_OPTIONS[mode], timeZone: zone })
    formatterCache.set(key, formatter)
    return formatter
  } catch {
    return null
  }
}

function formatZone (timeZone: unknown): string {
  if (timeZone === undefined || timeZone === null || timeZone === '' || timeZone === BROWSER_TIMEZONE) {
    return resolveEffectiveTimeZone(BROWSER_TIMEZONE)
  }
  return isValidTimeZone(timeZone) ? timeZone.trim() : 'UTC'
}

function formatMode (mode: unknown): DisplayTimeMode {
  return mode === 'date' || mode === 'time' ? mode : 'datetime'
}

export function formatDateTime (value: unknown, options: DisplayTimeFormatOptions = {}): string {
  const fallback = options.fallback ?? DEFAULT_FALLBACK
  try {
    const date = parseDisplayInstant(value)
    if (!date) return fallback
    const mode = formatMode(options.mode)
    let locale = safeLocale(options.locale)
    let zone = formatZone(options.timeZone)
    let formatter = getFormatter(locale, zone, mode)
    if (!formatter) {
      locale = 'en'
      zone = 'UTC'
      formatter = getFormatter(locale, zone, mode)
    }
    if (!formatter) return fallback
    const formatted = formatter.format(date)
    if (!options.withTimeZone) return formatted
    return `${formatted} (${timeZoneOffsetLabel(zone, locale, date)})`
  } catch {
    return fallback
  }
}
