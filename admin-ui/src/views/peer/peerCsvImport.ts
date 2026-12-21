export interface PeerImportRow {
  record: number
  payload: Record<string, unknown>
}

export interface PeerImportSkip {
  record: number
  reason: string
}

export interface PeerImportSummary {
  empty: boolean
  missing: string[]
  total: number
  valid: PeerImportRow[]
  skipped: PeerImportSkip[]
}

// Mirrors the API's service.PeerImportResult rows.
export interface PeerImportResult {
  index?: number
  id?: string
  result?: string
  reason?: string
}

export interface PeerImportResponse {
  code?: number
  data?: PeerImportResult[] | null
}

export interface PeerImportOutcome {
  results: PeerImportResult[]
  requestFailed: boolean
}

const keys = ['id', 'cpu', 'hostname', 'memory', 'os', 'username', 'uuid', 'version', 'group_id']

export function preparePeerImport (rows: string[][]): PeerImportSummary {
  if (rows.length < 2) return { empty: true, missing: [], total: 0, valid: [], skipped: [] }
  const header = [...rows[0]]
  header[0] = (header[0] || '').replace(/^\uFEFF/, '')
  const missing = keys.filter(key => key !== 'group_id' && !header.includes(key))
  const valid: PeerImportRow[] = [], skipped: PeerImportSkip[] = []
  const total = rows.length - 1
  if (missing.length) return { empty: false, missing, total, valid, skipped }
  for (const [index, fields] of rows.slice(1).entries()) {
    const record = index + 2 // CSV record ordinal (not physical line for multiline fields)
    const payload: Record<string, unknown> = Object.fromEntries(keys.filter(key => header.includes(key)).map(key => [key, fields[header.indexOf(key)] ?? '']))
    if (typeof payload.id !== 'string' || !payload.id.trim()) {
      skipped.push({ record, reason: 'missing-id' })
      continue
    }
    // group_id stays accepted for legacy exports; /peer/import ignores it.
    payload.group_id = parseInt(String(payload.group_id ?? '')) || 0
    valid.push({ record, payload })
  }
  return { empty: false, missing, total, valid, skipped }
}

// importPeerRows sends one bounded /peer/import request and returns the API's
// per-row results. A request-level failure is reported as such: no row is
// treated as imported without an "updated" result.
export async function importPeerRows (
  rows: PeerImportRow[],
  importPeers: (payload: { rows: Record<string, unknown>[] }) => Promise<PeerImportResponse | null | undefined>,
): Promise<PeerImportOutcome> {
  if (!rows.length) return { results: [], requestFailed: false }
  try {
    const res = await importPeers({ rows: rows.map(row => row.payload) })
    if (res?.code !== 0 || !Array.isArray(res.data)) return { results: [], requestFailed: true }
    return { results: res.data, requestFailed: false }
  } catch {
    return { results: [], requestFailed: true }
  }
}
