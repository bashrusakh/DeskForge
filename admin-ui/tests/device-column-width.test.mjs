import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { deviceColumnWidth } from '../src/views/peer/deviceColumnWidth.mjs'
import { getColumnProps } from '../src/components/ui/dataTableColumns.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const pipeline = column => getColumnProps(deviceColumnWidth(column))

test('device columns use content bounds and single-line metadata widths', () => {
  const id = pipeline({ prop: 'id', width: 80 })
  assert.equal(id.width, 140)
  assert.equal(id.showOverflowTooltip, undefined)
  for (const prop of ['alias', 'cpu', 'uuid', 'group_id', 'last_online_ip']) {
    const column = pipeline({ prop, width: 80 })
    assert.ok(column.minWidth >= 140, prop)
    assert.equal(column.width, undefined, prop)
    assert.equal(column.showOverflowTooltip, undefined, prop)
  }
  for (const prop of ['hostname', 'username']) {
    const column = pipeline({ prop, width: 80 })
    assert.ok(column.minWidth >= 108, prop)
    assert.equal(column.width, undefined, prop)
    assert.equal(column.showOverflowTooltip, undefined, prop)
  }
  assert.equal(pipeline({ prop: 'hostname', width: 80 }).minWidth, 108)
  const os = pipeline({ prop: 'os' })
  assert.equal(os.minWidth, 70)
  assert.equal(os.showOverflowTooltip, undefined)
  assert.ok(pipeline({ prop: 'version', width: 80 }).minWidth >= 140)
  for (const prop of ['last_online_time', 'created_at', 'updated_at']) {
    const column = pipeline({ prop, minWidth: 120 })
    assert.ok(column.minWidth >= 150 && column.minWidth <= 160, prop)
    assert.equal(column.width, undefined, prop)
    assert.equal(column.showOverflowTooltip, undefined, prop)
  }
  const status = pipeline({ slot: 'status' })
  assert.equal(status.width, 110)
  assert.equal(status.showOverflowTooltip, undefined)
  const actions = pipeline({ slot: 'rowActions' })
  assert.equal(actions.width, 156)
  assert.equal(actions.fixed, 'right')
  assert.equal(pipeline({ type: 'actions', slot: 'rowActions' }).fixed, 'right')
})

test('layout preserves sorting, slots and caller order with fixed action columns', () => {
  const columns = [{ prop: 'alias', sortable: 'custom' }, { prop: 'id', slot: 'id' }, { slot: 'rowActions', fixed: 'right' }]
  const device = columns.map(deviceColumnWidth)
  assert.deepEqual(device.map(c => c.prop || c.slot), ['alias', 'id', 'rowActions'])
  assert.equal(device[0].sortable, 'custom')
  assert.equal(device[1].slot, 'id')
  const actions = getColumnProps(device[2])
  assert.equal(actions.width, 156)
  assert.equal(actions.fixed, 'right')
})

