import test from 'node:test'
import assert from 'node:assert/strict'
import { deviceColumnWidth } from '../src/views/peer/deviceColumnWidth.mjs'

test('descriptive columns absorb surplus while status and time metadata stay bounded', () => {
  for (const prop of ['alias', 'os', 'hostname', 'cpu', 'username', 'uuid', 'group_id', 'match_state', 'guid']) {
    const column = deviceColumnWidth({ prop, width: 80 })
    assert.ok(column.minWidth >= 150)
    assert.equal(column.width, undefined)
    assert.equal(column.showOverflowTooltip, true)
  }
  for (const prop of ['last_hbbs_seen', 'last_online_time', 'last_sysinfo_at', 'last_online_ip']) {
    const column = deviceColumnWidth({ prop, minWidth: 120 })
    assert.ok(column.width >= 170)
    assert.equal(column.minWidth, undefined)
  }
  assert.equal(deviceColumnWidth({ slot: 'status' }).width, 145)
})

test('layout preserves sorting, slots, fixed actions and caller order', () => {
  const columns = [{ prop: 'alias', sortable: 'custom' }, { prop: 'id', slot: 'id' }, { slot: 'rowActions', fixed: 'right', width: 170 }]
  const result = columns.map(deviceColumnWidth)
  assert.deepEqual(result.map(c => c.prop || c.slot), ['alias', 'id', 'rowActions'])
  assert.equal(result[0].sortable, 'custom')
  assert.equal(result[1].slot, 'id')
  assert.deepEqual(result[2], columns[2])
})
