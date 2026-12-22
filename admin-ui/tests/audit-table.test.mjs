import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { normalizeFileAuditRow } from '../src/views/audit/fileAuditInfo.mjs'
import { dateCellProps } from '../src/components/ui/dataTableColumns.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const between = (text, startMarker, endMarker) => {
  const start = text.indexOf(startMarker)
  assert.ok(start >= 0, startMarker)
  const end = text.indexOf(endMarker, start + startMarker.length)
  assert.ok(end > start, endMarker)
  return text.slice(start, end)
}
const matches = (text, patterns) => {
  for (const pattern of patterns) assert.match(text, pattern)
}

test('connection history uses ServerDate columns and compact CellText tags without native titles', () => {
  const conn = src('views/audit/connList.vue')
  matches(conn, [
    /import DataTable from '@\/components\/ui\/DataTable\.vue'\nimport CellText from '@\/components\/ui\/CellText\.vue'/,
    /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330[^\n]*\n[^\n]*prop: 'close_time'[^\n]*type: 'date'[^\n]*minWidth: 190/,
    /prop: 'id'[^\n]*\n[^\n]*prop: 'peer_id'[\s\S]*?prop: 'uuid'/,
    /historyRangeField\(T\)/,
    /key: 'peer_id'[\s\S]*?key: 'from_peer'/,
    /const sortFields = \["created_at","close_time"\]/,
    /<actions-toolbar[\s\S]*?selectable[\s\S]*?row-key="id"[\s\S]*?<el-pagination/,
  ])
  assert.doesNotMatch(conn, /prop: '(?:created_at|close_time)'[^\n]*slot:/)
  const type = between(conn, '<template #type=', '</data-table>')
  assert.match(type, /<el-tag v-if="row\.type === 1" type="warning"><cell-text :text="T\('File'\)" \/><\/el-tag>\n\s*<el-tag v-else><cell-text :text="T\('Common'\)" \/><\/el-tag>/)
  assert.doesNotMatch(type, /\btitle=|size="small"/)
})

test('file history keeps wrapped file info, CellText names and compact type disclosures', () => {
  const file = src('views/audit/fileList.vue')
  matches(file, [
    /import CellText from '@\/components\/ui\/CellText\.vue'\nimport DisclosureTooltip from '@\/components\/ui\/DisclosureTooltip\.vue'/,
    /FileInfo[^\n]*wrap: true, minWidth: 300 \}[\s\S]*?prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330/,
    /const transferLabel = row =>/,
    /<app-dialog[\s\S]*?<data-table[\s\S]*?row-key="0"/,
    /historyRangeField\(T\)[\s\S]*?key: 'peer_id'[\s\S]*?key: 'from_peer'/,
    /selectable[\s\S]*?<el-pagination/,
  ])
  assert.doesNotMatch(file, /prop: 'created_at'[^\n]*slot:|showOverflowTooltip/)
  const type = between(file, '<template #type=', '<template #fileInfo=')
  assert.match(type, /<disclosure-tooltip :content="transferLabel\(row\)" :label="transferLabel\(row\)">[\s\S]*?<el-tag v-if="row\.type === 1" type="warning">[\s\S]*?<el-icon aria-hidden="true"><Right\/><\/el-icon>[\s\S]*?row\.peer_id[\s\S]*?row\.from_peer/)
  assert.doesNotMatch(type, /\btitle=|size="small"/)
  const info = between(file, '<template #fileInfo=', '</data-table>')
  matches(info, [
    /row\.fileInfo\.invalid[\s\S]*?role="status"[\s\S]*?InvalidParam/,
    /row\.fileInfo\.missing[\s\S]*?DashboardUnknown/,
    /<cell-text :text="file\[0\]" \/>[\s\S]*?!row\.fileInfo\.invalid && !row\.fileInfo\.missing[\s\S]*?—/,
  ])
  assert.doesNotMatch(info, /\btitle=|:title=/)
})

test('audit date columns delegate to DataTable ServerDate and file rows keep additive date inputs', () => {
  const table = src('components/ui/DataTable.vue')
  assert.match(table, /<server-date[\s\S]*?resolveColumnType\(column\) === 'date'[\s\S]*?dateCellProps\(scope\.row, column\)/)
  const file = normalizeFileAuditRow({
    id: 1, info: '{"files":[["a.txt",1024]]}', is_file: true,
    created_at: '2026-01-10 09:00:00', created_at_unix: 1768035600,
  })
  assert.deepEqual(dateCellProps(file, { prop: 'created_at', type: 'date' }), {
    value: 1768035600000, unit: 'milliseconds', legacy: false,
  })
  const legacy = normalizeFileAuditRow({ id: 2, info: '', created_at: '2026-01-10 09:00:00' })
  assert.deepEqual(dateCellProps(legacy, { prop: 'created_at', type: 'date' }), {
    value: '2026-01-10 09:00:00', unit: 'seconds', legacy: true,
  })
})

test('audit repositories export copied CSV rows in server time with explicit unavailable states', () => {
  const repo = src('views/audit/reponsitories.js')
  matches(repo, [
    /import \{[\s\S]*?formatAuditConnCsvRows[\s\S]*?formatAuditConnRow[\s\S]*?formatAuditFileCsvRows[\s\S]*?\} from '\.\/auditTime\.mjs'/,
    /import \{ useServerTime \} from '@\/composables\/useServerTime'[\s\S]*?import \{ serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/,
    /import \{ serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/,
    /import \{[\s\S]*?validateHistoryRange[\s\S]*?\} from '@\/utils\/historyRange\.mjs'/,
    /import \{ normalizeFileAuditRow \} from '\.\/fileAuditInfo\.mjs'/,
    /zone: serverTime\.zone\.value,\s*ready: serverTime\.ready\.value,\s*unavailableLabel: T\(serverTimeStateKey\(serverTime\.state\.value\)\),\s*unknownLabel: T\('AuditUnknownTimezone'\)/,
    /rows => rows\.map\(formatAuditConnRow\)[\s\S]*?rows => rows\.map\(normalizeFileAuditRow\)/,
    /downloadCsvRows\(data, 'connectLog\.csv', res\.data\.total\)[\s\S]*?downloadCsvRows\(data, 'fileTransformLog\.csv', res\.data\.total\)/,
    /sort_by: 'created_at', sort_order: 'desc'/,
    /batchDelete/,
    /validateHistoryRange\(listQuery, serverTime\.zone\.value\)/,
    /if \(!result\.ok\) return Promise\.resolve\(\)/,
    /ElMessage\.error\(T\(result\.key\)\)/,
    /isHistoryRangeError\(error\)/,
    /rangeError/,
  ])
  assert.doesNotMatch(repo, /rows\.map\(displayRow\)|formatAuditInstant|toLocaleString|toISOString|formatTime\b/)
  assert.doesNotMatch(repo, /views\/peer\/peerManagement\.mjs/)
})

test('audit and server-time labels stay localized in every catalog', () => {
  const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
    lang, JSON.parse(src(`utils/i18n/${lang}.json`)),
  ]))
  const keys = [
    'AuditUnknownTimezone', 'ServerTimeLoading', 'ServerTimeUnavailable',
    'ServerTimeZoneUnset', 'ServerTimeZoneInvalid', 'ServerTimeZoneUnsupported', 'ServerTimeLoadError',
  ]
  for (const [lang, catalog] of Object.entries(catalogs)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} ${key}`)
    }
    assert.doesNotMatch(catalog.AuditUnknownTimezone.One, /UTC/i, lang)
  }
})
