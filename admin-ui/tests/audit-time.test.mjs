import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { formatAuditConnRow } from '../src/views/audit/auditTime.mjs'

test('opening and closing use the same explicit UTC zone, independent of browser timezone', () => {
  const original = process.env.TZ
  try {
    for (const zone of ['UTC','Europe/Berlin','Asia/Tokyo','America/New_York']) {
      process.env.TZ = zone
      const created = Date.parse('2026-01-10T09:00:00Z') / 1000
      const row = formatAuditConnRow({ id: 1, created_at: '2026-01-10 09:00:00', created_at_unix: created, close_time: created + 1800 }, 'timezone unknown')
      assert.equal(row.created_at, '2026-01-10 09:00:00 UTC')
      assert.equal(row.close_time, '2026-01-10 09:30:00 UTC')
      assert.equal('created_at_unix' in row, false)
    }
  } finally {
    if (original === undefined) delete process.env.TZ
    else process.env.TZ = original
  }
})

test('legacy offset-less times stay explicitly unknown rather than being guessed', () => {
  const row = formatAuditConnRow({ created_at: '2026-01-10 09:00:00', close_time: 0 }, 'timezone unknown')
  assert.equal(row.created_at, '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal(row.close_time, '-')
  assert.equal(formatAuditConnRow({ created_at: '0001-01-01 00:00:00', close_time: 0 }, 'unknown').created_at, '-')
})

test('audit history date columns reserve room for UTC and localized unknown-zone labels', () => {
  const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
  const conn = src('views/audit/connList.vue')
  assert.match(conn, /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330/)
  assert.match(conn, /prop: 'close_time'[^\n]*type: 'date'[^\n]*minWidth: 190/)
  assert.match(src('views/audit/fileList.vue'), /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330/)
})
