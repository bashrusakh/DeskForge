import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { formatAuditConnRow } from '../src/views/audit/auditTime.ts'

test('opening and closing use the selected zone with an explicit suffix, independent of browser timezone', () => {
  const original = process.env.TZ
  try {
    for (const zone of ['UTC', 'Europe/Berlin', 'Asia/Tokyo', 'America/New_York']) {
      process.env.TZ = zone
      const created = Date.parse('2026-01-10T09:00:00Z') / 1000
      const row = formatAuditConnRow(
        { id: 1, created_at: '2026-01-10T09:00:00Z', created_at_unix: created, close_time: created + 1800 },
        'timezone unknown',
        { locale: 'en', timeZone: 'UTC' },
      )
      assert.equal(row.created_at, '01/10/2026, 09:00:00 (UTC)')
      assert.equal(row.close_time, '01/10/2026, 09:30:00 (UTC)')
      assert.equal('created_at_unix' in row, false)
    }
  } finally {
    if (original === undefined) delete process.env.TZ
    else process.env.TZ = original
  }
})

test('selected zone and locale are applied to both instants', () => {
  const created = Date.parse('2026-01-10T09:00:00Z') / 1000
  const row = formatAuditConnRow(
    { created_at: '2026-01-10T09:00:00Z', created_at_unix: created, close_time: created + 1800 },
    'timezone unknown',
    { locale: 'ru', timeZone: 'Europe/Berlin' },
  )
  assert.equal(row.created_at, '10.01.2026, 10:00:00 (GMT+1)')
  assert.equal(row.close_time, '10.01.2026, 10:30:00 (GMT+1)')
  const zh = formatAuditConnRow(
    { created_at_unix: created, close_time: created + 1800 },
    'timezone unknown',
    { locale: 'zh-CN', timeZone: 'Asia/Tokyo' },
  )
  assert.equal(zh.created_at, '2026/01/10 18:00:00 (GMT+9)')
  assert.equal(zh.close_time, '2026/01/10 18:30:00 (GMT+9)')
})

test('legacy offset-less times stay explicitly unknown; zero instants stay empty', () => {
  const row = formatAuditConnRow({ created_at: '2026-01-10 09:00:00', close_time: 0 }, 'timezone unknown', { locale: 'en', timeZone: 'Asia/Tokyo' })
  assert.equal(row.created_at, '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal(row.close_time, '-')
  assert.equal(formatAuditConnRow({ created_at: '0001-01-01 00:00:00', close_time: 0 }, 'unknown').created_at, '-')
  // created_at_unix is authoritative, so a zero value never falls back to legacy text.
  const zero = formatAuditConnRow({ created_at: '2026-01-10 09:00:00', created_at_unix: 0, close_time: 0 }, 'unknown', { locale: 'en', timeZone: 'UTC' })
  assert.equal(zero.created_at, '-')
  assert.equal(zero.close_time, '-')
})

test('audit history date columns keep their width contract and render through reactive slots', () => {
  const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
  const conn = src('views/audit/connList.vue')
  assert.match(conn, /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330/)
  assert.match(conn, /prop: 'close_time'[^\n]*type: 'date'[^\n]*minWidth: 190/)
  assert.match(conn, /slot: 'createdAt'/)
  assert.match(conn, /slot: 'closeTime'/)
  assert.match(conn, /#createdAt="\{ row \}"/)
  assert.match(conn, /#closeTime="\{ row \}"/)
  const file = src('views/audit/fileList.vue')
  assert.match(file, /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330/)
  assert.match(file, /slot: 'createdAt'/)
  assert.match(file, /#createdAt="\{ row \}"/)
  const repo = src('views/audit/reponsitories.ts')
  assert.match(repo, /const getList = createLatestListLoader\(listQuery, listRes, params => list\(params as never\), rows => rows\)/)
  assert.match(repo, /const displayList = computed\(\(\) => listRes\.list\.map\(displayRow\)\)/)
  assert.match(repo, /timeZone: display\.timeZone\.value/)
})
