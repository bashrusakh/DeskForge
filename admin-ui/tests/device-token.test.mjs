import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import {
  DEVICE_TOKEN_SCOPES,
  buildTokenPayload,
  canonicalScopes,
  expiryToUnix,
  scopeLabelKey,
  scopesOf,
  tokenState,
  tokenStateKey,
  tokenStateTagType,
  validateTokenForm,
} from '../src/views/device-token/deviceToken.mjs'

const NOW = Date.UTC(2026, 0, 2, 3, 4, 5)
const FUTURE = new Date(NOW + 24 * 60 * 60 * 1000)
const PAST = new Date(NOW - 24 * 60 * 60 * 1000)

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

test('scopes are canonical and readable from the stored comma string', () => {
  assert.deepEqual(DEVICE_TOKEN_SCOPES, ['devices:read', 'devices:write'])
  assert.deepEqual(canonicalScopes(['devices:write', ' devices:read ', 'devices:write', '']),
    ['devices:read', 'devices:write'])
  assert.deepEqual(scopesOf('devices:write,devices:read'), ['devices:read', 'devices:write'])
  assert.deepEqual(scopesOf(''), [])
  assert.deepEqual(scopesOf(null), [])
  assert.equal(scopeLabelKey('devices:write'), 'DeviceTokenScopeDevicesWrite')
  assert.equal(scopeLabelKey('devices:read'), 'DeviceTokenScopeDevicesRead')
  assert.equal(scopeLabelKey('admin:all'), 'DeviceTokenScopeUnknownRaw')
  assert.equal(scopeLabelKey(''), 'DeviceTokenScopeUnknownRaw')
})

test('expiry converts picker values to Unix seconds and empty means no expiry', () => {
  assert.equal(expiryToUnix(null), 0)
  assert.equal(expiryToUnix(''), 0)
  assert.equal(expiryToUnix('   '), 0)
  assert.equal(expiryToUnix(0), 0)
  assert.equal(expiryToUnix(FUTURE), Math.floor(FUTURE.getTime() / 1000))
  assert.equal(expiryToUnix(FUTURE.getTime()), Math.floor(FUTURE.getTime() / 1000))
  assert.equal(expiryToUnix('2026-01-10T12:00:00Z'), Date.UTC(2026, 0, 10, 12) / 1000)
  assert.equal(expiryToUnix('2026-01-10 12:00:00', 'Europe/Moscow'), Date.UTC(2026, 0, 10, 9) / 1000)
  assert.equal(expiryToUnix('2026-01-10 12:00', 'Europe/Moscow'), Date.UTC(2026, 0, 10, 9) / 1000)
  assert.equal(expiryToUnix('2026-07-15 12:00:00', 'America/New_York'), Date.UTC(2026, 6, 15, 16) / 1000)
  // Invalid and unresolved values must not silently become "no expiry".
  assert.equal(expiryToUnix('not a date'), null)
  assert.equal(expiryToUnix('2026-01-10 12:00:00'), null)
  assert.equal(expiryToUnix('2026-03-08 02:30', 'America/New_York'), null)
  // The first occurrence of an ambiguous wall time is deterministic.
  assert.equal(expiryToUnix('2026-11-01 01:30', 'America/New_York'), Date.UTC(2026, 10, 1, 5, 30) / 1000)
  // A browser DST gap must not normalize a valid server-wall value.
  for (const browserZone of ['UTC', 'America/New_York', 'Europe/Berlin', 'Asia/Tokyo']) {
    withBrowserZone(browserZone, () => {
      assert.equal(
        expiryToUnix('2026-03-08 02:30', 'Europe/Moscow'),
        Date.UTC(2026, 2, 7, 23, 30) / 1000,
        browserZone,
      )
      assert.equal(expiryToUnix('2026-03-08 02:30', 'America/New_York'), null, browserZone)
    })
  }
})

test('token form validation returns translation keys for each real problem', () => {
  assert.deepEqual(validateTokenForm({ name: ' laptop ', scopes: ['devices:read'], expiresAt: FUTURE }, NOW), [])
  assert.deepEqual(validateTokenForm({ name: '   ', scopes: ['devices:read'] }, NOW), ['DeviceTokenNameRequired'])
  assert.deepEqual(validateTokenForm({ name: 'x', scopes: [] }, NOW), ['DeviceTokenScopesRequired'])
  assert.deepEqual(validateTokenForm({ name: 'x', scopes: ['admin:all'] }, NOW), ['DeviceTokenScopeUnknown'])
  assert.deepEqual(validateTokenForm({ name: 'x', scopes: ['devices:read'], expiresAt: PAST }, NOW),
    ['DeviceTokenExpiryPast'])
  assert.deepEqual(validateTokenForm({ name: '', scopes: [], expiresAt: PAST }, NOW), [
    'DeviceTokenNameRequired', 'DeviceTokenScopesRequired', 'DeviceTokenExpiryPast',
  ])
})

