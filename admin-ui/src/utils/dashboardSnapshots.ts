const statsKeys = ['total_users', 'total_peers', 'online_peers', 'offline_peers', 'unknown_peers', 'total_groups', 'recent_logins', 'total_logins'] as const
type StatsKey = typeof statsKeys[number]
const presenceKeys = ['total_peers', 'online_peers', 'offline_peers', 'unknown_peers'] as const

export type DashboardStats = Record<StatsKey, number | null> & {
  snapshot_at: number | null
  presence_window_seconds: number | null
}
export type DashboardLogRow = { id: number; [key: string]: unknown }
export type ApiResponse = { code?: number; data?: unknown }

const validCount = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n >= 0

export function readDashboardStats (response: ApiResponse): DashboardStats {
  const data = response?.data
  if (response?.code !== 0 || !data || typeof data !== 'object' || Array.isArray(data)) throw Error('Invalid statistics response')
  const record = data as Record<string, unknown>
  // A missing counter stays unknown (null) and is rendered as such: it is
  // never converted to a measured zero or to the offline presence state.
  const result = {
    snapshot_at: validCount(record.snapshot_at) && record.snapshot_at > 0 ? record.snapshot_at : null,
    presence_window_seconds: validCount(record.presence_window_seconds) && record.presence_window_seconds > 0 ? record.presence_window_seconds : null,
  } as DashboardStats
  for (const key of statsKeys) {
    result[key] = validCount(record[key]) ? record[key] : null
  }
  // The presence partition is one measurement. A complete but contradictory
  // response cannot establish which state is wrong, so none is shown.
  if (presenceKeys.every(key => result[key] !== null) &&
      result.online_peers! + result.offline_peers! + result.unknown_peers! !== result.total_peers) {
    for (const key of presenceKeys) result[key] = null
  }
  return result
}

export function readDashboardLogs (response: ApiResponse): DashboardLogRow[] {
  const data = response?.data as { total?: unknown; list?: unknown } | undefined
  const total = data?.total
  if (response?.code !== 0 || !validCount(total)) throw Error('Invalid login history response')
  const rows = data?.list ?? []
  if (!Array.isArray(rows) || rows.length !== Math.min(10, total) ||
      rows.some(row => {
        const id = (row as { id?: unknown } | null)?.id
        return !row || typeof row !== 'object' || !validCount(id) || id === 0
      }) ||
      new Set(rows.map(row => (row as { id?: unknown } | null)?.id)).size !== rows.length) throw Error('Invalid login history rows')
  return rows as DashboardLogRow[]
}

export interface SnapshotState<T> {
  data: T | null
  receivedAt: string | null
  loading: boolean
  error: boolean
}

// Keep the last successful snapshot on refresh failure, without changing its
// receipt timestamp. The caller labels it as stale. Never overlap requests.
export function createSnapshotLoader<T> (
  state: SnapshotState<T>,
  fetchSnapshot: () => Promise<ApiResponse>,
  readSnapshot: (response: ApiResponse) => T,
  now: () => number = Date.now,
): () => Promise<boolean> {
  return async () => {
    if (state.loading) return false
    state.loading = true
    state.error = false
    try {
      const data = readSnapshot(await fetchSnapshot())
      const receivedAt = new Date(now()).toISOString().replace('T', ' ').replace(/\.\d{3}Z$/, '')
      state.data = data
      state.receivedAt = receivedAt
      return true
    } catch {
      // Fixed diagnostic: neither the response nor an error message
      // is needed here, and either may contain request credentials.
      console.warn('Dashboard snapshot refresh failed')
      state.error = true
      return false
    } finally {
      state.loading = false
    }
  }
}
