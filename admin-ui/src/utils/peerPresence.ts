export type PeerPresence = 'unknown' | 'online' | 'offline'

export function peerInstant (seconds: number): string | null {
  if (!Number.isSafeInteger(seconds) || seconds <= 0) return null
  const date = new Date(seconds * 1000)
  return Number.isFinite(date.getTime()) ? date.toISOString().replace('T', ' ').replace('.000Z', ' UTC') : null
}

export function validPeerSnapshot (snapshot: number, window: number): boolean {
  return peerInstant(snapshot) !== null && Number.isSafeInteger(window) && window > 0
}

export function peerSnapshotStale (snapshot: number, window: number, elapsed: number): boolean {
  return !validPeerSnapshot(snapshot, window) || !Number.isFinite(elapsed) || elapsed < 0 || elapsed >= window * 1000
}

export function peerPresence (heartbeat: number, snapshot: number, window: number, elapsed: number): PeerPresence {
  if (peerSnapshotStale(snapshot, window, elapsed) || !peerInstant(heartbeat) || heartbeat > snapshot) return 'unknown'
  // At the snapshot instant, a recent heartbeat is evidence of activity;
  // never infer an offline transition from a stale row without polling.
  return heartbeat > snapshot - window ? 'online' : 'offline'
}
