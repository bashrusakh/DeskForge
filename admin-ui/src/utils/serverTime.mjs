// Pure server-time helpers. The server TZ from admin config is the only source
// of the display zone; browser local time and server_timezone_offset_seconds
// are never used to format historical instants.

const FORMATTER_LOCALE = 'en-US-u-ns-latn'
const IANA_ZONE = /^[A-Za-z][A-Za-z0-9_+\-/]*$/
const ISO_INSTANT = /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,9}))?)?([Zz]|[+-]\d{2}:\d{2})$/
const WALL_TIME = /^(\d{4})-(\d{2})-(\d{2}) (\d{2}):(\d{2})(?::(\d{2}))?$/
const LEGACY_WALL_TIME = /^(\d{4})-(\d{2})-(\d{2})(?:[ T](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,9}))?)?)?$/
const CSV_SERVICE_FIELDS = ['created_at_unix', 'updated_at_unix', 'created_at_legacy']
const formatterCache = new Map()

const pad2 = value => String(value).padStart(2, '0')
const pad4 = value => String(value).padStart(4, '0')

function normalizeZone (zone) {
  return typeof zone === 'string' ? zone.trim() : ''
}

function formatterFor (zone) {
  const normalized = normalizeZone(zone)
  if (!normalized || !IANA_ZONE.test(normalized)) return null
  if (formatterCache.has(normalized)) return formatterCache.get(normalized)
  let formatter = null
  try {
    formatter = new Intl.DateTimeFormat(FORMATTER_LOCALE, {
      timeZone: normalized,
      hourCycle: 'h23',
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
    })
  } catch {
    formatter = null
  }
  formatterCache.set(normalized, formatter)
  return formatter
}

function isLeapYear (year) {
  return year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0)
}

function daysInMonth (year, month) {
  if (month === 2) return isLeapYear(year) ? 29 : 28
  return [31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][month - 1]
}

function utcMsFromFields (year, month, day, hour, minute, second, millisecond = 0) {
  const date = new Date(0)
  date.setUTCFullYear(year, month - 1, day)
  date.setUTCHours(hour, minute, second, millisecond)
  return date.getTime()
}

function readZoneParts (instantMs, zone) {
  const formatter = formatterFor(zone)
  if (!formatter || !Number.isFinite(instantMs)) return null
  let parts
  try {
    parts = formatter.formatToParts(new Date(instantMs))
  } catch {
    return null
  }
  const values = {}
  for (const part of parts) {
    if (['year', 'month', 'day', 'hour', 'minute', 'second'].includes(part.type)) {
      values[part.type] = part.value
    }
  }
  const year = Number(values.year)
  const month = Number(values.month)
  const day = Number(values.day)
  let hour = Number(values.hour)
  const minute = Number(values.minute)
  const second = Number(values.second)
  if (![year, month, day, hour, minute, second].every(Number.isFinite)) return null
  if (hour === 24) hour = 0
  return { year, month, day, hour, minute, second }
}

function zoneOffsetMsAt (instantMs, zone) {
  const secondsMs = Math.floor(instantMs / 1000) * 1000
  const parts = readZoneParts(secondsMs, zone)
  if (!parts) return null
  return utcMsFromFields(parts.year, parts.month, parts.day, parts.hour, parts.minute, parts.second) - secondsMs
}

function parseIsoInstant (text) {
  const match = ISO_INSTANT.exec(text)
  if (!match) return null
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  const hour = Number(match[4])
  const minute = Number(match[5])
  const second = match[6] === undefined ? 0 : Number(match[6])
  if (month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) ||
      hour > 23 || minute > 59 || second > 59) {
    return null
  }
  const fraction = match[7] || ''
  const millisecond = fraction ? Number((fraction + '000').slice(0, 3)) : 0
  const zone = match[8]
  let offsetMinutes = 0
  if (zone !== 'Z' && zone !== 'z') {
    const offsetHours = Number(zone.slice(1, 3))
    const offsetMinutesPart = Number(zone.slice(4, 6))
    if (offsetHours > 23 || offsetMinutesPart > 59) return null
    offsetMinutes = (zone[0] === '-' ? -1 : 1) * (offsetHours * 60 + offsetMinutesPart)
  }
  const ms = utcMsFromFields(year, month, day, hour, minute, second, millisecond) - offsetMinutes * 60000
  return Number.isFinite(ms) && Number.isFinite(new Date(ms).getTime()) ? ms : null
}

