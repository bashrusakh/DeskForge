import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import {
  BROWSER_TIMEZONE,
  DISPLAY_TIMEZONE_STORAGE_KEY,
  appLocaleTag,
  formatDateTime,
  isValidTimeZone,
  normalizeDisplayTimezone,
  parseDisplayInstant,
  readDisplayTimezone,
  resolveEffectiveTimeZone,
  timeZoneLabel,
  timeZoneOffsetLabel,
  timeZoneOptions,
  writeDisplayTimezone,
} from '../src/utils/displayTime.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const INSTANT = '2026-12-23T10:15:30Z'

test('parseDisplayInstant accepts RFC3339, legacy UTC, date-only, offsets and Unix seconds', () => {
  const expected = Date.UTC(2026, 11, 23, 10, 15, 30)
  assert.equal(parseDisplayInstant(INSTANT)?.getTime(), expected)
  assert.equal(parseDisplayInstant('2026-12-23T10:15:30.123Z')?.getTime(), expected + 123)
  assert.equal(parseDisplayInstant('2026-12-23T13:15:30+03:00')?.getTime(), expected)
  assert.equal(parseDisplayInstant('2026-12-23T05:15:30-05:00')?.getTime(), expected)
  assert.equal(parseDisplayInstant('2026-12-23 10:15:30')?.getTime(), expected)
  assert.equal(parseDisplayInstant('2026-12-23T10:15:30')?.getTime(), expected)
  assert.equal(parseDisplayInstant('2026-12-23')?.getTime(), Date.UTC(2026, 11, 23))
  assert.equal(parseDisplayInstant(1700000000)?.getTime(), 1700000000000)
  assert.equal(parseDisplayInstant('1700000000')?.getTime(), 1700000000000)
  assert.equal(parseDisplayInstant(new Date(expected))?.getTime(), expected)
})

test('parseDisplayInstant rejects zero, invalid and out-of-range values without throwing', () => {
  for (const value of [
    0, -1, 1700000000000, Number.MAX_SAFE_INTEGER, NaN, Infinity,
    '0001-01-01T00:00:00Z', '0001-01-01 00:00:00', '0001-01-01',
    '2026-02-30T00:00:00Z', 'not-a-date', '', null, undefined, {}, true,
  ]) {
    assert.equal(parseDisplayInstant(value), null, String(value))
  }
})

test('formatDateTime follows the requested locale, zone, mode and suffix', () => {
  assert.equal(formatDateTime(INSTANT, { locale: 'en', timeZone: 'UTC', withTimeZone: true }), '12/23/2026, 10:15:30 (UTC)')
  assert.equal(formatDateTime(INSTANT, { locale: 'ru', timeZone: 'UTC', withTimeZone: true }), '23.12.2026, 10:15:30 (UTC)')
  assert.equal(formatDateTime(INSTANT, { locale: 'zh-CN', timeZone: 'UTC', withTimeZone: true }), '2026/12/23 10:15:30 (UTC)')
  assert.equal(formatDateTime(INSTANT, { locale: 'en', timeZone: 'Europe/Berlin', withTimeZone: true }), '12/23/2026, 11:15:30 (GMT+1)')
  assert.equal(formatDateTime(INSTANT, { locale: 'ru', timeZone: 'Europe/Berlin', withTimeZone: true }), '23.12.2026, 11:15:30 (GMT+1)')
  assert.equal(formatDateTime(INSTANT, { locale: 'zh-CN', timeZone: 'Europe/Berlin', withTimeZone: true }), '2026/12/23 11:15:30 (GMT+1)')
  assert.equal(formatDateTime(INSTANT, { locale: 'en', timeZone: 'Asia/Tokyo' }), '12/23/2026, 19:15:30')
  assert.equal(formatDateTime(INSTANT, { locale: 'en', timeZone: 'UTC', mode: 'date' }), '12/23/2026')
  assert.equal(formatDateTime(INSTANT, { locale: 'en', timeZone: 'Asia/Tokyo', mode: 'time' }), '19:15:30')
})

