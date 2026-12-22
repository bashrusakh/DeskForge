import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dateCellProps } from '../src/components/ui/dataTableColumns.mjs'
import {
  formatServerFull,
  formatServerShort,
  parseServerInstant,
  readServerTimeConfig,
} from '../src/utils/serverTime.mjs'
import * as peerPresence from '../src/utils/peerPresence.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
  lang, JSON.parse(src(`utils/i18n/${lang}.json`)),
]))
const block = (text, startMarker, endMarker) => {
  const start = text.indexOf(startMarker)
  assert.ok(start >= 0, startMarker)
  const end = text.indexOf(endMarker, start + startMarker.length)
  assert.ok(end > start, endMarker)
  return text.slice(start, end)
}

test('metrics uses compact DataTable only for denials and formats its timestamp in server time', () => {
  const view = src('views/server/metrics.vue')
  for (const pattern of [
    /import \{ useServerTime \} from '@\/composables\/useServerTime'/,
    /import \{ serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/,
    /import DataTable from '@\/components\/ui\/DataTable\.vue'/,
    /import CellText from '@\/components\/ui\/CellText\.vue'/,
    /<data-table[\s\S]*?v-if="api\.rate_limit_denials\.length"[\s\S]*?density="compact"[\s\S]*?border/,
    /<div v-else class="metrics-muted">\{\{ T\('MetricsNoDenials'\) \}\}<\/div>/,
    /\{ prop: 'class', label: T\('MetricsClass'\), type: 'text' \}/,
    /\{ prop: 'scope', label: T\('MetricsScope'\), type: 'text' \}/,
    /\{ prop: 'count', label: T\('MetricsCount'\), type: 'number' \}/,
    /lastUpdated\.value = Math\.floor\(Date\.now\(\) \/ 1000\)/,
    /serverTime\.formatShort\(lastUpdated\.value\)/,
    /serverTime\.formatFull\(lastUpdated\.value\)/,
    /T\('MetricsUpdatedAt', \{ time: updatedShort \}\)/,
    /T\('MetricsUpdatedAt', \{ time: updatedFull \}\)/,
    /T\('MetricsUpdatedAt', \{ time: serverTimeStateLabel\(\) \}\)/,
    /value\.toLocaleString\(appLocale\(\)\)/,
  ]) assert.match(view, pattern)
  assert.doesNotMatch(view, /<el-table|show-overflow-tooltip|align="right"|lastUpdatedText/)
  assert.doesNotMatch(view, /Intl\.DateTimeFormat|new Date\(|toISOString|\bUTC\b/)
})

test('Server Config shows the effective time zone read-only with explicit states', () => {
  const config = src('views/server/config.vue')
  for (const pattern of [
    /import \{ formatServerOffset, readServerTimeConfig, serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/,
    /const serverTimezone = computed\(\(\) => \{/,
    /if \(error\.value\) return \{ state: 'error'/,
    /state: 'loading'/,
    /return readServerTimeConfig\(cfg\.value\)/,
    /formatServerOffset\(config\.offsetSeconds \/ 60\)/,
    /T\(serverTimeStateKey\(serverTimezone\.value\.state\)\)/,
  ]) assert.match(config, pattern)
  const section = block(config, '<page-section :title="T(\'ProductServerTimezone\')"', '</page-section>')
  for (const pattern of [
    /:subtitle="T\('ProductServerTimezoneHelp'\)"/,
    /serverTimezone\.state === 'ready'/,
    /serverTimezone\.zone/,
    /serverTimezoneMeta/,
    /serverTimezoneStateLabel/,
  ]) assert.match(section, pattern)
  assert.doesNotMatch(section, /<el-input|<el-select|<el-switch|<el-input-number|<el-button|<input|<select|<textarea|contenteditable/)

  for (const state of ['unset', 'invalid', 'unsupported']) {
    assert.deepEqual(
      readServerTimeConfig({ server_timezone_state: state, server_timezone: 'Europe/Moscow', server_timezone_offset_seconds: 10800 }),
      { state, zone: null, name: null, offsetSeconds: null },
      state,
    )
  }
  assert.equal(readServerTimeConfig({}).state, 'unavailable')
})

test('TLS certificate expiry is parsed as RFC3339 and formatted in the server zone', () => {
  const editor = src('views/server/ProductSettingsEditor.vue')
  for (const pattern of [
    /import \{ useServerTime \} from '@\/composables\/useServerTime'/,
    /import \{ parseServerInstant, serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/,
    /import CellText from '@\/components\/ui\/CellText\.vue'/,
    /parseServerInstant\(diagnostics\.value\?\.tls_not_after \|\| ''\)/,
    /serverTime\.formatShort\(tlsExpiryInstant\.value, \{ unit: 'milliseconds' \}\)/,
    /serverTime\.formatFull\(tlsExpiryInstant\.value, \{ unit: 'milliseconds' \}\)/,
    /T\('ProductCertificateExpiry', \{ value: tlsExpiryShort \}\)/,
    /T\('ProductCertificateExpiry', \{ value: tlsExpiryFull \}\)/,
    /T\('ProductCertificateExpiry', \{ value: serverTimeStateLabel \}\)/,
    /ProductCertificateStatus/,
    /tlsError/,
  ]) assert.match(editor, pattern)
  assert.doesNotMatch(editor, /toLocaleString|new Date\(|toISOString|Intl\.DateTimeFormat|\bUTC\b/)

  const instant = parseServerInstant('2026-01-10T09:00:00Z')
  assert.equal(formatServerShort(instant, 'Europe/Moscow', { unit: 'milliseconds' }), '2026-01-10 12:00')
  assert.equal(
    formatServerFull(instant, 'Europe/Moscow', { unit: 'milliseconds' }),
    '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)',
  )
})

test('license dates render through ServerDate and confirmations use zoned server time', () => {
  const view = src('views/server/license.vue')
  for (const pattern of [
    /import ServerDate from '@\/components\/ui\/ServerDate\.vue'/,
    /import \{ useServerTime \} from '@\/composables\/useServerTime'/,
    /import \{ serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/,
    /const confirmTime = unix => serverTime\.formatFull\(unix\) \|\| serverTimeStateLabel\(\)/,
    /T\('LicenseImportConfirmExpired', \{ time: confirmTime\(payload\.expires_at\) \}\)/,
    /T\('LicenseImportConfirmNotYetValid', \{ time: confirmTime\(payload\.not_before\) \}\)/,
    /const daysLeft = computed\(\(\) => \{/,
    /status\.value\.state === 'grace' \? status\.value\.grace_until : status\.value\.expires_at/,
    /Math\.ceil\(\(target - now\) \/ 86400\)/,
    /status\.grace_period_seconds/,
    /const stateTagType = /,
    /const doImport = async/,
    /const doRevoke = async/,
  ]) assert.match(view, pattern)
  for (const field of ['expires_at', 'issued_at', 'not_before', 'grace_until', 'imported_at', 'last_seen_at', 'now']) {
    assert.ok(view.includes(`<server-date :value="status.${field}"`), field)
  }
  assert.doesNotMatch(view, /formatTime|appLocale|Intl\.DateTimeFormat|toLocaleString|toISOString|new Date\(|\bUTC\b/)
  assert.match(view, /Math\.floor\(Date\.now\(\) \/ 1000\)/)
})

test('dashboard logs use additive unix seconds, legacy wall time stays labelled and empty stays empty', () => {
  const legacy = dateCellProps({ created_at: '2026-01-10 09:00:00' }, { prop: 'created_at' })
  assert.deepEqual(legacy, { value: '2026-01-10 09:00:00', unit: 'seconds', legacy: true })
  const unix = dateCellProps({ created_at: '2026-01-10 09:00:00', created_at_unix: 1768035600 }, { prop: 'created_at' })
  assert.deepEqual(unix, { value: 1768035600000, unit: 'milliseconds', legacy: false })
  assert.deepEqual(dateCellProps({ created_at: '' }, { prop: 'created_at' }), {
    value: null, unit: 'seconds', legacy: false,
  })

  const dashboard = src('views/index/index.vue')
  for (const pattern of [
    /import \{ useServerTime \} from '@\/composables\/useServerTime'/,
    /import \{ serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/,
    /import \{ dateCellProps \} from '@\/components\/ui\/dataTableColumns\.mjs'/,
    /import CellText from '@\/components\/ui\/CellText\.vue'/,
    /import ServerDate from '@\/components\/ui\/ServerDate\.vue'/,
    /components: \{[^}]*\bCellText\b[^}]*\bServerDate\b/,
    /const activityDateProps = log => dateCellProps\(log, \{ prop: 'created_at' \}\)/,
    /<span class="activity-time"><server-date v-bind="activityDateProps\(log\)" \/><\/span>/,
    /const presenceSnapshotAt = computed\(\(\) => \{/,
    /serverTime\.formatShort\(value, \{ unit: 'milliseconds' \}\)/,
    /serverTime\.formatFull\(value, \{ unit: 'milliseconds' \}\)/,
    /T\('DashboardReceivedAt', \{ time: statsReceivedShort \}\)/,
    /T\('DashboardReceivedAt', \{ time: statsReceivedFull \}\)/,
    /T\('DashboardReceivedAt', \{ time: logsReceivedShort \}\)/,
    /T\('DashboardReceivedAt', \{ time: logsReceivedFull \}\)/,
    /T\('DashboardPresenceSnapshotAt', \{ time: presenceSnapshotShort \}\)/,
    /T\('DashboardPresenceSnapshotAt', \{ time: presenceSnapshotFull \}\)/,
    /T\('DashboardPresenceSnapshotUnavailable'\)/,
  ]) assert.match(dashboard, pattern)
  assert.doesNotMatch(dashboard, /peerInstant|toLocaleString|toISOString|Intl\.DateTimeFormat|new Date\(|\bUTC\b/)

  const receivedAt = Date.parse('2026-01-10T09:00:00Z')
  assert.equal(formatServerShort(receivedAt, 'Europe/Moscow', { unit: 'milliseconds' }), '2026-01-10 12:00')
  assert.equal(
    formatServerFull(receivedAt, 'Europe/Moscow', { unit: 'milliseconds' }),
    '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)',
  )
})

test('obsolete browser date helpers are removed and localized keys stay in parity', () => {
  assert.equal('peerInstant' in peerPresence, false)
  assert.equal(typeof peerPresence.peerPresenceValue, 'function')
  assert.equal(typeof peerPresence.peerSnapshotStale, 'function')
  const timeSource = src('utils/time.js')
  assert.doesNotMatch(timeSource, /formatTime/)
  assert.match(timeSource, /export function timeAgo/)

  const enKeys = Object.keys(catalogs.en).sort()
  assert.deepEqual(Object.keys(catalogs.ru).sort(), enKeys)
  assert.deepEqual(Object.keys(catalogs.zh_CN).sort(), enKeys)
  for (const [lang, catalog] of Object.entries(catalogs)) {
    for (const key of [
      'ProductServerTimezone', 'ProductServerTimezoneHelp', 'ProductCertificateExpiry',
      'DashboardReceivedAt', 'DashboardPresenceSnapshotAt', 'MetricsUpdatedAt',
    ]) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} ${key}`)
    }
    assert.match(catalog.ProductServerTimezoneHelp.One, /TZ/, lang)
    assert.match(catalog.DashboardReceivedAt.One, /\{time\}/, lang)
    assert.match(catalog.DashboardPresenceSnapshotAt.One, /\{time\}/, lang)
    assert.doesNotMatch(catalog.DashboardReceivedAt.One, /UTC|browser|браузер|浏览器/i, lang)
    assert.doesNotMatch(catalog.DashboardPresenceSnapshotAt.One, /UTC/i, lang)
    assert.match(catalog.MetricsUpdatedAt.One, /\{time\}/, lang)
  }
})