test('token expiry validation interprets naive strings in the server time zone', () => {
  const form = expiresAt => ({ name: 'laptop', scopes: ['devices:read'], expiresAt })
  assert.deepEqual(validateTokenForm(form('2026-01-10 12:00:00'), NOW, 'Europe/Moscow'), [])
  assert.deepEqual(validateTokenForm(form('2026-01-01 12:00:00'), NOW, 'Europe/Moscow'), ['DeviceTokenExpiryPast'])
  assert.deepEqual(validateTokenForm(form('2026-03-08 02:30'), Date.UTC(2026, 2, 1), 'America/New_York'),
    ['DeviceTokenExpiryInvalid'])
  assert.deepEqual(validateTokenForm(form('2026-11-01 01:30'), Date.UTC(2026, 9, 1), 'America/New_York'), [])
  assert.deepEqual(validateTokenForm(form('2026-01-10 12:00:00'), NOW), ['DeviceTokenExpiryInvalid'])
  assert.deepEqual(validateTokenForm(form('not a date'), NOW, 'UTC'), ['DeviceTokenExpiryInvalid'])
  assert.deepEqual(validateTokenForm(form('2026-02-30 09:00'), NOW, 'UTC'), ['DeviceTokenExpiryInvalid'])
  // An empty expiry stays valid without a ready server zone.
  assert.deepEqual(validateTokenForm(form(null), NOW), [])
  assert.deepEqual(validateTokenForm(form(''), NOW), [])
})

test('the create payload is canonical and never contains an invalid form', () => {
  assert.deepEqual(buildTokenPayload({ name: ' laptop ', scopes: ['devices:write', 'devices:read'], expiresAt: FUTURE }, NOW),
    { name: 'laptop', scopes: ['devices:read', 'devices:write'], expires_at: Math.floor(FUTURE.getTime() / 1000) })
  assert.deepEqual(buildTokenPayload({ name: 'laptop', scopes: ['devices:read'], expiresAt: null }, NOW),
    { name: 'laptop', scopes: ['devices:read'], expires_at: 0 })
  assert.deepEqual(
    buildTokenPayload({ name: 'laptop', scopes: ['devices:read'], expiresAt: '2026-01-10 12:00:00' }, NOW, 'Europe/Moscow'),
    { name: 'laptop', scopes: ['devices:read'], expires_at: Date.UTC(2026, 0, 10, 9) / 1000 },
  )
  assert.equal(buildTokenPayload({ name: 'laptop', scopes: ['devices:read'], expiresAt: '2026-03-08 02:30' }, NOW, 'America/New_York'), null)
  assert.equal(buildTokenPayload({ name: '', scopes: ['devices:read'] }, NOW), null)
})

test('row state distinguishes revoked, expired and active tokens', () => {
  const now = NOW
  assert.equal(tokenState({ revoked_at: 1, expires_at: 1 }, now), 'revoked')
  assert.equal(tokenState({ revoked_at: 0, expires_at: 1 }, now), 'expired')
  assert.equal(tokenState({ revoked_at: 0, expires_at: 0 }, now), 'active')
  assert.equal(tokenState({ revoked_at: 0, expires_at: Math.floor(FUTURE.getTime() / 1000) }, now), 'active')
  assert.equal(tokenStateKey('revoked'), 'DeviceTokenRevoked')
  assert.equal(tokenStateKey('expired'), 'DeviceTokenExpired')
  assert.equal(tokenStateKey('active'), 'DeviceTokenActive')
  assert.equal(tokenStateTagType('revoked'), 'danger')
  assert.equal(tokenStateTagType('expired'), 'warning')
  assert.equal(tokenStateTagType('active'), 'success')
})

test('the token page keeps one title, an honest count and shared row actions', () => {
  const view = readFileSync(new URL('../src/views/device-token/index.vue', import.meta.url), 'utf8')
  assert.equal((view.match(/T\('DeviceTokens'\)/g) || []).length, 1)
  assert.match(view, /listRes\.error \? T\('RecordCountUnknown'\) : T\('RecordCount'/)
  assert.match(view, /<row-actions :actions=/)
  assert.match(view, /visible: !\(row\.revoked_at > 0\)/)
  assert.doesNotMatch(view, /:disabled="row\.revoked_at > 0"/)
  assert.match(view, /T\(scopeLabelKey\(scope\), \{ scope \}\)/)
  assert.match(view, /:close-on-press-escape="false"/)
  assert.match(view, /:show-close="false"/)
})

test('the create form uses the server date-time picker and passes the server zone', () => {
  const view = readFileSync(new URL('../src/views/device-token/index.vue', import.meta.url), 'utf8')
  assert.match(view, /import ServerDateTimePicker from '@\/components\/ui\/ServerDateTimePicker\.vue'/)
  assert.match(view, /import \{ useServerTime \} from '@\/composables\/useServerTime'/)
  assert.match(view, /<server-date-time-picker v-model="createDialog\.expiresAt" type="datetime" :label="T\('DeviceTokenExpiry'\)" style="width: 100%"\/>/)
  assert.doesNotMatch(view, /<el-date-picker v-model="createDialog\.expiresAt"/)
  assert.match(view, /const serverTime = useServerTime\(\)/)
  assert.match(view, /const timeZone = serverTime\.zone\.value/)
  assert.match(view, /validateTokenForm\(createDialog, now, timeZone\)/)
  assert.match(view, /buildTokenPayload\(createDialog, now, timeZone\)/)
  assert.match(view, /role="alert" class="inline-error"/)
  assert.match(view, /T\(key\)/)
})
