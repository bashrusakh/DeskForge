import test from 'node:test'
import assert from 'node:assert/strict'
import { backupArchiveError, backupFilename, backupPasswordError, isBackupArchiveResponse } from '../src/views/server/backupExport.ts'

test('backup filename prefers Content-Disposition and falls back to the server convention', () => {
  assert.equal(
    backupFilename('attachment; filename="deskforge-backup-20260102T030405Z.zip.age"'),
    'deskforge-backup-20260102T030405Z.zip.age',
  )
  assert.equal(
    backupFilename("attachment; filename*=UTF-8''deskforge-backup-%D0%B0.zip"),
    'deskforge-backup-а.zip',
  )
  // A path in the header is reduced to its basename.
  assert.equal(backupFilename('attachment; filename="../../etc/passwd"'), 'passwd')

  const now = new Date('2026-01-02T03:04:05.678Z')
  assert.equal(backupFilename('', false, now), 'deskforge-backup-20260102T030405Z.zip')
  assert.equal(backupFilename(undefined, true, now), 'deskforge-backup-20260102T030405Z.zip.age')
  assert.equal(backupFilename('attachment; filename=""', false, now), 'deskforge-backup-20260102T030405Z.zip')
})

const archiveResponse = (contentType, bytes = [1, 2, 3]) => ({
  data: new Blob([new Uint8Array(bytes)]),
  headers: new Headers(contentType ? { 'content-type': contentType } : {}),
})

test('archive responses require a non-empty binary body and an archive content type', () => {
  assert.equal(isBackupArchiveResponse(archiveResponse('application/zip')), true)
  assert.equal(isBackupArchiveResponse(archiveResponse('application/octet-stream')), true)
  assert.equal(isBackupArchiveResponse(archiveResponse('application/x-zip-compressed')), true)
  assert.equal(isBackupArchiveResponse(archiveResponse('application/zip; charset=binary')), true)
  // A JSON or HTML error page is never a backup, even when the request succeeded.
  assert.equal(isBackupArchiveResponse(archiveResponse('application/json')), false)
  assert.equal(isBackupArchiveResponse(archiveResponse('text/html; charset=utf-8')), false)
  // A zero-byte body means the stream failed, not that a backup was saved.
  assert.equal(isBackupArchiveResponse(archiveResponse('application/zip', [])), false)
  // A missing content type is not proof of an archive.
  assert.equal(isBackupArchiveResponse(archiveResponse('')), false)
  assert.equal(isBackupArchiveResponse({ data: null, headers: new Headers({ 'content-type': 'application/zip' }) }), false)
  assert.equal(isBackupArchiveResponse(undefined), false)
})

const textEncoder = new TextEncoder()

const concatBytes = parts => {
  const out = new Uint8Array(parts.reduce((sum, part) => sum + part.length, 0))
  let offset = 0
  for (const part of parts) {
    out.set(part, offset)
    offset += part.length
  }
  return out
}

const setU64 = (view, offset, value) => {
  view.setUint32(offset, value % 0x100000000, true)
  view.setUint32(offset + 4, Math.floor(value / 0x100000000), true)
}

// Minimal stored ZIP: enough structure for the completeness checks (EOCD,
// central directory and entries), with optional ZIP64 records.
function buildZip (names = ['manifest.json'], { zip64 = false } = {}) {
  const localParts = []
  const centralParts = []
  let localOffset = 0
  for (const name of names) {
    const nameBytes = textEncoder.encode(name)
    const data = textEncoder.encode(`content of ${name}`)
    const local = new Uint8Array(30 + nameBytes.length + data.length)
    const localView = new DataView(local.buffer)
    localView.setUint32(0, 0x04034b50, true)
    localView.setUint16(4, 20, true)
    localView.setUint32(18, data.length, true)
    localView.setUint32(22, data.length, true)
    localView.setUint16(26, nameBytes.length, true)
    local.set(nameBytes, 30)
    local.set(data, 30 + nameBytes.length)
    localParts.push(local)

    const entry = new Uint8Array(46 + nameBytes.length)
    const entryView = new DataView(entry.buffer)
    entryView.setUint32(0, 0x02014b50, true)
    entryView.setUint16(4, 20, true)
    entryView.setUint16(6, 20, true)
    entryView.setUint32(20, data.length, true)
    entryView.setUint32(24, data.length, true)
    entryView.setUint16(28, nameBytes.length, true)
    entryView.setUint32(42, localOffset, true)
    entry.set(nameBytes, 46)
    centralParts.push(entry)
    localOffset += local.length
  }
  const centralSize = centralParts.reduce((sum, part) => sum + part.length, 0)
  const parts = [...localParts, ...centralParts]
  const eocd = new Uint8Array(22)
  const eocdView = new DataView(eocd.buffer)
  eocdView.setUint32(0, 0x06054b50, true)
  eocdView.setUint16(8, names.length, true)
  eocdView.setUint16(10, names.length, true)
  eocdView.setUint32(12, centralSize, true)
  eocdView.setUint32(16, localOffset, true)
  if (zip64) {
    const record = new Uint8Array(56)
    const recordView = new DataView(record.buffer)
    recordView.setUint32(0, 0x06064b50, true)
    setU64(recordView, 4, 44)
    recordView.setUint16(12, 45, true)
    recordView.setUint16(14, 45, true)
    setU64(recordView, 24, names.length)
    setU64(recordView, 32, names.length)
    setU64(recordView, 40, centralSize)
    setU64(recordView, 48, localOffset)
    const locator = new Uint8Array(20)
    const locatorView = new DataView(locator.buffer)
    locatorView.setUint32(0, 0x07064b50, true)
    setU64(locatorView, 8, localOffset + centralSize)
    eocdView.setUint16(8, 0xffff, true)
    eocdView.setUint16(10, 0xffff, true)
    eocdView.setUint32(12, 0xffffffff, true)
    eocdView.setUint32(16, 0xffffffff, true)
    parts.push(record, locator)
  }
  parts.push(eocd)
  return concatBytes(parts)
}

