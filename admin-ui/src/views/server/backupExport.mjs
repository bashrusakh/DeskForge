// Pure helpers for the administrator backup export page.

const ARCHIVE_TYPES = ['application/zip', 'application/x-zip-compressed', 'application/octet-stream']

// The server sends an ASCII-safe attachment name. A proxy or an older server
// may omit or rewrite the header, so accept RFC 5987 and plain forms, keep only
// the basename, and fall back to the same timestamped convention the server
// uses.
export function backupFilename (disposition, encrypted, now = new Date()) {
  const header = typeof disposition === 'string' ? disposition : ''
  const utf8 = header.match(/filename\*\s*=\s*UTF-8''([^;]+)/i)
  const plain = header.match(/filename\s*=\s*"?([^";]+)"?/i)
  let name = ''
  if (utf8) {
    try {
      name = decodeURIComponent(utf8[1].trim())
    } catch (_) {
      name = ''
    }
  }
  if (!name && plain) name = plain[1].trim()
  name = name.split(/[\\/]/).pop() || ''
  if (name) return name
  const stamp = now.toISOString().replace(/[-:]/g, '').replace(/\.\d{3}Z$/, 'Z')
  return `deskforge-backup-${stamp}.zip${encrypted ? '.age' : ''}`
}

// A successful archive response is binary. A JSON or HTML body means the
// download did not produce an archive and must never be saved as one.
export function isBackupArchiveResponse (response) {
  const data = response?.data
  if (!data || typeof data !== 'object') return false
  const contentType = String(response?.headers?.['content-type'] || '')
    .split(';', 1)[0].trim().toLowerCase()
  return !contentType || ARCHIVE_TYPES.includes(contentType)
}
