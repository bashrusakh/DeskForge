import { ElMessage } from 'element-plus'
import { T } from '@/utils/i18n'
import { jsonToCsv, downBlob } from './file'

// Empty directories may omit list entirely; do not confuse that with a
// malformed response or a positive total whose rows failed to load.
/**
 * @param {unknown} response
 * @returns {Array<Record<string, unknown>> | null}
 */
export function csvResponseRows(response) {
  if (response?.code !== 0) return null
  const data = response.data
  if (data?.total === 0 && data.list == null) return []
  if (!Array.isArray(data?.list) || (!data.list.length && data.total > 0)) {
    ElMessage.error(T('ExportPageFailed'))
    return null
  }
  return data.list
}

export function downloadCsvRows(rows, filename, total) {
  if (!rows.length) {
    ElMessage.info(T('TableNoRecords'))
    return false
  }
  downBlob(jsonToCsv(rows), filename)
  if (typeof total === 'number' && total > rows.length) {
    ElMessage.warning(T('ExportTruncated', { param: rows.length }))
  }
  return true
}