test('formatDateTime treats legacy offset-less values as UTC, accepts Unix seconds and falls back safely', () => {
  assert.equal(formatDateTime('2026-12-23 10:15:30', { locale: 'en', timeZone: 'UTC' }), '12/23/2026, 10:15:30')
  assert.equal(formatDateTime('2026-12-23T13:15:30+03:00', { locale: 'en', timeZone: 'UTC' }), '12/23/2026, 10:15:30')
  assert.equal(formatDateTime(1700000000, { locale: 'en', timeZone: 'UTC', withTimeZone: true }), '11/14/2023, 22:13:20 (UTC)')
  assert.equal(formatDateTime('0001-01-01T00:00:00Z', { locale: 'en', timeZone: 'UTC', fallback: '-' }), '-')
  assert.equal(formatDateTime(0, { fallback: '' }), '')
  const fallback = formatDateTime(INSTANT, { locale: 'en', timeZone: 'Not/AZone', withTimeZone: true })
  assert.equal(fallback, '12/23/2026, 10:15:30 (UTC)')
  assert.doesNotThrow(() => formatDateTime(INSTANT, { locale: 'invalid_locale', timeZone: 'UTC' }))
  assert.equal(formatDateTime(INSTANT, { locale: 'invalid_locale', timeZone: 'UTC' }), '12/23/2026, 10:15:30')
})

test('timezone preferences validate, normalize and survive unavailable storage', () => {
  assert.equal(appLocaleTag('en'), 'en')
  assert.equal(appLocaleTag('ru'), 'ru')
  assert.equal(appLocaleTag('zh_CN'), 'zh-CN')
  assert.equal(appLocaleTag('unknown'), 'en')
  assert.equal(normalizeDisplayTimezone(BROWSER_TIMEZONE), BROWSER_TIMEZONE)
  assert.equal(normalizeDisplayTimezone(' Europe/Berlin '), 'Europe/Berlin')
  for (const invalid of ['', 'Not/AZone', null, undefined, 42]) {
    assert.equal(normalizeDisplayTimezone(invalid), BROWSER_TIMEZONE)
  }
  const browser = resolveEffectiveTimeZone(BROWSER_TIMEZONE)
  assert.ok(isValidTimeZone(browser))
  assert.equal(resolveEffectiveTimeZone('UTC'), 'UTC')
  assert.equal(resolveEffectiveTimeZone('Asia/Tokyo'), 'Asia/Tokyo')
  assert.equal(resolveEffectiveTimeZone('Not/AZone'), browser)

  let stored = null
  const storage = {
    getItem: key => key === DISPLAY_TIMEZONE_STORAGE_KEY ? 'Europe/Berlin' : null,
    setItem: (key, value) => { stored = [key, value] },
  }
  assert.equal(readDisplayTimezone(storage), 'Europe/Berlin')
  assert.equal(readDisplayTimezone({ getItem: () => 'Not/AZone' }), BROWSER_TIMEZONE)
  assert.equal(readDisplayTimezone({ getItem: () => { throw Error('blocked') } }), BROWSER_TIMEZONE)
  assert.equal(writeDisplayTimezone('Asia/Tokyo', storage), 'Asia/Tokyo')
  assert.deepEqual(stored, [DISPLAY_TIMEZONE_STORAGE_KEY, 'Asia/Tokyo'])
  assert.equal(writeDisplayTimezone('Not/AZone', { setItem: () => { throw Error('full') } }), BROWSER_TIMEZONE)
  assert.equal(writeDisplayTimezone('UTC', null), 'UTC')
})

test('timezone options include UTC first, are unique and sorted, and exclude the browser pseudo-zone', () => {
  const options = timeZoneOptions()
  assert.equal(options[0], 'UTC')
  assert.equal(new Set(options).size, options.length)
  assert.equal(options.includes(BROWSER_TIMEZONE), false)
  assert.ok(options.includes('Europe/Berlin'))
  const rest = options.slice(1)
  assert.deepEqual(rest, [...rest].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0)))
  assert.equal(timeZoneLabel('UTC', 'en'), 'UTC')
  const date = new Date(INSTANT)
  assert.equal(timeZoneLabel('Europe/Berlin', 'en', date), 'Europe/Berlin (GMT+1)')
  assert.equal(timeZoneOffsetLabel('Europe/Berlin', 'ru', date), 'GMT+1')
  assert.equal(timeZoneOffsetLabel('Asia/Tokyo', 'zh-CN', date), 'GMT+9')
  assert.doesNotThrow(() => timeZoneLabel('Not/AZone', 'en'))
  assert.doesNotThrow(() => timeZoneOffsetLabel('Not/AZone', 'en'))
})

