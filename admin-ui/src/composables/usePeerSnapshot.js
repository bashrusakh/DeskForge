import { computed, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { peerPresenceValue, peerSnapshotStale } from '@/utils/peerPresence.mjs'
import { timeAgo } from '@/utils/time'
import { useReactiveNow } from '@/composables/useReactiveNow'

export function usePeerSnapshot(query, state, fetchList) {
  const snapshot = ref(null)
  const windowSeconds = ref(null)
  // Display-only clock for the snapshot age cue. It never gates presence.
  const now = useReactiveNow(30000)
  // Raw server snapshot instant (Unix seconds). Views format it through the
  // server-time layer; the peer tables never format instants with a fallback zone.
  const snapshotAt = computed(() =>
    Number.isSafeInteger(snapshot.value) && snapshot.value > 0 ? snapshot.value : null)
  const snapshotAgeLabel = computed(() => snapshotAt.value
    ? timeAgo(snapshotAt.value * 1000, now.value)
    : null)
  // Informational only: the server's snapshot is older than the server's own
  // freshness window. Rows keep the server-provided presence either way.
  const snapshotStale = computed(() =>
    peerSnapshotStale(snapshot.value, windowSeconds.value, Math.floor(now.value / 1000)))

  const getList = createLatestListLoader(query, state, fetchList, rows => rows, data => {
    snapshot.value = data.snapshot_at
    windowSeconds.value = data.presence_window_seconds
  })
  // Presence is the API's classification of the HBBS registration snapshot.
  // The server field is rendered directly: no client-side window, timer or
  // activity timestamp may turn it into online/offline.
  const presence = row => peerPresenceValue(row?.presence)
  return {
    getList, presence, snapshotAt, snapshotAgeLabel, snapshotStale,
  }
}
