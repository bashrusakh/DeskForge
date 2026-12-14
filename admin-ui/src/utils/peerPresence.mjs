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

export function peerPresence(heartbeat, snapshot, window, elapsed) {
  if (peerSnapshotStale(snapshot, window, elapsed) || !peerInstant(heartbeat) || heartbeat > snapshot) return 'unknown'
  // At the snapshot instant, a recent heartbeat is evidence of activity;
  // never infer an offline transition from a stale row without polling.
  return heartbeat > snapshot - window ? 'online' : 'offline'
}
