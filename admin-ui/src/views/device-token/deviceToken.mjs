// Pure helpers of the device-token page: canonical scopes, form validation,
// the create payload and the derived row state. The plaintext secret never
// enters this module, Pinia or storage.

// The scopes accepted by admin.DeviceTokenCreateForm.
export const DEVICE_TOKEN_SCOPES = ['devices:read', 'devices:write']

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

// expiryToUnix converts the date picker value to Unix seconds; empty means 0
// (no expiry). Numbers are treated as milliseconds.
export function expiryToUnix (value) {
  if (value === null || value === undefined || value === '') return 0
  const ms = value instanceof Date
    ? value.getTime()
    : Number.isFinite(Number(value)) ? Number(value) : Date.parse(value)
  if (!Number.isFinite(ms) || ms <= 0) return 0
  return Math.floor(ms / 1000)
}

// validateTokenForm returns i18n keys, never messages, so the view decides the
// language. A past expiry is rejected instead of silently creating a dead
// token.
export function validateTokenForm (form, now = Date.now()) {
  const errors = []
  if (!String(form?.name || '').trim()) errors.push('DeviceTokenNameRequired')
  const scopes = canonicalScopes(form?.scopes)
  if (!scopes.length) errors.push('DeviceTokenScopesRequired')
  if (scopes.some(scope => !DEVICE_TOKEN_SCOPES.includes(scope))) errors.push('DeviceTokenScopeUnknown')
  const expiresAt = expiryToUnix(form?.expiresAt)
  if (expiresAt > 0 && expiresAt <= Math.floor(now / 1000)) errors.push('DeviceTokenExpiryPast')
  return errors
}

export function buildTokenPayload (form, now = Date.now()) {
  if (validateTokenForm(form, now).length) return null
  return {
    name: String(form.name).trim(),
    scopes: canonicalScopes(form.scopes),
    expires_at: expiryToUnix(form.expiresAt),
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
