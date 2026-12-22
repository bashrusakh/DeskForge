import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import { computed, reactive } from 'vue'
import { createPinia, defineStore } from 'pinia'
import {
  formatCsvInstant,
  formatServerCsv,
  formatServerCsvRows,
  formatServerFull,
  formatServerLegacy,
  formatServerOffset,
  formatServerShort,
  hasRowUnixInstant,
  isBlankServerDate,
  parseServerInstant,
  parseServerWallTime,
  readInstantFromRow,
  readLegacyWallTime,
  readServerTimeConfig,
  serverTimeStateKey,
  serverWallDate,
} from '../src/utils/serverTime.mjs'

const iso = value => Date.parse(value)

function withBrowserZone (zone, fn) {
  const previous = process.env.TZ
  try {
    process.env.TZ = zone
    return fn()
  } finally {
    if (previous === undefined) delete process.env.TZ
    else process.env.TZ = previous
  }
}

test('short, full and CSV formats follow the server zone and DST-aware offsets', () => {
  const cases = [
    ['UTC', '2026-01-10T00:00:00Z', '2026-01-10 00:00', '2026-01-10 00:00:00 (UTC, UTC+00:00)'],
    ['Europe/Moscow', '2026-01-10T21:00:00Z', '2026-01-11 00:00', '2026-01-11 00:00:00 (Europe/Moscow, UTC+03:00)'],
    ['Europe/Moscow', '2025-12-31T23:30:00Z', '2026-01-01 02:30', '2026-01-01 02:30:00 (Europe/Moscow, UTC+03:00)'],
    ['America/New_York', '2026-01-15T17:00:00Z', '2026-01-15 12:00', '2026-01-15 12:00:00 (America/New_York, UTC-05:00)'],
    ['America/New_York', '2026-07-15T17:00:00Z', '2026-07-15 13:00', '2026-07-15 13:00:00 (America/New_York, UTC-04:00)'],
    ['Asia/Kolkata', '2026-01-15T17:00:00Z', '2026-01-15 22:30', '2026-01-15 22:30:00 (Asia/Kolkata, UTC+05:30)'],
    ['Asia/Kathmandu', '2026-01-10T12:00:00Z', '2026-01-10 17:45', '2026-01-10 17:45:00 (Asia/Kathmandu, UTC+05:45)'],
  ]
  for (const [zone, instant, short, full] of cases) {
    const ms = iso(instant)
    for (const value of [new Date(ms), ms / 1000, instant]) {
      assert.equal(formatServerShort(value, zone), short, `${zone} short ${value}`)
      assert.equal(formatServerFull(value, zone), full, `${zone} full ${value}`)
      assert.equal(formatServerCsv(value, zone), full, `${zone} csv ${value}`)
    }
    assert.equal(formatServerShort(ms, zone, { unit: 'milliseconds' }), short)
    assert.equal(formatServerFull(ms, zone, { unit: 'milliseconds' }), full)
  }
  assert.equal(formatServerOffset(0), 'UTC+00:00')
  assert.equal(formatServerOffset(180), 'UTC+03:00')
  assert.equal(formatServerOffset(-300), 'UTC-05:00')
  assert.equal(formatServerOffset(345), 'UTC+05:45')
  assert.equal(formatServerOffset(-210), 'UTC-03:30')
  assert.equal(formatServerOffset(Number.NaN), null)
})

test('formatted output is independent of the browser timezone', () => {
  for (const browserZone of ['UTC', 'Europe/Berlin', 'Asia/Tokyo', 'America/Los_Angeles']) {
    withBrowserZone(browserZone, () => {
      const ms = iso('2026-07-15T17:00:00Z')
      assert.equal(formatServerFull(ms / 1000, 'America/New_York'), '2026-07-15 13:00:00 (America/New_York, UTC-04:00)')
      assert.equal(formatServerShort(ms / 1000, 'Europe/Moscow'), '2026-07-15 20:00')
    })
  }
})

