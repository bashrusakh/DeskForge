// Load every reported page instead of silently limiting selectors to the
// first page. Reject detectable inconsistencies; offset pagination does not
// guarantee a snapshot if records change concurrently.
export async function loadDirectoryRows(fetchPage, pageSize = 1000) {
  if (!Number.isSafeInteger(pageSize) || pageSize <= 0) throw Error('Invalid directory page size')
  const rows = []
  const ids = new Set()
  let expected
  for (let page = 1; ; page++) {
    const response = await fetchPage({ page, page_size: pageSize, sort_by: 'name', sort_order: 'asc' })
    const data = response?.data
    if (response?.code !== 0 || !Number.isSafeInteger(data?.total) || data.total < 0 ||
        (expected !== undefined && expected !== data.total)) throw Error('Invalid directory response')
    expected = data.total
    const batch = data.list ?? []
    if (!Array.isArray(batch) || batch.length > pageSize ||
        batch.length !== Math.min(pageSize, expected - rows.length)) throw Error('Incomplete directory response')
    for (const row of batch) {
      if (!Number.isSafeInteger(row?.id) || row.id <= 0 || ids.has(row.id)) throw Error('Invalid or duplicate directory ID')
      ids.add(row.id)
      rows.push(row)
    }
    if (rows.length === expected) return rows
  }
}
