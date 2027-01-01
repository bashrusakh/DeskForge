export interface DirectoryPageParams {
  page: number
  page_size: number
  sort_by: string
  sort_order: string
}

export interface DirectoryResponse {
  code?: number
  data?: { total?: unknown; list?: unknown }
}

export interface DirectoryPageOptions {
  pageSize?: number
  sortBy?: string
  sortOrder?: string
}

// Load every reported page instead of silently limiting selectors to the
// first page. Reject detectable inconsistencies; offset pagination does not
// guarantee a snapshot if records change concurrently.
export async function loadDirectoryPages<T extends { id: number }> (
  fetchPage: (params: DirectoryPageParams) => Promise<DirectoryResponse>,
  options: DirectoryPageOptions = {},
): Promise<T[]> {
  const pageSize = options.pageSize ?? 1000
  const sortBy = options.sortBy ?? 'name'
  const sortOrder = options.sortOrder ?? 'asc'
  if (!Number.isSafeInteger(pageSize) || pageSize <= 0) throw Error('Invalid directory page size')
  const rows: T[] = []
  const ids = new Set<number>()
  let expected: number | undefined
  for (let page = 1; ; page++) {
    const response = await fetchPage({ page, page_size: pageSize, sort_by: sortBy, sort_order: sortOrder })
    const data = response?.data
    const total = data?.total
    if (response?.code !== 0 || !Number.isSafeInteger(total) || (total as number) < 0 ||
        (expected !== undefined && expected !== total)) throw Error('Invalid directory response')
    expected = total as number
    const batch = data?.list ?? []
    if (!Array.isArray(batch) || batch.length > pageSize ||
        batch.length !== Math.min(pageSize, expected - rows.length)) throw Error('Incomplete directory response')
    for (const row of batch as T[]) {
      if (!Number.isSafeInteger(row?.id) || row.id <= 0 || ids.has(row.id)) throw Error('Invalid or duplicate directory ID')
      ids.add(row.id)
      rows.push(row)
    }
    if (rows.length === expected) return rows
  }
}

export function loadDirectoryRows<T extends { id: number }> (
  fetchPage: (params: DirectoryPageParams) => Promise<DirectoryResponse>,
  pageSize = 1000,
): Promise<T[]> {
  return loadDirectoryPages<T>(fetchPage, { pageSize, sortBy: 'name', sortOrder: 'asc' })
}
