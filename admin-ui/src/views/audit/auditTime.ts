export function formatAuditInstant (seconds: unknown): string | null {
  if (typeof seconds !== 'number' || !Number.isFinite(seconds)) return null
  const date = new Date(seconds * 1000)
  if (Number.isNaN(date.getTime())) return null
  return date.toISOString().replace('T', ' ').replace(/\.\d{3}Z$/, ' UTC')
}

export interface AuditConnRow {
  created_at?: unknown
  created_at_unix?: unknown
  close_time?: number
  [key: string]: unknown
}

// Use the same explicit zone for both instants in the table and CSV. Never
// assign a guessed browser/server timezone to a legacy offset-less timestamp.
export function formatAuditConnRow (row: AuditConnRow, unknownTimezone: string): Record<string, unknown> {
  const { created_at_unix, ...rest } = row
  const created = formatAuditInstant(created_at_unix)
  const legacy = typeof row.created_at === 'string' && row.created_at && !row.created_at.startsWith('0001-')
    ? row.created_at + ' (' + unknownTimezone + ')' : '-'
  return {
    ...rest,
    created_at: created ?? legacy,
    close_time: (row.close_time ?? 0) > 0 ? (formatAuditInstant(row.close_time) ?? '-') : '-',
  }
}
