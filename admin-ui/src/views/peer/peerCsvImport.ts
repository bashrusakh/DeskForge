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

export interface PeerCreateResponse {
  code?: number
}

export interface PeerImportResult {
  succeeded: PeerImportRow[]
  unconfirmed: PeerImportRow[]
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
    // Preserve existing optional group conversion and accepted ID characters.
    payload.group_id = parseInt(String(payload.group_id ?? '')) || 0
    valid.push({ record, payload })
  }
  return { empty: false, missing, total, valid, skipped }
}

export async function importPeerRows (
  rows: PeerImportRow[],
  create: (payload: Record<string, unknown>) => Promise<PeerCreateResponse | null | undefined>,
): Promise<PeerImportResult> {
  const succeeded: PeerImportRow[] = [], unconfirmed: PeerImportRow[] = []
  // Bound concurrent API writes rather than launching an entire large file.
  for (let offset = 0; offset < rows.length; offset += 8) {
    const batch = rows.slice(offset, offset + 8)
    const results = await Promise.all(batch.map(async row => {
      try { return (await create(row.payload))?.code === 0 } catch { return false }
    }))
    batch.forEach((row, i) => (results[i] ? succeeded : unconfirmed).push(row))
  }
  return { succeeded, unconfirmed }
}