test('TimezoneControl is accessible, localized and wired to the store header', () => {
  const control = src('components/ui/TimezoneControl.vue')
  assert.match(control, /<el-popover/)
  assert.match(control, /trigger="click"/)
  assert.match(control, /role="dialog"/)
  assert.match(control, /:title="T\('Timezone'\)"/)
  assert.match(control, /<label[^>]*:for="selectId"[^>]*>\{\{ T\('Timezone'\) \}\}<\/label>/)
  assert.match(control, /<el-select[\s\S]*?filterable/)
  assert.match(control, /:no-match-text="T\('TimezoneNoMatch'\)"/)
  assert.match(control, /T\('TimezoneEffective'/)
  assert.match(control, /T\('TimezoneFilterNote'\)/)
  assert.match(control, /timeZoneOptions\(\)/)
  assert.match(control, /value: BROWSER_TIMEZONE, label: T\('TimezoneBrowserLocal'\)/)
  assert.match(control, /selectRef\.value\?\.focus\(\)/)
  assert.match(control, /@keydown\.esc\.stop\.prevent="closeAndFocus"/)
  assert.match(control, /onDocumentKeydown/)
  assert.match(control, /onDocumentPointerDown/)
  assert.match(control, /closeAndFocus/)
  assert.match(control, /triggerRef\.value\?\.focus\(\)/)
  assert.match(control, /setDisplayTimezone/)
  assert.match(control, /aria-haspopup="dialog"/)
  const setting = src('layout/components/setting/index.vue')
  assert.match(setting, /import TimezoneControl from '@\/components\/ui\/TimezoneControl\.vue'/)
  assert.match(setting, /<timezone-control \/>/)
})

test('store and date surfaces use the central reactive formatter', () => {
  const store = src('store/app.ts')
  assert.match(store, /readDisplayTimezone\(\)/)
  assert.match(store, /displayTimezone: defaultDisplayTimezone/)
  assert.match(store, /setDisplayTimezone \(timezone: string\)/)
  assert.match(store, /writeDisplayTimezone\(timezone\)/)
  const composable = src('composables/useDisplayTime.ts')
  assert.match(composable, /resolveEffectiveTimeZone\(preference\.value\)/)
  assert.match(composable, /formatDateTime/)
  const table = src('components/ui/DataTable.vue')
  assert.match(table, /useDisplayTime\(\)/)
  assert.match(table, /getColumnProps\(column, \{ fixedActions: fixedActions\.value \}\)/)
  assert.match(table, /getColumnFormatter\(column\)/)
  assert.match(table, /resolveColumnType\(column\) !== 'date'/)
  assert.match(table, /hasRenderedSlot\(column\)/)
  assert.match(table, /typeof column\.formatter === 'function'/)
  assert.match(table, /formatDateTime\(cellValue, \{/)
  for (const [path, pattern] of [
    ['views/device-token/index.vue', /useDisplayTime\(\)/],
    ['views/user/token.vue', /display\.formatDateTime\(sessionExpiry/],
    ['views/server/license.vue', /display\.formatDateTime\(unix/],
    ['views/server/metrics.vue', /display\.formatDateTime\(lastUpdated\.value/],
    ['views/server/ProductSettingsEditor.vue', /display\.formatDateTime\(value/],
    ['views/login/log.ts', /display\.formatDateTime\(row\.created_at/],
    ['views/user/composables/index.ts', /display\.formatDateTime\(row\.created_at/],
  ]) {
    assert.match(src(path), pattern, path)
  }
  assert.doesNotMatch(src('utils/time.ts'), /formatTime/)
})

test('timezone and updated history/dashboard copy exist in all locales', () => {
  const keys = ['Timezone', 'TimezoneHelp', 'TimezoneBrowserLocal', 'TimezoneEffective', 'TimezoneFilterNote', 'TimezoneNoMatch', 'TimezoneTriggerLabel']
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src('utils/i18n/' + lang + '.json'))
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} ${key}`)
    }
    assert.match(catalog.TimezoneEffective.One, /\{zone\}/)
    assert.match(catalog.TimezoneTriggerLabel.One, /\{zone\}/)
    assert.match(catalog.HistoryCreatedRange.One, lang === 'zh_CN' ? /浏览器本地时间/ : lang === 'ru' ? /браузера/ : /browser local/i)
    for (const key of ['DeviceSnapshotAt', 'DashboardPresenceSnapshotAt', 'DashboardReceivedAt']) {
      assert.doesNotMatch(catalog[key].One, /\bUTC\b|browser clock|часы браузера|浏览器时间/, `${lang} ${key}`)
    }
  }
})
