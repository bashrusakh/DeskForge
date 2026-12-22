// Pure helpers of the device-token page: canonical scopes, form validation,
// the create payload and the derived row state. The plaintext secret never
// enters this module, Pinia or storage.
import { parseServerInstant, parseServerWallTime } from '../../utils/serverTime.mjs'

// The scopes accepted by admin.DeviceTokenCreateForm.
export const DEVICE_TOKEN_SCOPES = ['devices:read', 'devices:write']

const WALL_TIME = /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}(?::\d{2})?$/

// canonicalScopes trims, de-duplicates and sorts. The server stores the same
// canonical form, so the UI never presents a different order as meaningful.
export function canonicalScopes (scopes) {
  const unique = new Set()
  for (const raw of scopes || []) {
    const scope = String(raw || '').trim()
    if (scope) unique.add(scope)
  }
  return [...unique].sort()
}

// scopesOf reads the stored comma-separated string (or an array) as a list.
export function scopesOf (value) {
  if (Array.isArray(value)) return canonicalScopes(value)
  return canonicalScopes(String(value || '').split(','))
}

export function scopeLabelKey (scope) {
  if (scope === 'devices:write') return 'DeviceTokenScopeDevicesWrite'
  if (scope === 'devices:read') return 'DeviceTokenScopeDevicesRead'
  // Unknown or future scopes keep their raw value instead of claiming to be
  // a read scope the token does not actually carry.
  return 'DeviceTokenScopeUnknownRaw'
}

function parseExpiry (value, timeZone) {
  if (value === null || value === undefined) return { kind: 'empty' }
  if (typeof value === 'string') {
    const text = value.trim()
    if (!text) return { kind: 'empty' }
    if (WALL_TIME.test(text)) {
      const parsed = parseServerWallTime(text, timeZone)
      if (parsed.ok) return { kind: 'instant', instantMs: parsed.instantMs }
      return { kind: 'invalid', error: parsed.error }
    }
    const instantMs = parseServerInstant(text)
    return instantMs === null
      ? { kind: 'invalid', error: 'invalid' }
      : { kind: 'instant', instantMs }
  }
  if (value instanceof Date) {
    const ms = value.getTime()
    return Number.isFinite(ms)
      ? { kind: 'instant', instantMs: ms }
      : { kind: 'invalid', error: 'invalid' }
  }
  if (typeof value === 'number') {
    if (!Number.isFinite(value)) return { kind: 'invalid', error: 'invalid' }
    if (value <= 0) return { kind: 'empty' }
    return Number.isFinite(new Date(value).getTime())
      ? { kind: 'instant', instantMs: value }
      : { kind: 'invalid', error: 'invalid' }
  }
  return { kind: 'invalid', error: 'invalid' }
}

// expiryToUnix converts a picker value to Unix seconds. Naive wall-clock
// strings use the server time zone; empty means 0 (no expiry) and invalid
// input is null so validation can reject it instead of dropping the expiry.
export function expiryToUnix (value, timeZone) {
  const expiry = parseExpiry(value, timeZone)
  if (expiry.kind === 'empty') return 0
  if (expiry.kind !== 'instant') return null
  return Math.floor(expiry.instantMs / 1000)
}

// validateTokenForm returns i18n keys, never messages, so the view decides the
// language. A past expiry is rejected instead of silently creating a dead
// token.
export function validateTokenForm (form, now = Date.now(), timeZone) {
  const errors = []
  if (!String(form?.name || '').trim()) errors.push('DeviceTokenNameRequired')
  const scopes = canonicalScopes(form?.scopes)
  if (!scopes.length) errors.push('DeviceTokenScopesRequired')
  if (scopes.some(scope => !DEVICE_TOKEN_SCOPES.includes(scope))) errors.push('DeviceTokenScopeUnknown')
  const expiry = parseExpiry(form?.expiresAt, timeZone)
  if (expiry.kind === 'invalid') {
    errors.push('DeviceTokenExpiryInvalid')
  } else if (expiry.kind === 'instant' &&
      Math.floor(expiry.instantMs / 1000) <= Math.floor(now / 1000)) {
    errors.push('DeviceTokenExpiryPast')
  }
  return errors
}

export function buildTokenPayload (form, now = Date.now(), timeZone) {
  if (validateTokenForm(form, now, timeZone).length) return null
  const expiresAt = expiryToUnix(form.expiresAt, timeZone)
  if (expiresAt === null) return null
  return {
    name: String(form.name).trim(),
    scopes: canonicalScopes(form.scopes),
    expires_at: expiresAt,
  }
}

// tokenState: revoked wins over expired; 0 timestamps mean "never".
export function tokenState (token, now = Date.now()) {
  if (Number(token?.revoked_at) > 0) return 'revoked'
  if (Number(token?.expires_at) > 0 && Number(token.expires_at) * 1000 <= now) return 'expired'
  return 'active'
}

export function tokenStateKey (state) {
  return {
    revoked: 'DeviceTokenRevoked',
    expired: 'DeviceTokenExpired',
    active: 'DeviceTokenActive',
  }[state] || 'DeviceTokenActive'
}

export function tokenStateTagType (state) {
  return { revoked: 'danger', expired: 'warning', active: 'success' }[state] || 'info'
}
