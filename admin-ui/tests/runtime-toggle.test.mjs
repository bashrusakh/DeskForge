import test from 'node:test'
import assert from 'node:assert/strict'
import { createRuntimeToggle, parseRuntimeToggle, runtimeToggleState } from '../src/views/rustdesk/runtimeToggle.mjs'

const reply = data => ({ code: 0, data })

test('only explicit boolean responses are accepted', () => {
  for (const [value, expected] of [['MUST_LOGIN: true\n', 'Y'], ['MUST_LOGIN: false', 'N'], ['', null], ['unknown', null], ['ALWAYS_USE_RELAY: true', null]]) {
    assert.equal(parseRuntimeToggle(reply(value), 'MUST_LOGIN'), expected)
  }
  assert.equal(parseRuntimeToggle({ code: 101, data: 'MUST_LOGIN: false' }, 'MUST_LOGIN'), null)
})

test('unknown state cannot be saved; readback verifies the requested setting only', async () => {
  const state = runtimeToggleState()
  const calls = []
  const responses = [reply('ALWAYS_USE_RELAY: false'), reply(''), reply('ALWAYS_USE_RELAY: true')]
  const ctrl = createRuntimeToggle(state, async payload => { calls.push(payload); return responses.shift() }, 'aur', 'ALWAYS_USE_RELAY', '21115')
  assert.equal(await ctrl.save(), false)
  await ctrl.setAvailable(true)
  assert.equal(state.confirmed, 'N')
  state.option = 'Y'
  const first = ctrl.save()
  assert.equal(await ctrl.save(), false)
  assert.equal(await first, true)
  assert.equal(state.confirmed, 'Y')
  assert.deepEqual(calls, [{ cmd: 'aur', target: '21115' }, { cmd: 'aur', target: '21115', option: 'Y' }, { cmd: 'aur', target: '21115' }])
})

test('failed or malformed reads stay unknown and a stale read cannot restore state', async () => {
  const state = runtimeToggleState()
  let resolve
  const ctrl = createRuntimeToggle(state, () => new Promise(r => { resolve = r }), 'ml', 'MUST_LOGIN', '21115')
  const first = ctrl.setAvailable(true)
  assert.equal(state.option, null)
  ctrl.setAvailable(false)
  resolve(reply('MUST_LOGIN: true'))
  await first
  assert.equal(state.option, null)
  const second = ctrl.setAvailable(true)
  resolve(reply('bad response'))
  await second
  assert.equal(state.error, true)
  assert.equal(state.option, null)
  assert.equal(await ctrl.save(), false)
})

test('a successful transport with mismatched readback does not report success', async () => {
  const state = runtimeToggleState()
  const responses = [reply('MUST_LOGIN: false'), reply(''), reply('MUST_LOGIN: false')]
  const ctrl = createRuntimeToggle(state, async () => responses.shift(), 'ml', 'MUST_LOGIN', '21115')
  await ctrl.setAvailable(true)
  state.option = 'Y'
  assert.equal(await ctrl.save(), false)
  assert.equal(state.confirmed, 'N')
  assert.equal(state.error, true)
})

test('refresh preserves the last known toggle while pending, then invalidates it on failure', async () => {
  const state = runtimeToggleState()
  let resolve
  let calls = 0
  const ctrl = createRuntimeToggle(state, () => {
    calls++
    if (calls === 1) return Promise.resolve(reply('MUST_LOGIN: true'))
    return new Promise(r => { resolve = r })
  }, 'ml', 'MUST_LOGIN', '21115')
  await ctrl.setAvailable(true)
  const pending = ctrl.refresh()
  assert.equal(state.loading, true)
  assert.equal(state.option, 'Y')
  assert.equal(state.confirmed, 'Y')
  assert.equal(await ctrl.refresh(), false)
  assert.equal(await ctrl.save(), false)
  resolve(reply('invalid'))
  assert.equal(await pending, false)
  assert.equal(state.option, null)
  assert.equal(state.confirmed, null)
  assert.equal(state.error, true)
  assert.equal(state.loading, false)
})
