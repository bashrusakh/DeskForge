import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { partitionRowActions, invokeRowAction } from '../src/components/ui/rowActions.ts'

test('row actions keep one primary direct and move the rest to overflow', () => {
  const actions = [{ id: 'connect' }, { id: 'web', visible: false }, { id: 'edit' }, { id: 'share' }]
  const groups = partitionRowActions(actions)
  assert.deepEqual(groups.direct.map(a => a.id), ['connect'])
  assert.deepEqual(groups.overflow.map(a => a.id), ['edit', 'share'])
  const pair = partitionRowActions(actions.slice(0, 3))
  assert.deepEqual(pair.direct.map(a => a.id), ['connect'])
  assert.deepEqual(pair.overflow.map(a => a.id), ['edit'])
  const single = partitionRowActions([{ id: 'edit' }, { id: 'hidden', visible: false }])
  assert.deepEqual(single.direct.map(a => a.id), ['edit'])
  assert.deepEqual(single.overflow, [])
  assert.deepEqual(partitionRowActions([{ id: 'hidden', visible: false }]), { direct: [], overflow: [] })
})
test('danger actions stay in overflow even when they come first or alone', () => {
  const dangerFirst = partitionRowActions([
    { id: 'delete', danger: true },
    { id: 'edit' },
    { id: 'share' },
  ])
  assert.deepEqual(dangerFirst.direct.map(a => a.id), ['edit'])
  assert.deepEqual(dangerFirst.overflow.map(a => a.id), ['delete', 'share'])

  const dangerOnly = partitionRowActions([
    { id: 'delete', danger: true },
    { id: 'hidden', danger: true, visible: false },
  ])
  assert.deepEqual(dangerOnly.direct, [])
  assert.deepEqual(dangerOnly.overflow.map(a => a.id), ['delete'])

  assert.deepEqual(partitionRowActions([{ id: 'delete', danger: true, visible: false }]), { direct: [], overflow: [] })
})
test('row actions invoke only enabled and visible actions', () => {
  const calls = []
  const actions = [
    { id: 'edit', run: () => calls.push('edit') },
    { id: 'restricted', disabled: true, run: () => calls.push('restricted') },
    { id: 'hidden', visible: false, run: () => calls.push('hidden') },
  ]
  for (const id of ['edit', 'restricted', 'hidden', 'unknown']) invokeRowAction(actions, id)
  assert.deepEqual(calls, ['edit'])
})

test('row action component keeps one line, an accessible trigger and menu states', () => {
  const component = readFileSync(new URL('../src/components/ui/RowActions.vue', import.meta.url), 'utf8')
  assert.match(component, /flex-wrap:\s*nowrap/)
  assert.match(component, /justify-content:\s*flex-end/)
  assert.match(component, /white-space:\s*nowrap/)
  assert.match(component, /\.row-actions :deep\(\.el-button\)\s*\{[\s\S]*?padding:\s*0 2px/)
  assert.match(component, /\.row-actions :deep\(\.el-button\)\s*\{[\s\S]*?font-size:\s*var\(--font-size-secondary\)/)
  assert.match(component, /\.row-actions :deep\(\.el-button\)\s*\{[\s\S]*?font-weight:\s*500/)
  assert.match(component, /\.row-actions :deep\(\.el-button\)\s*\{[\s\S]*?flex:\s*0 0 auto/)
  assert.match(component, /\.row-actions__trigger\s*\{[^}]*flex:\s*0 0 auto/)
  assert.match(component, /:aria-label="T\('Actions'\)"/)
  assert.match(component, /<disclosure-tooltip v-for="action in groups\.direct\.filter\(item => item\.icon\)"/)
  assert.match(component, /:content="contextualLabel\(action\)" :label="contextualLabel\(action\)"/)
  assert.match(component, /:aria-label="contextualLabel\(action\)"/)
  assert.match(component, /action\.context \? `\$\{action\.label \|\| ''\} — \$\{action\.context\}`/)
  assert.match(component, /:disabled="busy \|\| action\.disabled"/)
  assert.match(component, /action\.danger/)
  assert.match(component, /action\.divided/)
  assert.match(component, /:divided="action\.divided === true \|\| \(action\.danger === true && action\.id !== groups\.overflow\[0\]\?\.id\)"/)
  assert.doesNotMatch(component, /:divided="action\.divided === true \|\| action\.danger === true"/)
  assert.match(component, /row-actions__item--danger/)
  const user = readFileSync(new URL('../src/views/user/index.vue', import.meta.url), 'utf8')
  const statusCell = user.slice(user.indexOf('<template #status'), user.indexOf('<template #rowActions'))
  assert.doesNotMatch(statusCell, /el-button|@click|changeStatus/)
  const actions = user.slice(user.indexOf('<template #rowActions'), user.indexOf('</data-table>'))
  assert.match(actions, /id: 'toEdit'[\s\S]*id: 'changeStatus'/)
  assert.match(actions, /visible: canManage\(row\)/)
  assert.match(actions, /disabled: pendingStatus\.has\(row\.id\) \|\| confirmingStatus\.has\(row\.id\)/)
  assert.match(user, /T\('AccountBlockConfirm', \{ username: row\.username \}\)/)
})

test('danger overflow items only divide when not leading the menu or explicitly requested', () => {
  const component = readFileSync(new URL('../src/components/ui/RowActions.vue', import.meta.url), 'utf8')
  assert.match(component, /action\.danger === true && action\.id !== groups\.overflow\[0\]\?\.id/)
  assert.match(component, /'row-actions__item--danger': action\.danger/)
})

test('pending table refresh blocks even a dispatched overflow command', () => {
  let calls = 0
  const actions = [{ id: 'delete', danger: true, run: () => { calls++ } }]
  invokeRowAction(actions, 'delete', true)
  assert.equal(calls, 0)
  invokeRowAction(actions, 'delete', false)
  assert.equal(calls, 1)
})
