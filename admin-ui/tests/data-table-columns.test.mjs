import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { join } from 'node:path'
import { getColumnProps, resolveColumnType } from '../src/components/ui/dataTableColumns.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const vueFiles = dir => readdirSync(dir).flatMap(name => {
  const path = join(dir, name)
  if (statSync(path).isDirectory()) return vueFiles(path)
  return path.endsWith('.vue') ? [path] : []
})

test('column types own left/right alignment and matching header alignment', () => {
  for (const [column, type, align] of [
    [{ prop: 'username' }, 'text', 'left'],
    [{ label: 'Status', slot: 'status' }, 'status', 'left'],
    [{ prop: 'owner', slot: 'owner' }, 'text', 'left'],
    [{ prop: 'created_at' }, 'date', 'left'],
    [{ prop: 'last_online_time', slot: 'lastOnlineTime' }, 'date', 'left'],
    [{ prop: 'memory' }, 'size', 'right'],
    [{ prop: 'num' }, 'number', 'right'],
    [{ label: 'Actions', slot: 'rowActions' }, 'actions', 'right'],
    [{ label: 'Actions', type: 'actions', slot: 'actions' }, 'actions', 'right'],
    [{ prop: 'username', type: 'text', align: 'center' }, 'text', 'left']
  ]) {
    assert.equal(resolveColumnType(column), type)
    const props = getColumnProps(column)
    assert.equal(props.align, align)
    assert.equal(props.headerAlign, align)
    assert.equal('type' in props, false)
  }
})

test('column sizing enforces content minimums and defaults without dropping wider calls', () => {
  const check = (column, assertProps) => assertProps(getColumnProps(column))
  check({ prop: 'id' }, p => assert.ok(p.width >= 90 && p.width <= 100))
  check({ prop: 'username' }, p => assert.ok(p.minWidth >= 150 && p.minWidth <= 160))
  check({ prop: 'email' }, p => assert.equal(p.minWidth, 220))
  check({ prop: 'hostname' }, p => assert.ok(p.minWidth >= 106 && p.minWidth <= 120))
  check({ prop: 'os' }, p => assert.equal(p.minWidth, 76))
  check({ prop: 'uuid' }, p => assert.equal(p.minWidth, 220))
  check({ prop: 'cpu' }, p => assert.equal(p.minWidth, 180))
  check({ prop: 'created_at' }, p => assert.ok(p.width >= 150 && p.width <= 160))
  check({ prop: 'status', slot: 'status' }, p => assert.ok(p.width >= 104 && p.width <= 130))
  check({ type: 'selection' }, p => assert.equal(p.width, 36))
  check({ type: 'index' }, p => assert.equal(p.width, 80))
  check({ slot: 'rowActions' }, p => {
    assert.equal(p.width, 156)
    assert.equal(p.fixed, 'right')
  })
  check({ slot: 'rowActions', fixed: false }, p => assert.equal(p.fixed, false))
  assert.equal(getColumnProps({ slot: 'rowActions' }, { fixedActions: false }).fixed, undefined)
  assert.equal(getColumnProps({ slot: 'rowActions', fixed: 'left' }, { fixedActions: true }).fixed, 'left')
  assert.equal(getColumnProps({ slot: 'rowActions', fixed: false }, { fixedActions: false }).fixed, false)
  check({ prop: 'remark' }, p => assert.ok(p.minWidth >= 140 && p.minWidth <= 160))
  check({ prop: 'hostname', width: 80 }, p => {
    assert.equal(p.width, undefined)
    assert.ok(p.minWidth >= 106 && p.minWidth <= 120)
  })
  check({ prop: 'uuid', minWidth: 100 }, p => assert.ok(p.minWidth >= 220))
  check({ prop: 'hostname', width: 260 }, p => assert.equal(p.width, 260))
  check({ prop: 'email', showOverflowTooltip: false }, p => assert.equal(p.showOverflowTooltip, false))
  check({ slot: 'fileInfo', wrap: true, showOverflowTooltip: false }, p => {
    assert.match(p.className, /data-table__cell--wrap/)
    assert.equal(p.showOverflowTooltip, false)
    assert.ok(p.minWidth >= 140)
  })
  for (const column of [{ label: 'Custom', slot: 'custom' }, { prop: 'x' }, { prop: 'created_at' }, { slot: 'rowActions' }]) {
    const props = getColumnProps(column)
    assert.ok(props.width !== undefined || props.minWidth !== undefined)
  }
  assert.equal(getColumnProps({ prop: 'uuid' }).showOverflowTooltip, true)
  assert.equal(getColumnProps({ slot: 'owner' }).showOverflowTooltip, true)
  assert.equal(getColumnProps({ slot: 'rowActions' }).showOverflowTooltip, undefined)
  const memory = getColumnProps({ prop: 'memory' })
  assert.equal(resolveColumnType({ prop: 'memory' }), 'size')
  assert.equal(memory.align, 'right')
  assert.equal(memory.showOverflowTooltip, true)
  assert.equal(getColumnProps({ prop: 'memory', showOverflowTooltip: false }).showOverflowTooltip, false)
  assert.equal(getColumnProps({ prop: 'num' }).showOverflowTooltip, undefined)
})

test('audit history and token expiry columns reserve room for full localized timestamps', () => {
  const auditConn = src('views/audit/connList.vue')
  assert.match(auditConn, /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330/)
  assert.match(auditConn, /prop: 'close_time'[^\n]*type: 'date'[^\n]*minWidth: 190/)
  const auditFile = src('views/audit/fileList.vue')
  assert.match(auditFile, /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330/)
  assert.match(auditFile, /type: 'index'[^\n]*width: 120/)
  const token = src('views/user/token.vue')
  assert.match(token, /prop: 'expired_at'[^\n]*minWidth: 200/)
})

test('table styles keep single-line cells, aligned header/body padding and uniform rows', () => {
  const table = src('components/ui/DataTable.vue')
  const style = src('styles/style.scss')
  assert.match(table, /getColumnProps\(column, \{ fixedActions \}\)/)
  assert.match(table, /padding:\s*0 12px/)
  assert.match(table, /el-table-column--selection > \.cell/)
  assert.match(table, /padding:\s*0 8px/)
  assert.match(table, /selectionWidth:[\s\S]*?default:\s*36/)
  assert.match(table, /text-align:\s*inherit/)
  assert.match(table, /white-space:\s*nowrap/)
  assert.match(table, /text-overflow:\s*ellipsis/)
  assert.match(table, /overflow-wrap:\s*normal/)
  assert.match(table, /word-break:\s*normal/)
  assert.match(table, /data-table__cell--wrap/)
  assert.match(table, /max-height:\s*32px/)
  assert.match(table, /height:\s*var\(--table-row-height/)
  assert.match(table, /white-space:\s*normal/)
  assert.match(style, /--table-row-height:\s*44px/)
  for (const text of [table, style]) {
    assert.doesNotMatch(text, /word-break:\s*break-all/)
    assert.doesNotMatch(text, /overflow-wrap:\s*anywhere/)
  }
  assert.match(style, /\.row-actions-menu \.row-actions__item--danger/)
})

test('views no longer pass manual column align values', () => {
  const files = vueFiles(fileURLToPath(new URL('../src/views', import.meta.url)))
  for (const file of files) {
    const text = readFileSync(file, 'utf8')
    assert.doesNotMatch(text, /\balign:\s*['"](?:left|center|right)['"]/, file)
  }
})
