export function describeBulkRow(row) {
  const id = row.row_id ?? row.id
  const name = row.username || row.name || row.alias || row.hostname
  return name ? `${name}${id == null ? '' : ' (#' + id + ')'}` : '#' + (id ?? '—')
}

export async function runBulkRemove(rows, removeApi, payloadFn) {
  const results = await Promise.all(rows.map(async row => {
    try {
      const response = await removeApi(payloadFn(row))
      return response?.code === 0
    } catch {
      return false
    }
  }))
  return {
    succeeded: rows.filter((_, index) => results[index]),
    failed: rows.filter((_, index) => !results[index]),
  }
}