test('invalid values, zones and legacy rows have explicit results', () => {
  const ms = iso('2026-01-10T09:00:00Z')
  assert.equal(formatServerShort(0, 'UTC'), null)
  assert.equal(formatServerFull(null, 'UTC'), null)
  assert.equal(formatServerFull(ms / 1000, 'Mars/Olympus'), null)
  assert.equal(formatServerShort(ms / 1000, '+03:00'), null)
  assert.equal(formatServerShort('2026-01-10 09:00:00', 'UTC'), null)
  assert.equal(formatServerLegacy('2026-01-10 09:00:00', 'timezone unknown'), '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal(formatServerLegacy('', 'timezone unknown'), null)
})

test('readServerTimeConfig normalizes ready and explicit non-ready states', () => {
  assert.deepEqual(
    readServerTimeConfig({
      web_client: 1,
      server_timezone_state: 'ready',
      server_timezone: 'Europe/Moscow',
      server_timezone_name: 'MSK',
      server_timezone_offset_seconds: 10800,
    }),
    { state: 'ready', zone: 'Europe/Moscow', name: 'MSK', offsetSeconds: 10800 },
  )
  assert.deepEqual(
    readServerTimeConfig({ server_timezone_state: 'ready', server_timezone: ' UTC ', server_timezone_offset_seconds: 0 }),
    { state: 'ready', zone: 'UTC', name: null, offsetSeconds: 0 },
  )
  assert.equal(
    readServerTimeConfig({ server_timezone_state: 'ready', server_timezone: 'UTC', server_timezone_offset_seconds: '3600' }).offsetSeconds,
    3600,
  )
  for (const state of ['unset', 'invalid', 'unsupported']) {
    assert.deepEqual(
      readServerTimeConfig({
        server_timezone_state: state,
        server_timezone: 'Europe/Moscow',
        server_timezone_name: 'MSK',
        server_timezone_offset_seconds: 10800,
      }),
      { state, zone: null, name: null, offsetSeconds: null },
    )
  }
  for (const data of [undefined, null, {}, { web_client: 1, show_swagger: 1 }]) {
    assert.deepEqual(readServerTimeConfig(data), { state: 'unavailable', zone: null, name: null, offsetSeconds: null })
  }
  for (const data of [
    { server_timezone_state: 'ready' },
    { server_timezone_state: 'ready', server_timezone: '' },
    { server_timezone_state: 'ready', server_timezone: 'Mars/Olympus' },
    { server_timezone_state: 'ready', server_timezone: 'Local' },
    { server_timezone_state: 'ready', server_timezone: '+03:00' },
  ]) {
    const config = readServerTimeConfig(data)
    assert.ok(['unavailable', 'unsupported'].includes(config.state), JSON.stringify(data))
    assert.equal(config.zone, null)
  }
  assert.deepEqual(readServerTimeConfig({ server_timezone_state: 'bogus' }), {
    state: 'unavailable', zone: null, name: null, offsetSeconds: null,
  })
})

test('parseServerInstant accepts seconds, milliseconds, Dates and zoned strings only', () => {
  const expected = iso('2026-01-10T00:00:00Z')
  assert.equal(parseServerInstant(1768003200), expected)
  assert.equal(parseServerInstant(1768003200000, { unit: 'milliseconds' }), expected)
  assert.equal(parseServerInstant(new Date(expected)), expected)
  assert.equal(parseServerInstant('2026-01-10T00:00:00Z'), expected)
  assert.equal(parseServerInstant('2026-01-10T03:00:00+03:00'), expected)
  assert.equal(parseServerInstant('2026-01-10T00:00:00.500Z'), expected + 500)
  for (const value of [
    0, null, undefined, Number.NaN, Infinity, '', true, {},
    '2026-01-10 00:00:00', '2026-01-10T00:00:00', '2026-01-10',
    '2026-02-30T00:00:00Z', new Date('bad'),
  ]) {
    assert.equal(parseServerInstant(value), null, String(value))
  }
  assert.equal(parseServerInstant(1768003200000, { unit: 'minutes' }), null)
})

test('readInstantFromRow prefers additive Unix fields and never guesses offset-less strings', () => {
  assert.equal(
    readInstantFromRow({ created_at: '2026-01-10 09:00:00', created_at_unix: 1768035600 }, 'created_at'),
    1768035600000,
  )
  assert.equal(
    readInstantFromRow({ updated_at: '2026-01-10 09:00:00', updated_at_unix: 1768035601 }, 'updated_at'),
    1768035601000,
  )
  assert.equal(readInstantFromRow({ created_at: '2026-01-10T09:00:00Z' }, 'created_at'), iso('2026-01-10T09:00:00Z'))
  assert.equal(readInstantFromRow({ created_at: '2026-01-10 09:00:00' }, 'created_at'), null)
  assert.equal(readInstantFromRow({ close_time: 1768003200 }, 'close_time'), 1768003200000)
  assert.equal(readInstantFromRow({ close_time: 1768003200000 }, 'close_time', { unit: 'milliseconds' }), 1768003200000)
  assert.equal(
    readInstantFromRow({ created_at: '2026-01-10T09:00:00Z', created_at_unix: 0 }, 'created_at'),
    null,
  )
  assert.equal(readInstantFromRow({ created_at_unix: 1768035600 }, 'created_at'), 1768035600000)
  assert.equal(readInstantFromRow({ updated_at_unix: 1768035601 }, 'updated_at'), 1768035601000)
  assert.equal(readInstantFromRow(null, 'created_at'), null)
  assert.equal(hasRowUnixInstant({ created_at_unix: 0 }, 'created_at'), true)
  assert.equal(hasRowUnixInstant({ created_at: '2026-01-10T09:00:00Z' }, 'created_at'), false)
  assert.equal(hasRowUnixInstant({ close_time: 1768035600 }, 'close_time'), false)
})

test('serverTimeStateKey, legacy wall time and blank checks are shared policy helpers', () => {
  assert.equal(serverTimeStateKey('loading'), 'ServerTimeLoading')
  assert.equal(serverTimeStateKey('unset'), 'ServerTimeZoneUnset')
  assert.equal(serverTimeStateKey('invalid'), 'ServerTimeZoneInvalid')
  assert.equal(serverTimeStateKey('unsupported'), 'ServerTimeZoneUnsupported')
  assert.equal(serverTimeStateKey('error'), 'ServerTimeLoadError')
  assert.equal(serverTimeStateKey('unavailable'), 'ServerTimeUnavailable')
  assert.equal(serverTimeStateKey('ready'), 'ServerTimeUnavailable')

  for (const value of [
    '2026-01-10 09:00:00',
    ' 2026-01-10T09:00 ',
    '2026-01-10',
    '2026-01-10 09:00:00.123',
  ]) {
    assert.ok(readLegacyWallTime(value), value)
  }
  assert.equal(readLegacyWallTime(' 2026-01-10T09:00 '), '2026-01-10T09:00')
  for (const value of [
    '0001-01-01 00:00:00', '2026-02-30 09:00:00', '2026-01-10T09:00:00Z',
    '2026-01-10 24:00', '', '   ', null, 1768035600,
  ]) {
    assert.equal(readLegacyWallTime(value), null, String(value))
  }
  for (const value of [
    null, undefined, '', '   ', '0001-01-01 00:00:00', 0, Number.NaN, Infinity, true, false,
    new Date('bad'),
  ]) {
    assert.equal(isBlankServerDate(value), true, String(value))
  }
  for (const value of ['2026-01-10 09:00:00', 1768035600, new Date('2026-01-10T09:00:00Z')]) {
    assert.equal(isBlankServerDate(value), false, String(value))
  }
})

test('formatCsvInstant and formatServerCsvRows format copies, strip helper fields and include unix-only dates', () => {
  const options = {
    zone: 'Europe/Moscow',
    ready: true,
    unavailableLabel: 'Server time is unavailable',
    unknownLabel: 'timezone unknown',
  }
  assert.equal(
    formatCsvInstant({ created_at: '2026-01-10 09:00:00' }, 'created_at', options),
    '2026-01-10 09:00:00 (timezone unknown)',
  )
  assert.equal(formatCsvInstant({ created_at: '   ' }, 'created_at', options), '—')
  assert.equal(
    formatCsvInstant({ created_at: '2026-01-10T09:00:00Z' }, 'created_at', { zone: null, ready: false }),
    '2026-01-10T09:00:00Z (server time unavailable)',
  )
  assert.equal(
    formatCsvInstant({ created_at: '2026-01-10 09:00:00', created_at_unix: 0 }, 'created_at', options),
    '—',
  )

  const rows = [
    {
      id: 1,
      created_at: '2026-01-10 09:00:00',
      created_at_unix: 1768035600,
      updated_at: '2026-01-10 09:00:00',
      updated_at_unix: 1768035601,
      created_at_legacy: false,
      extra: 'kept',
    },
    { id: 2, created_at_unix: 1768035600, updated_at_unix: 1768035601 },
    { id: 3, created_at: '2026-01-10 09:00:00', untouched: 7 },
  ]
  const snapshot = structuredClone(rows)
  const result = formatServerCsvRows(rows, ['created_at', 'updated_at'], options)
  assert.deepEqual(rows, snapshot)
  assert.deepEqual(Object.keys(result[0]), ['id', 'created_at', 'updated_at', 'extra'])
  assert.equal(result[0].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(result[0].updated_at, '2026-01-10 12:00:01 (Europe/Moscow, UTC+03:00)')
  assert.equal('created_at_unix' in result[0], false)
  assert.equal('updated_at_unix' in result[0], false)
  assert.equal('created_at_legacy' in result[0], false)
  assert.deepEqual(Object.keys(result[1]), ['id', 'created_at', 'updated_at'])
  assert.equal(result[1].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(result[1].updated_at, '2026-01-10 12:00:01 (Europe/Moscow, UTC+03:00)')
  assert.deepEqual(Object.keys(result[2]), ['id', 'created_at', 'untouched'])
  assert.equal(result[2].created_at, '2026-01-10 09:00:00 (timezone unknown)')
})

test('parseServerWallTime converts wall time, rejects DST gaps and resolves ambiguity to the first instant', () => {
  assert.deepEqual(parseServerWallTime('2026-01-10 09:30', 'UTC'), {
    ok: true, instantMs: iso('2026-01-10T09:30:00Z'),
  })
  assert.deepEqual(parseServerWallTime('2026-01-10 12:30:45', 'Europe/Moscow'), {
    ok: true, instantMs: iso('2026-01-10T09:30:45Z'),
  })
  assert.deepEqual(parseServerWallTime('2026-03-08 01:30', 'America/New_York'), {
    ok: true, instantMs: iso('2026-03-08T06:30:00Z'),
  })
  assert.deepEqual(parseServerWallTime('2026-03-08 03:30', 'America/New_York'), {
    ok: true, instantMs: iso('2026-03-08T07:30:00Z'),
  })
  assert.deepEqual(parseServerWallTime('2026-03-08 02:30', 'America/New_York'), {
    ok: false, error: 'nonexistent',
  })
  assert.deepEqual(parseServerWallTime('2026-11-01 01:30', 'America/New_York'), {
    ok: true, instantMs: iso('2026-11-01T05:30:00Z'),
  })
  assert.deepEqual(parseServerWallTime('2026-10-25 02:30', 'Europe/Berlin'), {
    ok: true, instantMs: iso('2026-10-25T00:30:00Z'),
  })
  for (const text of ['2026-02-30 09:00', '2026-01-10 24:00', '2026-01-10 09:60', '2026-01-10', '2026-01-10T09:00:00', 'bad', '', null]) {
    assert.deepEqual(parseServerWallTime(text, 'UTC'), { ok: false, error: 'invalid' }, String(text))
  }
  for (const zone of ['Mars/Olympus', 'Local', '+03:00', '', null]) {
    assert.deepEqual(parseServerWallTime('2026-01-10 09:00', zone), { ok: false, error: 'unsupported' }, String(zone))
  }
  assert.deepEqual(parseServerWallTime(new Date('2026-01-10T09:00:00Z'), 'UTC'), {
    ok: true, instantMs: iso('2026-01-10T09:00:00Z'),
  })
  assert.deepEqual(parseServerWallTime('2026-01-10T09:00:00Z', 'Europe/Moscow'), {
    ok: true, instantMs: iso('2026-01-10T09:00:00Z'),
  })
})

test('serverWallDate carries server wall-clock components into a browser-local Date', () => {
  const now = iso('2026-01-10T09:00:00Z')
  for (const browserZone of ['UTC', 'America/Los_Angeles', 'Asia/Tokyo']) {
    withBrowserZone(browserZone, () => {
      const date = serverWallDate('Europe/Moscow', now)
      assert.equal(date.getFullYear(), 2026)
      assert.equal(date.getMonth() + 1, 1)
      assert.equal(date.getDate(), 10)
      assert.equal(date.getHours(), 12)
      assert.equal(date.getMinutes(), 0)
      assert.equal(date.getSeconds(), 0)
      const wall = `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')} ` +
        `${String(date.getHours()).padStart(2, '0')}:${String(date.getMinutes()).padStart(2, '0')}:${String(date.getSeconds()).padStart(2, '0')}`
      assert.deepEqual(parseServerWallTime(wall, 'Europe/Moscow'), { ok: true, instantMs: now })
    })
  }
  assert.equal(serverWallDate('Mars/Olympus', now), null)
  assert.equal(serverWallDate('UTC', Number.NaN), null)
  assert.ok(serverWallDate('UTC') instanceof Date)
})

test('store getAppConfig updates serverTime, keeps ready state across refresh failures and rejects implicit UTC', async () => {
  let currentApp = () => Promise.reject(new Error('unused'))
  const pinia = createPinia()
  const context = {
    defineStore,
    readServerIdentity: data => ({ version: '', commit: '', beta: false, state: 'ready', ...data }),
    readServerTimeConfig,
    app: (...args) => currentApp(...args),
    admin: () => Promise.resolve({ data: { title: 'DeskForge', hello: '' } }),
    server: () => Promise.resolve({ data: null }),
    logo: '',
    zhCn: {},
    en: {},
    ruBase: { el: { dialog: { close: '' }, messagebox: { close: '' } } },
    localStorage: { getItem: () => null },
    window: { matchMedia: () => ({ matches: false }) },
    console,
  }
  const storeSource = readFileSync(new URL('../src/store/app.js', import.meta.url), 'utf8')
  assert.doesNotMatch(storeSource, /useServerTime/)
  const source = storeSource
    .replace(/^import .*$/gm, '')
    .replace(/export const /g, 'const ')
    .split('if (import.meta.hot)')[0]
  const useStore = vm.runInContext(source + '\nuseAppStore', vm.createContext(context))
  const store = useStore(pinia)
  const setApp = fn => { currentApp = fn }

  assert.deepEqual({ ...store.setting.serverTime }, { state: 'loading', zone: null, name: null, offsetSeconds: null })
  let resolveFirst
  setApp(() => new Promise(resolve => { resolveFirst = resolve }))
  const first = store.getAppConfig()
  assert.equal(store.setting.serverTime.state, 'loading')
  resolveFirst({
    data: {
      web_client: 1,
      show_swagger: 1,
      server_timezone_state: 'ready',
      server_timezone: 'Europe/Moscow',
      server_timezone_name: 'MSK',
      server_timezone_offset_seconds: 10800,
    },
  })
  await first
  assert.deepEqual({ ...store.setting.serverTime }, { state: 'ready', zone: 'Europe/Moscow', name: 'MSK', offsetSeconds: 10800 })
  assert.equal(store.setting.appConfig.web_client, 1)
  assert.equal(store.setting.appConfig.show_swagger, 1)

  let resolveRefresh
  setApp(() => new Promise(resolve => { resolveRefresh = resolve }))
  const refresh = store.getAppConfig()
  assert.equal(store.setting.serverTime.state, 'ready')
  assert.equal(store.setting.serverTime.zone, 'Europe/Moscow')
  assert.equal(store.setting.appConfig.show_swagger, 0)
  resolveRefresh({
    data: {
      web_client: 0,
      show_swagger: 1,
      server_timezone_state: 'ready',
      server_timezone: 'America/New_York',
      server_timezone_name: 'EST',
      server_timezone_offset_seconds: -18000,
    },
  })
  await refresh
  assert.deepEqual({ ...store.setting.serverTime }, { state: 'ready', zone: 'America/New_York', name: 'EST', offsetSeconds: -18000 })

  setApp(() => Promise.reject(new Error('network')))
  await store.getAppConfig()
  assert.deepEqual({ ...store.setting.serverTime }, { state: 'ready', zone: 'America/New_York', name: 'EST', offsetSeconds: -18000 })
  assert.equal(store.setting.appConfig.web_client, null)
  assert.equal(store.setting.appConfig.show_swagger, 0)

  const failed = useStore(createPinia())
  setApp(() => Promise.reject(new Error('network')))
  await failed.getAppConfig()
  assert.deepEqual({ ...failed.setting.serverTime }, { state: 'error', zone: null, name: null, offsetSeconds: null })

  const legacy = useStore(createPinia())
  setApp(() => Promise.resolve({ data: { web_client: 1, show_swagger: 1 } }))
  await legacy.getAppConfig()
  assert.deepEqual({ ...legacy.setting.serverTime }, { state: 'unavailable', zone: null, name: null, offsetSeconds: null })
  assert.equal(legacy.setting.appConfig.web_client, 1)

  setApp(() => Promise.resolve({
    data: { web_client: 1, show_swagger: 0, server_timezone_state: 'unset', server_timezone: null, server_timezone_name: null, server_timezone_offset_seconds: null },
  }))
  await legacy.getAppConfig()
  assert.deepEqual({ ...legacy.setting.serverTime }, { state: 'unset', zone: null, name: null, offsetSeconds: null })
})

test('useServerTime exposes reactive store state and zone-bound helpers', () => {
  const store = {
    setting: reactive({ serverTime: { state: 'loading', zone: null, name: null, offsetSeconds: null } }),
  }
  const composableSource = readFileSync(new URL('../src/composables/useServerTime.js', import.meta.url), 'utf8')
    .replace(/^import[\s\S]*?from ['"][^'"]+['"]\s*$/gm, '')
    .replace(/\bexport /g, '')
  const context = {
    computed,
    useAppStore: () => store,
    formatServerCsv,
    formatServerFull,
    formatServerLegacy,
    formatServerShort,
    parseServerWallTime,
    readInstantFromRow,
    serverWallDate,
  }
  const time = vm.runInContext(composableSource + '\nuseServerTime', vm.createContext(context))()
  assert.equal(time.state.value, 'loading')
  assert.equal(time.ready.value, false)
  assert.equal(time.formatShort(1768003200), null)
  assert.deepEqual({ ...time.parseWallTime('2026-01-10 09:00') }, { ok: false, error: 'unsupported' })

  store.setting.serverTime = { state: 'ready', zone: 'Europe/Moscow', name: 'MSK', offsetSeconds: 10800 }
  assert.equal(time.state.value, 'ready')
  assert.equal(time.ready.value, true)
  assert.equal(time.zone.value, 'Europe/Moscow')
  assert.equal(time.name.value, 'MSK')
  assert.equal(time.offsetSeconds.value, 10800)
  assert.equal(time.formatShort(1768003200), '2026-01-10 03:00')
  assert.equal(time.formatFull(new Date('2026-01-10T09:00:00Z')), '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(time.formatCsv(1768003200), '2026-01-10 03:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(time.formatLegacy('2026-01-10 09:00:00', 'unknown'), '2026-01-10 09:00:00 (unknown)')
  assert.deepEqual({ ...time.parseWallTime('2026-01-10 12:00') }, {
    ok: true, instantMs: iso('2026-01-10T09:00:00Z'),
  })
  assert.ok(time.wallDate(1768003200000) instanceof Date)
})
