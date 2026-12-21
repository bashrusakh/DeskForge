import test from 'node:test'
import assert from 'node:assert/strict'
import { backupFilename, isBackupArchiveResponse } from '../src/views/server/backupExport.mjs'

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

test('archive responses accept only binary archive content types', () => {
  assert.equal(isBackupArchiveResponse({ data: {}, headers: { 'content-type': 'application/zip' } }), true)
  assert.equal(isBackupArchiveResponse({ data: {}, headers: { 'content-type': 'application/octet-stream' } }), true)
  assert.equal(isBackupArchiveResponse({ data: {}, headers: {} }), true)
  assert.equal(isBackupArchiveResponse({ data: {}, headers: { 'content-type': 'application/json' } }), false)
  assert.equal(isBackupArchiveResponse({ data: {}, headers: { 'content-type': 'text/html; charset=utf-8' } }), false)
  assert.equal(isBackupArchiveResponse({ data: null, headers: { 'content-type': 'application/zip' } }), false)
})
