import { computed, onMounted, onActivated, onDeactivated, onBeforeUnmount, ref, type ComputedRef } from 'vue'
import { createLatestListLoader, type LatestListLoader, type ListData, type ListState } from '@/utils/serverSort.ts'
import { peerInstant, peerPresence, peerSnapshotStale, type PeerPresence } from '@/utils/peerPresence.ts'
import { timeAgo } from '@/utils/time'

export interface PeerSnapshotRow {
  last_online_time?: number
}

export interface PeerSnapshotState {
  list: unknown[]
  total: number
  loading: boolean
  refreshing?: boolean
  error: boolean
}

export interface PeerSnapshotData {
  snapshot_at?: number
  presence_window_seconds?: number
  localRequestStartedAt?: number
}

// Accepts any endpoint-specific query type: the loader passes the reactive
// query object through unchanged, as the untyped call sites did.
export type PeerListFetcher = (params: never) => Promise<{
  code?: number
  data?: PeerSnapshotData & { list?: PeerSnapshotRow[] | null }
}>

export interface PeerSnapshot {
  getList: LatestListLoader
  presence: (row: PeerSnapshotRow) => PeerPresence
  snapshotLabel: ComputedRef<string | null>
  snapshotStale: ComputedRef<boolean>
  lastSeenLabel: (row: PeerSnapshotRow) => string | null
  lastSeenAbsolute: (row: PeerSnapshotRow) => string | null
}

export function usePeerSnapshot (query: Record<string, unknown>, state: PeerSnapshotState, fetchList: PeerListFetcher): PeerSnapshot {
  const snapshot = ref<number | null>(null)
  const windowSeconds = ref<number | null>(null)
  const requestedAt = ref<number | null>(null)
  const monotonicNow = ref(performance.now())
  const elapsed = computed(() => requestedAt.value == null ? Infinity : monotonicNow.value - requestedAt.value)
  const snapshotStale = computed(() => peerSnapshotStale(snapshot.value!, windowSeconds.value!, elapsed.value))
  const snapshotLabel = computed(() => peerInstant(snapshot.value!))

  const tick = () => { monotonicNow.value = performance.now() }
  let timer: ReturnType<typeof setInterval> | null = null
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

  const getList = createLatestListLoader(query, state as ListState<PeerSnapshotRow>, params => fetchList(params as never), rows => rows, data => {
    const snapshotData = data as ListData<PeerSnapshotRow> & PeerSnapshotData
    snapshot.value = snapshotData.snapshot_at ?? null
    windowSeconds.value = snapshotData.presence_window_seconds ?? null
    requestedAt.value = snapshotData.localRequestStartedAt ?? null
    tick()
  })
  const presence = (row: PeerSnapshotRow): PeerPresence => state.error || (state.loading && !state.refreshing) ? 'unknown' :
    peerPresence(row.last_online_time!, snapshot.value!, windowSeconds.value!, elapsed.value)
  const lastSeenAbsolute = (row: PeerSnapshotRow): string | null => peerInstant(row.last_online_time!)
  const lastSeenLabel = (row: PeerSnapshotRow): string | null => {
    const absolute = lastSeenAbsolute(row)
    if (!absolute || snapshotStale.value || row.last_online_time! > snapshot.value!) return absolute
    return timeAgo(row.last_online_time! * 1000, snapshot.value! * 1000)
  }
  return { getList, presence, snapshotLabel, snapshotStale, lastSeenLabel, lastSeenAbsolute }
}