test('core device columns exactly fill the 1280px table budget and compact copyable IDs', () => {
  const columns = [
    { slot: 'status' }, { prop: 'id', slot: 'id' }, { prop: 'hostname' }, { prop: 'os' },
    { prop: 'username' }, { prop: 'last_online_time', slot: 'lastOnlineTime' }, { slot: 'rowActions' },
  ].map(deviceColumnWidth).map(getColumnProps)
  const widths = [36, ...columns.map(column => column.width ?? column.minWidth)]
  assert.deepEqual(widths, [36, 110, 140, 108, 70, 150, 156, 156])
  const sum = widths.reduce((total, width) => total + width, 0)
  assert.equal(sum, 926)

  // 1280 viewport - sidebar - main padding - card border - card padding.
  const style = src('styles/style.scss')
  const mainPadding = 2 * Number(style.match(/--spacing-page:\s*(\d+)px/)[1])
  const cardBorder = 2 * 1 // .el-card border: 1px
  const cardPadding = 2 * 20 // Element Plus default --el-card-padding
  const budget = sidebar => 1280 - sidebar - mainPadding - cardBorder - cardPadding
  // Matches both SIDEBAR_WIDTH and RU_SIDEBAR_WIDTH; the Russian width only
  // exists on the later sidebar stage, so this stays stage-independent.
  const sidebarWidths = [...src('store/app.js').matchAll(/SIDEBAR_WIDTH = '(\d+)px'/g)].map(match => Number(match[1]))
  for (const sidebar of sidebarWidths) assert.ok(sum <= budget(sidebar), `sum fits a ${sidebar}px sidebar`)
  assert.equal(budget(240), 950)

  const ruSidebar = sidebarWidths.find(width => width > 240)
  if (ruSidebar !== undefined) {
    assert.equal(ruSidebar, 264)
    assert.equal(budget(ruSidebar), 926)
    assert.equal(sum, budget(ruSidebar))
  }

  // Owner/group is an additional default projection: at the narrowest
  // supported width its width exceeds the budget, and the table's own scroller
  // owns that overflow so the page itself stays inside the workspace.
  const ownerGroup = pipeline({ prop: 'owner_group', slot: 'ownerGroup' })
  assert.ok(ownerGroup.minWidth >= 140)
  assert.ok(sum + ownerGroup.minWidth > budget(240))
  assert.match(src('components/ui/DataTable.vue'), /\.data-table__scroller \{[\s\S]*?overflow-x: auto;/)

  const table = src('components/ui/DataTable.vue')
  assert.match(table, /:deep\(\.data-table__table \.copyable-text\)\s*\{[\s\S]*?padding-inline:\s*4px/)
  assert.match(table, /:deep\(\.data-table__table \.copyable-text\)\s*\{[\s\S]*?min-height:\s*var\(--table-control-height/)
  const copyable = src('components/ui/CopyableText.vue')
  assert.match(copyable, /padding:\s*5px\s+6px/)
  assert.match(copyable, /gap:\s*var\(--space-1\)/)
  assert.match(style, /--space-1:\s*4px\s*;/)

  const cellInset = 2 * Number(style.match(/--table-cell-inset:\s*(\d+)px/)[1])
  const controlHeight = Number(style.match(/--table-control-height:\s*(\d+)px/)[1])
  assert.equal(cellInset, 24)
  assert.equal(controlHeight, 24)
  const id = pipeline({ prop: 'id', slot: 'id' })
  assert.equal(id.width, 140)
  // JetBrains Mono is 0.6em wide at 12px; a 12-digit ID must fit beside icon + gap.
  const idChrome = 2 * 4 + 16 + 4
  assert.ok(id.width - cellInset - idChrome >= 12 * 12 * 0.6)
})

test('narrow mobile tables opt out of fixed actions through the shared table policy', () => {
  const table = src('components/ui/DataTable.vue')
  assert.match(table, /useAppStore/)
  assert.match(table, /fixedActions\s*=\s*computed\(\(\)\s*=>\s*!appStore\.setting\.isMobile\)/)
  assert.match(table, /getColumnProps\(column, \{ fixedActions \}\)/)
  for (const path of [
    'views/peer/index.vue', 'views/user/index.vue', 'views/address_book/index.vue',
    'views/my/address_book/index.vue', 'views/my/peer/index.vue',
  ]) {
    assert.doesNotMatch(src(path), /fixed:\s*appStore\.setting\.isMobile/, path)
  }
})

test('my devices view applies device widths so copyable 12-digit IDs keep 140px', () => {
  const view = src('views/my/peer/index.vue')
  assert.match(view, /sortableColumn\(deviceColumnWidth\(column\), sortFields\)/)
  const id = pipeline({ prop: 'id', label: 'ID', type: 'text', slot: 'id' })
  assert.equal(id.width, 140)
  assert.equal(id.showOverflowTooltip, undefined)
})

test('device-management columns keep bounded metadata widths', () => {
  for (const [prop, minWidth] of [['guid', 230], ['match_state', 160]]) {
    const column = deviceColumnWidth({ prop, width: 80 })
    assert.equal(column.minWidth, minWidth, prop)
    assert.equal(column.width, undefined, prop)
    assert.equal(column.showOverflowTooltip, undefined, prop)
  }
  for (const prop of ['last_hbbs_seen', 'last_sysinfo_at']) {
    const column = deviceColumnWidth({ prop, minWidth: 120 })
    assert.equal(column.width, 180, prop)
    assert.equal(column.minWidth, undefined, prop)
    assert.equal(column.showOverflowTooltip, undefined, prop)
  }
})
