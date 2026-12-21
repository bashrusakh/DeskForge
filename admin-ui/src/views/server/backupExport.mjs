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

// A successful archive response is a non-empty binary body with an archive
// content type. A JSON, HTML or empty body means the download did not produce
// an archive and must never be saved as one.
export function isBackupArchiveResponse (response) {
  const data = response?.data
  if (!data || typeof data !== 'object' || !(data.size > 0)) return false
  const contentType = String(response?.headers?.['content-type'] || '')
    .split(';', 1)[0].trim().toLowerCase()
  return ARCHIVE_TYPES.includes(contentType)
}

const passwordEncoder = new TextEncoder()

// The server validates the password as UTF-8 text: at least 12 Unicode code
// points and at most 1024 UTF-8 bytes. Count code points, not UTF-16 units, so
// an astral character is one character; count bytes for the upper bound.
export function backupPasswordError (password) {
  const value = typeof password === 'string' ? password : ''
  if (!value) return 'required'
  if (!isWellFormed(value)) return 'invalid'
  if (Array.from(value).length < 12) return 'tooShort'
  if (passwordEncoder.encode(value).length > 1024) return 'tooLong'
  return ''
}

// An unpaired surrogate is not valid UTF-8. TextEncoder would silently replace
// it, so reject it instead of validating a different password.
function isWellFormed (value) {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i)
    if (code >= 0xd800 && code <= 0xdbff) {
      const next = value.charCodeAt(i + 1)
      if (!(next >= 0xdc00 && next <= 0xdfff)) return false
      i++
    } else if (code >= 0xdc00 && code <= 0xdfff) {
      return false
    }
  }
  return true
}
