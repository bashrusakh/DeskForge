import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { deviceColumnWidth } from '../src/views/peer/deviceColumnWidth.mjs'
import { getColumnProps } from '../src/components/ui/dataTableColumns.mjs'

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

test('default seven device columns fit the 1280px Russian table budget and compact copyable IDs', () => {
  const columns = [
    { slot: 'status' }, { prop: 'id', slot: 'id' }, { prop: 'hostname' }, { prop: 'os' },
    { prop: 'username' }, { prop: 'last_online_time', slot: 'lastOnlineTime' }, { slot: 'rowActions' },
  ].map(deviceColumnWidth).map(getColumnProps)
  assert.equal(columns[0].width, 104)
  assert.equal(columns[2].minWidth, 108)
  assert.equal(columns[3].minWidth, 76)
  const selectionWidth = 36
  const total = selectionWidth + columns.reduce((sum, column) => sum + (column.width ?? column.minWidth), 0)
  assert.ok(total <= 926, `default device columns need ${total}px`)
  const copyable = readFileSync(new URL('../src/components/ui/CopyableText.vue', import.meta.url), 'utf8')
  assert.match(copyable, /padding:\s*5px\s+6px/)
  assert.match(copyable, /gap:\s*4px/)
})
