import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { deviceColumnWidth } from '../src/views/peer/deviceColumnWidth.mjs'
import { getColumnProps } from '../src/components/ui/dataTableColumns.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')

test('device columns use content bounds, tooltips and single-line metadata widths', () => {
  const id = deviceColumnWidth({ prop: 'id', width: 80 })
  assert.equal(id.width, 140)
  assert.equal(id.showOverflowTooltip, true)
  for (const prop of ['alias', 'cpu', 'uuid', 'group_id', 'last_online_ip']) {
    const column = deviceColumnWidth({ prop, width: 80 })
    assert.ok(column.minWidth >= 140, prop)
    assert.equal(column.width, undefined, prop)
    assert.equal(column.showOverflowTooltip, true, prop)
  }
  for (const prop of ['hostname', 'username']) {
    const column = deviceColumnWidth({ prop, width: 80 })
    assert.ok(column.minWidth >= 108, prop)
    assert.equal(column.width, undefined, prop)
    assert.equal(column.showOverflowTooltip, true, prop)
  }
  const hostname = deviceColumnWidth({ prop: 'hostname', width: 80 })
  assert.equal(hostname.minWidth, 108)
  const os = deviceColumnWidth({ prop: 'os', width: 80 })
  assert.equal(os.minWidth, 76)
  assert.equal(os.width, undefined)
  assert.equal(os.showOverflowTooltip, true)
  assert.ok(deviceColumnWidth({ prop: 'version', width: 80 }).minWidth >= 140)
  for (const prop of ['last_online_time', 'created_at', 'updated_at']) {
    const column = deviceColumnWidth({ prop, minWidth: 120 })
    assert.ok(column.width >= 150 && column.width <= 160, prop)
    assert.equal(column.minWidth, undefined, prop)
    assert.equal(column.showOverflowTooltip, true, prop)
  }
  const status = deviceColumnWidth({ slot: 'status' })
  assert.equal(status.width, 104)
  assert.equal(status.showOverflowTooltip, undefined)
  const actions = deviceColumnWidth({ slot: 'rowActions', fixed: 'right', width: 170 })
  assert.equal(actions.width, 156)
  assert.equal(actions.fixed, 'right')
  const defaultActions = getColumnProps(deviceColumnWidth({ type: 'actions', slot: 'rowActions' }))
  assert.equal(defaultActions.fixed, 'right')
})

test('layout preserves sorting, slots and caller order with fixed action columns', () => {
  const columns = [{ prop: 'alias', sortable: 'custom' }, { prop: 'id', slot: 'id' }, { slot: 'rowActions', fixed: 'right', width: 170 }]
  const result = columns.map(deviceColumnWidth)
  assert.deepEqual(result.map(c => c.prop || c.slot), ['alias', 'id', 'rowActions'])
  assert.equal(result[0].sortable, 'custom')
  assert.equal(result[1].slot, 'id')
  assert.equal(result[2].width, 156)
  assert.equal(result[2].fixed, 'right')
})

test('default seven device columns exactly fill the 1280px Russian table budget and compact copyable IDs', () => {
  const columns = [
    { slot: 'status' }, { prop: 'id', slot: 'id' }, { prop: 'hostname' }, { prop: 'os' },
    { prop: 'username' }, { prop: 'last_online_time', slot: 'lastOnlineTime' }, { slot: 'rowActions' },
  ].map(deviceColumnWidth).map(getColumnProps)
  const widths = [36, ...columns.map(column => column.width ?? column.minWidth)]
  assert.deepEqual(widths, [36, 104, 140, 108, 76, 150, 156, 156])

  // 1280 viewport - sidebar - main padding - card border - card padding.
  const mainPadding = 2 * Number(src('styles/style.scss').match(/--spacing-page:\s*(\d+)px/)[1])
  const cardBorder = 2 * 1 // .el-card border: 1px
  const cardPadding = 2 * 20 // Element Plus default --el-card-padding
  const budget = sidebar => 1280 - sidebar - mainPadding - cardBorder - cardPadding
  const app = src('store/app.js')
  const ruSidebar = Number(app.match(/const RU_SIDEBAR_WIDTH = '(\d+)px'/)[1])
  assert.equal(budget(ruSidebar), 926)
  assert.equal(widths.reduce((sum, width) => sum + width, 0), budget(ruSidebar))

  const sidebar = Number(app.match(/const SIDEBAR_WIDTH = '(\d+)px'/)[1])
  assert.equal(budget(sidebar), 950)
  assert.ok(widths.reduce((sum, width) => sum + width, 0) <= budget(sidebar))

  const copyable = src('components/ui/CopyableText.vue')
  assert.match(copyable, /padding:\s*5px\s+6px/)
  assert.match(copyable, /gap:\s*4px/)
})

test('narrow mobile tables opt out of fixed actions while desktop keeps them pinned', () => {
  for (const path of [
    'views/peer/index.vue', 'views/user/index.vue', 'views/address_book/index.vue',
    'views/my/address_book/index.vue', 'views/my/peer/index.vue',
  ]) {
    const view = src(path)
    assert.match(view, /fixed:\s*appStore\.setting\.isMobile\s*\?\s*false\s*:\s*'right'/, path)
    assert.match(view, /useAppStore/, path)
  }
})

test('my devices view applies device widths so copyable 12-digit IDs keep 140px', () => {
  const view = src('views/my/peer/index.vue')
  assert.match(view, /sortableColumn\(deviceColumnWidth\(column\), sortFields\)/)
  const id = getColumnProps(deviceColumnWidth({ prop: 'id', label: 'ID', type: 'text', slot: 'id' }))
  assert.equal(id.width, 140)
  assert.equal(id.showOverflowTooltip, true)
})
