import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { cloneColumnSettings, readColumnSettings, moveColumn, persistColumnSettings, defaultPeerColumnSettings } from '../src/views/peer/columnSettings.ts'

const defaults = [{ name: 'id', visible: true, label: 'Id' }, { name: 'alias', visible: true, label: 'Alias' }]

test('new device defaults keep the standard columns visible and the rest available in settings', () => {
  assert.deepEqual(defaultPeerColumnSettings.filter(c => c.visible).map(c => c.name), ['id', 'hostname', 'owner_group', 'username', 'os', 'last_online_time'])
  assert.deepEqual(defaultPeerColumnSettings.filter(c => !c.visible).map(c => c.name), ['alias', 'last_online_ip', 'version', 'cpu', 'memory', 'uuid', 'created_at', 'updated_at'])
  assert.deepEqual(readColumnSettings(() => null, defaultPeerColumnSettings), cloneColumnSettings(defaultPeerColumnSettings))
})

test('saved preferences keep order and visibility and receive newly known columns', () => {
  const stored = JSON.stringify([{ name: 'alias', visible: true, label: 'untrusted' }, { name: 'id', visible: false }])
  const result = readColumnSettings(() => stored, defaultPeerColumnSettings)
  const byName = name => defaultPeerColumnSettings.find(column => column.name === name)
  assert.deepEqual(result.slice(0, 2), [{ ...byName('alias'), visible: true }, { ...byName('id'), visible: false }])
  assert.equal(result.length, defaultPeerColumnSettings.length)
  assert.ok(result.slice(2).every(column => defaultPeerColumnSettings.find(d => d.name === column.name)?.visible === column.visible))
})

test('cancel discards independent visibility and ordering changes; save commits a copy', () => {
  const committed = cloneColumnSettings(defaults)
  const draft = cloneColumnSettings(committed)
  draft[0].visible = false
  assert.equal(moveColumn(draft, 0, 1), true)
  assert.deepEqual(committed, defaults)
  assert.equal(moveColumn(draft, 0, -1), false)
  assert.equal(moveColumn(draft, 1, 1), false)
  let stored
  const next = persistColumnSettings(draft, value => { stored = value })
  assert.deepEqual(JSON.parse(stored), next)
  assert.deepEqual(next.map(c => c.name), ['alias', 'id'])
  assert.equal(next[1].visible, false)
  draft[1].visible = true
  assert.equal(next[1].visible, false)
})

test('corrupted preferences and invalid or obsolete columns are recovered', () => {
  assert.deepEqual(readColumnSettings(() => '{', defaults), defaults)
  assert.deepEqual(readColumnSettings(() => { throw Error('storage') }, defaults), defaults)
  const stored = JSON.stringify([{ name: 'alias', visible: false, label: 'untrusted' }, { name: 'alias', visible: true }, { name: 'unknown', visible: true }, { name: 'id', visible: 'false' }])
  assert.deepEqual(readColumnSettings(() => stored, defaults), [{ ...defaults[1], visible: false }, defaults[0]])
})

test('saved preferences with the obsolete group_id column are ignored without losing valid settings', () => {
  const stored = JSON.stringify([{ name: 'alias', visible: true }, { name: 'group_id', visible: true }, { name: 'id', visible: false }])
  const result = readColumnSettings(() => stored, defaultPeerColumnSettings)
  const visible = Object.fromEntries(result.map(column => [column.name, column.visible]))
  assert.deepEqual(result.map(column => column.name).slice(0, 2), ['alias', 'id'])
  assert.deepEqual([visible.alias, visible.id], [true, false])
  assert.equal(result.some(column => column.name === 'group_id'), false)
  assert.equal(result.length, defaultPeerColumnSettings.length)
})

test('storage failure does not mutate live settings', () => {
  const committed = cloneColumnSettings(defaults)
  const draft = cloneColumnSettings(committed)
  draft[0].visible = false
  assert.throws(() => persistColumnSettings(draft, () => { throw Error('storage full') }))
  assert.deepEqual(committed, defaults)
})

test('dialog edits a draft, table and sort watcher use committed settings; reorder controls are named buttons', () => {
  const text = readFileSync(new URL('../src/views/peer/index.vue', import.meta.url), 'utf8')
  assert.match(text, /v-for="\(row, index\) in columnDraft" :key="row.name"/)
  assert.match(text, /columnDraft.value = cloneColumnSettings\(visibleColumns.value\)/)
  assert.match(text, /visibleColumns.value = persistColumnSettings\(columnDraft.value,/)
  assert.match(text, /watch\(\(\) => visibleColumns.value.filter/)
  assert.match(text, /<el-button :icon="ArrowUp" :disabled="index === 0"/)
  assert.match(text, /:aria-label="T\('MoveColumnUp'/)
  assert.match(text, /<el-button :icon="ArrowDown" :disabled="index === columnDraft.length - 1"/)
  assert.match(text, /:aria-label="T\('MoveColumnDown'/)
})

test('administrator note is an optional column, hidden by default', () => {
  const text = readFileSync(new URL('../src/views/peer/index.vue', import.meta.url), 'utf8')
  assert.match(text, /\{ name: 'note', visible: false, label: 'Note' \}/)
  assert.match(text, /note: \{ prop: 'note', label: T\('Note'\)/)
})

test('reorder restores focus to the moved row and aligns controls independently of label width', () => {
  const text = readFileSync(new URL('../src/views/peer/index.vue', import.meta.url), 'utf8')
  assert.match(text, /@click="reorderColumn\(index, -1, \$event\)"/)
  assert.match(text, /await nextTick\(\)/)
  assert.match(text, /if \(!button.disabled\) button.focus\(\)/)
  assert.match(text, /row.querySelector\('button:not\(:disabled\)'\)\?\.focus\(\)/)
  assert.match(text, /grid-template-columns: minmax\(0, 1fr\) auto/)
})
