import test from 'node:test'
import assert from 'node:assert/strict'
import { normalizeFileAuditRow } from '../src/views/audit/fileAuditInfo.mjs'

test('bad rows do not prevent valid records in the same list from loading', () => {
  const rows = [
    { id: 1, info: '{', is_file: false },
    { id: 2, info: '{"files":[["a",1024]]}', is_file: true },
    { id: 3, info: '', is_file: true },
    { id: 4, info: '{"files":[]}', is_file: false },
  ].map(normalizeFileAuditRow)
  assert.deepEqual(rows.map(row => row.id), [1, 2, 3, 4])
  assert.equal(rows[0].fileInfo.invalid, true)
  assert.deepEqual(rows[1].fileInfo.files, [['a', 1024]])
  assert.equal(rows[1].fileInfo.invalid, false)
  assert.equal(rows[2].fileInfo.missing, true)
  assert.equal(rows[3].fileInfo.invalid, false)
  assert.equal(rows[0].info, '{')
})

test('unexpected JSON shapes and missing single-file details are invalid', () => {
  for (const info of ['null', '{}', '{"files":{}}', '{"files":[]}', '{"files":[["a",null]]}', '{"files":[["a",1],["b",2]]}']) {
    const { fileInfo } = normalizeFileAuditRow({ info, is_file: true })
    assert.equal(fileInfo.invalid, true)
    assert.deepEqual(fileInfo.files, [])
  }
})

test('valid directory entries remain visible but malformed entries are flagged', () => {
  const { fileInfo } = normalizeFileAuditRow({ info: '{"files":[["a","123"],null,["b",-1],["empty",0]]}' })
  assert.equal(fileInfo.invalid, true)
  assert.deepEqual(fileInfo.files, [['a', 123], ['empty', 0]])
})
