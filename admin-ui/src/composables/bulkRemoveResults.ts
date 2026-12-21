export type BulkRow = Record<string, unknown>

export interface BulkRemoveResult<T> {
  succeeded: T[]
  failed: T[]
}

export interface BulkResponse {
  code?: number
}

export function describeBulkRow (row: BulkRow): string {
  const id = (row.row_id ?? row.id) as number | string | null | undefined
  const name = (row.username || row.name || row.alias || row.hostname) as string | undefined
  return name ? `${name}${id == null ? '' : ' (#' + id + ')'}` : '#' + (id ?? '—')
}

export async function runBulkRemove<T> (
  rows: T[],
  removeApi: (payload: unknown) => Promise<BulkResponse | null | undefined>,
  payloadFn: (row: T) => unknown,
): Promise<BulkRemoveResult<T>> {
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