function normalizeOffsetSeconds (value) {
  if (typeof value !== 'number' && typeof value !== 'string') return null
  if (typeof value === 'string' && value.trim() === '') return null
  const numeric = Number(value)
  return Number.isFinite(numeric) ? Math.trunc(numeric) : null
}

export function readServerTimeConfig (data) {
  const empty = state => ({ state, zone: null, name: null, offsetSeconds: null })
  if (!data || typeof data !== 'object' || !Object.hasOwn(data, 'server_timezone_state')) {
    return empty('unavailable')
  }
  const state = data.server_timezone_state
  if (state === 'unset' || state === 'invalid' || state === 'unsupported') return empty(state)
  if (state !== 'ready') return empty('unavailable')
  const zone = normalizeZone(data.server_timezone)
  if (!zone) return empty('unavailable')
  if (!formatterFor(zone)) return empty('unsupported')
  const name = typeof data.server_timezone_name === 'string' ? data.server_timezone_name.trim() : ''
  return {
    state: 'ready',
    zone,
    name: name || null,
    offsetSeconds: normalizeOffsetSeconds(data.server_timezone_offset_seconds),
  }
}

export function parseServerInstant (value, { unit = 'seconds' } = {}) {
  if (value instanceof Date) {
    const ms = value.getTime()
    return Number.isFinite(ms) ? ms : null
  }
  if (typeof value === 'number') {
    if (!Number.isFinite(value) || value === 0) return null
    const factor = unit === 'seconds' ? 1000 : unit === 'milliseconds' ? 1 : null
    if (factor === null) return null
    const ms = value * factor
    return Number.isFinite(ms) && Number.isFinite(new Date(ms).getTime()) ? ms : null
  }
  if (typeof value === 'string') {
    const text = value.trim()
    return text ? parseIsoInstant(text) : null
  }
  return null
}

export function formatServerOffset (offsetMinutes) {
  if (typeof offsetMinutes !== 'number' || !Number.isFinite(offsetMinutes)) return null
  const total = Math.round(offsetMinutes)
  const sign = total < 0 ? '-' : '+'
  const absolute = Math.abs(total)
  return `UTC${sign}${pad2(Math.floor(absolute / 60))}:${pad2(absolute % 60)}`
}

function formatDateParts (parts, includeSeconds) {
  const date = `${pad4(parts.year)}-${pad2(parts.month)}-${pad2(parts.day)}`
  const time = includeSeconds
    ? `${pad2(parts.hour)}:${pad2(parts.minute)}:${pad2(parts.second)}`
    : `${pad2(parts.hour)}:${pad2(parts.minute)}`
  return `${date} ${time}`
}

export function formatServerShort (value, zone, options = {}) {
  const instant = parseServerInstant(value, options)
  if (instant === null) return null
  const parts = readZoneParts(Math.floor(instant / 1000) * 1000, normalizeZone(zone))
  return parts ? formatDateParts(parts, false) : null
}

export function formatServerFull (value, zone, options = {}) {
  const instant = parseServerInstant(value, options)
  if (instant === null) return null
  const normalizedZone = normalizeZone(zone)
  const secondsMs = Math.floor(instant / 1000) * 1000
  const parts = readZoneParts(secondsMs, normalizedZone)
  if (!parts) return null
  const localMs = utcMsFromFields(parts.year, parts.month, parts.day, parts.hour, parts.minute, parts.second)
  const offset = formatServerOffset(Math.round((localMs - secondsMs) / 60000))
  if (offset === null) return null
  return `${formatDateParts(parts, true)} (${normalizedZone}, ${offset})`
}

