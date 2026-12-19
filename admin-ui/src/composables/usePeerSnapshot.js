import { computed, onMounted, onActivated, onDeactivated, onBeforeUnmount, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { peerInstant, peerPresenceValue, peerSnapshotStale } from '@/utils/peerPresence.mjs'
import { timeAgo } from '@/utils/time'

export function usePeerSnapshot(query, state, fetchList) {
  const snapshot = ref(null)
  const windowSeconds = ref(null)
  const requestedAt = ref(null)
  const monotonicNow = ref(performance.now())
  const elapsed = computed(() => requestedAt.value == null ? Infinity : monotonicNow.value - requestedAt.value)
  const snapshotStale = computed(() => peerSnapshotStale(snapshot.value, windowSeconds.value, elapsed.value))
  const snapshotLabel = computed(() => peerInstant(snapshot.value))

  const tick = () => { monotonicNow.value = performance.now() }
  let timer = null
  let active = false
  const stop = () => {
    if (timer !== null) clearInterval(timer)
    timer = null
  }
  const visibility = () => {
    stop()
    if (active && !document.hidden) {
      tick()
      timer = setInterval(tick, 1000)
    }
  }
  const activate = () => {
    if (!active) {
      active = true
      document.addEventListener('visibilitychange', visibility)
    }
    visibility()
  }
  const deactivate = () => {
    active = false
    document.removeEventListener('visibilitychange', visibility)
    stop()
  }
  onMounted(activate)
  onActivated(activate)
  onDeactivated(deactivate)
  onBeforeUnmount(deactivate)

  const getList = createLatestListLoader(query, state, async params => {
    // Conservatively include the entire request duration in snapshot age.
    const start = performance.now()
    const res = await fetchList(params)
    return { ...res, data: res?.data && { ...res.data, localRequestStartedAt: start } }
  }, rows => rows, data => {
    snapshot.value = data.snapshot_at
    windowSeconds.value = data.presence_window_seconds
    requestedAt.value = data.localRequestStartedAt
    tick()
  })
  // Presence is the API's classification of the HBBS registration snapshot.
  // A missing value, or a snapshot older than the server's presence window,
  // is unknown, never offline. A background refresh keeps the rows usable.
  const presence = row => state.error || (state.loading && !state.refreshing) || snapshotStale.value
    ? 'unknown'
    : peerPresenceValue(row?.presence)
  // The three diagnostics stay separate: HBBS registration, API HTTP
  // activity and the client's inventory report.
  const lastSeenAbsolute = row => peerInstant(row?.last_online_time)
  const lastSeenLabel = row => {
    const absolute = lastSeenAbsolute(row)
    if (!absolute || snapshotStale.value || row.last_online_time > snapshot.value) return absolute
    return timeAgo(row.last_online_time * 1000, snapshot.value * 1000)
  }
  const hbbsSeenLabel = row => peerInstant(row?.last_hbbs_seen)
  const inventoryLabel = row => peerInstant(row?.last_sysinfo_at)
  return {
    getList, presence, snapshotLabel, snapshotStale,
    lastSeenLabel, lastSeenAbsolute, hbbsSeenLabel, inventoryLabel,
  }
}
