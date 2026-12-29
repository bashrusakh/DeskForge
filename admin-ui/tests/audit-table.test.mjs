import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const between = (text, startMarker, endMarker) => {
  const start = text.indexOf(startMarker)
  assert.ok(start >= 0, startMarker)
  const end = text.indexOf(endMarker, start + startMarker.length)
  assert.ok(end > start, endMarker)
  return text.slice(start, end)
}

test('connection history uses CellText date slots and compact CellText tags without native titles', () => {
  const conn = src('views/audit/connList.vue')
  for (const pattern of [
    /import DataTable from '@\/components\/ui\/DataTable\.vue'\nimport CellText from '@\/components\/ui\/CellText\.vue'/,
    /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330[^\n]*\n[^\n]*prop: 'close_time'[^\n]*type: 'date'[^\n]*minWidth: 190/,
    /prop: 'peer_id'[^\n]*\n[^\n]*prop: 'from_peer'[\s\S]*?prop: 'uuid'[^\n]*\n[^\n]*prop: 'id'/,
    /historyRangeField\(T\)/,
    /key: 'peer_id'[\s\S]*?key: 'from_peer'/,
    /const sortFields = \["created_at","close_time"\]/,
    /<actions-toolbar[\s\S]*?selectable[\s\S]*?row-key="id"[\s\S]*?<el-pagination/,
    /#createdAt="\{ row \}"><cell-text :text="row\.created_at" \/><\/template>/,
    /#closeTime="\{ row \}"><cell-text :text="row\.close_time" \/><\/template>/,
  ]) assert.match(conn, pattern)
  const type = between(conn, '<template #type=', '</data-table>')
  assert.match(type, /<el-tag v-if="row\.type === 1" type="warning"><cell-text :text="T\('File'\)" \/><\/el-tag>\n\s*<el-tag v-else><cell-text :text="T\('Common'\)" \/><\/el-tag>/)
  assert.doesNotMatch(type, /\btitle=|size="small"/)
})

test('file history keeps wrapped file info, CellText names and compact type disclosures', () => {
  const file = src('views/audit/fileList.vue')
  for (const pattern of [
    /import CellText from '@\/components\/ui\/CellText\.vue'\nimport DisclosureTooltip from '@\/components\/ui\/DisclosureTooltip\.vue'/,
    /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330[\s\S]*?FileInfo[^\n]*wrap: true, minWidth: 300 \}/,
    /const transferLabel = \(row: Record<string, unknown>\): string =>/,
    /<app-dialog[\s\S]*?<data-table[\s\S]*?row-key="0"/,
    /historyRangeField\(T\)[\s\S]*?key: 'peer_id'[\s\S]*?key: 'from_peer'/,
    /selectable[\s\S]*?<el-pagination/,
    /#createdAt="\{ row \}"><cell-text :text="row\.created_at" \/><\/template>/,
  ]) assert.match(file, pattern)
  assert.doesNotMatch(file, /showOverflowTooltip/)
  const type = between(file, '<template #type=', '<template #fileInfo=')
  assert.match(type, /<disclosure-tooltip :content="transferLabel\(row\)" :label="transferLabel\(row\)">[\s\S]*?<el-tag v-if="row\.type === 1" type="warning">[\s\S]*?<el-icon aria-hidden="true"><Right\/><\/el-icon>[\s\S]*?row\.peer_id[\s\S]*?row\.from_peer/)
  assert.doesNotMatch(type, /\btitle=|size="small"/)
  const info = between(file, '<template #fileInfo=', '</data-table>')
  for (const pattern of [
    /row\.fileInfo\.invalid[\s\S]*?role="status"[\s\S]*?InvalidParam/,
    /row\.fileInfo\.missing[\s\S]*?DashboardUnknown/,
    /<cell-text :text="file\[0\]" \/>[\s\S]*?!row\.fileInfo\.invalid && !row\.fileInfo\.missing[\s\S]*?—/,
  ]) assert.match(info, pattern)
  assert.doesNotMatch(info, /\btitle=|:title=/)
})

test('audit repositories keep displayTime formatting and no server-time workaround', () => {
  const repo = src('views/audit/reponsitories.ts')
  for (const pattern of [
    /import \{ formatAuditConnRow \} from '\.\/auditTime\.ts'/,
    /import \{ useDisplayTime \} from '@\/composables\/useDisplayTime\.ts'/,
    /const displayRow = \(row: Record<string, unknown>\) => formatAuditConnRow\(row, T\('AuditUnknownTimezone'\), \{/,
    /timeZone: display\.timeZone\.value/,
    /downloadCsvRows\(rows\.map\(displayRow\), 'connectLog\.csv'/,
    /downloadCsvRows\(rows\.map\(displayFileRow\), 'fileTransformLog\.csv'/,
  ]) assert.match(repo, pattern)
  assert.doesNotMatch(repo, /serverTime|ServerTime|formatServer|created_at_legacy/)
  for (const path of ['views/audit/connList.vue', 'views/audit/fileList.vue']) {
    const view = src(path)
    assert.doesNotMatch(view, /toLocaleString|toISOString|formatTime\b|serverTime|ServerDate/)
  }
})

test('audit and server labels stay localized in every catalog', () => {
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src(`utils/i18n/${lang}.json`))
    assert.ok(catalog.AuditUnknownTimezone?.One?.trim(), lang)
    assert.doesNotMatch(catalog.AuditUnknownTimezone.One, /UTC/i, lang)
  }
})