export function formatServerCsv (value, zone, options = {}) {
  return formatServerFull(value, zone, options)
}

export function formatServerLegacy (raw, unknownLabel) {
  if (typeof raw !== 'string' || raw.trim() === '') return null
  return raw + ' (' + unknownLabel + ')'
}

// The i18n key for a non-ready server-time state. Views and CSV exports show
// this explicit state instead of formatting instants in an invented zone.
export function serverTimeStateKey (state) {
  if (state === 'loading') return 'ServerTimeLoading'
  if (state === 'unset') return 'ServerTimeZoneUnset'
  if (state === 'invalid') return 'ServerTimeZoneInvalid'
  if (state === 'unsupported') return 'ServerTimeZoneUnsupported'
  if (state === 'error') return 'ServerTimeLoadError'
  return 'ServerTimeUnavailable'
}

// Offset-less wall-clock strings are validated only as calendar values; their
// timezone is never inferred and they are never passed to a zone formatter.
export function readLegacyWallTime (value) {
  if (typeof value !== 'string') return null
  const text = value.trim()
  const match = LEGACY_WALL_TIME.exec(text)
  if (!match || Number(match[1]) <= 1) return null
  const time = match[4] === undefined
    ? '00:00:00'
    : `${match[4]}:${match[5]}${match[6] === undefined ? '' : `:${match[6]}`}${match[7] === undefined ? '' : `.${match[7]}`}`
  return parseServerInstant(`${match[1]}-${match[2]}-${match[3]}T${time}Z`) === null ? null : text
}

// Shared empty-value test for server date cells and CSV exports.
export function isBlankServerDate (value) {
  if (value === null || value === undefined || typeof value === 'boolean') return true
  if (typeof value === 'number') return !Number.isFinite(value) || value === 0
  if (typeof value === 'string') {
    const text = value.trim()
    return !text || /^000[01]-/.test(text)
  }
  if (value instanceof Date) return !Number.isFinite(value.getTime())
  return false
}

const unixFieldFor = prop => prop === 'created_at' || prop === 'updated_at' ? prop + '_unix' : null

export function hasRowUnixInstant (row, prop) {
  const unixProp = unixFieldFor(prop)
  return Boolean(unixProp && row && typeof row === 'object' && row[unixProp] != null)
}

export function readInstantFromRow (row, prop, { unit = 'seconds' } = {}) {
  if (!row || typeof row !== 'object') return null
  const unixProp = unixFieldFor(prop)
  if (unixProp && row[unixProp] != null) {
    return parseServerInstant(row[unixProp], { unit: 'seconds' })
  }
  return parseServerInstant(row[prop], { unit })
}

function hasRowDateInput (row, prop) {
  if (!row || typeof row !== 'object') return false
  if (Object.hasOwn(row, prop)) return true
  const unixProp = unixFieldFor(prop)
  return Boolean(unixProp && Object.hasOwn(row, unixProp))
}

function csvContext (options = {}) {
  const zone = typeof options.zone === 'string' ? options.zone.trim() : ''
  return {
    zone,
    ready: Boolean(options.ready && zone),
    unavailableLabel: String(options.unavailableLabel || '').trim() || 'server time unavailable',
    unknownLabel: String(options.unknownLabel || '').trim() || 'timezone unknown',
  }
}

function formatCsvDateField (row, prop, context) {
  const unixProp = unixFieldFor(prop)
  const hasUnix = hasRowUnixInstant(row, prop)
  const raw = hasUnix ? row[unixProp] : row[prop]
  if (isBlankServerDate(raw) && !hasUnix) return '—'
  const instant = readInstantFromRow(row, prop, { unit: 'seconds' })
  if (instant !== null) {
    if (context.ready) {
      const formatted = formatServerCsv(instant, context.zone, { unit: 'milliseconds' })
      if (formatted) return formatted
    }
    return `${raw} (${context.unavailableLabel})`
  }
  if (hasUnix) return '—'
  const value = row[prop]
  if (isBlankServerDate(value)) return '—'
  const legacy = readLegacyWallTime(value)
  if (legacy !== null) return formatServerLegacy(legacy, context.unknownLabel) || legacy
  return String(value)
}

