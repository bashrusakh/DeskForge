import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import {
  formatAuditConnCsvRows,
  formatAuditConnRow,
  formatAuditFileCsvRows,
  isAuditLegacyCreatedAt,
} from '../src/views/audit/auditTime.mjs'
import { dateCellProps } from '../src/components/ui/dataTableColumns.mjs'
import {
  formatServerFull,
  formatServerLegacy,
  formatServerShort,
} from '../src/utils/serverTime.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const zone = 'Europe/Moscow'
const csvOptions = {
  zone,
  ready: true,
  unavailableLabel: 'Server time is unavailable',
  unknownLabel: 'timezone unknown',
}

test('connection rows keep additive Unix instants and seconds so ServerDate formats in the server zone', () => {
  const original = {
    id: 1,
    created_at: '2026-01-10 09:00:00',
    created_at_unix: 1768035600,
    updated_at: '2026-01-10 09:00:01',
    updated_at_unix: 1768035601,
    close_time: 1768037400,
  }
  const snapshot = structuredClone(original)
  const previous = process.env.TZ
  try {
    for (const browserZone of ['UTC', 'Europe/Berlin', 'Asia/Tokyo', 'America/New_York']) {
      process.env.TZ = browserZone
      const row = formatAuditConnRow(original)
      assert.deepEqual(original, snapshot)
      assert.deepEqual(
        [row.created_at, row.created_at_unix, row.updated_at_unix, row.close_time, row.created_at_legacy],
        ['2026-01-10 09:00:00', 1768035600, 1768035601, 1768037400, false],
      )
      assert.doesNotMatch(JSON.stringify(row), /UTC/)
      const created = dateCellProps(row, { prop: 'created_at', type: 'date' })
      assert.deepEqual(created, { value: 1768035600000, unit: 'milliseconds', legacy: false })
      assert.equal(formatServerShort(created.value, zone, { unit: created.unit }), '2026-01-10 12:00')
      assert.equal(formatServerFull(created.value, zone, { unit: created.unit }), '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
      const closed = dateCellProps(row, { prop: 'close_time', type: 'date' })
      assert.equal(formatServerFull(closed.value, zone, { unit: closed.unit }), '2026-01-10 12:30:00 (Europe/Moscow, UTC+03:00)')
    }
  } finally {
    if (previous === undefined) delete process.env.TZ
    else process.env.TZ = previous
  }
})

test('zoned ISO provides Unix seconds while legacy offset-less times stay raw and unknown', () => {
  const zoned = formatAuditConnRow({ created_at: '2026-01-10T09:00:00Z', close_time: 0 })
  assert.equal(zoned.created_at_unix, 1768035600)
  assert.equal(zoned.created_at_legacy, false)
  assert.deepEqual(dateCellProps(zoned, { prop: 'close_time', type: 'date' }), {
    value: null, unit: 'seconds', legacy: false,
  })

  const row = formatAuditConnRow({ created_at: '2026-01-10 09:00:00', close_time: 0 })
  assert.equal(row.created_at, '2026-01-10 09:00:00')
  assert.equal('created_at_unix' in row, false)
  assert.equal(row.created_at_legacy, true)
  assert.equal(isAuditLegacyCreatedAt(row), true)
  assert.equal(row.close_time, 0)
  assert.equal(formatServerLegacy(row.created_at, 'timezone unknown'), '2026-01-10 09:00:00 (timezone unknown)')
  assert.deepEqual(dateCellProps(row, { prop: 'created_at', type: 'date' }), {
    value: '2026-01-10 09:00:00', unit: 'seconds', legacy: true,
  })

  const zero = formatAuditConnRow({ created_at: '0001-01-01 00:00:00', close_time: 0 })
  assert.equal(zero.created_at_legacy, false)
  assert.equal(isAuditLegacyCreatedAt(zero), false)
})

test('connection CSV rows are copied, format dates in the server zone and strip service fields', () => {
  const original = formatAuditConnRow({
    id: 1,
    peer_id: '123',
    created_at: '2026-01-10 09:00:00',
    created_at_unix: 1768035600,
    updated_at: '2026-01-10 09:00:01',
    updated_at_unix: 1768035601,
    close_time: 1768037400,
  })
  const snapshot = structuredClone(original)
  const rows = formatAuditConnCsvRows([original], csvOptions)
  assert.deepEqual(original, snapshot)
  assert.equal(rows.length, 1)
  assert.equal(rows[0].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].updated_at, '2026-01-10 12:00:01 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].close_time, '2026-01-10 12:30:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].peer_id, '123')
  assert.equal('created_at_unix' in rows[0], false)
  assert.equal('updated_at_unix' in rows[0], false)
  assert.equal('created_at_legacy' in rows[0], false)

  const legacy = formatAuditConnCsvRows([
    { id: 2, created_at: '2026-01-10 09:00:00', close_time: 0 },
    { id: 3, created_at: '0001-01-01 00:00:00', close_time: null },
  ], csvOptions)
  assert.equal(legacy[0].created_at, '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal(legacy[0].close_time, '—')
  assert.equal(legacy[0].updated_at, undefined)
  assert.equal(legacy[1].created_at, '—')
  assert.equal(legacy[1].close_time, '—')

  const unavailable = formatAuditConnCsvRows([
    { id: 4, created_at: '2026-01-10T09:00:00Z', created_at_unix: 1768035600, close_time: 1768037400 },
  ], { zone: null, ready: false, unavailableLabel: 'Server time is unavailable', unknownLabel: 'timezone unknown' })
  assert.equal(unavailable[0].created_at, '1768035600 (Server time is unavailable)')
  assert.equal(unavailable[0].close_time, '1768037400 (Server time is unavailable)')
  assert.doesNotMatch(JSON.stringify(unavailable), /UTC/)
})

