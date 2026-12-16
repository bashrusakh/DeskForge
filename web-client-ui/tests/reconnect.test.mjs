import test from 'node:test'
import assert from 'node:assert/strict'
import { reconnectSession } from '../src/session/reconnect.ts'

test('reconnect re-applies the stored peer settings before reconnecting', () => {
  // beginConnect() clears the settings mirror; the resync must happen after it
  // and before the core reconnect, exactly like connect().
  const calls = []
  const store = {
    remoteId: '987654321',
    beginConnect: (id) => calls.push(['beginConnect', id]),
    setSettings: (settings) => calls.push(['setSettings', settings]),
  }
  reconnectSession(store, (id) => ({ id, remember: true }), () => calls.push(['reconnect']))

  assert.deepEqual(calls, [
    ['beginConnect', '987654321'],
    ['setSettings', { id: '987654321', remember: true }],
    ['reconnect'],
  ])
})

test('reconnect still resets the store when no peer record exists', () => {
  const calls = []
  const store = {
    remoteId: 'unknown',
    beginConnect: (id) => calls.push(['beginConnect', id]),
    setSettings: (settings) => calls.push(['setSettings', settings]),
  }
  reconnectSession(store, () => ({}), () => calls.push(['reconnect']))
  assert.deepEqual(calls, [
    ['beginConnect', 'unknown'],
    ['setSettings', {}],
    ['reconnect'],
  ])
})
