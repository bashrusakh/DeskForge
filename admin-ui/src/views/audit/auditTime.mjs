import {
  formatServerCsvRows,
  readInstantFromRow,
  readLegacyWallTime,
} from '../../utils/serverTime.mjs'

export function isAuditLegacyCreatedAt(row) {
  if (!row || typeof row !== 'object') return false
  if (readInstantFromRow(row, 'created_at', { unit: 'seconds' }) !== null) return false
  if (row.created_at_unix != null) return false
  return readLegacyWallTime(row.created_at) !== null
}

// Table rows keep raw API timestamps plus additive Unix seconds so DataTable's
// ServerDate chooses the server zone and flags offset-less legacy values.
export function formatAuditConnRow(row) {
  if (!row || typeof row !== 'object') return row
  const created = readInstantFromRow(row, 'created_at', { unit: 'seconds' })
  const normalized = { ...row }
  if (created !== null) {
    normalized.created_at_unix = Math.floor(created / 1000)
  } else if (row.created_at_unix == null) {
    delete normalized.created_at_unix
  }
  normalized.close_time = typeof row.close_time === 'number' &&
    Number.isFinite(row.close_time) && row.close_time > 0 ? row.close_time : 0
  normalized.created_at_legacy = isAuditLegacyCreatedAt(normalized)
  return normalized
}

function formatAuditCsvRows(rows, dateFields, options = {}) {
  return formatServerCsvRows(rows, dateFields, options).map(row => {
    delete row.fileInfo
    return row
  })
}

export function formatAuditConnCsvRows(rows, options = {}) {
  return formatAuditCsvRows(rows, ['created_at', 'updated_at', 'close_time'], options)
}

export function formatAuditFileCsvRows(rows, options = {}) {
  return formatAuditCsvRows(rows, ['created_at', 'updated_at'], options)
}
