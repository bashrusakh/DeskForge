const statsKeys = ['online_ids', 'registered_ids', 'online_peers', 'total_peers', 'total_users', 'total_groups', 'recent_logins', 'total_logins']
const validCount = n => Number.isSafeInteger(n) && n >= 0

export function readDashboardStats(response) {
  const data = response?.data
  if (response?.code !== 0 || !data || typeof data !== 'object' || Array.isArray(data)) throw Error('Invalid statistics response')
  const result = {}
  for (const key of statsKeys) {
    const value = data[key]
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

export function readDashboardLogs(response) {
  const data = response?.data
  if (response?.code !== 0 || !validCount(data?.total)) throw Error('Invalid login history response')
  const rows = data.list ?? []
  if (!Array.isArray(rows) || rows.length !== Math.min(10, data.total) ||
      rows.some(row => !row || typeof row !== 'object' || !validCount(row.id) || row.id === 0) ||
      new Set(rows.map(row => row.id)).size !== rows.length) throw Error('Invalid login history rows')
  return rows
}

// Keep the last successful snapshot on refresh failure, without changing its
// receipt timestamp. The caller labels it as stale. Never overlap requests.
export function createSnapshotLoader(state, fetchSnapshot, readSnapshot, now = Date.now) {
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
      // Fixed diagnostic: neither the response nor an AxiosError message
      // is needed here, and either may contain request credentials.
      console.warn('Dashboard snapshot refresh failed')
      state.error = true
      return false
    } finally {
      state.loading = false
    }
  }
}
