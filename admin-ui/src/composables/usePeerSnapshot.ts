import { computed, ref, type ComputedRef } from 'vue'
import { createLatestListLoader, type LatestListLoader, type ListData, type ListState } from '@/utils/serverSort.ts'
import { peerInstant, peerPresenceValue, peerSnapshotStale, type PeerPresence } from '@/utils/peerPresence.ts'
import { timeAgo } from '@/utils/time'
import { useReactiveNow } from '@/composables/useReactiveNow.ts'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'

export interface PeerSnapshotRow {
  presence?: string
  last_online_time?: number
  last_hbbs_seen?: number
  last_sysinfo_at?: number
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
}

// Accepts any endpoint-specific query type: the loader passes the reactive
// query object through unchanged, as the untyped call sites did.
export type PeerListFetcher = (params: never) => Promise<{
  code?: number
  data?: PeerSnapshotData & { total?: number; list?: PeerSnapshotRow[] | null }
}>

export interface PeerSnapshot {
  getList: LatestListLoader
  presence: (row?: PeerSnapshotRow | null) => PeerPresence
  snapshotAt: ComputedRef<number | null>
  snapshotLabel: ComputedRef<string | null>
  snapshotAgeLabel: ComputedRef<string | null>
  snapshotStale: ComputedRef<boolean>
  lastSeenAbsolute: (row?: PeerSnapshotRow | null) => string | null
  hbbsSeenLabel: (row?: PeerSnapshotRow | null) => string | null
  inventoryLabel: (row?: PeerSnapshotRow | null) => string | null
}

export function usePeerSnapshot (query: Record<string, unknown>, state: PeerSnapshotState, fetchList: PeerListFetcher): PeerSnapshot {
  const snapshot = ref<number | null>(null)
  const windowSeconds = ref<number | null>(null)
  const display = useDisplayTime()
  const displayOptions = () => ({ locale: display.locale.value, timeZone: display.timeZone.value })
  // Display-only clock for the snapshot age cue. It never gates presence.
  const now = useReactiveNow(30000)
  const snapshotAt = computed(() =>
    Number.isSafeInteger(snapshot.value) && snapshot.value !== null && snapshot.value > 0 ? snapshot.value : null)
  const snapshotLabel = computed(() => peerInstant(snapshot.value, {
    ...displayOptions(), withTimeZone: true,
  }))
  const snapshotAgeLabel = computed(() => snapshotLabel.value
    ? timeAgo(snapshot.value! * 1000, now.value)
    : null)
  // Informational only: the server's snapshot is older than the server's own
  // freshness window. Rows keep the server-provided presence either way.
  const snapshotStale = computed(() =>
    peerSnapshotStale(snapshot.value, windowSeconds.value, Math.floor(now.value / 1000)))

  const getList = createLatestListLoader(query, state as ListState<PeerSnapshotRow>, params => fetchList(params as never), rows => rows, data => {
    const snapshotData = data as ListData<PeerSnapshotRow> & PeerSnapshotData
    snapshot.value = snapshotData.snapshot_at ?? null
    windowSeconds.value = snapshotData.presence_window_seconds ?? null
  })
  // Presence is the API's classification of the HBBS registration snapshot.
  // The server field is rendered directly: no client-side window, timer or
  // activity timestamp may turn it into online/offline.
  const presence = (row?: PeerSnapshotRow | null) => peerPresenceValue(row?.presence)
  // The three diagnostics stay separate: HBBS registration, API HTTP
  // activity and the client's inventory report.
  const lastSeenAbsolute = (row?: PeerSnapshotRow | null) => peerInstant(row?.last_online_time, displayOptions())
  const hbbsSeenLabel = (row?: PeerSnapshotRow | null) => peerInstant(row?.last_hbbs_seen, displayOptions())
  const inventoryLabel = (row?: PeerSnapshotRow | null) => peerInstant(row?.last_sysinfo_at, displayOptions())
  return {
    getList, presence, snapshotAt, snapshotLabel, snapshotAgeLabel, snapshotStale,
    lastSeenAbsolute, hbbsSeenLabel, inventoryLabel,
  }
}
