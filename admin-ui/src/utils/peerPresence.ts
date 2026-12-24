import { formatDateTime, parseDisplayInstant, type DisplayTimeFormatOptions } from '@/utils/displayTime.ts'

// The API classifies presence from the last HBBS registration snapshot and
// returns it on each row. The UI only maps that value: it never infers
// transport presence from HTTP activity (last_online_time) or a local window.
export type PeerPresence = 'online' | 'offline' | 'unknown'

const presenceValues = ['online', 'offline', 'unknown'] as const

export function peerPresenceValue (value: unknown): PeerPresence {
  return typeof value === 'string' && (presenceValues as readonly string[]).includes(value)
    ? value as PeerPresence
    : 'unknown'
}

// Presence belongs to the device id, not to one peer row: the simpleData
// enrichment can return several rows for the same id and only the sole
// matched row carries a value. The server guarantees at most one non-empty
// presence per device; the client still accepts exactly one and treats zero
// or several (even equal ones) as unknown instead of guessing.
export function peerPresenceFromRows (rows: readonly { presence?: unknown }[] | null | undefined): string | undefined {
  const values = (rows ?? [])
    .map(row => row?.presence)
    .filter((value): value is string => typeof value === 'string' && value !== '')
  return values.length === 1 ? values[0] : undefined
}

const matchStateKeys = [
  'PeerMatchStateUnreconciled',
  'PeerMatchStateMatched',
  'PeerMatchStateQuarantined',
  'PeerMatchStateRegistrationGone',
] as const

export function peerMatchStateKey (value: number): string {
  const key = Number.isInteger(value) ? matchStateKeys[value] : undefined
  return key ?? 'DashboardUnknown'
}

export function peerInstant (
  seconds: number | null | undefined,
  options: Omit<DisplayTimeFormatOptions, 'mode'> = {},
): string | null {
  if (typeof seconds !== 'number' || !Number.isSafeInteger(seconds) || seconds <= 0) return null
  if (!parseDisplayInstant(seconds)) return null
  return formatDateTime(seconds, options)
}

// The snapshot-age cue is informational: it describes how old the server's
// presence snapshot is against the server-declared freshness window. It never
// changes a row's server-provided presence; a missing value stays unknown.
export function peerSnapshotAge (seconds: number | null, nowSeconds: number): number | null {
  if (typeof seconds !== 'number' || !Number.isSafeInteger(seconds) || seconds <= 0) return null
  if (!Number.isFinite(nowSeconds)) return null
  return Math.max(0, Math.floor(nowSeconds) - seconds)
}

export function peerSnapshotStale (snapshot: number | null, windowSeconds: number | null, nowSeconds: number): boolean {
  if (typeof windowSeconds !== 'number' || !Number.isSafeInteger(windowSeconds) || windowSeconds <= 0) return false
  const age = peerSnapshotAge(snapshot, nowSeconds)
  return age !== null && age >= windowSeconds
}