test('plain backups must be a complete ZIP that lists its manifest', async () => {
  const valid = buildZip(['manifest.json', 'uploads/file.txt'])
  assert.equal(await backupArchiveError(archiveResponse('application/zip', valid), false), '')
  // A stream cut short has no usable EOCD.
  assert.equal(await backupArchiveError(archiveResponse('application/zip', valid.slice(0, valid.length - 10)), false), 'INCOMPLETE_ARCHIVE')
  // A central directory that does not line up with the EOCD is corrupt.
  const badOffset = buildZip(['manifest.json'])
  new DataView(badOffset.buffer).setUint32(badOffset.length - 22 + 16, 0, true)
  assert.equal(await backupArchiveError(archiveResponse('application/zip', badOffset), false), 'INCOMPLETE_ARCHIVE')
  // The server writes the manifest last.
  assert.equal(await backupArchiveError(archiveResponse('application/zip', buildZip(['other.txt'])), false), 'MISSING_MANIFEST')
})

test('ZIP64 archives from large backups are accepted', async () => {
  assert.equal(
    await backupArchiveError(archiveResponse('application/zip', buildZip(['manifest.json'], { zip64: true })), false),
    '',
  )
})

test('encrypted backups are checked for the age header only', async () => {
  const age = new Blob([textEncoder.encode('age-encryption.org/v1\n-> scrypt ...\n--- mac\npayload')])
  assert.equal(await backupArchiveError({ data: age, headers: new Headers({ 'content-type': 'application/octet-stream' }) }, true), '')
  assert.equal(await backupArchiveError(archiveResponse('application/octet-stream', textEncoder.encode('not age')), true), 'INCOMPLETE_ARCHIVE')
  // Opaque: a plain ZIP is not accepted as an encrypted archive.
  assert.equal(await backupArchiveError(archiveResponse('application/octet-stream', buildZip(['manifest.json'])), true), 'INCOMPLETE_ARCHIVE')
})

test('empty and JSON bodies never verify as backups', async () => {
  assert.equal(await backupArchiveError(archiveResponse('application/zip', []), false), 'NOT_ARCHIVE')
  assert.equal(await backupArchiveError(archiveResponse('application/json', textEncoder.encode('{"code":500}')), false), 'NOT_ARCHIVE')
  assert.equal(await backupArchiveError(undefined, false), 'NOT_ARCHIVE')
})

test('backup password mirrors the server bounds: 12 code points and 1024 UTF-8 bytes', () => {
  assert.equal(backupPasswordError(''), 'required')
  assert.equal(backupPasswordError(undefined), 'required')
  assert.equal(backupPasswordError('a'.repeat(11)), 'tooShort')
  assert.equal(backupPasswordError('a'.repeat(12)), '')
  // Astral characters are one code point each but four UTF-8 bytes.
  assert.equal(backupPasswordError('😀'.repeat(11)), 'tooShort')
  assert.equal(backupPasswordError('😀'.repeat(12)), '')
  // The upper bound counts UTF-8 bytes, not characters.
  assert.equal(backupPasswordError('a'.repeat(1024)), '')
  assert.equal(backupPasswordError('a'.repeat(1025)), 'tooLong')
  assert.equal(backupPasswordError('€'.repeat(341) + 'a'), '')
  assert.equal(backupPasswordError('€'.repeat(342)), 'tooLong')
  // An unpaired surrogate is not valid UTF-8.
  assert.equal(backupPasswordError('a'.repeat(11) + '\uD800'), 'invalid')
})
