const statsKeys = ['online_ids', 'registered_ids', 'online_peers', 'total_peers', 'total_users', 'total_groups', 'recent_logins', 'total_logins'] as const
type StatsKey = typeof statsKeys[number]

export type DashboardStats = Record<StatsKey, number | null>
export type DashboardLogRow = { id: number; [key: string]: unknown }
export type ApiResponse = { code?: number; data?: unknown }

const validCount = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n >= 0

export function readDashboardStats (response: ApiResponse): DashboardStats {
  const data = response?.data
  if (response?.code !== 0 || !data || typeof data !== 'object' || Array.isArray(data)) throw Error('Invalid statistics response')
  const record = data as Record<string, unknown>
  const result = {} as DashboardStats
  for (const key of statsKeys) {
    const value = record[key]
    if (validCount(value)) result[key] = value
    else if (key === 'online_ids' || key === 'registered_ids') result[key] = null
    else throw Error('Missing statistics counter: ' + key)
  }
  // HBBS reports the two counters together. A partial or contradictory
  // measurement cannot establish either of them.
  if (result.online_ids === null || result.registered_ids === null || result.online_ids > result.registered_ids) {
    result.online_ids = null
    result.registered_ids = null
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
