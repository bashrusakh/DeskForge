export interface SortQuery {
  sort_by?: string
  sort_order?: string
}

export interface SortEvent {
  prop?: string
  order?: string | null
}

// Element Plus uses custom sorting; the API orders the full filtered result.
export function applyServerSort (query: SortQuery, event: SortEvent | null | undefined, allowed: string[], reload: () => void, fallback = '', fallbackOrder = 'asc'): boolean {
  const { prop, order } = event || {}
  if (order && (!prop || !allowed.includes(prop) || !['ascending', 'descending'].includes(order))) return false
  const field = order ? prop : fallback
  const direction = order ? (order === 'descending' ? 'desc' : 'asc') : field ? fallbackOrder : ''
  if (query.sort_by === field && query.sort_order === direction) return false
  query.sort_by = field
  query.sort_order = direction
  reload()
  return true
}

export function sortableColumn<T extends { prop?: string }> (column: T, allowed: string[]) {
  return column.prop !== undefined && allowed.includes(column.prop)
    ? { ...column, sortable: 'custom', sortOrders: ['ascending', 'descending'] }
    : column
}

export interface ListState<T> {
  list: T[]
  total: number
  loading: boolean
  refreshing?: boolean
  error: boolean
}

export interface ListData<T> {
  total?: number
  list?: T[] | null
}

export interface ListResponse<T> {
  code?: number
  data?: ListData<T>
}

export type LatestListLoader = (() => Promise<void>) & { reset: () => void }

// A late response may neither overwrite newer rows nor change loading state.
// Without a normalizer the loader stores the fetched rows; with one it stores
// the normalized rows. The list therefore holds either shape, and the state
// object's declared row type is the display type the caller reads back.
export function createLatestListLoader<T, R = T> (
  query: Record<string, unknown>,
  state: { list: R[] | NoInfer<T>[]; total: number; loading: boolean; refreshing?: boolean; error: boolean },
  fetchList: (params: Record<string, unknown>) => Promise<ListResponse<T>>,
  normalize?: (rows: T[]) => R[] | Promise<R[]>,
  onLoaded: (data: ListData<T>) => void = () => {},
): LatestListLoader {
  let generation = 0
  let displayedQuery: string | null = null
  const load = async (): Promise<void> => {
    const current = ++generation
    const params = { ...query }
    const queryKey = JSON.stringify(params)
    // Only the last successful result for this exact query may remain visible.
    // A changed scope, filter, page or sort must never display unrelated rows.
    state.refreshing = displayedQuery !== null && displayedQuery === queryKey
    state.loading = true
    state.error = false
    if (!state.refreshing) {
      displayedQuery = null
      state.list = []
    }
    try {
      const res = await fetchList(params)
      if (current !== generation) return
      if (res?.code !== 0 || !res.data || typeof res.data.total !== 'number') throw new Error('Invalid list response')
      const rows = res.data.list ?? []
      const offset = (Math.max(1, Number(params.page) || 1) - 1) * (Number(params.page_size) || 10)
      if (!Array.isArray(rows) || (res.data.total > offset && res.data.list == null)) throw new Error('Invalid list rows')
      const normalized = normalize ? await normalize(rows) : rows
      if (current !== generation) return
      onLoaded(res.data)
      state.list = normalized
      state.total = res.data.total
      displayedQuery = queryKey
    } catch {
      if (current !== generation) return
      // A failed load keeps the last accepted snapshot for this query and
      // marks it unknown/stale through error; it never rewrites the count as
      // a fabricated zero. Rows for a changed query were already cleared when
      // that load started, and a later retry of the same query may keep these
      // rows while it reloads.
      state.error = true
    } finally {
      if (current === generation) {
        state.loading = false
        state.refreshing = false
      }
    }
  }
  return Object.assign(load, {
    reset: () => {
      generation++
      displayedQuery = null
      Object.assign(state, { list: [], total: 0, loading: false, error: false, refreshing: false })
    },
  })
}