// Formats one row date field for CSV export without mutating the source row.
export function formatCsvInstant (row, prop, options = {}) {
  if (!row || typeof row !== 'object') return '—'
  return formatCsvDateField(row, prop, csvContext(options))
}

// Copies rows for CSV export, removes additive server-time helper fields and
// formats date fields that exist on the row or have an additive *_unix input.
export function formatServerCsvRows (rows, dateFields, options = {}) {
  const context = csvContext(options)
  const fields = Array.isArray(dateFields) ? dateFields : []
  return (Array.isArray(rows) ? rows : []).map(item => {
    const source = item && typeof item === 'object' ? item : {}
    const row = { ...source }
    for (const field of CSV_SERVICE_FIELDS) delete row[field]
    for (const prop of fields) {
      if (!hasRowDateInput(source, prop)) continue
      row[prop] = formatCsvDateField(source, prop, context)
    }
    return row
  })
}

// Element Plus date pickers read local Date fields. Moving the server wall-clock
// components into a local Date keeps the displayed default in server time;
// browser-side DST gaps can normalize the constructed local value.
export function serverWallDate (zone, now = Date.now()) {
  const nowMs = now instanceof Date ? now.getTime() : now
  if (!Number.isFinite(nowMs)) return null
  const parts = readZoneParts(Math.floor(nowMs / 1000) * 1000, normalizeZone(zone))
  if (!parts) return null
  const millisecond = ((nowMs % 1000) + 1000) % 1000
  const date = new Date(0)
  date.setFullYear(parts.year, parts.month - 1, parts.day)
  date.setHours(parts.hour, parts.minute, parts.second, millisecond)
  return date
}

export function parseServerWallTime (text, zone) {
  const normalizedZone = normalizeZone(zone)
  if (!formatterFor(normalizedZone)) return { ok: false, error: 'unsupported' }
  if (text instanceof Date) {
    const ms = text.getTime()
    return Number.isFinite(ms) ? { ok: true, instantMs: ms } : { ok: false, error: 'invalid' }
  }
  if (typeof text !== 'string') return { ok: false, error: 'invalid' }
  const trimmed = text.trim()
  if (!trimmed) return { ok: false, error: 'invalid' }
  const explicit = parseIsoInstant(trimmed)
  if (explicit !== null) return { ok: true, instantMs: explicit }
  const match = WALL_TIME.exec(trimmed)
  if (!match) return { ok: false, error: 'invalid' }
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  const hour = Number(match[4])
  const minute = Number(match[5])
  const second = match[6] === undefined ? 0 : Number(match[6])
  if (month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) ||
      hour > 23 || minute > 59 || second > 59) {
    return { ok: false, error: 'invalid' }
  }
  const target = { year, month, day, hour, minute, second }
  const targetMs = utcMsFromFields(year, month, day, hour, minute, second)
  const offsets = new Set()
  for (const probe of [targetMs - 86400000, targetMs, targetMs + 86400000]) {
    const offset = zoneOffsetMsAt(probe, normalizedZone)
    if (offset === null) return { ok: false, error: 'unsupported' }
    offsets.add(offset)
  }
  const matches = []
  for (const offset of offsets) {
    const candidate = targetMs - offset
    const parts = readZoneParts(candidate, normalizedZone)
    if (parts && parts.year === target.year && parts.month === target.month && parts.day === target.day &&
        parts.hour === target.hour && parts.minute === target.minute && parts.second === target.second) {
      matches.push(candidate)
    }
  }
  if (matches.length === 0) return { ok: false, error: 'nonexistent' }
  matches.sort((a, b) => a - b)
  return { ok: true, instantMs: matches[0] }
}
