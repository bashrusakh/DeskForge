import { parseServerInstant, parseServerWallTime } from './serverTime.mjs'

const WALL_TIME = /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}(?::\d{2})?$/

export const HISTORY_RANGE_ERROR_KEYS = Object.freeze({
  invalid: 'HistoryRangeInvalid',
  order: 'HistoryRangeOrder',
  nonexistent: 'HistoryRangeNonexistent',
  unsupported: 'HistoryRangeTimezoneUnavailable',
})

export class HistoryRangeError extends Error {
  constructor(message, code = 'invalid') {
    super(message)
    this.name = 'HistoryRangeError'
    this.code = code
    this.key = HISTORY_RANGE_ERROR_KEYS[code] || HISTORY_RANGE_ERROR_KEYS.invalid
  }
}

function historyRangeError(message = 'Invalid history range', code = 'invalid') {
  return new HistoryRangeError(message, code)
}

function parseBound(timeZone, value) {
  if (value instanceof Date) {
    const ms = value.getTime()
    if (!Number.isFinite(ms)) throw historyRangeError()
    return ms
  }
  if (typeof value === 'number') {
    if (!Number.isFinite(value) || !Number.isFinite(new Date(value).getTime())) {
      throw historyRangeError()
    }
    return value
  }
  if (typeof value !== 'string') throw historyRangeError()
  const text = value.trim()
  if (!text) throw historyRangeError()
  const explicit = parseServerInstant(text)
  if (explicit !== null) return explicit
  if (!WALL_TIME.test(text)) throw historyRangeError()
  const parsed = parseServerWallTime(text, timeZone)
  if (parsed.ok) {
    if (!Number.isFinite(new Date(parsed.instantMs).getTime())) throw historyRangeError()
    return parsed.instantMs
  }
  if (parsed.error === 'nonexistent') {
    throw historyRangeError('Invalid history range: nonexistent local time', 'nonexistent')
  }
  if (parsed.error === 'unsupported') {
    throw historyRangeError('Invalid history range: server time zone is unavailable', 'unsupported')
  }
  throw historyRangeError()
}

// Picker values may be dates/instants or naive wall-clock strings. Naive values
// belong to the server time zone and are converted there explicitly; they never
// fall back to the browser zone or UTC.
export function historyRangeParams(query, timeZone) {
  const { createdRange, ...params } = query
  if (createdRange == null || (Array.isArray(createdRange) && createdRange.length === 0)) return params
  if (!Array.isArray(createdRange) || createdRange.length !== 2 ||
      createdRange.some(value => value == null || value === '')) throw historyRangeError()
  const fromMs = parseBound(timeZone, createdRange[0])
  const toMs = parseBound(timeZone, createdRange[1])
  if (fromMs >= toMs) throw historyRangeError('Invalid history range', 'order')
  return {
    ...params,
    created_from: new Date(fromMs).toISOString(),
    created_to: new Date(toMs).toISOString(),
  }
}

// validateHistoryRange returns a localized error key for field-level feedback
// instead of letting conversion failures look like a failed list request.
export function validateHistoryRange(query, timeZone) {
  try {
    return { ok: true, params: historyRangeParams(query, timeZone) }
  } catch (error) {
    if (error instanceof HistoryRangeError) {
      return { ok: false, code: error.code, key: error.key }
    }
    throw error
  }
}

export function isHistoryRangeError(error) {
  return error instanceof HistoryRangeError ||
    (error && typeof error === 'object' && error.name === 'HistoryRangeError' && typeof error.key === 'string')
}

export function historyRangeField(T) {
  return {
    key: 'createdRange',
    get label() { return T('HistoryCreatedRange') },
    component: 'ServerDateTimePicker',
    span: 2,
    props: {
      type: 'datetimerange',
      get label() { return T('HistoryCreatedRange') },
      get startPlaceholder() { return T('HistoryRangeFrom') },
      get endPlaceholder() { return T('HistoryRangeTo') },
    },
  }
}
