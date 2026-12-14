import test from 'node:test'
import assert from 'node:assert/strict'
import { partitionRowActions, invokeRowAction } from '../src/components/ui/rowActions.mjs'

test('row actions preserve order and hide unavailable actions', () => {
  const actions = [{ id: 'connect' }, { id: 'web', visible: false }, { id: 'edit' }, { id: 'share' }]
  const groups = partitionRowActions(actions)
  assert.deepEqual(groups.direct.map(a => a.id), ['connect'])
  assert.deepEqual(groups.overflow.map(a => a.id), ['edit', 'share'])
  assert.equal(partitionRowActions(actions.slice(0, 3)).direct.length, 2)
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
