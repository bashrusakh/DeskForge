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
} from '../src/views/device-token/deviceToken.ts'

const NOW = Date.UTC(2026, 0, 2, 3, 4, 5)
const FUTURE = new Date(NOW + 24 * 60 * 60 * 1000)
const PAST = new Date(NOW - 24 * 60 * 60 * 1000)

test('scopes are canonical and readable from the stored comma string', () => {
  assert.deepEqual(DEVICE_TOKEN_SCOPES, ['devices:read', 'devices:write'])
  assert.deepEqual(canonicalScopes(['devices:write', ' devices:read ', 'devices:write', '']),
    ['devices:read', 'devices:write'])
  assert.deepEqual(scopesOf('devices:write,devices:read'), ['devices:read', 'devices:write'])
  assert.deepEqual(scopesOf(''), [])
  assert.deepEqual(scopesOf(null), [])
  assert.equal(scopeLabelKey('devices:write'), 'DeviceTokenScopeDevicesWrite')
  assert.equal(scopeLabelKey('devices:read'), 'DeviceTokenScopeDevicesRead')
  // An unknown scope keeps an explicit raw label instead of claiming read.
  assert.equal(scopeLabelKey('admin:all'), 'DeviceTokenScopeUnknownRaw')
  assert.equal(scopeLabelKey(''), 'DeviceTokenScopeUnknownRaw')
})

test('expiry converts the picker value to Unix seconds and empty means no expiry', () => {
  assert.equal(expiryToUnix(null), 0)
  assert.equal(expiryToUnix(''), 0)
  assert.equal(expiryToUnix(0), 0)
  assert.equal(expiryToUnix(FUTURE), Math.floor(FUTURE.getTime() / 1000))
  assert.equal(expiryToUnix('not a date'), 0)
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

test('the create payload is canonical and never contains an invalid form', () => {
  assert.deepEqual(buildTokenPayload({ name: ' laptop ', scopes: ['devices:write', 'devices:read'], expiresAt: FUTURE }, NOW),
    { name: 'laptop', scopes: ['devices:read', 'devices:write'], expires_at: Math.floor(FUTURE.getTime() / 1000) })
  assert.deepEqual(buildTokenPayload({ name: 'laptop', scopes: ['devices:read'], expiresAt: null }, NOW),
    { name: 'laptop', scopes: ['devices:read'], expires_at: 0 })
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
  // The page header owns the title; the section carries only the count.
  assert.equal((view.match(/T\('DeviceTokens'\)/g) || []).length, 1)
  // A failed load reports the count as unavailable, never as zero.
  assert.match(view, /listRes\.error \? T\('RecordCountUnknown'\) : T\('RecordCount'/)
  // The fixed newest-first order is a separate non-interactive note, not a
  // change to the count/error subtitle or an interactive sort.
  assert.match(view, /<page-section[\s\S]*?<p class="device-token-order-note">\{\{ T\('DeviceTokenNewestFirst'\) \}\}<\/p>\s*<data-table/)
  const columns = view.slice(view.indexOf('const columns'), view.indexOf('const createDialog'))
  assert.doesNotMatch(columns, /\bsortable\b/)
  assert.doesNotMatch(columns, /prop:\s*'id'/)
  // Revoke is a shared row action, and a revoked row hides it instead of
  // repeating the state tag as a disabled control.
  assert.match(view, /<row-actions :actions=/)
  assert.match(view, /visible: !\(row\.revoked_at > 0\)/)
  assert.doesNotMatch(view, /:disabled="row\.revoked_at > 0"/)
  // Unknown scopes render their raw value.
  assert.match(view, /T\(scopeLabelKey\(scope\), \{ scope \}\)/)
  // The one-time secret cannot be dismissed by Escape or the header X.
  assert.match(view, /:close-on-press-escape="false"/)
  assert.match(view, /:show-close="false"/)
  const copy = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [lang, JSON.parse(readFileSync(new URL(`../src/utils/i18n/${lang}.json`, import.meta.url), 'utf8')).DeviceTokenNewestFirst.One]))
  assert.deepEqual([copy.en, Boolean(copy.ru.trim()), Boolean(copy.zh_CN.trim())], ['Newest first', true, true])
})
