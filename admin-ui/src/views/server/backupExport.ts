// Pure helpers for the administrator backup export page.

const ARCHIVE_TYPES = ['application/zip', 'application/x-zip-compressed', 'application/octet-stream']

// The downloaded response as the page sees it: the archive body plus the
// headers the filename and encryption checks read.
export type BackupArchiveResponse = {
  data?: Blob | null
  headers?: Headers
}

// The server sends an ASCII-safe attachment name. A proxy or an older server
// may omit or rewrite the header, so accept RFC 5987 and plain forms, keep only
// the basename, and fall back to the same timestamped convention the server
// uses.
export function backupFilename (disposition: string | null | undefined, encrypted?: boolean, now = new Date()): string {
  const header = typeof disposition === 'string' ? disposition : ''
  const utf8 = header.match(/filename\*\s*=\s*UTF-8''([^;]+)/i)
  const plain = header.match(/filename\s*=\s*"?([^";]+)"?/i)
  let name = ''
  if (utf8) {
    try {
      name = decodeURIComponent(utf8[1].trim())
    } catch {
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
export function isBackupArchiveResponse (response: BackupArchiveResponse | undefined): boolean {
  const data = response?.data
  if (!data || typeof data !== 'object' || !(data.size > 0)) return false
  const contentType = String(response?.headers?.get('content-type') || '')
    .split(';', 1)[0].trim().toLowerCase()
  return ARCHIVE_TYPES.includes(contentType)
}

const AGE_MAGIC = 'age-encryption.org/v1\n'

const ZIP_EOCD_SIGNATURE = 0x06054b50
const ZIP_CENTRAL_SIGNATURE = 0x02014b50
const ZIP64_EOCD_SIGNATURE = 0x06064b50
const ZIP64_LOCATOR_SIGNATURE = 0x07064b50
const ZIP_EOCD_SIZE = 22
const ZIP_CENTRAL_HEADER_SIZE = 46
const ZIP_MAX_COMMENT = 0xffff
const ZIP64_LOCATOR_SIZE = 20
const ZIP64_EOCD_SIZE = 56
// One central entry is at most 46 + three 16-bit fields, so a window this large
// always holds a whole entry.
const ZIP_CENTRAL_WINDOW = 256 * 1024

const textDecoder = new TextDecoder()

const readU16 = (view: DataView, offset: number): number => view.getUint16(offset, true)
const readU32 = (view: DataView, offset: number): number => view.getUint32(offset, true)
// A 64-bit ZIP field is a byte count: the split keeps it exact up to 2^53.
const readU64 = (view: DataView, offset: number): number =>
  readU32(view, offset) + readU32(view, offset + 4) * 0x100000000

const readBlobView = async (blob: Blob, start: number, end: number): Promise<DataView> =>
  new DataView(await blob.slice(start, end).arrayBuffer())

async function hasAgeHeader (blob: Blob): Promise<boolean> {
  if (blob.size < AGE_MAGIC.length) return false
  const head = await blob.slice(0, AGE_MAGIC.length).arrayBuffer()
  return textDecoder.decode(head) === AGE_MAGIC
}

type ZipEnd = { index: number; offset: number; view: DataView }
type ZipRange = { offset: number; size: number }
type Zip64End = { offset: number; entries: number; size: number; centralOffset: number }

// The EOCD is the last record (optionally followed by a comment), so search the
// tail backwards and require the comment length to end exactly at the blob end.
async function findEndOfCentralDirectory (blob: Blob): Promise<ZipEnd | null> {
  const tailStart = Math.max(0, blob.size - (ZIP_EOCD_SIZE + ZIP_MAX_COMMENT))
  const tail = await readBlobView(blob, tailStart, blob.size)
  for (let index = tail.byteLength - ZIP_EOCD_SIZE; index >= 0; index--) {
    if (readU32(tail, index) !== ZIP_EOCD_SIGNATURE) continue
    if (tailStart + index + ZIP_EOCD_SIZE + readU16(tail, index + 20) !== blob.size) continue
    return { index, offset: tailStart + index, view: tail }
  }
  return null
}

// The ZIP64 record sits between the central directory and the 20-byte locator.
async function readZip64End (blob: Blob, eocdOffset: number): Promise<Zip64End | null> {
  if (eocdOffset < ZIP64_LOCATOR_SIZE) return null
  const locator = await readBlobView(blob, eocdOffset - ZIP64_LOCATOR_SIZE, eocdOffset)
  if (readU32(locator, 0) !== ZIP64_LOCATOR_SIGNATURE) return null
  const recordOffset = readU64(locator, 8)
  if (!Number.isSafeInteger(recordOffset) || recordOffset + ZIP64_EOCD_SIZE > eocdOffset - ZIP64_LOCATOR_SIZE) return null
  const record = await readBlobView(blob, recordOffset, recordOffset + ZIP64_EOCD_SIZE)
  if (readU32(record, 0) !== ZIP64_EOCD_SIGNATURE) return null
  if (recordOffset + 12 + readU64(record, 4) !== eocdOffset - ZIP64_LOCATOR_SIZE) return null
  return {
    offset: recordOffset,
    entries: readU64(record, 32),
    size: readU64(record, 40),
    centralOffset: readU64(record, 48),
  }
}

// The central directory must end where the ZIP64 record or the EOCD begins.
async function centralDirectoryRange (blob: Blob, eocd: ZipEnd): Promise<ZipRange | null> {
  const { index, offset: eocdOffset, view } = eocd
  let entries = readU16(view, index + 10)
  let size = readU32(view, index + 12)
  let offset = readU32(view, index + 16)
  let end = eocdOffset
  const zip64 = await readZip64End(blob, eocdOffset)
  if (zip64) {
    entries = zip64.entries
    size = zip64.size
    offset = zip64.centralOffset
    end = zip64.offset
  } else if (size === 0xffffffff || offset === 0xffffffff) {
    return null
  }
  if (!Number.isSafeInteger(entries) || entries < 1) return null
  if (!Number.isSafeInteger(size) || !Number.isSafeInteger(offset)) return null
  if (offset + size !== end) return null
  return { offset, size }
}

// Walk the central directory in bounded windows so a corrupt EOCD cannot make
// the page allocate the whole archive again. The server writes manifest.json
// last, so its presence is the completeness marker.
async function centralDirectoryError (blob: Blob, range: ZipRange): Promise<string> {
  let manifest = false
  let offset = 0
  while (offset < range.size) {
    const windowEnd = Math.min(offset + ZIP_CENTRAL_WINDOW, range.size)
    const window = await readBlobView(blob, range.offset + offset, range.offset + windowEnd)
    let local = 0
    while (local + ZIP_CENTRAL_HEADER_SIZE <= window.byteLength) {
      if (readU32(window, local) !== ZIP_CENTRAL_SIGNATURE) return 'INCOMPLETE_ARCHIVE'
      const nameLength = readU16(window, local + 28)
      const extraLength = readU16(window, local + 30)
      const commentLength = readU16(window, local + 32)
      const next = local + ZIP_CENTRAL_HEADER_SIZE + nameLength + extraLength + commentLength
      if (next > window.byteLength) {
        // The entry crosses this window; refetch from its start unless the
        // central directory itself ended.
        if (windowEnd < range.size) break
        return 'INCOMPLETE_ARCHIVE'
      }
      const name = textDecoder.decode(
        new Uint8Array(window.buffer, window.byteOffset + local + ZIP_CENTRAL_HEADER_SIZE, nameLength),
      )
      if (name === 'manifest.json') manifest = true
      local = next
    }
    if (local === 0) return 'INCOMPLETE_ARCHIVE'
    offset += local
  }
  return manifest ? '' : 'MISSING_MANIFEST'
}

async function verifyZip (blob: Blob): Promise<string> {
  const eocd = await findEndOfCentralDirectory(blob)
  if (!eocd) return 'INCOMPLETE_ARCHIVE'
  const range = await centralDirectoryRange(blob, eocd)
  if (!range) return 'INCOMPLETE_ARCHIVE'
  return centralDirectoryError(blob, range)
}

// Check the downloaded body before it is saved. The server can fail after the
// headers, so a 200 with a truncated stream can still reach the browser. A plain
// ZIP is checked for a complete central directory and the manifest written
// last; an age archive is opaque, so only its header magic is checked and the
// success text must not claim content verification.
export async function backupArchiveError (response: BackupArchiveResponse | undefined, encrypted: boolean): Promise<string> {
  if (!isBackupArchiveResponse(response)) return 'NOT_ARCHIVE'
  const blob = response?.data
  if (!blob || typeof blob.slice !== 'function') return 'NOT_ARCHIVE'
  if (encrypted) return await hasAgeHeader(blob) ? '' : 'INCOMPLETE_ARCHIVE'
  return verifyZip(blob)
}

const passwordEncoder = new TextEncoder()

// The server validates the password as UTF-8 text: at least 12 Unicode code
// points and at most 1024 UTF-8 bytes. Count code points, not UTF-16 units, so
// an astral character is one character; count bytes for the upper bound.
export function backupPasswordError (password: unknown): string {
  const value = typeof password === 'string' ? password : ''
  if (!value) return 'required'
  if (!isWellFormed(value)) return 'invalid'
  if (Array.from(value).length < 12) return 'tooShort'
  if (passwordEncoder.encode(value).length > 1024) return 'tooLong'
  return ''
}

// An unpaired surrogate is not valid UTF-8. TextEncoder would silently replace
// it, so reject it instead of validating a different password.
function isWellFormed (value: string): boolean {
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
