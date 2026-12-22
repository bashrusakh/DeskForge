const statsKeys = ['total_users', 'total_peers', 'online_peers', 'offline_peers', 'unknown_peers', 'total_groups', 'recent_logins', 'total_logins']
const presenceKeys = ['total_peers', 'online_peers', 'offline_peers', 'unknown_peers']
const validCount = n => Number.isSafeInteger(n) && n >= 0

export function readDashboardStats(response) {
  const data = response?.data
  if (response?.code !== 0 || !data || typeof data !== 'object' || Array.isArray(data)) throw Error('Invalid statistics response')
  // A missing counter stays unknown (null) and is rendered as such: it is
  // never converted to a measured zero or to the offline presence state.
  const result = {
    snapshot_at: validCount(data.snapshot_at) && data.snapshot_at > 0 ? data.snapshot_at : null,
    presence_window_seconds: validCount(data.presence_window_seconds) && data.presence_window_seconds > 0 ? data.presence_window_seconds : null,
  }
  for (const key of statsKeys) {
    result[key] = validCount(data[key]) ? data[key] : null
  }
  // The presence partition is one measurement. A complete but contradictory
  // response cannot establish which state is wrong, so none is shown.
  if (presenceKeys.every(key => result[key] !== null) &&
      result.online_peers + result.offline_peers + result.unknown_peers !== result.total_peers) {
    for (const key of presenceKeys) result[key] = null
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
      const receivedAt = Number(now())
      if (!Number.isFinite(receivedAt) || receivedAt <= 0) throw new Error('Invalid snapshot receipt time')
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
