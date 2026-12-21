// The API classifies presence from the last HBBS registration snapshot and
// returns it on each row. The UI only maps that value: it never infers
// transport presence from HTTP activity (last_online_time) or a local window.
const presenceValues = ['online', 'offline', 'unknown']

export function peerPresenceValue(value) {
  return presenceValues.includes(value) ? value : 'unknown'
}

const matchStateKeys = [
  'PeerMatchStateUnreconciled',
  'PeerMatchStateMatched',
  'PeerMatchStateQuarantined',
  'PeerMatchStateRegistrationGone',
]

export function peerMatchStateKey(value) {
  return Number.isInteger(value) && matchStateKeys[value] ? matchStateKeys[value] : 'DashboardUnknown'
}

export function peerInstant(seconds) {
  if (!Number.isSafeInteger(seconds) || seconds <= 0) return null
  const date = new Date(seconds * 1000)
  return Number.isFinite(date.getTime()) ? date.toISOString().replace('T', ' ').replace('.000Z', ' UTC') : null
}

// The snapshot-age cue is informational: it describes how old the server's
// presence snapshot is against the server-declared freshness window. It never
// changes a row's server-provided presence; a missing value stays unknown.
export function peerSnapshotAge(seconds, nowSeconds) {
  if (!Number.isSafeInteger(seconds) || seconds <= 0) return null
  if (!Number.isFinite(nowSeconds)) return null
  return Math.max(0, Math.floor(nowSeconds) - seconds)
}

export function peerSnapshotStale(snapshot, windowSeconds, nowSeconds) {
  if (!Number.isSafeInteger(windowSeconds) || windowSeconds <= 0) return false
  const age = peerSnapshotAge(snapshot, nowSeconds)
  return age !== null && age >= windowSeconds
}
