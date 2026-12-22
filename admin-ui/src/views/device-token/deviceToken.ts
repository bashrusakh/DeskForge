// Pure helpers of the device-token page: canonical scopes, form validation,
// the create payload and the derived row state. The plaintext secret never
// enters this module, Pinia or storage.

export type TokenState = 'revoked' | 'expired' | 'active'

// The scopes accepted by admin.DeviceTokenCreateForm.
export const DEVICE_TOKEN_SCOPES: readonly string[] = ['devices:read', 'devices:write']

// canonicalScopes trims, de-duplicates and sorts. The server stores the same
// canonical form, so the UI never presents a different order as meaningful.
export function canonicalScopes (scopes: readonly unknown[] | null | undefined): string[] {
  const unique = new Set<string>()
  for (const raw of scopes || []) {
    const scope = String(raw || '').trim()
    if (scope) unique.add(scope)
  }
  return [...unique].sort()
}

// scopesOf reads the stored comma-separated string (or an array) as a list.
export function scopesOf (value: unknown): string[] {
  if (Array.isArray(value)) return canonicalScopes(value)
  return canonicalScopes(String(value || '').split(','))
}

export function scopeLabelKey (scope: string): string {
  if (scope === 'devices:write') return 'DeviceTokenScopeDevicesWrite'
  if (scope === 'devices:read') return 'DeviceTokenScopeDevicesRead'
  // Unknown or future scopes keep their raw value instead of claiming to be
  // a read scope the token does not actually carry.
  return 'DeviceTokenScopeUnknownRaw'
}

// expiryToUnix converts the date picker value to Unix seconds; empty means 0
// (no expiry). Numbers are treated as milliseconds.
export function expiryToUnix (value: unknown): number {
  if (value === null || value === undefined || value === '') return 0
  const ms = value instanceof Date
    ? value.getTime()
    : Number.isFinite(Number(value)) ? Number(value) : Date.parse(String(value))
  if (!Number.isFinite(ms) || ms <= 0) return 0
  return Math.floor(ms / 1000)
}

export interface TokenFormInput {
  name?: unknown
  scopes?: readonly string[] | null
  expiresAt?: unknown
}

// validateTokenForm returns i18n keys, never messages, so the view decides the
// language. A past expiry is rejected instead of silently creating a dead
// token.
export function validateTokenForm (form: TokenFormInput | null | undefined, now: number = Date.now()): string[] {
  const errors: string[] = []
  if (!String(form?.name || '').trim()) errors.push('DeviceTokenNameRequired')
  const scopes = canonicalScopes(form?.scopes)
  if (!scopes.length) errors.push('DeviceTokenScopesRequired')
  if (scopes.some(scope => !DEVICE_TOKEN_SCOPES.includes(scope))) errors.push('DeviceTokenScopeUnknown')
  const expiresAt = expiryToUnix(form?.expiresAt)
  if (expiresAt > 0 && expiresAt <= Math.floor(now / 1000)) errors.push('DeviceTokenExpiryPast')
  return errors
}

export interface TokenCreatePayload {
  name: string
  scopes: string[]
  expires_at: number
}

export function buildTokenPayload (form: TokenFormInput | null | undefined, now: number = Date.now()): TokenCreatePayload | null {
  if (!form || validateTokenForm(form, now).length) return null
  return {
    name: String(form.name).trim(),
    scopes: canonicalScopes(form.scopes),
    expires_at: expiryToUnix(form.expiresAt),
  }
}

export interface TokenExpiryFields {
  revoked_at?: unknown
  expires_at?: unknown
}

// tokenState: revoked wins over expired; 0 timestamps mean "never".
export function tokenState (token: TokenExpiryFields | null | undefined, now: number = Date.now()): TokenState {
  if (Number(token?.revoked_at) > 0) return 'revoked'
  const expiresAt = Number(token?.expires_at)
  if (expiresAt > 0 && expiresAt * 1000 <= now) return 'expired'
  return 'active'
}

const STATE_KEYS: Record<string, string> = {
  revoked: 'DeviceTokenRevoked',
  expired: 'DeviceTokenExpired',
  active: 'DeviceTokenActive',
}

export function tokenStateKey (state: string): string {
  return STATE_KEYS[state] || 'DeviceTokenActive'
}

type TagType = 'success' | 'warning' | 'danger' | 'info'

const STATE_TAG_TYPES: Record<string, TagType> = {
  revoked: 'danger',
  expired: 'warning',
  active: 'success',
}

export function tokenStateTagType (state: string): TagType {
  return STATE_TAG_TYPES[state] || 'info'
}
