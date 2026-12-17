import { computed, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { peerInstant, peerPresenceValue } from '@/utils/peerPresence.mjs'

export function usePeerSnapshot(query, state, fetchList) {
  const snapshot = ref(null)
  const snapshotLabel = computed(() => peerInstant(snapshot.value))

  const getList = createLatestListLoader(query, state, fetchList, rows => rows, data => {
    snapshot.value = data.snapshot_at
  })
  // Presence is the API's classification of the HBBS registration snapshot.
  // The server field is rendered directly: no client-side window, timer or
  // activity timestamp may turn it into online/offline.
  const presence = row => peerPresenceValue(row?.presence)
  // The three diagnostics stay separate: HBBS registration, API HTTP
  // activity and the client's inventory report.
  const lastSeenAbsolute = row => peerInstant(row?.last_online_time)
  const hbbsSeenLabel = row => peerInstant(row?.last_hbbs_seen)
  const inventoryLabel = row => peerInstant(row?.last_sysinfo_at)
  return {
    getList, presence, snapshotLabel,
    lastSeenAbsolute, hbbsSeenLabel, inventoryLabel,
  }
}
