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

export function validPeerSnapshot(snapshot, window) {
  return peerInstant(snapshot) !== null && Number.isSafeInteger(window) && window > 0
}

export function peerSnapshotStale(snapshot, window, elapsed) {
  return !validPeerSnapshot(snapshot, window) || !Number.isFinite(elapsed) || elapsed < 0 || elapsed >= window * 1000
}
