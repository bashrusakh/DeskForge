export const COLUMN_WIDTHS_STORAGE_KEY = 'deskforge_table_widths_v1'
export const MIN_COLUMN_WIDTH = 64
export const MAX_COLUMN_WIDTH = 1600

export type TableColumnWidths = Record<string, Record<string, number>>
export type ColumnWidthsReadResult = { widths: TableColumnWidths; failed: boolean }

const validIdentity = (value: string): boolean =>
  value.length > 0 && value.length <= 120 && /^[a-zA-Z0-9._:-]+$/.test(value)

export function isValidColumnWidthIdentity (value: unknown): value is string {
  return typeof value === 'string' && validIdentity(value)
}

export function resolveColumnWidthIdentity (column: { prop?: unknown; slot?: unknown; key?: unknown }): string {
  if (typeof column.prop === 'string' && column.prop.length) return `prop:${column.prop}`
  if (typeof column.slot === 'string' && column.slot.length) return `slot:${column.slot}`
  return typeof column.key === 'string' && column.key.length ? `key:${column.key}` : ''
}

export function uniqueColumnWidthIdentities (identities: readonly unknown[]): Set<string> {
  const counts = new Map<string, number>()
  for (const identity of identities) {
    if (isValidColumnWidthIdentity(identity)) counts.set(identity, (counts.get(identity) ?? 0) + 1)
  }
  return new Set([...counts].filter(([, count]) => count === 1).map(([identity]) => identity))
}

function parseStoredWidths (raw: string | null): TableColumnWidths | null {
  if (raw === null) return {}
  try {
    const saved: unknown = JSON.parse(raw)
    if (!saved || typeof saved !== 'object' || Array.isArray(saved)) return null
    const result: TableColumnWidths = {}
    for (const [tableId, rawColumns] of Object.entries(saved)) {
      if (!validIdentity(tableId) || !rawColumns || typeof rawColumns !== 'object' || Array.isArray(rawColumns)) continue
      const columns: Record<string, number> = {}
      for (const [columnId, value] of Object.entries(rawColumns)) {
        if (!validIdentity(columnId) || typeof value !== 'number' || !Number.isFinite(value)) continue
        columns[columnId] = clampColumnWidth(value)
      }
      if (Object.keys(columns).length) result[tableId] = columns
    }
    return result
  } catch {
    return null
  }
}

export function clampColumnWidth (value: number, minWidth = MIN_COLUMN_WIDTH): number {
  const floor = Number.isFinite(minWidth) ? Math.min(MAX_COLUMN_WIDTH, Math.max(MIN_COLUMN_WIDTH, Math.ceil(minWidth))) : MIN_COLUMN_WIDTH
  return Math.min(MAX_COLUMN_WIDTH, Math.max(floor, Math.round(value)))
}

export function readColumnWidths (read: () => string | null): ColumnWidthsReadResult {
  try {
    const raw = read()
    if (raw === null) return { widths: {}, failed: false }
    const widths = parseStoredWidths(raw)
    return widths ? { widths, failed: false } : { widths: {}, failed: true }
  } catch {
    return { widths: {}, failed: true }
  }
}

export function writeColumnWidth (
  read: () => string | null,
  write: (value: string) => void,
  tableId: string,
  columnId: string,
  width: number,
  minWidth = MIN_COLUMN_WIDTH,
): boolean {
  if (!validIdentity(tableId) || !validIdentity(columnId) || !Number.isFinite(width)) return false
  let raw: string | null
  try {
    raw = read()
  } catch {
    return false
  }
  const saved = parseStoredWidths(raw)
  if (!saved) return false
  saved[tableId] ??= {}
  saved[tableId][columnId] = clampColumnWidth(width, minWidth)
  try {
    write(JSON.stringify(saved))
    return true
  } catch {
    return false
  }
}

export function resetColumnWidth (
  read: () => string | null,
  write: (value: string | null) => void,
  tableId: string,
  columnId: string,
): boolean {
  if (!validIdentity(tableId) || !validIdentity(columnId)) return false
  let raw: string | null
  try {
    raw = read()
  } catch {
    return false
  }
  const saved = parseStoredWidths(raw)
  if (!saved) return false
  const table = saved[tableId]
  if (table) {
    delete table[columnId]
    if (!Object.keys(table).length) delete saved[tableId]
  }
  try {
    write(Object.keys(saved).length ? JSON.stringify(saved) : null)
    return true
  } catch {
    return false
  }
}