test('file CSV rows copy API fields, format created_at from created_at_unix and label legacy or empty', () => {
  const original = {
    id: 1,
    info: '{"files":[["a.txt",12]]}',
    fileInfo: { files: [['a.txt', 12]] },
    created_at: '2026-01-10 09:00:00',
    created_at_unix: 1768035600,
    updated_at: '2026-01-10 09:00:01',
    updated_at_unix: 1768035601,
  }
  const snapshot = structuredClone(original)
  const rows = formatAuditFileCsvRows([original], csvOptions)
  assert.deepEqual(original, snapshot)
  assert.equal(rows[0].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].updated_at, '2026-01-10 12:00:01 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].info, original.info)
  assert.equal('fileInfo' in rows[0], false)
  assert.equal('created_at_unix' in rows[0], false)
  assert.equal('updated_at_unix' in rows[0], false)

  const edges = formatAuditFileCsvRows([
    { id: 2, created_at: '2026-01-10 09:00:00' },
    { id: 3, created_at: '' },
    { id: 4, created_at_unix: 1768035600 },
  ], csvOptions)
  assert.equal(edges[0].created_at, '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal(edges[1].created_at, '—')
  assert.deepEqual(Object.keys(edges[2]), ['id', 'created_at'])
  assert.equal(edges[2].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
})

test('audit time helpers use shared server-time formatters without UTC or local date strings', () => {
  const time = src('views/audit/auditTime.mjs')
  assert.match(time, /import \{[\s\S]*?formatServerCsvRows[\s\S]*?readInstantFromRow[\s\S]*?readLegacyWallTime[\s\S]*?\} from '\.\.\/\.\.\/utils\/serverTime\.mjs'/)
  assert.match(time, /formatServerCsvRows\(rows, dateFields, options\)/)
  assert.match(time, /formatAuditCsvRows\(rows, \['created_at', 'updated_at', 'close_time'\], options\)/)
  assert.match(time, /formatAuditCsvRows\(rows, \['created_at', 'updated_at'\], options\)/)
  assert.doesNotMatch(time, /LEGACY_WALL_TIME|legacyWallClock|rawCsvInstant|formatCsvDate|csvContext|isBlankDate/)
  assert.doesNotMatch(time, /toLocaleString|toISOString|formatTime\b|formatAuditInstant|new Date\(/)
  assert.doesNotMatch(time, /\bUTC\b/)
  for (const file of ['views/audit/connList.vue', 'views/audit/fileList.vue', 'views/audit/reponsitories.js']) {
    const text = src(file)
    assert.doesNotMatch(text, /toLocaleString|toISOString|formatTime\b|formatAuditInstant/, file)
    assert.doesNotMatch(text, /\bUTC\b/, file)
  }
})
