// Element Plus uses custom sorting; the API orders the full filtered result.
export function applyServerSort(query, event, allowed, reload, fallback = '', fallbackOrder = 'asc') {
  const { prop, order } = event || {}
  if (order && (!allowed.includes(prop) || !['ascending', 'descending'].includes(order))) return false
  const field = order ? prop : fallback
  const direction = order ? (order === 'descending' ? 'desc' : 'asc') : field ? fallbackOrder : ''
  if (query.sort_by === field && query.sort_order === direction) return false
  query.sort_by = field
  query.sort_order = direction
  reload()
  return true
}

export function sortableColumn(column, allowed) {
  return allowed.includes(column.prop)
    ? { ...column, sortable: 'custom', sortOrders: ['ascending', 'descending'] }
    : column
}

// A late response may neither overwrite newer rows nor change loading state.
export function createLatestListLoader(query, state, fetchList, normalize = rows => rows, onLoaded = () => {}) {
  let generation = 0
  const load = async () => {
    const current = ++generation
    const params = { ...query }
    state.loading = true
    state.error = false
    state.list = []
    try {
      const res = await fetchList(params)
      if (current !== generation) return
      if (res?.code !== 0 || !res.data || typeof res.data.total !== 'number') throw new Error('Invalid list response')
      const rows = res.data.list ?? []
      const offset = (Math.max(1, Number(params.page) || 1) - 1) * (Number(params.page_size) || 10)
      if (!Array.isArray(rows) || (res.data.total > offset && res.data.list == null)) throw new Error('Invalid list rows')
      const normalized = await normalize(rows)
      if (current !== generation) return
      onLoaded(res.data)
      state.list = normalized
      state.total = res.data.total
    } catch {
      if (current !== generation) return
      state.error = true
      state.list = []
      state.total = 0
    } finally {
      if (current === generation) state.loading = false
    }
  }
  load.reset = () => {
    generation++
    Object.assign(state, { list: [], total: 0, loading: false, error: false })
  }
  return load
}
