export interface FileAuditInfo {
  files: Array<[string, number]>
  invalid: boolean
  missing: boolean
}

// File audit info is client-supplied JSON. A bad record must not break the
// rest of the history page, and unavailable sizes must not become zero.
export function normalizeFileAuditRow<T extends Record<string, unknown>> (row: T): T & { fileInfo: FileAuditInfo } {
  const fileInfo: FileAuditInfo = { files: [], invalid: false, missing: false }
  if (row.info == null || row.info === '') {
    fileInfo.missing = true
  } else {
    try {
      const parsed = JSON.parse(row.info as string)
      if (!Array.isArray(parsed?.files)) {
        fileInfo.invalid = true
      } else {
        for (const entry of parsed.files) {
          const rawSize = Array.isArray(entry) ? entry[1] : undefined
          const size = typeof rawSize === 'number' ? rawSize
            : typeof rawSize === 'string' && /^\d+$/.test(rawSize) ? Number(rawSize) : NaN
          if (!Array.isArray(entry) || typeof entry[0] !== 'string' || !Number.isFinite(size) || size < 0) {
            fileInfo.invalid = true
          } else {
            fileInfo.files.push([entry[0], size])
          }
        }
        if (row.is_file && (parsed.files.length !== 1 || fileInfo.files.length !== 1)) {
          fileInfo.invalid = true
          // Do not attribute a different file's size to this single-file row.
          fileInfo.files = []
        }
      }
    } catch {
      fileInfo.invalid = true
    }
  }
  return { ...row, fileInfo }
}
