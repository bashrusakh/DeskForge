import test from 'node:test'
import assert from 'node:assert/strict'
import { backupFilename, backupPasswordError, isBackupArchiveResponse } from '../src/views/server/backupExport.mjs'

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
  headers: contentType ? { 'content-type': contentType } : {},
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
  assert.equal(isBackupArchiveResponse({ data: null, headers: { 'content-type': 'application/zip' } }), false)
  assert.equal(isBackupArchiveResponse(undefined), false)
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
